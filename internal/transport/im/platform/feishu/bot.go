package feishu

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher"
	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
	"github.com/larksuite/oapi-sdk-go/v3/ws"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/transport/im/port"
)

// quoteTimeout 是拉取被引用消息的超时。引用是补充信息，不值得为它拖慢一轮。
const quoteTimeout = time.Second

// Start 建立长连接并阻塞，直到 ctx 取消或 Stop 被调用。
//
// 长连接模式下飞书负责鉴权与重连：SDK 内部会重试，这里只负责把事件转成
// port.InboundMessage 交给通用层。
func (p *Platform) Start(ctx context.Context, h port.Handler) error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.handler = h
	p.dispatcher = dispatcher.NewEventDispatcher("", "").
		OnP2MessageReceiveV1(p.onMessageReceive).
		OnP2CardActionTrigger(p.onCardAction)
	p.wsClient = ws.NewClient(p.appID, p.appSecret,
		ws.WithEventHandler(p.dispatcher),
		ws.WithLogLevel(larkcore.LogLevelInfo),
	)
	wsClient := p.wsClient

	runCtx, cancel := context.WithCancel(ctx)
	p.cancel = cancel
	p.mu.Unlock()

	defer cancel()
	// SDK 的 Start 自带重连与心跳，内部阻塞；返回即表示连接终止。
	// ctx 被取消属于正常停止，此时把 err 丢掉，避免把停机报成故障。
	err := wsClient.Start(runCtx)
	if runCtx.Err() != nil {
		return nil
	}
	return err
}

// onMessageReceive 处理 im.message.receive_v1。
//
// 群聊里飞书只在 @机器人 时推送，因此这里不需要再判断是否被 @。
func (p *Platform) onMessageReceive(ctx context.Context, ev *larkim.P2MessageReceiveV1) error {
	msg := messageOf(ev)
	if msg == nil {
		return nil
	}
	msgType := stringOf(msg.MessageType)
	var media []port.Media
	text := ""
	switch msgType {
	case "text":
		text = stripMentions(parseText(stringOf(msg.Content)), msg.Mentions)
	case "image":
		if data := p.downloadImage(ctx, stringOf(msg.MessageId), parseImageKey(stringOf(msg.Content))); len(data) > 0 {
			media = append(media, port.Media{Kind: port.MediaImage, MimeType: "image/png", Data: data})
		}
		// 只发图片时给模型一句说明，避免空输入。
		text = "（用户发来一张图片）"
	default:
		logging.Debug("feishu: unsupported message type", map[string]any{
			"message_id": stringOf(msg.MessageId),
			"msg_type":   msgType,
		})
		return nil
	}
	if text == "" && len(media) == 0 {
		return nil
	}

	inbound := port.InboundMessage{
		Instance: p.instance,
		Chat: port.ChatTarget{
			Instance: p.instance,
			ChatID:   stringOf(msg.ChatId),
			ChatType: stringOf(msg.ChatType),
			ThreadID: stringOf(msg.ThreadId),
			ReplyTo:  stringOf(msg.MessageId),
		},
		User: port.User{
			ID: senderOpenID(ev),
		},
		Text:       text,
		Media:      media,
		ThreadID:   stringOf(msg.ThreadId),
		EventID:    stringOf(msg.MessageId),
		ReceivedAt: time.Now(),
	}
	// 引用要同步取：异步会把"回复的是哪条"与这一轮错开。
	if parentID := stringOf(msg.ParentId); parentID != "" {
		inbound.Quote = p.fetchQuote(ctx, parentID)
	}
	if p.handler != nil {
		p.handler.OnMessage(ctx, inbound)
	}
	return nil
}

// fetchQuote 拉取被引用消息的原文。
//
// 飞书事件只给 parent_id，原文要另调一次接口。取不到时返回 nil 而不是报错：
// 引用失败不应该让整条消息失败。
func (p *Platform) fetchQuote(ctx context.Context, messageID string) *port.Quote {
	ctx, cancel := context.WithTimeout(ctx, quoteTimeout)
	defer cancel()
	req := larkim.NewGetMessageReqBuilder().
		MessageId(messageID).
		UserIdType(larkim.UserIdTypeGetMessageOpenId).
		Build()
	resp, err := p.client.Im.Message.Get(ctx, req)
	if err != nil {
		logging.Warn("feishu: fetch quoted message failed", map[string]any{
			"parent_id": messageID,
			"error":     err.Error(),
		})
		return nil
	}
	if !resp.Success() || resp.Data == nil || len(resp.Data.Items) == 0 {
		return nil
	}
	item := resp.Data.Items[0]
	if item == nil || item.Body == nil {
		return nil
	}
	switch stringOf(item.MsgType) {
	case "text":
		if text := parseText(stringOf(item.Body.Content)); text != "" {
			return &port.Quote{Text: text}
		}
	case "post":
		return &port.Quote{Text: "[被引用的富文本消息]"}
	}
	return nil
}

// onCardAction 处理卡片按钮点击。
//
// 只把按钮 value 交给通用层：谁是审批人、能不能点，由 core 判断。
func (p *Platform) onCardAction(ctx context.Context, ev *callback.CardActionTriggerEvent) (*callback.CardActionTriggerResponse, error) {
	if ev == nil || ev.Event == nil || ev.Event.Action == nil {
		return nil, nil
	}
	value := buttonValue(ev.Event.Action.Value)
	if value == "" {
		return nil, nil
	}
	action := port.InboundAction{
		Instance: p.instance,
		Kind:     port.ActionKindButton,
		Data:     map[string]string{port.ButtonActionKey: value},
	}
	if ev.Event.Operator != nil {
		action.User.ID = strings.TrimSpace(ev.Event.Operator.OpenID)
	}
	if ev.Event.Context != nil {
		action.Chat = port.ChatTarget{
			Instance: p.instance,
			ChatID:   strings.TrimSpace(ev.Event.Context.OpenChatID),
		}
		action.EventID = strings.TrimSpace(ev.Event.Context.OpenMessageID)
	}
	if p.handler != nil {
		p.handler.OnAction(ctx, action)
	}
	// 返回空响应：卡片由 core 通过 Update 改写，不在回调里同步改。
	return nil, nil
}

func buttonValue(raw any) string {
	fields, ok := raw.(map[string]any)
	if !ok {
		return ""
	}
	if v, ok := fields["v"].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func messageOf(ev *larkim.P2MessageReceiveV1) *larkim.EventMessage {
	if ev == nil || ev.Event == nil {
		return nil
	}
	return ev.Event.Message
}

func senderOpenID(ev *larkim.P2MessageReceiveV1) string {
	if ev == nil || ev.Event == nil || ev.Event.Sender == nil || ev.Event.Sender.SenderId == nil {
		return ""
	}
	return stringOf(ev.Event.Sender.SenderId.OpenId)
}

// parseText 取文本消息的正文：飞书把正文放在 content 的 JSON 里。
func parseText(content string) string {
	if content == "" {
		return ""
	}
	var body struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(content), &body); err != nil {
		return ""
	}
	return strings.TrimSpace(body.Text)
}

// stripMentions 去掉 @机器人 占位符：正文里形如 "@_user_1"，机器上不需要它。
func stripMentions(text string, mentions []*larkim.MentionEvent) string {
	if len(mentions) == 0 {
		return text
	}
	for _, m := range mentions {
		if m == nil || m.Key == nil {
			continue
		}
		text = strings.ReplaceAll(text, *m.Key, "")
	}
	return strings.TrimSpace(text)
}

func stringOf(s *string) string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(*s)
}
