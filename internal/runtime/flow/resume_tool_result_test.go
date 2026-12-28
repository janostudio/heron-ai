package flow

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/agent"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// memoryTranscripts is the conversation store the flow writes a finished Team
// call into. Only the operations ResumeForToolResult needs are implemented.
type memoryTranscripts struct {
	mu          sync.Mutex
	transcripts map[string]types.AgentTranscript
}

func newMemoryTranscripts() *memoryTranscripts {
	return &memoryTranscripts{transcripts: make(map[string]types.AgentTranscript)}
}

func (s *memoryTranscripts) Save(_ context.Context, transcript types.AgentTranscript) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.transcripts[transcript.ID] = transcript
	return nil
}

func (s *memoryTranscripts) Load(_ context.Context, id string) (*types.AgentTranscript, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	transcript, ok := s.transcripts[id]
	if !ok {
		return nil, errTranscriptMissing
	}
	return &transcript, nil
}

type transcriptMissingError struct{}

func (transcriptMissingError) Error() string { return "transcript not found" }

var errTranscriptMissing = transcriptMissingError{}

// 上游 Team 交回结果时，它要作为 tool 消息进入调用方的对话，而不是又一条
// 用户消息——否则模型会把"我的调用返回了"重新理解成"用户又问了一遍"。
func TestResumeForToolResultAppendsToolResult(t *testing.T) {
	recorder := &inputRecordingTeamRuntime{}
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(testDefinitions(), recorder, writer, nil)
	transcripts := newMemoryTranscripts()
	rt.SetTranscriptStore(transcripts)

	session := seedMailboxSession(t, rt, "fs-tool", types.SessionIdle)
	id := callerTranscriptID(session.ID, "default", "coordinator")
	require.NoError(t, transcripts.Save(context.Background(), types.AgentTranscript{
		ID:            id,
		FlowSessionID: session.ID,
		TeamID:        "default",
		CallID:        "coordinator",
		Messages: []types.Message{
			{Role: "system", Content: "sys"},
			{Role: "user", Content: "查看cls线上日志"},
			{Role: "assistant", Content: `{"tool":"Team"}`},
			{Role: "tool", ToolCallID: "c1", Content: `{"status":"accepted"}`},
		},
		UpdatedAt: time.Now().UTC(),
	}))

	err := rt.ResumeForToolResult(context.Background(), session.ID, TeamResultSignal{
		TaskID:     "task-1",
		TeamID:     "owner",
		CallerTeam: "default",
		CallID:     "coordinator",
		Status:     "done",
		Reply:      "最近一天 5,945,696 条请求",
	})

	require.NoError(t, err)
	stored, loadErr := transcripts.Load(context.Background(), id)
	require.NoError(t, loadErr)
	require.Len(t, stored.Messages, 6, "结果追加两条：一次 Collect 调用 + 它的 tool 结果")

	call := stored.Messages[4]
	require.Equal(t, "assistant", call.Role)
	require.Len(t, call.ToolCalls, 1)
	require.Equal(t, "Collect", call.ToolCalls[0].Name)

	result := stored.Messages[5]
	require.Equal(t, "tool", result.Role, "结果必须是 tool 消息，不是 user 消息")
	require.Equal(t, call.ToolCalls[0].ID, result.ToolCallID, "call 与结果必须配对")
	require.Contains(t, result.Content, "5,945,696")

	require.NotEmpty(t, recorder.recorded(), "结果回来后要把 loop 重新跑起来")

	originBlock := recorder.blockOfKind(types.ContextBlockTurnOrigin)
	require.NotNil(t, originBlock, "结果回流回合要让模型知道这一轮是在转述派出去的结果")
	require.Contains(t, originBlock.Text, "relay that conclusion")

	envBlock := recorder.blockOfKind(types.ContextBlockSessionEnv)
	require.NotNil(t, envBlock, "会话身份要随每轮注入，模型才能直接说出自己的临时目录")
	require.Contains(t, envBlock.Text, session.ID)
	require.Contains(t, envBlock.Text, ".agents/data/sessions/"+session.ID+"/tmp")
}

// 普通回合派发了后台 Team 任务后应按正常回合收尾为 idle；否则结果回调
// 等不到 idle，会话与结果都卡在 waiting_tool。
func TestOrdinaryTurnStaysIdleWithBackgroundTask(t *testing.T) {
	ctx := context.Background()
	files := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(files)
	tasks := agent.NewFileToolTaskStore(files)
	rt := newTestRuntime(testDefinitions(), &inputRecordingTeamRuntime{}, writer, nil)
	rt.SetTaskStore(tasks)

	session := seedMailboxSession(t, rt, "fs-background-task", types.SessionIdle)
	require.NoError(t, tasks.Save(ctx, types.ToolTask{
		ID:            "task-bg",
		FlowSessionID: session.ID,
		ToolName:      types.ToolNameTeamRun,
		Status:        types.ToolTaskRunning,
		CreatedAt:     time.Now().UTC(),
		UpdatedAt:     time.Now().UTC(),
	}))

	result, err := rt.HandleInput(ctx, session.ID, "hello")
	require.NoError(t, err)
	require.Equal(t, types.SessionIdle, result.Session.Status,
		"a background Team task must not turn an ordinary turn into waiting_tool")
	loaded, err := rt.loadSession(ctx, session.ID)
	require.NoError(t, err)
	require.Equal(t, types.SessionIdle, loaded.Status)
}

// waiting_tool 不是"会话忙"：它表示没有回合在跑、正在等 Tool 任务的结果。
// 结果到达就应该启动调用方回合，不能等到超时后把结果无声丢在转录里。
func TestResumeForToolResultRunsWhenSessionWaitingTool(t *testing.T) {
	recorder := &inputRecordingTeamRuntime{}
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(testDefinitions(), recorder, writer, nil)
	transcripts := newMemoryTranscripts()
	rt.SetTranscriptStore(transcripts)

	session := seedMailboxSession(t, rt, "fs-waiting-tool", types.SessionWaitingTool)
	id := callerTranscriptID(session.ID, "default", "coordinator")
	require.NoError(t, transcripts.Save(context.Background(), types.AgentTranscript{
		ID:            id,
		FlowSessionID: session.ID,
		TeamID:        "default",
		CallID:        "coordinator",
		Messages: []types.Message{
			{Role: "system", Content: "sys"},
			{Role: "user", Content: "查看线上日志"},
		},
	}))

	err := rt.ResumeForToolResult(context.Background(), session.ID, TeamResultSignal{
		TaskID:     "task-1",
		TeamID:     "owner",
		CallerTeam: "default",
		CallID:     "coordinator",
		Status:     "done",
		Reply:      "调查完成",
	})

	require.NoError(t, err)
	stored, loadErr := transcripts.Load(context.Background(), id)
	require.NoError(t, loadErr)
	require.Len(t, stored.Messages, 4)
	require.Equal(t, "tool", stored.Messages[3].Role)
	require.NotEmpty(t, recorder.recorded(), "waiting_tool 会话收到结果后应立即重跑调用方回合")
}

// 会话正忙时不打断：结果留在任务记录上，下一回合再读。
func TestResumeForToolResultSkipsBusySession(t *testing.T) {
	recorder := &inputRecordingTeamRuntime{}
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(testDefinitions(), recorder, writer, nil)
	transcripts := newMemoryTranscripts()
	rt.SetTranscriptStore(transcripts)

	session := seedMailboxSession(t, rt, "fs-busy", types.SessionRunning)
	id := callerTranscriptID(session.ID, "default", "coordinator")
	require.NoError(t, transcripts.Save(context.Background(), types.AgentTranscript{
		ID:            id,
		FlowSessionID: session.ID,
		TeamID:        "default",
		CallID:        "coordinator",
		Messages: []types.Message{
			{Role: "system", Content: "sys"},
			{Role: "user", Content: "查看cls线上日志"},
		},
	}))

	// 会话忙时用短超时退出等待，验证"落盘但不跑回合"。
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	err := rt.ResumeForToolResult(ctx, session.ID, TeamResultSignal{
		TaskID: "task-1", CallerTeam: "default", CallID: "coordinator", Status: "done", Reply: "x",
	})

	require.NoError(t, err)
	stored, _ := transcripts.Load(context.Background(), id)
	require.Len(t, stored.Messages, 4, "忙的时候也要落盘：回调只触发一次，丢了就永远丢了")
	require.Equal(t, "tool", stored.Messages[3].Role)
	require.Empty(t, recorder.recorded(), "但不启动回合")
}

// 没有转录就无处可写：不静默创建一份空对话。
func TestResumeForToolResultWithoutTranscript(t *testing.T) {
	recorder := &inputRecordingTeamRuntime{}
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(testDefinitions(), recorder, writer, nil)
	transcripts := newMemoryTranscripts()
	rt.SetTranscriptStore(transcripts)

	session := seedMailboxSession(t, rt, "fs-none", types.SessionIdle)

	err := rt.ResumeForToolResult(context.Background(), session.ID, TeamResultSignal{
		TaskID: "task-1", CallerTeam: "default", CallID: "coordinator", Status: "done", Reply: "x",
	})

	require.NoError(t, err)
	require.Empty(t, recorder.recorded())
}

// 调用方的 turn 还在跑时后台任务先完成：它的 transcript 要等 turn 收尾才
// 落盘。完成回调只触发一次，结果必须等转录出现后再写，不能当场丢掉。
func TestResumeForToolResultWaitsForCallerTranscript(t *testing.T) {
	recorder := &inputRecordingTeamRuntime{}
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(testDefinitions(), recorder, writer, nil)
	transcripts := newMemoryTranscripts()
	rt.SetTranscriptStore(transcripts)

	session := seedMailboxSession(t, rt, "fs-transcript-late", types.SessionRunning)
	id := callerTranscriptID(session.ID, "default", "coordinator")

	go func() {
		time.Sleep(100 * time.Millisecond)
		_ = transcripts.Save(context.Background(), types.AgentTranscript{
			ID:            id,
			FlowSessionID: session.ID,
			TeamID:        "default",
			CallID:        "coordinator",
			Messages: []types.Message{
				{Role: "system", Content: "sys"},
				{Role: "user", Content: "排查 nightly 报告失败"},
			},
		})
		updated := session
		updated.Status = types.SessionIdle
		updated.UpdatedAt = time.Now().UTC()
		_ = rt.appendSessionEvent(context.Background(), session.ID, storage.SessionEvent{
			EventHeader: types.EventHeader{Type: types.EventFlowSessionUpdated, FlowSessionID: session.ID},
			Payload:     map[string]any{"session": updated},
		})
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := rt.ResumeForToolResult(ctx, session.ID, TeamResultSignal{
		TaskID:     "task-1",
		TeamID:     "owner",
		CallerTeam: "default",
		CallID:     "coordinator",
		Status:     "done",
		Reply:      "报告在第 3 行中断",
	})
	require.NoError(t, err)

	stored, loadErr := transcripts.Load(context.Background(), id)
	require.NoError(t, loadErr)
	require.Len(t, stored.Messages, 4, "转录落盘后结果要追加进去")
	require.Equal(t, "tool", stored.Messages[3].Role)
	require.NotEmpty(t, recorder.recorded(), "结果写入后要重跑调用方回合")
}

// 同一个 Team 在同一个会话里一次只跑一轮：它是单一执行单元。第二个调用不是
// 冲突，是排队 —— 它等第一轮腾出执行槽再跑，而不是拿着"already running"回去
// 让调用方以为活没干。
func TestRunTeamWaitsForBusyInstance(t *testing.T) {
	recorder := &inputRecordingTeamRuntime{}
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(testDefinitions(), recorder, writer, nil)
	session := seedMailboxSession(t, rt, "fs-busy-team", types.SessionIdle)

	require.True(t, rt.tryMarkTeamBusy(session.ID, "default"))

	type result struct {
		outcome types.TeamCallOutcome
		err     error
	}
	done := make(chan result, 1)
	go func() {
		outcome, err := rt.RunTeam(context.Background(), types.TeamCallSpec{
			FlowSessionID: session.ID,
			CallerTeam:    "default",
			TeamID:        "default",
			Item:          "再跑一次",
		})
		done <- result{outcome: outcome, err: err}
	}()

	// 槽还被占着：派发必须挂住，而不是立刻带着失败返回。
	select {
	case got := <-done:
		t.Fatalf("dispatch returned while the instance was held: %+v", got)
	case <-time.After(300 * time.Millisecond):
	}

	rt.clearTeamBusy(session.ID, "default")

	select {
	case got := <-done:
		require.NoError(t, got.err)
		require.NotContains(t, got.outcome.Error, "already running",
			"排队结束后不能再报冲突")
	case <-time.After(5 * time.Second):
		t.Fatal("dispatch did not proceed after the instance was released")
	}
}

// 等待不能无限期：调用方取消时立刻返回，且错误说清是取消而不是冲突。
func TestRunTeamStopsWaitingWhenContextEnds(t *testing.T) {
	recorder := &inputRecordingTeamRuntime{}
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(testDefinitions(), recorder, writer, nil)
	session := seedMailboxSession(t, rt, "fs-busy-cancelled", types.SessionIdle)

	require.True(t, rt.tryMarkTeamBusy(session.ID, "default"))
	defer rt.clearTeamBusy(session.ID, "default")

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()

	outcome, err := rt.RunTeam(ctx, types.TeamCallSpec{
		FlowSessionID: session.ID,
		CallerTeam:    "default",
		TeamID:        "default",
		Item:          "再跑一次",
	})

	require.NoError(t, err)
	require.Equal(t, "failed", outcome.Status)
	require.NotContains(t, outcome.Error, "already running",
		"取消导致的失败不能伪装成并发冲突")
	require.ErrorIs(t, ctx.Err(), context.DeadlineExceeded)
}

// 目录只投影调用方自己的出边：模型看到的是"我在这个位置能派谁"，不是整张图。
func TestListTeamsReturnsCallerEdges(t *testing.T) {
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(testDefinitions(), &inputRecordingTeamRuntime{}, writer, nil)
	session := seedMailboxSession(t, rt, "fs-catalog", types.SessionIdle)

	entries, err := rt.ListTeams(context.Background(), types.TeamCatalogSpec{
		FlowSessionID: session.ID,
		CallerTeam:    "default",
	})

	require.NoError(t, err)
	require.Len(t, entries, 1, "default 只能派 verify")
	require.Equal(t, "verify", entries[0].TeamID)
}

// 叶子 Team 没有出边：can_activate 不声明就是不受限，目录列出 Flow 内可派发的
// 全部 Team；声明了空/受限范围时才只投影自己声明的边。
func TestListTeamsUnrestrictedForLeafTeam(t *testing.T) {
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(testDefinitions(), &inputRecordingTeamRuntime{}, writer, nil)
	session := seedMailboxSession(t, rt, "fs-catalog-leaf", types.SessionIdle)

	entries, err := rt.ListTeams(context.Background(), types.TeamCatalogSpec{
		FlowSessionID: session.ID,
		CallerTeam:    "verify",
	})

	require.NoError(t, err)
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.TeamID)
	}
	require.ElementsMatch(t, []string{"default", "verify"}, names)
}

// 完成回调可能对同一个任务触发多次（进程重启会重扫终态任务）。转录本身就是
// 队列的账本：同一个 task 只进一次，第二次调用必须是 no-op，否则会追加两对
// Collect 并把回合跑两遍。
func TestResumeForToolResultIsIdempotent(t *testing.T) {
	recorder := &inputRecordingTeamRuntime{}
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(testDefinitions(), recorder, writer, nil)
	transcripts := newMemoryTranscripts()
	rt.SetTranscriptStore(transcripts)

	session := seedMailboxSession(t, rt, "fs-idem", types.SessionIdle)
	id := callerTranscriptID(session.ID, "default", "coordinator")
	require.NoError(t, transcripts.Save(context.Background(), types.AgentTranscript{
		ID:            id,
		FlowSessionID: session.ID,
		TeamID:        "default",
		CallID:        "coordinator",
		Messages: []types.Message{
			{Role: "system", Content: "sys"},
			{Role: "user", Content: "查主分支"},
			{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "c0", Name: "Team"}}},
			{Role: "tool", ToolCallID: "c0", Content: `{"status":"accepted"}`},
		},
	}))

	signal := TeamResultSignal{
		TaskID: "task-9", CallerTeam: "default", CallID: "coordinator", Status: "done", Reply: "master",
	}
	require.NoError(t, rt.ResumeForToolResult(context.Background(), session.ID, signal))
	first, _ := transcripts.Load(context.Background(), id)
	require.Len(t, first.Messages, 6, "第一次追加一对")

	require.NoError(t, rt.ResumeForToolResult(context.Background(), session.ID, signal))
	second, _ := transcripts.Load(context.Background(), id)
	require.Len(t, second.Messages, 6, "重复投递不再追加")
}

// 被调用方的结果回到调用方时，调用方声明了 flow_records，那条记录必须落进
// 本轮的记录窗口。窗口若按"收到结果的那一刻"起算，刚产出的记录会因为它早
// 了几百毫秒而被丢掉：调用方拿到了空输入，展示层也收不到 B→A 的消费边
// （A→B fixture，2026-10-28 实测无 session.record.consumed）。
func TestResumeForToolResultKeepsRecordsPublishedAfterDispatch(t *testing.T) {
	fileStore := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(fileStore)
	evidence := storage.NewJSONLEvidenceStore(fileStore)

	recorder := &inputRecordingTeamRuntime{}
	defs := testDefinitions()
	defs.Flow.Teams["default"] = types.FlowTeamBinding{
		ID:     "default",
		TeamID: "default-team",
		Inputs: types.InputSpec{FlowRecords: []string{"OwnerReply"}},
	}
	rt := newTestRuntime(defs, recorder, writer, evidence)
	transcripts := newMemoryTranscripts()
	rt.SetTranscriptStore(transcripts)

	session := seedMailboxSession(t, rt, "fs-scope", types.SessionIdle)

	dispatched := time.Now().UTC().Add(-time.Minute)
	require.NoError(t, evidence.Publish(context.Background(), session.ID, types.SharedRecord{
		RecordID:  "stale-1",
		Name:      "StaleReply",
		Kind:      "agent_result",
		Scope:     types.RecordScopeFlow,
		Status:    types.RecordActive,
		Revision:  1,
		Summary:   "上一轮的结论",
		CreatedAt: dispatched.Add(-time.Minute),
	}))
	require.NoError(t, evidence.Publish(context.Background(), session.ID, types.SharedRecord{
		RecordID:  "fresh-1",
		Name:      "OwnerReply",
		Kind:      "agent_result",
		Scope:     types.RecordScopeFlow,
		Status:    types.RecordActive,
		Revision:  1,
		Summary:   "版本号是 v9.9.9。",
		CreatedAt: dispatched.Add(30 * time.Second),
	}))

	tasks := &memoryTaskStore{}
	tasks.tasks = []types.ToolTask{{
		ID: "task-scope", FlowSessionID: session.ID, ToolCallID: "c0",
		ToolName: types.ToolNameTeamRun, Status: types.ToolTaskCompleted, CreatedAt: dispatched,
	}}
	rt.SetTaskStore(tasks)

	id := callerTranscriptID(session.ID, "default", "coordinator")
	require.NoError(t, transcripts.Save(context.Background(), types.AgentTranscript{
		ID:            id,
		FlowSessionID: session.ID,
		TeamID:        "default",
		CallID:        "coordinator",
		Messages: []types.Message{
			{Role: "system", Content: "sys"},
			{Role: "user", Content: "查一下版本号"},
			{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "c0", Name: "Team"}}},
			{Role: "tool", ToolCallID: "c0", Content: `{"status":"accepted"}`},
		},
	}))

	require.NoError(t, rt.ResumeForToolResult(context.Background(), session.ID, TeamResultSignal{
		TaskID: "task-scope", CallerTeam: "default", CallID: "coordinator",
		Status: "done", Reply: "版本号是 v9.9.9。",
	}))

	recorder.mu.Lock()
	seen := append([]string(nil), recorder.records...)
	recorder.mu.Unlock()
	require.Contains(t, seen, "OwnerReply",
		"派发之后产出的记录必须进入调用方本轮窗口")
	require.NotContains(t, seen, "StaleReply",
		"派发之前的记录仍要挡在外面，否则上一轮的结论会当成本轮事实")
}

// A model-issued Collect call that only returned a pending status must not
// suppress the runtime's later delivery of the real result.
func TestResumeForToolResultDeliversAfterPendingCollect(t *testing.T) {
	recorder := &inputRecordingTeamRuntime{}
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(testDefinitions(), recorder, writer, nil)
	transcripts := newMemoryTranscripts()
	rt.SetTranscriptStore(transcripts)

	session := seedMailboxSession(t, rt, "fs-pending-collect", types.SessionIdle)
	id := callerTranscriptID(session.ID, "default", "coordinator")
	require.NoError(t, transcripts.Save(context.Background(), types.AgentTranscript{
		ID:            id,
		FlowSessionID: session.ID,
		TeamID:        "default",
		CallID:        "coordinator",
		Messages: []types.Message{
			{Role: "system", Content: "sys"},
			{Role: "user", Content: "查主分支"},
			{Role: "assistant", ToolCalls: []types.ToolCall{{
				ID: "c1", Name: "Collect", Arguments: map[string]any{"handles": []any{"task-pending"}},
			}}},
			{Role: "tool", ToolCallID: "c1", Content: `[{"handle":"task-pending","pending":true}]` + "\nMetadata: {\"handles\":1,\"pending\":true}"},
		},
	}))

	err := rt.ResumeForToolResult(context.Background(), session.ID, TeamResultSignal{
		TaskID:     "task-pending",
		TeamID:     "owner",
		CallerTeam: "default",
		CallID:     "coordinator",
		Status:     "done",
		Reply:      "master",
	})
	require.NoError(t, err)
	stored, loadErr := transcripts.Load(context.Background(), id)
	require.NoError(t, loadErr)
	require.Len(t, stored.Messages, 6, "a pending Collect response must not count as the delivered result")
}

// 同一结论既经路由唤醒（proceed / on_proceed）转过，又作为 Team 工具结果回来
// 时，路由投递标记让工具结果只进对话记录，不再跑出第二条相同回复。
func TestResumeForToolResultSkipsConclusionDeliveredByRoute(t *testing.T) {
	recorder := &inputRecordingTeamRuntime{}
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(testDefinitions(), recorder, writer, nil)
	transcripts := newMemoryTranscripts()
	rt.SetTranscriptStore(transcripts)

	ctx := context.Background()
	session := seedMailboxSession(t, rt, "fs-route-dupe", types.SessionIdle)
	caller := "default"
	id := callerTranscriptID(session.ID, caller, "coordinator")
	require.NoError(t, transcripts.Save(ctx, types.AgentTranscript{
		ID:            id,
		FlowSessionID: session.ID,
		TeamID:        caller,
		CallID:        "coordinator",
		Messages:      []types.Message{{Role: "user", Content: "核对一致"}},
		UpdatedAt:     time.Now().UTC(),
	}))

	require.NoError(t, rt.appendSessionEvent(ctx, session.ID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type: types.EventSharedRecordPublished, FlowSessionID: session.ID,
			FlowTurnID: "ft-callee", TeamID: "owner",
		},
		Payload: map[string]any{"record": types.SharedRecord{
			RecordID: "rec-owner-1", Name: "OwnerReply", Scope: types.RecordScopeFlow,
			Producer: types.ProducerRef{TeamID: "owner"},
			Summary:  "结论：已修好",
		}},
	}))
	require.NoError(t, rt.appendSessionEvent(ctx, session.ID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type: types.EventSharedRecordDelivered, FlowSessionID: session.ID,
			FlowTurnID: "ft-route", TeamID: caller,
		},
		Payload: map[string]any{"team": caller, "from_team": "owner", "record_ids": []string{"rec-owner-1"}},
	}))
	require.True(t, rt.conclusionAlreadyDelivered(ctx, session.ID, "owner", caller))

	require.NoError(t, rt.ResumeForToolResult(ctx, session.ID, TeamResultSignal{
		TaskID: "task-dupe", TeamID: "owner", CallerTeam: caller, CallID: "coordinator",
		Status: "done", Reply: "结论：已修好",
	}))
	require.Empty(t, recorder.recorded(), "route 已回复过的同一结论不再跑第二轮")

	stored, err := transcripts.Load(ctx, id)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(stored.Messages), 3, "工具结果仍要进入调用方对话记录")
}

// 没有显式投递标记时，不能凭“record 已被消费”或“调用方回合回复过”之类的事件顺序
// 猜结论已送达——误判会吞掉工具结果唤醒。
func TestResumeForToolResultNeedsExplicitDeliveryMarker(t *testing.T) {
	recorder := &inputRecordingTeamRuntime{}
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(testDefinitions(), recorder, writer, nil)
	transcripts := newMemoryTranscripts()
	rt.SetTranscriptStore(transcripts)

	ctx := context.Background()
	session := seedMailboxSession(t, rt, "fs-no-marker", types.SessionIdle)
	caller := "default"
	id := callerTranscriptID(session.ID, caller, "coordinator")
	require.NoError(t, transcripts.Save(ctx, types.AgentTranscript{
		ID:            id,
		FlowSessionID: session.ID,
		TeamID:        caller,
		CallID:        "coordinator",
		Messages:      []types.Message{{Role: "user", Content: "核对契约"}},
		UpdatedAt:     time.Now().UTC(),
	}))

	require.NoError(t, rt.appendSessionEvent(ctx, session.ID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type: types.EventSharedRecordPublished, FlowSessionID: session.ID,
			FlowTurnID: "ft-callee", TeamID: "owner",
		},
		Payload: map[string]any{"record": types.SharedRecord{
			RecordID: "rec-owner-2", Name: "OwnerReply", Scope: types.RecordScopeFlow,
			Producer: types.ProducerRef{TeamID: "owner"},
			Summary:  "汇报：已核对",
		}},
	}))
	// 路由消费/调用方回复事件都在，但没有投递标记：工具结果仍要起一轮。
	require.NoError(t, rt.appendSessionEvent(ctx, session.ID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type: types.EventSharedRecordConsumed, FlowSessionID: session.ID,
			FlowTurnID: "ft-route", TeamID: caller,
		},
		Payload: map[string]any{
			"consumer_team": caller,
			"record": types.SharedRecord{
				RecordID: "rec-owner-2", Name: "OwnerReply", Scope: types.RecordScopeFlow,
				Producer: types.ProducerRef{TeamID: "owner"},
			},
		},
	}))
	require.NoError(t, rt.appendSessionEvent(ctx, session.ID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type: types.EventTeamTurnStarted, FlowSessionID: session.ID,
			FlowTurnID: "ft-route", TeamID: caller, TeamTurnID: "tt-route-1",
		},
	}))
	require.NoError(t, rt.appendSessionEvent(ctx, session.ID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type: types.EventTeamTurnEnded, FlowSessionID: session.ID,
			FlowTurnID: "ft-route", TeamID: caller, TeamTurnID: "tt-route-1",
		},
		Payload: map[string]any{
			"stop_reason": string(types.StopEndTurn),
			"team_result": types.TeamTurnResult{Reply: "已转述：已核对"},
		},
	}))
	require.False(t, rt.conclusionAlreadyDelivered(ctx, session.ID, "owner", caller))

	require.NoError(t, rt.ResumeForToolResult(ctx, session.ID, TeamResultSignal{
		TaskID: "task-no-marker", TeamID: "owner", CallerTeam: caller, CallID: "coordinator",
		Status: "done", Reply: "汇报：已核对",
	}))
	require.NotEmpty(t, recorder.recorded(), "no explicit delivery marker: the tool result still runs its turn")
}

// isolatedCallerDefinitions is a Flow whose coordinator is an isolated Team,
// which is how a coordinator that runs one instance per task is configured.
func isolatedCallerDefinitions() *types.Definitions {
	return &types.Definitions{
		Flow: types.Flow{
			ID:          "code-fix",
			EntryTeamID: "frontdesk",
			Teams: map[string]types.FlowTeamBinding{
				"frontdesk": {
					ID:     "frontdesk",
					TeamID: "frontdesk-team",
					Inputs: types.InputSpec{UserMessage: true},
				},
				"dev-lead": {
					ID:        "dev-lead",
					TeamID:    "dev-lead-team",
					Lifecycle: types.TeamLifecycleIsolated,
					Inputs:    types.InputSpec{UserMessage: true},
				},
			},
		},
		Teams: map[string]types.Team{
			"frontdesk-team": {ID: "frontdesk-team"},
			"dev-lead-team":  {ID: "dev-lead-team"},
		},
	}
}

// An isolated caller runs on its own instance ("<fs>:<team>:<seq>"). The
// Team-tool result wake-up has to address that instance and its transcript;
// keying on the team alone matched no transcript and the result was dropped.
func TestResumeForToolResultWakesIsolatedCallerInstance(t *testing.T) {
	recorder := &inputRecordingTeamRuntime{}
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(isolatedCallerDefinitions(), recorder, writer, nil)
	transcripts := newMemoryTranscripts()
	rt.SetTranscriptStore(transcripts)

	session := seedMailboxSession(t, rt, "fs-tool-iso", types.SessionIdle)
	callerSessionID := session.ID + ":dev-lead:1"
	require.NoError(t, rt.appendSessionEvent(context.Background(), session.ID, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventTeamSessionCreated, FlowSessionID: session.ID},
		Payload: map[string]any{"team_session": types.TeamSession{
			ID:            callerSessionID,
			FlowSessionID: session.ID,
			TeamID:        "dev-lead",
			Lifecycle:     types.TeamLifecycleIsolated,
			SessionSeq:    1,
			TaskKey:       "repo-a-1",
			TaskContextID: callerSessionID,
		}},
	}))
	id := callerTranscriptIDFor(session.ID, callerSessionID, "dev-lead", "dev-lead")
	require.Equal(t, callerSessionID+":dev-lead", id)
	require.NoError(t, transcripts.Save(context.Background(), types.AgentTranscript{
		ID:            id,
		FlowSessionID: session.ID,
		TeamID:        "dev-lead",
		CallID:        "dev-lead",
		Messages: []types.Message{
			{Role: "system", Content: "sys"},
			{Role: "user", Content: "改代码"},
			{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "c1", Name: "Team"}}},
			{Role: "tool", ToolCallID: "c1", Content: `{"status":"accepted"}`},
		},
		UpdatedAt: time.Now().UTC(),
	}))

	err := rt.ResumeForToolResult(context.Background(), session.ID, TeamResultSignal{
		TaskID:          "task-iso",
		TeamID:          "coding",
		CallerTeam:      "dev-lead",
		CallerSessionID: callerSessionID,
		CallID:          "dev-lead",
		Status:          "done",
		Reply:           "coding 完成",
	})
	require.NoError(t, err)
	require.NotEmpty(t, recorder.recorded(), "the isolated caller must be woken for the result")
	stored, loadErr := transcripts.Load(context.Background(), id)
	require.NoError(t, loadErr)
	require.Len(t, stored.Messages, 6, "结果追加两条：一次 Collect 调用 + 它的 tool 结果")
}

// quietOutcome is true only when the callee's on_proceed table matched the
// recorded value with no targets: the round is an intermediate step, not a
// conclusion to relay.
func TestQuietOutcomeFollowsEmptyRouteEntry(t *testing.T) {
	binding := types.FlowTeamBinding{
		ID:     "dev-lead",
		TeamID: "dev-lead-team",
		OnProceed: &types.Route{
			FromRecord: "OwnerReply",
			FromField:  "phase",
			Routes:     map[string][]string{"done": {"frontdesk"}, "running": {}},
			Default:    []string{"frontdesk"},
		},
	}
	records := func(phase string) []types.SharedRecord {
		return []types.SharedRecord{{Name: "OwnerReply", Data: map[string]any{"phase": phase}}}
	}

	require.True(t, quietOutcome(teamExecution{binding: binding, result: types.TeamTurnResult{Records: records("running")}}))
	require.False(t, quietOutcome(teamExecution{binding: binding, result: types.TeamTurnResult{Records: records("done")}}))
	require.False(t, quietOutcome(teamExecution{
		binding: binding,
		result:  types.TeamTurnResult{Records: records("running"), Error: "boom"},
	}), "a failed round is never quiet")
}

// A quiet result is still written into the caller's conversation so the next
// turn sees it, but it does not start a turn of its own.
func TestResumeForToolResultQuietResultDoesNotWakeCaller(t *testing.T) {
	recorder := &inputRecordingTeamRuntime{}
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(testDefinitions(), recorder, writer, nil)
	transcripts := newMemoryTranscripts()
	rt.SetTranscriptStore(transcripts)

	session := seedMailboxSession(t, rt, "fs-tool-quiet", types.SessionIdle)
	id := callerTranscriptID(session.ID, "default", "coordinator")
	require.NoError(t, transcripts.Save(context.Background(), types.AgentTranscript{
		ID:            id,
		FlowSessionID: session.ID,
		TeamID:        "default",
		CallID:        "coordinator",
		Messages:      []types.Message{{Role: "system", Content: "sys"}},
		UpdatedAt:     time.Now().UTC(),
	}))

	err := rt.ResumeForToolResult(context.Background(), session.ID, TeamResultSignal{
		TaskID:     "task-quiet",
		TeamID:     "owner",
		CallerTeam: "default",
		CallID:     "coordinator",
		Status:     "done",
		Reply:      "仍在推进",
		Quiet:      true,
	})
	require.NoError(t, err)
	require.Empty(t, recorder.recorded(), "a quiet result must not start a caller turn")
	stored, loadErr := transcripts.Load(context.Background(), id)
	require.NoError(t, loadErr)
	require.Len(t, stored.Messages, 3, "结果仍写进调用方的对话，下次唤醒时能看到")
}
