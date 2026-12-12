package view

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/heron-ai/heron-engine/internal/eval"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// The page is titled by the question that opened the conversation, not by the
// newest one: the record loads from the newest turn, so anything derived from
// the loaded page would move as older turns arrive.
func TestSessionTitleIsTheFirstQuestion(t *testing.T) {
	events := []storage.SessionEvent{
		recordEvent(1, types.EventFlowSessionCreated, "", map[string]any{"session": map[string]any{"id": "fs_x"}}),
		recordEvent(2, types.EventFlowTurnStarted, "ft_a", map[string]any{
			"input": "第一问", "turn": map[string]any{"origin": "user"},
		}),
		recordEvent(3, types.EventFlowTurnStarted, "ft_b", map[string]any{
			"input": "第二问", "turn": map[string]any{"origin": "user"},
		}),
	}
	facts := &eval.SessionFacts{FlowSessionID: "fs_x", Events: events}

	assert.Equal(t, "第一问", sessionTitle(facts, nil))
	assert.Equal(t, "第一问", sessionView(facts, nil)["title"])
}

// A name someone typed wins, and the second rename wins over the first.
func TestSessionTitlePrefersTheNameSomeoneTyped(t *testing.T) {
	events := []storage.SessionEvent{
		recordEvent(1, types.EventFlowTurnStarted, "ft_a", map[string]any{
			"input": "第一问", "turn": map[string]any{"origin": "user"},
		}),
		recordEvent(2, types.EventFlowSessionUpdated, "", map[string]any{"session": map[string]any{"title": "改过的名字"}}),
		recordEvent(3, types.EventFlowSessionUpdated, "", map[string]any{"session": map[string]any{"title": "再改一次"}}),
	}
	facts := &eval.SessionFacts{FlowSessionID: "fs_x", Events: events}

	assert.Equal(t, "再改一次", sessionTitle(facts, nil))
}

// One user message leaves dispatch and continuation turns behind; their input is
// engine shorthand, not something a reader asked.
func TestSessionTitleSkipsEngineTurns(t *testing.T) {
	events := []storage.SessionEvent{
		recordEvent(1, types.EventFlowTurnStarted, "ft_dispatch", map[string]any{
			"input": "team:probe", "turn": map[string]any{"origin": "dispatch"},
		}),
		recordEvent(2, types.EventFlowTurnStarted, "ft_a", map[string]any{
			"input": "第一问", "turn": map[string]any{"origin": "user"},
		}),
	}
	facts := &eval.SessionFacts{FlowSessionID: "fs_x", Events: events}

	assert.Equal(t, "第一问", sessionTitle(facts, nil))
}

// A recalled turn no longer counts: the name must not quote a message the
// reader took back.
func TestSessionTitleSkipsRecalledTurn(t *testing.T) {
	events := []storage.SessionEvent{
		recordEvent(1, types.EventFlowTurnStarted, "ft_a", map[string]any{
			"input": "被撤回的问题", "turn": map[string]any{"origin": "user"},
		}),
		recordEvent(2, types.EventFlowTurnStarted, "ft_b", map[string]any{
			"input": "留下的问题", "turn": map[string]any{"origin": "user"},
		}),
	}
	facts := &eval.SessionFacts{FlowSessionID: "fs_x", Events: events}

	assert.Equal(t, "留下的问题", sessionTitle(facts, map[string]bool{"ft_a": true}))
}
