package tts

import (
	"strings"
	"unicode/utf8"

	"github.com/rylans/getlang"
)

const (
	// minDetectRunes is the shortest answer worth detecting a language of: single
	// words and very short replies carry too few language markers to classify
	// reliably, so the configured default language is the better guess for them.
	minDetectRunes = 16
	// minDetectConfidence is the lowest detection score accepted. getlang scores
	// how many of a language's characteristic words an answer contains; a mixed
	// or mostly technical answer (tool names, numbers, place names) scores low on
	// every language and is reported as unknown rather than guessed at.
	minDetectConfidence = 0.5
)

// detectLanguage returns the ISO 639-1 code of the language the text is written
// in, e.g. "de", or an empty string when it cannot be told reliably.
func detectLanguage(text string) string {
	if utf8.RuneCountInString(text) < minDetectRunes {
		return ""
	}
	info := getlang.FromString(text)
	code := strings.ToLower(info.LanguageCode())
	if code == "" || code == "und" || info.Confidence() < minDetectConfidence {
		return ""
	}
	return code
}
