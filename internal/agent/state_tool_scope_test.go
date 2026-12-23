package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/state"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func stateToolTeamContext(agentID, flowSessionID, teamSessionID string, maxChars, maxItems int) context.Context {
	return withSpawnIdentity(context.Background(), types.AgentConfig{Name: agentID}, types.AgentRequest{
		AgentID:       agentID,
		FlowSessionID: flowSessionID,
		TeamSessionID: teamSessionID,
		StateConfig:   types.StateConfig{MaxChars: maxChars, MaxItems: maxItems},
	})
}

func TestStateToolScopesByAgentInstance(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	tool := NewStateTool(state.NewStore(files, state.Limits{}))
	shared := stateToolTeamContext("agent-a", "fs-a", "fs-a:team", 0, 0)
	otherSession := stateToolTeamContext("agent-a", "fs-b", "fs-b:team", 0, 0)
	isolated1 := stateToolTeamContext("agent-a", "fs-a", "fs-a:analyze:1", 0, 0)
	isolated2 := stateToolTeamContext("agent-a", "fs-a", "fs-a:analyze:2", 0, 0)

	res, err := tool.Execute(shared, map[string]any{"action": "add", "field": "next_steps", "text": "shared step"})
	require.NoError(t, err)
	require.True(t, res.Success, res.Error)

	// Same shared instance sees its own entry.
	res, err = tool.Execute(shared, map[string]any{"action": "list", "field": "next_steps"})
	require.NoError(t, err)
	require.Len(t, decodeStateList(t, res.Content).Items, 1)

	// Another session does not.
	res, err = tool.Execute(otherSession, map[string]any{"action": "list", "field": "next_steps"})
	require.NoError(t, err)
	assert.Empty(t, decodeStateList(t, res.Content).Items, "another session must not see this session's state")

	// An isolated instance in the same session does not see the shared state
	// and has its own state separate from a sibling isolated instance.
	res, err = tool.Execute(isolated1, map[string]any{"action": "list", "field": "next_steps"})
	require.NoError(t, err)
	assert.Empty(t, decodeStateList(t, res.Content).Items)

	_, err = tool.Execute(isolated1, map[string]any{"action": "add", "field": "confirmed", "text": "iso1 fact"})
	require.NoError(t, err)
	res, err = tool.Execute(isolated2, map[string]any{"action": "list", "field": "confirmed"})
	require.NoError(t, err)
	assert.Empty(t, decodeStateList(t, res.Content).Items, "sibling isolated instances must be isolated")

	res, err = tool.Execute(isolated1, map[string]any{"action": "list", "field": "confirmed"})
	require.NoError(t, err)
	require.Len(t, decodeStateList(t, res.Content).Items, 1)

	assert.True(t, files.Exists(".agents/data/sessions/fs-a/agent-state/team/agent-a/next_steps.md"))
	assert.True(t, files.Exists(".agents/data/sessions/fs-a/agent-state/analyze:1/agent-a/confirmed.md"))
	assert.False(t, files.Exists(".agents/data/sessions/fs-a/agent-state/analyze:2/agent-a/confirmed.md"))
}

func TestStateToolAppliesTurnStateLimits(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	tool := NewStateTool(state.NewStore(files, state.Limits{}))

	ctx := stateToolTeamContext("agent-a", "fs-limits", "fs-limits:team", 400, 20)
	res, err := tool.Execute(ctx, map[string]any{"action": "add", "field": "next_steps", "text": strings.Repeat("x", 200)})
	require.NoError(t, err)
	require.True(t, res.Success, res.Error)
	res, err = tool.Execute(ctx, map[string]any{"action": "add", "field": "next_steps", "text": strings.Repeat("y", 200)})
	require.NoError(t, err)
	assert.False(t, res.Success)
	assert.Contains(t, res.Error, "max_chars=400", "the team's configured limit must be the one reported")

	itemCtx := stateToolTeamContext("agent-b", "fs-items", "fs-items:team", 12000, 1)
	res, err = tool.Execute(itemCtx, map[string]any{"action": "add", "field": "next_steps", "text": "first"})
	require.NoError(t, err)
	require.True(t, res.Success, res.Error)
	res, err = tool.Execute(itemCtx, map[string]any{"action": "add", "field": "next_steps", "text": "second"})
	require.NoError(t, err)
	assert.False(t, res.Success)
	assert.Contains(t, res.Error, "full (max_items=1)")

	res, err = tool.Execute(itemCtx, map[string]any{"action": "list", "field": "next_steps"})
	require.NoError(t, err)
	firstID := decodeStateList(t, res.Content).Items[0].ID
	_, err = tool.Execute(itemCtx, map[string]any{"action": "update", "field": "next_steps", "id": firstID, "status": "completed"})
	require.NoError(t, err)

	res, err = tool.Execute(itemCtx, map[string]any{"action": "list", "field": "next_steps"})
	require.NoError(t, err)
	assert.Empty(t, decodeStateList(t, res.Content).Items, "completed entries are hidden unless asked for")
	res, err = tool.Execute(itemCtx, map[string]any{"action": "list", "field": "next_steps", "include_completed": true})
	require.NoError(t, err)
	require.Len(t, decodeStateList(t, res.Content).Items, 1)

	res, err = tool.Execute(itemCtx, map[string]any{"action": "add", "field": "next_steps", "text": "second"})
	require.NoError(t, err)
	require.True(t, res.Success, res.Error)
	assert.Contains(t, res.Content, "evicted completed "+firstID)

	res, err = tool.Execute(itemCtx, map[string]any{"action": "list", "field": "next_steps"})
	require.NoError(t, err)
	items := decodeStateList(t, res.Content).Items
	require.Len(t, items, 1)
	assert.Equal(t, "second", items[0].Text)
}

func TestStateToolGoalClearAndTextLimit(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	tool := NewStateTool(state.NewStore(files, state.Limits{}))
	ctx := stateToolTeamContext("agent-a", "fs-actions", "fs-actions:team", 0, 0)

	res, err := tool.Execute(ctx, map[string]any{"action": "update", "field": "goal", "text": "ship it"})
	require.NoError(t, err)
	require.True(t, res.Success, res.Error)
	res, err = tool.Execute(ctx, map[string]any{"action": "list", "field": "goal"})
	require.NoError(t, err)
	items := decodeStateList(t, res.Content).Items
	require.Len(t, items, 1)
	assert.Equal(t, "ship it", items[0].Text)

	res, err = tool.Execute(ctx, map[string]any{"action": "clear", "field": "goal"})
	require.NoError(t, err)
	require.True(t, res.Success, res.Error)
	assert.Contains(t, res.Content, "cleared 1")

	res, err = tool.Execute(ctx, map[string]any{"action": "add", "field": "next_steps", "text": strings.Repeat("步", 301)})
	require.NoError(t, err)
	assert.False(t, res.Success)
	assert.Contains(t, res.Error, "limit is 300")

	_, err = tool.Execute(ctx, map[string]any{"action": "add", "field": "next_steps", "text": "one"})
	require.NoError(t, err)
	_, err = tool.Execute(ctx, map[string]any{"action": "add", "field": "next_steps", "text": "two"})
	require.NoError(t, err)
	res, err = tool.Execute(ctx, map[string]any{"action": "clear", "field": "next_steps"})
	require.NoError(t, err)
	require.True(t, res.Success, res.Error)
	assert.Contains(t, res.Content, "cleared 2")
}
