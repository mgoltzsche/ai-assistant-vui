package chat

import (
	"testing"

	"github.com/mgoltzsche/ai-assistant-vui/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tmc/langchaingo/llms"
)

func TestResponseRecorderRecordsFullResponseAtEnd(t *testing.T) {
	conv := model.NewConversation(1, 0, model.ToolResultLimits{})
	conv.AddUserRequest(llms.TextPart("hello"))
	out := make(chan ResponseChunk, 10)
	recorder := &responseRecorder{output: out, conv: conv}

	recorder.Send(ResponseChunk{Type: model.MessageTypeChunk, RequestNum: 1, Text: "Hi "})
	recorder.Send(ResponseChunk{Type: model.MessageTypeChunk, RequestNum: 1, Text: "there.</s>"})
	recorder.Send(ResponseChunk{Type: model.MessageTypeChunk, RequestNum: 1, Text: " Let me look that up.", UserOnly: true})

	assert.Len(t, conv.State().Messages, 1, "nothing should be recorded before the end of the response")

	recorder.Send(ResponseChunk{Type: model.MessageTypeEnd, RequestNum: 1})

	msgs := conv.State().Messages
	require.Len(t, msgs, 2, "the full response should be recorded at the end of the response")
	assert.Equal(t, "ai: Hi there.", model.FormatMessage(msgs[1]))

	forwarded := drainChunks(out)
	require.Len(t, forwarded, 4, "all chunks should be passed on")
	assert.Equal(t, model.MessageTypeEnd, forwarded[3].Type)
}

func TestResponseRecorderDropsInterruptedResponse(t *testing.T) {
	conv := model.NewConversation(1, 0, model.ToolResultLimits{})
	conv.AddUserRequest(llms.TextPart("first request"))
	out := make(chan ResponseChunk, 10)
	recorder := &responseRecorder{output: out, conv: conv}

	recorder.Send(ResponseChunk{Type: model.MessageTypeChunk, RequestNum: 1, Text: "interrupted"})
	conv.AddUserRequest(llms.TextPart("second request")) // The user interrupts the response.
	recorder.Send(ResponseChunk{Type: model.MessageTypeEnd, RequestNum: 1})

	msgs := conv.State().Messages
	require.NotEmpty(t, msgs)
	for _, msg := range msgs {
		assert.NotEqual(t, llms.ChatMessageTypeAI, msg.Role, "interrupted responses are not recorded")
	}
}

func drainChunks(ch <-chan ResponseChunk) []ResponseChunk {
	chunks := make([]ResponseChunk, 0, 4)

	for {
		select {
		case chunk := <-ch:
			chunks = append(chunks, chunk)
		default:
			return chunks
		}
	}
}
