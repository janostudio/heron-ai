package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/definitions"
	"github.com/heron-ai/heron-engine/internal/eval"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func recordToolFixture(t *testing.T) (*RecordTool, string) {
	t.Helper()
	files := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(files)
	sessionID := "fs_test_session"

	appendEvent := func(layer storage.EventLayer, eventType string, payload map[string]any) {
		_, err := writer.Append(context.Background(), sessionID, layer, storage.SessionEvent{
			EventHeader: types.EventHeader{
				Type:          eventType,
				FlowSessionID: sessionID,
				CreatedAt:     time.Now().UTC(),
			},
			Payload: payload,
		})
		require.NoError(t, err)
	}
	appendEvent(storage.LayerFlow, types.EventFlowTurnStarted, map[string]any{"input": "check this"})
	appendEvent(storage.LayerFlow, types.EventTeamTurnStarted, map[string]any{"team_turn": map[string]any{"team_id": "desk"}})
	appendEvent(storage.LayerFlow, types.EventTeamTurnEnded, map[string]any{
		"team_result": map[string]any{"turn": map[string]any{
			"next": map[string]any{"action": "proceed"},
		}},
	})
	appendEvent(storage.LayerFlow, types.EventFlowTurnEnded, map[string]any{
		"stop_reason": "end_turn",
		"awaiting":    "user",
	})
	appendEvent(storage.LayerTeam, types.EventAgentTurnStarted, map[string]any{"agent": "assistant"})

	return NewRecordTool(eval.NewFileFactSource(files)), sessionID
}

func scopeContext(sessionID string) context.Context {
	return types.WithToolScope(context.Background(), types.ToolScope{
		AgentID:       "meta",
		TeamID:        "meta",
		FlowSessionID: sessionID,
	})
}

// The answer has to carry the terminal fields, because those are what a
// diagnostic question is actually about: "why did it stop where it did".
func TestRecordToolReportsTerminalFields(t *testing.T) {
	tool, sessionID := recordToolFixture(t)

	result, err := tool.Execute(scopeContext(sessionID), map[string]any{"layer": "flow"})

	require.NoError(t, err)
	require.True(t, result.Success)
	require.Contains(t, result.Content, `"stop_reason": "end_turn"`)
	require.Contains(t, result.Content, `"awaiting": "user"`)
	require.Contains(t, result.Content, `"next_action": "proceed"`)
	require.NotContains(t, result.Content, "check this", "the input text is not what the timeline is for")
}

func TestRecordToolFiltersByLayer(t *testing.T) {
	tool, sessionID := recordToolFixture(t)

	flowOnly, err := tool.Execute(scopeContext(sessionID), map[string]any{"layer": "flow"})
	require.NoError(t, err)
	require.NotContains(t, flowOnly.Content, types.EventAgentTurnStarted)

	teamOnly, err := tool.Execute(scopeContext(sessionID), map[string]any{"layer": "team"})
	require.NoError(t, err)
	require.Contains(t, teamOnly.Content, types.EventAgentTurnStarted)
	require.NotContains(t, teamOnly.Content, types.EventFlowTurnEnded)
}

// Another session is readable at its terminal boundary only. The distinction
// is the whole point: its turn outcomes are what lets a reader follow an id
// found with Logs(scope=all), while its timeline carries raw model output that
// belongs to whoever ran it.
func TestRecordToolSummarizesAnotherSession(t *testing.T) {
	tool, sessionID := recordToolFixture(t)

	result, err := tool.Execute(scopeContext(sessionID), map[string]any{"session_id": "fs_other"})

	require.NoError(t, err)
	require.True(t, result.Success)
	require.Contains(t, result.Content, `"session_id": "fs_other"`)
	require.Contains(t, result.Content, "not readable from here")
	require.NotContains(t, result.Content, "check this",
		"another session's input text is not part of the terminal facts")
	require.NotContains(t, result.Content, "events",
		"the timeline itself stays out of reach")
}

func TestRecordToolRequiresATurnContext(t *testing.T) {
	tool, _ := recordToolFixture(t)

	result, err := tool.Execute(context.Background(), map[string]any{})

	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, "Agent execution context")
}

// A limit keeps a long session from turning into a context problem.
func TestRecordToolKeepsTheNewestEventsUnderLimit(t *testing.T) {
	tool, sessionID := recordToolFixture(t)

	result, err := tool.Execute(scopeContext(sessionID), map[string]any{"limit": 2})
	require.NoError(t, err)
	require.Contains(t, result.Content, `"events_shown": 2`)
	require.Contains(t, result.Content, types.EventFlowTurnEnded, "the newest events survive the cut")
	require.NotContains(t, result.Content, types.EventFlowTurnStarted)
}

// capturingWriter records the events the Define tool publishes.
type capturingWriter struct {
	events []storage.SessionEvent
	layers []storage.EventLayer
}

func (w *capturingWriter) Append(_ context.Context, _ string, layer storage.EventLayer, event storage.SessionEvent) (storage.SessionEvent, error) {
	w.events = append(w.events, event)
	w.layers = append(w.layers, layer)
	return event, nil
}

func (w *capturingWriter) Replay(context.Context, string) (*storage.SessionReplay, error) {
	return &storage.SessionReplay{}, nil
}

func (w *capturingWriter) Subscribe(context.Context, string, int64) (<-chan storage.SessionEvent, error) {
	return nil, nil
}

// A configuration change made from inside a turn has to leave a trace: the
// definition tree has no event stream of its own, so the session is the only
// place an operator would look afterwards.
func TestDefineToolRecordsPublishEvent(t *testing.T) {
	writer := &capturingWriter{}
	tool := &DefineTool{sessions: writer}

	tool.recordPublish(scopeContext("fs_test_session"), "create_agent", definitions.ModeUpsert, &definitions.ApplyResult{
		Files:         []string{"agents/reviewer/AGENT.md"},
		UpdatedAgents: []string{"reviewer"},
		Reloaded:      true,
	})

	require.Len(t, writer.events, 1)
	require.Equal(t, types.EventDefinitionPublished, writer.events[0].Type)
	require.Equal(t, "fs_test_session", writer.events[0].FlowSessionID)
	require.Equal(t, storage.LayerFlow, writer.layers[0])
	require.Equal(t, "reviewer", writer.events[0].Payload["updated_agents"].([]string)[0])
	require.Equal(t, true, writer.events[0].Payload["reloaded"])
}

// Without a session writer the change still lands; only the audit line is
// missing, and that must not be reported as a failed change.
func TestDefineToolPublishEventWithoutWriterIsSilent(t *testing.T) {
	tool := &DefineTool{}
	require.NotPanics(t, func() {
		tool.recordPublish(scopeContext("fs_test_session"), "create_agent", definitions.ModeCreate, &definitions.ApplyResult{})
	})
}

// An Agent may list tools that must be answered by a human, which is the only
// mechanism that lets one Agent treat Define as consequential while every other
// Agent keeps it routine.
func TestToolRequiresHumanAnswer(t *testing.T) {
	hitl := &types.HITLConfig{Enabled: true, Require: []string{"Define", "Bash"}}

	require.True(t, toolRequiresHumanAnswer(hitl, "Define"))
	require.True(t, toolRequiresHumanAnswer(hitl, "Bash"))
	require.False(t, toolRequiresHumanAnswer(hitl, "Read"))
	require.False(t, toolRequiresHumanAnswer(nil, "Define"))
	require.False(t, toolRequiresHumanAnswer(&types.HITLConfig{Enabled: true}, "Define"))
}

// trace is a different projection of the same record: units of work with parents
// and durations, which is what answers "where did the time go".
func TestRecordToolTraceLayerReturnsSpans(t *testing.T) {
	tool, sessionID := recordToolFixture(t)

	result, err := tool.Execute(scopeContext(sessionID), map[string]any{"layer": "trace"})

	require.NoError(t, err)
	require.True(t, result.Success)
	require.Contains(t, result.Content, `"kind": "flow_turn"`)
	require.Contains(t, result.Content, `"totals"`)
	require.Contains(t, result.Content, `"wall_ms"`)
	require.NotContains(t, result.Content, `"events"`, "the trace is the pairing, not the event list")
}

// The copy of a record rendered into the conversation flattens Data and cuts
// long values; record=<name> returns the full body so "the value is truncated"
// is never the end of the investigation.
func TestRecordToolReturnsFullRecordByName(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	evidence := storage.NewJSONLEvidenceStore(files)
	sessionID := "fs_test_session"
	long := strings.Repeat("x", 600)
	require.NoError(t, evidence.Publish(context.Background(), sessionID, types.SharedRecord{
		RecordID: "rec-1",
		Kind:     "agent_result",
		Name:     "AnalysisReport",
		Scope:    types.RecordScopeFlow,
		Summary:  "root cause is in the sidebar",
		Revision: 2,
		Data:     map[string]any{"facts": []any{"a", "b", "c", "d", "e", "f"}, "note": long},
	}))
	tool := NewRecordTool(eval.NewFileFactSource(files))

	result, err := tool.Execute(scopeContext(sessionID), map[string]any{"record": "AnalysisReport"})

	require.NoError(t, err)
	require.True(t, result.Success)
	require.Contains(t, result.Content, `"name": "AnalysisReport"`)
	require.Contains(t, result.Content, `"revision": 2`)
	require.Contains(t, result.Content, long, "the full body must not be truncated")

	missing, err := tool.Execute(scopeContext(sessionID), map[string]any{"record": "NoSuchRecord"})
	require.NoError(t, err)
	require.False(t, missing.Success)
	require.Contains(t, missing.Error, "AnalysisReport", "a miss lists what can be read")
}
