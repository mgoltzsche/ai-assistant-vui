package vui

import (
	"strings"
)

func renderPromptTemplate(prompt, wakeWord string) string {
	return strings.ReplaceAll(prompt, "{wakeWord}", wakeWord)
}

// assistantName derives the assistant's name from the wake word:
// the last word capitalized, e.g. "hey jarvis" -> "Jarvis".
// It is stripped from echoed response prefixes (see chat.LLM).
func assistantName(wakeWord string) string {
	words := strings.Fields(wakeWord)
	if len(words) == 0 {
		return ""
	}
	runes := []rune(words[len(words)-1])
	if len(runes) == 0 {
		return ""
	}

	return strings.ToUpper(string(runes[0])) + string(runes[1:])
}
