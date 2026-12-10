package port

import (
	"context"
	"errors"
	"time"
)

// Capability 是平台能力的枚举。
//
// 通用层与渲染层只按能力分流，不判断平台名：新增平台时填不同的能力组合即可，
// 不使用能力位的地方（例如渲染器选择）不需要改代码。
type Capability string

const (
	// CapMarkdown 表示平台能渲染 Markdown 子集。
	CapMarkdown Capability = "markdown"
	// CapEdit 表示已发出的消息可以被更新。
	CapEdit Capability = "edit"
	// CapStream 表示平台支持"持续替换同一条消息内容直到显式终结"的流式语义。
	CapStream Capability = "stream"
	// CapCard 表示平台能渲染结构化卡片。
	CapCard Capability = "card"
	// CapButtons 表示卡片按钮的点击能回调到本进程。
	CapButtons Capability = "buttons"
	// CapImage / CapFile 表示能收发对应类型的附件。
	CapImage Capability = "image"
	CapFile  Capability = "file"
	// CapHistory 表示能按会话拉取历史消息（群总结等能力的前提）。
	CapHistory Capability = "history"
	// CapThread 表示平台有话题/线程概念，可作为会话边界的一维。
	CapThread Capability = "thread"
)

// Limits 是平台声明的硬限制。
//
// 通用层按这些数值分片与节流，平台数字不写进通用层：换平台时只改这里。
// 零值表示"无该限制"。
type Limits struct {
	MaxTextBytes    int
	MaxCardBytes    int
	MaxButtons      int
	MinEditInterval time.Duration
	StreamMaxAge    time.Duration
}

// Platform 是一个 IM 平台的适配契约。
//
// 实现方只负责协议：鉴权、长连接、事件解析、序列化、发送、重连。
// 会话绑定、去重、内容取舍、审批状态机、节流都在通用层，不在这里实现。
type Platform interface {
	Name() string
	Capabilities() []Capability
	Limits() Limits

	// Start 建立连接并把入站事件推给 handler，直到 ctx 取消或 Stop 被调用。
	Start(ctx context.Context, h Handler) error

	// Send 发送一条新消息，返回后续可用于更新它的引用。
	Send(ctx context.Context, to ChatTarget, msg Message) (MessageRef, error)

	// Update 更新一条已发送的消息。平台不支持时返回 ErrUnsupported。
	Update(ctx context.Context, ref MessageRef, msg Message) error

	// SessionScope 返回这条消息所属的会话边界（平台语义）。
	//
	// 各家维度不同：飞书是 chat 或 chat+thread，企微是 chat 或 chat+user，
	// 将来的平台可能是 channel+thread_ts。通用层只负责加实例前缀。
	SessionScope(m InboundMessage) string

	// Stop 关闭连接。调用后 Start 应尽快返回。
	Stop() error
}

// Handler 是平台回调入站事件的入口。
//
// 实现必须快速返回：平台的回调超时通常只有 3 秒，耗时工作交给通用层的队列。
type Handler interface {
	OnMessage(ctx context.Context, m InboundMessage)
	OnAction(ctx context.Context, a InboundAction)
}

var (
	// ErrUnsupported 表示平台不具备该操作能力（例如不支持消息更新）。
	ErrUnsupported = errors.New("im: operation not supported by this platform")
	// ErrTooLong 表示内容超出平台单条上限，调用方应分片后重试。
	ErrTooLong = errors.New("im: message exceeds platform limit")
	// ErrRateLimited 表示触发平台频控，调用方应退避后重试。
	ErrRateLimited = errors.New("im: rate limited by platform")
)

// HasCapability 判断平台是否具备某个能力。
func HasCapability(p Platform, c Capability) bool {
	for _, got := range p.Capabilities() {
		if got == c {
			return true
		}
	}
	return false
}

// HistoryMessage 是一条历史消息的归一化结果。
type HistoryMessage struct {
	User string
	Text string
	At   time.Time
}

// HistoryReader 是可选的平台能力：按会话拉取最近的历史消息。
//
// 只有它能支撑"群聊总结""入群前上下文"这类需求；没有它时通用层只能依赖
// 自己经手的对话。能力用接口断言，不用配置开关。
type HistoryReader interface {
	History(ctx context.Context, to ChatTarget, limit int) ([]HistoryMessage, error)
}
