package core

import (
	"context"
	"fmt"
	"strings"

	"github.com/heron-ai/heron-engine/internal/transport/im/port"
)

// historyLimit 是一次拉取的消息条数：够回答"刚才大家聊了什么"，又不至于
// 把整段群聊灌进上下文。
const historyLimit = 20

// handleHistory 处理 /history：拉最近的消息作为这一轮的输入。
//
// 拉历史需要平台权限与凭证，所以放在接入层而不是引擎：引擎不持有这些。
func (e *Engine) handleHistory(ctx context.Context, entry Entry, m port.InboundMessage) {
	reader, ok := entry.Platform.(port.HistoryReader)
	if !ok {
		e.sendText(ctx, entry, m.Chat, "当前平台不支持读取历史消息。")
		return
	}
	msgs, err := reader.History(ctx, m.Chat, historyLimit)
	if err != nil {
		e.sendText(ctx, entry, m.Chat, "读取历史失败："+err.Error())
		return
	}
	if len(msgs) == 0 {
		e.sendText(ctx, entry, m.Chat, "没有读到可用的历史消息。")
		return
	}
	var b strings.Builder
	b.WriteString("下面是这段会话最近的消息，请据此回答：\n")
	for _, msg := range msgs {
		who := msg.User
		if who == "" {
			who = "某人"
		}
		b.WriteString(fmt.Sprintf("- %s: %s\n", who, msg.Text))
	}
	b.WriteString("\n请总结要点与待办。")

	binding, err := e.ensureBinding(ctx, entry, m)
	if err != nil {
		e.sendText(ctx, entry, m.Chat, "无法建立会话，请稍后重试。")
		return
	}
	e.subscribe(binding)
	e.openTurn(ctx, entry, binding, m.Chat, m.User.ID)
	if err := e.submit(ctx, entry, binding, b.String(), nil); err != nil {
		e.sendText(ctx, entry, m.Chat, "提交失败："+err.Error())
	}
}
