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
}

func newGatedTeamRuntime(teams ...string) *gatedTeamRuntime {
	r := &gatedTeamRuntime{
		inputs:   make(map[string][]string),
		steering: make(map[string]types.SteeringSource),
		entered:  make(map[string]chan struct{}),
		release:  make(map[string]chan struct{}),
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
	if _, ok := r.steering[team]; !ok {
		r.steering[team] = req.Steering
	}
	entered := r.entered[team]
	release := r.release[team]
	r.mu.Unlock()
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
	next := r.next[team]
	if next == nil {
		next = &types.Route{Action: types.NextProceed}
	}
	return types.TeamTurnResult{
		Turn:  req.TeamTurn,
		Reply: team + " answered",
		Next:  next,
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
	close(r.release[team])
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
