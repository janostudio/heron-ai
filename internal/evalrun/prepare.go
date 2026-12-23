package evalrun

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Workspace preparation for eval runs. A repository case copies one of the
// bundled scaffolds; a user case copies the workspace's own .agents tree and
// only synthesises the wrapper flow a target needs.

var codeTools = map[string]bool{"Bash": true, "Read": true, "Write": true, "Grep": true, "Glob": true}

const (
	evalTeamID  = "__eval_agent_team__"
	evalFlowRel = ".agents/flows/__eval__.yml"
)

var frontmatterPattern = regexp.MustCompile(`(?s)^---\s*\n(.*?)\n---\s*\n?(.*)$`)

func writeJSON(path string, payload any) error {
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

func writeYAML(path string, payload any) error {
	data, err := yaml.Marshal(payload)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// applyArm switches an agent between direct code tools and the REPL surface by
// rewriting the tools.builtin list in its AGENT.md frontmatter.
func applyArm(workspace, arm string) error {
	agentsDir := filepath.Join(workspace, ".agents", "agents")
	entries, err := os.ReadDir(agentsDir)
	if err != nil {
		return nil
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		agentPath := filepath.Join(agentsDir, entry.Name(), "AGENT.md")
		text, readErr := os.ReadFile(agentPath)
		if readErr != nil {
			continue
		}
		match := frontmatterPattern.FindStringSubmatch(string(text))
		if match == nil {
			continue
		}
		var meta map[string]any
		if err := yaml.Unmarshal([]byte(match[1]), &meta); err != nil {
			continue
		}
		tools, _ := meta["tools"].(map[string]any)
		if tools == nil {
			tools = map[string]any{}
			meta["tools"] = tools
		}
		var builtin []string
		switch current := tools["builtin"].(type) {
		case []any:
			for _, item := range current {
				if name, ok := item.(string); ok {
					builtin = append(builtin, name)
				}
			}
		case []string:
			builtin = append(builtin, current...)
		}
		changed := false
		if arm == "repl-on" {
			kept := make([]string, 0, len(builtin)+1)
			hasCodeTool := false
			for _, name := range builtin {
				if codeTools[name] {
					hasCodeTool = true
					continue
				}
				kept = append(kept, name)
			}
			if hasCodeTool {
				kept = append(kept, "REPL")
				tools["builtin"] = kept
				changed = true
			}
		} else if arm == "repl-off" {
			kept := make([]string, 0, len(builtin))
			for _, name := range builtin {
				if name == "REPL" {
					changed = true
					continue
				}
				kept = append(kept, name)
			}
			if changed {
				tools["builtin"] = kept
			}
		}
		if !changed {
			continue
		}
		dumped, err := yaml.Marshal(meta)
		if err != nil {
			continue
		}
		content := "---\n" + strings.TrimSpace(string(dumped)) + "\n---\n\n" + match[2]
		if err := os.WriteFile(agentPath, []byte(content), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// setReplSetting merges tools.repl.enabled into the run copy's settings.json,
// keeping other keys intact.
func setReplSetting(workspace string, enabled bool) error {
	path := filepath.Join(workspace, ".agents", "settings.json")
	settings := map[string]any{}
	if raw, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(raw, &settings)
	}
	tools, _ := settings["tools"].(map[string]any)
	if tools == nil {
		tools = map[string]any{}
		settings["tools"] = tools
	}
	repl, _ := tools["repl"].(map[string]any)
	if repl == nil {
		repl = map[string]any{}
		tools["repl"] = repl
	}
	repl["enabled"] = enabled
	return writeJSON(path, settings)
}

// copyTree copies src into dst. skip receives the source-relative slash path and
// the entry name; symlinks are followed and their contents copied, and a
// directory already on the current recursion stack is skipped to break loops.
func copyTree(src, dst string, skip func(rel, name string) bool) error {
	root, err := filepath.Abs(src)
	if err != nil {
		return err
	}
	return copyTreeInner(root, root, dst, skip, map[string]bool{})
}

func copyTreeInner(root, srcDir, dstDir string, skip func(rel, name string) bool, stack map[string]bool) error {
	real, err := filepath.EvalSymlinks(srcDir)
	if err == nil && real != "" {
		if stack[real] {
			return nil
		}
		stack[real] = true
		defer delete(stack, real)
	}
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		full := filepath.Join(srcDir, name)
		rel, relErr := filepath.Rel(root, full)
		if relErr != nil {
			rel = name
		}
		rel = filepath.ToSlash(rel)
		if skip != nil && skip(rel, name) {
			continue
		}
		info, statErr := os.Stat(full)
		if statErr != nil {
			continue
		}
		target := filepath.Join(dstDir, name)
		if info.IsDir() {
			if err := copyTreeInner(root, full, target, skip, stack); err != nil {
				return err
			}
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		data, readErr := os.ReadFile(full)
		if readErr != nil {
			return readErr
		}
		if err := os.WriteFile(target, data, info.Mode().Perm()); err != nil {
			return err
		}
	}
	return nil
}

func skipUserRoot(rel, _ string) bool {
	switch rel {
	case ".git", "node_modules", ".venv", "__pycache__":
		return true
	case ".agents/data", ".agents/evals":
		return true
	}
	return strings.HasPrefix(rel, ".agents/data/") || strings.HasPrefix(rel, ".agents/evals/")
}

func skipAgentsRuntime(rel, _ string) bool {
	return rel == "data" || rel == "evals" ||
		strings.HasPrefix(rel, "data/") || strings.HasPrefix(rel, "evals/")
}

// copyUserWorkspace copies the user's whole workspace for `fixture: workspace`.
func copyUserWorkspace(source, workspace string) error {
	return copyTree(source, workspace, skipUserRoot)
}

func yamlMap(value any) map[string]any {
	if m, ok := value.(map[string]any); ok {
		return m
	}
	return nil
}

// applyTarget resolves the flow a user case runs, writing a wrapper flow when
// the target is one team or one agent.
func applyTarget(workspace string, target *Target) (string, []string) {
	var reasons []string
	if target == nil {
		reasons = append(reasons, "target is required for scaffold user")
		return evalFlowRel, reasons
	}
	agentsDir := filepath.Join(workspace, ".agents", "agents")
	teamsDir := filepath.Join(workspace, ".agents", "teams")
	flowsDir := filepath.Join(workspace, ".agents", "flows")

	switch target.Kind {
	case "flow":
		name := target.Name
		if name == "" {
			name = "default"
		}
		rel := ".agents/flows/" + name + ".yml"
		if _, err := os.Stat(filepath.Join(workspace, rel)); err != nil {
			reasons = append(reasons, "target flow not found: "+rel)
		}
		return rel, reasons
	case "team":
		teamFile := filepath.Join(teamsDir, target.Name+".yml")
		raw, err := os.ReadFile(teamFile)
		if err != nil {
			reasons = append(reasons, "target team not found: .agents/teams/"+target.Name+".yml")
			return evalFlowRel, reasons
		}
		teamID := target.Name
		var teamDef map[string]any
		if yaml.Unmarshal(raw, &teamDef) == nil && teamDef != nil {
			if id, ok := teamDef["id"].(string); ok && id != "" {
				teamID = id
			}
		}
		// Start from the user's default flow so other bindings (and the records
		// their teams publish) stay in place: a team's calls may declare
		// flow_records produced by another team, and a flow missing the producer
		// fails validation.
		flow := map[string]any{}
		if base, readErr := os.ReadFile(filepath.Join(flowsDir, "default.yml")); readErr == nil {
			if err := yaml.Unmarshal(base, &flow); err != nil {
				reasons = append(reasons, fmt.Sprintf("cannot read flows/default.yml: %v", err))
				return evalFlowRel, reasons
			}
			if flow == nil {
				flow = map[string]any{}
			}
		}
		teams := yamlMap(flow["teams"])
		if teams == nil {
			teams = map[string]any{}
		}
		flow["teams"] = teams
		keys := make([]string, 0, len(teams))
		for key := range teams {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		entry := ""
		for _, key := range keys {
			binding := yamlMap(teams[key])
			if binding == nil {
				continue
			}
			bindingTeam, _ := binding["team"].(string)
			if key == target.Name || bindingTeam == teamID {
				entry = key
				inputs := yamlMap(binding["inputs"])
				if inputs == nil {
					inputs = map[string]any{}
				}
				inputs["user_message"] = true
				binding["inputs"] = inputs
				break
			}
		}
		if entry == "" {
			entry = target.Name
			teams[entry] = map[string]any{
				"team":   teamID,
				"inputs": map[string]any{"user_message": true},
			}
		}
		flow["id"] = "__eval__"
		flow["entry"] = entry
		if err := writeYAML(filepath.Join(workspace, evalFlowRel), flow); err != nil {
			reasons = append(reasons, err.Error())
		}
		return evalFlowRel, reasons
	case "agent":
		if _, err := os.Stat(filepath.Join(agentsDir, target.Name, "AGENT.md")); err != nil {
			reasons = append(reasons, "target agent not found: .agents/agents/"+target.Name+"/AGENT.md")
			return evalFlowRel, reasons
		}
		team := map[string]any{
			"id":   evalTeamID,
			"goal": "Evaluate the target agent on one task.",
			"calls": map[string]any{
				"work": map[string]any{
					"type":           "agent",
					"agent":          target.Name,
					"responsibility": "Answer the user's request.",
					"inputs":         map[string]any{"user_message": true},
					"output":         map[string]any{"record": "TaskResult"},
				},
			},
			"output": map[string]any{"from": "work", "record": "TaskResult"},
		}
		if err := writeYAML(filepath.Join(teamsDir, evalTeamID+".yml"), team); err != nil {
			reasons = append(reasons, err.Error())
		}
		flow := map[string]any{
			"id":    "__eval__",
			"entry": "target",
			"teams": map[string]any{
				"target": map[string]any{
					"team":   evalTeamID,
					"inputs": map[string]any{"user_message": true},
				},
			},
		}
		if err := writeYAML(filepath.Join(workspace, evalFlowRel), flow); err != nil {
			reasons = append(reasons, err.Error())
		}
		return evalFlowRel, reasons
	default:
		reasons = append(reasons, fmt.Sprintf("unknown target kind %q", target.Kind))
		return evalFlowRel, reasons
	}
}

// prepareUserWorkspace copies the user's .agents into the run workspace and
// resolves the flow to run.
func prepareUserWorkspace(workspace, source string, heron HeronConfig, arm string) ([]string, string) {
	var reasons []string
	absSource, err := filepath.Abs(source)
	if err != nil {
		return []string{err.Error()}, evalFlowRel
	}
	if info, statErr := os.Stat(filepath.Join(absSource, ".agents")); statErr != nil || !info.IsDir() {
		return []string{fmt.Sprintf("workspace %s has no .agents directory", absSource)}, evalFlowRel
	}
	if err := copyTree(filepath.Join(absSource, ".agents"), filepath.Join(workspace, ".agents"), skipAgentsRuntime); err != nil {
		return []string{err.Error()}, evalFlowRel
	}
	switch arm {
	case "repl-on":
		_ = applyArm(workspace, "repl-on")
		_ = setReplSetting(workspace, true)
	case "repl-off":
		_ = applyArm(workspace, "repl-off")
		_ = setReplSetting(workspace, false)
	}
	if _, err := os.Stat(filepath.Join(workspace, ".agents", "models.json")); err != nil {
		reasons = append(reasons, "workspace has no .agents/models.json (the run uses the workspace's own model registry)")
	}
	flow, targetReasons := applyTarget(workspace, heron.Target)
	reasons = append(reasons, targetReasons...)
	return reasons, flow
}

// prepareScaffoldWorkspace copies a repository scaffold and writes the eval
// config's model endpoints into .agents/.
func prepareScaffoldWorkspace(workspace, scaffoldsRoot, scaffold, arm string, endpoint *ModelEndpoint) ([]string, string) {
	var reasons []string
	source := filepath.Join(scaffoldsRoot, scaffold, ".agents")
	if info, err := os.Stat(source); err != nil || !info.IsDir() {
		return []string{fmt.Sprintf("scaffold %q not found at %s", scaffold, source)}, ".agents/flows/default.yml"
	}
	if err := copyTree(source, filepath.Join(workspace, ".agents"), nil); err != nil {
		return []string{err.Error()}, ".agents/flows/default.yml"
	}
	_ = applyArm(workspace, arm)
	if endpoint == nil {
		reasons = append(reasons, "missing model endpoint: set model/base_url/api_key in an eval config")
	} else if err := writeWorkspaceModels(workspace, endpoint); err != nil {
		reasons = append(reasons, err.Error())
	}
	if err := setReplSetting(workspace, arm == "repl-on"); err != nil {
		reasons = append(reasons, err.Error())
	}
	return reasons, ".agents/flows/default.yml"
}

func writeWorkspaceModels(workspace string, endpoint *ModelEndpoint) error {
	entry := map[string]any{}
	for key, value := range endpoint.Entry {
		entry[key] = value
	}
	entry["id"] = endpoint.Model
	entry["name"] = endpoint.Model
	if endpoint.Protocol != "" {
		entry["protocol"] = endpoint.Protocol
	}
	if endpoint.BaseURL != "" {
		entry["base_url"] = endpoint.BaseURL
	}
	if endpoint.APIKey != "" {
		entry["api_key"] = endpoint.APIKey
	}
	return writeJSON(filepath.Join(workspace, ".agents", "models.json"), map[string]any{
		"model":  endpoint.Model,
		"models": []any{entry},
	})
}
