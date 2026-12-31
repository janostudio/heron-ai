package main

import (
	"bytes"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// cronWorkspace creates a starter workspace (only heron init preset: no
// models.json, no API key) and chdirs into it; `heron cron` never builds a
// provider.
func cronWorkspace(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	require.NoError(t, runInit([]string{root}, io.Discard))
	t.Chdir(root)
	return root
}

type cronListRow struct {
	ID      string `json:"id"`
	Expr    string `json:"expr"`
	TZ      string `json:"tz"`
	Team    string `json:"team"`
	Prompt  string `json:"prompt"`
	Enabled bool   `json:"enabled"`
}

func cronLsJSON(t *testing.T) []cronListRow {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := runCron([]string{"ls", "--json"}, &stdout, &stderr)
	require.Equal(t, 0, code, "stderr: %s", stderr.String())
	var rows []cronListRow
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &rows), "output must be a JSON array: %s", stdout.String())
	return rows
}

func TestCronAddLsRmRoundTrip(t *testing.T) {
	root := cronWorkspace(t)

	var stdout, stderr bytes.Buffer
	code := runCron([]string{"add", "--id", "daily-report", "--expr", "0 0 9 * * *", "--prompt", "write the report", "--tz", "Asia/Shanghai"}, &stdout, &stderr)
	require.Equal(t, 0, code, "stderr: %s", stderr.String())
	require.Contains(t, stdout.String(), "daily-report")
	require.FileExists(t, filepath.Join(root, ".agents", "crons", "daily-report.yml"))

	rows := cronLsJSON(t)
	require.Len(t, rows, 1)
	require.Equal(t, "daily-report", rows[0].ID)
	require.Equal(t, "0 0 9 * * *", rows[0].Expr)
	require.Equal(t, "Asia/Shanghai", rows[0].TZ)
	require.Equal(t, "write the report", rows[0].Prompt)
	require.True(t, rows[0].Enabled)

	// Duplicate id is refused with a non-zero exit.
	stdout.Reset()
	stderr.Reset()
	code = runCron([]string{"add", "--id", "daily-report", "--expr", "0 0 9 * * *", "--prompt", "again"}, &stdout, &stderr)
	require.Equal(t, 1, code)
	require.Contains(t, stderr.String(), "already exists")

	// Human-readable ls is non-empty and mentions the id.
	stdout.Reset()
	stderr.Reset()
	code = runCron([]string{"ls"}, &stdout, &stderr)
	require.Equal(t, 0, code, "stderr: %s", stderr.String())
	require.Contains(t, stdout.String(), "daily-report")
	require.Contains(t, stdout.String(), "expr=0 0 9 * * *")

	// rm removes the file and ls no longer reports it.
	stdout.Reset()
	stderr.Reset()
	code = runCron([]string{"rm", "daily-report"}, &stdout, &stderr)
	require.Equal(t, 0, code, "stderr: %s", stderr.String())
	require.NoFileExists(t, filepath.Join(root, ".agents", "crons", "daily-report.yml"))
	require.Empty(t, cronLsJSON(t))
}

func TestCronAddDisabledFlag(t *testing.T) {
	cronWorkspace(t)
	var stdout, stderr bytes.Buffer
	code := runCron([]string{"add", "--id", "off-one", "--expr", "0 0 9 * * *", "--prompt", "hi", "--disabled"}, &stdout, &stderr)
	require.Equal(t, 0, code, "stderr: %s", stderr.String())
	rows := cronLsJSON(t)
	require.Len(t, rows, 1)
	require.False(t, rows[0].Enabled)
}

func TestCronAddRejectsInvalidExprAndLeavesNoFile(t *testing.T) {
	root := cronWorkspace(t)
	var stdout, stderr bytes.Buffer
	code := runCron([]string{"add", "--id", "bad-expr", "--expr", "not a cron", "--prompt", "hi"}, &stdout, &stderr)
	require.Equal(t, 1, code)
	require.NotEmpty(t, stderr.String())
	require.NoFileExists(t, filepath.Join(root, ".agents", "crons", "bad-expr.yml"))
}

func TestCronAddRequiresFlags(t *testing.T) {
	cronWorkspace(t)
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"missing id", []string{"add", "--expr", "0 0 9 * * *", "--prompt", "hi"}, "--id is required"},
		{"missing expr", []string{"add", "--id", "x", "--prompt", "hi"}, "--expr is required"},
		{"missing prompt", []string{"add", "--id", "x", "--expr", "0 0 9 * * *"}, "--prompt is required"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			require.Equal(t, 1, runCron(tc.args, &stdout, &stderr))
			require.Contains(t, stderr.String(), tc.want)
		})
	}
}

func TestCronRmMissingIDAndUnknown(t *testing.T) {
	cronWorkspace(t)
	var stdout, stderr bytes.Buffer
	require.Equal(t, 2, runCron([]string{"rm"}, &stdout, &stderr))
	require.Contains(t, stderr.String(), "Usage:")

	stdout.Reset()
	stderr.Reset()
	require.Equal(t, 1, runCron([]string{"rm", "no-such-cron"}, &stdout, &stderr))
	require.Contains(t, stderr.String(), "does not exist")
}

func TestCronLsEmptyWorkspaceIsEmptyJSONArray(t *testing.T) {
	cronWorkspace(t)
	var stdout, stderr bytes.Buffer
	code := runCron([]string{"ls", "--json"}, &stdout, &stderr)
	require.Equal(t, 0, code, "stderr: %s", stderr.String())
	require.Equal(t, "[]", strings.TrimSpace(stdout.String()))
}

func TestCronLsRequiresFlowConfig(t *testing.T) {
	t.Chdir(t.TempDir())
	var stdout, stderr bytes.Buffer
	code := runCron([]string{"ls", "--json"}, &stdout, &stderr)
	require.Equal(t, 1, code)
	require.Contains(t, stderr.String(), "heron init")
}

func TestCronCLIUsageErrors(t *testing.T) {
	var stdout, stderr bytes.Buffer
	require.Equal(t, 2, runCron(nil, &stdout, &stderr))
	require.Contains(t, stderr.String(), "Usage:")

	stdout.Reset()
	stderr.Reset()
	require.Equal(t, 2, runCron([]string{"bogus"}, &stdout, &stderr))
	require.Contains(t, stderr.String(), "Unknown cron subcommand")
	require.Contains(t, stderr.String(), "Usage:")
}
