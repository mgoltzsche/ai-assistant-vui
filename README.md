![AI Assistant VUI logo](https://raw.githubusercontent.com/mgoltzsche/ai-assistant-vui/main/docs/logo.png)
# AI Assistant VUI

A local, private, voice-controlled AI assistant in Go.

It is as a client of an OpenAI API-compatible server (that is served locally by [LocalAI](https://github.com/mudler/LocalAI)).
To answer a user request it can decide to use tools in form of running configurable, dockerized functions.

It comes in three flavours:
* A web app and audio streaming API in plain Go for cross-platform usage and central context storage.
* A terminal application that directly accesses audio devices via [portaudio](https://github.com/PortAudio/portaudio) - built for Linux only.
* A native client (`cmd/ai-assistant-vui-client`) of the web app server's protobuf-over-websocket API with local wake word detection and audio device access via [portaudio](https://github.com/PortAudio/portaudio) - built for Linux only.

For voice activity detection (VAD) [silero-vad](https://github.com/snakers4/silero-vad) is built into the client.
For chat completion, speech-to-text (STT) and text-to-speech (TTS) capabilities the OpenAI API-compatible server is used.
In order to detect whether the AI assistant is addressed, a wake word can be configured.
The web app detects the wake word locally in the browser via [openWakeWord](https://github.com/dscripka/openWakeWord) (using its [browser port](https://www.npmjs.com/package/openwakeword-web)), so the assistant gets interrupted the moment the wake word is spoken, without waiting for speech recognition. The native client (`cmd/ai-assistant-vui-client`) does the same with the same openWakeWord models, executed natively on [ONNX Runtime](https://onnxruntime.ai) via [onnxruntime-go](https://github.com/yalue/onnxruntime_go) and with utterance segmentation via [silero-vad-go](https://github.com/streamer45/silero-vad-go). Other clients (e.g. the terminal app) fall back to matching the STT (whisper) output string against the wake word, which requires the voice communication to be STT-processed.

## Motivation

One day I was in the kitchen cooking when my [Mopidy](https://github.com/mopidy/mopidy)-based streamer started playing a song that I didn't like.
I wanted to skip the song or at least turn the volume down but, since I had dirty fingers, I couldn't simply use my phone or computer mouse, unless I'd clean them.
Having a freely configurable VUI would be a great addition to a graphical user interface (GUI) in such a situation and for IoT devices in general since the user wouldn't have to touch a screen or mouse to skip the song.
Similarly, such a VUI backed by a Large Language Model (LLM) could allow disabled and old people to use computers (more intuitively).
Potentially there are also other use-cases such as a personal advisor or a translator (also see [Babelfish](https://en.wikipedia.org/wiki/The_Hitchhiker's_Guide_to_the_Galaxy#Future_predictions)) for everyone.
While there are already commercial, cloud-based products such as Amazon Alexa available that address some of these problems to some degree, they are not as capable and flexible as the latest LLMs, not freely configurable, not open source but they come with a vendor lock-in, require an internet connection, listen to everything that anyone around them says and send it to 3rd party servers, impacting their users' privacy negatively.
Given the latest advancements of AI technology, I was curious whether a VUI could already be implemented based on open source software without those limitations, preferably in Go, and started researching.

## Features/requirements

* A voice-controlled AI assistant that can interact with the real world using preconfigured tools: e.g. can decide to run a docker container to change the music volume.
* Low latency/realtime response to support a fluent, natural conversation.
* Verbally interruptable system in order to appear responsive and not waste the user's time by talking about irrelevant information.
* Configurable wake word support to prevent the AI from responding to every voice communication (e.g. between humans) which is annoying otherwise. Any sentence the user says that does not contain the wake word is ignored by the AI.
* Save energy/API calls and avoid hallucination of the STT system by STT-processing only audio signals that contain voice activity (VAD).

## Related work

* Historically dialog systems such as [CMU Sphinx](https://cmusphinx.github.io/) exist since a while already. However, these were quite unflexible since they required the user to say specific preconfigured phrases in order to trigger a response and they weren't as good at recognizing those as modern LLM-based solutions which are also more flexible since they do not require every possible dialog to be preconfigured.
* Commercial cloud/SaaS-based, closed-source voice-controlled assistants such as Amazon's Alexa, Google's Assistant, Apple's Siri. However, these products require an internet connection and send the recorded audio data to 3rd party servers, negatively impacting their users' privacy.
* OpenAI's [whisper](https://github.com/openai/whisper) is the state-of-the-art speech recognition (STT) model and [SaaS API](https://platform.openai.com/docs/guides/speech-to-text).
* Commercial AI SaaS products such as OpenAI's [ChatGPT](https://chatgpt.com/) started to support voice interaction recently.
* [faster-whisper](https://github.com/SYSTRAN/faster-whisper): An open source reimplementation of OpenAI's whisper that is even faster than the original.
* [Silero VAD](https://github.com/snakers4/silero-vad): An open source Voice Activity Detection (VAD) model, allowing to detect voice activity within an audio signal. This is useful to reduce hallucination of the STT/whisper model and also to reduce the computational load and therefore energy consumption since not every audio signal needs to be STT-processed.
* [LocalAIVoiceChat](https://github.com/KoljaB/LocalAIVoiceChat): A Python-based conversational AI to talk to but without the ability to let the AI call user-defined functions.
* [go-whisper-cpp-server-example](https://github.com/Xbozon/go-whisper-cpp-server-example/tree/5f0a28d201ab11ca31d4a5fd29d4c0ea15b0709d): An STT-based translator written in Go.
* [ollama](https://github.com/ollama/ollama): An open source LLM engine that implements an OpenAI-compatible chat completion API that can be run locally.
* [LocalAI](https://github.com/mudler/LocalAI): An open source, OpenAI-compatible LLM API server that integrates ollama and faster-whisper along with other open source AI projects to support chat completion, STT and TTS locally. Therefore LocalAI is very well suited as the server of the AI Assistant VUI.

## System requirements

* Processor: Intel Core i3/AMD Ryzen 3 or better.
* RAM: 4GB minimum.
* Graphics card with 4GB VRAM (AMD or Nvidia).
* Storage: 10GB free space.
* Audio: Working microphone and speakers/headphones.
* Operating system: Linux (tested on an Ubuntu 24.04 host), adaptable for MacOS and Windows.

## Build

Clone the repo:
```sh
git clone https://github.com/mgoltzsche/ai-assistant-vui.git
cd ai-assistant-vui
```

To build the server Linux container image, run the following command within the project's root directory (requires [Docker](https://docs.docker.com/engine/install/) to be installed):
```sh
make build-server
```

Alternatively, to build the terminal app Linux container image, run the following command within the project's root directory (requires [Docker](https://docs.docker.com/engine/install/) to be installed):
```sh
make build-vui
```

## Run

1) Start the [LocalAI](https://github.com/mudler/LocalAI) API server (LLM server) by running the following within the project's root directory:
```sh
make run-localai
```

2) Browse the LocalAI web GUI at [http://127.0.0.1:8080/browse/](http://127.0.0.1:8080/browse/) and search and install the models you want to use as configured within the [`config.yaml`](./config.yaml) file. When using the default configuration, you need to install `whisper-1` (STT), `qwen3-4b` (chat) and `voice-en-us-amy-low` (TTS).
(If you have a better graphics card, you can also configure a bigger chat model such as `qwen3-8b`.)

3a) Run the server (within another terminal):
```sh
make run-server
```
Now you can browse the web app at [https://localhost:8443](https://localhost:8443) to talk to the AI assistant.
Please note that by default the server generates a self-signed TLS certificate.
TLS is necessary in order to let the webapp access the microphone when browsing it from a host other than `localhost`, e.g. from your phone.


3b) Alternatively, run the VUI (within another terminal):
```sh
make run-vui INPUT_DEVICE="KLIM Talk" OUTPUT_DEVICE="ALC1220 Analog"
```

You will likely have to replace the values of `INPUT_DEVICE` and `OUTPUT_DEVICE` with the names or IDs of your audio devices (available devices are listed in the log).
You may not be able to use an audio device when another program (e.g. your browser) is already using it.
In that case, please close other programs, wait a few seconds and then re-run the VUI.

3c) Alternatively, run the native client that talks to the server's websocket API and detects the wake word locally (requires the `portaudio` development package, e.g. `libportaudio2` + `portaudio19-dev` on Debian/Ubuntu, plus the ONNX Runtime shared library `libonnxruntime.so` v1.24.x, e.g. from an [ONNX Runtime release](https://github.com/microsoft/onnxruntime/releases), see `--onnxruntime-lib`):
```sh
go run ./cmd/ai-assistant-vui-client --server wss://localhost:8443 --insecure --input-device="KLIM Talk" --output-device="ALC1220 Analog"
```
It mirrors the web app's interaction: the microphone is captured via portaudio, utterances are segmented by the silero voice activity detector ([silero-vad-go](https://github.com/streamer45/silero-vad-go)) and only those preceded by a locally detected wake word are sent to the assistant.
The openWakeWord models (`hey_jarvis` plus the melspectrogram and embedding feature models) are expected in `ui/public/models/` (downloaded by `make build-webui`, see `--wake-word-model`, `--melspectrogram-model` and `--embedding-model`), the silero VAD model (v5) in `data/models/` (downloaded by `make download-vad-model`, see `--vad-model`).
Since the client has no acoustic echo cancellation like the browser, wake word and voice detection are only suppressed while the intro greeting is being spoken. Afterwards the assistant can be interrupted with the wake word (barge-in), which works best when using headphones.
Text messages can be typed on stdin. Run `go run ./cmd/ai-assistant-vui-client --help` for all options (also settable via `VUIC_*` environment variables).
Alternatively, run the client in a container, which has the ONNX Runtime and the detection models baked in:
```sh
make run-client
```

You need to mention the configured wake word (defaults to "Hey Jarvis") with each request to the AI assistant.
For instance you can ask "Hey Jarvis, what's the capital of Germany?"

The web app runs wake word detection in the browser using the pre-trained [openWakeWord models](https://github.com/dscripka/openWakeWord) (`hey_jarvis` by default).
The model files are downloaded into `ui/public/models/` during the web UI build (`npm run download-models` in the [`ui/`](./ui) directory).
To use a different or [self-trained](https://github.com/dscripka/openWakeWord/blob/main/docs/custom_verifier_models.md) wake word model, drop its `.onnx` file into `ui/public/models/`, add it to `WAKE_WORD_MODELS` in [`ui/src/wakeword.js`](./ui/src/wakeword.js) and set the `wakeWord` in [`config.yaml`](./config.yaml) accordingly.

## Run as a fully local compose stack

Alternatively, [`compose.yml`](./compose.yml) runs the server together with a
[llama.cpp](https://github.com/ggml-org/llama.cpp) HTTP server that serves chat,
speech recognition (Qwen3-ASR) and speech synthesis (Phonon) behind a single
OpenAI-compatible API - tuned for CPU-only boards such as a Raspberry Pi 5 and
fully offline after the initial seeding.

The presets in [`compose/models.ini`](./compose/models.ini) are the fastest
models that run on a Raspberry Pi 5 (8 GB) and still do what the assistant
needs, measured on that board:

* chat: Qwen3-1.7B (Q4_K_M) - ~10 tokens/s generated, first token after ~7 s, and it emits the tool calls this stack offers; on a Raspberry Pi 5, Qwen3-0.6B should be used as fallback since it is ~2x faster (30s vs 1m latency) but barely manages a tool call - it can still answer questions about the prefilled context (the current time)
* speech recognition: Qwen3-ASR-0.6B (Q8_0) - ~0.5x real time, 4.3% WER English
* speech synthesis: Phonon 31M - 2.3-3.7x real time, first audio in tens of ms

All three stay resident within the 6 GB `LLM_MEM_LIMIT`.

1) Seed the models once (the only step that needs internet, ~2.5 GB of GGUFs):
```sh
cp .env.local.example .env.local   # optional: API key, bind address, hardware tweaks
make download-models               # runs ./seed.sh and waits until all models are loaded
```

2) Build the server image and start the stack:
```sh
make build-server
make start                         # docker compose up -d
```

Now browse the web app at [https://localhost:8443](https://localhost:8443)
(self-signed certificate) or point the native client at `wss://localhost:8443`.

The served models and their Hugging Face repos are defined in
[`compose/models.ini`](./compose/models.ini) - llama.cpp runs in router mode and
routes each request by its `model` field. Every preset is preloaded while the
router starts (`load-on-startup`), which is what downloads the GGUFs during
seeding and keeps the first spoken answer from paying a cold start. The
assistant's model names, wake word and prompts are in
[`compose/config.yaml`](./compose/config.yaml); keep the model names (`qwen3`,
`asr`, `tts`) in sync between the two files. At runtime the llama.cpp server runs
with `--offline`, so a model that was not seeded fails the request instead of
downloading; `docker logs va-llm` then shows
`exactly one out metadata, path_model, and file must be defined`. See
[`.env`](./.env) and [`.env.local.example`](./.env.local.example) for the
remaining knobs (API key, memory budget, bind address).

## Implementation details

The application is written in Go, leveraging its static typing and concurrency features.

Schematic sequence diagram:
![Sequence diagram](https://raw.githubusercontent.com/mgoltzsche/ai-assistant-vui/main/docs/sequence-diagram.png)

## Limitations

* The terminal app has no client-side wake word detection: its wake word must be recognized by the whisper model. The native client (`cmd/ai-assistant-vui-client`) detects the wake word locally instead.
* The web app's and the native client's wake word detection only know the pre-trained openWakeWord phrases (e.g. "hey jarvis") unless you train and configure a custom model.
* Context size and storage:
  * To keep the context size minimal and speed up inference, only the last user request corresponding AI response and tool results are kept within the chat history - otherwise the context size is quickly exceeded.
* Due to a LocalAI LLM bug function calls are often repeated infinitely - this is detected and prevented by re-requesting chat completion without the function in that case, increasing the response latency, though.
* Audio device usage: The terminal app container does not work with pulseaudio but ALSA and therefore requires no other application to use the same audio devices it uses - alternatively, the web app can be used, though.
* Other people can also give the AI commands (e.g. somebody on the street shouting through the window) - voice recognition could protect against that.

## Roadmap

* Context size and storage:
  * Chat history retention: Detect when the maximum context size would be exceeded and delete old messages only in that case, starting with the first user request and assistant response.
  * Add Retrieval-Augmented Generation (RAG) support to kind of support an infinite context size: write the chat history (and other personal information) into a vector database, query it for every user request to find related information and add it to the message history before sending it to the chat completion endpoint.
* ~~Add client-side wake word detection to the terminal app (the web app already has it).~~ Done: the native client (`cmd/ai-assistant-vui-client`) has it.
* Authentication via voice recognition to make the assistant aware of who is talking and to protect against other people commanding the assistant.

## Credits

When I searched the web for an existing implementation of such an application or similar to start with, I found the STT translator [go-whisper-cpp-server-example](https://github.com/Xbozon/go-whisper-cpp-server-example/tree/5f0a28d201ab11ca31d4a5fd29d4c0ea15b0709d) from where I copied and adjusted a couple of code snippets.
