package view

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runCmd executes a command returned by Update. A bubbletea model only records
// the command; the runner is reached when the runtime invokes it, so a test that
// skips this step would assert on a turn that never started.
func runCmd(t *testing.T, cmd tea.Cmd) {
	t.Helper()
	if cmd == nil {
		return
	}
	if batch, ok := cmd().(tea.BatchMsg); ok {
		for _, inner := range batch {
			runCmd(t, inner)
		}
	}
}

// A leading "@name" aims the turn at that Team and is stripped before the model
// reads it: addressing is not content.
func TestSubmitRoutesToNamedTeam(t *testing.T) {
	runner := &mockFlowRunner{result: &FlowResult{}}
	model := NewTUIModel("flow", "gpt-4", 1, 2, runner)
	model.SetTeams([]string{"default", "review"})
	model.Update(tea.WindowSizeMsg{Width: 80, Height: 40})

	model.textarea.SetValue("@review why did it stop")
	updated, cmd := model.Update(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(*TUIModel)
	runCmd(t, cmd)

	assert.Equal(t, "review", runner.lastTarget)
	assert.Equal(t, "why did it stop", runner.lastInput,
		"the target prefix must not reach the prompt text")
	require.NotEmpty(t, model.GetMessages())
	assert.Equal(t, "@review why did it stop", model.GetMessages()[0].Content,
		"the transcript keeps what the person typed, target included")
}

// An unknown name is refused before a turn starts, and the answer names what
// does exist: silently treating it as prose leaves the user believing they asked
// a Team.
func TestSubmitRejectsUnknownTeam(t *testing.T) {
	runner := &mockFlowRunner{result: &FlowResult{}}
	model := NewTUIModel("flow", "gpt-4", 1, 2, runner)
	model.SetTeams([]string{"default", "review"})
	model.Update(tea.WindowSizeMsg{Width: 80, Height: 40})

	model.textarea.SetValue("@nope look at this")
	updated, cmd := model.Update(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(*TUIModel)
	runCmd(t, cmd)

	assert.Empty(t, runner.lastTarget, "no Team may run for a name that does not exist")
	require.NotEmpty(t, model.GetMessages())
	message := model.GetMessages()[0].Content
	assert.True(t, strings.Contains(message, "nope"), "the message must name the typo: %q", message)
	assert.True(t, strings.Contains(message, "review"), "the message must list the usable names: %q", message)
}

// A message with no prefix keeps the historical path: the runner's Run, with the
// text untouched.
func TestSubmitWithoutTargetUsesPlainRun(t *testing.T) {
	runner := &mockFlowRunner{result: &FlowResult{}}
	model := NewTUIModel("flow", "gpt-4", 1, 2, runner)
	model.SetTeams([]string{"default", "review"})
	model.Update(tea.WindowSizeMsg{Width: 80, Height: 40})

	model.textarea.SetValue("just a question")
	updated, cmd := model.Update(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(*TUIModel)
	runCmd(t, cmd)

	assert.Empty(t, runner.lastTarget)
	assert.Equal(t, "just a question", runner.lastInput)
	require.NotEmpty(t, model.GetMessages())
	assert.Equal(t, "just a question", model.GetMessages()[0].Content)
}

// "@" in the middle of a sentence is an address or a decorator, not a target.
func TestSubmitLeavesInlineAtSignAlone(t *testing.T) {
	runner := &mockFlowRunner{result: &FlowResult{}}
	model := NewTUIModel("flow", "gpt-4", 1, 1, runner)
	model.SetTeams([]string{"default"})
	model.Update(tea.WindowSizeMsg{Width: 80, Height: 40})

	model.textarea.SetValue("mail me at foo@example.com")
	updated, cmd := model.Update(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(*TUIModel)
	runCmd(t, cmd)

	assert.Empty(t, runner.lastTarget)
	assert.Equal(t, "mail me at foo@example.com", runner.lastInput)
	require.NotEmpty(t, model.GetMessages())
	assert.Equal(t, "mail me at foo@example.com", model.GetMessages()[0].Content)
}

// /teams lists what @ can address, so a name does not have to be guessed.
func TestTeamsCommandListsAddressableTeams(t *testing.T) {
	model := NewTUIModel("flow", "gpt-4", 1, 2, &mockFlowRunner{})
	model.SetTeams([]string{"default", "review"})

	result := model.handleCommand("/teams")

	assert.Contains(t, result.message, "default")
	assert.Contains(t, result.message, "review")
}

// Typing "@" offers the names that exist, and Tab completes the first match:
// the list is the Flow's, so it doubles as the answer to "what can I address".
func TestTargetCompletionOffersAndCompletes(t *testing.T) {
	model := NewTUIModel("flow", "gpt-4", 1, 2, &mockFlowRunner{})
	model.SetTeams([]string{"default", "review"})
	model.Update(tea.WindowSizeMsg{Width: 80, Height: 40})

	model.textarea.SetValue("@re")
	prefix, candidates := model.targetCandidates()
	assert.Equal(t, "re", prefix)
	assert.Equal(t, []string{"review"}, candidates)

	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyTab})
	model = updated.(*TUIModel)
	assert.Equal(t, "@review ", model.textarea.Value())
}

// Once there is a space the person is writing the message; a hint there would
// stay on screen for the whole sentence.
func TestTargetCompletionStopsAfterTheName(t *testing.T) {
	model := NewTUIModel("flow", "gpt-4", 1, 2, &mockFlowRunner{})
	model.SetTeams([]string{"default", "review"})

	model.textarea.SetValue("@review why did it stop")
	prefix, candidates := model.targetCandidates()

	assert.Empty(t, prefix)
	assert.Empty(t, candidates)
}
