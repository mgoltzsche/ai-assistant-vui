package main

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/gordonklaus/portaudio"
)

const (
	// playbackChunk is the duration of one chunk written to the output
	// stream; the stream stays active continuously, playing silence when
	// there is nothing to play, to keep the latency low.
	playbackChunk = 50 * time.Millisecond
	// echoTail is how long the audio device may still be audible after the
	// last chunk was written to it; the echo guard stays active during it.
	echoTail = 300 * time.Millisecond
)

type playChunk struct {
	sentence int
	samples  []int16
	pos      int
}

// player plays the assistant's speech through an audio output device. Each
// received riff wave is treated as one sentence: on Pause playback can be
// resumed from the start of the sentence that was playing when interrupted,
// mirroring ui/src/audioplayer.js.
type player struct {
	deviceName string

	mu           sync.Mutex
	rate         int
	queue        []playChunk
	held         []playChunk
	playing      *playChunk
	sentences    map[int][]int16
	nextSentence int
	paused       bool
	lastSpeech   time.Time
	drain        []func()
	// done is closed once the playback goroutine has finished.
	done chan struct{}
}

func newPlayer(deviceName string) *player {
	return &player{
		deviceName: deviceName,
		rate:       sampleRate,
		sentences:  map[int][]int16{},
		done:       make(chan struct{}),
	}
}

// Wait blocks until the playback goroutine has closed its stream. Call it
// after canceling the context and before portaudio.Terminate().
func (p *player) Wait() {
	<-p.done
}

// Start opens the audio output device and keeps it active, playing silence
// whenever no speech is queued.
func (p *player) Start(ctx context.Context) error {
	device, err := outputDevice(p.deviceName)
	if err != nil {
		return err
	}

	p.mu.Lock()
	p.rate = int(device.DefaultSampleRate)
	p.mu.Unlock()

	chunkSamples := int(time.Duration(p.rate) * playbackChunk / time.Second)
	out := make([]int16, chunkSamples)
	stream, err := portaudio.OpenStream(portaudio.StreamParameters{
		Output: portaudio.StreamDeviceParameters{
			Device:   device,
			Channels: 1,
			Latency:  device.DefaultLowOutputLatency,
		},
		SampleRate:      float64(p.rate),
		FramesPerBuffer: len(out),
	}, &out)
	if err != nil {
		return fmt.Errorf("opening audio output stream: %w", err)
	}

	if err := stream.Start(); err != nil {
		stream.Close()
		return fmt.Errorf("starting audio output stream: %w", err)
	}

	go func() {
		defer close(p.done)
		defer stream.Close()

		for {
			if ctx.Err() != nil {
				break
			}

			p.mu.Lock()
			p.fillLocked(out)
			p.mu.Unlock()

			// Write blocks for at most one period. Only this goroutine
			// touches the stream: concurrent portaudio calls would race.
			if err := stream.Write(); err != nil {
				if ctx.Err() != nil {
					break
				}
				// This happens occasionally for some reason. It doesn't
				// impact the audio playback significantly as long as we're
				// not failing here.
				slog.Warn("failed to write chunk to playback stream", "err", err)
			}

			p.checkDrained()
		}
	}()

	return nil
}

// fillLocked copies the next chunk of speech or silence into out, returning
// the number of speech samples copied.
func (p *player) fillLocked(out []int16) int {
	clear(out)

	if p.paused {
		return 0
	}

	if p.playing == nil {
		if len(p.queue) == 0 {
			return 0
		}
		chunk := p.queue[0]
		p.queue = p.queue[1:]
		p.playing = &chunk
	}

	n := copy(out, p.playing.samples[p.playing.pos:])
	p.playing.pos += n
	if n > 0 {
		p.lastSpeech = time.Now()
	}
	if p.playing.pos >= len(p.playing.samples) {
		delete(p.sentences, p.playing.sentence)
		p.playing = nil
	}

	return n
}

// Play queues a riff wave as one sentence for playback. While paused, i.e.
// after a barge-in, it is retained until Discard or Resume.
func (p *player) Play(wavData []byte) {
	samples, rate, err := decodeWav(wavData)
	if err != nil {
		slog.Error("failed to decode assistant audio", "err", err)
		return
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	resampled := resampleInt16(samples, rate, p.rate)
	p.nextSentence++
	id := p.nextSentence
	p.sentences[id] = resampled
	chunk := playChunk{sentence: id, samples: resampled}
	if p.paused {
		p.held = append(p.held, chunk)
	} else {
		p.queue = append(p.queue, chunk)
	}
}

// Pause stops playback for a barge-in and retains everything from the start
// of the sentence that was playing on, until Resume or Discard.
func (p *player) Pause() {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.paused {
		return
	}
	p.paused = true

	resumeID := 0
	if p.playing != nil {
		resumeID = p.playing.sentence
	} else if len(p.queue) > 0 {
		resumeID = p.queue[0].sentence
	}

	p.playing = nil
	p.queue = nil
	p.held = nil

	if resumeID == 0 {
		p.sentences = map[int][]int16{}
		return
	}

	for id := resumeID; id <= p.nextSentence; id++ {
		samples, ok := p.sentences[id]
		if !ok {
			continue
		}
		p.held = append(p.held, playChunk{sentence: id, samples: samples})
		delete(p.sentences, id)
	}
}

// Resume continues the speech retained by Pause from the start of the
// interrupted sentence: the interruption didn't become a command.
func (p *player) Resume() {
	p.mu.Lock()
	defer p.mu.Unlock()

	if !p.paused {
		return
	}
	p.paused = false
	p.queue = append(p.held, p.queue...)
	p.held = nil
}

// Discard drops all retained and queued speech: a newer request was accepted.
func (p *player) Discard() {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.paused = false
	p.held = nil
	p.queue = nil
	p.playing = nil
	p.sentences = map[int][]int16{}
}

// SpeechActive reports whether speech is queued, being played or retained for
// a resume, or the audio device may still be audible because of its latency.
func (p *player) SpeechActive() bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.playing != nil || len(p.queue) > 0 || len(p.held) > 0 ||
		time.Since(p.lastSpeech) < echoTail
}

// OnDrained arms a one-shot callback that fires asynchronously once all
// speech received so far has been played - or right away if nothing is
// pending. Unlike a fixed timeout this is driven by the playback state.
func (p *player) OnDrained(callback func()) {
	p.mu.Lock()
	p.drain = append(p.drain, callback)
	p.mu.Unlock()

	p.checkDrained()
}

func (p *player) checkDrained() {
	p.mu.Lock()
	if len(p.drain) == 0 || p.paused || p.playing != nil || len(p.queue) > 0 || len(p.held) > 0 {
		p.mu.Unlock()
		return
	}
	callbacks := p.drain
	p.drain = nil
	p.mu.Unlock()

	// Fire asynchronously outside the lock: callbacks may take locks the
	// caller already holds (the controller mutex via IntroComplete).
	for _, callback := range callbacks {
		go callback()
	}
}
