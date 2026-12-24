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

// A binding that declares no can_activate is unrestricted: the catalog must
// show every Team in the Flow the Team tool may reach, and nothing else.
func TestListTeamsUnrestrictedProjectsEveryReachableTeam(t *testing.T) {
	defs := testDefinitions()
	defs.Flow.Teams["meta"] = types.FlowTeamBinding{
		ID:       "meta",
		TeamID:   "meta-team",
		UserOnly: true,
	}
	defs.Teams["meta-team"] = types.Team{ID: "meta-team"}
	verify := defs.Flow.Teams["verify"]
	verify.CanActivate = nil
	defs.Flow.Teams["verify"] = verify

	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(defs, &inputRecordingTeamRuntime{}, writer, nil)
	session := seedMailboxSession(t, rt, "fs-unrestricted-catalog", types.SessionIdle)

	entries, err := rt.ListTeams(context.Background(), types.TeamCatalogSpec{
		FlowSessionID: session.ID,
		CallerTeam:    "verify",
	})
	require.NoError(t, err)

	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.TeamID)
	}
	require.ElementsMatch(t, []string{"default", "verify"}, names,
		"an unrestricted binding sees every Team in the Flow except user_only entrances")
}

// The resolved reach travels with the Team turn so the Team tool's schema enum
// and its runtime check use the same list the catalog was built from.
func TestTeamTurnCarriesResolvedAllowedTeams(t *testing.T) {
	defs := testDefinitions()
	defaultBinding := defs.Flow.Teams["default"]
	defaultBinding.CanActivate = nil
	defs.Flow.Teams["default"] = defaultBinding

	recorder := &allowedTeamsRecorder{}
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(defs, recorder, writer, nil)
	session := seedMailboxSession(t, rt, "fs-allowed-teams", types.SessionIdle)

	_, err := rt.runTurnWithOrigin(context.Background(), defs, session, "hello", nil,
		[]activation{{teamID: "default"}}, turnOriginUser, time.Time{}, nil, nil)
	require.NoError(t, err)
	require.Equal(t, []string{"default", "verify"}, recorder.allowed())
}

type allowedTeamsRecorder struct {
	mu    sync.Mutex
	teams []string
}

func (r *allowedTeamsRecorder) Run(_ context.Context, req types.TeamTurnRequest) (types.TeamTurnResult, error) {
	r.mu.Lock()
	r.teams = append([]string(nil), req.AllowedTeams...)
	r.mu.Unlock()
	return types.TeamTurnResult{Turn: req.TeamTurn, Reply: "ok", Next: &types.Route{Action: types.NextProceed}}, nil
}

func (r *allowedTeamsRecorder) allowed() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.teams...)
}

// A failed earlier dispatch must not fail the turn that answers it when the
// turn itself started a new dispatch: the retry is the outcome the user gets.
func TestPendingFailureDowngradedWhenTurnDispatchesWork(t *testing.T) {
	store := &memoryTaskStore{}
	recorder := &dispatchOnRunTeamRuntime{store: store}
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(testDefinitions(), recorder, writer, nil)
	rt.SetTaskStore(store)
	session := seedMailboxSession(t, rt, "fs-pending-retry", types.SessionIdle)

	result, err := rt.runTurnWithOrigin(context.Background(), testDefinitions(), session, "", nil,
		[]activation{{teamID: "default"}}, turnOriginTool, time.Time{}, nil,
		errors.New("dispatched team \"verify\" failed: boom"))

	require.NoError(t, err)
	require.Equal(t, types.SessionIdle, result.Session.Status)
	require.NotContains(t, result.Reply, "boom")
}

// Without a new dispatch the pending failure stays fatal: a turn that only
// narrates a failed dispatch must not read as an answer.
func TestPendingFailureKeptWhenTurnDispatchesNothing(t *testing.T) {
	store := &memoryTaskStore{}
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(testDefinitions(), &allowedTeamsRecorder{}, writer, nil)
	rt.SetTaskStore(store)
	session := seedMailboxSession(t, rt, "fs-pending-fail", types.SessionIdle)

	_, err := rt.runTurnWithOrigin(context.Background(), testDefinitions(), session, "", nil,
		[]activation{{teamID: "default"}}, turnOriginTool, time.Time{}, nil,
		errors.New("dispatched team \"verify\" failed: boom"))

	require.ErrorContains(t, err, "boom")
}

type dispatchOnRunTeamRuntime struct {
	store *memoryTaskStore
	once  sync.Once
}

func (r *dispatchOnRunTeamRuntime) Run(ctx context.Context, req types.TeamTurnRequest) (types.TeamTurnResult, error) {
	r.once.Do(func() {
		_ = r.store.Save(ctx, types.ToolTask{
			ID:            "task-retry",
			FlowSessionID: req.FlowSession.ID,
			TeamID:        req.TeamTurn.TeamID,
			ToolName:      types.ToolNameTeamRun,
			Status:        types.ToolTaskQueued,
			CreatedAt:     time.Now().UTC(),
		})
	})
	return types.TeamTurnResult{Turn: req.TeamTurn, Reply: "已重新派发", Next: &types.Route{Action: types.NextProceed}}, nil
}

// A Team's own account of its output fields reaches callers through the
// catalog next to the produced record name.
func TestListTeamsExposesOutputDescription(t *testing.T) {
	defs := testDefinitions()
	verifyTeam := defs.Teams["verify-team"]
	verifyTeam.Output = types.OutputSpec{
		Record:      "VerificationReport",
		Description: "passed(是否通过)、evidence(证据)",
	}
	defs.Teams["verify-team"] = verifyTeam

	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(defs, &inputRecordingTeamRuntime{}, writer, nil)
	session := seedMailboxSession(t, rt, "fs-catalog-output-description", types.SessionIdle)

	entries, err := rt.ListTeams(context.Background(), types.TeamCatalogSpec{
		FlowSessionID: session.ID,
		CallerTeam:    "default",
	})
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, "verify", entries[0].TeamID)
	require.Equal(t, "VerificationReport", entries[0].Produces)
	require.Equal(t, "passed(是否通过)、evidence(证据)", entries[0].OutputDescription)
}
