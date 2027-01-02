package chat

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mgoltzsche/ai-assistant-vui/internal/model"
	"github.com/mgoltzsche/ai-assistant-vui/internal/tools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tmc/langchaingo/llms"
)

func TestResponseRecorderRecordsFullResponseAtEnd(t *testing.T) {
	conv := model.NewConversation(1, 0, model.ToolResultLimits{})
	reqNum := conv.AddUserRequest(llms.TextPart("hello"))
	out := make(chan ResponseChunk, 10)
	recorder := &responseRecorder{output: out, conv: conv}

	recorder.Send(ResponseChunk{Type: model.MessageTypeChunk, RequestNum: reqNum, Text: "Hi "})
	recorder.Send(ResponseChunk{Type: model.MessageTypeChunk, RequestNum: reqNum, Text: "there.</s>"})
	recorder.Send(ResponseChunk{Type: model.MessageTypeChunk, RequestNum: reqNum, Text: " Let me look that up.", UserOnly: true})

	assert.Len(t, conv.State().Messages, 1, "nothing should be recorded while no sentence is complete")

	recorder.Send(ResponseChunk{Type: model.MessageTypeEnd, RequestNum: reqNum})

	msgs := conv.State().Messages
	require.Len(t, msgs, 2, "the full response should be recorded at the end of the response")
	assert.Equal(t, "ai: Hi there.", model.FormatMessage(msgs[1]))

	forwarded := drainChunks(out)
	require.Len(t, forwarded, 3, "the user-only chunk, the assembled sentence and the end chunk should be passed on")
	assert.True(t, forwarded[0].UserOnly, "user-only chunks should be passed on unchanged")
	assert.Equal(t, "Hi there.", forwarded[1].Text, "the response should be passed on sentence-wise")
	assert.Equal(t, model.MessageTypeEnd, forwarded[2].Type)
	for i, chunk := range forwarded {
		assert.Equal(t, reqNum, chunk.RequestNum, "forwarded chunk %d should keep the request number", i)
	}
}

// TestResponseRecorderPassesThroughInterleavedUserOnlyChunk verifies that a
// user-only chunk arriving between sentences is forwarded unchanged and in
// order without being recorded in the conversation or disturbing the
// sentence collection around it.
func TestResponseRecorderPassesThroughInterleavedUserOnlyChunk(t *testing.T) {
	conv := model.NewConversation(1, 0, model.ToolResultLimits{})
	reqNum := conv.AddUserRequest(llms.TextPart("hello"))
	out := make(chan ResponseChunk, 10)
	recorder := &responseRecorder{output: out, conv: conv}

	recorder.Send(ResponseChunk{Type: model.MessageTypeChunk, RequestNum: reqNum, Text: "One. Two."})
	recorder.Send(ResponseChunk{Type: model.MessageTypeChunk, RequestNum: reqNum, Text: "tool notification", UserOnly: true})
	recorder.Send(ResponseChunk{Type: model.MessageTypeChunk, RequestNum: reqNum, Text: "Three."})
	recorder.Send(ResponseChunk{Type: model.MessageTypeEnd, RequestNum: reqNum})

	forwarded := drainChunks(out)
	require.Len(t, forwarded, 5, "both sentences of the first chunk, the user-only chunk, the flushed sentence and the end chunk should be passed on in order")
	assert.Equal(t, "One. ", forwarded[0].Text)
	assert.Equal(t, "Two.", forwarded[1].Text)
	assert.True(t, forwarded[2].UserOnly, "the user-only chunk should be passed on unchanged")
	assert.Equal(t, "tool notification", forwarded[2].Text)
	assert.Equal(t, "Three.", forwarded[3].Text, "the sentence after the user-only chunk should be collected normally")
	assert.Equal(t, model.MessageTypeEnd, forwarded[4].Type)

	msgs := conv.State().Messages
	require.Len(t, msgs, 2, "the sentences merge into a single AI message, the user-only chunk must not be recorded")
	assert.Equal(t, "ai: One. Two. Three.", model.FormatMessage(msgs[1]))
	for _, msg := range msgs {
		assert.NotContains(t, model.FormatMessage(msg), "tool notification")
	}
}

func TestResponseRecorderStripsEmoji(t *testing.T) {
	conv := model.NewConversation(1, 0, model.ToolResultLimits{})
	reqNum := conv.AddUserRequest(llms.TextPart("hello"))
	out := make(chan ResponseChunk, 10)
	recorder := &responseRecorder{output: out, conv: conv}

	recorder.Send(ResponseChunk{Type: model.MessageTypeChunk, RequestNum: reqNum, Text: "It is sunny 🙂 today. 🙂"})
	recorder.Send(ResponseChunk{Type: model.MessageTypeEnd, RequestNum: reqNum})

	msgs := conv.State().Messages
	require.Len(t, msgs, 2, "the emoji-free sentences should be recorded")
	assert.Equal(t, "ai: It is sunny today. ", model.FormatMessage(msgs[1]),
		"the sentence keeps the whitespace that separates it from the next one")

	forwarded := drainChunks(out)
	require.Len(t, forwarded, 2, "the emoji-only sentence should be dropped")
	assert.Equal(t, "It is sunny today. ", forwarded[0].Text, "the forwarded sentence should be free of emoji")
	assert.Equal(t, model.MessageTypeEnd, forwarded[1].Type)
}

// TestResponseRecorderStripsWakeWordEcho verifies that a wake-word echo at the
// start of a response is removed while later mentions are kept: the assistant
// may legitimately mention the wake word, e.g. when explaining how to address it.
func TestResponseRecorderStripsWakeWordEcho(t *testing.T) {
	tests := []struct {
		name     string
		chunks   []string
		expected string
	}{
		{name: "echo prefix", chunks: []string{"Hey Jarvis! Sure."}, expected: "Sure."},
		{name: "echo with STT punctuation", chunks: []string{"Hey, Jarvis! Sure."}, expected: "Sure."},
		{name: "name prefix echo", chunks: []string{"Jarvis: Sure."}, expected: "Sure."},
		{name: "echo split across chunks", chunks: []string{"Hey", " Jarvis!", " Sure."}, expected: "Sure."},
		{name: "echo-only first sentence is dropped", chunks: []string{"Hey Jarvis!", " Sure."}, expected: "Sure."},
		{name: "later mentions are kept", chunks: []string{"Hi! Just say Hey Jarvis to address me."}, expected: "Hi! Just say Hey Jarvis to address me."},
		{name: "no echo", chunks: []string{"It is seven pm."}, expected: "It is seven pm."},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			conv := model.NewConversation(1, 0, model.ToolResultLimits{})
			reqNum := conv.AddUserRequest(llms.TextPart("hello"))
			out := make(chan ResponseChunk, 10)
			recorder := &responseRecorder{output: out, conv: conv, wakeWord: "hey jarvis"}

			for _, chunk := range tt.chunks {
				recorder.Send(ResponseChunk{Type: model.MessageTypeChunk, RequestNum: reqNum, Text: chunk})
			}
			recorder.Send(ResponseChunk{Type: model.MessageTypeEnd, RequestNum: reqNum})

			var joined strings.Builder
			for _, chunk := range drainChunks(out) {
				if chunk.Type == model.MessageTypeChunk {
					joined.WriteString(chunk.Text)
				}
			}
			assert.Equal(t, tt.expected, joined.String())

			for _, msg := range conv.State().Messages {
				if msg.Role == llms.ChatMessageTypeAI {
					assert.NotContains(t, model.FormatMessage(msg), "Hey Jarvis!", "the echo must not be recorded in the conversation")
				}
			}
		})
	}
}

// TestResponseRecorderStripsEchoOfEachResponse verifies that the echo of every
// response is stripped, not just the one of the first response.
func TestResponseRecorderStripsEchoOfEachResponse(t *testing.T) {
	conv := model.NewConversation(1, 0, model.ToolResultLimits{})
	reqNum := conv.AddUserRequest(llms.TextPart("first"))
	out := make(chan ResponseChunk, 10)
	recorder := &responseRecorder{output: out, conv: conv, wakeWord: "hey jarvis"}

	recorder.Send(ResponseChunk{Type: model.MessageTypeChunk, RequestNum: reqNum, Text: "Hey Jarvis! One."})
	recorder.Send(ResponseChunk{Type: model.MessageTypeEnd, RequestNum: reqNum})

	reqNum = conv.AddUserRequest(llms.TextPart("second"))
	recorder.Send(ResponseChunk{Type: model.MessageTypeChunk, RequestNum: reqNum, Text: "Jarvis: Two."})
	recorder.Send(ResponseChunk{Type: model.MessageTypeEnd, RequestNum: reqNum})

	var texts []string
	for _, chunk := range drainChunks(out) {
		if chunk.Type == model.MessageTypeChunk {
			texts = append(texts, chunk.Text)
		}
	}
	assert.Equal(t, []string{"One.", "Two."}, texts)
}

// TestResponseRecorderKeepsSentenceSeparators guards against trimming the
// whitespace that separates the emitted sentences: the sentence splitters
// re-join the chunks they receive, so trimming them runs sentences together.
func TestResponseRecorderKeepsSentenceSeparators(t *testing.T) {
	conv := model.NewConversation(1, 0, model.ToolResultLimits{})
	reqNum := conv.AddUserRequest(llms.TextPart("hello"))
	out := make(chan ResponseChunk, 10)
	recorder := &responseRecorder{output: out, conv: conv}

	recorder.Send(ResponseChunk{Type: model.MessageTypeChunk, RequestNum: reqNum, Text: "Hello there. How are you?"})
	recorder.Send(ResponseChunk{Type: model.MessageTypeEnd, RequestNum: reqNum})

	var joined strings.Builder
	for _, chunk := range drainChunks(out) {
		if chunk.Type == model.MessageTypeChunk {
			joined.WriteString(chunk.Text)
		}
	}

	assert.Equal(t, "Hello there. How are you?", joined.String(),
		"joining the forwarded sentences must reproduce the response")
}

func TestResponseRecorderDropsInterruptedResponse(t *testing.T) {
	conv := model.NewConversation(1, 0, model.ToolResultLimits{})
	reqNum := conv.AddUserRequest(llms.TextPart("first request"))
	out := make(chan ResponseChunk, 10)
	recorder := &responseRecorder{output: out, conv: conv}

	recorder.Send(ResponseChunk{Type: model.MessageTypeChunk, RequestNum: reqNum, Text: "interrupted"})
	conv.AddUserRequest(llms.TextPart("second request")) // The user interrupts the response.
	recorder.Send(ResponseChunk{Type: model.MessageTypeEnd, RequestNum: reqNum})

	msgs := conv.State().Messages
	require.NotEmpty(t, msgs)
	for _, msg := range msgs {
		assert.NotEqual(t, llms.ChatMessageTypeAI, msg.Role, "interrupted responses are not recorded")
	}
}

func drainChunks(ch <-chan ResponseChunk) []ResponseChunk {
	chunks := make([]ResponseChunk, 0, 4)

	for {
		select {
		case chunk := <-ch:
			chunks = append(chunks, chunk)
		default:
			return chunks
		}
	}
}

// capturedChatRequests records the chat completion request bodies sent to the LLM.
type capturedChatRequests struct {
	mutex  sync.Mutex
	bodies []string
}

func (c *capturedChatRequests) add(body string) int {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	c.bodies = append(c.bodies, body)
	return len(c.bodies)
}

// messages returns the role and content of the messages of the nth captured request.
func (c *capturedChatRequests) messages(t *testing.T, n int) []struct {
	Role    string `json:"role"`
	Content string `json:"content"`
} {
	t.Helper()

	c.mutex.Lock()
	require.Greater(t, len(c.bodies), n)
	body := c.bodies[n]
	c.mutex.Unlock()

	var req struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &req))
	return req.Messages
}

// sseChatCompletionResponse builds an OpenAI-compatible streaming response with the given content.
func sseChatCompletionResponse(content string) *http.Response {
	chunk := `{"choices":[{"delta":{"content":"` + content + `"}}]}`
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader("data: " + chunk + "\n\ndata: [DONE]\n\n")),
	}
}

// jsonChatCompletionResponse builds an OpenAI-compatible non-streaming response,
// the shape the compaction client expects since it requests without streaming.
func jsonChatCompletionResponse(content string) *http.Response {
	body, err := json.Marshal(map[string]any{
		"choices": []any{map[string]any{
			"message": map[string]string{"role": "assistant", "content": content},
		}},
	})
	if err != nil {
		panic(err)
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(string(body))),
	}
}

// requestKinds classifies the captured LLM requests: compaction by its prompt,
// warmup by the trailing assistant message (real requests end with a user message).
func requestKinds(c *capturedChatRequests) []string {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	kinds := make([]string, 0, len(c.bodies))
	for _, body := range c.bodies {
		if strings.Contains(body, "Extract the topics and facts") {
			kinds = append(kinds, "compaction")
			continue
		}
		var req struct {
			Messages []struct {
				Role string `json:"role"`
			} `json:"messages"`
		}
		kind := "real"
		if err := json.Unmarshal([]byte(body), &req); err == nil && len(req.Messages) > 0 &&
			req.Messages[len(req.Messages)-1].Role == "assistant" {
			kind = "warmup"
		}
		kinds = append(kinds, kind)
	}
	return kinds
}

// drainResponses reads the response stream until it is closed, failing instead of hanging on that never happens.
// It returns all chunks read from the stream.
func drainResponses(t *testing.T, ch <-chan ResponseChunk) []ResponseChunk {
	t.Helper()
	timeout := time.After(15 * time.Second)
	chunks := make([]ResponseChunk, 0, 8)
	for {
		select {
		case chunk, ok := <-ch:
			if !ok {
				return chunks
			}
			chunks = append(chunks, chunk)
		case <-timeout:
			t.Fatal("timed out waiting for the response stream to close")
		}
	}
}

func TestIntroIsNotRecorded(t *testing.T) {
	captured := &capturedChatRequests{}
	llm := LLM{
		LLMConfig: LLMConfig{
			ServerURL: "http://localhost:1",
			APIKey:    "test",
			HTTPClient: doerFunc(func(req *http.Request) (*http.Response, error) {
				b, err := io.ReadAll(req.Body)
				if err != nil {
					return nil, err
				}
				captured.add(string(b))

				return sseChatCompletionResponse("Hello, how can I help you?"), nil
			}),
		},
	}
	conv := model.NewConversation(1, 0, model.ToolResultLimits{})
	requests := make(chan ChatCompletionRequest)
	close(requests)

	completer := &Completer{
		LLM:          llm,
		SystemPrompt: "You are a helpful assistant.",
		IntroPrompt:  "Greet the user.",
	}
	responses, err := completer.Run(context.Background(), requests, conv)
	require.NoError(t, err)
	chunks := drainResponses(t, responses)

	// The LLM request contains the intro instruction as well as the "Hi" user
	// message (LocalAI 4 requires a user message)...
	msgs := captured.messages(t, 0)
	require.Len(t, msgs, 2)
	assert.Equal(t, "system", msgs[0].Role)
	assert.Contains(t, msgs[0].Content, "Greet the user.")
	assert.Equal(t, "user", msgs[1].Role)
	assert.Equal(t, "Hi", msgs[1].Content)

	// ...but neither the "Hi" message nor the greeting may become part of the
	// conversation history.
	history := conv.State().Messages
	assert.Empty(t, history, "the intro must not leave any message in the conversation")

	// The greeting is still streamed to the user.
	var streamed strings.Builder
	for _, chunk := range chunks {
		if chunk.Type == model.MessageTypeChunk {
			streamed.WriteString(chunk.Text)
		}
	}
	assert.Equal(t, "Hello, how can I help you?", streamed.String())

	// The intro is followed by the intro-complete signal so the output
	// publisher can tell clients that the intro has been spoken.
	require.NotEmpty(t, chunks)
	assert.Equal(t, model.SignalIntroComplete, chunks[len(chunks)-1].Signal,
		"the intro response must end with the intro-complete signal")
}

func TestIntroCompleteEmittedWithoutIntro(t *testing.T) {
	captured := &capturedChatRequests{}
	llm := LLM{
		LLMConfig: LLMConfig{
			ServerURL: "http://localhost:1",
			APIKey:    "test",
			HTTPClient: doerFunc(func(req *http.Request) (*http.Response, error) {
				b, err := io.ReadAll(req.Body)
				if err != nil {
					return nil, err
				}
				captured.add(string(b))

				return sseChatCompletionResponse("unused"), nil
			}),
		},
	}
	conv := model.NewConversation(1, 0, model.ToolResultLimits{})
	requests := make(chan ChatCompletionRequest)
	close(requests)

	// No IntroPrompt: there is nothing to speak, so clients may release
	// interruptions right away.
	completer := &Completer{
		LLM:          llm,
		SystemPrompt: "You are a helpful assistant.",
	}
	responses, err := completer.Run(context.Background(), requests, conv)
	require.NoError(t, err)
	chunks := drainResponses(t, responses)

	require.NotEmpty(t, chunks)
	assert.Equal(t, model.SignalIntroComplete, chunks[0].Signal,
		"without an intro the intro-complete signal must be emitted immediately")
}

func TestInterruptedIntroDoesNotMergeIntoFirstUserRequest(t *testing.T) {
	captured := &capturedChatRequests{}
	requests := make(chan ChatCompletionRequest, 1)
	var conv *model.Conversation
	llmConfig := LLMConfig{
		ServerURL: "http://localhost:1",
		APIKey:    "test",
		HTTPClient: doerFunc(func(req *http.Request) (*http.Response, error) {
			b, err := io.ReadAll(req.Body)
			if err != nil {
				return nil, err
			}

			if captured.add(string(b)) == 1 {
				// The user interrupts the greeting before it was recorded,
				// causing the intro response to be dropped as outdated.
				reqNum := conv.AddUserRequest(llms.TextPart("What is the weather?"))
				requests <- ChatCompletionRequest{RequestNum: reqNum}
				close(requests)

				return sseChatCompletionResponse("Hello, how can I help you?"), nil
			}

			return sseChatCompletionResponse("It is sunny today."), nil
		}),
	}
	conv = model.NewConversation(1, 0, model.ToolResultLimits{})

	completer := &Completer{
		LLM:          LLM{LLMConfig: llmConfig},
		Compaction:   &ConversationCompaction{LLMConfig: llmConfig},
		SystemPrompt: "You are a helpful assistant.",
		IntroPrompt:  "Greet the user.",
		Tools:        tools.Noop(),
	}
	responses, err := completer.Run(context.Background(), requests, conv)
	require.NoError(t, err)
	drainResponses(t, responses)

	// The first real request must not merge into the intro's "Hi" message.
	msgs := captured.messages(t, 1)
	require.Len(t, msgs, 2)
	assert.Equal(t, "user", msgs[1].Role)
	assert.Equal(t, "What is the weather?", msgs[1].Content,
		"the first user request must be sent as a separate message")

	history := conv.State().Messages
	require.Len(t, history, 2, "the dropped intro must not leave a user message in the conversation")
	assert.Equal(t, "human: What is the weather?", model.FormatMessage(history[0]))
	assert.Equal(t, "ai: It is sunny today.", model.FormatMessage(history[1]))
}

// TestCompactionSkippedForInterruptedRequest verifies that compaction and
// warmup are skipped for a request interrupted by a newer one, while the
// final request is still compacted.
func TestCompactionSkippedForInterruptedRequest(t *testing.T) {
	captured := &capturedChatRequests{}
	requests := make(chan ChatCompletionRequest, 1)
	var conv *model.Conversation
	llmConfig := LLMConfig{
		ServerURL: "http://localhost:1",
		APIKey:    "test",
		HTTPClient: doerFunc(func(req *http.Request) (*http.Response, error) {
			b, err := io.ReadAll(req.Body)
			if err != nil {
				return nil, err
			}
			body := string(b)
			n := captured.add(body)

			if strings.Contains(body, "Extract the topics and facts") {
				return jsonChatCompletionResponse(`{"topics": [], "facts": []}`), nil
			}
			if n == 1 {
				// The user interrupts the first response with a follow-up.
				reqNum := conv.AddUserRequest(llms.TextPart("Actually, what is the capital of Italy?"))
				requests <- ChatCompletionRequest{RequestNum: reqNum}
				close(requests)

				return sseChatCompletionResponse("Paris."), nil
			}

			return sseChatCompletionResponse("Rome."), nil
		}),
	}
	conv = model.NewConversation(0, 0, model.ToolResultLimits{})
	// Seed enough history that compaction would run if the request were current.
	reqNum := conv.AddUserRequest(llms.TextPart("What is the capital of Germany?"))
	conv.AddAIResponse(reqNum, "The capital of Germany is Berlin.")
	reqNum = conv.AddUserRequest(llms.TextPart("Tell me more about it."))
	conv.AddAIResponse(reqNum, "Berlin is the capital and largest city of Germany.")
	firstReq := conv.AddUserRequest(llms.TextPart("What is the capital of France?"))
	requests <- ChatCompletionRequest{RequestNum: firstReq}

	completer := &Completer{
		LLM:          LLM{LLMConfig: llmConfig},
		Compaction:   &ConversationCompaction{LLMConfig: llmConfig},
		SystemPrompt: "You are a helpful assistant.",
		Tools:        tools.Noop(),
	}
	responses, err := completer.Run(context.Background(), requests, conv)
	require.NoError(t, err)
	drainResponses(t, responses)

	assert.Equal(t, []string{"real", "real", "compaction", "warmup"}, requestKinds(captured),
		"the interrupted request must not be compacted, the final one must be")

	history := conv.State().Messages
	require.Len(t, history, 1, "the final compaction retained the last message")
	assert.Contains(t, model.FormatMessage(history[0]), "Rome.")
}
