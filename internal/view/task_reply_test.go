package view

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/eval"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func flowTurnEvent(seq int64, eventType, flowTurnID, teamSessionID, teamTurnID, teamID string, at time.Time, payload map[string]any) storage.SessionEvent {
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

func flattenTaskEvents(groups []*turnPage) []storage.SessionEvent {
	var out []storage.SessionEvent
	for _, group := range groups {
		out = append(out, group.events...)
	}
	return out
}

// The user-visible answer of a question can be produced on a later turn of the
// same question (the entry Team waking up after a task reported back). The task
// view keeps that ask/answer while still hiding the entry Team's process.
func TestTaskThreadKeepsAnswerFromLaterTurn(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	events := []storage.SessionEvent{
		flowTurnEvent(1, types.EventFlowTurnStarted, "ft_u", "", "", "", at, map[string]any{
			"input": "任务问题",
			"turn":  types.FlowTurn{ID: "ft_u", FlowSessionID: "fs_test_session", Origin: "user", Input: "任务问题"},
		}),
		flowTurnEvent(2, types.EventTeamTurnStarted, "ft_u", "fs_test_session:entry", "tt_entry", "entry", at, map[string]any{"input": "任务问题"}),
		flowTurnEvent(3, types.EventTeamTurnEnded, "ft_u", "fs_test_session:entry", "tt_entry", "entry", at, map[string]any{
			"stop_reason": "end_turn",
			"team_result": map[string]any{"reply": "入口已安排任务"},
		}),
		flowTurnEvent(4, types.EventFlowTurnEnded, "ft_u", "", "", "", at.Add(time.Second), map[string]any{
			"origin": "user", "reply": "", "stop_reason": "end_turn",
		}),
		flowTurnEvent(5, types.EventFlowTurnStarted, "ft_a", "", "", "", at.Add(2*time.Second), map[string]any{
			"turn": types.FlowTurn{ID: "ft_a", FlowSessionID: "fs_test_session", Origin: "tool"},
		}),
		taskSession(6, "fs_test_session:worker:1", "worker", "task-a", "completed", 1, at.Add(2*time.Second)),
		flowTurnEvent(7, types.EventTeamTurnStarted, "ft_a", "fs_test_session:worker:1", "tt_a", "worker", at.Add(3*time.Second), map[string]any{"input": "结果呢"}),
		flowTurnEvent(8, types.EventTeamTurnEnded, "ft_a", "fs_test_session:worker:1", "tt_a", "worker", at.Add(4*time.Second), map[string]any{
			"stop_reason": "end_turn",
			"team_result": map[string]any{"reply": "任务完成"},
		}),
		flowTurnEvent(9, types.EventFlowTurnEnded, "ft_a", "", "", "", at.Add(4*time.Second), map[string]any{"origin": "tool"}),
		// The entry Team wakes up after the task reports back and writes the
		// answer the user sees. Its process must stay hidden, its reply must stay.
		flowTurnEvent(10, types.EventFlowTurnStarted, "ft_ans", "", "", "", at.Add(5*time.Second), map[string]any{
			"turn": types.FlowTurn{ID: "ft_ans", FlowSessionID: "fs_test_session", Origin: "tool"},
		}),
		flowTurnEvent(11, types.EventTeamTurnStarted, "ft_ans", "fs_test_session:entry", "tt_entry2", "entry", at.Add(5*time.Second), map[string]any{"input": "汇总"}),
		flowTurnEvent(12, types.EventTeamTurnEnded, "ft_ans", "fs_test_session:entry", "tt_entry2", "entry", at.Add(6*time.Second), map[string]any{
			"stop_reason": "end_turn",
			"team_result": map[string]any{"reply": "入口汇总过程"},
		}),
		flowTurnEvent(13, types.EventFlowTurnEnded, "ft_ans", "", "", "", at.Add(6*time.Second), map[string]any{
			"origin": "tool", "reply": "这是最终答复", "stop_reason": "end_turn",
		}),
	}
	facts := &eval.SessionFacts{
		FlowSessionID: "fs_test_session",
		Events:        events,
		FlowTurns: []eval.FlowTurnFact{
			{FlowTurnID: "ft_u", Origin: "user", Input: "任务问题"},
			{FlowTurnID: "ft_a", Origin: "tool", CausedBy: "ft_u"},
			{FlowTurnID: "ft_ans", Origin: "tool", CausedBy: "ft_u"},
		},
	}
	threads := buildTaskThreads(facts)
	require.Contains(t, threads, "task-a")
	thread := threads["task-a"]
	assert.Equal(t, "任务问题", thread.title)

	groups, _ := groupEventsByTurn(facts, nil)
	kept := flattenTaskEvents(filterGroupsForTask(groups, thread))

	var replies []string
	sawEntryProcess := false
	for _, event := range kept {
		if event.Type == types.EventFlowTurnEnded {
			replies = append(replies, stringField(event.Payload, "reply"))
		}
		if event.TeamSessionID == "fs_test_session:entry" && event.Type == types.EventTeamTurnStarted {
			sawEntryProcess = true
		}
	}
	assert.Contains(t, replies, "这是最终答复", "the answer written on the wake-up turn stays in the task view")
	assert.False(t, sawEntryProcess, "the shared entry's process stays hidden")
}

// A message sent from a task view goes to the entry Team with a reply_task
// block. That question joins the task's thread (so it is visible where it was
// written) while a reply aimed at another task stays out of it.
func TestReplyTaskQuestionJoinsTaskThread(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	replyBlock := func(taskKey string) []types.ContextBlock {
		return []types.ContextBlock{{
			ID: taskKey, Kind: types.ContextBlockReplyTask,
			Text:      "用户这条消息是在回复任务 task_key=" + taskKey + "。",
			Placement: types.ContextPlacementUser, Stability: types.ContextStabilityDynamic,
		}}
	}
	taskReplyTurn := func(seq int64, turnID, taskKey, input, reply string) []storage.SessionEvent {
		return []storage.SessionEvent{
			flowTurnEvent(seq, types.EventFlowTurnStarted, turnID, "", "", "", at, map[string]any{
				"input": input,
				"turn": types.FlowTurn{ID: turnID, FlowSessionID: "fs_test_session", Origin: "user", Input: input,
					ContextBlocks: replyBlock(taskKey)},
			}),
			flowTurnEvent(seq+1, types.EventTeamTurnStarted, turnID, "fs_test_session:entry", "tt_"+turnID, "entry", at, map[string]any{"input": input}),
			flowTurnEvent(seq+2, types.EventFlowTurnEnded, turnID, "", "", "", at, map[string]any{
				"origin": "user", "reply": reply, "stop_reason": "end_turn",
			}),
		}
	}
	events := []storage.SessionEvent{
		taskSession(1, "fs_test_session:worker:1", "worker", "task-a", "completed", 1, at),
		flowTurnEvent(2, types.EventTeamTurnStarted, "ft_a", "fs_test_session:worker:1", "tt_a", "worker", at, map[string]any{"input": "做任务"}),
		flowTurnEvent(3, types.EventFlowTurnEnded, "ft_a", "", "", "", at, map[string]any{"origin": "tool"}),
	}
	events = append(events, taskReplyTurn(10, "ft_r1", "task-a", "紧接着追问一句", "入口的答复")...)
	events = append(events, taskReplyTurn(20, "ft_r2", "task-b", "另一个任务的追问", "另一条答复")...)

	facts := &eval.SessionFacts{
		FlowSessionID: "fs_test_session",
		Events:        events,
		FlowTurns: []eval.FlowTurnFact{
			{FlowTurnID: "ft_a", Origin: "tool"},
			{FlowTurnID: "ft_r1", Origin: "user", Input: "紧接着追问一句"},
			{FlowTurnID: "ft_r2", Origin: "user", Input: "另一个任务的追问"},
		},
	}
	threads := buildTaskThreads(facts)
	require.Contains(t, threads, "task-a")
	thread := threads["task-a"]
	assert.True(t, thread.roots["ft_r1"], "a reply to this task belongs to its thread")
	assert.False(t, thread.roots["ft_r2"], "a reply to another task does not")

	groups, _ := groupEventsByTurn(facts, nil)
	kept := flattenTaskEvents(filterGroupsForTask(groups, thread))
	keptTurns := map[string]bool{}
	var sawReply, sawEntryProcess, sawOther bool
	for _, event := range kept {
		keptTurns[event.FlowTurnID] = true
		if event.Type == types.EventFlowTurnEnded && stringField(event.Payload, "reply") == "入口的答复" {
			sawReply = true
		}
		if event.TeamSessionID == "fs_test_session:entry" && event.Type == types.EventTeamTurnStarted {
			sawEntryProcess = true
		}
		if event.FlowTurnID == "ft_r2" {
			sawOther = true
		}
	}
	assert.True(t, sawReply, "the reply's own question and answer are shown in the task view")
	assert.False(t, sawEntryProcess, "the entry process behind the reply stays hidden")
	assert.False(t, sawOther, "another task's reply thread stays out")

	// The original question still titles the task.
	assert.Equal(t, "做任务", threads["task-a"].states["fs_test_session:worker:1"].goal)
}

// A message from a task view targets the entry Team and carries the task as a
// hidden reply_task block; an explicit target or an unknown task is refused.
func TestTurnReplyTaskCarriesHiddenContext(t *testing.T) {
	handler, sessionID := newTaskFixture(t)
	runtime := &targetedHandlerRuntime{}
	handler.runtime = runtime

	post := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, "/api/sessions/"+sessionID+"/turns?wait=1", strings.NewReader(body))
		request.SetPathValue("id", sessionID)
		recorder := httptest.NewRecorder()
		handler.HandleTurns(recorder, request)
		return recorder
	}

	recorder := post(`{"input":"接着看","reply_task_key":"task-a"}`)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.NotNil(t, runtime.received)
	assert.Empty(t, runtime.received.Team, "a task reply goes to the entry Team")
	assert.Empty(t, runtime.received.TaskKey)
	assert.Equal(t, "接着看", runtime.received.Text)

	var hint types.ContextBlock
	for _, block := range runtime.received.Blocks {
		if block.Kind == types.ContextBlockReplyTask {
			hint = block
		}
	}
	require.Equal(t, "task-a", hint.ID)
	assert.Contains(t, hint.Text, `subagent_type="worker"`)
	assert.Contains(t, hint.Text, `continue_of="task-a"`)
	assert.Contains(t, hint.Text, "看看发布失败", "the hint names the task the reader is replying to")

	// An explicit target wins over the reply hint, and the hint is not attached.
	recorder = post(`{"input":"直接问","team":"worker","task_key":"task-b","reply_task_key":"task-a"}`)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.NotNil(t, runtime.received)
	assert.Equal(t, "worker", runtime.received.Team)
	for _, block := range runtime.received.Blocks {
		assert.NotEqual(t, types.ContextBlockReplyTask, block.Kind)
	}

	unknown := post(`{"input":"接着看","reply_task_key":"task-zzz"}`)
	assert.Equal(t, http.StatusNotFound, unknown.Code)
	assert.Contains(t, unknown.Body.String(), "not found")

	bad := post(`{"input":"接着看","reply_task_key":"bad\nkey"}`)
	assert.Equal(t, http.StatusBadRequest, bad.Code)
}
