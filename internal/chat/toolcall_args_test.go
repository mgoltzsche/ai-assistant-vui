package chat

import (
	"context"
	"encoding/json"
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

// recordingTool is a tool that counts the calls it received.
type recordingTool struct {
	name  string
	calls int32
}

func (t *recordingTool) Definition() llms.FunctionDefinition {
	return llms.FunctionDefinition{Name: t.name, Description: "looks up the weather"}
}

func (t *recordingTool) Call(context.Context, string) (string, error) {
	atomic.AddInt32(&t.calls, 1)
	return "Berlin: sunny, 21 degrees", nil
}

// sseToolCallDeltaStream builds a streaming response that carries one tool call
// as the deltas a provider streams them: the first delta has the id, name and the
// first argument fragment, the following ones only the next fragment.
func sseToolCallDeltaStream(id, name string, argChunks ...string) *http.Response {
	var body strings.Builder
	write := func(delta map[string]any) {
		b, err := json.Marshal(map[string]any{
			"choices": []map[string]any{{"delta": delta}},
		})
		if err != nil {
			panic(err)
		}
		body.WriteString("data: " + string(b) + "\n\n")
	}

	for i, args := range argChunks {
		call := map[string]any{"index": 0, "function": map[string]string{"arguments": args}}
		if i == 0 {
			call["id"] = id
			call["type"] = "function"
			call["function"] = map[string]string{"name": name, "arguments": args}
		}
		write(map[string]any{"tool_calls": []map[string]any{call}})
	}
	body.WriteString("data: [DONE]\n\n")

	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(body.String())),
	}
}

// TestStreamedToolCallArgumentDeltas verifies that the tool call taken from a
// streamed completion carries the complete arguments: providers stream them as
// deltas, only the accumulated response is complete.
func TestStreamedToolCallArgumentDeltas(t *testing.T) {
	captured := &capturedChatRequests{}
	var attempts int32
	tool := &recordingTool{name: "weather"}
	llm := &LLM{LLMConfig: LLMConfig{
		ServerURL: "http://localhost:1",
		APIKey:    "test",
		HTTPClient: doerFunc(func(req *http.Request) (*http.Response, error) {
			b, _ := io.ReadAll(req.Body)
			captured.add(string(b))
			if atomic.AddInt32(&attempts, 1) == 1 {
				return sseToolCallDeltaStream("call-1", tool.name, `{`, `"city": "`, "Berlin", `"}`), nil
			}
			return sseDeltaResponse("Done."), nil
		}),
	}, MaxTurns: 5}
	conv := model.NewConversation(1, 0, model.ToolResultLimits{})
	reqNum := conv.AddUserRequest(llms.TextPart("What is the weather in Berlin?"))
	ch := make(chan ResponseChunk, 64)

	err := llm.ChatCompletion(context.Background(), reqNum, "sys", []tools.Tool{tool}, conv, ResponseChan(ch), TransientMessages{})
	require.NoError(t, err)

	assert.Equal(t, int32(1), atomic.LoadInt32(&tool.calls), "the tool call must be executed once")

	msgs := captured.fullMessages(t, 1)
	require.GreaterOrEqual(t, len(msgs), 2)
	ai, result := msgs[len(msgs)-2], msgs[len(msgs)-1]
	require.Equal(t, "assistant", ai.Role)
	require.Len(t, ai.ToolCalls, 1)
	assert.Equal(t, tool.name, ai.ToolCalls[0].Function.Name)
	assert.Equal(t, `{"city": "Berlin"}`, ai.ToolCalls[0].Function.Arguments)

	require.Equal(t, "tool", result.Role)
	assert.Contains(t, result.textContent(), "sunny")
}

// TestToolCallArgumentsAreAlwaysReplayable covers completions whose tool call
// arguments are not a JSON object: a completion cut off mid call (e.g. by the
// completion token limit) leaves a truncated string such as "{" behind, and a
// provider may omit the arguments of a tool without parameters.
//
// The recorded arguments must always be a JSON object since llama.cpp re-parses
// the arguments of every tool call in the history while it renders the chat
// template: anything else makes it answer HTTP 500 to all later requests, which
// breaks the conversation for good.
func TestToolCallArgumentsAreAlwaysReplayable(t *testing.T) {
	for _, tc := range []struct {
		name        string
		arguments   string
		expectCalls int32
	}{
		{name: "cut off after the opening brace", arguments: `{`, expectCalls: 0},
		{name: "cut off mid value", arguments: `{"city": "Ber`, expectCalls: 0},
		{name: "not JSON at all", arguments: `Berlin`, expectCalls: 0},
		{name: "omitted for a tool without parameters", arguments: ``, expectCalls: 1},
		{name: "complete", arguments: `{"city": "Berlin"}`, expectCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			captured := &capturedChatRequests{}
			var attempts int32
			tool := &recordingTool{name: "weather"}
			llm := &LLM{LLMConfig: LLMConfig{
				ServerURL: "http://localhost:1",
				APIKey:    "test",
				HTTPClient: doerFunc(func(req *http.Request) (*http.Response, error) {
					b, _ := io.ReadAll(req.Body)
					captured.add(string(b))
					if atomic.AddInt32(&attempts, 1) == 1 {
						return sseToolCallResponse("call-1", tool.name, tc.arguments), nil
					}
					return sseDeltaResponse("Done."), nil
				}),
			}, MaxTurns: 5}
			conv := model.NewConversation(1, 0, model.ToolResultLimits{})
			reqNum := conv.AddUserRequest(llms.TextPart("What is the weather in Berlin?"))
			ch := make(chan ResponseChunk, 64)

			err := llm.ChatCompletion(context.Background(), reqNum, "sys", []tools.Tool{tool}, conv, ResponseChan(ch), TransientMessages{})
			require.NoError(t, err)

			assert.Equal(t, tc.expectCalls, atomic.LoadInt32(&tool.calls))

			// The follow-up request must carry the tool call with arguments llama.cpp accepts.
			msgs := captured.fullMessages(t, 1)
			require.GreaterOrEqual(t, len(msgs), 2)
			ai, result := msgs[len(msgs)-2], msgs[len(msgs)-1]
			require.Equal(t, "assistant", ai.Role)
			require.Len(t, ai.ToolCalls, 1)
			assert.Equal(t, tool.name, ai.ToolCalls[0].Function.Name)

			var args map[string]interface{}
			assert.NoError(t, json.Unmarshal([]byte(ai.ToolCalls[0].Function.Arguments), &args),
				"recorded arguments must be a JSON object")

			require.Equal(t, "tool", result.Role)
			assert.Equal(t, "call-1", result.ToolCallID)
			if tc.expectCalls == 0 {
				assert.Contains(t, result.textContent(), "cut off",
					"an incomplete tool call must be reported back to the model")
			} else {
				assert.Contains(t, result.textContent(), "sunny")
			}
		})
	}
}
