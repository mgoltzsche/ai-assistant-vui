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
// recognise tool calls and results in a captured request. Content may be a
// plain string or an array of content parts, so it is kept raw.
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

// statusNoteText returns the status text of the transient system note when the
// given messages carry one: a system message right before the trailing user
// question, as opposed to the leading system prompt.
func statusNoteText(msgs []capturedMsg) (string, bool) {
	if len(msgs) < 3 {
		return "", false
	}
	note := msgs[len(msgs)-2]
	if note.Role != "system" || msgs[len(msgs)-1].Role != "user" {
		return "", false
	}
	return note.textContent(), true
}

// hasStatusNote reports whether the given messages carry the status note in
// front of the trailing user question.
func hasStatusNote(msgs []capturedMsg) bool {
	_, ok := statusNoteText(msgs)
	return ok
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
				// The leading system prompt, not an inserted status note.
				prompt = m.textContent()
				break
			}
		}
		prompts = append(prompts, prompt)
	}
	return prompts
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

func TestStatusNoteInjectedAndNotRecorded(t *testing.T) {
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

	// The request carries the status note right before the user question...
	msgs := captured.fullMessages(t, 0)
	status, ok := statusNoteText(msgs)
	require.True(t, ok, "the request must carry the status note in front of the user question")
	assert.Equal(t, "Current time: 2026-12-20 19:20.", status)

	// ...but get_status is not offered as a tool: the note replaced the tool
	// entirely, nothing about the status costs a round-trip or a definition.
	assert.NotContains(t, captured.functionNames(t, 0), "get_status")

	// The status note is transient: it must not be recorded in the conversation.
	for _, m := range conv.State().Messages {
		assert.NotContains(t, model.FormatMessage(m), "Current time",
			"the status note must not enter the conversation history")
	}
}

// TestStatusNoteDroppedAfterRealToolCall verifies that the status note is
// dropped from the reconcile turn: once a real tool result is the most recent
// context, the note must not compete with it as the freshest message.
func TestStatusNoteDroppedAfterRealToolCall(t *testing.T) {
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

	// The first turn answers the pending question with the status note in context.
	first := captured.fullMessages(t, 0)
	status, ok := statusNoteText(first)
	require.True(t, ok, "the first turn must carry the status note")
	assert.Equal(t, "snapshot-1", status)

	// Regular tools stay advertised, no status tool is offered.
	names := captured.functionNames(t, 0)
	assert.Contains(t, names, "fake_tool")
	assert.NotContains(t, names, "get_status")

	// The reconcile turn carries the real tool result and drops the note.
	second := captured.fullMessages(t, 1)
	assert.False(t, hasStatusNote(second),
		"the turn that reconciles a real tool result must not carry the status note")
	result, ok := lastToolResult(second)
	require.True(t, ok, "the reconcile turn must contain a tool result")
	assert.Equal(t, "call-1", result.ToolCallID)
	assert.Contains(t, result.textContent(), "fake tool result")

	// The snapshot is still computed once per request.
	assert.Equal(t, int32(1), atomic.LoadInt32(&statusCalls), "the snapshot is computed once per request")
}

// TestStatusNoteSurvivesRetry verifies that the note is kept across a retry
// that recorded no tool result.
func TestStatusNoteSurvivesRetry(t *testing.T) {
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
		TransientMessages{Note: StatusNoteMessages("Current time: 2026-12-20 19:20.")})
	require.NoError(t, err)

	require.True(t, hasStatusNote(captured.fullMessages(t, 0)))
	require.True(t, hasStatusNote(captured.fullMessages(t, 1)),
		"a retry that recorded no tool result must keep the status note")
}

// TestMimicStatusCallDegradesGracefully verifies that a model calling
// get_status although no such tool is registered (e.g. because an old system
// prompt still mentions it) does not break the request: the call is not read
// aloud, the unknown-tool error comes back as a tool result for the model to
// reconcile, and the status note is dropped from the reconcile turn.
func TestMimicStatusCallDegradesGracefully(t *testing.T) {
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
				// The model calls get_status although it was never offered one.
				return sseToolCallResponse("mimic-1", "get_status", "{}"), nil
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
		Tools:        fakeToolProvider{tools: []tools.Tool{&fakeTool{name: "fake_tool"}}},
		Status:       &fakeStatusProvider{text: "Current time: 2026-12-20 19:20.", ok: true},
	}
	responses, err := completer.Run(context.Background(), requests, conv)
	require.NoError(t, err)
	chunks := drainResponses(t, responses)

	require.True(t, hasStatusNote(captured.fullMessages(t, 0)),
		"the first turn must carry the status note")
	assert.NotContains(t, captured.functionNames(t, 0), "get_status",
		"the status is injected as a note, no status tool is offered")
	for _, c := range chunks {
		if c.UserOnly || c.Type != model.MessageTypeChunk {
			continue
		}
		assert.NotContains(t, c.Text, "get_status",
			"a call for the unregistered status tool must not be read aloud")
	}

	second := captured.fullMessages(t, 1)
	result, ok := lastToolResult(second)
	require.True(t, ok, "the reconcile turn must contain a tool result")
	assert.Equal(t, "mimic-1", result.ToolCallID)
	assert.Contains(t, result.textContent(), "get_status",
		"the unknown tool is reported back as a tool result for the model to reconcile")
	assert.Equal(t, 1, countToolResults(second), "the request must carry the error result only")
	assert.False(t, hasStatusNote(second), "the reconcile turn drops the status note")
}

func TestStatusNoteRecomputedPerRequest(t *testing.T) {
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

	first, okFirst := statusNoteText(captured.fullMessages(t, 0))
	second, okSecond := statusNoteText(captured.fullMessages(t, 1))
	require.True(t, okFirst && okSecond, "both requests must carry the status note")
	assert.Equal(t, "snapshot-1", first)
	assert.Equal(t, "snapshot-2", second, "the status must be recomputed for each request")
}

// TestIntroHasNoStatusNote verifies that the intro greeting request carries no
// status note: a fresh time in the context invites the model to read it out
// instead of delivering the greeting.
func TestIntroHasNoStatusNote(t *testing.T) {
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
	assert.False(t, hasStatusNote(msgs),
		"the intro request must not carry the status note")
	assert.Empty(t, captured.functionNames(t, 0),
		"the intro request must not offer any tools")
}

// TestStatusPromptAppendedAfterIntro verifies that the status prompt
// instruction is not part of the intro request's system prompt - the intro
// gets no note, so the promise would contradict it - but is appended to the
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
		"the intro request must not carry the status prompt: the intro gets no note")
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
// describes the status note, so it must not exist without it.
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
		"without a status provider there is no note, so the instruction must be omitted")
}

func TestWarmupHasNoStatusNote(t *testing.T) {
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

	toolDefs := []tools.Tool{&fakeTool{name: "fake_tool"}}

	require.NoError(t, llm.WarmupChatCompletion(context.Background(), 1, "sys", toolDefs, conv))

	msgs := captured.fullMessages(t, 0)
	assert.False(t, hasStatusNote(msgs),
		"the warmup must not carry the status note: it belongs in front of the user request, which the warmup cannot know")
	assert.Contains(t, captured.functionNames(t, 0), "fake_tool",
		"the warmup must offer exactly what the real request offers")
}

func TestAgentCarriesStatusNote(t *testing.T) {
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
	status, ok := statusNoteText(msgs)
	require.True(t, ok, "the agent request must carry the status note")
	assert.Equal(t, "Current time: 2026-12-20 19:20.", status)
	assert.Empty(t, captured.functionNames(t, 0),
		"the agent must not be offered a status tool: its status is injected as a note")
}
