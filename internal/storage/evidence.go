package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// EvidenceStore persists Flow-scope SharedRecords in evidence.jsonl.
// Tool output and internal execution events do not belong here unless they
// have been promoted to a SharedRecord by the runtime.
type EvidenceStore interface {
	Publish(ctx context.Context, sessionID string, record types.SharedRecord) error
	Get(ctx context.Context, sessionID string, recordID string) (*types.SharedRecord, error)
	List(ctx context.Context, sessionID string, scope types.RecordScope) ([]types.SharedRecord, error)
}

// JSONLEvidenceStore is an append-only evidence store. It keeps the complete
// record history, including superseded and invalidated records; callers can
// decide which status is active.
type JSONLEvidenceStore struct {
	fileStore FileStore
	mu        sync.Mutex
}

func NewJSONLEvidenceStore(fileStore FileStore) *JSONLEvidenceStore {
	return &JSONLEvidenceStore{fileStore: fileStore}
}

func (s *JSONLEvidenceStore) Publish(ctx context.Context, sessionID string, record types.SharedRecord) error {
	if err := contextErr(ctx); err != nil {
		return err
	}
	if err := ValidatePathSegment("session id", sessionID); err != nil {
		return err
	}
	if strings.TrimSpace(record.RecordID) == "" {
		return errors.New("record id is required")
	}
	if strings.TrimSpace(record.Name) == "" {
		return errors.New("record name is required")
	}
	if record.Status == "" {
		record.Status = types.RecordActive
	}
	if record.Revision <= 0 {
		record.Revision = 1
	}
	if record.CreatedAt.IsZero() {
		record.CreatedAt = now()
	}

	data, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("marshal evidence record: %w", err)
	}
	data = append(data, '\n')

	s.mu.Lock()
	defer s.mu.Unlock()
	path := filepath.Join(".agents", "data", "sessions", sessionID, "evidence.jsonl")
	offset := int64(0)
	if sizer, ok := s.fileStore.(FileReaderAt); ok {
		if size, err := sizer.Size(path); err == nil {
			offset = size
		}
	}
	if err := s.fileStore.Append(path, data); err != nil {
		return fmt.Errorf("append evidence record: %w", err)
	}
	// The record's byte range travels beside the log: a reader of one record
	// then reads that range instead of the whole evidence log.
	_ = appendLayerIndexRecord(s.fileStore, path, LayerIndex{Seq: int64(record.Revision), Offset: offset, Length: int64(len(data))})
	return nil
}

func (s *JSONLEvidenceStore) Get(ctx context.Context, sessionID string, recordID string) (*types.SharedRecord, error) {
	if err := contextErr(ctx); err != nil {
		return nil, err
	}
	if strings.TrimSpace(recordID) == "" {
		return nil, errors.New("record id is required")
	}

	records, err := s.listAll(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	for i := len(records) - 1; i >= 0; i-- {
		if records[i].RecordID == recordID {
			record := records[i]
			return &record, nil
		}
	}
	return nil, ErrNotFound
}

func (s *JSONLEvidenceStore) List(ctx context.Context, sessionID string, scope types.RecordScope) ([]types.SharedRecord, error) {
	records, err := s.listAll(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if scope == "" {
		return records, nil
	}

	filtered := make([]types.SharedRecord, 0, len(records))
	for _, record := range records {
		if record.Scope == scope {
			filtered = append(filtered, record)
		}
	}
	return filtered, nil
}

func (s *JSONLEvidenceStore) listAll(ctx context.Context, sessionID string) ([]types.SharedRecord, error) {
	if err := contextErr(ctx); err != nil {
		return nil, err
	}
	if err := ValidatePathSegment("session id", sessionID); err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	path := filepath.Join(".agents", "data", "sessions", sessionID, "evidence.jsonl")
	// With the byte-range index the records are read page by page through
	// ReadRange; a log written before the index (or interrupted mid-write)
	// falls back to reading the whole file, exactly as before.
	if ranged, indexed, err := ReadLayerEventBytes(context.Background(), s.fileStore, path, 0, int64(^uint64(0)>>1)); err == nil && indexed && len(ranged) > 0 {
		records := make([]types.SharedRecord, 0, len(ranged))
		for _, line := range ranged {
			var record types.SharedRecord
			if err := json.Unmarshal(line, &record); err != nil {
				return nil, fmt.Errorf("decode evidence record: %w", err)
			}
			records = append(records, record)
		}
		return records, nil
	}
	data, err := s.fileStore.Read(path)
	if err != nil {
		return nil, err
	}

	content := string(data)
	lines := strings.Split(content, "\n")
	if len(content) > 0 && !strings.HasSuffix(content, "\n") {
		lines = lines[:len(lines)-1]
	}

	records := make([]types.SharedRecord, 0)
	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		var record types.SharedRecord
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			return nil, fmt.Errorf("decode evidence record: %w", err)
		}
		records = append(records, record)
	}
	if len(records) == 0 {
		return nil, ErrNotFound
	}
	return records, nil
}
