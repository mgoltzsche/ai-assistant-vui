package chat

import (
	"context"
	"fmt"
	"log/slog"
	"sync"

	"github.com/mgoltzsche/ai-assistant-vui/internal/model"
	"github.com/mgoltzsche/ai-assistant-vui/internal/tools"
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
}

func (c *Completer) Run(ctx context.Context, requests <-chan ChatCompletionRequest, conv *model.Conversation) (<-chan ResponseChunk, error) {
	ch := make(chan ResponseChunk, 50)
	recorder := &responseRecorder{output: ch, conv: conv}

	go func() {
		defer close(ch)

		if c.IntroPrompt != "" {
			wg := &sync.WaitGroup{}
			wg.Add(1)

			defer wg.Wait()

			go func() {
				defer wg.Done()

				introPrompt := fmt.Sprintf("%s\n%s", c.SystemPrompt, c.IntroPrompt)
				introReqNum := conv.AddUserRequest(llms.TextPart("Hi")) // LocalAI 4 requires user message

				err := c.LLM.ChatCompletion(ctx, introReqNum, introPrompt, nil, conv, recorder)
				if err != nil {
					slog.Error("failed to generate greeting", "err", err)
				}

				recorder.Send(ResponseChunk{
					Type:       model.MessageTypeEnd,
					RequestNum: introReqNum,
				})
			}()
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

			err = c.LLM.ChatCompletion(ctx, req.RequestNum, c.SystemPrompt, toolDefs, conv, recorder)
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

			err = c.Compaction.RunCompaction(ctx, conv, func(ctx context.Context, warmupConv *model.Conversation) error {
				return c.LLM.WarmupChatCompletion(ctx, req.RequestNum, c.SystemPrompt, toolDefs, warmupConv)
			})
			if err != nil {
				slog.Error("conversation compaction failed", "err", err)
			}
		}
	}()

	return ch, nil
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
type responseRecorder struct {
	output    chan<- ResponseChunk
	conv      *model.Conversation
	collector SentenceCollector
}

func (r *responseRecorder) Send(chunk ResponseChunk) {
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
			if r.conv.AddAIResponse(chunk.RequestNum, sentence) {
				r.output <- ResponseChunk{
					Type:       model.MessageTypeChunk,
					RequestNum: chunk.RequestNum,
					Text:       sentence,
				}
			}
		}
	}

	if chunk.Type == model.MessageTypeEnd {
		r.output <- chunk
	}
}
