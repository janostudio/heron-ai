package view

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
)

// oldFormatSession writes an old-format session (no v2 marker, no .idx, the
// checkpoint messages inline) straight into the store: exactly what a session
// written before the blob layout looks like on disk.
func oldFormatSession(t *testing.T) (*Handler, string, string) {
	t.Helper()
	root := t.TempDir()
	store := storage.NewFileStore(root)
	const sessionID = "fs_old_golden"
	at := "2026-01-02T03:04:05Z"
	events := []string{
		`{"seq":1,"event_id":"fs_old_golden-1","type":"session.created","created_at":"` + at + `","payload":{"session":{"id":"fs_old_golden","flow_id":"demo","status":"idle","title":"旧格式会话"}}}`,
		`{"seq":2,"event_id":"fs_old_golden-2","type":"session.turn.started","created_at":"` + at + `","flow_turn_id":"ft_1","payload":{"input":"旧问题","turn":{"id":"ft_1","flow_session_id":"fs_old_golden","origin":"user","input":"旧问题"}}}`,
		`{"seq":3,"event_id":"fs_old_golden-3","type":"session.agent.model_response","created_at":"` + at + `","flow_turn_id":"ft_1","payload":{"model":"gpt-4o","reply":"旧回答","round":0}}`,
		`{"seq":4,"event_id":"fs_old_golden-4","type":"session.agent_turn.completed","created_at":"` + at + `","flow_turn_id":"ft_1","call_turn_id":"tt_1:worker","payload":{"call_result":{"status":"completed","reply":"旧回答","checkpoint":{"id":"ck_old","status":"waiting_input","pending_input":{"question":"旧问题"},"messages":[{"role":"user","content":"内联消息"},{"role":"assistant","content":"旧回答"}]},"records":[{"name":"r1"}]}}}`,
		`{"seq":5,"event_id":"fs_old_golden-5","type":"session.turn.ended","created_at":"` + at + `","flow_turn_id":"ft_1","payload":{"turn":{"id":"ft_1","flow_session_id":"fs_old_golden","origin":"user","input":"旧问题"},"origin":"user","reply":"旧回答","awaiting":"user"}}`,
	}
	body := ""
	for _, line := range events {
		body += line + "\n"
	}
	path := filepath.Join(root, ".agents", "data", "sessions", sessionID, "flow.jsonl")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(body), 0o644))

	handler := NewRuntimeHandlerWithSessionsAndTasks(nil, storage.NewJSONLSessionWriter(store), nil, nil)
	handler.SetFileStore(store)
	return handler, sessionID, root
}

func dirSnapshot(t *testing.T, root, sessionID string) map[string]string {
	t.Helper()
	dir := filepath.Join(root, ".agents", "data", "sessions", sessionID)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	out := map[string]string{}
	for _, entry := range entries {
		info, err := entry.Info()
		require.NoError(t, err)
		out[entry.Name()] = itoa(info.Size()) + ":" + itoa(info.ModTime().UnixNano())
	}
	return out
}

func itoa(v int64) string {
	return time.Unix(0, 0).Add(time.Duration(v)).Format("150405.000000000") + "|" + formatInt(v)
}

func formatInt(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var digits []byte
	for v > 0 {
		digits = append([]byte{byte('0' + v%10)}, digits...)
		v /= 10
	}
	if neg {
		return "-" + string(digits)
	}
	return string(digits)
}

func compareGolden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		require.NoError(t, os.MkdirAll("testdata", 0o755))
		var pretty map[string]any
		require.NoError(t, json.Unmarshal(got, &pretty))
		encoded, err := json.MarshalIndent(pretty, "", "  ")
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path, append(encoded, '\n'), 0o644))
		return
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err, "golden %s is missing", name)
	require.JSONEq(t, string(want), string(got), "the old-format response drifted from its golden")
}

// An old-format session (inline checkpoint messages, no v2 marker, no byte
// offset index) answers the four read endpoints exactly as before the blob
// layout existed, and the session directory is never rewritten.
func TestOldFormatSessionGoldenResponses(t *testing.T) {
	handler, sessionID, root := oldFormatSession(t)
	before := dirSnapshot(t, root, sessionID)
	require.Equal(t, []string{"flow.jsonl"}, goldenSortedKeys(before), "an old session carries only its plain log")

	call := func(handle func(http.ResponseWriter, *http.Request), method, url string, setPath map[string]string) []byte {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(method, url, nil)
		for key, value := range setPath {
			request.SetPathValue(key, value)
		}
		handle(recorder, request)
		require.Equal(t, http.StatusOK, recorder.Code, url)
		return recorder.Body.Bytes()
	}

	record := call(handler.HandleRecord, http.MethodGet, "/api/sessions/"+sessionID+"/record?limit_turns=10", map[string]string{"id": sessionID})
	compareGolden(t, "old_record_limit_turns_10.json", record)

	head := call(handler.HandleSessionHead, http.MethodGet, "/api/sessions/"+sessionID+"/head", map[string]string{"id": sessionID})
	compareGolden(t, "old_head.json", head)

	turnEvents := call(handler.HandleTurnEvents, http.MethodGet, "/api/sessions/"+sessionID+"/turns/ft_1/events?limit=100",
		map[string]string{"id": sessionID, "turn_id": "ft_1"})
	compareGolden(t, "old_turn_events.json", turnEvents)

	nodes := call(handler.HandleSessionNodes, http.MethodGet, "/api/sessions/"+sessionID+"/nodes", map[string]string{"id": sessionID})
	compareGolden(t, "old_nodes.json", nodes)

	// The summary projection omits the checkpoint messages by name (an old
	// session has them inline; a new one has a blob reference). The full
	// payload read of the same old session still returns the inline body.
	require.Contains(t, string(turnEvents), "call_result.checkpoint.messages")
	require.NotContains(t, string(turnEvents), "内联消息")
	fullTurn := call(handler.HandleTurnEvents, http.MethodGet,
		"/api/sessions/"+sessionID+"/turns/ft_1/events?limit=100&fields=full",
		map[string]string{"id": sessionID, "turn_id": "ft_1"})
	require.Contains(t, string(fullTurn), "内联消息")
	require.Contains(t, string(fullTurn), "\"messages\"")

	after := dirSnapshot(t, root, sessionID)
	require.Equal(t, before, after, "reading an old session must not rewrite its directory")
}

func goldenSortedKeys(values map[string]string) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
