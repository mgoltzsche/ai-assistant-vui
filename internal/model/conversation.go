package model

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/tmc/langchaingo/llms"
	"gopkg.in/yaml.v3"

	"github.com/mgoltzsche/ai-assistant-vui/internal/textutil"
)

type StructuredConversationState struct {
	Topics FadingTopics `json:"topics"`
	Facts  []string     `json:"facts"`
	//Conclusions []string `json:"conclusions"`
	//PendingDiscussions []string `json:"pendingDiscussions"`
}

type ConversationState struct {
	// RequestNum is the conversation's request counter at the time the state
	// was snapshotted. SetState uses it to reject states that were taken
	// before more recent requests, e.g. by a compaction that ran concurrently
	// to a new user request.
	RequestNum int64
	Messages   []llms.MessageContent
	StructuredConversationState
}

type Conversation struct {
	requestCounter int64
	cancelFuncs    []context.CancelFunc
	state          ConversationState
	toolLimits     ToolResultLimits
	mutex          sync.Mutex
}

// ToolResultLimits bounds the size of tool call results stored in a conversation
// to keep requests within the model's context size. Zero values disable the limit.
type ToolResultLimits struct {
	MaxChars      int // maximum size of a single tool result
	MaxTotalChars int // maximum total size of all stored tool results, oldest results are truncated first
}

func FormatMessage(m llms.MessageContent) string {
	return fmt.Sprintf("%s: %s", m.Role, formatMessageParts(m.Parts))
}

func formatMessageParts(parts []llms.ContentPart) string {
	strs := make([]string, len(parts))

	for i, p := range parts {
		switch part := p.(type) {
		case llms.TextContent:
			strs[i] = part.Text
		case llms.ToolCall:
			strs[i] = fmt.Sprintf("{%s %s(%s)}", part.ID[:5], part.FunctionCall.Name, part.FunctionCall.Arguments)
		case llms.ToolCallResponse:
			strs[i] = fmt.Sprintf("&%s %q", part.ToolCallID[:5], part.Content)
		case llms.BinaryContent:
			strs[i] = "[binary]"
		default:
			strs[i] = fmt.Sprintf("%T%v", p, p)
		}
	}

	return strings.Join(strs, "")
}

func NewConversation(reqNum int64, topicFadeDuration time.Duration, toolLimits ToolResultLimits) *Conversation {
	messages := make([]llms.MessageContent, 0, 50)

	return &Conversation{
		requestCounter: reqNum,
		state: ConversationState{
			RequestNum: reqNum,
			Messages:   messages,
			StructuredConversationState: StructuredConversationState{
				Topics: NewFadingTopics(topicFadeDuration),
			},
		},
		toolLimits: toolLimits,
	}
}

func (c *Conversation) AddCancelFunc(fn context.CancelFunc) {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	c.cancelFuncs = append(c.cancelFuncs, fn)
}

// AddCancelFuncIfCurrent registers the cancel func unless a newer user request
// than reqNum has already arrived, reporting whether it was registered.
// AddUserRequest only cancels funcs registered before it, so late registrations
// would never be cancelled; the check is atomic with the registration.
func (c *Conversation) AddCancelFuncIfCurrent(reqNum int64, fn context.CancelFunc) bool {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	if c.requestCounter > reqNum {
		return false
	}

	c.cancelFuncs = append(c.cancelFuncs, fn)
	return true
}

func (c *Conversation) RequestCounter() int64 {
	return c.requestCounter
}

func (c *Conversation) State() ConversationState {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	// Stamp the snapshot with the current request counter so that SetState
	// can detect states that were taken before more recent requests.
	state := c.state
	state.RequestNum = c.requestCounter
	// Copy the messages so the snapshot doesn't share the live slice's
	// backing array, concurrent appends to the conversation would
	// otherwise mutate the snapshot and race with reads from it.
	state.Messages = copyMessages(state.Messages)

	return state
}

func (c *Conversation) SetState(state ConversationState) {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	if state.RequestNum != c.requestCounter {
		slog.Debug("ignoring outdated conversation state", "stateRequestNum", state.RequestNum, "requestCounter", c.requestCounter)
		return
	}

	slog.Debug("update conversation state", "state", state)

	// Copy the messages so the stored state doesn't alias the caller's slice,
	// which may still be appended to after this call, e.g. by a compaction
	// that keeps working with its snapshot.
	state.Messages = copyMessages(state.Messages)

	c.state = state
}

// copyMessages returns a copy of msgs with its own backing array, nil is preserved.
func copyMessages(msgs []llms.MessageContent) []llms.MessageContent {
	if msgs == nil {
		return nil
	}
	result := make([]llms.MessageContent, len(msgs))
	copy(result, msgs)
	return result
}

func (c *Conversation) AddUserRequest(msgContent llms.ContentPart) int64 {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	c.requestCounter++
	// Keep the state's request number in sync with the request counter,
	// it identifies the request the state is based on.
	c.state.RequestNum = c.requestCounter

	for _, cancel := range c.cancelFuncs {
		cancel()
	}

	c.cancelFuncs = nil

	msg := llms.MessageContent{
		Role:  llms.ChatMessageTypeHuman,
		Parts: []llms.ContentPart{msgContent},
	}
	msgStr := formatMessageParts(msg.Parts)

	slog.Info(fmt.Sprintf("user request: %s", strings.TrimSpace(msgStr)))

	c.addMessage(c.requestCounter, msg)

	return c.requestCounter
}

func (c *Conversation) AddAIResponse(requestNum int64, msg string) bool {
	if len(msg) == 0 {
		return false
	}

	c.mutex.Lock()
	defer c.mutex.Unlock()

	if c.addMessage(requestNum, llms.TextParts(llms.ChatMessageTypeAI, msg)) {
		slog.Info(fmt.Sprintf("assistant: %s", strings.TrimSpace(msg)))
		return true
	}

	return false
}

func (c *Conversation) AddToolCallResponse(requestNum int64, call llms.ToolCall, result string) {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	if c.requestCounter > requestNum {
		// ignore response from an outdated request
		return
	}

	// Remove emoji from tool results (e.g. weather icons or scraped web content)
	// so they don't prime the model to respond with emoji.
	result = textutil.RemoveEmoji(result)

	if c.toolLimits.MaxChars > 0 {
		result = TruncateMiddle(result, c.toolLimits.MaxChars)
	}

	c.state.Messages = append(c.state.Messages,
		llms.MessageContent{
			Role:  llms.ChatMessageTypeAI,
			Parts: []llms.ContentPart{call},
		},
		llms.MessageContent{
			Role: llms.ChatMessageTypeTool,
			Parts: []llms.ContentPart{llms.ToolCallResponse{
				ToolCallID: call.ID,
				Name:       call.FunctionCall.Name,
				Content:    result,
			}},
		})

	c.enforceToolResultBudget()
}

// enforceToolResultBudget truncates the oldest tool call results when the total size
// of all stored results exceeds the configured budget. Expects the mutex to be held.
func (c *Conversation) enforceToolResultBudget() {
	if c.toolLimits.MaxTotalChars <= 0 {
		return
	}

	remaining := c.toolLimits.MaxTotalChars
	for i := len(c.state.Messages) - 1; i >= 0; i-- {
		msg := c.state.Messages[i]
		if msg.Role != llms.ChatMessageTypeTool {
			continue
		}
		for j, part := range msg.Parts {
			resp, ok := part.(llms.ToolCallResponse)
			if !ok {
				continue
			}
			if len(resp.Content) > remaining {
				if remaining > minToolResultKeepChars {
					resp.Content = TruncateMiddle(resp.Content, remaining)
				} else {
					resp.Content = "[truncated]"
				}
				msg.Parts[j] = resp
			}
			remaining -= len(resp.Content)
			if remaining < 0 {
				remaining = 0
			}
		}
	}
}

// minToolResultKeepChars is the minimum content a tool result keeps when squeezed by the
// total budget, before it is replaced by a placeholder entirely.
const minToolResultKeepChars = 200

// TrimMessages removes older messages keeping the last keepLast ones in order to
// reduce the request size after a context size overflow.
// Leading tool responses whose tool call was trimmed away are dropped as well.
// It reports whether anything was removed.
func (c *Conversation) TrimMessages(keepLast int) bool {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	if keepLast < 1 {
		keepLast = 1
	}
	if len(c.state.Messages) <= keepLast {
		return false
	}

	trimmed := c.state.Messages[len(c.state.Messages)-keepLast:]
	for len(trimmed) > 1 && trimmed[0].Role == llms.ChatMessageTypeTool {
		trimmed = trimmed[1:]
	}

	c.state.Messages = trimmed

	return true
}

// TruncateMiddle shortens s to at most maxChars characters keeping the head and the
// tail separated by a truncation marker, splitting at character (rune) boundaries.
func TruncateMiddle(s string, maxChars int) string {
	if maxChars <= 0 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxChars {
		return s
	}

	marker := []rune(fmt.Sprintf("\n[...truncated %d characters...]\n", len(runes)-maxChars))
	keep := maxChars - len(marker)
	if keep <= 0 {
		return string(runes[:maxChars])
	}
	head := keep * 7 / 10
	if head < 1 {
		head = 1
	}
	tail := keep - head

	return string(runes[:head]) + string(marker) + string(runes[len(runes)-tail:])
}

func (c *Conversation) addMessage(requestNum int64, msg llms.MessageContent) bool {
	if c.requestCounter > requestNum {
		// ignore response from an outdated request
		return false
	}

	messages := c.state.Messages

	if len(messages) > 0 && messages[len(messages)-1].Role == msg.Role {
		last := &messages[len(messages)-1]
		if needsWhitespaceSeparator(last.Parts, msg.Parts) {
			last.Parts = append(last.Parts, llms.TextPart(" "))
		}
		last.Parts = append(last.Parts, msg.Parts...)
	} else {
		messages = append(messages, msg)
	}

	c.state.Messages = messages

	return true
}

// needsWhitespaceSeparator reports whether appending the added parts after the
// existing ones would run two text parts together, e.g. when two consecutive
// user requests are merged into a single human message.
func needsWhitespaceSeparator(existing, added []llms.ContentPart) bool {
	if len(existing) == 0 || len(added) == 0 {
		return false
	}
	last, ok := existing[len(existing)-1].(llms.TextContent)
	if !ok {
		return false
	}
	first, ok := added[0].(llms.TextContent)
	if !ok {
		return false
	}
	lastRune, _ := utf8.DecodeLastRuneInString(last.Text)
	firstRune, _ := utf8.DecodeRuneInString(first.Text)
	return !unicode.IsSpace(lastRune) && !unicode.IsSpace(firstRune)
}

func toolCallID(msg llms.MessageContent) string {
	for _, part := range msg.Parts {
		if call, ok := part.(llms.ToolCall); ok && call.Type == "function" {
			return call.ID
		}
	}
	return ""
}

// Messages returns the message history prefixed with a system message
// built from the given systemPrompt and the current conversation state.
func (c *Conversation) Messages(systemPrompt string) []llms.MessageContent {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	// Drop topics that faded away since the last compaction, e.g. during a longer pause.
	c.state.Topics.Prune(time.Now())

	msgs := c.state.Messages
	msgContents := make([]llms.MessageContent, len(msgs)+1)

	stateYAML, err := yaml.Marshal(c.state.StructuredConversationState)
	if err != nil {
		panic(err)
	}

	systemMsg := fmt.Sprintf("%s\n%s", systemPrompt, stateYAML)
	msgContents[0] = llms.TextParts(llms.ChatMessageTypeSystem, systemMsg)

	for i, msg := range msgs {
		msgContents[i+1] = msg
	}

	return msgContents
}
