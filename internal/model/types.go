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
	Type       MessageType
	Signal     Signal
	RequestNum int64
	Text       string
	UserOnly   bool
}

type AudioMessage struct {
	Message
	WaveData []byte
}
