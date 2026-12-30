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
	DetectLang bool
}

// language returns the "lang" parameter for the utterance: the language the text
// was detected in, or the configured default when detection is off or unsure.
// Empty means the parameter is left out and the model speaks its own default.
func (c *Client) language(msg string) string {
	if c.Lang == "" {
		return ""
	}
	if c.DetectLang {
		if lang := detectLanguage(msg); lang != "" {
			return lang
		}
	}
	return c.Lang
}

func (c *Client) GenerateAudio(ctx context.Context, msg string) (io.ReadCloser, error) {
	params := map[string]interface{}{
		"input": msg,
		"model": c.Model,
	}
	if c.Voice != "" {
		params["voice"] = c.Voice
	}
	if lang := c.language(msg); lang != "" {
		params["lang"] = lang
	}

	body, err := json.Marshal(params)
	if err != nil {
		return nil, fmt.Errorf("marshal speech generation params: %w", err)
	}

	req, err := http.NewRequest("POST", c.URL+"/v1/audio/speech", bytes.NewReader(body))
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
