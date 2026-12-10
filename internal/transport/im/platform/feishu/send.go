package feishu

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"

	"github.com/heron-ai/heron-engine/internal/transport/im/port"
)

// Send 以文本消息发到会话。
//
// M0 只发纯文本：卡片与话题回复在渲染层落地后接入。超过平台单条上限时返回
// ErrTooLong 而不是静默截断——截断会把结论砍掉一半，比失败更难发现。
func (p *Platform) Send(ctx context.Context, to port.ChatTarget, msg port.Message) (port.MessageRef, error) {
	text := strings.TrimSpace(msg.Text)
	if text == "" {
		return port.MessageRef{}, fmt.Errorf("feishu: empty message")
	}
	if msg.AsCard {
		return p.sendCard(ctx, to, text, msg.Buttons)
	}
	if limit := p.Limits().MaxTextBytes; limit > 0 && len(text) > limit {
		return port.MessageRef{}, port.ErrTooLong
	}
	content, err := json.Marshal(map[string]string{"text": text})
	if err != nil {
		return port.MessageRef{}, err
	}
	req := larkim.NewCreateMessageReqBuilder().
		ReceiveIdType(larkim.ReceiveIdTypeChatId).
		Body(larkim.NewCreateMessageReqBodyBuilder().
			ReceiveId(to.ChatID).
			MsgType("text").
			Content(string(content)).
			Build()).
		Build()
	resp, err := p.client.Im.Message.Create(ctx, req)
	if err != nil {
		return port.MessageRef{}, fmt.Errorf("feishu: send: %w", err)
	}
	if !resp.Success() {
		return port.MessageRef{}, fmt.Errorf("feishu: send failed code=%d msg=%s", resp.Code, resp.Msg)
	}
	ref := port.MessageRef{Instance: p.instance, ChatID: to.ChatID}
	if resp.Data != nil {
		ref.MessageID = stringOf(resp.Data.MessageId)
	}
	return ref, nil
}

// Update 只支持卡片：文本消息发出去就固定了。
func (p *Platform) Update(ctx context.Context, ref port.MessageRef, msg port.Message) error {
	if !msg.AsCard {
		return port.ErrUnsupported
	}
	return p.updateCard(ctx, ref, strings.TrimSpace(msg.Text), msg.Buttons)
}
