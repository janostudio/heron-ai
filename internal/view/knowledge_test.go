package view

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/knowledge"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

type viewKnowledgeModel struct{}

func (m *viewKnowledgeModel) Chat(context.Context, []types.Message, []types.JSONSchema, types.ModelConfig) (*types.ChatResponse, error) {
	return &types.ChatResponse{Text: "noop"}, nil
}

func (m *viewKnowledgeModel) ChatStream(context.Context, []types.Message, []types.JSONSchema, types.ModelConfig) (<-chan types.ChatChunk, error) {
	return nil, nil
}

func newKnowledgeHandler(t *testing.T) *Handler {
	t.Helper()
	files := storage.NewFileStore(t.TempDir())
	service := knowledge.NewDigestService(knowledge.DigestOptions{
		Files:    files,
		Provider: &viewKnowledgeModel{},
	})
	return &Handler{knowledge: service}
}

func TestHandleKnowledgeLearnReturnsReport(t *testing.T) {
	handler := newKnowledgeHandler(t)
	request := httptest.NewRequest(http.MethodPost, "/api/knowledge/learn", strings.NewReader("{}"))
	recorder := httptest.NewRecorder()

	handler.HandleKnowledgeLearn(recorder, request)

	require.Equal(t, http.StatusOK, recorder.Code)
	var report knowledge.LearnResult
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &report))
	require.Empty(t, report.Sessions)
	require.Equal(t, 0, report.Learned)
}

func TestHandleKnowledgeLearnRejectsBadSessionID(t *testing.T) {
	handler := newKnowledgeHandler(t)
	request := httptest.NewRequest(http.MethodPost, "/api/knowledge/learn", strings.NewReader(`{"session_id":"../escape"}`))
	recorder := httptest.NewRecorder()

	handler.HandleKnowledgeLearn(recorder, request)

	require.Equal(t, http.StatusBadRequest, recorder.Code)
}

func TestHandleKnowledgeGCAnswersReport(t *testing.T) {
	handler := newKnowledgeHandler(t)
	request := httptest.NewRequest(http.MethodPost, "/api/knowledge/gc", nil)
	recorder := httptest.NewRecorder()

	handler.HandleKnowledgeGC(recorder, request)

	require.Equal(t, http.StatusOK, recorder.Code)
	var report knowledge.GCResult
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &report))
	require.Equal(t, 0, report.Count)
}

func TestHandleKnowledgeEndpointsWithoutService(t *testing.T) {
	handler := &Handler{}
	for _, tc := range []struct {
		name    string
		request *http.Request
		call    func(http.ResponseWriter, *http.Request)
	}{
		{"learn", httptest.NewRequest(http.MethodPost, "/api/knowledge/learn", nil), handler.HandleKnowledgeLearn},
		{"gc", httptest.NewRequest(http.MethodPost, "/api/knowledge/gc", nil), handler.HandleKnowledgeGC},
		{"list", httptest.NewRequest(http.MethodGet, "/api/knowledge", nil), handler.HandleKnowledgeList},
		{"curate", httptest.NewRequest(http.MethodPost, "/api/knowledge/curate", nil), handler.HandleKnowledgeCurate},
	} {
		recorder := httptest.NewRecorder()
		tc.call(recorder, tc.request)
		require.Equal(t, http.StatusServiceUnavailable, recorder.Code, tc.name)
	}
}

func TestHandleKnowledgeListReturnsMetadata(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	require.NoError(t, files.Write(".agents/knowledge/entry-a.md", []byte(
		"---\nid: entry-a\nkind: rule\ntitle: Entry A\nsummary: when a\nstatus: active\nkeys: [alpha]\nscope:\n  type: flow\n---\n\nbody\n",
	)))
	service := knowledge.NewDigestService(knowledge.DigestOptions{Files: files, Provider: &viewKnowledgeModel{}})
	handler := &Handler{knowledge: service}

	request := httptest.NewRequest(http.MethodGet, "/api/knowledge?q=alpha&kind=rule&limit=10", nil)
	recorder := httptest.NewRecorder()
	handler.HandleKnowledgeList(recorder, request)

	require.Equal(t, http.StatusOK, recorder.Code)
	var report knowledge.ListResult
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &report))
	require.Equal(t, 1, report.Total)
	require.Equal(t, "entry-a", report.Entries[0].ID)

	bad := httptest.NewRequest(http.MethodGet, "/api/knowledge?status=bogus", nil)
	badRecorder := httptest.NewRecorder()
	handler.HandleKnowledgeList(badRecorder, bad)
	require.Equal(t, http.StatusBadRequest, badRecorder.Code)
}

func TestHandleKnowledgeCurateReturnsPlan(t *testing.T) {
	handler := newKnowledgeHandler(t)
	request := httptest.NewRequest(http.MethodPost, "/api/knowledge/curate", strings.NewReader("{}"))
	recorder := httptest.NewRecorder()

	handler.HandleKnowledgeCurate(recorder, request)

	require.Equal(t, http.StatusOK, recorder.Code)
	var report knowledge.CurateResult
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &report))
	require.True(t, report.DryRun)
	require.Empty(t, report.Operations)
}

func TestWriteKnowledgeErrorMapsBusyToConflict(t *testing.T) {
	recorder := httptest.NewRecorder()
	writeKnowledgeError(recorder, knowledge.ErrDigestBusy)
	require.Equal(t, http.StatusConflict, recorder.Code)
}

func TestHandleKnowledgeWikiEndpoints(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	require.NoError(t, files.Write(".agents/knowledge/guide/a.md", []byte(
		"---\nid: a\nkind: fact\ntopic: guide\ntitle: Page A\nsummary: page a\nstatus: active\ntags: [shared]\nscope:\n  type: flow\n---\n\n# A\n\n![[b]]\n\nSee [[b]].\n",
	)))
	require.NoError(t, files.Write(".agents/knowledge/guide/b.md", []byte(
		"---\nid: b\nkind: fact\ntopic: guide\ntitle: Page B\nsummary: page b\nstatus: active\ntags: [shared]\nscope:\n  type: flow\n---\n\n# B\n\nbody b\n",
	)))
	service := knowledge.NewDigestService(knowledge.DigestOptions{Files: files, Provider: &viewKnowledgeModel{}})
	handler := &Handler{knowledge: service}

	readReq := httptest.NewRequest(http.MethodGet, "/api/knowledge/pages/a", nil)
	readReq.SetPathValue("id", "a")
	readRec := httptest.NewRecorder()
	handler.HandleKnowledgeRead(readRec, readReq)
	require.Equal(t, http.StatusOK, readRec.Code)
	var read knowledge.PageReadResult
	require.NoError(t, json.Unmarshal(readRec.Body.Bytes(), &read))
	require.Contains(t, read.Body, "body b")
	require.NotEmpty(t, read.Links)

	missingReq := httptest.NewRequest(http.MethodGet, "/api/knowledge/pages/missing", nil)
	missingReq.SetPathValue("id", "missing")
	missingRec := httptest.NewRecorder()
	handler.HandleKnowledgeRead(missingRec, missingReq)
	require.Equal(t, http.StatusNotFound, missingRec.Code)

	linksReq := httptest.NewRequest(http.MethodGet, "/api/knowledge/pages/b/links", nil)
	linksReq.SetPathValue("id", "b")
	linksRec := httptest.NewRecorder()
	handler.HandleKnowledgePageLinks(linksRec, linksReq)
	require.Equal(t, http.StatusOK, linksRec.Code)
	var links knowledge.PageLinksResult
	require.NoError(t, json.Unmarshal(linksRec.Body.Bytes(), &links))
	require.NotEmpty(t, links.Backlinks)

	graphRec := httptest.NewRecorder()
	handler.HandleKnowledgeGraph(graphRec, httptest.NewRequest(http.MethodGet, "/api/knowledge/graph?topic=guide", nil))
	require.Equal(t, http.StatusOK, graphRec.Code)
	var graph knowledge.GraphResult
	require.NoError(t, json.Unmarshal(graphRec.Body.Bytes(), &graph))
	require.Equal(t, 2, graph.Total)
	require.NotEmpty(t, graph.Edges)

	tagsRec := httptest.NewRecorder()
	handler.HandleKnowledgeTags(tagsRec, httptest.NewRequest(http.MethodGet, "/api/knowledge/tags", nil))
	require.Equal(t, http.StatusOK, tagsRec.Code)
	var tags knowledge.TagsResult
	require.NoError(t, json.Unmarshal(tagsRec.Body.Bytes(), &tags))
	require.Len(t, tags.Tags, 1)
	require.Equal(t, "shared", tags.Tags[0].Tag)

	tagListRec := httptest.NewRecorder()
	handler.HandleKnowledgeList(tagListRec, httptest.NewRequest(http.MethodGet, "/api/knowledge?tag=shared", nil))
	require.Equal(t, http.StatusOK, tagListRec.Code)
	var list knowledge.ListResult
	require.NoError(t, json.Unmarshal(tagListRec.Body.Bytes(), &list))
	require.Equal(t, 2, list.Total)
}
