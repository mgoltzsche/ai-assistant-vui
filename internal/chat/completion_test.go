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
	reqNum := conv.AddUserRequest(llms.TextPart("hello"))
	out := make(chan ResponseChunk, 10)
	recorder := &responseRecorder{output: out, conv: conv}

	recorder.Send(ResponseChunk{Type: model.MessageTypeChunk, RequestNum: reqNum, Text: "Hi "})
	recorder.Send(ResponseChunk{Type: model.MessageTypeChunk, RequestNum: reqNum, Text: "there.</s>"})
	recorder.Send(ResponseChunk{Type: model.MessageTypeChunk, RequestNum: reqNum, Text: " Let me look that up.", UserOnly: true})

	assert.Len(t, conv.State().Messages, 1, "nothing should be recorded while no sentence is complete")

	recorder.Send(ResponseChunk{Type: model.MessageTypeEnd, RequestNum: reqNum})

	msgs := conv.State().Messages
	require.Len(t, msgs, 2, "the full response should be recorded at the end of the response")
	assert.Equal(t, "ai: Hi there.", model.FormatMessage(msgs[1]))

	forwarded := drainChunks(out)
	require.Len(t, forwarded, 3, "the user-only chunk, the assembled sentence and the end chunk should be passed on")
	assert.True(t, forwarded[0].UserOnly, "user-only chunks should be passed on unchanged")
	assert.Equal(t, "Hi there.", forwarded[1].Text, "the response should be passed on sentence-wise")
	assert.Equal(t, model.MessageTypeEnd, forwarded[2].Type)
}

func TestResponseRecorderDropsInterruptedResponse(t *testing.T) {
	conv := model.NewConversation(1, 0, model.ToolResultLimits{})
	reqNum := conv.AddUserRequest(llms.TextPart("first request"))
	out := make(chan ResponseChunk, 10)
	recorder := &responseRecorder{output: out, conv: conv}

	recorder.Send(ResponseChunk{Type: model.MessageTypeChunk, RequestNum: reqNum, Text: "interrupted"})
	conv.AddUserRequest(llms.TextPart("second request")) // The user interrupts the response.
	recorder.Send(ResponseChunk{Type: model.MessageTypeEnd, RequestNum: reqNum})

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
