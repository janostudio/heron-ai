package config

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// loadCronDefinitions reads .agents/crons/<id>.yml into one slice sorted by
// id. A directory that does not exist means "no crons": the feature opt-in is
// the directory itself.
func (l *ConfigLoader) loadCronDefinitions(dir string) ([]types.CronSpec, error) {
	if !l.fileStore.Exists(dir) {
		return nil, nil
	}
	files, err := l.fileStore.List(dir)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(files))
	crons := make([]types.CronSpec, 0, len(files))
	for _, name := range files {
		if filepath.Ext(name) != ".yml" {
			continue
		}
		data, err := l.fileStore.Read(filepath.Join(dir, name))
		if err != nil {
			return nil, fmt.Errorf("read cron %s: %w", name, err)
		}
		var spec types.CronSpec
		if err := yaml.Unmarshal(data, &spec); err != nil {
			return nil, fmt.Errorf("decode cron %s: %w", name, err)
		}
		fileID := strings.TrimSuffix(name, filepath.Ext(name))
		if strings.TrimSpace(spec.ID) == "" {
			spec.ID = fileID
		}
		if spec.ID != fileID {
			return nil, fmt.Errorf("cron %s: id %q does not match the file name (%q)", name, spec.ID, fileID)
		}
		if seen[spec.ID] {
			return nil, fmt.Errorf("duplicate cron definition %q", spec.ID)
		}
		seen[spec.ID] = true
		crons = append(crons, spec)
	}
	sort.Slice(crons, func(i, j int) bool { return crons[i].ID < crons[j].ID })
	return crons, nil
}

// validateCronDefinitions checks each cron against the flow it will start
// turns in: the expression parses, the prompt says what to do, the time zone
// loads, and the target is a shared binding. A user_only entrance such as the
// builtin meta binding is allowed: a cron turn starts at that binding directly
// rather than through the Team tool, which is the only path user_only guards.
func validateCronDefinitions(crons []types.CronSpec, flow types.Flow) error {
	for _, spec := range crons {
		if _, err := types.ParseCronExpr(spec.Expr); err != nil {
			return fmt.Errorf("cron %q: %w", spec.ID, err)
		}
		if strings.TrimSpace(spec.Prompt) == "" {
			return fmt.Errorf("cron %q: prompt is required", spec.ID)
		}
		if tz := strings.TrimSpace(spec.Timezone); tz != "" {
			if _, err := time.LoadLocation(tz); err != nil {
				return fmt.Errorf("cron %q: invalid time zone %q: %w", spec.ID, tz, err)
			}
		}
		target := strings.TrimSpace(spec.Team)
		if target == "" {
			target = flow.EntryTeamID
		}
		binding, ok := flow.Teams[target]
		if !ok {
			return fmt.Errorf("cron %q: team %q is not a binding in flow %q", spec.ID, target, flow.ID)
		}
		if binding.EffectiveLifecycle().IsIsolated() {
			return fmt.Errorf("cron %q: team %q uses lifecycle isolated; a cron turn starts a shared binding", spec.ID, target)
		}
	}
	return nil
}
