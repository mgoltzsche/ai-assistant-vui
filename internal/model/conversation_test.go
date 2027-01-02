package model

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tmc/langchaingo/llms"
)

func TestTruncateMiddle(t *testing.T) {
	t.Run("short strings are kept", func(t *testing.T) {
		assert.Equal(t, "hello", TruncateMiddle("hello", 10))
	})

	t.Run("head and tail are kept", func(t *testing.T) {
		result := TruncateMiddle(strings.Repeat("a", 100)+strings.Repeat("b", 100), 60)

		assert.LessOrEqual(t, len([]rune(result)), 60)
		assert.Contains(t, result, "truncated")
		assert.True(t, strings.HasPrefix(result, "aaaa"))
		assert.True(t, strings.HasSuffix(result, "bbbb"))
	})

	t.Run("splits at rune boundaries", func(t *testing.T) {
		result := TruncateMiddle(strings.Repeat("ä😀", 100), 50)

		assert.LessOrEqual(t, len([]rune(result)), 50)
		assert.True(t, strings.HasSuffix(result, "😀"))
	})

	t.Run("hard cut when maxChars is too small for the marker", func(t *testing.T) {
		result := TruncateMiddle(strings.Repeat("a", 100), 5)

		assert.Equal(t, "aaaaa", result)
	})
}

func TestAddToolCallResponseTruncates(t *testing.T) {
	conv := NewConversation(1, 0, ToolResultLimits{MaxChars: 100})
	reqNum := conv.AddUserRequest(llms.TextPart("hi"))

	conv.AddToolCallResponse(reqNum, llms.ToolCall{
		ID:           "call-1",
		Type:         "function",
		FunctionCall: &llms.FunctionCall{Name: "read_file", Arguments: "{}"},
	}, strings.Repeat("x", 500))

	msgs := conv.State().Messages
	require.Len(t, msgs, 3)
	resp, ok := msgs[2].Parts[0].(llms.ToolCallResponse)
	require.True(t, ok)
	assert.LessOrEqual(t, len(resp.Content), 100)
	assert.Contains(t, resp.Content, "truncated")
}

func TestAddToolCallResponseStripsEmoji(t *testing.T) {
	conv := NewConversation(1, 0, ToolResultLimits{})
	reqNum := conv.AddUserRequest(llms.TextPart("hi"))

	conv.AddToolCallResponse(reqNum, llms.ToolCall{
		ID:           "call-1",
		Type:         "function",
		FunctionCall: &llms.FunctionCall{Name: "weather", Arguments: "{}"},
	}, "  Berlin: ☀️ +24°C\n  humidity 40%")

	msgs := conv.State().Messages
	require.Len(t, msgs, 3)
	resp, ok := msgs[2].Parts[0].(llms.ToolCallResponse)
	require.True(t, ok)
	assert.Equal(t, "  Berlin:  +24°C\n  humidity 40%", resp.Content,
		"emoji should be removed while the whitespace formatting is kept")
}

func TestToolResultTotalBudget(t *testing.T) {
	conv := NewConversation(1, 0, ToolResultLimits{MaxTotalChars: 500})
	reqNum := conv.AddUserRequest(llms.TextPart("hi"))
	call := func(id string) llms.ToolCall {
		return llms.ToolCall{ID: id, Type: "function", FunctionCall: &llms.FunctionCall{Name: "t", Arguments: "{}"}}
	}

	conv.AddToolCallResponse(reqNum, call("call-1"), strings.Repeat("a", 300))
	conv.AddToolCallResponse(reqNum, call("call-2"), strings.Repeat("b", 300))
	conv.AddToolCallResponse(reqNum, call("call-3"), strings.Repeat("c", 300))

	var contents []string
	for _, msg := range conv.State().Messages {
		if msg.Role != llms.ChatMessageTypeTool {
			continue
		}
		resp, ok := msg.Parts[0].(llms.ToolCallResponse)
		require.True(t, ok)
		contents = append(contents, resp.Content)
	}
	require.Len(t, contents, 3)

	// The newest result fits the budget as-is, older ones get squeezed out.
	assert.Equal(t, strings.Repeat("c", 300), contents[2])
	assert.Equal(t, "[truncated]", contents[0])
	assert.Equal(t, "[truncated]", contents[1])
}

func TestAddCancelFuncIfCurrent(t *testing.T) {
	t.Run("registers for the current request", func(t *testing.T) {
		conv := NewConversation(0, 0, ToolResultLimits{})
		reqNum := conv.AddUserRequest(llms.TextPart("hi"))
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		require.True(t, conv.AddCancelFuncIfCurrent(reqNum, cancel))

		conv.AddUserRequest(llms.TextPart("next")) // interrupts the ongoing operation

		select {
		case <-ctx.Done():
		default:
			t.Fatal("the newer request should have cancelled the registered context")
		}
	})

	t.Run("rejects an outdated request", func(t *testing.T) {
		conv := NewConversation(0, 0, ToolResultLimits{})
		reqNum := conv.AddUserRequest(llms.TextPart("hi"))
		conv.AddUserRequest(llms.TextPart("next")) // a newer request arrived first
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		assert.False(t, conv.AddCancelFuncIfCurrent(reqNum, cancel))
		assert.NoError(t, ctx.Err(), "a rejected context must not be registered, hence not cancelled")
	})
}

func TestTrimMessages(t *testing.T) {
	conv := NewConversation(1, 0, ToolResultLimits{})
	reqNum := conv.AddUserRequest(llms.TextPart("hi"))
	conv.AddAIResponse(reqNum, "hello")
	reqNum = conv.AddUserRequest(llms.TextPart("again"))
	conv.AddAIResponse(reqNum, "bye")

	assert.False(t, conv.TrimMessages(4))
	require.True(t, conv.TrimMessages(2))
	msgs := conv.State().Messages
	require.Len(t, msgs, 2)
	assert.Equal(t, llms.ChatMessageTypeHuman, msgs[0].Role)
	assert.Equal(t, llms.ChatMessageTypeAI, msgs[1].Role)
}

func TestTrimMessagesDropsOrphanedToolResponses(t *testing.T) {
	conv := NewConversation(1, 0, ToolResultLimits{})
	reqNum := conv.AddUserRequest(llms.TextPart("hi"))
	conv.AddToolCallResponse(reqNum, llms.ToolCall{
		ID:           "call-1",
		Type:         "function",
		FunctionCall: &llms.FunctionCall{Name: "t", Arguments: "{}"},
	}, "result")
	conv.AddAIResponse(reqNum, "done")

	require.True(t, conv.TrimMessages(2)) // would keep [tool-response, ai]
	msgs := conv.State().Messages
	require.Len(t, msgs, 1) // leading orphaned tool response dropped
	assert.Equal(t, llms.ChatMessageTypeAI, msgs[0].Role)
}

func TestAddMessageSameRoleJoinsWithSeparator(t *testing.T) {
	// Two consecutive human requests, e.g. when the AI response was lost:
	// they merge into one message, the parts must not run together.
	conv := NewConversation(1, 0, ToolResultLimits{})
	conv.AddUserRequest(llms.TextPart("first question"))
	conv.AddUserRequest(llms.TextPart("second question"))

	msgs := conv.State().Messages
	require.Len(t, msgs, 1)
	assert.Equal(t, "first question second question", formatMessageParts(msgs[0].Parts))

	// No extra whitespace when the parts are already separated.
	conv = NewConversation(1, 0, ToolResultLimits{})
	reqNum := conv.AddUserRequest(llms.TextPart("hi"))
	conv.AddAIResponse(reqNum, "hello")
	conv.AddAIResponse(reqNum, " later")

	msgs = conv.State().Messages
	require.Len(t, msgs, 2)
	assert.Equal(t, "hello later", formatMessageParts(msgs[1].Parts))
}

func TestConversationMessagesPrunesFadedTopics(t *testing.T) {
	now := time.Now()
	topics := NewFadingTopics(time.Hour)
	topics.Merge([]string{"fresh-topic"}, now.Add(-time.Minute))
	topics.Merge([]string{"stale-topic"}, now.Add(-2*time.Hour))
	conv := NewConversation(1, time.Hour, ToolResultLimits{})
	conv.SetState(ConversationState{
		RequestNum: 1,
		StructuredConversationState: StructuredConversationState{
			Topics: topics,
		},
	})

	msgs := conv.Messages("system prompt")
	require.NotEmpty(t, msgs)
	systemMsg := FormatMessage(msgs[0])

	assert.Contains(t, systemMsg, "fresh-topic")
	assert.NotContains(t, systemMsg, "stale-topic")
	assert.NotContains(t, systemMsg, "lastSeen")

	// Pruned topics stay out of the state.
	state := conv.State()
	require.Len(t, state.Topics.Topics(), 1)
	assert.Equal(t, "fresh-topic", state.Topics.Topics()[0].Text)
}

func TestStateStampsRequestNum(t *testing.T) {
	conv := NewConversation(1, 0, ToolResultLimits{})
	assert.Equal(t, int64(1), conv.State().RequestNum)

	reqNum := conv.AddUserRequest(llms.TextPart("hi"))
	conv.AddAIResponse(reqNum, "hello")

	state := conv.State()
	assert.Equal(t, conv.RequestCounter(), state.RequestNum,
		"the snapshot must be stamped with the current request counter")
}

func TestSetStateRejectsStaleState(t *testing.T) {
	conv := NewConversation(1, 0, ToolResultLimits{})
	reqNum := conv.AddUserRequest(llms.TextPart("hi"))
	conv.AddAIResponse(reqNum, "hello")

	// Simulate a compaction that snapshots the state, then a new user request
	// arriving while the compaction LLM call is still running.
	snapshot := conv.State()
	conv.AddUserRequest(llms.TextPart("next question"))

	// The compaction finishes and tries to commit its (now stale) snapshot,
	// trimmed down to the last message.
	snapshot.Messages = snapshot.Messages[len(snapshot.Messages)-1:]
	conv.SetState(snapshot)

	msgs := conv.State().Messages
	require.Len(t, msgs, 3, "a stale state must not overwrite messages added after the snapshot")
	assert.Equal(t, llms.ChatMessageTypeHuman, msgs[2].Role)
	assert.Equal(t, "next question", formatMessageParts(msgs[2].Parts))
}

func TestSetStateAcceptsCurrentState(t *testing.T) {
	conv := NewConversation(1, 0, ToolResultLimits{})
	reqNum := conv.AddUserRequest(llms.TextPart("hi"))
	conv.AddAIResponse(reqNum, "hello")

	state := conv.State()
	// Simulate compaction keeping only the last message.
	state.Messages = state.Messages[len(state.Messages)-1:]

	conv.SetState(state)

	msgs := conv.State().Messages
	require.Len(t, msgs, 1, "an up-to-date state must be committed")
	assert.Equal(t, llms.ChatMessageTypeAI, msgs[0].Role)
}

func TestStateCopiesMessages(t *testing.T) {
	conv := NewConversation(1, 0, ToolResultLimits{})
	reqNum := conv.AddUserRequest(llms.TextPart("hi"))
	conv.AddAIResponse(reqNum, "hello")

	snapshot := conv.State()

	// A same-role merge mutates the last message of the live history in place,
	// it must not be visible in the snapshot.
	conv.AddAIResponse(reqNum, " later")
	require.Len(t, snapshot.Messages, 2)
	assert.Len(t, snapshot.Messages[1].Parts, 1,
		"the snapshot must not share the live message slice's backing array")

	// Appending new messages to the live conversation must not be visible in the snapshot.
	conv.AddUserRequest(llms.TextPart("next question"))
	assert.Len(t, snapshot.Messages, 2, "the snapshot must not see messages added after it was taken")

	// Appending to the snapshot must not affect the live conversation either.
	snapshot.Messages = append(snapshot.Messages, llms.TextParts(llms.ChatMessageTypeAI, "injected"))
	assert.Len(t, conv.State().Messages, 3)
}

func TestSetStateCopiesMessages(t *testing.T) {
	conv := NewConversation(1, 0, ToolResultLimits{})

	// A state slice with spare capacity, like a compaction snapshot resliced from a larger slice.
	msgs := make([]llms.MessageContent, 0, 4)
	msgs = append(msgs, llms.TextParts(llms.ChatMessageTypeHuman, "hi"))
	conv.SetState(ConversationState{RequestNum: 1, Messages: msgs})

	// The conversation records a response through the committed state...
	conv.AddAIResponse(1, "hello")
	// ...while the caller keeps appending to its own slice afterwards.
	msgs = append(msgs, llms.TextParts(llms.ChatMessageTypeAI, "injected"))

	stateMsgs := conv.State().Messages
	require.Len(t, stateMsgs, 2)
	assert.Equal(t, "hello", formatMessageParts(stateMsgs[1].Parts),
		"appends to the committed state must not leak into the conversation")
}

func TestStateConcurrentWithAppends(t *testing.T) {
	// Run with -race: reading a snapshot while the conversation is appended to
	// must not touch a shared backing array.
	conv := NewConversation(1, 0, ToolResultLimits{})
	reqNum := conv.AddUserRequest(llms.TextPart("hi"))
	conv.AddAIResponse(reqNum, "hello")

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 200; i++ {
			for _, msg := range conv.State().Messages {
				_ = FormatMessage(msg)
			}
		}
	}()

	for i := 0; i < 200; i++ {
		reqNum := conv.AddUserRequest(llms.TextPart("question"))
		conv.AddAIResponse(reqNum, "answer")
		// A same-role merge mutates the last message of the shared array in place.
		conv.AddAIResponse(reqNum, " follow-up")
	}
	<-done
}
