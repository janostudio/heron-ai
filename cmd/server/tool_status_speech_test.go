package main

import (
	"io"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// captureSpeechOutput runs one printer and returns what it wrote.
//
// The --check-config line is the documented answer to "why can the agent not
// speak", so its three states are asserted rather than trusted.
func captureSpeechOutput(t *testing.T, run func()) string {
	t.Helper()
	original := os.Stdout
	reader, writer, err := os.Pipe()
	require.NoError(t, err)
	os.Stdout = writer

	done := make(chan string, 1)
	go func() {
		raw, _ := io.ReadAll(reader)
		done <- string(raw)
	}()

	run()

	require.NoError(t, writer.Close())
	os.Stdout = original
	return <-done
}

func TestPrintSpeechToolStates(t *testing.T) {
	// Off: no line at all, and that absence is the "not enabled" state.
	require.Equal(t, "", captureSpeechOutput(t, func() {
		printSpeechTool(types.SpeechToolConfig{})
	}))

	// On without an endpoint.
	output := captureSpeechOutput(t, func() {
		printSpeechTool(types.SpeechToolConfig{Enabled: true})
	})
	require.Contains(t, output, "base_url is empty")

	// On without a model: it has no default, so this is the common mistake.
	output = captureSpeechOutput(t, func() {
		printSpeechTool(types.SpeechToolConfig{Enabled: true, BaseURL: "https://api.example.com/v1"})
	})
	require.Contains(t, output, "model is empty")

	// Ready.
	output = captureSpeechOutput(t, func() {
		printSpeechTool(types.SpeechToolConfig{
			Enabled: true, Provider: "openai", BaseURL: "https://api.example.com/v1",
			Model: "tts-test", Voice: "alloy",
		})
	})
	require.Contains(t, output, "enabled")
	require.Contains(t, output, "tts-test")
	require.False(t, strings.Contains(output, "note"), "no note when nothing is ignored")

	// A setting the provider cannot honour is called out rather than dropped.
	output = captureSpeechOutput(t, func() {
		printSpeechTool(types.SpeechToolConfig{
			Enabled: true, Provider: "elevenlabs", BaseURL: "https://api.example.com/v1",
			Model: "eleven_v4", Voice: "voice-id", Speed: 1.2,
		})
	})
	require.Contains(t, output, "note")
	require.Contains(t, output, "speed")
}
