package flow

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// recallFixture is a session with one finished user turn and, optionally, a
// second one. It writes the events the runtime reads back, so the tests exercise
// the same path a live session takes.
type recallFixture struct {
	runtime   *Runtime
	writer    storage.SessionWriter
	sessionID string
}

func newRecallFixture(t *testing.T, turns int, finishLast bool) *recallFixture {
	t.Helper()
	files := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(files)
	runtime := NewRuntime(nil, nil, writer, storage.NewJSONLEvidenceStore(files))
	sessionID := "fs_recall_test"

	require.NoError(t, appendRecallEvent(t, writer, sessionID, types.EventFlowSessionCreated, "", map[string]any{
		"session": types.FlowSession{ID: sessionID, Status: types.SessionIdle, CreatedAt: time.Now().UTC()},
	}))

	base := time.Now().UTC().Add(-time.Hour)
	for i := 1; i <= turns; i++ {
		turnID := recallTurnID(i)
		require.NoError(t, appendRecallEvent(t, writer, sessionID, types.EventFlowTurnStarted, turnID, map[string]any{
			"input": "第" + string(rune('0'+i)) + "问",
			"turn": types.FlowTurn{
				ID: turnID, FlowSessionID: sessionID, Origin: "user",
				Input: "第" + string(rune('0'+i)) + "问", StartedAt: base.Add(time.Duration(i) * time.Minute),
			},
		}))
		if i == turns && !finishLast {
			continue
		}
		finished := base.Add(time.Duration(i) * time.Minute).Add(30 * time.Second)
		require.NoError(t, appendRecallEvent(t, writer, sessionID, types.EventFlowTurnEnded, turnID, map[string]any{
			"reply": "答" + string(rune('0'+i)),
			// The turn record is what carries the end timestamp: without it the
			// turn reads as still running to every reader.
			"turn": types.FlowTurn{
				ID: turnID, FlowSessionID: sessionID, Origin: "user",
				Input:     "第" + string(rune('0'+i)) + "问",
				StartedAt: base.Add(time.Duration(i) * time.Minute), FinishedAt: &finished,
			},
		}))
	}
	return &recallFixture{runtime: runtime, writer: writer, sessionID: sessionID}
}

func recallTurnID(index int) string {
	return "ft_recall_" + string(rune('0'+index))
}

func appendRecallEvent(t *testing.T, writer storage.SessionWriter, sessionID, eventType, flowTurnID string, payload map[string]any) error {
	t.Helper()
	_, err := writer.Append(context.Background(), sessionID, storage.LayerFlow, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          eventType,
			FlowSessionID: sessionID,
			FlowTurnID:    flowTurnID,
			CreatedAt:     time.Now().UTC(),
		},
		Payload: payload,
	})
	return err
}

// A running turn cannot be taken back: the answer is still arriving, and a
// tombstone while it runs would be contradicted by the events that follow.
func TestRecallTurnRefusesARunningTurn(t *testing.T) {
	fixture := newRecallFixture(t, 1, false)
	_, err := fixture.runtime.RecallTurn(context.Background(), fixture.sessionID, types.FlowTurnRecallRequest{
		FlowTurnID: recallTurnID(1),
	})
	require.ErrorIs(t, err, types.ErrRecallRunning)
}

// Only the latest user turn is accepted: recalling an older one leaves the turns
// that followed standing on something that no longer exists.
func TestRecallTurnRefusesAnOlderTurn(t *testing.T) {
	fixture := newRecallFixture(t, 2, true)
	_, err := fixture.runtime.RecallTurn(context.Background(), fixture.sessionID, types.FlowTurnRecallRequest{
		FlowTurnID: recallTurnID(1),
	})
	require.ErrorIs(t, err, types.ErrRecallNotLatest)
}

// The happy path writes one tombstone, returns the text for the composer, and
// answers a retry from that same tombstone instead of writing a second one.
func TestRecallTurnWritesOneTombstone(t *testing.T) {
	fixture := newRecallFixture(t, 2, true)
	ctx := context.Background()

	result, err := fixture.runtime.RecallTurn(ctx, fixture.sessionID, types.FlowTurnRecallRequest{
		FlowTurnID: recallTurnID(2),
	})
	require.NoError(t, err)
	assert.Equal(t, "第2问", result.Draft)
	assert.Equal(t, []string{recallTurnID(2)}, result.FlowTurnIDs)
	assert.Empty(t, result.PendingCleanup)
	require.NotEmpty(t, result.RecallID)

	replay, err := fixture.writer.Replay(ctx, fixture.sessionID)
	require.NoError(t, err)
	markers := 0
	for _, event := range replay.Events {
		if event.Type == types.EventTurnRecalled {
			markers++
		}
	}
	assert.Equal(t, 1, markers)

	again, err := fixture.runtime.RecallTurn(ctx, fixture.sessionID, types.FlowTurnRecallRequest{
		FlowTurnID: recallTurnID(2),
		RecallID:   result.RecallID,
	})
	require.NoError(t, err)
	assert.Equal(t, result.Seq, again.Seq)

	replay, err = fixture.writer.Replay(ctx, fixture.sessionID)
	require.NoError(t, err)
	markers = 0
	for _, event := range replay.Events {
		if event.Type == types.EventTurnRecalled {
			markers++
		}
	}
	assert.Equal(t, 1, markers, "a retry must not write a second tombstone")
}

// After a recall the previous turn becomes the candidate, so a second recall is
// accepted rather than refused as "not the latest".
func TestRecallTurnAcceptsThePreviousTurnAfterOneRecall(t *testing.T) {
	fixture := newRecallFixture(t, 2, true)
	ctx := context.Background()

	_, err := fixture.runtime.RecallTurn(ctx, fixture.sessionID, types.FlowTurnRecallRequest{FlowTurnID: recallTurnID(2)})
	require.NoError(t, err)

	_, err = fixture.runtime.RecallTurn(ctx, fixture.sessionID, types.FlowTurnRecallRequest{FlowTurnID: recallTurnID(1)})
	require.NoError(t, err)
}

// A Team dispatch leaves a FlowTurn behind that never wrote a flow turn event:
// it has no Origin, no Input and no timestamps. It is not the latest user turn,
// so it must neither be recalled as one nor block the question before it.
func TestRecallTurnSkipsLegacyBypassTurns(t *testing.T) {
	fixture := newRecallFixture(t, 1, true)
	require.NoError(t, appendRecallEvent(t, fixture.writer, fixture.sessionID, types.EventTeamTurnStarted, "ft_dispatch", map[string]any{
		"team_turn": types.TeamTurn{ID: "tt_dispatch", TeamID: "t1"},
	}))
	require.NoError(t, appendRecallEvent(t, fixture.writer, fixture.sessionID, types.EventTeamTurnEnded, "ft_dispatch", map[string]any{
		"team_turn": types.TeamTurn{ID: "tt_dispatch", TeamID: "t1"},
	}))

	facts, err := recallFacts(context.Background(), fixture.runtime, fixture.sessionID)
	require.NoError(t, err)
	assert.Equal(t, recallTurnID(1), latestUserTurn(facts.FlowTurns, map[string]bool{}))

	_, err = fixture.runtime.RecallTurn(context.Background(), fixture.sessionID, types.FlowTurnRecallRequest{
		FlowTurnID: "ft_dispatch",
	})
	require.ErrorIs(t, err, types.ErrRecallNotUserTurn)

	result, err := fixture.runtime.RecallTurn(context.Background(), fixture.sessionID, types.FlowTurnRecallRequest{
		FlowTurnID: recallTurnID(1),
	})
	require.NoError(t, err)
	assert.Equal(t, recallTurnID(1), result.FlowTurnIDs[0])
}
