// Package textutil provides text helpers for speech output.
package textutil

import (
	"regexp"
	"strings"
)

// emojiRegex matches Unicode emoji: the pictographic blocks (U+1F000-U+1FAFF,
// including smileys, hand gestures, regional indicator flags and transport
// symbols), misc symbols and dingbats (U+2600-U+27BF, e.g. sun and heart
// symbols), misc technical (U+2300-U+23FF), arrows (U+2190-U+21FF), misc
// symbols and arrows (U+2B00-U+2BFF), single-character emoji outside those
// blocks (‼, ⁉, ™, ℹ) as well as the variation selectors (U+FE00-U+FE0F) and
// the zero-width joiner (U+200D) that combine emoji sequences.
var emojiRegex = regexp.MustCompile(`[\x{1F000}-\x{1FAFF}\x{2600}-\x{27BF}\x{2300}-\x{23FF}\x{2190}-\x{21FF}\x{2B00}-\x{2BFF}\x{FE00}-\x{FE0F}\x{200D}\x{203C}\x{2049}\x{2122}\x{2139}]`)

// repeatedSpaceRegex matches whitespace runs that may appear where an emoji was removed.
var repeatedSpaceRegex = regexp.MustCompile(`[ \t]{2,}`)

// RemoveEmoji removes Unicode emoji from the given text without touching the
// surrounding whitespace, e.g. for tool results from scraped web content where
// indentation and alignment should be preserved.
func RemoveEmoji(text string) string {
	return emojiRegex.ReplaceAllString(text, "")
}

// StripEmoji removes Unicode emoji from the given text and normalizes the
// whitespace left behind. It returns an empty string if nothing but emoji was left.
// ASCII emoticons like :-) are kept since TTS engines usually ignore them and
// stripping them would risk breaking text such as URLs.
func StripEmoji(text string) string {
	if text == "" {
		return ""
	}

	text = RemoveEmoji(text)
	text = repeatedSpaceRegex.ReplaceAllString(text, " ")

	return strings.TrimSpace(text)
}

// StripEmojiKeepSpaces removes Unicode emoji from the given text and collapses
// runs of spaces into a single space, but keeps leading and trailing whitespace.
// Sentence splitters emit each sentence together with the whitespace that
// follows it, and downstream stages re-join those chunks, so trimming a streamed
// sentence would run its sentences together.
func StripEmojiKeepSpaces(text string) string {
	if text == "" {
		return ""
	}

	return repeatedSpaceRegex.ReplaceAllString(RemoveEmoji(text), " ")
}
