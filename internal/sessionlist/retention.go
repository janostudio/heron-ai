package sessionlist

import (
	"context"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/storage"
)

// SearchPruneReport reports what pruning the full-text index removed (or, for
// a dry run, would remove).
type SearchPruneReport struct {
	Sessions int  `json:"sessions"`
	Events   int  `json:"events"`
	DryRun   bool `json:"dry_run"`
	Vacuumed bool `json:"vacuumed"`
}

// PruneArchivedEvents drops the event and full-text rows of archived sessions
// whose archive marker is older than cutoff. The session summary row stays so
// the conversation remains in the list; only its event search history is
// removed. event_state is kept so the next incremental sync does not index the
// pruned session again unless its logs change.
func PruneArchivedEvents(fs storage.FileStore, dir string, cutoff time.Time, dryRun bool) (SearchPruneReport, error) {
	report := SearchPruneReport{DryRun: dryRun}
	if fs == nil || !fs.Exists(IndexDBPath) {
		return report, nil
	}
	indexMu.Lock()
	defer indexMu.Unlock()
	idx, err := openSessionIndex(fs)
	if err != nil {
		return report, err
	}
	defer func() { _ = idx.Close() }()

	names, err := fs.List(dir)
	if err != nil {
		return report, err
	}
	var selected []string
	for _, name := range names {
		if strings.TrimSpace(name) == "" {
			continue
		}
		marker := dir + "/" + name + "/" + ArchiveMarker
		if !fs.Exists(marker) {
			continue
		}
		data, readErr := fs.Read(marker)
		if readErr != nil {
			continue
		}
		archivedAt, parseErr := time.Parse(time.RFC3339, strings.TrimSpace(string(data)))
		if parseErr != nil || !archivedAt.Before(cutoff) {
			continue
		}
		var events int
		if err := idx.db.QueryRow(`SELECT COUNT(*) FROM events WHERE session_id = ?`, name).Scan(&events); err != nil {
			return report, err
		}
		if events == 0 {
			continue
		}
		report.Sessions++
		report.Events += events
		selected = append(selected, name)
	}
	if dryRun || len(selected) == 0 {
		return report, nil
	}
	tx, err := idx.db.BeginTx(context.Background(), nil)
	if err != nil {
		return report, err
	}
	for _, name := range selected {
		if _, err := tx.ExecContext(context.Background(), `DELETE FROM event_search WHERE session_id = ?`, name); err != nil {
			_ = tx.Rollback()
			return report, err
		}
		if _, err := tx.ExecContext(context.Background(), `DELETE FROM events WHERE session_id = ?`, name); err != nil {
			_ = tx.Rollback()
			return report, err
		}
	}
	if err := tx.Commit(); err != nil {
		return report, err
	}
	if err := idx.vacuum(); err != nil {
		return report, err
	}
	report.Vacuumed = true
	return report, nil
}

// DeleteSessionIndex removes every index row of one session. It does nothing
// when the derived database does not exist yet.
func DeleteSessionIndex(fs storage.FileStore, sessionID string) error {
	if fs == nil || !fs.Exists(IndexDBPath) {
		return nil
	}
	if err := storage.ValidatePathSegment("session id", sessionID); err != nil {
		return err
	}
	indexMu.Lock()
	defer indexMu.Unlock()
	idx, err := openSessionIndex(fs)
	if err != nil {
		return err
	}
	defer func() { _ = idx.Close() }()
	tx, err := idx.db.BeginTx(context.Background(), nil)
	if err != nil {
		return err
	}
	if err := deleteSessionIndexRows(context.Background(), tx, sessionID); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// VacuumIndex rebuilds the derived database file to reclaim free pages.
func VacuumIndex(fs storage.FileStore) error {
	if fs == nil || !fs.Exists(IndexDBPath) {
		return nil
	}
	indexMu.Lock()
	defer indexMu.Unlock()
	idx, err := openSessionIndex(fs)
	if err != nil {
		return err
	}
	defer func() { _ = idx.Close() }()
	return idx.vacuum()
}

func (idx *sessionIndex) vacuum() error {
	if idx == nil || !idx.persistent {
		return nil
	}
	if _, err := idx.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		return err
	}
	_, err := idx.db.Exec(`VACUUM`)
	return err
}
