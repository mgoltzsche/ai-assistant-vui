package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/mgoltzsche/ai-assistant-vui/internal/model"
	"github.com/mgoltzsche/ai-assistant-vui/internal/tools"
	"github.com/tmc/langchaingo/llms"
	"github.com/tmc/langchaingo/llms/openai"
)

type ResponseChunk = model.Message

// ResponseSink receives the response chunks of a chat completion.
type ResponseSink interface {
	Send(ResponseChunk)
}

// ResponseChan adapts a channel of response chunks to a ResponseSink.
type ResponseChan chan<- ResponseChunk

func (c ResponseChan) Send(chunk ResponseChunk) { c <- chunk }

type ResponseDelegated struct {
	error
}

func IsResponseDelegated(err error) bool {
	var e *ResponseDelegated
	return errors.As(err, &e)
}

type LLMConfig struct {
	ServerURL  string
	APIKey     string
	Model      string
	HTTPClient HTTPDoer
}

// TransientMessages are appended to the message history of the LLM requests of
// one chat completion without being recorded in the conversation.
type TransientMessages struct {
	// Always is appended to every LLM request of the completion, e.g. to satisfy
	// APIs that require a user message (LocalAI 4) without polluting the history.
	Always []llms.MessageContent

	// Prefill is a synthetic tool call + result pair that answers the pending
	// user question up front, e.g. the current time. The completion loop drops it
	// as soon as real tool results are pending: as the most recent tool result it
	// would otherwise be answered instead of the real tool results.
	Prefill []llms.MessageContent
}

type LLM struct {
	LLMConfig

	Temperature         float64
	FrequencyPenalty    float64
	MaxTokens           int
	StripResponsePrefix string
	MaxTurns            int

	llm llms.LLM
}

type HTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

// ensureLLM lazily creates the underlying langchaingo client. It is shared by
// ChatCompletion and WarmupChatCompletion so either can be the first call.
func (c *LLM) ensureLLM() error {
	if c.llm != nil {
		return nil
	}

	httpClient := HTTPDoer(c.HTTPClient)
	if httpClient != nil {
		httpClient = &statusErrorDoer{delegate: c.HTTPClient}
	}
	llm, err := openai.New(
		openai.WithHTTPClient(httpClient),
		openai.WithBaseURL(c.ServerURL+"/v1"),
		openai.WithToken(c.APIKey),
		openai.WithModel(c.Model),
	)
	if err != nil {
		return err
	}

	c.llm = llm
	return nil
}

// ChatCompletion runs the chat completion for the given conversation until the response is complete.
// The transient messages are appended to the message history of each LLM request without being
// recorded in the conversation, see TransientMessages.
func (c *LLM) ChatCompletion(ctx context.Context, reqNum int64, systemPrompt string, fn []tools.Tool, conv *model.Conversation, ch ResponseSink, transient TransientMessages) error {
	if err := c.ensureLLM(); err != nil {
		return err
	}

	if len(fn) > 0 {
		// Add an answer function when there are functions defined.
		// This is because the LLM tries to call it anyway and returns an error if the function doesn't exist.
		// It happens since using LocalAI 4 and qwen3.
		fn = append(fn, &answerTool{
			RequestNum: reqNum,
			Ch:         ch,
		})
	}

	// TODO: align [SAY]
	fns := tools.NewCallLoopPreventingProvider(fn)
	// TODO: add function to let the LLM say something to the user while using tools?
	// On the the one hand this might provide good UX when the LLM provides dynamic feedback (alternative to a reasoning argument).
	// On the other hand the client could require the LLM to always respond with a function call - no special cases, no accidental reading of function call JSON aloud and function call JSON would always be parsed via StreamingFunc.
	// => turned out not to be great since latency was increased the often the AI said that it would look something up without actually doing it.
	/*fns := functions.NewCallLoopPreventingProvider(&ResponseFunctionProvider{
		Delegate:   c.Functions,
		RequestNum: reqNum,
		Ch:         ch,
	})*/
	turn := 0
	var transientRetries, overflowRetries, errorRetries int

	for {
		turn++

		if c.MaxTurns > 0 && turn > c.MaxTurns {
			slog.Warn(fmt.Sprintf("maximum LLM conversation turns of %d was exceeded for the request", c.MaxTurns))

			fns = tools.NewCallLoopPreventingProvider(nil)
		}

		err := c.createChatCompletion(ctx, reqNum, systemPrompt, fns, conv, ch, transient)
		if err == nil {
			return nil
		}

		if ctx.Err() != nil {
			return ctx.Err()
		}

		if _, ok := err.(*reconcileError); ok {
			// A real tool result is now the most recent context. Drop the synthetic
			// prefill: as the freshest tool result it would be answered instead of
			// the real tool results this turn is supposed to reconcile.
			transient.Prefill = nil
			continue // tool call round-trip, request the next completion
		}

		slog.Warn(err.Error())

		errorRetries++
		if errorRetries > maxErrorRetries {
			return fmt.Errorf("chat completion failed after %d retries: %w", errorRetries-1, err)
		}

		if IsContextOverflow(err) {
			if overflowRetries >= maxOverflowRetries || !conv.TrimMessages(1) {
				return fmt.Errorf("chat completion failed: conversation exceeds the model context size, trimming did not help: %w", err)
			}
			overflowRetries++
			slog.Warn("trimmed conversation history to reduce the context size")
			continue
		}

		if isPermanentError(err) {
			return fmt.Errorf("chat completion failed: %w", err)
		}

		if isTransientError(err) {
			if transientRetries >= maxTransientRetries {
				return fmt.Errorf("chat completion failed after %d retries: %w", transientRetries, err)
			}
			transientRetries++
			select {
			case <-time.After(time.Duration(transientRetries) * time.Second):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		// Other errors (e.g. failed tool calls) are retried as before,
		// bounded by the general error budget and the MaxTurns tool stripping.
	}
}

const (
	maxErrorRetries     = 8 // general budget for non-reconcile errors per request
	maxTransientRetries = 3 // retries for 429/5xx errors with backoff
	maxOverflowRetries  = 2 // trim-and-retry attempts on context size overflow
)

// WarmupChatCompletion requests a completion that is dropped after the first
// token, in order to warm up the inference server's cache for the given
// conversation and tool definitions.
// It takes no transient messages: only the conversation history is shared with
// the next real request, a synthetic prefill appended here would never recur.
func (c *LLM) WarmupChatCompletion(ctx context.Context, reqNum int64, systemPrompt string, toolDefs []tools.Tool, conv *model.Conversation) error {
	if err := c.ensureLLM(); err != nil {
		return err
	}

	// TODO: differentiate logs of warmup requests from real ones somehow.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	ignore := make(chan ResponseChunk)
	defer close(ignore)
	go func() {
		for _ = range ignore {
			// cancel after first token since we just want to populate the cache for the new message history
			cancel()
		}
	}()

	fns := tools.NewCallLoopPreventingProvider(toolDefs)
	_, err := c.generateContent(ctx, reqNum, systemPrompt, fns, conv, ResponseChan(ignore), TransientMessages{})

	return err
}

func (c *LLM) createChatCompletion(ctx context.Context, reqNum int64, systemPrompt string, fns *tools.CallLoopPreventingProvider, conv *model.Conversation, ch ResponseSink, transient TransientMessages) error {
	if conv.RequestCounter() > reqNum {
		return nil // skip outdated request (user requested something else)
	}

	toolCalls, err := c.generateContent(ctx, reqNum, systemPrompt, fns, conv, ch, transient)
	if err != nil {
		return err
	}

	if len(toolCalls) > 0 {
		toolCalls = mergeToolCalls(toolCalls)

		for _, call := range toolCalls {
			if call.Type != "function" || call.FunctionCall == nil {
				slog.Warn(fmt.Sprintf("ignoring unsupported tool call: %#v", call))
				continue
			}

			if conv.RequestCounter() > reqNum {
				return nil // skip outdated request (user requested something else)
			}

			err := handleToolCall(ctx, call.ToolCall(), reqNum, fns, conv, ch)
			if err != nil {
				if IsResponseDelegated(err) {
					// TODO: support using multiple agents/request (one for each task, e.g. change volume AND research sth)
					return nil // toolified agent answered to the user directly
				}

				return fmt.Errorf("failed to call tool %q: %w", call.FunctionCall.Name, err)
			}
		}

		return &reconcileError{fmt.Errorf("needs reconciliation")}
	}

	return nil
}

func (c *LLM) generateContent(ctx context.Context, reqNum int64, systemPrompt string, fns *tools.CallLoopPreventingProvider, conv *model.Conversation, ch ResponseSink, transient TransientMessages) ([]aiToolCall, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	conv.AddCancelFunc(cancel)

	functions, err := fns.Tools(ctx)
	if err != nil {
		return nil, fmt.Errorf("get available tools: %w", err)
	}

	llmFunctions := make([]llms.FunctionDefinition, len(functions))
	for i, f := range functions {
		llmFunctions[i] = f.Definition()
	}

	toolCalls := make([]aiToolCall, 0, 10)
	messages := conv.Messages(systemPrompt)
	messages = append(messages, transient.Always...)
	messages = append(messages, transient.Prefill...)

	printMessages(messages)

	streamingFunc := func(_ context.Context, chunk []byte) error {
		c.emitResponseChunk(string(chunk), reqNum, ch)
		return nil
	}
	if len(llmFunctions) > 0 {
		functionCalled := false

		streamingFunc = func(_ context.Context, chunk []byte) error {
			if chunkStr := string(chunk); !strings.HasPrefix(chunkStr, "[{") {
				if functionCalled {
					// Some inference providers return an error as regular chunk afterwards,
					// e.g. "Internal error: no action received from LLM, without a message, computing a reply"
					// or the answer in addition to an 'answer' function call.
					slog.Warn("ignoring unexpected chunk after function call", "chunk", chunk)
				} else {
					c.emitResponseChunk(chunkStr, reqNum, ch)
				}

				return nil
			}

			addToolCalls := make([]aiToolCall, 0, 1)

			err := json.Unmarshal(chunk, &addToolCalls)
			if err != nil {
				slog.Warn("failed to parse tool calls from chunk", "err", err, "chunk", chunk)
				c.emitResponseChunk(string(chunk), reqNum, ch)

				return nil
			}

			functionCalled = true

			toolCalls = append(toolCalls, addToolCalls...)

			return nil
		}
	}

	streamingFuncWrapper := func(ctx context.Context, chunk []byte) error {
		if conv.RequestCounter() > reqNum {
			// Cancel response stream if request is outdated (user requested something else)
			cancel()
			return nil
		}

		if len(chunk) == 0 {
			return nil
		}

		slog.Debug(fmt.Sprintf("received chunk %q", string(chunk)))

		return streamingFunc(ctx, chunk)
	}

	_, err = c.llm.GenerateContent(ctx,
		messages,
		llms.WithStreamingFunc(streamingFuncWrapper),
		//llms.WithTools(toTools(llmFunctions)),
		llms.WithFunctions(llmFunctions),
		llms.WithTemperature(c.Temperature),
		llms.WithFrequencyPenalty(c.FrequencyPenalty),
		llms.WithMaxTokens(c.MaxTokens),
		llms.WithPromptCaching(true),
		llms.WithThinkingMode(llms.ThinkingModeNone),
		llms.WithMetadata(map[string]any{
			"enable_thinking": "false",
		}),
	)

	if errors.Is(err, context.Canceled) {
		return toolCalls, nil
	}

	return toolCalls, err
}

/*func toTools(functions []llms.FunctionDefinition) []llms.Tool {
	if len(functions) == 0 {
		return nil
	}

	tools := make([]llms.Tool, len(functions))

	for i, fn := range functions {
		fun := fn
		tools[i] = llms.Tool{
			Type:     "function",
			Function: &fun,
		}
	}

	return tools
}*/

func (c *LLM) emitResponseChunk(chunk string, reqNum int64, ch ResponseSink) {
	ch.Send(ResponseChunk{
		Type:       model.MessageTypeChunk,
		RequestNum: reqNum,
		Text:       trimResponsePrefix(chunk, c.StripResponsePrefix),
	})
}

// trimResponsePrefix removes the assistant's echoed name prefix (e.g. "Jarvis:")
// from a response chunk. Matching is case-insensitive because the model tends to
// capitalize the name freely.
func trimResponsePrefix(chunk, prefix string) string {
	if prefix == "" || len(chunk) < len(prefix) || !strings.EqualFold(chunk[:len(prefix)], prefix) {
		return chunk
	}

	return strings.TrimLeft(chunk[len(prefix):], " ")
}

type reconcileError struct {
	error
}

func handleToolCall(ctx context.Context, toolCall llms.ToolCall, reqNum int64, fns *tools.CallLoopPreventingProvider, conv *model.Conversation, ch ResponseSink) error {
	call := toolCall.FunctionCall

	callAllowed, err := fns.IsToolCallAllowed(call)
	if err != nil {
		return fmt.Errorf("deduplicate tool call: %w", err)
	}

	if !callAllowed {
		// Re-request chat completion without the now banned tool
		return fmt.Errorf("repeating tool call %q is not allowed", call.Name)
	}

	if toolCall.FunctionCall.Name != "answer" {
		infos := []string{fmt.Sprintf("Let me use my %q tool.", call.Name)}
		for _, sentence := range infos {
			ch.Send(ResponseChunk{
				Type:       model.MessageTypeChunk,
				RequestNum: reqNum,
				Text:       sentence,
				UserOnly:   true,
			})
		}
	}

	result, err := callTool(ctx, toolCall, fns)
	if err != nil {
		if IsResponseDelegated(err) {
			return err
		}

		msg := fmt.Sprintf("failed to call tool %q: %s", call.Name, err)
		result = fmt.Sprintf("ERROR: %s", msg)

		slog.Warn(msg)
	}

	conv.AddToolCallResponse(reqNum, toolCall, result)

	return nil
}

func callTool(ctx context.Context, call llms.ToolCall, fns *tools.CallLoopPreventingProvider) (string, error) {
	slog.Debug(fmt.Sprintf("%s tool call %s with args %#v", call.FunctionCall.Name, call.ID, call.FunctionCall.Arguments))

	fnList, err := fns.Tools(ctx)
	if err != nil {
		return "", err
	}

	fn, err := tools.FindByName(call.FunctionCall.Name, fnList)
	if err != nil {
		return "", err
	}

	err = validateFunctionCallArgs(call.FunctionCall.Arguments, fn.Definition())
	if err != nil {
		return "", err
	}

	functionCallResult, err := fn.Call(ctx, call.FunctionCall.Arguments)
	if err != nil {
		return "", err
	}

	functionCallResult = strings.TrimSpace(functionCallResult)

	if functionCallResult == "" {
		return "", errors.New("tool call returned empty result")
	}

	result := ""
	if len(functionCallResult) > 0 {
		result = strings.ReplaceAll("\n"+functionCallResult, "\n", "\n\t")
	}

	slog.Debug(fmt.Sprintf("%s tool result: %s", call.FunctionCall.Name, result))

	return result, nil
}

var whitespaceRegex = regexp.MustCompile(`\s+`)

func printMessages(messages []llms.MessageContent) {
	msgs := make([]string, 0, len(messages))

	for i, m := range messages {
		content := model.FormatMessage(m)
		if len(content) > 140 {
			content = content[:140] + "..."
		}

		content = strings.ReplaceAll(content, "\n", " ")
		content = whitespaceRegex.ReplaceAllString(content, " ")

		msgs = append(msgs, fmt.Sprintf("\n\t%d. %s", i, content))
	}

	slog.Debug(fmt.Sprintf("requesting chat completion for message history: %s", strings.Join(msgs, "")))
}

func validateFunctionCallArgs(args string, paramDefinition llms.FunctionDefinition) error {
	if len(args) == 0 {
		return errors.New("function called with empty arguments")
	}

	// TODO: validate parameters

	return nil
}

func mergeToolCalls(calls []aiToolCall) []aiToolCall {
	callMap := make(map[string]aiToolCall, len(calls))
	ids := make([]string, 0, len(calls))
	result := make([]aiToolCall, 0, len(calls))

	for _, call := range calls {
		if call.FunctionCall == nil {
			continue
		}

		if lastCall, ok := callMap[call.ID]; ok {
			if lastCall.FunctionCall.Name != "" {
				call.FunctionCall.Name = lastCall.FunctionCall.Name
			}
			if lastCall.FunctionCall.Arguments != "" {
				call.FunctionCall.Arguments = lastCall.FunctionCall.Arguments
			}
		} else {
			ids = append(ids, call.ID)
		}

		callMap[call.ID] = call
	}

	for _, id := range ids {
		result = append(result, callMap[id])
	}

	return result
}

type aiToolCall struct {
	ID           string        `json:"id"`
	Type         string        `type:"type"`
	FunctionCall *functionCall `json:"function,omitempty"`
}

func (c *aiToolCall) ToolCall() llms.ToolCall {
	return llms.ToolCall{
		ID:   c.ID,
		Type: c.Type,
		FunctionCall: &llms.FunctionCall{
			Name:      c.FunctionCall.Name,
			Arguments: c.FunctionCall.Arguments,
		},
	}
}

type functionCall struct {
	Name      string `json:"name"`
	Arguments string `Json:"arguments"`
}
