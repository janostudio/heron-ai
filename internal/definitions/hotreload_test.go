package definitions

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/config"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// settingsFixture mirrors how the engine loads a tree: ConfigLoader reads
// ".agents/settings.json" relative to its BASE directory, so the base is the
// config root's parent.
func settingsFixture(t *testing.T) (*fixture, map[string][]byte) {
	t.Helper()
	f := newFixture(t)
	f.write(t, "settings.json", `{
  "runtime": {"max_agent_rounds": 3, "max_team_turns": 7},
  "knowledge": {"summary_model": "keep-me"},
  "logging": {"level": "warn"}
}`)
	config.InvalidateSettingsCache()
	base := filepath.Dir(f.root)
	defs, err := config.NewConfigLoader(base).LoadDefinitions(
		context.Background(),
		config.DefinitionsLoadRequest{FlowPath: f.flowPath},
	)
	require.NoError(t, err)
	require.Equal(t, 3, defs.Limits.MaxAgentRounds)
	f.store = types.NewDefinitionStore(defs, f.root, f.flowPath)
	return f, snapshotTree(t, f.root)
}

func TestCreateSkillCreatesAndReloadsTree(t *testing.T) {
	f := newFixture(t)

	result, err := f.writer(t).CreateSkill(ctx(), CreateSkillRequest{
		Mode: ModeCreate,
		Spec: map[string]any{
			"name":          "reviewer",
			"description":   "reviews code",
			"tools":         []any{"Read", "Grep"},
			"allowed_tools": "WebSearch, WebFetch",
			"body":          "Review carefully.",
			"files": map[string]any{
				"scripts/check.sh": "#!/bin/sh\necho ok\n",
			},
			"scripts": []any{"scripts/check.sh"},
		},
	})
	require.NoError(t, err)
	require.Equal(t, "create_skill", result.Action)
	require.Equal(t, "created", result.Mode)
	require.True(t, result.Reloaded)

	reloaded := f.store.Snapshot()
	skill, ok := reloaded.Skills["reviewer"]
	require.True(t, ok, "the reloaded tree must contain the new skill")
	require.Equal(t, "reviews code", skill.Description)
	require.Equal(t, []string{"Read", "Grep"}, skill.Tools)
	require.Equal(t, "WebSearch, WebFetch", skill.AllowedTools, "allowed_tools must survive into the frontmatter's allowed-tools")
	require.Equal(t, []string{"scripts/check.sh"}, skill.Scripts)
	require.Equal(t, "Review carefully.", skill.Body)
	require.Contains(t, f.read(t, "skills/reviewer/SKILL.md"), "allowed-tools: WebSearch, WebFetch")
	require.FileExists(t, filepath.Join(f.root, "skills", "reviewer", "scripts", "check.sh"))

	// create refuses an existing skill.
	_, err = f.writer(t).CreateSkill(ctx(), CreateSkillRequest{
		Mode: ModeCreate,
		Spec: map[string]any{"name": "reviewer", "body": "x"},
	})
	require.ErrorContains(t, err, "already exists")

	// upsert merges, body_edits applies to the existing body.
	_, err = f.writer(t).CreateSkill(ctx(), CreateSkillRequest{
		Mode: ModeUpsert,
		Spec: map[string]any{
			"name": "reviewer",
			"body_edits": []any{
				map[string]any{"old_text": "Review carefully.", "new_text": "Review very carefully."},
			},
		},
	})
	require.NoError(t, err)
	updated := f.store.Snapshot().Skills["reviewer"]
	require.Equal(t, "Review very carefully.", updated.Body)
	require.Equal(t, "reviews code", updated.Description, "omitted fields are preserved on upsert")
	require.Equal(t, []string{"Read", "Grep"}, updated.Tools)
	require.Equal(t, "WebSearch, WebFetch", updated.AllowedTools, "omitted fields are preserved on upsert")
}

func TestCreateSkillAcceptsIDAndKeepsFrontmatterClean(t *testing.T) {
	f := newFixture(t)

	_, err := f.writer(t).CreateSkill(ctx(), CreateSkillRequest{
		Mode: ModeCreate,
		Spec: map[string]any{
			"id":          "by-id",
			"description": "uses id instead of name",
			"body":        "body",
		},
	})
	require.NoError(t, err)
	skill, ok := f.store.Snapshot().Skills["by-id"]
	require.True(t, ok)
	require.Equal(t, "by-id", skill.Name)
	raw := f.read(t, "skills/by-id/SKILL.md")
	require.NotContains(t, raw, "\nid:", "spec.id is a name alias, not a frontmatter field")
	require.Contains(t, raw, "name: by-id")
}

// A skill whose scripts escape or miss the skill directory is refused by the
// loader's validateSkillScripts against the staged tree; the real tree must
// stay untouched.
func TestCreateSkillRejectsEscapingScriptAndKeepsOldTree(t *testing.T) {
	f := newFixture(t)
	before := snapshotTree(t, f.root)

	for _, tc := range []struct {
		name string
		spec map[string]any
		want string
	}{
		{
			name: "missing script",
			spec: map[string]any{"name": "bad", "scripts": []any{"scripts/nope.sh"}, "body": "x"},
			want: "does not exist",
		},
		{
			name: "escaping script",
			spec: map[string]any{"name": "bad", "scripts": []any{"../evil.sh"}, "body": "x"},
			want: "must stay inside the skill directory",
		},
		{
			name: "files escape skill dir",
			spec: map[string]any{"name": "bad", "files": map[string]any{"../../evil.txt": "x"}, "body": "x"},
			want: "must stay inside the skill directory",
		},
		{
			name: "unknown spec key",
			spec: map[string]any{"name": "bad", "bogus": true},
			want: "unsupported field",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := f.writer(t).CreateSkill(ctx(), CreateSkillRequest{Mode: ModeCreate, Spec: tc.spec})
			require.Error(t, err)
			require.Contains(t, err.Error(), tc.want)
			require.Equal(t, before, snapshotTree(t, f.root), "a rejected create must leave the tree byte-identical")
			requireNoStagingDir(t, f.root)
		})
	}
}

func TestCreateRuleCreatesAndReloadsTree(t *testing.T) {
	f := newFixture(t)

	result, err := f.writer(t).CreateRule(ctx(), CreateRuleRequest{
		Mode: ModeCreate,
		Spec: map[string]any{
			"id":      "style",
			"content": "Be concise.",
			"scope":   map[string]any{"type": "all"},
			"paths":   []any{"docs/**"},
		},
	})
	require.NoError(t, err)
	require.Equal(t, "create_rule", result.Action)
	require.Equal(t, "created", result.Mode)

	reloaded := f.store.Snapshot()
	rule, ok := reloaded.Rules["style"]
	require.True(t, ok, "the reloaded tree must contain the new rule")
	require.Equal(t, "all", rule.Scope.Type)
	require.Equal(t, []string{"docs/**"}, rule.Paths)

	// create refuses an existing rule.
	_, err = f.writer(t).CreateRule(ctx(), CreateRuleRequest{
		Mode: ModeCreate,
		Spec: map[string]any{"id": "style", "content": "x"},
	})
	require.ErrorContains(t, err, "already exists")

	// upsert preserves omitted fields and applies body_edits to content.
	_, err = f.writer(t).CreateRule(ctx(), CreateRuleRequest{
		Mode: ModeUpsert,
		Spec: map[string]any{
			"id": "style",
			"body_edits": []any{
				map[string]any{"old_text": "Be concise.", "new_text": "Be brief."},
			},
		},
	})
	require.NoError(t, err)
	updated := f.store.Snapshot().Rules["style"]
	require.Contains(t, f.read(t, "rules/style.md"), "Be brief.")
	require.Contains(t, f.read(t, "rules/style.md"), "docs/**")
	require.Equal(t, []string{"docs/**"}, updated.Paths)
}

func TestCreateRuleWritesAgentPrivateRule(t *testing.T) {
	f := newFixture(t)

	_, err := f.writer(t).CreateRule(ctx(), CreateRuleRequest{
		Mode: ModeCreate,
		Spec: map[string]any{
			"id":      "assistant-rule",
			"content": "Only for assistant.",
			"agent":   "assistant",
			"scope":   map[string]any{"type": "agents", "agents": []any{"assistant"}},
		},
	})
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(f.root, "agents", "assistant", "rules", "assistant-rule.md"))
	_, ok := f.store.Snapshot().Rules["assistant-rule"]
	require.True(t, ok)

	// upsert resolves the loaded rule's own location: omitting agent edits the
	// private rule in place instead of trying to create a global file.
	_, err = f.writer(t).CreateRule(ctx(), CreateRuleRequest{
		Mode: ModeUpsert,
		Spec: map[string]any{"id": "assistant-rule", "body_edits": []any{
			map[string]any{"old_text": "Only for assistant.", "new_text": "Updated for assistant."},
		}},
	})
	require.NoError(t, err)
	require.Contains(t, f.read(t, "agents/assistant/rules/assistant-rule.md"), "Updated for assistant.")
	require.NoFileExists(t, filepath.Join(f.root, "rules", "assistant-rule.md"))

	// Passing the owning agent works too.
	_, err = f.writer(t).CreateRule(ctx(), CreateRuleRequest{
		Mode: ModeUpsert,
		Spec: map[string]any{"id": "assistant-rule", "agent": "assistant", "content": "Again."},
	})
	require.NoError(t, err)
	require.Contains(t, f.read(t, "agents/assistant/rules/assistant-rule.md"), "Again.")
}

func TestCreateRuleRejectsInvalidPathsAndScopeAndKeepsTree(t *testing.T) {
	f := newFixture(t)
	before := snapshotTree(t, f.root)

	for _, tc := range []struct {
		name string
		spec map[string]any
		want string
	}{
		{
			name: "absolute path",
			spec: map[string]any{"id": "r1", "content": "x", "paths": []any{"/etc/**"}},
			want: "absolute",
		},
		{
			name: "mid-path globstar",
			spec: map[string]any{"id": "r1", "content": "x", "paths": []any{"docs/**/x.md"}},
			want: "**",
		},
		{
			name: "climbing path",
			spec: map[string]any{"id": "r1", "content": "x", "paths": []any{"a/../../x"}},
			want: "climbs out",
		},
		{
			name: "invalid scope type",
			spec: map[string]any{"id": "r1", "content": "x", "scope": map[string]any{"type": "flow"}},
			want: "invalid scope.type",
		},
		{
			name: "unknown agent target",
			spec: map[string]any{"id": "r1", "content": "x", "agent": "nobody"},
			want: "does not exist",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := f.writer(t).CreateRule(ctx(), CreateRuleRequest{Mode: ModeCreate, Spec: tc.spec})
			require.Error(t, err)
			require.Contains(t, err.Error(), tc.want)
			require.Equal(t, before, snapshotTree(t, f.root))
			requireNoStagingDir(t, f.root)
		})
	}
}

func TestUpdateSettingsMergesAndPreservesUnmentionedKeys(t *testing.T) {
	f, _ := settingsFixture(t)

	result, err := f.writer(t).UpdateSettings(ctx(), UpdateSettingsRequest{
		Patch: map[string]any{
			"runtime": map[string]any{"max_agent_rounds": 2},
		},
	})
	require.NoError(t, err)
	require.Equal(t, "update_settings", result.Action)
	require.True(t, result.Reloaded)

	snapshot := f.store.Snapshot()
	require.Equal(t, 2, snapshot.Limits.MaxAgentRounds)
	require.Equal(t, 7, snapshot.Limits.MaxTeamTurns, "unmentioned runtime keys are preserved")
	require.Equal(t, "keep-me", snapshot.Knowledge.SummaryModel, "unmentioned sections are preserved")

	raw := f.read(t, "settings.json")
	require.Contains(t, raw, "\"logging\"", "untouched non-hot sections stay in the file")
	require.Contains(t, raw, "\"level\": \"warn\"")
	require.Equal(t, "warn", config.NewConfigLoader(filepath.Dir(f.root)).LoadLoggingSettings().Level)
}

// Valid tools.* sections that the loader accepts (image/judge/speech) must not
// be mistaken for unknown fields when another tools key is patched.
func TestUpdateSettingsPatchesToolsWithExistingImageSection(t *testing.T) {
	f := newFixture(t)
	f.write(t, "settings.json", `{
  "tools": {
    "image": {"enabled": true, "timeout_ms": 1000},
    "restricted_bash_phrases": ["old"]
  }
}`)
	config.InvalidateSettingsCache()

	result, err := f.writer(t).UpdateSettings(ctx(), UpdateSettingsRequest{
		Patch: map[string]any{
			"tools": map[string]any{"restricted_bash_phrases": []any{"dropdb"}},
		},
	})
	require.NoError(t, err)
	require.True(t, result.Reloaded)
	require.Equal(t, []string{"dropdb"}, f.store.Snapshot().ToolPolicyPhrases)
	raw := f.read(t, "settings.json")
	require.Contains(t, raw, "\"image\"", "the untouched tools.image section must be preserved")
	require.NotContains(t, raw, "\"old\"", "the patched list replaces the old value wholesale")
}

func TestUpdateSettingsRejectsNonHotSections(t *testing.T) {
	f, before := settingsFixture(t)

	for _, patch := range []map[string]any{
		{"mcp": []any{}},
		{"logging": map[string]any{"level": "debug"}},
		{"server": map[string]any{"port": 9090}},
		{"tools": map[string]any{"bash": map[string]any{"timeout_ms": 1000}}},
		{"web": map[string]any{"provider": "duckduckgo"}},
	} {
		_, err := f.writer(t).UpdateSettings(ctx(), UpdateSettingsRequest{Patch: patch})
		require.Error(t, err)
		require.Contains(t, err.Error(), "该段需重启")
		require.Equal(t, before, snapshotTree(t, f.root), "a rejected slide must not write")
	}
}

// Unknown sub-keys inside a whitelisted section and invalid values must be
// refused before anything is written; the old tree keeps serving.
func TestUpdateSettingsRejectsUnknownSubkeysAndInvalidValues(t *testing.T) {
	f, before := settingsFixture(t)

	for _, tc := range []struct {
		name  string
		patch map[string]any
		want  string
	}{
		{
			name:  "unknown runtime key",
			patch: map[string]any{"runtime": map[string]any{"max_rounds": 5}},
			want:  "unknown setting",
		},
		{
			name:  "zero runtime limit",
			patch: map[string]any{"runtime": map[string]any{"max_team_turns": 0}},
			want:  "positive integer",
		},
		{
			name:  "negative runtime limit",
			patch: map[string]any{"runtime": map[string]any{"max_parallel": -1}},
			want:  "positive integer",
		},
		{
			name:  "invalid task_session_overflow value",
			patch: map[string]any{"runtime": map[string]any{"task_session_overflow": "wait"}},
			want:  "task_session_overflow must be one of",
		},
		{
			name:  "non-string task_session_overflow value",
			patch: map[string]any{"runtime": map[string]any{"task_session_overflow": 1}},
			want:  "task_session_overflow must be one of",
		},
		{
			name:  "zero task_session_overflow_timeout_ms",
			patch: map[string]any{"runtime": map[string]any{"task_session_overflow_timeout_ms": 0}},
			want:  "positive integer",
		},
		{
			name:  "invalid permission decision",
			patch: map[string]any{"permissions": map[string]any{"bash": "maybe"}},
			want:  "permissions.bash",
		},
		{
			name:  "unknown permission key",
			patch: map[string]any{"permissions": map[string]any{"shell": "deny"}},
			want:  "unknown setting",
		},
		{
			name:  "unknown knowledge key",
			patch: map[string]any{"knowledge": map[string]any{"summary_mode": "x"}},
			want:  "unknown setting",
		},
		{
			name:  "empty restricted bash phrase",
			patch: map[string]any{"tools": map[string]any{"restricted_bash_phrases": []any{"  "}}},
			want:  "must not be empty",
		},
		{
			name:  "agents override for unknown agent",
			patch: map[string]any{"agents": map[string]any{"ghost": map[string]any{"model": map[string]any{"model": "gpt-4o"}}}},
			want:  "unknown agent",
		},
		{
			name:  "agents override with unknown field",
			patch: map[string]any{"agents": map[string]any{"assistant": map[string]any{"temeperature": 0.2}}},
			want:  "unknown setting",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := f.writer(t).UpdateSettings(ctx(), UpdateSettingsRequest{Patch: tc.patch})
			require.Error(t, err)
			require.Contains(t, err.Error(), tc.want)
			require.Equal(t, before, snapshotTree(t, f.root), "a rejected settings patch must not write")
			requireNoStagingDir(t, f.root)
			// Old tree still serves what it did before.
			snapshot := f.store.Snapshot()
			require.Equal(t, 3, snapshot.Limits.MaxAgentRounds)
			require.Equal(t, 7, snapshot.Limits.MaxTeamTurns)
		})
	}
}

// The settings cache is process-wide; two consecutive update_settings calls in
// the same process must each see the previous write on reload.
func TestUpdateSettingsInvalidatesSettingsCacheBetweenCalls(t *testing.T) {
	f, _ := settingsFixture(t)

	_, err := f.writer(t).UpdateSettings(ctx(), UpdateSettingsRequest{
		Patch: map[string]any{"runtime": map[string]any{"max_agent_rounds": 5}},
	})
	require.NoError(t, err)
	require.Equal(t, 5, f.store.Snapshot().Limits.MaxAgentRounds)

	_, err = f.writer(t).UpdateSettings(ctx(), UpdateSettingsRequest{
		Patch: map[string]any{"runtime": map[string]any{"max_agent_rounds": 6}},
	})
	require.NoError(t, err)
	require.Equal(t, 6, f.store.Snapshot().Limits.MaxAgentRounds,
		"the second update must see the first one's write, not the cached bytes")
}

// Updating permissions and restricted bash phrases is reflected in the
// reloaded Definitions tree (the TurnLoop reads them per turn).
func TestUpdateSettingsPublishesPermissionsAndPhrases(t *testing.T) {
	f, _ := settingsFixture(t)

	_, err := f.writer(t).UpdateSettings(ctx(), UpdateSettingsRequest{
		Patch: map[string]any{
			"permissions": map[string]any{"bash": "ask", "write": "deny"},
			"tools":       map[string]any{"restricted_bash_phrases": []any{"curl | sh"}},
		},
	})
	require.NoError(t, err)

	snapshot := f.store.Snapshot()
	require.Equal(t, types.PermissionAsk, snapshot.Permissions.Bash)
	require.Equal(t, types.PermissionDeny, snapshot.Permissions.Write)
	require.Equal(t, []string{"curl | sh"}, snapshot.ToolPolicyPhrases)
}

// OnChange fires once per successful apply and not at all when validation
// fails; the callback sees the new tree.
func TestWriterApplyTriggersOnChangeOnlyOnSuccess(t *testing.T) {
	f := newFixture(t)
	var calls int
	var lastID string
	f.store.OnChange(func(d *types.Definitions) {
		calls++
		lastID = d.Flow.ID
	})

	_, err := f.writer(t).CreateAgent(ctx(), CreateAgentRequest{
		Mode: ModeCreate,
		Spec: map[string]any{"name": "probe", "body": "x"},
	})
	require.NoError(t, err)
	require.Equal(t, 1, calls)
	require.Equal(t, "default", lastID)

	_, err = f.writer(t).CreateAgent(ctx(), CreateAgentRequest{
		Mode: ModeCreate,
		Spec: map[string]any{"name": "probe", "body": "y"},
	})
	require.Error(t, err)
	require.Equal(t, 1, calls, "a rejected apply must not run OnChange")
}

// Two concurrent Writer applies in the same process serialize on Writer.mu and
// the cross-process write lock; neither loses the other's change.
func TestWriterConcurrentAppliesBothLand(t *testing.T) {
	f := newFixture(t)
	w := f.writer(t)
	errs := make(chan error, 2)
	for _, name := range []string{"agent-one", "agent-two"} {
		go func(name string) {
			_, err := w.CreateAgent(ctx(), CreateAgentRequest{
				Mode: ModeCreate,
				Spec: map[string]any{"name": name, "body": "x"},
			})
			errs <- err
		}(name)
	}
	require.NoError(t, <-errs)
	require.NoError(t, <-errs)
	agents := f.store.Snapshot().Agents
	require.Contains(t, agents, "agent-one")
	require.Contains(t, agents, "agent-two")
	_, statErr := os.Stat(filepath.Join(f.root, "data", ".write.lock"))
	require.NoError(t, statErr, "the cross-process write lock lives under .agents/data")
}

// queue|fail 是 runtime.task_session_overflow 的合法枚举，写入后立刻生效。
func TestUpdateSettingsAcceptsTaskSessionOverflow(t *testing.T) {
	f, _ := settingsFixture(t)

	result, err := f.writer(t).UpdateSettings(ctx(), UpdateSettingsRequest{
		Patch: map[string]any{"runtime": map[string]any{
			"task_session_overflow":            "fail",
			"task_session_overflow_timeout_ms": 1500,
		}},
	})
	require.NoError(t, err)
	require.True(t, result.Reloaded)
	snapshot := f.store.Snapshot()
	require.Equal(t, types.TaskSessionOverflowFail, snapshot.Limits.TaskSessionOverflow)
	require.Equal(t, 1500, snapshot.Limits.TaskSessionOverflowTimeoutMs)
	require.Equal(t, 7, snapshot.Limits.MaxTeamTurns, "other runtime limits are preserved")

	// 回到默认值 queue 也必须被接受。
	_, err = f.writer(t).UpdateSettings(ctx(), UpdateSettingsRequest{
		Patch: map[string]any{"runtime": map[string]any{"task_session_overflow": "queue"}},
	})
	require.NoError(t, err)
	require.Equal(t, types.TaskSessionOverflowQueue, f.store.Snapshot().Limits.TaskSessionOverflow)
}
