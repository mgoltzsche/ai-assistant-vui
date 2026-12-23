package chat

import (
	"context"
	"encoding/json"
	"fmt"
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

// statusFunc adapts a function to the StatusProvider interface.
type statusFunc func() (string, bool)

func (f statusFunc) Status() (string, bool) { return f() }

// fakeTool is a minimal tools.Tool used to force a tool-call round-trip.
type fakeTool struct{ name string }

func (t *fakeTool) Definition() llms.FunctionDefinition {
	return llms.FunctionDefinition{Name: t.name, Description: "a fake tool"}
}

func (t *fakeTool) Call(context.Context, string) (string, error) { return "fake tool result", nil }

type fakeToolProvider struct{ tools []tools.Tool }

func (p fakeToolProvider) Tools(context.Context) ([]tools.Tool, error) { return p.tools, nil }

// capturedMsg is a request message including the tool-call fields needed to
// recognise the synthetic get_status prefill pair. Content may be a plain
// string or an array of content parts, so it is kept raw.
type capturedMsg struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	ToolCallID string          `json:"tool_call_id"`
	ToolCalls  []struct {
		ID       string `json:"id"`
		Type     string `json:"type"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	} `json:"tool_calls"`
}

// textContent returns the message content when it is a plain string, "" otherwise.
func (m capturedMsg) textContent() string {
	var s string
	if json.Unmarshal(m.Content, &s) == nil {
		return s
	}
	return ""
}

// fullMessages returns the messages of the nth captured request including tool-call fields.
func (c *capturedChatRequests) fullMessages(t *testing.T, n int) []capturedMsg {
	t.Helper()

	c.mutex.Lock()
	require.Greater(t, len(c.bodies), n)
	body := c.bodies[n]
	c.mutex.Unlock()

	var req struct {
		Messages []capturedMsg `json:"messages"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &req))
	return req.Messages
}

// functionNames returns the names of the tools offered in the nth captured request.
func (c *capturedChatRequests) functionNames(t *testing.T, n int) []string {
	t.Helper()

	c.mutex.Lock()
	require.Greater(t, len(c.bodies), n)
	body := c.bodies[n]
	c.mutex.Unlock()

	var req struct {
		Tools []struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		} `json:"tools"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &req))

	names := make([]string, 0, len(req.Tools))
	for _, tl := range req.Tools {
		names = append(names, tl.Function.Name)
	}
	return names
}

// prefillStatusText returns the status text of the synthetic get_status prefill
// pair when the given messages end with it (assistant tool_call + tool result).
func prefillStatusText(msgs []capturedMsg) (string, bool) {
	if len(msgs) < 2 {
		return "", false
	}
	ai := msgs[len(msgs)-2]
	tool := msgs[len(msgs)-1]
	if ai.Role != "assistant" || len(ai.ToolCalls) != 1 || ai.ToolCalls[0].Function.Name != statusToolName {
		return "", false
	}
	if tool.Role != "tool" || tool.ToolCallID != ai.ToolCalls[0].ID {
		return "", false
	}
	return tool.textContent(), true
}

// sseDeltaResponse builds an OpenAI-compatible streaming response carrying the
// given content as a single delta, escaping it correctly.
func sseDeltaResponse(content string) *http.Response {
	payload := map[string]any{
		"choices": []map[string]any{{"delta": map[string]string{"content": content}}},
	}
	b, err := json.Marshal(payload)
	if err != nil {
		panic(err)
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader("data: " + string(b) + "\n\ndata: [DONE]\n\n")),
	}
}

// sseToolCallResponse builds a streaming response whose content is a tool call
// the chat loop will execute (causing a reconcile round-trip).
func sseToolCallResponse(id, name, args string) *http.Response {
	calls := []map[string]any{{
		"id":       id,
		"type":     "function",
		"function": map[string]string{"name": name, "arguments": args},
	}}
	b, err := json.Marshal(calls)
	if err != nil {
		panic(err)
	}
	return sseDeltaResponse(string(b))
}

// nonStreamingChatResponse builds a non-streaming chat completion response,
// e.g. for the conversation compaction request.
func nonStreamingChatResponse(content string) *http.Response {
	b, err := json.Marshal(map[string]any{
		"choices": []map[string]any{{"message": map[string]string{"role": "assistant", "content": content}}},
	})
	if err != nil {
		panic(err)
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(string(b))),
	}
}

func TestStatusPrefillInjectedAndNotRecorded(t *testing.T) {
	captured := &capturedChatRequests{}
	llm := LLM{LLMConfig: LLMConfig{
		ServerURL: "http://localhost:1",
		APIKey:    "test",
		HTTPClient: doerFunc(func(req *http.Request) (*http.Response, error) {
			b, _ := io.ReadAll(req.Body)
			captured.add(string(b))
			return sseDeltaResponse("It is seven pm."), nil
		}),
	}}
	conv := model.NewConversation(1, 0, model.ToolResultLimits{})
	requests := make(chan ChatCompletionRequest, 1)
	reqNum := conv.AddUserRequest(llms.TextPart("what time is it?"))
	requests <- ChatCompletionRequest{RequestNum: reqNum}
	close(requests)

	completer := &Completer{
		LLM:          llm,
		Compaction:   &ConversationCompaction{LLMConfig: llm.LLMConfig},
		SystemPrompt: "You are a helpful assistant.",
		Tools:        tools.Noop(),
		Status:       &fakeStatusProvider{text: "Current time: 2026-12-20 19:20.", ok: true},
	}
	responses, err := completer.Run(context.Background(), requests, conv)
	require.NoError(t, err)
	drainResponses(t, responses)

	// The request carries the prefill pair as its last two messages...
	msgs := captured.fullMessages(t, 0)
	status, ok := prefillStatusText(msgs)
	require.True(t, ok, "the request must end with the synthetic get_status prefill pair")
	assert.Equal(t, "Current time: 2026-12-20 19:20.", status)

	// ...and get_status is offered as a real tool.
	assert.Contains(t, captured.functionNames(t, 0), statusToolName)

	// The prefill pair is transient: it must not be recorded in the conversation.
	for _, m := range conv.State().Messages {
		assert.NotContains(t, model.FormatMessage(m), statusToolName,
			"the synthetic get_status pair must not enter the conversation history")
	}
}

func TestStatusPrefillStableAcrossTurns(t *testing.T) {
	var statusCalls int32
	provider := statusFunc(func() (string, bool) {
		return fmt.Sprintf("snapshot-%d", atomic.AddInt32(&statusCalls, 1)), true
	})

	captured := &capturedChatRequests{}
	var firstTurn int32 = 1
	llm := LLM{LLMConfig: LLMConfig{
		ServerURL: "http://localhost:1",
		APIKey:    "test",
		HTTPClient: doerFunc(func(req *http.Request) (*http.Response, error) {
			b, _ := io.ReadAll(req.Body)
			body := string(b)
			captured.add(body)
			if !strings.Contains(body, `"stream":true`) {
				// non-streaming conversation compaction state request
				return nonStreamingChatResponse(`{"topics": [], "facts": []}`), nil
			}
			if atomic.CompareAndSwapInt32(&firstTurn, 1, 0) {
				// first turn: call a tool to force a reconcile round-trip
				return sseToolCallResponse("call-1", "fake_tool", "{}"), nil
			}
			return sseDeltaResponse("Done."), nil
		}),
	}}
	conv := model.NewConversation(1, 0, model.ToolResultLimits{})
	requests := make(chan ChatCompletionRequest, 1)
	r1 := conv.AddUserRequest(llms.TextPart("first"))
	requests <- ChatCompletionRequest{RequestNum: r1}
	close(requests)

	completer := &Completer{
		LLM:          llm,
		Compaction:   &ConversationCompaction{LLMConfig: llm.LLMConfig},
		SystemPrompt: "sys",
		Tools:        fakeToolProvider{tools: []tools.Tool{&fakeTool{name: "fake_tool"}}},
		Status:       provider,
	}
	responses, err := completer.Run(context.Background(), requests, conv)
	require.NoError(t, err)
	drainResponses(t, responses)

	// The first two captured requests are the two turns of the single request;
	// they must carry the identical status snapshot, and the provider must have
	// been consulted only once for the whole request.
	s0, ok0 := prefillStatusText(captured.fullMessages(t, 0))
	s1, ok1 := prefillStatusText(captured.fullMessages(t, 1))
	require.True(t, ok0 && ok1, "both turns must carry the prefill pair")
	assert.Equal(t, "snapshot-1", s0)
	assert.Equal(t, s0, s1, "the status must be stable across the tool-call round-trips of one request")
	assert.Equal(t, int32(1), atomic.LoadInt32(&statusCalls), "the snapshot is computed once per request")
}

func TestStatusPrefillRecomputedPerRequest(t *testing.T) {
	var statusCalls int32
	provider := statusFunc(func() (string, bool) {
		return fmt.Sprintf("snapshot-%d", atomic.AddInt32(&statusCalls, 1)), true
	})

	captured := &capturedChatRequests{}
	llm := LLM{LLMConfig: LLMConfig{
		ServerURL: "http://localhost:1",
		APIKey:    "test",
		HTTPClient: doerFunc(func(req *http.Request) (*http.Response, error) {
			b, _ := io.ReadAll(req.Body)
			body := string(b)
			captured.add(body)
			if !strings.Contains(body, `"stream":true`) {
				return nonStreamingChatResponse(`{"topics": [], "facts": []}`), nil
			}
			return sseDeltaResponse("Done."), nil
		}),
	}}
	conv := model.NewConversation(1, 0, model.ToolResultLimits{})
	requests := make(chan ChatCompletionRequest, 1)
	r1 := conv.AddUserRequest(llms.TextPart("first"))
	requests <- ChatCompletionRequest{RequestNum: r1}

	completer := &Completer{
		LLM:          llm,
		Compaction:   &ConversationCompaction{LLMConfig: llm.LLMConfig},
		SystemPrompt: "sys",
		Tools:        tools.Noop(),
		Status:       provider,
	}
	responses, err := completer.Run(context.Background(), requests, conv)
	require.NoError(t, err)

	// Feed a second request only after the first response was recorded, so the
	// two user requests stay separate messages instead of merging.
	req2Sent := false
	for chunk := range responses {
		if !req2Sent && chunk.Type == model.MessageTypeEnd && chunk.RequestNum == r1 {
			req2Sent = true
			r2 := conv.AddUserRequest(llms.TextPart("second"))
			requests <- ChatCompletionRequest{RequestNum: r2}
			close(requests)
		}
	}

	first, okFirst := prefillStatusText(captured.fullMessages(t, 0))
	second, okSecond := prefillStatusText(captured.fullMessages(t, 1))
	require.True(t, okFirst && okSecond, "both requests must carry the prefill pair")
	assert.Equal(t, "snapshot-1", first)
	assert.Equal(t, "snapshot-2", second, "the status must be recomputed for each request")
}

func TestWarmupCarriesStatusPrefillAndTools(t *testing.T) {
	captured := &capturedChatRequests{}
	llm := &LLM{LLMConfig: LLMConfig{
		ServerURL: "http://localhost:1",
		APIKey:    "test",
		HTTPClient: doerFunc(func(req *http.Request) (*http.Response, error) {
			b, _ := io.ReadAll(req.Body)
			captured.add(string(b))
			return sseDeltaResponse("warm"), nil
		}),
	}}
	conv := model.NewConversation(1, 0, model.ToolResultLimits{})
	conv.AddUserRequest(llms.TextPart("hi"))
	conv.AddAIResponse(1, "hello")

	prefill := PrefillMessages("Current time: 2026-12-20 19:20.")
	toolDefs := []tools.Tool{&statusTool{provider: &fakeStatusProvider{text: "x", ok: true}}}

	require.NoError(t, llm.WarmupChatCompletion(context.Background(), 1, "sys", toolDefs, conv, prefill...))

	msgs := captured.fullMessages(t, 0)
	status, ok := prefillStatusText(msgs)
	require.True(t, ok, "the warmup request must carry the same prefill pair as the real request")
	assert.Equal(t, "Current time: 2026-12-20 19:20.", status)
	assert.Contains(t, captured.functionNames(t, 0), statusToolName,
		"the warmup request must offer the same get_status tool as the real request")
}

func TestAgentCarriesStatusPrefillAndTool(t *testing.T) {
	captured := &capturedChatRequests{}
	llm := LLM{LLMConfig: LLMConfig{
		ServerURL: "http://localhost:1",
		APIKey:    "test",
		HTTPClient: doerFunc(func(req *http.Request) (*http.Response, error) {
			b, _ := io.ReadAll(req.Body)
			captured.add(string(b))
			return sseDeltaResponse("agent answer."), nil
		}),
	}}
	agent := Agent{
		Name:         "researcher",
		Description:  "researches things",
		SystemPrompt: "agent system prompt",
		Tools:        tools.Noop(),
		LLM:          llm,
		Status:       &fakeStatusProvider{text: "Current time: 2026-12-20 19:20.", ok: true},
	}

	ch := make(chan ResponseChunk, 10)
	require.NoError(t, agent.invoke(context.Background(), "do research", 5, ResponseChan(ch)))

	msgs := captured.fullMessages(t, 0)
	status, ok := prefillStatusText(msgs)
	require.True(t, ok, "the agent request must carry the get_status prefill pair")
	assert.Equal(t, "Current time: 2026-12-20 19:20.", status)
	assert.Contains(t, captured.functionNames(t, 0), statusToolName)
}
