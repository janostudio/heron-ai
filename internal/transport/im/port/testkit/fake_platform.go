// Package testkit 提供平台与引擎的测试替身。
//
// 通用层的测试不应该依赖真实网络或真实平台：平台差异由能力声明表达，
// 四套能力组合（stream / card+edit / edit-only / plain）都应该跑通同一套流程。
package testkit

import (
	"context"
	"sync"

	"github.com/heron-ai/heron-engine/internal/transport/im/port"
)

// FakePlatform 是 port.Platform 的内存实现。
type FakePlatform struct {
	PlatformName string
	Caps         []port.Capability
	PlatformLimits port.Limits

	mu      sync.Mutex
	handler port.Handler
	sent    []Sent
	updated []Sent
	started bool
	stopped bool
}

// Sent 是一次发送记录。
type Sent struct {
	Target port.ChatTarget
	Msg    port.Message
}

// New 构造一个假平台；caps 决定渲染层会选到哪条路径。
func New(name string, caps ...port.Capability) *FakePlatform {
	return &FakePlatform{PlatformName: name, Caps: caps}
}

func (f *FakePlatform) Name() string                { return f.PlatformName }
func (f *FakePlatform) Capabilities() []port.Capability { return f.Caps }
func (f *FakePlatform) Limits() port.Limits         { return f.PlatformLimits }

func (f *FakePlatform) Start(ctx context.Context, h port.Handler) error {
	f.mu.Lock()
	f.handler = h
	f.started = true
	f.mu.Unlock()
	<-ctx.Done()
	return nil
}

func (f *FakePlatform) Send(ctx context.Context, to port.ChatTarget, msg port.Message) (port.MessageRef, error) {
	f.mu.Lock()
	f.sent = append(f.sent, Sent{Target: to, Msg: msg})
	n := len(f.sent)
	f.mu.Unlock()
	return port.MessageRef{Instance: to.Instance, ChatID: to.ChatID, MessageID: "m" + itoa(n)}, nil
}

func (f *FakePlatform) Update(ctx context.Context, ref port.MessageRef, msg port.Message) error {
	if !port.HasCapability(f, port.CapEdit) {
		return port.ErrUnsupported
	}
	f.mu.Lock()
	f.updated = append(f.updated, Sent{Target: port.ChatTarget{Instance: ref.Instance, ChatID: ref.ChatID}, Msg: msg})
	f.mu.Unlock()
	return nil
}

// SessionScope 用 chat_id 作边界，必要时带上用户维度。
func (f *FakePlatform) SessionScope(m port.InboundMessage) string {
	scope := m.Chat.ChatID
	if m.Chat.ChatType == "group" && m.User.ID != "" {
		scope += "|user:" + m.User.ID
	}
	return scope
}

func (f *FakePlatform) Stop() error {
	f.mu.Lock()
	f.stopped = true
	f.mu.Unlock()
	return nil
}

// Emit 模拟平台收到一条消息。
func (f *FakePlatform) Emit(m port.InboundMessage) {
	f.mu.Lock()
	h := f.handler
	f.mu.Unlock()
	if h != nil {
		h.OnMessage(context.Background(), m)
	}
}

// EmitAction 模拟平台收到一次交互回调。
func (f *FakePlatform) EmitAction(a port.InboundAction) {
	f.mu.Lock()
	h := f.handler
	f.mu.Unlock()
	if h != nil {
		h.OnAction(context.Background(), a)
	}
}

// Sent 返回已发送消息的快照。
func (f *FakePlatform) SentMessages() []Sent {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]Sent, len(f.sent))
	copy(out, f.sent)
	return out
}

// Updated 返回已更新消息的快照。
func (f *FakePlatform) UpdatedMessages() []Sent {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]Sent, len(f.updated))
	copy(out, f.updated)
	return out
}

// Started 报告 Start 是否被调用过。
func (f *FakePlatform) Started() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.started
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [8]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
