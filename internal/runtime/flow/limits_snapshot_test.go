package flow

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// Limits come from the turn's definitions snapshot, so a published reload is
// visible on the next turn. An explicit CLI override (SetLimits) still wins
// after a reload — a Define call that updates settings.json must not drop
// --max-rounds.
func TestEffectiveLimitsReadsSnapshotAndKeepsExplicitOverride(t *testing.T) {
	sessions := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	defs := testDefinitions()
	defs.Limits = types.RuntimeLimits{MaxTeamTurns: 7, MaxAgentRounds: 3}
	store := types.NewDefinitionStore(defs, "", "")
	rt := NewRuntime(store, &fakeTeamRuntime{}, sessions, nil)

	require.Equal(t, 7, rt.effectiveLimits(store.Snapshot()).MaxTeamTurns)
	require.Equal(t, 3, rt.effectiveLimits(store.Snapshot()).MaxAgentRounds)

	// Reload with new settings values: the next turn reads them.
	reloaded := testDefinitions()
	reloaded.Limits = types.RuntimeLimits{MaxTeamTurns: 9, MaxAgentRounds: 4}
	store.Swap(reloaded)
	require.Equal(t, 9, rt.effectiveLimits(store.Snapshot()).MaxTeamTurns)
	require.Equal(t, 4, rt.effectiveLimits(store.Snapshot()).MaxAgentRounds)

	// An explicit override (CLI --max-rounds) survives another reload.
	rt.SetLimits(types.RuntimeLimits{MaxAgentRounds: 2})
	require.Equal(t, 2, rt.effectiveLimits(store.Snapshot()).MaxAgentRounds,
		"explicit override must win over the snapshot")
	require.Equal(t, 9, rt.effectiveLimits(store.Snapshot()).MaxTeamTurns,
		"fields the override leaves zero still come from the snapshot")

	reloaded2 := testDefinitions()
	reloaded2.Limits = types.RuntimeLimits{MaxTeamTurns: 11, MaxAgentRounds: 5}
	store.Swap(reloaded2)
	require.Equal(t, 2, rt.effectiveLimits(store.Snapshot()).MaxAgentRounds,
		"a reload must not drop the explicit override")
	require.Equal(t, 11, rt.effectiveLimits(store.Snapshot()).MaxTeamTurns)
}

// The FlowTurn resolves limits once at turn start: a reload landing during the
// turn does not change what that turn already resolved, and the next turn reads
// the published tree. Driven through the real entry with a fake team runtime.
func TestFlowTurnResolvesLimitsPerTurnNotAtBuild(t *testing.T) {
	sessions := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	team := &limitCapturingTeamRuntime{}
	defs := testDefinitions()
	defs.Flow.Teams["default"] = types.FlowTeamBinding{
		ID: "default", TeamID: "default-team",
		Inputs: types.InputSpec{UserMessage: true},
	}
	defs.Flow.Teams["verify"] = types.FlowTeamBinding{ID: "verify", TeamID: "verify-team", DependsOn: []string{"default"}}
	defs.Limits = types.RuntimeLimits{MaxTeamTurns: 1}
	store := types.NewDefinitionStore(defs, "", "")
	rt := NewRuntime(store, team, sessions, nil)

	result, err := rt.Start(context.Background(), types.StartFlowRequest{FlowID: "code-fix", Input: "go"})
	require.NoError(t, err)
	require.Equal(t, types.SessionIdle, result.Session.Status)
	require.Equal(t, 1, team.last().MaxTeamTurns, "the turn must use the snapshot limit")

	// A reload publishes a new limit: the next turn reads the new tree.
	defs2 := testDefinitions()
	defs2.Flow.Teams["default"] = types.FlowTeamBinding{
		ID: "default", TeamID: "default-team",
		Inputs: types.InputSpec{UserMessage: true},
	}
	defs2.Flow.Teams["verify"] = types.FlowTeamBinding{ID: "verify", TeamID: "verify-team", DependsOn: []string{"default"}}
	defs2.Teams = defs.Teams
	defs2.Limits = types.RuntimeLimits{MaxTeamTurns: 33}
	store.Swap(defs2)

	result, err = rt.Start(context.Background(), types.StartFlowRequest{FlowID: "code-fix", Input: "again"})
	require.NoError(t, err)
	require.Equal(t, types.SessionIdle, result.Session.Status)
	require.Equal(t, 33, team.last().MaxTeamTurns)
}

type limitCapturingTeamRuntime struct {
	limits []types.RuntimeLimits
}

func (f *limitCapturingTeamRuntime) Run(_ context.Context, req types.TeamTurnRequest) (types.TeamTurnResult, error) {
	f.limits = append(f.limits, req.Limits)
	req.TeamTurn.StopReason = types.StopEndTurn
	return types.TeamTurnResult{
		Turn:  req.TeamTurn,
		Reply: "ok",
		Next:  &types.Route{Action: types.NextProceed},
	}, nil
}

func (f *limitCapturingTeamRuntime) last() types.RuntimeLimits {
	if len(f.limits) == 0 {
		return types.RuntimeLimits{}
	}
	return f.limits[len(f.limits)-1]
}
