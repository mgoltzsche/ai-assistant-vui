package chat

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mgoltzsche/ai-assistant-vui/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tmc/langchaingo/llms"
)

func TestMergeState(t *testing.T) {
	old := time.Date(2026, 10, 31, 11, 0, 0, 0, time.UTC)
	now := old.Add(time.Hour)
	topics := model.NewFadingTopics(0)
	topics.Merge([]string{"Gardening"}, old)
	state := model.StructuredConversationState{
		Topics: topics,
		Facts:  []string{"user lives in Berlin"},
	}
	delta := conversationStateDelta{
		Topics: []string{"Gardening", "Sailing"},
		Facts:  []string{"user lives in Berlin", "user owns a boat"},
	}

	merged := mergeState(state, delta, now)

	assert.Equal(t, []model.Topic{
		{Text: "Gardening", LastSeen: now},
		{Text: "Sailing", LastSeen: now},
	}, merged.Topics.Topics())
	assert.Equal(t, []string{"user lives in Berlin", "user owns a boat"}, merged.Facts)
}

func TestMergeStrings(t *testing.T) {
	merged := mergeStrings([]string{"a", "b", "a"}, []string{"b", "c"})

	assert.Equal(t, []string{"a", "b", "c"}, merged)
}

func TestParseStateDelta(t *testing.T) {
	tests := []struct {
		name     string
		content  string
		expected conversationStateDelta
		errMsg   string
	}{
		{
			name:    "pure JSON",
			content: `{"topics": ["Germany"], "facts": ["user lives in Berlin"]}`,
			expected: conversationStateDelta{
				Topics: []string{"Germany"},
				Facts:  []string{"user lives in Berlin"},
			},
		},
		{
			name:    "plain text before JSON",
			content: "Why don't skeletons fight each other?  \n{ \"facts\": [\"Why don't skeletons fight each other? They don't have the guts.\"] , \"topics\": [\"Germany\", \"Capital cities\"] }",
			expected: conversationStateDelta{
				Topics: []string{"Germany", "Capital cities"},
				Facts:  []string{"Why don't skeletons fight each other? They don't have the guts."},
			},
		},
		{
			name:    "text after JSON",
			content: `{"topics": ["Sailing"]} hope that helps!`,
			expected: conversationStateDelta{
				Topics: []string{"Sailing"},
			},
		},
		{
			name:    "braces in leading text",
			content: `I like {braces} in text. {"facts": ["a"]}`,
			expected: conversationStateDelta{
				Facts: []string{"a"},
			},
		},
		{
			name:    "empty arrays",
			content: `{"topics": [], "facts": []}`,
			expected: conversationStateDelta{
				Topics: []string{},
				Facts:  []string{},
			},
		},
		{
			name:    "with last_message",
			content: `{"topics": ["Germany"], "facts": [], "last_message": "The capital of Germany is Berlin."}`,
			expected: conversationStateDelta{
				Topics:      []string{"Germany"},
				Facts:       []string{},
				LastMessage: "The capital of Germany is Berlin.",
			},
		},
		{
			name:    "last_message only",
			content: `{"last_message": "Sure, here is the recipe for the cake you asked about."}`,
			expected: conversationStateDelta{
				LastMessage: "Sure, here is the recipe for the cake you asked about.",
			},
		},
		{
			name:    "last_message with escaped newlines",
			content: `{"last_message": "line one\nline two"}`,
			expected: conversationStateDelta{
				LastMessage: "line one\nline two",
			},
		},
		{
			name:    "whitespace-only last_message",
			content: `{"topics": [], "last_message": "   "}`,
			expected: conversationStateDelta{
				Topics: []string{},
			},
		},
		{
			name:    "no JSON",
			content: "no JSON here",
			errMsg:  "no conversation state JSON object found",
		},
		{
			name:    "JSON without state fields",
			content: `{"joke": "They don't have the guts."}`,
			errMsg:  "no conversation state JSON object found",
		},
		{
			name:    "truncated JSON",
			content: `{"topics": ["Germany"`,
			errMsg:  "no conversation state JSON object found",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			delta, err := parseStateDelta(tt.content)
			if tt.errMsg != "" {
				require.ErrorContains(t, err, tt.errMsg)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.expected, delta)
		})
	}
}

// fakeCompactionLLM returns the configured responses in order, repeating the
// last one when they are exhausted.
type fakeCompactionLLM struct {
	responses []string
	calls     int
}

func (f *fakeCompactionLLM) GenerateContent(context.Context, []llms.MessageContent, ...llms.CallOption) (*llms.ContentResponse, error) {
	i := f.calls
	if i >= len(f.responses) {
		i = len(f.responses) - 1
	}
	f.calls++
	return &llms.ContentResponse{Choices: []*llms.ContentChoice{{Content: f.responses[i]}}}, nil
}

func (f *fakeCompactionLLM) Call(context.Context, string, ...llms.CallOption) (string, error) {
	return "", errors.New("not implemented")
}

func newCompactionTestConversation() *model.Conversation {
	conv := model.NewConversation(0, 0, model.ToolResultLimits{})
	reqNum := conv.AddUserRequest(llms.TextContent{Text: "What is the capital of Germany?"})
	conv.AddAIResponse(reqNum, "The capital of Germany is Berlin.")
	reqNum = conv.AddUserRequest(llms.TextContent{Text: "Tell me more about it."})
	conv.AddAIResponse(reqNum, "Berlin is the capital and largest city of Germany.")
	return conv
}

// TestRunCompactionSkipsOutdatedRequest verifies that compaction and warmup
// are skipped when a newer user request is already pending.
func TestRunCompactionSkipsOutdatedRequest(t *testing.T) {
	llm := &fakeCompactionLLM{responses: []string{`{"topics": ["Germany"]}`}}
	c := &ConversationCompaction{llm: llm}
	conv := newCompactionTestConversation()
	reqNum := conv.RequestCounter()
	conv.AddUserRequest(llms.TextContent{Text: "And what about France?"}) // A newer request is pending.

	warmupCalls := 0
	err := c.RunCompaction(context.Background(), reqNum, conv, func(context.Context, *model.Conversation) error {
		warmupCalls++
		return nil
	})

	require.NoError(t, err)
	assert.Zero(t, llm.calls, "the compaction request must not be sent for an outdated request")
	assert.Zero(t, warmupCalls, "the warmup must not run for an outdated request")
}

func TestRunCompactionRetries(t *testing.T) {
	noWarmup := func(context.Context, *model.Conversation) error { return nil }

	t.Run("retries until the LLM returns parsable JSON", func(t *testing.T) {
		llm := &fakeCompactionLLM{responses: []string{
			"The capital of Germany is Berlin.", // continues the conversation instead of extracting state
			`{"topics": ["Germany"], "facts": ["user lives in Berlin"]}`,
		}}
		c := &ConversationCompaction{Retries: 2, llm: llm}
		conv := newCompactionTestConversation()

		err := c.RunCompaction(context.Background(), conv.RequestCounter(), conv, noWarmup)

		require.NoError(t, err)
		assert.Equal(t, 2, llm.calls)
		assert.Equal(t, []string{"user lives in Berlin"}, conv.State().Facts)
	})

	t.Run("gives up after the configured number of retries", func(t *testing.T) {
		llm := &fakeCompactionLLM{responses: []string{"no JSON here"}}
		c := &ConversationCompaction{Retries: 1, llm: llm}
		conv := newCompactionTestConversation()

		err := c.RunCompaction(context.Background(), conv.RequestCounter(), conv, noWarmup)

		require.ErrorContains(t, err, "failed after 1 retries")
		require.ErrorContains(t, err, "no conversation state JSON object found")
		assert.Equal(t, 2, llm.calls, "expected initial attempt plus one retry")
	})

	t.Run("retries disabled", func(t *testing.T) {
		llm := &fakeCompactionLLM{responses: []string{"no JSON here"}}
		c := &ConversationCompaction{Retries: 0, llm: llm}
		conv := newCompactionTestConversation()

		err := c.RunCompaction(context.Background(), conv.RequestCounter(), conv, noWarmup)

		require.ErrorContains(t, err, "failed after 0 retries")
		assert.Equal(t, 1, llm.calls)
	})
}

func TestRunCompactionRephrasesLastMessage(t *testing.T) {
	noWarmup := func(context.Context, *model.Conversation) error { return nil }

	t.Run("replaces the retained AI message with the rephrased version", func(t *testing.T) {
		llm := &fakeCompactionLLM{responses: []string{
			`{"topics": ["Germany"], "facts": [], "last_message": "Berlin is the capital and largest city of Germany. It has about 3.7 million inhabitants."}`,
		}}
		c := &ConversationCompaction{llm: llm}
		conv := newCompactionTestConversation()

		err := c.RunCompaction(context.Background(), conv.RequestCounter(), conv, noWarmup)

		require.NoError(t, err)
		msgs := conv.State().Messages
		require.Len(t, msgs, 1)
		assert.Equal(t, llms.ChatMessageTypeAI, msgs[0].Role)
		assert.Equal(t, "Berlin is the capital and largest city of Germany. It has about 3.7 million inhabitants.",
			model.FormatMessage(msgs[0])[len("AI: "):])
	})

	t.Run("keeps the original message when no rephrased version is returned", func(t *testing.T) {
		llm := &fakeCompactionLLM{responses: []string{
			`{"topics": ["Germany"], "facts": []}`,
		}}
		c := &ConversationCompaction{llm: llm}
		conv := newCompactionTestConversation()

		err := c.RunCompaction(context.Background(), conv.RequestCounter(), conv, noWarmup)

		require.NoError(t, err)
		msgs := conv.State().Messages
		require.Len(t, msgs, 1)
		assert.Equal(t, "Berlin is the capital and largest city of Germany.",
			model.FormatMessage(msgs[0])[len("AI: "):])
	})
}

func TestReplaceLastAIMessage(t *testing.T) {
	aiMsg := func(parts ...llms.ContentPart) llms.MessageContent {
		return llms.MessageContent{Role: llms.ChatMessageTypeAI, Parts: parts}
	}

	t.Run("replaces the text parts of the last AI message", func(t *testing.T) {
		msgs := []llms.MessageContent{
			llms.TextParts(llms.ChatMessageTypeHuman, "tell me more"),
			aiMsg(llms.TextPart("Sure. "), llms.TextPart("It is big.")),
		}

		replaceLastAIMessage(msgs, "Berlin is big.")

		require.Len(t, msgs[1].Parts, 1)
		assert.Equal(t, "Berlin is big.", msgs[1].Parts[0].(llms.TextContent).Text)
	})

	t.Run("no-op without rephrased text", func(t *testing.T) {
		msgs := []llms.MessageContent{aiMsg(llms.TextPart("original"))}

		replaceLastAIMessage(msgs, "")

		assert.Equal(t, "original", msgs[0].Parts[0].(llms.TextContent).Text)
	})

	t.Run("no-op when the last message is not from the AI", func(t *testing.T) {
		msgs := []llms.MessageContent{
			aiMsg(llms.TextPart("original")),
			llms.TextParts(llms.ChatMessageTypeHuman, "user reply"),
		}

		replaceLastAIMessage(msgs, "rephrased")

		assert.Equal(t, "original", msgs[0].Parts[0].(llms.TextContent).Text)
		assert.Equal(t, "user reply", msgs[1].Parts[0].(llms.TextContent).Text)
	})

	t.Run("no-op when the last AI message contains a tool call", func(t *testing.T) {
		call := llms.ToolCall{
			Type:         "function",
			ID:           "call-1",
			FunctionCall: &llms.FunctionCall{Name: "some_tool", Arguments: "{}"},
		}
		msgs := []llms.MessageContent{aiMsg(llms.TextPart("let me check"), call)}

		replaceLastAIMessage(msgs, "rephrased")

		require.Len(t, msgs[0].Parts, 2)
		assert.Equal(t, "let me check", msgs[0].Parts[0].(llms.TextContent).Text)
	})
}
