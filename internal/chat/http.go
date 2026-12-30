package chat

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// chatTemplateKwargs is merged into the "chat_template_kwargs" of every chat
// completion. llama.cpp reads them while it renders the chat template and
// ignores the "metadata" alternative; other providers ignore the field itself.
// Keeping thinking off matters because reasoning counts against the completion
// token limit, so a thinking model can use the whole budget before emitting
// the tool call it announced.
var chatTemplateKwargs = map[string]any{"enable_thinking": false}

// chatTemplateKwargsDoer injects chatTemplateKwargs into the request body.
type chatTemplateKwargsDoer struct {
	delegate HTTPDoer
	kwargs   map[string]any
}

func (d *chatTemplateKwargsDoer) Do(req *http.Request) (*http.Response, error) {
	if req.Body != nil && req.ContentLength != 0 {
		body, err := io.ReadAll(req.Body)
		req.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("read request body: %w", err)
		}

		if patched, ok := withChatTemplateKwargs(body, d.kwargs); ok {
			body = patched
		}

		req.Body = io.NopCloser(bytes.NewReader(body))
		req.ContentLength = int64(len(body))
	}

	return d.delegate.Do(req)
}

// withChatTemplateKwargs merges kwargs into the body's "chat_template_kwargs"
// without overriding keys already set. It reports false for a non-JSON body.
func withChatTemplateKwargs(body []byte, kwargs map[string]any) ([]byte, bool) {
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, false
	}

	merged, _ := payload["chat_template_kwargs"].(map[string]any)
	if merged == nil {
		merged = map[string]any{}
	}
	for name, value := range kwargs {
		if _, set := merged[name]; !set {
			merged[name] = value
		}
	}
	payload["chat_template_kwargs"] = merged

	patched, err := json.Marshal(payload)
	if err != nil {
		return nil, false
	}

	return patched, true
}

// statusError is returned by statusErrorDoer for non-2xx responses
// in order to allow error classification in the completion retry loop.
type statusError struct {
	StatusCode int
	Message    string
}

func (e *statusError) Error() string {
	return fmt.Sprintf("API returned unexpected status code: %d: %s", e.StatusCode, e.Message)
}

// statusErrorDoer wraps an HTTPDoer converting non-2xx responses into *statusError.
type statusErrorDoer struct {
	delegate HTTPDoer
}

func (d *statusErrorDoer) Do(req *http.Request) (*http.Response, error) {
	resp, err := d.delegate.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil
	}

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	msg := strings.TrimSpace(string(body))
	if msg == "" {
		msg = resp.Status
	}

	return nil, &statusError{StatusCode: resp.StatusCode, Message: msg}
}

// IsContextOverflow tells whether the error indicates that the request exceeded the model's context size.
// Since the underlying client does not return typed errors the response message is matched heuristically.
func IsContextOverflow(err error) bool {
	var e *statusError
	if !errors.As(err, &e) || e.StatusCode != http.StatusBadRequest {
		return false
	}

	msg := strings.ToLower(e.Message)
	if !strings.Contains(msg, "context") {
		return false
	}
	return strings.Contains(msg, "exceed") || strings.Contains(msg, "too long") ||
		strings.Contains(msg, "too many tokens") || strings.Contains(msg, "maximum context length")
}

// isPermanentError tells whether retrying the request with the same payload is guaranteed to fail again.
func isPermanentError(err error) bool {
	var e *statusError
	return errors.As(err, &e) && e.StatusCode >= 400 && e.StatusCode < 500 && e.StatusCode != http.StatusTooManyRequests
}

// isTransientError tells whether the error may be gone after a retry with backoff.
func isTransientError(err error) bool {
	var e *statusError
	return errors.As(err, &e) && (e.StatusCode == http.StatusTooManyRequests || e.StatusCode >= 500)
}
