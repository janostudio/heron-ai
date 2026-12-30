package definitions

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestDeleteAgentRemovesDirectoryAndCascades(t *testing.T) {
	f := newFixture(t)
	f.write(t, "settings.json", `{
  "agents": {
    "assistant": {"model": {"model": "gpt-4o"}}
  },
  "runtime": {"max_agent_rounds": 9}
}`)
	f.reload(t)

	result, err := f.writer(t).Delete(ctx(), DeleteRequest{Kind: DeleteKindAgent, Name: "assistant"})
	require.NoError(t, err)
	require.Equal(t, "delete_agent", result.Action)
	require.True(t, result.Reloaded)
	require.Contains(t, result.Deleted, "agents/assistant/AGENT.md")
	require.Contains(t, result.Cascaded, "team:qa_team")
	require.Contains(t, result.Cascaded, "settings.json:agents.assistant")

	// The agent directory itself is gone, not just the file.
	_, statErr := os.Stat(filepath.Join(f.root, "agents", "assistant"))
	require.True(t, os.IsNotExist(statErr))

	reloaded := f.load(t)
	require.NotContains(t, reloaded.Agents, "assistant")
	team := reloaded.Teams["qa_team"]
	require.NotContains(t, team.Calls, "answer", "the call bound to the deleted agent is removed")
	require.True(t, team.Output.IsZero(), "the team output bound to the removed call is cleared")
	require.True(t, team.Outputs.IsZero())

	// settings.json keeps its other keys and drops only the deleted agent override.
	raw := f.read(t, "settings.json")
	require.NotContains(t, raw, "assistant")
	require.Contains(t, raw, "max_agent_rounds")
}

func TestDeleteAgentRejectsBuiltin(t *testing.T) {
	f := newFixture(t)
	_, exists := f.store.Snapshot().Agents["meta"]
	require.True(t, exists, "the fixture should carry the builtin meta agent")

	before := snapshotTree(t, f.root)
	_, err := f.writer(t).Delete(ctx(), DeleteRequest{Kind: DeleteKindAgent, Name: "meta"})
	require.ErrorContains(t, err, "built in")
	require.Equal(t, before, snapshotTree(t, f.root))
}

func TestDeleteAgentMissingIsError(t *testing.T) {
	f := newFixture(t)
	_, err := f.writer(t).Delete(ctx(), DeleteRequest{Kind: DeleteKindAgent, Name: "nobody"})
	require.ErrorContains(t, err, `agent "nobody" does not exist`)
}

func TestDeleteTeamRemovesFileBindingAndCrons(t *testing.T) {
	f := newFixture(t)

	_, err := f.writer(t).CreateTeam(ctx(), CreateTeamRequest{
		Mode: ModeCreate,
		Spec: map[string]any{
			"id": "second_team",
			"calls": map[string]any{
				"answer": map[string]any{"type": "agent", "agent": "assistant"},
			},
			"bind": map[string]any{"key": "second"},
		},
	})
	require.NoError(t, err)
	_, err = f.writer(t).CreateCron(ctx(), types.CronSpec{
		ID: "nightly", Expr: "0 0 3 * * *", Prompt: "run", Team: "second",
	})
	require.NoError(t, err)
	f.reload(t)

	// Add references to the binding so the cascade has something to clean.
	f.write(t, "flows/default.yml", `id: default
entry: default
subscriptions:
  - subscriber: default
    of: [default, second]
events:
  - id: hook
    on: {source: github, type: push}
    team: second
teams:
  default:
    team: qa_team
    can_activate: [second]
    depends_on: [second]
    on_proceed:
      action: activate
      from_record: Answer
      routes:
        ok: [second]
      default: [default]
    inputs:
      user_message: true
  second:
    team: second_team
`)
	f.reload(t)

	result, err := f.writer(t).Delete(ctx(), DeleteRequest{Kind: DeleteKindTeam, Name: "second_team"})
	require.NoError(t, err)
	require.Equal(t, "delete_team", result.Action)
	require.Contains(t, result.Deleted, "teams/second_team.yml")
	require.Contains(t, result.Cascaded, "flow:default")
	require.Contains(t, result.Cascaded, "cron:nightly")

	require.False(t, f.exists("teams/second_team.yml"))
	require.False(t, f.exists("crons/nightly.yml"))

	reloaded := f.load(t)
	require.NotContains(t, reloaded.Teams, "second_team")
	require.NotContains(t, reloaded.Flow.Teams, "second")
	require.Empty(t, reloaded.Crons)

	defaultBinding := reloaded.Flow.Teams["default"]
	require.Empty(t, defaultBinding.CanActivate)
	require.Empty(t, defaultBinding.DependsOn)
	require.Empty(t, defaultBinding.OnProceed.Teams)
	require.Empty(t, defaultBinding.OnProceed.Routes["ok"])
	require.Equal(t, []string{"default"}, defaultBinding.OnProceed.Default)
	require.Empty(t, reloaded.Flow.Events)
	require.Equal(t, []string{"default"}, reloaded.Flow.Subscriptions[0].Of)
	require.Contains(t, reloaded.Agents, "assistant", "the agent is referenced by the team, not dependent on it")
}

func TestDeleteTeamRejectsEntryBinding(t *testing.T) {
	f := newFixture(t)
	before := snapshotTree(t, f.root)

	_, err := f.writer(t).Delete(ctx(), DeleteRequest{Kind: DeleteKindTeam, Name: "qa_team"})
	require.ErrorContains(t, err, "entry")
	require.Equal(t, before, snapshotTree(t, f.root))
}

func TestUnbindTeamRejectsEntryAndBuiltin(t *testing.T) {
	f := newFixture(t)
	before := snapshotTree(t, f.root)

	_, err := f.writer(t).Delete(ctx(), DeleteRequest{Kind: DeleteKindFlowBinding, Name: "default"})
	require.ErrorContains(t, err, "entry")
	require.Equal(t, before, snapshotTree(t, f.root))

	_, err = f.writer(t).Delete(ctx(), DeleteRequest{Kind: DeleteKindFlowBinding, Name: "meta"})
	require.ErrorContains(t, err, "built in")
	require.Equal(t, before, snapshotTree(t, f.root))
}

func TestUnbindTeamKeepsTeamDefinitionAndRemovesCron(t *testing.T) {
	f := newFixture(t)

	_, err := f.writer(t).CreateTeam(ctx(), CreateTeamRequest{
		Mode: ModeCreate,
		Spec: map[string]any{
			"id": "second_team",
			"calls": map[string]any{
				"answer": map[string]any{"type": "agent", "agent": "assistant"},
			},
			"bind": map[string]any{"key": "second"},
		},
	})
	require.NoError(t, err)
	_, err = f.writer(t).CreateCron(ctx(), types.CronSpec{
		ID: "nightly", Expr: "0 0 3 * * *", Prompt: "run", Team: "second",
	})
	require.NoError(t, err)
	f.reload(t)

	result, err := f.writer(t).Delete(ctx(), DeleteRequest{Kind: DeleteKindFlowBinding, Name: "second"})
	require.NoError(t, err)
	require.Equal(t, "unbind_team", result.Action)
	require.Contains(t, result.Cascaded, "flow:default")
	require.Contains(t, result.Cascaded, "cron:nightly")

	require.True(t, f.exists("teams/second_team.yml"), "unbind_team must keep the team definition")
	require.False(t, f.exists("crons/nightly.yml"))
	reloaded := f.load(t)
	require.Contains(t, reloaded.Teams, "second_team")
	require.NotContains(t, reloaded.Flow.Teams, "second")
	require.Empty(t, reloaded.Crons)
}

func TestDeleteSkillRemovesDirectoryAndAgentReference(t *testing.T) {
	f := newFixture(t)

	_, err := f.writer(t).CreateSkill(ctx(), CreateSkillRequest{
		Mode: ModeCreate,
		Spec: map[string]any{
			"name":  "reviewer",
			"body":  "review",
			"files": map[string]any{"scripts/run.sh": "echo hi\n"},
		},
	})
	require.NoError(t, err)
	_, err = f.writer(t).CreateAgent(ctx(), CreateAgentRequest{
		Mode: ModeUpsert,
		Spec: map[string]any{
			"name":   "assistant",
			"skills": []any{"reviewer"},
		},
	})
	require.NoError(t, err)
	f.reload(t)

	result, err := f.writer(t).Delete(ctx(), DeleteRequest{Kind: DeleteKindSkill, Name: "reviewer"})
	require.NoError(t, err)
	require.Equal(t, "delete_skill", result.Action)
	require.Contains(t, result.Deleted, "skills/reviewer/SKILL.md")
	require.Contains(t, result.Deleted, "skills/reviewer/scripts/run.sh")
	require.Contains(t, result.Cascaded, "agent:assistant")

	_, statErr := os.Stat(filepath.Join(f.root, "skills", "reviewer"))
	require.True(t, os.IsNotExist(statErr))

	reloaded := f.load(t)
	require.NotContains(t, reloaded.Skills, "reviewer")
	require.Empty(t, reloaded.Agents["assistant"].Skills)
}

func TestDeleteRuleRemovesFileAndAgentReference(t *testing.T) {
	f := newFixture(t)

	_, err := f.writer(t).CreateRule(ctx(), CreateRuleRequest{
		Mode: ModeCreate,
		Spec: map[string]any{"id": "tone", "content": "be concise"},
	})
	require.NoError(t, err)
	_, err = f.writer(t).CreateAgent(ctx(), CreateAgentRequest{
		Mode: ModeUpsert,
		Spec: map[string]any{
			"name":  "assistant",
			"rules": []any{"tone"},
		},
	})
	require.NoError(t, err)
	f.reload(t)

	result, err := f.writer(t).Delete(ctx(), DeleteRequest{Kind: DeleteKindRule, Name: "tone"})
	require.NoError(t, err)
	require.Equal(t, "delete_rule", result.Action)
	require.Contains(t, result.Deleted, "rules/tone.md")
	require.Contains(t, result.Cascaded, "agent:assistant")

	require.False(t, f.exists("rules/tone.md"))
	reloaded := f.load(t)
	require.NotContains(t, reloaded.Rules, "tone")
	require.Empty(t, reloaded.Agents["assistant"].Rules)
}

func TestDeleteCronRemovesFile(t *testing.T) {
	f := newFixture(t)

	_, err := f.writer(t).CreateCron(ctx(), types.CronSpec{
		ID: "nightly", Expr: "0 0 3 * * *", Prompt: "run", Team: "default",
	})
	require.NoError(t, err)
	f.reload(t)

	result, err := f.writer(t).Delete(ctx(), DeleteRequest{Kind: DeleteKindCron, Name: "nightly"})
	require.NoError(t, err)
	require.Equal(t, "delete_cron", result.Action)
	require.Contains(t, result.Deleted, "crons/nightly.yml")
	require.False(t, f.exists("crons/nightly.yml"))
	require.Empty(t, f.load(t).Crons)

	_, err = f.writer(t).Delete(ctx(), DeleteRequest{Kind: DeleteKindCron, Name: "nightly"})
	require.ErrorContains(t, err, `cron "nightly" does not exist`)
}

// A delete op must capture its original at plan time, refuse a missing target,
// and rollback must restore the deleted bytes (recreating the parent directory
// a directory delete already removed).
func TestWriteDeleteCaptureAndRollback(t *testing.T) {
	root := t.TempDir()
	rel := filepath.Join("agents", "a", "AGENT.md")
	target := filepath.Join(root, rel)
	require.NoError(t, os.MkdirAll(filepath.Dir(target), 0o755))
	require.NoError(t, os.WriteFile(target, []byte("original"), 0o644))

	plan := &WritePlan{}
	require.NoError(t, plan.Add(WriteOp{Path: rel, Mode: WriteDelete}))
	require.NoError(t, plan.captureOriginals(root))
	require.True(t, plan.Ops[0].Existed)
	require.Equal(t, []byte("original"), plan.Ops[0].Original)

	committed, err := commitPlan(root, plan)
	require.NoError(t, err)
	require.Len(t, committed, 1)
	_, statErr := os.Stat(target)
	require.True(t, os.IsNotExist(statErr))
	_, dirErr := os.Stat(filepath.Dir(target))
	require.True(t, os.IsNotExist(dirErr), "empty agent directory is pruned after delete")

	result := rollback(root, committed)
	require.True(t, result.OK(), result.Error())
	restored, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Equal(t, "original", string(restored))

	// A delete op whose target is gone at plan time is rejected.
	missing := &WritePlan{}
	require.NoError(t, missing.Add(WriteOp{Path: filepath.Join("agents", "missing", "AGENT.md"), Mode: WriteDelete}))
	require.ErrorContains(t, missing.captureOriginals(root), "expects")
}

// Deletes commit after the rewriting ops: a flow that no longer references the
// team lands before the team file disappears.
func TestCommitOrderPlacesDeletesLast(t *testing.T) {
	plan := &WritePlan{}
	require.NoError(t, plan.Add(WriteOp{Path: "agents/a/AGENT.md", Mode: WriteDelete}))
	require.NoError(t, plan.Add(WriteOp{Path: "flows/default.yml", Mode: WriteReplace}))
	require.NoError(t, plan.Add(WriteOp{Path: "teams/t.yml", Mode: WriteReplace}))

	ordered := plan.InCommitOrder()
	require.Equal(t, []string{"teams/t.yml", "flows/default.yml", "agents/a/AGENT.md"},
		[]string{ordered[0].Path, ordered[1].Path, ordered[2].Path})
}
