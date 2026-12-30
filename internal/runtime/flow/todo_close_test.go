package flow

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/state"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// todoCloseFixture builds a runtime with transcripts, an evidence store and an
// injected state store, plus one caller transcript carrying `agent` as its
// agent id so the State directory is deterministic.
func todoCloseFixture(t *testing.T, sessionID, callerTeam, callID, agentID string, status types.SessionStatus) (*Runtime, *memoryTranscripts, *state.Store, types.FlowSession) {
	t.Helper()
	files := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(files)
	rt := newTestRuntime(testDefinitions(), &inputRecordingTeamRuntime{}, writer, storage.NewJSONLEvidenceStore(files))
	transcripts := newMemoryTranscripts()
	rt.SetTranscriptStore(transcripts)
	rt.SetStateStore(state.NewStore(files, state.Limits{}))

	session := seedMailboxSession(t, rt, sessionID, status)
	id := callerTranscriptID(session.ID, callerTeam, callID)
	require.NoError(t, transcripts.Save(context.Background(), types.AgentTranscript{
		ID:            id,
		FlowSessionID: session.ID,
		TeamID:        callerTeam,
		CallID:        callID,
		AgentID:       agentID,
		Messages: []types.Message{
			{Role: "system", Content: "sys"},
			{Role: "user", Content: "做 B1"},
		},
		UpdatedAt: time.Now().UTC(),
	}))
	return rt, transcripts, rt.states, session
}

func seedCallerTodo(t *testing.T, states *state.Store, sessionID, callerTeam, agentID, text string) types.StateItem {
	t.Helper()
	store, err := states.ForInstance(sessionID, state.InstanceKey(sessionID, "", callerTeam))
	require.NoError(t, err)
	added, err := store.AddEntry(context.Background(), agentID, state.FieldNextSteps, text, "", agentID)
	require.NoError(t, err)
	return types.StateItem{ID: added.ID, Text: text, Status: types.StateStatusPending}
}

func callerTodoItems(t *testing.T, states *state.Store, sessionID, callerTeam, agentID string) []types.StateItem {
	t.Helper()
	store, err := states.ForInstance(sessionID, state.InstanceKey(sessionID, "", callerTeam))
	require.NoError(t, err)
	items, err := store.List(context.Background(), agentID, state.FieldNextSteps)
	require.NoError(t, err)
	return items
}

func publishTodoRecord(t *testing.T, rt *Runtime, sessionID, name string, data map[string]any) {
	t.Helper()
	require.NoError(t, rt.evidence.Publish(context.Background(), sessionID, types.SharedRecord{
		RecordID: name + "-1",
		Name:     name,
		Kind:     "analysis",
		Scope:    types.RecordScopeFlow,
		Revision: 1,
		Summary:  "验收结论",
		Data:     data,
	}))
}

// AC-6：通过验收的 record 回流后，closed_refs 里的 todo 变成 completed，
// 并且只影响调用方自己那个 State 实例。
func TestResumeClosesCallerTodoFromPassedRecord(t *testing.T) {
	rt, _, states, session := todoCloseFixture(t, "fs-todo-close", "default", "coordinator", "dev-lead", types.SessionIdle)
	todo := seedCallerTodo(t, states, session.ID, "default", "dev-lead", "B1 把 goal 放进 reminder")
	otherInstance := seedCallerTodo(t, states, session.ID, "other-team", "dev-lead", "B1 另一个实例的 todo")

	publishTodoRecord(t, rt, session.ID, "AcceptanceReport", map[string]any{
		"closed_refs": []string{"B1"},
		"status":      "pass",
	})

	err := rt.ResumeForToolResult(context.Background(), session.ID, TeamResultSignal{
		TaskID:          "task-close",
		TeamID:          "check",
		CallerTeam:      "default",
		CallID:          "coordinator",
		CallerSessionID: "",
		Status:          "done",
		Reply:           "验收通过",
		Records:         []string{"AcceptanceReport"},
	})
	require.NoError(t, err)

	items := callerTodoItems(t, states, session.ID, "default", "dev-lead")
	require.Len(t, items, 1)
	require.Equal(t, todo.ID, items[0].ID)
	require.Equal(t, types.StateStatusCompleted, items[0].Status)

	other := callerTodoItems(t, states, session.ID, "other-team", "dev-lead")
	require.Len(t, other, 1)
	require.Equal(t, otherInstance.ID, other[0].ID)
	require.NotEqual(t, types.StateStatusCompleted, other[0].Status,
		"另一个实例的 State 不能被一起关闭")
}

// AC-6：covered_refs 与条目 id 两种引用方式都认。
func TestResumeClosesCallerTodoByItemIDFromCoveredRefs(t *testing.T) {
	rt, _, states, session := todoCloseFixture(t, "fs-todo-close-id", "default", "coordinator", "dev-lead", types.SessionIdle)
	todo := seedCallerTodo(t, states, session.ID, "default", "dev-lead", "没有 B 前缀的条目")

	publishTodoRecord(t, rt, session.ID, "AcceptanceReport", map[string]any{
		"covered_refs": []string{todo.ID},
		"status":       "pass",
	})

	require.NoError(t, rt.ResumeForToolResult(context.Background(), session.ID, TeamResultSignal{
		TaskID: "task-close-id", TeamID: "check", CallerTeam: "default", CallID: "coordinator",
		Status: "done", Reply: "通过", Records: []string{"AcceptanceReport"},
	}))

	items := callerTodoItems(t, states, session.ID, "default", "dev-lead")
	require.Len(t, items, 1)
	require.Equal(t, types.StateStatusCompleted, items[0].Status)
}

// AC-7：验收失败不关 todo，条目保持未完成，文本补一句「未过：」，且只补一次。
func TestResumeKeepsCallerTodoOpenOnFailedAcceptance(t *testing.T) {
	rt, _, states, session := todoCloseFixture(t, "fs-todo-fail", "default", "coordinator", "dev-lead", types.SessionIdle)
	seedCallerTodo(t, states, session.ID, "default", "dev-lead", "B1 做不完的条目")

	publishTodoRecord(t, rt, session.ID, "TestDecision", map[string]any{
		"closed_refs": []string{"B1"},
		"status":      "fail",
		"reason":      "单测挂了",
	})

	signal := TeamResultSignal{
		TaskID: "task-fail", TeamID: "check", CallerTeam: "default", CallID: "coordinator",
		Status: "done", Reply: "未通过", Records: []string{"TestDecision"},
	}
	require.NoError(t, rt.ResumeForToolResult(context.Background(), session.ID, signal))

	items := callerTodoItems(t, states, session.ID, "default", "dev-lead")
	require.Len(t, items, 1)
	require.NotEqual(t, types.StateStatusCompleted, items[0].Status, "验收失败不能关掉 todo")
	require.Contains(t, items[0].Text, "未过：单测挂了")

	// 同一条 record 再次回流（重启重扫），文本不能重复拼接「未过：」。
	require.NoError(t, rt.ResumeForToolResult(context.Background(), session.ID, signal))
	items = callerTodoItems(t, states, session.ID, "default", "dev-lead")
	require.Len(t, items, 1)
	require.Equal(t, 1, countSubstring(items[0].Text, "未过："))
}

// AC-8：没有 todo_refs / record 没有 closed_refs·covered_refs 时，State 不动、
// 调用不报错。
func TestResumeLeavesStateAloneWithoutTodoRefs(t *testing.T) {
	rt, _, states, session := todoCloseFixture(t, "fs-todo-noop", "default", "coordinator", "dev-lead", types.SessionIdle)
	seedCallerTodo(t, states, session.ID, "default", "dev-lead", "B1 保持原样")

	publishTodoRecord(t, rt, session.ID, "PlainReport", map[string]any{"note": "没有关闭信息"})

	require.NoError(t, rt.ResumeForToolResult(context.Background(), session.ID, TeamResultSignal{
		TaskID: "task-noop", TeamID: "check", CallerTeam: "default", CallID: "coordinator",
		Status: "done", Reply: "完成了", Records: []string{"PlainReport"},
	}))

	items := callerTodoItems(t, states, session.ID, "default", "dev-lead")
	require.Len(t, items, 1)
	require.Equal(t, types.StateStatusPending, items[0].Status)
	require.Equal(t, "B1 保持原样", items[0].Text)

	// 没有 Records 的旧调用同样什么都不做。
	require.NoError(t, rt.ResumeForToolResult(context.Background(), session.ID, TeamResultSignal{
		TaskID: "task-noop-2", TeamID: "check", CallerTeam: "default", CallID: "coordinator",
		Status: "done", Reply: "完成了",
	}))
	items = callerTodoItems(t, states, session.ID, "default", "dev-lead")
	require.Equal(t, types.StateStatusPending, items[0].Status)
}

// 未注入 state store 时静默跳过：不报错，不写任何文件。
func TestResumeWithoutStateStoreIsSilent(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(files)
	rt := newTestRuntime(testDefinitions(), &inputRecordingTeamRuntime{}, writer, storage.NewJSONLEvidenceStore(files))
	transcripts := newMemoryTranscripts()
	rt.SetTranscriptStore(transcripts)

	session := seedMailboxSession(t, rt, "fs-todo-no-store", types.SessionIdle)
	id := callerTranscriptID(session.ID, "default", "coordinator")
	require.NoError(t, transcripts.Save(context.Background(), types.AgentTranscript{
		ID: id, FlowSessionID: session.ID, TeamID: "default", CallID: "coordinator", AgentID: "dev-lead",
		Messages: []types.Message{{Role: "system", Content: "sys"}, {Role: "user", Content: "做 B1"}},
	}))
	publishTodoRecord(t, rt, session.ID, "AcceptanceReport", map[string]any{"closed_refs": []string{"B1"}})

	require.NoError(t, rt.ResumeForToolResult(context.Background(), session.ID, TeamResultSignal{
		TaskID: "task-no-store", TeamID: "check", CallerTeam: "default", CallID: "coordinator",
		Status: "done", Reply: "通过", Records: []string{"AcceptanceReport"},
	}))
}

func countSubstring(text, sub string) int {
	count := 0
	for start := 0; start+len(sub) <= len(text); {
		index := -1
		for i := start; i+len(sub) <= len(text); i++ {
			if text[i:i+len(sub)] == sub {
				index = i
				break
			}
		}
		if index < 0 {
			break
		}
		count++
		start = index + len(sub)
	}
	return count
}

// AC-6：隔离实例的调用方按自己的 TeamSessionID 定位 State，同一 Team 的另一个
// 隔离实例（fs:default:2）不受影响。
func TestResumeClosesCallerTodoOnIsolatedInstanceOnly(t *testing.T) {
	rt, _, states, session := todoCloseFixture(t, "fs-todo-isolated", "default", "coordinator", "dev-lead", types.SessionIdle)
	const callerInstance = "fs-todo-isolated:default:1"
	// 隔离实例的转录以 "<callerSessionID>:<call>" 为键，与信号里的 CallerSessionID 对齐。
	isolatedTranscriptID := callerTranscriptIDFor(session.ID, callerInstance, "default", "coordinator")
	require.NoError(t, rt.transcripts.Save(context.Background(), types.AgentTranscript{
		ID: isolatedTranscriptID, FlowSessionID: session.ID, TeamID: "default",
		CallID: "coordinator", AgentID: "dev-lead",
		Messages:  []types.Message{{Role: "system", Content: "sys"}, {Role: "user", Content: "做 B1"}},
		UpdatedAt: time.Now().UTC(),
	}))
	ownStore, err := states.ForInstance(session.ID, state.InstanceKey(session.ID, callerInstance, "default"))
	require.NoError(t, err)
	own, err := ownStore.AddEntry(context.Background(), "dev-lead", state.FieldNextSteps, "B1 本实例条目", "", "dev-lead")
	require.NoError(t, err)

	siblingStore, err := states.ForInstance(session.ID, state.InstanceKey(session.ID, "fs-todo-isolated:default:2", "default"))
	require.NoError(t, err)
	sibling, err := siblingStore.AddEntry(context.Background(), "dev-lead", state.FieldNextSteps, "B1 兄弟实例条目", "", "dev-lead")
	require.NoError(t, err)

	publishTodoRecord(t, rt, session.ID, "AcceptanceReport", map[string]any{"closed_refs": []string{"B1"}, "status": "pass"})

	require.NoError(t, rt.ResumeForToolResult(context.Background(), session.ID, TeamResultSignal{
		TaskID: "task-iso", TeamID: "check", CallerTeam: "default", CallID: "coordinator",
		CallerSessionID: callerInstance, Status: "done", Reply: "通过", Records: []string{"AcceptanceReport"},
	}))

	ownItems, err := ownStore.List(context.Background(), "dev-lead", state.FieldNextSteps)
	require.NoError(t, err)
	require.Len(t, ownItems, 1)
	require.Equal(t, own.ID, ownItems[0].ID)
	require.Equal(t, types.StateStatusCompleted, ownItems[0].Status)

	siblingItems, err := siblingStore.List(context.Background(), "dev-lead", state.FieldNextSteps)
	require.NoError(t, err)
	require.Len(t, siblingItems, 1)
	require.Equal(t, sibling.ID, siblingItems[0].ID)
	require.NotEqual(t, types.StateStatusCompleted, siblingItems[0].Status,
		"另一个隔离实例的 State 不能被一起关闭")
}

// 只有显式 pass 类 verdict 才关 todo；skipped / no_code_changes 等非通过状态
// 不关闭，只追加一次「未过：」；没有 status 的 record 既不关也不加注记。
func TestResumeVerdictWhitelistKeepsTodoOpenUnlessExplicitPass(t *testing.T) {
	for _, status := range []string{"skipped", "no_code_changes", "refuted", "weakened", "blocked", "failed"} {
		t.Run(status, func(t *testing.T) {
			rt, _, states, session := todoCloseFixture(t, "fs-verdict-"+status, "default", "coordinator", "dev-lead", types.SessionIdle)
			seedCallerTodo(t, states, session.ID, "default", "dev-lead", "B1 待验收条目")
			publishTodoRecord(t, rt, session.ID, "TestDecision", map[string]any{
				"closed_refs": []string{"B1"},
				"status":      status,
				"reason":      "未过原因",
			})
			require.NoError(t, rt.ResumeForToolResult(context.Background(), session.ID, TeamResultSignal{
				TaskID: "task-" + status, TeamID: "check", CallerTeam: "default", CallID: "coordinator",
				Status: "done", Reply: "回流", Records: []string{"TestDecision"},
			}))
			items := callerTodoItems(t, states, session.ID, "default", "dev-lead")
			require.Len(t, items, 1)
			require.NotEqual(t, types.StateStatusCompleted, items[0].Status,
				"%s is not a pass verdict and must not close the item", status)
			require.Contains(t, items[0].Text, "未过：")
		})
	}
}

// A record without a status field (or with an unknown status) is not a
// verdict: the item is neither closed nor annotated.
func TestResumeRecordWithoutKnownStatusIsIgnored(t *testing.T) {
	for _, tt := range []struct {
		name string
		slug string
		data map[string]any
	}{
		{"no status", "none", map[string]any{"closed_refs": []string{"B1"}}},
		{"empty status", "empty", map[string]any{"closed_refs": []string{"B1"}, "status": ""}},
		{"unknown status", "unknown", map[string]any{"closed_refs": []string{"B1"}, "status": "maybe"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rt, _, states, session := todoCloseFixture(t, "fs-nostatus-"+tt.slug, "default", "coordinator", "dev-lead", types.SessionIdle)
			seedCallerTodo(t, states, session.ID, "default", "dev-lead", "B1 原样条目")
			publishTodoRecord(t, rt, session.ID, "Report", tt.data)
			require.NoError(t, rt.ResumeForToolResult(context.Background(), session.ID, TeamResultSignal{
				TaskID: "task-nostatus", TeamID: "check", CallerTeam: "default", CallID: "coordinator",
				Status: "done", Reply: "回流", Records: []string{"Report"},
			}))
			items := callerTodoItems(t, states, session.ID, "default", "dev-lead")
			require.Len(t, items, 1)
			require.Equal(t, types.StateStatusPending, items[0].Status)
			require.Equal(t, "B1 原样条目", items[0].Text, "no note is added for a record that is not a verdict")
		})
	}
}

// Same record name, two revisions: only the latest revision settles the todo.
// rev1 pass + rev2 fail -> stays open with 未过; rev1 fail + rev2 pass -> completed.
func TestResumeSameNameFoldsToLatestRevision(t *testing.T) {
	t.Run("pass then fail", func(t *testing.T) {
		rt, _, states, session := todoCloseFixture(t, "fs-rev-pass-fail", "default", "coordinator", "dev-lead", types.SessionIdle)
		seedCallerTodo(t, states, session.ID, "default", "dev-lead", "B1 先过后挂")
		publishTodoRecordRevision(t, rt, session.ID, "TestDecision", 1, map[string]any{
			"closed_refs": []string{"B1"}, "status": "pass",
		})
		publishTodoRecordRevision(t, rt, session.ID, "TestDecision", 2, map[string]any{
			"closed_refs": []string{"B1"}, "status": "fail", "reason": "回归失败",
		})
		require.NoError(t, rt.ResumeForToolResult(context.Background(), session.ID, TeamResultSignal{
			TaskID: "task-rev", TeamID: "check", CallerTeam: "default", CallID: "coordinator",
			Status: "done", Reply: "回流", Records: []string{"TestDecision"},
		}))
		items := callerTodoItems(t, states, session.ID, "default", "dev-lead")
		require.Len(t, items, 1)
		require.NotEqual(t, types.StateStatusCompleted, items[0].Status,
			"the latest revision failed; the earlier pass must not close the item")
		require.Contains(t, items[0].Text, "未过：回归失败")
	})

	t.Run("fail then pass", func(t *testing.T) {
		rt, _, states, session := todoCloseFixture(t, "fs-rev-fail-pass", "default", "coordinator", "dev-lead", types.SessionIdle)
		seedCallerTodo(t, states, session.ID, "default", "dev-lead", "B1 先挂后过")
		publishTodoRecordRevision(t, rt, session.ID, "TestDecision", 1, map[string]any{
			"closed_refs": []string{"B1"}, "status": "fail", "reason": "第一次未过",
		})
		publishTodoRecordRevision(t, rt, session.ID, "TestDecision", 2, map[string]any{
			"closed_refs": []string{"B1"}, "status": "pass",
		})
		require.NoError(t, rt.ResumeForToolResult(context.Background(), session.ID, TeamResultSignal{
			TaskID: "task-rev2", TeamID: "check", CallerTeam: "default", CallID: "coordinator",
			Status: "done", Reply: "回流", Records: []string{"TestDecision"},
		}))
		items := callerTodoItems(t, states, session.ID, "default", "dev-lead")
		require.Len(t, items, 1)
		require.Equal(t, types.StateStatusCompleted, items[0].Status,
			"the latest revision passed; the earlier failure must not pin the item open")
	})
}

// publishTodoRecordRevision publishes one revision of a named record sharing
// the same record id, the way evidence.jsonl accumulates them.
func publishTodoRecordRevision(t *testing.T, rt *Runtime, sessionID, name string, revision int, data map[string]any) {
	t.Helper()
	require.NoError(t, rt.evidence.Publish(context.Background(), sessionID, types.SharedRecord{
		RecordID: name + "-1",
		Name:     name,
		Kind:     "analysis",
		Scope:    types.RecordScopeFlow,
		Revision: revision,
		Status:   types.RecordActive,
		Summary:  "验收结论",
		Data:     data,
	}))
}

// ChangeSet 产出 status=done + closed_refs，这是 D2 的主路径：done 必须在通过
// 白名单里，否则 ChangeSet.closed_refs 无法关闭 todo。
func TestResumeChangeSetDoneClosesCallerTodo(t *testing.T) {
	rt, _, states, session := todoCloseFixture(t, "fs-changeset-done", "default", "coordinator", "dev-lead", types.SessionIdle)
	todo := seedCallerTodo(t, states, session.ID, "default", "dev-lead", "B1 ChangeSet 关闭的条目")
	publishTodoRecord(t, rt, session.ID, "ChangeSet", map[string]any{
		"closed_refs": []string{"B1"},
		"status":      "done",
	})
	require.NoError(t, rt.ResumeForToolResult(context.Background(), session.ID, TeamResultSignal{
		TaskID: "task-changeset", TeamID: "check", CallerTeam: "default", CallID: "coordinator",
		Status: "done", Reply: "已交付", Records: []string{"ChangeSet"},
	}))
	items := callerTodoItems(t, states, session.ID, "default", "dev-lead")
	require.Len(t, items, 1)
	require.Equal(t, todo.ID, items[0].ID)
	require.Equal(t, types.StateStatusCompleted, items[0].Status)
	require.NotContains(t, items[0].Text, "未过：")
}

// completed 同属通过白名单。
func TestResumeCompletedStatusClosesCallerTodo(t *testing.T) {
	rt, _, states, session := todoCloseFixture(t, "fs-completed-status", "default", "coordinator", "dev-lead", types.SessionIdle)
	seedCallerTodo(t, states, session.ID, "default", "dev-lead", "B1 completed 条目")
	publishTodoRecord(t, rt, session.ID, "ChangeSet", map[string]any{
		"closed_refs": []string{"B1"},
		"status":      "completed",
	})
	require.NoError(t, rt.ResumeForToolResult(context.Background(), session.ID, TeamResultSignal{
		TaskID: "task-completed", TeamID: "check", CallerTeam: "default", CallID: "coordinator",
		Status: "done", Reply: "已交付", Records: []string{"ChangeSet"},
	}))
	items := callerTodoItems(t, states, session.ID, "default", "dev-lead")
	require.Len(t, items, 1)
	require.Equal(t, types.StateStatusCompleted, items[0].Status)
}
