package main

import (
	"fmt"
	"log/slog"
	"math/rand"
	"path/filepath"
	"time"

	onnxruntime "github.com/yalue/onnxruntime_go"
)

// Constants of the openWakeWord feature pipeline (see
// https://github.com/dscripka/openWakeWord, mirrored by the browser port used
// by the web UI): audio chunks -> melspectrogram frames -> embedding windows
// -> wake word scores.
const (
	melBins            = 32
	embedDim           = 96
	melWindow          = 76 // mel frames per embedding window
	melStep            = 8  // new mel frames per audio chunk
	melContextSamples  = 480
	melFrameHop        = 160       // samples between melspectrogram frames
	melFrameOffset     = 400       // samples consumed before the first melspectrogram frame
	audioChunk         = frameSize // 1280 samples = 80 ms @ 16 kHz
	rawDataMaxSamples  = sampleRate * 10
	melBufferMaxRows   = 10 * 97
	featureBufferMax   = 120
	warmupSeconds      = 4
	warmupPredictions  = 5
	predictionHistory  = 30
	defaultInputFrames = 16
)

// onnxModel wraps a single-input/single-output ONNX Runtime session. The
// tensor names are read from the model file so custom-trained openWakeWord
// models work without configuration.
type onnxModel struct {
	session *onnxruntime.DynamicAdvancedSession
}

func newONNXModel(path string) (*onnxModel, error) {
	inputs, outputs, err := inspectONNX(path)
	if err != nil {
		return nil, err
	}
	if len(inputs) != 1 {
		return nil, fmt.Errorf("model %s has %d inputs, expected exactly 1", path, len(inputs))
	}

	session, err := onnxruntime.NewDynamicAdvancedSession(path, []string{inputs[0].name}, []string{outputs[0].name}, nil)
	if err != nil {
		return nil, fmt.Errorf("create session for model %s: %w", path, err)
	}

	return &onnxModel{session: session}, nil
}

func (m *onnxModel) destroy() {
	if m != nil && m.session != nil {
		if err := m.session.Destroy(); err != nil {
			slog.Warn("failed to destroy onnx session", "err", err)
		}
	}
}

// runFloat32 executes the model with a float32 input tensor and returns the
// model output. The output shape must be known upfront (the models derive it
// from the input shape, see melFrames); ONNX Runtime validates it against the
// computed one.
func (m *onnxModel) runFloat32(inShape, outShape onnxruntime.Shape, data []float32) ([]float32, error) {
	input, err := onnxruntime.NewTensor(inShape, data)
	if err != nil {
		return nil, fmt.Errorf("create input tensor: %w", err)
	}
	defer input.Destroy()

	out := make([]float32, outShape.FlattenedSize())
	output, err := onnxruntime.NewTensor(outShape, out)
	if err != nil {
		return nil, fmt.Errorf("create output tensor: %w", err)
	}
	defer output.Destroy()

	if err := m.session.Run([]onnxruntime.Value{input}, []onnxruntime.Value{output}); err != nil {
		return nil, fmt.Errorf("run model: %w", err)
	}

	return out, nil
}

// audioFeatures is a Go port of openwakeword's AudioFeatures streaming
// feature extractor (melspectrogram model + speech embedding model).
type audioFeatures struct {
	mel   *onnxModel
	embed *onnxModel

	rawData       []int16
	melBuffer     [][]float32 // rows of melBins, seeded with ones
	featureBuffer [][]float32 // rows of embedDim
	accumulated   int         // raw samples accumulated towards the next chunk
	remainder     []int16     // samples held back to align chunks to audioChunk
}

func newAudioFeatures(melModelPath, embeddingModelPath string) (*audioFeatures, error) {
	mel, err := newONNXModel(melModelPath)
	if err != nil {
		return nil, err
	}

	embed, err := newONNXModel(embeddingModelPath)
	if err != nil {
		mel.destroy()
		return nil, err
	}

	f := &audioFeatures{mel: mel, embed: embed}
	f.reset()

	if err := f.warmup(); err != nil {
		f.destroy()
		return nil, err
	}

	return f, nil
}

func (f *audioFeatures) destroy() {
	f.mel.destroy()
	f.embed.destroy()
}

func (f *audioFeatures) reset() {
	f.rawData = nil
	f.melBuffer = make([][]float32, melWindow)
	for i := range f.melBuffer {
		row := make([]float32, melBins)
		for j := range row {
			row[j] = 1
		}
		f.melBuffer[i] = row
	}
	f.featureBuffer = nil
	f.accumulated = 0
	f.remainder = nil
}

// warmup seeds the feature buffer with the embeddings of a few seconds of
// random audio, like the python and browser implementations do: the models
// need a full feature window before they produce meaningful scores.
func (f *audioFeatures) warmup() error {
	audio := make([]int16, sampleRate*warmupSeconds)
	for i := range audio {
		audio[i] = int16(rand.Intn(2000) - 1000)
	}

	embeddings, err := f.getEmbeddings(audio)
	if err != nil {
		return fmt.Errorf("warmup: %w", err)
	}

	f.featureBuffer = embeddings
	f.trimFeatureBuffer()

	return nil
}

// melFrames returns the number of melspectrogram frames the model produces
// for the given number of audio samples.
func melFrames(nSamples int) int {
	return (nSamples - melFrameOffset) / melFrameHop
}

// getMelspectrogram runs the melspectrogram model over int16 PCM samples
// (passed as unnormalized float magnitudes) and returns the mel frames with
// the x/10+2 transform applied.
func (f *audioFeatures) getMelspectrogram(x []int16) ([][]float32, error) {
	data := make([]float32, len(x))
	for i, sample := range x {
		data[i] = float32(sample)
	}

	frames := melFrames(len(x))
	if frames < 1 {
		return nil, fmt.Errorf("not enough audio for the melspectrogram model: %d samples, minimum is %d", len(x), melFrameOffset+melFrameHop)
	}

	out, err := f.mel.runFloat32(onnxruntime.NewShape(1, int64(len(x))), onnxruntime.NewShape(1, 1, int64(frames), melBins), data)
	if err != nil {
		return nil, err
	}

	rows := make([][]float32, frames)
	for fr := 0; fr < frames; fr++ {
		row := make([]float32, melBins)
		for b := 0; b < melBins; b++ {
			row[b] = out[fr*melBins+b]/10 + 2
		}
		rows[fr] = row
	}

	return rows, nil
}

// embedWindows runs the embedding model over a batch of mel frame windows of
// melWindow rows of melBins bins each, returning one embedDim vector per
// window.
func (f *audioFeatures) embedWindows(windows [][][]float32) ([][]float32, error) {
	if len(windows) == 0 {
		return nil, nil
	}

	data := make([]float32, 0, len(windows)*melWindow*melBins)
	for _, window := range windows {
		for _, row := range window {
			data = append(data, row...)
		}
	}

	out, err := f.embed.runFloat32(onnxruntime.NewShape(int64(len(windows)), melWindow, melBins, 1), onnxruntime.NewShape(int64(len(windows)), 1, 1, embedDim), data)
	if err != nil {
		return nil, err
	}

	rows := make([][]float32, 0, len(windows))
	for i := 0; i+embedDim <= len(out); i += embedDim {
		row := make([]float32, embedDim)
		copy(row, out[i:i+embedDim])
		rows = append(rows, row)
	}

	return rows, nil
}

// getEmbeddings computes the embeddings of a whole audio clip in one batch.
func (f *audioFeatures) getEmbeddings(audio []int16) ([][]float32, error) {
	spec, err := f.getMelspectrogram(audio)
	if err != nil {
		return nil, err
	}

	var windows [][][]float32
	for i := 0; i+melWindow <= len(spec); i += melStep {
		windows = append(windows, spec[i:i+melWindow])
	}

	return f.embedWindows(windows)
}

func (f *audioFeatures) bufferRawData(x []int16) {
	f.rawData = append(f.rawData, x...)
	if len(f.rawData) > rawDataMaxSamples {
		f.rawData = f.rawData[len(f.rawData)-rawDataMaxSamples:]
	}
}

// streamingFeatures processes a frame of 16 kHz int16 PCM audio (any length,
// internally aligned to 80ms chunks) and returns the number of samples that
// produced new feature vectors (0 if a chunk boundary was not reached).
func (f *audioFeatures) streamingFeatures(x []int16) (int, error) {
	if len(f.remainder) > 0 {
		merged := make([]int16, 0, len(f.remainder)+len(x))
		merged = append(merged, f.remainder...)
		merged = append(merged, x...)
		x = merged
		f.remainder = nil
	}

	if f.accumulated+len(x) >= audioChunk {
		remainder := (f.accumulated + len(x)) % audioChunk
		if remainder != 0 {
			xEven := x[:len(x)-remainder]
			f.bufferRawData(xEven)
			f.accumulated += len(xEven)
			f.remainder = make([]int16, remainder)
			copy(f.remainder, x[len(x)-remainder:])
		} else {
			f.bufferRawData(x)
			f.accumulated += len(x)
		}
	} else {
		f.accumulated += len(x)
		f.bufferRawData(x)
	}

	if f.accumulated < audioChunk || f.accumulated%audioChunk != 0 {
		return f.accumulated, nil
	}

	nPrepared := f.accumulated
	if err := f.streamingMelspectrogram(nPrepared); err != nil {
		return 0, err
	}

	// Compute one new embedding per newly available 80ms chunk, oldest first.
	for i := nPrepared/audioChunk - 1; i >= 0; i-- {
		end := len(f.melBuffer) - melStep*i
		start := end - melWindow
		if start < 0 {
			continue
		}
		window := f.melBuffer[start:end]
		embeddings, err := f.embedWindows([][][]float32{window})
		if err != nil {
			return 0, err
		}
		f.featureBuffer = append(f.featureBuffer, embeddings...)
	}

	f.trimFeatureBuffer()
	f.accumulated = 0

	return nPrepared, nil
}

// streamingMelspectrogram extends the mel frame buffer with the mel frames of
// the accumulated audio plus a little context in front of it.
func (f *audioFeatures) streamingMelspectrogram(nSamples int) error {
	start := len(f.rawData) - (nSamples + melContextSamples)
	if start < 0 {
		start = 0
	}

	rows, err := f.getMelspectrogram(f.rawData[start:])
	if err != nil {
		return err
	}

	f.melBuffer = append(f.melBuffer, rows...)
	if len(f.melBuffer) > melBufferMaxRows {
		f.melBuffer = f.melBuffer[len(f.melBuffer)-melBufferMaxRows:]
	}

	return nil
}

func (f *audioFeatures) trimFeatureBuffer() {
	if len(f.featureBuffer) > featureBufferMax {
		f.featureBuffer = f.featureBuffer[len(f.featureBuffer)-featureBufferMax:]
	}
}

// getFrames returns the last nFrames feature vectors (startNdx == -1) or the
// window at the given negative buffer index, mirroring AudioFeatures.get_features.
func (f *audioFeatures) getFrames(nFrames, startNdx int) [][]float32 {
	n := len(f.featureBuffer)
	if startNdx == -1 {
		start := n - nFrames
		if start < 0 {
			start = 0
		}
		return f.featureBuffer[start:]
	}

	start := startNdx
	if start < 0 {
		start += n
	}
	end := startNdx + nFrames
	if end == 0 {
		end = n
	} else if end < 0 {
		end += n
	}
	if start < 0 {
		start = 0
	}
	if end > n {
		end = n
	}
	if start >= end {
		return nil
	}

	return f.featureBuffer[start:end]
}

// wakeWordModel is one loaded openWakeWord wake word classifier.
type wakeWordModel struct {
	name        string
	model       *onnxModel
	inputFrames int
	predictions []float32
	last        float32
}

// wakeWordDetector runs the openWakeWord pipeline on microphone frames and
// invokes onDetect when a model's score crosses the threshold, at most once
// per cooldown period.
type wakeWordDetector struct {
	features  *audioFeatures
	models    []*wakeWordModel
	threshold float32
	cooldown  time.Duration
	predicted int64
	last      time.Time
	onDetect  func(label string, endSample int64)
}

func newWakeWordDetector(melModelPath, embeddingModelPath string, wakeWordModelPaths []string, threshold float64, cooldown time.Duration, onDetect func(label string, endSample int64)) (*wakeWordDetector, error) {
	if len(wakeWordModelPaths) == 0 {
		return nil, fmt.Errorf("no wake word models configured")
	}

	features, err := newAudioFeatures(melModelPath, embeddingModelPath)
	if err != nil {
		return nil, err
	}

	detector := &wakeWordDetector{
		features:  features,
		threshold: float32(threshold),
		cooldown:  cooldown,
		onDetect:  onDetect,
	}

	for _, path := range wakeWordModelPaths {
		model, err := newONNXModel(path)
		if err != nil {
			detector.destroy()
			return nil, err
		}

		inputFrames := int64(defaultInputFrames)
		inputs, _, err := inspectONNX(path)
		if err == nil && len(inputs[0].dims) >= 2 && inputs[0].dims[1] > 0 {
			inputFrames = inputs[0].dims[1]
		}

		name := modelBaseName(path)
		detector.models = append(detector.models, &wakeWordModel{
			name:        name,
			model:       model,
			inputFrames: int(inputFrames),
		})
		slog.Info("loaded wake word model", "name", name, "path", path)
	}

	return detector, nil
}

func (d *wakeWordDetector) destroy() {
	if d == nil || d.features == nil {
		return
	}
	d.features.destroy()
	for _, m := range d.models {
		m.model.destroy()
	}
}

// feed processes one 16 kHz mono frame and triggers detections.
func (d *wakeWordDetector) feed(frame []int16) {
	d.predicted += int64(len(frame))

	nPrepared, err := d.features.streamingFeatures(frame)
	if err != nil {
		slog.Warn("wake word prediction failed", "err", err)
		return
	}

	for _, m := range d.models {
		score := m.last

		switch {
		case nPrepared > audioChunk:
			best := float32(0)
			for i := nPrepared/audioChunk - 1; i >= 0; i-- {
				s, err := d.predict(m, -m.inputFrames-i)
				if err != nil {
					slog.Warn("wake word prediction failed", "model", m.name, "err", err)
					continue
				}
				if s > best {
					best = s
				}
			}
			score = best
		case nPrepared == audioChunk:
			s, err := d.predict(m, -1)
			if err != nil {
				slog.Warn("wake word prediction failed", "model", m.name, "err", err)
				continue
			}
			score = s
		default:
			// Not enough new audio for a new chunk: reuse the last score.
		}

		// Zero out predictions during the initial warm-up phase.
		if len(m.predictions) < warmupPredictions {
			score = 0
		}

		m.predictions = append(m.predictions, score)
		if len(m.predictions) > predictionHistory {
			m.predictions = m.predictions[len(m.predictions)-predictionHistory:]
		}
		m.last = score

		if score >= d.threshold && time.Since(d.last) >= d.cooldown {
			d.last = time.Now()
			d.onDetect(m.name, d.predicted)
		}
	}
}

func (d *wakeWordDetector) predict(m *wakeWordModel, startNdx int) (float32, error) {
	frames := d.features.getFrames(m.inputFrames, startNdx)
	if len(frames) < m.inputFrames {
		return 0, nil
	}

	data := make([]float32, 0, len(frames)*embedDim)
	for _, frame := range frames {
		data = append(data, frame...)
	}

	out, err := m.model.runFloat32(onnxruntime.NewShape(1, int64(len(frames)), embedDim), onnxruntime.NewShape(1, 1), data)
	if err != nil {
		return 0, err
	}
	if len(out) == 0 {
		return 0, fmt.Errorf("model %s returned no score", m.name)
	}

	return out[0], nil
}

func modelBaseName(path string) string {
	name := filepath.Base(path)
	if ext := filepath.Ext(name); ext == ".onnx" || ext == ".tflite" {
		name = name[:len(name)-len(ext)]
	}
	return name
}
