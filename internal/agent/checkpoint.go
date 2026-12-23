package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

var ErrCheckpointNotFound = errors.New("agent checkpoint not found")

type FileCheckpointStore struct {
	files storage.FileStore
	mu    sync.Mutex
}

func NewFileCheckpointStore(files storage.FileStore) *FileCheckpointStore {
	return &FileCheckpointStore{files: files}
}

func (s *FileCheckpointStore) Save(ctx context.Context, checkpoint types.AgentCheckpoint) error {
	if err := contextErr(ctx); err != nil {
		return err
	}
	if s == nil || s.files == nil {
		return errors.New("checkpoint file store is not configured")
	}
	if err := storage.ValidateArtifactName("checkpoint id", checkpoint.ID); err != nil {
		return errors.New("checkpoint id is required")
	}
	dir, err := storage.SessionArtifactDir(checkpoint.FlowSessionID, "checkpoints")
	if err != nil {
		return fmt.Errorf("checkpoint session: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := json.MarshalIndent(checkpoint, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal agent checkpoint: %w", err)
	}
	return s.files.Write(filepath.Join(dir, checkpoint.ID+".json"), data)
}

func (s *FileCheckpointStore) Load(ctx context.Context, id string) (*types.AgentCheckpoint, error) {
	if err := contextErr(ctx); err != nil {
		return nil, err
	}
	if s == nil || s.files == nil {
		return nil, errors.New("checkpoint file store is not configured")
	}
	if err := storage.ValidateArtifactName("checkpoint id", id); err != nil {
		return nil, errors.New("checkpoint id is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	path, err := s.findPathLocked(id)
	if err != nil {
		return nil, err
	}
	data, err := s.files.Read(path)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil, ErrCheckpointNotFound
		}
		return nil, err
	}
	var checkpoint types.AgentCheckpoint
	if err := json.Unmarshal(data, &checkpoint); err != nil {
		return nil, fmt.Errorf("decode agent checkpoint: %w", err)
	}
	return &checkpoint, nil
}

func (s *FileCheckpointStore) List(ctx context.Context) ([]types.AgentCheckpoint, error) {
	if err := contextErr(ctx); err != nil {
		return nil, err
	}
	if s == nil || s.files == nil {
		return nil, errors.New("checkpoint file store is not configured")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	checkpoints, err := s.listLocked()
	if err != nil {
		return nil, err
	}
	sort.SliceStable(checkpoints, func(i, j int) bool {
		return checkpoints[i].UpdatedAt.Before(checkpoints[j].UpdatedAt)
	})
	return checkpoints, nil
}

func (s *FileCheckpointStore) Delete(ctx context.Context, id string) error {
	if err := contextErr(ctx); err != nil {
		return err
	}
	if s == nil || s.files == nil {
		return errors.New("checkpoint file store is not configured")
	}
	if err := storage.ValidateArtifactName("checkpoint id", id); err != nil {
		return errors.New("checkpoint id is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	path, err := s.findPathLocked(id)
	if errors.Is(err, ErrCheckpointNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.files.Delete(path)
}

// findPathLocked locates a checkpoint by id across session trees. The id is
// its agent turn id and does not carry the flow session id, so the lookup
// walks the session directories and returns the first directory that has it.
func (s *FileCheckpointStore) findPathLocked(id string) (string, error) {
	sessions, err := s.files.List(".agents/data/sessions")
	if err != nil {
		return "", err
	}
	for _, sessionID := range sessions {
		if err := storage.ValidatePathSegment("session id", sessionID); err != nil {
			continue
		}
		path := filepath.Join(".agents/data/sessions", sessionID, "checkpoints", id+".json")
		if s.files.Exists(path) {
			return path, nil
		}
	}
	return "", ErrCheckpointNotFound
}

func (s *FileCheckpointStore) listLocked() ([]types.AgentCheckpoint, error) {
	sessions, err := s.files.List(".agents/data/sessions")
	if err != nil {
		return nil, err
	}
	checkpoints := make([]types.AgentCheckpoint, 0, 8)
	for _, sessionID := range sessions {
		if err := storage.ValidatePathSegment("session id", sessionID); err != nil {
			continue
		}
		dir := filepath.Join(".agents/data/sessions", sessionID, "checkpoints")
		names, listErr := s.files.List(dir)
		if listErr != nil {
			return nil, listErr
		}
		for _, name := range names {
			if filepath.Ext(name) != ".json" {
				continue
			}
			data, readErr := s.files.Read(filepath.Join(dir, name))
			if readErr != nil {
				continue
			}
			var checkpoint types.AgentCheckpoint
			if err := json.Unmarshal(data, &checkpoint); err != nil {
				return nil, fmt.Errorf("decode agent checkpoint %q: %w", strings.TrimSuffix(name, filepath.Ext(name)), err)
			}
			checkpoints = append(checkpoints, checkpoint)
		}
	}
	return checkpoints, nil
}

func newCheckpointID(req types.AgentRequest) string {
	if req.AgentTurnID != "" {
		return req.AgentTurnID
	}
	if req.CallID != "" {
		return req.CallID
	}
	return fmt.Sprintf("agent-%d", time.Now().UnixNano())
}

// isTerminalTurnStatus reports whether a turn has reached a status that
// nothing resumes from. Waiting statuses keep their checkpoint because the
// next request continues from it.
func isTerminalTurnStatus(status types.TurnStatus) bool {
	switch status {
	case types.TurnCompleted, types.TurnFailed, types.TurnCancelled:
		return true
	default:
		return false
	}
}

// DeleteSession deletes every checkpoint stored under one session tree.
func (s *FileCheckpointStore) DeleteSession(ctx context.Context, flowSessionID string) (int, error) {
	if err := contextErr(ctx); err != nil {
		return 0, err
	}
	if s == nil || s.files == nil {
		return 0, errors.New("checkpoint file store is not configured")
	}
	if err := storage.ValidatePathSegment("session id", flowSessionID); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dir, err := storage.SessionArtifactDir(flowSessionID, "checkpoints")
	if err != nil {
		return 0, err
	}
	names, err := s.files.List(dir)
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, name := range names {
		if err := s.files.Delete(filepath.Join(dir, name)); err != nil {
			return removed, err
		}
		removed++
	}
	return removed, nil
}
