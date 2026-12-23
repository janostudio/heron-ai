package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/heron-ai/heron-engine/internal/state"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// StateTool is the builtin state tool (design doc 26 §6). It lets an Agent
// read and mutate its own memory blocks inside the TurnLoop. The agent id is
// resolved from the execution context (the same mechanism the Spawn tool
// uses), so an Agent can never touch another Agent's state.
type StateTool struct {
	states *state.Store
}

// NewStateTool creates the state tool backed by a state.Store.
func NewStateTool(states *state.Store) *StateTool {
	return &StateTool{states: states}
}

func (t *StateTool) Name() string { return "State" }

func (t *StateTool) Description() string {
	return "Read and update your own state. The state is a directory of blocks " +
		"(goal / confirmed / open_questions / decisions / next_steps / workspace / record_ids) and is NOT injected into your prompt. " +
		"Each agent instance has its own state directory (shared team session or isolated instance). " +
		"Call action=list with no field to read the index (blocks, entry counts, in_progress, updated_at, revision), " +
		"then action=list with field=<name> when you need the entries. " +
		"Use action=add to append an entry, action=remove to delete by id, action=update to rewrite text and/or status, action=get to read one entry, " +
		"action=clear to empty a block (status=completed clears only completed next_steps). " +
		"Entries are short: long content belongs in records or files. Writes that exceed the block limits are rejected, not trimmed. " +
		"next_steps entries carry status pending / in_progress / completed, and at most one may be in_progress."
}

func (t *StateTool) NeedsApproval() bool { return false }

func (t *StateTool) Execution() types.ToolExecutionSpec {
	return types.ToolExecutionSpec{Class: types.ToolSerial}
}

func (t *StateTool) Parameters() map[string]any {
	return map[string]any{
		"action": map[string]any{
			"type":        "string",
			"enum":        []string{"add", "remove", "update", "list", "get", "clear"},
			"description": "The state operation to perform",
		},
		"field": map[string]any{
			"type":        "string",
			"enum":        []string{"goal", "confirmed", "open_questions", "decisions", "next_steps", "workspace", "record_ids"},
			"description": "Which block to operate on. Omit it with action=list to read the index.",
		},
		"text": map[string]any{
			"type":        "string",
			"description": "Entry content for add/update, or the new goal for action=add/update with field=goal. Empty on update keeps the current text.",
		},
		"status": map[string]any{
			"type":        "string",
			"enum":        []string{"pending", "in_progress", "completed"},
			"description": "Todo status for next_steps entries (default pending). Only one entry may be in_progress. Empty on update keeps the current status.",
		},
		"id": map[string]any{
			"type":        "string",
			"description": "Entry id for remove/update/get (workspace path or record value where applicable)",
		},
		"include_completed": map[string]any{
			"type":        "boolean",
			"description": "Include completed next_steps entries in list results (default false)",
		},
	}
}

func (t *StateTool) Execute(ctx context.Context, params map[string]any) (*types.ToolResult, error) {
	if t == nil || t.states == nil {
		return &types.ToolResult{Success: false, Error: "state tool is not configured"}, nil
	}
	agentID := currentAgentID(ctx)
	if agentID == "" {
		return &types.ToolResult{Success: false, Error: "state tool is only available inside an Agent execution context"}, nil
	}
	actor := currentActor(ctx)

	action, _ := params["action"].(string)
	fieldStr, _ := params["field"].(string)
	text, _ := params["text"].(string)
	id, _ := params["id"].(string)
	status, _ := params["status"].(string)
	includeCompleted, _ := params["include_completed"].(bool)

	field := state.StateField(strings.TrimSpace(fieldStr))
	store, err := t.instanceStore(ctx)
	if err != nil {
		return failureResult(err.Error()), nil
	}

	switch strings.TrimSpace(action) {
	case "add":
		if field == state.FieldGoal {
			if err := store.SetGoal(ctx, agentID, text); err != nil {
				return failureResult(err.Error()), nil
			}
			return okResult("goal set"), nil
		}
		result, err := store.AddEntry(ctx, agentID, field, text, status, actor)
		if err != nil {
			return failureResult(err.Error()), nil
		}
		if result.ID == "" {
			return okResult("added"), nil
		}
		message := fmt.Sprintf("added %s (%s: %d entries", result.ID, field, result.Entries)
		if len(result.Evicted) > 0 {
			message += ", evicted completed " + strings.Join(result.Evicted, ",")
		}
		message += ")"
		return okResult(message), nil

	case "remove":
		if err := store.Remove(ctx, agentID, field, id); err != nil {
			return failureResult(err.Error()), nil
		}
		return okResult("removed"), nil

	case "update":
		if field == state.FieldGoal {
			if strings.TrimSpace(text) == "" {
				return failureResult("state: goal update requires text; use clear to empty it"), nil
			}
			if err := store.SetGoal(ctx, agentID, text); err != nil {
				return failureResult(err.Error()), nil
			}
			return okResult("goal updated"), nil
		}
		if err := store.Update(ctx, agentID, field, id, text, status, actor); err != nil {
			return failureResult(err.Error()), nil
		}
		return okResult("updated"), nil

	case "clear":
		removed, err := store.Clear(ctx, agentID, field, status)
		if err != nil {
			return failureResult(err.Error()), nil
		}
		return okResult(fmt.Sprintf("cleared %d entries", removed)), nil

	case "list":
		// Freshness travels with the entries: the state is not in the prompt,
		// so updated_at and revision are the only way to tell this task's
		// entries from another task's leftovers. With no field, list returns
		// the index, which is usually enough to decide what to load.
		if strings.TrimSpace(fieldStr) == "" {
			index, err := store.LoadIndex(ctx, agentID)
			if err != nil {
				return failureResult(err.Error()), nil
			}
			return jsonResult(index)
		}
		result, err := store.ListWithMeta(ctx, agentID, field)
		if err != nil {
			return failureResult(err.Error()), nil
		}
		if field == state.FieldNextSteps && !includeCompleted {
			kept := result.Items[:0]
			for _, item := range result.Items {
				if item.Status == types.StateStatusCompleted {
					continue
				}
				kept = append(kept, item)
			}
			result.Items = kept
		}
		return jsonResult(result)

	case "get":
		item, err := store.Get(ctx, agentID, field, id)
		if err != nil {
			return failureResult(err.Error()), nil
		}
		return jsonResult(item)

	default:
		return failureResult(fmt.Sprintf("unknown action %q", action)), nil
	}
}

// instanceStore resolves the executing agent instance's store and applies the
// turn's state limits. The instance key is the TeamSessionID (shared session
// or isolated instance); a request without one falls back to the flow session
// plus team so it still lands in one deterministic directory.
func (t *StateTool) instanceStore(ctx context.Context) (*state.Store, error) {
	toolScope, _ := types.ToolScopeFromContext(ctx)
	instanceID := state.InstanceKey(toolScope.FlowSessionID, toolScope.TeamSessionID, toolScope.TeamID)
	store, err := t.states.ForInstance(toolScope.FlowSessionID, instanceID)
	if err != nil {
		return nil, err
	}
	if toolScope.StateMaxChars > 0 || toolScope.StateMaxItems > 0 {
		store = store.ForConfig(types.StateConfig{
			MaxChars: toolScope.StateMaxChars,
			MaxItems: toolScope.StateMaxItems,
		})
	}
	return store, nil
}

func jsonResult(value any) (*types.ToolResult, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return failureResult(err.Error()), nil
	}
	return okResult(string(data)), nil
}

func okResult(content string) *types.ToolResult {
	return &types.ToolResult{Success: true, Content: content}
}

func failureResult(message string) *types.ToolResult {
	return &types.ToolResult{Success: false, Error: message}
}

// currentAgentID resolves the executing agent id from the context. It reuses
// the spawn identity carried by the TurnLoop (see withSpawnIdentity).
//
// It reads the identity rather than the published scope on purpose: this
// package owns both, and the identity is the one that also carries instance
// keys and the agent definition. The scope exists so other packages can see
// the same caller; the precedence rule for "request id first, definition name
// second" lives in agentIDOf so the scope cannot disagree with this function.
func currentAgentID(ctx context.Context) string {
	identity := spawnIdentityFromContext(ctx)
	if identity == nil {
		return ""
	}
	return agentIDOf(identity.agent, identity.req)
}

// currentActor resolves the full "agent(instance)" identifier used to
// attribute shared-whiteboard entries. When the context carries an instance
// key (a spawned child), it returns "agent(instance)"; otherwise it falls
// back to the bare agent id.
func currentActor(ctx context.Context) string {
	identity := spawnIdentityFromContext(ctx)
	if identity == nil {
		return ""
	}
	agentID := agentIDOf(identity.agent, identity.req)
	if identity.instanceKey == "" {
		return agentID
	}
	return fmt.Sprintf("%s(%s)", agentID, identity.instanceKey)
}
