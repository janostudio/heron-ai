package view

import (
	"context"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

type mockStreamingRunner struct {
	result       *FlowResult
	err          error
	lastInput    string
	lastTarget   string
	cancelCalls  int
	approveCalls []approveRequest
}

func (m *mockStreamingRunner) Run(ctx context.Context, input string) (*FlowResult, error) {
	m.lastInput = input
	return m.result, m.err
}

func (m *mockStreamingRunner) RunTarget(ctx context.Context, target, input string) (*FlowResult, error) {
	m.lastTarget = target
	return m.Run(ctx, input)
}

func (m *mockStreamingRunner) RunStream(ctx context.Context, in RunInput, emit func(StreamEvent)) (*FlowResult, error) {
	m.lastTarget, m.lastInput = in.Target, in.Text
	return m.result, m.err
}

func (m *mockStreamingRunner) Follow(ctx context.Context, afterSeq int64, emit func(StreamEvent)) (*FlowResult, error) {
	return &FlowResult{}, nil
}

func (m *mockStreamingRunner) Approve(ctx context.Context, approvalID string, approved bool, emit func(StreamEvent)) (*FlowResult, error) {
	m.approveCalls = append(m.approveCalls, approveRequest{approvalID: approvalID, approved: approved})
	return m.result, m.err
}

func (m *mockStreamingRunner) Cancel(ctx context.Context) error {
	m.cancelCalls++
	return nil
}

func newStreamTestModel(runner FlowRunner) *TUIModel {
	model := NewTUIModel("test", "gpt-4", 1, 1, runner)
	model.ready = true
	model.width = 100
	model.height = 30
	model.roundNum = 1
	model.streaming = true
	model.streamCh = make(chan StreamEvent, 8)
	model.openMsgs = map[string]int{}
	model.callIdentity = map[string]streamCallIdentity{}
	model.openOps = map[string]streamOpRef{}
	model.deliveredIDs = map[string]bool{}
	return model
}

func (m *TUIModel) testFeed(ev StreamEvent) {
	m.Update(streamEventMsg{ev: ev})
}

func TestStreamEvent_AssistantToolAndResultRender(t *testing.T) {
	model := newStreamTestModel(&mockFlowRunner{})

	model.testFeed(StreamEvent{Type: StreamEventCallStarted, CallID: "call_1", TeamID: "dev", AgentID: "coder"})
	model.testFeed(StreamEvent{Type: StreamEventAssistant, CallID: "call_1", Text: "checking the build"})
	model.testFeed(StreamEvent{Type: StreamEventToolUse, CallID: "call_1", ToolCallID: "t1", ToolName: "Bash", ToolInput: `{"command":"go test"}`})
	model.testFeed(StreamEvent{Type: StreamEventToolResult, CallID: "call_1", ToolCallID: "t1", ToolFailed: true, HasExit: true, ExitCode: 2})

	require.NotEmpty(t, model.messages)
	last := model.messages[len(model.messages)-1]
	assert.Equal(t, RoleAgent, last.Role)
	assert.Equal(t, "checking the build", last.Content)
	assert.Equal(t, "dev", last.TeamName)
	assert.Equal(t, "coder", last.AgentName)
	require.Len(t, last.Ops, 1)
	assert.Equal(t, "Bash", last.Ops[0].Kind)
	assert.True(t, last.Ops[0].Failed)
	assert.Equal(t, 2, last.Ops[0].ExitCode)
}

func TestStreamStatus_IntermediateAndDeliveries(t *testing.T) {
	model := newStreamTestModel(&mockFlowRunner{})

	model.testFeed(StreamEvent{Type: StreamEventStatus, Intermediate: true})
	require.NotEmpty(t, model.messages)
	assert.Equal(t, RoleSystem, model.messages[len(model.messages)-1].Role)
	assert.Contains(t, model.messages[len(model.messages)-1].Content, "continues in the background")
	assert.True(t, model.following)

	model.testFeed(StreamEvent{
		Type:  StreamEventStatus,
		Reply: "all done",
		Deliveries: []StreamDelivery{
			{TeamID: "dev", MessageID: "m1", Text: "fixed the bug"},
		},
	})
	var contents []string
	for _, message := range model.messages {
		contents = append(contents, message.Content)
	}
	assert.Contains(t, contents, "all done")
	assert.Contains(t, contents, "fixed the bug")

	// The same delivery repeated must not render twice.
	model.testFeed(StreamEvent{
		Type:       StreamEventStatus,
		Deliveries: []StreamDelivery{{TeamID: "dev", MessageID: "m1", Text: "fixed the bug"}},
	})
	count := 0
	for _, message := range model.messages {
		if message.Content == "fixed the bug" {
			count++
		}
	}
	assert.Equal(t, 1, count)
}

func TestStreamStatus_ReplyAlreadyStreamedIsNotRepeated(t *testing.T) {
	model := newStreamTestModel(&mockFlowRunner{})

	model.testFeed(StreamEvent{Type: StreamEventAssistant, CallID: "call_1", TeamID: "dev", AgentID: "coder", Text: "the answer"})
	model.testFeed(StreamEvent{Type: StreamEventStatus, Reply: "the answer"})

	count := 0
	for _, message := range model.messages {
		if message.Content == "the answer" {
			count++
		}
	}
	assert.Equal(t, 1, count, "the final reply is the last hop's own text; it must not be printed twice")
}

func TestStreamResult_DoesNotRepeatTeamsWhenEventsArrived(t *testing.T) {
	model := newStreamTestModel(&mockFlowRunner{})
	model.testFeed(StreamEvent{Type: StreamEventAssistant, CallID: "call_1", TeamID: "dev", AgentID: "coder", Text: "streamed reply"})
	model.streamSaw = true

	model.Update(flowResultMsg{result: &FlowResult{
		SessionID: "fs_test_session",
		Teams:     []TeamOutput{{TeamID: "dev", Reply: "legacy reply"}},
		Usage:     types.TokenUsage{TotalTokens: 5},
	}})
	model.Update(streamClosedMsg{})

	for _, message := range model.messages {
		assert.NotEqual(t, "legacy reply", message.Content)
	}
	assert.False(t, model.streaming)
	assert.False(t, model.running)
}

func TestStreamResult_RespectsFrameOrder(t *testing.T) {
	model := newStreamTestModel(&mockFlowRunner{})
	model.running = true
	model.testFeed(StreamEvent{Type: StreamEventAssistant, CallID: "c1", TeamID: "dev", AgentID: "coder", Text: "step"})

	model.Update(flowResultMsg{result: &FlowResult{SessionID: "fs_test_session"}})
	assert.True(t, model.running, "the result must not end the run while frames are still queued")

	model.Update(streamEventMsg{ev: StreamEvent{Type: StreamEventStatus, Reply: "final answer"}})
	model.Update(streamClosedMsg{})

	var contents []string
	for _, message := range model.messages {
		contents = append(contents, message.Content)
	}
	assert.Contains(t, contents, "final answer")
	assert.False(t, model.running)
}

func TestStreamClosed_BeforeResult(t *testing.T) {
	model := newStreamTestModel(&mockFlowRunner{})
	model.running = true
	model.Update(streamClosedMsg{})
	assert.True(t, model.running)

	model.Update(flowResultMsg{result: &FlowResult{SessionID: "fs_test_session"}})
	assert.False(t, model.running)
}

func TestStreamResult_FallsBackToTeamsWithoutEvents(t *testing.T) {
	model := newStreamTestModel(&mockFlowRunner{})
	model.streaming = false
	model.streamSaw = false

	model.Update(flowResultMsg{result: &FlowResult{
		SessionID: "fs_test_session",
		Teams:     []TeamOutput{{TeamID: "dev", Reply: "legacy reply"}},
	}})

	var contents []string
	for _, message := range model.messages {
		contents = append(contents, message.Content)
	}
	assert.Contains(t, contents, "legacy reply")
}

func TestCtrlC_CancelsWhileRunning(t *testing.T) {
	runner := &mockStreamingRunner{}
	model := newStreamTestModel(runner)
	model.running = true

	updated, cmd := model.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	model = updated.(*TUIModel)
	assert.False(t, model.quitting, "Ctrl+C must cancel the running turn instead of exiting")
	assert.NotNil(t, cmd)
	cmd()
	assert.Equal(t, 1, runner.cancelCalls)
}

func TestCtrlC_ExitsWhenIdle(t *testing.T) {
	runner := &mockStreamingRunner{}
	model := newStreamTestModel(runner)

	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	model = updated.(*TUIModel)
	assert.True(t, model.quitting)
	assert.Equal(t, 0, runner.cancelCalls)
}

func TestSlashApprove_StartsApprovalStream(t *testing.T) {
	runner := &mockStreamingRunner{}
	model := newStreamTestModel(runner)
	model.pendingApprovals = []types.AgentPendingApproval{{RequestID: "ap-1", ToolName: "REPL"}}

	result := model.handleCommand("/approve")
	require.NotNil(t, result.approve)
	assert.Equal(t, "ap-1", result.approve.approvalID)
	assert.True(t, result.approve.approved)

	cmd, ok := model.startApprovalStream(result)
	require.True(t, ok)
	assert.NotNil(t, cmd)
	assert.True(t, model.streaming)
	assert.True(t, model.running)
	assert.Len(t, model.pendingApprovals, 1, "the pending approval stays until the resumed turn reports back")

	model.Update(flowResultMsg{result: &FlowResult{SessionID: "fs_test_session"}})
	assert.Len(t, model.pendingApprovals, 1, "the result alone does not finish the streamed run")
	model.Update(streamClosedMsg{})
	assert.Empty(t, model.pendingApprovals)
}

func TestSlashApprove_DenyWithExplicitID(t *testing.T) {
	runner := &mockStreamingRunner{}
	model := newStreamTestModel(runner)
	model.pendingApprovals = []types.AgentPendingApproval{{RequestID: "ap-1"}}

	result := model.handleCommand("/deny ap-2")
	require.NotNil(t, result.approve)
	assert.Equal(t, "ap-2", result.approve.approvalID)
	assert.False(t, result.approve.approved)
}

func TestSlashApprove_NoPendingApproval(t *testing.T) {
	runner := &mockStreamingRunner{}
	model := newStreamTestModel(runner)
	model.pendingApprovals = nil

	result := model.handleCommand("/approve")
	assert.Nil(t, result.approve)
	assert.Equal(t, "No pending approval.", result.message)
}

func TestSlashApprove_NonStreamingRunnerPointsAtCLI(t *testing.T) {
	model := NewTUIModel("test", "gpt-4", 1, 1, &mockFlowRunner{})
	model.sessionID = "fs_test_session"
	model.pendingApprovals = []types.AgentPendingApproval{{RequestID: "ap-1"}}

	result := model.handleCommand("/approve")
	assert.Nil(t, result.approve)
	assert.Contains(t, result.message, "--approve")
	assert.Contains(t, result.message, "fs_test_session")
}

func TestSlashMouse_TogglesCapture(t *testing.T) {
	model := NewTUIModel("test", "gpt-4", 1, 1, &mockFlowRunner{})
	assert.False(t, model.mouseCaptured, "the TUI starts with mouse capture off so drag selects text")

	on := model.handleCommand("/mouse")
	assert.True(t, model.mouseCaptured)
	assert.NotNil(t, on.cmd)
	assert.NotNil(t, on.cmd())
	assert.Contains(t, on.message, "Mouse capture on")

	off := model.handleCommand("/mouse")
	assert.False(t, model.mouseCaptured)
	assert.NotNil(t, off.cmd)
	assert.NotNil(t, off.cmd())
	assert.Contains(t, off.message, "drag to select text")
}

func TestSlashMouse_EnterReturnsProgramCommand(t *testing.T) {
	model := NewTUIModel("test", "gpt-4", 1, 1, &mockFlowRunner{})
	model.ready = true
	model.width = 100
	model.height = 30

	model.textarea.SetValue("/mouse")
	updated, cmd := model.Update(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(*TUIModel)
	require.NotNil(t, cmd)
	assert.True(t, model.mouseCaptured)
}

func TestEnter_StartsStreamingRun(t *testing.T) {
	runner := &mockStreamingRunner{result: &FlowResult{SessionID: "fs_test_session"}}
	model := newStreamTestModel(runner)
	model.streaming = false
	model.streamCh = nil

	model.textarea.SetValue("hello")
	updated, cmd := model.Update(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(*TUIModel)
	require.NotNil(t, cmd)
	assert.True(t, model.running)
	assert.True(t, model.streaming)
	assert.NotNil(t, model.streamCh)
}

func TestView_ShowsCancelHintWhileRunning(t *testing.T) {
	model := newStreamTestModel(&mockFlowRunner{})
	model.width = 200
	model.running = true
	flat := strings.Join(strings.Fields(model.View()), " ")
	assert.Contains(t, flat, "Ctrl+C: cancel")
}

func TestStreamEvent_ZeroValueIsNoOp(t *testing.T) {
	model := newStreamTestModel(&mockFlowRunner{})
	model.testFeed(StreamEvent{})
	assert.False(t, model.following)
}
