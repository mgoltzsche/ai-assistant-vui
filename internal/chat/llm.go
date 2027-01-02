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

	// Note is a synthetic system message carrying fresh status (e.g. the
	// current time), inserted right before the pending user question, see
	// StatusNoteMessages and insertStatusNote. The completion loop drops it
	// as soon as real tool results are pending: as the freshest message it
	// would otherwise compete with the tool results the model is supposed to
	// reconcile.
	Note []llms.MessageContent
}

// insertStatusNote places the status note right before the last user message
// so the request still ends with the pending user question: models are trained
// to answer the trailing user turn, and a note appended behind it buries the
// question under a system turn (measured with qwen3: the model echoed the
// previous answer instead of answering the new question). Falls back to
// appending when the messages hold no user message.
func insertStatusNote(messages, note []llms.MessageContent) []llms.MessageContent {
	if len(note) == 0 {
		return messages
	}

	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == llms.ChatMessageTypeHuman {
			out := make([]llms.MessageContent, 0, len(messages)+len(note))
			out = append(out, messages[:i]...)
			out = append(out, note...)
			out = append(out, messages[i:]...)
			return out
		}
	}

	return append(messages, note...)
}

type LLM struct {
	LLMConfig

	Temperature float64
	MaxTokens   int
	MaxTurns    int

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
		httpClient = &chatTemplateKwargsDoer{
			delegate: &statusErrorDoer{delegate: c.HTTPClient},
			kwargs:   chatTemplateKwargs,
		}
	}
	llm, err := openai.New(
		openai.WithHTTPClient(httpClient),
		openai.WithBaseURL(c.ServerURL),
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

		err := c.createChatCompletion(ctx, reqNum, systemPrompt, fns, conv, ch, transient, false)
		if err == nil {
			return nil
		}

		if ctx.Err() != nil {
			return ctx.Err()
		}

		if _, ok := err.(*reconcileError); ok {
			// A real tool result is now the most recent context. Drop the status
			// note: as the freshest message it would compete with the tool
			// results this turn is supposed to reconcile.
			transient.Note = nil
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
// the next real request, a status note appended here would never recur.
func (c *LLM) WarmupChatCompletion(ctx context.Context, reqNum int64, systemPrompt string, toolDefs []tools.Tool, conv *model.Conversation) error {
	if err := c.ensureLLM(); err != nil {
		return err
	}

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
	_, err := c.generateContent(ctx, reqNum, systemPrompt, fns, conv, ResponseChan(ignore), TransientMessages{}, true)

	return err
}

// warmup marks the completion as a cache warmup request, which is only logged
// differently: it is dropped after the first token.
func (c *LLM) createChatCompletion(ctx context.Context, reqNum int64, systemPrompt string, fns *tools.CallLoopPreventingProvider, conv *model.Conversation, ch ResponseSink, transient TransientMessages, warmup bool) error {
	if conv.RequestCounter() > reqNum {
		return nil // skip outdated request (user requested something else)
	}

	toolCalls, err := c.generateContent(ctx, reqNum, systemPrompt, fns, conv, ch, transient, warmup)
	if err != nil {
		return err
	}

	if len(toolCalls) > 0 {
		for _, call := range toolCalls {
			if call.Type != "function" || call.FunctionCall == nil {
				slog.Warn(fmt.Sprintf("ignoring unsupported tool call: %#v", call))
				continue
			}

			if conv.RequestCounter() > reqNum {
				return nil // skip outdated request (user requested something else)
			}

			err := handleToolCall(ctx, call, reqNum, fns, conv, ch)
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

func (c *LLM) generateContent(ctx context.Context, reqNum int64, systemPrompt string, fns *tools.CallLoopPreventingProvider, conv *model.Conversation, ch ResponseSink, transient TransientMessages, warmup bool) ([]llms.ToolCall, error) {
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

	messages := conv.Messages(systemPrompt)
	messages = append(messages, transient.Always...)
	messages = insertStatusNote(messages, transient.Note)

	printMessages(messages)

	// Per-stage latency tracking: reqStart is set right before the request goes
	// out, firstToken marks the arrival of the first streamed chunk.
	var reqStart time.Time
	firstToken := false

	streamingFunc := func(_ context.Context, chunk []byte) error {
		c.emitResponseChunk(string(chunk), reqNum, ch)
		return nil
	}
	// The guard uses the callable tools: the model can still emit a call for a
	// tool it was not offered (e.g. one its system prompt mentions), and the
	// JSON deltas of that call must never be read aloud just because no tool
	// was declared.
	if len(functions) > 0 {
		functionCalled := false

		streamingFunc = func(_ context.Context, chunk []byte) error {
			if chunkStr := string(chunk); !isToolCallChunk(chunkStr) {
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

			// The chunk carries a tool call delta. The call itself is taken from the
			// completed response below: the chunks are deltas that only add up to the
			// full arguments once accumulated, which the provider already did.
			functionCalled = true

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

		if !firstToken {
			firstToken = true
			slog.Debug("llm: first token received", "reqNum", reqNum, "warmup", warmup, "timeToFirstToken", time.Since(reqStart))
		}

		slog.Debug(fmt.Sprintf("received chunk %q", string(chunk)))

		return streamingFunc(ctx, chunk)
	}

	reqStart = time.Now()

	resp, err := c.llm.GenerateContent(ctx,
		messages,
		llms.WithStreamingFunc(streamingFuncWrapper),
		//llms.WithTools(toTools(llmFunctions)),
		llms.WithFunctions(llmFunctions),
		llms.WithTemperature(c.Temperature),
		llms.WithMaxTokens(c.MaxTokens),
		llms.WithPromptCaching(true),
	)

	if errors.Is(err, context.Canceled) {
		// The stream was cancelled, e.g. because the user spoke again: the response
		// is incomplete, so its tool calls must not be executed.
		return nil, nil
	}

	slog.Debug("llm: completion finished", "reqNum", reqNum, "warmup", warmup, "duration", time.Since(reqStart))

	warnOnTruncatedCompletion(resp, c.MaxTokens)

	return responseToolCalls(resp), err
}

// warnOnTruncatedCompletion logs completions that hit the completion token
// limit: they end mid answer or mid tool call, and a tool call whose arguments
// were cut off is discarded later as incomplete.
func warnOnTruncatedCompletion(resp *llms.ContentResponse, maxTokens int) {
	if resp == nil {
		return
	}

	for _, choice := range resp.Choices {
		if choice != nil && choice.StopReason == "length" {
			slog.Warn("chat completion hit the completion token limit, the answer or tool call may be cut off",
				"maxCompletionTokens", maxTokens)
		}
	}
}

// responseToolCalls returns the tool calls the model asked for. The provider
// accumulates the streamed argument deltas into the completed response, unlike
// the chunks passed to the streaming callback, which are deltas only.
func responseToolCalls(resp *llms.ContentResponse) []llms.ToolCall {
	if resp == nil {
		return nil
	}

	var calls []llms.ToolCall
	for _, choice := range resp.Choices {
		if choice == nil {
			continue
		}

		calls = append(calls, choice.ToolCalls...)
	}

	return calls
}

// isToolCallChunk reports whether a streamed chunk carries tool calls instead of
// answer text. Providers pass the tool call deltas of a streamed completion as
// JSON arrays through the streaming callback. llms.ToolCall is not used for the
// probe: it only unmarshals the shape of a completed message, not the deltas.
func isToolCallChunk(chunk string) bool {
	if !strings.HasPrefix(chunk, "[{") {
		return false
	}

	var deltas []struct {
		Type         string `json:"type"`
		FunctionCall *struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	}

	return json.Unmarshal([]byte(chunk), &deltas) == nil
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
		Text:       chunk,
	})
}

type reconcileError struct {
	error
}

func handleToolCall(ctx context.Context, toolCall llms.ToolCall, reqNum int64, fns *tools.CallLoopPreventingProvider, conv *model.Conversation, ch ResponseSink) error {
	call := toolCall.FunctionCall

	// The stored arguments must always be a JSON object: llama.cpp re-parses the
	// arguments of every tool call in the history while it renders the chat
	// template and answers HTTP 500 otherwise, which would make every later
	// request fail. A provider may omit them for a tool without parameters, and
	// a completion that hit its token limit mid call leaves a truncated string
	// such as "{" behind.
	switch args := strings.TrimSpace(call.Arguments); {
	case args == "":
		call.Arguments = "{}"
	case !isJSONObject(args):
		call.Arguments = "{}"
		slog.Warn("discarding tool call with incomplete arguments", "tool", call.Name, "arguments", args)
		conv.AddToolCallResponse(reqNum, toolCall, "ERROR: the tool call was cut off before its arguments were complete. Call it again with all required arguments filled in, or answer without calling the tool.")
		return nil
	default:
		call.Arguments = args
	}

	callAllowed, err := fns.IsToolCallAllowed(call)
	if err != nil {
		return fmt.Errorf("deduplicate tool call: %w", err)
	}

	if !callAllowed {
		// Re-request chat completion without the now banned tool
		return fmt.Errorf("repeating tool call %q is not allowed", call.Name)
	}

	infos := []string{fmt.Sprintf("Let me use my %q tool.", call.Name)}
	for _, sentence := range infos {
		ch.Send(ResponseChunk{
			Type:       model.MessageTypeChunk,
			RequestNum: reqNum,
			Text:       sentence,
			UserOnly:   true,
		})
	}

	toolStart := time.Now()
	result, err := callTool(ctx, toolCall, fns)
	slog.Debug("tool: call completed", "tool", call.Name, "duration", time.Since(toolStart))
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

// isJSONObject reports whether s is a JSON object, the shape the arguments of a
// tool call must have to be replayable in a later request.
func isJSONObject(s string) bool {
	var obj map[string]interface{}
	return json.Unmarshal([]byte(s), &obj) == nil
}
