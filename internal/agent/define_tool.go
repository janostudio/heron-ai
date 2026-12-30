package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/heron-ai/heron-engine/internal/definitions"
	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// DefineTool is the builtin Define tool. It is the model-facing surface of
// internal/definitions: one call turns a spec into validated config files and
// publishes them to the live runtime.
//
// The tool resolves its identity from the execution context exactly like State
// and Spawn do, and it takes the identity for a different reason than they do:
// a definition is a tree-wide object, so there is nothing to scope it to an
// agent. Requiring an agent context is what keeps Define reachable only from
// inside a running AgentTurn, where the reload it triggers cannot race the
// turn that is reading the tree — the next turn reads the new tree, the
// current one finishes against the one it started with.
//
// Serial execution is the other half of that: two concurrent Define calls
// would interleave their read-modify-write of the same flow file, and the
// second would merge against a snapshot the first has already invalidated.
// Classification here, not just the writer's internal mutex, is what keeps a
// single ModelCall from fanning several creates into one another's staging
// trees.
type DefineTool struct {
	writer DefinitionWriter

	// store is the definition store the tool reports against. It is not
	// needed to write files — the writer owns that — but a nil store means the
	// tool was constructed for an engine that can never publish a change, so
	// holding it lets the nil-guard fail loudly instead of writing files into a
	// tree nothing will read.
	store *types.DefinitionStore

	// sessions records the publish event. It is optional: a tool built for a
	// test with no session to write to still applies the change.
	sessions storage.SessionWriter
}

// DefinitionWriter is the slice of internal/definitions.Writer the tool needs.
//
// Declared here rather than taking *definitions.Writer directly so the tool
// depends on the behaviour it calls and not on the concrete writer, and so a
// test can assert what was forwarded without a real config tree.
type DefinitionWriter interface {
	CreateAgent(ctx context.Context, req definitions.CreateAgentRequest) (*definitions.ApplyResult, error)
	CreateTeam(ctx context.Context, req definitions.CreateTeamRequest) (*definitions.ApplyResult, error)
	CreateSkill(ctx context.Context, req definitions.CreateSkillRequest) (*definitions.ApplyResult, error)
	CreateRule(ctx context.Context, req definitions.CreateRuleRequest) (*definitions.ApplyResult, error)
	UpdateSettings(ctx context.Context, req definitions.UpdateSettingsRequest) (*definitions.ApplyResult, error)
	Delete(ctx context.Context, req definitions.DeleteRequest) (*definitions.ApplyResult, error)
}

// NewDefineTool creates the Define tool over a writer and the store the
// resulting definitions are published into.
func NewDefineTool(writer DefinitionWriter, store *types.DefinitionStore) *DefineTool {
	return &DefineTool{writer: writer, store: store}
}

// SetSessionWriter wires the session the publish event is written to.
func (t *DefineTool) SetSessionWriter(writer storage.SessionWriter) {
	t.sessions = writer
}

func (t *DefineTool) Name() string { return "Define" }

// Description is read by the model to decide whether to call the tool at all,
// so it carries the three facts a spec alone does not imply: changes land on
// the next turn, create_agent does not schedule anything, and upsert merges
// rather than replaces.
func (t *DefineTool) Description() string {
	return "Create or update this engine's definitions and hot settings from a spec. " +
		"The definitions are written, validated and published immediately, but they take effect on the NEXT turn — " +
		"nothing already scheduled in the current turn can be retargeted to them. " +
		"action=create_agent writes one agent definition only: it is NOT added to any team and NOT bound into the flow, " +
		"so an agent created this way is valid but never scheduled until a create_team call references it. " +
		"action=create_team writes one team definition, creates any agent its calls reference but the tree does not have, " +
		"and binds the team into the flow when spec.bind is present. " +
		"action=create_cron writes one scheduled turn definition under .agents/crons (expr in six fields, prompt required); " +
		"it does not touch any team or flow binding. " +
		"action=create_skill writes .agents/skills/<name>/SKILL.md (name required; description, tools, allowed_tools, scripts, body, body_edits, optional files map relative skill-dir path -> content). " +
		"action=create_rule writes .agents/rules/<id>.md, or .agents/agents/<agent>/rules/<id>.md when spec.agent is set (id required; content, body_edits, scope, paths). " +
		"action=update_settings patches .agents/settings.json hot sections only: runtime, knowledge, permissions, agents, tools.restricted_bash_phrases — " +
		"other sections (permission_mode, server, logging, web, mcp, env, im, tools.bash/image/judge/speech/repl) need a restart and are rejected; " +
		"mode is not used by update_settings; objects merge by key and lists/scalars replace wholesale; unmentioned keys are kept. " +
		"mode=create fails if the target already exists; mode=upsert merges the spec into the existing definition " +
		"(nested objects merge by key; lists such as tools.builtin, skills, knowledge and rules are replaced wholesale; " +
		"body is replaced wholesale; omitted fields are preserved). " +
		"On mode=upsert, spec.body_edits ([{old_text, new_text}]) — or spec.body_edits on a rule's content — applies exact unique replacements to the existing body " +
		"instead of resending it, and cannot be combined with spec.body. " +
		"Delete actions: delete_agent, delete_team, delete_cron, delete_skill, delete_rule and unbind_team. " +
		"Each takes spec.name (or spec.id) and no mode; unbind_team's spec.id is the flow binding key, and delete_rule may also pass spec.agent for an agent-private rule. " +
		"Deletion cascades: references to the removed definition are cleaned up in the files that pointed at it (team calls referencing the agent, flow bindings for the team, " +
		"agent skills/rules lists, crons on an unbound team, settings.json agent overrides) so the config tree stays loadable. " +
		"Built-in definitions and the flow entry binding cannot be deleted."
}

// NeedsApproval is false by product decision: creation is routine and the gate
// that matters is already downstream — every spec is validated through the real
// config loader against a staged tree and rolled back if it does not load, so
// an approval prompt would only add a click to a change that cannot land broken.
func (t *DefineTool) NeedsApproval() bool { return false }

func (t *DefineTool) Execution() types.ToolExecutionSpec {
	return types.ToolExecutionSpec{Class: types.ToolSerial}
}

// Parameters declares the tool schema. The spec contents are action-dependent,
// so they are documented in the spec description rather than as nested schema
// properties: the shapes differ per action and a model reading one description
// beats one field for each of twenty keys.
func (t *DefineTool) Parameters() map[string]any {
	return map[string]any{
		"action": map[string]any{
			"type":        "string",
			"enum":        []string{"create_agent", "create_team", "create_cron", "create_skill", "create_rule", "update_settings", "delete_agent", "delete_team", "delete_cron", "delete_skill", "delete_rule", "unbind_team"},
			"description": "What to do: create_agent writes one agent definition, create_team writes one team definition (plus the agents its calls need, plus its flow binding), create_cron writes one cron schedule definition, create_skill writes one skill definition, create_rule writes one rule definition, update_settings patches the hot sections of .agents/settings.json; delete_agent/delete_team/delete_cron/delete_skill/delete_rule delete one definition (cascading the references to it), unbind_team removes one flow binding (spec.id is the binding key) without deleting the team definition",
			"required":    true,
		},
		"mode": map[string]any{
			"type":        "string",
			"enum":        []string{"create", "upsert"},
			"description": "create (default) fails if the name already exists; upsert merges the spec into the existing definition, preserving omitted fields",
		},
		"template": map[string]any{
			"type": "string",
			"description": "Optional built-in template to start from. Valid names: " +
				strings.Join(definitions.TemplateNames(), ", ") +
				". Omit for the built-in default shape.",
		},
		"spec": map[string]any{
			"type": "object",
			"description": "The definition content. " +
				"create_agent: name (required), persona.role/persona.goal/persona.backstory, model, " +
				"tools.builtin (list), skills (list), knowledge (list), rules (list), loop, hitl, body (the system prompt markdown), " +
				"body_edits (upsert only: list of {old_text, new_text} applied in order to the existing body; each old_text must match exactly once; cannot be combined with body). " +
				"create_team: id (required), goal, state, output, " +
				"calls (map of callName -> {type, agent, responsibility, depends_on, output}), " +
				"agent_specs (map of agentID -> agent spec, for agents created alongside the team), " +
				"bind ({key, can_activate, depends_on, inputs, on_proceed}) to wire the team into the current flow. " +
				"create_cron: expr (required, six fields second minute hour day-of-month month day-of-week), " +
				"prompt (required, the task text for each fired turn), optional id, tz, team, enabled. " +
				"create_skill: name (required), description, tools (list), allowed_tools, scripts (list, relative to the skill directory and existing), " +
				"body (the skill markdown), body_edits (upsert only: same {old_text, new_text} semantics as agent body), " +
				"optional files (map of path relative to the skill directory -> file content, e.g. scripts/run.sh). " +
				"create_rule: id (required), content (the rule markdown), body_edits (upsert only: same semantics on content), " +
				"scope ({type: all|team|agents, teams, agents}), paths (list of workspace-relative patterns; an absolute or malformed pattern is rejected), " +
				"optional agent (write to .agents/agents/<agent>/rules/<id>.md instead of .agents/rules/<id>.md). " +
				"update_settings: a patch object of hot sections only — runtime, knowledge, permissions, agents, tools.restricted_bash_phrases; " +
				"objects merge by key, lists and scalars replace wholesale, unmentioned keys are kept; " +
				"any other section needs a restart and is rejected with an error saying so. " +
				"delete_agent/delete_team/delete_cron/delete_skill/delete_rule: name (or id) of the definition to delete; no other fields. " +
				"unbind_team: id (or name) is the flow binding key to remove; the team definition itself is kept. " +
				"Deletion cascades to references in other files and never touches built-in definitions or the flow entry binding. " +
				"name and id are interchangeable.",
			"required": true,
		},
	}
}

func (t *DefineTool) Execute(ctx context.Context, params map[string]any) (*types.ToolResult, error) {
	if t == nil || t.writer == nil || t.store == nil {
		return &types.ToolResult{Success: false, Error: "define tool is not configured"}, nil
	}
	agentID := currentAgentID(ctx)
	if agentID == "" {
		return &types.ToolResult{Success: false, Error: "define tool is only available inside an Agent execution context"}, nil
	}

	action := strings.TrimSpace(stringParam(params, "action"))
	mode, err := parseDefineMode(params)
	if err != nil {
		return &types.ToolResult{Success: false, Error: err.Error()}, nil
	}
	template := strings.TrimSpace(stringParam(params, "template"))
	spec, err := defineSpecParam(params)
	if err != nil {
		return &types.ToolResult{Success: false, Error: err.Error()}, nil
	}

	var result *definitions.ApplyResult
	switch action {
	case "create_agent":
		result, err = t.writer.CreateAgent(ctx, definitions.CreateAgentRequest{
			Mode:     mode,
			Template: template,
			Spec:     spec,
		})
	case "create_team":
		result, err = t.writer.CreateTeam(ctx, definitions.CreateTeamRequest{
			Mode:     mode,
			Template: template,
			Spec:     spec,
		})
	case "create_skill":
		result, err = t.writer.CreateSkill(ctx, definitions.CreateSkillRequest{
			Mode: mode,
			Spec: spec,
		})
	case "create_rule":
		result, err = t.writer.CreateRule(ctx, definitions.CreateRuleRequest{
			Mode: mode,
			Spec: spec,
		})
	case "update_settings":
		if rawMode := strings.TrimSpace(stringParam(params, "mode")); rawMode != "" {
			return &types.ToolResult{
				Success: false,
				Error:   "mode is not used by update_settings: settings are always merged as a patch; omit mode",
			}, nil
		}
		result, err = t.writer.UpdateSettings(ctx, definitions.UpdateSettingsRequest{
			Patch: spec,
		})
	case "delete_agent", "delete_team", "delete_cron", "delete_skill", "delete_rule", "unbind_team":
		if rawMode := strings.TrimSpace(stringParam(params, "mode")); rawMode != "" {
			return &types.ToolResult{
				Success: false,
				Error:   fmt.Sprintf("mode is not used by %s: omit mode", action),
			}, nil
		}
		deleteReq, reqErr := deleteRequestForAction(action, spec)
		if reqErr != nil {
			return &types.ToolResult{Success: false, Error: reqErr.Error()}, nil
		}
		result, err = t.writer.Delete(ctx, deleteReq)
	case "create_cron":
		cronWriter, ok := t.writer.(interface {
			CreateCron(ctx context.Context, spec types.CronSpec) (*types.CronSpec, error)
			UpdateCron(ctx context.Context, id string, patch map[string]any) (*types.CronSpec, error)
		})
		if !ok {
			return &types.ToolResult{Success: false, Error: "this writer cannot create crons"}, nil
		}
		created, cronErr := cronWriter.CreateCron(ctx, cronSpecFromMap(spec))
		resultMode := "created"
		if errors.Is(cronErr, definitions.ErrCronConflict) && mode == definitions.ModeUpsert {
			id := cronSpecFromMap(spec).ID
			if id == "" {
				return &types.ToolResult{Success: false, Error: "upserting a cron requires spec.id"}, nil
			}
			created, cronErr = cronWriter.UpdateCron(ctx, id, cronUpsertPatch(spec))
			resultMode = "updated"
		}
		if cronErr != nil {
			err = cronErr
			break
		}
		result = &definitions.ApplyResult{
			Action:   "create_cron",
			Mode:     resultMode,
			Files:    []string{".agents/crons/" + created.ID + ".yml"},
			Reloaded: true,
		}
	default:
		return &types.ToolResult{Success: false, Error: fmt.Sprintf("unknown action %q", action)}, nil
	}
	if err != nil {
		// The writer's errors are already written for the model — they name the
		// offending field and the validation reason — so they are passed
		// through verbatim rather than wrapped into something less specific.
		return &types.ToolResult{Success: false, Error: err.Error()}, nil
	}
	if result == nil {
		return &types.ToolResult{Success: false, Error: "definition writer returned no result"}, nil
	}

	t.recordPublish(ctx, action, mode, result)
	return t.report(action, mode, result)
}

// report turns an ApplyResult into the model's view of what happened.
//
// The JSON shape is the contract the model reads to decide its next call, so
// it states the two things the writer's own result cannot: that the change is
// not visible to the current turn, and what to do next. Without the hint a
// model that just created an agent has no signal that nothing will ever
// schedule it.
func (t *DefineTool) report(action string, mode definitions.Mode, result *definitions.ApplyResult) (*types.ToolResult, error) {
	// A nil Files slice must still marshal as [] rather than null: the model
	// reads this as a list and null is a shape it has to handle specially.
	files := result.Files
	if files == nil {
		files = []string{}
	}
	created := result.CreatedAgents
	if created == nil {
		created = []string{}
	}
	updated := result.UpdatedAgents
	if updated == nil {
		updated = []string{}
	}

	reload := "ok"
	if !result.Reloaded {
		reload = "pending: the files are on disk but not live yet; the next turn will still see the previous definitions until a reload or restart"
	}

	payload := map[string]any{
		"action":         action,
		"mode":           result.Mode,
		"files":          files,
		"created_agents": created,
		"updated_agents": updated,
		"reload":         reload,
		"effective":      "next_turn",
		"hint":           defineHint(action, mode, result),
	}
	if len(result.Deleted) > 0 {
		payload["deleted"] = result.Deleted
	}
	if len(result.Cascaded) > 0 {
		payload["cascaded"] = result.Cascaded
	}
	if result.BoundToFlow != "" {
		payload["bound_to_flow"] = result.BoundToFlow
	}

	data, err := json.Marshal(payload)
	if err != nil {
		return &types.ToolResult{Success: false, Error: err.Error()}, nil
	}
	// Metadata carries the same object so event logs and the UI can read the
	// outcome structurally. The runtime flattens Metadata into the content
	// string for the model, so the duplication costs the model nothing and
	// saves every other consumer a re-parse of Content.
	return &types.ToolResult{Success: true, Content: string(data), Metadata: payload}, nil
}

// defineHint is the action-oriented next step, and it deliberately differs by
// action — the failure mode this guards against is a model that creates an
// agent, reports success, and moves on while the agent is never scheduled.
func defineHint(action string, mode definitions.Mode, result *definitions.ApplyResult) string {
	if mode == definitions.ModeUpsert && result.Mode == "updated" {
		return fmt.Sprintf(
			"Existing %s definition(s) were merged, not replaced: nested objects merged by key, "+
				"lists (tools.builtin, skills, knowledge, rules) and body replaced wholesale, omitted fields kept. "+
				"For a partial body change on upsert, pass spec.body_edits instead of spec.body. "+
				"Verify the merged result on the next turn.",
			action,
		)
	}

	switch action {
	case "create_agent":
		return "The agent definition exists but is not scheduled by any team and is not bound into the flow, " +
			"so nothing will call it yet. Call this tool with action=create_team and reference the agent in spec.calls " +
			"(plus spec.bind) to wire it into the orchestration graph."
	case "create_team":
		if result.BoundToFlow != "" {
			return fmt.Sprintf(
				"The team is bound into flow %q and becomes routable on the next turn. "+
					"Reference it by its binding key in subsequent calls and persists across turns.",
				result.BoundToFlow,
			)
		}
		return "The team definition exists but is not bound into the flow (no spec.bind was given), " +
			"so it is valid but not routable. Call create_team again with spec.bind to wire it in."
	case "create_cron":
		return "The cron definition exists and will fire one turn per matching occurrence in its own dedicated session. " +
			"It does not fire immediately: the next occurrence is the first turn. " +
			"Edit or disable it by calling create_cron again with mode=upsert and the same id."
	case "create_skill":
		return "The skill definition is live on the next turn: any agent whose skills list names it gets its index entry and tool grants. " +
			"Edit it by calling create_skill again with mode=upsert and the same name (body_edits for partial body changes)."
	case "create_rule":
		return "The rule definition is live on the next turn for the agents it applies to (resident rules join the system prompt; rules with paths are injected when a matching path is touched). " +
			"Edit it by calling create_rule again with mode=upsert and the same id."
	case "update_settings":
		return "The hot settings sections are live on the next turn (runtime limits, knowledge, permissions, tools.restricted_bash_phrases, agents overrides). " +
			"Sections that need a restart were rejected — tell the user to edit .agents/settings.json and restart."
	case "delete_agent", "delete_team", "delete_cron", "delete_skill", "delete_rule", "unbind_team":
		return "The deletion is live on the next turn; references to the removed definition in other files were cleaned up in the same apply " +
			"(see deleted and cascaded when present). The flow binding for a deleted team, its crons, team calls naming the deleted agent, " +
			"agent skills/rules lists and settings.json agent overrides are adjusted automatically."
	default:
		return "The definition change becomes effective on the next turn."
	}
}

// deleteRequestForAction turns one delete action's spec into the writer's
// DeleteRequest. name and id are interchangeable, matching the other actions.
func deleteRequestForAction(action string, spec map[string]any) (definitions.DeleteRequest, error) {
	name, err := deleteSpecName(spec)
	if err != nil {
		return definitions.DeleteRequest{}, err
	}
	req := definitions.DeleteRequest{Name: name}
	switch action {
	case "delete_agent":
		req.Kind = definitions.DeleteKindAgent
	case "delete_team":
		req.Kind = definitions.DeleteKindTeam
	case "delete_skill":
		req.Kind = definitions.DeleteKindSkill
	case "delete_cron":
		req.Kind = definitions.DeleteKindCron
	case "delete_rule":
		req.Kind = definitions.DeleteKindRule
		req.Agent = strings.TrimSpace(stringParam(spec, "agent"))
	case "unbind_team":
		req.Kind = definitions.DeleteKindFlowBinding
	}
	return req, nil
}

func deleteSpecName(spec map[string]any) (string, error) {
	for _, key := range []string{"name", "id"} {
		if raw, ok := spec[key]; ok && raw != nil {
			name, ok := raw.(string)
			if !ok || strings.TrimSpace(name) == "" {
				return "", fmt.Errorf("spec.%s must be a non-empty string", key)
			}
			return strings.TrimSpace(name), nil
		}
	}
	return "", errors.New("spec.name is required")
}

// cronSpecFromMap reads a create_cron spec. id and name are interchangeable,
// matching the other actions; enabled is only set when the spec carries it.
func cronSpecFromMap(spec map[string]any) types.CronSpec {
	readString := func(keys ...string) string {
		for _, key := range keys {
			if value, ok := spec[key].(string); ok && strings.TrimSpace(value) != "" {
				return strings.TrimSpace(value)
			}
		}
		return ""
	}
	prompt := ""
	if value, ok := spec["prompt"].(string); ok {
		prompt = value
	}
	cronSpec := types.CronSpec{
		ID:       readString("id", "name"),
		Expr:     readString("expr"),
		Timezone: readString("tz", "timezone"),
		Prompt:   prompt,
		Team:     readString("team"),
	}
	if raw, ok := spec["enabled"].(bool); ok {
		cronSpec.Enabled = &raw
	}
	return cronSpec
}

// cronUpsertPatch keeps only the fields the spec actually carried, so an
// upsert that changes the expression leaves the prompt alone.
func cronUpsertPatch(spec map[string]any) map[string]any {
	patch := map[string]any{}
	for _, key := range []string{"expr", "prompt", "tz", "team"} {
		if value, ok := spec[key].(string); ok {
			patch[key] = strings.TrimSpace(value)
			if key == "prompt" {
				patch[key] = value
			}
		}
	}
	if value, ok := spec["enabled"].(bool); ok {
		patch["enabled"] = value
	}
	return patch
}

// parseDefineMode reads the optional mode, defaulting to create.
//
// There is no "patch": a merge that only touched the fields it was given is
// exactly what upsert already is, and a third spelling for the same semantics
// would only give the model another way to be wrong.
func parseDefineMode(params map[string]any) (definitions.Mode, error) {
	raw := strings.TrimSpace(stringParam(params, "mode"))
	switch raw {
	case "":
		return definitions.ModeCreate, nil
	case string(definitions.ModeCreate):
		return definitions.ModeCreate, nil
	case string(definitions.ModeUpsert):
		return definitions.ModeUpsert, nil
	default:
		return "", fmt.Errorf("unknown mode %q", raw)
	}
}

// defineSpecParam extracts the required spec object.
//
// A JSON-decoded spec always arrives as map[string]any, and the distinction
// between "no spec" and "a spec of the wrong type" is worth keeping: they are
// different mistakes and the model fixes them differently.
func defineSpecParam(params map[string]any) (map[string]any, error) {
	raw, ok := params["spec"]
	if !ok || raw == nil {
		return nil, fmt.Errorf("spec is required")
	}
	spec, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("spec must be an object")
	}
	return spec, nil
}

// stringParam reads a string parameter, tolerating a nil or absent value.
func stringParam(params map[string]any, name string) string {
	value, _ := params[name].(string)
	return value
}

// recordPublish writes the audit event for a change that already landed.
//
// Failures are logged, never returned: the definitions are on disk and live by
// this point, and reporting a failed audit write as a failed change would teach
// the model to retry a change that already happened.
func (t *DefineTool) recordPublish(ctx context.Context, action string, mode definitions.Mode, result *definitions.ApplyResult) {
	if t.sessions == nil || result == nil {
		return
	}
	scope, ok := types.ToolScopeFromContext(ctx)
	if !ok || strings.TrimSpace(scope.FlowSessionID) == "" {
		return
	}
	event := storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventDefinitionPublished,
			FlowSessionID: scope.FlowSessionID,
			TeamID:        scope.TeamID,
		},
		Payload: map[string]any{
			"action":         action,
			"mode":           string(mode),
			"files":          result.Files,
			"created_agents": result.CreatedAgents,
			"updated_agents": result.UpdatedAgents,
			"bound_to_flow":  result.BoundToFlow,
			"reloaded":       result.Reloaded,
			"agent":          scope.AgentID,
		},
	}
	if _, err := t.sessions.Append(ctx, scope.FlowSessionID, storage.LayerFlow, event); err != nil {
		logging.Warn("record definition publish event", map[string]any{
			"flow_session_id": scope.FlowSessionID,
			"error":           err.Error(),
		})
	}
}
