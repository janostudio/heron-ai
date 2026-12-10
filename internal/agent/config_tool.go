package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// ConfigToolName is the model-facing name of the read-only configuration tool.
const ConfigToolName = "Config"

// ConfigTool reads the definitions the runtime is currently serving.
//
// The file tools cannot answer "what is the Flow actually running right now":
// reads of the definition tree are filtered by ownership, and a file on disk is
// not the same thing as the published tree — an override in settings.json, a
// binding the engine added, or a definition published mid-session all make the
// files a stale answer. This tool reports the snapshot, which is what the
// runtime will use on the next turn.
type ConfigTool struct {
	store *types.DefinitionStore
}

// NewConfigTool builds the tool over the store it reports from.
func NewConfigTool(store *types.DefinitionStore) *ConfigTool {
	return &ConfigTool{store: store}
}

func (t *ConfigTool) Name() string { return ConfigToolName }

func (t *ConfigTool) Description() string {
	return "Read the configuration this runtime is currently serving: the Flow graph (entry, bindings, " +
		"can_activate edges), each Team's calls and inputs, and each Agent's system prompt, model and tools. " +
		"Sections are optional; asking for none returns the Flow graph only, because that is the smallest " +
		"answer that still explains where a turn can go. This is the published snapshot, not the files on " +
		"disk: overrides from settings.json and bindings added by the engine are already applied."
}

func (t *ConfigTool) NeedsApproval() bool { return false }

func (t *ConfigTool) Execution() types.ToolExecutionSpec {
	return types.ToolExecutionSpec{Class: types.ToolReadOnly}
}

func (t *ConfigTool) Parameters() map[string]any {
	return map[string]any{
		"section": map[string]any{
			"type": "string",
			"enum": []string{"flow", "teams", "agents", "models", "all"},
			"description": "Which section to return. flow = the graph and its edges; teams = call definitions and inputs; " +
				"agents = system prompt text, model and tools; models = the registry overview without credentials; " +
				"all = every section in one response. Default flow.",
		},
		"name": map[string]any{
			"type":        "string",
			"description": "Optional binding or Agent name. When set, only that entry is returned for teams/agents.",
		},
	}
}

func (t *ConfigTool) Execute(ctx context.Context, params map[string]any) (*types.ToolResult, error) {
	if t == nil || t.store == nil {
		return &types.ToolResult{Success: false, Error: "config tool is not configured"}, nil
	}
	defs := t.store.Snapshot()
	if defs == nil {
		return &types.ToolResult{Success: false, Error: "no definitions are published yet"}, nil
	}
	section := strings.TrimSpace(stringParam(params, "section"))
	if section == "" {
		section = "flow"
	}
	name := strings.TrimSpace(stringParam(params, "name"))

	out := map[string]any{}
	switch section {
	case "flow":
		out["flow"] = flowView(defs)
	case "teams":
		out["teams"] = teamViews(defs, name)
	case "agents":
		out["agents"] = agentViews(defs, name)
	case "models":
		out["models"] = modelView(defs)
	case "all":
		out["flow"] = flowView(defs)
		out["teams"] = teamViews(defs, name)
		out["agents"] = agentViews(defs, name)
		out["models"] = modelView(defs)
	default:
		return &types.ToolResult{Success: false, Error: fmt.Sprintf("unknown section %q; use flow, teams, agents, models or all", section)}, nil
	}

	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return &types.ToolResult{Success: false, Error: err.Error()}, nil
	}
	return &types.ToolResult{Success: true, Content: string(data)}, nil
}

func flowView(defs *types.Definitions) map[string]any {
	bindings := make([]map[string]any, 0, len(defs.Flow.Teams))
	names := make([]string, 0, len(defs.Flow.Teams))
	for name := range defs.Flow.Teams {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		binding := defs.Flow.Teams[name]
		entry := map[string]any{
			"binding":      name,
			"team":         binding.TeamID,
			"entry":        name == defs.Flow.EntryTeamID,
			"lifecycle":    string(binding.EffectiveLifecycle()),
			"can_activate": emptyIfNil(binding.CanActivate),
			"depends_on":   emptyIfNil(binding.DependsOn),
			"inputs":       inputView(binding.Inputs),
		}
		if binding.UserOnly {
			entry["user_only"] = true
		}
		if binding.Builtin {
			entry["builtin"] = true
		}
		if binding.OnProceed != nil {
			entry["on_proceed"] = map[string]any{
				"action":      binding.OnProceed.Action,
				"teams":       emptyIfNil(binding.OnProceed.Teams),
				"from_record": binding.OnProceed.FromRecord,
				"routes":      binding.OnProceed.Routes,
				"default":     emptyIfNil(binding.OnProceed.Default),
			}
		}
		bindings = append(bindings, entry)
	}
	return map[string]any{
		"flow":     defs.Flow.ID,
		"entry":    defs.Flow.EntryTeamID,
		"bindings": bindings,
	}
}

func teamViews(defs *types.Definitions, only string) []map[string]any {
	names := make([]string, 0, len(defs.Teams))
	for name := range defs.Teams {
		if only != "" && !matchesName(name, only, defs, true) {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]map[string]any, 0, len(names))
	for _, name := range names {
		team := defs.Teams[name]
		calls := make([]map[string]any, 0, len(team.Calls))
		callNames := make([]string, 0, len(team.Calls))
		for callName := range team.Calls {
			callNames = append(callNames, callName)
		}
		sort.Strings(callNames)
		for _, callName := range callNames {
			call := team.Calls[callName]
			entry := map[string]any{
				"call":    callName,
				"type":    call.Type,
				"inputs":  inputView(call.Inputs),
				"output":  call.Output.Record,
				"depends": emptyIfNil(call.DependsOn),
			}
			if call.AgentID != "" {
				entry["agent"] = call.AgentID
			}
			if call.Command != nil {
				entry["command"] = call.Command.Command
			}
			calls = append(calls, entry)
		}
		view := map[string]any{
			"team":    name,
			"goal":    team.Goal,
			"calls":   calls,
			"outputs": team.Output.Record,
		}
		if team.Source != "" {
			view["source"] = team.Source
		}
		out = append(out, view)
	}
	return out
}

func agentViews(defs *types.Definitions, only string) []map[string]any {
	names := make([]string, 0, len(defs.Agents))
	for name := range defs.Agents {
		if only != "" && name != only {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]map[string]any, 0, len(names))
	for _, name := range names {
		agent := defs.Agents[name]
		view := map[string]any{
			"agent": name,
			"model": agent.Model.Model,
			"tools": emptyIfNil(agent.Tools.Builtin),
			"body":  agent.Body,
		}
		if agent.Source != "" {
			view["source"] = agent.Source
		}
		if len(agent.Skills) > 0 {
			view["skills"] = agent.Skills
		}
		if agent.Loop.MaxRounds > 0 {
			view["max_rounds"] = agent.Loop.MaxRounds
		}
		if agent.HITL != nil {
			view["hitl"] = map[string]any{
				"enabled": agent.HITL.Enabled,
				"require": emptyIfNil(agent.HITL.Require),
			}
		}
		out = append(out, view)
	}
	return out
}

// modelView reports which model an Agent inherits and what it costs to change
// it — never the endpoint or the credential, which are the operator's business.
func modelView(defs *types.Definitions) map[string]any {
	named := 0
	for _, agent := range defs.Agents {
		if strings.TrimSpace(agent.Model.Model) != "" {
			named++
		}
	}
	return map[string]any{
		"agents_naming_a_model": named,
		"agents_total":          len(defs.Agents),
		"note":                  "an Agent with no model uses the default from models.json; changing that default changes every such Agent",
	}
}

func inputView(spec types.InputSpec) map[string]any {
	view := map[string]any{
		"user_message": spec.UserMessage,
		"flow_records": emptyIfNil(spec.FlowRecords),
	}
	if len(spec.TeamRecords) > 0 {
		view["team_records"] = spec.TeamRecords
	}
	if len(spec.Records) > 0 {
		bound := make([]map[string]any, 0, len(spec.Records))
		for _, binding := range spec.Records {
			bound = append(bound, map[string]any{"from": binding.From, "record": binding.Record})
		}
		view["records"] = bound
	}
	return view
}

// matchesName resolves a binding name to its Team definition id, so a caller can
// ask either way round.
func matchesName(teamID, wanted string, defs *types.Definitions, fromTeamSide bool) bool {
	if teamID == wanted {
		return true
	}
	for _, binding := range defs.Flow.Teams {
		if binding.TeamID != teamID {
			continue
		}
		if binding.ID == wanted {
			return true
		}
	}
	return false
}

func emptyIfNil(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}
