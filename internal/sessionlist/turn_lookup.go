package sessionlist

import (
	"context"
	"database/sql"
	"errors"

	"github.com/heron-ai/heron-engine/internal/storage"
)

// TurnRange is one turn's byte range inside the session's event timeline:
// what the per-layer offset index reads for a turn without loading the log.
//
// TurnIDs names the flow turns that belong to the same root (the user-visible
// turn and the turns it started): a byte range can hold events of a sibling
// turn, so the reader keeps only the events of these turns, the same membership
// the folding path groups by.
type TurnRange struct {
	FirstSeq int64
	LastSeq  int64
	Root     string
	TurnIDs  []string
}

// SessionStateRow is the derived row of one session: the fields the list
// shows, folded once by syncEvents and stored in session_state.
type SessionStateRow struct {
	LastSeq       int64
	Status        string
	Interrupted   bool
	RecoveryCount int
	Tokens        int64
	Turns         int
}

// derivedIndexReady reports whether the derived tables describe the session's
// current logs: the index carries a session_state row and the change-detection
// signatures recorded at sync time still match all three layer files on disk.
//
// All three layers count: team.jsonl and agent.jsonl carry the team/call events
// the interrupted flag and the token totals fold from, so a session whose flow
// log is unchanged but whose team log grew must not be answered from the index.
// The recorded values are the same sessionFileSignature the event index compares
// (not a bare size), so a packed archive's mtime counts too.
func derivedIndexReady(idx *sessionIndex, fs storage.FileStore, id, dir string) bool {
	var recorded [3]int64
	err := idx.db.QueryRow(`SELECT flow_size, team_size, agent_size FROM session_state WHERE session_id = ?`, id).
		Scan(&recorded[0], &recorded[1], &recorded[2])
	if err != nil {
		return false
	}
	sizer, _ := fs.(storage.FileReaderAt)
	if sizer == nil {
		return false
	}
	names := [3]string{"flow.jsonl", "team.jsonl", "agent.jsonl"}
	for i, name := range names {
		if recorded[i] < 0 {
			return false
		}
		if sessionFileSignature(fs, sizer, dir+"/"+name) != recorded[i] {
			return false
		}
	}
	return true
}

// ensureDerivedSession refreshes one session's derived rows from its logs when
// the stored signatures no longer match what is on disk, and reports whether
// the index now answers for it. The refresh reuses the envelope-only layer
// decoder the search index uses and writes only turn_index/session_state, so an
// idle session pays the read once and later requests answer from the index
// instead of replaying the whole log.
func ensureDerivedSession(ctx context.Context, idx *sessionIndex, fs storage.FileStore, id, dir string) (bool, error) {
	if derivedIndexReady(idx, fs, id, dir) {
		return true, nil
	}
	sizer, _ := fs.(storage.FileReaderAt)
	if sizer == nil {
		return false, nil
	}
	sizes := [3]int64{
		sessionFileSignature(fs, sizer, dir+"/flow.jsonl"),
		sessionFileSignature(fs, sizer, dir+"/team.jsonl"),
		sessionFileSignature(fs, sizer, dir+"/agent.jsonl"),
	}
	flowEvents := readLayerForIndex(fs, dir+"/flow.jsonl")
	if len(flowEvents) == 0 {
		return false, nil
	}
	teamEvents := readLayerForIndex(fs, dir+"/team.jsonl")
	agentEvents := readLayerForIndex(fs, dir+"/agent.jsonl")
	tx, err := idx.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	for _, query := range []string{
		`DELETE FROM turn_index WHERE session_id = ?`,
		`DELETE FROM session_state WHERE session_id = ?`,
	} {
		if _, err := tx.ExecContext(ctx, query, id); err != nil {
			_ = tx.Rollback()
			return false, err
		}
	}
	if err := writeDerivedIndex(ctx, tx, id, sizes, flowEvents, teamEvents, agentEvents); err != nil {
		_ = tx.Rollback()
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return derivedIndexReady(idx, fs, id, dir), nil
}

// readSessionStateRow reads one session_state row into its struct.
func readSessionStateRow(idx *sessionIndex, id string) (SessionStateRow, bool, error) {
	var row SessionStateRow
	var interrupted int
	err := idx.db.QueryRow(`SELECT last_seq, status, interrupted, recovery_count, tokens, turns FROM session_state WHERE session_id = ?`, id).
		Scan(&row.LastSeq, &row.Status, &interrupted, &row.RecoveryCount, &row.Tokens, &row.Turns)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return SessionStateRow{}, false, nil
		}
		return SessionStateRow{}, false, err
	}
	row.Interrupted = interrupted != 0
	return row, true, nil
}

// TurnRangeFor answers one turn's timeline range from turn_index. ok is false
// when the index is missing, stale, or knows no such turn (a recalled turn is
// never written to turn_index), in which case the caller keeps its folding path.
func TurnRangeFor(fs storage.FileStore, id, turnID string) (TurnRange, bool) {
	if fs == nil || turnID == "" {
		return TurnRange{}, false
	}
	if err := storage.ValidatePathSegment("session id", id); err != nil {
		return TurnRange{}, false
	}
	indexMu.Lock()
	defer indexMu.Unlock()
	idx, err := openSessionIndexWithTimeout(fs, listIndexBusyTimeout)
	if err != nil {
		return TurnRange{}, false
	}
	defer func() { _ = idx.Close() }()
	dir := SessionsDir + "/" + id
	if ready, _ := ensureDerivedSession(context.Background(), idx, fs, id, dir); !ready {
		return TurnRange{}, false
	}
	var rangeRow TurnRange
	err = idx.db.QueryRow(`SELECT root FROM turn_index WHERE session_id = ? AND turn_id = ?`, id, turnID).
		Scan(&rangeRow.Root)
	if err != nil {
		return TurnRange{}, false
	}
	// The whole group: every turn that shares this root (the user turn and the
	// turns it started) contributes events, and the range spans all of them —
	// the same membership the folding path groups by.
	rows, err := idx.db.Query(`SELECT turn_id, first_seq, last_seq FROM turn_index WHERE session_id = ? AND root = ? ORDER BY turn_id`, id, rangeRow.Root)
	if err != nil {
		return TurnRange{}, false
	}
	for rows.Next() {
		var member string
		var first, last int64
		if err := rows.Scan(&member, &first, &last); err != nil {
			_ = rows.Close()
			return TurnRange{}, false
		}
		rangeRow.TurnIDs = append(rangeRow.TurnIDs, member)
		if first > 0 && (rangeRow.FirstSeq == 0 || first < rangeRow.FirstSeq) {
			rangeRow.FirstSeq = first
		}
		if last > rangeRow.LastSeq {
			rangeRow.LastSeq = last
		}
	}
	if err := rows.Close(); err != nil {
		return TurnRange{}, false
	}
	if len(rangeRow.TurnIDs) == 0 || rangeRow.FirstSeq == 0 || rangeRow.LastSeq < rangeRow.FirstSeq {
		return TurnRange{}, false
	}
	return rangeRow, true
}

// SessionStateFor answers one session's derived row, refreshing its derived
// rows from the logs first when the stored signatures are stale. ok is false
// only when no usable derived row can be produced (missing logs, unreadable
// store): the caller's folding path stays the answer then.
func SessionStateFor(fs storage.FileStore, id string) (SessionStateRow, bool) {
	if fs == nil || id == "" {
		return SessionStateRow{}, false
	}
	if err := storage.ValidatePathSegment("session id", id); err != nil {
		return SessionStateRow{}, false
	}
	indexMu.Lock()
	defer indexMu.Unlock()
	idx, err := openSessionIndexWithTimeout(fs, listIndexBusyTimeout)
	if err != nil {
		return SessionStateRow{}, false
	}
	defer func() { _ = idx.Close() }()
	dir := SessionsDir + "/" + id
	if ready, _ := ensureDerivedSession(context.Background(), idx, fs, id, dir); !ready {
		return SessionStateRow{}, false
	}
	row, ok, _ := readSessionStateRow(idx, id)
	return row, ok
}

// SessionStatesFor answers several sessions' derived rows over one index
// connection, refreshing the stale ones first. Sessions left out of the map
// have no usable derived row; the caller keeps its live folding path for them.
func SessionStatesFor(fs storage.FileStore, ids []string) map[string]SessionStateRow {
	out := make(map[string]SessionStateRow, len(ids))
	if fs == nil || len(ids) == 0 {
		return out
	}
	indexMu.Lock()
	defer indexMu.Unlock()
	idx, err := openSessionIndexWithTimeout(fs, listIndexBusyTimeout)
	if err != nil {
		return out
	}
	defer func() { _ = idx.Close() }()
	ctx := context.Background()
	for _, id := range ids {
		if id == "" || storage.ValidatePathSegment("session id", id) != nil {
			continue
		}
		dir := SessionsDir + "/" + id
		ready, err := ensureDerivedSession(ctx, idx, fs, id, dir)
		if err != nil {
			// Another process holds the index write lock: stop instead of
			// paying the busy timeout once per session; the caller keeps its
			// live fold for the sessions left out.
			if isIndexBusy(err) {
				return out
			}
			continue
		}
		if !ready {
			continue
		}
		row, ok, err := readSessionStateRow(idx, id)
		if err != nil {
			if isIndexBusy(err) {
				return out
			}
			continue
		}
		if ok {
			out[id] = row
		}
	}
	return out
}

// ctxBackground is the context the index reads run under: they answer a
// request but the rows are derived data, so a cancelled request context does
// not have to abort the read midway.
var _ = context.Background
