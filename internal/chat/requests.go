package chat

import (
	"context"
	"log/slog"

	"github.com/mgoltzsche/ai-assistant-vui/internal/model"
	"github.com/mgoltzsche/ai-assistant-vui/internal/soundgen"
	"github.com/tmc/langchaingo/llms"
)

type Event = model.Event
type Message = model.AudioMessage

type Requester struct {
	// Notification is the sound that acknowledges a recognized request.
	Notification soundgen.Notification
}

func (r *Requester) AddUserRequestsToConversation(ctx context.Context, requests <-chan Message, conv *model.Conversation) (<-chan ChatCompletionRequest, <-chan Event) {
	ch := make(chan ChatCompletionRequest, 50)
	feedbackMessages := make(chan Event, 10)

	notificationSound, err := r.Notification.Generate()
	if err != nil {
		slog.Error("failed to generate notification sound", "err", err.Error())
	}

	go func() {
		defer close(ch)
		defer close(feedbackMessages)

		interrupted := false
		for req := range requests {
			switch req.Signal {
			case model.SignalInterrupt:
				interrupted = true
				continue
			case model.SignalMisfire, model.SignalResumed:
				// The interruption didn't become a command: tell the client
				// to continue with its retained speech.
				if interrupted {
					interrupted = false
					feedbackMessages <- resumed(conv.RequestCounter())
				}
				continue
			}

			var msg llms.ContentPart
			if len(req.Text) > 0 {
				msg = llms.TextPart(req.Text + " ")
			} else if len(req.WaveData) > 0 {
				msg = llms.BinaryPart("audio/wav", req.WaveData)
			} else {
				slog.Warn("skipping request since it doesn't contain any content")

				continue
			}

			reqNum := conv.AddUserRequest(msg)
			req.RequestNum = reqNum
			interrupted = false

			feedbackMessages <- Event{
				Role:         model.RoleUser,
				AudioMessage: req,
			}
			feedbackMessages <- notification(reqNum, notificationSound)
			ch <- ChatCompletionRequest{
				RequestNum: reqNum,
			}
		}
	}()

	return ch, feedbackMessages
}

func resumed(requestNum int64) Event {
	return Event{
		Role: model.RoleAssistant,
		AudioMessage: model.AudioMessage{
			Message: model.Message{
				Signal:     model.SignalResumed,
				RequestNum: requestNum,
				UserOnly:   true,
			},
		},
	}
}

func notification(requestNum int64, sound []byte) Event {
	return Event{
		Role: model.RoleAssistant,
		AudioMessage: model.AudioMessage{
			Message: model.Message{
				RequestNum: requestNum,
				Text:       "(acknowledged)",
				UserOnly:   true,
			},
			WaveData: sound,
		},
	}
}

func ToAudioMessageStreamWithoutAudioData(requests <-chan model.Message) <-chan model.AudioMessage {
	ch := make(chan model.AudioMessage)

	go func() {
		defer close(ch)

		for req := range requests {
			ch <- model.AudioMessage{Message: req}
		}
	}()

	return ch
}
