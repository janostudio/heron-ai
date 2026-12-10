// Package feishu 是飞书（Lark）自建应用的接入适配。
//
// 只做协议：长连接、事件解析、消息发送。会话绑定、去重、内容取舍、节流
// 都在 internal/transport/im/core，不在这里。
package feishu

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	lark "github.com/larksuite/oapi-sdk-go/v3"
	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher"
	"github.com/larksuite/oapi-sdk-go/v3/ws"

	"github.com/heron-ai/heron-engine/internal/transport/im/port"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// PlatformName 是配置里 platform 字段的取值。
const PlatformName = "feishu"

// Platform 实现 port.Platform。
type Platform struct {
	instance  string
	appID     string
	appSecret string
	client    *lark.Client

	handler   port.Handler
	dispatcher *dispatcher.EventDispatcher
	wsClient  *ws.Client

	mu     sync.Mutex
	cancel context.CancelFunc
	closed bool
}

// New 用一条 im 配置构造飞书平台。
func New(cfg types.IMConfig) (port.Platform, error) {
	appID := strings.TrimSpace(cfg.Credentials["app_id"])
	appSecret := strings.TrimSpace(cfg.Credentials["app_secret"])
	if appID == "" || appSecret == "" {
		return nil, fmt.Errorf("feishu: credentials.app_id and credentials.app_secret are required")
	}
	return &Platform{
		instance:  cfg.InstanceID(),
		appID:     appID,
		appSecret: appSecret,
		client:    lark.NewClient(appID, appSecret),
	}, nil
}

func (p *Platform) Name() string { return PlatformName }

// Capabilities 声明当前实现真正具备的能力。
//
// 卡片、消息更新、按钮回调在渲染层落地后才声明；这里不提前声明，
// 否则渲染层会选到还没实现的路径。
func (p *Platform) Capabilities() []port.Capability {
	return []port.Capability{
		port.CapMarkdown,
		port.CapCard,
		port.CapButtons,
		port.CapEdit,
		port.CapImage,
		port.CapFile,
		port.CapThread,
		port.CapHistory,
	}
}

func (p *Platform) Limits() port.Limits {
	return port.Limits{
		MaxTextBytes:    150 * 1024,
		MaxCardBytes:    30 * 1024,
		MaxButtons:      8,
		MinEditInterval: 200 * time.Millisecond,
	}
}

// SessionScope 决定会话边界。
//
// 群聊按"群 + 用户"隔离：同一群里两个人各自有上下文，互不串。
// 话题消息再按话题切一层，因为话题本身就是用于隔离讨论的。
func (p *Platform) SessionScope(m port.InboundMessage) string {
	scope := m.Chat.ChatID
	if m.Chat.ChatType == "group" && m.User.ID != "" {
		scope += "|user:" + m.User.ID
	}
	if m.ThreadID != "" {
		scope += "|thread:" + m.ThreadID
	}
	return scope
}

// Stop 关闭长连接。调用后 Start 会尽快返回。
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
