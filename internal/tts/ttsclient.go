package tts

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

type Client struct {
	URL    string
	Model  string
	Voice  string
	Lang   string
	Client *http.Client
	APIKey string
	// DetectLang speaks each answer in its own language, falling back to Lang for
	// answers that are too short or too ambiguous to classify. Ignored when Lang
	// is empty, which keeps the language parameter out of the request entirely.
	// It also enables the language-based model selection via LangModels.
	DetectLang bool
	// LangModels maps a detected language (lowercase ISO 639-1) to the model and
	// optionally the voice used to speak answers in that language. Empty Model/
	// Voice entries fall back to the defaults. Only consulted while DetectLang is
	// enabled, since it needs detection.
	LangModels map[string]VoiceModel
}

// VoiceModel overrides the TTS model and optionally the voice of one language.
type VoiceModel struct {
	Model string
	Voice string
}

// resolve returns the model, voice and "lang" parameter of an utterance.
// The language the text was written in is detected when DetectLang is enabled and
// selects the model and voice from LangModels, falling back to the defaults for
// answers that are too short or too ambiguous to classify and for languages
// without a mapping. The "lang" parameter is the detected language or the
// configured default: empty means it is left out and the model speaks its own
// default.
func (c *Client) resolve(msg string) (model, voice, lang string) {
	model, voice = c.Model, c.Voice

	var detected string
	if c.DetectLang {
		detected = detectLanguage(msg)
	}

	if detected != "" {
		if voiceModel, ok := c.LangModels[detected]; ok {
			if voiceModel.Model != "" {
				model = voiceModel.Model
			}
			if voiceModel.Voice != "" {
				voice = voiceModel.Voice
			}
		}
	}

	if c.Lang != "" {
		lang = c.Lang
		if detected != "" {
			lang = detected
		}
	}

	return
}

func (c *Client) GenerateAudio(ctx context.Context, msg string) (io.ReadCloser, error) {
	model, voice, lang := c.resolve(msg)

	params := map[string]interface{}{
		"input": msg,
		"model": model,
	}
	if voice != "" {
		params["voice"] = voice
	}
	if lang != "" {
		params["lang"] = lang
	}

	body, err := json.Marshal(params)
	if err != nil {
		return nil, fmt.Errorf("marshal speech generation params: %w", err)
	}

	req, err := http.NewRequest("POST", c.URL+"/audio/speech", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("build speech generation request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")

	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}

	resp, err := c.Client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("generate speech: %w", err)
	}

	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("generate speech: server responded with %d", resp.StatusCode)
	}

	return resp.Body, nil
}
