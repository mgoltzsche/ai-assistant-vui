package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/mgoltzsche/ai-assistant-vui/internal/generated/api/chat"
	"github.com/streamer45/silero-vad-go/speech"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	onnxruntime "github.com/yalue/onnxruntime_go"
	"google.golang.org/protobuf/proto"
)

func TestWebsocketURL(t *testing.T) {
	for _, tc := range []struct {
		server   string
		channel  string
		expected string
	}{
		{server: "wss://host:8443", channel: "default", expected: "wss://host:8443/channels/default/audio"},
		{server: "wss://host:8443/", channel: "default", expected: "wss://host:8443/channels/default/audio"},
		{server: "https://host:8443", channel: "kitchen", expected: "wss://host:8443/channels/kitchen/audio"},
		{server: "http://host:8080", channel: "default", expected: "ws://host:8080/channels/default/audio"},
		{server: "ws://host:8080", channel: "default", expected: "ws://host:8080/channels/default/audio"},
	} {
		url, err := websocketURL(tc.server, tc.channel)
		require.NoError(t, err)
		assert.Equal(t, tc.expected, url)
	}

	_, err := websocketURL("ftp://host", "default")
	assert.Error(t, err)
}

func TestWavRoundTrip(t *testing.T) {
	samples := []int16{0, 1, -1, 32767, -32768, 100, -100}

	wav, err := encodeWav(samples, sampleRate)
	require.NoError(t, err)

	decoded, rate, err := decodeWav(wav)
	require.NoError(t, err)
	assert.Equal(t, sampleRate, rate)
	assert.Equal(t, samples, decoded)
}

func TestTrimToWakeWord(t *testing.T) {
	samples := make([]int16, 16000*3) // 3 s segment

	// No wake word position: keep the segment as is.
	assert.Equal(t, samples, trimToWakeWord(samples, 48000, -1))

	// The wake word ended 1 s before the segment end: keep the lookback
	// window in front of the detection plus the 1 s after it.
	trimmed := trimToWakeWord(samples, 48000, 32000)
	assert.Equal(t, int(16000+wakeWordLookbackSamples), len(trimmed))

	// The wake word ended long before the segment start: nothing to trim.
	assert.Equal(t, samples, trimToWakeWord(samples, 48000, 22400))
}

// fakeVoiceDetector is a voiceDetector stub that mimics the silero detector:
// it reports a speech start at the given window index and, like the upstream
// library, reports a segment that ends in a later call as an error.
type fakeVoiceDetector struct {
	startWindow int // window index that triggers the speech start, -1 = never
	endWindow   int // window index that triggers the speech end, -1 = never
	calls       int
	resets      int
}

func (f *fakeVoiceDetector) Detect(pcm []float32) ([]speech.Segment, error) {
	w := f.calls
	f.calls++

	// The real detector processes the first 512-sample window of each call.
	sec := func(window int) float64 { return float64(window+1) * sileroWindowSize / sampleRate }

	switch {
	case w == f.startWindow && w == f.endWindow:
		return []speech.Segment{{SpeechStartAt: sec(f.startWindow), SpeechEndAt: sec(f.endWindow)}}, nil
	case w == f.startWindow:
		return []speech.Segment{{SpeechStartAt: sec(w)}}, nil
	case w == f.endWindow:
		return nil, fmt.Errorf("unexpected speech end")
	}

	return nil, nil
}

func (f *fakeVoiceDetector) Reset() error {
	f.resets++
	return nil
}

func (f *fakeVoiceDetector) Destroy() error { return nil }

func testSegmenterConfig() segmenterConfig {
	return segmenterConfig{
		SampleRate:        sampleRate,
		Threshold:         0.5,
		MinSpeechDuration: 250 * time.Millisecond,
		EndSilence:        800 * time.Millisecond,
		Preroll:           300 * time.Millisecond,
		MaxDuration:       10 * time.Second,
	}
}

// feedFrames feeds frames of silence until the segmenter emitted an event or
// the frame budget was exhausted.
func feedFrames(s *segmenter, maxFrames int) []segmentEvent {
	frame := make([]int16, frameSize)
	var events []segmentEvent
	for i := 0; i < maxFrames && len(events) == 0; i++ {
		events = append(events, s.feed(frame)...)
	}
	return events
}

func TestSegmenterSegment(t *testing.T) {
	detector := &fakeVoiceDetector{startWindow: 5, endWindow: 20}
	s := newSegmenterWithDetector(testSegmenterConfig(), detector)

	events := feedFrames(s, 30)
	require.Len(t, events, 1)
	assert.False(t, events[0].misfire)

	// The speech spanned detector windows 6..21 (1-based sample positions):
	// start 6*512, end 21*512, plus the preroll clamped at the buffer start.
	assert.Equal(t, int64(21*sileroWindowSize), events[0].endSample)
	assert.Len(t, events[0].samples, 21*sileroWindowSize)
}

func TestSegmenterMisfire(t *testing.T) {
	detector := &fakeVoiceDetector{startWindow: 5, endWindow: 8}
	s := newSegmenterWithDetector(testSegmenterConfig(), detector)

	events := feedFrames(s, 30)
	require.Len(t, events, 1)
	assert.True(t, events[0].misfire)
}

func TestSegmenterMaxDuration(t *testing.T) {
	cfg := testSegmenterConfig()
	cfg.MaxDuration = time.Second
	detector := &fakeVoiceDetector{startWindow: 2, endWindow: -1}
	s := newSegmenterWithDetector(cfg, detector)

	events := feedFrames(s, 60)
	require.NotEmpty(t, events)
	// The segment was force-ended after the max duration and the detector was
	// reset to clear its triggered state.
	assert.Equal(t, 1, detector.resets)
	assert.GreaterOrEqual(t, events[0].endSample, int64(2*sileroWindowSize+sampleRate))
}

func TestInspectONNX(t *testing.T) {
	for _, tc := range []struct{ path, input string }{
		{"../../ui/public/models/melspectrogram.onnx", "input"},
		{"../../ui/public/models/embedding_model.onnx", "input_1"},
		{"../../ui/public/models/hey_jarvis_v0.1.onnx", "x.1"},
	} {
		if _, err := os.Stat(tc.path); err != nil {
			t.Skipf("model %s not downloaded (run make build-webui)", tc.path)
		}

		inputs, outputs, err := inspectONNX(tc.path)
		require.NoError(t, err)
		require.NotEmpty(t, inputs)
		require.NotEmpty(t, outputs)
		assert.Equal(t, tc.input, inputs[0].name)
		assert.NotEmpty(t, outputs[0].name)
	}
}

func TestPlayerPauseResumeDiscard(t *testing.T) {
	p := newPlayer("")

	wav, err := encodeWav(make([]int16, frameSize), sampleRate)
	require.NoError(t, err)

	p.Play(wav)
	p.Play(wav)
	assert.Len(t, p.queue, 2)
	assert.True(t, p.SpeechActive())

	// Nothing was playing yet: everything queued is retained on pause.
	p.Pause()
	assert.True(t, p.paused)
	assert.Empty(t, p.queue)
	assert.Len(t, p.held, 2)

	// Audio arriving while paused is retained as well.
	p.Play(wav)
	assert.Len(t, p.held, 3)

	p.Resume()
	assert.False(t, p.paused)
	assert.Len(t, p.queue, 3)
	assert.Empty(t, p.held)

	p.Discard()
	assert.False(t, p.paused)
	assert.Empty(t, p.queue)
	assert.Empty(t, p.held)
	assert.Empty(t, p.sentences)
}

func TestPlayerDrainCallbacks(t *testing.T) {
	p := newPlayer("")

	fired := make(chan struct{})
	p.OnDrained(func() { close(fired) })
	select {
	case <-fired: // fires right away when nothing is pending
	case <-time.After(time.Second):
		t.Fatal("drain callback did not fire")
	}

	fired2 := make(chan struct{})
	wav, err := encodeWav(make([]int16, frameSize), sampleRate)
	require.NoError(t, err)
	p.Play(wav)
	p.OnDrained(func() { close(fired2) })
	select {
	case <-fired2:
		t.Fatal("drain callback fired while speech is pending")
	case <-time.After(50 * time.Millisecond):
	}

	// Play everything out.
	for p.playing != nil || len(p.queue) > 0 {
		p.mu.Lock()
		p.fillLocked(make([]int16, frameSize))
		p.mu.Unlock()
	}
	p.checkDrained()
	select {
	case <-fired2:
	case <-time.After(time.Second):
		t.Fatal("drain callback did not fire after draining")
	}
}

func TestControllerIntroGate(t *testing.T) {
	ctrl := newController(options{EchoGuard: true})
	ctrl.ws = newWSClient("", false, nil)

	// While the intro is being spoken wake words are ignored.
	ctrl.handleWakeWordLocked("hey_jarvis", 16000)
	assert.False(t, ctrl.wakeConfirmed)

	// Segments without wake word confirmation are dropped.
	ctrl.introComplete()
	ctrl.handleSegmentLocked(make([]int16, frameSize), 16000)
	assert.False(t, ctrl.wakeConfirmed)

	// After the intro completed the wake word is confirmed and the next
	// segment is consumed.
	ctrl.handleWakeWordLocked("hey_jarvis", 16000)
	assert.True(t, ctrl.wakeConfirmed)
	ctrl.handleSegmentLocked(make([]int16, frameSize), 16000)
	assert.False(t, ctrl.wakeConfirmed)
	assert.Equal(t, int64(-1), ctrl.wakeEndSample)
}

func TestWSClientExchange(t *testing.T) {
	received := make(chan *chat.ClientMessage, 10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		require.NoError(t, err)
		defer conn.CloseNow()

		for {
			_, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}

			msg := &chat.ClientMessage{}
			require.NoError(t, proto.Unmarshal(data, msg))
			received <- msg

			// Acknowledge with an assistant utterance.
			u := &chat.Utterance{}
			u.SetRole(chat.Role_ROLE_ASSISTANT)
			u.SetText("hi")
			reply := &chat.ServerMessage{}
			reply.SetUtterance(u)
			b, err := proto.Marshal(reply)
			require.NoError(t, err)
			require.NoError(t, conn.Write(r.Context(), websocket.MessageBinary, b))
		}
	}))
	defer server.Close()

	got := make(chan *chat.ServerMessage, 10)
	client := newWSClient(server.URL, false, func(msg *chat.ServerMessage) { got <- msg })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go client.run(ctx)

	require.Eventually(t, func() bool {
		client.mu.Lock()
		defer client.mu.Unlock()
		return client.conn != nil
	}, time.Second, 10*time.Millisecond, "websocket did not connect")

	client.Send(utteranceTextMessage("hello"))
	select {
	case msg := <-received:
		assert.Equal(t, "hello", msg.GetUtterance().GetText())
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for client message")
	}

	select {
	case msg := <-got:
		assert.Equal(t, chat.ServerMessage_Utterance_case, msg.WhichKind())
		assert.Equal(t, "hi", msg.GetUtterance().GetText())
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for server message")
	}
}

func TestControllerPlaysAssistantAudio(t *testing.T) {
	ctrl := newController(options{})
	ctrl.ws = newWSClient("", false, nil)

	wav, err := encodeWav(make([]int16, frameSize), sampleRate)
	require.NoError(t, err)

	u := &chat.Utterance{}
	u.SetRole(chat.Role_ROLE_ASSISTANT)
	u.SetAudio(wav)
	msg := &chat.ServerMessage{}
	msg.SetUtterance(u)

	ctrl.onServerMessage(msg)
	assert.Len(t, ctrl.player.queue, 1)

	// User echoes carry no audio to play.
	u.SetRole(chat.Role_ROLE_USER)
	ctrl.onServerMessage(msg)
	assert.Len(t, ctrl.player.queue, 1)
}

// TestWakeWordDetectorRuntime exercises the full openWakeWord pipeline against
// the real models. It is skipped unless VUIC_TEST_ONNX=1 is set and the ONNX
// Runtime library and the model files (downloaded by `make build-webui`) are
// available.
func TestWakeWordDetectorRuntime(t *testing.T) {
	if os.Getenv("VUIC_TEST_ONNX") == "" {
		t.Skip("set VUIC_TEST_ONNX=1 to run against the real ONNX Runtime and models")
	}

	// The defaults are relative to the repo root while tests run in the package dir.
	paths := []string{defaultMelSpecModel, defaultEmbedModel, defaultWakeWordModel}
	for i, path := range paths {
		paths[i] = filepath.Join("../..", path)
		if _, err := os.Stat(paths[i]); err != nil {
			t.Skipf("model %s not downloaded (run make build-webui)", paths[i])
		}
	}

	if !onnxruntime.IsInitialized() {
		if err := initONNXRuntime(os.Getenv("VUIC_ONNXRUNTIME_LIB")); err != nil {
			t.Skipf("ONNX Runtime not available: %s", err)
		}
	}

	detector, err := newWakeWordDetector(paths[0], paths[1], []string{paths[2]}, 0.5, time.Second, func(string, int64) {})
	if err != nil {
		t.Skipf("failed to load the wake word models: %s", err)
	}
	defer detector.destroy()

	// Feed two seconds of silence: the pipeline must run without errors and
	// must not trigger a detection.
	detections := 0
	detector.onDetect = func(string, int64) { detections++ }
	for i := 0; i < sampleRate*2/frameSize; i++ {
		detector.feed(make([]int16, frameSize))
	}
	assert.Zero(t, detections)
	assert.Greater(t, len(detector.features.featureBuffer), 0)
}

// TestSegmenterSilero runs the segmenter against the real silero VAD model.
// It is skipped unless VUIC_TEST_ONNX=1 is set and the model file (downloaded
// by `make download-vad-model`) is available.
func TestSegmenterSilero(t *testing.T) {
	if os.Getenv("VUIC_TEST_ONNX") == "" {
		t.Skip("set VUIC_TEST_ONNX=1 to run against the real ONNX Runtime and models")
	}

	model := filepath.Join("../..", defaultVADModel)
	if _, err := os.Stat(model); err != nil {
		t.Skipf("VAD model %s not downloaded (run make download-vad-model)", model)
	}

	s, err := newSegmenter(segmenterConfig{
		SampleRate:        sampleRate,
		ModelPath:         model,
		Threshold:         0.5,
		MinSpeechDuration: 250 * time.Millisecond,
		EndSilence:        800 * time.Millisecond,
		Preroll:           300 * time.Millisecond,
		MaxDuration:       10 * time.Second,
	})
	if err != nil {
		t.Skipf("failed to load the silero VAD model: %s", err)
	}
	defer s.Close()

	// Two seconds of silence must not produce any segment.
	var events []segmentEvent
	for i := 0; i < sampleRate*2/frameSize; i++ {
		events = append(events, s.feed(make([]int16, frameSize))...)
	}
	assert.Empty(t, events)
}
