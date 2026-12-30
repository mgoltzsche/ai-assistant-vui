package chat

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/mgoltzsche/ai-assistant-vui/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tmc/langchaingo/llms"
)

// TestRequestDisablesThinkingViaChatTemplateKwargs verifies the thinking-disable flag
// reaches the server: llama.cpp reads "chat_template_kwargs" and ignores the
// "metadata" field langchaingo offers.
func TestRequestDisablesThinkingViaChatTemplateKwargs(t *testing.T) {
	var body string
	llm := &LLM{LLMConfig: LLMConfig{
		ServerURL: "http://localhost:1",
		APIKey:    "test",
		HTTPClient: doerFunc(func(req *http.Request) (*http.Response, error) {
			b, _ := io.ReadAll(req.Body)
			body = string(b)
			return sseDeltaResponse("hi"), nil
		}),
	}, MaxTurns: 5}
	conv := model.NewConversation(1, 0, model.ToolResultLimits{})
	reqNum := conv.AddUserRequest(llms.TextPart("hi"))
	ch := make(chan ResponseChunk, 16)

	err := llm.ChatCompletion(context.Background(), reqNum, "sys", nil, conv, ResponseChan(ch), TransientMessages{})
	require.NoError(t, err)

	var req struct {
		ChatTemplateKwargs map[string]any `json:"chat_template_kwargs"`
		Metadata           map[string]any `json:"metadata"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &req))

	assert.Equal(t, false, req.ChatTemplateKwargs["enable_thinking"])
	assert.NotContains(t, req.Metadata, "enable_thinking", "llama.cpp ignores the metadata field")
}
