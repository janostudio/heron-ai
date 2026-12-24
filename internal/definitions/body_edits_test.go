package definitions

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestUpsertAgentBodyEditsReplacesFragments(t *testing.T) {
	f := newFixture(t)

	before := f.store.Snapshot().Agents["assistant"]
	require.Contains(t, before.Body, "你是助手，请简洁地回答用户问题。")

	result, err := f.writer(t).CreateAgent(ctx(), CreateAgentRequest{
		Mode: ModeUpsert,
		Spec: map[string]any{
			"name": "assistant",
			"body_edits": []any{
				map[string]any{
					"old_text": "请简洁地回答用户问题",
					"new_text": "先给结论，再给依据",
				},
				map[string]any{
					"old_text": "你是助手",
					"new_text": "你是研发助手",
				},
			},
		},
	})
	require.NoError(t, err)
	require.Equal(t, "updated", result.Mode)
	require.Equal(t, []string{"assistant"}, result.UpdatedAgents)
	require.True(t, result.Reloaded)

	// Both edits landed, the rest of the body survived, and the directive never
	// became a frontmatter field.
	agent := f.store.Snapshot().Agents["assistant"]
	require.Equal(t, "你是研发助手，先给结论，再给依据。", strings.TrimSpace(agent.Body))
	require.NotContains(t, f.read(t, "agents/assistant/AGENT.md"), "body_edits",
		"body_edits is a writer directive, not a definition field")

	// The merged frontmatter from the fixture is still intact.
	require.Equal(t, "助手", agent.Persona.Role)
	require.Equal(t, []string{"Read", "Grep", "Glob"}, agent.Tools.Builtin)

	// The file on disk is a real definition, not just an accepted in-memory tree.
	reloaded := f.load(t).Agents["assistant"]
	require.Equal(t, "你是研发助手，先给结论，再给依据。", strings.TrimSpace(reloaded.Body))
}

func TestUpsertAgentBodyEditsApplyInOrder(t *testing.T) {
	f := newFixture(t)

	// The second edit targets text the first edit introduced.
	_, err := f.writer(t).CreateAgent(ctx(), CreateAgentRequest{
		Mode: ModeUpsert,
		Spec: map[string]any{
			"name": "assistant",
			"body_edits": []any{
				map[string]any{"old_text": "请简洁地回答用户问题", "new_text": "请先给结论"},
				map[string]any{"old_text": "请先给结论", "new_text": "请先给结论，再给依据"},
			},
		},
	})
	require.NoError(t, err)
	require.Equal(t, "你是助手，请先给结论，再给依据。", strings.TrimSpace(f.store.Snapshot().Agents["assistant"].Body))
}

func TestUpsertAgentBodyEditsRequiresUniqueMatch(t *testing.T) {
	f := newFixture(t)

	// A body with a repeated fragment, so the ambiguity branch is reachable.
	_, err := f.writer(t).CreateAgent(ctx(), CreateAgentRequest{
		Mode: ModeUpsert,
		Spec: map[string]any{"name": "assistant", "body": "结论在前。结论在后。结论在前。"},
	})
	require.NoError(t, err)
	fileBefore := f.read(t, "agents/assistant/AGENT.md")

	// zero matches: the edit is stale or not verbatim.
	_, err = f.writer(t).CreateAgent(ctx(), CreateAgentRequest{
		Mode: ModeUpsert,
		Spec: map[string]any{
			"name": "assistant",
			"body_edits": []any{
				map[string]any{"old_text": "这句话不存在", "new_text": "新文本"},
			},
		},
	})
	require.ErrorContains(t, err, "does not match")
	require.Equal(t, fileBefore, f.read(t, "agents/assistant/AGENT.md"),
		"a rejected edit must not write anything")

	// two matches: the result would depend on an arbitrary choice.
	_, err = f.writer(t).CreateAgent(ctx(), CreateAgentRequest{
		Mode: ModeUpsert,
		Spec: map[string]any{
			"name": "assistant",
			"body_edits": []any{
				map[string]any{"old_text": "结论在前", "new_text": "新结论"},
			},
		},
	})
	require.ErrorContains(t, err, "matches 2 times")
	require.Equal(t, fileBefore, f.read(t, "agents/assistant/AGENT.md"))
}

func TestUpsertAgentBodyEditsCountsOverlappingMatches(t *testing.T) {
	f := newFixture(t)

	_, err := f.writer(t).CreateAgent(ctx(), CreateAgentRequest{
		Mode: ModeUpsert,
		Spec: map[string]any{"name": "assistant", "body": "aaa"},
	})
	require.NoError(t, err)

	// "aa" occurs at two starting positions; strings.Count would report one.
	_, err = f.writer(t).CreateAgent(ctx(), CreateAgentRequest{
		Mode: ModeUpsert,
		Spec: map[string]any{
			"name": "assistant",
			"body_edits": []any{
				map[string]any{"old_text": "aa", "new_text": "b"},
			},
		},
	})
	require.ErrorContains(t, err, "matches 2 times")
	require.Equal(t, "aaa", strings.TrimSpace(f.store.Snapshot().Agents["assistant"].Body))
}

func TestUpsertAgentBodyEditsRejectsBodyCombination(t *testing.T) {
	f := newFixture(t)

	_, err := f.writer(t).CreateAgent(ctx(), CreateAgentRequest{
		Mode: ModeUpsert,
		Spec: map[string]any{
			"name": "assistant",
			"body": "整段新正文",
			"body_edits": []any{
				map[string]any{"old_text": "你是助手", "new_text": "你是研发助手"},
			},
		},
	})
	require.ErrorContains(t, err, "cannot be combined")
	require.Contains(t, f.store.Snapshot().Agents["assistant"].Body, "你是助手",
		"the existing definition must survive a rejected spec")
}

func TestCreateAgentBodyEditsRequiresExistingAgent(t *testing.T) {
	f := newFixture(t)

	_, err := f.writer(t).CreateAgent(ctx(), CreateAgentRequest{
		Mode: ModeCreate,
		Spec: map[string]any{
			"name": "fresh",
			"body_edits": []any{
				map[string]any{"old_text": "a", "new_text": "b"},
			},
		},
	})
	require.ErrorContains(t, err, "requires an existing agent definition")
	require.False(t, f.exists("agents/fresh/AGENT.md"))

	// upsert on a name that does not exist is also rejected by the writer before
	// body_edits is ever applied.
	_, err = f.writer(t).CreateAgent(ctx(), CreateAgentRequest{
		Mode: ModeUpsert,
		Spec: map[string]any{
			"name": "fresh",
			"body_edits": []any{
				map[string]any{"old_text": "a", "new_text": "b"},
			},
		},
	})
	require.ErrorContains(t, err, "does not exist")
}

func TestCreateTeamInlineAgentRejectsBodyEdits(t *testing.T) {
	f := newFixture(t)

	_, err := f.writer(t).CreateTeam(ctx(), CreateTeamRequest{
		Mode: ModeCreate,
		Spec: map[string]any{
			"id":   "research_team",
			"goal": "调研并汇总结论。",
			"calls": map[string]any{
				"collect": map[string]any{
					"type":           "agent",
					"agent":          "researcher",
					"responsibility": "收集资料。",
					"inputs":         map[string]any{"user_message": true},
					"output":         map[string]any{"record": "Research"},
				},
			},
			"agent_specs": map[string]any{
				"researcher": map[string]any{
					"persona": map[string]any{"role": "调研员"},
					"body_edits": []any{
						map[string]any{"old_text": "a", "new_text": "b"},
					},
				},
			},
		},
	})
	require.ErrorContains(t, err, "only supported by action=create_agent with mode=upsert")
	require.False(t, f.exists("agents/researcher/AGENT.md"))
}

func TestUpsertAgentBodyEditsRejectsMalformedList(t *testing.T) {
	f := newFixture(t)

	cases := []struct {
		name string
		raw  any
		want string
	}{
		{name: "not a list", raw: "old->new", want: "must be a list"},
		{name: "empty list", raw: []any{}, want: "at least one edit"},
		{name: "item not an object", raw: []any{"old->new"}, want: "must be an object"},
		{
			name: "missing old_text",
			raw:  []any{map[string]any{"new_text": "x"}},
			want: "old_text is required",
		},
		{
			name: "missing new_text",
			raw:  []any{map[string]any{"old_text": "你是助手"}},
			want: "new_text is required",
		},
		{
			name: "unknown field",
			raw:  []any{map[string]any{"old_text": "你是助手", "new_text": "x", "extra": 1}},
			want: "unsupported field",
		},
		{
			name: "new_text not a string",
			raw:  []any{map[string]any{"old_text": "你是助手", "new_text": 1}},
			want: "new_text must be a string",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := f.read(t, "agents/assistant/AGENT.md")
			_, err := f.writer(t).CreateAgent(ctx(), CreateAgentRequest{
				Mode: ModeUpsert,
				Spec: map[string]any{
					"name":       "assistant",
					"body_edits": tc.raw,
				},
			})
			require.ErrorContains(t, err, tc.want)
			require.Equal(t, before, f.read(t, "agents/assistant/AGENT.md"))
		})
	}
}
