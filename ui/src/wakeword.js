import { OpenWakeWord, configureOrt } from "openwakeword-web";

// Client-side wake word detection via openwakeword (browser port:
// https://www.npmjs.com/package/openwakeword-web).
// The ONNX models are served from /models/ - run `npm run download-models`
// to fetch them into public/models (they are not checked into git).
// Custom models can be added by dropping the .onnx file into public/models
// and appending { name, url: "/models/<file>.onnx" } to WAKE_WORD_MODELS.
const WAKE_WORD_MODELS = ["hey_jarvis"];
const DETECTION_THRESHOLD = 0.5;
// The detector fires onDetection for every frame above the threshold:
// require this much time between detections to avoid re-triggering.
const DETECTION_COOLDOWN_MS = 2000;
// The detection fires shortly after the wake word has been spoken
// (~0-0.5 s) and "hey jarvis" itself is ~1 s long: audio that precedes a
// detection by this much is not part of the wake word and can be dropped
// from the start of an utterance (see main.js).
export const WAKE_WORD_LOOKBACK_SAMPLES = Math.round(16000 * 1.4);

// End positions (16 kHz samples) of the audio the frame tap has seen:
// - deliveredSamples tracks the live mic stream (counted when frames are
//   delivered, independent of prediction speed) and maps vad-web's segment
//   ends onto this clock.
// - predictedSamples lags by the prediction queue backlog and marks where
//   detections actually happened in the audio.
// Using deliveredSamples for the segment end and predictedSamples for the
// detection position can only underestimate how much audio follows the wake
// word, so a slow device trims less, never into the command.
let deliveredSamples = 0;
let predictedSamples = 0;

export function getCapturedSamples() {
  return deliveredSamples;
}

// Loads the wake word models and feeds them from the given microphone stream
// (the same capture vad-web uses, so the browser's echo cancellation applies
// to both). onWakeWord({ label, score, endSample }) is called whenever the
// wake word is detected, at most once per DETECTION_COOLDOWN_MS; endSample is
// the position (see predictedSamples) where the wake word ended.
export async function setupWakeWord(micStream, onWakeWord) {
  // Load the onnxruntime wasm files from the site root where the build copies
  // them to; single-threaded to avoid the COOP/COEP headers that threaded wasm
  // requires.
  configureOrt({ wasmPaths: "/", numThreads: 1 });

  let lastDetection = 0;
  const oww = await OpenWakeWord.create({
    baseUrl: "/models/",
    wakewordModels: WAKE_WORD_MODELS,
    threshold: DETECTION_THRESHOLD,
    onDetection: ({ label, score }) => {
      const now = Date.now();
      if (now - lastDetection < DETECTION_COOLDOWN_MS) {
        return;
      }
      lastDetection = now;
      onWakeWord({ label, score, endSample: predictedSamples });
    },
  });

  // Frame tap: the worklet converts the mic stream into 1280-sample int16
  // frames @ 16 kHz (served from the site root by the build).
  const audioContext = new AudioContext({ sampleRate: 16000 });
  await audioContext.audioWorklet.addModule("/mic-worklet.js");
  const source = audioContext.createMediaStreamSource(micStream);
  const worklet = new AudioWorkletNode(audioContext, "pcm-worklet");
  source.connect(worklet);
  // Keep the worklet pulling audio without routing the mic to the speakers.
  const sink = audioContext.createGain();
  sink.gain.value = 0;
  worklet.connect(sink);
  sink.connect(audioContext.destination);

  // Predictions must consume the frames in order without gaps: chain them so
  // a slower inference queues the next frame instead of dropping audio.
  let pending = Promise.resolve();
  worklet.port.onmessage = (e) => {
    const frame = e.data;
    deliveredSamples += frame.length;
    pending = pending
      .then(() => {
        predictedSamples += frame.length;
        return oww.predict(frame);
      })
      .catch((err) => console.warn("wake word prediction failed", err));
  };
}
