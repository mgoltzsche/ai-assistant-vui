package soundgen

import (
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/go-audio/audio"
	"github.com/go-audio/wav"
	"github.com/mgoltzsche/ai-assistant-vui/internal/model"
	"github.com/orcaman/writerseeker"
)

type GeneratedSound = model.AudioMessage

// Waveform is the shape of a programmatically generated tone.
type Waveform string

// Tone shapes that can be selected as notification sound.
const (
	WaveformSine     Waveform = "sine"
	WaveformTriangle Waveform = "triangle"
	WaveformSquare   Waveform = "square"
	WaveformSawtooth Waveform = "sawtooth"
)

// Names of the notification sounds that can be selected in the configuration file.
const (
	SoundNone               = "none"
	SoundSoftBlip           = "soft-blip"
	SoundWoodTick           = "wood-tick"
	SoundBeep               = "beep"
	SoundSine               = string(WaveformSine)
	SoundTriangle           = string(WaveformTriangle)
	SoundSquare             = string(WaveformSquare)
	SoundSawtooth           = string(WaveformSawtooth)
	SoundChirp              = "chirp"
	SoundDoubleBeep         = "double-beep"
	SoundDing               = "ding"
	SoundModernChime        = "modern-chime"
	SoundTriangleInstrument = "triangle-instrument"
)

// DefaultNotificationSound is the notification sound used when none is configured.
const DefaultNotificationSound = SoundWoodTick

// NotificationSounds lists the notification sound names that can be selected in the configuration file.
var NotificationSounds = []string{
	SoundNone, SoundSoftBlip, SoundWoodTick, SoundBeep, SoundSine, SoundTriangle,
	SoundSquare, SoundSawtooth, SoundChirp, SoundDoubleBeep, SoundDing,
	SoundModernChime, SoundTriangleInstrument,
}

const (
	// DefaultSampleRate is the sample rate notification sounds are generated at.
	DefaultSampleRate = 16000
	// DefaultVolume is the volume a notification sound is generated at when none is configured.
	DefaultVolume = 1.0
)

// Notification is a programmatically generated acknowledgement sound as configured for user requests.
type Notification struct {
	// Name selects the sound, see NotificationSounds. An empty name selects DefaultNotificationSound,
	// SoundNone disables the audio.
	Name string
	// SampleRate of the generated WAV. It defaults to DefaultSampleRate when unset.
	SampleRate int
	// Volume scales the generated samples between 0 and 1 relative to full scale.
	// It defaults to DefaultVolume when unset.
	Volume float64
}

// Generate renders the notification as 16-bit mono WAV. It returns no audio for a disabled sound.
func (n Notification) Generate() ([]byte, error) {
	render, err := notificationRenderer(n.Name)
	if err != nil {
		return nil, err
	}
	if render == nil {
		return nil, nil
	}

	sampleRate := n.SampleRate
	if sampleRate <= 0 {
		sampleRate = DefaultSampleRate
	}

	return wavBytes(sampleRate, scale(render(sampleRate), n.volume()))
}

// Validate reports whether the configured sound name and volume are supported.
func (n Notification) Validate() error {
	if _, err := notificationRenderer(n.Name); err != nil {
		return err
	}
	if n.Volume < 0 || n.Volume > 1 {
		return fmt.Errorf("notification volume must be within 0..1, got %g", n.Volume)
	}

	return nil
}

func (n Notification) volume() float64 {
	if n.Volume <= 0 {
		return DefaultVolume
	}

	return n.Volume
}

// scale multiplies the samples by the given factor, leaving them untouched at full volume.
func scale(samples []int, volume float64) []int {
	if volume == 1 {
		return samples
	}

	scaled := make([]int, len(samples))
	for i, s := range samples {
		scaled[i] = clampInt16(math.Round(float64(s) * volume))
	}

	return scaled
}

// GenerateSound generates a sine tone WAV of the given frequency and duration.
func GenerateSound(sampleRate int, frequency float64, duration time.Duration) ([]byte, error) {
	return wavBytes(sampleRate, tone(sampleRate, WaveformSine, frequency, frequency, duration, 1))
}

const (
	// toneDuration is the length of the plain tones, long enough to be noticed without delaying the response.
	toneDuration = 300 * time.Millisecond
	// toneFade is the length of the ramp each tone segment starts with, keeping it click-free.
	toneFade = 5 * time.Millisecond
	// softFade is the longer ramp of the subtle notification sounds: it removes the percussive edge.
	softFade = 10 * time.Millisecond
	// noiseFade is the shorter ramp of a noise burst: it keeps the clink of struck metal crisp.
	noiseFade = 2 * time.Millisecond

	maxInt16 = 32767.0
)

// notificationRenderer resolves the name of a notification sound into a function that renders its
// samples. It returns nil for a disabled sound and an error for an unknown name.
func notificationRenderer(name string) (func(sampleRate int) []int, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		name = DefaultNotificationSound
	}

	// Plain tones are selectable by their waveform name, "beep" being the classic sine tone.
	if name == SoundBeep {
		name = SoundSine
	}
	if w, ok := parseWaveform(name); ok {
		return func(sampleRate int) []int {
			return tone(sampleRate, w, toneFrequency(w), toneFrequency(w), toneDuration, toneGain(w))
		}, nil
	}

	switch name {
	case SoundNone:
		return nil, nil
	case SoundSoftBlip:
		// A quiet falling blip: short and spectrally simple, it acknowledges the request
		// without competing with the response that follows it.
		return func(sampleRate int) []int {
			return struckTone(sampleRate, struckParams{
				baseFreq: 880, glideTo: 740, partials: softBlipPartials,
				duration: 140 * time.Millisecond, gain: 0.35, fade: softFade,
			})
		}, nil
	case SoundWoodTick:
		// A fingertip tap on a marimba bar: organic, short and only slightly bright.
		return func(sampleRate int) []int {
			return struckTone(sampleRate, struckParams{
				baseFreq: 660, partials: woodTickPartials,
				duration: 180 * time.Millisecond, gain: 0.4, fade: 6 * time.Millisecond,
			})
		}, nil
	case SoundChirp:
		// Rising triangle sweep: it marks "I'm listening" without dominating the room.
		return func(sampleRate int) []int {
			return tone(sampleRate, WaveformTriangle, 400, 900, 250*time.Millisecond, 0.8)
		}, nil
	case SoundDoubleBeep:
		return func(sampleRate int) []int {
			first := tone(sampleRate, WaveformTriangle, 700, 700, 120*time.Millisecond, 0.8)
			second := tone(sampleRate, WaveformTriangle, 950, 950, 120*time.Millisecond, 0.8)

			return append(append(first, silence(sampleRate, 90*time.Millisecond)...), second...)
		}, nil
	case SoundDing:
		// Struck-bell like triangle tone with an exponentially decaying tail.
		return func(sampleRate int) []int {
			return tone(sampleRate, WaveformTriangle, 880, 880, 600*time.Millisecond, 0.8, decay(150*time.Millisecond))
		}, nil
	case SoundModernChime:
		// Two soft marimba-like notes a fourth apart: the friendly "ready" chime of modern assistants.
		return func(sampleRate int) []int {
			first := struckTone(sampleRate, struckParams{
				baseFreq: 784, partials: chimePartials, duration: 350 * time.Millisecond, gain: 0.62,
			})
			second := struckTone(sampleRate, struckParams{
				baseFreq: 1046.5, partials: chimePartials, duration: 400 * time.Millisecond, gain: 0.5,
				tail: 80 * time.Millisecond,
			})

			return overlay(sampleRate, first, second, 120*time.Millisecond)
		}, nil
	case SoundTriangleInstrument:
		// Struck steel: the inharmonic ring of a triangle bar plus the clink of the beater.
		// The tail fades the ring out so it doesn't end abruptly at the tone's length.
		return func(sampleRate int) []int {
			body := struckTone(sampleRate, struckParams{
				baseFreq: 1400, partials: triangleInstrumentPartials, duration: 900 * time.Millisecond,
				gain: 0.78, tail: 100 * time.Millisecond,
			})
			clink := noiseBurst(sampleRate, 40*time.Millisecond, 0.3, 6*time.Millisecond)

			return overlay(sampleRate, body, clink, 0)
		}, nil
	}

	return nil, fmt.Errorf("unknown notification sound %q, expected one of: %s", name, strings.Join(NotificationSounds, ", "))
}

// toneFrequency returns the base frequency a plain tone of the given shape is played at.
func toneFrequency(w Waveform) float64 {
	// Square and sawtooth tones contain many harmonics, the lower base frequency keeps them listenable.
	if w == WaveformSquare || w == WaveformSawtooth {
		return 400
	}

	return 500
}

// toneGain returns the amplitude a plain tone of the given shape is played at, relative to full scale.
func toneGain(w Waveform) float64 {
	// Harmonic-rich shapes sound louder than sine and triangle tones of the same amplitude.
	if w == WaveformSquare || w == WaveformSawtooth {
		return 0.4
	}

	return 0.9
}

func parseWaveform(name string) (Waveform, bool) {
	for _, w := range []Waveform{WaveformSine, WaveformTriangle, WaveformSquare, WaveformSawtooth} {
		if string(w) == name {
			return w, true
		}
	}

	return "", false
}

// envelope scales the sample at index i of a tone that is n samples long, e.g. to fade it out.
type envelope func(i, n int) float64

// decay returns an envelope that decays exponentially with the given time constant.
func decay(timeConstant time.Duration) envelope {
	return func(i, n int) float64 {
		return math.Exp(-float64(i) / (timeConstant.Seconds() * float64(n)))
	}
}

// tone renders duration samples of a tone that sweeps from startFreq to endFreq.
// The phase is accumulated per sample, so sweeps stay continuous, and each segment is ramped up
// over its first samples so the tone doesn't click.
func tone(sampleRate int, w Waveform, startFreq, endFreq float64, duration time.Duration, gain float64, envelopes ...envelope) []int {
	n := int(math.Ceil(float64(duration) * float64(sampleRate) / float64(time.Second)))
	data := make([]int, n)
	fade := fadeSamples(sampleRate, toneFade, n)

	phase := 0.0
	for i := range data {
		phase += (startFreq + (endFreq-startFreq)*float64(i)/float64(n)) / float64(sampleRate)
		amplitude := gain * wave(w, phase) * rampUp(i, fade) * fadeDown(i, n, fade)
		for _, e := range envelopes {
			amplitude *= e(i, n)
		}
		data[i] = clampInt16(math.Round(amplitude * maxInt16))
	}

	return data
}

// partial is one sine component of a struck tone: its frequency relative to the base frequency,
// its amplitude and the time constant its volume decays with.
type partial struct {
	ratio float64
	gain  float64
	decay time.Duration
}

// softBlipPartials is a nearly pure sine with a weak octave: no attack transient and no brightness,
// so the blip stays out of the way of the spoken response.
var softBlipPartials = []partial{
	{ratio: 1, gain: 1, decay: 45 * time.Millisecond},
	{ratio: 2, gain: 0.15, decay: 30 * time.Millisecond},
}

// woodTickPartials approximate a struck marimba bar: the fundamental with a slightly inharmonic
// second partial, which is what makes the tick sound wooden instead of electronic.
var woodTickPartials = []partial{
	{ratio: 1, gain: 1, decay: 55 * time.Millisecond},
	{ratio: 2.4, gain: 0.25, decay: 30 * time.Millisecond},
	{ratio: 3.9, gain: 0.08, decay: 18 * time.Millisecond},
}

// chimePartials are the harmonic partials of a soft marimba-like note: the fundamental carrying the
// tone, a brief second-harmonic strike and a hint of the third.
var chimePartials = []partial{
	{ratio: 1, gain: 1, decay: 260 * time.Millisecond},
	{ratio: 2, gain: 0.3, decay: 130 * time.Millisecond},
	{ratio: 3, gain: 0.08, decay: 70 * time.Millisecond},
}

// triangleInstrumentPartials approximate the spectrum of a struck steel triangle: the inharmonic
// partial ratios of a free-free bar, whose beating gives the instrument its long metallic ring.
// The highest partial stays below the Nyquist frequency of the notification sample rate.
// They decay fast enough to ring out within the tone's length instead of being cut off.
var triangleInstrumentPartials = []partial{
	{ratio: 1, gain: 0.45, decay: 400 * time.Millisecond},
	{ratio: 2.76, gain: 0.4, decay: 320 * time.Millisecond},
	{ratio: 4.1, gain: 0.25, decay: 240 * time.Millisecond},
	{ratio: 5.4, gain: 0.2, decay: 170 * time.Millisecond},
}

// struckParams describes a struck instrument tone: a base frequency, optionally gliding towards
// glideTo, built from the given partials and played at gain, ramped up over fade and faded out
// over tail so a tone that is cut off by its length doesn't end audibly.
type struckParams struct {
	baseFreq float64
	glideTo  float64
	partials []partial
	duration time.Duration
	gain     float64
	fade     time.Duration
	tail     time.Duration
}

// struckTone renders a struck instrument tone as a sum of exponentially decaying sine partials,
// e.g. a soft blip, a marimba note or a steel triangle. The phase is accumulated per sample, so a
// pitch glide stays continuous, and the tone is ramped up over its first samples so it doesn't click.
func struckTone(sampleRate int, p struckParams) []int {
	n := int(math.Ceil(float64(p.duration) * float64(sampleRate) / float64(time.Second)))
	data := make([]int, n)
	fade := fadeSamples(sampleRate, p.fade, n)
	tail := tailSamples(sampleRate, p.tail, n)
	endFreq := p.glideTo
	if endFreq <= 0 {
		endFreq = p.baseFreq
	}

	phase := 0.0
	for i := range data {
		t := float64(i) / float64(sampleRate)
		phase += (p.baseFreq + (endFreq-p.baseFreq)*float64(i)/float64(n)) / float64(sampleRate)
		amplitude := 0.0
		for _, part := range p.partials {
			amplitude += part.gain * math.Sin(2*math.Pi*part.ratio*phase) * math.Exp(-t/part.decay.Seconds())
		}
		data[i] = clampInt16(math.Round(p.gain * amplitude * rampUp(i, fade) * fadeDown(i, n, tail) * maxInt16))
	}

	return data
}

// fadeSamples is the number of samples a ramp of the given length spans, never more than half a tone.
// An unset ramp length falls back to toneFade.
func fadeSamples(sampleRate int, ramp time.Duration, n int) int {
	if ramp <= 0 {
		ramp = toneFade
	}

	return max(1, min(int(ramp.Seconds()*float64(sampleRate)), n/2))
}

// tailSamples is the number of samples a fade-out of the given length spans, 0 when unset,
// never more than half a tone.
func tailSamples(sampleRate int, tail time.Duration, n int) int {
	if tail <= 0 {
		return 0
	}

	return max(1, min(int(tail.Seconds()*float64(sampleRate)), n/2))
}

// fadeDown ramps the amplitude of the last samples of a tone down to silence along a cosine, so a
// tone that is still audible when its length runs out rings out instead of being cut off.
// It does nothing when samples is 0.
func fadeDown(i, n, samples int) float64 {
	start := n - samples
	if samples <= 0 || i < start {
		return 1
	}

	return 0.5 * (1 + math.Cos(math.Pi*float64(i-start)/float64(samples)))
}

// noiseBurst renders duration samples of a high-passed white noise burst, e.g. the clink of struck
// metal. The noise is generated from a fixed seed so notifications stay reproducible.
func noiseBurst(sampleRate int, duration time.Duration, gain float64, timeConstant time.Duration) []int {
	n := int(math.Ceil(float64(duration) * float64(sampleRate) / float64(time.Second)))
	data := make([]int, n)
	fade := fadeSamples(sampleRate, noiseFade, n)
	rng := rand.New(rand.NewPCG(1, 1))

	prev := 0.0
	for i := range data {
		t := float64(i) / float64(sampleRate)
		// Differencing the noise emphasizes the high frequencies that make the clink sizzle.
		noise := rng.Float64()*2 - 1
		data[i] = clampInt16(math.Round(gain * (noise - prev) * math.Exp(-t/timeConstant.Seconds()) * rampUp(i, fade) * maxInt16))
		prev = noise
	}

	return data
}

// overlay adds the samples of extra into base starting at the given offset, extending base as needed.
func overlay(sampleRate int, base, extra []int, offset time.Duration) []int {
	start := int(float64(offset) * float64(sampleRate) / float64(time.Second))
	if end := start + len(extra); end > len(base) {
		grown := make([]int, end)
		copy(grown, base)
		base = grown
	}
	for i, s := range extra {
		base[start+i] = clampInt16(float64(base[start+i] + s))
	}

	return base
}

// clampInt16 rounds a sample down into the int16 range the WAV is encoded with.
func clampInt16(v float64) int {
	return int(min(max(v, -maxInt16), maxInt16))
}

// rampUp ramps the amplitude of the first samples of a tone segment up to full volume.
func rampUp(i, samples int) float64 {
	if i >= samples {
		return 1
	}

	return float64(i+1) / float64(samples)
}

func silence(sampleRate int, duration time.Duration) []int {
	return make([]int, int(math.Ceil(float64(duration)*float64(sampleRate)/float64(time.Second))))
}

// wave evaluates the waveform shape at the given phase, in cycles (i.e. one period is 1.0).
func wave(w Waveform, phase float64) float64 {
	frac := phase - math.Floor(phase)

	switch w {
	case WaveformTriangle:
		switch {
		case frac < 0.25:
			return 4 * frac
		case frac < 0.75:
			return 2 - 4*frac
		default:
			return 4*frac - 4
		}
	case WaveformSquare:
		if frac < 0.5 {
			return 1
		}

		return -1
	case WaveformSawtooth:
		return 2*frac - 1
	default:
		return math.Sin(2 * math.Pi * phase)
	}
}

func wavBytes(sampleRate int, data []int) ([]byte, error) {
	buf := &audio.IntBuffer{
		Format:         &audio.Format{SampleRate: sampleRate, NumChannels: 1},
		Data:           data,
		SourceBitDepth: 16,
	}

	wavFile := &writerseeker.WriterSeeker{}
	encoder := wav.NewEncoder(wavFile, buf.Format.SampleRate, 16, 1, 1)

	if err := encoder.Write(buf.AsIntBuffer()); err != nil {
		return nil, fmt.Errorf("write wav: %w", err)
	}

	if err := encoder.Close(); err != nil {
		return nil, fmt.Errorf("close wav encoder: %w", err)
	}

	b, err := io.ReadAll(wavFile.Reader())
	if err != nil {
		return nil, fmt.Errorf("read generated wav: %w", err)
	}

	return b, nil
}
