package config

import (
	"encoding/json"
	"fmt"
	"sort"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// agentOverrideWildcard is the entry that applies to every agent. A named entry
// applies after it and wins on the fields both set, so a deployment can state a
// baseline once and keep the exceptions in one place.
const agentOverrideWildcard = "*"

// agentOverridesSection is the shape of the settings.json "agents" section.
type agentOverridesSection struct {
	Agents map[string]json.RawMessage `json:"agents"`
}

// LoadAgentOverrides returns the per-agent overrides declared in
// .agents/settings.json.
//
// The section is kept as raw JSON rather than decoded into AgentConfig because
// an override is a patch: every field it does not mention has to be
// distinguishable from a field it set to a zero value.
func (l *ConfigLoader) LoadAgentOverrides() (map[string]json.RawMessage, error) {
	data, present := l.settingsBytes()
	if !present {
		return nil, nil
	}
	var section agentOverridesSection
	if err := json.Unmarshal(data, &section); err != nil {
		return nil, fmt.Errorf(".agents/settings.json: decode agents: %w", err)
	}
	return section.Agents, nil
}

// applyAgentOverrides merges the settings-level overrides onto the definitions
// loaded from disk.
//
// The overrides are deployment policy. An agent definition ships with the team
// package that owns it, so without an override the operator cannot change which
// model a deployment runs or which tools it exposes without forking the package.
// Applying them here — after the files are parsed, before validation — keeps the
// files as the author wrote them and makes the effective configuration the one
// that gets validated.
func applyAgentOverrides(agents map[string]types.AgentConfig, overrides map[string]json.RawMessage) error {
	if len(overrides) == 0 {
		return nil
	}

	// A named override with no matching agent is a typo that would otherwise do
	// nothing at all, leaving the operator convinced a model was pinned.
	for name := range overrides {
		if name == agentOverrideWildcard {
			continue
		}
		if _, ok := agents[name]; !ok {
			return fmt.Errorf(".agents/settings.json: agents.%s overrides an unknown agent", name)
		}
	}

	wildcard := overrides[agentOverrideWildcard]
	names := make([]string, 0, len(agents))
	for name := range agents {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		agent := agents[name]
		base, err := agentToPatchMap(agent)
		if err != nil {
			return err
		}
		if len(wildcard) > 0 {
			if base, err = mergedAgentPatch(base, wildcard, agentOverrideWildcard); err != nil {
				return err
			}
		}
		if patch, ok := overrides[name]; ok {
			if base, err = mergedAgentPatch(base, patch, name); err != nil {
				return err
			}
		}

		updated, err := agentFromPatchMap(base)
		if err != nil {
			return fmt.Errorf(".agents/settings.json: agents.%s: %w", name, err)
		}
		if updated.Name != agent.Name {
			return fmt.Errorf(
				".agents/settings.json: agents.%s renames the agent to %q; rename the AGENT.md instead",
				name, updated.Name)
		}
		// The merged result is what runs, so it is the one that has to satisfy
		// the configuration rules — an override can introduce the same invalid
		// context or loop values a hand-written file could.
		if err := validateAgentPolicy(*updated); err != nil {
			return err
		}
		agents[name] = *updated
	}
	return nil
}

func mergedAgentPatch(base map[string]any, raw json.RawMessage, label string) (map[string]any, error) {
	var patch map[string]any
	if err := json.Unmarshal(raw, &patch); err != nil {
		return nil, fmt.Errorf(".agents/settings.json: agents.%s: %w", label, err)
	}
	return mergePatchMap(base, patch), nil
}

// mergePatchMap overlays patch onto base.
//
// Rules: an object merges into an object, so "model": {"model": "x"} keeps the
// agent's other model settings; anything else replaces, because a tool list is
// the operator's whole intent, not an addition to the author's; and null deletes
// the key, which is how "go back to the default" is spelled.
func mergePatchMap(base, patch map[string]any) map[string]any {
	out := make(map[string]any, len(base)+len(patch))
	for key, value := range base {
		out[key] = value
	}
	for key, value := range patch {
		if value == nil {
			delete(out, key)
			continue
		}
		existing, exists := out[key]
		if !exists {
			out[key] = value
			continue
		}
		existingMap, existingIsMap := existing.(map[string]any)
		patchMap, patchIsMap := value.(map[string]any)
		if existingIsMap && patchIsMap {
			out[key] = mergePatchMap(existingMap, patchMap)
			continue
		}
		out[key] = value
	}
	return out
}

// agentToPatchMap renders an agent definition as the generic map an override is
// merged into. Going through JSON keeps the merge in the same field names the
// operator writes, instead of a second hand-written overlay per field.
func agentToPatchMap(agent types.AgentConfig) (map[string]any, error) {
	data, err := json.Marshal(agent)
	if err != nil {
		return nil, fmt.Errorf("encode agent %q for overrides: %w", agent.Name, err)
	}
	result := map[string]any{}
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, fmt.Errorf("decode agent %q for overrides: %w", agent.Name, err)
	}
	return result, nil
}

func agentFromPatchMap(patch map[string]any) (*types.AgentConfig, error) {
	data, err := json.Marshal(patch)
	if err != nil {
		return nil, fmt.Errorf("encode merged agent: %w", err)
	}
	var agent types.AgentConfig
	if err := json.Unmarshal(data, &agent); err != nil {
		return nil, fmt.Errorf("decode merged agent: %w", err)
	}
	return &agent, nil
}
