package vui

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestAssistantName(t *testing.T) {
	tests := []struct {
		wakeWord string
		expected string
	}{
		{wakeWord: "hey jarvis", expected: "Jarvis"},
		{wakeWord: "Computer", expected: "Computer"},
		{wakeWord: "  ännie ", expected: "Ännie"},
		{wakeWord: "", expected: ""},
	}

	for _, tt := range tests {
		assert.Equal(t, tt.expected, assistantName(tt.wakeWord), "wakeWord: %q", tt.wakeWord)
	}
}
