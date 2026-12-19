package view

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/sessionlist"
	"github.com/heron-ai/heron-engine/internal/storage"
)

func TestHandleSessionSearchAndReindex(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	require.NoError(t, files.Write(".agents/data/sessions/fs_alpha/flow.jsonl", []byte(
		`{"seq":1,"type":"session.created","created_at":"2026-12-01T10:00:00Z","payload":{"session":{"id":"fs_alpha","flow_id":"default","status":"idle","updated_at":"2026-12-01T10:00:00Z"}}}`+"\n"+
			`{"seq":2,"type":"session.turn.started","created_at":"2026-12-01T10:00:01Z","payload":{"input":"check cargo deploy"}}`+"\n",
	)))
	handler := &Handler{files: files}

	rec := httptest.NewRecorder()
	handler.HandleSessionSearch(rec, httptest.NewRequest(http.MethodGet, "/api/sessions/search?q=cargo", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	var result sessionlist.SearchResult
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &result))
	require.Len(t, result.Hits, 1)
	require.Equal(t, "fs_alpha", result.Hits[0].SessionID)
	require.Equal(t, int64(2), result.Hits[0].Seq)

	bad := httptest.NewRecorder()
	handler.HandleSessionSearch(bad, httptest.NewRequest(http.MethodGet, "/api/sessions/search", nil))
	require.Equal(t, http.StatusBadRequest, bad.Code)

	reindex := httptest.NewRecorder()
	handler.HandleSessionReindex(reindex, httptest.NewRequest(http.MethodPost, "/api/sessions/reindex", nil))
	require.Equal(t, http.StatusOK, reindex.Code)
	var stats sessionlist.IndexStats
	require.NoError(t, json.Unmarshal(reindex.Body.Bytes(), &stats))
	require.True(t, stats.Rebuilt)
	require.Equal(t, 1, stats.Sessions)
	require.Equal(t, 2, stats.Events)
}

func TestHandleSessionIndexEndpointsWithoutStore(t *testing.T) {
	handler := &Handler{}
	rec := httptest.NewRecorder()
	handler.HandleSessionSearch(rec, httptest.NewRequest(http.MethodGet, "/api/sessions/search?q=x", nil))
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	rec = httptest.NewRecorder()
	handler.HandleSessionReindex(rec, httptest.NewRequest(http.MethodPost, "/api/sessions/reindex", nil))
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
}
