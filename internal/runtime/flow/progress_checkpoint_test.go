package flow

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func agentTurnStartedEvent(flowTurnID, teamTurnID, callID string) storage.SessionEvent {
	return storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:       types.EventAgentTurnStarted,
			FlowTurnID: flowTurnID,
			TeamTurnID: teamTurnID,
			CallID:     callID,
		},
		Payload: map[string]any{"input": "work"},
	}
}

func agentProgressEvent(flowTurnID, teamTurnID, callID, checkpointID string) storage.SessionEvent {
	return storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:       types.EventAgentTurnProgress,
			FlowTurnID: flowTurnID,
			TeamTurnID: teamTurnID,
			CallID:     callID,
		},
		Payload: map[string]any{"round": 3, "checkpoint_id": checkpointID},
	}
}

// A turn that stopped between tool batches leaves a progress checkpoint. That
// is the resume point: everything the tools said is already in its messages, so
// picking it up re-runs nothing.
func TestPendingAgentResumeUsesProgressCheckpoint(t *testing.T) {
	events := []storage.SessionEvent{
		agentTurnStartedEvent("ft_1", "tt_1", "work"),
		agentProgressEvent("ft_1", "tt_1", "work", "ckpt_3"),
	}

	pending, ok := pendingAgentResume(events)
	require.True(t, ok, "a progress checkpoint is a resume point")
	assert.Equal(t, "ckpt_3", pending.CheckpointID)
	assert.Equal(t, types.TurnRunning, pending.Status, "the turn was running, not waiting")
	assert.Equal(t, "ft_1", pending.FlowTurnID)
}

// The last checkpoint of a finishing turn is not a resume point: the turn is
// over, and resuming it would continue work that already ended.
func TestPendingAgentResumeIgnoresProgressAfterCompletion(t *testing.T) {
	events := []storage.SessionEvent{
		agentTurnStartedEvent("ft_1", "tt_1", "work"),
		agentProgressEvent("ft_1", "tt_1", "work", "ckpt_3"),
		{
			EventHeader: types.EventHeader{Type: types.EventAgentTurnCompleted, FlowTurnID: "ft_1", TeamTurnID: "tt_1", CallID: "work"},
		},
	}

	_, ok := pendingAgentResume(events)
	assert.False(t, ok, "a completed turn has nothing to resume")
}

// A waiting state is a stronger signal than a progress checkpoint: it carries
// the tool task the turn is parked on, and that is what resume needs.
func TestPendingAgentResumePrefersWaitingState(t *testing.T) {
	events := []storage.SessionEvent{
		agentTurnStartedEvent("ft_1", "tt_1", "work"),
		agentProgressEvent("ft_1", "tt_1", "work", "ckpt_3"),
		{
			EventHeader: types.EventHeader{Type: types.EventAgentTurnWaitingTool, FlowTurnID: "ft_1", TeamTurnID: "tt_1", CallID: "work"},
			Payload:     map[string]any{"checkpoint_id": "ckpt_wait", "task_id": "task_1"},
		},
	}

	pending, ok := pendingAgentResume(events)
	require.True(t, ok)
	assert.Equal(t, "ckpt_wait", pending.CheckpointID)
	assert.Equal(t, "task_1", pending.TaskID, "the waiting path keeps the task it is parked on")
	assert.Equal(t, types.TurnWaitingTool, pending.Status)
}

// A checkpoint with no id cannot be resumed: reporting it would send recovery
// looking for a file that does not exist.
func TestPendingAgentResumeSkipsProgressWithoutCheckpointID(t *testing.T) {
	events := []storage.SessionEvent{
		agentTurnStartedEvent("ft_1", "tt_1", "work"),
		agentProgressEvent("ft_1", "tt_1", "work", ""),
	}

	_, ok := pendingAgentResume(events)
	assert.False(t, ok)
}
