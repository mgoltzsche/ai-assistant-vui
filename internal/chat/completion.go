package chat

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/mgoltzsche/ai-assistant-vui/internal/model"
	"github.com/mgoltzsche/ai-assistant-vui/internal/textutil"
	"github.com/mgoltzsche/ai-assistant-vui/internal/tools"
	"github.com/mgoltzsche/ai-assistant-vui/internal/wakeword"
	"github.com/tmc/langchaingo/llms"
)

type ChatCompletionRequest struct {
	RequestNum int64
}

type Completer struct {
	LLM          LLM
	Compaction   *ConversationCompaction
	SystemPrompt string
	IntroPrompt  string
	Tools        tools.ToolProvider
	Agents       []Agent
	// WakeWord is removed from the start of each assistant response: models
	// tend to echo it back, e.g. answering with "Hey Jarvis! Sure."
	WakeWord string

	// Status provides the per-request status snapshot that is injected into
	// every LLM request as a synthetic get_status tool call + result and backs
	// the get_status tool. When nil the status prefill is disabled.
	Status StatusProvider

	// StatusPrompt is an instruction about the status prefill, e.g. that the
	// model must not call get_status for time questions because the status is
	// already provided. It is appended to the system prompt of real user
	// requests only once the intro greeting completed: the intro itself gets
	// no prefill, so promising it there would contradict the intro request.
	// It is never appended when no status provider is configured, so the
	// promise can't exist without the prefill it describes.
	StatusPrompt string
}

func (c *Completer) Run(ctx context.Context, requests <-chan ChatCompletionRequest, conv *model.Conversation) (<-chan ResponseChunk, error) {
	ch := make(chan ResponseChunk, 50)
	recorder := &responseRecorder{output: ch, conv: conv, wakeWord: c.WakeWord}

	go func() {
		defer close(ch)

		// Closed once the intro request is done, whether it was generated,
		// interrupted or there was no intro at all. Real user requests append
		// StatusPrompt to the system prompt only after it is closed.
		introDone := make(chan struct{})

		if c.IntroPrompt != "" {
			wg := &sync.WaitGroup{}
			wg.Add(1)

			defer wg.Wait()

			go func() {
				defer wg.Done()

				// The intro runs concurrently to the first real user request, so it uses
				// its own recorder to keep its sentence collection separate.
				// The greeting is streamed to the user but not recorded in the conversation.
				introRecorder := &responseRecorder{output: ch, conv: conv, noRecord: true, wakeWord: c.WakeWord, start: time.Now()}

				introPrompt := fmt.Sprintf("%s\n%s", c.SystemPrompt, c.IntroPrompt)
				// The intro is not a real user request: the "Hi" message is only added to the
				// LLM request (LocalAI 4 requires a user message) but neither it nor the
				// greeting may become part of the conversation history. Otherwise the first
				// real user request would merge into "Hi" whenever the intro response is
				// dropped, e.g. because the user interrupted the greeting before it was recorded.
				introReqNum := conv.RequestCounter()
				introMsg := llms.TextParts(llms.ChatMessageTypeHuman, "Hi")

				// The intro deliberately gets no status prefill: the prefilled
				// get_status result reads as a pending tool result, so the model
				// would answer it (reading out the time) instead of delivering the
				// greeting. The get_status tool is not registered for the intro
				// either: the greeting is not expected to call tools.
				introTransient := TransientMessages{
					Always: []llms.MessageContent{introMsg},
				}

				err := c.LLM.ChatCompletion(ctx, introReqNum, introPrompt, nil, conv, introRecorder, introTransient)
				// The intro request is over (generated or interrupted): real user
				// requests may reference the status prefill from now on, see
				// StatusPrompt. Closed before the end marker so it is reliably
				// closed once the intro's output has been emitted.
				close(introDone)
				if err != nil {
					slog.Error("failed to generate greeting", "err", err)
				}

				introRecorder.Send(ResponseChunk{
					Type:       model.MessageTypeEnd,
					RequestNum: introReqNum,
				})

				// The intro counts as spoken once its audio has been played:
				// this signal trails the intro's audio through the pipeline and
				// is published to the clients when it passes the last sentence's
				// pacing slot, telling them they may interrupt again.
				ch <- ResponseChunk{
					Signal:     model.SignalIntroComplete,
					RequestNum: introReqNum,
				}
			}()
		} else {
			// Nothing to greet with: clients may release interruptions right away
			// and requests may reference the status prefill right away.
			close(introDone)
			ch <- ResponseChunk{
				Signal:     model.SignalIntroComplete,
				RequestNum: conv.RequestCounter(),
			}
		}

		for req := range requests {
			toolDefs, err := c.Tools.Tools(ctx)
			if err != nil {
				slog.Error("failed to load tools", "err", err)

				recorder.Send(ResponseChunk{
					Type:       model.MessageTypeChunk,
					RequestNum: req.RequestNum,
					Text:       fmt.Sprintf("WARNING: cannot access tools: %s", err),
				})
			}

			for _, agent := range c.Agents {
				toolDefs = append(toolDefs, agent.AsTool(req.RequestNum, recorder))
			}

			// Register the get_status tool whenever a status provider is configured.
			// It is not offered to the model (see tools.Unadvertised), it only keeps
			// a model that calls it anyway (a "mimic call") resolving via the real
			// tool instead of hitting the unknown-tool error path.
			if c.Status != nil {
				toolDefs = append(toolDefs, &statusTool{provider: c.Status})
			}

			// Compute the status snapshot once per request. It is injected as the
			// prefill of the first LLM turn and dropped from the reconcile turns that
			// follow a real tool call, see TransientMessages.
			statusPrefill := c.statusPrefill()

			// The status prefill is only promised to the model once the intro
			// completed: the intro request itself gets no prefill, so the
			// instruction must not be part of its system prompt.
			systemPrompt := c.SystemPrompt
			if c.Status != nil && c.StatusPrompt != "" {
				select {
				case <-introDone:
					systemPrompt += "\n" + c.StatusPrompt
				default:
				}
			}

			recorder.start = time.Now()

			err = c.LLM.ChatCompletion(ctx, req.RequestNum, systemPrompt, toolDefs, conv, recorder, TransientMessages{Prefill: statusPrefill})
			if err != nil {
				slog.Error("chat completion failed", "err", err)

				recorder.Send(ResponseChunk{
					Type:       model.MessageTypeChunk,
					RequestNum: req.RequestNum,
					Text:       fmt.Sprintf("ERROR: Failed to generate AI response: %s", err),
				})
			}

			slog.Debug("end of response")

			recorder.Send(ResponseChunk{
				Type:       model.MessageTypeEnd,
				RequestNum: req.RequestNum,
			})

			// Warm up the cache for the compacted state with the same tool defs and
			// system prompt as the real request, otherwise the warmup defeats its own
			// cache. The status prefill is left out: it follows the user request,
			// which the warmup cannot know in advance, so it would never be part of a
			// warmed prefix.
			err = c.Compaction.RunCompaction(ctx, conv, func(ctx context.Context, warmupConv *model.Conversation) error {
				return c.LLM.WarmupChatCompletion(ctx, req.RequestNum, systemPrompt, toolDefs, warmupConv)
			})
			if err != nil {
				slog.Error("conversation compaction failed", "err", err)
			}
		}
	}()

	return ch, nil
}

// statusPrefill computes the status snapshot for a single request and returns
// the synthetic get_status tool call + result pair to inject as transient
// messages. It returns nil when no status provider is configured or the
// provider currently has no status to report. The snapshot is computed once so
// it stays identical across all tool-call round-trips of a request.
func (c *Completer) statusPrefill() []llms.MessageContent {
	if c.Status == nil {
		return nil
	}

	text, ok := c.Status.Status()
	if !ok {
		return nil
	}

	return PrefillMessages(text)
}

// responseRecorder forwards the response chunks to the output channel and records
// the full assistant response in the conversation at the end of each response.
//
// Recording the response here instead of at the playback stage keeps the conversation
// history independent of the audio pipeline: the response becomes part of the
// conversation before the next step of the completion loop (e.g. the conversation
// compaction) reads the conversation state.
//
// Responses of outdated requests are dropped by the conversation, that is responses
// that were interrupted by a new user request are not recorded.
//
// When noRecord is set the response is streamed to the output without being
// recorded in the conversation, e.g. for the intro greeting, which is not a
// regular conversation turn.
type responseRecorder struct {
	output    chan<- ResponseChunk
	conv      *model.Conversation
	noRecord  bool
	collector SentenceCollector
	// wakeWord is stripped from the start of the first sentence of each
	// response, see Send.
	wakeWord       string
	lastRequestNum int64
	firstSentence  bool
	// start is when the current request's completion began, used to log the
	// time to the first emitted sentence. Zero disables that log.
	start time.Time
	// firstLogged tracks whether the first-sentence timing was logged for
	// the current request already.
	firstLogged bool
}

func (r *responseRecorder) Send(chunk ResponseChunk) {
	if chunk.RequestNum != r.lastRequestNum {
		r.lastRequestNum = chunk.RequestNum
		r.firstSentence = true
		r.firstLogged = false
	}

	switch chunk.Type {
	case model.MessageTypeChunk:
		if chunk.UserOnly {
			r.output <- chunk
			return
		}
		fallthrough
	case model.MessageTypeEnd:
		// Collect chunks into sentences
		for sentence := r.collector.Add(chunk); sentence != ""; sentence = r.collector.Next() {
			if r.wakeWord != "" && r.firstSentence {
				// Remove an echoed wake-word prefix (e.g. "Hey Jarvis!") from the
				// start of the response. Only the first sentence is checked: later
				// sentences may mention the wake word legitimately, e.g. the intro
				// explaining how the user can address the assistant.
				sentence = wakeword.Strip(sentence, r.wakeWord, true)
				r.firstSentence = false
			}
			// Strip emoji from complete sentences (not from the raw chunks which
			// may split multi-byte emoji) before recording, so the conversation
			// history stays clean and doesn't prime the model to use emoji, and
			// before forwarding, so the TTS never speaks emoji.
			// The sentence's surrounding whitespace is kept: it is what separates
			// this sentence from the next chunk of the stream.
			sentence = textutil.StripEmojiKeepSpaces(sentence)
			if strings.TrimSpace(sentence) == "" {
				continue
			}
			if r.recordSentence(chunk.RequestNum, sentence) {
				r.output <- ResponseChunk{
					Type:       model.MessageTypeChunk,
					RequestNum: chunk.RequestNum,
					Text:       sentence,
				}
				if !r.firstLogged && !r.start.IsZero() {
					r.firstLogged = true
					slog.Debug("chat: first sentence emitted", "reqNum", chunk.RequestNum,
						"sinceRequestStart", time.Since(r.start))
				}
			}
		}
	}

	if chunk.Type == model.MessageTypeEnd {
		r.output <- chunk
	}
}

// recordSentence records the sentence in the conversation and reports whether it
// should be forwarded to the output. Responses of outdated requests are dropped.
// If noRecord is set the sentence is not recorded but still forwarded as long as
// its request is not outdated.
func (r *responseRecorder) recordSentence(requestNum int64, sentence string) bool {
	if r.noRecord {
		return r.conv.RequestCounter() <= requestNum
	}
	return r.conv.AddAIResponse(requestNum, sentence)
}
