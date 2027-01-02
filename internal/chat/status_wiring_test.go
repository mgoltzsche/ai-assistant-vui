package chat

import (
	"context"
	"encoding/json"
	"errors"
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
// The deterministic prefill call ID tells the synthetic pair apart from a real
// get_status call the model mimicked, which has the same shape.
func prefillStatusText(msgs []capturedMsg) (string, bool) {
	if len(msgs) < 2 {
		return "", false
	}
	ai := msgs[len(msgs)-2]
	tool := msgs[len(msgs)-1]
	if ai.Role != "assistant" || len(ai.ToolCalls) != 1 || ai.ToolCalls[0].Function.Name != statusToolName {
		return "", false
	}
	if ai.ToolCalls[0].ID != statusPrefillID {
		return "", false
	}
	if tool.Role != "tool" || tool.ToolCallID != ai.ToolCalls[0].ID {
		return "", false
	}
	return tool.textContent(), true
}

// systemPrompts returns the system message contents of all captured streaming
// requests, in order. Non-streaming requests (e.g. conversation compaction)
// are skipped.
func (c *capturedChatRequests) systemPrompts(t *testing.T) []string {
	t.Helper()

	c.mutex.Lock()
	bodies := make([]string, len(c.bodies))
	copy(bodies, c.bodies)
	c.mutex.Unlock()

	prompts := make([]string, 0, len(bodies))
	for _, body := range bodies {
		if !strings.Contains(body, `"stream":true`) {
			continue
		}
		var req struct {
			Messages []capturedMsg `json:"messages"`
		}
		require.NoError(t, json.Unmarshal([]byte(body), &req))
		prompt := ""
		for _, m := range req.Messages {
			if m.Role == "system" {
				prompt = m.textContent()
			}
		}
		prompts = append(prompts, prompt)
	}
	return prompts
}

// endsWithPrefillPair reports whether the given messages end with the synthetic
// get_status prefill pair (assistant tool_call + tool result).
func endsWithPrefillPair(msgs []capturedMsg) bool {
	_, ok := prefillStatusText(msgs)
	return ok
}

// lastToolResult returns the last message when it is a tool result.
func lastToolResult(msgs []capturedMsg) (capturedMsg, bool) {
	if len(msgs) == 0 || msgs[len(msgs)-1].Role != "tool" {
		return capturedMsg{}, false
	}
	return msgs[len(msgs)-1], true
}

// countToolResults returns the number of tool result messages.
func countToolResults(msgs []capturedMsg) int {
	n := 0
	for _, m := range msgs {
		if m.Role == "tool" {
			n++
		}
	}
	return n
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

// sseToolCallResponse builds a streaming response whose delta carries a tool call
// the chat loop will execute (causing a reconcile round-trip).
func sseToolCallResponse(id, name, args string) *http.Response {
	calls := []map[string]any{{
		"index":    0,
		"id":       id,
		"type":     "function",
		"function": map[string]string{"name": name, "arguments": args},
	}}
	payload := map[string]any{
		"choices": []map[string]any{{"delta": map[string]any{"tool_calls": calls}}},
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

	// ...but get_status is not offered as a tool: the prefilled result replaces
	// its definition, the tool only stays executable for mimic calls.
	assert.NotContains(t, captured.functionNames(t, 0), statusToolName)

	// The prefill pair is transient: it must not be recorded in the conversation.
	for _, m := range conv.State().Messages {
		assert.NotContains(t, model.FormatMessage(m), statusToolName,
			"the synthetic get_status pair must not enter the conversation history")
	}
}

// TestStatusPrefillDroppedAfterRealToolCall verifies that the synthetic prefill
// is only injected while the pending user question has no real tool results:
// once a tool call round-trip happened, the real tool result must be the most
// recent one, otherwise the model answers the prefilled status instead of the
// tool result it is supposed to reconcile.
func TestStatusPrefillDroppedAfterRealToolCall(t *testing.T) {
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
	r1 := conv.AddUserRequest(llms.TextPart("who was Marie Curie"))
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

	// The first turn answers the pending question from the prefilled status.
	first := captured.fullMessages(t, 0)
	status, ok := prefillStatusText(first)
	require.True(t, ok, "the first turn must carry the prefill pair")
	assert.Equal(t, "snapshot-1", status)

	// Regular tools stay advertised, the hidden status tool does not.
	names := captured.functionNames(t, 0)
	assert.Contains(t, names, "fake_tool")
	assert.NotContains(t, names, statusToolName)

	// The reconcile turn must end with the real tool result and carry no
	// synthetic pair.
	second := captured.fullMessages(t, 1)
	assert.False(t, endsWithPrefillPair(second),
		"the turn that reconciles a real tool result must not carry the prefill pair")
	result, ok := lastToolResult(second)
	require.True(t, ok, "the reconcile turn must end with a tool result")
	assert.Equal(t, "call-1", result.ToolCallID)
	assert.Contains(t, result.textContent(), "fake tool result")

	// The snapshot is still computed once per request.
	assert.Equal(t, int32(1), atomic.LoadInt32(&statusCalls), "the snapshot is computed once per request")
}

// TestPrefillSurvivesRetryWithoutToolCall verifies that the prefill is dropped
// for real tool results only: a retry that recorded no tool result keeps it.
func TestPrefillSurvivesRetryWithoutToolCall(t *testing.T) {
	captured := &capturedChatRequests{}
	var attempts int32
	llm := &LLM{LLMConfig: LLMConfig{
		ServerURL: "http://localhost:1",
		APIKey:    "test",
		HTTPClient: doerFunc(func(req *http.Request) (*http.Response, error) {
			b, _ := io.ReadAll(req.Body)
			captured.add(string(b))
			if atomic.AddInt32(&attempts, 1) == 1 {
				return nil, errors.New("connection reset")
			}
			return sseDeltaResponse("Done."), nil
		}),
	}, MaxTurns: 5}
	conv := model.NewConversation(1, 0, model.ToolResultLimits{})
	reqNum := conv.AddUserRequest(llms.TextPart("what time is it?"))
	ch := make(chan ResponseChunk, 10)

	err := llm.ChatCompletion(context.Background(), reqNum, "sys", nil, conv, ResponseChan(ch),
		TransientMessages{Prefill: PrefillMessages("Current time: 2026-12-20 19:20.")})
	require.NoError(t, err)

	require.True(t, endsWithPrefillPair(captured.fullMessages(t, 0)))
	require.True(t, endsWithPrefillPair(captured.fullMessages(t, 1)),
		"a retry that recorded no tool result must keep the prefill")
}

// TestMimicStatusCallReplacesPrefill verifies that a model calling get_status
// anyway costs one round-trip and leaves exactly one status result in the
// request: the real tool result replaces the synthetic one. The tool is not
// advertised, so this also covers that a hidden tool stays executable and that
// its call is never read aloud.
func TestMimicStatusCallReplacesPrefill(t *testing.T) {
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
				return nonStreamingChatResponse(`{"topics": [], "facts": []}`), nil
			}
			if atomic.CompareAndSwapInt32(&firstTurn, 1, 0) {
				// The model mimics the prefilled call, the real tool answers it.
				return sseToolCallResponse("mimic-1", statusToolName, "{}"), nil
			}
			return sseDeltaResponse("It is seven pm."), nil
		}),
	}}
	conv := model.NewConversation(1, 0, model.ToolResultLimits{})
	requests := make(chan ChatCompletionRequest, 1)
	r1 := conv.AddUserRequest(llms.TextPart("what time is it?"))
	requests <- ChatCompletionRequest{RequestNum: r1}
	close(requests)

	completer := &Completer{
		LLM:          llm,
		Compaction:   &ConversationCompaction{LLMConfig: llm.LLMConfig},
		SystemPrompt: "sys",
		Tools:        tools.Noop(),
		Status:       &fakeStatusProvider{text: "Current time: 2026-12-20 19:20.", ok: true},
	}
	responses, err := completer.Run(context.Background(), requests, conv)
	require.NoError(t, err)
	chunks := drainResponses(t, responses)

	require.True(t, endsWithPrefillPair(captured.fullMessages(t, 0)),
		"the first turn must carry the prefill pair")
	assert.NotContains(t, captured.functionNames(t, 0), statusToolName,
		"the model mimics the prefilled call, it is not invited by a tool definition")
	for _, c := range chunks {
		if c.UserOnly || c.Type != model.MessageTypeChunk {
			continue
		}
		assert.NotContains(t, c.Text, statusToolName,
			"the deltas of the mimic call must not be read aloud, hidden tools are still tool calls")
	}

	second := captured.fullMessages(t, 1)
	assert.False(t, endsWithPrefillPair(second), "the reconcile turn must not carry the synthetic pair")
	result, ok := lastToolResult(second)
	require.True(t, ok, "the reconcile turn must end with a tool result")
	assert.Equal(t, "mimic-1", result.ToolCallID)
	assert.Contains(t, result.textContent(), "Current time: 2026-12-20 19:20.")
	assert.Equal(t, 1, countToolResults(second), "the request must carry the real status result only")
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

// TestIntroHasNoStatusPrefill verifies that the intro greeting request carries
// no synthetic get_status prefill pair: the prefilled tool result reads as a
// pending tool result, so the model would answer it (reading out the time)
// instead of delivering the greeting.
func TestIntroHasNoStatusPrefill(t *testing.T) {
	captured := &capturedChatRequests{}
	llm := LLM{LLMConfig: LLMConfig{
		ServerURL: "http://localhost:1",
		APIKey:    "test",
		HTTPClient: doerFunc(func(req *http.Request) (*http.Response, error) {
			b, _ := io.ReadAll(req.Body)
			captured.add(string(b))
			return sseDeltaResponse("Hello, how can I help you?"), nil
		}),
	}}
	conv := model.NewConversation(1, 0, model.ToolResultLimits{})
	requests := make(chan ChatCompletionRequest)
	close(requests)

	completer := &Completer{
		LLM:          llm,
		SystemPrompt: "You are a helpful assistant.",
		IntroPrompt:  "Greet the user.",
		Status:       &fakeStatusProvider{text: "Current time: 2026-12-20 19:20.", ok: true},
	}
	responses, err := completer.Run(context.Background(), requests, conv)
	require.NoError(t, err)
	drainResponses(t, responses)

	msgs := captured.fullMessages(t, 0)
	assert.False(t, endsWithPrefillPair(msgs),
		"the intro request must not carry the synthetic get_status prefill pair")
	assert.Empty(t, captured.functionNames(t, 0),
		"the intro request must not offer any tools")
}

// TestStatusPromptAppendedAfterIntro verifies that the status prompt
// instruction is not part of the intro request's system prompt - the intro
// gets no prefill, so the promise would contradict it - but is appended to the
// system prompt of real user requests once the intro completed.
func TestStatusPromptAppendedAfterIntro(t *testing.T) {
	const statusInstruction = "Never call get_status for time questions."
	captured := &capturedChatRequests{}
	llm := LLM{LLMConfig: LLMConfig{
		ServerURL: "http://localhost:1",
		APIKey:    "test",
		HTTPClient: doerFunc(func(req *http.Request) (*http.Response, error) {
			b, _ := io.ReadAll(req.Body)
			captured.add(string(b))
			return sseDeltaResponse("Hello, how can I help you?"), nil
		}),
	}}
	conv := model.NewConversation(1, 0, model.ToolResultLimits{})
	requests := make(chan ChatCompletionRequest, 1)

	completer := &Completer{
		LLM:          llm,
		Compaction:   &ConversationCompaction{LLMConfig: llm.LLMConfig},
		SystemPrompt: "You are a helpful assistant.",
		IntroPrompt:  "Greet the user.",
		StatusPrompt: statusInstruction,
		Tools:        tools.Noop(),
		Status:       &fakeStatusProvider{text: "Current time: 2026-12-20 19:20.", ok: true},
	}
	responses, err := completer.Run(context.Background(), requests, conv)
	require.NoError(t, err)

	// Send the real request only after the intro completed.
	sent := false
	for chunk := range responses {
		if !sent && chunk.Signal == model.SignalIntroComplete {
			sent = true
			reqNum := conv.AddUserRequest(llms.TextPart("what time is it?"))
			requests <- ChatCompletionRequest{RequestNum: reqNum}
			close(requests)
		}
	}
	require.True(t, sent, "the intro must complete before the real request is sent")

	prompts := captured.systemPrompts(t)
	require.Len(t, prompts, 2)
	assert.Contains(t, prompts[0], "Greet the user.")
	assert.NotContains(t, prompts[0], statusInstruction,
		"the intro request must not carry the status prompt: the intro gets no prefill")
	assert.Contains(t, prompts[1], "You are a helpful assistant.")
	assert.Contains(t, prompts[1], statusInstruction,
		"requests after the intro must carry the status prompt")
}

// TestStatusPromptWithoutIntro verifies that real requests carry the status
// prompt right away when there is no intro to wait for.
func TestStatusPromptWithoutIntro(t *testing.T) {
	const statusInstruction = "Never call get_status for time questions."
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
		SystemPrompt: "sys",
		StatusPrompt: statusInstruction,
		Tools:        tools.Noop(),
		Status:       &fakeStatusProvider{text: "Current time: 2026-12-20 19:20.", ok: true},
	}
	responses, err := completer.Run(context.Background(), requests, conv)
	require.NoError(t, err)
	drainResponses(t, responses)

	prompts := captured.systemPrompts(t)
	require.NotEmpty(t, prompts)
	assert.Contains(t, prompts[0], statusInstruction,
		"without an intro the first request must already carry the status prompt")
}

// TestStatusPromptWithoutStatusProvider verifies that the status prompt is
// never appended when no status provider is configured: the instruction
// describes the prefill, so it must not exist without it.
func TestStatusPromptWithoutStatusProvider(t *testing.T) {
	const statusInstruction = "Never call get_status for time questions."
	captured := &capturedChatRequests{}
	llm := LLM{LLMConfig: LLMConfig{
		ServerURL: "http://localhost:1",
		APIKey:    "test",
		HTTPClient: doerFunc(func(req *http.Request) (*http.Response, error) {
			b, _ := io.ReadAll(req.Body)
			captured.add(string(b))
			return sseDeltaResponse("Done."), nil
		}),
	}}
	conv := model.NewConversation(1, 0, model.ToolResultLimits{})
	requests := make(chan ChatCompletionRequest, 1)
	reqNum := conv.AddUserRequest(llms.TextPart("hello"))
	requests <- ChatCompletionRequest{RequestNum: reqNum}
	close(requests)

	completer := &Completer{
		LLM:          llm,
		Compaction:   &ConversationCompaction{LLMConfig: llm.LLMConfig},
		SystemPrompt: "sys",
		StatusPrompt: statusInstruction,
		Tools:        tools.Noop(),
	}
	responses, err := completer.Run(context.Background(), requests, conv)
	require.NoError(t, err)
	drainResponses(t, responses)

	prompts := captured.systemPrompts(t)
	require.NotEmpty(t, prompts)
	assert.NotContains(t, prompts[0], statusInstruction,
		"without a status provider there is no prefill, so the instruction must be omitted")
}

func TestWarmupDoesNotAdvertiseStatusTool(t *testing.T) {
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

	toolDefs := []tools.Tool{&statusTool{provider: &fakeStatusProvider{text: "x", ok: true}}}

	require.NoError(t, llm.WarmupChatCompletion(context.Background(), 1, "sys", toolDefs, conv))

	msgs := captured.fullMessages(t, 0)
	assert.False(t, endsWithPrefillPair(msgs),
		"the warmup must not carry the prefill pair: it follows the user request, which the warmup cannot know")
	assert.NotContains(t, captured.functionNames(t, 0), statusToolName,
		"the warmup must offer exactly what the real request offers, so hidden tools stay hidden")
}

func TestAgentCarriesStatusPrefillWithoutAdvertisedTool(t *testing.T) {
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
	assert.NotContains(t, captured.functionNames(t, 0), statusToolName,
		"the agent must not be offered the status tool either: its result is prefilled")
}
