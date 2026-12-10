package flow

import (
	"context"
	"errors"
	"sync"
	"testing"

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
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	return newTestRuntime(defs, &targetRecordingTeamRuntime{}, writer, nil), defs
}

// An unknown name is a request error, not something to guess around: the list
// of names that do exist is the only useful answer.
func TestResolveTargetTeamRejectsUnknownName(t *testing.T) {
	rt, _ := newTargetRuntime(t)

	_, err := rt.resolveTargetTeam(context.Background(), types.FlowSession{ID: "fs-target"}, "nope")

	require.ErrorIs(t, err, ErrUnknownTargetTeam)
	require.Contains(t, err.Error(), "default", "the error must list the names that do exist")
}

// Empty means the entry Team, which is what every caller meant before targets
// existed.
func TestResolveTargetTeamDefaultsToEntry(t *testing.T) {
	rt, defs := newTargetRuntime(t)

	target, err := rt.resolveTargetTeam(context.Background(), types.FlowSession{ID: "fs-target"}, "")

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

	_, err := rt.resolveTargetTeam(context.Background(), types.FlowSession{ID: "fs-target"}, "verify")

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
	target, err := rt.resolveTargetTeam(context.Background(), types.FlowSession{ID: "fs-target"}, "verify")

	require.NoError(t, err)
	require.Equal(t, "verify", target)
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

	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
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
	rt, defs := newTargetRuntime(t)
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
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt = newTestRuntime(defs, recorder, writer, nil)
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
	rt, defs := newTargetRuntime(t)
	recorder := &targetRecordingTeamRuntime{}
	rt = newTestRuntime(defs, recorder, storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir())), nil)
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

// Steering injects into the running Agent loop, so a message aimed elsewhere must
// not take that path.
func TestSteerableOnlyForEntryOrUntargeted(t *testing.T) {
	require.True(t, steerable("", "desk"), "an untargeted message keeps the old behaviour")
	require.True(t, steerable("desk", "desk"), "aiming at the entry is the entry")
	require.False(t, steerable("assistant", "desk"), "aiming elsewhere must wait for its own turn")
}

// A message that waited in the mailbox must still start where it was aimed: the
// drain path reads the target back out of the payload, and an aimed message keeps
// the same exemption from the in-turn dependency gate that the immediate path has.
func TestQueuedTargetRunsAtNamedTeam(t *testing.T) {
	defs := testDefinitions()
	// "verify" depends on "default"; give the dependency something to publish so
	// the gate has a name to look for (it is deliberately absent from the session).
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
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(defs, recorder, writer, nil)
	session := seedMailboxSession(t, rt, "fs-queued-target", types.SessionIdle)

	_, _, err := rt.enqueueUserInput(context.Background(), session, types.UserInput{
		Text: "@verify check the last turn",
		Team: "verify",
	})
	require.NoError(t, err)

	rt.drainQueuedInput(context.Background(), session.ID)

	require.Equal(t, []string{"verify"}, recorder.recorded(),
		"the queued message must run at the Team it named, not at the entry")
}
