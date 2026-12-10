package core

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/internal/transport/im/port"
	"github.com/heron-ai/heron-engine/internal/transport/im/render"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// maxSteps 是一条消息里最多展示几行动作轨迹。
//
// 轨迹是"它在干什么"的提示，不是日志。超过几行就成了刷屏，群聊里尤其明显。
const maxSteps = 5

// maxResultBytes 是单条结果的兜底大小。平台有各自上限，按小的那个切。
const fallbackResultBytes = 4000

// pendingTurn 是一轮进行中的展示状态。
type pendingTurn struct {
	handle   render.Handle
	intent   render.Intent
	lastEdit time.Time
	thinking bool
	// owner 是发起这一轮的用户，审批只认这个人。
	owner string
}

// openTurn 在受理一轮后立刻打开一条可更新的消息。
//
// 占位必须马上发：用户发完消息后几秒内没有任何反馈，会以为没送到。
func (e *Engine) openTurn(ctx context.Context, entry Entry, b Binding, chat port.ChatTarget, userID string) {
	r := e.renderers[b.Instance]
	if r == nil {
		return
	}
	h, err := r.Open(ctx, chat)
	if err != nil {
		logging.Warn("im: open placeholder failed", map[string]any{
			"instance": b.Instance,
			"error":    err.Error(),
		})
	}
	e.mu.Lock()
	e.pending[b.SessionID] = &pendingTurn{
		handle:   h,
		intent:   render.Intent{Phase: render.PhaseThinking},
		thinking: entry.Config.ThinkingEnabled(),
		owner:    userID,
	}
	e.mu.Unlock()
}

// handleEvent 把会话事件翻译成展示动作。
func (e *Engine) handleEvent(ctx context.Context, b Binding, ev storage.SessionEvent) {
	switch ev.Type {
	case types.EventToolCallStarted:
		e.addStep(b, stepFromToolEvent(ev, "running"))
		e.flushThinking(ctx, b)
	case types.EventToolCallCompleted:
		e.completeStep(b, "done")
		e.flushThinking(ctx, b)
	case types.EventToolCallFailed:
		e.completeStep(b, "failed")
		e.flushThinking(ctx, b)
	case types.EventAgentModelResponse:
		e.noteRound(b, ev.Payload)
		e.flushThinking(ctx, b)
	case types.EventFlowTurnEnded:
		e.finishTurn(ctx, b, ev)
	}
}

func stepFromToolEvent(ev storage.SessionEvent, status string) render.Step {
	tool := stringField(ev.Payload, "tool_name")
	if tool == "" {
		tool = "tool"
	}
	return render.Step{
		Tool:   tool,
		Brief:  briefArguments(ev.Payload["arguments"]),
		Status: status,
	}
}

// briefArguments 把工具参数压成一行短摘要：参数原文可能很长且含敏感路径。
func briefArguments(raw any) string {
	if raw == nil {
		return ""
	}
	text := fmt.Sprint(raw)
	text = strings.ReplaceAll(text, "\n", " ")
	text = strings.TrimSpace(text)
	if text == "" || text == "map[]" {
		return ""
	}
	if len([]rune(text)) > 48 {
		text = string([]rune(text)[:48]) + "…"
	}
	return text
}

func (e *Engine) addStep(b Binding, step render.Step) {
	e.mu.Lock()
	defer e.mu.Unlock()
	p := e.pending[b.SessionID]
	if p == nil {
		return
	}
	p.intent.Steps = append(p.intent.Steps, step)
	if len(p.intent.Steps) > maxSteps {
		p.intent.Steps = p.intent.Steps[len(p.intent.Steps)-maxSteps:]
	}
}

// completeStep 把最后一个运行中的轨迹标成完成。
//
// 不做"按 tool_call_id 精确配对"：同一轮里并行工具的结果顺序不保证，
// 配错比不配更难看；只关心"还在跑"与"已经完"的视觉差别。
func (e *Engine) completeStep(b Binding, status string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	p := e.pending[b.SessionID]
	if p == nil {
		return
	}
	for i := len(p.intent.Steps) - 1; i >= 0; i-- {
		if p.intent.Steps[i].Status == "running" {
			p.intent.Steps[i].Status = status
			return
		}
	}
}

func (e *Engine) noteRound(b Binding, payload map[string]any) {
	round, ok := payload["round"].(float64)
	if !ok {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if p := e.pending[b.SessionID]; p != nil {
		p.intent.Note = fmt.Sprintf("第 %d 轮", int(round))
	}
}

// flushThinking 按平台的最小更新间隔刷新过程内容。
func (e *Engine) flushThinking(ctx context.Context, b Binding) {
	r := e.renderers[b.Instance]
	if r == nil {
		return
	}
	e.mu.Lock()
	p := e.pending[b.SessionID]
	if p == nil || !p.thinking {
		e.mu.Unlock()
		return
	}
	interval := e.editIntervals[b.Instance]
	if interval > 0 && time.Since(p.lastEdit) < interval {
		e.mu.Unlock()
		return
	}
	p.lastEdit = time.Now()
	intent := p.intent
	handle := p.handle
	e.mu.Unlock()

	if err := r.Update(ctx, handle, intent); err != nil {
		// 刷新失败不影响终态：结束时还会再写一次完整结果。
		logging.Debug("im: progress update failed", map[string]any{"error": err.Error()})
	}
}

// finishTurn 用终态内容收尾一条消息，过程内容在这里消失。
func (e *Engine) finishTurn(ctx context.Context, b Binding, ev storage.SessionEvent) {
	if v, ok := ev.Payload["intermediate"].(bool); ok && v {
		// 这一轮只是过程：结论还在下游，保留占位继续等。
		e.mu.Lock()
		if p := e.pending[b.SessionID]; p != nil {
			p.intent.Note = "已转给执行侧，结果稍后到"
		}
		e.mu.Unlock()
		e.flushThinking(ctx, b)
		return
	}

	entry, ok := e.entries[b.Instance]
	if !ok {
		return
	}
	text := replyText(ev.Payload)
	phase := render.PhaseFinal
	if msg := stringField(ev.Payload, "error"); msg != "" && text == "" {
		text = "这一轮失败了：" + msg
		phase = render.PhaseError
	}
	if strings.TrimSpace(text) == "" {
		text = "这一轮没有产生结果。"
		phase = render.PhaseError
	}

	e.mu.Lock()
	p := e.pending[b.SessionID]
	delete(e.pending, b.SessionID)
	e.mu.Unlock()

	r := e.renderers[b.Instance]
	if r == nil {
		return
	}
	if p == nil {
		p = &pendingTurn{handle: render.Handle{Target: targetOf(b)}}
	}
	intent := render.Intent{Phase: phase, Body: text, Buttons: e.approvalButtons(ev.Payload)}

	chunks := splitByBytes(intent.Body, resultLimit(entry.Platform))
	if len(chunks) <= 1 {
		if err := r.Close(ctx, p.handle, intent); err != nil {
			logging.Warn("im: close message failed", map[string]any{"error": err.Error()})
		}
		return
	}
	// 超长结果：第一片终结原来的占位，其余按普通消息续发。
	head := intent
	head.Body = chunks[0]
	if err := r.Close(ctx, p.handle, head); err != nil {
		logging.Warn("im: close message failed", map[string]any{"error": err.Error()})
	}
	for _, chunk := range chunks[1:] {
		if _, err := entry.Platform.Send(ctx, targetOf(b), port.Message{Text: chunk}); err != nil {
			logging.Warn("im: send chunk failed", map[string]any{"error": err.Error()})
			return
		}
	}
}

// approvalButtons 在本轮停在审批时生成按钮。
func (e *Engine) approvalButtons(payload map[string]any) []port.Button {
	if awaiting := stringField(payload, "awaiting"); awaiting != "approval" {
		return nil
	}
	items, ok := payload["pending_approvals"].([]any)
	if !ok || len(items) == 0 {
		return nil
	}
	first, ok := items[0].(map[string]any)
	if !ok {
		return nil
	}
	id := stringField(first, "request_id")
	if id == "" {
		return nil
	}
	return []port.Button{
		{Text: "允许", Value: "approve:" + id, Style: "primary"},
		{Text: "拒绝", Value: "deny:" + id, Style: "danger"},
	}
}

func resultLimit(p port.Platform) int {
	if limit := p.Limits().MaxTextBytes; limit > 0 {
		return limit
	}
	return fallbackResultBytes
}

// splitByBytes 按 UTF-8 边界切分，避免把多字节字符切成半个。
func splitByBytes(text string, limit int) []string {
	if limit <= 0 || len(text) <= limit {
		return []string{text}
	}
	var chunks []string
	for len(text) > 0 {
		if len(text) <= limit {
			chunks = append(chunks, text)
			break
		}
		cut := limit
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		if cut == 0 {
			cut = limit
		}
		chunks = append(chunks, text[:cut])
		text = text[cut:]
	}
	return chunks
}

func targetOf(b Binding) port.ChatTarget {
	return port.ChatTarget{
		Instance:   b.Instance,
		ChatID:     b.ChatID,
		ChatType:   b.ChatType,
		ThreadID:   b.ThreadID,
		ReplyToken: b.ReplyToken,
	}
}

func stringField(payload map[string]any, key string) string {
	if v, ok := payload[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}
