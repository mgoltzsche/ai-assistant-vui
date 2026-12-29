package main

import (
	"bytes"
	"fmt"
	"io"

	"github.com/go-audio/audio"
	"github.com/go-audio/wav"
	"github.com/orcaman/writerseeker"
)

// encodeWav encodes 16 bit mono samples as a riff wave file, which is the
// format the server expects in Utterance.audio.
func encodeWav(samples []int16, rate int) ([]byte, error) {
	data := make([]int, len(samples))
	for i, sample := range samples {
		data[i] = int(sample)
	}

	buffer := &audio.IntBuffer{
		Format:         &audio.Format{SampleRate: rate, NumChannels: 1},
		Data:           data,
		SourceBitDepth: 16,
	}

	wavFile := &writerseeker.WriterSeeker{}
	encoder := wav.NewEncoder(wavFile, rate, 16, 1, 1)
	if err := encoder.Write(buffer); err != nil {
		return nil, fmt.Errorf("encoder write buffer: %w", err)
	}
	if err := encoder.Close(); err != nil {
		return nil, fmt.Errorf("encoder close: %w", err)
	}

	riffWav, err := io.ReadAll(wavFile.Reader())
	if err != nil {
		return nil, fmt.Errorf("reading wav into memory: %w", err)
	}

	return riffWav, nil
}

// decodeWav decodes a riff wave file into 16 bit samples, mixed down to mono,
// which is the format the server sends in Utterance.audio.
func decodeWav(data []byte) (samples []int16, rate int, err error) {
	decoder := wav.NewDecoder(bytes.NewReader(data))
	decoder.ReadInfo()
	if err := decoder.Err(); err != nil {
		return nil, 0, fmt.Errorf("read wave file headers: %w", err)
	}

	if decoder.SampleBitDepth() != 16 {
		return nil, 0, fmt.Errorf("wave data with unsupported bit depth of %d provided, expected 16", decoder.SampleBitDepth())
	}

	buffer, err := decoder.FullPCMBuffer()
	if err != nil {
		return nil, 0, fmt.Errorf("read full pcm buffer: %w", err)
	}

	channels := int(decoder.NumChans)
	if channels < 1 {
		channels = 1
	}

	samples = make([]int16, len(buffer.Data)/channels)
	for i := range samples {
		sum := 0
		for ch := 0; ch < channels; ch++ {
			sum += buffer.Data[i*channels+ch]
		}
		samples[i] = int16(sum / channels)
	}

	return samples, int(decoder.SampleRate), nil
}
