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

type topologyFixtureRuntime struct {
	mockRuntime
	topology types.FlowTopology
}

func (r *topologyFixtureRuntime) Topology(context.Context, string) (types.FlowTopology, error) {
	return r.topology, nil
}

func taskFixtureTopology() types.FlowTopology {
	return types.FlowTopology{
		FlowID: "demo",
		Entry:  "entry",
		Teams: []types.TopologyTeam{
			{Name: "entry", Entry: true, Lifecycle: "shared", Status: "idle", Instances: 1,
				InstanceList: []types.TopologyInstance{
					{Instance: "fs_task_fixture:entry", Status: types.SessionCompleted},
				}},
			{Name: "worker", Lifecycle: "isolated", Status: "running", Instances: 2,
				Calls:      []types.TopologyCall{{Name: "patch", Type: "agent", Agent: "fixer"}},
				CallStatus: map[string]string{"patch": "running"},
				InstanceList: []types.TopologyInstance{
					{TaskKey: "task-a", Instance: "fs_task_fixture:worker:1", Status: types.SessionCompleted, DispatchCount: 1, Continuable: true},
					{TaskKey: "task-z", Instance: "fs_task_fixture:worker:2", Status: types.SessionRunning, DispatchCount: 1, Continuable: true},
				}},
			{Name: "other", Lifecycle: "isolated", Status: "idle", Instances: 1,
				InstanceList: []types.TopologyInstance{
					{TaskKey: "task-b", Instance: "fs_task_fixture:other:1", Status: types.SessionCompleted, DispatchCount: 1},
				}},
		},
	}
}

// The tree view reads the session's execution tree. Asked for one task it must
// answer that task's thread only, the same line the record filter draws.
func TestSessionNodesFilterByTask(t *testing.T) {
	handler, sessionID := newTaskFixture(t)

	get := func(query string) (*httptest.ResponseRecorder, map[string]any) {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, "/api/sessions/"+sessionID+"/nodes"+query, nil)
		request.SetPathValue("id", sessionID)
		recorder := httptest.NewRecorder()
		handler.HandleSessionNodes(recorder, request)
		var body map[string]any
		if recorder.Code == http.StatusOK {
			require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
		}
		return recorder, body
	}

	recorder, body := get("?task_key=task-a")
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	nodes, ok := body["nodes"].([]any)
	require.True(t, ok)
	ids := map[string]map[string]any{}
	for _, raw := range nodes {
		node, _ := raw.(map[string]any)
		id, _ := node["id"].(string)
		ids[id] = node
	}
	assert.Contains(t, ids, "fs_task_fixture:worker:1", "the task instance stays")
	assert.Contains(t, ids, "ft_a", "the task's own flow turn stays")
	assert.Contains(t, ids, "ft_user", "the question turn stays as the tree root")
	assert.NotContains(t, ids, "fs_task_fixture:other:1", "another task's instance is left out")
	assert.NotContains(t, ids, "ft_b", "another task's turn is left out")
	assert.NotContains(t, ids, "fs_task_fixture:entry", "the shared entry's session is left out")

	// Without the filter the endpoint answers the whole session, unchanged.
	_, whole := get("")
	wholeNodes, _ := whole["nodes"].([]any)
	wholeIDs := map[string]bool{}
	for _, raw := range wholeNodes {
		node, _ := raw.(map[string]any)
		id, _ := node["id"].(string)
		wholeIDs[id] = true
	}
	assert.True(t, wholeIDs["fs_task_fixture:worker:1"])
	assert.True(t, wholeIDs["fs_task_fixture:other:1"])

	// A task_key that names nothing is a 404, not an empty tree.
	unknown, _ := get("?task_key=task-zzz")
	assert.Equal(t, http.StatusNotFound, unknown.Code)
	assert.Contains(t, unknown.Body.String(), "not found")
}

// The run board's topology is session-wide by nature; a task page narrows it
// to the Teams, instances and Call state of that task.
func TestTopologyFilterByTask(t *testing.T) {
	handler, sessionID := newTaskFixture(t)
	handler.runtime = &topologyFixtureRuntime{topology: taskFixtureTopology()}

	get := func(query string) (*httptest.ResponseRecorder, types.FlowTopology) {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, "/api/sessions/"+sessionID+"/topology"+query, nil)
		request.SetPathValue("id", sessionID)
		recorder := httptest.NewRecorder()
		handler.HandleTopology(recorder, request)
		var body types.FlowTopology
		if recorder.Code == http.StatusOK {
			require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
		}
		return recorder, body
	}

	recorder, scoped := get("?task_key=task-a")
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Len(t, scoped.Teams, 1, "only the task's own Team is on the board")
	team := scoped.Teams[0]
	assert.Equal(t, "worker", team.Name)
	assert.Equal(t, 1, team.Instances, "the Team counts this task's instance, not the other task's")
	assert.Equal(t, 0, team.RunningInstances, "another task's running instance does not make this task run")
	assert.Equal(t, "idle", team.Status)
	require.Len(t, team.InstanceList, 1)
	assert.Equal(t, "fs_task_fixture:worker:1", team.InstanceList[0].Instance)
	assert.Nil(t, team.CallStatus, "the Team call status of other instances is not carried over")
	require.Len(t, team.Calls, 1, "the Team's call wiring stays whole")

	recorder, otherScope := get("?task_key=task-b")
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Len(t, otherScope.Teams, 1)
	assert.Equal(t, "other", otherScope.Teams[0].Name)

	// Without the filter the whole Flow graph is answered, unchanged.
	_, whole := get("")
	require.Len(t, whole.Teams, 3)
	assert.Equal(t, "entry", whole.Teams[0].Name)

	unknown, _ := get("?task_key=task-zzz")
	assert.Equal(t, http.StatusNotFound, unknown.Code)
	assert.Contains(t, unknown.Body.String(), "not found")

	bad, _ := get("?task_key=bad%0Akey")
	assert.Equal(t, http.StatusBadRequest, bad.Code)
}

// A Task lists its call state from the agent sessions of its own instances:
// another task running the same Team must not light the task's Calls up.
func TestTaskCallStatusFollowsTaskInstances(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	events := []storage.SessionEvent{
		taskSession(1, "fs_test_session:worker:1", "worker", "task-a", "completed", 1, at),
		taskSession(2, "fs_test_session:worker:2", "worker", "task-b", "running", 1, at),
		teamEvent(3, types.EventAgentSessionCreated, "fs_test_session:worker:1", "ft_a", "", "worker", at, map[string]any{
			"agent_session": map[string]any{"id": "fs:worker:1:patch", "team_session_id": "fs_test_session:worker:1", "call_id": "patch", "agent_id": "fixer", "status": "running"},
		}),
		teamEvent(4, types.EventAgentSessionUpdated, "fs_test_session:worker:1", "ft_a", "", "worker", at, map[string]any{
			"agent_session": map[string]any{"id": "fs:worker:1:patch", "team_session_id": "fs_test_session:worker:1", "call_id": "patch", "agent_id": "fixer", "status": "completed"},
		}),
		teamEvent(5, types.EventAgentSessionCreated, "fs_test_session:worker:1", "ft_a", "", "worker", at, map[string]any{
			"agent_session": map[string]any{"id": "fs:worker:1:review", "team_session_id": "fs_test_session:worker:1", "call_id": "review", "agent_id": "reviewer", "status": "completed"},
		}),
		teamEvent(6, types.EventAgentSessionCreated, "fs_test_session:worker:2", "ft_b", "", "worker", at, map[string]any{
			"agent_session": map[string]any{"id": "fs:worker:2:patch", "team_session_id": "fs_test_session:worker:2", "call_id": "patch", "agent_id": "fixer", "status": "running"},
		}),
	}
	facts := &eval.SessionFacts{FlowSessionID: "fs_test_session", Events: events, FlowTurns: []eval.FlowTurnFact{
		{FlowTurnID: "ft_a", Origin: "tool"},
		{FlowTurnID: "ft_b", Origin: "tool"},
	}}
	threads := buildTaskThreads(facts)
	require.Contains(t, threads, "task-a")
	require.Contains(t, threads, "task-b")

	status := taskCallStatus(facts, threads["task-a"])
	assert.Equal(t, map[string]string{"patch": "idle", "review": "idle"}, status,
		"this task's own calls only; its instance finished them")
	assert.Equal(t, map[string]string{"patch": "running"}, taskCallStatus(facts, threads["task-b"]))
}
