package config

import (
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"

	"github.com/adrg/frontmatter"
	"gopkg.in/yaml.v3"

	"github.com/heron-ai/heron-engine/builtin"
	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// metaTeamID names the Team the engine ships for questions about a Flow's own
// configuration. The name is also the Flow-local binding the loader adds when a
// Flow does not declare one, so a workspace does not have to know the Team
// exists in order to address it.
const metaTeamID = "meta"

// mergeBuiltinTeams adds the Teams compiled into the engine to the ones loaded
// from the workspace. A workspace definition with the same id wins: a project
// that wants its own version of a built-in Team has to be able to say so
// without editing the engine.
func mergeBuiltinTeams(teams map[string]types.Team) (map[string]types.Team, error) {
	built, err := loadBuiltinTeams()
	if err != nil {
		return nil, err
	}
	for id, team := range built {
		if _, exists := teams[id]; exists {
			continue
		}
		teams[id] = team
	}
	return teams, nil
}

func loadBuiltinTeams() (map[string]types.Team, error) {
	out := make(map[string]types.Team)
	entries, err := fs.ReadDir(builtin.Definitions(), "teams")
	if err != nil {
		return out, nil
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		ext := path.Ext(name)
		if ext != ".yml" && ext != ".yaml" {
			continue
		}
		data, err := fs.ReadFile(builtin.Definitions(), path.Join("teams", name))
		if err != nil {
			return nil, fmt.Errorf("read builtin team %s: %w", name, err)
		}
		var team types.Team
		if err := yaml.Unmarshal(data, &team); err != nil {
			return nil, fmt.Errorf("decode builtin team %s: %w", name, err)
		}
		team.Normalize()
		if strings.TrimSpace(team.ID) == "" {
			team.ID = strings.TrimSuffix(name, ext)
		}
		team.Source = "builtin"
		out[team.ID] = team
	}
	return out, nil
}

// mergeBuiltinAgents adds the Agents compiled into the engine. A workspace
// definition with the same name wins.
//
// A built-in Agent may declare a Skill the workspace has not linked, and that
// is not an error: the engine ships the definition, so the workspace owes it
// nothing. The reference is dropped with a warning instead, which costs the
// model the Skill index line and leaves the Agent otherwise usable.
func mergeBuiltinAgents(agents map[string]types.AgentConfig, skills map[string]types.Skill) (map[string]types.AgentConfig, error) {
	built, err := loadBuiltinAgents()
	if err != nil {
		return nil, err
	}
	for name, agent := range built {
		if _, exists := agents[name]; exists {
			continue
		}
		agent.Skills = pruneMissingSkills(agent.Name, agent.Skills, skills)
		agents[name] = agent
	}
	return agents, nil
}

func pruneMissingSkills(agentName string, declared []string, skills map[string]types.Skill) []string {
	if len(declared) == 0 {
		return declared
	}
	kept := make([]string, 0, len(declared))
	for _, name := range declared {
		if _, ok := skills[name]; !ok {
			logging.Warn("builtin agent references a skill this workspace has not installed", map[string]any{
				"agent":  agentName,
				"skill":  name,
				"effect": "the skill is dropped from the agent; its index line and tools are not granted",
			})
			continue
		}
		kept = append(kept, name)
	}
	return kept
}

func loadBuiltinAgents() (map[string]types.AgentConfig, error) {
	out := make(map[string]types.AgentConfig)
	entries, err := fs.ReadDir(builtin.Definitions(), "agents")
	if err != nil {
		return out, nil
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		file := path.Join("agents", entry.Name(), "AGENT.md")
		data, readErr := fs.ReadFile(builtin.Definitions(), file)
		if readErr != nil {
			continue
		}
		var agent types.AgentConfig
		body, parseErr := frontmatter.Parse(strings.NewReader(string(data)), &agent)
		if parseErr != nil {
			return nil, fmt.Errorf("decode builtin agent %s: %w", entry.Name(), parseErr)
		}
		agent.Body = strings.TrimSpace(string(body))
		if strings.TrimSpace(agent.Name) == "" {
			agent.Name = entry.Name()
		}
		agent.Source = "builtin"
		out[agent.Name] = agent
	}
	return out, nil
}

// ensureBuiltinBindings adds a Flow binding for the built-in meta Team when the
// Flow does not declare one.
//
// The binding is added in memory and never written: it exists so the runtime can
// resolve a target the user named, and so `--check-config` sees the same graph
// the runtime serves. It is marked builtin and user_only, which is what keeps it
// out of reach of the Team tool while leaving the person able to address it.
func ensureBuiltinBindings(flow types.Flow, teams map[string]types.Team) types.Flow {
	if _, defined := teams[metaTeamID]; !defined {
		return flow
	}
	for _, binding := range flow.Teams {
		if binding.TeamID == metaTeamID {
			return flow
		}
	}
	if flow.Teams == nil {
		flow.Teams = make(map[string]types.FlowTeamBinding)
	}
	flow.Teams[metaTeamID] = types.FlowTeamBinding{
		ID:       metaTeamID,
		TeamID:   metaTeamID,
		Inputs:   types.InputSpec{UserMessage: true},
		UserOnly: true,
		Builtin:  true,
	}
	return flow
}

// builtinBindingNames lists the bindings the loader added, for surfaces that
// want to separate "declared by this workspace" from "shipped with the engine".
func builtinBindingNames(flow types.Flow) []string {
	names := make([]string, 0, 1)
	for name, binding := range flow.Teams {
		if binding.Builtin {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// BuiltinAgentsMissingSkills reports, per built-in Agent present in defs, the
// Skills it declares but this workspace does not provide.
//
// The load drops those references so the Agent stays usable; this reports what
// was dropped, because a surface that only shows the pruned definition cannot
// tell "never declared" from "declared and unavailable".
func BuiltinAgentsMissingSkills(defs *types.Definitions) map[string][]string {
	out := make(map[string][]string)
	if defs == nil {
		return out
	}
	declared, err := loadBuiltinAgents()
	if err != nil {
		return out
	}
	for name, agent := range declared {
		current, ok := defs.Agents[name]
		if !ok || current.Source != "builtin" {
			continue
		}
		for _, skill := range agent.Skills {
			if _, installed := defs.Skills[skill]; !installed {
				out[name] = append(out[name], skill)
			}
		}
	}
	return out
}
