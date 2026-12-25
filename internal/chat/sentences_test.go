package chat

import (
	"testing"

	"github.com/mgoltzsche/ai-assistant-vui/internal/model"
	"github.com/stretchr/testify/require"
)

func TestSplitIntoSentences(t *testing.T) {
	for _, tc := range []struct {
		name     string
		input    string
		expected []string
	}{
		{
			name:     "empty",
			input:    "",
			expected: []string{},
		},
		{
			name:     "whitespace",
			input:    " ",
			expected: []string{" "},
		},
		{
			name:     "word",
			input:    "word",
			expected: []string{"word"},
		},
		{
			name:     "domain",
			input:    "example.org",
			expected: []string{"example.org"},
		},
		{
			name:     "sentence",
			input:    "a sentence.",
			expected: []string{"a sentence."},
		},
		{
			name:     "sentences",
			input:    "A sentence. a question? Another sentence!",
			expected: []string{"A sentence. ", "a question? ", "Another sentence!"},
		},
		{
			name:     "takes multiple punctuation marks into account",
			input:    "A sentence... a question?? Another statement!!",
			expected: []string{"A sentence... ", "a question?? ", "Another statement!!"},
		},

		{
			name:     "sentences without punctuation mark suffix",
			input:    "  A sentence. a question? Another sentence",
			expected: []string{"  A sentence. ", "a question? ", "Another sentence"},
		},
		{
			name:     "multi-line",
			input:    "  A\nsentence.",
			expected: []string{"  A\n", "sentence."},
		},
		{
			name:     "sentences with line breaks",
			input:    "  A sentence.\n\na question? Another sentence",
			expected: []string{"  A sentence.\n\n", "a question? ", "Another sentence"},
		},

		{
			name:     "preserves whitespace",
			input:    "  A sentence...   a question?  Another sentence!  ",
			expected: []string{"  A sentence...   ", "a question?  ", "Another sentence!  "},
		},
		{
			name:  "real-world use case",
			input: "How can I assist you today, user? Please say 'Computer' to address me.",
			expected: []string{
				"How can I assist you today, user? ",
				"Please say 'Computer' to address me.",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.expected, splitIntoSentences(tc.input))
		})
	}
}

func TestSentenceCollector(t *testing.T) {
	for _, tc := range []struct {
		name     string
		input    []string
		end      bool
		expected []string
	}{
		{
			name:     "incomplete sentence",
			input:    []string{"a sentence"},
			expected: []string{},
		},
		{
			name:     "sentence in multiple chunks",
			input:    []string{"a", " sentence", "."},
			end:      true,
			expected: []string{"a sentence."},
		},
		{
			name:     "sentences in one chunk",
			input:    []string{"A sentence... a question? Another sentence!"},
			expected: []string{"A sentence... ", "a question? ", "Another sentence!"},
		},
		{
			name:     "sentences in multiple chunks",
			input:    []string{"A sentence... a", " question? Another", " sentence!"},
			end:      true,
			expected: []string{"A sentence... ", "a question? ", "Another sentence!"},
		},
		{
			name:     "multi-line",
			input:    []string{"  A\nsentence."},
			expected: []string{"  A\n", "sentence."},
		},
		{
			name:     "last sentence without punctuation mark is held back",
			input:    []string{"  A sentence. a question? Another sentence"},
			expected: []string{"  A sentence. ", "a question? "},
		},
		{
			name:     "end flushes held back sentence",
			input:    []string{"  A sentence. a question? Another sentence"},
			end:      true,
			expected: []string{"  A sentence. ", "a question? ", "Another sentence"},
		},
		{
			name:     "end flushes buffer and trims end-of-response token",
			input:    []string{"word</s>"},
			end:      true,
			expected: []string{"word"},
		},
		{
			name:     "end with only end-of-response token emits nothing",
			input:    []string{"</s>"},
			end:      true,
			expected: []string{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &SentenceCollector{}
			actual := make([]string, 0, len(tc.expected))

			add := func(chunk ResponseChunk) {
				for sentence := c.Add(chunk); sentence != ""; sentence = c.Next() {
					actual = append(actual, sentence)
				}
			}

			for _, input := range tc.input {
				add(ResponseChunk{Type: model.MessageTypeChunk, RequestNum: 1, Text: input})
			}

			if tc.end {
				add(ResponseChunk{Type: model.MessageTypeEnd, RequestNum: 1})
			}

			require.Equal(t, tc.expected, actual)
			require.Equal(t, "", c.Next(), "no sentence left")
		})
	}
}
