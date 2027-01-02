package tts

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/mgoltzsche/ai-assistant-vui/internal/model"
	"github.com/mgoltzsche/ai-assistant-vui/internal/textutil"
)

type Request = model.Message
type GeneratedSpeech = model.AudioMessage

type SpeechGenerator struct {
	Service *Client
}

// firstByteReader records the time of the first non-empty read, i.e. the time
// the first audio byte arrived, in its first field. Initialize first with the
// start time so an empty response logs a zero first-byte duration.
type firstByteReader struct {
	r     io.Reader
	first time.Time
	seen  bool
}

func (r *firstByteReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if !r.seen && n > 0 {
		r.seen = true
		r.first = time.Now()
	}

	return n, err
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

			start := time.Now()
			body, err := g.Service.GenerateAudio(ctx, msg)
			if err != nil {
				slog.Error(fmt.Sprintf("generate speech: %s", err))
				continue
			}
			timed := &firstByteReader{r: body, first: start}
			b, err := io.ReadAll(timed)
			if err != nil {
				slog.Error(fmt.Sprintf("read speech generation response body: %s", err))
				continue
			}
			slog.Debug("tts: speech generated", "reqNum", req.RequestNum,
				"firstByte", timed.first.Sub(start), "total", time.Since(start), "bytes", len(b))

			ch <- GeneratedSpeech{
				Message:  req,
				WaveData: b,
			}
		}
	}()

	return ch
}
