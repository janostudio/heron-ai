package wecom

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/transport/im/port"
)

// Send 发送一条消息。
//
// 有 ReplyToken 时走流式被动回复：企微要求先回一帧再持续替换内容，
// 这样"正在处理…"与最终结果能落在同一条消息里。没有 ReplyToken（定时唤醒、
// 主动通知）时只能走 send_msg，且那条消息不可再更新。
func (p *Platform) Send(ctx context.Context, to port.ChatTarget, msg port.Message) (port.MessageRef, error) {
	text := strings.TrimSpace(msg.Text)
	if text == "" {
		return port.MessageRef{}, fmt.Errorf("wecom: empty message")
	}
	if to.ReplyToken == "" {
		if err := p.sendProactive(ctx, to, text); err != nil {
			return port.MessageRef{}, err
		}
		return port.MessageRef{Instance: p.instance, ChatID: to.ChatID}, nil
	}
	streamID := p.streamID(to.ReplyToken)
	if err := p.pushStream(ctx, to.ReplyToken, streamID, text, msg.Final); err != nil {
		return port.MessageRef{}, err
	}
	return port.MessageRef{
		Instance: p.instance,
		ChatID:   to.ChatID,
		StreamID: streamID,
	}, nil
}

// Update 用全量内容替换同一条流式消息；Final 表示这一帧收尾。
func (p *Platform) Update(ctx context.Context, ref port.MessageRef, msg port.Message) error {
	if ref.StreamID == "" {
		return port.ErrUnsupported
	}
	token := p.tokenForStream(ref.StreamID)
	if token == "" {
		return port.ErrUnsupported
	}
	return p.pushStream(ctx, token, ref.StreamID, strings.TrimSpace(msg.Text), msg.Final)
}

// streamID 取（或新建）这条回复的流 ID。
//
// 同一次回调内所有帧必须共用一个 id；超过存活上限时换新 id，
// 老的先 finish，用户看到的是一条新消息继续输出。
func (p *Platform) streamID(replyToken string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	state := p.streams[replyToken]
	if state != nil && time.Since(state.opened) < streamMaxAge {
		return state.id
	}
	id := fmt.Sprintf("stream_%d", time.Now().UnixNano())
	p.streams[replyToken] = &streamState{id: id, opened: time.Now()}
	return id
}

func (p *Platform) tokenForStream(streamID string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	for token, state := range p.streams {
		if state != nil && state.id == streamID {
			return token
		}
	}
	return ""
}

// pushStream 推一帧流式内容。content 是全量而非增量。
func (p *Platform) pushStream(ctx context.Context, replyToken, streamID, content string, finish bool) error {
	if limit := p.Limits().MaxTextBytes; limit > 0 && len(content) > limit {
		// 超长内容由通用层先分片；到这里的超长说明分片没生效，截断而不是失败。
		content = content[:limit]
	}
	p.mu.Lock()
	conn := p.conn
	closed := p.closed
	p.mu.Unlock()
	if conn == nil || closed {
		return fmt.Errorf("wecom: not connected")
	}
	payload := map[string]any{
		"cmd":     "aibot_respond_msg",
		"headers": map[string]string{"req_id": replyToken},
		"body": map[string]any{
			"msgtype": "stream",
			"stream": map[string]any{
				"id":      streamID,
				"finish":  finish,
				"content": content,
			},
		},
	}
	if err := conn.writeJSON(payload); err != nil {
		return fmt.Errorf("wecom: respond: %w", err)
	}
	if finish {
		p.mu.Lock()
		delete(p.streams, replyToken)
		p.mu.Unlock()
	}
	return nil
}

// sendProactive 主动推送一条 markdown 消息。
func (p *Platform) sendProactive(ctx context.Context, to port.ChatTarget, text string) error {
	p.mu.Lock()
	conn := p.conn
	closed := p.closed
	p.mu.Unlock()
	if conn == nil || closed {
		return fmt.Errorf("wecom: not connected")
	}
	if limit := p.Limits().MaxTextBytes; limit > 0 && len(text) > limit {
		return port.ErrTooLong
	}
	chatType := 1
	if to.ChatType == "group" {
		chatType = 2
	}
	payload := map[string]any{
		"cmd":     "aibot_send_msg",
		"headers": map[string]string{"req_id": conn.nextReqID("aibot_send_msg")},
		"body": map[string]any{
			"chatid":    to.ChatID,
			"chat_type": chatType,
			"msgtype":   "markdown",
			"markdown":  map[string]string{"content": text},
		},
	}
	if err := conn.writeJSON(payload); err != nil {
		return fmt.Errorf("wecom: send: %w", err)
	}
	return nil
}
