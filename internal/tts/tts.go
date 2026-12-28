package tts

import (
	"context"
	"fmt"
	"io"
	"log/slog"

	"github.com/mgoltzsche/ai-assistant-vui/internal/model"
	"github.com/mgoltzsche/ai-assistant-vui/internal/textutil"
)

type Request = model.Message
type GeneratedSpeech = model.AudioMessage

type SpeechGenerator struct {
	Service *Client
}

func (g *SpeechGenerator) GenerateAudio(ctx context.Context, requests <-chan Request, conv *model.Conversation) <-chan GeneratedSpeech {
	ch := make(chan GeneratedSpeech, 10)

	go func() {
		defer close(ch)

		for req := range requests {
			if req.Signal != "" {
				// Control signals (e.g. the intro-complete marker) carry no
				// text to speak and stay meaningful even when the request they
				// trail became outdated: pass them through unmodified so they
				// keep their order behind the preceding speech.
				ch <- GeneratedSpeech{Message: req}
				continue
			}

			if conv.RequestCounter() > req.RequestNum {
				// Skip request if outdated (user requested something else)
				continue
			}

			msg := textutil.StripEmoji(req.Text)
			if msg == "" {
				continue
			}

			body, err := g.Service.GenerateAudio(ctx, msg)
			if err != nil {
				slog.Error(fmt.Sprintf("generate speech: %s", err))
				continue
			}
			b, err := io.ReadAll(body)
			if err != nil {
				slog.Error(fmt.Sprintf("read speech generation response body: %s", err))
				continue
			}

			ch <- GeneratedSpeech{
				Message:  req,
				WaveData: b,
			}
		}
	}()

	return ch
}
