package view

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestHandler_HandleStatus(t *testing.T) {
	h := NewHandler()
	req := httptest.NewRequest("GET", "/status", nil)
	rec := httptest.NewRecorder()

	h.HandleStatus(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rec.Code)
	}
}

func TestHandler_HandleRun(t *testing.T) {
	h := NewHandler()
	body := `{"message":"hello"}`
	req := httptest.NewRequest("POST", "/run", strings.NewReader(body))
	rec := httptest.NewRecorder()

	h.HandleRun(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rec.Code)
	}
}

func TestSSEWriter_WriteEvent(t *testing.T) {
	rec := httptest.NewRecorder()
	writer, err := NewSSEWriter(rec)
	if err != nil {
		t.Fatalf("NewSSEWriter: %v", err)
	}

	err = writer.WriteChunk("hello")
	if err != nil {
		t.Fatalf("WriteChunk: %v", err)
	}

	body := rec.Body.String()
	if body == "" {
		t.Error("expected non-empty body")
	}
}

type handlerFlowRuntime struct {
	started bool
	handled bool
}

func (r *handlerFlowRuntime) Start(_ context.Context, req types.StartFlowRequest) (types.FlowTurnResult, error) {
	r.started = true
	return types.FlowTurnResult{
		Session: types.FlowSession{ID: "fs-1", FlowID: req.FlowID},
		Turn:    types.FlowTurn{Input: req.Input},
	}, nil
}

func (r *handlerFlowRuntime) HandleInput(_ context.Context, sessionID, input string) (types.FlowTurnResult, error) {
	r.handled = true
	return types.FlowTurnResult{
		Session: types.FlowSession{ID: sessionID},
		Turn:    types.FlowTurn{Input: input},
	}, nil
}

func (r *handlerFlowRuntime) Resume(context.Context, string, string) (types.FlowTurnResult, error) {
	return types.FlowTurnResult{}, nil
}
func (r *handlerFlowRuntime) Cancel(context.Context, string) error { return nil }
func (r *handlerFlowRuntime) Status(context.Context, string) (types.FlowSession, error) {
	return types.FlowSession{}, nil
}

func TestHandler_HandleRunRefusesContinuation(t *testing.T) {
	runtime := &handlerFlowRuntime{}
	handler := NewRuntimeHandler(runtime)
	req := httptest.NewRequest(http.MethodPost, "/api/sessions", strings.NewReader(`{"flow_session_id":"fs-1","message":"continue"}`))
	rec := httptest.NewRecorder()

	handler.HandleRun(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
	if runtime.handled || runtime.started {
		t.Fatalf("a refused request must not reach the runtime, started=%v handled=%v", runtime.started, runtime.handled)
	}
}

func TestHandler_HandleTurn(t *testing.T) {
	runtime := &handlerFlowRuntime{}
	handler := NewRuntimeHandler(runtime)
	req := httptest.NewRequest(http.MethodPost, "/api/sessions/fs-1/turns?wait=1", strings.NewReader(`{"input":"next"}`))
	req.SetPathValue("id", "fs-1")
	rec := httptest.NewRecorder()

	handler.HandleTurns(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var result types.FlowTurnResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if result.Turn.Input != "next" || !runtime.handled {
		t.Fatalf("unexpected result %#v, handled=%v", result, runtime.handled)
	}
}

type richHandlerFlowRuntime struct {
	handlerFlowRuntime
	blocks []types.ContextBlock
}

func (r *richHandlerFlowRuntime) Start(context.Context, types.StartFlowRequest) (types.FlowTurnResult, error) {
	return types.FlowTurnResult{}, nil
}

func (r *richHandlerFlowRuntime) HandleInputWithContext(_ context.Context, _ string, input string, blocks []types.ContextBlock) (types.FlowTurnResult, error) {
	r.blocks = blocks
	return types.FlowTurnResult{Session: types.FlowSession{ID: "fs-rich"}, Turn: types.FlowTurn{Input: input}}, nil
}

func (r *richHandlerFlowRuntime) ResumeWithContext(context.Context, string, string, []types.ContextBlock) (types.FlowTurnResult, error) {
	return types.FlowTurnResult{}, nil
}

func TestHandler_HandleTurnPassesMultimediaContent(t *testing.T) {
	runtime := &richHandlerFlowRuntime{}
	handler := NewRuntimeHandler(runtime)
	body := `{"content":[{"type":"text","text":"分析图片"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"cG5n"}}]}`
	req := httptest.NewRequest(http.MethodPost, "/api/sessions/fs-rich/turns?wait=1", strings.NewReader(body))
	req.SetPathValue("id", "fs-rich")
	rec := httptest.NewRecorder()

	handler.HandleTurns(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Len(t, runtime.blocks, 1)
	require.Equal(t, "分析图片", runtime.blocks[0].Text)
	require.Len(t, runtime.blocks[0].Parts, 1)
	require.Equal(t, "image", runtime.blocks[0].Parts[0].Type)
}

func TestHandler_HandleStreamReplaysFromLastEventID(t *testing.T) {
	fileStore := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(fileStore)
	for _, eventType := range []string{"one", "two", types.EventFlowTurnEnded} {
		if _, err := writer.Append(context.Background(), "fs-1", storage.LayerFlow, storage.SessionEvent{EventHeader: types.EventHeader{Type: eventType}}); err != nil {
			t.Fatal(err)
		}
	}
	handler := NewRuntimeHandlerWithSessions(&handlerFlowRuntime{}, writer)
	req := httptest.NewRequest(http.MethodGet, "/api/sessions/fs-1/stream", nil)
	req.SetPathValue("id", "fs-1")
	req.Header.Set("Last-Event-ID", "1")
	rec := httptest.NewRecorder()

	handler.HandleStream(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, `"type":"one"`) || !strings.Contains(body, `"type":"two"`) || !strings.Contains(body, `"type":"session.turn.ended"`) {
		t.Fatalf("unexpected SSE replay: %s", body)
	}
	if !strings.Contains(body, "id: 2") || !strings.Contains(body, "id: 3") {
		t.Fatalf("missing event ids: %s", body)
	}
}

func TestHandler_HandleRecoveryStatus(t *testing.T) {
	runtime := &recoveryHandlerRuntime{}
	handler := NewRuntimeHandler(runtime)
	req := httptest.NewRequest(http.MethodGet, "/api/sessions/fs-1/recovery", nil)
	req.SetPathValue("id", "fs-1")
	rec := httptest.NewRecorder()

	handler.HandleRecoveryStatus(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var status types.RecoveryStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatalf("decode recovery status: %v", err)
	}
	if status.Session.ID != "fs-1" || len(status.Interrupted) != 1 {
		t.Fatalf("unexpected recovery status: %#v", status)
	}
}

func TestHandler_HandleTaskStatusAndCancel(t *testing.T) {
	tasks := &testTaskStore{
		task: types.ToolTask{ID: "task-1", Status: types.ToolTaskRunning, Progress: 0.25},
	}
	handler := NewRuntimeHandlerWithSessionsAndTasks(
		&handlerFlowRuntime{},
		nil,
		tasks,
		tasks,
	)

	statusReq := httptest.NewRequest(http.MethodGet, "/api/tool-tasks/task-1", nil)
	statusReq.SetPathValue("task_id", "task-1")
	statusRec := httptest.NewRecorder()
	handler.HandleTaskStatus(statusRec, statusReq)
	require.Equal(t, http.StatusOK, statusRec.Code)
	require.Contains(t, statusRec.Body.String(), `"task-1"`)

	cancelReq := httptest.NewRequest(http.MethodPost, "/api/tool-tasks/task-1/cancel", nil)
	cancelReq.SetPathValue("task_id", "task-1")
	cancelRec := httptest.NewRecorder()
	handler.HandleTaskCancel(cancelRec, cancelReq)
	require.Equal(t, http.StatusOK, cancelRec.Code)
	require.Equal(t, types.ToolTaskCancelled, tasks.task.Status)
}

type approvalHandlerRuntime struct {
	approved bool
	// delay stands in for a turn that keeps running after the decision; done is
	// closed when it returns, so a test can wait for the background work.
	delay time.Duration
	done  chan struct{}
}

func (r *approvalHandlerRuntime) Start(context.Context, types.StartFlowRequest) (types.FlowTurnResult, error) {
	return types.FlowTurnResult{}, nil
}
func (r *approvalHandlerRuntime) HandleInput(context.Context, string, string) (types.FlowTurnResult, error) {
	return types.FlowTurnResult{}, nil
}
func (r *approvalHandlerRuntime) Resume(context.Context, string, string) (types.FlowTurnResult, error) {
	return types.FlowTurnResult{}, nil
}
func (r *approvalHandlerRuntime) Cancel(context.Context, string) error { return nil }
func (r *approvalHandlerRuntime) Status(context.Context, string) (types.FlowSession, error) {
	return types.FlowSession{}, nil
}
func (r *approvalHandlerRuntime) ResumeApproval(
	ctx context.Context, sessionID, approvalID string, approved bool, reason string,
) (types.FlowTurnResult, error) {
	r.approved = approved
	if r.done != nil {
		defer close(r.done)
	}
	if r.delay > 0 {
		select {
		case <-time.After(r.delay):
		case <-ctx.Done():
		}
	}
	return types.FlowTurnResult{
		Session: types.FlowSession{ID: sessionID, Status: types.SessionCompleted},
		Reply:   approvalID + ":" + reason,
	}, nil
}

func TestHandler_HandleApprovalResumesFlow(t *testing.T) {
	runtime := &approvalHandlerRuntime{}
	handler := NewRuntimeHandler(runtime)
	req := sessionRequest(
		http.MethodPost,
		"fs-approval",
		"approvals",
		`{"approval_id":"approval-1","approved":true,"reason":"approved"}`,
	)
	rec := httptest.NewRecorder()

	handler.HandleApproval(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.True(t, runtime.approved)
	require.Contains(t, rec.Body.String(), `"fs-approval"`)
}

// A decision is an instruction, not a result: the turn it resumes can run for
// minutes, so the web channel is answered at once and follows the turn on the
// event stream. Holding the request open is what made the page say "approved"
// only after the work was done.
func TestHandler_HandleApprovalAcknowledgesImmediatelyForWeb(t *testing.T) {
	runtime := &approvalHandlerRuntime{delay: 300 * time.Millisecond, done: make(chan struct{})}
	handler := NewRuntimeHandler(runtime)
	req := sessionRequest(
		http.MethodPost,
		"fs-web",
		"approvals",
		`{"request_id":"approval-1","approved":true,"channel":"web"}`,
	)
	rec := httptest.NewRecorder()

	started := time.Now()
	handler.HandleApproval(rec, req)
	elapsed := time.Since(started)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), `"accepted":true`)
	require.Less(t, elapsed, runtime.delay/2,
		"the acknowledgement must not wait for the resumed turn")

	<-runtime.done
	require.True(t, runtime.approved, "the turn still runs in the background")
}

// The session comes from the path: a body that names a different one does not
// move the decision to that session.
func TestHandler_HandleApprovalUsesSessionFromPath(t *testing.T) {
	runtime := &approvalHandlerRuntime{}
	handler := NewRuntimeHandler(runtime)
	req := sessionRequest(
		http.MethodPost,
		"fs-path",
		"approvals",
		`{"request_id":"approval-1","session_id":"fs-body","approved":false}`,
	)
	rec := httptest.NewRecorder()

	handler.HandleApproval(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), `"fs-path"`)
}

func TestHandler_HandleApprovalRequiresASession(t *testing.T) {
	handler := NewRuntimeHandler(&approvalHandlerRuntime{})
	req := sessionRequest(
		http.MethodPost,
		"",
		"approvals",
		`{"request_id":"approval-1","approved":true}`,
	)
	rec := httptest.NewRecorder()

	handler.HandleApproval(rec, req)

	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "session id is required")
}

func TestHandler_HandleTaskStreamSendsInitialAndFinalState(t *testing.T) {
	tasks := &testTaskSubscriber{
		task: types.ToolTask{ID: "task-stream", Status: types.ToolTaskCompleted, Progress: 1},
	}
	handler := NewRuntimeHandlerWithSessionsAndTasks(nil, nil, tasks, tasks)
	req := httptest.NewRequest(http.MethodGet, "/api/tool-tasks/task-stream/stream", nil)
	req.SetPathValue("task_id", "task-stream")
	rec := httptest.NewRecorder()

	handler.HandleTaskStream(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), "event: task")
	require.Contains(t, rec.Body.String(), `"task-stream"`)
}

// An idle task stream can sit in one state for minutes — a slow command, a tool
// waiting on a human. Without a heartbeat an intermediary closes the connection
// before the terminal state arrives, and the caller that subscribed for it never
// sees the answer.
func TestHandler_HandleTaskStreamEmitsHeartbeatWhileIdle(t *testing.T) {
	tasks := &idleTaskSubscriber{testTaskSubscriber{
		task: types.ToolTask{ID: "task-idle", Status: types.ToolTaskRunning},
	}}
	handler := NewRuntimeHandlerWithSessionsAndTasks(nil, nil, tasks, tasks)
	handler.streamHeartbeat = 20 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodGet, "/api/tool-tasks/task-idle/stream", nil).WithContext(ctx)
	req.SetPathValue("task_id", "task-idle")
	recorder := newSyncRecorder()

	done := make(chan struct{})
	go func() {
		handler.HandleTaskStream(recorder, req)
		close(done)
	}()

	deadline := time.After(3 * time.Second)
	for !strings.Contains(recorder.String(), ": ping") {
		select {
		case <-deadline:
			t.Fatal("no heartbeat frame on an idle task stream")
		case <-time.After(5 * time.Millisecond):
		}
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the task stream did not stop after the client went away")
	}
}

// idleTaskSubscriber never delivers a task: the stream stays open and silent,
// which is exactly the case a heartbeat exists for.
type idleTaskSubscriber struct{ testTaskSubscriber }

func (s *idleTaskSubscriber) Subscribe(ctx context.Context, _ string) (<-chan types.ToolTask, error) {
	ch := make(chan types.ToolTask)
	go func() {
		<-ctx.Done()
		close(ch)
	}()
	return ch, nil
}

type testTaskStore struct {
	task types.ToolTask
}

func (s *testTaskStore) Save(_ context.Context, task types.ToolTask) error {
	s.task = task
	return nil
}
func (s *testTaskStore) Load(_ context.Context, id string) (*types.ToolTask, error) {
	if id != s.task.ID {
		return nil, errors.New("not found")
	}
	task := s.task
	return &task, nil
}
func (s *testTaskStore) List(context.Context) ([]types.ToolTask, error) {
	return []types.ToolTask{s.task}, nil
}
func (s *testTaskStore) Delete(context.Context, string) error { return nil }
func (s *testTaskStore) Cancel(_ context.Context, id string) error {
	if id == s.task.ID {
		s.task.Status = types.ToolTaskCancelled
	}
	return nil
}

type testTaskSubscriber struct {
	task types.ToolTask
}

func (s *testTaskSubscriber) Save(context.Context, types.ToolTask) error { return nil }
func (s *testTaskSubscriber) Load(context.Context, string) (*types.ToolTask, error) {
	task := s.task
	return &task, nil
}
func (s *testTaskSubscriber) List(context.Context) ([]types.ToolTask, error) {
	return []types.ToolTask{s.task}, nil
}
func (s *testTaskSubscriber) Delete(context.Context, string) error { return nil }
func (s *testTaskSubscriber) Subscribe(ctx context.Context, _ string) (<-chan types.ToolTask, error) {
	ch := make(chan types.ToolTask, 1)
	ch <- s.task
	close(ch)
	return ch, nil
}
func (s *testTaskSubscriber) Cancel(context.Context, string) error { return nil }

type recoveryHandlerRuntime struct{ handlerFlowRuntime }

func (r *recoveryHandlerRuntime) RecoveryStatus(context.Context, string) (types.RecoveryStatus, error) {
	return types.RecoveryStatus{
		Session: types.FlowSession{ID: "fs-1", Status: types.SessionInterrupted},
		Interrupted: []types.InterruptedExecution{{
			Kind:        "call_turn",
			CallTurnID:  "mt-1",
			SafeToRetry: false,
		}},
	}, nil
}

func (r *recoveryHandlerRuntime) Recover(context.Context, string, types.RecoveryRequest) (types.FlowTurnResult, error) {
	return types.FlowTurnResult{Session: types.FlowSession{ID: "fs-1"}}, nil
}

// asyncHandlerRuntime is a FlowRuntime that also accepts input asynchronously,
// the way the real runtime does.
type asyncHandlerRuntime struct {
	handlerFlowRuntime
	submitted []string
}

func (r *asyncHandlerRuntime) SubmitInput(
	_ context.Context, sessionID, input string, _ []types.ContextBlock,
) (types.FlowTurnResult, error) {
	r.submitted = append(r.submitted, input)
	return types.FlowTurnResult{
		Session: types.FlowSession{ID: sessionID, Status: types.SessionIdle},
		Queued:  true,
	}, nil
}

// The acceptance has to come back before the turn runs: that is the whole point
// of the endpoint. A 200 with a result body would mean the caller waited.
func TestHandler_HandleSubmitInputAcceptsWith202(t *testing.T) {
	runtime := &asyncHandlerRuntime{}
	handler := NewRuntimeHandler(runtime)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/sessions/{id}/turns", handler.HandleTurns)

	request := httptest.NewRequest(
		http.MethodPost, "/api/sessions/fs-1/turns", strings.NewReader(`{"input":"hi"}`),
	)
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusAccepted, recorder.Code)
	require.Equal(t, []string{"hi"}, runtime.submitted)

	var body map[string]any
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
	require.Equal(t, "accepted", body["status"])
	require.Equal(t, "fs-1", body["session_id"])
	require.Equal(t, true, body["queued"])
}

func TestHandler_HandleSubmitInputRejectsEmptyInput(t *testing.T) {
	runtime := &asyncHandlerRuntime{}
	handler := NewRuntimeHandler(runtime)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/sessions/{id}/turns", handler.HandleTurns)

	request := httptest.NewRequest(http.MethodPost, "/api/sessions/fs-1/turns", strings.NewReader(`{}`))
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusBadRequest, recorder.Code)
	require.Empty(t, runtime.submitted)
}

// A runtime without the capability must say so rather than silently falling
// back to the synchronous path: the caller is waiting for an acceptance.
func TestHandler_HandleSubmitInputNotImplementedWithoutCapability(t *testing.T) {
	handler := NewRuntimeHandler(&handlerFlowRuntime{})
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/sessions/{id}/turns", handler.HandleTurns)

	request := httptest.NewRequest(
		http.MethodPost, "/api/sessions/fs-1/turns", strings.NewReader(`{"input":"hi"}`),
	)
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusNotImplemented, recorder.Code)
}
