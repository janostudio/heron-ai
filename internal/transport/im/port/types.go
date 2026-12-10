// Package port 定义 IM 接入的契约：平台需要提供什么、通用层能看到什么。
//
// 这一层只放接口与数据结构，不依赖任何平台包，也不做业务判断。
// 平台侧（platform/<name>）实现 Platform，通用层（core/render）只依赖本包。
package port

import "time"

// ChatTarget 是一条出站消息的投递目标。
//
// Instance 参与会话隔离，同一个群在不同 bot 下是两个会话。
// ReplyTo 与 ThreadID 只在平台支持对应能力时才有值（见 Capability）。
type ChatTarget struct {
	Instance string
	ChatID   string
	ChatType string // single | group | channel
	ThreadID string
	ReplyTo  string
	// ReplyToken 是平台级的"这一轮的回复凭证"：企微要拿回调的 req_id 才能
	// 走流式被动回复，飞书不需要（按 chat_id 发）。空表示只能主动推送。
	ReplyToken string
}

// User 是消息的发送者。ID 是平台侧标识（飞书 open_id、企微 userid）。
type User struct {
	ID   string
	Name string
}

// MediaKind 是附件的大类，平台序列化时按需转换。
type MediaKind string

const (
	MediaImage MediaKind = "image"
	MediaFile  MediaKind = "file"
	MediaAudio MediaKind = "audio"
	MediaVideo MediaKind = "video"
)

// Media 是已经下载到内存的附件。平台层负责下载，通用层只拿到字节。
type Media struct {
	Kind     MediaKind
	MimeType string
	FileName string
	Data     []byte
}

// Quote 是被引用消息的归一化内容。
//
// 两家的来源完全不同：企微回调 body 自带 quote 字段，飞书只给 parent_id、
// 需要再调一次消息详情接口。差异由平台层吸收，通用层只看到这个结构。
type Quote struct {
	Text  string
	Media []Media
}

// InboundMessage 是入站消息的归一化结果。
//
// 平台层必须完成：验签/解密、去重键提取、@机器人剥离、引用原文获取、媒体下载。
// 通用层不应再看到平台原始事件结构。
type InboundMessage struct {
	Instance   string
	Chat       ChatTarget
	User       User
	Text       string
	Media      []Media
	Quote      *Quote
	ThreadID   string
	EventID    string
	ReceivedAt time.Time
}

// InboundAction 是入站的非消息交互（按钮点击、撤回通知等）。
//
// Kind 与 Data 是开放形状：平台新增一种交互事件不需要改本包，
// 通用层只处理自己认识的 Kind，其余记日志后忽略。
type InboundAction struct {
	Instance string
	Chat     ChatTarget
	User     User
	Kind     string
	Data     map[string]string
	EventID  string
}

// ActionKindButton 是审批按钮的固定 Kind。Value 里带通用层发出的 action 标识。
const ActionKindButton = "button"

// ButtonActionKey 是 InboundAction.Data 中承载按钮 value 的键。
const ButtonActionKey = "value"

// Button 是出站消息里的一个按钮。平台不支持按钮时由渲染层降级成文本序号。
type Button struct {
	Text  string
	Value string
	Style string // default | primary | danger
}

// Message 是一条出站消息的最终形态。
//
// 只有文本与按钮两种内容：内建版不追求平台全部富交互，卡片结构由平台
// 自行决定（飞书用卡片承载按钮，企微用模板卡片，纯文本平台降级成序号）。
type Message struct {
	Text    string
	Buttons []Button
	// Final 标记这一帧是该条消息的终态：流式平台据此 finish，普通平台忽略。
	Final bool
	// AsCard 要求平台用卡片承载这条消息。只有能更新卡片的平台会拿到它，
	// 其余平台忽略并把内容当普通文本发出。
	AsCard bool
}

// MessageRef 指回一条已发送的消息，用于后续更新或终结。
//
// StreamID 只对"流式可替换"的平台有意义（企微 stream.id）；其余平台留空。
type MessageRef struct {
	Instance  string
	ChatID    string
	MessageID string
	StreamID  string
}
