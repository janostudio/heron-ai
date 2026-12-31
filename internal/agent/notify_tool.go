package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/heron-ai/heron-engine/internal/config"
	"github.com/heron-ai/heron-engine/internal/transport/im/notify"
	"github.com/heron-ai/heron-engine/internal/transport/im/port"
	"github.com/heron-ai/heron-engine/internal/transport/im/registry"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// NotifyToolName is the model-facing name of the outbound IM message tool.
const NotifyToolName = "Notify"

type notifyCandidate struct {
	cfg   types.IMConfig
	index int
}

// notifySender is the one-shot send path shared with `heron notify send`.
// It is a field rather than a direct call so tests can assert what was
// forwarded without touching the network.
type notifySender func(ctx context.Context, cfg types.IMConfig, index int, chatID, chatType, text string) (port.MessageRef, error)

// NotifyTool sends one IM message with the credentials in the workspace's
// settings.json im[] section. It reuses internal/transport/im/notify (the
// same path as the CLI) instead of holding an IM platform instance: the
// runtime owns no IM transport reference, and the model-facing caller has no
// long connection to reuse.
type NotifyTool struct {
	store *types.DefinitionStore
	send  notifySender
}

// NewNotifyTool builds the tool over the store whose config root holds
// settings.json.
func NewNotifyTool(store *types.DefinitionStore) *NotifyTool {
	return &NotifyTool{store: store, send: notify.SendAt}
}

func (t *NotifyTool) Name() string { return NotifyToolName }

func (t *NotifyTool) Description() string {
	return "Send one IM message now, using the credentials in .agents/settings.json im[] (the same entries heron --im uses; values support ${ENV}). " +
		"The target (to) must appear in that im[] entry's allow list, which is the outbound allowlist as well as the inbound one; " +
		"otherwise the call is refused before any network request. platform is feishu or wecom; chat_type defaults to group; " +
		"instance is only needed when several im[] entries share the platform. " +
		"Shares the sending implementation with `heron notify send`; unlike the CLI it runs inside this turn and returns " +
		"JSON with instance, chat and, when the platform returns one, message_id (wecom proactive sends have none). " +
		"Sharing a bot with a running `heron --im` process competes for the same long connection (wecom especially)."
}

// NeedsApproval is false: the outbound target is constrained by im[].allow
// (only chats the operator already authorized for this bot are reachable)
// and the tool is only visible when listed in tools.builtin, the same opt-in
// contract Define uses.
func (t *NotifyTool) NeedsApproval() bool { return false }

// Execution is serial: sending has an external side effect, so it must not
// run concurrently with other calls from the same model response.
func (t *NotifyTool) Execution() types.ToolExecutionSpec {
	return types.ToolExecutionSpec{Class: types.ToolSerial}
}

func (t *NotifyTool) Parameters() map[string]any {
	return map[string]any{
		"platform": map[string]any{
			"type":        "string",
			"enum":        []string{"feishu", "wecom"},
			"description": "IM platform: feishu or wecom. Credentials come from the matching .agents/settings.json im[] entry.",
			"required":    true,
		},
		"to": map[string]any{
			"type":        "string",
			"description": "Target chat/group id. Must appear in that im[] entry's allow list (allow is also the outbound allowlist).",
			"required":    true,
		},
		"text": map[string]any{
			"type":        "string",
			"description": "Message text to send. Must be non-empty.",
			"required":    true,
		},
		"chat_type": map[string]any{
			"type":        "string",
			"enum":        []string{"group", "single"},
			"description": "Chat type: group (default) or single. Any other value is a parameter error.",
		},
		"instance": map[string]any{
			"type":        "string",
			"description": "Optional instance id (IMConfig.InstanceID(), e.g. wecom:1a2b3c4d). Required when several im[] entries share the platform.",
		},
	}
}

func (t *NotifyTool) Execute(ctx context.Context, params map[string]any) (*types.ToolResult, error) {
	if t == nil || t.store == nil {
		return &types.ToolResult{Success: false, Error: "notify tool is not configured"}, nil
	}
	platform := strings.TrimSpace(stringParam(params, "platform"))
	if platform == "" {
		return &types.ToolResult{Success: false, Error: "platform is required"}, nil
	}
	to := strings.TrimSpace(stringParam(params, "to"))
	if to == "" {
		return &types.ToolResult{Success: false, Error: "to is required"}, nil
	}
	text := strings.TrimSpace(stringParam(params, "text"))
	if text == "" {
		return &types.ToolResult{Success: false, Error: "text is required"}, nil
	}
	chatType := strings.TrimSpace(stringParam(params, "chat_type"))
	if chatType == "" {
		chatType = "group"
	}
	if chatType != "group" && chatType != "single" {
		return &types.ToolResult{Success: false, Error: fmt.Sprintf("chat_type %q must be one of group or single", chatType)}, nil
	}
	instance := strings.TrimSpace(stringParam(params, "instance"))

	cfgs, err := config.NewConfigLoader(t.configBaseDir()).LoadIMSettings()
	if err != nil {
		return &types.ToolResult{Success: false, Error: err.Error()}, nil
	}
	if len(cfgs) == 0 {
		return &types.ToolResult{Success: false, Error: "no im section in .agents/settings.json; add an im[] entry with platform, credentials and allow"}, nil
	}
	if err := config.ValidateIMSettings(cfgs, registry.Known()); err != nil {
		return &types.ToolResult{Success: false, Error: err.Error()}, nil
	}

	var matches []notifyCandidate
	for i, cfg := range cfgs {
		if cfg.Platform == platform {
			matches = append(matches, notifyCandidate{cfg: cfg, index: i})
		}
	}
	if len(matches) == 0 {
		configured := make([]string, 0, len(cfgs))
		for _, cfg := range cfgs {
			configured = append(configured, cfg.Platform)
		}
		return &types.ToolResult{Success: false, Error: fmt.Sprintf("no im entry for platform %q (configured: %s)", platform, strings.Join(configured, ", "))}, nil
	}
	chosen := matches[0]
	if instance != "" {
		found := false
		for _, m := range matches {
			if m.cfg.InstanceID() == instance {
				chosen, found = m, true
				break
			}
		}
		if !found {
			return &types.ToolResult{Success: false, Error: fmt.Sprintf("no %s instance %q (available: %s)", platform, instance, strings.Join(notifyCandidateIDs(matches), ", "))}, nil
		}
	} else if len(matches) > 1 {
		return &types.ToolResult{Success: false, Error: fmt.Sprintf("multiple %s im entries; pass instance (%s)", platform, strings.Join(notifyCandidateIDs(matches), ", "))}, nil
	}

	sender := t.send
	if sender == nil {
		sender = notify.SendAt
	}
	ref, err := sender(ctx, chosen.cfg, chosen.index, to, chatType, text)
	if err != nil {
		return &types.ToolResult{Success: false, Error: err.Error()}, nil
	}
	out := map[string]any{
		"instance": ref.Instance,
		"chat":     ref.ChatID,
	}
	if ref.MessageID != "" {
		out["message_id"] = ref.MessageID
	}
	data, err := json.Marshal(out)
	if err != nil {
		return &types.ToolResult{Success: false, Error: err.Error()}, nil
	}
	return &types.ToolResult{Success: true, Content: string(data)}, nil
}

// configBaseDir is the ConfigLoader base directory: settings reads resolve
// ".agents/settings.json" against it, and the store's ConfigRoot is ".agents".
// A store built without a root (tests, embedded flows) falls back to the cwd,
// which is what the CLI uses.
func (t *NotifyTool) configBaseDir() string {
	if root := strings.TrimSpace(t.store.ConfigRoot()); root != "" {
		return filepath.Dir(root)
	}
	return "."
}

func notifyCandidateIDs(matches []notifyCandidate) []string {
	ids := make([]string, 0, len(matches))
	for _, m := range matches {
		ids = append(ids, m.cfg.InstanceID())
	}
	return ids
}
