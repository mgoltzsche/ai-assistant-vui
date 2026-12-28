package chat

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/mgoltzsche/ai-assistant-vui/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tmc/langchaingo/llms"
)

type doerFunc func(*http.Request) (*http.Response, error)

func (f doerFunc) Do(req *http.Request) (*http.Response, error) { return f(req) }

func TestChatCompletionReturnsOnPermanentError(t *testing.T) {
	var calls int32
	llm := &LLM{
		LLMConfig: LLMConfig{
			ServerURL: "http://localhost:1",
			APIKey:    "test",
			HTTPClient: doerFunc(func(*http.Request) (*http.Response, error) {
				atomic.AddInt32(&calls, 1)
				return nil, &statusError{StatusCode: http.StatusBadRequest, Message: "model not found"}
			}),
		},
		MaxTurns: 5,
	}
	conv := model.NewConversation(1, 0, model.ToolResultLimits{})
	ch := make(chan ResponseChunk, 10)

	err := llm.ChatCompletion(context.Background(), 1, "system prompt", nil, conv, ResponseChan(ch), TransientMessages{})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "model not found")
	assert.Equal(t, int32(1), atomic.LoadInt32(&calls), "permanent errors must not be retried")
}

func TestChatCompletionTrimsOnContextOverflow(t *testing.T) {
	var calls int32
	llm := &LLM{
		LLMConfig: LLMConfig{
			ServerURL: "http://localhost:1",
			APIKey:    "test",
			HTTPClient: doerFunc(func(*http.Request) (*http.Response, error) {
				atomic.AddInt32(&calls, 1)
				return nil, &statusError{StatusCode: http.StatusBadRequest, Message: `{"error":"The request exceeded the available context size"}`}
			}),
		},
		MaxTurns: 5,
	}
	conv := model.NewConversation(1, 0, model.ToolResultLimits{})
	reqNum := conv.AddUserRequest(llms.TextPart("hi"))
	conv.AddAIResponse(reqNum, "hello")
	reqNum = conv.AddUserRequest(llms.TextPart("again"))
	conv.AddAIResponse(reqNum, "bye")
	ch := make(chan ResponseChunk, 10)

	err := llm.ChatCompletion(context.Background(), reqNum, "system prompt", nil, conv, ResponseChan(ch), TransientMessages{})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "context size")
	assert.Equal(t, int32(2), atomic.LoadInt32(&calls), "expected one trim-and-retry attempt before giving up")
	assert.Len(t, conv.State().Messages, 1)
}
