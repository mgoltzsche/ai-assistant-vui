package chat

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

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
