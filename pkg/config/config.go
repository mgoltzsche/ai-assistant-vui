package config

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/tmc/langchaingo/llms"
)

// DefaultTopicFadeDuration is the topic fade duration applied by FromFile when the config file does not set topicFadeDuration.
const DefaultTopicFadeDuration = Duration(30 * time.Minute)

// Default tool result and completion size limits applied by FromFile when the config file does not set them,
// keeping requests within small model context sizes (e.g. 8k tokens). Zero values disable the respective limit.
const (
	DefaultMaxToolResultChars       = 2000
	DefaultMaxToolResultsTotalChars = 6000
	DefaultMaxCompletionTokens      = 1024
	DefaultCompactionRetries        = 3
)

// Duration is a time.Duration that can be parsed from a string such as "30m" as well as from a number of nanoseconds.
type Duration time.Duration

func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		parsed, err := time.ParseDuration(s)
		if err != nil {
			return fmt.Errorf("parse duration: %w", err)
		}
		*d = Duration(parsed)
		return nil
	}
	var ns int64
	if err := json.Unmarshal(b, &ns); err != nil {
		return fmt.Errorf("parse duration: %w", err)
	}
	*d = Duration(ns)
	return nil
}

func (d Duration) String() string {
	return time.Duration(d).String()
}

type Configuration struct {
	ServerURL                string               `json:"serverURL"` // OpenAI API server URL, including the /v1 path.
	APIKey                   string               `json:"apiKey"`
	InputDevice              string               `json:"inputDevice,omitempty"`
	OutputDevice             string               `json:"outputDevice,omitempty"`
	WakeWord                 string               `json:"wakeWord,omitempty"`
	IntroPrompt              string               `json:"introPrompt,omitempty"`
	TopicFadeDuration        Duration             `json:"topicFadeDuration,omitempty"`        // Defaults to DefaultTopicFadeDuration when unset in the config file, 0 disables topic fading.
	MaxToolResultChars       int                  `json:"maxToolResultChars,omitempty"`       // Defaults to DefaultMaxToolResultChars when unset, 0 disables truncation.
	MaxToolResultsTotalChars int                  `json:"maxToolResultsTotalChars,omitempty"` // Defaults to DefaultMaxToolResultsTotalChars when unset, 0 disables the aggregate budget.
	MaxCompletionTokens      int                  `json:"maxCompletionTokens,omitempty"`      // Defaults to DefaultMaxCompletionTokens when unset, 0 leaves the completion length uncapped.
	CompactionRetries        int                  `json:"compactionRetries,omitempty"`        // Number of retries after a failed conversation compaction request. Defaults to DefaultCompactionRetries when unset, 0 disables retries.
	MCPServers               map[string]MCPServer `json:"mcpServers,omitempty"`
	Agents                   []AgentDefinition    `json:"agents,omitempty"`
	Status                   StatusConfig         `json:"status,omitempty"`
	STT                      STTConfig            `json:"stt,omitempty"`
	Chat                     ChatConfig           `json:"chat,omitempty"`
	TTS                      TTSConfig            `json:"tts,omitempty"`
	Notification             NotificationConfig   `json:"notification,omitempty"`
	AgentDefinition
}

type STTConfig struct {
	Model        string `json:"model,omitempty"`
	MinVolume    int    `json:"minVolume,omitempty"`
	VADEnabled   bool   `json:"vadEnabled,omitempty"`
	VADModelPath string `json:"vadModelPath,omitempty"`
}

type ChatConfig struct {
	Model       string  `json:"model,omitempty"`
	Temperature float64 `json:"temperature,omitempty"`
}

type TTSConfig struct {
	Model string `json:"model,omitempty"`
	Voice string `json:"voice,omitempty"`
	// Lang is the default language of the synthesized speech, sent as the "lang" parameter, e.g. "de".
	// Empty omits the parameter and leaves it to the model.
	Lang string `json:"lang,omitempty"`
	// LangDetect speaks each answer in its detected language, falling back to Lang.
	// It also enables the language-based model selection via LangModels.
	// Defaults to true when unset, has no effect while Lang is empty.
	LangDetect bool `json:"langDetect,omitempty"`
	// LangModels maps a detected answer language (ISO 639-1, e.g. "de") to the
	// voice model used to speak it. Empty Model/Voice entries fall back to Model
	// and Voice. Languages that were not detected or are not mapped use the
	// defaults. Has no effect while LangDetect is disabled.
	LangModels map[string]TTSVoiceModel `json:"langModels,omitempty"`
}

// TTSVoiceModel overrides the TTS model and optionally the voice of one language.
type TTSVoiceModel struct {
	Model string `json:"model,omitempty"`
	Voice string `json:"voice,omitempty"`
}

// NotificationConfig controls the sound that acknowledges a recognized user request.
// It is generated programmatically, no audio files are shipped with the application.
type NotificationConfig struct {
	// Sound selects the generated tone, e.g. "soft-blip". An empty value uses the default
	// sound, "none" disables the sound, the request is then only acknowledged in the log.
	// Options: soft-blip, wood-tick, beep, sine, triangle, square, sawtooth, chirp,
	// double-beep, ding, modern-chime, triangle-instrument, none.
	Sound string `json:"sound,omitempty"`
	// Volume scales the generated sound between 0 and 1 relative to full scale, e.g. 0.5 for
	// half the level. Unset (or 0) plays the sound at the level it was tuned at, use
	// "sound: none" to silence the notification.
	Volume float64 `json:"volume,omitempty"`
}

// StatusConfig controls the status prefill: a synthetic get_status tool call +
// result injected into every LLM request so the model always sees fresh status
// (currently the current time) without paying a tool round-trip. The tool
// behind it stays callable but is not offered to the model, only its result is.
type StatusConfig struct {
	Enabled bool `json:"enabled,omitempty"`
	// Prompt is an instruction about the status prefill, e.g. that the model
	// should not call get_status for time questions because the status is
	// already provided. It is appended to the system prompt only after the
	// intro greeting completed: the intro itself gets no prefill, so
	// promising it there would contradict the intro request. Empty disables it.
	Prompt string `json:"prompt,omitempty"`
	// TimeFormat is a Go time layout (see time.Format) used to render the
	// current time, e.g. "3:04 PM on Monday, January 2, 2006". Empty uses the
	// built-in speakable default (chat.DefaultTimeFormat).
	TimeFormat string `json:"timeFormat,omitempty"`
}

type MCPServer struct {
	Command string   `json:"command"`
	Args    []string `json:"args,omitempty"`
}

type FunctionDefinition struct {
	llms.FunctionDefinition
	Container
}

type Container struct {
	Image   string            `json:"image"`
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Timeout time.Duration     `json:"timeout,omitempty"`
}

type AgentDefinition struct {
	Name        string              `json:"name,omitempty"`
	Description string              `json:"description,omitempty"`
	Prompt      []string            `json:"prompt,omitempty"`
	Tools       []MCPToolsReference `json:"tools,omitempty"`
}

type MCPToolsReference struct {
	MCPServer  string   `json:"mcpServer"`
	AllowTools []string `json:"allow"`
}
