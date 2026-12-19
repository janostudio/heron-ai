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
	} {
		recorder := httptest.NewRecorder()
		tc.call(recorder, tc.request)
		require.Equal(t, http.StatusServiceUnavailable, recorder.Code, tc.name)
	}
}

func TestWriteKnowledgeErrorMapsBusyToConflict(t *testing.T) {
	recorder := httptest.NewRecorder()
	writeKnowledgeError(recorder, knowledge.ErrDigestBusy)
	require.Equal(t, http.StatusConflict, recorder.Code)
}
