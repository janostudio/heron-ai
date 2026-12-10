package feishu

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/transport/im/port"
)

// maxCardTextRunes 控制单张卡片的正文长度：卡片上限 30KB，留出按钮与结构的余量。
const maxCardTextRunes = 6000

// buildCard 把文本与按钮拼成一张飞书卡片。
func buildCard(text string, buttons []port.Button) string {
	if len([]rune(text)) > maxCardTextRunes {
		text = string([]rune(text)[:maxCardTextRunes]) + "\n…（内容过长，已截断）"
	}
	elements := []map[string]any{{
		"tag":  "div",
		"text": map[string]any{"tag": "lark_md", "content": text},
	}}
	if len(buttons) > 0 {
		actions := make([]map[string]any, 0, len(buttons))
		for _, b := range buttons {
			btnType := "default"
			switch b.Style {
			case "primary":
				btnType = "primary"
			case "danger":
				btnType = "danger"
			}
			actions = append(actions, map[string]any{
				"tag":  "button",
				"text": map[string]any{"tag": "plain_text", "content": b.Text},
				"type": btnType,
				// 回调读 v：飞书把 value 原样带回 card.action.trigger。
				"value": map[string]string{"v": b.Value},
			})
		}
		elements = append(elements, map[string]any{"tag": "action", "actions": actions})
	}
	card := map[string]any{
		"config":   map[string]any{"wide_screen_mode": true},
		"elements": elements,
	}
	data, err := json.Marshal(card)
	if err != nil {
		return ""
	}
	return string(data)
}

// sendCard 发送一张卡片并返回消息引用。
func (p *Platform) sendCard(ctx context.Context, to port.ChatTarget, text string, buttons []port.Button) (port.MessageRef, error) {
	card := buildCard(text, buttons)
	if card == "" {
		return port.MessageRef{}, fmt.Errorf("feishu: build card failed")
	}
	req := larkim.NewCreateMessageReqBuilder().
		ReceiveIdType(larkim.ReceiveIdTypeChatId).
		Body(larkim.NewCreateMessageReqBodyBuilder().
			ReceiveId(to.ChatID).
			MsgType(larkim.MsgTypeInteractive).
			Content(card).
			Build()).
		Build()
	resp, err := p.client.Im.Message.Create(ctx, req)
	if err != nil {
		return port.MessageRef{}, fmt.Errorf("feishu: send card: %w", err)
	}
	if !resp.Success() {
		return port.MessageRef{}, fmt.Errorf("feishu: send card failed code=%d msg=%s", resp.Code, resp.Msg)
	}
	ref := port.MessageRef{Instance: p.instance, ChatID: to.ChatID}
	if resp.Data != nil {
		ref.MessageID = stringOf(resp.Data.MessageId)
	}
	return ref, nil
}

// updateCard 更新一张已发出的卡片。
func (p *Platform) updateCard(ctx context.Context, ref port.MessageRef, text string, buttons []port.Button) error {
	if ref.MessageID == "" {
		return port.ErrUnsupported
	}
	card := buildCard(text, buttons)
	req := larkim.NewPatchMessageReqBuilder().
		MessageId(ref.MessageID).
		Body(larkim.NewPatchMessageReqBodyBuilder().Content(card).Build()).
		Build()
	resp, err := p.client.Im.Message.Patch(ctx, req)
	if err != nil {
		return fmt.Errorf("feishu: patch card: %w", err)
	}
	if !resp.Success() {
		return fmt.Errorf("feishu: patch card failed code=%d msg=%s", resp.Code, resp.Msg)
	}
	return nil
}

// downloadImage 取一条消息里的图片内容。
func (p *Platform) downloadImage(ctx context.Context, messageID, fileKey string) []byte {
	if messageID == "" || fileKey == "" {
		return nil
	}
	req := larkim.NewGetMessageResourceReqBuilder().
		MessageId(messageID).
		FileKey(fileKey).
		Type("image").
		Build()
	resp, err := p.client.Im.MessageResource.Get(ctx, req)
	if err != nil {
		logging.Warn("feishu: download image failed", map[string]any{"error": err.Error()})
		return nil
	}
	if resp == nil || resp.File == nil {
		return nil
	}
	// 单张图片上限 2MB：超出就放弃，避免把大文件塞进上下文。
	data, err := io.ReadAll(io.LimitReader(resp.File, 2*1024*1024+1))
	if err != nil || len(data) > 2*1024*1024 {
		logging.Warn("feishu: image read failed or too large", map[string]any{"message_id": messageID})
		return nil
	}
	if len(data) == 0 {
		return nil
	}
	return data
}

// parseImageKey 取图片消息的 file_key。
func parseImageKey(content string) string {
	var body struct {
		ImageKey string `json:"image_key"`
	}
	if err := json.Unmarshal([]byte(content), &body); err != nil {
		return ""
	}
	return strings.TrimSpace(body.ImageKey)
}
