// Package wecom 是企业微信智能机器人长连接的接入适配。
//
// 官方只提供 Node/Python SDK，Go 侧按协议自实现：订阅、心跳、消息回调、
// 流式回复、主动推送五种帧。会话绑定、去重、内容取舍仍在通用层。
package wecom

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/heron-ai/heron-engine/internal/transport/im/port"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// PlatformName 是配置里 platform 字段的取值。
const PlatformName = "wecom"

// Platform 实现 port.Platform。
type Platform struct {
	instance  string
	botID     string
	botSecret string

	handler port.Handler

	mu      sync.Mutex
	conn    *wsConn
	streams map[string]*streamState // req_id -> 当前流
	cancel  context.CancelFunc
	closed  bool
}

// streamState 记录一条回复的流式状态。
//
// 企微的流式是"全量替换"：每次推送都带完整内容，finish=true 之后不可再改。
type streamState struct {
	id      string
	opened  time.Time
	lastSeq int
}

// streamMaxAge 是单条流式消息的最长存活时间。
//
// 官方 10 分钟硬超时后不再接受更新（表现为预览冻结）；这里提前收尾并换新流，
// 让长任务的内容继续可见。
const streamMaxAge = 7 * time.Minute

// New 用一条 im 配置构造企业微信平台。
func New(cfg types.IMConfig) (port.Platform, error) {
	botID := strings.TrimSpace(cfg.Credentials["bot_id"])
	botSecret := strings.TrimSpace(cfg.Credentials["bot_secret"])
	if botID == "" || botSecret == "" {
		return nil, fmt.Errorf("wecom: credentials.bot_id and credentials.bot_secret are required")
	}
	return &Platform{
		instance:  cfg.InstanceID(),
		botID:     botID,
		botSecret: botSecret,
		streams:   map[string]*streamState{},
	}, nil
}

func (p *Platform) Name() string { return PlatformName }

// Capabilities 声明当前实现具备的能力。
//
// 模板卡片需要先建卡片模板，审批先用文本降级；因此不声明 CapCard/CapButtons。
func (p *Platform) Capabilities() []port.Capability {
	return []port.Capability{
		port.CapStream,
		port.CapMarkdown,
		port.CapImage,
		port.CapFile,
	}
}

func (p *Platform) Limits() port.Limits {
	return port.Limits{
		MaxTextBytes: 20480,
		// 企微没有文档化的更新频控，但 30 条/分钟是按会话算的硬限制，
		// 过程刷新按 1.5 秒一次给终态留出余量。
		MinEditInterval: 1500 * time.Millisecond,
		StreamMaxAge:    streamMaxAge,
	}
}

// SessionScope 决定会话边界：企微没有话题，按"会话 + 用户"隔离。
func (p *Platform) SessionScope(m port.InboundMessage) string {
	scope := m.Chat.ChatID
	if scope == "" {
		scope = m.User.ID
	}
	if m.User.ID != "" {
		scope += "|user:" + m.User.ID
	}
	return scope
}

// Stop 关闭连接。调用后 Start 会尽快返回。
func (p *Platform) Stop() error {
	p.mu.Lock()
	p.closed = true
	cancel := p.cancel
	p.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}
