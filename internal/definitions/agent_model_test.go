package definitions

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestSetAgentModelKeepsTheRestOfTheDefinition is the reason this writer edits
// the YAML document instead of re-rendering it: an AGENT.md carries quotes,
// comments and a persona the author wrote by hand, and switching a model must
// not quietly rewrite any of it.
func TestSetAgentModelKeepsTheRestOfTheDefinition(t *testing.T) {
	f := newFixture(t)
	writer := NewWriter(f.store)

	result, err := writer.SetAgentModel(context.Background(), SetAgentModelRequest{
		Agent: "assistant",
		Model: "claude-sonnet-5",
	})
	require.NoError(t, err)
	require.True(t, result.Reloaded, "the change must be live, not just on disk")
	require.Equal(t, []string{"assistant"}, result.UpdatedAgents)

	file := f.read(t, "agents/assistant/AGENT.md")
	require.Contains(t, file, "model: claude-sonnet-5")
	require.Contains(t, file, "provider: openai", "sibling keys must survive")
	require.Contains(t, file, "temperature: 0.7")
	require.Contains(t, file, "max_rounds: 14")
	require.Contains(t, file, `role: "助手"`, "the author's quoting style is part of the file")
	require.Contains(t, file, "你是助手，请简洁地回答用户问题。", "the body must be untouched")

	require.Equal(t, "claude-sonnet-5", f.store.Snapshot().Agents["assistant"].Model.Model)
	require.InDelta(t, 0.7, *f.store.Snapshot().Agents["assistant"].Model.Temperature, 1e-9)
}

func TestSetAgentModelWorksOnTheFlatLayout(t *testing.T) {
	f := newFixture(t)
	f.write(t, "agents/flat.md", `---
name: flat
model:
  model: gpt-4o-mini
---

Flat agent.
`)
	f.reload(t)
	writer := NewWriter(f.store)

	_, err := writer.SetAgentModel(context.Background(), SetAgentModelRequest{Agent: "flat", Model: "gpt-4o"})
	require.NoError(t, err)
	require.Contains(t, f.read(t, "agents/flat.md"), "model: gpt-4o")
}

func TestSetAgentModelRejectsUnknownAgent(t *testing.T) {
	f := newFixture(t)
	writer := NewWriter(f.store)

	_, err := writer.SetAgentModel(context.Background(), SetAgentModelRequest{Agent: "missing", Model: "gpt-4o"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "not defined")
}

func TestSetAgentModelRequiresAModelName(t *testing.T) {
	f := newFixture(t)
	writer := NewWriter(f.store)

	_, err := writer.SetAgentModel(context.Background(), SetAgentModelRequest{Agent: "assistant"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "model is required")
}

// TestSetAgentModelIsIdempotent covers the no-op save: picking the model an
// agent already runs must not rewrite the file.
func TestSetAgentModelIsIdempotent(t *testing.T) {
	f := newFixture(t)
	writer := NewWriter(f.store)
	before := f.read(t, "agents/assistant/AGENT.md")

	_, err := writer.SetAgentModel(context.Background(), SetAgentModelRequest{Agent: "assistant", Model: "gpt-4o-mini"})
	require.NoError(t, err)
	require.Equal(t, before, f.read(t, "agents/assistant/AGENT.md"))
}

// TestSetAgentModelLeavesFormattingAlone pins the reason the rewrite happens on
// the text: re-encoding the YAML document drops the blank lines that separate
// sections, so a one-word change would arrive as a reformatted file.
func TestSetAgentModelLeavesFormattingAlone(t *testing.T) {
	f := newFixture(t)
	before := f.read(t, "agents/assistant/AGENT.md")
	writer := NewWriter(f.store)

	_, err := writer.SetAgentModel(context.Background(), SetAgentModelRequest{Agent: "assistant", Model: "claude-sonnet-5"})
	require.NoError(t, err)
	after := f.read(t, "agents/assistant/AGENT.md")

	beforeLines := strings.Split(before, "\n")
	afterLines := strings.Split(after, "\n")
	require.Equal(t, len(beforeLines), len(afterLines), "no line may be added or removed")

	changed := []int{}
	for i := range beforeLines {
		if beforeLines[i] != afterLines[i] {
			changed = append(changed, i)
		}
	}
	require.Len(t, changed, 1, "only the model line changes")
	require.Equal(t, "  model: claude-sonnet-5", afterLines[changed[0]])
}

// Effort is what the reader picks instead of a bare model name: the same model
// answers differently at low and high, and the file has to carry the choice.
func TestSetAgentModelWritesReasoningEffort(t *testing.T) {
	f := newFixture(t)
	writer := NewWriter(f.store)

	_, err := writer.SetAgentModel(context.Background(), SetAgentModelRequest{
		Agent: "assistant", Model: "claude-sonnet-5", Effort: "high",
	})
	require.NoError(t, err)

	file := f.read(t, "agents/assistant/AGENT.md")
	require.Contains(t, file, "model: claude-sonnet-5")
	require.Contains(t, file, "reasoning:")
	require.Contains(t, file, "effort: high")
	require.Equal(t, "high", f.store.Snapshot().Agents["assistant"].Model.Reasoning.Effort,
		"the change must be live, not just on disk")
}

func TestSetAgentModelReplacesExistingEffort(t *testing.T) {
	f := newFixture(t)
	writer := NewWriter(f.store)

	_, err := writer.SetAgentModel(context.Background(), SetAgentModelRequest{
		Agent: "assistant", Model: "claude-sonnet-5", Effort: "low",
	})
	require.NoError(t, err)
	_, err = writer.SetAgentModel(context.Background(), SetAgentModelRequest{
		Agent: "assistant", Model: "claude-sonnet-5", Effort: "medium",
	})
	require.NoError(t, err)

	file := f.read(t, "agents/assistant/AGENT.md")
	require.Equal(t, 1, strings.Count(file, "effort:"), "one effort line, not two: %s", file)
	require.Contains(t, file, "effort: medium")
}

func TestSetAgentModelOffRemovesEffort(t *testing.T) {
	f := newFixture(t)
	writer := NewWriter(f.store)

	_, err := writer.SetAgentModel(context.Background(), SetAgentModelRequest{
		Agent: "assistant", Model: "claude-sonnet-5", Effort: "high",
	})
	require.NoError(t, err)
	_, err = writer.SetAgentModel(context.Background(), SetAgentModelRequest{
		Agent: "assistant", Model: "claude-sonnet-5", Effort: "off",
	})
	require.NoError(t, err)

	file := f.read(t, "agents/assistant/AGENT.md")
	require.NotContains(t, file, "effort:")
	require.NotContains(t, file, "reasoning:")
	require.Nil(t, f.store.Snapshot().Agents["assistant"].Model.Reasoning)
}

// An empty effort means "leave the file alone": switching a model must not
// change how hard the agent thinks.
func TestSetAgentModelWithoutEffortKeepsTheFile(t *testing.T) {
	f := newFixture(t)
	writer := NewWriter(f.store)

	_, err := writer.SetAgentModel(context.Background(), SetAgentModelRequest{
		Agent: "assistant", Model: "claude-sonnet-5", Effort: "high",
	})
	require.NoError(t, err)
	_, err = writer.SetAgentModel(context.Background(), SetAgentModelRequest{
		Agent: "assistant", Model: "gpt-5", Effort: "",
	})
	require.NoError(t, err)

	require.Contains(t, f.read(t, "agents/assistant/AGENT.md"), "effort: high")
}
