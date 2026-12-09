package view

import (
	"encoding/json"
	"sort"

	"github.com/heron-ai/heron-engine/internal/config"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// definitionSnapshot returns the definitions the runtime is currently serving.
//
// It reads the store rather than the startup tree: a published definition
// (teams install, an edited AGENT.md followed by a reload) makes the startup
// snapshot stale, and a configuration page showing stale values is worse than
// no page — it looks authoritative.
func (h *Handler) definitionSnapshot() *types.Definitions {
	if h.definitions == nil {
		return nil
	}
	return h.definitions.Snapshot()
}

// teamsSnapshot reports every Team together with the Flow bindings that
// activate it.
//
// Lifecycle belongs to the binding, not to the Team, so a page that showed only
// teams/*.yml would report the wrong session model. The bindings are included
// for that reason, not as navigation.
func (h *Handler) teamsSnapshot() []map[string]any {
	definitions := h.definitionSnapshot()
	if definitions == nil {
		return nil
	}

	names := make([]string, 0, len(definitions.Teams))
	for name := range definitions.Teams {
		names = append(names, name)
	}
	sort.Strings(names)

	out := make([]map[string]any, 0, len(names))
	for _, name := range names {
		team := definitions.Teams[name]
		entry := structToMap(team)
		if entry == nil {
			continue
		}
		entry["name"] = name
		entry["bindings"] = teamBindings(definitions, team.ID)
		out = append(out, entry)
	}
	return out
}

func teamBindings(definitions *types.Definitions, teamID string) []map[string]any {
	bindings := make([]map[string]any, 0, 1)
	for alias, binding := range definitions.Flow.Teams {
		if binding.TeamID != teamID {
			continue
		}
		bindings = append(bindings, map[string]any{
			"alias":     alias,
			"lifecycle": string(binding.EffectiveLifecycle()),
		})
	}
	sort.Slice(bindings, func(i, j int) bool {
		return bindings[i]["alias"].(string) < bindings[j]["alias"].(string)
	})
	return bindings
}

// agentsSnapshot reports every Agent definition with its effective model.
//
// model_source answers the question the definition files cannot: an Agent
// declares one model, a deployment may override it from settings.json, and the
// value that runs is the merged one. Without the source label the page would
// show a model that does not appear in the file the reader is looking at.
func (h *Handler) agentsSnapshot() []map[string]any {
	definitions := h.definitionSnapshot()
	if definitions == nil {
		return nil
	}

	sources := modelSources(definitions)
	names := make([]string, 0, len(definitions.Agents))
	for name := range definitions.Agents {
		names = append(names, name)
	}
	sort.Strings(names)

	out := make([]map[string]any, 0, len(names))
	for _, name := range names {
		agent := definitions.Agents[name]
		entry := structToMap(agent)
		if entry == nil {
			continue
		}
		redactModelSecrets(entry)
		entry["name"] = name
		entry["model_source"] = sources[name]
		out = append(out, entry)
	}
	return out
}

// modelSources reports where each Agent's effective model came from.
func modelSources(definitions *types.Definitions) map[string]string {
	sources := make(map[string]string, len(definitions.Agents))
	for name := range definitions.Agents {
		sources[name] = "AGENT.md"
	}

	overrides, err := config.NewConfigLoader(".").LoadAgentOverrides()
	if err != nil || len(overrides) == 0 {
		return sources
	}
	wildcard := overrideSetsModel(overrides["*"])
	for name := range definitions.Agents {
		if overrideSetsModel(overrides[name]) {
			sources[name] = "settings.agents." + name
			continue
		}
		if wildcard {
			sources[name] = "settings.agents.*"
		}
	}
	return sources
}

// overrideSetsModel reports whether an override patch pins the model name. An
// override that only touches tools or budget leaves the definition's model in
// force, and labelling it as the source would be a lie the reader cannot catch.
func overrideSetsModel(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var patch struct {
		Model struct {
			Model string `json:"model"`
		} `json:"model"`
	}
	if err := json.Unmarshal(raw, &patch); err != nil {
		return false
	}
	return patch.Model.Model != ""
}

// redactModelSecrets removes the endpoint and credential from an Agent's model
// section. A page is read by anyone who can reach the server; base_url names an
// endpoint the operator may not have published, and api_key is a credential.
func redactModelSecrets(entry map[string]any) {
	model, ok := entry["model"].(map[string]any)
	if !ok {
		return
	}
	delete(model, "api_key")
	delete(model, "base_url")
	delete(model, "models_url")
}

// structToMap renders a definition struct through JSON so the page sees exactly
// the field names the config files use.
func structToMap(value any) map[string]any {
	data, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	result := map[string]any{}
	if err := json.Unmarshal(data, &result); err != nil {
		return nil
	}
	return result
}
