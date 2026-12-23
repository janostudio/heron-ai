package agent

import (
	"context"

	"github.com/heron-ai/heron-engine/internal/storage"
)

// SessionCleaner removes the per-session artifacts that only exist to serve a
// live conversation: cached transcripts, resume checkpoints, durable task
// records, the session temporary directory and the session-scoped State
// blocks. Archiving and deleting a session run this so nothing outlives the
// conversation it belongs to.
type SessionCleaner struct {
	Files       storage.FileStore
	Checkpoints *FileCheckpointStore
	Transcripts *FileTranscriptStore
	Tasks       *FileToolTaskStore
}

// CleanSession deletes the derived artifacts of flowSessionID. A missing
// artifact is success.
func (c *SessionCleaner) CleanSession(ctx context.Context, flowSessionID string) error {
	if c == nil {
		return nil
	}
	if err := storage.ValidatePathSegment("session id", flowSessionID); err != nil {
		return err
	}
	if c.Transcripts != nil {
		if _, err := c.Transcripts.DeleteSession(ctx, flowSessionID); err != nil {
			return err
		}
	}
	if c.Checkpoints != nil {
		if _, err := c.Checkpoints.DeleteSession(ctx, flowSessionID); err != nil {
			return err
		}
	}
	if c.Tasks != nil {
		if _, err := c.Tasks.DeleteSession(ctx, flowSessionID); err != nil {
			return err
		}
	}
	if c.Files != nil {
		if err := storage.RemoveSessionTmp(c.Files, flowSessionID); err != nil {
			return err
		}
		if err := storage.RemoveSessionArtifactDir(c.Files, flowSessionID, "agent-state"); err != nil {
			return err
		}
	}
	return nil
}
