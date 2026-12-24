package sessionlist

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/heron-ai/heron-engine/internal/searchtext"
	"github.com/heron-ai/heron-engine/internal/storage"
)

// IndexDBPath is the derived SQLite index for sessions and chat events. It is
// rebuilt from the JSONL event logs whenever it is missing, corrupt or its
// schema version changes; deleting it costs one re-scan and nothing else.
const IndexDBPath = ".agents/data/session-index/sessions.db"

const sessionIndexVersion = 2

// defaultIndexBusyTimeout is how long a writer (search/reindex) waits for the
// SQLite write lock held by another process.
const defaultIndexBusyTimeout = 5000

// listIndexBusyTimeout keeps the read path (session list / state poll) short:
// a CLI search can hold the write lock for tens of seconds while it rebuilds
// the event index, and a list request must degrade to uncached rows instead of
// stalling the page or failing with SQLITE_BUSY.
const listIndexBusyTimeout = 300

// indexMu serializes index maintenance inside one process. Cross-process
// writers are serialized by SQLite itself (WAL + busy_timeout).
var indexMu sync.Mutex

type sessionIndex struct {
	db         *sql.DB
	persistent bool
}

func openSessionIndex(fs storage.FileStore) (*sessionIndex, error) {
	return openSessionIndexWithTimeout(fs, defaultIndexBusyTimeout)
}

func openSessionIndexWithTimeout(fs storage.FileStore, busyMillis int) (*sessionIndex, error) {
	dsn := ":memory:"
	persistent := false
	if rp, ok := fs.(interface{ Root() string }); ok {
		if base := rp.Root(); base != "" {
			path := filepath.Join(base, filepath.FromSlash(IndexDBPath))
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return nil, fmt.Errorf("create session index directory: %w", err)
			}
			dsn = path
			persistent = true
		}
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open session index: %w", err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(fmt.Sprintf(`PRAGMA busy_timeout = %d;`, busyMillis)); err != nil {
		_ = db.Close()
		return nil, err
	}
	if persistent {
		_, _ = db.Exec(`PRAGMA auto_vacuum = INCREMENTAL;`)
		_, _ = db.Exec(`PRAGMA journal_mode = WAL;`)
		_, _ = db.Exec(`PRAGMA synchronous = NORMAL;`)
	}
	idx := &sessionIndex{db: db, persistent: persistent}
	if err := idx.ensureSchema(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return idx, nil
}

func (idx *sessionIndex) Close() error {
	if idx == nil || idx.db == nil {
		return nil
	}
	return idx.db.Close()
}

func (idx *sessionIndex) ensureSchema() error {
	var version int
	if err := idx.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	// An up-to-date schema needs no writes on open: setting user_version on
	// every connection took the write lock for every list request and failed
	// the whole list while a CLI reindex was running.
	if version == sessionIndexVersion {
		return nil
	}
	if version != 0 {
		for _, table := range []string{"event_terms", "event_search", "events", "event_state", "sessions"} {
			if _, err := idx.db.Exec(`DROP TABLE IF EXISTS ` + table); err != nil {
				return err
			}
		}
	}
	const schema = `
CREATE TABLE IF NOT EXISTS sessions (
	session_id TEXT PRIMARY KEY,
	title TEXT NOT NULL DEFAULT '',
	turns INTEGER NOT NULL DEFAULT 0,
	tokens INTEGER NOT NULL DEFAULT 0,
	state TEXT NOT NULL DEFAULT '',
	archived INTEGER NOT NULL DEFAULT 0,
	latest_seq INTEGER NOT NULL DEFAULT 0,
	updated_at TEXT NOT NULL DEFAULT '',
	source TEXT NOT NULL DEFAULT '',
	source_ref TEXT NOT NULL DEFAULT '',
	flow_size INTEGER NOT NULL DEFAULT -1,
	team_size INTEGER NOT NULL DEFAULT -1,
	agent_size INTEGER NOT NULL DEFAULT -1
);
CREATE TABLE IF NOT EXISTS events (
	session_id TEXT NOT NULL,
	layer TEXT NOT NULL,
	seq INTEGER NOT NULL,
	event_id TEXT NOT NULL DEFAULT '',
	type TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL DEFAULT '',
	flow_turn_id TEXT NOT NULL DEFAULT '',
	team_session_id TEXT NOT NULL DEFAULT '',
	team_turn_id TEXT NOT NULL DEFAULT '',
	team_id TEXT NOT NULL DEFAULT '',
	call_id TEXT NOT NULL DEFAULT '',
	call_turn_id TEXT NOT NULL DEFAULT '',
	call_type TEXT NOT NULL DEFAULT '',
	text TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (session_id, layer, seq)
);
CREATE INDEX IF NOT EXISTS idx_session_events_created ON events(created_at);
CREATE VIRTUAL TABLE IF NOT EXISTS event_search USING fts5(
	tokens,
	session_id UNINDEXED,
	layer UNINDEXED,
	seq UNINDEXED,
	token_count UNINDEXED
);
CREATE TABLE IF NOT EXISTS event_state (
	session_id TEXT PRIMARY KEY,
	flow_size INTEGER NOT NULL DEFAULT -1,
	team_size INTEGER NOT NULL DEFAULT -1,
	agent_size INTEGER NOT NULL DEFAULT -1
);
`
	if _, err := idx.db.Exec(schema); err != nil {
		return err
	}
	_, err := idx.db.Exec(fmt.Sprintf(`PRAGMA user_version = %d;`, sessionIndexVersion))
	return err
}

// sessionFileSignature returns a change-detection signature for one layer
// file. When the plain jsonl is absent it falls back to the packed archive
// (*.gz), folding in its mtime so replacing a packed archive with different
// bytes of the same size still invalidates the cache.
func sessionFileSignature(fs storage.FileStore, sizer storage.FileReaderAt, path string) int64 {
	if sizer == nil {
		return -1
	}
	size, err := sizer.Size(path)
	if err == nil {
		return size
	}
	if !errors.Is(err, storage.ErrNotFound) {
		return -1
	}
	packed := path + storage.PackedSuffix
	packedSize, packedErr := sizer.Size(packed)
	if packedErr != nil {
		if errors.Is(packedErr, storage.ErrNotFound) {
			return 0
		}
		return -1
	}
	var mtime int64
	if rp, ok := fs.(interface{ Root() string }); ok {
		if base := rp.Root(); base != "" {
			if info, statErr := os.Stat(filepath.Join(base, packed)); statErr == nil {
				mtime = info.ModTime().UnixNano()
			}
		}
	}
	hash := fnv.New64a()
	_, _ = fmt.Fprintf(hash, "%d:%d", packedSize, mtime)
	return int64(hash.Sum64())
}

type sessionRow struct {
	Session
	flowSize  int64
	teamSize  int64
	agentSize int64
}

func parseSessionTime(value string) time.Time {
	if value == "" {
		return time.Time{}
	}
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}
	}
	return parsed
}

func formatSessionTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// isIndexBusy reports whether err is SQLite refusing a write because another
// process holds the write lock. A list request treats that as "cache update
// skipped": it still returns the rows it read from disk.
func isIndexBusy(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "sqlite_busy") ||
		strings.Contains(message, "database is locked") ||
		strings.Contains(message, "database table is locked")
}

func (row sessionRow) matchesSizes(flowSize, teamSize int64) bool {
	return flowSize >= 0 && row.flowSize == flowSize && row.teamSize == teamSize
}

func (idx *sessionIndex) loadSessions() (map[string]sessionRow, error) {
	rows, err := idx.db.Query(`SELECT session_id, title, turns, tokens, state, archived, latest_seq,
		updated_at, source, source_ref, flow_size, team_size, agent_size FROM sessions`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]sessionRow{}
	for rows.Next() {
		var row sessionRow
		var archived int
		var updated string
		if err := rows.Scan(&row.ID, &row.Title, &row.Turns, &row.Tokens, &row.State, &archived,
			&row.LatestSeq, &updated, &row.Source, &row.SourceRef, &row.flowSize, &row.teamSize, &row.agentSize); err != nil {
			return nil, err
		}
		row.Archived = archived != 0
		row.UpdatedAt = parseSessionTime(updated)
		out[row.ID] = row
	}
	return out, rows.Err()
}

func (idx *sessionIndex) upsertSession(row sessionRow) error {
	archived := 0
	if row.Archived {
		archived = 1
	}
	_, err := idx.db.Exec(`INSERT INTO sessions
		(session_id, title, turns, tokens, state, archived, latest_seq, updated_at, source, source_ref, flow_size, team_size, agent_size)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(session_id) DO UPDATE SET
			title=excluded.title, turns=excluded.turns, tokens=excluded.tokens, state=excluded.state,
			archived=excluded.archived, latest_seq=excluded.latest_seq, updated_at=excluded.updated_at,
			source=excluded.source, source_ref=excluded.source_ref, flow_size=excluded.flow_size,
			team_size=excluded.team_size, agent_size=excluded.agent_size`,
		row.ID, row.Title, row.Turns, row.Tokens, string(row.State), archived, row.LatestSeq,
		formatSessionTime(row.UpdatedAt), row.Source, row.SourceRef, row.flowSize, row.teamSize, row.agentSize)
	return err
}

func deleteSessionIndexRows(ctx context.Context, tx *sql.Tx, sessionID string) error {
	for _, query := range []string{
		`DELETE FROM event_search WHERE session_id = ?`,
		`DELETE FROM events WHERE session_id = ?`,
		`DELETE FROM event_state WHERE session_id = ?`,
		`DELETE FROM sessions WHERE session_id = ?`,
	} {
		if _, err := tx.ExecContext(ctx, query, sessionID); err != nil {
			return err
		}
	}
	return nil
}

// syncSummaries refreshes the sessions table from the session directories,
// preserving the original lazy behavior: unchanged logs are not parsed again,
// archived sessions are read once (or skipped entirely by ListActive), and a
// pending-only list does not resurrect at-rest sessions.
func (idx *sessionIndex) syncSummaries(fs storage.FileStore, dir string, opts listOptions) ([]Session, error) {
	top, err := fs.List(dir)
	if err != nil {
		return nil, err
	}
	cached, err := idx.loadSessions()
	if err != nil {
		return nil, err
	}
	sizer, _ := fs.(storage.FileReaderAt)
	disk := map[string]bool{}
	var sessions []Session
	for _, name := range top {
		sessionDir := dir + "/" + name
		children, childErr := fs.List(sessionDir)
		if childErr != nil || len(children) == 0 {
			continue
		}
		disk[name] = true
		archived := fs.Exists(sessionDir + "/" + ArchiveMarker)
		if opts.skipArchived && archived {
			continue
		}
		row, hasRow := cached[name]
		if hasRow && row.Archived {
			// Archived conversations are immutable: answer from the row without
			// touching the directory or the logs. SetArchived is the authority
			// for an archive change, so a stale marker on disk does not undo it.
			if !opts.pendingOnly || pendingState(row.State) {
				sessions = append(sessions, row.Session)
			}
			continue
		}
		flowSize := sessionFileSignature(fs, sizer, sessionDir+"/flow.jsonl")
		teamSize := sessionFileSignature(fs, sizer, sessionDir+"/team.jsonl")
		if hasRow && row.matchesSizes(flowSize, teamSize) {
			if row.Archived != archived {
				row.Archived = archived
				if err := idx.upsertSession(row); err != nil && !isIndexBusy(err) {
					return nil, err
				}
			}
			if !opts.pendingOnly || pendingState(row.State) {
				sessions = append(sessions, row.Session)
			}
			continue
		}
		session, ok := readSession(fs, name, sessionDir)
		if !ok {
			continue
		}
		row = sessionRow{Session: session, flowSize: flowSize, teamSize: teamSize}
		if err := idx.upsertSession(row); err != nil && !isIndexBusy(err) {
			return nil, err
		}
		if opts.pendingOnly && !pendingState(session.State) {
			continue
		}
		sessions = append(sessions, session)
	}
	// Drop rows for sessions that no longer exist on disk.
	var stale []string
	for id := range cached {
		if !disk[id] {
			stale = append(stale, id)
		}
	}
	if len(stale) > 0 {
		tx, err := idx.db.BeginTx(context.Background(), nil)
		if err != nil {
			if isIndexBusy(err) {
				tx = nil
			} else {
				return nil, err
			}
		}
		if tx != nil {
			busy := false
			for _, id := range stale {
				if err := deleteSessionIndexRows(context.Background(), tx, id); err != nil {
					_ = tx.Rollback()
					if isIndexBusy(err) {
						busy = true
						break
					}
					return nil, err
				}
			}
			if !busy {
				if err := tx.Commit(); err != nil && !isIndexBusy(err) {
					return nil, err
				}
			}
		}
	}
	sort.Slice(sessions, func(i, j int) bool {
		return sessions[i].UpdatedAt.After(sessions[j].UpdatedAt)
	})
	return sessions, nil
}

// SetArchived records an archive change without re-reading the conversation.
// The archive endpoint calls it so the next list does not have to look at the
// directory to learn what it already knows.
func SetArchived(fs storage.FileStore, id string, archived bool) {
	indexMu.Lock()
	defer indexMu.Unlock()

	idx, err := openSessionIndex(fs)
	if err != nil {
		return
	}
	defer func() { _ = idx.Close() }()
	value := 0
	if archived {
		value = 1
	}
	_, _ = idx.db.Exec(`UPDATE sessions SET archived = ? WHERE session_id = ?`, value, id)
}

type indexedEvent struct {
	Seq           int64           `json:"seq"`
	EventID       string          `json:"event_id"`
	Type          string          `json:"type"`
	FlowTurnID    string          `json:"flow_turn_id"`
	TeamSessionID string          `json:"team_session_id"`
	TeamTurnID    string          `json:"team_turn_id"`
	TeamID        string          `json:"team_id"`
	CallID        string          `json:"call_id"`
	CallTurnID    string          `json:"call_turn_id"`
	CallType      string          `json:"call_type"`
	CreatedAt     time.Time       `json:"created_at"`
	Payload       json.RawMessage `json:"payload"`
}

func readLayerForIndex(fs storage.FileStore, path string) []indexedEvent {
	data, err := fs.Read(path)
	if err != nil {
		if !errors.Is(err, storage.ErrNotFound) {
			return nil
		}
		packed, packedErr := storage.Unpack(fs, path+storage.PackedSuffix)
		if packedErr != nil {
			return nil
		}
		data = packed
	}
	var events []indexedEvent
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var event indexedEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			continue
		}
		events = append(events, event)
	}
	return events
}

// eventText extracts searchable string values from an event payload, capped to
// keep huge tool outputs from dominating the index.
func eventText(event indexedEvent) string {
	const maxRunes = 8000
	parts := make([]string, 0, 8)
	used := 0
	add := func(value string) {
		value = strings.TrimSpace(value)
		if value == "" || used >= maxRunes {
			return
		}
		if runes := []rune(value); len(runes) > maxRunes-used {
			value = string(runes[:maxRunes-used])
		}
		used += len([]rune(value))
		parts = append(parts, value)
	}
	add(event.Type)
	if len(event.Payload) > 0 {
		var decoded any
		if json.Unmarshal(event.Payload, &decoded) == nil {
			var walk func(value any)
			walk = func(value any) {
				switch typed := value.(type) {
				case string:
					add(typed)
				case []any:
					for _, item := range typed {
						walk(item)
					}
				case map[string]any:
					keys := make([]string, 0, len(typed))
					for key := range typed {
						keys = append(keys, key)
					}
					sort.Strings(keys)
					for _, key := range keys {
						walk(typed[key])
					}
				}
			}
			walk(decoded)
		}
	}
	return strings.Join(parts, " ")
}

func (idx *sessionIndex) indexSessionEvents(ctx context.Context, fs storage.FileStore, name, sessionDir string, sizes [3]int64) error {
	tx, err := idx.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM event_search WHERE session_id = ?`, name); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM events WHERE session_id = ?`, name); err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT OR REPLACE INTO events
		(session_id, layer, seq, event_id, type, created_at, flow_turn_id, team_session_id, team_turn_id,
		 team_id, call_id, call_turn_id, call_type, text)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }()
	searchStmt, err := tx.PrepareContext(ctx, `INSERT INTO event_search (tokens, session_id, layer, seq, token_count) VALUES (?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer func() { _ = searchStmt.Close() }()
	layers := []struct {
		layer string
		file  string
	}{
		{"flow", "flow.jsonl"},
		{"team", "team.jsonl"},
		{"agent", "agent.jsonl"},
	}
	for _, layer := range layers {
		events := readLayerForIndex(fs, sessionDir+"/"+layer.file)
		for _, event := range events {
			text := eventText(event)
			if _, err := stmt.ExecContext(ctx,
				name, layer.layer, event.Seq, event.EventID, event.Type, formatSessionTime(event.CreatedAt),
				event.FlowTurnID, event.TeamSessionID, event.TeamTurnID, event.TeamID,
				event.CallID, event.CallTurnID, string(event.CallType), text); err != nil {
				return err
			}
			tokens := searchtext.Tokens(text)
			if len(tokens) == 0 {
				continue
			}
			if _, err := searchStmt.ExecContext(ctx, strings.Join(tokens, " "),
				name, layer.layer, event.Seq, len(tokens)); err != nil {
				return err
			}
		}
	}
	if err := stmt.Close(); err != nil {
		return err
	}
	if err := searchStmt.Close(); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO event_state (session_id, flow_size, team_size, agent_size)
		VALUES (?,?,?,?) ON CONFLICT(session_id) DO UPDATE SET
		flow_size=excluded.flow_size, team_size=excluded.team_size, agent_size=excluded.agent_size`,
		name, sizes[0], sizes[1], sizes[2]); err != nil {
		return err
	}
	return tx.Commit()
}

// syncEvents refreshes the event index from the session logs. A non-empty
// onlySession limits the work to that session so a targeted search does not
// re-scan every conversation in the workspace.
func (idx *sessionIndex) syncEvents(ctx context.Context, fs storage.FileStore, dir, onlySession string) error {
	onlySession = strings.TrimSpace(onlySession)
	top, err := fs.List(dir)
	if err != nil {
		return err
	}
	sizer, _ := fs.(storage.FileReaderAt)
	states := map[string][3]int64{}
	rows, err := idx.db.QueryContext(ctx, `SELECT session_id, flow_size, team_size, agent_size FROM event_state`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		var sizes [3]int64
		if err := rows.Scan(&id, &sizes[0], &sizes[1], &sizes[2]); err != nil {
			_ = rows.Close()
			return err
		}
		states[id] = sizes
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	onDisk := map[string]bool{}
	for _, name := range top {
		sessionDir := dir + "/" + name
		children, childErr := fs.List(sessionDir)
		if childErr != nil || len(children) == 0 {
			continue
		}
		onDisk[name] = true
		if onlySession != "" && name != onlySession {
			continue
		}
		sizes := [3]int64{
			sessionFileSignature(fs, sizer, sessionDir+"/flow.jsonl"),
			sessionFileSignature(fs, sizer, sessionDir+"/team.jsonl"),
			sessionFileSignature(fs, sizer, sessionDir+"/agent.jsonl"),
		}
		if prev, ok := states[name]; ok && prev == sizes {
			continue
		}
		if err := idx.indexSessionEvents(ctx, fs, name, sessionDir, sizes); err != nil {
			return err
		}
	}
	var stale []string
	for id := range states {
		if onlySession != "" && id != onlySession {
			continue
		}
		if !onDisk[id] {
			stale = append(stale, id)
		}
	}
	for _, id := range stale {
		tx, err := idx.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		for _, query := range []string{
			`DELETE FROM event_search WHERE session_id = ?`,
			`DELETE FROM events WHERE session_id = ?`,
			`DELETE FROM event_state WHERE session_id = ?`,
		} {
			if _, err := tx.ExecContext(ctx, query, id); err != nil {
				_ = tx.Rollback()
				return err
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// EventHit is one matching chat event.
type EventHit struct {
	SessionID    string    `json:"session_id"`
	SessionTitle string    `json:"session_title,omitempty"`
	Layer        string    `json:"layer"`
	Seq          int64     `json:"seq"`
	Type         string    `json:"type"`
	CreatedAt    time.Time `json:"created_at"`
	Snippet      string    `json:"snippet"`
}

// SearchResult is the outcome of a chat-event search.
type SearchResult struct {
	Query string     `json:"query"`
	Hits  []EventHit `json:"hits"`
}

// SearchEvents full-text searches indexed chat events, optionally narrowed to
// one session. It refreshes the session and event indexes from JSONL first.
func SearchEvents(fs storage.FileStore, dir, query, sessionID string, limit int) (SearchResult, error) {
	query = strings.TrimSpace(query)
	result := SearchResult{Query: query, Hits: []EventHit{}}
	tokens := searchtext.Tokens(query)
	if len(tokens) == 0 {
		return result, nil
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	indexMu.Lock()
	defer indexMu.Unlock()

	idx, err := openSessionIndex(fs)
	if err != nil {
		return result, err
	}
	defer func() { _ = idx.Close() }()
	if _, err := idx.syncSummaries(fs, dir, listOptions{}); err != nil {
		return result, err
	}
	ctx := context.Background()
	sessionFilter := strings.TrimSpace(sessionID)
	if err := idx.syncEvents(ctx, fs, dir, sessionFilter); err != nil {
		return result, err
	}
	quoted := make([]string, 0, len(tokens))
	for _, token := range tokens {
		quoted = append(quoted, `"`+strings.ReplaceAll(token, `"`, `""`)+`"`)
	}
	matchQuery := strings.Join(quoted, " AND ")
	args := []any{matchQuery, sessionFilter, sessionFilter, limit}
	sqlQuery := `SELECT e.session_id, e.layer, e.seq, e.type, e.created_at, e.text, COALESCE(s.title, '')
		FROM event_search
		JOIN events e ON e.session_id = event_search.session_id AND e.layer = event_search.layer AND e.seq = event_search.seq
		LEFT JOIN sessions s ON s.session_id = e.session_id
		WHERE event_search MATCH ?
			AND (? = '' OR e.session_id = ?)
		ORDER BY e.created_at DESC, e.seq DESC
		LIMIT ?`
	rows, err := idx.db.QueryContext(ctx, sqlQuery, args...)
	if err != nil {
		return result, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var hit EventHit
		var created, text string
		if err := rows.Scan(&hit.SessionID, &hit.Layer, &hit.Seq, &hit.Type, &created, &text, &hit.SessionTitle); err != nil {
			return result, err
		}
		hit.CreatedAt = parseSessionTime(created)
		hit.Snippet = eventSnippet(text, tokens, 200)
		result.Hits = append(result.Hits, hit)
	}
	return result, rows.Err()
}

func eventSnippet(text string, tokens []string, maxRunes int) string {
	text = strings.Join(strings.Fields(text), " ")
	lower := strings.ToLower(text)
	start := 0
	for _, token := range tokens {
		if idx := strings.Index(lower, token); idx >= 0 {
			start = idx
			break
		}
	}
	runes := []rune(text[start:])
	if len(runes) > maxRunes {
		return string(runes[:maxRunes]) + "…"
	}
	return string(runes)
}

// IndexStats reports the derived session index size after a rebuild.
type IndexStats struct {
	Sessions int  `json:"sessions"`
	Events   int  `json:"events"`
	Terms    int  `json:"terms"`
	Rebuilt  bool `json:"rebuilt"`
}

// ReindexSessions deletes the derived session index and rebuilds it from the
// JSONL logs. The logs are untouched.
func ReindexSessions(fs storage.FileStore, dir string) (IndexStats, error) {
	if rp, ok := fs.(interface{ Root() string }); ok {
		if base := rp.Root(); base != "" {
			path := filepath.Join(base, filepath.FromSlash(IndexDBPath))
			for _, candidate := range []string{path, path + "-wal", path + "-shm"} {
				_ = os.Remove(candidate)
			}
		}
	}
	indexMu.Lock()
	defer indexMu.Unlock()

	idx, err := openSessionIndex(fs)
	if err != nil {
		return IndexStats{}, err
	}
	defer func() { _ = idx.Close() }()
	if _, err := idx.syncSummaries(fs, dir, listOptions{}); err != nil {
		return IndexStats{}, err
	}
	if err := idx.syncEvents(context.Background(), fs, dir, ""); err != nil {
		return IndexStats{}, err
	}
	var stats IndexStats
	for _, item := range []struct {
		table string
		dest  *int
	}{
		{"sessions", &stats.Sessions},
		{"events", &stats.Events},
	} {
		if err := idx.db.QueryRow(`SELECT COUNT(*) FROM ` + item.table).Scan(item.dest); err != nil {
			return IndexStats{}, err
		}
	}
	if err := idx.db.QueryRow(`SELECT COALESCE(SUM(token_count), 0) FROM event_search`).Scan(&stats.Terms); err != nil {
		return IndexStats{}, err
	}
	stats.Rebuilt = true
	return stats, nil
}
