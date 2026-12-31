package flow

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// gatedTeamRuntime records every Team run and can hold a Team inside its
// round until the test releases it, which is what lets a test send another
// message while one Team is still executing.
type gatedTeamRuntime struct {
	mu       sync.Mutex
	runs     []string
	inputs   map[string][]string
	steering map[string]types.SteeringSource
	entered  map[string]chan struct{}
	release  map[string]chan struct{}
	next     map[string]*types.Route
	// nextQueue lets a test give one Team different routes on successive runs
	// (pop first, fall back to next).
	nextQueue map[string][]*types.Route
	// records are the records a Team produces on each run.
	records map[string][]types.SharedRecord
	// received records the records each Team received on each run.
	received map[string][][]types.SharedRecord
	active   int
	maxSeen  int
	finished map[string]int
	// gateEach makes unblock supply one release per run instead of closing the
	// release channel once for every run of that Team.
	gateEach bool
}

func newGatedTeamRuntime(teams ...string) *gatedTeamRuntime {
	r := &gatedTeamRuntime{
		inputs:    make(map[string][]string),
		steering:  make(map[string]types.SteeringSource),
		entered:   make(map[string]chan struct{}),
		release:   make(map[string]chan struct{}),
		nextQueue: make(map[string][]*types.Route),
		records:   make(map[string][]types.SharedRecord),
		received:  make(map[string][][]types.SharedRecord),
		finished:  make(map[string]int),
	}
	for _, team := range teams {
		r.entered[team] = make(chan struct{}, 16)
		r.release[team] = make(chan struct{})
	}
	return r
}

func (r *gatedTeamRuntime) Run(ctx context.Context, req types.TeamTurnRequest) (types.TeamTurnResult, error) {
	team := req.TeamTurn.TeamID
	r.mu.Lock()
	r.runs = append(r.runs, team)
	r.inputs[team] = append(r.inputs[team], req.Input)
	r.received[team] = append(r.received[team], append([]types.SharedRecord(nil), req.Records...))
	if _, ok := r.steering[team]; !ok {
		r.steering[team] = req.Steering
	}
	r.active++
	if r.active > r.maxSeen {
		r.maxSeen = r.active
	}
	entered := r.entered[team]
	release := r.release[team]
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.active--
		r.finished[team]++
		r.mu.Unlock()
	}()
	if entered != nil {
		entered <- struct{}{}
	}
	if release != nil {
		select {
		case <-release:
		case <-ctx.Done():
			return types.TeamTurnResult{Turn: req.TeamTurn}, ctx.Err()
		}
	}
	r.mu.Lock()
	next := r.next[team]
	if queued := r.nextQueue[team]; len(queued) > 0 {
		next = queued[0]
		r.nextQueue[team] = queued[1:]
	}
	records := append([]types.SharedRecord(nil), r.records[team]...)
	r.mu.Unlock()
	if next == nil {
		next = &types.Route{Action: types.NextProceed}
	}
	return types.TeamTurnResult{
		Turn:    req.TeamTurn,
		Reply:   team + " answered",
		Records: records,
		Next:    next,
	}, nil
}

func (r *gatedTeamRuntime) waitStarted(t *testing.T, team string) {
	t.Helper()
	select {
	case <-r.entered[team]:
	case <-time.After(3 * time.Second):
		t.Fatalf("team %q never started", team)
	}
}

func (r *gatedTeamRuntime) recorded(team string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.inputs[team]))
	copy(out, r.inputs[team])
	return out
}

func (r *gatedTeamRuntime) steeringOf(team string) types.SteeringSource {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.steering[team]
}

func (r *gatedTeamRuntime) unblock(team string) {
	if r.gateEach {
		r.release[team] <- struct{}{}
		return
	}
	close(r.release[team])
}

func (r *gatedTeamRuntime) maxConcurrency() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.maxSeen
}

func (r *gatedTeamRuntime) receivedBy(team string) [][]types.SharedRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([][]types.SharedRecord, len(r.received[team]))
	for i, records := range r.received[team] {
		out[i] = append([]types.SharedRecord(nil), records...)
	}
	return out
}

func (r *gatedTeamRuntime) finishedCount(team string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.finished[team]
}

func (r *gatedTeamRuntime) startedCount(team string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	count := 0
	for _, run := range r.runs {
		if run == team {
			count++
		}
	}
	return count
}

func parallelTestDefinitions(extra ...string) *types.Definitions {
	defs := &types.Definitions{
		Flow: types.Flow{
			ID:          "code-fix",
			EntryTeamID: "default",
			Teams: map[string]types.FlowTeamBinding{
				"default": {
					ID:     "default",
					TeamID: "default-team",
					Inputs: types.InputSpec{UserMessage: true},
				},
			},
		},
		Teams: map[string]types.Team{
			"default-team": {ID: "default-team"},
		},
	}
	for _, name := range extra {
		defs.Flow.Teams[name] = types.FlowTeamBinding{
			ID:     name,
			TeamID: name + "-team",
			Inputs: types.InputSpec{UserMessage: true},
		}
		defs.Teams[name+"-team"] = types.Team{ID: name + "-team"}
	}
	return defs
}

// A Team running in the session must not swallow a message that is not aimed
// at it. The default message has no "@name", so its target is the entry Team
// (default) exactly as it is when nothing is running — the running Team's
// Agent loop never reads it.
func TestRunningTeamDoesNotHijackDefaultInput(t *testing.T) {
	defs := parallelTestDefinitions("alpha")
	teamRuntime := newGatedTeamRuntime("alpha")
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(quietTempDir(t)))
	rt := newTestRuntime(defs, teamRuntime, writer, nil)
	session := seedMailboxSession(t, rt, "fs-par-default", types.SessionIdle)

	alphaDone := make(chan error, 1)
	go func() {
		_, err := rt.HandleUserInput(context.Background(), session.ID, types.UserInput{Text: "@alpha 第一个任务"})
		alphaDone <- err
	}()
	teamRuntime.waitStarted(t, "alpha")

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	result, err := rt.HandleUserInput(ctx, session.ID, types.UserInput{Text: "默认消息"})
	require.NoError(t, err, "a default message must run while another Team is running")
	require.Contains(t, result.Reply, "default answered",
		"the default message must be answered by the entry Team")

	require.Equal(t, []string{"默认消息"}, teamRuntime.recorded("default"))
	require.Equal(t, []string{"第一个任务"}, teamRuntime.recorded("alpha"),
		"the running Team must not receive the default message")
	require.Empty(t, teamRuntime.steeringOf("alpha")(),
		"the running Team's steering inbox must stay empty")

	teamRuntime.unblock("alpha")
	require.NoError(t, <-alphaDone)
}

// A message aimed at another Team starts that Team's turn while the first is
// still running: the session no longer serialises every Team behind the one
// that happens to be executing.
func TestAimedMessageStartsAnotherTeamWhileOneIsRunning(t *testing.T) {
	defs := parallelTestDefinitions("alpha", "beta")
	teamRuntime := newGatedTeamRuntime("alpha", "beta")
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(quietTempDir(t)))
	rt := newTestRuntime(defs, teamRuntime, writer, nil)
	session := seedMailboxSession(t, rt, "fs-par-beta", types.SessionIdle)

	alphaDone := make(chan error, 1)
	go func() {
		_, err := rt.HandleUserInput(context.Background(), session.ID, types.UserInput{Text: "@alpha 第一个任务"})
		alphaDone <- err
	}()
	teamRuntime.waitStarted(t, "alpha")

	result, err := rt.SubmitInput(context.Background(), session.ID, "@beta 第二个任务", nil)
	require.NoError(t, err)
	require.False(t, result.Steered, "a message aimed at another Team is not steered into the running one")

	require.Eventually(t, func() bool {
		return len(teamRuntime.recorded("beta")) == 1
	}, 3*time.Second, 10*time.Millisecond, "the aimed Team must start while the first is still running")
	require.Equal(t, []string{"第二个任务"}, teamRuntime.recorded("beta"))
	require.Empty(t, teamRuntime.steeringOf("alpha")(),
		"the message aimed at beta must not reach alpha's running turn")

	teamRuntime.unblock("alpha")
	require.NoError(t, <-alphaDone)
}

// A message aimed at the Team that is running still joins its round: steering
// injects into the Agent loop of that very Team.
func TestAimedMessageForRunningTeamSteersIntoIt(t *testing.T) {
	defs := parallelTestDefinitions("alpha")
	teamRuntime := newGatedTeamRuntime("alpha")
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(quietTempDir(t)))
	rt := newTestRuntime(defs, teamRuntime, writer, nil)
	session := seedMailboxSession(t, rt, "fs-par-steer", types.SessionIdle)

	alphaDone := make(chan error, 1)
	go func() {
		_, err := rt.HandleUserInput(context.Background(), session.ID, types.UserInput{Text: "@alpha 第一个任务"})
		alphaDone <- err
	}()
	teamRuntime.waitStarted(t, "alpha")

	result, err := rt.SubmitInput(context.Background(), session.ID, "@alpha 补充一句", nil)
	require.NoError(t, err)
	require.True(t, result.Steered, "the running Team is the target and must take its own message")

	inputs := teamRuntime.steeringOf("alpha")()
	require.Len(t, inputs, 1)
	require.Equal(t, "补充一句", contextBlockTextOf(inputs[0].Blocks))

	teamRuntime.unblock("alpha")
	require.NoError(t, <-alphaDone)
}

// The asynchronous entry point routes a plain message to the entry Team just
// like the synchronous one does: another Team's running turn neither takes it
// nor delays it.
func TestSubmitDefaultMessageRunsWhileOtherTeamRuns(t *testing.T) {
	defs := parallelTestDefinitions("alpha")
	teamRuntime := newGatedTeamRuntime("alpha")
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(quietTempDir(t)))
	rt := newTestRuntime(defs, teamRuntime, writer, nil)
	session := seedMailboxSession(t, rt, "fs-par-submit-default", types.SessionIdle)

	alphaDone := make(chan error, 1)
	go func() {
		_, err := rt.HandleUserInput(context.Background(), session.ID, types.UserInput{Text: "@alpha 第一个任务"})
		alphaDone <- err
	}()
	teamRuntime.waitStarted(t, "alpha")

	result, err := rt.SubmitInput(context.Background(), session.ID, "默认消息", nil)
	require.NoError(t, err)
	require.False(t, result.Steered, "a default message is not steered into another Team")

	require.Eventually(t, func() bool {
		return len(teamRuntime.recorded("default")) == 1
	}, 3*time.Second, 10*time.Millisecond, "the entry Team must answer while alpha keeps running")
	require.Equal(t, []string{"默认消息"}, teamRuntime.recorded("default"))
	require.Empty(t, teamRuntime.steeringOf("alpha")(),
		"alpha's running turn must not read the default message")

	teamRuntime.unblock("alpha")
	require.NoError(t, <-alphaDone)
}

// Two messages for the same Team keep their order: the second waits in the
// mailbox while the first round is running and starts once it frees the slot.
func TestMessagesForSameTeamQueueInOrder(t *testing.T) {
	defs := parallelTestDefinitions("alpha")
	teamRuntime := newGatedTeamRuntime("default")
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(quietTempDir(t)))
	rt := newTestRuntime(defs, teamRuntime, writer, nil)
	session := seedMailboxSession(t, rt, "fs-par-queue", types.SessionIdle)

	firstDone := make(chan error, 1)
	go func() {
		_, err := rt.HandleUserInput(context.Background(), session.ID, types.UserInput{Text: "第一条"})
		firstDone <- err
	}()
	teamRuntime.waitStarted(t, "default")

	queued, err := rt.HandleUserInput(context.Background(), session.ID, types.UserInput{Text: "第二条"})
	require.NoError(t, err)
	require.True(t, queued.Queued, "the same Team is busy, so the message waits")

	teamRuntime.unblock("default")
	require.NoError(t, <-firstDone)

	require.Eventually(t, func() bool {
		return len(teamRuntime.recorded("default")) == 2
	}, 10*time.Second, 10*time.Millisecond, "the queued message must run once the Team is free")
	require.Equal(t, []string{"第一条", "第二条"}, teamRuntime.recorded("default"))
}

// A turn that parks for an approval keeps the session in waiting_approval even
// when another turn finishes afterwards: ResumeApproval reads that status.
func TestPendingApprovalSurvivesAnotherTurnEnding(t *testing.T) {
	defs := parallelTestDefinitions("alpha", "beta")
	teamRuntime := newGatedTeamRuntime("alpha")
	teamRuntime.next = map[string]*types.Route{"beta": {Action: types.NextWaitApproval}}
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(quietTempDir(t)))
	rt := newTestRuntime(defs, teamRuntime, writer, nil)
	session := seedMailboxSession(t, rt, "fs-par-approval", types.SessionIdle)

	alphaDone := make(chan error, 1)
	go func() {
		_, err := rt.HandleUserInput(context.Background(), session.ID, types.UserInput{Text: "@alpha 第一个任务"})
		alphaDone <- err
	}()
	teamRuntime.waitStarted(t, "alpha")

	_, err := rt.HandleUserInput(context.Background(), session.ID, types.UserInput{Text: "@beta 需要审批"})
	require.NoError(t, err)
	status, err := rt.Status(context.Background(), session.ID)
	require.NoError(t, err)
	require.Equal(t, types.SessionWaitingApproval, status.Status)

	teamRuntime.unblock("alpha")
	require.NoError(t, <-alphaDone)

	status, err = rt.Status(context.Background(), session.ID)
	require.NoError(t, err)
	require.Equal(t, types.SessionWaitingApproval, status.Status,
		"the pending approval must survive another turn ending")
}

func startTurnAsync(t *testing.T, rt *Runtime, defs *types.Definitions, session types.FlowSession, initial []activation) <-chan types.FlowTurnResult {
	t.Helper()
	done := make(chan types.FlowTurnResult, 1)
	go func() {
		result, _ := rt.runTurnWithOrigin(context.Background(), defs, session, "go", nil, initial, turnOriginUser, session.CreatedAt, nil, nil)
		done <- result
	}()
	return done
}

// C4: a finished execution releases its route at once. beta completing starts
// delta while alpha is still running; gamma (depends on alpha) must wait for
// alpha. The collected results stay in dispatch order regardless of which
// sibling finished first.
func TestReadyDispatchStartsReadySuccessorWithoutWaitingForSibling(t *testing.T) {
	defs := parallelTestDefinitions("alpha", "beta", "gamma", "delta")
	alpha := defs.Flow.Teams["alpha"]
	alpha.OnProceed = &types.Route{Action: types.NextProceed, Teams: []string{"gamma"}}
	defs.Flow.Teams["alpha"] = alpha
	beta := defs.Flow.Teams["beta"]
	beta.OnProceed = &types.Route{Action: types.NextProceed, Teams: []string{"delta"}}
	defs.Flow.Teams["beta"] = beta
	gamma := defs.Flow.Teams["gamma"]
	gamma.DependsOn = []string{"alpha"}
	defs.Flow.Teams["gamma"] = gamma
	delta := defs.Flow.Teams["delta"]
	delta.DependsOn = []string{"beta"}
	defs.Flow.Teams["delta"] = delta

	teamRuntime := newGatedTeamRuntime("alpha", "beta", "gamma", "delta")
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(quietTempDir(t)))
	rt := newTestRuntime(defs, teamRuntime, writer, nil)
	rt.SetLimits(types.RuntimeLimits{MaxParallel: 2})
	session := seedMailboxSession(t, rt, "fs-c4-ready", types.SessionIdle)

	turnDone := startTurnAsync(t, rt, defs, session, []activation{{teamID: "alpha"}, {teamID: "beta"}})
	teamRuntime.waitStarted(t, "alpha")
	teamRuntime.waitStarted(t, "beta")

	teamRuntime.unblock("beta")
	teamRuntime.waitStarted(t, "delta")
	require.Equal(t, 0, teamRuntime.startedCount("gamma"),
		"gamma depends on alpha and must not start while alpha is still running")
	require.Equal(t, 1, teamRuntime.startedCount("alpha"))
	require.Equal(t, 1, teamRuntime.startedCount("delta"))

	teamRuntime.unblock("alpha")
	teamRuntime.waitStarted(t, "gamma")
	teamRuntime.unblock("delta")
	teamRuntime.unblock("gamma")

	select {
	case result := <-turnDone:
		require.Len(t, result.TeamResults, 4)
		got := make([]string, 0, len(result.TeamResults))
		for _, teamResult := range result.TeamResults {
			got = append(got, teamResult.Turn.TeamID)
		}
		require.Equal(t, []string{"alpha", "beta", "delta", "gamma"}, got,
			"TeamResults must replay in dispatch order, not completion order")
		require.Equal(t, types.SessionIdle, result.Session.Status)
	case <-time.After(5 * time.Second):
		t.Fatal("turn did not finish after every team was unblocked")
	}
}

// C4: an aggregation point (the entry Team) is still woken once per wave and
// sees every sibling's records: beta finishing must not wake it while alpha is
// still running, and when it is woken it reads both siblings' records.
func TestReadyDispatchAggregationPointWaitsForAllSiblings(t *testing.T) {
	defs := parallelTestDefinitions("alpha", "beta")
	defs.Flow.Teams["default"] = types.FlowTeamBinding{
		ID:     "default",
		TeamID: "default-team",
		Inputs: types.InputSpec{UserMessage: true, FlowRecords: []string{"AlphaReport", "BetaReport"}},
		OnProceed: &types.Route{
			Action: types.NextProceed,
			Teams:  []string{"alpha", "beta"},
		},
	}
	alpha := defs.Flow.Teams["alpha"]
	alpha.OnProceed = &types.Route{Action: types.NextProceed, Teams: []string{"default"}}
	defs.Flow.Teams["alpha"] = alpha
	beta := defs.Flow.Teams["beta"]
	beta.OnProceed = &types.Route{Action: types.NextProceed, Teams: []string{"default"}}
	defs.Flow.Teams["beta"] = beta

	teamRuntime := newGatedTeamRuntime("default", "alpha", "beta")
	teamRuntime.gateEach = true
	for _, team := range []string{"default", "alpha", "beta"} {
		teamRuntime.release[team] = make(chan struct{}, 1)
	}
	teamRuntime.nextQueue["default"] = []*types.Route{
		{Action: types.NextProceed},
		{Action: types.NextReturn},
	}
	teamRuntime.records["alpha"] = []types.SharedRecord{{
		RecordID: "alpha-report", Name: "AlphaReport", Kind: "agent_result", Scope: types.RecordScopeTeam,
		Status: types.RecordActive, Revision: 1, Summary: "alpha report",
	}}
	teamRuntime.records["beta"] = []types.SharedRecord{{
		RecordID: "beta-report", Name: "BetaReport", Kind: "agent_result", Scope: types.RecordScopeTeam,
		Status: types.RecordActive, Revision: 1, Summary: "beta report",
	}}
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(quietTempDir(t)))
	rt := newTestRuntime(defs, teamRuntime, writer, nil)
	rt.SetLimits(types.RuntimeLimits{MaxParallel: 2})
	session := seedMailboxSession(t, rt, "fs-c4-aggregate", types.SessionIdle)

	turnDone := startTurnAsync(t, rt, defs, session, []activation{{teamID: "default"}})
	teamRuntime.waitStarted(t, "default")
	teamRuntime.unblock("default")
	teamRuntime.waitStarted(t, "alpha")
	teamRuntime.waitStarted(t, "beta")

	teamRuntime.unblock("beta")
	require.Eventually(t, func() bool { return teamRuntime.finishedCount("beta") == 1 }, 3*time.Second, 5*time.Millisecond)
	select {
	case <-teamRuntime.entered["default"]:
		t.Fatal("the entry Team was woken while alpha was still running")
	case <-time.After(100 * time.Millisecond):
	}
	require.Equal(t, 1, teamRuntime.startedCount("default"))

	teamRuntime.unblock("alpha")
	teamRuntime.waitStarted(t, "default")
	teamRuntime.unblock("default")
	require.Equal(t, 2, teamRuntime.startedCount("default"),
		"the aggregation point is woken once per wave, not once per sibling")
	require.Eventually(t, func() bool { return teamRuntime.finishedCount("default") == 2 }, 5*time.Second, 5*time.Millisecond)
	runs := teamRuntime.receivedBy("default")
	require.Len(t, runs, 2)
	require.Len(t, runs[1], 2, "the aggregation point must see both sibling records")
	names := make([]string, 0, len(runs[1]))
	for _, record := range runs[1] {
		names = append(names, record.Name)
	}
	require.ElementsMatch(t, []string{"AlphaReport", "BetaReport"}, names)

	select {
	case result := <-turnDone:
		require.Equal(t, types.SessionIdle, result.Session.Status)
	case <-time.After(5 * time.Second):
		t.Fatal("turn did not finish")
	}
}

// C4: the ready-first dispatch keeps the max_parallel ceiling: at most
// MaxParallel Team executions are in flight at once even when routes keep
// feeding new work as siblings finish.
func TestReadyDispatchRespectsMaxParallel(t *testing.T) {
	defs := parallelTestDefinitions("alpha", "beta", "gamma", "delta")
	alpha := defs.Flow.Teams["alpha"]
	alpha.OnProceed = &types.Route{Action: types.NextProceed, Teams: []string{"gamma"}}
	defs.Flow.Teams["alpha"] = alpha
	beta := defs.Flow.Teams["beta"]
	beta.OnProceed = &types.Route{Action: types.NextProceed, Teams: []string{"delta"}}
	defs.Flow.Teams["beta"] = beta

	teamRuntime := newGatedTeamRuntime("alpha", "beta", "gamma", "delta")
	teamRuntime.gateEach = true
	for _, team := range []string{"alpha", "beta", "gamma", "delta"} {
		teamRuntime.release[team] = make(chan struct{}, 1)
	}
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(quietTempDir(t)))
	rt := newTestRuntime(defs, teamRuntime, writer, nil)
	rt.SetLimits(types.RuntimeLimits{MaxParallel: 2})
	session := seedMailboxSession(t, rt, "fs-c4-limit", types.SessionIdle)

	turnDone := startTurnAsync(t, rt, defs, session, []activation{{teamID: "alpha"}, {teamID: "beta"}})
	teamRuntime.waitStarted(t, "alpha")
	teamRuntime.waitStarted(t, "beta")

	// Releasing beta frees one slot for delta while alpha still runs; the
	// ceiling must hold at 2.
	teamRuntime.unblock("beta")
	teamRuntime.waitStarted(t, "delta")
	require.LessOrEqual(t, teamRuntime.maxConcurrency(), 2,
		"at most MaxParallel executions may be in flight")

	teamRuntime.unblock("delta")
	teamRuntime.unblock("alpha")
	teamRuntime.waitStarted(t, "gamma")
	teamRuntime.unblock("gamma")
	select {
	case <-turnDone:
	case <-time.After(5 * time.Second):
		t.Fatal("turn did not finish")
	}
	require.LessOrEqual(t, teamRuntime.maxConcurrency(), 2,
		"at most MaxParallel executions may be in flight")
}

// C4/B3: a tripped max_team_turns stops new dispatches, but the executions
// already in flight are drained and their results kept before the turn ends
// with max_team_turns. The count is still accumulated per ready activation.
func TestReadyDispatchMaxTeamTurnsDrainsInFlight(t *testing.T) {
	defs := parallelTestDefinitions("alpha", "beta", "gamma")
	alpha := defs.Flow.Teams["alpha"]
	alpha.OnProceed = &types.Route{Action: types.NextProceed, Teams: []string{"gamma"}}
	defs.Flow.Teams["alpha"] = alpha
	beta := defs.Flow.Teams["beta"]
	beta.OnProceed = &types.Route{Action: types.NextProceed, Teams: []string{"gamma"}}
	defs.Flow.Teams["beta"] = beta

	teamRuntime := newGatedTeamRuntime("alpha", "beta", "gamma")
	teamRuntime.gateEach = true
	for _, team := range []string{"alpha", "beta", "gamma"} {
		teamRuntime.release[team] = make(chan struct{}, 1)
	}
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(quietTempDir(t)))
	rt := newTestRuntime(defs, teamRuntime, writer, nil)
	rt.SetLimits(types.RuntimeLimits{MaxTeamTurns: 2, MaxParallel: 2})
	session := seedMailboxSession(t, rt, "fs-c4-turns", types.SessionIdle)

	turnDone := startTurnAsync(t, rt, defs, session, []activation{{teamID: "alpha"}, {teamID: "beta"}})
	teamRuntime.waitStarted(t, "alpha")
	teamRuntime.waitStarted(t, "beta")

	// beta returns gamma to the queue: dispatching it would be a 3rd
	// activation over the limit of 2, so the turn must stop dispatching and
	// drain alpha, which is still running.
	teamRuntime.unblock("beta")
	select {
	case result := <-turnDone:
		t.Fatalf("turn returned before draining the in-flight execution: %+v", result)
	case <-time.After(100 * time.Millisecond):
	}
	teamRuntime.unblock("alpha")
	select {
	case result := <-turnDone:
		require.Contains(t, result.Error, "max_team_turns",
			"the turn must end failed on the tripped limit")
		require.Len(t, result.TeamResults, 2,
			"both in-flight executions must be drained into the result")
		require.Equal(t, 0, teamRuntime.startedCount("gamma"),
			"no new dispatch may start after the limit tripped")
		require.NotEmpty(t, result.Error)
	case <-time.After(5 * time.Second):
		t.Fatal("turn did not finish after draining")
	}
}

// C4: route dedupe is scoped to the wave a route was dispatched in, not to the
// whole epoch while executions are in flight. With A still running, the chain
// c -> b -> d -> b -> d must not drop the second b->d hop because the first one
// already used that edge.
func TestReadyDispatchRepeatedEdgeIsNotDroppedWhileSiblingInFlight(t *testing.T) {
	defs := parallelTestDefinitions("a", "b", "c", "d")
	initialC := defs.Flow.Teams["c"]
	initialC.OnProceed = &types.Route{Action: types.NextProceed, Teams: []string{"b"}}
	defs.Flow.Teams["c"] = initialC
	initialB := defs.Flow.Teams["b"]
	initialB.OnProceed = &types.Route{Action: types.NextProceed, Teams: []string{"d"}}
	defs.Flow.Teams["b"] = initialB
	initialD := defs.Flow.Teams["d"]
	initialD.OnProceed = &types.Route{Action: types.NextProceed, Teams: []string{"b"}}
	defs.Flow.Teams["d"] = initialD

	teamRuntime := newGatedTeamRuntime("a", "b", "c", "d")
	teamRuntime.gateEach = true
	for _, team := range []string{"a", "b", "c", "d"} {
		teamRuntime.release[team] = make(chan struct{}, 1)
	}
	// D's second run returns without a target, which ends the turn.
	teamRuntime.nextQueue["d"] = []*types.Route{
		{Action: types.NextProceed, Teams: []string{"b"}},
		{Action: types.NextReturn},
	}
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(quietTempDir(t)))
	rt := newTestRuntime(defs, teamRuntime, writer, nil)
	rt.SetLimits(types.RuntimeLimits{MaxParallel: 2})
	session := seedMailboxSession(t, rt, "fs-c4-edge", types.SessionIdle)

	turnDone := startTurnAsync(t, rt, defs, session, []activation{{teamID: "a"}, {teamID: "c"}})
	teamRuntime.waitStarted(t, "a")
	teamRuntime.waitStarted(t, "c")

	teamRuntime.unblock("c")
	teamRuntime.waitStarted(t, "b")
	teamRuntime.unblock("b")
	teamRuntime.waitStarted(t, "d")
	teamRuntime.unblock("d")
	teamRuntime.waitStarted(t, "b")
	teamRuntime.unblock("b")
	teamRuntime.waitStarted(t, "d")
	require.Equal(t, 2, teamRuntime.startedCount("d"),
		"the second b->d hop must dispatch d again while a is still in flight")
	require.Equal(t, 2, teamRuntime.startedCount("b"))
	require.Equal(t, 1, teamRuntime.startedCount("a"))

	teamRuntime.unblock("d")
	teamRuntime.unblock("a")
	select {
	case result := <-turnDone:
		require.Len(t, result.TeamResults, 6, "a, c, b, d, b, d must all be in the result")
		got := make([]string, 0, len(result.TeamResults))
		for _, teamResult := range result.TeamResults {
			got = append(got, teamResult.Turn.TeamID)
		}
		require.Equal(t, []string{"a", "c", "b", "d", "b", "d"}, got)
		require.Equal(t, types.SessionIdle, result.Session.Status)
	case <-time.After(5 * time.Second):
		t.Fatal("turn did not finish")
	}
}
