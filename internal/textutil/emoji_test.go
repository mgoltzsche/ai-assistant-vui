package textutil

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestRemoveEmoji(t *testing.T) {
	assert.Equal(t, "  Berlin:  +24°C\n  sunny", RemoveEmoji("  Berlin: ☀️ +24°C\n  sunny"),
		"surrounding whitespace should be preserved")
	assert.Equal(t, "", RemoveEmoji("🙂"))
	assert.Equal(t, "plain", RemoveEmoji("plain"))
}

func TestStripEmoji(t *testing.T) {
	for _, tc := range []struct {
		name     string
		input    string
		expected string
	}{
		{"without emoji", "It is sunny.", "It is sunny."},
		{"trailing emoji", "It is sunny 🙂", "It is sunny"},
		{"leading emoji", "☀️ 25 degrees", "25 degrees"},
		{"inner emoji", "Sure 🙂 no problem", "Sure no problem"},
		{"weather icon with variation selector", "Berlin: ☀️ +24°C", "Berlin: +24°C"},
		{"heart", "I love it ❤️", "I love it"},
		{"thumbs up", "Done! 👍", "Done!"},
		{"zwj sequence", "👨‍👩‍👧 Nice family", "Nice family"},
		{"flag", "🇩🇪 Germany", "Germany"},
		{"skin tone modifier", "🏃🏽 He runs", "He runs"},
		{"only emoji", "🙂", ""},
		{"empty", "", ""},
		{"ascii emoticon kept", "Nice :-) indeed", "Nice :-) indeed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expected, StripEmoji(tc.input))
		})
	}
}

func TestStripEmojiKeepSpaces(t *testing.T) {
	for _, tc := range []struct {
		name     string
		input    string
		expected string
	}{
		{"trailing separator kept", "It is sunny. ", "It is sunny. "},
		{"leading whitespace kept but collapsed", "  It is sunny.", " It is sunny."},
		{"trailing emoji keeps the space", "It is sunny 🙂 ", "It is sunny "},
		{"inner emoji collapses the space run", "Sure 🙂 no problem", "Sure no problem"},
		{"only emoji", "🙂", ""},
		{"emoji with whitespace", "🙂 ", " "},
		{"empty", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expected, StripEmojiKeepSpaces(tc.input))
		})
	}
}
