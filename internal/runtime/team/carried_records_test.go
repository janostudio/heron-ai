package team

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/runtime/call"
	"github.com/heron-ai/heron-engine/pkg/types"
)

type carriedRecordCapture struct {
	mu  sync.Mutex
	got [][]types.SharedRecord
}

func (e *carriedRecordCapture) Type() types.CallType { return types.CallCommand }

func (e *carriedRecordCapture) Execute(_ context.Context, req types.CallRequest) (types.CallResult, error) {
	e.mu.Lock()
	e.got = append(e.got, append([]types.SharedRecord(nil), req.Records...))
	e.mu.Unlock()
	return types.CallResult{Status: types.TurnCompleted, Reply: "ok", Next: &types.Route{Action: types.NextProceed}}, nil
}

// A dispatch-carried record reaches every call in the target Team even when
// the call declares no inputs of its own.
func TestCarriedRecordsReachCallsWithoutInputDeclaration(t *testing.T) {
	executor := &carriedRecordCapture{}
	registry := call.NewRegistry()
	require.NoError(t, registry.Register(executor))
	rt := newTestRuntime(registry, nil)

	carried := types.SharedRecord{
		RecordID: "r-carried", Name: "AnalysisReport", Kind: "agent_result",
		Scope: types.RecordScopeFlow, Status: types.RecordActive, Revision: 1,
		Summary: "carried conclusion",
	}
	req := types.TeamTurnRequest{
		FlowSession: types.FlowSession{ID: "fs-1"},
		FlowTurn:    types.FlowTurn{ID: "ft-1"},
		TeamSession: types.TeamSession{ID: "ts-1"},
		TeamTurn:    types.TeamTurn{ID: "tt-1", TeamID: "worker"},
		Team: types.Team{
			ID: "worker",
			Calls: map[string]types.Call{
				"work": {ID: "work", Type: types.CallCommand, Command: &types.CommandSpec{Command: "true"}},
			},
		},
		CarriedRecords: []types.SharedRecord{carried},
	}

	_, err := rt.Run(context.Background(), req)
	require.NoError(t, err)
	require.Len(t, executor.got, 1)
	require.Equal(t, []types.SharedRecord{carried}, executor.got[0])
}
