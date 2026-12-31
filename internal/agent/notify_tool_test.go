package agent

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/config"
	"github.com/heron-ai/heron-engine/internal/transport/im/port"
	"github.com/heron-ai/heron-engine/internal/transport/im/registry"
	"github.com/heron-ai/heron-engine/pkg/types"
)

var registerIMPlatformsOnce sync.Once

// The registry is populated by cmd/server's plugin imports; the agent package
// tests do not link them, so ValidateIMSettings would see an empty platform
// list. Register the two platform names here; the constructors are never
// called because the tool only needs the names for validation.
func registerIMPlatformsForTest() {
	registerIMPlatformsOnce.Do(func() {
		registry.Register("feishu", func(types.IMConfig) (port.Platform, error) { return nil, nil })
		registry.Register("wecom", func(types.IMConfig) (port.Platform, error) { return nil, nil })
	})
}

// notifyToolFixture writes settings.json under a fresh workspace root and
// returns a tool over a store rooted at its .agents directory, plus the root.
func notifyToolFixture(t *testing.T, settings string) (*NotifyTool, string) {
	t.Helper()
	registerIMPlatformsForTest()
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, ".agents"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, ".agents", "settings.json"), []byte(settings), 0o644))
	config.InvalidateSettingsCache()
	t.Cleanup(config.InvalidateSettingsCache)
	store := types.NewDefinitionStore(&types.Definitions{}, filepath.Join(root, ".agents"), filepath.Join(root, ".agents", "flows", "default.yml"))
	return NewNotifyTool(store), root
}

const notifySettingsOneWecom = `{"im": [
	{"platform": "wecom", "credentials": {"bot_id": "b1", "bot_secret": "s1"}, "allow": ["chat-1"]}
]}`

func TestNotifyToolMetadataAndExecutionClass(t *testing.T) {
	tool := NewNotifyTool(nil)
	require.Equal(t, NotifyToolName, tool.Name())
	require.NotEmpty(t, tool.Description())
	require.False(t, tool.NeedsApproval())
	require.Equal(t, types.ToolSerial, tool.Execution().Class,
		"sending has an external side effect and must not run in parallel with other calls")
	params := tool.Parameters()
	for _, name := range []string{"platform", "to", "text", "chat_type", "instance"} {
		require.Contains(t, params, name)
	}
}

func TestNotifyToolArgumentErrors(t *testing.T) {
	tool, _ := notifyToolFixture(t, notifySettingsOneWecom)
	cases := []struct {
		name   string
		params map[string]any
		want   string
	}{
		{"missing platform", map[string]any{"to": "chat-1", "text": "hi"}, "platform is required"},
		{"missing to", map[string]any{"platform": "wecom", "text": "hi"}, "to is required"},
		{"missing text", map[string]any{"platform": "wecom", "to": "chat-1"}, "text is required"},
		{"blank text", map[string]any{"platform": "wecom", "to": "chat-1", "text": "   "}, "text is required"},
		{"bad chat_type", map[string]any{"platform": "wecom", "to": "chat-1", "text": "hi", "chat_type": "channel"}, "must be one of group or single"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := tool.Execute(context.Background(), tc.params)
			require.NoError(t, err)
			require.False(t, result.Success)
			require.Contains(t, result.Error, tc.want)
		})
	}
}

func TestNotifyToolRequiresImSection(t *testing.T) {
	tool, _ := notifyToolFixture(t, `{"logging": {"level": "info"}}`)
	result, err := tool.Execute(context.Background(), map[string]any{"platform": "wecom", "to": "chat-1", "text": "hi"})
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, "no im section")
}

func TestNotifyToolValidatesImSettings(t *testing.T) {
	tool, _ := notifyToolFixture(t, `{"im": [
		{"platform": "slack", "credentials": {"token": "x"}, "allow": ["c1"]}
	]}`)
	result, err := tool.Execute(context.Background(), map[string]any{"platform": "slack", "to": "c1", "text": "hi"})
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, "unknown platform")
	require.NotContains(t, result.Error, "x\"", "credentials must not be echoed")
}

func TestNotifyToolUnknownConfiguredPlatform(t *testing.T) {
	tool, _ := notifyToolFixture(t, notifySettingsOneWecom)
	result, err := tool.Execute(context.Background(), map[string]any{"platform": "feishu", "to": "chat-1", "text": "hi"})
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, `no im entry for platform "feishu"`)
	require.Contains(t, result.Error, "wecom")
}

func TestNotifyToolRequiresInstanceForMultipleEntries(t *testing.T) {
	tool, _ := notifyToolFixture(t, `{"im": [
		{"platform": "wecom", "credentials": {"bot_id": "b1", "bot_secret": "s1"}, "allow": ["chat-1"]},
		{"platform": "wecom", "credentials": {"bot_id": "b2", "bot_secret": "s2"}, "allow": ["chat-2"]}
	]}`)
	result, err := tool.Execute(context.Background(), map[string]any{"platform": "wecom", "to": "chat-1", "text": "hi"})
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, "multiple wecom im entries")
	require.NotContains(t, result.Error, "s1")
	require.NotContains(t, result.Error, "s2")

	result, err = tool.Execute(context.Background(), map[string]any{"platform": "wecom", "instance": "wecom:nope", "to": "chat-1", "text": "hi"})
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, "no wecom instance")
}

// A target outside im[].allow is refused by notify.SendAt before any network
// request; the default sender is used here, so this exercises the real path.
func TestNotifyToolRejectsTargetOutsideAllow(t *testing.T) {
	tool, _ := notifyToolFixture(t, notifySettingsOneWecom)
	result, err := tool.Execute(context.Background(), map[string]any{"platform": "wecom", "to": "chat-2", "text": "hi"})
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, `target "chat-2" is not in im[0].allow`)
}

func TestNotifyToolSuccessReturnsRefJSON(t *testing.T) {
	tool, _ := notifyToolFixture(t, notifySettingsOneWecom)
	var got struct {
		cfg      types.IMConfig
		index    int
		chatID   string
		chatType string
		text     string
	}
	tool.send = func(_ context.Context, cfg types.IMConfig, index int, chatID, chatType, text string) (port.MessageRef, error) {
		got.cfg, got.index, got.chatID, got.chatType, got.text = cfg, index, chatID, chatType, text
		return port.MessageRef{Instance: cfg.InstanceID(), ChatID: chatID, MessageID: "om_123"}, nil
	}
	result, err := tool.Execute(context.Background(), map[string]any{"platform": "wecom", "to": "chat-1", "text": " hello "})
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Equal(t, 0, got.index)
	require.Equal(t, "chat-1", got.chatID)
	require.Equal(t, "group", got.chatType, "chat_type defaults to group")
	require.Equal(t, "hello", got.text)
	require.Contains(t, result.Content, `"instance"`)
	require.Contains(t, result.Content, `"chat":"chat-1"`)
	require.Contains(t, result.Content, `"message_id":"om_123"`)
}

// wecom proactive sends have no MessageID; the output must not invent one.
func TestNotifyToolOmitsEmptyMessageID(t *testing.T) {
	tool, _ := notifyToolFixture(t, notifySettingsOneWecom)
	tool.send = func(_ context.Context, _ types.IMConfig, _ int, chatID, _, _ string) (port.MessageRef, error) {
		return port.MessageRef{Instance: "wecom:abc", ChatID: chatID}, nil
	}
	result, err := tool.Execute(context.Background(), map[string]any{"platform": "wecom", "to": "chat-1", "text": "hi", "chat_type": "single"})
	require.NoError(t, err)
	require.True(t, result.Success)
	require.NotContains(t, result.Content, "message_id")
	require.Contains(t, result.Content, `"instance":"wecom:abc"`)
}

func TestNotifyToolSendErrorSurfacesWithoutSecrets(t *testing.T) {
	tool, _ := notifyToolFixture(t, notifySettingsOneWecom)
	tool.send = func(context.Context, types.IMConfig, int, string, string, string) (port.MessageRef, error) {
		return port.MessageRef{}, assert.AnError
	}
	result, err := tool.Execute(context.Background(), map[string]any{"platform": "wecom", "to": "chat-1", "text": "hi"})
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, assert.AnError.Error())
}

func TestNotifyToolNilStore(t *testing.T) {
	tool := NewNotifyTool(nil)
	result, err := tool.Execute(context.Background(), map[string]any{"platform": "wecom", "to": "chat-1", "text": "hi"})
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, "not configured")
}

// The schema guard: builtinSchemas is a hand-written copy of Parameters(), and
// a missing entry makes the tool invisible to the model with no other symptom.
func TestBuildToolSchemasIncludesNotify(t *testing.T) {
	loop := &TurnLoop{}
	schemas := loop.buildToolSchemas(types.AgentConfig{
		Tools: types.ToolConfig{Builtin: []string{NotifyToolName}},
	})
	require.Len(t, schemas, 1)
	schema := schemas[0]
	require.Equal(t, NotifyToolName, schema.Name)

	platform, ok := schema.Properties["platform"]
	require.True(t, ok)
	assert.Equal(t, []string{"feishu", "wecom"}, platform.Enum)
	assert.Contains(t, schema.Required, "platform")
	assert.Contains(t, schema.Required, "to")
	assert.Contains(t, schema.Required, "text")

	chatType, ok := schema.Properties["chat_type"]
	require.True(t, ok)
	assert.Equal(t, []string{"group", "single"}, chatType.Enum)

	require.Contains(t, schema.Properties, "instance")

	tool := NewNotifyTool(types.NewDefinitionStore(&types.Definitions{}, "", ""))
	require.Equal(t, tool.Description(), schema.Description, "builtinSchemas must mirror the tool description verbatim")

	params := tool.Parameters()
	require.Len(t, schema.Properties, len(params))
	for name, raw := range params {
		declared, ok := raw.(map[string]any)
		require.True(t, ok)
		property, ok := schema.Properties[name]
		require.True(t, ok, "parameter %q is missing from builtinSchemas", name)
		if want, _ := declared["type"].(string); want != "" {
			assert.Equal(t, want, property.Type, "type mismatch for %q", name)
		}
		if want, _ := declared["description"].(string); want != "" {
			assert.Equal(t, want, property.Description, "description mismatch for %q", name)
		}
		if want, ok := declared["enum"].([]string); ok {
			assert.Equal(t, want, property.Enum, "enum mismatch for %q", name)
		}
		if required, _ := declared["required"].(bool); required {
			assert.Contains(t, schema.Required, name, "parameter %q is required by the tool", name)
		}
	}

	// An agent that does not declare Notify must not be offered it.
	undeclared := loop.buildToolSchemas(types.AgentConfig{
		Tools: types.ToolConfig{Builtin: []string{"Read"}},
	})
	for _, s := range undeclared {
		assert.NotEqual(t, NotifyToolName, s.Name)
	}
}

// Notify stays opt-in through tools.builtin: an agent that did not declare it
// gets the call rejected by the existing allowlist, not executed.
func TestTurnLoopRejectsUndeclaredNotifyCall(t *testing.T) {
	model := &mockModelProvider{
		responses: []types.ChatResponse{
			{
				Text: "try notify",
				ToolCalls: []types.ToolCall{{
					ID:        "call-1",
					Name:      NotifyToolName,
					Arguments: map[string]any{"platform": "wecom", "to": "chat-1", "text": "hi"},
				}},
			},
			{Text: "done"},
		},
	}
	toolExec := &recordingToolExecutor{}
	loop := NewTurnLoop(
		model,
		toolExec,
		NewGuardrailChecker(nil, nil),
		NewRouteParser(),
		NewHITLGate(time.Minute),
		NewHookExecutor(),
		&mockPromptRenderer{messages: []types.Message{{Role: "user", Content: "hello"}}},
	)

	_, err := loop.Run(context.Background(), types.AgentConfig{
		Name:  "test-agent",
		Tools: types.ToolConfig{Builtin: []string{"Read"}},
		Loop:  types.LoopConfig{MaxRounds: 2},
	}, types.AgentRequest{ContextBlocks: []types.ContextBlock{{Kind: "input", Text: "hello"}}})
	require.NoError(t, err)
	require.Empty(t, toolExec.names, "Notify must not execute when tools.builtin does not declare it")
}
