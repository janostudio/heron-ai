package view

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/eval"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func teamEvent(seq int64, eventType, teamSessionID, flowTurnID, teamTurnID, teamID string, at time.Time, payload map[string]any) storage.SessionEvent {
	return storage.SessionEvent{
		EventHeader: types.EventHeader{
			Seq:           seq,
			Type:          eventType,
			FlowSessionID: "fs_test_session",
			FlowTurnID:    flowTurnID,
			TeamSessionID: teamSessionID,
			TeamTurnID:    teamTurnID,
			TeamID:        teamID,
			CreatedAt:     at,
		},
		Payload: payload,
	}
}

func taskSession(seq int64, id, team, taskKey, status string, dispatchCount int, at time.Time) storage.SessionEvent {
	return teamEvent(seq, types.EventTeamSessionCreated, id, "", "", team, at, map[string]any{
		"team_session": map[string]any{
			"id":              id,
			"flow_session_id": "fs_test_session",
			"team_id":         team,
			"lifecycle":       "isolated",
			"task_key":        taskKey,
			"session_seq":     1,
			"dispatch_count":  dispatchCount,
			"status":          status,
		},
	})
}

// The sidebar folds instances by task_key: one row per task, state aggregated
// by whether any instance is still working or waiting, and closed shown as a
// flag rather than a state.
func TestSidebarTasksFoldInstancesByTaskKey(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	events := []storage.SessionEvent{
		taskSession(1, "fs_test_session:worker:1", "worker", "task-a", "running", 2, at),
		teamEvent(2, types.EventTeamTurnStarted, "fs_test_session:worker:1", "ft_task", "tt_1", "worker", at.Add(time.Second), map[string]any{
			"input": "分析发布为什么失败\n第二行细节",
		}),
		// task-b ran and failed; its instance was then closed. The failure is
		// the state, closed is only a badge on top of it.
		taskSession(3, "fs_test_session:worker:2", "worker", "task-b", "closed", 1, at),
		teamEvent(4, types.EventTeamTurnStarted, "fs_test_session:worker:2", "ft_b", "tt_2", "worker", at.Add(time.Second), map[string]any{
			"input": "排查登录超时",
		}),
		teamEvent(5, types.EventTeamTurnEnded, "fs_test_session:worker:2", "ft_b", "tt_2", "worker", at.Add(2*time.Second), map[string]any{
			"stop_reason": "failed",
			"team_result": map[string]any{"reply": "失败了"},
		}),
		// task-c: one instance finished, a newer one waits for the user.
		taskSession(6, "fs_test_session:analyze:1", "analyze", "task-c", "completed", 1, at),
		teamEvent(7, types.EventTeamTurnStarted, "fs_test_session:analyze:1", "ft_c1", "tt_3", "analyze", at.Add(time.Second), map[string]any{
			"input": "看看构建产物",
		}),
		teamEvent(8, types.EventTeamTurnEnded, "fs_test_session:analyze:1", "ft_c1", "tt_3", "analyze", at.Add(2*time.Second), map[string]any{
			"stop_reason": "end_turn",
			"team_result": map[string]any{"reply": "初步结论：缺依赖"},
		}),
		taskSession(9, "fs_test_session:coding:1", "coding", "task-c", "running", 1, at),
		teamEvent(10, types.EventTeamTurnStarted, "fs_test_session:coding:1", "ft_c2", "tt_4", "coding", at.Add(3*time.Second), map[string]any{
			"input": "修一下",
		}),
		teamEvent(11, types.EventTeamTurnEnded, "fs_test_session:coding:1", "ft_c2", "tt_4", "coding", at.Add(4*time.Second), map[string]any{
			"stop_reason": "end_turn",
			"awaiting":    "user",
		}),
	}

	facts := &eval.SessionFacts{FlowSessionID: "fs_test_session", Events: events, FlowTurns: []eval.FlowTurnFact{
		{FlowTurnID: "ft_u1", Origin: "user", Input: "帮我看看发布"},
		{FlowTurnID: "ft_task", Origin: "tool", CausedBy: "ft_u1"},
		{FlowTurnID: "ft_b", Origin: "tool", CausedBy: "ft_u1"},
		{FlowTurnID: "ft_c1", Origin: "tool", CausedBy: "ft_u1"},
		{FlowTurnID: "ft_c2", Origin: "tool", CausedBy: "ft_u1"},
	}}
	view := sidebarTasksViewOf(facts)
	require.Equal(t, 3, view.Summary.Total)
	assert.Equal(t, 1, view.Summary.Running)
	assert.Equal(t, 1, view.Summary.Waiting)
	assert.Equal(t, 1, view.Summary.Failed)
	assert.Equal(t, 0, view.Summary.Done)
	assert.Equal(t, view.Summary.Total,
		view.Summary.Running+view.Summary.Waiting+view.Summary.Failed+
			view.Summary.Cancelled+view.Summary.Interrupted+view.Summary.Done)

	byKey := map[string]taskView{}
	for _, task := range view.Tasks {
		byKey[task.TaskKey] = task
	}
	taskA := byKey["task-a"]
	assert.Equal(t, taskStateRunning, taskA.State)
	assert.Equal(t, "worker", taskA.Team)
	assert.Equal(t, 1, taskA.InstanceCount)
	assert.Equal(t, 2, taskA.DispatchCount)
	assert.Equal(t, "帮我看看发布", taskA.Title, "the title is the first line of the user question that started the task")
	assert.False(t, taskA.Closed)

	taskB := byKey["task-b"]
	assert.Equal(t, taskStateFailed, taskB.State, "closing an instance keeps how its work ended")
	assert.True(t, taskB.Closed)

	taskC := byKey["task-c"]
	assert.Equal(t, taskStateWaiting, taskC.State, "a waiting instance outranks a finished sibling")
	assert.Equal(t, []string{"analyze", "coding"}, taskC.Teams)
	assert.Equal(t, "coding", taskC.Team, "the default target is the most recent open instance")
	assert.Equal(t, 2, taskC.InstanceCount)
	assert.Equal(t, "初步结论：缺依赖", taskC.Conclusion)

	// running tasks come before waiting ones, which come before failures.
	assert.Equal(t, []string{"task-a", "task-c", "task-b"}, []string{view.Tasks[0].TaskKey, view.Tasks[1].TaskKey, view.Tasks[2].TaskKey})
}

// A task's thread is its instances, the flow turns they ran, and the question
// turns that caused them. The record filter keeps the question and the common
// answer, drops the shared entry's process and every other task's events.
func TestRecordTaskFilterKeepsOnlyTaskThread(t *testing.T) {
	handler, sessionID := newTaskFixture(t)
	request := httptest.NewRequest(http.MethodGet, "/api/sessions/"+sessionID+"/record?limit_turns=10&task_key=task-a", nil)
	request.SetPathValue("id", sessionID)
	recorder := httptest.NewRecorder()
	handler.HandleRecord(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var body map[string]any
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))

	task, ok := body["task"].(map[string]any)
	require.True(t, ok, "the response carries the task header")
	assert.Equal(t, "task-a", task["task_key"])
	assert.Equal(t, taskStateDone, task["state"])
	assert.Equal(t, "worker", task["team"])
	assert.Equal(t, float64(1), task["other_tasks_in_thread"], "task-b answered the same question")

	roots, _ := task["turn_roots"].([]any)
	require.Len(t, roots, 1)
	assert.Equal(t, "ft_user", roots[0])

	events, _ := body["events"].([]any)
	seenTurn := map[string]bool{}
	seenSession := map[string]bool{}
	for _, raw := range events {
		event, _ := raw.(map[string]any)
		flowTurn, _ := event["flow_turn_id"].(string)
		teamSession, _ := event["team_session_id"].(string)
		seenTurn[flowTurn] = true
		seenSession[teamSession] = true
		if event["type"] == "session.user_input.routed" {
			assert.Equal(t, "task-a", event["payload"].(map[string]any)["task_key"], "only notices about this task ride along")
		}
	}
	assert.True(t, seenSession["fs_task_fixture:worker:1"], "the task instance's own events stay")
	assert.False(t, seenSession["fs_task_fixture:other:1"], "another task's instance events are dropped")
	assert.False(t, seenSession["fs_task_fixture:entry"], "the shared entry's process is dropped")
	assert.True(t, seenTurn["ft_user"], "the question and its answer stay")
	assert.False(t, seenTurn["ft_b"], "another task's turn is dropped")

	// Unknown task keys are refused rather than mistaken for an empty thread.
	missing := httptest.NewRequest(http.MethodGet, "/api/sessions/"+sessionID+"/record?limit_turns=10&task_key=task-zzz", nil)
	missing.SetPathValue("id", sessionID)
	missingRec := httptest.NewRecorder()
	handler.HandleRecord(missingRec, missing)
	assert.Equal(t, http.StatusNotFound, missingRec.Code)
}

// The same facts answer the sidebar list; the two endpoints cannot disagree
// because both fold the task from the one event stream.
func TestSidebarTasksEndpointFoldsTheSameTasks(t *testing.T) {
	handler, sessionID := newTaskFixture(t)
	request := httptest.NewRequest(http.MethodGet, "/api/sessions/"+sessionID+"/tasks?view=sidebar", nil)
	request.SetPathValue("id", sessionID)
	recorder := httptest.NewRecorder()
	handler.HandleTaskTree(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var body sidebarTasksView
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
	assert.Equal(t, sessionID, body.SessionID)
	assert.Equal(t, 2, body.Summary.Total, "task-a and task-b are two tasks on one question")
	assert.Equal(t, 2, body.Summary.Done)
	titles := map[string]string{}
	for _, task := range body.Tasks {
		titles[task.TaskKey] = task.Title
	}
	assert.Equal(t, "看看发布失败", titles["task-a"], "the rail names a task by the user's question, not the dispatch prompt")
	assert.Equal(t, "看看发布失败", titles["task-b"])
}

// The header facts of a task page are scoped to the task: the entry team's
// usage belongs to the question, not to the task that answered it.
func TestTaskScopedFactsKeepOnlyTheTasksTurns(t *testing.T) {
	facts := &eval.SessionFacts{
		FlowTurns: []eval.FlowTurnFact{
			{FlowTurnID: "ft_user", Origin: "user", Usage: types.TokenUsage{PromptTokens: 900, CompletionTokens: 90}},
			{FlowTurnID: "ft_a", Origin: "tool", Usage: types.TokenUsage{PromptTokens: 10, CompletionTokens: 4}},
			{FlowTurnID: "ft_b", Origin: "tool", Usage: types.TokenUsage{PromptTokens: 20, CompletionTokens: 8}},
		},
	}
	thread := &taskThread{flowTurns: map[string]bool{"ft_a": true}, roots: map[string]bool{"ft_user": true}, rootList: []string{"ft_user"}}
	scoped := taskScopedFacts(facts, thread, nil, nil)
	view := projectFacts(scoped)
	assert.Equal(t, 10, view.InputTokens)
	assert.Equal(t, 4, view.OutputTokens)
}

// newTaskFixture builds a session where one user question dispatched two
// isolated tasks (task-a on worker, task-b on another worker) and the shared
// entry team answered the user.
func newTaskFixture(t *testing.T) (*Handler, string) {
	t.Helper()
	files := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(files)
	const sessionID = "fs_task_fixture"
	ctx := context.Background()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	appendEvent := func(event storage.SessionEvent) {
		event.FlowSessionID = sessionID
		_, err := writer.Append(ctx, sessionID, storage.LayerFlow, event)
		require.NoError(t, err)
	}
	appendEvent(storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowSessionCreated},
		Payload:     map[string]any{"session": types.FlowSession{ID: sessionID, FlowID: "demo", Status: types.SessionIdle}},
	})
	userTurn := types.FlowTurn{ID: "ft_user", FlowSessionID: sessionID, Origin: "user", Input: "看看发布失败"}
	appendEvent(storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowTurnStarted, FlowTurnID: "ft_user", CreatedAt: at},
		Payload:     map[string]any{"input": userTurn.Input, "turn": userTurn},
	})
	// The entry team runs inside the user's question turn; its process must not
	// show up in a task view.
	appendEvent(storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventAgentModelResponse, FlowTurnID: "ft_user", TeamSessionID: "fs_task_fixture:entry", TeamID: "entry", CreatedAt: at},
		Payload: map[string]any{"model": "m", "text": "我来分头查一下", "round": 0,
			"usage": map[string]any{"prompt_tokens": 99, "completion_tokens": 9}},
	})
	appendEvent(storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowTurnEnded, FlowTurnID: "ft_user", CreatedAt: at},
		Payload:     map[string]any{"turn": userTurn, "origin": "user", "reply": "已安排两种排查，结论如下。"},
	})
	appendEvent(storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventUserInputRouted},
		Payload:     map[string]any{"target_team": "entry", "task_key": "task-a", "reason": "explicit_target"},
	})
	appendEvent(storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventUserInputRouted},
		Payload:     map[string]any{"target_team": "entry", "task_key": "task-b", "reason": "explicit_target"},
	})

	// task-a runs in its own dispatched turn.
	taskATurn := types.FlowTurn{ID: "ft_a", FlowSessionID: sessionID, Origin: "tool"}
	appendEvent(storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowTurnStarted, FlowTurnID: "ft_a", CreatedAt: at.Add(time.Second)},
		Payload:     map[string]any{"input": "查一下发布失败", "turn": taskATurn},
	})
	appendEvent(taskSession(0, "fs_task_fixture:worker:1", "worker", "task-a", "completed", 1, at.Add(time.Second)))
	appendEvent(teamEvent(0, types.EventTeamTurnStarted, "fs_task_fixture:worker:1", "ft_a", "tt_a", "worker", at.Add(2*time.Second), map[string]any{
		"input": "查一下发布失败",
	}))
	appendEvent(storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventAgentModelResponse, FlowTurnID: "ft_a", TeamSessionID: "fs_task_fixture:worker:1", TeamTurnID: "tt_a", TeamID: "worker", CreatedAt: at.Add(2 * time.Second)},
		Payload: map[string]any{"model": "m", "text": "定位到配置缺失", "round": 0,
			"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 4}},
	})
	appendEvent(teamEvent(0, types.EventTeamTurnEnded, "fs_task_fixture:worker:1", "ft_a", "tt_a", "worker", at.Add(3*time.Second), map[string]any{
		"stop_reason": "end_turn",
		"team_result": map[string]any{"reply": "定位到配置缺失"},
	}))
	appendEvent(storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowTurnEnded, FlowTurnID: "ft_a", CreatedAt: at.Add(3 * time.Second)},
		Payload:     map[string]any{"turn": taskATurn, "origin": "tool"},
	})

	// task-b runs in another turn of the same question.
	taskBTurn := types.FlowTurn{ID: "ft_b", FlowSessionID: sessionID, Origin: "tool"}
	appendEvent(storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowTurnStarted, FlowTurnID: "ft_b", CreatedAt: at.Add(4 * time.Second)},
		Payload:     map[string]any{"input": "查一下回滚记录", "turn": taskBTurn},
	})
	appendEvent(taskSession(0, "fs_task_fixture:other:1", "other", "task-b", "completed", 1, at.Add(4*time.Second)))
	appendEvent(teamEvent(0, types.EventTeamTurnStarted, "fs_task_fixture:other:1", "ft_b", "tt_b", "other", at.Add(4*time.Second), map[string]any{
		"input": "查一下回滚记录",
	}))
	appendEvent(teamEvent(0, types.EventTeamTurnEnded, "fs_task_fixture:other:1", "ft_b", "tt_b", "other", at.Add(5*time.Second), map[string]any{
		"stop_reason": "end_turn",
	}))
	appendEvent(storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowTurnEnded, FlowTurnID: "ft_b", CreatedAt: at.Add(5 * time.Second)},
		Payload:     map[string]any{"turn": taskBTurn, "origin": "tool"},
	})

	handler := NewRuntimeHandlerWithSessionsAndTasks(nil, writer, nil, nil)
	handler.SetFileStore(files)
	return handler, sessionID
}

// Older records can carry a close stamp without the status flipping to
// closed; the closed flag has to follow either.
func TestTaskClosedFollowsACloseStamp(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	events := []storage.SessionEvent{
		teamEvent(1, types.EventTeamSessionCreated, "fs_test_session:worker:1", "", "", "worker", at, map[string]any{
			"team_session": map[string]any{
				"id": "fs_test_session:worker:1", "team_id": "worker", "lifecycle": "isolated",
				"task_key": "task-a", "status": "completed", "session_seq": 1,
				"closed_at": "2026-01-02T03:05:00Z",
			},
		}),
		teamEvent(2, types.EventTeamTurnStarted, "fs_test_session:worker:1", "ft_a", "tt_1", "worker", at, map[string]any{"input": "做点事"}),
		teamEvent(3, types.EventTeamTurnEnded, "fs_test_session:worker:1", "ft_a", "tt_1", "worker", at, map[string]any{"stop_reason": "end_turn"}),
	}
	view := sidebarTasksViewOf(&eval.SessionFacts{FlowSessionID: "fs_test_session", Events: events,
		FlowTurns: []eval.FlowTurnFact{{FlowTurnID: "ft_a", Origin: "tool"}}})
	require.Len(t, view.Tasks, 1)
	assert.True(t, view.Tasks[0].Closed)
	assert.Equal(t, taskStateDone, view.Tasks[0].State)
	assert.Equal(t, 1, view.Summary.Done)
}

func dispatchedTaskSession(seq int64, id, team, taskKey, dispatchedBy string, at time.Time) storage.SessionEvent {
	session := map[string]any{
		"id":              id,
		"flow_session_id": "fs_test_session",
		"team_id":         team,
		"lifecycle":       "isolated",
		"task_key":        taskKey,
		"session_seq":     1,
		"dispatch_count":  1,
		"status":          "completed",
	}
	if dispatchedBy != "" {
		session["dispatched_by"] = map[string]any{"team_session_id": dispatchedBy, "call_id": dispatchedBy}
	}
	return teamEvent(seq, types.EventTeamSessionCreated, id, "", "", team, at, map[string]any{"team_session": session})
}

// A task's parent is the task of the first instance that another task
// dispatched. An instance dispatched by the shared entry, and a later instance
// of a task whose first instance came from the entry, both do not change that.
func TestSidebarTasksParentKeyFollowsTheFirstTaskDispatcher(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	events := []storage.SessionEvent{
		teamEvent(1, types.EventTeamSessionCreated, "fs_test_session:entry", "", "", "entry", at, map[string]any{
			"team_session": map[string]any{
				"id": "fs_test_session:entry", "team_id": "entry", "lifecycle": "shared", "task_key": "",
			},
		}),
		dispatchedTaskSession(2, "fs_test_session:worker:1", "worker", "task-a", "fs_test_session:entry", at),
		dispatchedTaskSession(3, "fs_test_session:worker:2", "worker", "task-b", "fs_test_session:worker:1", at.Add(time.Second)),
		dispatchedTaskSession(4, "fs_test_session:worker:3", "worker", "task-c", "fs_test_session:entry", at),
		dispatchedTaskSession(5, "fs_test_session:worker:4", "worker", "task-c", "fs_test_session:worker:1", at.Add(2*time.Second)),
		dispatchedTaskSession(6, "fs_test_session:worker:5", "worker", "task-d", "fs_test_session:ghost", at),
	}
	view := sidebarTasksViewOf(&eval.SessionFacts{FlowSessionID: "fs_test_session", Events: events})
	byKey := map[string]taskView{}
	for _, task := range view.Tasks {
		byKey[task.TaskKey] = task
	}
	assert.Equal(t, "", byKey["task-a"].ParentTaskKey, "dispatched by the shared entry means a root")
	assert.Equal(t, "task-a", byKey["task-b"].ParentTaskKey)
	assert.Equal(t, "task-a", byKey["task-c"].ParentTaskKey, "the first instance of task-c has no task dispatcher; the next one names the parent")
	assert.Equal(t, "", byKey["task-d"].ParentTaskKey, "a dispatcher outside this view leaves the task at the root")
}

// A dispatch cycle cannot be drawn as a tree: every task on it becomes a root.
func TestSidebarTasksParentCycleFallsBackToRoot(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	events := []storage.SessionEvent{
		dispatchedTaskSession(1, "fs_test_session:worker:1", "worker", "task-p", "fs_test_session:worker:2", at),
		dispatchedTaskSession(2, "fs_test_session:worker:2", "worker", "task-q", "fs_test_session:worker:1", at.Add(time.Second)),
	}
	view := sidebarTasksViewOf(&eval.SessionFacts{FlowSessionID: "fs_test_session", Events: events})
	require.Len(t, view.Tasks, 2)
	for _, task := range view.Tasks {
		assert.Equal(t, "", task.ParentTaskKey, task.TaskKey)
	}
}

func TestConclusionLineSkipsControlMarkers(t *testing.T) {
	assert.Equal(t, "结论是配置缺失", conclusionLine("@decision 结论是配置缺失\n详情如下"))
	assert.Equal(t, "首行就是结论", conclusionLine("首行就是结论\n第二行"))
	assert.Equal(t, "配置缺失", conclusionLine("# 配置缺失\n详情"))
	assert.Equal(t, "回滚记录缺失", conclusionLine("@decision\n\n回滚记录缺失"))
	assert.Equal(t, "只有一行", conclusionLine("只有一行"))
}

func TestTaskTitlePrefersTheUsersQuestion(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	events := []storage.SessionEvent{
		teamEvent(1, types.EventTeamSessionCreated, "fs_test_session:worker:1", "ft_a", "", "worker", at, map[string]any{
			"team_session": map[string]any{
				"id": "fs_test_session:worker:1", "team_id": "worker", "lifecycle": "isolated",
				"task_key": "task-a", "status": "running", "session_seq": 1,
			},
		}),
		teamEvent(2, types.EventTeamTurnStarted, "fs_test_session:worker:1", "ft_a", "tt_1", "worker", at, map[string]any{
			"input": "只读分析任务（不改码）。",
		}),
	}
	view := sidebarTasksViewOf(&eval.SessionFacts{FlowSessionID: "fs_test_session", Events: events,
		FlowTurns: []eval.FlowTurnFact{
			{FlowTurnID: "ft_u", Origin: "user", Input: "帮我查一下发布失败的原因"},
			{FlowTurnID: "ft_a", Origin: "tool", CausedBy: "ft_u"},
		}})
	require.Len(t, view.Tasks, 1)
	assert.Equal(t, "帮我查一下发布失败的原因", view.Tasks[0].Title)
}

// A task whose latest turn never ended only looks running from the events. When
// recovery names that execution as interrupted, the task row has to read
// interrupted too, or the rail says 进行中 under a session row that says 已中断.
func TestSidebarTasksMarkRecoveredInterruptionAsInterrupted(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	events := []storage.SessionEvent{
		taskSession(1, "fs_test_session:worker:1", "worker", "task-a", "running", 1, at),
		teamEvent(2, types.EventTeamTurnStarted, "fs_test_session:worker:1", "ft_task", "tt_1", "worker", at.Add(time.Second), map[string]any{
			"input": "跑一下测试",
		}),
	}
	facts := &eval.SessionFacts{
		FlowSessionID: "fs_test_session",
		Events:        events,
		FlowTurns:     []eval.FlowTurnFact{{FlowTurnID: "ft_task", Origin: "tool"}},
	}

	live := sidebarTasksViewOf(facts)
	require.Len(t, live.Tasks, 1)
	require.Equal(t, taskStateRunning, live.Tasks[0].State)
	require.Equal(t, 1, live.Summary.Running)

	interrupted := []types.InterruptedExecution{{
		Kind:          "team_turn",
		FlowTurnID:    "ft_task",
		TeamID:        "worker",
		TeamSessionID: "fs_test_session:worker:1",
		TeamTurnID:    "tt_1",
		StartedSeq:    2,
	}}
	stalled := sidebarTasksViewWithInterrupted(facts, interrupted)
	require.Len(t, stalled.Tasks, 1)
	require.Equal(t, taskStateInterrupted, stalled.Tasks[0].State)
	require.Equal(t, 0, stalled.Summary.Running)
	require.Equal(t, 1, stalled.Summary.Interrupted)
}
