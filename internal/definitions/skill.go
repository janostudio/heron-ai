package definitions

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// CreateSkillRequest is one `create_skill` call.
type CreateSkillRequest struct {
	Mode Mode
	Spec map[string]any
}

// skillSpecKeys are the fields a create_skill spec may carry. Anything else is
// rejected rather than dropped: a misspelled key would otherwise produce a file
// that looks configured and behaves as if nothing was set.
var skillSpecKeys = map[string]struct{}{
	"id": {}, "name": {}, "description": {}, "tools": {}, "allowed_tools": {},
	"scripts": {}, "body": {}, "body_edits": {}, "files": {},
}

// CreateSkill writes .agents/skills/<name>/SKILL.md (plus any files the spec
// supplies under the skill directory) and publishes the reloaded tree.
//
// The 8-step apply pipeline validates the staged tree through the real loader,
// so a Skill whose frontmatter does not parse or whose scripts escape or miss
// their target is refused before any byte lands on disk.
func (w *Writer) CreateSkill(ctx context.Context, req CreateSkillRequest) (*ApplyResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	root, flowPath, cur, err := w.prepare()
	if err != nil {
		return nil, err
	}

	name, err := specName(req.Spec)
	if err != nil {
		return nil, err
	}
	if err := validateDefinitionName(name, "skill"); err != nil {
		return nil, err
	}
	if err := checkUnknownSpecKeys(req.Spec, skillSpecKeys, "create_skill"); err != nil {
		return nil, err
	}

	_, exists := cur.Skills[name]
	if req.Mode == ModeUpsert {
		if !exists {
			return nil, fmt.Errorf("skill %q does not exist: use mode create to add it", name)
		}
	} else {
		if exists || skillFileExists(root, name) {
			return nil, fmt.Errorf("skill %q already exists: use mode upsert to modify it", name)
		}
	}

	document, body, err := prepareSkillDocument(root, name, req.Spec, exists)
	if err != nil {
		return nil, err
	}
	decoded, err := decodeSkillDocument(document, body)
	if err != nil {
		return nil, fmt.Errorf("skill %q: %w", name, err)
	}
	data, err := renderAgent(document, body)
	if err != nil {
		return nil, fmt.Errorf("skill %q: %w", name, err)
	}

	plan := &WritePlan{}
	if err := plan.Add(WriteOp{
		Path:       skillFilePath(name),
		Data:       data,
		Mode:       pickWriteMode(exists || skillFileExists(root, name)),
		CreatesDir: true,
	}); err != nil {
		return nil, err
	}
	if err := planSkillFiles(plan, root, name, req.Spec); err != nil {
		return nil, err
	}

	// decoded is only used for the script cross-check the loader already
	// performs on the staged tree; reading it here keeps the type check close
	// to the spec error.
	if err := checkSkillScriptsDeclared(decoded); err != nil {
		return nil, fmt.Errorf("skill %q: %w", name, err)
	}

	result := &ApplyResult{Action: "create_skill", Mode: modeLabel(exists || skillFileExists(root, name))}
	if err := w.apply(ctx, root, flowPath, plan, result); err != nil {
		return nil, err
	}
	return result, nil
}

func skillFilePath(name string) string {
	return filepath.Join("skills", name, "SKILL.md")
}

func skillFileExists(root, name string) bool {
	_, err := os.Stat(filepath.Join(root, skillFilePath(name)))
	return err == nil
}

// prepareSkillDocument assembles the frontmatter map and markdown body for a
// Skill file. The merge baseline for an upsert is the file on disk, decoded
// generically so omitted fields stay omitted instead of being written back as
// zero values.
func prepareSkillDocument(
	root, name string,
	spec map[string]any,
	exists bool,
) (map[string]any, string, error) {
	var base map[string]any
	body := ""
	if exists {
		raw, err := os.ReadFile(filepath.Join(root, skillFilePath(name)))
		if err != nil {
			return nil, "", fmt.Errorf("read skill %q: %w", name, err)
		}
		front, existingBody, err := frontmatterAndBody(raw)
		if err != nil {
			return nil, "", fmt.Errorf("decode skill %q: %w", name, err)
		}
		base = front
		body = existingBody
	} else {
		base = map[string]any{}
	}
	overlay := make(map[string]any, len(spec))
	for key, value := range spec {
		switch key {
		case "body", bodyEditsKey, "files", "name", "id":
			continue
		case "allowed_tools":
			// The spec key is snake_case (tool input); the Skill frontmatter
			// tag is `allowed-tools` (pkg/types/skill.go). Writing the spec
			// spelling straight through silently drops the tool grant on load.
			overlay["allowed-tools"] = deepCopyValue(value)
			continue
		}
		overlay[key] = deepCopyValue(value)
	}
	merged := deepMergeMap(base, overlay)
	merged["name"] = name

	if rawBody, ok := spec["body"]; ok && rawBody != nil {
		text, ok := rawBody.(string)
		if !ok {
			return nil, "", errors.New("spec.body must be a string")
		}
		body = text
	}
	if rawEdits, ok := spec[bodyEditsKey]; ok && rawEdits != nil {
		if rawBody, ok := spec["body"]; ok && rawBody != nil {
			return nil, "", fmt.Errorf("spec.body and spec.%s cannot be combined: pass the whole body or the edits, not both", bodyEditsKey)
		}
		if !exists {
			return nil, "", fmt.Errorf(
				"spec.%s requires an existing skill definition: %q has no body to edit (create it with spec.body first)",
				bodyEditsKey, name)
		}
		edits, err := parseBodyEdits(rawEdits)
		if err != nil {
			return nil, "", err
		}
		body, err = applyBodyEdits(body, edits, name)
		if err != nil {
			return nil, "", err
		}
	}
	return merged, strings.TrimSpace(body), nil
}

// decodeSkillDocument decodes the merged frontmatter through the same type the
// loader decodes into, so a spec that would not load fails here with the field
// named instead of as a loader message.
func decodeSkillDocument(document map[string]any, body string) (types.Skill, error) {
	var skill types.Skill
	if err := decodeInto(document, &skill); err != nil {
		return types.Skill{}, fmt.Errorf("frontmatter: %w", err)
	}
	skill.Body = body
	return skill, nil
}

// planSkillFiles adds the spec's `files` entries to the plan.
//
// Each path is relative to the skill directory and may not escape it: the
// files land next to SKILL.md (scripts/, references/), and a "../.." there
// would be a write outside the skill's own package.
func planSkillFiles(plan *WritePlan, root, name string, spec map[string]any) error {
	raw, ok := spec["files"]
	if !ok || raw == nil {
		return nil
	}
	files, ok := raw.(map[string]any)
	if !ok {
		return errors.New("spec.files must be a map of relative path -> content")
	}
	keys := make([]string, 0, len(files))
	for key := range files {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, rel := range keys {
		content, ok := files[rel].(string)
		if !ok {
			return fmt.Errorf("spec.files[%q] must be a string", rel)
		}
		cleaned := filepath.Clean(rel)
		if filepath.IsAbs(rel) || cleaned == "." || cleaned == ".." ||
			strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) ||
			cleaned == "SKILL.md" {
			return fmt.Errorf("spec.files path %q must stay inside the skill directory", rel)
		}
		path := filepath.Join("skills", name, cleaned)
		mode := WriteCreate
		if info, err := os.Stat(filepath.Join(root, path)); err == nil && !info.IsDir() {
			mode = WriteReplace
		}
		if err := plan.Add(WriteOp{
			Path:       path,
			Data:       []byte(content),
			Mode:       mode,
			CreatesDir: true,
		}); err != nil {
			return err
		}
	}
	return nil
}

// checkSkillScriptsDeclared rejects an empty or absolute script entry early, so
// the error names the field even before the loader's filesystem check runs.
func checkSkillScriptsDeclared(skill types.Skill) error {
	for _, script := range skill.Scripts {
		trimmed := strings.TrimSpace(script)
		if trimmed == "" {
			return errors.New("scripts must not contain an empty path")
		}
		cleaned := filepath.Clean(trimmed)
		if filepath.IsAbs(trimmed) || cleaned == "." || cleaned == ".." ||
			strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
			return fmt.Errorf("script path %q must stay inside the skill directory", script)
		}
	}
	return nil
}

// checkUnknownSpecKeys rejects spec keys the action does not accept.
func checkUnknownSpecKeys(spec map[string]any, known map[string]struct{}, action string) error {
	var unknown []string
	for key := range spec {
		if _, ok := known[key]; !ok {
			unknown = append(unknown, key)
		}
	}
	if len(unknown) == 0 {
		return nil
	}
	sort.Strings(unknown)
	return fmt.Errorf("%s spec: unsupported field(s) %s", action, strings.Join(unknown, ", "))
}
