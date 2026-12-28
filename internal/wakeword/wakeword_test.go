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
			name:     "matching wake word passes",
			input:    Message{Text: "Hey Jarvis, what's the time?"},
			expected: []Message{{Text: "Hey Jarvis, what's the time?"}},
		},
		{
			name:     "wake word with STT punctuation passes",
			input:    Message{Text: "Hey, Jarvis, what's the time?"},
			expected: []Message{{Text: "Hey, Jarvis, what's the time?"}},
		},
		{
			name:     "client-verified wake word skips the transcript match",
			input:    Message{Text: "what's the time?", WakeWord: true},
			expected: []Message{{Text: "what's the time?", WakeWord: true}},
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
