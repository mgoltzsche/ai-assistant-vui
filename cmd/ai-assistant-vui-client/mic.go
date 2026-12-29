package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"

	"github.com/gordonklaus/portaudio"
)

const (
	// sampleRate is the sample rate of the audio exchanged with the server
	// and fed to the wake word detector.
	sampleRate = 16000
	// frameSize is the recommended openWakeWord frame size: 80 ms @ 16 kHz.
	frameSize = 1280
)

// startMic opens the audio input device and emits 16 kHz mono int16 frames of
// about 80 ms into the returned channel. The returned done channel is closed
// once the stream is closed: wait for it before portaudio.Terminate().
func startMic(ctx context.Context, deviceName string) (<-chan []int16, <-chan struct{}, error) {
	device, err := inputDevice(deviceName)
	if err != nil {
		return nil, nil, err
	}

	rate := int(device.DefaultSampleRate)
	frames := frameSize
	if rate != sampleRate {
		frames = frameSize * rate / sampleRate
	}

	in := make([]int16, frames)
	stream, err := portaudio.OpenStream(portaudio.StreamParameters{
		Input: portaudio.StreamDeviceParameters{
			Device:   device,
			Channels: 1,
			Latency:  device.DefaultLowInputLatency,
		},
		SampleRate:      float64(rate),
		FramesPerBuffer: len(in),
	}, &in)
	if err != nil {
		return nil, nil, fmt.Errorf("opening audio input stream: %w", err)
	}

	if err := stream.Start(); err != nil {
		stream.Close()
		return nil, nil, fmt.Errorf("starting audio input stream: %w", err)
	}

	ch := make(chan []int16, 25)
	done := make(chan struct{})

	go func() {
		defer close(done)
		defer close(ch)
		defer stream.Close()

	loop:
		for {
			if ctx.Err() != nil {
				break
			}

			// Read blocks for at most one period. Only this goroutine
			// touches the stream: concurrent portaudio calls would race.
			if err := stream.Read(); err != nil {
				if ctx.Err() != nil {
					break
				}
				if err == portaudio.InputOverflowed {
					slog.Warn("audio input overflowed - dropped samples")
				} else {
					slog.Warn("failed to read audio stream", "err", err)
				}
				continue
			}

			frame := make([]int16, len(in))
			copy(frame, in)
			if rate != sampleRate {
				frame = resampleInt16(frame, rate, sampleRate)
			}

			select {
			case ch <- frame:
			case <-ctx.Done():
				break loop
			}
		}
	}()

	return ch, done, nil
}

func inputDevice(deviceNameOrID string) (d *portaudio.DeviceInfo, err error) {
	if deviceNameOrID == "" {
		d, err = portaudio.DefaultInputDevice()
		if err != nil {
			return nil, err
		}
	} else {
		d, err = audioDevice(deviceNameOrID)
		if err != nil {
			return nil, fmt.Errorf("get audio input device: %w", err)
		}

		if d.MaxInputChannels < 1 {
			printAvailableDevices()
			return nil, fmt.Errorf("audio device %q is not an input device or in use by another program", d.Name)
		}
	}

	slog.Info(fmt.Sprintf("using audio input device %q, sample rate: %d", d.Name, int(d.DefaultSampleRate)))

	return d, nil
}

func outputDevice(deviceNameOrID string) (d *portaudio.DeviceInfo, err error) {
	if deviceNameOrID == "" {
		d, err = portaudio.DefaultOutputDevice()
		if err != nil {
			return nil, err
		}
	} else {
		d, err = audioDevice(deviceNameOrID)
		if err != nil {
			return nil, fmt.Errorf("get audio output device: %w", err)
		}

		if d.MaxOutputChannels < 1 {
			printAvailableDevices()
			return nil, fmt.Errorf("audio device %q is not an output device or in use by another program", d.Name)
		}
	}

	slog.Info(fmt.Sprintf("using audio output device %q, sample rate: %d", d.Name, int(d.DefaultSampleRate)))

	return d, nil
}

func audioDevice(nameOrID string) (*portaudio.DeviceInfo, error) {
	devices, err := portaudio.Devices()
	if err != nil {
		return nil, fmt.Errorf("list available audio devices: %w", err)
	}

	deviceID, err := strconv.ParseInt(nameOrID, 10, 32)
	if err != nil {
		for _, d := range devices {
			if strings.Contains(d.Name, nameOrID) {
				return d, nil
			}
		}

		printAvailableDevices()

		return nil, fmt.Errorf("audio device %q not found", nameOrID)
	}

	if deviceID < 0 || deviceID >= int64(len(devices)) {
		printAvailableDevices()

		return nil, fmt.Errorf("audio device %d not found - please specify the ID of an existing device", deviceID)
	}

	return devices[deviceID], nil
}

func printAvailableDevices() {
	devices, err := portaudio.Devices()
	if err != nil {
		slog.Warn(fmt.Sprintf("get available audio devices: %s\n", err))
	}

	fmt.Fprint(os.Stderr, "\nAvailable audio devices:\n")
	format := "%2s  %-55s  %2s  %3s  %s\n"
	fmt.Fprintf(os.Stderr, format, "ID", "NAME", "IN", "OUT", "SAMPLERATE")
	for i, device := range devices {
		fmt.Fprintf(os.Stderr, "%2d  %-55s  %2d  %3d  %10d\n", i, device.Name, device.MaxInputChannels, device.MaxOutputChannels, int(device.DefaultSampleRate))
	}
	fmt.Fprintln(os.Stderr)
}

// resampleInt16 resamples the given samples via linear interpolation.
func resampleInt16(input []int16, inputRate, outputRate int) []int16 {
	if inputRate == outputRate {
		return input
	}

	ratio := float64(inputRate) / float64(outputRate)
	outputLength := int(float64(len(input)) / ratio)
	output := make([]int16, outputLength)

	for i := 0; i < outputLength-1; i++ {
		pos := float64(i) * ratio
		indexBefore := int(pos)
		indexAfter := indexBefore + 1
		if indexAfter >= len(input) {
			indexAfter = len(input) - 1
		}
		frac := pos - float64(indexBefore)
		output[i] = int16((1-frac)*float64(input[indexBefore]) + frac*float64(input[indexAfter]))
	}

	if outputLength > 0 {
		output[outputLength-1] = input[len(input)-1]
	}

	return output
}
