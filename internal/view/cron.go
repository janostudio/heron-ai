package view

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/definitions"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// Paths relative to the workspace root the handler's file store is anchored
// at, matching where the flow runtime keeps cron data.
const (
	cronStateViewPath  = ".agents/data/cron/state.json"
	cronLeaderViewPath = ".agents/data/cron/leader.lock"
	cronLeaderLease    = 30 * time.Second
	maxCronPreview     = 5
	maxCronPayload     = 64 << 10
)

type cronRuntimeStateView struct {
	SessionID        string `json:"session_id"`
	LastScheduledFor string `json:"last_scheduled_for"`
	LastFiredAt      string `json:"last_fired_at"`
	LastStatus       string `json:"last_status"`
	LastError        string `json:"last_error"`
	NextFireAt       string `json:"next_fire_at"`
}

type cronStateFileView struct {
	Crons map[string]*cronRuntimeStateView `json:"crons"`
}

type cronLeaderView struct {
	PID         int       `json:"pid"`
	HeartbeatAt time.Time `json:"heartbeat_at"`
}

// cronRow is one row of GET /api/crons: the definition plus what state.json
// says happened last.
type cronRow struct {
	ID               string `json:"id"`
	Expr             string `json:"expr"`
	TZ               string `json:"tz"`
	Team             string `json:"team"`
	Prompt           string `json:"prompt"`
	Enabled          bool   `json:"enabled"`
	SessionID        string `json:"session_id"`
	NextFireAt       string `json:"next_fire_at"`
	LastScheduledFor string `json:"last_scheduled_for"`
	LastFiredAt      string `json:"last_fired_at"`
	LastStatus       string `json:"last_status"`
	LastError        string `json:"last_error"`
}

func (h *Handler) cronDefinitions() *types.Definitions {
	if h.definitions == nil {
		return nil
	}
	return h.definitions.Snapshot()
}

func (h *Handler) readCronState() cronStateFileView {
	state := cronStateFileView{}
	if h.files == nil {
		return state
	}
	data, err := h.files.Read(cronStateViewPath)
	if err != nil {
		return state
	}
	_ = json.Unmarshal(data, &state)
	return state
}

// cronLeaderState reports whether this process holds the cron leader lock and
// when the lock's last heartbeat was. An expired heartbeat reads as "not
// leader": the badge must not claim a scheduler that stopped answering.
func (h *Handler) cronLeaderState() (bool, string, time.Time) {
	if h.files == nil {
		return false, "", time.Time{}
	}
	data, err := h.files.Read(cronLeaderViewPath)
	if err != nil {
		return false, "", time.Time{}
	}
	var info cronLeaderView
	if err := json.Unmarshal(data, &info); err != nil {
		return false, "", time.Time{}
	}
	heartbeat := ""
	if !info.HeartbeatAt.IsZero() {
		heartbeat = info.HeartbeatAt.UTC().Format(time.RFC3339)
	}
	fresh := !info.HeartbeatAt.IsZero() && time.Since(info.HeartbeatAt) <= cronLeaderLease
	return fresh && info.PID == os.Getpid(), heartbeat, info.HeartbeatAt
}

func buildCronRows(defs *types.Definitions, state cronStateFileView) []cronRow {
	rows := make([]cronRow, 0)
	if defs == nil {
		return rows
	}
	for _, spec := range defs.Crons {
		team := strings.TrimSpace(spec.Team)
		if team == "" {
			team = defs.Flow.EntryTeamID
		}
		row := cronRow{
			ID:      spec.ID,
			Expr:    spec.Expr,
			TZ:      spec.Timezone,
			Team:    team,
			Prompt:  spec.Prompt,
			Enabled: spec.IsEnabled(),
		}
		if st := state.Crons[spec.ID]; st != nil {
			row.SessionID = st.SessionID
			row.NextFireAt = st.NextFireAt
			row.LastScheduledFor = st.LastScheduledFor
			row.LastFiredAt = st.LastFiredAt
			row.LastStatus = st.LastStatus
			row.LastError = st.LastError
		}
		rows = append(rows, row)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, aErr := time.Parse(time.RFC3339, rows[i].NextFireAt)
		b, bErr := time.Parse(time.RFC3339, rows[j].NextFireAt)
		switch {
		case aErr == nil && bErr == nil && !a.Equal(b):
			return a.Before(b)
		case aErr == nil && bErr != nil:
			return true
		case aErr != nil && bErr == nil:
			return false
		}
		return rows[i].ID < rows[j].ID
	})
	return rows
}

// cronTeamOptions lists bindings a cron may target: every shared binding
// except the entry, which is shown separately as the default choice. Shared
// user_only entrances (the builtin meta binding) are included: a cron turn
// starts at the binding directly rather than through the Team tool.
func cronTeamOptions(defs *types.Definitions) []string {
	if defs == nil {
		return []string{}
	}
	names := make([]string, 0, len(defs.Flow.Teams))
	for name, binding := range defs.Flow.Teams {
		if name == defs.Flow.EntryTeamID {
			continue
		}
		if binding.EffectiveLifecycle().IsIsolated() {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// HandleCronsList answers GET /api/crons.
func (h *Handler) HandleCronsList(w http.ResponseWriter, r *http.Request) {
	defs := h.cronDefinitions()
	entry := ""
	if defs != nil {
		entry = defs.Flow.EntryTeamID
	}
	rows := buildCronRows(defs, h.readCronState())
	leader, heartbeat, _ := h.cronLeaderState()
	writeJSON(w, map[string]any{
		"leader":              leader,
		"leader_heartbeat_at": heartbeat,
		"entry":               entry,
		"teams":               cronTeamOptions(defs),
		"crons":               rows,
	})
}

type cronPreviewRequest struct {
	Expr string `json:"expr"`
	TZ   string `json:"tz"`
	N    int    `json:"n"`
}

// HandleCronPreview answers POST /api/crons/preview: a pure check of one
// expression plus its next few occurrences, computed with the same parser the
// scheduler uses.
func (h *Handler) HandleCronPreview(w http.ResponseWriter, r *http.Request) {
	var req cronPreviewRequest
	decoder := json.NewDecoder(io.LimitReader(r.Body, maxCronPayload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		http.Error(w, "invalid preview request: "+err.Error(), http.StatusBadRequest)
		return
	}
	response := map[string]any{
		"valid": false,
		"error": "",
		"expr":  req.Expr,
		"tz":    req.TZ,
		"next":  []string{},
	}
	sched, err := types.ParseCronExpr(req.Expr)
	if err != nil {
		response["error"] = err.Error()
		writeJSON(w, response)
		return
	}
	loc := time.Local
	if tz := strings.TrimSpace(req.TZ); tz != "" {
		loaded, err := time.LoadLocation(tz)
		if err != nil {
			response["error"] = fmt.Sprintf("invalid time zone %q", tz)
			writeJSON(w, response)
			return
		}
		loc = loaded
	}
	count := req.N
	if count <= 0 {
		count = 3
	}
	if count > maxCronPreview {
		count = maxCronPreview
	}
	next := make([]string, 0, count)
	cursor := time.Now().In(loc)
	for len(next) < count {
		at, ok := sched.Next(cursor)
		if !ok {
			break
		}
		next = append(next, at.UTC().Format(time.RFC3339))
		cursor = at
	}
	response["valid"] = true
	response["next"] = next
	writeJSON(w, response)
}

type cronWriteRequest struct {
	ID      string `json:"id"`
	Expr    string `json:"expr"`
	Prompt  string `json:"prompt"`
	TZ      string `json:"tz"`
	Team    string `json:"team"`
	Enabled *bool  `json:"enabled"`
}

type cronUpdateRequest struct {
	Expr    *string `json:"expr"`
	Prompt  *string `json:"prompt"`
	TZ      *string `json:"tz"`
	Team    *string `json:"team"`
	Enabled *bool   `json:"enabled"`
}

// HandleCronCreate answers POST /api/crons: it writes .agents/crons/<id>.yml
// through the definition writer (which validates by reloading and rolls back a
// rejected spec) and answers with the stored row.
func (h *Handler) HandleCronCreate(w http.ResponseWriter, r *http.Request) {
	if h.writer == nil {
		http.Error(w, "cron definitions are not writable in this process", http.StatusServiceUnavailable)
		return
	}
	var req cronWriteRequest
	decoder := json.NewDecoder(io.LimitReader(r.Body, maxCronPayload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		http.Error(w, "invalid cron request: "+err.Error(), http.StatusBadRequest)
		return
	}
	spec := types.CronSpec{
		ID:       strings.TrimSpace(req.ID),
		Expr:     strings.TrimSpace(req.Expr),
		Prompt:   req.Prompt,
		Timezone: strings.TrimSpace(req.TZ),
		Team:     strings.TrimSpace(req.Team),
		Enabled:  req.Enabled,
	}
	created, err := h.writer.CreateCron(r.Context(), spec)
	if err != nil {
		writeCronError(w, err)
		return
	}
	w.WriteHeader(http.StatusCreated)
	writeJSON(w, h.cronRowByID(created.ID))
}

// HandleCronUpdate answers PATCH /api/crons/{id}: it merges the given fields
// into the cron's file and reloads.
func (h *Handler) HandleCronUpdate(w http.ResponseWriter, r *http.Request) {
	if h.writer == nil {
		http.Error(w, "cron definitions are not writable in this process", http.StatusServiceUnavailable)
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		http.Error(w, "cron id is required", http.StatusBadRequest)
		return
	}
	var req cronUpdateRequest
	decoder := json.NewDecoder(io.LimitReader(r.Body, maxCronPayload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		http.Error(w, "invalid cron update: "+err.Error(), http.StatusBadRequest)
		return
	}
	patch := map[string]any{}
	if req.Expr != nil {
		patch["expr"] = strings.TrimSpace(*req.Expr)
	}
	if req.Prompt != nil {
		patch["prompt"] = *req.Prompt
	}
	if req.TZ != nil {
		patch["tz"] = strings.TrimSpace(*req.TZ)
	}
	if req.Team != nil {
		patch["team"] = strings.TrimSpace(*req.Team)
	}
	if req.Enabled != nil {
		patch["enabled"] = *req.Enabled
	}
	if len(patch) == 0 {
		http.Error(w, "nothing to update", http.StatusBadRequest)
		return
	}
	if _, err := h.writer.UpdateCron(r.Context(), id, patch); err != nil {
		writeCronError(w, err)
		return
	}
	writeJSON(w, h.cronRowByID(id))
}

func (h *Handler) cronRowByID(id string) cronRow {
	for _, row := range buildCronRows(h.cronDefinitions(), h.readCronState()) {
		if row.ID == id {
			return row
		}
	}
	return cronRow{ID: id}
}

func writeCronError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, definitions.ErrCronNotFound):
		http.Error(w, err.Error(), http.StatusNotFound)
	case errors.Is(err, definitions.ErrCronConflict):
		http.Error(w, err.Error(), http.StatusConflict)
	case errors.Is(err, storage.ErrNotFound):
		http.Error(w, err.Error(), http.StatusNotFound)
	default:
		http.Error(w, err.Error(), http.StatusBadRequest)
	}
}

// cronHealth returns the fields /api/health adds for cron: whether this
// process is the scheduler leader and when the earliest cron will next fire.
func (h *Handler) cronHealth() (bool, *string) {
	leader, _, _ := h.cronLeaderState()
	var next *string
	for _, row := range buildCronRows(h.cronDefinitions(), h.readCronState()) {
		if !row.Enabled || row.NextFireAt == "" {
			continue
		}
		if _, err := time.Parse(time.RFC3339, row.NextFireAt); err != nil {
			continue
		}
		value := row.NextFireAt
		next = &value
		break
	}
	return leader, next
}
