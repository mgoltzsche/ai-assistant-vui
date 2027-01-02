package chat

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tmc/langchaingo/jsonschema"
	"github.com/tmc/langchaingo/llms"
)

// fakeStatusProvider is a configurable StatusProvider for tests.
type fakeStatusProvider struct {
	text string
	ok   bool
	// calls counts Status() invocations; when texts is set it is returned
	// one entry per call (repeating the last entry once exhausted).
	calls  int
	texts  []string
	ignore bool // ignore text/ok, drive responses from texts
}

func (p *fakeStatusProvider) Status() (string, bool) {
	p.calls++
	if p.ignore {
		if len(p.texts) == 0 {
			return "", false
		}
		i := p.calls - 1
		if i >= len(p.texts) {
			i = len(p.texts) - 1
		}
		return p.texts[i], true
	}
	return p.text, p.ok
}

func TestPrefillMessagesShape(t *testing.T) {
	const statusText = "Current time: 2026-12-20 19:20 (Europe/Berlin)."

	msgs := PrefillMessages(statusText)
	require.Len(t, msgs, 2, "the prefill is an assistant tool-call plus a tool result")

	// Assistant message: exactly one ToolCall part with the deterministic ID.
	require.Len(t, msgs[0].Parts, 1, "the assistant message must carry exactly one part")
	call, ok := msgs[0].Parts[0].(llms.ToolCall)
	require.True(t, ok, "the assistant part must be a ToolCall")
	assert.Equal(t, llms.ChatMessageTypeAI, msgs[0].Role)
	assert.Equal(t, "function", call.Type)
	assert.Equal(t, statusPrefillID, call.ID)
	assert.GreaterOrEqual(t, len(call.ID), 5, "ID must be >= 5 chars, model.FormatMessage slices ID[:5]")
	require.NotNil(t, call.FunctionCall)
	assert.Equal(t, statusToolName, call.FunctionCall.Name)
	assert.Equal(t, "{}", call.FunctionCall.Arguments)

	// Tool message: exactly one ToolCallResponse part with a matching ID.
	require.Len(t, msgs[1].Parts, 1, "the tool message must carry exactly one part")
	resp, ok := msgs[1].Parts[0].(llms.ToolCallResponse)
	require.True(t, ok, "the tool part must be a ToolCallResponse")
	assert.Equal(t, llms.ChatMessageTypeTool, msgs[1].Role)
	assert.Equal(t, call.ID, resp.ToolCallID, "the tool response ID must match the tool call ID")
	assert.Equal(t, statusText, resp.Content)
}

func TestPrefillMessagesIDIsDeterministic(t *testing.T) {
	first := PrefillMessages("a")
	second := PrefillMessages("b")

	idOf := func(msgs []llms.MessageContent) string {
		return msgs[0].Parts[0].(llms.ToolCall).ID
	}
	assert.Equal(t, idOf(first), idOf(second), "the tool-call ID must be stable to keep the prefix cache warm")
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

func TestStatusToolDefinition(t *testing.T) {
	tool := &statusTool{provider: &fakeStatusProvider{}}

	def := tool.Definition()
	assert.Equal(t, statusToolName, def.Name)

	params, ok := def.Parameters.(jsonschema.Definition)
	require.True(t, ok, "parameters must be a jsonschema.Definition")
	assert.Equal(t, jsonschema.Object, params.Type)

	assert.True(t, tool.Unadvertised(),
		"the status tool arrives prefilled, so it must not be offered to the model")
}

func TestStatusToolCallReturnsFreshData(t *testing.T) {
	provider := &fakeStatusProvider{ignore: true, texts: []string{"snapshot-1", "snapshot-2"}}
	tool := &statusTool{provider: provider}

	first, err := tool.Call(context.Background(), "{}")
	require.NoError(t, err)
	assert.Equal(t, "snapshot-1", first)

	second, err := tool.Call(context.Background(), "{}")
	require.NoError(t, err)
	assert.Equal(t, "snapshot-2", second, "the tool must re-evaluate the provider so a mimic call returns fresher data")
}

func TestStatusToolCallFailsWhenNoStatus(t *testing.T) {
	tool := &statusTool{provider: &fakeStatusProvider{ok: false}}

	_, err := tool.Call(context.Background(), "{}")
	require.Error(t, err)
}
