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

  // The intro greeting is the first thing the assistant says and it contains
  // the wake word ("say 'Hey Jarvis' to address me"). The assistant's own
  // voice leaks back into the microphone (echo cancellation is imperfect), so
  // the wake word and voice activity detectors trigger on it: the assistant
  // would interrupt itself. Interruptions are therefore ignored while the
  // intro is being spoken. The server sends an intro_complete message once
  // the intro has audibly been spoken (and an accepted request supersedes the
  // intro outright), which opens the gate again via setupUI's callback.
  let introActive = true
  const player = new RealTimeAudioPlayer()
  const websocket = new PbWebsocket(`wss://${window.location.host}/channels/default/audio?buffer-ms=50`)

  // Set once openwakeword has detected the wake word: the next utterance is
  // meant as a command - with client-side detection only confirmed utterances
  // are sent to the server at all (see onSpeechEnd) and the server can skip
  // its wake-word transcript match.
  // wakeWordEndSample is the mic position (see wakeword.js) where the wake
  // word ended, used to drop the audio preceding it from the utterance.
  let wakeWordConfirmed = false
  let wakeWordEndSample = -1

  function handleWakeWord({ label, endSample }) {
    console.log(`wake word detected: ${label}`)
    if (introActive) {
      // The assistant is speaking its intro: this is its own voice saying the
      // wake word, not the user - ignore it to not interrupt the intro.
      console.debug("ignoring wake word while the intro is being spoken")
      return
    }
    wakeWordConfirmed = true
    wakeWordEndSample = endSample
    // Barge-in: pause playback right away - no need to wait for the
    // transcription of the wake word.
    player.pause()
    websocket.send({ interrupt: {} })
  }

  // Voice input requires the client-side wake word detector: without it every
  // utterance would have to go through the server's STT wake-word match,
  // which also triggers on speech that merely contains the wake word - e.g.
  // the assistant's own voice. When the models fail to load, voice input is
  // therefore disabled entirely and the mic is released; text input keeps
  // working.
  let wakeWordReady = false
  try {
    await setupWakeWord(await getMicStream(), handleWakeWord)
    wakeWordReady = true
  } catch (e) {
    console.warn("wake word detection unavailable, voice input is disabled", e)
    // Release the microphone entirely: no audio will be sent, so there is no
    // reason to keep the mic (and its recording indicator) active.
    try {
      const stream = await micStream
      stream?.getTracks().forEach((track) => track.stop())
    } catch (err) {
      // The mic was never acquired: nothing to release.
    }
    micStream = null
    document.querySelector('#error').innerHTML =
      'Voice input unavailable: wake word model failed to load. Use text input below.'
  }

  // The VAD only feeds the wake-word-gated interaction (barge-in signals and
  // utterances), so it runs only when the wake word detector is up.
  if (wakeWordReady) {
    const myvad = await MicVAD.new({
      model: "v6",
      // load the onnxruntime wasm files from the site root where they are copied to by the build
      onnxWASMBasePath: "/",
      getStream: getMicStream,
      resumeStream: getMicStream,
      onVADMisfire: function() {
        // No utterance will follow: let the server resume the interrupted speech.
        wakeWordConfirmed = false
        wakeWordEndSample = -1
        websocket.send({ resume: {} })
      },
      onSpeechEnd: async function(audioSamples) {
        console.log("voice detected")
        if (introActive) {
          // The segment is the assistant's own voice (echo leakage) or a
          // command spoken over the intro: sending it would make the server
          // discard the intro, so drop it - the user repeats after the intro.
          console.debug("dropping utterance while the intro is being spoken")
          wakeWordConfirmed = false
          wakeWordEndSample = -1
          return
        }
        const wakeWord = wakeWordConfirmed
        const wakeWordEnd = wakeWordEndSample
        wakeWordConfirmed = false
        wakeWordEndSample = -1
        if (!wakeWord) {
          // Only utterances the wake word detector confirmed as addressed to
          // the assistant are sent: sending every segment would let the
          // server's STT-based wake word match trigger on speech that merely
          // contains the wake word - e.g. the assistant's own voice.
          console.debug("dropping utterance: wake word was not detected")
          return
        }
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
    myvad.start()
  }

  setupUI(websocket, player, () => {
    if (!introActive) {
      return
    }
    // The server promises that no more intro audio is coming: release the
    // gate once the audio received so far has actually been played. The
    // message alone doesn't mean the intro is over - client-side playback
    // can lag the server, e.g. while the AudioContext is suspended waiting
    // for a user gesture (see RealTimeAudioPlayer.onSpeechDrained).
    player.onSpeechDrained(() => {
      if (!introActive) {
        return
      }
      console.log("intro complete: wake word interruptions are enabled again")
      introActive = false
    })
  });

  player.start()
  websocket.start()
} catch(e) {
  const errorEl = document.querySelector('#error')
  errorEl.innerHTML = e.toString()
}
