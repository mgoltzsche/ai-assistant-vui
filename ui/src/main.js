import './style.css'
import { MicVAD } from "@ricky0123/vad-web"
import { riffWaveFromFloat32Array } from './riffwave.js'
import { RealTimeAudioPlayer } from './audioplayer.js'
import { PbWebsocket } from './pbwebsocket.js'
import { setupUI } from './ui.js'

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
const getMicStream = () => navigator.mediaDevices.getUserMedia(micConstraints)

try {
  if (!navigator.mediaDevices) {
    throw 'Please use the app via HTTPS in order to enable microphone support!'
  }

  const player = new RealTimeAudioPlayer()
  const websocket = new PbWebsocket(`wss://${window.location.host}/channels/default/audio?buffer-ms=50`)

  const myvad = await MicVAD.new({
    model: "v6",
    // load the onnxruntime wasm files from the site root where they are copied to by the build
    onnxWASMBasePath: "/",
    getStream: getMicStream,
    resumeStream: getMicStream,
    onSpeechStart: function() {
      // Barge-in: pause playback and let the server decide whether this
      // becomes a command (resume is sent if it doesn't).
      player.pause()
      websocket.send({ interrupt: {} })
    },
    onVADMisfire: function() {
      // No utterance will follow: let the server resume the interrupted speech.
      websocket.send({ resume: {} })
    },
    onSpeechEnd: async function(audioSamples) {
      console.log("voice detected")
      websocket.send({ utterance: { audio: riffWaveFromFloat32Array(audioSamples, 16000) } })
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
