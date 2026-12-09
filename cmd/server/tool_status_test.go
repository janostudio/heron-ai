package main

import (
	"io"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// captureOutput runs one printer and returns what it wrote. The --check-config
// lines are the documented answer to "why is this tool not there", so they are
// worth asserting rather than leaving to a reader's memory.
func captureOutput(t *testing.T, run func()) string {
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

func TestPrintJudgeToolStates(t *testing.T) {
	capabilities := []types.CapabilityModel{
		{Name: "jev-1", Type: "decision", BaseURL: "https://api.example.com/systemone/v1"},
		{Name: "chat-1", Type: "chat", BaseURL: "https://api.example.com/v1"},
	}

	// Off: no line at all. Its absence is the "not enabled" state.
	require.Equal(t, "", captureOutput(t, func() {
		printJudgeTool(types.JudgeToolConfig{}, capabilities)
	}))

	// On but the catalog has no decision model: say so instead of staying silent.
	output := captureOutput(t, func() {
		printJudgeTool(types.JudgeToolConfig{Enabled: true}, []types.CapabilityModel{
			{Name: "chat-1", Type: "chat", BaseURL: "https://api.example.com/v1"},
		})
	})
	require.Contains(t, output, "disabled")
	require.Contains(t, output, "no decision model")

	// Ready.
	output = captureOutput(t, func() {
		printJudgeTool(types.JudgeToolConfig{Enabled: true}, capabilities)
	})
	require.Contains(t, output, "enabled")
	require.Contains(t, output, "jev-1")

	// A named model that is not in the catalog is not silently replaced by the
	// first one: the operator asked for a specific model.
	output = captureOutput(t, func() {
		printJudgeTool(types.JudgeToolConfig{Enabled: true, Model: "missing"}, capabilities)
	})
	require.Contains(t, output, "disabled")
}

func TestPrintImageToolStates(t *testing.T) {
	capabilities := []types.CapabilityModel{
		{Name: "img-1", Type: "image", BaseURL: "https://api.example.com/v1"},
	}

	require.Equal(t, "", captureOutput(t, func() {
		printImageTool(types.ImageToolConfig{}, capabilities)
	}))

	output := captureOutput(t, func() {
		printImageTool(types.ImageToolConfig{Enabled: true}, nil)
	})
	require.Contains(t, output, "disabled")

	output = captureOutput(t, func() {
		printImageTool(types.ImageToolConfig{Enabled: true}, capabilities)
	})
	require.Contains(t, output, "enabled")
	require.Contains(t, output, "img-1")
}
