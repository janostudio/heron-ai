package agent

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// turnEvent is sessionEvent with the turn identity attached: a recall is decided
// per turn, so every test here needs one.
func turnEvent(seq int64, typ, callTurnID, flowTurnID string, payload map[string]any) storage.SessionEvent {
	event := sessionEvent(seq, typ, callTurnID, payload)
	event.FlowTurnID = flowTurnID
	return event
}

func recallEvent(seq int64, turns ...string) storage.SessionEvent {
	return turnEvent(seq, types.EventTurnRecalled, "", turns[0], map[string]any{
		"flow_turn_ids": turns,
	})
}

// A recalled turn is gone from the conversation the model is handed, and the
// marker itself is not a message.
func TestReplayConversationSkipsRecalledTurn(t *testing.T) {
	events := []storage.SessionEvent{
		turnEvent(1, types.EventAgentTurnStarted, "tt:work", "ft_a", map[string]any{"input": "第一问"}),
		turnEvent(2, types.EventAgentModelResponse, "tt:work", "ft_a", map[string]any{"text": "第一个答案"}),
		turnEvent(3, types.EventAgentTurnStarted, "tt:work", "ft_b", map[string]any{"input": "第二问"}),
		turnEvent(4, types.EventAgentModelResponse, "tt:work", "ft_b", map[string]any{"text": "第二个答案"}),
		recallEvent(5, "ft_b"),
	}

	conversation := ReplayConversation(events, "tt:work")
	require.Len(t, conversation.Messages, 2)
	assert.Equal(t, "第一问", conversation.Messages[0].Content)
	assert.Equal(t, "第一个答案", conversation.Messages[1].Content)

	// Full is history: the recall removes the turn from what the model sees, not
	// from the record of what happened.
	require.Len(t, conversation.Full, 2)
}

// The compaction boundary is not a message and must survive a recall: without it
// the replay would put back the messages that boundary already dropped.
func TestReplayConversationKeepsCompactionBoundaryAfterRecall(t *testing.T) {
	events := []storage.SessionEvent{
		turnEvent(1, types.EventAgentTurnStarted, "tt:work", "ft_a", map[string]any{"input": "很早的问题"}),
		turnEvent(2, types.EventAgentModelResponse, "tt:work", "ft_a", map[string]any{"text": "很早的回答"}),
		turnEvent(3, types.EventContextCompacted, "tt:work", "ft_a", map[string]any{
			"summary": "早前讨论过某个问题", "dropped_count": 2,
		}),
		turnEvent(4, types.EventAgentTurnStarted, "tt:work", "ft_b", map[string]any{"input": "第二问"}),
		turnEvent(5, types.EventAgentModelResponse, "tt:work", "ft_b", map[string]any{"text": "第二个答案"}),
		recallEvent(6, "ft_b"),
	}

	conversation := ReplayConversation(events, "tt:work")
	// Summary + nothing else: the recalled turn is gone, and the compaction is
	// still the reason the older messages are not coming back.
	require.Len(t, conversation.Messages, 1)
	assert.Equal(t, "user", conversation.Messages[0].Role)

	covered := CompactionCoversRecall(events, []string{"tt:work"}, map[string]bool{"ft_b": true})
	assert.False(t, covered, "the summary covers an earlier turn, not the recalled one")
}

// A turn the summary already swallowed cannot be recalled: the messages would go
// and the summary would stay.
func TestCompactionCoversRecallWhenTheSummarySwallowedTheTurn(t *testing.T) {
	events := []storage.SessionEvent{
		turnEvent(1, types.EventAgentTurnStarted, "tt:work", "ft_a", map[string]any{"input": "第一问"}),
		turnEvent(2, types.EventAgentModelResponse, "tt:work", "ft_a", map[string]any{"text": "第一个答案"}),
		turnEvent(3, types.EventAgentTurnStarted, "tt:work", "ft_b", map[string]any{"input": "第二问"}),
		turnEvent(4, types.EventAgentModelResponse, "tt:work", "ft_b", map[string]any{"text": "第二个答案"}),
		// Compression ran after the second turn: dropping both of its messages.
		turnEvent(5, types.EventContextCompacted, "tt:work", "ft_c", map[string]any{
			"summary": "之前讨论过两个问题", "dropped_count": 2,
		}),
	}

	// The boundary dropped the two oldest groups, which are the first turn's.
	assert.True(t, CompactionCoversRecall(events, []string{"tt:work"}, map[string]bool{"ft_a": true}))
	// The second turn is still in the retained tail, so taking it back is safe.
	assert.False(t, CompactionCoversRecall(events, []string{"tt:work"}, map[string]bool{"ft_b": true}))
}

// A turn that straddles the boundary has part of itself in the summary: that is
// enough to refuse, because the model would keep the half the summary carries.
func TestCompactionCoversRecallWhenTheTurnStraddlesTheBoundary(t *testing.T) {
	events := []storage.SessionEvent{
		turnEvent(1, types.EventAgentTurnStarted, "tt:work", "ft_a", map[string]any{"input": "问题一"}),
		turnEvent(2, types.EventAgentModelResponse, "tt:work", "ft_a", map[string]any{"text": "答案一"}),
		turnEvent(3, types.EventAgentTurnStarted, "tt:work", "ft_a", map[string]any{"input": "问题二"}),
		turnEvent(4, types.EventAgentModelResponse, "tt:work", "ft_a", map[string]any{"text": "答案二"}),
		// Drops the first three groups: two thirds of the same turn.
		turnEvent(5, types.EventContextCompacted, "tt:work", "ft_a", map[string]any{
			"summary": "同一轮的前半段", "dropped_count": 3,
		}),
	}

	assert.True(t, CompactionCoversRecall(events, []string{"tt:work"}, map[string]bool{"ft_a": true}))
}

// A turn whose messages all sit after the boundary is fine: the boundary drops
// the same older groups either way.
func TestCompactionDoesNotCoverTurnsAfterTheBoundary(t *testing.T) {
	events := []storage.SessionEvent{
		turnEvent(1, types.EventAgentTurnStarted, "tt:work", "ft_a", map[string]any{"input": "第一问"}),
		turnEvent(2, types.EventAgentModelResponse, "tt:work", "ft_a", map[string]any{"text": "第一个答案"}),
		turnEvent(3, types.EventContextCompacted, "tt:work", "ft_a", map[string]any{
			"summary": "更早的摘要", "dropped_count": 1,
		}),
		turnEvent(4, types.EventAgentTurnStarted, "tt:work", "ft_b", map[string]any{"input": "第二问"}),
		turnEvent(5, types.EventAgentModelResponse, "tt:work", "ft_b", map[string]any{"text": "第二个答案"}),
	}

	assert.False(t, CompactionCoversRecall(events, []string{"tt:work"}, map[string]bool{"ft_b": true}))
}

// An agent untouched by any recall is not the one to judge: the check runs per
// conversation, because each has its own boundaries.
func TestCompactionCoverageIsPerAgent(t *testing.T) {
	events := []storage.SessionEvent{
		turnEvent(1, types.EventAgentTurnStarted, "tt:one", "ft_a", map[string]any{"input": "甲的问题"}),
		turnEvent(2, types.EventAgentModelResponse, "tt:one", "ft_a", map[string]any{"text": "甲的回答"}),
		turnEvent(3, types.EventContextCompacted, "tt:one", "ft_a", map[string]any{
			"summary": "甲的历史", "dropped_count": 1,
		}),
		turnEvent(4, types.EventAgentTurnStarted, "tt:two", "ft_b", map[string]any{"input": "乙的问题"}),
		turnEvent(5, types.EventAgentModelResponse, "tt:two", "ft_b", map[string]any{"text": "乙的回答"}),
	}

	assert.True(t, CompactionCoversRecall(events, []string{"tt:one"}, map[string]bool{"ft_a": true}))
	assert.False(t, CompactionCoversRecall(events, []string{"tt:two"}, map[string]bool{"ft_b": true}))
}

func TestRecalledTurnIDsReadsThePayload(t *testing.T) {
	events := []storage.SessionEvent{
		recallEvent(1, "ft_a", "ft_b"),
		// A hand-built payload may carry []string while a decoded one carries
		// []any; both must read.
		turnEvent(2, types.EventTurnRecalled, "", "ft_c", map[string]any{
			"flow_turn_ids": []any{"ft_c"},
		}),
	}
	recalled := RecalledTurnIDs(events)
	assert.True(t, recalled["ft_a"])
	assert.True(t, recalled["ft_b"])
	assert.True(t, recalled["ft_c"])
	assert.False(t, recalled["ft_z"])
}
