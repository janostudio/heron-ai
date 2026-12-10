package core

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/internal/transport/im/port"
	"github.com/heron-ai/heron-engine/internal/transport/im/port/testkit"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// ---- 引擎替身 ----

type fakeRuntime struct {
	mu        sync.Mutex
	created   int
	submitted []string
	sessions  map[string]bool
	failNext  error
	sources   []string
}

func newFakeRuntime() *fakeRuntime {
	return &fakeRuntime{sessions: map[string]bool{}}
}

func (r *fakeRuntime) Start(ctx context.Context, req types.StartFlowRequest) (types.FlowTurnResult, error) {
	return types.FlowTurnResult{}, errors.New("not used")
}

func (r *fakeRuntime) HandleInput(ctx context.Context, sessionID, input string) (types.FlowTurnResult, error) {
	return types.FlowTurnResult{}, errors.New("not used")
}

func (r *fakeRuntime) Resume(ctx context.Context, sessionID, input string) (types.FlowTurnResult, error) {
	return types.FlowTurnResult{}, errors.New("not used")
}

func (r *fakeRuntime) Cancel(ctx context.Context, sessionID string) error { return nil }

func (r *fakeRuntime) Status(ctx context.Context, sessionID string) (types.FlowSession, error) {
	return types.FlowSession{ID: sessionID}, nil
}

func (r *fakeRuntime) CreateSession(ctx context.Context, flowID string) (types.FlowSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.created++
	id := "fs_test_session"
	r.sessions[id] = true
	return types.FlowSession{ID: id}, nil
}

// CreateSessionWithSource 让引擎记录会话来源：列表靠它区别人在什么入口发起。
func (r *fakeRuntime) CreateSessionWithSource(ctx context.Context, flowID, source, sourceRef string) (types.FlowSession, error) {
	r.mu.Lock()
	r.sources = append(r.sources, source+"|"+sourceRef)
	r.mu.Unlock()
	return r.CreateSession(ctx, flowID)
}

func (r *fakeRuntime) SubmitInput(ctx context.Context, sessionID, input string, blocks []types.ContextBlock) (types.FlowTurnResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failNext != nil {
		err := r.failNext
		r.failNext = nil
		return types.FlowTurnResult{}, err
	}
	r.submitted = append(r.submitted, sessionID+"|"+input)
	return types.FlowTurnResult{Session: types.FlowSession{ID: sessionID}, Queued: true}, nil
}

func (r *fakeRuntime) submittedInputs() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.submitted))
	copy(out, r.submitted)
	return out
}

// ---- 会话写入器替身 ----

type fakeSub struct {
	ch     chan storage.SessionEvent
	closed bool
}

type fakeWriter struct {
	mu   sync.Mutex
	subs map[string][]*fakeSub
}

func newFakeWriter() *fakeWriter {
	return &fakeWriter{subs: map[string][]*fakeSub{}}
}

func (w *fakeWriter) Append(ctx context.Context, sessionID string, layer storage.EventLayer, event storage.SessionEvent) (storage.SessionEvent, error) {
	return event, nil
}

func (w *fakeWriter) Replay(ctx context.Context, sessionID string) (*storage.SessionReplay, error) {
	return &storage.SessionReplay{SessionID: sessionID}, nil
}

func (w *fakeWriter) Subscribe(ctx context.Context, sessionID string, afterSeq int64) (<-chan storage.SessionEvent, error) {
	sub := &fakeSub{ch: make(chan storage.SessionEvent, 8)}
	w.mu.Lock()
	w.subs[sessionID] = append(w.subs[sessionID], sub)
	w.mu.Unlock()
	// 真实实现在 ctx 取消时关闭 channel；不关的话引擎 Stop 会一直等订阅退出。
	go func() {
		<-ctx.Done()
		w.mu.Lock()
		if !sub.closed {
			sub.closed = true
			close(sub.ch)
		}
		w.mu.Unlock()
	}()
	return sub.ch, nil
}

func (w *fakeWriter) emit(sessionID string, ev storage.SessionEvent) {
	w.mu.Lock()
	subs := append([]*fakeSub(nil), w.subs[sessionID]...)
	w.mu.Unlock()
	for _, sub := range subs {
		w.mu.Lock()
		closed := sub.closed
		w.mu.Unlock()
		if !closed {
			sub.ch <- ev
		}
	}
}

func (w *fakeWriter) subscriberCount(sessionID string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.subs[sessionID])
}

// ---- 测试工具 ----

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func newTestEngine(t *testing.T, rt *fakeRuntime, w *fakeWriter, fp *testkit.FakePlatform, allow ...string) (*Engine, string) {
	t.Helper()
	return newTestEngineWithTTL(t, rt, w, fp, 0, allow...)
}

func newTestEngineWithTTL(t *testing.T, rt *fakeRuntime, w *fakeWriter, fp *testkit.FakePlatform, ttl time.Duration, allow ...string) (*Engine, string) {
	t.Helper()
	dir := t.TempDir()
	cfg := types.IMConfig{
		Platform:    fp.Name(),
		Credentials: map[string]string{"k": "v"},
		Allow:       allow,
	}
	engine, err := New(Deps{Runtime: rt, Sessions: w, DataDir: dir, IdleTTL: ttl}, []Entry{{Config: cfg, Platform: fp}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := engine.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(engine.Stop)
	// 平台连接是异步建立的：handler 设置之前发出的消息会被丢弃，测试先等它起来。
	waitFor(t, "platform started", fp.Started)
	// 引擎按实例 ID 索引平台，实例 ID 由配置算出来，测试必须用它而不是猜一个。
	return engine, cfg.InstanceID()
}

func textInbound(instance, user, chat, text, eventID string) port.InboundMessage {
	return port.InboundMessage{
		Instance: instance,
		Chat:     port.ChatTarget{Instance: instance, ChatID: chat, ChatType: "p2p"},
		User:     port.User{ID: user},
		Text:     text,
		EventID:  eventID,
	}
}

// lastText 返回最后一条发出的文本，用于断言"用户最终看到什么"。
func lastText(fp *testkit.FakePlatform) string {
	msgs := fp.SentMessages()
	if len(msgs) == 0 {
		return ""
	}
	return msgs[len(msgs)-1].Msg.Text
}

func turnEnded(sessionID, turnID, reply string, intermediate bool) storage.SessionEvent {
	return storage.SessionEvent{
		EventHeader: types.EventHeader{
			Seq:           10,
			Type:          types.EventFlowTurnEnded,
			FlowSessionID: sessionID,
			FlowTurnID:    turnID,
		},
		Payload: map[string]any{
			"reply":        reply,
			"intermediate": intermediate,
			"origin":       "user",
		},
	}
}

// ---- 用例 ----

// 一条消息应当：建会话、提交一轮、把 turn 的终态发回平台。
func TestEngineSubmitsAndDelivers(t *testing.T) {
	rt := newFakeRuntime()
	w := newFakeWriter()
	fp := testkit.New("fake", port.CapMarkdown)
	engine, instance := newTestEngine(t, rt, w, fp, "ou_alice")

	fp.Emit(textInbound(instance, "ou_alice", "oc_chat", "你好", "om_1"))

	waitFor(t, "submit", func() bool { return len(rt.submittedInputs()) == 1 })
	waitFor(t, "subscription", func() bool { return w.subscriberCount("fs_test_session") == 1 })

	w.emit("fs_test_session", turnEnded("fs_test_session", "ft_1", "你好，我在。", false))

	waitFor(t, "delivery", func() bool { return lastText(fp) == "你好，我在。" })
	if got := lastText(fp); got != "你好，我在。" {
		t.Fatalf("delivered text = %q", got)
	}
	_ = engine
}

// 中间态不是结论，不应投递。
func TestEngineSkipsIntermediate(t *testing.T) {
	rt := newFakeRuntime()
	w := newFakeWriter()
	fp := testkit.New("fake")
	_, instance := newTestEngine(t, rt, w, fp, "ou_alice")

	fp.Emit(textInbound(instance, "ou_alice", "oc_chat", "跑个长任务", "om_1"))
	waitFor(t, "subscription", func() bool { return w.subscriberCount("fs_test_session") == 1 })

	w.emit("fs_test_session", turnEnded("fs_test_session", "ft_1", "已转给执行侧", true))
	time.Sleep(80 * time.Millisecond)
	for _, sent := range fp.SentMessages() {
		if sent.Msg.Text == "已转给执行侧" {
			t.Fatalf("intermediate turn must not be delivered as an answer")
		}
	}
}

// 平台重推同一事件时只处理一次。
func TestEngineDedupsByEventID(t *testing.T) {
	rt := newFakeRuntime()
	w := newFakeWriter()
	fp := testkit.New("fake")
	_, instance := newTestEngine(t, rt, w, fp, "ou_alice")

	in := textInbound(instance, "ou_alice", "oc_chat", "你好", "om_same")
	fp.Emit(in)
	waitFor(t, "first submit", func() bool { return len(rt.submittedInputs()) == 1 })
	fp.Emit(in)
	time.Sleep(50 * time.Millisecond)
	if n := len(rt.submittedInputs()); n != 1 {
		t.Fatalf("duplicate event submitted %d times", n)
	}
}

// 白名单外的发送者既不建会话也不提交。
func TestEngineRejectsUnauthorizedUser(t *testing.T) {
	rt := newFakeRuntime()
	w := newFakeWriter()
	fp := testkit.New("fake")
	_, instance := newTestEngine(t, rt, w, fp, "ou_alice")

	fp.Emit(textInbound(instance, "ou_bob", "oc_chat", "你好", "om_1"))
	time.Sleep(50 * time.Millisecond)
	if n := len(rt.submittedInputs()); n != 0 {
		t.Fatalf("unauthorized user must not be submitted, got %d", n)
	}
	if rt.created != 0 {
		t.Fatalf("unauthorized user must not create a session")
	}
}

// 群聊按"群 + 用户"隔离：两个人各自一个 FlowSession。
func TestSessionScopeSplitsGroupMembers(t *testing.T) {
	fp := testkit.New("fake")
	scopeA := fp.SessionScope(port.InboundMessage{Chat: port.ChatTarget{ChatID: "oc_g", ChatType: "group"}, User: port.User{ID: "u1"}})
	scopeB := fp.SessionScope(port.InboundMessage{Chat: port.ChatTarget{ChatID: "oc_g", ChatType: "group"}, User: port.User{ID: "u2"}})
	if scopeA == scopeB {
		t.Fatalf("group members must not share a scope: %q", scopeA)
	}
}

// 绑定指向一个已不存在的会话时，重建一次并继续，而不是每句都报错。
func TestEngineRebuildsMissingSession(t *testing.T) {
	rt := newFakeRuntime()
	w := newFakeWriter()
	fp := testkit.New("fake")
	engine, instance := newTestEngine(t, rt, w, fp, "ou_alice")

	fp.Emit(textInbound(instance, "ou_alice", "oc_chat", "第一条", "om_1"))
	waitFor(t, "first submit", func() bool { return len(rt.submittedInputs()) == 1 })

	// 模拟引擎侧会话被清理：下一次提交报 not found。
	rt.mu.Lock()
	rt.failNext = errors.New("session not found")
	rt.mu.Unlock()

	fp.Emit(textInbound(instance, "ou_alice", "oc_chat", "第二条", "om_2"))
	waitFor(t, "resubmit after rebuild", func() bool { return len(rt.submittedInputs()) >= 2 })

	rt.mu.Lock()
	created := rt.created
	rt.mu.Unlock()
	if created < 2 {
		t.Fatalf("expected a new flow session after a missing one, created=%d", created)
	}
	_ = engine
}

// 绑定不是"永久上下文"：空闲超过阈值就换一个新会话。
func TestEngineRotatesIdleSession(t *testing.T) {
	rt := newFakeRuntime()
	w := newFakeWriter()
	fp := testkit.New("fake")
	// 阈值压到 0：任何间隔都算"很久没说话"，避免测试等真实时长。
	_, instance := newTestEngineWithTTL(t, rt, w, fp, time.Nanosecond, "ou_alice")

	fp.Emit(textInbound(instance, "ou_alice", "oc_chat", "第一句", "om_1"))
	waitFor(t, "first session", func() bool {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		return rt.created >= 1
	})
	time.Sleep(2 * time.Millisecond)

	fp.Emit(textInbound(instance, "ou_alice", "oc_chat", "第二句", "om_2"))
	waitFor(t, "session rotation", func() bool {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		return rt.created >= 2
	})
}

// 建会话时带上来源与来源侧会话标识，页面才能把它和平台里的对话对上。
func TestEngineRecordsSessionSource(t *testing.T) {
	rt := newFakeRuntime()
	w := newFakeWriter()
	fp := testkit.New("fake")
	_, instance := newTestEngine(t, rt, w, fp, "ou_alice")

	fp.Emit(textInbound(instance, "ou_alice", "oc_chat", "你好", "om_1"))
	waitFor(t, "session created", func() bool {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		return len(rt.sources) == 1
	})

	rt.mu.Lock()
	got := rt.sources[0]
	rt.mu.Unlock()
	if got != "im:fake:"+instance+"|oc_chat" {
		t.Fatalf("source = %q", got)
	}
}
