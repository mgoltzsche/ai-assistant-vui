import './style.css'
import { MicVAD } from "@ricky0123/vad-web"
import { riffWaveFromFloat32Array } from './riffwave.js'
import { RealTimeAudioPlayer } from './audioplayer.js'
import { PbWebsocket } from './pbwebsocket.js'
import { setupUI } from './ui.js'
import { setupWakeWord, getCapturedSamples, WAKE_WORD_LOOKBACK_SAMPLES } from './wakeword.js'

// Microphone constraints. echoCancellation enables the browser's built-in
// acoustic echo cancellation (AEC): it subtracts the audio the browser is
// playing - i.e. the assistant's TTS - from the recorded signal, so the
// microphone keeps capturing the user while the assistant talks. This is what
// makes it possible to interrupt the assistant (barge-in). The other values are
// the vad-web defaults, set explicitly here so the echo cancellation is
// intentional and independent of the library's defaults.
const micConstraints = {
  audio: {
    channelCount: 1,
    echoCancellation: true,
    noiseSuppression: true,
    autoGainControl: true,
  },
}
// The mic stream is cached so that vad-web and the wake word frame tap share
// one capture: the browser's echo cancellation then applies to both.
let micStream = null
const getMicStream = () => micStream ??= navigator.mediaDevices.getUserMedia(micConstraints)

try {
  if (!navigator.mediaDevices) {
    throw 'Please use the app via HTTPS in order to enable microphone support!'
  }

  const player = new RealTimeAudioPlayer()
  const websocket = new PbWebsocket(`wss://${window.location.host}/channels/default/audio?buffer-ms=50`)

  // Set once openwakeword has detected the wake word: the next utterance is
  // meant as a command and the server can skip its wake-word transcript match.
  // wakeWordEndSample is the mic position (see wakeword.js) where the wake
  // word ended, used to drop the audio preceding it from the utterance.
  let wakeWordConfirmed = false
  let wakeWordEndSample = -1

  function handleWakeWord({ label, endSample }) {
    console.log(`wake word detected: ${label}`)
    wakeWordConfirmed = true
    wakeWordEndSample = endSample
    // Barge-in: pause playback right away - no need to wait for the
    // transcription of the wake word.
    player.pause()
    websocket.send({ interrupt: {} })
  }

  // Fall back to interrupting on any voice activity when the wake word
  // models are missing or fail to load (the server then decides via
  // STT + wake-word match).
  let wakeWordReady = false
  try {
    await setupWakeWord(await getMicStream(), handleWakeWord)
    wakeWordReady = true
  } catch (e) {
    console.warn("wake word detection unavailable, falling back to voice-activity interrupts", e)
  }

  const myvad = await MicVAD.new({
    model: "v6",
    // load the onnxruntime wasm files from the site root where they are copied to by the build
    onnxWASMBasePath: "/",
    getStream: getMicStream,
    resumeStream: getMicStream,
    onSpeechStart: function() {
      // Without client-side wake word detection any speech may interrupt:
      // pause playback and let the server decide whether this becomes a
      // command (resume is sent if it doesn't).
      if (!wakeWordReady) {
        player.pause()
        websocket.send({ interrupt: {} })
      }
    },
    onVADMisfire: function() {
      // No utterance will follow: let the server resume the interrupted speech.
      wakeWordConfirmed = false
      wakeWordEndSample = -1
      websocket.send({ resume: {} })
    },
    onSpeechEnd: async function(audioSamples) {
      console.log("voice detected")
      const wakeWord = wakeWordConfirmed
      const wakeWordEnd = wakeWordEndSample
      wakeWordConfirmed = false
      wakeWordEndSample = -1
      let audio = audioSamples
      if (wakeWord && wakeWordEnd >= 0) {
        // Drop everything before the wake word: the VAD segment may have
        // started while the assistant was still talking (echo leakage keeps
        // the VAD open), which would pollute the transcription. The tail of
        // the segment after the detection point is known, and the wake word
        // occupies the lookback window in front of it.
        const afterWakeWord = getCapturedSamples() - wakeWordEnd
        const start = audio.length - afterWakeWord - WAKE_WORD_LOOKBACK_SAMPLES
        if (start > 0) {
          audio = audio.subarray(start)
        }
      }
      websocket.send({ utterance: { audio: riffWaveFromFloat32Array(audio, 16000), wakeWord } })
    },
  });

  setupUI(websocket, player);

  player.start()
  websocket.start()
  myvad.start()
} catch(e) {
  const errorEl = document.querySelector('#error')
  errorEl.innerHTML = e.toString()
}
