package chat

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStatusErrorDoer(t *testing.T) {
	t.Run("converts non-2xx responses", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"boom"}}`))
		}))
		defer srv.Close()

		resp, err := (&statusErrorDoer{delegate: srv.Client()}).Do(mustRequest(t, srv.URL))

		require.Error(t, err)
		assert.Nil(t, resp)
		var e *statusError
		require.ErrorAs(t, err, &e)
		assert.Equal(t, http.StatusBadRequest, e.StatusCode)
		assert.Contains(t, e.Message, "boom")
	})

	t.Run("passes 2xx responses through", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("ok"))
		}))
		defer srv.Close()

		resp, err := (&statusErrorDoer{delegate: srv.Client()}).Do(mustRequest(t, srv.URL))

		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusOK, resp.StatusCode)
	})
}

func TestChatTemplateKwargsDoer(t *testing.T) {
	kwargs := map[string]any{"enable_thinking": false}

	t.Run("adds the kwargs to a chat completion body", func(t *testing.T) {
		var received string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			received = string(b)
		}))
		defer srv.Close()

		req, err := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(`{"model":"qwen3","messages":[]}`))
		require.NoError(t, err)

		_, err = (&chatTemplateKwargsDoer{delegate: srv.Client(), kwargs: kwargs}).Do(req)
		require.NoError(t, err)

		var payload struct {
			Model              string         `json:"model"`
			ChatTemplateKwargs map[string]any `json:"chat_template_kwargs"`
		}
		require.NoError(t, json.Unmarshal([]byte(received), &payload))
		assert.Equal(t, "qwen3", payload.Model, "the original body must survive")
		assert.Equal(t, false, payload.ChatTemplateKwargs["enable_thinking"])
	})

	t.Run("keeps keys that are already set", func(t *testing.T) {
		var received string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			received = string(b)
		}))
		defer srv.Close()

		req, err := http.NewRequest(http.MethodPost, srv.URL,
			strings.NewReader(`{"chat_template_kwargs":{"enable_thinking":true}}`))
		require.NoError(t, err)

		_, err = (&chatTemplateKwargsDoer{delegate: srv.Client(), kwargs: kwargs}).Do(req)
		require.NoError(t, err)

		var payload struct {
			ChatTemplateKwargs map[string]any `json:"chat_template_kwargs"`
		}
		require.NoError(t, json.Unmarshal([]byte(received), &payload))
		assert.Equal(t, true, payload.ChatTemplateKwargs["enable_thinking"], "an explicit value must not be overridden")
	})

	t.Run("leaves a body that is not a JSON object untouched", func(t *testing.T) {
		var received string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			received = string(b)
		}))
		defer srv.Close()

		req, err := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader("not-json"))
		require.NoError(t, err)

		_, err = (&chatTemplateKwargsDoer{delegate: srv.Client(), kwargs: kwargs}).Do(req)
		require.NoError(t, err)

		assert.Equal(t, "not-json", received)
	})
}

func TestIsContextOverflow(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		message  string
		expected bool
	}{
		{name: "llama.cpp", status: 400, message: `{"error":"The request exceeded the available context size, 9000 tokens"}`, expected: true},
		{name: "openai", status: 400, message: "This model's maximum context length is 8192 tokens. However, your messages resulted in 9000 tokens", expected: true},
		{name: "other 400", status: 400, message: "invalid model name", expected: false},
		{name: "wrong status", status: 500, message: "context size exceeded", expected: false},
		{name: "non status error", status: 0, message: "", expected: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var err error
			if tc.status != 0 {
				err = &statusError{StatusCode: tc.status, Message: tc.message}
			} else {
				err = errors.New("some error")
			}

			assert.Equal(t, tc.expected, IsContextOverflow(err))
		})
	}
}

func TestErrorClassification(t *testing.T) {
	for _, tc := range []struct {
		status    int
		permanent bool
		transient bool
	}{
		{status: http.StatusBadRequest, permanent: true},
		{status: http.StatusUnauthorized, permanent: true},
		{status: http.StatusUnprocessableEntity, permanent: true},
		{status: http.StatusTooManyRequests, transient: true},
		{status: http.StatusInternalServerError, transient: true},
		{status: http.StatusBadGateway, transient: true},
	} {
		err := &statusError{StatusCode: tc.status}

		assert.Equal(t, tc.permanent, isPermanentError(err), "permanent for %d", tc.status)
		assert.Equal(t, tc.transient, isTransientError(err), "transient for %d", tc.status)
	}

	assert.False(t, isPermanentError(errors.New("other")))
	assert.False(t, isTransientError(errors.New("other")))
}

func mustRequest(t *testing.T, url string) *http.Request {
	t.Helper()

	req, err := http.NewRequest(http.MethodPost, url, nil)
	require.NoError(t, err)
	return req
}
