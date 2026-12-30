package tts

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestDetectLanguage(t *testing.T) {
	for _, tc := range []struct {
		name     string
		text     string
		expected string
	}{
		{
			name:     "german sentence",
			text:     "Das Volumen ist aktuell auf 40 Prozent eingestellt.",
			expected: "de",
		},
		{
			name:     "german sentence with umlauts",
			text:     "Ich habe die Wettervorhersage für München gefunden, sie ist heute bewölkt.",
			expected: "de",
		},
		{
			name:     "english sentence",
			text:     "The volume is currently set to 40 percent of the maximum.",
			expected: "en",
		},
		{
			name:     "french sentence",
			text:     "Je peux chercher des informations sur le web pour vous aider.",
			expected: "fr",
		},
		{
			name:     "german answer naming an english tool",
			text:     "Die Suche im Web hat für München keine Ergebnisse gefunden, ich versuche es gleich erneut.",
			expected: "de",
		},
		{
			name:     "english answer naming a german city",
			text:     "I looked up the weather for Munich and it is going to be cloudy all day.",
			expected: "en",
		},
		{
			name:     "short answer stays undetermined",
			text:     "Vierzig.",
			expected: "",
		},
		{
			name:     "numbers and names alone stay undetermined",
			text:     "42 87 2024",
			expected: "",
		},
		{
			name:     "empty text",
			text:     "",
			expected: "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expected, detectLanguage(tc.text))
		})
	}
}
