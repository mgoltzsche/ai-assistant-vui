package chat

import (
	"fmt"
	"strings"
	"time"

	"github.com/tmc/langchaingo/llms"
)

// StatusProvider produces the per-request status snapshot that is injected into
// every LLM request as a transient system note.
//
// Status returns a plain natural-language sentence (never JSON) so it stays safe
// to speak aloud even if a small model leaks it into its spoken answer.
// ok == false means no status is available and the note is skipped.
//
// Implementations must be safe for concurrent use.
type StatusProvider interface {
	Status() (text string, ok bool)
}

// NewStatusProvider combines the given status providers into a single
// StatusProvider. It is the extension point for additional statuses: to add a
// new status source (e.g. an indoor temperature sensor) implement StatusProvider
// and pass it here - the status note picks it up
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

// StatusNoteMessages builds the transient system note carrying the status
// snapshot that is injected into an LLM request as an unrecorded message:
//
//	system: <statusText>
//
// It is inserted right before the pending user question (see
// insertStatusNote) so the request still ends with the user turn while the
// note stays fresh. A system note is plain context: unlike the earlier
// synthetic get_status tool call + result pair it does not read as a pending
// tool result that the model feels compelled to answer, which made the model
// answer the time instead of the actual user question (measured with qwen3:
// "what is the capital of Germany?" was answered with the prefilled time).
func StatusNoteMessages(statusText string) []llms.MessageContent {
	return []llms.MessageContent{
		llms.TextParts(llms.ChatMessageTypeSystem, statusText),
	}
}
