package view

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/sessionlist"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// recoveryFlagRuntime is a runtime that answers the batch recovery question
// the way the flow runtime does, plus BusySessions for the running state.
type recoveryFlagRuntime struct {
	unconfiguredRuntime
	flags map[string]types.RecoveryFlag
}

func (r *recoveryFlagRuntime) RecoveryFlags(_ context.Context, ids []string) map[string]types.RecoveryFlag {
	out := make(map[string]types.RecoveryFlag, len(ids))
	for _, id := range ids {
		if flag, ok := r.flags[id]; ok {
			out[id] = flag
		}
	}
	return out
}

func (r *recoveryFlagRuntime) BusySessions(_ context.Context, ids []string) map[string]bool {
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		if flag, ok := r.flags[id]; ok && flag.Running {
			out[id] = true
		}
	}
	return out
}

func newRecoveryRowFixture(t *testing.T) (*Handler, string) {
	t.Helper()
	files := storage.NewFileStore(t.TempDir())
	const sessionID = "fs_recovery_row"
	for _, id := range []string{sessionID, "fs_recovery_other"} {
		require.NoError(t, files.Write(sessionlist.SessionsDir+"/"+id+"/flow.jsonl",
			[]byte("{\"type\":\"session.created\"}\n")))
	}
	rt := &recoveryFlagRuntime{flags: map[string]types.RecoveryFlag{
		sessionID:           {Interrupted: true, Count: 2},
		"fs_recovery_other": {Running: true},
	}}
	handler := NewRuntimeHandlerWithSessions(rt, storage.NewJSONLSessionWriter(files))
	handler.SetFileStore(files)
	handler.streamHeartbeat = 20 * time.Millisecond
	return handler, sessionID
}

// The list, the compact state poll and the workspace stream all carry the same
// interrupted/recovery_count pair: a row that says interrupted in one and not
// in another is the drift the shared row builder exists to prevent.
func TestRecoveryRowFieldsAgreeAcrossListStatesStream(t *testing.T) {
	handler, sessionID := newRecoveryRowFixture(t)

	listRec := httptest.NewRecorder()
	handler.HandleSessionList(listRec, httptest.NewRequest(http.MethodGet, "/api/sessions", nil))
	require.Equal(t, http.StatusOK, listRec.Code)
	var listPayload struct {
		Sessions []sessionRow `json:"sessions"`
	}
	require.NoError(t, json.Unmarshal(listRec.Body.Bytes(), &listPayload))
	require.Len(t, listPayload.Sessions, 2)
	byID := map[string]sessionRow{}
	for _, row := range listPayload.Sessions {
		byID[row.ID] = row
	}
	require.True(t, byID[sessionID].Interrupted)
	require.Equal(t, 2, byID[sessionID].RecoveryCount)
	require.False(t, byID["fs_recovery_other"].Interrupted)
	require.Zero(t, byID["fs_recovery_other"].RecoveryCount)

	statesRec := httptest.NewRecorder()
	handler.HandleSessionStates(statesRec, httptest.NewRequest(http.MethodGet, "/api/sessions/states", nil))
	require.Equal(t, http.StatusOK, statesRec.Code)
	var statesPayload struct {
		Sessions []sessionStateRow `json:"sessions"`
	}
	require.NoError(t, json.Unmarshal(statesRec.Body.Bytes(), &statesPayload))
	stateByID := map[string]sessionStateRow{}
	for _, row := range statesPayload.Sessions {
		stateByID[row.ID] = row
	}
	require.True(t, stateByID[sessionID].Interrupted)
	require.Equal(t, byID[sessionID].RecoveryCount, stateByID[sessionID].RecoveryCount)

	ctx, cancel := context.WithCancel(context.Background())
	request := httptest.NewRequest(http.MethodGet, "/api/sessions/stream", nil).WithContext(ctx)
	recorder := newSyncRecorder()
	done := make(chan struct{})
	go func() {
		handler.HandleSessionStream(recorder, request)
		close(done)
	}()
	deadline := time.After(3 * time.Second)
	var snapshot sessionRow
	for {
		var found bool
		for _, frame := range strings.Split(recorder.String(), "\n\n") {
			for _, line := range strings.Split(frame, "\n") {
				if !strings.HasPrefix(line, "data:") {
					continue
				}
				var message sessionStreamMessage
				if json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(line, "data:"))), &message) != nil {
					continue
				}
				if message.Type != "snapshot" {
					continue
				}
				for _, row := range message.Sessions {
					if row.ID == sessionID {
						snapshot = row
						found = true
					}
				}
			}
		}
		if found {
			break
		}
		select {
		case <-deadline:
			t.Fatal("no snapshot frame with the session row")
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	<-done
	require.True(t, snapshot.Interrupted, "the stream snapshot must carry the same interrupted flag")
	require.Equal(t, 2, snapshot.RecoveryCount)
}

// sameSessionRow has to notice the interrupted fields, or the workspace stream
// stays silent when a session gains or loses an unfinished execution.
func TestSameSessionRowDetectsInterruptedChange(t *testing.T) {
	base := sessionRow{
		ID: "fs_x", Title: "t", Turns: 1, Tokens: 2, State: "done",
		UpdatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}
	same := base
	require.True(t, sameSessionRow(base, same))

	withFlag := base
	withFlag.Interrupted = true
	require.False(t, sameSessionRow(base, withFlag), "an interrupted flag change is a row change")

	withCount := base
	withCount.RecoveryCount = 1
	require.False(t, sameSessionRow(base, withCount), "a recovery count change is a row change")
}
