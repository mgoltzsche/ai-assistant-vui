package tts

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// speechRequestHandler records the JSON body of the speech request it receives.
func speechRequestHandler(t *testing.T, received *map[string]interface{}) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		params := map[string]interface{}{}
		require.NoError(t, json.Unmarshal(body, &params))
		*received = params
		w.Header().Set("Content-Type", "audio/wav")
		_, err = w.Write([]byte("fake-audio"))
		require.NoError(t, err)
	}
}

func TestGenerateAudioLangParam(t *testing.T) {
	for _, tc := range []struct {
		name     string
		lang     string
		detect   bool
		msg      string
		expected interface{} // nil expects the lang field to be absent
	}{
		{
			name:     "omitted when no default language is configured",
			lang:     "",
			detect:   true,
			msg:      "Das Volumen ist aktuell auf 40 Prozent eingestellt.",
			expected: nil,
		},
		{
			name:     "default language is used when detection is disabled",
			lang:     "de",
			detect:   false,
			msg:      "The volume is currently set to 40 percent.",
			expected: "de",
		},
		{
			name:     "german answer is detected",
			lang:     "en",
			detect:   true,
			msg:      "Das Volumen ist aktuell auf 40 Prozent eingestellt.",
			expected: "de",
		},
		{
			name:     "english answer is detected",
			lang:     "de",
			detect:   true,
			msg:      "The volume is currently set to 40 percent.",
			expected: "en",
		},
		{
			name:     "too short to classify falls back to the default language",
			lang:     "de",
			detect:   true,
			msg:      "Vierzig.",
			expected: "de",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var received map[string]interface{}
			srv := httptest.NewServer(http.HandlerFunc(speechRequestHandler(t, &received)))
			defer srv.Close()

			c := &Client{URL: srv.URL, Model: "tts", Voice: "af_heart", Lang: tc.lang, DetectLang: tc.detect, Client: srv.Client()}
			body, err := c.GenerateAudio(context.Background(), tc.msg)
			require.NoError(t, err)
			defer body.Close()
			_, err = io.ReadAll(body)
			require.NoError(t, err)

			if tc.expected == nil {
				assert.NotContains(t, received, "lang")
			} else {
				assert.Equal(t, tc.expected, received["lang"])
			}
			assert.Equal(t, "tts", received["model"])
			assert.Equal(t, "af_heart", received["voice"])
			assert.Equal(t, tc.msg, received["input"])
		})
	}
}
