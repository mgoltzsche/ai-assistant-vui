package wakeword

import (
	"testing"

	"github.com/mgoltzsche/ai-assistant-vui/internal/model"
)

func TestFilterByWakeWord(t *testing.T) {
	tests := []struct {
		name     string
		input    Message
		expected []Message
	}{
		{
			name:     "matching wake word passes and is stripped",
			input:    Message{Text: "Hey Jarvis, what's the time?"},
			expected: []Message{{Text: "what's the time?"}},
		},
		{
			name:     "wake word with STT punctuation passes and is stripped",
			input:    Message{Text: "Hey, Jarvis, what's the time?"},
			expected: []Message{{Text: "what's the time?"}},
		},
		{
			name:     "client-verified wake word skips the transcript match",
			input:    Message{Text: "what's the time?", WakeWord: true},
			expected: []Message{{Text: "what's the time?", WakeWord: true}},
		},
		{
			name:     "client-verified wake word is stripped from the transcript",
			input:    Message{Text: "Hey Jarvis! what's the time?", WakeWord: true},
			expected: []Message{{Text: "what's the time?", WakeWord: true}},
		},
		{
			name:     "bare wake word passes unchanged",
			input:    Message{Text: "Hey Jarvis!"},
			expected: []Message{{Text: "Hey Jarvis!"}},
		},
		{
			name:     "non-matching utterance is dropped",
			input:    Message{Text: "what's the time?"},
			expected: []Message{{Signal: model.SignalResumed}},
		},
		{
			name:     "signals pass through",
			input:    Message{Signal: model.SignalInterrupt},
			expected: []Message{{Signal: model.SignalInterrupt}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			filter := &Filter{WakeWord: "hey jarvis"}

			input := make(chan Message, 1)
			input <- tt.input
			close(input)

			var result []Message
			for msg := range filter.FilterByWakeWord(input) {
				result = append(result, msg)
			}

			if len(result) != len(tt.expected) {
				t.Fatalf("expected %d messages, got %d: %+v", len(tt.expected), len(result), result)
			}
			for i, expected := range tt.expected {
				if result[i].Text != expected.Text || result[i].Signal != expected.Signal || result[i].WakeWord != expected.WakeWord {
					t.Errorf("message %d: expected %+v, got %+v", i, expected, result[i])
				}
			}
		})
	}
}

func TestStripWakeWord(t *testing.T) {
	tests := []struct {
		name     string
		text     string
		expected string
	}{
		{name: "leading wake word", text: "Hey Jarvis, what's the time?", expected: "what's the time?"},
		{name: "comma between words", text: "Hey, Jarvis, what's the time?", expected: "what's the time?"},
		{name: "trailing exclamation", text: "Hey, Jarvis! What's the time?", expected: "What's the time?"},
		{name: "trailing period", text: "Hey Jarvis. What's the time?", expected: "What's the time?"},
		{name: "trailing colon", text: "Hey Jarvis: what's the time?", expected: "what's the time?"},
		{name: "trailing question mark", text: "Hey Jarvis? What's the time?", expected: "What's the time?"},
		{name: "wake word at the end", text: "what's the time, Hey Jarvis?", expected: "what's the time"},
		{name: "wake word in the middle", text: "okay hey jarvis what time is it", expected: "okay what time is it"},
		{name: "multiple occurrences", text: "hey jarvis, tell me hey jarvis a story", expected: "tell me a story"},
		{name: "only wake words keep original text", text: "hey jarvis hey jarvis", expected: "hey jarvis hey jarvis"},
		{name: "bare wake word keeps original text", text: "Hey Jarvis!", expected: "Hey Jarvis!"},
		{name: "bare wake word with period keeps original text", text: "Hey Jarvis.", expected: "Hey Jarvis."},
		{name: "no wake word", text: "what's the time?", expected: "what's the time?"},
		{name: "wake word within words is kept", text: "they jarvis", expected: "they jarvis"},
		{name: "name only is kept", text: "what did Jarvis say?", expected: "what did Jarvis say?"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Strip(tt.text, "hey jarvis", false); got != tt.expected {
				t.Errorf("expected %q, got %q", tt.expected, got)
			}
		})
	}
}

func TestStripResponseEcho(t *testing.T) {
	tests := []struct {
		name     string
		text     string
		expected string
	}{
		{name: "strips name prefix", text: "Jarvis: Sure.", expected: "Sure."},
		{name: "case-insensitive name prefix", text: "jarvis: Sure.", expected: "Sure."},
		{name: "strips wake word echo", text: "Hey Jarvis! Sure.", expected: "Sure."},
		{name: "strips wake word with STT punctuation", text: "Hey, Jarvis! Sure.", expected: "Sure."},
		{name: "strips wake word with colon", text: "Hey Jarvis: Sure.", expected: "Sure."},
		{name: "strips wake word with period", text: "Hey Jarvis. Sure.", expected: "Sure."},
		{name: "strips echo-only sentence", text: "Hey Jarvis!", expected: ""},
		{name: "strips leading whitespace", text: " Hey Jarvis! Sure.", expected: "Sure."},
		{name: "keeps wake word later in the sentence", text: "Sure. Hey Jarvis is here.", expected: "Sure. Hey Jarvis is here."},
		{name: "keeps other text", text: "Sure, Jarvis.", expected: "Sure, Jarvis."},
		{name: "keeps similar words", text: "Hey Jarvison, what's up?", expected: "Hey Jarvison, what's up?"},
		{name: "keeps short text", text: "Jar", expected: "Jar"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Strip(tt.text, "hey jarvis", true); got != tt.expected {
				t.Errorf("expected %q, got %q", tt.expected, got)
			}
		})
	}
}
