// Package render 把"要展示什么"翻译成平台动作。
//
// 通用层只产出 Intent（与平台无关），具体是发卡片、推流式帧还是分两条消息，
// 由这里的渲染器按平台声明的能力选择。选择在启动时做一次，不在每帧判断。
package render

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/transport/im/port"
)

// Phase 是一轮对话的展示阶段。
type Phase string

const (
	// PhaseThinking 表示这一轮还在跑，正文是过程信息。
	PhaseThinking Phase = "thinking"
	// PhaseFinal 表示这是最终答复。渲染器必须用它终结消息，过程内容随之消失。
	PhaseFinal Phase = "final"
	// PhaseError 表示这一轮失败。
	PhaseError Phase = "error"
)

// Step 是一行动作轨迹（调了什么工具、哪个 Team 在跑）。
type Step struct {
	Tool   string
	Brief  string
	Status string // running | done | failed
}

// Intent 是平台无关的渲染意图。
//
// 只有四个字段：正文、轨迹、一行状态。刻意不做通用富文本 DSL——渲染动作集合
// 一旦膨胀，接新平台就会从"加一个目录"变成"改所有渲染器"。
type Intent struct {
	Phase Phase
	Body  string
	Steps []Step
	Note  string
	// Buttons 只在审批时出现。内建不追求平台全部富交互，按钮是唯一需要的
	// 结构化控件：没有它审批只能退化成"回复 1 允许 / 2 拒绝"。
	Buttons []port.Button
}

// Handle 是一条被渲染的消息句柄。
type Handle struct {
	Ref    port.MessageRef
	Target port.ChatTarget
	// Opened 表示 Open 是否真的发出了一条消息；没有时 Close 需要直接发结果。
	Opened bool
}

// Renderer 是一套展示动作。
type Renderer interface {
	// Open 打开一条可后续更新的消息（占位）。
	Open(ctx context.Context, to port.ChatTarget) (Handle, error)
	// Update 刷新过程内容。
	Update(ctx context.Context, h Handle, in Intent) error
	// Close 用终态内容终结这条消息：过程内容从这里消失。
	Close(ctx context.Context, h Handle, in Intent) error
}

// Select 按能力挑一套渲染器。
//
// 有流式能力走流式；能发卡片又能更新走卡片；只能更新走编辑；都没有就
// 退化成"占位 + 结果"两条消息。
func Select(p port.Platform) Renderer {
	switch {
	case port.HasCapability(p, port.CapStream):
		return &streamRenderer{platform: p}
	case port.HasCapability(p, port.CapCard) && port.HasCapability(p, port.CapEdit):
		return &cardRenderer{platform: p}
	case port.HasCapability(p, port.CapEdit):
		return &editRenderer{platform: p}
	default:
		return &plainRenderer{platform: p}
	}
}

// Compose 把 Intent 拼成一段 markdown。
//
// 轨迹在前、正文在后：用户扫一眼看到"它在干什么"，读到底才是结论。
func Compose(in Intent) string {
	var b strings.Builder
	if len(in.Steps) > 0 {
		for _, step := range in.Steps {
			mark := "·"
			switch step.Status {
			case "done":
				mark = "✓"
			case "failed":
				mark = "✗"
			}
			line := fmt.Sprintf("%s %s", mark, step.Tool)
			if step.Brief != "" {
				line += " " + step.Brief
			}
			b.WriteString(line)
			b.WriteString("\n")
		}
		if in.Note != "" || in.Body != "" {
			b.WriteString("\n")
		}
	}
	if in.Note != "" {
		b.WriteString(in.Note)
		if in.Body != "" {
			b.WriteString("\n\n")
		}
	}
	b.WriteString(in.Body)
	return strings.TrimSpace(b.String())
}

// streamRenderer 用于支持"同一条消息内容持续替换"的平台（企业微信流式）。
type streamRenderer struct{ platform port.Platform }

func (r *streamRenderer) Open(ctx context.Context, to port.ChatTarget) (Handle, error) {
	ref, err := r.platform.Send(ctx, to, port.Message{Text: "正在处理…"})
	if err != nil {
		return Handle{Target: to}, err
	}
	return Handle{Ref: ref, Target: to, Opened: true}, nil
}

func (r *streamRenderer) Update(ctx context.Context, h Handle, in Intent) error {
	if !h.Opened {
		return nil
	}
	return r.platform.Update(ctx, h.Ref, port.Message{Text: Compose(in)})
}

func (r *streamRenderer) Close(ctx context.Context, h Handle, in Intent) error {
	text := Compose(Intent{Phase: in.Phase, Body: in.Body})
	if hint := ApprovalHint(in.Buttons); hint != "" {
		text += "\n\n" + hint
	}
	if !h.Opened {
		_, err := r.platform.Send(ctx, h.Target, port.Message{Text: text, Final: true})
		return err
	}
	return r.platform.Update(ctx, h.Ref, port.Message{Text: text, Final: true})
}

// cardRenderer 用于能发卡片又能更新卡片的平台（飞书）。
type cardRenderer struct{ platform port.Platform }

func (r *cardRenderer) Open(ctx context.Context, to port.ChatTarget) (Handle, error) {
	ref, err := r.platform.Send(ctx, to, port.Message{Text: "正在处理…", AsCard: true})
	if err != nil {
		return Handle{Target: to}, err
	}
	return Handle{Ref: ref, Target: to, Opened: true}, nil
}

func (r *cardRenderer) Update(ctx context.Context, h Handle, in Intent) error {
	if !h.Opened {
		return nil
	}
	return r.platform.Update(ctx, h.Ref, port.Message{Text: Compose(in), AsCard: true})
}

func (r *cardRenderer) Close(ctx context.Context, h Handle, in Intent) error {
	msg := port.Message{Text: in.Body, Buttons: in.Buttons, Final: true, AsCard: true}
	if !h.Opened {
		_, err := r.platform.Send(ctx, h.Target, msg)
		return err
	}
	return r.platform.Update(ctx, h.Ref, msg)
}

// editRenderer 用于只能更新纯文本的平台。
type editRenderer struct{ platform port.Platform }

func (r *editRenderer) Open(ctx context.Context, to port.ChatTarget) (Handle, error) {
	ref, err := r.platform.Send(ctx, to, port.Message{Text: "正在处理…"})
	if err != nil {
		return Handle{Target: to}, err
	}
	return Handle{Ref: ref, Target: to, Opened: true}, nil
}

func (r *editRenderer) Update(ctx context.Context, h Handle, in Intent) error {
	if !h.Opened {
		return nil
	}
	return r.platform.Update(ctx, h.Ref, port.Message{Text: Compose(in)})
}

func (r *editRenderer) Close(ctx context.Context, h Handle, in Intent) error {
	if !h.Opened {
		_, err := r.platform.Send(ctx, h.Target, port.Message{Text: in.Body})
		return err
	}
	return r.platform.Update(ctx, h.Ref, port.Message{Text: in.Body})
}

// plainRenderer 是没有更新能力的兜底：过程看不见，只发一条占位和一条结果。
type plainRenderer struct{ platform port.Platform }

func (r *plainRenderer) Open(ctx context.Context, to port.ChatTarget) (Handle, error) {
	// 占位发不出去不影响主流程：结果才是用户要的。
	ref, err := r.platform.Send(ctx, to, port.Message{Text: "正在处理…"})
	if err != nil {
		return Handle{Target: to}, nil
	}
	return Handle{Ref: ref, Target: to, Opened: true}, nil
}

func (r *plainRenderer) Update(ctx context.Context, h Handle, in Intent) error { return nil }

func (r *plainRenderer) Close(ctx context.Context, h Handle, in Intent) error {
	_, err := r.platform.Send(ctx, h.Target, port.Message{Text: in.Body})
	return err
}

// ApprovalHint 把按钮翻译成文本指令，供没有按钮能力的平台使用。
//
// 返回空表示没有按钮，或按钮不是审批按钮（无法用文本表达）。
func ApprovalHint(buttons []port.Button) string {
	for _, b := range buttons {
		if !strings.HasPrefix(b.Value, "approve:") {
			continue
		}
		id := strings.TrimPrefix(b.Value, "approve:")
		return "本次操作需要审批：回复 `allow " + id + "` 允许，或 `deny " + id + "` 拒绝。"
	}
	return ""
}

// defaultEditInterval 是未声明 MinEditInterval 的平台的最小刷新间隔。
const defaultEditInterval = 1500 * time.Millisecond

// EditInterval 返回该平台的过程刷新间隔。
func EditInterval(p port.Platform) time.Duration {
	if d := p.Limits().MinEditInterval; d > 0 {
		return d
	}
	return defaultEditInterval
}
