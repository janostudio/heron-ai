package script

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"strings"

	"github.com/heron-ai/heron-engine/internal/storage"
)

// FileStepStore keeps replay records as JSON lines, one file per script.
//
// Line format is append-only so an effectful call can record its intent before
// the effect lands and its result after: a rewrite-in-place store would have to
// seek, and a crash between the two writes is exactly the case this design has
// to survive.
type FileStepStore struct {
	files  storage.FileStore
	prefix string
}

// NewFileStepStore builds a store under prefix (for example "scripts").
func NewFileStepStore(files storage.FileStore, prefix string) *FileStepStore {
	if prefix == "" {
		prefix = "scripts"
	}
	return &FileStepStore{files: files, prefix: prefix}
}

func (s *FileStepStore) filePath(scriptID string) string {
	return path.Join(s.prefix, sanitizeSegment(scriptID)+".jsonl")
}

// Load returns every record for a script, in append order.
func (s *FileStepStore) Load(_ context.Context, scriptID string) ([]StepRecord, error) {
	if s.files == nil || scriptID == "" {
		return nil, nil
	}
	data, err := s.files.Read(s.filePath(scriptID))
	if err != nil {
		if storage.ErrNotFound == err || strings.Contains(err.Error(), "not found") {
			return nil, nil
		}
		return nil, err
	}
	var out []StepRecord
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var rec StepRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			// A corrupt line means the log is not trustworthy. Refusing to replay
			// is safer than guessing: the alternative is re-running an effectful
			// call whose record we cannot read.
			return nil, fmt.Errorf("corrupt replay record: %w", err)
		}
		out = append(out, rec)
	}
	return out, nil
}

// Append writes one record. The write must be durable before it returns: the
// caller has already (or is about to) perform the effect.
func (s *FileStepStore) Append(_ context.Context, scriptID string, rec StepRecord) error {
	if s.files == nil || scriptID == "" {
		return nil
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return s.files.Append(s.filePath(scriptID), append(raw, '\n'))
}

// resultDirectory holds full script outputs that were too large to return to
// the model inline. It lives under the engine's runtime data directory, which
// path-scoped file tools deny; tools.ReadResult is the only reader.
const resultDirectory = ".agents/data/tool-results"

// WriteResult saves body under id and returns its ref and line count.
func (s *FileStepStore) WriteResult(_ context.Context, id, body string) (string, int, error) {
	if s.files == nil {
		return "", 0, fmt.Errorf("result store is not configured")
	}
	digest := sha256.Sum256([]byte(body))
	name := sanitizeSegment(id) + "-" + hex.EncodeToString(digest[:6]) + ".txt"
	ref := path.Join(resultDirectory, name)
	if err := s.files.Write(ref, []byte(body)); err != nil {
		return "", 0, err
	}
	lines := 0
	if body != "" {
		lines = strings.Count(body, "\n") + 1
		if strings.HasSuffix(body, "\n") {
			lines--
		}
	}
	return ref, lines, nil
}

// ReadResult returns one bounded slice of a saved result. Refs are validated to
// stay inside resultDirectory; offsets are snapped to UTF-8 boundaries.
func (s *FileStepStore) ReadResult(_ context.Context, ref string, offset, maxBytes int) (string, int, int, error) {
	clean := path.Clean(strings.TrimSpace(ref))
	if !strings.HasPrefix(clean, resultDirectory+"/") || clean == resultDirectory {
		return "", 0, 0, fmt.Errorf("invalid result ref %q", ref)
	}
	if s.files == nil {
		return "", 0, 0, fmt.Errorf("result store is not configured")
	}
	data, err := s.files.Read(clean)
	if err != nil {
		return "", 0, 0, err
	}
	total := len(data)
	if offset < 0 {
		offset = 0
	}
	if offset > total {
		offset = total
	}
	for offset < total && !utf8Start(data[offset]) {
		offset++
	}
	if maxBytes <= 0 {
		maxBytes = DefaultResultReadBytes
	}
	if maxBytes > MaxResultReadBytes {
		maxBytes = MaxResultReadBytes
	}
	end := offset + maxBytes
	if end > total {
		end = total
	}
	for end < total && end > offset && !utf8Start(data[end]) {
		end--
	}
	return string(data[offset:end]), total, end, nil
}

// sanitizeSegment keeps a script id from becoming a path. Ids are generated from
// a hash and are already safe, but the store is also usable from tests that pass
// arbitrary strings.
func sanitizeSegment(id string) string {
	var b strings.Builder
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "unknown"
	}
	return b.String()
}
