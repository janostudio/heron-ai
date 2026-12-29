package view

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/eval"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// newWebFixture builds a session with enough events for the page: a user turn,
// a model reply, a tool call, and a published record.
func newWebFixture(t *testing.T) (*Handler, string) {
	t.Helper()
	files := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(files)
	const sessionID = "fs_web_fixture"
	ctx := context.Background()

	appendEvent := func(eventType string, turnID string, payload map[string]any) {
		_, err := writer.Append(ctx, sessionID, storage.LayerFlow, storage.SessionEvent{
			EventHeader: types.EventHeader{Type: eventType, FlowSessionID: sessionID, FlowTurnID: turnID},
			Payload:     payload,
		})
		require.NoError(t, err)
	}
	turn := types.FlowTurn{
		ID:            "ft_1",
		FlowSessionID: sessionID,
		Origin:        "user",
		Input:         "看看构建为什么失败",
	}
	// Every real session starts here; the fixture needs it too now that the
	// record reports the session status from this event.
	appendEvent(types.EventFlowSessionCreated, "", map[string]any{
		"session": types.FlowSession{
			ID: sessionID, FlowID: "demo", Status: types.SessionIdle,
		},
	})
	appendEvent(types.EventFlowTurnStarted, "ft_1", map[string]any{"input": turn.Input, "turn": turn})
	appendEvent(types.EventAgentModelResponse, "ft_1", map[string]any{
		"model": "gpt-4o", "text": "我调用一次工具。", "round": 0,
	})
	appendEvent(types.EventToolCallStarted, "ft_1", map[string]any{
		"tool_name": "Bash", "tool_call_id": "call_1",
		"arguments": map[string]any{"command": "make build"},
	})
	appendEvent(types.EventToolCallFailed, "ft_1", map[string]any{
		"tool_name": "Bash", "tool_call_id": "call_1", "error": "exit=2",
	})
	appendEvent(types.EventFlowTurnEnded, "ft_1", map[string]any{
		"turn": turn, "origin": "user",
		"reply": "构建失败，原因是锁文件过期。", "intermediate": false,
	})

	handler := NewRuntimeHandlerWithSessionsAndTasks(nil, writer, nil, nil)
	handler.SetFileStore(files)
	return handler, sessionID
}

// One user message leaves more than one FlowTurn behind: the dispatch to a
// downstream Team, then the continuation after the tool result. The KPI counts
// what the user asked for, and reports the rest separately — a single question
// used to read as four turns.
func TestFactsCountUserTurnsSeparatelyFromInternalOnes(t *testing.T) {
	facts := &eval.SessionFacts{FlowTurns: []eval.FlowTurnFact{
		{FlowTurnID: "ft_user", Origin: "user", Input: "查一下主分支"},
		{FlowTurnID: "ft_tool", Origin: "tool"},
		{FlowTurnID: "ft_dispatch"}, // 下游 Team 的派发轮，没有 turn.started
		{FlowTurnID: "ft_legacy", Input: "旧记录没有 origin"},
	}}

	view := projectFacts(facts)
	require.Equal(t, 2, view.Turns, "user turns: the origin=user one and the legacy one")
	require.Equal(t, 2, view.InternalTurns, "tool continuation and the dispatch turn")
}

// The tree has to show one user question with the execution turns it started;
// a dispatch turn belongs under the turn that called the Team tool, not beside
// it as another 回合.
func TestRecordNestsExecutionTurnsUnderTheirUserTurn(t *testing.T) {
	events := []storage.SessionEvent{
		{EventHeader: types.EventHeader{Type: types.EventFlowTurnStarted, FlowSessionID: "fs_x", FlowTurnID: "ft_user"}},
		{EventHeader: types.EventHeader{Type: types.EventTeamTurnStarted, FlowSessionID: "fs_x",
			FlowTurnID: "ft_exec", TeamTurnID: "tt_1", TeamID: "dev-lead"}},
	}
	facts := &eval.SessionFacts{
		FlowSessionID: "fs_x",
		Events:        events,
		Graph:         eval.NewGraph(events),
		FlowTurns: []eval.FlowTurnFact{
			{FlowTurnID: "ft_user", Origin: "user", Input: "查分支"},
			{FlowTurnID: "ft_exec", Origin: "tool", CausedBy: "ft_user"},
		},
	}

	response := buildRecordResponse(facts, 0, 0, true, fieldsSummary)
	nodes := response["nodes"].([]nodeView)
	byID := make(map[string]nodeView, len(nodes))
	for _, node := range nodes {
		byID[node.ID] = node
	}
	require.True(t, byID["ft_user"].UserTurn)
	require.Equal(t, "fs_x", byID["ft_user"].Parent, "a user turn hangs off the session")
	require.Equal(t, "ft_user", byID["ft_exec"].Parent)
	require.False(t, byID["ft_exec"].UserTurn)
	require.Equal(t, "tool", byID["ft_exec"].Origin)

	// The same link travels without the tree, so the transcript can group its
	// turns without downloading the node projection.
	light := buildRecordResponse(facts, 0, 0, false, fieldsSummary)
	require.NotContains(t, light, "nodes")
	require.Equal(t, map[string]string{"ft_exec": "ft_user"}, light["turn_parents"])
}

func TestSessionListReturnsIndex(t *testing.T) {
	handler, sessionID := newWebFixture(t)

	recorder := httptest.NewRecorder()
	handler.HandleSessionList(recorder, httptest.NewRequest(http.MethodGet, "/api/sessions", nil))

	require.Equal(t, http.StatusOK, recorder.Code)
	var payload struct {
		Sessions []sessionRow `json:"sessions"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &payload))
	require.Len(t, payload.Sessions, 1)
	require.Equal(t, sessionID, payload.Sessions[0].ID)
	require.Equal(t, 1, payload.Sessions[0].Turns)
}

// The page needs the timeline, the tree and the counts from one call: they
// describe the same events, and fetching them separately would force the page
// to stitch the results together again.
func TestRecordReturnsTimelineTreeAndFacts(t *testing.T) {
	handler, sessionID := newWebFixture(t)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/sessions/{id}/record", handler.HandleRecord)
	request := httptest.NewRequest(http.MethodGet, "/api/sessions/"+sessionID+"/record", nil)
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusOK, recorder.Code)
	var payload struct {
		Session struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"session"`
		Events      []eventView       `json:"events"`
		Nodes       []nodeView        `json:"nodes"`
		TurnParents map[string]string `json:"turn_parents"`
		CallAgents  []callAgentView   `json:"call_agents"`
		Facts       factsView         `json:"facts"`
		Latest      int64             `json:"latest_seq"`
		Truncate    int               `json:"truncated"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &payload))

	require.Equal(t, sessionID, payload.Session.ID)
	require.NotEmpty(t, payload.Session.Status, "the record must carry the session status so a settled conversation needs no stream")
	require.Len(t, payload.Events, 6)
	require.Equal(t, int64(6), payload.Latest)
	require.Zero(t, payload.Truncate)

	// Facts come from eval observations, not from counting in the handler.
	require.Equal(t, 1, payload.Facts.Turns)
	require.Equal(t, []string{"gpt-4o"}, payload.Facts.Models)
	// Tool counts come from CallTurnFacts, which need team/call events. This
	// fixture only carries flow-layer events, so they stay zero here; the
	// session.tool_call.* events below are what the page renders.

	// The tree is not part of the default record: the transcript never draws
	// it, and it is an order of magnitude bigger than the timeline.
	require.Empty(t, payload.Nodes, "the default record does not ship the tree")
	require.NotNil(t, payload.TurnParents)

	treeRequest := httptest.NewRequest(http.MethodGet, "/api/sessions/"+sessionID+"/record?with_tree=1", nil)
	treeRecorder := httptest.NewRecorder()
	mux.ServeHTTP(treeRecorder, treeRequest)
	require.Equal(t, http.StatusOK, treeRecorder.Code)
	require.NoError(t, json.Unmarshal(treeRecorder.Body.Bytes(), &payload))
	kinds := make(map[string]bool)
	for _, node := range payload.Nodes {
		kinds[node.Kind] = true
	}
	require.True(t, kinds["flow_session"], "the tree must include the session root")
	require.True(t, kinds["flow_turn"], "the tree must include the turn")
}

// The tree the tree and waterfall views draw is served on its own, so a
// transcript does not download a graph it never shows.
func TestSessionNodesEndpointReturnsTree(t *testing.T) {
	handler, sessionID := newWebFixture(t)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/sessions/{id}/nodes", handler.HandleSessionNodes)
	request := httptest.NewRequest(http.MethodGet, "/api/sessions/"+sessionID+"/nodes", nil)
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusOK, recorder.Code)
	var payload struct {
		SessionID string     `json:"session_id"`
		Nodes     []nodeView `json:"nodes"`
		Latest    int64      `json:"latest_seq"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &payload))
	require.Equal(t, sessionID, payload.SessionID)
	require.Equal(t, int64(6), payload.Latest)
	kinds := make(map[string]bool)
	for _, node := range payload.Nodes {
		kinds[node.Kind] = true
	}
	require.True(t, kinds["flow_session"])
	require.True(t, kinds["flow_turn"])
}

func TestRecordPaginatesByAfterSeq(t *testing.T) {
	handler, sessionID := newWebFixture(t)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/sessions/{id}/record", handler.HandleRecord)
	request := httptest.NewRequest(http.MethodGet, "/api/sessions/"+sessionID+"/record?after_seq=3&limit=10", nil)
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusOK, recorder.Code)
	var payload struct {
		Events []eventView `json:"events"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &payload))
	require.Len(t, payload.Events, 3, "seq 4 to 6 remain after after_seq=3")
	require.Equal(t, int64(4), payload.Events[0].Seq)
}

func TestRecordRejectsBadLimit(t *testing.T) {
	handler, sessionID := newWebFixture(t)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/sessions/{id}/record", handler.HandleRecord)
	request := httptest.NewRequest(http.MethodGet, "/api/sessions/"+sessionID+"/record?limit=abc", nil)
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusBadRequest, recorder.Code)
}

func TestRecordUnknownSessionIs404(t *testing.T) {
	handler, _ := newWebFixture(t)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/sessions/{id}/record", handler.HandleRecord)
	request := httptest.NewRequest(http.MethodGet, "/api/sessions/fs_missing/record", nil)
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusNotFound, recorder.Code)
}

// A handler built without a file store must answer, not panic: the same binary
// serves machine clients that never touch the page.
func TestWebHandlersWithoutFileStore(t *testing.T) {
	handler := NewHandler()

	recorder := httptest.NewRecorder()
	handler.HandleSessionList(recorder, httptest.NewRequest(http.MethodGet, "/api/sessions", nil))
	require.Equal(t, http.StatusServiceUnavailable, recorder.Code)
}

func TestWebStaticServesEmbeddedPage(t *testing.T) {
	handler := NewHandler()

	for _, path := range []string{"/", "/s/fs_abc"} {
		recorder := httptest.NewRecorder()
		handler.HandleWebStatic(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		require.Equal(t, http.StatusOK, recorder.Code, path)
		require.Contains(t, recorder.Header().Get("Content-Type"), "text/html", path)
		require.Contains(t, recorder.Body.String(), "<main id=\"app\"", path)
	}

	recorder := httptest.NewRecorder()
	handler.HandleWebStatic(recorder, httptest.NewRequest(http.MethodGet, "/static/app.css", nil))
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Contains(t, recorder.Header().Get("Content-Type"), "text/css")
	require.Contains(t, recorder.Body.String(), "--accent")
}

// 页签图标要能真的取到：地址 404 或类型不对时，浏览器只是悄悄退回默认图标，
// 页面本身没有任何报错，所以这条链路只能靠测试盯住。
func TestWebStaticServesFavicon(t *testing.T) {
	handler := NewHandler()

	recorder := httptest.NewRecorder()
	handler.HandleWebStatic(recorder, httptest.NewRequest(http.MethodGet, "/static/favicon.png", nil))
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Equal(t, "image/png", recorder.Header().Get("Content-Type"))
	require.True(t, strings.HasPrefix(recorder.Body.String(), "\x89PNG"), "响应体不是 PNG")

	// 图标只在页面引用它时才生效；两处任一失配都是同一个结果。
	page := httptest.NewRecorder()
	handler.HandleWebStatic(page, httptest.NewRequest(http.MethodGet, "/", nil))
	require.Contains(t, page.Body.String(), `href="/static/favicon.png"`)
}

// The page is served from an embed FS, so a traversal can only ever miss. This
// test pins that: the alternative (http.Dir) would read the real filesystem.
func TestWebStaticRejectsTraversal(t *testing.T) {
	handler := NewHandler()

	for _, path := range []string{
		"/static/../web.go",
		"/static/..%2f..%2fetc/passwd",
		"/static/",
		"/api/unknown",
	} {
		recorder := httptest.NewRecorder()
		handler.HandleWebStatic(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		require.Equal(t, http.StatusNotFound, recorder.Code, path)
		require.NotContains(t, recorder.Body.String(), "package view", path)
	}
}

// HandleRun shares its path with the list endpoint; the method must decide.
func TestRunDispatchesGetToList(t *testing.T) {
	handler, sessionID := newWebFixture(t)

	recorder := httptest.NewRecorder()
	handler.HandleRun(recorder, httptest.NewRequest(http.MethodGet, "/api/sessions", nil))

	require.Equal(t, http.StatusOK, recorder.Code)
	require.True(t, strings.Contains(recorder.Body.String(), sessionID))
}

// 缓存命中要在页面上看得见：它是"前缀有没有被复用"的唯一直接信号，
// 埋在日志里等于让人去 grep。
func TestProjectFactsReportsCacheHits(t *testing.T) {
	// 同一件事有两种字段名，读的人不该关心走的是哪一个协议。
	facts := &eval.SessionFacts{
		FlowTurns: []eval.FlowTurnFact{{
			Usage: types.TokenUsage{
				PromptTokens:          20000,
				CompletionTokens:      500,
				PromptCacheHitTokens:  3000,
				PromptCacheMissTokens: 2000,
				CacheReadInputTokens:  14000,
			},
		}},
	}

	view := projectFacts(facts)

	require.Equal(t, 20000, view.InputTokens)
	require.Equal(t, 14000, view.CacheHitTokens, "两个字段说的是同一件事，取较大值")
	require.Equal(t, 2000, view.CacheMissTokens)
	// 两路分量各自上报：前端把流里的用量按各自的字段累加后再取较大值，
	// 只有拿到分量才能与这个合并值保持一致。
	require.Equal(t, 3000, view.PromptCacheHitTokens)
	require.Equal(t, 14000, view.CacheReadInputTokens)
}

// 页面拿到的是原始数字，百分比由前端算；所以没有缓存数据时必须是 0，不是编出来的。
func TestProjectFactsWithoutCacheUsageReportsZero(t *testing.T) {
	facts := &eval.SessionFacts{FlowTurns: []eval.FlowTurnFact{{
		Usage: types.TokenUsage{PromptTokens: 1200, CompletionTokens: 30},
	}}}

	view := projectFacts(facts)

	require.Zero(t, view.CacheHitTokens)
	require.Zero(t, view.CacheMissTokens)
	require.Equal(t, 1200, view.InputTokens)
}

// A turn stops for a person in two ways: a question and an approval. Both are
// answers the page must offer, and both stop being answers once the session
// moves on.
func TestPendingRequestSurvivesUntilTheNextMove(t *testing.T) {
	events := []storage.SessionEvent{
		{EventHeader: types.EventHeader{Seq: 1, Type: "session.turn.started"}},
		{EventHeader: types.EventHeader{Seq: 2, Type: "session.agent_turn.idle"}, Payload: map[string]any{
			"call_result": map[string]any{
				"status":     "waiting_input",
				"checkpoint": map[string]any{"pending_input": map[string]any{"question": "which repo?"}},
			},
		}},
		{EventHeader: types.EventHeader{Seq: 3, Type: "session.approval.requested"}, Payload: map[string]any{
			"approval": map[string]any{"request_id": "req-1", "tool_name": "Bash"},
		}},
	}

	if got := pendingInput(events); got == nil || got["question"] != "which repo?" {
		t.Fatalf("pendingInput = %v, want the question from the checkpoint", got)
	}
	approval := pendingApproval(events)
	if approval == nil || approval["request_id"] != "req-1" {
		t.Fatalf("pendingApproval = %v, want req-1", approval)
	}

	// The field on the result wins when the session was recorded with it.
	withField := append([]storage.SessionEvent{}, events...)
	withField[1].Payload = map[string]any{
		"call_result": map[string]any{
			"status":        "waiting_input",
			"pending_input": map[string]any{"question": "from the field"},
		},
	}
	if got := pendingInput(withField); got == nil || got["question"] != "from the field" {
		t.Fatalf("pendingInput = %v, want the field value", got)
	}

	resolved := append(events, storage.SessionEvent{EventHeader: types.EventHeader{Seq: 4, Type: "session.approval.resolved"}})
	if got := pendingApproval(resolved); got != nil {
		t.Fatalf("pendingApproval after resolve = %v, want nil", got)
	}

	moved := append(events, storage.SessionEvent{EventHeader: types.EventHeader{Seq: 5, Type: "session.turn.started"}})
	if got := pendingInput(moved); got != nil {
		t.Fatalf("pendingInput after a new turn = %v, want nil", got)
	}
}

// The trace endpoint is the server's own pairing of the same events: a client that
// asked for it must get spans with parents and durations, not another event list.
func TestTraceReturnsSpansForASession(t *testing.T) {
	handler, sessionID := newWebFixture(t)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/sessions/{id}/trace", handler.HandleTrace)
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/sessions/"+sessionID+"/trace", nil))

	require.Equal(t, http.StatusOK, recorder.Code)
	var payload struct {
		SessionID string `json:"session_id"`
		Spans     []struct {
			ID       string `json:"id"`
			ParentID string `json:"parent_id"`
			Kind     string `json:"kind"`
			Status   string `json:"status"`
		} `json:"spans"`
		Totals struct {
			WallMS    int64 `json:"wall_ms"`
			ModelMS   int64 `json:"model_ms"`
			ToolMS    int64 `json:"tool_ms"`
			ToolCalls int   `json:"tool_calls"`
		} `json:"totals"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &payload))

	require.Equal(t, sessionID, payload.SessionID)
	require.NotEmpty(t, payload.Spans)

	kinds := make(map[string]bool)
	for _, span := range payload.Spans {
		kinds[span.Kind] = true
	}
	require.True(t, kinds["flow_turn"], "the trace must contain the turn it measured")
}

func TestTraceUnknownSessionIs404(t *testing.T) {
	handler, _ := newWebFixture(t)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/sessions/{id}/trace", handler.HandleTrace)
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/sessions/fs_missing/trace", nil))

	require.Equal(t, http.StatusNotFound, recorder.Code)
}

// newTurnFixture writes a session with a known number of user turns, each
// carrying the given number of model responses.
func newTurnFixture(t *testing.T, turns, responsesPerTurn int) (*Handler, string) {
	t.Helper()
	files := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(files)
	const sessionID = "fs_page_fixture"
	ctx := context.Background()

	appendEvent := func(eventType, turnID string, payload map[string]any) {
		_, err := writer.Append(ctx, sessionID, storage.LayerFlow, storage.SessionEvent{
			EventHeader: types.EventHeader{Type: eventType, FlowSessionID: sessionID, FlowTurnID: turnID},
			Payload:     payload,
		})
		require.NoError(t, err)
	}
	appendEvent(types.EventFlowSessionCreated, "", map[string]any{
		"session": types.FlowSession{ID: sessionID, FlowID: "demo", Status: types.SessionIdle},
	})
	for i := 0; i < turns; i++ {
		id := fmt.Sprintf("ft_%d", i+1)
		turn := types.FlowTurn{
			ID: id, FlowSessionID: sessionID, Origin: "user",
			Input: fmt.Sprintf("问题 %d", i+1),
		}
		appendEvent(types.EventFlowTurnStarted, id, map[string]any{"input": turn.Input, "turn": turn})
		for j := 0; j < responsesPerTurn; j++ {
			appendEvent(types.EventAgentModelResponse, id, map[string]any{
				"model": "gpt-4o", "text": strings.Repeat("过程", 8), "round": j,
			})
		}
		appendEvent(types.EventFlowTurnEnded, id, map[string]any{
			"turn": turn, "origin": "user", "reply": fmt.Sprintf("回答 %d", i+1),
		})
	}

	handler := NewRuntimeHandlerWithSessionsAndTasks(nil, writer, nil, nil)
	handler.SetFileStore(files)
	return handler, sessionID
}

type recordPagePayload struct {
	Events []eventView    `json:"events"`
	Turns  []turnPageView `json:"turns"`
	Page   struct {
		OldestFirstSeq int64 `json:"oldest_first_seq"`
		HasMoreBefore  bool  `json:"has_more_before"`
		FoldedEvents   int   `json:"folded_events"`
		SessionEvents  int   `json:"session_events"`
	} `json:"page"`
	Truncated int `json:"truncated"`
}

func getRecordPage(t *testing.T, handler *Handler, sessionID, query string) recordPagePayload {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/sessions/{id}/record", handler.HandleRecord)
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/sessions/"+sessionID+"/record"+query, nil))
	require.Equal(t, http.StatusOK, recorder.Code)

	var payload recordPagePayload
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &payload))
	return payload
}

// The opening page is the newest turns, not the oldest events: a reader who
// opens a long conversation looks at what just happened.
func TestRecordPagesByTurnAtTheTail(t *testing.T) {
	handler, sessionID := newTurnFixture(t, 3, 1)

	payload := getRecordPage(t, handler, sessionID, "?limit_turns=2")

	require.Len(t, payload.Turns, 2)
	require.Equal(t, "ft_2", payload.Turns[0].ID)
	require.Equal(t, "ft_3", payload.Turns[1].ID)
	require.True(t, payload.Page.HasMoreBefore)
	require.Equal(t, 7, len(payload.Events), "one session event plus three events per selected turn")
	require.Equal(t, 1, payload.Page.SessionEvents, "the session event belongs to no turn and must survive every page")
}

// A turn carrying more events than a page allows is folded to its question and
// answer; the process stays behind the turn endpoint.
func TestRecordFoldsALongTurn(t *testing.T) {
	handler, sessionID := newTurnFixture(t, 1, 50)

	payload := getRecordPage(t, handler, sessionID, "?limit_turns=1&max_events=10")

	require.Len(t, payload.Turns, 1)
	require.True(t, payload.Turns[0].Folded)
	require.Equal(t, 50, payload.Turns[0].FoldedEvents)
	require.Equal(t, 3, len(payload.Events), "session event plus the turn's question and answer")
	require.Equal(t, 50, payload.Truncated, "the flat truncated field keeps reporting what was left out")

	var kept []string
	for _, event := range payload.Events {
		kept = append(kept, event.Type)
	}
	require.Contains(t, kept, types.EventFlowTurnStarted)
	require.Contains(t, kept, types.EventFlowTurnEnded)
	require.NotContains(t, kept, types.EventAgentModelResponse, "the model responses are the process, not the message")
}

// Walking back uses a sequence cursor, not a turn id: a recall rewrites the
// turn list but never renumbers the events.
func TestRecordBeforeCursorWalksBack(t *testing.T) {
	handler, sessionID := newTurnFixture(t, 4, 1)

	newest := getRecordPage(t, handler, sessionID, "?limit_turns=2")
	require.Equal(t, "ft_3", newest.Turns[0].ID)
	require.True(t, newest.Page.HasMoreBefore)

	older := getRecordPage(t, handler, sessionID, fmt.Sprintf("?limit_turns=2&before=%d", newest.Page.OldestFirstSeq))
	require.Len(t, older.Turns, 2)
	require.Equal(t, "ft_1", older.Turns[0].ID)
	require.Equal(t, "ft_2", older.Turns[1].ID)
	require.False(t, older.Page.HasMoreBefore)

	require.Less(t, older.Turns[0].FirstSeq, newest.Turns[0].FirstSeq,
		"the older page must sort entirely before the newer one")
}

// Expanding a folded turn has to return everything the page left out.
func TestTurnEventsReturnsTheWholeTurn(t *testing.T) {
	handler, sessionID := newTurnFixture(t, 2, 50)

	folded := getRecordPage(t, handler, sessionID, "?limit_turns=1&max_events=10")
	require.Len(t, folded.Turns, 1)
	require.True(t, folded.Turns[0].Folded)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/sessions/{id}/turns/{turn_id}/events", handler.HandleTurnEvents)
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet,
		"/api/sessions/"+sessionID+"/turns/ft_2/events?limit=100", nil))
	require.Equal(t, http.StatusOK, recorder.Code)

	var payload struct {
		TurnID   string      `json:"turn_id"`
		RootID   string      `json:"root_id"`
		Events   []eventView `json:"events"`
		Truncate int         `json:"truncated"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &payload))
	require.Equal(t, "ft_2", payload.TurnID)
	require.Equal(t, "ft_2", payload.RootID)
	require.Equal(t, 52, len(payload.Events), "50 responses plus the question and the answer")
	require.Zero(t, payload.Truncate)
}

// An execution turn is not a message: the page counts turns by the question
// that caused them, so a dispatch turn never becomes a page of its own.
func TestTurnPageGroupsExecutionTurnsUnderTheirQuestion(t *testing.T) {
	events := []storage.SessionEvent{
		{EventHeader: types.EventHeader{Type: types.EventFlowTurnStarted, FlowSessionID: "fs_x", FlowTurnID: "ft_user"}},
		{EventHeader: types.EventHeader{Type: types.EventTeamTurnStarted, FlowSessionID: "fs_x", FlowTurnID: "ft_exec", TeamTurnID: "tt_1"}},
	}
	facts := &eval.SessionFacts{
		FlowSessionID: "fs_x",
		Events:        events,
		Graph:         eval.NewGraph(events),
		FlowTurns: []eval.FlowTurnFact{
			{FlowTurnID: "ft_user", Origin: "user", Input: "查分支"},
			{FlowTurnID: "ft_exec", Origin: "tool", CausedBy: "ft_user"},
		},
	}

	response := buildRecordPageResponse(facts, recordPageOptions{
		TurnsLimit: 1, MaxEvents: defaultTurnEvents, MaxBytes: defaultTurnBytes,
	}, false)
	turns := response["turns"].([]turnPageView)
	require.Len(t, turns, 1)
	require.Equal(t, "ft_user", turns[0].ID, "the page counts the question, not the execution turn it started")
	require.True(t, turns[0].UserTurn)
	require.Equal(t, 2, len(response["events"].([]eventView)))
}

func TestRecordRejectsBadTurnPaging(t *testing.T) {
	handler, sessionID := newTurnFixture(t, 1, 1)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/sessions/{id}/record", handler.HandleRecord)
	for _, query := range []string{"?limit_turns=-1", "?before=-2", "?max_events=0", "?max_bytes=abc"} {
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/sessions/"+sessionID+"/record"+query, nil))
		require.Equal(t, http.StatusBadRequest, recorder.Code, query)
	}
}
