package definitions

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// A skill installed as a symlink is a live tree that loads fine; saving anything
// into it must not fail. Before the staging copy followed links, the candidate
// tree was missing every symlinked skill and validation reported them as missing —
// so the writer refused changes that had nothing to do with skills.
func TestWriterSavesIntoTreeWithSymlinkedSkill(t *testing.T) {
	f := newFixture(t)

	shared := filepath.Join(t.TempDir(), "skills-repo", "shared-skill")
	require.NoError(t, os.MkdirAll(shared, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(shared, "SKILL.md"),
		[]byte("---\nname: shared-skill\ndescription: shared\n---\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(f.root, "skills"), 0o755))
	require.NoError(t, os.Symlink(shared, filepath.Join(f.root, "skills", "shared-skill")))

	// Same shape the fixture uses, with the linked skill added: the point is the
	// skill reference, not a second file format.
	f.write(t, "agents/assistant/AGENT.md", `---
name: assistant
persona:
  role: "助手"
  goal: "回答用户问题"
  backstory: "一个乐于助人的 AI 助手"
model:
  provider: openai
  model: gpt-4o-mini
  temperature: 0.7
tools:
  builtin:
    - Read
skills:
  - shared-skill
loop:
  max_rounds: 14
  tool_execution: sequential
hitl:
  enabled: true
---

你是助手，请简洁地回答用户问题。
`)
	f.reload(t)

	// The live tree loads with the linked skill, so the write has nothing to fix.
	_, err := f.writer(t).SetAgentModel(context.Background(), SetAgentModelRequest{
		Agent: "assistant",
		Model: "claude-sonnet-5",
	})
	require.NoError(t, err, "a symlinked skill must not block an unrelated save")
	require.Contains(t, f.read(t, "agents/assistant/AGENT.md"), "claude-sonnet-5")

	// The link itself is untouched: the writer edits the agent, not the skills dir.
	info, statErr := os.Lstat(filepath.Join(f.root, "skills", "shared-skill"))
	require.NoError(t, statErr)
	require.True(t, info.Mode()&os.ModeSymlink != 0, "the installed link stays a link")
}
