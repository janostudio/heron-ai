package definitions

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/heron-ai/heron-engine/internal/config"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// ErrCronNotFound is returned when an update names a cron whose file is not on
// disk.
var ErrCronNotFound = errors.New("cron not found")

// ErrCronConflict is returned when a create names an id that already exists.
var ErrCronConflict = errors.New("cron already exists")

// cronDirFor returns the crons directory under a config root (.agents).
func cronDirFor(root string) string {
	return filepath.Join(root, "crons")
}

// validCronID keeps an id usable as a file name: a path separator or dot could
// escape the crons directory.
func validCronID(id string) bool {
	if id == "" || id == "." || id == ".." {
		return false
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
		default:
			return false
		}
	}
	return true
}

// CreateCron writes .agents/crons/<id>.yml and publishes the reloaded tree.
//
// The file is written first and the reload is the validation: a spec the
// loader refuses is rolled back so the tree on disk never holds a cron the
// engine rejected.
func (w *Writer) CreateCron(ctx context.Context, spec types.CronSpec) (*types.CronSpec, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	root, flowPath, cur, err := w.prepare()
	if err != nil {
		return nil, err
	}
	spec.ID = strings.TrimSpace(spec.ID)
	if spec.ID == "" {
		spec.ID = generateCronID(cur, root)
	}
	if !validCronID(spec.ID) {
		return nil, fmt.Errorf("invalid cron id %q: use letters, digits, - or _", spec.ID)
	}
	if cronExists(cur, root, spec.ID) {
		return nil, ErrCronConflict
	}
	fileSpec := spec
	// The file name carries the id; omitting it keeps the two from disagreeing
	// after someone renames the file.
	fileSpec.ID = ""
	data, err := yaml.Marshal(fileSpec)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(cronDirFor(root), spec.ID+".yml")
	if err := w.writeCronAndReload(ctx, root, flowPath, path, data); err != nil {
		return nil, err
	}
	return &spec, nil
}

// UpdateCron merges patch fields into the existing cron file, writes it back
// and reloads. Fields not mentioned in patch keep their file values.
func (w *Writer) UpdateCron(ctx context.Context, id string, patch map[string]any) (*types.CronSpec, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	root, flowPath, cur, err := w.prepare()
	if err != nil {
		return nil, err
	}
	id = strings.TrimSpace(id)
	if !validCronID(id) {
		return nil, fmt.Errorf("invalid cron id %q", id)
	}
	path := filepath.Join(cronDirFor(root), id+".yml")
	existing, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrCronNotFound
		}
		return nil, err
	}
	raw := map[string]any{}
	if err := yaml.Unmarshal(existing, &raw); err != nil {
		return nil, fmt.Errorf("decode cron %s: %w", id, err)
	}
	for key, value := range patch {
		switch key {
		case "expr", "prompt", "tz", "team", "enabled":
			raw[key] = value
		default:
			return nil, fmt.Errorf("field %q cannot be set on a cron", key)
		}
	}
	// The file name is the id; writing one back that disagrees would fail load.
	delete(raw, "id")
	data, err := yaml.Marshal(raw)
	if err != nil {
		return nil, err
	}
	if err := w.writeCronAndReload(ctx, root, flowPath, path, data); err != nil {
		return nil, err
	}
	updated := w.store.Snapshot()
	if updated != nil {
		for _, spec := range updated.Crons {
			if spec.ID == id {
				copySpec := spec
				return &copySpec, nil
			}
		}
	}
	_ = cur
	return nil, ErrCronNotFound
}

func (w *Writer) writeCronAndReload(ctx context.Context, root, flowPath, path string, data []byte) error {
	// The cron path writes the real file directly instead of going through
	// apply, so it takes the same cross-process write lock: a cron write racing
	// a Define would otherwise overwrite each other's tree.
	return withWriteLock(root, func() error {
		previous, readErr := os.ReadFile(path)
		existed := readErr == nil
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			return err
		}
		config.InvalidateSettingsCache()
		loader := w.loader(root)
		reloadErr := w.store.Reload(ctx, func(ctx context.Context) (*types.Definitions, error) {
			return loader.LoadDefinitions(ctx, config.DefinitionsLoadRequest{FlowPath: flowPath})
		})
		if reloadErr != nil {
			if existed {
				_ = os.WriteFile(path, previous, 0o644)
			} else {
				_ = os.Remove(path)
			}
			return reloadErr
		}
		return nil
	})
}

func cronExists(cur *types.Definitions, root, id string) bool {
	if cur != nil {
		for _, spec := range cur.Crons {
			if spec.ID == id {
				return true
			}
		}
	}
	_, err := os.Stat(filepath.Join(cronDirFor(root), id+".yml"))
	return err == nil
}

func generateCronID(cur *types.Definitions, root string) string {
	base := "cron-" + time.Now().UTC().Format("20060102-150405")
	id := base
	for suffix := 2; cronExists(cur, root, id); suffix++ {
		id = fmt.Sprintf("%s-%d", base, suffix)
	}
	return id
}
