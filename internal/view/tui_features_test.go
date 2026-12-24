package view

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

type mockController struct {
	mockStreamingRunner
	submitResult  *FlowResult
	submitted     []RunInput
	sessions      []SessionSummary
	opened        []string
	history       map[string][]HistoryTurn
	recallDraft   string
	recoverText   string
	taskItems     []TaskItem
	closedKeys    []string
	treeText      string
	traceText     string
	modelNames    []string
	defaultModel  string
	switchedModel string
	configText    string
	crons         []CronItem
	cronToggles   []string
	knowledgeText string
}

func (m *mockController) Submit(ctx context.Context, in RunInput) (*FlowResult, error) {
	m.submitted = append(m.submitted, in)
	return m.submitResult, nil
}

func (m *mockController) ListSessions() ([]SessionSummary, error) { return m.sessions, nil }

func (m *mockController) OpenSession(id string) ([]HistoryTurn, error) {
	m.opened = append(m.opened, id)
	return m.history[id], nil
}

func (m *mockController) Recall(ctx context.Context, turnID string) (string, error) {
	return m.recallDraft, nil
}

func (m *mockController) Recover(ctx context.Context) (string, error) { return m.recoverText, nil }

func (m *mockController) Tasks(ctx context.Context) ([]TaskItem, error) { return m.taskItems, nil }

func (m *mockController) CloseTask(ctx context.Context, taskKey string) error {
	m.closedKeys = append(m.closedKeys, taskKey)
	return nil
}

func (m *mockController) Tree(ctx context.Context) (string, error)  { return m.treeText, nil }
func (m *mockController) Trace(ctx context.Context) (string, error) { return m.traceText, nil }

func (m *mockController) Models() (string, []string) { return m.defaultModel, m.modelNames }

func (m *mockController) SwitchModel(ctx context.Context, name string) error {
	m.switchedModel = name
	return nil
}

func (m *mockController) ConfigSummary() string { return m.configText }

func (m *mockController) CronList() ([]CronItem, error) { return m.crons, nil }

func (m *mockController) SetCronEnabled(ctx context.Context, id string, enabled bool) error {
	state := "off"
	if enabled {
		state = "on"
	}
	m.cronToggles = append(m.cronToggles, id+":"+state)
	return nil
}

func (m *mockController) KnowledgeSummary(ctx context.Context) (string, error) {
	return m.knowledgeText, nil
}

func execCmd(cmd tea.Cmd) tea.Msg {
	if cmd == nil {
		return nil
	}
	return cmd()
}

func TestPendingInputCardRendered(t *testing.T) {
	model := newStreamTestModel(&mockFlowRunner{})
	model.streaming = false
	model.Update(flowResultMsg{result: &FlowResult{
		SessionID: "fs_test_session",
		PendingInput: &types.AgentPendingInput{
			Header:      "Deploy target",
			Question:    "Which environment?",
			Options:     []string{"staging", "prod"},
			MultiSelect: false,
		},
	}})

	var rendered strings.Builder
	for _, message := range model.messages {
		rendered.WriteString(message.Content + "\n")
	}
	assert.Contains(t, rendered.String(), "Which environment?")
	assert.Contains(t, rendered.String(), "staging")
	assert.Contains(t, rendered.String(), "Reply with your answer as a normal message.")
}

func TestPendingToolTasksNotice(t *testing.T) {
	model := newStreamTestModel(&mockFlowRunner{})
	model.streaming = false
	model.Update(flowResultMsg{result: &FlowResult{
		SessionID:        "fs_test_session",
		PendingToolTasks: []types.PendingToolTask{{TaskID: "task-1", CallID: "call-1"}},
	}})

	var rendered strings.Builder
	for _, message := range model.messages {
		rendered.WriteString(message.Content + "\n")
	}
	assert.Contains(t, rendered.String(), "Waiting for tool tasks: task-1")
	assert.Contains(t, rendered.String(), "/tasks")
}

func TestSubmitWhileRunning_QueuesAndFollows(t *testing.T) {
	controller := &mockController{submitResult: &FlowResult{SessionID: "fs_test_session", Queued: true}}
	model := newStreamTestModel(controller)
	model.running = true

	model.textarea.SetValue("another thing")
	updated, cmd := model.Update(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(*TUIModel)
	require.NotNil(t, cmd)
	msg := execCmd(cmd)
	require.IsType(t, submitResultMsg{}, msg)

	model.Update(msg)
	require.Len(t, controller.submitted, 1)
	assert.Equal(t, "another thing", controller.submitted[0].Text)
	assert.True(t, model.queuedWork)

	var rendered strings.Builder
	for _, message := range model.messages {
		rendered.WriteString(message.Content + "\n")
	}
	assert.Contains(t, rendered.String(), "Queued for the next turn.")
}

func TestSubmitWhileRunning_Steered(t *testing.T) {
	controller := &mockController{submitResult: &FlowResult{SessionID: "fs_test_session", Steered: true}}
	model := newStreamTestModel(controller)
	model.running = true

	model.Update(submitResultMsg{result: &FlowResult{Steered: true}})
	var rendered strings.Builder
	for _, message := range model.messages {
		rendered.WriteString(message.Content + "\n")
	}
	assert.Contains(t, rendered.String(), "merged into the running turn")
	assert.False(t, model.queuedWork)
}

func TestEnterWhileRunning_IgnoredWithoutController(t *testing.T) {
	model := newStreamTestModel(&mockFlowRunner{})
	model.running = true
	model.textarea.SetValue("ignored")
	_, cmd := model.Update(tea.KeyMsg{Type: tea.KeyEnter})
	assert.Nil(t, cmd)
}

func TestSessionsListAndSwitch(t *testing.T) {
	controller := &mockController{
		sessions: []SessionSummary{{ID: "fs_test_session", Title: "Fix build", State: "idle", Turns: 2}},
		history: map[string][]HistoryTurn{
			"fs_test_session": {{Input: "hello", Messages: []HistoryMessage{{TeamID: "dev", Reply: "world"}}}},
		},
	}
	model := newStreamTestModel(controller)
	model.ready = true
	model.width = 100
	model.height = 30

	listResult := model.handleCommand("/sessions")
	require.NotNil(t, listResult.cmd)
	model.Update(execCmd(listResult.cmd))
	var rendered strings.Builder
	for _, message := range model.messages {
		rendered.WriteString(message.Content + "\n")
	}
	assert.Contains(t, rendered.String(), "Fix build")
	assert.Contains(t, rendered.String(), "use /switch")

	switchResult := model.handleCommand("/switch 1")
	require.NotNil(t, switchResult.cmd)
	model.Update(execCmd(switchResult.cmd))
	assert.Equal(t, "fs_test_session", model.sessionID)
	assert.Equal(t, "Fix build", model.title)
	rendered.Reset()
	for _, message := range model.messages {
		rendered.WriteString(message.Content + "\n")
	}
	assert.Contains(t, rendered.String(), "hello")
	assert.Contains(t, rendered.String(), "world")
}

func TestNewSessionClearsState(t *testing.T) {
	controller := &mockController{}
	model := newStreamTestModel(controller)
	model.sessionID = "fs_test_session"
	model.ready = true
	model.width = 100
	model.height = 30

	result := model.handleCommand("/new")
	require.NotNil(t, result.cmd)
	model.Update(execCmd(result.cmd))
	assert.Equal(t, "", model.sessionID)
	assert.Equal(t, 0, model.roundNum)
}

func TestRecallRestoresDraftAndRefreshes(t *testing.T) {
	controller := &mockController{
		recallDraft: "the recalled text",
		history:     map[string][]HistoryTurn{"fs_test_session": {{Input: "older turn"}}},
	}
	model := newStreamTestModel(controller)
	model.sessionID = "fs_test_session"
	model.lastTurnID = "ft_test_turn"
	model.ready = true
	model.width = 100
	model.height = 30

	result := model.handleCommand("/recall")
	require.NotNil(t, result.cmd)
	model.Update(execCmd(result.cmd))
	assert.Equal(t, "the recalled text", model.textarea.Value())
	var rendered strings.Builder
	for _, message := range model.messages {
		rendered.WriteString(message.Content + "\n")
	}
	assert.Contains(t, rendered.String(), "Recalled the latest turn")
}

func TestTasksListAndClose(t *testing.T) {
	controller := &mockController{
		taskItems: []TaskItem{{ID: "t1", TaskKey: "fix-a", TeamID: "dev", Status: "running", DispatchCount: 2}},
	}
	model := newStreamTestModel(controller)
	model.ready = true
	model.width = 100
	model.height = 30

	result := model.handleCommand("/tasks")
	require.NotNil(t, result.cmd)
	model.Update(execCmd(result.cmd))
	var rendered strings.Builder
	for _, message := range model.messages {
		rendered.WriteString(message.Content + "\n")
	}
	assert.Contains(t, rendered.String(), "fix-a")
	assert.Contains(t, rendered.String(), "running")

	closeResult := model.handleCommand("/tasks close fix-a")
	require.NotNil(t, closeResult.cmd)
	model.Update(execCmd(closeResult.cmd))
	assert.Equal(t, []string{"fix-a"}, controller.closedKeys)
}

func TestTreeAndTraceCommands(t *testing.T) {
	controller := &mockController{treeText: "turn ft\n  team dev", traceText: "turn ft 10:00 -> 10:05"}
	model := newStreamTestModel(controller)
	model.ready = true
	model.width = 100
	model.height = 30

	for _, command := range []string{"/tree", "/trace"} {
		result := model.handleCommand(command)
		require.NotNil(t, result.cmd)
		model.Update(execCmd(result.cmd))
	}
	var rendered strings.Builder
	for _, message := range model.messages {
		rendered.WriteString(message.Content + "\n")
	}
	assert.Contains(t, rendered.String(), "team dev")
	assert.Contains(t, rendered.String(), "10:00 -> 10:05")
}

func TestFoldHidesProcessOnlyMessages(t *testing.T) {
	model := newStreamTestModel(&mockFlowRunner{})
	model.ready = true
	model.width = 100
	model.height = 30
	model.messages = []DisplayMessage{
		{Role: RoleAgent, TeamName: "dev", Content: "", Ops: []OpOutput{{Kind: "Bash", Subject: "go test"}}},
		{Role: RoleAgent, TeamName: "dev", Content: "done", Ops: []OpOutput{{Kind: "Bash", Subject: "go build"}}},
	}
	model.renderMessages()
	expanded := model.viewport.View()
	assert.Contains(t, expanded, "go test")

	model.handleCommand("/fold")
	folded := model.viewport.View()
	assert.NotContains(t, folded, "go test")
	assert.NotContains(t, folded, "go build")
	assert.Contains(t, folded, "done")

	model.handleCommand("/fold")
	assert.Contains(t, model.viewport.View(), "go test")
}

func TestFindJumpsAndReportsMatch(t *testing.T) {
	model := newStreamTestModel(&mockFlowRunner{})
	model.ready = true
	model.width = 100
	model.height = 30
	model.messages = []DisplayMessage{
		{Role: RoleUser, Content: "first question about widgets"},
		{Role: RoleAssistant, Content: "answer one"},
		{Role: RoleUser, Content: "second question about widgets"},
	}
	model.renderMessages()

	model.handleCommand("/find widgets")
	var rendered strings.Builder
	for _, message := range model.messages {
		rendered.WriteString(message.Content + "\n")
	}
	assert.Contains(t, rendered.String(), "Match at message")
	assert.Greater(t, model.findCursor, 0)

	model.handleCommand("/answers")
	rendered.Reset()
	for _, message := range model.messages {
		rendered.WriteString(message.Content + "\n")
	}
	assert.Contains(t, rendered.String(), "answer one")
}

func TestOpenPreviewsFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sample.txt")
	require.NoError(t, os.WriteFile(path, []byte("line one\nline two\n"), 0o644))

	model := newStreamTestModel(&mockFlowRunner{})
	result := model.handleCommand("/open " + path)
	assert.Contains(t, result.message, "line one")
	assert.Contains(t, result.message, "sample.txt")
}

func TestAttachGoesWithNextMessage(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "notes.md")
	require.NoError(t, os.WriteFile(path, []byte("note"), 0o644))

	controller := &mockController{submitResult: &FlowResult{SessionID: "fs_test_session"}}
	model := newStreamTestModel(controller)
	model.ready = true
	model.width = 100
	model.height = 30

	result := model.handleCommand("/attach " + path)
	assert.Contains(t, result.message, "Attached")
	require.Len(t, model.attachPaths, 1)

	model.textarea.SetValue("see attached")
	_, cmd := model.Update(tea.KeyMsg{Type: tea.KeyEnter})
	require.NotNil(t, cmd)
	// Execute only the run command is not deterministic in a batch; drive the
	// stream state directly instead: the input carries the attachment.
	assert.Nil(t, model.attachPaths)

	model2 := newStreamTestModel(controller)
	model2.attachPaths = []string{path}
	execCmd(model2.submitWhileRunning("see attached"))
	require.Len(t, controller.submitted, 1)
	assert.Equal(t, []string{path}, controller.submitted[0].Attach)
}

func TestModelCommandShowsAndSwitches(t *testing.T) {
	controller := &mockController{defaultModel: "model-a", modelNames: []string{"model-a", "model-b"}}
	model := newStreamTestModel(controller)
	model.ready = true
	model.width = 100
	model.height = 30

	show := model.handleCommand("/model")
	assert.Contains(t, show.message, "model-a")
	assert.Contains(t, show.message, "model-b")

	bad := model.handleCommand("/model nope")
	assert.Contains(t, bad.message, "not registered")

	switchCmd := model.handleCommand("/model model-b")
	require.NotNil(t, switchCmd.cmd)
	model.Update(execCmd(switchCmd.cmd))
	assert.Equal(t, "model-b", controller.switchedModel)
	var rendered strings.Builder
	for _, message := range model.messages {
		rendered.WriteString(message.Content + "\n")
	}
	assert.Contains(t, rendered.String(), "Default model set to model-b")
}

func TestConfigCronKnowledgeCommands(t *testing.T) {
	controller := &mockController{
		configText:    "Flow: test",
		crons:         []CronItem{{ID: "c1", Expr: "0 9 * * *", Prompt: "daily", Enabled: true}},
		knowledgeText: "Knowledge entries: 3 active",
	}
	model := newStreamTestModel(controller)
	model.ready = true
	model.width = 100
	model.height = 30

	assert.Equal(t, "Flow: test", model.handleCommand("/config").message)

	list := model.handleCommand("/cron")
	require.NotNil(t, list.cmd)
	model.Update(execCmd(list.cmd))
	toggle := model.handleCommand("/cron off c1")
	require.NotNil(t, toggle.cmd)
	model.Update(execCmd(toggle.cmd))
	assert.Equal(t, []string{"c1:off"}, controller.cronToggles)

	know := model.handleCommand("/knowledge")
	require.NotNil(t, know.cmd)
	model.Update(execCmd(know.cmd))

	var rendered strings.Builder
	for _, message := range model.messages {
		rendered.WriteString(message.Content + "\n")
	}
	assert.Contains(t, rendered.String(), "0 9 * * *")
	assert.Contains(t, rendered.String(), "Knowledge entries: 3 active")
}

func TestDraftPersistsAcrossModels(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HERON_TUI_DRAFT_FILE", filepath.Join(dir, "drafts.json"))

	model := newStreamTestModel(&mockFlowRunner{})
	model.sessionID = "fs_test_session"
	model.textarea.SetValue("half-typed draft")
	model.saveDraft()

	restored := newStreamTestModel(&mockFlowRunner{})
	restored.sessionID = "fs_test_session"
	restored.restoreDraft()
	assert.Equal(t, "half-typed draft", restored.textarea.Value())
}

func TestTargetTokenParsing(t *testing.T) {
	cases := []struct {
		input   string
		name    string
		taskKey string
		newInst bool
		wantOK  bool
	}{
		{input: "@review why", name: "review", wantOK: true},
		{input: "@coder#fix-1 go", name: "coder", taskKey: "fix-1", wantOK: true},
		{input: "@coder! start", name: "coder", newInst: true, wantOK: true},
		{input: "@coder#fix-1! go", name: "coder", taskKey: "fix-1", newInst: true, wantOK: true},
		{input: "@ email address", wantOK: false},
		{input: "plain text", wantOK: false},
	}
	for _, tc := range cases {
		name, taskKey, newInst, _, ok := cutTargetWithTask(tc.input)
		assert.Equal(t, tc.wantOK, ok, tc.input)
		if tc.wantOK {
			assert.Equal(t, tc.name, name, tc.input)
			assert.Equal(t, tc.taskKey, taskKey, tc.input)
			assert.Equal(t, tc.newInst, newInst, tc.input)
		}
	}
}

func TestFollowResultShowsPendingApproval(t *testing.T) {
	model := newStreamTestModel(&mockFlowRunner{})
	model.streaming = false
	model.Update(flowResultMsg{result: &FlowResult{
		SessionID: "fs_test_session",
		PendingApprovals: []types.AgentPendingApproval{{
			RequestID: "ap-1",
			ToolName:  "Bash",
			Reason:    "permissions: bash=ask",
		}},
	}})
	var rendered strings.Builder
	for _, message := range model.messages {
		rendered.WriteString(message.Content + "\n")
	}
	assert.Contains(t, rendered.String(), "Waiting for approval: Bash")
	assert.Contains(t, rendered.String(), "ap-1")
}

func TestQueuedWorkStartsFollowAfterRunEnds(t *testing.T) {
	runner := &mockStreamingRunner{}
	model := newStreamTestModel(runner)
	model.running = true
	model.queuedWork = true

	model.Update(flowResultMsg{result: &FlowResult{SessionID: "fs_test_session"}})
	updated, cmd := model.Update(streamClosedMsg{})
	model = updated.(*TUIModel)
	require.NotNil(t, cmd, "finishing the run must start the follow stream")
	assert.True(t, model.streaming)
	assert.False(t, model.queuedWork)
}

func TestWindowSizeMsg_ZeroSizeDoesNotPanic(t *testing.T) {
	model := NewTUIModel("test", "gpt-4", 1, 1, &mockFlowRunner{})
	require.NotPanics(t, func() {
		model.Update(tea.WindowSizeMsg{Width: 0, Height: 0})
	})
	assert.True(t, model.ready)
}

func TestSlashFilterRanksNameMatchesFirst(t *testing.T) {
	model := NewTUIModel("test", "gpt-4", 1, 1, &mockFlowRunner{})
	model.textarea.SetValue("/config")
	filtered := model.filterCommands()
	require.NotEmpty(t, filtered)
	assert.Equal(t, "/config", filtered[0].Name, "an exact command name must outrank description matches")
}
