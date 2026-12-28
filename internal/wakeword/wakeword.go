package wakeword

import (
	"fmt"
	"log/slog"
	"regexp"
	"strings"

	"github.com/mgoltzsche/ai-assistant-vui/internal/model"
)

// The web client runs wake-word detection locally via openwakeword
// (https://github.com/dscripka/openwakeword, browser port:
// https://www.npmjs.com/package/openwakeword-web) and marks recognized
// utterances with Message.WakeWord, skipping the STT round-trip for the
// wake-word check.
// The transcript match below remains as fallback for clients without
// client-side wake-word detection (e.g. the native CLI client).

// wakeWordSeparators matches whitespace and punctuation that STT or the LLM
// tend to insert between or after the wake word's words, e.g. "Hey, Jarvis!",
// "Hey Jarvis." or "Hey Jarvis:".
const wakeWordSeparators = `[\s,.!?;:]`

type Message = model.Message

type Filter struct {
	WakeWord string
}

func (f *Filter) FilterByWakeWord(requests <-chan Message) <-chan Message {
	regex := wakeWordRegex(f.WakeWord)

	ch := make(chan Message, 5)

	go func() {
		defer close(ch)

		for req := range requests {
			if req.Signal != "" {
				ch <- req
			} else if req.WakeWord || regex.MatchString(req.Text) {
				// Strip the wake word from the transcript so the model never sees it
				// in the user turn: models tend to mirror it and answer with "Hey Jarvis".
				req.Text = Strip(req.Text, f.WakeWord, false)
				ch <- req
			} else {
				slog.Info(fmt.Sprintf("user: %s", req.Text))
				ch <- Message{Signal: model.SignalResumed}
			}
		}
	}()

	return ch
}

// Strip removes an echoed wake word from text. Matching is case-insensitive
// and tolerates punctuation combined with the wake word, e.g. "Hey, Jarvis!"
// or "Hey Jarvis:" for the wake word "hey jarvis".
//
// With anchored=false all occurrences are removed along with adjacent
// punctuation and whitespace, e.g. "Hey, Jarvis! What's the time?" becomes
// "What's the time?". If the wake word is all the text contains, the original
// text is returned so a bare wake-word request still reaches the LLM.
//
// With anchored=true only an echo at the start of the text is removed, e.g. an
// assistant response starting with "Hey Jarvis! Sure." becomes "Sure.". The
// name derived from the wake word followed by a colon (e.g. "Jarvis:") is
// matched as well. Later occurrences are kept: the assistant may mention the
// wake word legitimately, e.g. when explaining how to address it. Unlike the
// unanchored mode an echo-only text becomes empty.
func Strip(text, wakeWord string, anchored bool) string {
	if wakeWord == "" {
		return text
	}

	re := stripRegex(wakeWord, anchored)
	if anchored {
		return strings.TrimLeft(text[len(re.FindString(text)):], " \t")
	}

	stripped := strings.TrimSpace(doubleSpaceRegex.ReplaceAllString(re.ReplaceAllString(text, " "), " "))
	if stripped == "" {
		return text
	}

	return stripped
}

var doubleSpaceRegex = regexp.MustCompile(` {2,}`)

// wakeWordRegex builds a case-insensitive pattern matching the wake word
// within a transcript. Whitespace between the wake word's words also matches
// punctuation that STT tends to insert, e.g. "Hey, Jarvis" for "hey jarvis".
func wakeWordRegex(wakeWord string) *regexp.Regexp {
	return regexp.MustCompile(fmt.Sprintf(`(?i)(^|[^\w])%s($|[^\w])`, wakeWordPhrase(wakeWord)))
}

// stripRegex builds the pattern used by Strip. In unanchored mode it matches
// the wake word including adjacent separators so that stripping it doesn't
// leave dangling punctuation or double spaces. In anchored mode it is pinned
// to the start of the text and additionally matches an echoed name prefix
// such as "Jarvis:", which models tend to emit before their answer.
func stripRegex(wakeWord string, anchored bool) *regexp.Regexp {
	phrase := `\b` + wakeWordPhrase(wakeWord) + `\b` + wakeWordSeparators + `*`
	if !anchored {
		return regexp.MustCompile(`(?i)` + wakeWordSeparators + `*` + phrase)
	}

	alternatives := []string{phrase}
	if name := wakeWordName(wakeWord); name != "" {
		alternatives = append(alternatives, `\b`+regexp.QuoteMeta(name)+`\s*:[\s]*`)
	}

	return regexp.MustCompile(`(?i)^\s*(?:` + strings.Join(alternatives, "|") + `)`)
}

// wakeWordPhrase joins the wake word's words into a regex fragment that also
// matches separators between them, e.g. "hey jarvis" -> hey[\s,.!?;:]*jarvis.
func wakeWordPhrase(wakeWord string) string {
	words := strings.Fields(wakeWord)
	quoted := make([]string, len(words))
	for i, w := range words {
		quoted[i] = regexp.QuoteMeta(w)
	}

	return strings.Join(quoted, wakeWordSeparators+`*`)
}

// wakeWordName derives the assistant's name from the wake word: its last
// word, e.g. "hey jarvis" -> "jarvis". Matching is case-insensitive.
func wakeWordName(wakeWord string) string {
	words := strings.Fields(wakeWord)
	if len(words) == 0 {
		return ""
	}

	return words[len(words)-1]
}
