package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/mgoltzsche/ai-assistant-vui/internal/model"
	"github.com/tmc/langchaingo/llms"
	"github.com/tmc/langchaingo/llms/openai"
	"gopkg.in/yaml.v3"
)

// conversationStateDelta is the LLM-facing shape of the conversation state:
// plain strings without timestamps, timestamps are managed in code.
type conversationStateDelta struct {
	Topics []string `json:"topics"`
	Facts  []string `json:"facts"`
	// LastMessage is a rephrased self-contained version of the last AI
	// response. Compaction drops all messages but the last one, so the last
	// response may need to be rephrased to carry the context of the dropped
	// messages. Empty when the LLM did not return one.
	LastMessage string `json:"last_message,omitempty"`
}

// conversationStateJSONFormat is the JSON shape the compaction LLM must
// respond with. Single source of truth for the prompts below.
const conversationStateJSONFormat = `{"topics": ["topic1", "topic2"], "facts": ["fact1", "fact2"], "last_message": "rephrased last AI response"}`

type ConversationCompaction struct {
	LLMConfig

	// Retries is the maximum number of retries after a failed compaction
	// request (request errors as well as unparsable responses).
	// Negative values are treated as 0.
	Retries int

	// Now returns the current time. Defaults to time.Now, override in tests.
	Now func() time.Time

	llm llms.LLM
}

// RunCompaction compacts the conversation and warms up the cache for the
// compacted state, unless a newer user request than reqNum is already pending:
// it would queue behind them while their result is discarded as outdated
// anyway. A newer request arriving mid-flight cancels them through the
// conversation.
func (c *ConversationCompaction) RunCompaction(ctx context.Context, reqNum int64, conv *model.Conversation, warmup func(context.Context, *model.Conversation) error) error {
	if c.llm == nil {
		httpClient := HTTPDoer(c.HTTPClient)
		if c.HTTPClient != nil {
			httpClient = &statusErrorDoer{delegate: c.HTTPClient}
		}
		llm, err := openai.New(
			openai.WithHTTPClient(httpClient),
			openai.WithBaseURL(c.ServerURL),
			openai.WithToken(c.APIKey),
			openai.WithModel(c.Model),
		)
		if err != nil {
			return err
		}

		c.llm = llm
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if !conv.AddCancelFuncIfCurrent(reqNum, cancel) {
		slog.Debug("skipping conversation compaction, a newer request is pending", "reqNum", reqNum)
		return nil
	}

	state := conv.State()

	if len(state.Messages) < 3 {
		return nil // nothing to do
	}

	b, err := yaml.Marshal(state.StructuredConversationState)
	if err != nil {
		return fmt.Errorf("marshal conversation state: %w", err)
	}

	systemPrompt := fmt.Sprintf("Extract the topics and facts the chat history actively discusses. Never copy entries from the existing state below unless the chat history discusses them.\nReuse the exact wording of an existing entry when referring to the same topic or fact.\nThe chat history will be replaced by the extracted state, keeping only the last AI response. Also return \"last_message\": the last AI response rephrased so it is understandable without the dropped messages, resolving references like \"it\" or \"that\", keeping its meaning, language and tone. Return it unchanged if it is already self-contained. Keep it brief.\nExisting state:\n%s\nRespond with a single JSON object of the form %s and nothing else.", string(b), conversationStateJSONFormat)

	msgs := append(
		[]llms.MessageContent{llms.TextParts(llms.ChatMessageTypeSystem, systemPrompt)},
		state.Messages...,
	)
	// Repeat the output instruction as a final user message after the history:
	// the history ends with an AI message, so without a grammar-enforced response
	// format small models tend to continue the conversation (re-answering the
	// last user question) instead of extracting the state when the instruction
	// only appears in the system prompt.
	msgs = append(msgs, llms.TextParts(llms.ChatMessageTypeHuman,
		"Summarize the chat history above as a single JSON object of the form "+conversationStateJSONFormat+". Output JSON only."))

	retries := c.Retries
	if retries < 0 {
		retries = 0
	}
	var newStateDelta conversationStateDelta
	for attempt := 1; ; attempt++ {
		newStateDelta, err = c.requestStateDelta(ctx, msgs)
		if err == nil {
			break
		}
		if ctx.Err() != nil || attempt > retries {
			return fmt.Errorf("conversation compaction failed after %d retries: %w", attempt-1, err)
		}
		slog.Warn("conversation compaction request failed, retrying", "attempt", attempt, "retries", retries, "error", err)
	}

	now := time.Now()
	if c.Now != nil {
		now = c.Now()
	}

	state.Topics.Prune(now)
	state.StructuredConversationState = mergeState(state.StructuredConversationState, newStateDelta, now)
	// TODO: persist extracted facts into long-term memory (move old state entries into long-term memory)
	// TODO: remove old facts and topics from state

	// Remove all messages but the last one (AI message).
	// This is to be able to correlate the user response, in case the AI asked a question.
	offset := len(state.Messages)
	if offset > 0 {
		offset -= 1
	}
	state.Messages = state.Messages[offset:]
	// The dropped messages are gone, so replace the retained AI message with the
	// rephrased self-contained version from the compaction response, if any.
	replaceLastAIMessage(state.Messages, newStateDelta.LastMessage)

	// Create a new warmup conversation from scratch in order to warm up the cache for the compacted state.
	warmupConv := model.NewConversation(state.RequestNum, 0, model.ToolResultLimits{}) // The topic fade duration is carried by the state.
	warmupConv.SetState(state)
	err = warmup(ctx, warmupConv)
	if err != nil {
		return fmt.Errorf("warmup: %w", err)
	}

	conv.SetState(state)

	return nil
}

// requestStateDelta requests the conversation state delta from the LLM once.
// The expected JSON shape is requested via the prompt only and parsed
// tolerantly by parseStateDelta: grammar-constrained response formats
// (json_schema/json_object) fail sampler initialization on some backends
// (LocalAI/llama.cpp) when the chat template's generation prompt is
// prefilled into the grammar.
// Thinking is disabled to keep the response short and reduce the chance of
// stray braces in reasoning text confusing the parser.
func (c *ConversationCompaction) requestStateDelta(ctx context.Context, msgs []llms.MessageContent) (conversationStateDelta, error) {
	resp, err := c.llm.GenerateContent(ctx, msgs,
		llms.WithMetadata(map[string]any{
			"enable_thinking": "false",
		}))
	if err != nil {
		return conversationStateDelta{}, fmt.Errorf("conversation compaction: %w", err)
	}

	if len(resp.Choices) == 0 {
		return conversationStateDelta{}, errors.New("llm did not return any response")
	}

	if strings.TrimSpace(resp.Choices[0].Content) == "" {
		return conversationStateDelta{}, errors.New("llm returned empty response")
	}

	delta, err := parseStateDelta(resp.Choices[0].Content)
	if err != nil {
		slog.Debug("unexpected conversation compaction request response", "response", resp.Choices[0].Content)
		return conversationStateDelta{}, fmt.Errorf("parse llm response into conversation state: %w", err)
	}
	return delta, nil
}

// parseStateDelta extracts the conversation state from the LLM response.
// Some LLMs stream a plain-text answer before the JSON object even when a
// JSON response format is requested, so the JSON object is searched for
// instead of assuming the content is pure JSON.
func parseStateDelta(content string) (conversationStateDelta, error) {
	for i, c := range content {
		if c != '{' {
			continue
		}
		// Decode one JSON value starting at the opening brace,
		// ignoring any text that follows it.
		var delta struct {
			Topics      *[]string `json:"topics"`
			Facts       *[]string `json:"facts"`
			LastMessage *string   `json:"last_message"`
		}
		err := json.NewDecoder(strings.NewReader(content[i:])).Decode(&delta)
		if err != nil {
			continue
		}
		if delta.Topics == nil && delta.Facts == nil && delta.LastMessage == nil {
			continue // not the state object, look for the next one
		}
		result := conversationStateDelta{}
		if delta.Topics != nil {
			result.Topics = *delta.Topics
		}
		if delta.Facts != nil {
			result.Facts = *delta.Facts
		}
		if delta.LastMessage != nil {
			result.LastMessage = strings.TrimSpace(*delta.LastMessage)
		}
		return result, nil
	}
	return conversationStateDelta{}, errors.New("no conversation state JSON object found in llm response")
}

// replaceLastAIMessage replaces the text of the trailing AI message with the
// rephrased self-contained version returned by the compaction LLM, so the
// compacted history stays understandable without the dropped messages.
// It is a no-op when no rephrased message was returned or the last message is
// not a plain-text AI message.
func replaceLastAIMessage(msgs []llms.MessageContent, text string) {
	if text == "" || len(msgs) == 0 {
		return
	}
	last := &msgs[len(msgs)-1]
	if last.Role != llms.ChatMessageTypeAI {
		return
	}
	for _, part := range last.Parts {
		if _, ok := part.(llms.TextContent); !ok {
			return // keep messages containing tool calls unchanged
		}
	}
	last.Parts = []llms.ContentPart{llms.TextPart(text)}
}

func mergeState(s model.StructuredConversationState, d conversationStateDelta, now time.Time) model.StructuredConversationState {
	s.Topics.Merge(d.Topics, now)
	return model.StructuredConversationState{
		Topics: s.Topics,
		Facts:  mergeStrings(s.Facts, d.Facts),
	}
}

func mergeStrings(l1, l2 []string) []string {
	m := make(map[string]struct{}, len(l1)+len(l2))
	result := make([]string, 0, len(l1)+len(l2))
	for _, list := range [][]string{l1, l2} {
		for _, item := range list {
			if _, seen := m[item]; seen {
				continue
			}
			m[item] = struct{}{}
			result = append(result, item)
		}
	}
	return result
}
