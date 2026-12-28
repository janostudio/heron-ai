package config

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// DefinitionsLoadRequest describes loading the new Flow/Team/Call
// configuration model. It intentionally has no per-session override: the
// loader reads the current .agents/ configuration.
type DefinitionsLoadRequest struct {
	FlowPath string
}

// LoadDefinitions loads the new configuration model without changing the
// legacy RunRequest loader. This gives the new runtime a clean boundary while
// old Stage/Task examples are still being migrated.
func (l *ConfigLoader) LoadDefinitions(ctx context.Context, req DefinitionsLoadRequest) (*types.Definitions, error) {
	if strings.TrimSpace(req.FlowPath) == "" {
		return nil, fmt.Errorf("flow path is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}

	configRoot := l.configRootForFlow(req.FlowPath)

	flow, err := l.loadDefinitionFlow(req.FlowPath)
	if err != nil {
		return nil, fmt.Errorf("load flow: %w", err)
	}
	flow.Normalize()

	teams, err := l.loadDefinitionTeams(filepath.Join(configRoot, "teams"))
	if err != nil {
		return nil, fmt.Errorf("load teams: %w", err)
	}
	teams, err = mergeBuiltinTeams(teams)
	if err != nil {
		return nil, fmt.Errorf("load builtin teams: %w", err)
	}

	agents, err := l.loadAgentDefinitions(filepath.Join(configRoot, "agents"))
	if err != nil {
		return nil, fmt.Errorf("load agents: %w", err)
	}

	skills, err := loadBuiltinSkills()
	if err != nil {
		return nil, fmt.Errorf("load builtin skills: %w", err)
	}
	// A workspace Skill of the same name wins: a project that wants its own
	// version of a built-in Skill has to be able to say so without editing the
	// engine, the same way a workspace Team or Agent does.
	workspaceSkills, err := l.loadSkillDefinitions(filepath.Join(configRoot, "skills"))
	if err != nil {
		return nil, fmt.Errorf("load skills: %w", err)
	}
	for name, skill := range workspaceSkills {
		skills[name] = skill
	}

	// After skills: a built-in Agent's Skill references are pruned against what
	// this workspace actually installed.
	agents, err = mergeBuiltinAgents(agents, skills)
	if err != nil {
		return nil, fmt.Errorf("load builtin agents: %w", err)
	}

	// The binding a person addresses with "@meta" has to exist before validation:
	// targets are resolved against the Flow's bindings, and a binding that only
	// appeared at serve time would make --check-config disagree with the runtime.
	flow = ensureBuiltinBindings(flow, teams)

	rules, err := l.loadRuleDefinitions(filepath.Join(configRoot, "rules"))
	if err != nil {
		return nil, fmt.Errorf("load rules: %w", err)
	}
	agentRules, err := l.loadAgentRuleDefinitions(filepath.Join(configRoot, "agents"))
	if err != nil {
		return nil, fmt.Errorf("load agent rules: %w", err)
	}
	for name, rule := range agentRules {
		if _, exists := rules[name]; exists {
			return nil, fmt.Errorf("duplicate rule definition %q", name)
		}
		rules[name] = rule
	}

	// Loaded Team packages live beside the local tree, so a broken package must
	// not block a Flow that does not use it: scope validation is deferred until
	// a Flow binding actually names that scope.
	flowTeamScopes := make(map[string]string, len(flow.Teams))
	scopes, err := l.loadScopeDefinitions(ctx, filepath.Join(configRoot, scopesDirName), teams, agents, skills, rules, flowTeamScopes)
	if err != nil {
		return nil, err
	}

	// Packages are validated before the local chain so a package Team's Calls
	// are resolved against its own tree before Flow.ValidateWithTeams checks
	// them, and so a broken package names its own Team rather than surfacing
	// as a Flow-level "missing agent".
	if err := validateScopeDefinitions(flow, scopes, flowTeamScopes, skills, rules); err != nil {
		return nil, fmt.Errorf("validate team packages: %w", err)
	}
	if err := flow.ValidateWithTeams(teams); err != nil {
		return nil, fmt.Errorf("validate definitions: %w", err)
	}
	if err := validateAgentCallDefinitions(flow, teams, agents, flowTeamScopes); err != nil {
		return nil, fmt.Errorf("validate agents: %w", err)
	}
	if err := validateAgentSupportDefinitions(flow, teams, agents, skills, flowTeamScopes); err != nil {
		return nil, fmt.Errorf("validate agent support: %w", err)
	}
	if err := validateRecordReferences(flow, teams, flowTeamScopes); err != nil {
		return nil, fmt.Errorf("validate record references: %w", err)
	}
	if err := validateEventSubscriptions(flow); err != nil {
		return nil, fmt.Errorf("validate events: %w", err)
	}

	crons, err := l.loadCronDefinitions(filepath.Join(configRoot, "crons"))
	if err != nil {
		return nil, fmt.Errorf("load crons: %w", err)
	}
	if err := validateCronDefinitions(crons, flow); err != nil {
		return nil, fmt.Errorf("validate crons: %w", err)
	}

	workspace, err := resolveWorkspace(flow, teams, agents)
	if err != nil {
		return nil, err
	}
	return &types.Definitions{
		Flow:              flow,
		Teams:             teams,
		Agents:            agents,
		Skills:            skills,
		Rules:             rules,
		Crons:             crons,
		Limits:            l.LoadRuntimeLimits(),
		Knowledge:         l.LoadKnowledgeSettings(),
		Permissions:       l.LoadPermissions(),
		ToolPolicyPhrases: l.LoadToolPolicyPhrases(),
		PermissionMode:    l.LoadPermissionMode(),
		Web:               l.LoadWebSettings(),
		Image:             l.LoadImageToolSettings(),
		Judge:             l.LoadJudgeToolSettings(),
		Speech:            l.LoadSpeechToolSettings(),
		Workspace:         workspace,
		Env:               l.LoadGlobalEnv(),
		Script:            l.LoadScriptSettings(),
		Bash:              l.LoadBashToolSettings(),
	}, nil
}

// LoadScriptSettings 读取 settings.json 的 tools.repl 段。文件或字段缺失
// 都返回零值，即关闭——这个能力默认不开，开关必须是显式的。
func (l *ConfigLoader) LoadScriptSettings() types.ScriptConfig {
	var cfg types.ScriptConfig
	data, present := l.settingsBytes()
	if !present {
		return cfg
	}
	var raw struct {
		Tools struct {
			Repl types.ScriptConfig `json:"repl"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(data, &raw); err == nil {
		cfg = raw.Tools.Repl
	}
	return cfg
}

// LoadBashToolSettings 读取 settings.json 的 tools.bash 段，并补齐默认值。
//
// 默认给得宽松：引擎不知道业务，编译/测试/下载的合理时长只有使用方知道；
// 这里只负责让「没有配置」不等于「很短就杀」，需要收紧的业务自己写数值。
func (l *ConfigLoader) LoadBashToolSettings() types.BashConfig {
	var cfg types.BashConfig
	data, present := l.settingsBytes()
	if present {
		var raw struct {
			Tools struct {
				Bash types.BashConfig `json:"bash"`
			} `json:"tools"`
		}
		if err := json.Unmarshal(data, &raw); err == nil {
			cfg = raw.Tools.Bash
		}
	}
	if cfg.TimeoutMS <= 0 {
		cfg.TimeoutMS = 1800000
	}
	if cfg.YieldTimeMS <= 0 {
		cfg.YieldTimeMS = 120000
	}
	if cfg.PollTimeoutMS <= 0 {
		cfg.PollTimeoutMS = 60000
	}
	return cfg
}

// resolveWorkspace resolves the runtime's single execution backend from
// three-level inheritance: agent > team > flow, falling back to local (nil)
// when nothing is configured.
//
// Within one level, every declaration must agree. The runtime has exactly one
// backend (the Workspace interface is process-wide), so "the first agent that
// declares one" was decided by Go's map iteration order: the same configuration
// could pick a different backend on the next start. Disagreement is now a
// configuration error that names the candidates, not a coin flip.
func resolveWorkspace(flow types.Flow, teams map[string]types.Team, agents map[string]types.AgentConfig) (*types.WorkspaceConfig, error) {
	agentWorkspaces := make(map[string]*types.WorkspaceConfig)
	for id, agent := range agents {
		if agent.Workspace != nil && agent.Workspace.Type != "" {
			agentWorkspaces[id] = agent.Workspace
		}
	}
	if resolved, err := singleWorkspace("agent", agentWorkspaces); resolved != nil || err != nil {
		return resolved, err
	}

	teamWorkspaces := make(map[string]*types.WorkspaceConfig)
	for id, team := range teams {
		if team.Workspace != nil && team.Workspace.Type != "" {
			teamWorkspaces[id] = team.Workspace
		}
	}
	if resolved, err := singleWorkspace("team", teamWorkspaces); resolved != nil || err != nil {
		return resolved, err
	}

	if flow.Workspace != nil && flow.Workspace.Type != "" {
		return flow.Workspace, nil
	}
	return nil, nil
}

// singleWorkspace returns the one distinct workspace declared at a level, nil
// when nothing is declared, or an error when the declarations disagree.
func singleWorkspace(level string, declared map[string]*types.WorkspaceConfig) (*types.WorkspaceConfig, error) {
	if len(declared) == 0 {
		return nil, nil
	}
	type candidate struct {
		owners    []string
		workspace *types.WorkspaceConfig
		signature string
	}
	bySignature := make(map[string]*candidate, len(declared))
	for _, owner := range sortedKeys(declared) {
		workspace := declared[owner]
		signature := workspaceSignature(workspace)
		if existing, ok := bySignature[signature]; ok {
			existing.owners = append(existing.owners, owner)
			continue
		}
		bySignature[signature] = &candidate{owners: []string{owner}, workspace: workspace, signature: signature}
	}
	if len(bySignature) == 1 {
		for _, only := range bySignature {
			return only.workspace, nil
		}
	}
	descriptions := make([]string, 0, len(bySignature))
	for _, signature := range sortedKeys(bySignature) {
		entry := bySignature[signature]
		descriptions = append(descriptions, fmt.Sprintf("%s (%s)", entry.workspace.Type, strings.Join(entry.owners, ", ")))
	}
	return nil, fmt.Errorf("conflicting %s-level workspaces: %s; the runtime has one execution backend, so declare it once or set it at flow level",
		level, strings.Join(descriptions, "; "))
}

// workspaceSignature identifies a backend by every field that changes where
// commands run, so two declarations that differ only by SSH host or root are
// treated as a conflict rather than as agreement.
func workspaceSignature(workspace *types.WorkspaceConfig) string {
	if workspace == nil {
		return ""
	}
	if workspace.SSH == nil {
		return workspace.Type
	}
	return fmt.Sprintf("%s\x00%s\x00%d\x00%s\x00%s\x00%s",
		workspace.Type, workspace.SSH.Host, workspace.SSH.Port, workspace.SSH.User,
		workspace.SSH.Root, workspace.SSH.KeyPath)
}

func sortedKeys[V any](values map[string]V) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// ConfigRootForFlow derives the config root from a flow file path: the
// directory holding the flow, unless that directory is a "flows" subdirectory
// with a sibling teams/ or agents/ directory, in which case the shared root
// above it is the config root.
//
// This mirrors ConfigLoader.configRootForFlow and exists so callers outside
// this package — the definition store, which is built before any loader exists
// — derive the root the same way instead of growing a second, drifting
// implementation. It stats the candidates directly, so a caller that only knows
// the flow path gets the same answer as a configured loader.
func ConfigRootForFlow(flowPath string) string {
	configRoot := filepath.Dir(flowPath)
	if filepath.Base(configRoot) != "flows" {
		return configRoot
	}

	parent := filepath.Dir(configRoot)
	if dirExists(filepath.Join(parent, "teams")) ||
		dirExists(filepath.Join(parent, "agents")) {
		return parent
	}
	return configRoot
}

// configRootForFlow keeps the method form for callers that hold a loader. It
// shares the shape with ConfigRootForFlow but not the existence check: the
// loader asks its FileStore, which resolves paths against the loader's own base
// directory, whereas the package-level helper can only stat the filesystem.
// Keeping the two in step matters — the definition store derives a root from
// the flow path alone and must land on the same directory a loader would.
func (l *ConfigLoader) configRootForFlow(flowPath string) string {
	configRoot := filepath.Dir(flowPath)
	if filepath.Base(configRoot) != "flows" {
		return configRoot
	}

	parent := filepath.Dir(configRoot)
	if l.fileStore.Exists(filepath.Join(parent, "teams")) ||
		l.fileStore.Exists(filepath.Join(parent, "agents")) {
		return parent
	}
	return configRoot
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func (l *ConfigLoader) loadDefinitionFlow(path string) (types.Flow, error) {
	data, err := l.fileStore.Read(path)
	if err != nil {
		return types.Flow{}, err
	}

	var flow types.Flow
	if err := yaml.Unmarshal(data, &flow); err != nil {
		return types.Flow{}, err
	}
	return flow, nil
}

func (l *ConfigLoader) loadDefinitionTeams(dir string) (map[string]types.Team, error) {
	teams := make(map[string]types.Team)
	if !l.fileStore.Exists(dir) {
		return teams, nil
	}

	files, err := l.fileStore.List(dir)
	if err != nil {
		return nil, err
	}
	for _, name := range files {
		ext := filepath.Ext(name)
		if ext != ".yml" && ext != ".yaml" {
			continue
		}

		data, err := l.fileStore.Read(filepath.Join(dir, name))
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", name, err)
		}

		var team types.Team
		if err := yaml.Unmarshal(data, &team); err != nil {
			return nil, fmt.Errorf("decode %s: %w", name, err)
		}
		team.Normalize()
		if strings.TrimSpace(team.ID) == "" {
			team.ID = strings.TrimSuffix(name, ext)
		}
		if _, exists := teams[team.ID]; exists {
			return nil, fmt.Errorf("duplicate team definition %q", team.ID)
		}
		teams[team.ID] = team
	}

	return teams, nil
}

func (l *ConfigLoader) loadAgentDefinitions(dir string) (map[string]types.AgentConfig, error) {
	loaded := make(map[string]types.AgentConfig)
	if !l.fileStore.Exists(dir) {
		return loaded, nil
	}

	files, err := l.fileStore.List(dir)
	if err != nil {
		return nil, err
	}

	// Files are parsed into a first map, then settings.json overrides are merged
	// on top, and only then are the definitions published. Applying the
	// overrides afterwards would validate the author's configuration instead of
	// the one that runs.
	collect := func(agent *types.AgentConfig) error {
		if strings.TrimSpace(agent.Name) == "" {
			return fmt.Errorf("agent definition name is required")
		}
		if _, exists := loaded[agent.Name]; exists {
			return fmt.Errorf("duplicate agent definition %q", agent.Name)
		}
		loaded[agent.Name] = *agent
		return nil
	}

	for _, name := range files {
		path := filepath.Join(dir, name)
		// Canonical layout:
		//
		//   .agents/agents/<agent-id>/AGENT.md
		//
		// Flat <agent-id>.md files remain readable for migration
		// compatibility, but new Agent definitions must use the directory
		// form so private knowledge, rules and extensions have one stable
		// home.
		if filepath.Ext(name) == ".md" {
			agent, err := l.loadAgent(path)
			if err != nil {
				return nil, fmt.Errorf("decode %s: %w", name, err)
			}
			if err := collect(agent); err != nil {
				return nil, err
			}
			continue
		}

		if filepath.Ext(name) != "" {
			continue
		}
		agentPath := filepath.Join(path, "AGENT.md")
		if !l.fileStore.Exists(agentPath) {
			continue
		}
		agent, err := l.loadAgent(agentPath)
		if err != nil {
			return nil, fmt.Errorf("decode %s: %w", name, err)
		}
		if err := collect(agent); err != nil {
			return nil, err
		}
	}

	overrides, err := l.LoadAgentOverrides()
	if err != nil {
		return nil, err
	}
	if err := applyAgentOverrides(loaded, overrides); err != nil {
		return nil, err
	}

	agents := make(map[string]types.AgentConfig, len(loaded))
	names := make([]string, 0, len(loaded))
	for name := range loaded {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if err := addAgentDefinition(agents, loaded[name]); err != nil {
			return nil, err
		}
	}

	return agents, nil
}

func addAgentDefinition(agents map[string]types.AgentConfig, agent types.AgentConfig) error {
	if strings.TrimSpace(agent.Name) == "" {
		return fmt.Errorf("agent definition name is required")
	}
	if _, exists := agents[agent.Name]; exists {
		return fmt.Errorf("duplicate agent definition %q", agent.Name)
	}
	if err := checkToolVisibility(agent); err != nil {
		return err
	}
	agents[agent.Name] = agent
	return nil
}

// replToolName is the code-execution tool's name. It is spelled here rather than
// imported from internal/agent because this package validates definitions, and the
// runtime constant lives on the other side of that boundary.
const replToolName = "REPL"

// checkToolVisibility rejects tools.direct shapes the runtime turns into a dead end
// without a symptom. Both are load-time errors rather than warnings because the
// model cannot report what it never received:
//
//   - a name in direct that the agent never declared is not executable, so the
//     schema loop skips it and the definition loses a tool it claims to have;
//   - builtin tools left out of direct while REPL is not injected are reachable
//     only from inside a program, and the model is never given the program tool.
//
// Without direct the surface is derived from whether REPL is declared, and the only
// thing worth reporting is a code tool listed next to REPL (ToolSurfaceWarnings) —
// the runtime moves it into the sandbox either way, so it is implied, not wrong.
func (l *ConfigLoader) loadRuleDefinitions(dir string) (map[string]types.RuleItem, error) {
	rules := make(map[string]types.RuleItem)
	if !l.fileStore.Exists(dir) {
		return rules, nil
	}

	files, err := l.fileStore.List(dir)
	if err != nil {
		return nil, err
	}
	for _, name := range files {
		if filepath.Ext(name) != ".md" {
			continue
		}
		rule, err := l.loadRuleMeta(filepath.Join(dir, name))
		if err != nil {
			return nil, fmt.Errorf("decode %s: %w", name, err)
		}
		if strings.TrimSpace(rule.ID) == "" {
			rule.ID = strings.TrimSuffix(name, filepath.Ext(name))
		}
		if _, exists := rules[rule.ID]; exists {
			return nil, fmt.Errorf("duplicate rule definition %q", rule.ID)
		}
		rules[rule.ID] = *rule
	}
	return rules, nil
}

func (l *ConfigLoader) loadAgentRuleDefinitions(agentsDir string) (map[string]types.RuleItem, error) {
	rules := make(map[string]types.RuleItem)
	if !l.fileStore.Exists(agentsDir) {
		return rules, nil
	}

	agents, err := l.fileStore.List(agentsDir)
	if err != nil {
		return nil, err
	}
	for _, agentName := range agents {
		ruleDir := filepath.Join(agentsDir, agentName, "rules")
		nested, err := l.loadRuleDefinitions(ruleDir)
		if err != nil {
			return nil, err
		}
		for name, rule := range nested {
			if _, exists := rules[name]; exists {
				return nil, fmt.Errorf("duplicate rule definition %q", name)
			}
			rules[name] = rule
		}
	}
	// A directory-form Agent may reference a shared rule file from its own
	// sibling rules directory. If a flat Agent file references a rule that is
	// not present in .agents/rules, keep validation permissive because the
	// legacy examples historically used that field as prompt metadata.
	return rules, nil
}

// validateAgentCallDefinitions checks local Teams only: a Team from a package
// must resolve its Calls inside its own scope, which validateScopeDefinitions
// enforces, and must never fall back to a local Agent of the same name.
