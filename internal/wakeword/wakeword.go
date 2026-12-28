package wakeword

import (
	"fmt"
	"log/slog"
	"regexp"
	"strings"

	"github.com/mgoltzsche/ai-assistant-vui/internal/model"
)

// The web client runs wake-word detection locally via openwakeword
// (https://github.com/dscripka/openWakeWord, browser port:
// https://www.npmjs.com/package/openwakeword-web) and marks recognized
// utterances with Message.WakeWord, skipping the STT round-trip for the
// wake-word check.
// The transcript match below remains as fallback for clients without
// client-side wake-word detection (e.g. the native CLI client).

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
				ch <- req
			} else {
				slog.Info(fmt.Sprintf("user: %s", req.Text))
				ch <- Message{Signal: model.SignalResumed}
			}
		}
	}()

	return ch
}

// wakeWordRegex builds a case-insensitive pattern matching the wake word
// within a transcript. Whitespace between the wake word's words also matches
// punctuation that STT tends to insert, e.g. "Hey, Jarvis" for "hey jarvis".
func wakeWordRegex(wakeWord string) *regexp.Regexp {
	words := strings.Fields(wakeWord)
	quoted := make([]string, len(words))
	for i, w := range words {
		quoted[i] = regexp.QuoteMeta(w)
	}

	return regexp.MustCompile(fmt.Sprintf(`(?i)(^|[^\w])%s($|[^\w])`, strings.Join(quoted, `[\s,.]*`)))
}
