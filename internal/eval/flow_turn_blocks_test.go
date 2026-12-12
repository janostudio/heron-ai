package eval

import (
	"testing"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// The terminal event carries the turn without its input snapshot: the blocks
// are written once with the start event. The fold has to keep them, or the
// record loses the attachments it renders from them.
func TestFlowTurnEndKeepsStartContextBlocks(t *testing.T) {
	blocks := []types.ContextBlock{{Kind: "input", Text: "attached briefing"}}
	events := []storage.SessionEvent{
		{
			EventHeader: types.EventHeader{Type: types.EventFlowTurnStarted, FlowTurnID: "ft_test_turn"},
			Payload: map[string]any{"turn": types.FlowTurn{
				ID: "ft_test_turn", Input: "do the work", ContextBlocks: blocks,
			}},
		},
		{
			EventHeader: types.EventHeader{Type: types.EventFlowTurnEnded, FlowTurnID: "ft_test_turn"},
			Payload: map[string]any{"turn": types.FlowTurn{
				ID: "ft_test_turn", Input: "do the work", StopReason: types.StopEndTurn,
			}},
		},
	}

	index := newFactIndex(events)
	turn, ok := index.flowTurns["ft_test_turn"]
	if !ok {
		t.Fatal("the turn must be indexed")
	}
	if len(turn.ContextBlocks) != 1 || turn.ContextBlocks[0].Text != "attached briefing" {
		t.Fatalf("context blocks were dropped by the terminal event: %+v", turn.ContextBlocks)
	}
	if turn.StopReason != types.StopEndTurn {
		t.Fatalf("terminal state must win: %q", turn.StopReason)
	}
}
