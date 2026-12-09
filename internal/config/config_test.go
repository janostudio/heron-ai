package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// writeSettings puts a settings.json where the loader looks.
//
// Each case gets its own directory: settings are cached per base directory for
// the life of the process, so rewriting the file in place would keep returning
// the first read.
func writeSpeechSettings(t *testing.T, content string) string {
	t.Helper()
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, ".agents"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, ".agents", "settings.json"), []byte(content), 0o644))
	return root
}

// TestLoadSpeechToolSettingsDefaults: these defaults are what --check-config
// reports, so they are part of the contract rather than an implementation detail.
func TestLoadSpeechToolSettingsDefaults(t *testing.T) {
	root := writeSpeechSettings(t, `{"tools": {"speech": {"enabled": true, "api_key": "${SOME_KEY}"}}}`)

	openai := NewConfigLoader(root).LoadSpeechToolSettings()
	require.True(t, openai.Enabled)
	require.Equal(t, "openai", openai.Provider, "the de facto shape is the default")
	require.Equal(t, "https://api.openai.com/v1", openai.BaseURL)
	require.Equal(t, "alloy", openai.Voice)
	require.Equal(t, "mp3", openai.Format)
	require.Equal(t, 60000, openai.TimeoutMS)
	require.Empty(t, openai.Model, "no model default: provider names differ per gateway")

	// ElevenLabs keeps its own endpoint and its own recommended model.
	elevenRoot := writeSpeechSettings(t, `{"tools": {"speech": {"enabled": true, "provider": "ElevenLabs"}}}`)
	eleven := NewConfigLoader(elevenRoot).LoadSpeechToolSettings()
	require.Equal(t, "elevenlabs", eleven.Provider, "provider names are normalised")
	require.Equal(t, "https://api.elevenlabs.io/v1", eleven.BaseURL)
	require.Equal(t, "eleven_v4", eleven.Model)
}

// TestLoadSpeechToolSettingsIsOffByDefault: an absent section must not register a
// tool that would call nothing.
func TestLoadSpeechToolSettingsIsOffByDefault(t *testing.T) {
	config := NewConfigLoader(writeSpeechSettings(t, `{}`)).LoadSpeechToolSettings()
	require.False(t, config.Enabled)
	require.Empty(t, config.BaseURL, "no defaults are filled for a section that is off")
}
