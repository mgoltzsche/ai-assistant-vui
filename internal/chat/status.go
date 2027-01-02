package chat

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/mgoltzsche/ai-assistant-vui/internal/tools"
	"github.com/tmc/langchaingo/jsonschema"
	"github.com/tmc/langchaingo/llms"
)

const (
	// statusToolName is the name of the built-in get_status tool and the tool
	// referenced by the synthetic prefill messages.
	statusToolName = "get_status"

	// statusPrefillID is the deterministic tool-call ID used by the synthetic prefill pair.
	// It is at least 5 characters long because model.FormatMessage slices ID[:5] when logging.
	statusPrefillID = "status-0"
)

// StatusProvider produces the per-request status snapshot that is injected into
// every LLM request as a synthetic get_status tool call + result. It also backs
// the get_status tool implementation, so a model that calls the tool anyway gets
// fresh data instead of an error.
//
// Status returns a plain natural-language sentence (never JSON) so it stays safe
// to speak aloud even if a small model leaks it into its spoken answer.
// ok == false means no status is available and the prefill is skipped.
//
// Implementations must be safe for concurrent use.
type StatusProvider interface {
	Status() (text string, ok bool)
}

// NewStatusProvider combines the given status providers into a single
// StatusProvider. It is the extension point for additional statuses: to add a
// new status source (e.g. an indoor temperature sensor) implement StatusProvider
// and pass it here - the prefill and the get_status tool pick it up
// automatically. Providers reporting ok == false are omitted from the snapshot.
//
// It returns nil when no usable provider is given, so callers can treat "no
// status" as "status disabled".
func NewStatusProvider(providers ...StatusProvider) StatusProvider {
	comps := make([]StatusProvider, 0, len(providers))
	for _, p := range providers {
		if p != nil {
			comps = append(comps, p)
		}
	}

	switch len(comps) {
	case 0:
		return nil
	case 1:
		return comps[0]
	default:
		return compositeStatusProvider{providers: comps}
	}
}

// compositeStatusProvider joins the sentences of multiple StatusProviders into a
// single status snapshot. It is the "one composite StatusProvider" the built-in
// providers sit behind and the seam where further statuses are plugged in.
type compositeStatusProvider struct {
	providers []StatusProvider
}

func (p compositeStatusProvider) Status() (string, bool) {
	sentences := make([]string, 0, len(p.providers))
	for _, prov := range p.providers {
		text, ok := prov.Status()
		if !ok {
			continue
		}
		if text = strings.TrimSpace(text); text != "" {
			sentences = append(sentences, text)
		}
	}

	if len(sentences) == 0 {
		return "", false
	}

	return strings.Join(sentences, " "), true
}

// DefaultTimeFormat is the Go time layout TimeStatusProvider uses when no
// format is configured. It renders a sentence a TTS voice can read verbatim,
// e.g. "7:20 PM on Sunday, December 20, 2026".
const DefaultTimeFormat = "3:04 PM on Monday, January 2, 2006"

// TimeStatusProvider reports the current time, rounded to the minute. Minute
// rounding keeps the injected sentence identical between requests within the
// same minute. It uses the host timezone.
type TimeStatusProvider struct {
	// Now returns the current time. Defaults to time.Now, override in tests.
	Now func() time.Time

	// Format is a Go time layout (see time.Format), configurable via
	// status.timeFormat in the config file. Empty means DefaultTimeFormat.
	Format string
}

// NewTimeStatusProvider returns the built-in time status provider.
func NewTimeStatusProvider() *TimeStatusProvider {
	return &TimeStatusProvider{}
}

func (p *TimeStatusProvider) Status() (string, bool) {
	now := time.Now
	if p.Now != nil {
		now = p.Now
	}

	format := p.Format
	if format == "" {
		format = DefaultTimeFormat
	}

	t := now().Truncate(time.Minute)
	// Phrased so a TTS voice can read it verbatim by default: weekday plus a
	// 12-hour clock and spelled-out month, e.g. "Current time: 7:20 PM on Sunday, December 20, 2026."
	// The layout is configurable, so a raw ISO date or timezone identifier is
	// avoided unless the operator explicitly asks for one.
	return fmt.Sprintf("Current time: %s.", t.Format(format)), true
}

// PrefillMessages builds the synthetic get_status tool call + result pair that
// is injected into an LLM request as transient (unrecorded) messages. The pair
// reads as:
//
//	assistant: tool_call(get_status)
//	tool:      <statusText>
//
// which is the message shape qwen3 is trained on right after a tool result, so
// the model continues by answering the pending user question with the fresh
// status already in context - avoiding the recency-anchoring problems a plain
// system-message append would cause.
//
// That trained continuation is also what makes the pair demanding: the model
// reads the prefilled result as the freshest tool result and answers it. The
// pair must therefore never follow real tool results, see
// TransientMessages.Prefill.
func PrefillMessages(statusText string) []llms.MessageContent {
	return []llms.MessageContent{
		{
			Role: llms.ChatMessageTypeAI,
			Parts: []llms.ContentPart{
				llms.ToolCall{
					ID:   statusPrefillID,
					Type: "function",
					FunctionCall: &llms.FunctionCall{
						Name:      statusToolName,
						Arguments: "{}",
					},
				},
			},
		},
		{
			Role: llms.ChatMessageTypeTool,
			Parts: []llms.ContentPart{
				llms.ToolCallResponse{
					ToolCallID: statusPrefillID,
					Name:       statusToolName,
					Content:    statusText,
				},
			},
		},
	}
}

// statusTool is the real built-in get_status tool. It is registered alongside
// the prefill but not advertised: a model that calls get_status anyway (a
// "mimic call") still costs only one round-trip and returns fresh data instead
// of hitting the unknown-tool error path, which in a voice-first UI would mean
// dead air followed by a spoken error, while the definition stays out of the
// prompt because the prefill already delivers what it would describe.
type statusTool struct {
	provider StatusProvider
}

// Unadvertised keeps the tool out of the tool definitions of a request: the
// status is already in the context as the prefilled result of a call, so
// declaring it would add tokens and invite a call that costs a round-trip.
// Measured with qwen3 on llama.cpp (see curl.sh): declaring it costs 117 prompt
// tokens per request, while the model answers from the prefilled result even
// when its system prompt tells it to call get_status. The tool stays executable
// for the rare model that calls it anyway, see tools.Unadvertised.
func (t *statusTool) Unadvertised() bool { return true }

var _ tools.Unadvertised = (*statusTool)(nil)

// Definition is never sent to the model, see Unadvertised. It stays defined
// because the chat loop resolves calls by name and logs the tool by it.
func (t *statusTool) Definition() llms.FunctionDefinition {
	return llms.FunctionDefinition{
		Name:        statusToolName,
		Description: "Returns the current status, such as the current time. It is usually already provided automatically; only call this if you need newer data.",
		Parameters: jsonschema.Definition{
			Type:       "object",
			Properties: map[string]jsonschema.Definition{},
		},
	}
}

// Call re-evaluates the StatusProvider so a mimic call genuinely returns fresher
// data than the prefill that was injected at the start of the request.
func (t *statusTool) Call(_ context.Context, _ string) (string, error) {
	if t.provider == nil {
		return "", errors.New("no status provider configured")
	}

	text, ok := t.provider.Status()
	if !ok {
		slog.Debug("get_status called but no status is available")
		return "", errors.New("no status available")
	}

	return text, nil
}
