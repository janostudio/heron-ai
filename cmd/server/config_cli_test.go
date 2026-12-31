package main

import (
	"bytes"
	"encoding/json"
	"io"
	"testing"

	"github.com/stretchr/testify/require"
)

// configShowWorkspace creates a starter workspace (no models.json, no API
// key) and chdirs into it, which is all `heron config show` needs: it never
// builds a provider.
func configShowWorkspace(t *testing.T) {
	t.Helper()
	root := t.TempDir()
	require.NoError(t, runInit([]string{root}, io.Discard))
	t.Chdir(root)
}

func TestConfigShowSections(t *testing.T) {
	configShowWorkspace(t)
	cases := []struct {
		section string
		wantKey string
	}{
		{"flow", "flow"},
		{"teams", "teams"},
		{"agents", "agents"},
		{"models", "models"},
		{"all", "flow"},
	}
	for _, tc := range cases {
		t.Run(tc.section, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := runConfig([]string{"show", "--section", tc.section}, &stdout, &stderr)
			require.Equal(t, 0, code, "stderr: %s", stderr.String())

			var parsed map[string]any
			require.NoError(t, json.Unmarshal(stdout.Bytes(), &parsed), "output must be JSON: %s", stdout.String())
			require.Contains(t, parsed, tc.wantKey)
			if tc.section == "all" {
				for _, key := range []string{"flow", "teams", "agents", "models"} {
					require.Contains(t, parsed, key)
				}
			}
		})
	}
}

func TestConfigShowDefaultsToFlowSection(t *testing.T) {
	configShowWorkspace(t)
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, runConfig([]string{"show"}, &stdout, &stderr))
	var parsed map[string]any
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &parsed))
	require.Contains(t, parsed, "flow")
	require.NotContains(t, parsed, "agents")
}

func TestConfigShowNamePassthrough(t *testing.T) {
	configShowWorkspace(t)
	var stdout, stderr bytes.Buffer
	code := runConfig([]string{"show", "--section", "teams", "--name", "no-such-team"}, &stdout, &stderr)
	require.Equal(t, 0, code, "stderr: %s", stderr.String())
	var parsed struct {
		Teams []any `json:"teams"`
	}
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &parsed))
	require.Empty(t, parsed.Teams, "a name that matches no team must yield an empty list, same as the Config tool")
}

func TestConfigShowRejectsUnknownSection(t *testing.T) {
	configShowWorkspace(t)
	var stdout, stderr bytes.Buffer
	code := runConfig([]string{"show", "--section", "bogus"}, &stdout, &stderr)
	require.Equal(t, 1, code)
	require.Contains(t, stderr.String(), `unknown section "bogus"`)
	for _, option := range []string{"flow", "teams", "agents", "models", "all"} {
		require.Contains(t, stderr.String(), option)
	}
}

func TestConfigShowRequiresFlowConfig(t *testing.T) {
	t.Chdir(t.TempDir())
	var stdout, stderr bytes.Buffer
	code := runConfig([]string{"show"}, &stdout, &stderr)
	require.Equal(t, 1, code)
	require.Contains(t, stderr.String(), "heron init")
}

func TestConfigCLIUsageErrors(t *testing.T) {
	var stdout, stderr bytes.Buffer
	require.Equal(t, 2, runConfig(nil, &stdout, &stderr))
	require.Contains(t, stderr.String(), "Usage: heron config show")

	stdout.Reset()
	stderr.Reset()
	require.Equal(t, 2, runConfig([]string{"bogus"}, &stdout, &stderr))
	require.Contains(t, stderr.String(), "Unknown config subcommand")
	require.Contains(t, stderr.String(), "Usage: heron config show")
}
