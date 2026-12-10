package core

import (
	"fmt"
	"strings"

	"github.com/heron-ai/heron-engine/internal/transport/im/port"
)

// quoteLimit 是引用原文进入上下文的长度上限。
//
// 引用是补充信息，不是正文：整段转述会把用户真正的问题挤到后面，
// 而模型对前面的大段文本更敏感。
const quoteLimit = 500

// buildInput 把入站消息拼成一次提交的输入。
//
// 引用内容作为前置上下文注入，不改变会话边界（同一个会话里的追问）。
// 不递归展开引用链：只取平台给的那一层。
func buildInput(m port.InboundMessage) string {
	text := strings.TrimSpace(m.Text)
	if m.Quote == nil {
		return text
	}
	quoted := strings.TrimSpace(m.Quote.Text)
	if quoted == "" {
		// 只引用了图片/文件时，附件走 blocks，这里不需要占位文本。
		return text
	}
	if len([]rune(quoted)) > quoteLimit {
		quoted = string([]rune(quoted)[:quoteLimit]) + "…"
	}
	var b strings.Builder
	b.WriteString("【引用消息】\n")
	b.WriteString(quoted)
	b.WriteString("\n\n【我的问题】\n")
	b.WriteString(text)
	return b.String()
}

// errNoSession 表示绑定指向的 FlowSession 在引擎里已不存在（进程重启后
// 会话文件丢失、或手工清理过）。调用方应丢弃绑定并新建，而不是反复重试。
type errNoSession struct{ sessionID string }

func (e errNoSession) Error() string {
	return fmt.Sprintf("im: flow session %q is gone", e.sessionID)
}

// parseApprovalCommand 识别 "allow <id>" / "deny <id>" 两种文本审批指令。
//
// 没有按钮能力的平台（企业微信长连接当前未接模板卡片）用这条路径审批。
func parseApprovalCommand(text string) (verb, approvalID string, ok bool) {
	fields := strings.Fields(strings.TrimSpace(text))
	if len(fields) != 2 {
		return "", "", false
	}
	switch strings.ToLower(fields[0]) {
	case "allow", "approve":
		return "approve", fields[1], true
	case "deny", "reject":
		return "deny", fields[1], true
	}
	return "", "", false
}
