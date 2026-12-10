package feishu

import (
	"context"
	"fmt"
	"time"

	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"

	"github.com/heron-ai/heron-engine/internal/transport/im/port"
)

// History 拉取会话最近的若干条消息。
//
// 需要 im:message（或只读）权限；群聊还需要 im:message.group_msg，
// 否则接口只会返回单聊内容。权限不足时返回错误，由调用方决定怎么提示。
func (p *Platform) History(ctx context.Context, to port.ChatTarget, limit int) ([]port.HistoryMessage, error) {
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	req := larkim.NewListMessageReqBuilder().
		ContainerIdType("chat").
		ContainerId(to.ChatID).
		SortType("ByCreateTimeDesc").
		PageSize(limit).
		Build()
	resp, err := p.client.Im.Message.List(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("feishu: list messages: %w", err)
	}
	if !resp.Success() {
		return nil, fmt.Errorf("feishu: list messages failed code=%d msg=%s", resp.Code, resp.Msg)
	}
	if resp.Data == nil {
		return nil, nil
	}
	out := make([]port.HistoryMessage, 0, len(resp.Data.Items))
	// 接口按时间倒序返回，翻过来读起来才顺。
	for i := len(resp.Data.Items) - 1; i >= 0; i-- {
		item := resp.Data.Items[i]
		if item == nil {
			continue
		}
		text := ""
		switch stringOf(item.MsgType) {
		case "text":
			text = parseText(stringOf(item.Body.Content))
		case "post":
			text = "[富文本消息]"
		case "image":
			text = "[图片]"
		case "file":
			text = "[文件]"
		default:
			continue
		}
		if text == "" {
			continue
		}
		msg := port.HistoryMessage{Text: text}
		if item.Sender != nil {
			msg.User = stringOf(item.Sender.Id)
		}
		if item.CreateTime != nil {
			if ms, err := parseInt64(*item.CreateTime); err == nil {
				msg.At = time.UnixMilli(ms)
			}
		}
		out = append(out, msg)
	}
	return out, nil
}

func parseInt64(s string) (int64, error) {
	var v int64
	_, err := fmt.Sscanf(s, "%d", &v)
	return v, err
}
