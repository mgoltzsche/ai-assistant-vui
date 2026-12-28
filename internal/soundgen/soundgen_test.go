package soundgen

import (
	"bytes"
	"math"
	"testing"
	"time"

	"github.com/go-audio/wav"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGenerateNotification(t *testing.T) {
	for _, name := range NotificationSounds {
		t.Run(name, func(t *testing.T) {
			sound := generate(t, name)

			if name == SoundNone {
				assert.Empty(t, sound, "a disabled notification must not contain audio")
				return
			}

			samples := decodeWav(t, sound, DefaultSampleRate)
			assert.Greater(t, len(samples), 1600, "expected at least 100ms of audio")
			assert.Less(t, len(samples), DefaultSampleRate, "expected less than 1s of audio: a notification delays the response by its length")
			assert.Greater(t, float64(peak(samples)), 0.1*maxInt16, "expected an audible tone")
			assert.Less(t, float64(peak(samples)), maxInt16, "expected headroom so the tone doesn't clip")
			assert.Less(t, float64(abs(samples[0])), 0.25*maxInt16, "expected a soft start so the tone doesn't click")
			assert.Less(t, float64(abs(samples[len(samples)-1])), 0.1*float64(peak(samples)),
				"expected the last sample to be near zero so the tone doesn't end on a step")
			for i, s := range samples {
				if s < -32768 || s > 32767 {
					t.Fatalf("sample %d overflows int16: %d", i, s)
				}
			}
		})
	}
}

func TestGenerateNotificationDefaultsToWoodTick(t *testing.T) {
	defaultSound := generate(t, "")

	for _, name := range []string{"", "  ", DefaultNotificationSound} {
		assert.Equal(t, defaultSound, generate(t, name), "name %q", name)
	}
	assert.Equal(t, generate(t, SoundWoodTick), defaultSound)
}

func TestGenerateNotificationNamesAreCaseInsensitive(t *testing.T) {
	assert.Equal(t, generate(t, SoundWoodTick), generate(t, " Wood-Tick "))
}

func TestGenerateNotificationTriangleInstrumentDiffersFromTriangleWave(t *testing.T) {
	assert.NotEqual(t, generate(t, SoundTriangle), generate(t, SoundTriangleInstrument))
}

func TestGenerateNotificationUnknownName(t *testing.T) {
	_, err := Notification{Name: "bagpipe"}.Generate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown notification sound", "err: %s", err)
	assert.Contains(t, err.Error(), SoundSoftBlip, "the error should list the available sounds")
}

func TestValidateNotification(t *testing.T) {
	for _, name := range NotificationSounds {
		require.NoError(t, Notification{Name: name}.Validate(), "name: %s", name)
	}
	require.NoError(t, Notification{}.Validate(), "the default sound is valid")
	assert.Error(t, Notification{Name: "bagpipe"}.Validate())
}

func TestValidateNotificationVolume(t *testing.T) {
	for _, volume := range []float64{0, 0.5, 1} {
		require.NoError(t, Notification{Name: SoundBeep, Volume: volume}.Validate(), "volume: %g", volume)
	}

	assert.Error(t, Notification{Name: SoundBeep, Volume: 1.5}.Validate())
	assert.Error(t, Notification{Name: SoundBeep, Volume: -0.1}.Validate())
}

func TestNotificationVolumeScalesAmplitude(t *testing.T) {
	full := decodeWav(t, generate(t, SoundSoftBlip), DefaultSampleRate)

	halfSound, err := Notification{Name: SoundSoftBlip, Volume: 0.5}.Generate()
	require.NoError(t, err)
	half := decodeWav(t, halfSound, DefaultSampleRate)

	assert.InDelta(t, float64(peak(full))*0.5, float64(peak(half)), 2, "half volume should halve the amplitude")
	assert.Greater(t, peak(half), 0, "the sound should still be audible")
}

func TestSoftBlipFallsInPitch(t *testing.T) {
	samples := decodeWav(t, generate(t, SoundSoftBlip), DefaultSampleRate)

	// A falling glide oscillates slower towards its end, so it crosses zero less often.
	third := len(samples) / 3
	first, last := samples[:third], samples[2*third:]
	assert.Less(t, rate(last), rate(first), "the blip should glide downwards, which reads as confirmed")
}

func TestWoodTickHasInharmonicSecondPartial(t *testing.T) {
	samples := decodeWav(t, generate(t, SoundWoodTick), DefaultSampleRate)

	assert.Greater(t, magnitude(samples, 660), magnitude(samples, 1584), "the tick should have a clear pitch")
	assert.Greater(t, magnitude(samples, 1584), magnitude(samples, 1320),
		"the inharmonic partial (2.4x) should dominate the harmonic (2x), which is what makes it sound wooden")
}

func TestToneGeneratesTriangleShape(t *testing.T) {
	// 125Hz at a sample rate of 1kHz: one period spans 8 samples, hitting both peaks.
	samples := tone(1000, WaveformTriangle, 125, 125, 80*time.Millisecond, 1)
	require.Len(t, samples, 80)

	// Checked after the fade-in: rising to the peak, falling through zero to the negative peak.
	for i, want := range []float64{0.5, 1, 0.5, 0, -0.5, -1, -0.5, 0} {
		assert.InDelta(t, want*maxInt16, samples[8+i], 1, "sample %d of the second period", i)
	}

	assert.Less(t, float64(abs(samples[0])), 0.2*maxInt16, "the tone starts faded")
	assert.Greater(t, float64(peak(samples)), 0.9*maxInt16, "the tone reaches its configured gain")
}

func TestToneSweepsFrequency(t *testing.T) {
	samples := tone(16000, WaveformTriangle, 400, 900, 250*time.Millisecond, 1)
	require.Len(t, samples, 4000)

	assert.Greater(t, rate(samples[2000:]), rate(samples[:2000]),
		"a rising sweep should oscillate faster towards its end")
}

func TestDingDecays(t *testing.T) {
	samples := decodeWav(t, generate(t, SoundDing), DefaultSampleRate)

	assert.Greater(t, peak(samples[:len(samples)/4]), peak(samples[len(samples)*3/4:]),
		"the tail should be quieter than the attack")
}

func TestDoubleBeepHasTwoSegments(t *testing.T) {
	samples := decodeWav(t, generate(t, SoundDoubleBeep), DefaultSampleRate)

	assert.Greater(t, len(samples), 3*DefaultSampleRate/10, "expected two blips and the gap between them")
	assert.Zero(t, samples[len(samples)/2], "the gap between the blips should be silent")
}

func TestModernChimeHasTwoNotes(t *testing.T) {
	samples := decodeWav(t, generate(t, SoundModernChime), DefaultSampleRate)

	// A soft chime of two notes a fourth apart: G5 followed by C6.
	assert.Greater(t, magnitude(samples, 784), magnitude(samples, 900), "the first note should sound")
	assert.Greater(t, magnitude(samples, 1046.5), magnitude(samples, 900), "the second note should sound")
}

func TestTriangleInstrumentRingsOut(t *testing.T) {
	samples := decodeWav(t, generate(t, SoundTriangleInstrument), DefaultSampleRate)

	// The ring is faded out over its last samples instead of being cut off at the tone's length.
	tail := samples[len(samples)-int(0.02*DefaultSampleRate):]
	assert.Less(t, float64(peak(tail)), 0.1*float64(peak(samples)), "the ring should fade into silence")
}

func TestTriangleInstrumentSoundsMetallic(t *testing.T) {
	samples := decodeWav(t, generate(t, SoundTriangleInstrument), DefaultSampleRate)
	assert.Greater(t, len(samples), 8000, "a struck triangle keeps ringing")

	// Skipped the clink of the beater: what remains is the ring of the bar.
	ring := samples[int(0.06*DefaultSampleRate):]
	assert.Greater(t, magnitude(ring, 1400), magnitude(ring, 900), "the bar should ring at its base frequency")
	assert.Greater(t, magnitude(ring, 3864), magnitude(ring, 2800),
		"inharmonic partials (3864Hz) should dominate the harmonics (2800Hz), which is what makes it sound like metal")
	assert.Greater(t, peak(samples[:len(samples)/4]), peak(samples[len(samples)*3/4:]), "the ring should decay")
}

func TestGenerateNotificationIsDeterministic(t *testing.T) {
	for _, name := range NotificationSounds {
		assert.Equal(t, generate(t, name), generate(t, name), "name: %s", name)
	}
}

func TestGenerateSound(t *testing.T) {
	sound, err := GenerateSound(16000, 440, 500*time.Millisecond)
	require.NoError(t, err)

	samples := decodeWav(t, sound, 16000)
	assert.Len(t, samples, 8000)
	assert.Greater(t, float64(peak(samples)), 0.9*maxInt16)
}

// generate renders the named notification sound at the default sample rate and volume.
func generate(t *testing.T, name string) []byte {
	t.Helper()

	sound, err := Notification{Name: name}.Generate()
	require.NoError(t, err)

	return sound
}

func decodeWav(t *testing.T, b []byte, sampleRate int) []int {
	t.Helper()

	decoder := wav.NewDecoder(bytes.NewReader(b))
	buf, err := decoder.FullPCMBuffer()
	require.NoError(t, err)
	require.NotNil(t, decoder.Format())
	assert.Equal(t, sampleRate, decoder.Format().SampleRate)
	assert.Equal(t, 1, decoder.Format().NumChannels)

	return buf.Data
}

func peak(samples []int) int {
	maxAbs := 0
	for _, s := range samples {
		if abs(s) > maxAbs {
			maxAbs = abs(s)
		}
	}

	return maxAbs
}

func abs(v int) int {
	return int(math.Abs(float64(v)))
}

// rate counts the zero crossings per sample, a coarse measure of how fast a tone oscillates.
func rate(samples []int) float64 {
	return float64(zeroCrossings(samples)) / float64(len(samples))
}

// zeroCrossings counts the sign changes of the samples, ignoring silence.
func zeroCrossings(samples []int) int {
	count := 0
	prev := 0
	for _, s := range samples {
		if s == 0 {
			continue
		}
		if (prev < 0) != (s < 0) {
			count++
		}
		prev = s
	}

	return count
}

// magnitude measures the strength of a frequency in the samples using the Goertzel algorithm.
func magnitude(samples []int, freq float64) float64 {
	coeff := 2 * math.Cos(2*math.Pi*freq/DefaultSampleRate)
	var s1, s2 float64
	for _, s := range samples {
		s0 := float64(s)/maxInt16 + coeff*s1 - s2
		s2 = s1
		s1 = s0
	}

	return math.Hypot(s1-s2*math.Cos(2*math.Pi*freq/DefaultSampleRate), s2*math.Sin(2*math.Pi*freq/DefaultSampleRate))
}
