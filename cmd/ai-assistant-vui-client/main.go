// Command ai-assistant-vui-client is a native client for the AI assistant VUI
// server's protobuf-over-websocket API (see api/message.proto).
//
// It mirrors the web UI's interaction model:
//   - the microphone is captured continuously via portaudio,
//   - the wake word is detected locally via openWakeWord models executed on
//     ONNX Runtime,
//   - utterances are segmented by the silero voice activity detector
//     (silero-vad-go),
//   - only utterances preceded by the wake word are sent to the server,
//   - the assistant's speech is played back via portaudio and can be
//     interrupted (barge-in) or resumed based on the server's signals,
//   - text messages can be typed on stdin.
//
// Unlike the browser the client has no acoustic echo cancellation: while the
// assistant speaks, its voice leaks into the microphone. The echo guard
// (--echo-guard) suppresses wake word and voice detections during playback,
// similar to the web UI's intro gate. Disable it to allow barge-in, which
// works best when using headphones.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/gordonklaus/portaudio"
	"github.com/mgoltzsche/ai-assistant-vui/internal/cli"
	// The binding's minor version tracks the ONNX Runtime release it wraps:
	// v1.24.x requires the v1.24.x shared library (see Dockerfile-client).
	onnxruntime "github.com/yalue/onnxruntime_go"
)

// Default model locations: the openWakeWord models are downloaded into the web
// UI's public directory by `make build-webui` and the silero VAD model (v5)
// into `data/models/` by `make download-vad-model`.
const (
	defaultWakeWordModel = "ui/public/models/hey_jarvis_v0.1.onnx"
	defaultMelSpecModel  = "ui/public/models/melspectrogram.onnx"
	defaultEmbedModel    = "ui/public/models/embedding_model.onnx"
	defaultVADModel      = "data/models/silero_vad.onnx"
)

type options struct {
	Server            string
	Channel           string
	Insecure          bool
	InputDevice       string
	OutputDevice      string
	WakeWordModels    string
	MelSpecModel      string
	EmbeddingModel    string
	VADModel          string
	VADThreshold      float64
	WakeWordThreshold float64
	WakeWordCooldown  time.Duration
	ONNXRuntimeLib    string
	MinSpeechDuration time.Duration
	EndSilence        time.Duration
	Preroll           time.Duration
	MaxDuration       time.Duration
	EchoGuard         bool
}

func main() {
	var opts options
	flag.StringVar(&opts.Server, "server", "wss://localhost:8443", "base URL of the ai-assistant-vui server (ws://, wss://, http:// or https://)")
	flag.StringVar(&opts.Channel, "channel", "default", "name of the server channel to connect to")
	flag.BoolVar(&opts.Insecure, "insecure", false, "skip verification of the server's TLS certificate")
	flag.StringVar(&opts.InputDevice, "input-device", "", "name or ID of the audio input device (defaults to the system default)")
	flag.StringVar(&opts.OutputDevice, "output-device", "", "name or ID of the audio output device (defaults to the system default)")
	flag.StringVar(&opts.WakeWordModels, "wake-word-model", defaultWakeWordModel, "comma-separated list of openWakeWord wake word model files (.onnx)")
	flag.StringVar(&opts.MelSpecModel, "melspectrogram-model", defaultMelSpecModel, "path to the openWakeWord melspectrogram model (.onnx)")
	flag.StringVar(&opts.EmbeddingModel, "embedding-model", defaultEmbedModel, "path to the openWakeWord embedding model (.onnx)")
	flag.StringVar(&opts.VADModel, "vad-model", defaultVADModel, "path to the silero VAD model (.onnx)")
	flag.Float64Var(&opts.VADThreshold, "vad-threshold", 0.5, "voice activity detection threshold between 0 and 1")
	flag.Float64Var(&opts.WakeWordThreshold, "wake-word-threshold", 0.5, "wake word detection threshold between 0 and 1")
	flag.DurationVar(&opts.WakeWordCooldown, "wake-word-cooldown", 2*time.Second, "minimum time between two wake word detections")
	flag.StringVar(&opts.ONNXRuntimeLib, "onnxruntime-lib", "", "path to the libonnxruntime shared library (defaults to the system library search)")
	flag.DurationVar(&opts.MinSpeechDuration, "min-speech-duration", 250*time.Millisecond, "minimum speech duration of a voice segment, shorter segments are treated as misfires")
	flag.DurationVar(&opts.EndSilence, "end-silence", 800*time.Millisecond, "trailing silence duration that ends a voice segment")
	flag.DurationVar(&opts.Preroll, "preroll", 300*time.Millisecond, "audio duration included in front of a voice segment start")
	flag.DurationVar(&opts.MaxDuration, "max-duration", 25*time.Second, "maximum duration of a voice segment")
	flag.BoolVar(&opts.EchoGuard, "echo-guard", true, "suppress wake word and voice detection while the assistant is speaking (the client has no echo cancellation)")
	cli.ParseFlagsWithEnvVars(flag.CommandLine, "VUIC_")

	portaudio.Initialize()
	defer portaudio.Terminate()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, opts); err != nil {
		slog.Error(err.Error())
		os.Exit(1)
	}
}

func run(ctx context.Context, opts options) error {
	// Cancellable context so that early error returns can stop the audio goroutines.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	wsURL, err := websocketURL(opts.Server, opts.Channel)
	if err != nil {
		return err
	}

	if err := initONNXRuntime(opts.ONNXRuntimeLib); err != nil {
		slog.Warn("failed to initialize the ONNX Runtime environment", "err", err)
	}

	ctrl := newController(opts)
	defer ctrl.close()

	// The wake word and voice activity models are a hard requirement:
	// the client refuses to start without them.
	vad, err := newSegmenter(segmenterConfig{
		SampleRate:        sampleRate,
		ModelPath:         opts.VADModel,
		Threshold:         float32(opts.VADThreshold),
		MinSpeechDuration: opts.MinSpeechDuration,
		EndSilence:        opts.EndSilence,
		Preroll:           opts.Preroll,
		MaxDuration:       opts.MaxDuration,
	})
	if err != nil {
		return fmt.Errorf("voice activity detection unavailable (see --vad-model, downloaded by make download-vad-model): %w", err)
	}
	ctrl.vad = vad

	wake, err := newWakeWordDetector(opts.MelSpecModel, opts.EmbeddingModel, modelPaths(opts.WakeWordModels), opts.WakeWordThreshold, opts.WakeWordCooldown, ctrl.handleWakeWordLocked)
	if err != nil {
		return fmt.Errorf("wake word detection unavailable (see --wake-word-model, --melspectrogram-model, --embedding-model, downloaded by make build-webui): %w", err)
	}
	ctrl.wake = wake

	if err := ctrl.player.Start(ctx); err != nil {
		return err
	}

	frames, micDone, err := startMic(ctx, opts.InputDevice)
	if err != nil {
		// Stop the playback goroutine that is already running.
		cancel()
		ctrl.player.Wait()
		return err
	}
	captureDone := make(chan struct{})
	go func() {
		defer close(captureDone)
		ctrl.captureMic(ctx, frames)
	}()

	ctrl.ws = newWSClient(wsURL, opts.Insecure, ctrl.onServerMessage)
	go ctrl.ws.run(ctx)

	go ctrl.readStdin(ctx)

	<-ctx.Done()
	slog.Info("terminating")

	// Wait for the audio goroutines to leave portaudio before Terminate and
	// for capture to stop before ctrl.close frees the ONNX models. The
	// deadline only guards against a wedged device.
	deadline := time.After(5 * time.Second)
	for _, step := range []struct {
		name string
		done <-chan struct{}
	}{
		{"audio input", micDone},
		{"voice capture", captureDone},
		{"audio playback", ctrl.player.done},
	} {
		select {
		case <-step.done:
		case <-deadline:
			slog.Error("timed out waiting for the audio goroutine to stop, exiting without cleanup", "step", step.name)
			os.Exit(1)
		}
	}

	return nil
}

// initONNXRuntime initializes the ONNX Runtime environment that the wake word
// detector runs its models on. Without an explicit library path the binding
// looks for "onnxruntime.so" while distributions and the official releases
// ship "libonnxruntime.so[.1]", so those names are tried as a fallback.
func initONNXRuntime(libPath string) error {
	if libPath != "" {
		onnxruntime.SetSharedLibraryPath(libPath)
		return onnxruntime.InitializeEnvironment()
	}

	err := onnxruntime.InitializeEnvironment()
	for _, name := range []string{"libonnxruntime.so.1", "libonnxruntime.so"} {
		if err == nil {
			return nil
		}
		onnxruntime.SetSharedLibraryPath(name)
		err = onnxruntime.InitializeEnvironment()
	}
	return err
}

func modelPaths(list string) []string {
	var paths []string
	for _, path := range strings.Split(list, ",") {
		if path = strings.TrimSpace(path); path != "" {
			paths = append(paths, path)
		}
	}
	return paths
}

// websocketURL derives the audio channel websocket URL from the server base
// URL, accepting http(s):// as aliases for ws(s)://.
func websocketURL(server, channel string) (string, error) {
	u, err := url.Parse(strings.TrimRight(server, "/"))
	if err != nil {
		return "", fmt.Errorf("parse server URL: %w", err)
	}

	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	case "ws", "wss":
	default:
		return "", fmt.Errorf("unsupported server URL scheme %q, expected one of ws, wss, http, https", u.Scheme)
	}

	u.Path = u.Path + "/channels/" + url.PathEscape(channel) + "/audio"

	return u.String(), nil
}
