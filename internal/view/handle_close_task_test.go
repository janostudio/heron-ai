package view

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/heron-ai/heron-engine/pkg/types"
)

type closeTaskRuntime struct {
	*mockRuntime
	gotSpec    types.TaskCatalogSpec
	gotKey     string
	closeCalls int
	result     types.TaskInfo
}

func (r *closeTaskRuntime) CloseTask(_ context.Context, spec types.TaskCatalogSpec, taskKey string) (types.TaskInfo, error) {
	r.closeCalls++
	r.gotSpec = spec
	r.gotKey = taskKey
	return r.result, nil
}

func closeTaskRequest(sessionID, taskKey string) *http.Request {
	request := httptest.NewRequest(http.MethodPost, "/api/sessions/placeholder/tasks/placeholder/close", nil)
	request.SetPathValue("id", sessionID)
	request.SetPathValue("task_key", taskKey)
	return request
}

// A person closes an instance of their own session, so the session itself is
// both the catalog scope and the dispatcher the ownership check compares with.
func TestHandleCloseTaskUsesSessionAsCaller(t *testing.T) {
	rt := &closeTaskRuntime{
		mockRuntime: &mockRuntime{},
		result:      types.TaskInfo{TaskKey: "user-task-1", Status: types.SessionClosed},
	}
	handler := NewRuntimeHandler(rt)

	rr := httptest.NewRecorder()
	handler.HandleCloseTask(rr, closeTaskRequest("fs_test_session", "user-task-1"))

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d (body=%s)", rr.Code, http.StatusOK, rr.Body.String())
	}
	if rt.gotSpec.FlowSessionID != "fs_test_session" || rt.gotSpec.CallerTeamSessionID != "fs_test_session" {
		t.Fatalf("spec = %+v, want session fs_test_session as flow session and caller", rt.gotSpec)
	}
	if rt.gotKey != "user-task-1" {
		t.Fatalf("task key = %q, want user-task-1", rt.gotKey)
	}
	var out types.TaskInfo
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if out.Status != types.SessionClosed {
		t.Fatalf("status = %q, want closed", out.Status)
	}
}

func TestHandleCloseTaskRequiresTaskKey(t *testing.T) {
	rt := &closeTaskRuntime{mockRuntime: &mockRuntime{}}
	handler := NewRuntimeHandler(rt)

	rr := httptest.NewRecorder()
	handler.HandleCloseTask(rr, closeTaskRequest("fs_test_session", ""))

	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", rr.Code, http.StatusBadRequest)
	}
	if rt.closeCalls != 0 {
		t.Fatalf("closeCalls = %d, want 0", rt.closeCalls)
	}
}
