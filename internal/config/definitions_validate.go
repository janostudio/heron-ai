package config

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func validateAgentCallDefinitions(flow types.Flow, teams map[string]types.Team, agents map[string]types.AgentConfig, flowTeamScopes map[string]string) error {
	for flowTeamName, binding := range flow.Teams {
		team, ok := teams[binding.TeamID]
		if !ok {
			return fmt.Errorf("flow team %q references missing definition %q", flowTeamName, binding.TeamID)
		}
		if _, ok := flowTeamScopes[binding.TeamID]; ok {
			continue
		}
		for callName, call := range team.Calls {
			if call.Type != types.CallAgent {
				continue
			}
			if _, ok := agents[call.AgentID]; !ok {
				return fmt.Errorf(
					"team %q call %q references missing agent definition %q",
					binding.TeamID,
					callName,
					call.AgentID,
				)
			}
		}
	}
	return nil
}

// builtinRecordProducers are records the engine publishes itself. They have no
// definition entry to point at, so they are exempt from the producer check.
var builtinRecordProducers = map[string]struct{}{
	"TeamFailureReport": {},
	"TaskBrief":         {},
	"TaskSummary":       {},
}

// recordPlaceholder matches ${records.<Name>...} in a command call.
var recordPlaceholder = regexp.MustCompile(`\$\{records\.([A-Za-z0-9_.-]+)`)

// validateRecordReferences closes two gaps that used to surface only at
// runtime, as an empty input or a failed command:
//
//  1. An input naming a record no Team or Call publishes. The turn then starts
//     without that record and the agent reports "no evidence" instead of the
//     configuration error it actually is.
//  2. A command call using ${records.X...} without declaring X in its inputs.
//     The command fails on the missing field, which reads like a runtime bug.
//
// Only local Teams are checked; package-scoped Teams resolve their own calls.
func validateRecordReferences(flow types.Flow, teams map[string]types.Team, flowTeamScopes map[string]string) error {
	producers := map[string]string{}
	register := func(name, where string) {
		if strings.TrimSpace(name) == "" {
			return
		}
		if _, exists := producers[name]; !exists {
			producers[name] = where
		}
	}

	for flowTeamName, binding := range flow.Teams {
		team, ok := teams[binding.TeamID]
		if !ok {
			continue
		}
		if _, scoped := flowTeamScopes[binding.TeamID]; scoped {
			continue
		}
		_ = flowTeamName
		register(team.Output.Record, "team "+team.ID)
		register(team.Outputs.Record, "team "+team.ID)
		for _, output := range team.Output.Records {
			register(output.Record, "team "+team.ID)
		}
		for _, output := range team.Outputs.Records {
			register(output.Record, "team "+team.ID)
		}
		for callName, call := range team.Calls {
			where := "team " + team.ID + " call " + callName
			register(call.Output.Record, where)
			for _, output := range call.Output.Records {
				register(output.Record, where)
			}
		}
	}

	checkInputs := func(owner string, spec types.InputSpec) error {
		for _, name := range spec.FlowRecords {
			if err := requireProducer(owner, name, producers); err != nil {
				return err
			}
		}
		for _, name := range spec.TeamRecords {
			if err := requireProducer(owner, name, producers); err != nil {
				return err
			}
		}
		for _, input := range spec.Records {
			if err := requireProducer(owner, input.Record, producers); err != nil {
				return err
			}
		}
		return nil
	}

	for flowTeamName, binding := range flow.Teams {
		team, ok := teams[binding.TeamID]
		if !ok {
			continue
		}
		if _, scoped := flowTeamScopes[binding.TeamID]; scoped {
			continue
		}
		if err := checkInputs("flow team "+flowTeamName, binding.Inputs); err != nil {
			return err
		}
		if err := checkInputs("team "+team.ID, team.Inputs); err != nil {
			return err
		}
		for callName, call := range team.Calls {
			owner := "team " + team.ID + " call " + callName
			if err := checkInputs(owner, call.Inputs); err != nil {
				return err
			}
			if err := validateCommandPlaceholders(owner, call); err != nil {
				return err
			}
		}
	}

	// A command call interpolates its records into the environment before any
	// agent runs, so it cannot resolve the caller's own output record until that
	// caller's turn ends; the dispatch holds for the boundary. Naming it at load
	// time keeps that wait from reading as a stall and keeps a missing record
	// from being reported as a placeholder bug.
	for _, warning := range DispatchRecordWarnings(flow, teams) {
		logging.Warn(warning, nil)
	}
	return nil
}

// DispatchRecordWarnings lists dispatch edges whose callee reads the caller's
// own output record from a command call. The record is published when the
// caller's turn ends, so such a call can only succeed if the dispatch waits for
// that boundary.
func DispatchRecordWarnings(flow types.Flow, teams map[string]types.Team) []string {
	names := make([]string, 0, len(flow.Teams))
	for name := range flow.Teams {
		names = append(names, name)
	}
	sort.Strings(names)
	warnings := make([]string, 0)
	for _, name := range names {
		binding := flow.Teams[name]
		output := teams[binding.TeamID].Output.Record
		if strings.TrimSpace(output) == "" {
			continue
		}
		targets := append([]string(nil), binding.CanActivate...)
		sort.Strings(targets)
		for _, target := range targets {
			targetBinding, ok := flow.Teams[target]
			if !ok {
				continue
			}
			targetTeam, ok := teams[targetBinding.TeamID]
			if !ok || !targetTeam.CommandCallReadsRecord(output) {
				continue
			}
			warnings = append(warnings, fmt.Sprintf(
				"%s dispatches %s, whose command call reads %s: that record is published when %s's turn ends, so the dispatch waits for it",
				name, target, output, name))
		}
	}
	return warnings
}

func requireProducer(owner, record string, producers map[string]string) error {
	if strings.TrimSpace(record) == "" {
		return nil
	}
	if _, builtin := builtinRecordProducers[record]; builtin {
		return nil
	}
	if _, exists := producers[record]; exists {
		return nil
	}
	return fmt.Errorf("%s inputs reference record %q, but no team or call publishes it", owner, record)
}

// validateCommandPlaceholders enforces the documented rule that a command may
// only interpolate records its inputs declare. Failing here beats failing at
// runtime with "missing field".
func validateCommandPlaceholders(owner string, call types.Call) error {
	if call.Command == nil {
		return nil
	}
	declared := map[string]struct{}{}
	for _, name := range call.Inputs.FlowRecords {
		declared[name] = struct{}{}
	}
	for _, name := range call.Inputs.TeamRecords {
		declared[name] = struct{}{}
	}
	for _, input := range call.Inputs.Records {
		if input.Record != "" {
			declared[input.Record] = struct{}{}
		}
		if input.As != "" {
			declared[input.As] = struct{}{}
		}
	}

	texts := []string{call.Command.Command}
	texts = append(texts, call.Command.Args...)
	for _, value := range call.Command.Env {
		texts = append(texts, value)
	}
	for _, text := range texts {
		for _, match := range recordPlaceholder.FindAllStringSubmatch(text, -1) {
			name := match[1]
			// ${records.X.Summary} / ${records.X.Data.y}: the record is the
			// first segment.
			if dot := strings.Index(name, "."); dot >= 0 {
				name = name[:dot]
			}
			if _, ok := declared[name]; ok {
				continue
			}
			return fmt.Errorf("%s command references ${records.%s}, but its inputs do not declare that record", owner, name)
		}
	}
	return nil
}

func validateAgentSupportDefinitions(
	flow types.Flow,
	teams map[string]types.Team,
	agents map[string]types.AgentConfig,
	skills map[string]types.Skill,
	flowTeamScopes map[string]string,
) error {
	for flowTeamName, binding := range flow.Teams {
		team, ok := teams[binding.TeamID]
		if !ok {
			return fmt.Errorf("flow team %q references missing definition %q", flowTeamName, binding.TeamID)
		}
		if _, ok := flowTeamScopes[binding.TeamID]; ok {
			continue
		}
		for callName, call := range team.Calls {
			if call.Type != types.CallAgent {
				continue
			}
			agent, ok := agents[call.AgentID]
			if !ok {
				return fmt.Errorf("team %q call %q references missing agent %q", binding.TeamID, callName, call.AgentID)
			}
			for _, skillName := range agent.Skills {
				if _, ok := skills[skillName]; !ok {
					return fmt.Errorf("agent %q references missing skill %q (declared in agents/%s/AGENT.md): add .agents/skills/%s/SKILL.md, fix that file's name: field, or remove the reference", agent.Name, skillName, agent.Name, skillName)
				}
			}
		}
	}
	return nil
}

// validateEventSubscriptions checks the Flow's event subscriptions. The flow
// file's unknown keys are dropped silently by the decoder, so a misspelled
// subscription would simply never fire: this is where a wrong one is refused.
func validateEventSubscriptions(flow types.Flow) error {
	seen := make(map[string]bool, len(flow.Events))
	for _, sub := range flow.Events {
		id := strings.TrimSpace(sub.ID)
		if id == "" {
			return fmt.Errorf("event subscription requires an id")
		}
		if seen[id] {
			return fmt.Errorf("duplicate event subscription %q", id)
		}
		seen[id] = true
		if strings.TrimSpace(sub.On.Source) == "" {
			return fmt.Errorf("event %q: on.source is required", id)
		}
		pattern := strings.TrimSpace(sub.On.Type)
		if pattern == "" {
			return fmt.Errorf("event %q: on.type is required", id)
		}
		if strings.Contains(pattern, "*") && !strings.HasSuffix(pattern, "*") {
			return fmt.Errorf("event %q: on.type supports a trailing * only: %q", id, pattern)
		}
		team := strings.TrimSpace(sub.Team)
		if team == "" {
			return fmt.Errorf("event %q: team is required", id)
		}
		binding, ok := flow.Teams[team]
		if !ok {
			return fmt.Errorf("event %q: team %q is not a binding of this flow", id, team)
		}
		if binding.EffectiveLifecycle().IsIsolated() {
			return fmt.Errorf("event %q: team %q uses lifecycle isolated; an event can only start a shared team", id, team)
		}
		if filter := strings.TrimSpace(sub.Filter); filter != "" {
			if _, _, ok := types.SplitEventFilter(filter); !ok {
				// Name the offending path when it is the reason, so the message
				// says which field is unknown rather than only that the shape is off.
				if parts := strings.SplitN(filter, "==", 2); len(parts) == 2 {
					if pathErr := types.ValidateEventPath(parts[0]); pathErr != nil {
						return fmt.Errorf("event %q: filter %v", id, pathErr)
					}
				}
				return fmt.Errorf("event %q: filter %q is not a field comparison (want \"path == value\")", id, filter)
			}
		}
		for key, value := range sub.Dispatch {
			if strings.TrimSpace(key) == "" {
				return fmt.Errorf("event %q: dispatch key must not be empty", id)
			}
			if strings.TrimSpace(value) == "" {
				return fmt.Errorf("event %q: dispatch %q must name a field", id, key)
			}
			if pathErr := types.ValidateEventPath(value); pathErr != nil {
				return fmt.Errorf("event %q: dispatch %q: %v", id, key, pathErr)
			}
		}
	}
	return nil
}
