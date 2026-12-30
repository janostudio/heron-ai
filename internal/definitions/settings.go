package definitions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/heron-ai/heron-engine/internal/config"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// UpdateSettingsRequest is one `update_settings` call.
type UpdateSettingsRequest struct {
	// Patch is the object the model supplied: whitelisted hot sections only.
	Patch map[string]any
}

// settingsHotSections are the settings.json sections update_settings may
// rewrite at runtime. Everything else in settings.json is read once at startup
// and must go through a restart instead of pretending to take effect.
var settingsHotSections = map[string]struct{}{
	"runtime":     {},
	"knowledge":   {},
	"permissions": {},
	"agents":      {},
}

// settingsHotToolKeys are the only keys allowed under "tools".
var settingsHotToolKeys = map[string]struct{}{
	"restricted_bash_phrases": {},
}

// UpdateSettings merges a patch into .agents/settings.json (whitelisted hot
// sections only) and publishes the reloaded tree.
//
// LoadDefinitions on the staged tree cannot validate these bytes by itself:
// the loader's settings reads resolve against the loader's BASE directory,
// while the staging tree lives one level below the config root (see
// loaderForRoot), so the staged loader would see the OLD settings.json. The
// candidate is validated explicitly below before anything is written.
func (w *Writer) UpdateSettings(ctx context.Context, req UpdateSettingsRequest) (*ApplyResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	root, flowPath, _, err := w.prepare()
	if err != nil {
		return nil, err
	}
	if len(req.Patch) == 0 {
		return nil, errors.New("spec is empty: pass at least one settings section to update")
	}
	if err := checkSettingsPatchWhitelist(req.Patch); err != nil {
		return nil, err
	}

	settingsPath := filepath.Join(root, "settings.json")
	existed := false
	base := map[string]any{}
	if raw, readErr := os.ReadFile(settingsPath); readErr == nil {
		existed = true
		if err := json.Unmarshal(raw, &base); err != nil {
			return nil, fmt.Errorf(".agents/settings.json: decode: %w", err)
		}
	} else if !os.IsNotExist(readErr) {
		return nil, fmt.Errorf("read .agents/settings.json: %w", readErr)
	}

	candidate := deepMergeMap(base, req.Patch)
	data, err := marshalSettingsJSON(candidate)
	if err != nil {
		return nil, err
	}
	if err := validateCandidateSettings(ctx, root, flowPath, data, req.Patch); err != nil {
		return nil, err
	}

	plan := &WritePlan{}
	if err := plan.Add(WriteOp{
		Path: "settings.json",
		Data: data,
		Mode: pickWriteMode(existed),
	}); err != nil {
		return nil, err
	}

	result := &ApplyResult{Action: "update_settings", Mode: "updated"}
	if err := w.apply(ctx, root, flowPath, plan, result); err != nil {
		return nil, err
	}
	return result, nil
}

// checkSettingsPatchWhitelist rejects keys outside the hot sections, naming the
// restart requirement so the model stops trying and tells the human instead.
func checkSettingsPatchWhitelist(patch map[string]any) error {
	keys := make([]string, 0, len(patch))
	for key := range patch {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		value := patch[key]
		if _, ok := settingsHotSections[key]; ok {
			if _, isObject := value.(map[string]any); !isObject {
				return fmt.Errorf("settings.%s must be an object patch", key)
			}
			continue
		}
		if key == "tools" {
			tools, ok := value.(map[string]any)
			if !ok {
				return errors.New("settings.tools must be an object patch")
			}
			for sub := range tools {
				if _, hot := settingsHotToolKeys[sub]; !hot {
					return settingsNeedsRestartError("tools." + sub)
				}
			}
			continue
		}
		return settingsNeedsRestartError(key)
	}
	return nil
}

func settingsNeedsRestartError(key string) error {
	return fmt.Errorf("settings.%s is not hot-reloadable: 该段需重启，请人工修改 .agents/settings.json", key)
}

func marshalSettingsJSON(value map[string]any) ([]byte, error) {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode settings.json: %w", err)
	}
	return append(data, '\n'), nil
}

// validateCandidateSettings checks the candidate settings document before it
// may be committed. The loader does not validate most of these (it warns on
// permissions, ignores runtime ranges, and reads only the sections it knows),
// and a bad settings file would silently fall back to defaults — which is
// exactly the "wrote a config that does not take effect" failure this tool
// exists to prevent.
func validateCandidateSettings(ctx context.Context, root, flowPath string, candidate []byte, patch map[string]any) error {
	var generic map[string]any
	if err := json.Unmarshal(candidate, &generic); err != nil {
		return fmt.Errorf(".agents/settings.json would not be valid JSON: %w", err)
	}

	// Unknown keys inside the patched sections (and inside agents.<name>
	// patches) are rejected. CheckSettingsFields reports them against the
	// whole document; pre-existing unknowns in untouched sections are left
	// alone so an unrelated typo elsewhere does not block this update.
	for _, field := range config.CheckSettingsFields(candidate) {
		if patchTouchesField(patch, field.Path) {
			return fmt.Errorf(".agents/settings.json: %s", field.String())
		}
	}

	if runtime, patched := patch["runtime"].(map[string]any); patched {
		if err := checkRuntimeLimits(runtime); err != nil {
			return err
		}
	}
	if _, patched := patch["permissions"]; patched {
		var raw struct {
			Permissions *types.PermissionsConfig `json:"permissions"`
		}
		if err := json.Unmarshal(candidate, &raw); err != nil {
			return fmt.Errorf("settings.permissions: %w", err)
		}
		if raw.Permissions != nil {
			if problems := raw.Permissions.Validate(); len(problems) > 0 {
				return fmt.Errorf("settings.%s", problems[0])
			}
		}
	}
	if tools, patched := patch["tools"].(map[string]any); patched {
		if _, ok := tools["restricted_bash_phrases"]; ok {
			var raw struct {
				Tools struct {
					RestrictedBashPhrases []string `json:"restricted_bash_phrases"`
				} `json:"tools"`
			}
			if err := json.Unmarshal(candidate, &raw); err != nil {
				return fmt.Errorf("settings.tools.restricted_bash_phrases: %w", err)
			}
			for i, phrase := range raw.Tools.RestrictedBashPhrases {
				if strings.TrimSpace(phrase) == "" {
					return fmt.Errorf("settings.tools.restricted_bash_phrases[%d] must not be empty", i)
				}
			}
		}
	}
	if _, patched := patch["knowledge"]; patched {
		var raw struct {
			Knowledge *types.KnowledgeConfig `json:"knowledge"`
		}
		if err := json.Unmarshal(candidate, &raw); err != nil {
			return fmt.Errorf("settings.knowledge: %w", err)
		}
	}

	// Agent overrides get the real loader's validation: an override naming an
	// unknown agent or an invalid loop/context value must be refused here, and
	// the only place that knows those rules is LoadDefinitions itself.
	if _, patched := patch["agents"]; patched {
		if err := validateCandidateAgents(ctx, root, flowPath, candidate); err != nil {
			return err
		}
	}
	return nil
}

func patchTouchesField(patch map[string]any, fieldPath string) bool {
	for key := range patch {
		if fieldPath == key || strings.HasPrefix(fieldPath, key+".") || strings.HasPrefix(fieldPath, key+"[") {
			return true
		}
	}
	return false
}

// checkRuntimeLimits rejects a non-positive value for any runtime key the
// patch sets. Keys the patch leaves out keep whatever the file had (missing =
// default), so only the patched keys are checked.
func checkRuntimeLimits(runtime map[string]any) error {
	names := []string{
		"max_team_turns", "max_calls_per_team_turn", "max_agent_rounds",
		"max_parallel", "max_coordinate_retries", "max_active_team_sessions",
		"task_session_overflow_timeout_ms",
		"max_task_context_depth",
	}
	for _, name := range names {
		raw, ok := runtime[name]
		if !ok || raw == nil {
			continue
		}
		data, marshalErr := json.Marshal(raw)
		if marshalErr != nil {
			return fmt.Errorf("settings.runtime.%s must be a positive integer", name)
		}
		var value float64
		if err := json.Unmarshal(data, &value); err != nil {
			return fmt.Errorf("settings.runtime.%s must be a positive integer", name)
		}
		if value <= 0 || value != float64(int(value)) {
			return fmt.Errorf("settings.runtime.%s must be a positive integer (got %v)", name, value)
		}
	}
	if raw, ok := runtime["task_session_overflow"]; ok && raw != nil {
		text, isText := raw.(string)
		if !isText || strings.TrimSpace(text) == "" {
			return fmt.Errorf("settings.runtime.task_session_overflow must be one of %q or %q",
				types.TaskSessionOverflowQueue, types.TaskSessionOverflowFail)
		}
		switch strings.TrimSpace(text) {
		case types.TaskSessionOverflowQueue, types.TaskSessionOverflowFail:
		default:
			return fmt.Errorf("settings.runtime.task_session_overflow must be one of %q or %q (got %q)",
				types.TaskSessionOverflowQueue, types.TaskSessionOverflowFail, text)
		}
	}
	return nil
}

// validateCandidateAgents runs the real loader over a tree whose settings.json
// is the candidate document, so the agents overrides are validated by exactly
// the code that will read them on reload.
func validateCandidateAgents(ctx context.Context, root, flowPath string, candidate []byte) error {
	tmp, err := os.MkdirTemp("", "heron-settings-check-*")
	if err != nil {
		return fmt.Errorf("stage settings validation: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	if err := copyConfigTree(root, filepath.Join(tmp, ".agents")); err != nil {
		return fmt.Errorf("stage settings validation: %w", err)
	}
	if err := os.WriteFile(filepath.Join(tmp, ".agents", "settings.json"), candidate, 0o644); err != nil {
		return fmt.Errorf("stage settings validation: %w", err)
	}
	relFlow, err := filepath.Rel(root, flowPath)
	if err != nil || strings.HasPrefix(relFlow, "..") {
		return fmt.Errorf("flow path %s is outside config root %s", flowPath, root)
	}
	loader := config.NewConfigLoader(tmp)
	defer config.ForgetSettingsCache(tmp)
	if _, err := loader.LoadDefinitions(ctx, config.DefinitionsLoadRequest{
		FlowPath: filepath.Join(tmp, ".agents", relFlow),
	}); err != nil {
		return fmt.Errorf("candidate settings.json is invalid: %w", err)
	}
	return nil
}
