package main

import (
	"bufio"
	"context"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/mgoltzsche/ai-assistant-vui/internal/generated/api/chat"
)

// controller implements the client-side interaction logic: it gates the wake
// word and voice activity detections, sends utterances to the server and
// applies the server's playback signals. All state is protected by mu: the
// mic goroutine locks it once per frame and calls the *Locked handlers, the
// websocket reader goroutine locks it in onServerMessage.
type controller struct {
	opts   options
	ws     *wsClient
	player *player
	wake   *wakeWordDetector
	vad    *segmenter

	mu sync.Mutex
	// wakeConfirmed is set once the wake word detector fired: the next
	// utterance is meant as a command. wakeEndSample is the mic sample
	// position where the wake word ended, used to drop the audio preceding
	// it from the utterance.
	wakeConfirmed bool
	wakeEndSample int64
	// introActive holds back interruptions while the intro greeting is
	// being spoken: the assistant's own voice leaks into the microphone and
	// would otherwise make it interrupt itself. It is released when the
	// server reports the intro as complete (after local playback drained)
	// or when a new request superseded the intro.
	introActive bool
}

func newController(opts options) *controller {
	return &controller{
		opts:          opts,
		player:        newPlayer(opts.OutputDevice),
		wakeEndSample: -1,
		introActive:   true,
	}
}

// captureMic feeds the microphone frames to the wake word detector and the
// voice activity segmenter, holding the lock while dispatching the resulting
// events so that they are applied consistently with websocket messages.
func (c *controller) captureMic(ctx context.Context, frames <-chan []int16) {
	for {
		select {
		case <-ctx.Done():
			return
		case frame, ok := <-frames:
			if !ok {
				return
			}

			c.mu.Lock()
			c.wake.feed(frame)
			for _, event := range c.vad.feed(frame) {
				if event.misfire {
					c.handleMisfireLocked()
				} else {
					c.handleSegmentLocked(event.samples, event.endSample)
				}
			}
			c.mu.Unlock()
		}
	}
}

// close releases the native resources of the detectors.
func (c *controller) close() {
	if c.wake != nil {
		c.wake.destroy()
	}
	if c.vad != nil {
		if err := c.vad.Close(); err != nil {
			slog.Warn("failed to close voice activity detector", "err", err)
		}
	}
}

// gateActiveLocked reports whether wake word and voice detections are
// suppressed, because the assistant's own voice would trigger them.
func (c *controller) gateActiveLocked() bool {
	return c.introActive || (c.opts.EchoGuard && c.player.SpeechActive())
}

// handleWakeWordLocked is called when the wake word detector fired. It
// confirms the next utterance and signals a barge-in: playback is paused
// right away, without waiting for the transcription of the wake word.
func (c *controller) handleWakeWordLocked(label string, endSample int64) {
	if c.gateActiveLocked() {
		// The assistant is speaking: this is its own voice, not the user.
		slog.Debug("ignoring wake word while the assistant is speaking", "label", label)
		return
	}

	slog.Info("wake word detected", "label", label)
	c.wakeConfirmed = true
	c.wakeEndSample = endSample
	c.player.Pause()
	c.ws.Send(interruptMessage())
}

// handleSegmentLocked is called when the voice activity detector reported the
// end of a speech segment. Only utterances the wake word detector confirmed
// as addressed to the assistant are sent: sending every segment would let the
// server's STT-based wake word match trigger on speech that merely contains
// the wake word - e.g. the assistant's own voice.
func (c *controller) handleSegmentLocked(samples []int16, endSample int64) {
	if c.gateActiveLocked() {
		slog.Debug("dropping utterance while the assistant is speaking")
		c.clearWakeWordLocked()
		return
	}

	wakeWord := c.wakeConfirmed
	wakeWordEnd := c.wakeEndSample
	c.clearWakeWordLocked()

	if !wakeWord {
		slog.Debug("dropping utterance: wake word was not detected")
		return
	}

	samples = trimToWakeWord(samples, endSample, wakeWordEnd)

	wav, err := encodeWav(samples, sampleRate)
	if err != nil {
		slog.Error("failed to encode utterance", "err", err)
		return
	}

	slog.Info("sending utterance", "duration", time.Duration(len(samples))*time.Second/time.Duration(sampleRate))
	c.ws.Send(utteranceAudioMessage(wav))
}

// wakeWordLookbackSamples is the duration a wake word detection may lag
// behind the actual speech plus the wake word's own length: audio that
// precedes a detection by this much may still be part of the wake word and is
// kept at the start of an utterance (see trimToWakeWord).
const wakeWordLookbackSamples = sampleRate * 14 / 10 // 1.4 s

// trimToWakeWord drops everything before the wake word from a voice segment:
// the segment may have started while the assistant was still talking, which
// would pollute the transcription. The tail of the segment after the detection
// point is known, and the wake word occupies the lookback window in front of
// it. A negative wakeWordEnd keeps the segment unchanged.
func trimToWakeWord(samples []int16, endSample, wakeWordEnd int64) []int16 {
	if wakeWordEnd < 0 {
		return samples
	}

	afterWakeWord := endSample - wakeWordEnd
	start := int64(len(samples)) - afterWakeWord - wakeWordLookbackSamples
	if start <= 0 {
		return samples
	}

	return samples[start:]
}

// handleMisfireLocked is called when the voice activity detector fired but no
// utterance will follow: let the server resume the interrupted speech.
func (c *controller) handleMisfireLocked() {
	slog.Debug("voice activity misfire")
	c.clearWakeWordLocked()
	c.ws.Send(resumeMessage())
}

func (c *controller) clearWakeWordLocked() {
	c.wakeConfirmed = false
	c.wakeEndSample = -1
}

func (c *controller) onServerMessage(msg *chat.ServerMessage) {
	c.mu.Lock()
	defer c.mu.Unlock()

	switch msg.WhichKind() {
	case chat.ServerMessage_Utterance_case:
		u := msg.GetUtterance()
		if u.GetRole() == chat.Role_ROLE_ASSISTANT && len(u.GetAudio()) > 0 {
			c.player.Play(u.GetAudio())
		}
		if text := u.GetText(); text != "" {
			role := "USER"
			if u.GetRole() == chat.Role_ROLE_ASSISTANT {
				role = "ASSISTANT"
			}
			slog.Info(role + ": " + text)
		}
	case chat.ServerMessage_Interrupt_case:
		// A newer request was accepted: drop the speech retained on pause.
		c.player.Discard()
		// Whatever intro was playing got superseded by that request: there
		// is no intro left to hold interruptions back for.
		c.introCompleteLocked()
	case chat.ServerMessage_Resume_case:
		// The interruption didn't become a command: continue the speech.
		c.player.Resume()
	case chat.ServerMessage_IntroComplete_case:
		// The server promises that no more intro audio is coming: release the
		// gate once the audio received so far has actually been played.
		c.player.OnDrained(c.introComplete)
	case chat.ServerMessage_SnapcastClientConfig_case:
		cfg := msg.GetSnapcastClientConfig()
		slog.Info("received snapcast client config", "serverURL", cfg.GetServerUrl(), "clientName", cfg.GetClientName())
	default:
		// Forward compatibility: ignore (but log) unknown kinds.
		slog.Debug("ignoring message kind", "kind", msg.WhichKind().String())
	}
}

// introComplete is called asynchronously once all received speech has been
// played, therefore it takes the lock itself.
func (c *controller) introComplete() {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.introCompleteLocked()
}

func (c *controller) introCompleteLocked() {
	if !c.introActive {
		return
	}
	c.introActive = false
	slog.Info("intro complete: wake word interruptions are enabled again")
}

// readStdin sends every non-empty input line as a text utterance, mirroring
// the web UI's text input which keeps working when voice input is disabled.
func (c *controller) readStdin(ctx context.Context) {
	slog.Info("type a message and press enter to send it to the assistant")

	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		if text := strings.TrimSpace(scanner.Text()); text != "" {
			c.ws.Send(utteranceTextMessage(text))
		}
		select {
		case <-ctx.Done():
			return
		default:
		}
	}
}
