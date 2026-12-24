package flow

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// Cron data lives under .agents/data/cron, next to the other runtime state:
// leader.lock (one scheduler per workspace), state.json (what the web reads),
// claims/ (one file per occurrence, created with O_EXCL so two processes can
// never claim the same occurrence).
const (
	cronDataDirRel     = ".agents/data/cron"
	cronLeaderLease    = 30 * time.Second
	cronHeartbeatEvery = 10 * time.Second
	// cronMaxSleep caps one timer sleep. The loop re-reads the definitions on
	// every wake, so a cron added by a reload is picked up within this window
	// even when no signal reaches the loop.
	cronMaxSleep = 30 * time.Second
	// cronClaimKeep is how many claim files one cron keeps. A per-second cron
	// writes one per second, so pruning has to happen while it runs.
	cronClaimKeep = 1000
	// cronLeaderRetry is how long a process waits before trying the leader lock
	// again while another holder's lease is still live.
	cronLeaderRetry = 5 * time.Second
)

// cronRuntimeState mirrors one entry of state.json. It is a read model for the
// web and for operators; the claim file, not this file, decides whether an
// occurrence already ran.
type cronRuntimeState struct {
	SessionID        string `json:"session_id,omitempty"`
	LastScheduledFor string `json:"last_scheduled_for,omitempty"`
	LastFiredAt      string `json:"last_fired_at,omitempty"`
	LastStatus       string `json:"last_status,omitempty"`
	LastError        string `json:"last_error,omitempty"`
	NextFireAt       string `json:"next_fire_at,omitempty"`
	UpdatedAt        string `json:"updated_at,omitempty"`
}

type cronStateFile struct {
	Version int                          `json:"version"`
	Crons   map[string]*cronRuntimeState `json:"crons"`
}

// cronLeaderInfo is the content of leader.lock.
type cronLeaderInfo struct {
	PID         int       `json:"pid"`
	Token       string    `json:"token"`
	Host        string    `json:"host,omitempty"`
	AcquiredAt  time.Time `json:"acquired_at"`
	HeartbeatAt time.Time `json:"heartbeat_at"`
}

var errCronNotLeader = errors.New("another process holds the cron leader lock")

// SetCronRoot tells the runtime which workspace root holds the cron data
// directory. The flow package does not know the workspace layout (same reason
// the event dedupe store is injected), and an empty root leaves cron off.
func (r *Runtime) SetCronRoot(root string) {
	r.cronRoot = root
}

// SignalCronReload asks the scheduler loop to reconcile against the current
// definitions now instead of at its next timer wake.
func (r *Runtime) SignalCronReload() {
	if r == nil || r.cronSignal == nil {
		return
	}
	select {
	case r.cronSignal <- struct{}{}:
	default:
	}
}

func (r *Runtime) cronDir() string {
	root := strings.TrimSpace(r.cronRoot)
	if root == "" {
		return ""
	}
	return filepath.Join(root, cronDataDirRel)
}

func (r *Runtime) cronStatePath() string  { return filepath.Join(r.cronDir(), "state.json") }
func (r *Runtime) cronLeaderPath() string { return filepath.Join(r.cronDir(), "leader.lock") }
func (r *Runtime) cronClaimsDir() string  { return filepath.Join(r.cronDir(), "claims") }

// loadCronStateLocked reads state.json into memory. A missing or unreadable
// file is treated as empty state: the claims directory still says which
// occurrences ran.
func (r *Runtime) loadCronStateLocked() {
	if r.cronStateLoaded {
		return
	}
	r.cronStateLoaded = true
	r.cronState = cronStateFile{Version: 1}
	data, err := os.ReadFile(r.cronStatePath())
	if err != nil {
		return
	}
	var parsed cronStateFile
	if err := json.Unmarshal(data, &parsed); err != nil {
		logging.Warn("cron state unreadable; starting empty", map[string]any{"error": err.Error()})
		return
	}
	if parsed.Crons == nil {
		parsed.Crons = map[string]*cronRuntimeState{}
	}
	parsed.Version = 1
	r.cronState = parsed
}

func (r *Runtime) saveCronStateLocked() error {
	if r.cronDir() == "" {
		return nil
	}
	data, err := json.MarshalIndent(r.cronState, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(r.cronStatePath(), append(data, '\n'))
}

// updateCronState mutates one cron's entry and persists the file. Updates are
// serialised in-process: only the leader writes the file, and the leader's
// own fire goroutines are the only writers.
func (r *Runtime) updateCronState(id string, update func(*cronRuntimeState)) {
	r.cronMu.Lock()
	defer r.cronMu.Unlock()
	r.loadCronStateLocked()
	if r.cronState.Crons == nil {
		r.cronState.Crons = map[string]*cronRuntimeState{}
	}
	state := r.cronState.Crons[id]
	if state == nil {
		state = &cronRuntimeState{}
		r.cronState.Crons[id] = state
	}
	update(state)
	state.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	if err := r.saveCronStateLocked(); err != nil {
		logging.Warn("cron state write failed", map[string]any{"cron_id": id, "error": err.Error()})
	}
}

func (r *Runtime) cronSessionID(id string) string {
	r.cronMu.Lock()
	defer r.cronMu.Unlock()
	r.loadCronStateLocked()
	if state := r.cronState.Crons[id]; state != nil {
		return state.SessionID
	}
	return ""
}

// cronStateSnapshot returns one cron's last recorded status and session id.
func (r *Runtime) cronStateSnapshot(id string) (string, string) {
	r.cronMu.Lock()
	defer r.cronMu.Unlock()
	r.loadCronStateLocked()
	if state := r.cronState.Crons[id]; state != nil {
		return state.LastStatus, state.SessionID
	}
	return "", ""
}

// claimCronOccurrence creates the claim file for one occurrence. O_EXCL is the
// at-most-once anchor: of any number of racing processes exactly one create
// succeeds, and an existing file means this occurrence already ran or is
// running.
func (r *Runtime) claimCronOccurrence(id string, scheduledFor time.Time) (bool, error) {
	dir := r.cronClaimsDir()
	if dir == "" {
		return false, errors.New("cron root is not configured")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false, err
	}
	path := filepath.Join(dir, cronClaimName(id, scheduledFor))
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		if os.IsExist(err) {
			return false, nil
		}
		return false, err
	}
	_, _ = file.WriteString(time.Now().UTC().Format(time.RFC3339) + "\n")
	_ = file.Close()
	return true, nil
}

func cronClaimName(id string, scheduledFor time.Time) string {
	return id + "@" + scheduledFor.UTC().Format("20060102T150405Z")
}

// pruneCronClaims keeps the most recent cronClaimKeep claim files for one cron
// and removes older ones. A per-second cron would otherwise leave tens of
// thousands of files per day.
func (r *Runtime) pruneCronClaims(id string) {
	dir := r.cronClaimsDir()
	if dir == "" {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	prefix := id + "@"
	var names []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, prefix) {
			names = append(names, name)
		}
	}
	if len(names) <= cronClaimKeep {
		return
	}
	sort.Strings(names)
	for _, name := range names[:len(names)-cronClaimKeep] {
		_ = os.Remove(filepath.Join(dir, name))
	}
}

// acquireCronLeader takes the workspace-wide leader lock. A lock whose
// heartbeat is older than the lease is treated as a crashed holder and removed
// once before giving up.
func (r *Runtime) acquireCronLeader(now time.Time) (*cronLeaderInfo, error) {
	dir := r.cronDir()
	if dir == "" {
		return nil, errors.New("cron root is not configured")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	path := r.cronLeaderPath()
	for attempt := 0; attempt < 2; attempt++ {
		token, err := randomHexToken()
		if err != nil {
			return nil, err
		}
		info := &cronLeaderInfo{PID: os.Getpid(), Token: token, Host: hostname(), AcquiredAt: now, HeartbeatAt: now}
		encoded, err := json.Marshal(info)
		if err != nil {
			return nil, err
		}
		file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			_, _ = file.Write(encoded)
			_ = file.Close()
			return info, nil
		}
		if !os.IsExist(err) {
			return nil, err
		}
		existing, readErr := readCronLeader(path)
		if readErr != nil || now.Sub(existing.HeartbeatAt) > cronLeaderLease {
			// A crashed holder's lock: drop it and try once more.
			if removeErr := os.Remove(path); removeErr != nil && !os.IsNotExist(removeErr) {
				return nil, removeErr
			}
			continue
		}
		return nil, errCronNotLeader
	}
	return nil, errCronNotLeader
}

func readCronLeader(path string) (*cronLeaderInfo, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var info cronLeaderInfo
	if err := json.Unmarshal(data, &info); err != nil {
		return nil, err
	}
	return &info, nil
}

// cronLeadershipHeld reports whether the lock file still carries our token.
// Called before every fire: a leader that lost its lease must not fire, even
// if the loop has not noticed yet.
func (r *Runtime) cronLeadershipHeld(token string) bool {
	if token == "" || r.cronDir() == "" {
		return false
	}
	info, err := readCronLeader(r.cronLeaderPath())
	if err != nil {
		return false
	}
	return info.Token == token
}

// heartbeatCronLeader keeps the lease fresh and calls onLost when the lock is
// no longer ours. It runs in its own goroutine so a long turn cannot delay the
// heartbeat and hand the workspace to another process.
func (r *Runtime) heartbeatCronLeader(ctx context.Context, leader *cronLeaderInfo, onLost func()) {
	ticker := time.NewTicker(cronHeartbeatEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			info, err := readCronLeader(r.cronLeaderPath())
			if err != nil || info.Token != leader.Token {
				onLost()
				return
			}
			info.HeartbeatAt = time.Now().UTC()
			data, err := json.Marshal(info)
			if err == nil {
				_ = writeFileAtomic(r.cronLeaderPath(), data)
			}
		}
	}
}

// recordCronEvent writes one session.cron.* trace on the cron's dedicated
// session.
func (r *Runtime) recordCronEvent(ctx context.Context, sessionID, eventType string, payload map[string]any) {
	if sessionID == "" {
		return
	}
	if err := r.appendSessionEvent(ctx, sessionID, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: eventType, FlowSessionID: sessionID},
		Payload:     payload,
	}); err != nil {
		logging.Warn("cron event write failed", map[string]any{"flow_session_id": sessionID, "event": eventType, "error": err.Error()})
	}
}

// cronBlocks carries the schedule and the task text as a system block. The
// turn input is rendered where a user message would be, which is the one place
// an engine-started turn must not appear (same reason wakeupBlocks exists).
func cronBlocks(spec types.CronSpec, scheduledFor, now time.Time) []types.ContextBlock {
	loc := types.CronLocation(spec.Timezone)
	tzName := spec.Timezone
	if strings.TrimSpace(tzName) == "" {
		tzName = loc.String()
	}
	late := now.Sub(scheduledFor)
	if late < 0 {
		late = 0
	}
	text := fmt.Sprintf(
		"This turn was started by the cron schedule %q, not by a message from the user.\n"+
			"Schedule: %s (%s)\nPlanned: %s (actual %s, late by %s)\n\n%s",
		spec.ID, spec.Expr, tzName,
		scheduledFor.In(loc).Format("2006-01-02 15:04:05"),
		now.In(loc).Format("2006-01-02 15:04:05"),
		late.Round(time.Second),
		strings.TrimSpace(spec.Prompt),
	)
	return []types.ContextBlock{{
		Kind:      "cron_note",
		Text:      text,
		Placement: "system",
		Stability: "dynamic",
		Priority:  95,
	}}
}

func randomHexToken() (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf[:]), nil
}

func hostname() string {
	name, err := os.Hostname()
	if err != nil {
		return ""
	}
	return name
}

// writeFileAtomic writes through a temporary file in the same directory and
// renames it into place, so a reader never sees a half-written file.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}
