package view

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/eval"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func recordEvent(seq int64, typ, flowTurnID string, payload map[string]any) storage.SessionEvent {
	return storage.SessionEvent{
		EventHeader: types.EventHeader{FlowSessionID: "fs_recall", Seq: seq, Type: typ, FlowTurnID: flowTurnID},
		Payload:     payload,
	}
}

func recallMarker(seq int64, turns ...string) storage.SessionEvent {
	return recordEvent(seq, types.EventTurnRecalled, turns[0], map[string]any{"flow_turn_ids": turns})
}

func turnFacts(turns ...eval.FlowTurnFact) []eval.FlowTurnFact { return turns }

func userTurn(id string, finished bool) eval.FlowTurnFact {
	fact := eval.FlowTurnFact{FlowTurnID: id, Origin: "user", Input: "问题 " + id}
	if finished {
		fact.StartedAt = time.Now().Add(-time.Minute)
		fact.FinishedAt = time.Now()
	}
	return fact
}

func eventTypes(response map[string]any) []string {
	events, _ := response["events"].([]eventView)
	out := make([]string, 0, len(events))
	for _, event := range events {
		out = append(out, event.Type)
	}
	return out
}

// A recalled turn stops being sent to the page: the conversation it belongs to
// must look the same as it did before that turn was asked.
func TestRecordResponseHidesRecalledTurn(t *testing.T) {
	events := []storage.SessionEvent{
		recordEvent(1, types.EventFlowTurnStarted, "ft_a", map[string]any{"input": "第一问"}),
		recordEvent(2, types.EventFlowTurnEnded, "ft_a", map[string]any{"reply": "第一个答案"}),
		recordEvent(3, types.EventFlowTurnStarted, "ft_b", map[string]any{"input": "第二问"}),
		recordEvent(4, types.EventFlowTurnEnded, "ft_b", map[string]any{"reply": "第二个答案"}),
		recallMarker(5, "ft_b"),
	}
	facts := &eval.SessionFacts{
		FlowSessionID: "fs_recall",
		Events:        events,
		FlowTurns:     turnFacts(userTurn("ft_a", true), userTurn("ft_b", true)),
	}

	response := buildRecordResponse(facts, 0, 0, false, fieldsSummary)
	assert.Equal(t, []string{
		types.EventFlowTurnStarted, types.EventFlowTurnEnded,
	}, eventTypes(response))

	// The turn that was just taken back cannot be taken back again; the previous
	// one becomes the candidate, which is what makes two recalls in a row work.
	assert.Equal(t, "ft_a", response["recallable_turn_id"])
}

// The button only appears when the endpoint would accept the request: latest,
// finished, not already recalled.
func TestRecallableTurnRequiresAFinishedLatestTurn(t *testing.T) {
	running := eval.FlowTurnFact{FlowTurnID: "ft_run", Origin: "user", Input: "还在跑"}
	facts := &eval.SessionFacts{
		FlowSessionID: "fs_recall",
		Events:        []storage.SessionEvent{recordEvent(1, types.EventFlowTurnStarted, "ft_run", map[string]any{"input": "还在跑"})},
		FlowTurns:     turnFacts(running),
	}
	response := buildRecordResponse(facts, 0, 0, false, fieldsSummary)
	assert.Equal(t, "", response["recallable_turn_id"])
}

// A turn a compaction summary already carries is not offered: recalling it would
// delete the messages and leave the model with the summary.
func TestRecallableTurnSkipsTurnsTheSummaryCarries(t *testing.T) {
	events := []storage.SessionEvent{
		recordEvent(1, "session.agent_turn.started", "ft_a", map[string]any{"input": "问题"}),
		recordEvent(2, "session.agent_model_response", "ft_a", map[string]any{"text": "回答"}),
		recordEvent(3, "session.context.compacted", "ft_a", map[string]any{
			"summary": "这一轮已进摘要", "dropped_count": 2,
		}),
	}
	facts := &eval.SessionFacts{
		FlowSessionID: "fs_recall",
		Events:        events,
		FlowTurns:     turnFacts(userTurn("ft_a", true)),
	}
	response := buildRecordResponse(facts, 0, 0, false, fieldsSummary)
	assert.Equal(t, "", response["recallable_turn_id"])
}

// A dispatch turn is not a user turn and never carries the control, even when it
// is the newest record.
func TestRecallableTurnIgnoresDispatchTurns(t *testing.T) {
	dispatch := eval.FlowTurnFact{FlowTurnID: "ft_exec", Origin: "mailbox", FinishedAt: time.Now()}
	facts := &eval.SessionFacts{
		FlowSessionID: "fs_recall",
		Events:        []storage.SessionEvent{recordEvent(1, types.EventFlowTurnEnded, "ft_exec", nil)},
		FlowTurns:     turnFacts(userTurn("ft_a", true), dispatch),
	}
	require.Equal(t, "ft_a", buildRecordResponse(facts, 0, 0, false, fieldsSummary)["recallable_turn_id"])
}

// A Team dispatch leaves a FlowTurn behind with no Origin, no Input and no
// timestamps. It is not a user turn, so it must not hide the question before
// it: the control has to stay on the last finished user turn.
func TestRecallableTurnSkipsLegacyBypassTurns(t *testing.T) {
	bypass := eval.FlowTurnFact{FlowTurnID: "ft_dispatch"}
	facts := &eval.SessionFacts{
		FlowSessionID: "fs_recall",
		Events:        []storage.SessionEvent{recordEvent(1, types.EventFlowTurnEnded, "ft_a", nil)},
		FlowTurns:     turnFacts(userTurn("ft_a", true), bypass),
	}
	response := buildRecordResponse(facts, 0, 0, false, fieldsSummary)
	assert.Equal(t, "ft_a", response["recallable_turn_id"])
	// The bypass turn still counts as an internal turn, not a question.
	factsView := response["facts"].(factsView)
	assert.Equal(t, 1, factsView.Turns)
	assert.Equal(t, 1, factsView.InternalTurns)
}

// A bypass turn after a still-running user turn does not make that question
// recallable: the latest user turn is unfinished, so there is no candidate.
func TestRecallableTurnStaysEmptyAfterBypassFollowingRunningUserTurn(t *testing.T) {
	running := eval.FlowTurnFact{FlowTurnID: "ft_run", Origin: "user", Input: "还在跑"}
	bypass := eval.FlowTurnFact{FlowTurnID: "ft_dispatch"}
	facts := &eval.SessionFacts{
		FlowSessionID: "fs_recall",
		Events:        []storage.SessionEvent{recordEvent(1, types.EventFlowTurnStarted, "ft_run", map[string]any{"input": "还在跑"})},
		FlowTurns:     turnFacts(running, bypass),
	}
	response := buildRecordResponse(facts, 0, 0, false, fieldsSummary)
	assert.Equal(t, "", response["recallable_turn_id"])
}
