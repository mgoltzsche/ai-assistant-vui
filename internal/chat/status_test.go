package chat

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tmc/langchaingo/llms"
)

// fakeStatusProvider is a configurable StatusProvider for tests.
type fakeStatusProvider struct {
	text string
	ok   bool
}

func (p *fakeStatusProvider) Status() (string, bool) {
	return p.text, p.ok
}

func TestStatusNoteMessagesShape(t *testing.T) {
	const statusText = "Current time: 2026-12-20 19:20 (Europe/Berlin)."

	msgs := StatusNoteMessages(statusText)
	require.Len(t, msgs, 1, "the status note is a single message")

	assert.Equal(t, llms.ChatMessageTypeSystem, msgs[0].Role,
		"the status must be a system note: plain context, not a pending tool result")
	require.Len(t, msgs[0].Parts, 1)
	text, ok := msgs[0].Parts[0].(llms.TextContent)
	require.True(t, ok, "the note must carry plain text")
	assert.Equal(t, statusText, text.Text)
}

func TestInsertStatusNoteBeforePendingUserMessage(t *testing.T) {
	note := StatusNoteMessages("Current time: 2026-12-20 19:20.")
	system := llms.TextParts(llms.ChatMessageTypeSystem, "prompt")
	human := llms.TextParts(llms.ChatMessageTypeHuman, "what time is it?")
	ai := llms.TextParts(llms.ChatMessageTypeAI, "earlier answer")

	msgs := insertStatusNote([]llms.MessageContent{system, ai, human}, note)
	require.Len(t, msgs, 4)
	assert.Equal(t, llms.ChatMessageTypeSystem, msgs[2].Role,
		"the note must sit right before the pending user question")
	assert.Equal(t, llms.ChatMessageTypeHuman, msgs[3].Role,
		"the request must still end with the user question: models answer the trailing user turn")

	// No user message: the note is appended as a fallback.
	msgs = insertStatusNote([]llms.MessageContent{system}, note)
	require.Len(t, msgs, 2)
	assert.Equal(t, llms.ChatMessageTypeSystem, msgs[1].Role)

	// No note: the messages pass through untouched.
	msgs = insertStatusNote([]llms.MessageContent{system, human}, nil)
	require.Len(t, msgs, 2)
}

func TestTimeStatusProviderRoundsToMinuteAndIsSpeakable(t *testing.T) {
	loc := time.FixedZone("Test/Zone", 0)
	p := &TimeStatusProvider{Now: func() time.Time {
		return time.Date(2026, 12, 20, 19, 20, 37, 456, loc)
	}}

	text, ok := p.Status()
	require.True(t, ok)
	// Weekday included and phrased for a TTS voice (12-hour clock, spelled month).
	assert.Equal(t, "Current time: 7:20 PM on Sunday, December 20, 2026.", text)
	assert.NotContains(t, text, "37", "seconds must be truncated to the minute")
	assert.NotContains(t, text, "19:20", "the 24-hour clock must not be used")
	assert.False(t, strings.ContainsAny(text, "{}"), "the status must be a plain sentence, never JSON")
}

func TestTimeStatusProviderCustomFormat(t *testing.T) {
	loc := time.FixedZone("Test/Zone", 0)
	fixed := time.Date(2026, 12, 20, 19, 20, 37, 456, loc)

	t.Run("empty format falls back to the speakable default", func(t *testing.T) {
		p := &TimeStatusProvider{Now: func() time.Time { return fixed }}
		text, ok := p.Status()
		require.True(t, ok)
		assert.Equal(t, "Current time: 7:20 PM on Sunday, December 20, 2026.", text)
	})

	t.Run("configured layout is used verbatim", func(t *testing.T) {
		p := &TimeStatusProvider{
			Now:    func() time.Time { return fixed },
			Format: "15:04 on Monday, 2 January 2006",
		}
		text, ok := p.Status()
		require.True(t, ok)
		assert.Equal(t, "Current time: 19:20 on Sunday, 20 December 2026.", text)
	})
}

func TestCompositeStatusProvider(t *testing.T) {
	t.Run("joins the sentences of all available providers", func(t *testing.T) {
		p := NewStatusProvider(
			&fakeStatusProvider{text: "Current time: 2026-12-20 19:20.", ok: true},
			&fakeStatusProvider{text: "Indoor temperature: 21.3 degrees Celsius.", ok: true},
		)

		text, ok := p.Status()
		require.True(t, ok)
		assert.Equal(t, "Current time: 2026-12-20 19:20. Indoor temperature: 21.3 degrees Celsius.", text)
	})

	t.Run("omits providers without a status", func(t *testing.T) {
		p := NewStatusProvider(
			&fakeStatusProvider{text: "Current time: 2026-12-20 19:20.", ok: true},
			&fakeStatusProvider{text: "", ok: false},
		)

		text, ok := p.Status()
		require.True(t, ok)
		assert.Equal(t, "Current time: 2026-12-20 19:20.", text)
	})

	t.Run("reports unavailable when no provider has a status", func(t *testing.T) {
		p := NewStatusProvider(
			&fakeStatusProvider{ok: false},
			&fakeStatusProvider{ok: false},
		)

		_, ok := p.Status()
		assert.False(t, ok)
	})

	t.Run("single provider is used directly and nil providers are dropped", func(t *testing.T) {
		single := &fakeStatusProvider{text: "only", ok: true}
		p := NewStatusProvider(nil, single, nil)
		assert.Equal(t, StatusProvider(single), p, "a single provider must not be wrapped")

		assert.Nil(t, NewStatusProvider(), "no providers means status disabled")
		assert.Nil(t, NewStatusProvider(nil, nil))
	})
}
