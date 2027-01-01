package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFromFileTopicFadeDuration(t *testing.T) {
	for _, tc := range []struct {
		name     string
		yaml     string
		expected Duration
	}{
		{
			name:     "defaults to 30m when unset",
			yaml:     "serverURL: http://localhost:8080/v1\n",
			expected: DefaultTopicFadeDuration,
		},
		{
			name:     "explicit 0s disables fading",
			yaml:     "topicFadeDuration: 0s\n",
			expected: 0,
		},
		{
			name:     "explicit duration string is used",
			yaml:     "topicFadeDuration: 1h\n",
			expected: Duration(time.Hour),
		},
		{
			name:     "nanoseconds number is accepted",
			yaml:     "topicFadeDuration: 60000000000\n",
			expected: Duration(time.Minute),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			require.NoError(t, os.WriteFile(path, []byte(tc.yaml), 0600))

			cfg, err := FromFile(path)
			require.NoError(t, err)

			assert.Equal(t, tc.expected, cfg.TopicFadeDuration)
		})
	}
}

func TestFromFileTTSLanguage(t *testing.T) {
	t.Run("detection defaults to on, no language is configured by default", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(path, []byte("serverURL: http://localhost:8080/v1\n"), 0600))

		cfg, err := FromFile(path)
		require.NoError(t, err)

		assert.Equal(t, "", cfg.TTS.Lang)
		assert.True(t, cfg.TTS.LangDetect)
	})

	t.Run("explicit values and disabling", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(path, []byte("tts:\n  lang: de\n  langDetect: false\n"), 0600))

		cfg, err := FromFile(path)
		require.NoError(t, err)

		assert.Equal(t, "de", cfg.TTS.Lang)
		assert.False(t, cfg.TTS.LangDetect)
	})
}

func TestFromFileTTSLangModels(t *testing.T) {
	t.Run("no models are configured by default", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(path, []byte("serverURL: http://localhost:8080/v1\n"), 0600))

		cfg, err := FromFile(path)
		require.NoError(t, err)

		assert.Empty(t, cfg.TTS.LangModels)
	})

	t.Run("entries are read and keys lowercased", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(path, []byte(
			"tts:\n  langModels:\n    de:\n      model: tts-de\n      voice: de-voice\n    EN:\n      model: tts-en\n",
		), 0600))

		cfg, err := FromFile(path)
		require.NoError(t, err)

		assert.Equal(t, map[string]TTSVoiceModel{
			"de": {Model: "tts-de", Voice: "de-voice"},
			"en": {Model: "tts-en"},
		}, cfg.TTS.LangModels)
	})
}

func TestFromFileSizeLimitDefaults(t *testing.T) {
	t.Run("defaults applied when unset", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(path, []byte("serverURL: http://localhost:8080/v1\n"), 0600))

		cfg, err := FromFile(path)
		require.NoError(t, err)

		assert.Equal(t, DefaultMaxToolResultChars, cfg.MaxToolResultChars)
		assert.Equal(t, DefaultMaxToolResultsTotalChars, cfg.MaxToolResultsTotalChars)
		assert.Equal(t, DefaultMaxCompletionTokens, cfg.MaxCompletionTokens)
		assert.Equal(t, DefaultCompactionRetries, cfg.CompactionRetries)
	})

	t.Run("explicit values and disabling", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(path, []byte(
			"maxToolResultChars: 1000\nmaxToolResultsTotalChars: 0\nmaxCompletionTokens: 256\n",
		), 0600))

		cfg, err := FromFile(path)
		require.NoError(t, err)

		assert.Equal(t, 1000, cfg.MaxToolResultChars)
		assert.Equal(t, 0, cfg.MaxToolResultsTotalChars)
		assert.Equal(t, 256, cfg.MaxCompletionTokens)
	})
}

func TestFromFileNotification(t *testing.T) {
	t.Run("sound and volume are unset by default", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(path, []byte("serverURL: http://localhost:8080/v1\n"), 0600))

		cfg, err := FromFile(path)
		require.NoError(t, err)

		assert.Equal(t, "", cfg.Notification.Sound, "an unset sound selects the built-in default")
		assert.Equal(t, 0.0, cfg.Notification.Volume, "an unset volume uses the level the sound was tuned at")
	})

	t.Run("sound and volume are read from the config", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(path, []byte("notification:\n  sound: soft-blip\n  volume: 0.4\n"), 0600))

		cfg, err := FromFile(path)
		require.NoError(t, err)

		assert.Equal(t, "soft-blip", cfg.Notification.Sound)
		assert.Equal(t, 0.4, cfg.Notification.Volume)
	})
}

func TestFromFileStatus(t *testing.T) {
	t.Run("enabled by default with empty time format when status is unset", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(path, []byte("serverURL: http://localhost:8080/v1\n"), 0600))

		cfg, err := FromFile(path)
		require.NoError(t, err)

		assert.True(t, cfg.Status.Enabled)
		assert.Equal(t, "", cfg.Status.TimeFormat)
	})

	t.Run("time format and disabling are read from the config", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(path, []byte(
			"status:\n  enabled: false\n  timeFormat: \"15:04 on Monday, 2 January 2006\"\n",
		), 0600))

		cfg, err := FromFile(path)
		require.NoError(t, err)

		assert.False(t, cfg.Status.Enabled)
		assert.Equal(t, "15:04 on Monday, 2 January 2006", cfg.Status.TimeFormat)
	})
}
