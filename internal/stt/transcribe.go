package stt

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/mgoltzsche/ai-assistant-vui/internal/model"
)

type Transcription = model.Message
type AudioMessage = model.AudioMessage

type Service interface {
	Transcribe(ctx context.Context, wavData []byte) (Response, error)
}

type Transcriber struct {
	Service Service
}

// Transcribe transcribes the provided speech to text.
func (t *Transcriber) Transcribe(ctx context.Context, input <-chan AudioMessage) <-chan Transcription {
	ch := make(chan Transcription, 10)

	go func() {
		defer close(ch)

		for msg := range input {
			start := time.Now()
			result, err := t.Service.Transcribe(ctx, msg.WaveData)
			slog.Debug("stt: utterance transcribed", "duration", time.Since(start), "audioBytes", len(msg.WaveData))
			if err != nil {
				slog.Error(fmt.Sprintf("transcribe: %s", err))
				ch <- model.Message{Signal: model.SignalResumed}
				continue
			}
			txt := strings.TrimSuffix(result.Text, "[BLANK_AUDIO]")
			if strings.TrimSpace(txt) == "" {
				ch <- model.Message{Signal: model.SignalResumed}
				continue
			}
			ch <- model.Message{
				Text:     txt,
				WakeWord: msg.WakeWord,
			}
		}
	}()

	return ch
}
