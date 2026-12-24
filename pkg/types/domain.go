package types

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// Flow is the V1 Flow definition. It owns the available Team definitions and
// identifies the entry Team. Flow execution state belongs to FlowSession.
type Flow struct {
	ID          string                     `yaml:"id" json:"id"`
	EntryTeamID string                     `yaml:"entry" json:"entry"`
	Teams       map[string]FlowTeamBinding `yaml:"teams" json:"teams"`
	Workspace   *WorkspaceConfig           `yaml:"workspace,omitempty" json:"workspace,omitempty"`
	// AllowUserTaskContinue lets a person continue an isolated task their
	// session's Teams dispatched by naming its task_key in the message, instead
	// of going through the entry Team. Off by default: a dispatched task belongs
	// to its dispatcher, and only a flow that opts in accepts the person's
	// message as a continuation of it.
	AllowUserTaskContinue bool `yaml:"allow_user_task_continue,omitempty" json:"allow_user_task_continue,omitempty"`
	// Subscriptions name which Teams are woken by a bounded TaskSummary when a
	// person continues a task directly (an addressed task bypasses its
	// dispatcher). Empty means nobody is subscribed.
	Subscriptions []FlowSubscription `yaml:"subscriptions,omitempty" json:"subscriptions,omitempty"`
	// Events declare external triggers: which event starts a turn at which
	// Team. Separate from Subscriptions on purpose — that one is team-to-team
	// milestone mail, this one is an external entry point.
	Events []FlowEventSub `yaml:"events,omitempty" json:"events,omitempty"`
}

// FlowEventSub binds one external event pattern to a Team. On matches the
// event, Filter decides whether this delivery should run at all, and Dispatch
// maps event fields to the dispatch values a command call reads.
type FlowEventSub struct {
	ID       string            `yaml:"id" json:"id"`
	On       EventMatch        `yaml:"on" json:"on"`
	Team     string            `yaml:"team" json:"team"`
	Filter   string            `yaml:"filter,omitempty" json:"filter,omitempty"`
	Dispatch map[string]string `yaml:"dispatch,omitempty" json:"dispatch,omitempty"`
}

// EventMatch is the matching condition of one subscription. Source is exact;
// Type is exact, or a prefix when it ends with "*".
type EventMatch struct {
	Source string `yaml:"source" json:"source"`
	Type   string `yaml:"type,omitempty" json:"type,omitempty"`
}

// FlowSubscription binds a subscriber Team to milestone events of the Teams it
// watches. Of restricts the source Teams (empty = every binding). Events
// restricts the statuses (empty = every terminal status). Mode is summary/detail
// but only summary notifications are produced by the runtime.
type FlowSubscription struct {
	Subscriber string   `yaml:"subscriber" json:"subscriber"`
	Of         []string `yaml:"of,omitempty" json:"of,omitempty"`
	Events     []string `yaml:"events,omitempty" json:"events,omitempty"`
	Mode       string   `yaml:"mode,omitempty" json:"mode,omitempty"`
	UserFacing bool     `yaml:"user_facing,omitempty" json:"user_facing,omitempty"`
}

// Normalize fills Flow-local Team names from their map keys. The config
// loader should call this immediately after decoding a Flow.
func (f *Flow) Normalize() {
	for name, binding := range f.Teams {
		if binding.ID == "" {
			binding.ID = name
			f.Teams[name] = binding
		}
	}
}

// FlowTeamBinding binds a Team definition into a Flow. The map key is the
// Flow-local Team name; TeamID points to the reusable Team definition under
// .agents/teams/.
//
// Teams are peers. A binding carries no role: the only structural difference
// between Teams is which one the Flow enters first. What a Team may activate is
// declared by CanActivate, and where its result goes follows from who
// activated it.
type FlowTeamBinding struct {
	ID          string   `yaml:"-" json:"id"`
	TeamID      string   `yaml:"team" json:"team"`
	CanActivate []string `yaml:"can_activate,omitempty" json:"can_activate,omitempty"`
	DependsOn   []string `yaml:"depends_on,omitempty" json:"depends_on,omitempty"`
	// Lifecycle selects how many sessions this Team has inside one FlowSession:
	// "shared" (default, one session reused by every dispatch) or "isolated"
	// (one session per task).
	Lifecycle TeamLifecycleMode `yaml:"lifecycle,omitempty" json:"lifecycle,omitempty"`
	Inputs    InputSpec         `yaml:"inputs,omitempty" json:"inputs,omitempty"`
	OnProceed *Route            `yaml:"on_proceed,omitempty" json:"on_proceed,omitempty"`
	// UserOnly restricts this binding to turns a person started. A Team that
	// answers a question about the Flow itself must not be reachable by another
	// Team's Team tool, or a model could dispatch to it on its own; reachability
	// is otherwise decided by can_activate, and an empty can_activate currently
	// means "unrestricted".
	UserOnly bool `yaml:"user_only,omitempty" json:"user_only,omitempty"`
	// Builtin marks a binding the engine added for a definition it ships, so a
	// surface that lists bindings can say where this one came from.
	Builtin bool `yaml:"-" json:"builtin,omitempty"`
}

// EffectiveLifecycle returns the binding's lifecycle, defaulting to shared.
func (b FlowTeamBinding) EffectiveLifecycle() TeamLifecycleMode {
	return NormalizeTeamLifecycle(b.Lifecycle)
}

// UnmarshalYAML decodes a binding and rejects the removed `coordinator` key.
// Silently ignoring it would let an old Flow load and quietly change how it
// routes, so it is reported with the replacement instead.
func (b *FlowTeamBinding) UnmarshalYAML(node *yaml.Node) error {
	type plain FlowTeamBinding
	var decoded plain
	if err := node.Decode(&decoded); err != nil {
		return err
	}
	if node.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(node.Content); i += 2 {
			if node.Content[i].Value == "coordinator" {
				return fmt.Errorf(
					"line %d: the binding key \"coordinator\" has been removed; Teams are peers and the Flow's entry Team is set with `entry`",
					node.Content[i].Line,
				)
			}
		}
	}
	*b = FlowTeamBinding(decoded)
	return nil
}

// Team is the V1 Team definition. A Team directly coordinates Calls. Each
// Call targets an Agent, Shell Command, or Webhook.
type Team struct {
	ID string `yaml:"id" json:"id"`
	// Source is "builtin" for a definition compiled into the engine and empty
	// for one loaded from the workspace tree.
	Source    string           `yaml:"-" json:"source,omitempty"`
	Calls     map[string]Call  `yaml:"calls,omitempty" json:"calls,omitempty"`
	Inputs    InputSpec        `yaml:"inputs,omitempty" json:"inputs,omitempty"`
	Output    OutputSpec       `yaml:"output,omitempty" json:"output,omitempty"`
	Outputs   OutputSpec       `yaml:"outputs,omitempty" json:"outputs,omitempty"`
	State     StateConfig      `yaml:"state,omitempty" json:"state,omitempty"`
	Goal      string           `yaml:"goal,omitempty" json:"goal,omitempty"`
	Workspace *WorkspaceConfig `yaml:"workspace,omitempty" json:"workspace,omitempty"`
}

// CommandCallReadsRecord reports whether any command call of the team declares
// record among its flow-record inputs.
//
// A command call renders its records into the environment before any agent
// runs, so an unresolvable one fails the call. An agent call reads records as
// context and simply sees one input less, which is why only command calls make
// a dispatch wait for a record that is not published yet.
func (t Team) CommandCallReadsRecord(record string) bool {
	if strings.TrimSpace(record) == "" {
		return false
	}
	for _, call := range t.Calls {
		if call.Type != CallCommand {
			continue
		}
		for _, name := range call.Inputs.FlowRecords {
			if name == record {
				return true
			}
		}
	}
	return false
}

// StateConfig bounds the State extension for one Team. Enabled controls the
// session-scope snapshot writes; MaxItems and MaxChars bound both that snapshot
// and the per-block files the State tool writes, so the configured numbers are
// the limits a call actually encounters.
type StateConfig struct {
	Enabled       bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	MaxItems      int  `yaml:"max_items,omitempty" json:"max_items,omitempty"`
	MaxChars      int  `yaml:"max_chars,omitempty" json:"max_chars,omitempty"`
	InjectSummary bool `yaml:"inject_summary,omitempty" json:"inject_summary,omitempty"`
}

func (o OutputSpec) IsZero() bool {
	return o.From == "" && o.Record == "" && o.Description == "" && len(o.Records) == 0
}

// Normalize fills Call IDs from the Team call map keys. The config loader
// should call this immediately after decoding a Team.
func (t *Team) Normalize() {
	for name, call := range t.Calls {
		if call.ID == "" {
			call.ID = name
			t.Calls[name] = call
		}
	}
	if t.Output.IsZero() && !t.Outputs.IsZero() {
		t.Output = t.Outputs
	}
}

// Validate checks a Team and all of its Calls without requiring a complete
// Flow graph.
func (t Team) Validate() error {
	if strings.TrimSpace(t.ID) == "" {
		return fmt.Errorf("team id is required")
	}
	t.Normalize()

	callNames := make(map[string]struct{}, len(t.Calls))
	for name, call := range t.Calls {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("team %q: call name is required", t.ID)
		}
		if call.ID != name {
			return fmt.Errorf("team %q: call key %q does not match call id %q", t.ID, name, call.ID)
		}
		if err := call.Validate(); err != nil {
			return fmt.Errorf("team %q: %w", t.ID, err)
		}
		callNames[name] = struct{}{}
	}

	for _, call := range t.Calls {
		for _, dependency := range call.DependsOn {
			if _, ok := callNames[dependency]; !ok {
				return fmt.Errorf("team %q: call %q depends on unknown call %q", t.ID, call.ID, dependency)
			}
			if dependency == call.ID {
				return fmt.Errorf("team %q: call %q cannot depend on itself", t.ID, call.ID)
			}
		}
	}
	if err := validateAcyclicCallDependencies(t.Calls); err != nil {
		return fmt.Errorf("team %q: %w", t.ID, err)
	}
	if err := validateTeamOutputs(t); err != nil {
		return fmt.Errorf("team %q: %w", t.ID, err)
	}

	return nil
}

func validateTeamOutputs(t Team) error {
	validateBinding := func(binding OutputBinding) error {
		if strings.TrimSpace(binding.From) == "" {
			return fmt.Errorf("output record %q: from call is required", binding.Record)
		}
		if _, ok := t.Calls[binding.From]; !ok {
			return fmt.Errorf("output references unknown call %q", binding.From)
		}
		if strings.TrimSpace(binding.Record) == "" {
			return fmt.Errorf("output from call %q: record is required", binding.From)
		}
		return nil
	}

	if !t.Output.IsZero() && len(t.Output.Records) == 0 {
		if strings.TrimSpace(t.Output.From) == "" {
			return fmt.Errorf("output: from call is required")
		}
		if _, ok := t.Calls[t.Output.From]; !ok {
			return fmt.Errorf("output references unknown call %q", t.Output.From)
		}
		if strings.TrimSpace(t.Output.Record) == "" {
			return fmt.Errorf("output from call %q: record is required", t.Output.From)
		}
	}
	if !t.Outputs.IsZero() && len(t.Outputs.Records) == 0 {
		if strings.TrimSpace(t.Outputs.From) == "" {
			return fmt.Errorf("outputs: from call is required")
		}
		if _, ok := t.Calls[t.Outputs.From]; !ok {
			return fmt.Errorf("outputs references unknown call %q", t.Outputs.From)
		}
		if strings.TrimSpace(t.Outputs.Record) == "" {
			return fmt.Errorf("outputs from call %q: record is required", t.Outputs.From)
		}
	}

	for _, binding := range t.Output.Records {
		if err := validateBinding(binding); err != nil {
			return err
		}
	}
	for _, binding := range t.Outputs.Records {
		if err := validateBinding(binding); err != nil {
			return err
		}
	}
	return nil
}

func validateAcyclicCallDependencies(calls map[string]Call) error {
	const (
		unvisited = 0
		visiting  = 1
		visited   = 2
	)

	states := make(map[string]int, len(calls))
	var visit func(string) error
	visit = func(callID string) error {
		switch states[callID] {
		case visiting:
			return fmt.Errorf("call dependency cycle detected at %q", callID)
		case visited:
			return nil
		}

		states[callID] = visiting
		for _, dependency := range calls[callID].DependsOn {
			if err := visit(dependency); err != nil {
				return err
			}
		}
		states[callID] = visited
		return nil
	}

	for callID := range calls {
		if err := visit(callID); err != nil {
			return err
		}
	}
	return nil
}

// Validate checks the graph-independent invariants of a Flow.
func (f Flow) Validate() error {
	if strings.TrimSpace(f.ID) == "" {
		return fmt.Errorf("flow id is required")
	}
	if strings.TrimSpace(f.EntryTeamID) == "" {
		return fmt.Errorf("flow %q: entry team is required", f.ID)
	}
	if len(f.Teams) == 0 {
		return fmt.Errorf("flow %q: at least one team is required", f.ID)
	}
	if _, ok := f.Teams[f.EntryTeamID]; !ok {
		return fmt.Errorf("flow %q: entry team %q not found", f.ID, f.EntryTeamID)
	}

	for name, binding := range f.Teams {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("flow %q: team name is required", f.ID)
		}
		if binding.ID != "" && name != binding.ID {
			return fmt.Errorf("flow %q: team key %q does not match binding id %q", f.ID, name, binding.ID)
		}
	}

	for name, team := range f.Teams {
		for _, dependency := range team.DependsOn {
			if _, ok := f.Teams[dependency]; !ok {
				return fmt.Errorf("flow %q: team %q depends on unknown team %q", f.ID, name, dependency)
			}
			if dependency == name {
				return fmt.Errorf("flow %q: team %q cannot depend on itself", f.ID, name)
			}
		}
		for _, target := range team.CanActivate {
			if _, ok := f.Teams[target]; !ok {
				return fmt.Errorf("flow %q: team %q can_activate references unknown team %q", f.ID, name, target)
			}
		}
		if team.OnProceed != nil {
			if err := validateOnProceedAction(team.OnProceed.Action); err != nil {
				return fmt.Errorf("flow %q: team %q: %w", f.ID, name, err)
			}
			for _, target := range team.OnProceed.Teams {
				if _, ok := f.Teams[target]; !ok {
					return fmt.Errorf("flow %q: team %q on_proceed references unknown team %q", f.ID, name, target)
				}
			}
		}
		switch lifecycle := team.EffectiveLifecycle(); lifecycle {
		case TeamLifecycleShared:
			// The historical shape: nothing to check.
		case TeamLifecycleIsolated:
			if name == f.EntryTeamID {
				return fmt.Errorf(
					"flow %q: entry team %q cannot use lifecycle isolated: nobody dispatches the entry, so no instance can own a task",
					f.ID, name)
			}
			if !team.Inputs.UserMessage {
				return fmt.Errorf(
					"flow %q: team %q uses lifecycle isolated but inputs.user_message is not enabled: the dispatched task text would be dropped",
					f.ID, name)
			}
		default:
			return fmt.Errorf(
				"flow %q: team %q: lifecycle %q is not supported (use shared or isolated)",
				f.ID, name, team.Lifecycle)
		}
	}
	if err := validateAcyclicTeamDependencies(f.Teams); err != nil {
		return fmt.Errorf("flow %q: %w", f.ID, err)
	}

	return nil
}

// ValidateWithTeams validates a Flow together with its reusable Team
// definitions and their call dependencies.
func (f Flow) ValidateWithTeams(teams map[string]Team) error {
	if err := f.Validate(); err != nil {
		return err
	}

	// A user_only binding is an entrance: only a turn a person started may run
	// it. Routing must therefore never name one — an edge would make it reachable
	// without a person, which is the property the flag exists to guarantee.
	userOnly := make(map[string]bool, len(f.Teams))
	for name, binding := range f.Teams {
		if binding.UserOnly {
			userOnly[name] = true
		}
	}
	if entry := strings.TrimSpace(f.EntryTeamID); entry != "" && userOnly[entry] {
		return fmt.Errorf("flow %q: entry team %q is declared user_only, which the entry already implies; drop the flag", f.ID, entry)
	}
	for name, binding := range f.Teams {
		for _, target := range binding.CanActivate {
			if userOnly[target] {
				return fmt.Errorf("flow %q: team %q lists user_only team %q in can_activate; a person-started Team cannot be dispatched to", f.ID, name, target)
			}
		}
	}

	for flowTeamName, binding := range f.Teams {
		if strings.TrimSpace(binding.TeamID) == "" {
			return fmt.Errorf("flow %q: team %q definition reference is required", f.ID, flowTeamName)
		}
		team, ok := teams[binding.TeamID]
		if !ok {
			return fmt.Errorf("flow %q: team definition %q not found for %q", f.ID, binding.TeamID, flowTeamName)
		}
		if err := team.Validate(); err != nil {
			return fmt.Errorf("flow %q: %w", f.ID, err)
		}
		if binding.OnProceed == nil {
			continue
		}
		context := fmt.Sprintf("flow %q: team %q on_proceed", f.ID, flowTeamName)
		if err := binding.OnProceed.ValidateRouting(context); err != nil {
			return err
		}
		for _, target := range binding.OnProceed.Targets() {
			if userOnly[target] {
				return fmt.Errorf("%s: routes to user_only team %q; a person-started Team cannot be routed to", context, target)
			}
			if targetBinding, ok := f.Teams[target]; ok && targetBinding.EffectiveLifecycle().IsIsolated() {
				return fmt.Errorf(
					"%s: routes to isolated team %q; isolated teams must be dispatched with the Team tool and a task_key, not by route",
					context, target)
			}
		}
		// Every destination a record-driven route can name has to be a binding in
		// this Flow. A verdict pointing at a Team that does not exist would only
		// fail once that branch was taken, which may be the branch nobody tests.
		for _, teamsForVerdict := range append(
			append([][]string{}, binding.OnProceed.Default), mapsValues(binding.OnProceed.Routes)...,
		) {
			for _, target := range teamsForVerdict {
				if _, ok := f.Teams[target]; !ok {
					return fmt.Errorf("%s: routes target %q is not a team binding in this flow", context, target)
				}
			}
		}
	}
	return nil
}

// Targets lists every Team this route can name, in the three shapes a route
// supports: one fixed list, record-driven branches, and their default.
//
// It exists so "where can this Flow go" has one answer: validation uses it to
// refuse an unreachable target, and the graph view uses it to decide which
// bindings belong to the Flow at all.
func (r Route) Targets() []string {
	targets := make([]string, 0, len(r.Teams)+len(r.Default))
	targets = append(targets, r.Teams...)
	targets = append(targets, r.Default...)
	for _, teamList := range r.Routes {
		targets = append(targets, teamList...)
	}
	return targets
}

// mapsValues flattens a verdict-to-teams map for the routing checks above.
func mapsValues(routes map[string][]string) [][]string {
	out := make([][]string, 0, len(routes))
	for _, teams := range routes {
		out = append(out, teams)
	}
	return out
}

// validateOnProceedAction keeps session lifecycle decisions out of Flow
// configuration. on_proceed may only choose the next orchestration step;
// whether a finished FlowTurn stays continuable is decided by the runtime.
func validateOnProceedAction(action NextAction) error {
	switch action {
	case "", NextProceed, NextReturn, NextCoordinate, NextActivate, NextFail:
		return nil
	case "complete", "wait_input":
		return fmt.Errorf("on_proceed.action %q is not supported: 会话生命周期不再可配置，轮次结束一律可续，请删除该键", action)
	default:
		return fmt.Errorf("on_proceed.action %q is not an orchestration action (proceed/return/coordinate/activate/fail)", action)
	}
}

func validateAcyclicTeamDependencies(teams map[string]FlowTeamBinding) error {
	const (
		unvisited = 0
		visiting  = 1
		visited   = 2
	)

	states := make(map[string]int, len(teams))
	var visit func(string) error
	visit = func(teamID string) error {
		switch states[teamID] {
		case visiting:
			return fmt.Errorf("team dependency cycle detected at %q", teamID)
		case visited:
			return nil
		}

		states[teamID] = visiting
		for _, dependency := range teams[teamID].DependsOn {
			if err := visit(dependency); err != nil {
				return err
			}
		}
		states[teamID] = visited
		return nil
	}

	for teamID := range teams {
		if err := visit(teamID); err != nil {
			return err
		}
	}
	return nil
}
