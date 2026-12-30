package definitions

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// DeleteRequest is one `delete_*` / `unbind_team` call.
//
// Kind selects the definition family (agent, team, skill, rule, cron or
// flow_binding); Name is the agent name, team id, skill name, rule id, cron id
// or flow binding key. Agent is only meaningful for rule: it names the agent
// whose private rule directory the caller expects the rule to live in.
type DeleteRequest struct {
	Kind  string
	Name  string
	Agent string
}

const (
	DeleteKindAgent       = "agent"
	DeleteKindTeam        = "team"
	DeleteKindSkill       = "skill"
	DeleteKindRule        = "rule"
	DeleteKindCron        = "cron"
	DeleteKindFlowBinding = "flow_binding"
)

// Delete removes one definition and cleans the references that would otherwise
// keep the tree from loading: a deleted agent's calls are dropped from every
// team, a deleted team's bindings are unbound from the flow, and skills/rules
// are removed from the agents that listed them.
//
// The whole change goes through the same apply pipeline as a create — staging
// tree, real loader validation, compare-and-swap commit, rollback and reload —
// so a delete that would leave the tree unloadable never lands.
func (w *Writer) Delete(ctx context.Context, req DeleteRequest) (*ApplyResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	root, flowPath, cur, err := w.prepare()
	if err != nil {
		return nil, err
	}

	kind := strings.TrimSpace(req.Kind)
	name := strings.TrimSpace(req.Name)
	if err := validateDefinitionName(name, deleteKindLabel(kind)); err != nil {
		return nil, err
	}

	plan := &WritePlan{}
	result := &ApplyResult{Action: "delete_" + kind, Mode: "deleted"}
	if kind == DeleteKindFlowBinding {
		result.Action = "unbind_team"
	}
	var cascaded []string

	switch kind {
	case DeleteKindAgent:
		err = w.planDeleteAgent(root, cur, name, plan, result, &cascaded)
	case DeleteKindTeam:
		err = w.planDeleteTeam(root, cur, flowPath, name, plan, result, &cascaded)
	case DeleteKindSkill:
		err = w.planDeleteSkill(root, cur, name, plan, result, &cascaded)
	case DeleteKindRule:
		err = w.planDeleteRule(root, cur, name, req.Agent, plan, result, &cascaded)
	case DeleteKindCron:
		err = w.planDeleteCron(root, cur, name, plan, result)
	case DeleteKindFlowBinding:
		err = w.planUnbindTeam(root, cur, flowPath, name, plan, result, &cascaded)
	default:
		err = fmt.Errorf("unknown delete kind %q", kind)
	}
	if err != nil {
		return nil, err
	}

	result.Cascaded = cascaded
	if err := w.apply(ctx, root, flowPath, plan, result); err != nil {
		return nil, err
	}
	return result, nil
}

func deleteKindLabel(kind string) string {
	switch kind {
	case DeleteKindFlowBinding:
		return "flow binding"
	case "":
		return "definition"
	default:
		return kind
	}
}

// addDeleteOp appends a delete op for one config-root-relative file. A missing
// file is skipped: callers resolve a definition's location from the snapshot and
// only remove what is actually there.
func addDeleteOp(plan *WritePlan, root, rel string, result *ApplyResult) error {
	if !fileExistsUnder(root, rel) {
		return nil
	}
	if err := plan.Add(WriteOp{Path: rel, Mode: WriteDelete}); err != nil {
		return err
	}
	result.Deleted = append(result.Deleted, filepath.ToSlash(rel))
	return nil
}

// addDeleteTreeOps expands a whole directory into per-file delete ops. A
// symlinked directory is refused rather than followed: deleting through the
// link would remove files outside the config tree it points at.
func addDeleteTreeOps(plan *WritePlan, root, relDir string, result *ApplyResult) (int, error) {
	base := filepath.Join(root, filepath.FromSlash(relDir))
	info, err := os.Lstat(base)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("stat %s: %w", relDir, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return 0, fmt.Errorf("%s is a symlink: remove the link by hand", relDir)
	}
	if !info.IsDir() {
		if err := addDeleteOp(plan, root, relDir, result); err != nil {
			return 0, err
		}
		return 1, nil
	}

	var rels []string
	err = filepath.WalkDir(base, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rels = append(rels, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("list %s: %w", relDir, err)
	}
	sort.Strings(rels)
	for _, rel := range rels {
		if err := plan.Add(WriteOp{Path: rel, Mode: WriteDelete}); err != nil {
			return 0, err
		}
		result.Deleted = append(result.Deleted, rel)
	}
	return len(rels), nil
}

// planDeleteAgent removes one agent file/directory, drops its calls from every
// team that referenced it, and removes its override from settings.json.
func (w *Writer) planDeleteAgent(
	root string,
	cur *types.Definitions,
	name string,
	plan *WritePlan,
	result *ApplyResult,
	cascaded *[]string,
) error {
	agent, exists := cur.Agents[name]
	if !exists {
		return fmt.Errorf("agent %q does not exist", name)
	}
	if agent.Source == "builtin" {
		return fmt.Errorf("agent %q is built in and cannot be deleted", name)
	}

	removedAny := false
	if info, err := os.Lstat(filepath.Join(root, "agents", name)); err == nil && info.IsDir() {
		n, err := addDeleteTreeOps(plan, root, filepath.ToSlash(filepath.Join("agents", name)), result)
		if err != nil {
			return err
		}
		removedAny = n > 0
	}
	if !removedAny {
		flat := filepath.ToSlash(filepath.Join("agents", name+".md"))
		if err := addDeleteOp(plan, root, flat, result); err != nil {
			return err
		}
		removedAny = len(result.Deleted) > 0
	}
	if !removedAny {
		return fmt.Errorf("agent %q has no definition file under agents/", name)
	}

	if err := planTeamCallRemoval(root, cur, name, plan, result, cascaded); err != nil {
		return err
	}
	if err := planSettingsAgentRemoval(root, name, plan, result, cascaded); err != nil {
		return err
	}
	return nil
}

// planTeamCallRemoval removes every call bound to the deleted agent and cleans
// the references those calls leave behind: other calls' depends_on and the
// team's output bindings. A call left referencing a missing agent or call makes
// the tree unloadable.
func planTeamCallRemoval(
	root string,
	cur *types.Definitions,
	agentName string,
	plan *WritePlan,
	result *ApplyResult,
	cascaded *[]string,
) error {
	for _, teamID := range sortedKeys(cur.Teams) {
		team := cur.Teams[teamID]
		if team.Source == "builtin" {
			continue
		}
		var dropped map[string]bool
		for callName, call := range team.Calls {
			if call.Type == types.CallAgent && call.AgentID == agentName {
				if dropped == nil {
					dropped = map[string]bool{}
				}
				dropped[callName] = true
			}
		}
		if len(dropped) == 0 {
			continue
		}

		updated := cloneTeam(team)
		for callName := range dropped {
			delete(updated.Calls, callName)
		}
		for callName, call := range updated.Calls {
			call.DependsOn = filterStrings(call.DependsOn, dropped)
			updated.Calls[callName] = call
		}
		updated.Output = cleanOutputSpec(updated.Output, dropped)
		updated.Outputs = cleanOutputSpec(updated.Outputs, dropped)

		rel, err := localTeamFile(root, teamID)
		if err != nil || rel == "" {
			continue
		}
		data, err := renderTeam(updated)
		if err != nil {
			return err
		}
		if err := plan.Add(WriteOp{Path: rel, Data: data, Mode: WriteReplace}); err != nil {
			return err
		}
		*cascaded = append(*cascaded, "team:"+teamID)
	}
	return nil
}

func cleanOutputSpec(spec types.OutputSpec, dropped map[string]bool) types.OutputSpec {
	if dropped[spec.From] {
		return types.OutputSpec{}
	}
	if len(spec.Records) > 0 {
		kept := make([]types.OutputBinding, 0, len(spec.Records))
		for _, binding := range spec.Records {
			if dropped[binding.From] {
				continue
			}
			kept = append(kept, binding)
		}
		spec.Records = kept
	}
	return spec
}

func filterStrings(list []string, drop map[string]bool) []string {
	if len(list) == 0 {
		return list
	}
	kept := make([]string, 0, len(list))
	for _, item := range list {
		if !drop[item] {
			kept = append(kept, item)
		}
	}
	return kept
}

// planSettingsAgentRemoval drops the deleted agent's override from
// settings.json: an agents.<name> override for a missing agent fails the load.
func planSettingsAgentRemoval(
	root, agentName string,
	plan *WritePlan,
	result *ApplyResult,
	cascaded *[]string,
) error {
	for _, op := range plan.Ops {
		if op.Path == "settings.json" {
			return nil
		}
	}
	settingsPath := filepath.Join(root, "settings.json")
	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read settings.json: %w", err)
	}
	doc := map[string]any{}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("decode settings.json: %w", err)
	}
	agents, ok := doc["agents"].(map[string]any)
	if !ok {
		return nil
	}
	if _, exists := agents[agentName]; !exists {
		return nil
	}
	delete(agents, agentName)
	data, err := marshalSettingsJSON(doc)
	if err != nil {
		return err
	}
	if err := plan.Add(WriteOp{Path: "settings.json", Data: data, Mode: WriteReplace}); err != nil {
		return err
	}
	*cascaded = append(*cascaded, "settings.json:agents."+agentName)
	return nil
}

// planDeleteTeam deletes one team definition file, unbinds every flow binding
// pointing at it and deletes the crons that triggered those bindings.
func (w *Writer) planDeleteTeam(
	root string,
	cur *types.Definitions,
	flowPath string,
	teamID string,
	plan *WritePlan,
	result *ApplyResult,
	cascaded *[]string,
) error {
	team, exists := cur.Teams[teamID]
	if !exists {
		return fmt.Errorf("team %q does not exist", teamID)
	}
	if team.Source == "builtin" {
		return fmt.Errorf("team %q is built in and cannot be deleted", teamID)
	}

	rel, err := localTeamFile(root, teamID)
	if err != nil {
		return err
	}
	if rel == "" {
		return fmt.Errorf("team %q has no definition file under teams/", teamID)
	}
	if err := addDeleteOp(plan, root, rel, result); err != nil {
		return err
	}

	keys := flowBindingKeysForTeam(cur.Flow, teamID)
	if err := planFlowBindingRemoval(root, cur, flowPath, keys, plan, cascaded); err != nil {
		return err
	}
	if err := planCronCascade(root, cur, keys, plan, result, cascaded); err != nil {
		return err
	}
	return nil
}

// planUnbindTeam removes one flow binding and its cron cascade; the team
// definition itself stays.
func (w *Writer) planUnbindTeam(
	root string,
	cur *types.Definitions,
	flowPath string,
	key string,
	plan *WritePlan,
	result *ApplyResult,
	cascaded *[]string,
) error {
	binding, exists := cur.Flow.Teams[key]
	if !exists {
		return fmt.Errorf("flow binding %q does not exist in flow %q", key, cur.Flow.ID)
	}
	if binding.Builtin {
		return fmt.Errorf("flow binding %q is built in and cannot be removed", key)
	}
	if key == cur.Flow.EntryTeamID {
		return fmt.Errorf("flow binding %q is the flow entry team: the flow needs an entry, so it cannot be removed", key)
	}
	if err := planFlowBindingRemoval(root, cur, flowPath, []string{key}, plan, cascaded); err != nil {
		return err
	}
	if err := planCronCascade(root, cur, []string{key}, plan, result, cascaded); err != nil {
		return err
	}
	return nil
}

func flowBindingKeysForTeam(flow types.Flow, teamID string) []string {
	var keys []string
	for key, binding := range flow.Teams {
		if binding.TeamID == teamID && !binding.Builtin {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	return keys
}

// planFlowBindingRemoval rewrites the flow file without the given bindings and
// without every reference to them: can_activate, depends_on, on_proceed routes,
// events and subscriptions. An entry binding cannot be removed — a flow without
// an entry does not load.
func planFlowBindingRemoval(
	root string,
	cur *types.Definitions,
	flowPath string,
	keys []string,
	plan *WritePlan,
	cascaded *[]string,
) error {
	if len(keys) == 0 {
		return nil
	}
	removed := map[string]bool{}
	for _, key := range keys {
		if key == cur.Flow.EntryTeamID {
			return fmt.Errorf("flow binding %q is the flow entry team: the flow needs an entry, so it cannot be removed", key)
		}
		binding, ok := cur.Flow.Teams[key]
		if !ok {
			return fmt.Errorf("flow binding %q does not exist in flow %q", key, cur.Flow.ID)
		}
		if binding.Builtin {
			return fmt.Errorf("flow binding %q is built in and cannot be removed", key)
		}
		removed[key] = true
	}

	flow := cur.Flow
	flow.Teams = make(map[string]types.FlowTeamBinding, len(cur.Flow.Teams))
	for key, binding := range cur.Flow.Teams {
		if removed[key] {
			continue
		}
		if binding.Builtin {
			// The engine re-adds its own bindings on every load; writing one
			// back would turn it into a workspace declaration.
			continue
		}
		flow.Teams[key] = cloneBinding(binding, removed)
	}

	if len(cur.Flow.Events) > 0 {
		events := make([]types.FlowEventSub, 0, len(cur.Flow.Events))
		for _, sub := range cur.Flow.Events {
			if removed[sub.Team] {
				continue
			}
			events = append(events, sub)
		}
		flow.Events = events
	}
	if len(cur.Flow.Subscriptions) > 0 {
		subs := make([]types.FlowSubscription, 0, len(cur.Flow.Subscriptions))
		for _, sub := range cur.Flow.Subscriptions {
			if removed[sub.Subscriber] {
				continue
			}
			sub.Of = filterStrings(sub.Of, removed)
			subs = append(subs, sub)
		}
		flow.Subscriptions = subs
	}

	data, err := marshalYAML(flow)
	if err != nil {
		return fmt.Errorf("encode flow %q: %w", flow.ID, err)
	}
	rel, err := flowRelativePath(flowPath)
	if err != nil {
		return err
	}
	if err := plan.Add(WriteOp{Path: rel, Data: data, Mode: WriteReplace}); err != nil {
		return err
	}
	*cascaded = append(*cascaded, "flow:"+flow.ID)
	return nil
}

func cloneBinding(binding types.FlowTeamBinding, removed map[string]bool) types.FlowTeamBinding {
	binding.CanActivate = filterStrings(append([]string(nil), binding.CanActivate...), removed)
	binding.DependsOn = filterStrings(append([]string(nil), binding.DependsOn...), removed)
	if binding.OnProceed == nil {
		return binding
	}
	route := *binding.OnProceed
	route.Teams = filterStrings(append([]string(nil), route.Teams...), removed)
	route.Default = filterStrings(append([]string(nil), route.Default...), removed)
	if len(route.Routes) > 0 {
		routes := make(map[string][]string, len(route.Routes))
		for verdict, targets := range route.Routes {
			routes[verdict] = filterStrings(append([]string(nil), targets...), removed)
		}
		route.Routes = routes
	}
	binding.OnProceed = &route
	return binding
}

// planCronCascade deletes every cron that starts a turn at one of the removed
// flow bindings: a cron naming a binding that no longer exists fails the load.
func planCronCascade(
	root string,
	cur *types.Definitions,
	keys []string,
	plan *WritePlan,
	result *ApplyResult,
	cascaded *[]string,
) error {
	if len(keys) == 0 {
		return nil
	}
	removed := map[string]bool{}
	for _, key := range keys {
		removed[key] = true
	}
	for _, spec := range cur.Crons {
		if !removed[spec.Team] {
			continue
		}
		if !validCronID(spec.ID) {
			continue
		}
		rel := filepath.ToSlash(filepath.Join("crons", spec.ID+".yml"))
		if !fileExistsUnder(root, rel) {
			continue
		}
		if err := plan.Add(WriteOp{Path: rel, Mode: WriteDelete}); err != nil {
			return err
		}
		result.Deleted = append(result.Deleted, rel)
		*cascaded = append(*cascaded, "cron:"+spec.ID)
	}
	return nil
}

// planDeleteSkill deletes the skill directory and removes the skill from every
// agent that listed it.
func (w *Writer) planDeleteSkill(
	root string,
	cur *types.Definitions,
	name string,
	plan *WritePlan,
	result *ApplyResult,
	cascaded *[]string,
) error {
	skill, exists := cur.Skills[name]
	if !exists {
		return fmt.Errorf("skill %q does not exist", name)
	}
	if skill.Source == "builtin" {
		return fmt.Errorf("skill %q is built in and cannot be deleted", name)
	}

	count, err := addDeleteTreeOps(plan, root, filepath.ToSlash(filepath.Join("skills", name)), result)
	if err != nil {
		return err
	}
	if count == 0 {
		return fmt.Errorf("skill %q has no files under skills/%s", name, name)
	}
	return planAgentListRemoval(root, cur, "skills", name, plan, cascaded)
}

// planDeleteRule deletes a rule file and removes it from every agent that
// listed it.
func (w *Writer) planDeleteRule(
	root string,
	cur *types.Definitions,
	id string,
	agent string,
	plan *WritePlan,
	result *ApplyResult,
	cascaded *[]string,
) error {
	if _, exists := cur.Rules[id]; !exists {
		return fmt.Errorf("rule %q does not exist", id)
	}
	rel, owner, ok := existingRuleLocation(root, cur, id)
	if !ok {
		return fmt.Errorf("rule %q is loaded but its file was not found under the config root", id)
	}
	agent = strings.TrimSpace(agent)
	if agent != "" {
		if err := validateDefinitionName(agent, "agent"); err != nil {
			return err
		}
		if owner != agent {
			return fmt.Errorf("rule %q is not a private rule of agent %q (found at %s)", id, agent, rel)
		}
	}
	if err := addDeleteOp(plan, root, filepath.ToSlash(rel), result); err != nil {
		return err
	}
	return planAgentListRemoval(root, cur, "rules", id, plan, cascaded)
}

// planAgentListRemoval drops one name from the given list (skills/rules) of
// every local agent that lists it and rewrites those agent files.
func planAgentListRemoval(
	root string,
	cur *types.Definitions,
	listKey string,
	name string,
	plan *WritePlan,
	cascaded *[]string,
) error {
	for _, agentName := range sortedKeys(cur.Agents) {
		agent := cur.Agents[agentName]
		if agent.Source == "builtin" {
			continue
		}
		values := agentList(agent, listKey)
		if !containsString(values, name) {
			continue
		}
		rel, err := agentDefinitionFile(root, agentName)
		if err != nil {
			continue
		}
		data, changed, err := removeFromAgentFrontmatter(root, rel, listKey, name)
		if err != nil {
			return err
		}
		if !changed {
			continue
		}
		if err := plan.Add(WriteOp{Path: rel, Data: data, Mode: WriteReplace}); err != nil {
			return err
		}
		*cascaded = append(*cascaded, "agent:"+agentName)
	}
	return nil
}

func agentList(agent types.AgentConfig, key string) []string {
	if key == "skills" {
		return agent.Skills
	}
	return agent.Rules
}

func containsString(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

// agentDefinitionFile locates an agent file like Writer.agentFile, without a
// receiver (the cascade helpers are package functions).
func agentDefinitionFile(root, name string) (string, error) {
	canonical := filepath.ToSlash(filepath.Join("agents", name, "AGENT.md"))
	if fileExistsUnder(root, canonical) {
		return canonical, nil
	}
	flat := filepath.ToSlash(filepath.Join("agents", name+".md"))
	if fileExistsUnder(root, flat) {
		return flat, nil
	}
	return "", fmt.Errorf("agent %q has no definition file under agents/", name)
}

// removeFromAgentFrontmatter removes name from one list field of an agent file
// while leaving the rest of the frontmatter and body untouched.
func removeFromAgentFrontmatter(root, rel, listKey, name string) ([]byte, bool, error) {
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return nil, false, fmt.Errorf("read %s: %w", rel, err)
	}
	doc, body, err := frontmatterAndBody(raw)
	if err != nil {
		return nil, false, fmt.Errorf("%s: %w", rel, err)
	}
	updated, changed := removeFromFrontmatterList(doc, listKey, name)
	if !changed {
		return nil, false, nil
	}
	data, err := renderAgent(updated, body)
	if err != nil {
		return nil, false, fmt.Errorf("%s: %w", rel, err)
	}
	return data, true, nil
}

func removeFromFrontmatterList(doc map[string]any, listKey, name string) (map[string]any, bool) {
	raw, ok := doc[listKey]
	if !ok || raw == nil {
		return doc, false
	}
	var items []string
	switch typed := raw.(type) {
	case []any:
		for _, item := range typed {
			if text, ok := item.(string); ok {
				items = append(items, text)
			}
		}
	case []string:
		items = typed
	default:
		return doc, false
	}
	kept := make([]string, 0, len(items))
	for _, item := range items {
		if item != name {
			kept = append(kept, item)
		}
	}
	if len(kept) == len(items) {
		return doc, false
	}
	if len(kept) == 0 {
		delete(doc, listKey)
	} else {
		doc[listKey] = kept
	}
	return doc, true
}

// planDeleteCron deletes one cron file.
func (w *Writer) planDeleteCron(
	root string,
	cur *types.Definitions,
	id string,
	plan *WritePlan,
	result *ApplyResult,
) error {
	rel := filepath.ToSlash(filepath.Join("crons", id+".yml"))
	if !fileExistsUnder(root, rel) {
		return fmt.Errorf("cron %q does not exist", id)
	}
	if !validCronID(id) {
		return fmt.Errorf("invalid cron id %q: use letters, digits, - or _", id)
	}
	return addDeleteOp(plan, root, rel, result)
}

// localTeamFile resolves the local team file for teamID, or "" when the team
// has no file in the workspace tree (built-in or package-provided teams have
// none).
func localTeamFile(root, teamID string) (string, error) {
	rel := teamFileFor(root, teamID)
	if rel == "" {
		fallback := teamFilePath(teamID)
		if fileExistsUnder(root, fallback) {
			return fallback, nil
		}
		return "", nil
	}
	rel = filepath.ToSlash(rel)
	if !fileExistsUnder(root, rel) {
		return "", nil
	}
	return rel, nil
}

func cloneTeam(team types.Team) types.Team {
	cloned := team
	cloned.Calls = make(map[string]types.Call, len(team.Calls))
	for name, call := range team.Calls {
		callCopy := call
		callCopy.DependsOn = append([]string(nil), call.DependsOn...)
		if len(call.Output.Records) > 0 {
			callCopy.Output.Records = append([]types.OutputBinding(nil), call.Output.Records...)
		}
		cloned.Calls[name] = callCopy
	}
	if len(team.Output.Records) > 0 {
		cloned.Output.Records = append([]types.OutputBinding(nil), team.Output.Records...)
	}
	if len(team.Outputs.Records) > 0 {
		cloned.Outputs.Records = append([]types.OutputBinding(nil), team.Outputs.Records...)
	}
	return cloned
}
