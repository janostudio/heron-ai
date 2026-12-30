package agent

import (
	"context"
	"encoding/json"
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

func publishRecordToolFixture(t *testing.T, records ...types.SharedRecord) (*RecordTool, string) {
	t.Helper()
	files := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLEvidenceStore(files)
	sessionID := "fs_record_full"
	for _, record := range records {
		require.NoError(t, writer.Publish(context.Background(), sessionID, record))
	}
	return NewRecordTool(eval.NewFileFactSource(files)), sessionID
}

func TestRecordToolNameParamReturnsFullData(t *testing.T) {
	longText := strings.Repeat("数", 400)
	tool, sessionID := publishRecordToolFixture(t, types.SharedRecord{
		RecordID: "rec-1",
		Name:     "AnalysisReport",
		Kind:     "analysis",
		Revision: 1,
		Summary:  "短摘要",
		Data:     map[string]any{"detail": longText},
	})

	result, err := tool.Execute(scopeContext(sessionID), map[string]any{"name": "AnalysisReport"})

	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	require.Contains(t, result.Content, longText, "the full data is returned, not a truncated summary")
	require.Contains(t, result.Content, `"record_id": "rec-1"`)
	require.Contains(t, result.Content, `"kind": "analysis"`)
	require.Contains(t, result.Content, `"revision": 1`)
	require.Contains(t, result.Content, `"summary": "短摘要"`)
	require.Contains(t, result.Content, `"status": "active"`)
	require.Contains(t, result.Content, `"created_at"`)
}

func TestRecordToolNameParamSelectsRevision(t *testing.T) {
	tool, sessionID := publishRecordToolFixture(t,
		types.SharedRecord{RecordID: "rec-1", Name: "AnalysisReport", Revision: 1, Summary: "rev1 摘要", Data: map[string]any{"v": "one"}},
		types.SharedRecord{RecordID: "rec-1", Name: "AnalysisReport", Revision: 2, Summary: "rev2 摘要", Data: map[string]any{"v": "two"}},
	)

	latest, err := tool.Execute(scopeContext(sessionID), map[string]any{"name": "AnalysisReport"})
	require.NoError(t, err)
	require.True(t, latest.Success, latest.Error)
	require.Contains(t, latest.Content, `"revision": 2`)
	require.Contains(t, latest.Content, "rev2 摘要")

	older, err := tool.Execute(scopeContext(sessionID), map[string]any{"name": "AnalysisReport", "revision": 1})
	require.NoError(t, err)
	require.True(t, older.Success, older.Error)
	require.Contains(t, older.Content, `"revision": 1`)
	require.Contains(t, older.Content, "rev1 摘要")

	missing, err := tool.Execute(scopeContext(sessionID), map[string]any{"name": "AnalysisReport", "revision": 9})
	require.NoError(t, err)
	require.False(t, missing.Success)
	require.Contains(t, missing.Error, "no revision 9")
	require.Contains(t, missing.Error, "1")
	require.Contains(t, missing.Error, "2")
}

func TestRecordToolNameParamMissingListsAvailableNames(t *testing.T) {
	tool, sessionID := publishRecordToolFixture(t,
		types.SharedRecord{RecordID: "rec-1", Name: "AnalysisReport", Revision: 1, Summary: "a"},
		types.SharedRecord{RecordID: "rec-2", Name: "TaskPlan", Revision: 1, Summary: "b"},
		types.SharedRecord{RecordID: "rec-3", Name: "AnalysisReport", Revision: 2, Summary: "a2"},
	)

	result, err := tool.Execute(scopeContext(sessionID), map[string]any{"name": "MissingReport"})

	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, "MissingReport")
	require.Contains(t, result.Error, "AnalysisReport")
	require.Contains(t, result.Error, "TaskPlan")
	require.Equal(t, 1, strings.Count(result.Error, "AnalysisReport"), "names are deduplicated")
}

func TestRecordToolNameParamPaginatesWithOffset(t *testing.T) {
	longText := strings.Repeat("分页", 60)
	tool, sessionID := publishRecordToolFixture(t, types.SharedRecord{
		RecordID: "rec-1", Name: "AnalysisReport", Revision: 1, Summary: "长内容",
		Data: map[string]any{"detail": longText},
	})

	first, err := tool.Execute(scopeContext(sessionID), map[string]any{"name": "AnalysisReport", "limit": 100})
	require.NoError(t, err)
	require.True(t, first.Success, first.Error)
	require.Contains(t, first.Content, `"total_chars"`)
	require.Contains(t, first.Content, `"next_offset"`)

	var page recordPageView
	require.NoError(t, json.Unmarshal([]byte(first.Content), &page))
	require.Equal(t, 0, page.Offset)
	require.NotNil(t, page.NextOffset)
	require.Greater(t, page.TotalChars, len([]rune(page.Content)))

	var full strings.Builder
	full.WriteString(page.Content)
	offset := *page.NextOffset
	for page.NextOffset != nil {
		next, err := tool.Execute(scopeContext(sessionID), map[string]any{
			"name": "AnalysisReport", "limit": 100, "offset": offset,
		})
		require.NoError(t, err)
		require.True(t, next.Success, next.Error)
		page = recordPageView{}
		require.NoError(t, json.Unmarshal([]byte(next.Content), &page))
		require.Equal(t, offset, page.Offset)
		full.WriteString(page.Content)
		if page.NextOffset != nil {
			offset = *page.NextOffset
		}
	}
	require.Contains(t, full.String(), longText)
}

func TestRecordToolOldParamsStillWorkWithoutName(t *testing.T) {
	tool, sessionID := recordToolFixture(t)

	result, err := tool.Execute(scopeContext(sessionID), map[string]any{"layer": "flow", "limit": 40})
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Contains(t, result.Content, `"records"`)
	require.Contains(t, result.Content, `"events"`)
}

// 默认页大小必须落在上下文层工具输出截断阈值之下，否则第一页会被截掉后半截，
// 而 next_offset 已经跳过它，那段内容永远读不回来。
func TestRecordPageLimitStaysBelowContextTruncation(t *testing.T) {
	require.LessOrEqual(t, recordPageChars, 8192,
		"a page must fit inside the worst-case tool output limit (max_tool_output_chars=24000 and the Metadata suffix)")
	require.Greater(t, recordPageChars, 0)

	// The default page (no limit passed) is bounded by the same ceiling.
	tool, sessionID := publishRecordToolFixture(t, types.SharedRecord{
		RecordID: "rec-big", Name: "BigReport", Revision: 1, Summary: "大 record",
		Data: map[string]any{"detail": strings.Repeat("大", recordPageChars+100)},
	})
	result, err := tool.Execute(scopeContext(sessionID), map[string]any{"name": "BigReport"})
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	var page recordPageView
	require.NoError(t, json.Unmarshal([]byte(result.Content), &page))
	require.LessOrEqual(t, len([]rune(page.Content)), recordPageChars)
	require.NotNil(t, page.NextOffset)
}

// limit 超上限要被 clamp：模型传一个巨大的 limit 不能一次灌满上下文。
func TestRecordToolLimitIsClampedToPageMax(t *testing.T) {
	longText := strings.Repeat("限", recordPageChars+200)
	tool, sessionID := publishRecordToolFixture(t, types.SharedRecord{
		RecordID: "rec-1", Name: "AnalysisReport", Revision: 1, Summary: "长内容",
		Data: map[string]any{"detail": longText},
	})

	result, err := tool.Execute(scopeContext(sessionID), map[string]any{
		"name": "AnalysisReport", "limit": 1_000_000,
	})
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)

	var page recordPageView
	require.NoError(t, json.Unmarshal([]byte(result.Content), &page))
	require.LessOrEqual(t, len([]rune(page.Content)), recordPageChars,
		"a requested limit above the page ceiling must be clamped")
	require.NotNil(t, page.NextOffset, "large records still page out")
	require.Equal(t, len([]rune(page.Content)), *page.NextOffset)
}

// offset 接近 len 且 limit 极大时不能溢出成负值越界 panic。
func TestRecordToolOffsetAndHugeLimitDoesNotPanic(t *testing.T) {
	tool, sessionID := publishRecordToolFixture(t, types.SharedRecord{
		RecordID: "rec-1", Name: "AnalysisReport", Revision: 1, Summary: "内容",
		Data: map[string]any{"detail": strings.Repeat("x", recordPageChars+100)},
	})

	probe, err := tool.Execute(scopeContext(sessionID), map[string]any{"name": "AnalysisReport"})
	require.NoError(t, err)
	require.True(t, probe.Success, probe.Error)
	var first recordPageView
	require.NoError(t, json.Unmarshal([]byte(probe.Content), &first))
	require.NotNil(t, first.NextOffset, "the record must be large enough to page")
	require.Greater(t, first.TotalChars, 0)

	offset := first.TotalChars - 1
	require.NotPanics(t, func() {
		result, execErr := tool.Execute(scopeContext(sessionID), map[string]any{
			"name":   "AnalysisReport",
			"offset": offset,
			"limit":  int64(1<<62 - 1),
		})
		require.NoError(t, execErr)
		require.True(t, result.Success, result.Error)
		var page recordPageView
		require.NoError(t, json.Unmarshal([]byte(result.Content), &page))
		require.Equal(t, offset, page.Offset)
		require.LessOrEqual(t, len([]rune(page.Content)), recordPageChars)
		require.Nil(t, page.NextOffset, "the tail page ends the record")
	})
}

// 缺 revision 报错里的可用版本要去重且按数字序排好。
func TestRecordToolMissingRevisionListsSortedUniqueRevisions(t *testing.T) {
	tool, sessionID := publishRecordToolFixture(t,
		types.SharedRecord{RecordID: "rec-1", Name: "AnalysisReport", Revision: 3, Summary: "c"},
		types.SharedRecord{RecordID: "rec-1", Name: "AnalysisReport", Revision: 1, Summary: "a"},
		types.SharedRecord{RecordID: "rec-1", Name: "AnalysisReport", Revision: 3, Summary: "c2"},
	)

	result, err := tool.Execute(scopeContext(sessionID), map[string]any{"name": "AnalysisReport", "revision": 9})
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, "available revisions: 1, 3")
}
