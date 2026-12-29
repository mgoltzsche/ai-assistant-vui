package main

import (
	"log/slog"
	"strings"
	"time"

	"github.com/streamer45/silero-vad-go/speech"
)

// sileroWindowSize is the number of samples the silero VAD model processes per
// inference step @ 16 kHz.
const sileroWindowSize = 512

type segmenterConfig struct {
	SampleRate        int
	ModelPath         string
	Threshold         float32
	MinSpeechDuration time.Duration // segments with less speech are treated as misfires
	EndSilence        time.Duration // trailing silence that ends a segment
	Preroll           time.Duration // audio included in front of the speech start
	MaxDuration       time.Duration // maximum duration of a segment
}

// segmentEvent is emitted when a voice segment ended: either a usable segment
// with its samples and the sample position where the speech ended, or a
// misfire, i.e. speech that was too short to be an utterance.
type segmentEvent struct {
	samples   []int16
	endSample int64
	misfire   bool
}

// voiceDetector is the subset of speech.Detector used by the segmenter.
type voiceDetector interface {
	Detect(pcm []float32) ([]speech.Segment, error)
	Reset() error
	Destroy() error
}

// segmenter segments the microphone stream using the silero VAD model: it
// feeds the detector in 512-sample windows, maps the reported segment
// boundaries onto the raw int16 samples kept in a ring buffer and emits the
// events the controller needs (utterance segments and misfires), mirroring
// the role that vad-web plays in the web UI.
type segmenter struct {
	cfg      segmenterConfig
	detector voiceDetector

	ring      []int16 // recent samples for segment extraction
	ringStart int64   // sample position of ring[0]
	delivered int64   // total samples fed into the segmenter

	pending  []float32 // samples not yet fed into the detector
	consumed int64     // samples fed into the detector since its creation
	timeBase int64     // detector clock offset, advanced on detector resets

	inSegment   bool
	startSample int64
}

func newSegmenter(cfg segmenterConfig) (*segmenter, error) {
	if cfg.SampleRate == 0 {
		cfg.SampleRate = sampleRate
	}
	if cfg.Threshold <= 0 {
		cfg.Threshold = 0.5
	}

	detector, err := speech.NewDetector(speech.DetectorConfig{
		ModelPath:            cfg.ModelPath,
		SampleRate:           cfg.SampleRate,
		Threshold:            cfg.Threshold,
		MinSilenceDurationMs: int(cfg.EndSilence / time.Millisecond),
		// The padding is applied by the segmenter itself (see preroll) to keep
		// the raw segment boundaries for the misfire check.
		SpeechPadMs: 0,
	})
	if err != nil {
		return nil, err
	}

	return newSegmenterWithDetector(cfg, detector), nil
}

func newSegmenterWithDetector(cfg segmenterConfig, detector voiceDetector) *segmenter {
	if cfg.SampleRate == 0 {
		cfg.SampleRate = sampleRate
	}

	return &segmenter{cfg: cfg, detector: detector}
}

func (s *segmenter) Close() error {
	return s.detector.Destroy()
}

// feed processes one frame of 16 kHz mono samples and returns the events
// triggered by it.
func (s *segmenter) feed(frame []int16) []segmentEvent {
	if len(frame) == 0 {
		return nil
	}

	s.ring = append(s.ring, frame...)
	if maxLen := s.samples(s.cfg.MaxDuration + s.cfg.Preroll + 2*time.Second); int64(len(s.ring)) > maxLen {
		drop := int64(len(s.ring)) - maxLen
		s.ring = s.ring[drop:]
		s.ringStart += drop
	}
	s.delivered += int64(len(frame))

	for _, sample := range frame {
		s.pending = append(s.pending, float32(sample)/32768)
	}

	// The silero detector processes all but the last 512-sample window of each
	// Detect call and discards it, so feed two windows and advance by one: the
	// window dropped by one call is fed as the first window of the next one.
	var events []segmentEvent
	for len(s.pending) >= 2*sileroWindowSize {
		segments, err := s.detector.Detect(s.pending[:2*sileroWindowSize])
		s.pending = s.pending[sileroWindowSize:]
		s.consumed += sileroWindowSize

		switch {
		case err == nil:
			events = append(events, s.handleSegments(segments)...)
		case strings.Contains(err.Error(), "unexpected speech end"):
			// The upstream detector reports a segment that ends in this call
			// without having started in the same call as an error, after
			// having updated its state. Recover the end event from it.
			events = append(events, s.handleUnexpectedEnd()...)
		default:
			slog.Warn("voice activity detection failed", "err", err)
			continue
		}

		if s.inSegment && s.consumed-s.startSample >= s.samples(s.cfg.MaxDuration) {
			// Force-end overly long segments and clear the detector state.
			events = append(events, s.emitSegment(s.startSample, s.consumed))
			s.inSegment = false
			if err := s.detector.Reset(); err != nil {
				slog.Warn("failed to reset voice activity detector", "err", err)
			}
			s.timeBase = s.consumed
		}
	}

	return events
}

// handleUnexpectedEnd closes the open segment after the detector reported an
// end without the exact position: the speech ended at the start of the
// silence that ended the segment, at most one end-silence period behind the
// current position.
func (s *segmenter) handleUnexpectedEnd() []segmentEvent {
	if !s.inSegment {
		return nil
	}

	end := s.consumed - s.samples(s.cfg.EndSilence)
	if end <= s.startSample {
		end = s.consumed
	}

	event := s.emitSegment(s.startSample, end)
	event.misfire = end-s.startSample < s.samples(s.cfg.MinSpeechDuration)
	s.inSegment = false

	return []segmentEvent{event}
}

func (s *segmenter) handleSegments(segments []speech.Segment) []segmentEvent {
	var events []segmentEvent

	for _, seg := range segments {
		start := s.timeBase + s.samples(time.Duration(seg.SpeechStartAt*float64(time.Second)))
		if seg.SpeechEndAt == 0 {
			if !s.inSegment {
				s.inSegment = true
				s.startSample = start
			}
			continue
		}

		end := s.timeBase + s.samples(time.Duration(seg.SpeechEndAt*float64(time.Second)))
		if !s.inSegment {
			// The segment started and ended within the same detector call.
			s.inSegment = true
			s.startSample = start
		}

		event := s.emitSegment(s.startSample, end)
		event.misfire = end-s.startSample < s.samples(s.cfg.MinSpeechDuration)
		s.inSegment = false
		events = append(events, event)
	}

	return events
}

// emitSegment copies the samples between the given absolute positions,
// including the configured preroll in front of the segment start.
func (s *segmenter) emitSegment(start, end int64) segmentEvent {
	start -= s.samples(s.cfg.Preroll)
	if start < s.ringStart {
		start = s.ringStart
	}
	if end > s.delivered {
		end = s.delivered
	}
	if end < start {
		end = start
	}

	samples := make([]int16, end-start)
	copy(samples, s.ring[start-s.ringStart:end-s.ringStart])

	return segmentEvent{samples: samples, endSample: end}
}

// samples converts a duration into a number of samples.
func (s *segmenter) samples(d time.Duration) int64 {
	return int64(d) * int64(s.cfg.SampleRate) / int64(time.Second)
}
