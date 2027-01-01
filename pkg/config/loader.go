package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

func FromFile(path string) (Configuration, error) {
	var cfg Configuration

	b, err := os.ReadFile(path)
	if err != nil {
		return cfg, fmt.Errorf("read config: %w", err)
	}

	m := map[string]any{}

	err = yaml.Unmarshal(b, &m)
	if err != nil {
		return cfg, fmt.Errorf("read config at %s: %w", path, err)
	}

	b, err = json.Marshal(m)
	if err != nil {
		return cfg, fmt.Errorf("load config: marshal config: %w", err)
	}

	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()

	err = d.Decode(&cfg)
	if err != nil {
		return cfg, fmt.Errorf("read config at %s: %w", path, err)
	}

	// Defaulting by key presence allows explicit disabling via values like "topicFadeDuration: 0s".
	defaults := map[string]func(){
		"topicFadeDuration":        func() { cfg.TopicFadeDuration = DefaultTopicFadeDuration },
		"maxToolResultChars":       func() { cfg.MaxToolResultChars = DefaultMaxToolResultChars },
		"maxToolResultsTotalChars": func() { cfg.MaxToolResultsTotalChars = DefaultMaxToolResultsTotalChars },
		"maxCompletionTokens":      func() { cfg.MaxCompletionTokens = DefaultMaxCompletionTokens },
		"compactionRetries":        func() { cfg.CompactionRetries = DefaultCompactionRetries },
		// The status prefill is on unless the config opts out via "status: {enabled: false}".
		"status": func() { cfg.Status.Enabled = true },
	}
	for key, applyDefault := range defaults {
		if _, ok := m[key]; !ok {
			applyDefault()
		}
	}

	// Answers are spoken in their own language unless the config opts out via "tts.langDetect: false".
	if !hasKey(m, "tts", "langDetect") {
		cfg.TTS.LangDetect = true
	}

	// Detected languages are lowercase ISO 639-1 codes, so mapping keys are too.
	if len(cfg.TTS.LangModels) > 0 {
		models := make(map[string]TTSVoiceModel, len(cfg.TTS.LangModels))
		for lang, voiceModel := range cfg.TTS.LangModels {
			models[strings.ToLower(lang)] = voiceModel
		}
		cfg.TTS.LangModels = models
	}

	return cfg, nil
}

// hasKey reports whether the nested map path exists in m.
func hasKey(m map[string]any, path ...string) bool {
	for i, key := range path {
		v, ok := m[key]
		if !ok {
			return false
		}
		if i == len(path)-1 {
			return true
		}
		if m, ok = v.(map[string]any); !ok {
			return false
		}
	}
	return false
}
