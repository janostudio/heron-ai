package flow

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// targetRecordingTeamRuntime answers every TeamTurn and records which Team was
// asked to run, which is the fact these tests are about.
type targetRecordingTeamRuntime struct {
	mu    sync.Mutex
	teams []string
}

func (r *targetRecordingTeamRuntime) Run(_ context.Context, req types.TeamTurnRequest) (types.TeamTurnResult, error) {
	r.mu.Lock()
	r.teams = append(r.teams, req.TeamTurn.TeamID)
	r.mu.Unlock()
	return types.TeamTurnResult{Turn: req.TeamTurn, Reply: "ok", Next: &types.Route{Action: types.NextProceed}}, nil
}

func (r *targetRecordingTeamRuntime) recorded() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.teams))
	copy(out, r.teams)
	return out
}

func newTargetRuntime(t *testing.T) (*Runtime, *types.Definitions) {
	t.Helper()
	defs := testDefinitions()
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(quietTempDir(t)))
	return newTestRuntime(defs, &targetRecordingTeamRuntime{}, writer, nil), defs
}

// An unknown name is a request error, not something to guess around: the list
// of names that do exist is the only useful answer.
func TestResolveTargetTeamRejectsUnknownName(t *testing.T) {
	rt, _ := newTargetRuntime(t)

	_, err := rt.resolveTargetName("nope")

	require.ErrorIs(t, err, ErrUnknownTargetTeam)
	require.Contains(t, err.Error(), "default", "the error must list the names that do exist")
}

// Empty means the entry Team, which is what every caller meant before targets
// existed.
func TestResolveTargetTeamDefaultsToEntry(t *testing.T) {
	rt, defs := newTargetRuntime(t)

	target, err := rt.resolveTargetName("")

	require.NoError(t, err)
	require.Equal(t, defs.Flow.EntryTeamID, target)
}

// A Team whose dependency has published nothing in this session cannot start:
// the alternative is a turn that fails inside, for a reason the person cannot
// see from the outside.
func TestResolveTargetTeamRejectsUnmetDependency(t *testing.T) {
	rt, defs := newTargetRuntime(t)
	// "verify" already depends on "default"; give the dependency something to
	// publish so the check has a name to look for.
	defs.Teams["default-team"] = types.Team{
		ID:     "default-team",
		Output: types.OutputSpec{Record: "Plan"},
	}

	err := rt.checkTargetDependencies(context.Background(), types.FlowSession{ID: "fs-target"}, "verify")

	var dependencyErr *TargetDependencyError
	require.ErrorAs(t, err, &dependencyErr)
	require.Equal(t, "verify", dependencyErr.Team)
	require.Equal(t, "Plan", dependencyErr.Missing)
}

// A dependency that publishes no record cannot be checked, and refusing on that
// basis would block a Flow whose dependencies are purely side-effecting.
func TestResolveTargetTeamAllowsDependencyWithoutRecord(t *testing.T) {
	rt, _ := newTargetRuntime(t)

	// "default-team" publishes no record, so the dependency cannot be checked.
	err := rt.checkTargetDependencies(context.Background(), types.FlowSession{ID: "fs-target"}, "verify")

	require.NoError(t, err)
}

// A user_only Team is an entrance: the Team tool must not be able to reach it,
// or a model could dispatch to the Team that is meant to answer questions about
// the Flow.
func TestRunTeamRejectsUserOnlyTarget(t *testing.T) {
	defs := testDefinitions()
	defs.Flow.Teams["meta"] = types.FlowTeamBinding{
		ID:       "meta",
		TeamID:   "meta-team",
		Inputs:   types.InputSpec{UserMessage: true},
		UserOnly: true,
	}
	defs.Teams["meta-team"] = types.Team{
		ID:    "meta-team",
		Calls: map[string]types.Call{"inspect": {Type: types.CallAgent, AgentID: "answer-only"}},
	}
	defs.Agents = map[string]types.AgentConfig{"answer-only": {Name: "answer-only"}}

	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(quietTempDir(t)))
	rt := newTestRuntime(defs, &targetRecordingTeamRuntime{}, writer, nil)
	session := seedMailboxSession(t, rt, "fs-user-only", types.SessionIdle)

	outcome, err := rt.RunTeam(context.Background(), types.TeamCallSpec{
		FlowSessionID: session.ID,
		CallerTeam:    "default",
		TeamID:        "meta",
		Item:          "why did the last turn stop",
	})

	require.NoError(t, err)
	require.Equal(t, "failed", outcome.Status)
	require.Contains(t, outcome.Error, "only accepts a turn started by a person")
}

// The runtime entry point has to carry the target all the way to the activation
// it starts, otherwise "@name" parses correctly and then runs the entry Team.
func TestHandleUserInputStartsAtNamedTeam(t *testing.T) {
	defs := testDefinitions()
	defs.Flow.Teams["verify-only"] = types.FlowTeamBinding{
		ID:     "verify-only",
		TeamID: "verify-team",
		Inputs: types.InputSpec{UserMessage: true},
	}
	defs.Teams["verify-team"] = types.Team{
		ID:    "verify-team",
		Calls: map[string]types.Call{"answer": {Type: types.CallAgent, AgentID: "answer-only"}},
	}
	defs.Agents = map[string]types.AgentConfig{"answer-only": {Name: "answer-only"}}

	recorder := &targetRecordingTeamRuntime{}
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(quietTempDir(t)))
	rt := newTestRuntime(defs, recorder, writer, nil)
	session := seedMailboxSession(t, rt, "fs-target-start", types.SessionIdle)

	result, err := rt.HandleUserInput(context.Background(), session.ID, types.UserInput{
		Text: "@verify-only check the last turn",
		Team: "verify-only",
	})

	require.NoError(t, err)
	require.Contains(t, recorder.recorded(), "verify-only",
		"the turn must start at the binding the message named")
	require.NotContains(t, recorder.recorded(), "default",
		"a targeted turn must not start at the entry Team")
	require.Equal(t, types.SessionIdle, result.Session.Status)
}

// Unknown targets fail before a turn starts, so a typo cannot consume a turn and
// leave a session in a half-run state.
func TestHandleUserInputRejectsUnknownTargetBeforeRunning(t *testing.T) {
	defs := testDefinitions()
	recorder := &targetRecordingTeamRuntime{}
	rt := newTestRuntime(defs, recorder, storage.NewJSONLSessionWriter(storage.NewFileStore(quietTempDir(t))), nil)
	session := seedMailboxSession(t, rt, "fs-target-typo", types.SessionIdle)

	_, err := rt.HandleUserInput(context.Background(), session.ID, types.UserInput{Text: "hello", Team: "missing"})

	require.True(t, errors.Is(err, ErrUnknownTargetTeam))
	require.Empty(t, recorder.recorded(), "no Team may run when the target does not exist")
}

// A queued message keeps the text as typed and carries the target beside it: the
// drain that runs later has no other way to know where it was aimed.
func TestEnqueueUserInputKeepsTargetBesideRawText(t *testing.T) {
	rt, _ := newTargetRuntime(t)
	session := seedMailboxSession(t, rt, "fs-target-queue", types.SessionIdle)

	message, _, err := rt.enqueueUserInput(context.Background(), session, types.UserInput{
		Text: "@verify check this",
		Team: "verify",
	})

	require.NoError(t, err)
	require.Equal(t, "@verify check this", message.Payload["input"],
		"the stored message keeps what the person typed")
	require.Equal(t, "verify", message.Payload["target_team"])
}

// Steering injects into the Agent loop that is running right now, so only a
// message whose target Team is the one running can join it. A message for
// another Team — including the default entry Team when a named Team is running
// — waits for its own turn instead.
func TestSteerableOnlyForRunningTarget(t *testing.T) {
	running := map[string]bool{"desk": true}
	require.False(t, steerable("assistant", running), "another Team is not running")
	require.True(t, steerable("desk", running), "the running Team takes its own message")
	require.False(t, steerable("desk", nil), "nothing is running, nothing to steer into")
}

// A message that waited in the mailbox must still start where it was aimed: the
// drain path reads the target back out of the payload instead of falling back to
// the entry Team.
func TestQueuedTargetRunsAtNamedTeam(t *testing.T) {
	defs := testDefinitions()
	// A binding with no dependency: this test is about where the message starts,
	// not about when it may start.
	defs.Flow.Teams["solo"] = types.FlowTeamBinding{
		ID: "solo", TeamID: "solo-team", Inputs: types.InputSpec{UserMessage: true},
	}
	defs.Teams["solo-team"] = types.Team{
		ID:    "solo-team",
		Calls: map[string]types.Call{"answer": {Type: types.CallAgent, AgentID: "answer-only"}},
	}
	recorder := &targetRecordingTeamRuntime{}
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(quietTempDir(t)))
	rt := newTestRuntime(defs, recorder, writer, nil)
	session := seedMailboxSession(t, rt, "fs-queued-target", types.SessionIdle)

	_, _, err := rt.enqueueUserInput(context.Background(), session, types.UserInput{
		Text: "@solo check the last turn",
		Team: "solo",
	})
	require.NoError(t, err)

	rt.drainQueuedInput(context.Background(), session.ID)

	require.Eventually(t, func() bool {
		return len(recorder.recorded()) == 1
	}, time.Second, 10*time.Millisecond, "the queued message must run")
	require.Equal(t, []string{"solo"}, recorder.recorded(),
		"the queued message must run at the Team it named, not at the entry")
}

// A message may be accepted while its dependency is still working; that is what
// the mailbox is for. If the dependency never produces, the message must not run
// a Team that is certain to fail: it is retired with the reason on it, so the
// person can see why instead of guessing at a silent drop.
func TestQueuedTargetWithUnmetDependencyIsRetired(t *testing.T) {
	defs := testDefinitions()
	// "verify" depends on "default", whose Plan is never published in this session.
	defs.Teams["default-team"] = types.Team{
		ID:     "default-team",
		Calls:  map[string]types.Call{"answer": {Type: types.CallAgent, AgentID: "answer-only"}},
		Output: types.OutputSpec{From: "answer", Record: "Plan"},
	}
	defs.Teams["verify-team"] = types.Team{
		ID:    "verify-team",
		Calls: map[string]types.Call{"answer": {Type: types.CallAgent, AgentID: "answer-only"}},
	}
	recorder := &targetRecordingTeamRuntime{}
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(quietTempDir(t)))
	rt := newTestRuntime(defs, recorder, writer, nil)
	session := seedMailboxSession(t, rt, "fs-queued-stale", types.SessionIdle)

	msg, _, err := rt.enqueueUserInput(context.Background(), session, types.UserInput{
		Text: "@verify check the last turn",
		Team: "verify",
	})
	require.NoError(t, err, "accepting the message must not depend on what the dependency will do")

	rt.drainQueuedInput(context.Background(), session.ID)

	require.Empty(t, recorder.recorded(), "a Team whose dependency never produced must not run")
	box, err := rt.loadMailbox(context.Background(), session.ID)
	require.NoError(t, err)
	retired := box[msg.MessageID]
	require.Equal(t, types.MailboxDead, retired.Status)
	require.Contains(t, retired.Payload["dead_reason"], "Plan",
		"the retirement reason must name the missing record")
}

func TestTargetBusyWhileDependencyIsRunning(t *testing.T) {
	rt, _ := newTargetRuntime(t)

	rt.reserveTeamTurn("fs-1", "default")
	require.True(t, rt.targetBusyFor(context.Background(), "fs-1", "verify", ""),
		"a target whose dependency team is running has to wait for the dependency's record")

	rt.releaseTeamTurn("fs-1", "default")
	require.False(t, rt.targetBusyFor(context.Background(), "fs-1", "verify", ""))
}
