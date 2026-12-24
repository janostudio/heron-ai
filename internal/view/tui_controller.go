package view

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// PendingInputFromEvents extracts the AskUserQuestion pause a session is parked
// on from its replayed event list, the same source the web record reads.
func PendingInputFromEvents(events []storage.SessionEvent) *types.AgentPendingInput {
	raw := pendingInput(events)
	if raw == nil {
		return nil
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var out types.AgentPendingInput
	if err := json.Unmarshal(data, &out); err != nil {
		return nil
	}
	return &out
}

// PendingApprovalsFromEvents extracts the approval a session is parked on from
// its replayed event list.
func PendingApprovalsFromEvents(events []storage.SessionEvent) []types.AgentPendingApproval {
	raw := pendingApproval(events)
	if raw == nil {
		return nil
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var approval types.AgentPendingApproval
	if err := json.Unmarshal(data, &approval); err != nil {
		return nil
	}
	if strings.TrimSpace(approval.RequestID) == "" {
		return nil
	}
	return []types.AgentPendingApproval{approval}
}

// RunInput is one user message: the text plus the optional "@target", the
// isolated task key it continues, and the files attached to it.
type RunInput struct {
	Text        string
	Target      string
	TaskKey     string
	NewInstance bool
	Attach      []string
}

// SessionSummary is one row of the session list the TUI switches between.
type SessionSummary struct {
	ID        string
	Title     string
	State     string
	Turns     int
	UpdatedAt time.Time
	Archived  bool
}

// TaskItem is one isolated task instance of the open session.
type TaskItem struct {
	ID            string
	TaskKey       string
	TeamID        string
	Status        string
	Awaiting      string
	Closed        bool
	DispatchCount int
}

// CronItem is one scheduled definition as the TUI lists it.
type CronItem struct {
	ID       string
	Expr     string
	Timezone string
	Prompt   string
	Enabled  bool
}

// SessionController is the optional runner extension behind the session,
// task, history, model and schedule commands. Keeping it separate from
// StreamingRunner lets a runner implement only what it can actually serve.
type SessionController interface {
	Submit(ctx context.Context, in RunInput) (*FlowResult, error)
	ListSessions() ([]SessionSummary, error)
	OpenSession(id string) ([]HistoryTurn, error)
	Recall(ctx context.Context, turnID string) (string, error)
	Recover(ctx context.Context) (string, error)
	Tasks(ctx context.Context) ([]TaskItem, error)
	CloseTask(ctx context.Context, taskKey string) error
	Tree(ctx context.Context) (string, error)
	Trace(ctx context.Context) (string, error)
	Models() (string, []string)
	SwitchModel(ctx context.Context, name string) error
	ConfigSummary() string
	CronList() ([]CronItem, error)
	SetCronEnabled(ctx context.Context, id string, enabled bool) error
	KnowledgeSummary(ctx context.Context) (string, error)
}

type commandTextMsg struct {
	title string
	text  string
	err   error
}
type sessionListMsg struct {
	items []SessionSummary
	err   error
}
type sessionOpenedMsg struct {
	summary SessionSummary
	turns   []HistoryTurn
	err     error
}
type submitResultMsg struct {
	result *FlowResult
	err    error
}
type modelSwitchedMsg struct {
	name string
	err  error
}

func (m *TUIModel) streamingRunner() StreamingRunner {
	runner, _ := m.runner.(StreamingRunner)
	return runner
}

func (m *TUIModel) controller() SessionController {
	controller, _ := m.runner.(SessionController)
	return controller
}

func (m *TUIModel) requireController() (SessionController, string) {
	controller := m.controller()
	if controller == nil {
		return nil, "This runner has no session controller."
	}
	return controller, ""
}

func (m *TUIModel) beginSubmit(in RunInput) tea.Cmd {
	controller := m.controller()
	return func() tea.Msg {
		result, err := controller.Submit(m.ctx, in)
		return submitResultMsg{result: result, err: err}
	}
}

func (m *TUIModel) beginFollow() tea.Cmd {
	runner := m.streamingRunner()
	if runner == nil {
		return nil
	}
	m.queuedWork = false
	return m.beginStream(func(emit func(StreamEvent)) (*FlowResult, error) {
		return runner.Follow(m.ctx, m.lastSeenSeq, emit)
	})
}

// handleSubmitResult reports how a message sent while another turn was running
// was taken. A queued message starts its own turn once the running one ends, so
// the transcript keeps following the session to show its answer.
func (m *TUIModel) handleSubmitResult(msg submitResultMsg) tea.Cmd {
	if msg.err != nil {
		m.addMessage(DisplayMessage{Role: RoleSystem, Content: fmt.Sprintf("Submit failed: %v", msg.err), Timestamp: time.Now()})
		return nil
	}
	if msg.result == nil {
		m.addMessage(DisplayMessage{Role: RoleSystem, Content: "Message accepted.", Timestamp: time.Now()})
		return nil
	}
	switch {
	case msg.result.Steered:
		m.addMessage(DisplayMessage{Role: RoleSystem, Content: "Message merged into the running turn.", Timestamp: time.Now()})
	case msg.result.Queued:
		m.addMessage(DisplayMessage{Role: RoleSystem, Content: "Queued for the next turn.", Timestamp: time.Now()})
		m.queuedWork = true
		if !m.running {
			return m.beginFollow()
		}
	default:
		m.addMessage(DisplayMessage{Role: RoleSystem, Content: "Message accepted.", Timestamp: time.Now()})
	}
	return nil
}

func (m *TUIModel) handleCommandText(msg commandTextMsg) {
	if msg.err != nil {
		m.addMessage(DisplayMessage{Role: RoleSystem, Content: fmt.Sprintf("%s failed: %v", msg.title, msg.err), Timestamp: time.Now()})
		return
	}
	if strings.TrimSpace(msg.text) != "" {
		m.addMessage(DisplayMessage{Role: RoleSystem, Content: msg.text, Timestamp: time.Now()})
	}
}

func (m *TUIModel) handleSessionList(msg sessionListMsg) {
	if msg.err != nil {
		m.addMessage(DisplayMessage{Role: RoleSystem, Content: fmt.Sprintf("List sessions failed: %v", msg.err), Timestamp: time.Now()})
		return
	}
	m.sessionList = msg.items
	if len(msg.items) == 0 {
		m.addMessage(DisplayMessage{Role: RoleSystem, Content: "No sessions.", Timestamp: time.Now()})
		return
	}
	var lines []string
	lines = append(lines, "Sessions (use /switch <n> to open):")
	const limit = 30
	for index, item := range msg.items {
		if index >= limit {
			lines = append(lines, fmt.Sprintf("… %d more", len(msg.items)-limit))
			break
		}
		label := item.Title
		if strings.TrimSpace(label) == "" {
			label = item.ID
		}
		state := ""
		if item.State != "" {
			state = " [" + item.State + "]"
		}
		archived := ""
		if item.Archived {
			archived = " (archived)"
		}
		lines = append(lines, fmt.Sprintf("%d. %s%s%s — %d turns, %s — %s",
			index+1, label, state, archived, item.Turns, item.UpdatedAt.Format("2006-01-02 15:04"), item.ID))
	}
	m.addMessage(DisplayMessage{Role: RoleSystem, Content: strings.Join(lines, "\n"), Timestamp: time.Now()})
}

func (m *TUIModel) handleSessionOpened(msg sessionOpenedMsg) {
	if msg.err != nil {
		m.addMessage(DisplayMessage{Role: RoleSystem, Content: fmt.Sprintf("Open session failed: %v", msg.err), Timestamp: time.Now()})
		return
	}
	m.saveDraft()
	m.sessionID = msg.summary.ID
	m.title = msg.summary.Title
	m.roundNum = 0
	m.totalUsage = types.TokenUsage{}
	m.lastTurnID = ""
	m.lastSeenSeq = 0
	m.pendingInput = nil
	m.pendingApprovals = nil
	m.queuedWork = false
	m.attachPaths = nil
	m.findCursor = 0
	m.answerCursor = 0
	m.messages = nil
	m.showWelcome = true
	if len(msg.turns) > 0 {
		m.SeedHistory(msg.turns)
	} else {
		m.renderMessages()
		m.viewport.SetContent(m.buildWelcome())
	}
	m.restoreDraft()
	if msg.summary.ID == "" {
		m.addMessage(DisplayMessage{Role: RoleSystem, Content: "Started a new conversation.", Timestamp: time.Now()})
	} else {
		label := msg.summary.Title
		if strings.TrimSpace(label) == "" {
			label = msg.summary.ID
		}
		m.addMessage(DisplayMessage{Role: RoleSystem, Content: fmt.Sprintf("Switched to %s", label), Timestamp: time.Now()})
	}
	m.viewport.GotoBottom()
}

// renderPendingInput turns an AskUserQuestion pause into a readable card: the
// answer travels as the next ordinary message, the same contract the web page
// uses for its ask card.
func pendingInputCard(pending *types.AgentPendingInput) string {
	if pending == nil {
		return ""
	}
	lines := []string{"The assistant is waiting for your answer:"}
	if strings.TrimSpace(pending.Header) != "" {
		lines = append(lines, pending.Header)
	}
	if strings.TrimSpace(pending.Question) != "" {
		lines = append(lines, pending.Question)
	}
	if len(pending.Options) > 0 {
		mode := "choose one"
		if pending.MultiSelect {
			mode = "choose one or more"
		}
		lines = append(lines, mode+":")
		for index, option := range pending.Options {
			lines = append(lines, fmt.Sprintf("  %d) %s", index+1, option))
		}
	}
	for _, field := range pending.Fields {
		kind := field.Type
		if kind == "" {
			kind = "string"
		}
		line := fmt.Sprintf("  %s (%s", field.Name, kind)
		if field.Required {
			line += ", required"
		}
		line += ")"
		if field.Description != "" {
			line += " — " + field.Description
		}
		if field.Default != "" {
			line += fmt.Sprintf(" [default: %s]", field.Default)
		}
		lines = append(lines, line)
		if len(field.Options) > 0 {
			lines = append(lines, "    options: "+strings.Join(field.Options, ", "))
		}
	}
	lines = append(lines, "Reply with your answer as a normal message.")
	return strings.Join(lines, "\n")
}
