package chat

import (
	"bytes"
	"fmt"
	"log/slog"
	"regexp"
	"strings"

	"github.com/mgoltzsche/ai-assistant-vui/internal/model"
)

// endOfResponseToken is the end-of-sequence token that some inference servers
// append to the response instead of terminating the stream.
const endOfResponseToken = "</s>"

// ChunksToSentences receives a stream of chunks and returns a stream of sentences.
func ChunksToSentences(chunks <-chan ResponseChunk) <-chan ResponseChunk {
	ch := make(chan ResponseChunk)

	go func() {
		defer close(ch)

		collector := &SentenceCollector{}

		for chunk := range chunks {
			if chunk.Type == model.MessageTypeChunk && chunk.UserOnly {
				ch <- chunk
				continue
			}

			for sentence := collector.Add(chunk); sentence != ""; sentence = collector.Next() {
				ch <- ResponseChunk{
					Type:       model.MessageTypeChunk,
					RequestNum: chunk.RequestNum,
					Text:       sentence,
				}
			}

			if chunk.Type == model.MessageTypeEnd {
				ch <- chunk
			}
		}
	}()

	return ch
}

// SentenceCollector collects response chunks and emits complete sentences.
type SentenceCollector struct {
	buf     bytes.Buffer
	pending []string
}

// Add adds the given chunk and returns the next complete sentence or an empty string if there is none.
func (c *SentenceCollector) Add(chunk ResponseChunk) string {
	switch chunk.Type {
	case model.MessageTypeChunk:
		c.buf.WriteString(chunk.Text)

		if sentences := splitIntoSentences(c.buf.String()); len(sentences) > 1 {
			c.pending = append(c.pending, sentences[:len(sentences)-1]...)
			c.buf.Reset()

			lastSentencePrefix := sentences[len(sentences)-1]
			if endsWithPunctuationMark(lastSentencePrefix) {
				c.pending = append(c.pending, lastSentencePrefix)
			} else {
				c.buf.WriteString(lastSentencePrefix)
			}
		}
	case model.MessageTypeEnd:
		if sentence := strings.TrimSuffix(c.buf.String(), endOfResponseToken); sentence != "" {
			c.pending = append(c.pending, sentence)
		}

		c.buf.Reset()
	default:
		slog.Warn(fmt.Sprintf("chunks to sentences: unsupported chunk type %q", chunk.Type))
	}

	return c.Next()
}

// Next returns the next buffered sentence or an empty string if there is none.
func (c *SentenceCollector) Next() string {
	if len(c.pending) == 0 {
		return ""
	}

	sentence := c.pending[0]
	c.pending = c.pending[1:]

	return sentence
}

func endsWithPunctuationMark(s string) bool {
	r := []rune(s)
	if len(r) == 0 {
		return false
	}

	c := r[len(r)-1]

	return c == '.' || c == '?' || c == '!'
}

var endOfSentenceRegex = regexp.MustCompile(`\n\s*|(\.|\?|!)+(\s+|$)`)

// SplitIntoSentences splits the given message at punctuation marks and line breaks.
// Response chunks are token-sized and their boundaries don't align with sentence boundaries,
// so a single chunk may complete multiple sentences even when the response is streamed,
// and a sentence may span multiple chunks.
// Processing the response sentence by sentence reduces the time to the first response and allows the user to interrupt the AI verbally between each spoken sentence.
func SplitIntoSentences(msg string) []string {
	sentences := splitIntoSentences(msg)
	result := make([]string, 0, len(sentences))

	for _, sentence := range sentences {
		sentence = strings.TrimSpace(sentence)
		if sentence != "" {
			result = append(result, sentence)
		}
	}

	return result
}

// splitIntoSentences splits a given message at punctuation marks, preserving whitespaces.
func splitIntoSentences(msg string) []string {
	m := endOfSentenceRegex.FindAllStringIndex(msg, -1)
	sentences := make([]string, len(m))
	pos := 0

	for i, idx := range m {
		sentences[i] = msg[pos:idx[1]]
		pos = idx[1]
	}

	if pos < len(msg) && len(msg[pos:]) > 0 {
		sentences = append(sentences, msg[pos:])
	}

	return sentences
}
