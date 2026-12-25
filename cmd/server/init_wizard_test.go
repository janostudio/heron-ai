package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestInitWizardDefaultsToCurrentDirectoryAndWritesModel(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)

	answers := strings.Join([]string{
		"",            // 目录：回车用当前目录
		"y",           // 配置模型
		"1",           // openai_chat
		"",            // base_url 用默认
		"gpt-4o-mini", // 模型名
		"",            // api_key 引用环境变量
	}, "\n") + "\n"

	var out bytes.Buffer
	require.NoError(t, runInitWizard(nil, strings.NewReader(answers), &out))

	for _, rel := range []string{
		".agents/flows/default.yml",
		helpTeamPath,
		helpAgentPath,
		knowledgeIndexPath,
		defaultSettingsPath,
		".agents/models.json",
	} {
		require.FileExists(t, filepath.Join(root, rel), rel)
	}

	info, err := os.Stat(filepath.Join(root, ".agents/models.json"))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm(), "a models.json with a key must not be world-readable")

	raw, err := os.ReadFile(filepath.Join(root, ".agents/models.json"))
	require.NoError(t, err)
	var doc initModelDocument
	require.NoError(t, json.Unmarshal(raw, &doc))
	require.Equal(t, "gpt-4o-mini", doc.Model)
	require.Len(t, doc.Models, 1)
	entry := doc.Models[0]
	require.Equal(t, "gpt-4o-mini", entry.Name)
	require.Equal(t, "openai_chat", entry.Protocol)
	require.Equal(t, "https://api.openai.com/v1", entry.BaseURL)
	require.Equal(t, "${OPENAI_API_KEY}", entry.APIKey)
	require.True(t, entry.Stream, "兼容网关常拒绝非流式请求，openai_chat 默认要打开 stream")

	text := out.String()
	require.Contains(t, text, "created  .agents/models.json")
	require.NotContains(t, text, "check-config")
	require.Contains(t, text, "heron                              打开交互界面（TUI）")
	require.Contains(t, text, "heron --prompt")
	require.Contains(t, text, "heron --session")
	require.Contains(t, text, "heron --serve --port 9000")
	require.Contains(t, text, "heron --serve --host 0.0.0.0 --auth-token")
	require.Contains(t, text, "heron --serve --im all")
}

func TestInitWizardCustomDirectoryAnthropicAndKey(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	target := filepath.Join(cwd, "my-agent")

	answers := strings.Join([]string{
		target,              // 目录
		"y",                 // 配置模型
		"2",                 // anthropic_messages
		"",                  // base_url 用默认
		"claude-sonnet-4-5", // 模型名
		"sk-test-key",       // api_key 直接写入
	}, "\n") + "\n"

	var out bytes.Buffer
	require.NoError(t, runInitWizard(nil, strings.NewReader(answers), &out))

	require.FileExists(t, filepath.Join(target, ".agents/flows/default.yml"))
	raw, err := os.ReadFile(filepath.Join(target, ".agents/models.json"))
	require.NoError(t, err)
	var doc initModelDocument
	require.NoError(t, json.Unmarshal(raw, &doc))
	require.Equal(t, "anthropic_messages", doc.Models[0].Protocol)
	require.Equal(t, "https://api.anthropic.com/v1", doc.Models[0].BaseURL)
	require.Equal(t, "sk-test-key", doc.Models[0].APIKey)
	require.False(t, doc.Models[0].Stream)
	require.Contains(t, out.String(), "请勿提交到版本库")
}

func TestInitWizardCanSkipModelConfiguration(t *testing.T) {
	root := t.TempDir()
	var out bytes.Buffer
	require.NoError(t, runInitWizard([]string{root}, strings.NewReader("n\n"), &out))

	require.FileExists(t, filepath.Join(root, ".agents/flows/default.yml"))
	require.NoFileExists(t, filepath.Join(root, ".agents/models.json"))
	text := out.String()
	require.Contains(t, text, "跳过模型配置")
	require.Contains(t, text, "heron --serve")
}

func TestInitWizardKeepsExistingModelsJSONWithoutAsking(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, ".agents"), 0o755))
	modelsPath := filepath.Join(root, ".agents/models.json")
	require.NoError(t, os.WriteFile(modelsPath, []byte(`{"model":"mine","models":[]}`), 0o600))

	var out bytes.Buffer
	require.NoError(t, runInitWizard([]string{root}, strings.NewReader(""), &out))

	raw, err := os.ReadFile(modelsPath)
	require.NoError(t, err)
	require.Equal(t, `{"model":"mine","models":[]}`, string(raw))
	require.Contains(t, out.String(), "kept     .agents/models.json")
	require.Contains(t, out.String(), "heron --serve")
	require.NotContains(t, out.String(), "check-config")
}

func TestInitWizardRejectsDirectoryThatIsAFile(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "not-a-dir")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o644))

	var out bytes.Buffer
	err := runInitWizard([]string{file}, strings.NewReader(""), &out)
	require.Error(t, err)
	require.Contains(t, err.Error(), "不是目录")
}

func TestInitWizardRequiresModelName(t *testing.T) {
	root := t.TempDir()
	answers := strings.Join([]string{
		"y",  // 配置模型
		"1",  // openai_chat
		"",   // base_url
		"",   // 空模型名：必须重问
		"m1", // 模型名
		"",   // api_key
	}, "\n") + "\n"

	var out bytes.Buffer
	require.NoError(t, runInitWizard([]string{root}, strings.NewReader(answers), &out))
	require.Contains(t, out.String(), "模型名不能为空")
	raw, err := os.ReadFile(filepath.Join(root, ".agents/models.json"))
	require.NoError(t, err)
	var doc initModelDocument
	require.NoError(t, json.Unmarshal(raw, &doc))
	require.Equal(t, "m1", doc.Model)
}

func TestInitNonInteractiveAcceptsYesFlag(t *testing.T) {
	root := t.TempDir()
	var out bytes.Buffer
	require.NoError(t, runInit([]string{"--yes", root}, &out))
	require.FileExists(t, filepath.Join(root, ".agents/flows/default.yml"))
	require.Contains(t, out.String(), "created  .agents/flows/default.yml")
	require.NotContains(t, out.String(), "check-config")
	require.Contains(t, out.String(), "heron --serve")
	require.Contains(t, out.String(), "heron --prompt")
}
