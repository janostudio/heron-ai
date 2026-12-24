package config

import (
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"strings"

	"github.com/adrg/frontmatter"

	"github.com/heron-ai/heron-engine/builtin"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func loadBuiltinSkills() (map[string]types.Skill, error) {
	out := make(map[string]types.Skill)
	skills, err := builtin.Skills()
	if err != nil {
		return out, nil
	}
	for _, dir := range builtin.SkillNames() {
		data, err := fs.ReadFile(skills, path.Join(dir, "SKILL.md"))
		if err != nil {
			return nil, fmt.Errorf("read builtin skill %s: %w", dir, err)
		}
		var skill types.Skill
		body, err := frontmatter.Parse(strings.NewReader(string(data)), &skill)
		if err != nil {
			return nil, fmt.Errorf("decode builtin skill %s: %w", dir, err)
		}
		if strings.TrimSpace(skill.Name) == "" {
			skill.Name = dir
		}
		if err := validateBuiltinSkillScripts(dir, skill.Scripts); err != nil {
			return nil, err
		}
		skill.Body = strings.TrimSpace(string(body))
		skill.Path = builtin.SkillPath(dir)
		skill.Source = "builtin"
		out[skill.Name] = skill
	}
	return out, nil
}

// validateBuiltinSkillScripts keeps a built-in Skill self-contained against the
// tree it actually ships in. The workspace loader checks the same rules against
// the filesystem; here the file is inside the binary, so existence is a lookup
// rather than a stat.
func validateBuiltinSkillScripts(dir string, scripts []string) error {
	for _, script := range scripts {
		script = strings.TrimSpace(script)
		if script == "" {
			return fmt.Errorf("builtin skill %s: script path must not be empty", dir)
		}
		if filepath.IsAbs(script) {
			return fmt.Errorf("builtin skill %s: script path %q must be relative to the Skill directory", dir, script)
		}
		clean := filepath.Clean(script)
		if clean == "." || clean == ".." ||
			strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			return fmt.Errorf("builtin skill %s: script path %q escapes the Skill directory", dir, script)
		}
		if !builtin.SkillFileExists(dir, filepath.ToSlash(clean)) {
			return fmt.Errorf("builtin skill %s: script %q does not exist", dir, script)
		}
	}
	return nil
}

func (l *ConfigLoader) loadSkillDefinitions(dir string) (map[string]types.Skill, error) {
	skills := make(map[string]types.Skill)
	if !l.fileStore.Exists(dir) {
		return skills, nil
	}

	files, err := l.fileStore.List(dir)
	if err != nil {
		return nil, err
	}
	for _, name := range files {
		if filepath.Ext(name) != "" {
			continue
		}
		path := filepath.Join(dir, name, "SKILL.md")
		if !l.fileStore.Exists(path) {
			continue
		}
		skill, err := l.loadSkill(path)
		if err != nil {
			return nil, fmt.Errorf("decode %s: %w", name, err)
		}
		if strings.TrimSpace(skill.Name) == "" {
			skill.Name = name
		}
		if _, exists := skills[skill.Name]; exists {
			return nil, fmt.Errorf("duplicate skill definition %q", skill.Name)
		}
		skills[skill.Name] = *skill
	}
	return skills, nil
}

func (l *ConfigLoader) loadSkill(path string) (*types.Skill, error) {
	data, err := l.fileStore.Read(path)
	if err != nil {
		return nil, err
	}

	var skill types.Skill
	body, err := frontmatter.Parse(strings.NewReader(string(data)), &skill)
	if err != nil {
		return nil, err
	}
	if err := l.validateSkillScripts(path, skill.Scripts); err != nil {
		return nil, err
	}
	skill.Body = strings.TrimSpace(string(body))
	skill.Path = filepath.ToSlash(path)
	return &skill, nil
}

// validateSkillScripts keeps a Skill self-contained. A script may be invoked
// by a Team command, but it must live inside the Skill package so copying the
// package does not silently retain a dependency on another directory.
func (l *ConfigLoader) validateSkillScripts(skillPath string, scripts []string) error {
	skillDir := filepath.Dir(skillPath)
	for _, script := range scripts {
		script = strings.TrimSpace(script)
		if script == "" {
			return fmt.Errorf("skill script path must not be empty")
		}
		if filepath.IsAbs(script) {
			return fmt.Errorf("skill script path %q must be relative to the Skill directory", script)
		}

		clean := filepath.Clean(script)
		if clean == "." || clean == ".." ||
			strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			return fmt.Errorf("skill script path %q escapes the Skill directory", script)
		}
		if !l.fileStore.Exists(filepath.Join(skillDir, clean)) {
			return fmt.Errorf("skill script %q does not exist", script)
		}
	}
	return nil
}
