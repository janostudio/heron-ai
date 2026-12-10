package core

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/internal/transport/im/port"
	"github.com/heron-ai/heron-engine/internal/transport/im/render"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// Entry 把一个配置实例和它的平台实现绑在一起。
type Entry struct {
	Config   types.IMConfig
	Platform port.Platform
}

// Deps 是通用层依赖的引擎能力。
//
// 只依赖接口：core 不 import cmd/ 或 internal/app，将来把 IM 拆成独立进程时
// 换掉这两个实现即可。
type Deps struct {
	Runtime  types.FlowRuntime
	Sessions storage.SessionWriter
	// DataDir 是绑定表与锁文件的落点，通常为 .agents/data。
	DataDir string
	// FlowID 为空时使用 .agents 里的默认 flow。
	FlowID string
	// IdleTTL 覆盖空闲轮转阈值，0 表示用默认值。测试用它把"很久没说话"
	// 压缩到毫秒级。
	IdleTTL time.Duration
}

// Engine 是 IM 接入的通用层：收消息、选会话、提交、订阅事件、投递结果。
//
// 平台差异全部在 Platform 实现里；Engine 不认识任何平台名。
type Engine struct {
	deps     Deps
	entries  map[string]Entry
	bindings *BindingStore
	dedup    *Dedup

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	idleTTL       time.Duration

	renderers     map[string]render.Renderer
	editIntervals map[string]time.Duration
	pending       map[string]*pendingTurn

	mu     sync.Mutex
	subs   map[string]context.CancelFunc
	turns  map[string]bool // flow_turn_id -> 已投递，防重连重放
	closed bool
}

// New 构造引擎并载入已有绑定。
func New(deps Deps, entries []Entry) (*Engine, error) {
	if deps.Runtime == nil {
		return nil, fmt.Errorf("im: runtime is required")
	}
	if deps.Sessions == nil {
		return nil, fmt.Errorf("im: session writer is required")
	}
	if deps.DataDir == "" {
		return nil, fmt.Errorf("im: data dir is required")
	}
	idleTTL := deps.IdleTTL
	if idleTTL <= 0 {
		idleTTL = idleSessionTTL
	}
	e := &Engine{
		deps:    deps,
		idleTTL: idleTTL,
		entries: make(map[string]Entry, len(entries)),
		dedup:         NewDedup(0),
		subs:          make(map[string]context.CancelFunc),
		turns:         make(map[string]bool),
		renderers:     make(map[string]render.Renderer),
		editIntervals: make(map[string]time.Duration),
		pending:       make(map[string]*pendingTurn),
	}
	for _, entry := range entries {
		id := entry.Config.InstanceID()
		if _, dup := e.entries[id]; dup {
			return nil, fmt.Errorf("im: duplicate instance %s", id)
		}
		e.entries[id] = entry
	}
	store, err := NewBindingStore(filepath.Join(deps.DataDir, "im-sessions.json"))
	if err != nil {
		return nil, err
	}
	e.bindings = store
	return e, nil
}

// Start 为每个实例建立连接，并为已有绑定恢复事件订阅。
//
// 平台 Start 是阻塞的，所以每个实例一个 goroutine；连接错误只记日志不退出：
// 一个平台连不上不应该让另一个平台的会话一起停掉。
func (e *Engine) Start(ctx context.Context) error {
	e.ctx, e.cancel = context.WithCancel(ctx)

	instances := make([]string, 0, len(e.entries))
	for id := range e.entries {
		instances = append(instances, id)
	}
	sort.Strings(instances)

	for _, id := range instances {
		entry := e.entries[id]
		// 渲染器按能力选一次：平台强弱不同，选择结果在启动后不再变化。
		e.renderers[id] = render.Select(entry.Platform)
		e.editIntervals[id] = render.EditInterval(entry.Platform)
		e.wg.Add(1)
		go func(id string, entry Entry) {
			defer e.wg.Done()
			logging.Info("im: platform starting", map[string]any{
				"instance": id,
				"platform": entry.Platform.Name(),
			})
			if err := entry.Platform.Start(e.ctx, e); err != nil && e.ctx.Err() == nil {
				logging.Error("im: platform stopped", map[string]any{
					"instance": id,
					"error":    err.Error(),
				})
			}
		}(id, entry)
	}

	// 重启后主动消息仍要能投递：已有绑定重新挂上事件订阅。
	for _, b := range e.bindings.List() {
		if _, ok := e.entries[b.Instance]; !ok {
			continue
		}
		e.subscribe(b)
	}
	return nil
}

// Stop 关闭所有平台与订阅。
func (e *Engine) Stop() {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return
	}
	e.closed = true
	for _, cancel := range e.subs {
		cancel()
	}
	e.subs = map[string]context.CancelFunc{}
	e.mu.Unlock()

	if e.cancel != nil {
		e.cancel()
	}
	for _, entry := range e.entries {
		if err := entry.Platform.Stop(); err != nil {
			logging.Warn("im: platform stop failed", map[string]any{"error": err.Error()})
		}
	}
	e.wg.Wait()
}

// OnMessage 实现 port.Handler。
//
// 必须快速返回：平台回调的超时通常只有几秒，实际提交放到 goroutine 里。
func (e *Engine) OnMessage(ctx context.Context, m port.InboundMessage) {
	if e.dedup.Seen(m.EventID) {
		logging.Debug("im: duplicate message ignored", map[string]any{
			"instance": m.Instance,
			"event_id": m.EventID,
		})
		return
	}
	entry, ok := e.entries[m.Instance]
	if !ok {
		return
	}
	if !allows(entry.Config, m.User.ID, m.Chat.ChatID) {
		logging.Warn("im: message rejected by allow list", map[string]any{
			"instance": m.Instance,
			"user":     m.User.ID,
			"chat":     m.Chat.ChatID,
		})
		return
	}
	// 没有按钮能力的平台靠文本指令审批，先于普通输入处理。
	if verb, approvalID, ok := parseApprovalCommand(m.Text); ok {
		e.handleAction(ctx, port.InboundAction{
			Instance: m.Instance,
			Chat:     m.Chat,
			User:     m.User,
			Kind:     port.ActionKindButton,
			Data:     map[string]string{port.ButtonActionKey: verb + ":" + approvalID},
			EventID:  m.EventID,
		})
		return
	}
	if strings.EqualFold(strings.TrimSpace(m.Text), "/history") {
		e.handleHistory(ctx, entry, m)
		return
	}
	binding, sessionErr := e.ensureBinding(ctx, entry, m)
	if sessionErr != nil {
		logging.Error("im: open session failed", map[string]any{
			"instance": m.Instance,
			"error":    sessionErr.Error(),
		})
		e.sendText(ctx, entry, m.Chat, "无法建立会话，请稍后重试。")
		return
	}
	e.subscribe(binding)
	e.openTurn(ctx, entry, binding, m.Chat, m.User.ID)

	go e.runInput(ctx, entry, binding, m)
}

// OnAction 实现 port.Handler：按钮点击走审批回写。
func (e *Engine) OnAction(ctx context.Context, a port.InboundAction) {
	if _, ok := e.entries[a.Instance]; !ok {
		return
	}
	e.handleAction(ctx, a)
}

// idleSessionTTL 是一个 IM 会话在没有任何消息多久之后换新会话。
//
// 绑定本身是永久的（落盘、重启后仍在），但引擎上下文会随对话无限增长直到
// 压缩失效。空闲足够久说明这是一段新对话，换一个干净会话比继续塞更合适。
const idleSessionTTL = 6 * time.Hour

// ensureBinding 找到或新建 IM 会话对应的 FlowSession。
func (e *Engine) ensureBinding(ctx context.Context, entry Entry, m port.InboundMessage) (Binding, error) {
	scope := entry.Platform.SessionScope(m)
	if scope == "" {
		return Binding{}, fmt.Errorf("im: platform returned an empty session scope")
	}
	if b, ok := e.bindings.Get(m.Instance, scope); ok {
		if time.Since(b.UpdatedAt) < e.idleTTL {
			return b, nil
		}
		logging.Info("im: idle session rotated", map[string]any{
			"instance":        b.Instance,
			"flow_session_id": b.SessionID,
			"idle":            time.Since(b.UpdatedAt).String(),
		})
		_ = e.bindings.Drop(b.Instance, b.Scope)
	}
	source := "im:" + entry.Platform.Name() + ":" + m.Instance
	var session types.FlowSession
	var err error
	if creator, ok := e.deps.Runtime.(types.SessionCreatorWithSource); ok {
		// scope 就是来源侧的会话标识：群 + 用户 + 话题，能对回平台里那段对话。
		session, err = creator.CreateSessionWithSource(ctx, e.deps.FlowID, source, scope)
	} else if creator, ok := e.deps.Runtime.(types.SessionCreator); ok {
		session, err = creator.CreateSession(ctx, e.deps.FlowID)
	} else {
		return Binding{}, fmt.Errorf("im: runtime cannot create a session without running a turn")
	}
	if err != nil {
		return Binding{}, err
	}
	b := Binding{
		Instance:  m.Instance,
		Scope:     scope,
		SessionID: session.ID,
		ChatID:     m.Chat.ChatID,
		ChatType:   m.Chat.ChatType,
		ThreadID:   m.Chat.ThreadID,
		ReplyToken: m.Chat.ReplyToken,
	}
	if err := e.bindings.Put(b); err != nil {
		return Binding{}, err
	}
	logging.Info("im: session opened", map[string]any{
		"instance":         m.Instance,
		"flow_session_id":  session.ID,
		"scope":            scope,
	})
	return b, nil
}

// runInput 提交一轮输入。提交失败时区分"会话已失效"与其它错误：
// 前者丢弃绑定重开一次，后者只报错，避免在引擎故障时反复重建会话。
func (e *Engine) runInput(ctx context.Context, entry Entry, b Binding, m port.InboundMessage) {
	input := buildInput(m)
	blocks := buildBlocks(m)
	if input == "" && len(blocks) == 0 {
		return
	}
	err := e.submit(ctx, entry, b, input, blocks)
	if err == nil {
		return
	}
	// 引擎侧会话不存在（被清理、或换了工作区）时重建一次：
	// 绑定指向已消失的会话会让之后每一条消息都失败，用户只会看到一句报错。
	if isMissingSession(err) {
		if rebuilt, rerr := e.rebuildBinding(ctx, entry, m, b); rerr == nil {
			if rerr = e.submit(ctx, entry, rebuilt, input, blocks); rerr == nil {
				return
			}
		}
	}
	logging.Error("im: submit failed", map[string]any{
		"instance":        b.Instance,
		"flow_session_id": b.SessionID,
		"error":           err.Error(),
	})
	e.sendText(ctx, entry, m.Chat, "这一轮没能提交给引擎："+err.Error())
}

// rebuildBinding 丢掉失效绑定并开一个新会话。
func (e *Engine) rebuildBinding(ctx context.Context, entry Entry, m port.InboundMessage, old Binding) (Binding, error) {
	logging.Warn("im: bound session is gone, opening a new one", map[string]any{
		"instance":        old.Instance,
		"flow_session_id": old.SessionID,
	})
	if err := e.bindings.Drop(old.Instance, old.Scope); err != nil {
		return Binding{}, err
	}
	return e.ensureBinding(ctx, entry, m)
}

// isMissingSession 判断错误是否表示"这个 FlowSession 不存在"。
//
// 引擎把这类错误统一成 not found 一类文案；这里只做保守匹配，宁可漏判
// 也不要误判——误判会在引擎临时故障时反复重建会话。
func isMissingSession(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "not found") || strings.Contains(msg, "no such session")
}

// submit 提交流程：优先异步受理，引擎不支持时退回同步执行。
func (e *Engine) submit(ctx context.Context, entry Entry, b Binding, input string, blocks []types.ContextBlock) error {
	if async, ok := e.deps.Runtime.(types.AsyncFlowRuntime); ok {
		_, err := async.SubmitInput(ctx, b.SessionID, input, blocks)
		return err
	}
	rich, ok := e.deps.Runtime.(types.RichFlowRuntime)
	if !ok {
		return fmt.Errorf("im: runtime does not accept input")
	}
	result, err := rich.HandleInputWithContext(ctx, b.SessionID, input, blocks)
	if err != nil {
		return err
	}
	// 同步模式下这一轮已经跑完，事件流仍会记录，投递仍由订阅完成。
	_ = result
	return nil
}

// subscribe 为一个 FlowSession 挂上事件订阅，同一会话只挂一次。
func (e *Engine) subscribe(b Binding) {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return
	}
	if _, running := e.subs[b.SessionID]; running {
		e.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(e.ctx)
	e.subs[b.SessionID] = cancel
	e.mu.Unlock()

	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		defer func() {
			e.mu.Lock()
			delete(e.subs, b.SessionID)
			e.mu.Unlock()
		}()
		events, err := e.deps.Sessions.Subscribe(ctx, b.SessionID, b.LastSeq)
		if err != nil {
			logging.Warn("im: subscribe failed", map[string]any{
				"flow_session_id": b.SessionID,
				"error":           err.Error(),
			})
			return
		}
		for event := range events {
			e.handleEvent(ctx, b, event)
			e.bindings.SetLastSeq(b.Instance, b.Scope, event.Seq)
		}
	}()
}

// replyText 取本轮该发给用户的文本：优先 reply，为空时回落到第一条 delivery。
//
// deliveries 是后台 Team 的结论，引擎在 intermediate 时会把结论转进去而清空
// reply；只读 reply 会丢掉真正的结果。
func replyText(payload map[string]any) string {
	if s, ok := payload["reply"].(string); ok && strings.TrimSpace(s) != "" {
		return s
	}
	raw, ok := payload["deliveries"].([]any)
	if !ok {
		if typed, ok := payload["deliveries"].([]map[string]any); ok {
			for _, item := range typed {
				if s, ok := item["text"].(string); ok && strings.TrimSpace(s) != "" {
					return s
				}
			}
		}
		return ""
	}
	for _, item := range raw {
		fields, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if s, ok := fields["text"].(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

func (e *Engine) sendText(ctx context.Context, entry Entry, target port.ChatTarget, text string) {
	if _, err := entry.Platform.Send(ctx, target, port.Message{Text: text}); err != nil {
		logging.Warn("im: send failed", map[string]any{
			"instance": target.Instance,
			"chat":     target.ChatID,
			"error":    err.Error(),
		})
	}
}

// allows 判断发送者或会话是否在白名单里：两者任一命中即放行。
//
// 群场景下允许按群授权（整群可用），私聊场景下按人授权。
func allows(cfg types.IMConfig, userID, chatID string) bool {
	for _, item := range cfg.Allow {
		if item == "*" {
			return true
		}
		if userID != "" && strings.EqualFold(item, userID) {
			return true
		}
		if chatID != "" && strings.EqualFold(item, chatID) {
			return true
		}
	}
	return false
}
