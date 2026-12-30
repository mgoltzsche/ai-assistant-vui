package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"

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
		// Answers are spoken in their own language unless the config opts out via "ttsLangDetect: false".
		"ttsLangDetect": func() { cfg.TTSLangDetect = true },
		// The status prefill is on unless the config opts out via "status: {enabled: false}".
		"status": func() { cfg.Status.Enabled = true },
	}
	for key, applyDefault := range defaults {
		if _, ok := m[key]; !ok {
			applyDefault()
		}
	}

	return cfg, nil
}
