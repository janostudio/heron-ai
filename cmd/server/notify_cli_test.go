package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/config"
)

func writeNotifySettings(t *testing.T, content string) {
	t.Helper()
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, ".agents"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, ".agents", "settings.json"), []byte(content), 0o644))
	t.Chdir(root)
	config.InvalidateSettingsCache()
	t.Cleanup(config.InvalidateSettingsCache)
}

func TestRunNotifyRequiresImSection(t *testing.T) {
	writeNotifySettings(t, `{"logging": {"level": "info"}}`)
	var stdout, stderr bytes.Buffer
	err := runNotify([]string{"send", "--platform", "wecom", "--to", "chat-1", "--text", "hi"}, strings.NewReader(""), &stdout, &stderr)
	require.Error(t, err)
	require.Contains(t, err.Error(), "no im section")
}

func TestRunNotifyArgumentErrors(t *testing.T) {
	writeNotifySettings(t, `{"im": [
		{"platform": "wecom", "credentials": {"bot_id": "b1", "bot_secret": "s1"}, "allow": ["chat-1"]}
	]}`)
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"missing platform", []string{"send", "--to", "chat-1", "--text", "hi"}, "--platform is required"},
		{"missing to", []string{"send", "--platform", "wecom", "--text", "hi"}, "--to is required"},
		{"text and stdin", []string{"send", "--platform", "wecom", "--to", "chat-1", "--text", "hi", "--stdin"}, "mutually exclusive"},
		{"neither text nor stdin", []string{"send", "--platform", "wecom", "--to", "chat-1"}, "one of --text or --stdin"},
		{"unknown subcommand", []string{"bogus"}, "unknown notify subcommand"},
		{"empty subcommand", nil, "missing subcommand"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			err := runNotify(tc.args, strings.NewReader(""), &stdout, &stderr)
			require.Error(t, err)
			require.Contains(t, err.Error(), tc.want)
		})
	}
}

func TestRunNotifyRejectsTargetOutsideAllow(t *testing.T) {
	writeNotifySettings(t, `{"im": [
		{"platform": "wecom", "credentials": {"bot_id": "b1", "bot_secret": "s1"}, "allow": ["chat-1"]}
	]}`)
	var stdout, stderr bytes.Buffer
	err := runNotify([]string{"send", "--platform", "wecom", "--to", "chat-2", "--text", "hi"}, strings.NewReader(""), &stdout, &stderr)
	require.Error(t, err)
	require.Contains(t, err.Error(), `target "chat-2" is not in im[0].allow`)
	require.NotContains(t, err.Error(), "s1", "error must not echo credentials")
}

func TestRunNotifyRequiresInstanceForMultipleEntries(t *testing.T) {
	writeNotifySettings(t, `{"im": [
		{"platform": "wecom", "credentials": {"bot_id": "b1", "bot_secret": "s1"}, "allow": ["chat-1"]},
		{"platform": "wecom", "credentials": {"bot_id": "b2", "bot_secret": "s2"}, "allow": ["chat-2"]}
	]}`)
	var stdout, stderr bytes.Buffer
	err := runNotify([]string{"send", "--platform", "wecom", "--to", "chat-1", "--text", "hi"}, strings.NewReader(""), &stdout, &stderr)
	require.Error(t, err)
	require.Contains(t, err.Error(), "multiple wecom im entries")
	require.NotContains(t, err.Error(), "s1")
	require.NotContains(t, err.Error(), "s2")

	stdout.Reset()
	stderr.Reset()
	err = runNotify([]string{"send", "--platform", "wecom", "--instance", "wecom:nope", "--to", "chat-1", "--text", "hi"}, strings.NewReader(""), &stdout, &stderr)
	require.Error(t, err)
	require.Contains(t, err.Error(), "no wecom instance")
}

func TestRunNotifyRejectsUnknownPlatform(t *testing.T) {
	writeNotifySettings(t, `{"im": [
		{"platform": "wecom", "credentials": {"bot_id": "b1", "bot_secret": "s1"}, "allow": ["chat-1"]}
	]}`)
	var stdout, stderr bytes.Buffer
	err := runNotify([]string{"send", "--platform", "slack", "--to", "chat-1", "--text", "hi"}, strings.NewReader(""), &stdout, &stderr)
	require.Error(t, err)
	require.Contains(t, err.Error(), `no im entry for platform "slack"`)
}

func TestRunNotifyReadsStdin(t *testing.T) {
	writeNotifySettings(t, `{"im": [
		{"platform": "wecom", "credentials": {"bot_id": "b1", "bot_secret": "s1"}, "allow": ["chat-1"]}
	]}`)
	// stdin 内容为空时在校验配置前就报错，说明正文来自 stdin 而不是 --text。
	var stdout, stderr bytes.Buffer
	err := runNotify([]string{"send", "--platform", "wecom", "--to", "chat-1", "--stdin"}, strings.NewReader("   \n"), &stdout, &stderr)
	require.Error(t, err)
	require.Contains(t, err.Error(), "message text is empty")
}

func TestRunNotifyRejectsOversizedStdin(t *testing.T) {
	writeNotifySettings(t, `{"im": [
		{"platform": "wecom", "credentials": {"bot_id": "b1", "bot_secret": "s1"}, "allow": ["chat-1"]}
	]}`)
	var stdout, stderr bytes.Buffer
	oversized := strings.Repeat("x", 150*1024+1)
	err := runNotify([]string{"send", "--platform", "wecom", "--to", "chat-1", "--stdin"}, strings.NewReader(oversized), &stdout, &stderr)
	require.Error(t, err)
	require.Contains(t, err.Error(), "exceeds limit")
}

func TestRunNotifyHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := runNotify([]string{"--help"}, strings.NewReader(""), &stdout, &stderr)
	require.NoError(t, err)
	require.Contains(t, stdout.String(), "heron notify send")
	require.Contains(t, stdout.String(), "--im")
}
