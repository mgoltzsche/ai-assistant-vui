package chat

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mgoltzsche/ai-assistant-vui/internal/model"
	"github.com/mgoltzsche/ai-assistant-vui/internal/tools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tmc/langchaingo/llms"
)

// sseToolCallsStream builds a streaming completion that carries answer text
// followed by any number of tool calls, the way providers stream them.
func sseToolCallsStream(text string, calls ...[2]string) *http.Response {
	var body strings.Builder
	write := func(delta map[string]any) {
		b, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"delta": delta}}})
		body.WriteString("data: " + string(b) + "\n\n")
	}

	if text != "" {
		write(map[string]any{"content": text})
	}
	for i, call := range calls {
		write(map[string]any{"tool_calls": []map[string]any{{
			"index": i, "id": "call-" + call[0], "type": "function",
			"function": map[string]string{"name": call[0], "arguments": call[1]},
		}}})
	}
	body.WriteString("data: [DONE]\n\n")

	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(body.String())),
	}
}

// delegatingTool answers on behalf of the assistant, like a toolified agent does.
type delegatingTool struct {
	name  string
	calls int32
}

func (t *delegatingTool) Definition() llms.FunctionDefinition {
	return llms.FunctionDefinition{Name: t.name, Description: "answers using another agent"}
}

func (t *delegatingTool) Call(context.Context, string) (string, error) {
	atomic.AddInt32(&t.calls, 1)
	return "", &ResponseDelegated{errors.New("response delegated")}
}

// TestDelegatingToolEndsTheTurn covers the early return in the tool-call loop:
// a toolified agent that answered the user directly ends the request, so no
// further completion is requested.
func TestDelegatingToolEndsTheTurn(t *testing.T) {
	agent := &delegatingTool{name: "research_agent"}
	var attempts int32
	llm := &LLM{LLMConfig: LLMConfig{
		ServerURL: "http://localhost:1",
		APIKey:    "test",
		HTTPClient: doerFunc(func(*http.Request) (*http.Response, error) {
			atomic.AddInt32(&attempts, 1)
			return sseToolCallsStream("", [2]string{"research_agent", `{"prompt": "research Trump"}`}), nil
		}),
	}, MaxTurns: 5}
	conv := model.NewConversation(1, 0, model.ToolResultLimits{})
	reqNum := conv.AddUserRequest(llms.TextPart("research Trump"))
	ch := make(chan ResponseChunk, 64)

	err := llm.ChatCompletion(context.Background(), reqNum, "sys", []tools.Tool{agent}, conv, ResponseChan(ch), TransientMessages{})
	require.NoError(t, err)

	assert.Equal(t, int32(1), atomic.LoadInt32(&agent.calls))
	assert.Equal(t, int32(1), atomic.LoadInt32(&attempts), "the delegated agent answered, so no follow-up completion is requested")
}

// TestStrayAnswerCallIsTreatedAsAnUnknownTool documents the fallback for
// providers that inject an "answer" call on their own, which is why a built-in
// answer tool used to be registered: such a call must not fail the request.
// It resolves as an unknown tool, the model gets the error as tool result and
// answers with plain text in the next turn.
func TestStrayAnswerCallIsTreatedAsAnUnknownTool(t *testing.T) {
	captured := &capturedChatRequests{}
	var attempts int32
	llm := &LLM{LLMConfig: LLMConfig{
		ServerURL: "http://localhost:1",
		APIKey:    "test",
		HTTPClient: doerFunc(func(req *http.Request) (*http.Response, error) {
			b, _ := io.ReadAll(req.Body)
			captured.add(string(b))
			if atomic.AddInt32(&attempts, 1) == 1 {
				return sseToolCallsStream("", [2]string{"answer", `{"message": "It is 21 degrees."}`}), nil
			}
			return sseDeltaResponse("It is 21 degrees and sunny."), nil
		}),
	}, MaxTurns: 5}
	conv := model.NewConversation(1, 0, model.ToolResultLimits{})
	reqNum := conv.AddUserRequest(llms.TextPart("What is the weather?"))
	ch := make(chan ResponseChunk, 64)

	err := llm.ChatCompletion(context.Background(), reqNum, "sys", []tools.Tool{&recordingTool{name: "websearch"}}, conv, ResponseChan(ch), TransientMessages{})
	require.NoError(t, err)

	assert.NotContains(t, captured.functionNames(t, 0), "answer", "the answer tool is not offered to the model")
	assert.Equal(t, int32(2), atomic.LoadInt32(&attempts), "the unknown tool result is reconciled by a follow-up completion")

	texts := chunkTexts(drainChunks(ch))
	assert.Contains(t, texts, "It is 21 degrees and sunny.", "the answer still reaches the user")

	msgs := captured.fullMessages(t, 1)
	require.GreaterOrEqual(t, len(msgs), 1)
	result := msgs[len(msgs)-1]
	require.Equal(t, "tool", result.Role)
	assert.Contains(t, result.textContent(), "not found")
}

func chunkTexts(chunks []ResponseChunk) []string {
	texts := make([]string, 0, len(chunks))
	for _, c := range chunks {
		texts = append(texts, c.Text)
	}
	return texts
}
