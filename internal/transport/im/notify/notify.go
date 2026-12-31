// Package notify 一次性主动发送一条 IM 消息，不启动入站传输。
//
// CLI（heron notify）与后续的工具共用这一条发送路径：飞书用无状态 client
// 直接发送，企微用一次短连接（wecom.SendOnce）。出站目标必须在该 im 实例的
// allow 列表里：allow 同时是入站与出站的白名单，避免被提示词注入后向任意
// 会话外发消息。
package notify

import (
	"context"
	"fmt"
	"strings"

	"github.com/heron-ai/heron-engine/internal/transport/im/platform/feishu"
	"github.com/heron-ai/heron-engine/internal/transport/im/platform/wecom"
	"github.com/heron-ai/heron-engine/internal/transport/im/port"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// TargetNotAllowedError 是目标不在 im[].allow 里的错误。
// Index 是该 im 配置在 settings.json im[] 中的下标；未知时为 -1。
type TargetNotAllowedError struct {
	Target string
	Index  int
}

func (e *TargetNotAllowedError) Error() string {
	if e.Index >= 0 {
		return fmt.Sprintf("target %q is not in im[%d].allow; add it to .agents/settings.json im[].allow", e.Target, e.Index)
	}
	return fmt.Sprintf("target %q is not in im[].allow; add it to .agents/settings.json im[].allow", e.Target)
}

// Send 按 cfg.Platform 分派发送一条文本消息。Index 未知，错误里不带下标。
func Send(ctx context.Context, cfg types.IMConfig, chatID, chatType, text string) (port.MessageRef, error) {
	return send(ctx, cfg, -1, chatID, chatType, text)
}

// SendAt 同 Send，但把 cfg 在 settings.json im[] 中的下标用于错误文案。
func SendAt(ctx context.Context, cfg types.IMConfig, index int, chatID, chatType, text string) (port.MessageRef, error) {
	return send(ctx, cfg, index, chatID, chatType, text)
}

func send(ctx context.Context, cfg types.IMConfig, index int, chatID, chatType, text string) (port.MessageRef, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return port.MessageRef{}, fmt.Errorf("notify: empty message text")
	}
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return port.MessageRef{}, fmt.Errorf("notify: empty target chat")
	}
	if !targetAllowed(cfg, chatID) {
		return port.MessageRef{}, &TargetNotAllowedError{Target: chatID, Index: index}
	}
	switch cfg.Platform {
	case feishu.PlatformName:
		p, err := feishu.New(cfg)
		if err != nil {
			return port.MessageRef{}, err
		}
		return p.Send(ctx, port.ChatTarget{Instance: cfg.InstanceID(), ChatID: chatID, ChatType: chatType}, port.Message{Text: text})
	case wecom.PlatformName:
		return wecom.SendOnce(ctx, cfg, chatID, chatType, text)
	default:
		return port.MessageRef{}, fmt.Errorf("notify: unsupported platform %q (supported: %s, %s)", cfg.Platform, feishu.PlatformName, wecom.PlatformName)
	}
}

func targetAllowed(cfg types.IMConfig, chatID string) bool {
	for _, entry := range cfg.Allow {
		if strings.TrimSpace(entry) == chatID {
			return true
		}
	}
	return false
}
