package view

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestCronPreviewValid(t *testing.T) {
	h := &Handler{}
	body := `{"expr":"0 0 8 * * *","tz":"UTC","n":3}`
	req := httptest.NewRequest(http.MethodPost, "/api/crons/preview", strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.HandleCronPreview(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Valid bool     `json:"valid"`
		Error string   `json:"error"`
		Next  []string `json:"next"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Valid || resp.Error != "" || len(resp.Next) != 3 {
		t.Fatalf("resp = %+v", resp)
	}
	for _, value := range resp.Next {
		at, err := time.Parse(time.RFC3339, value)
		if err != nil {
			t.Fatalf("next entry %q: %v", value, err)
		}
		if at.Hour() != 8 || at.Minute() != 0 || at.Second() != 0 {
			t.Fatalf("next entry %q is not 08:00:00", value)
		}
	}
}

func TestCronPreviewInvalid(t *testing.T) {
	h := &Handler{}
	cases := []string{
		`{"expr":"0 8 * * *","tz":"UTC"}`,        // five fields
		`{"expr":"0 0 8 * * *","tz":"Bad/Zone"}`, // unknown zone
	}
	for _, body := range cases {
		req := httptest.NewRequest(http.MethodPost, "/api/crons/preview", strings.NewReader(body))
		rec := httptest.NewRecorder()
		h.HandleCronPreview(rec, req)
		var resp struct {
			Valid bool   `json:"valid"`
			Error string `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Valid || resp.Error == "" {
			t.Fatalf("body %s: resp = %+v, want invalid with error", body, resp)
		}
	}
}

func TestBuildCronRowsSortsByNextFire(t *testing.T) {
	defs := &types.Definitions{
		Flow: types.Flow{ID: "test-flow", EntryTeamID: "main", Teams: map[string]types.FlowTeamBinding{
			"main": {ID: "main", TeamID: "main"},
			"work": {ID: "work", TeamID: "work"},
		}},
		Crons: []types.CronSpec{
			{ID: "later", Expr: "0 0 9 * * *", Team: "work", Prompt: "x"},
			{ID: "never", Expr: "0 0 9 * * *", Prompt: "x"},
			{ID: "sooner", Expr: "0 0 8 * * *", Prompt: "x"},
		},
	}
	state := cronStateFileView{Crons: map[string]*cronRuntimeStateView{
		"later":  {NextFireAt: "2026-12-22T09:00:00Z", LastStatus: "ok"},
		"sooner": {NextFireAt: "2026-12-22T08:00:00Z", LastStatus: "failed", LastError: "boom", SessionID: "fs_x"},
	}}
	rows := buildCronRows(defs, state)
	if len(rows) != 3 {
		t.Fatalf("rows = %d", len(rows))
	}
	if rows[0].ID != "sooner" || rows[1].ID != "later" || rows[2].ID != "never" {
		t.Fatalf("order = %s, %s, %s", rows[0].ID, rows[1].ID, rows[2].ID)
	}
	if rows[0].Team != "main" {
		t.Fatalf("empty team should resolve to the entry team, got %q", rows[0].Team)
	}
	if rows[0].LastStatus != "failed" || rows[0].LastError != "boom" || rows[0].SessionID != "fs_x" {
		t.Fatalf("row = %+v", rows[0])
	}
	if rows[1].Team != "work" {
		t.Fatalf("explicit team lost: %+v", rows[1])
	}
}

func TestCronLeaderStateFreshness(t *testing.T) {
	root := t.TempDir()
	h := &Handler{files: storage.NewFileStore(root)}
	dir := root + "/.agents/data/cron"
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeLock := func(pid int, heartbeat time.Time) {
		data, _ := json.Marshal(map[string]any{"pid": pid, "token": "t", "heartbeat_at": heartbeat})
		if err := os.WriteFile(dir+"/leader.lock", data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeLock(os.Getpid(), time.Now().UTC())
	if leader, hb, _ := h.cronLeaderState(); !leader || hb == "" {
		t.Fatalf("fresh lock of this pid should read as leader, leader=%v hb=%q", leader, hb)
	}
	writeLock(os.Getpid(), time.Now().UTC().Add(-2*cronLeaderLease))
	if leader, _, _ := h.cronLeaderState(); leader {
		t.Fatal("expired heartbeat must not read as leader")
	}
	writeLock(os.Getpid()+100000, time.Now().UTC())
	if leader, _, _ := h.cronLeaderState(); leader {
		t.Fatal("another pid's lock must not read as this process being leader")
	}
}

func TestCronHealthReportsEarliestEnabledNext(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(root+"/.agents/data/cron", 0o755); err != nil {
		t.Fatal(err)
	}
	state := `{"version":1,"crons":{"a":{"next_fire_at":"2026-12-22T09:00:00Z"},"b":{"next_fire_at":"2026-12-22T08:00:00Z"}}}`
	if err := os.WriteFile(root+"/.agents/data/cron/state.json", []byte(state), 0o644); err != nil {
		t.Fatal(err)
	}
	defs := &types.Definitions{
		Flow: types.Flow{ID: "test-flow", EntryTeamID: "main", Teams: map[string]types.FlowTeamBinding{"main": {ID: "main", TeamID: "main"}}},
		Crons: []types.CronSpec{
			{ID: "a", Expr: "0 0 9 * * *", Prompt: "x"},
			{ID: "b", Expr: "0 0 8 * * *", Prompt: "x"},
		},
	}
	h := &Handler{
		files:       storage.NewFileStore(root),
		definitions: types.NewDefinitionStore(defs, root, root+"/.agents/flows/default.yml"),
	}
	_, next := h.cronHealth()
	if next == nil || *next != "2026-12-22T08:00:00Z" {
		t.Fatalf("next = %v, want 2026-12-22T08:00:00Z", next)
	}
}

func TestCronListReportsTeamOptions(t *testing.T) {
	root := t.TempDir()
	defs := &types.Definitions{
		Flow: types.Flow{ID: "test-flow", EntryTeamID: "main", Teams: map[string]types.FlowTeamBinding{
			"main":   {ID: "main", TeamID: "main"},
			"work":   {ID: "work", TeamID: "work"},
			"iso":    {ID: "iso", TeamID: "iso", Lifecycle: types.TeamLifecycleIsolated},
			"humans": {ID: "humans", TeamID: "humans", UserOnly: true},
		}},
		Crons: []types.CronSpec{{ID: "a", Expr: "0 0 8 * * *", Prompt: "x"}},
	}
	h := &Handler{
		files:       storage.NewFileStore(root),
		definitions: types.NewDefinitionStore(defs, root, root+"/.agents/flows/default.yml"),
	}
	rec := httptest.NewRecorder()
	h.HandleCronsList(rec, httptest.NewRequest(http.MethodGet, "/api/crons", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var resp struct {
		Entry string    `json:"entry"`
		Teams []string  `json:"teams"`
		Crons []cronRow `json:"crons"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Entry != "main" {
		t.Fatalf("entry = %q, want main", resp.Entry)
	}
	if len(resp.Teams) != 2 || resp.Teams[0] != "humans" || resp.Teams[1] != "work" {
		t.Fatalf("teams = %v, want [humans work] (shared user_only included, isolated excluded)", resp.Teams)
	}
	if len(resp.Crons) != 1 {
		t.Fatalf("crons = %d, want 1", len(resp.Crons))
	}
}
