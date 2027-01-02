import { parseWaveFile } from './riffwave.js'

// This player allows to play raw PCM audio chunks.
// The latency from chunk submission to actual playback is very low.
// This is achieved by using a short buffer and keeping the audio device continuously active, playing silence if there's no chunk available.
// Each playRiffWave() call is treated as one sentence: on pause() playback can be
// resumed from the start of the sentence that was playing when interrupted.
export class RealTimeAudioPlayer {
  constructor({ sampleRate = 16000, channels = 1, bufferDuration = 0.05 } = {}) {
    this.CHANNELS = channels;
    this.BUFFER_DURATION = bufferDuration;

    this.audioCtx = new AudioContext({sampleRate: sampleRate});
    this.startTime = this.audioCtx.currentTime;
    this.playbackQueue = [];
    this.schedulerRunning = false;
    this.sentenceId = 0;
    // sentenceId -> AudioBuffer[] of everything that may still be replayed after a pause
    this.sentenceChunks = new Map();
    // Scheduled sources: {source, sentenceId, startAt, duration}
    this.activeSources = [];
    this.paused = false;
    this.pausedChunks = [];
    // Last sentence whose playback-start timing was logged, see playBuffer.
    this.lastLoggedSentence = 0;
    // One-shot callbacks armed via onSpeechDrained, fired when all received
    // speech has been played.
    this.drainCallbacks = [];
  }

  start() {
    if (!this.schedulerRunning) {
    	  this.schedulerRunning = true;
      this.schedulerLoop();
    }
  }

  playRiffWave(bytes) {
    // The browser is natively resampling the provided samples to AudioContext.sampleRate
    const wav = parseWaveFile(bytes)
    const id = ++this.sentenceId;
    // Received-on clock, on the AudioContext timeline, used to log how long a
    // sentence waited between arrival and audible playback.
    const receivedAt = this.audioCtx.currentTime;
    const chunks = [...audioBufferChunksFromSamples(wav.samples, wav.sampleRate, wav.numChannels, this.audioCtx, this.BUFFER_DURATION)];
    this.sentenceChunks.set(id, chunks);
    const target = this.paused ? this.pausedChunks : this.playbackQueue;
    for (const buffer of chunks) {
      target.push({buffer, sentenceId: id, receivedAt});
    }
  }

  // Whether speech is still queued, scheduled but not played yet, or retained
  // for a resume. Silence fill buffers don't count as speech.
  hasSpeechPending() {
    return this.playbackQueue.length > 0 ||
      this.pausedChunks.length > 0 ||
      this.activeSources.some((t) => t.sentenceId !== undefined);
  }

  // Arms a one-shot callback that fires once all speech received so far has
  // been played - or on the next scheduler tick if nothing is pending.
  // Unlike a fixed timeout this is driven by playback state: it also holds
  // when the AudioContext starts suspended and the queued speech only plays
  // after a user gesture.
  onSpeechDrained(callback) {
    this.drainCallbacks.push(callback);
  }

  checkDrained() {
    if (this.drainCallbacks.length === 0 || this.paused || this.hasSpeechPending()) {
      return;
    }
    const callbacks = this.drainCallbacks;
    this.drainCallbacks = [];
    for (const callback of callbacks) {
      callback();
    }
  }

  schedulerLoop() {
    const SCHEDULE_AHEAD_SEC = 0.5;
    const MIN_BUFFER_SEC = 0.2;

    const timeAhead = this.startTime - this.audioCtx.currentTime;

    if (timeAhead < SCHEDULE_AHEAD_SEC) {
      if (this.playbackQueue.length > 0) {
        const entry = this.playbackQueue.shift();
        this.playBuffer(entry.buffer, entry.sentenceId, entry.receivedAt);
      } else if (timeAhead < MIN_BUFFER_SEC) {
        const silence = this.createSilenceBuffer(this.BUFFER_DURATION);
        this.playBuffer(silence);
      }
    }
    this.checkDrained();
    if (this.schedulerRunning) {
      setTimeout(() => this.schedulerLoop(), 10);
    }
  }

  playBuffer(buffer, sentenceId, receivedAt) {
    const source = this.audioCtx.createBufferSource();
    source.buffer = buffer;
    source.connect(this.audioCtx.destination);

    const playAt = Math.max(this.audioCtx.currentTime, this.startTime);
    source.start(playAt);
    this.startTime = playAt + buffer.duration;

    // Log the queue delay once per sentence: time between the sentence's
    // audio arriving and its playback being scheduled to start.
    if (sentenceId !== undefined && receivedAt !== undefined && sentenceId !== this.lastLoggedSentence) {
      this.lastLoggedSentence = sentenceId;
      console.debug(`player: sentence ${sentenceId} playback starts after ${(playAt - receivedAt).toFixed(3)}s queue delay`);
    }

    const track = {source, sentenceId, startAt: playAt, duration: buffer.duration};
    this.activeSources.push(track);
    source.onended = () => {
      const i = this.activeSources.indexOf(track);
      if (i >= 0) {
        this.activeSources.splice(i, 1);
      }
    };
  }

  // Cancels audio that has been scheduled but not played yet and drops any
  // queued chunks, so the assistant stops talking immediately.
  clear() {
    for (const track of this.activeSources) {
      try {
        track.source.stop();
      } catch (e) {
        // Source already ended; nothing to stop.
      }
    }
    this.activeSources = [];
    this.playbackQueue = [];
    this.startTime = this.audioCtx.currentTime;
  }

  // Barge-in: stop playback and retain the audio of the current response from
  // the start of the sentence being spoken. Audio that keeps arriving from the
  // interrupted response is retained as well until resume() or discard().
  pause() {
    if (this.paused) {
      return;
    }
    this.paused = true;

    const now = this.audioCtx.currentTime;
    let resumeId = null;
    for (const track of this.activeSources) {
      if (track.sentenceId !== undefined && track.startAt <= now && now < track.startAt + track.duration) {
        resumeId = track.sentenceId;
        break;
      }
    }
    if (resumeId === null) {
      for (const track of this.activeSources) {
        if (track.sentenceId !== undefined && track.startAt > now) {
          resumeId = track.sentenceId;
          break;
        }
      }
    }
    if (resumeId === null && this.playbackQueue.length > 0) {
      resumeId = this.playbackQueue[0].sentenceId;
    }

    this.clear();
    this.pausedChunks = [];
    if (resumeId === null) {
      this.sentenceChunks.clear();
    } else {
      for (const [id, chunks] of this.sentenceChunks) {
        if (id < resumeId) {
          this.sentenceChunks.delete(id);
          continue;
        }
        for (const buffer of chunks) {
          this.pausedChunks.push({buffer, sentenceId: id});
        }
      }
    }
  }

  // The interruption didn't become a command: continue with the retained
  // speech from the start of the interrupted sentence.
  resume() {
    if (!this.paused) {
      return;
    }
    this.paused = false;
    for (const entry of this.pausedChunks) {
      this.playbackQueue.push(entry);
    }
    this.pausedChunks = [];
  }

  // A newer request was accepted: drop the retained speech of the
  // interrupted response and play the new response normally.
  discard() {
    this.paused = false;
    this.pausedChunks = [];
    this.sentenceChunks.clear();
    this.clear();
  }

  createSilenceBuffer(duration) {
	const sampleRate = this.audioCtx.sampleRate;
    const samples = duration * sampleRate;
    return this.audioCtx.createBuffer(this.CHANNELS, samples, sampleRate);
  }

  stop() {
	this.schedulerRunning = false;
    this.paused = false;
    this.pausedChunks = [];
    this.sentenceChunks.clear();
    this.clear();
  }
}

function* audioBufferChunksFromSamples(samples, sampleRate, numChannels, audioContext, bufferDurationSeconds) {
  const framesPerBuffer = Math.floor(sampleRate * bufferDurationSeconds);
  const samplesPerBuffer = framesPerBuffer * numChannels;

  let offset = 0;

  while (offset < samples.length) {
    const remainingSamples = samples.length - offset;
    const currentSamples = Math.min(samplesPerBuffer, remainingSamples);
    const currentFrames = Math.floor(currentSamples / numChannels);
    const audioBuffer = audioContext.createBuffer(numChannels, currentFrames, sampleRate);

    for (let channel = 0; channel < numChannels; channel++) {
      const channelData = audioBuffer.getChannelData(channel);

      for (let frame = 0; frame < currentFrames; frame++) {
        const sampleIndex = offset + frame * numChannels + channel;

        let sample = samples[sampleIndex];

        // Convert integer PCM -> float [-1, 1]
        if (samples instanceof Int16Array) {
          sample /= 32768;
        } else if (samples instanceof Int32Array) {
          sample /= 2147483648;
        } else if (samples instanceof Uint8Array) {
          sample = (sample - 128) / 128;
        }

        channelData[frame] = sample;
      }
    }

    yield audioBuffer;

    offset += currentSamples;
  }
}
