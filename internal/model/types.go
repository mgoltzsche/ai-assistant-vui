package model

type MessageType string

const (
	MessageTypeChunk MessageType = "chunk"
	MessageTypeEnd   MessageType = "end"
)

// Signal marks control messages that carry no content.
type Signal string

const (
	SignalInterrupt Signal = "interrupt" // the user started speaking
	SignalMisfire   Signal = "misfire"   // the VAD fired but no utterance will follow
	SignalResumed   Signal = "resumed"   // an interruption did not become a command
	// SignalIntroComplete marks the end of the intro greeting: it trails the
	// intro's audio through the pipeline and is published to the clients as an
	// intro_complete message once the intro has audibly been spoken.
	SignalIntroComplete Signal = "intro_complete"
)

type Role string

const (
	RoleUser      = "user"
	RoleAssistant = "assistant"
)

type Event struct {
	Role Role
	AudioMessage
}

type Message struct {
	Type   MessageType
	Signal Signal
	// WakeWord indicates that the client already verified the wake word
	// (e.g. via openwakeword in the browser) so the server-side wake-word
	// match can be skipped.
	WakeWord   bool
	RequestNum int64
	Text       string
	UserOnly   bool
}

type AudioMessage struct {
	Message
	WaveData []byte
}
