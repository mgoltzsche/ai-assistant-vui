package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gordonklaus/portaudio"
	"github.com/mgoltzsche/ai-assistant-vui/internal/audio"
	"github.com/mgoltzsche/ai-assistant-vui/internal/cli"
	"github.com/mgoltzsche/ai-assistant-vui/internal/tools/mcp"
	"github.com/mgoltzsche/ai-assistant-vui/internal/vad"
	"github.com/mgoltzsche/ai-assistant-vui/internal/vui"
	"github.com/mgoltzsche/ai-assistant-vui/pkg/config"
)

// Derived from https://github.com/Xbozon/go-whisper-cpp-server-example/tree/main
// and https://github.com/snakers4/silero-vad/blob/master/examples/go/cmd/main.go

func main() {
	configFile := "/etc/ai-assistant-vui/config.yaml"
	cfg, err := config.FromFile(configFile)
	configFlag := &config.Flag{File: configFile, Config: &cfg}

	flag.Var(configFlag, "config", "Path to the configuration file")
	flag.StringVar(&cfg.ServerURL, "server-url", cfg.ServerURL, "URL of the OpenAI API server that runs the LLM, including the /v1 path")
	flag.StringVar(&cfg.InputDevice, "input-device", cfg.InputDevice, "name or ID or the audio input device")
	flag.StringVar(&cfg.OutputDevice, "output-device", cfg.OutputDevice, "name or ID or the audio output device")
	flag.IntVar(&cfg.STT.MinVolume, "min-volume", cfg.STT.MinVolume, "min input volume threshold")
	flag.BoolVar(&cfg.STT.VADEnabled, "vad", cfg.STT.VADEnabled, "enable voice activity detection (VAD)")
	flag.StringVar(&cfg.STT.VADModelPath, "vad-model", cfg.STT.VADModelPath, "path to the VAD model")
	flag.StringVar(&cfg.STT.Model, "stt-model", cfg.STT.Model, "name of the STT model to use")
	flag.StringVar(&cfg.TTS.Model, "tts-model", cfg.TTS.Model, "name of the TTS model to use")
	flag.StringVar(&cfg.TTS.Voice, "tts-voice", cfg.TTS.Voice, "voice to use for TTS (e.g. speaker name or reference audio path depending on model)")
	flag.StringVar(&cfg.TTS.Lang, "tts-lang", cfg.TTS.Lang, "default language of the synthesized speech (e.g. de), empty leaves it to the model")
	flag.BoolVar(&cfg.TTS.LangDetect, "tts-lang-detect", cfg.TTS.LangDetect, "speak each answer in its own language, falling back to the default language (needs tts-lang); also enables the language-based tts model selection (tts.langModels)")
	flag.StringVar(&cfg.Chat.Model, "chat-model", cfg.Chat.Model, "name of the chat model to use")
	flag.Float64Var(&cfg.Chat.Temperature, "temperature", cfg.Chat.Temperature, "temperature parameter for the chat LLM")
	flag.StringVar(&cfg.WakeWord, "wake-word", cfg.WakeWord, "word used to address the assistent (needs to be recognized by whisper)")
	flag.StringVar(&cfg.Notification.Sound, "notification-sound", cfg.Notification.Sound, "notification sound that acknowledges a recognized request, generated programmatically (e.g. soft-blip, wood-tick, beep, chirp, ding, modern-chime, triangle-instrument, none)")
	flag.Float64Var(&cfg.Notification.Volume, "notification-volume", cfg.Notification.Volume, "volume of the notification sound between 0 and 1 (0 uses the level the sound was tuned at)")
	cli.ParseFlagsWithEnvVars(flag.CommandLine, "VUI_")

	if !configFlag.IsSet && err != nil {
		slog.Error(err.Error())
		os.Exit(1)
	}

	portaudio.Initialize()
	defer portaudio.Terminate()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go func() {
		<-ctx.Done()
		slog.Info("terminating")
	}()

	err = runAudioPipeline(ctx, cfg)
	if err != nil {
		slog.Error(err.Error())
		os.Exit(1)
	}
}

func runAudioPipeline(ctx context.Context, cfg config.Configuration) (err error) {
	audioDevice := &audio.Input{
		Device:      cfg.InputDevice,
		SampleRate:  16000,
		Channels:    1,
		MinVolume:   cfg.STT.MinVolume,
		MinDelay:    time.Second,
		MaxDuration: time.Second * 25,
	}
	audioOutput := &audio.Output{
		Device: cfg.OutputDevice,
	}
	detector := &vad.Detector{
		ModelPath: cfg.STT.VADModelPath,
	}

	audioInput, err := audioDevice.RecordAudio(ctx)
	if err != nil {
		return err
	}

	if cfg.STT.VADEnabled {
		audioInput, err = detector.DetectVoiceActivity(audioInput)
		if err != nil {
			return err
		}
	}

	wavAudioInput := audio.AudioBuffersToRiffWavs(audioInput)

	mcpServers, err := mcp.NewServers(ctx, cfg.MCPServers)
	if err != nil {
		return err
	}

	defer func() {
		if e := mcpServers.Close(); e != nil && err == nil {
			err = e
		}
	}()

	playbackRequests, conversation, err := vui.AudioPipeline(ctx, cfg, mcpServers, wavAudioInput)
	if err != nil {
		return err
	}

	done, err := audioOutput.PlayAudio(ctx, playbackRequests, conversation)
	if err != nil {
		return err
	}

	<-done

	return nil
}

/*func writeWavFile(buffer []int16, sampleRate, channels int) error {
	file, err := os.OpenFile("/output/record.wav", os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		log.Printf("ERROR: open target wav file: %s\n", err)
		return fmt.Errorf("open target wav file: %w", err)
	}
	defer file.Close()
	soundIntBuffer := &audio.IntBuffer{
		Format: &audio.Format{SampleRate: sampleRate, NumChannels: channels},
		Data:   convert.Int16ToInt(buffer),
	}
	encoder := wav.NewEncoder(file, 16000, 16, 1, 1)
	if err := encoder.Write(soundIntBuffer); err != nil {
		return fmt.Errorf("write buffer to wav file: %w", err)
	}
	if err := encoder.Close(); err != nil {
		return fmt.Errorf("encoder close: %w", err)
	}
	return nil
}*/
