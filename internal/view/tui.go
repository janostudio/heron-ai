package view

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// ===== Interfaces =====

// FlowRunner is the interface for running flows from the TUI
type FlowRunner interface {
	Run(ctx context.Context, input string) (*FlowResult, error)
	// RunTarget starts the turn at a named Flow binding. It is a separate method
	// rather than a parameter on Run so a runner that knows nothing about
	// targets keeps working, and so the TUI has one obvious place to call when
	// the user typed "@name".
	RunTarget(ctx context.Context, target, input string) (*FlowResult, error)
}

// FlowResult is the result returned by the flow runner
type FlowResult struct {
	Teams     []TeamOutput
	Status    types.SessionStatus
	Usage     types.TokenUsage
	SessionID string
	// PendingApprovals are the Tool calls the turn parked on. The terminal has no
	// dialog, so the display has to name them: a parked turn otherwise looks like
	// a turn that simply stopped.
	PendingApprovals []types.AgentPendingApproval
	// FinalReply is the reply of the hop that ended the turn. Deliveries are
	// mailbox results the user must receive as their own messages, and
	// Intermediate marks a turn that only handed work off to the background.
	FinalReply   string
	Deliveries   []types.UserDelivery
	Intermediate bool
	// TurnID is the FlowTurn this result belongs to, the handle recall needs.
	TurnID string
	// PendingInput is an AskUserQuestion pause; PendingToolTasks names durable
	// tool tasks the session is waiting on.
	PendingInput     *types.AgentPendingInput
	PendingToolTasks []types.PendingToolTask
	// Queued and Steered describe an accepted message that did not start a turn
	// inline.
	Queued  bool
	Steered bool
}

// TeamOutput is the display projection for one TeamTurn.
type TeamOutput struct {
	TeamID  string
	Reply   string
	Records []types.SharedRecord
	// Duration is how long the TeamTurn took (FinishedAt - StartedAt), shown in
	// the status bar so a slow turn is visible.
	Duration time.Duration
	// Calls is the per-call breakdown, ordered as the team ran them. The TUI
	// shows one message per call so the user can see which agent answered,
	// rather than only the team's aggregated reply.
	Calls []CallOutput
}

// CallOutput is one executed call inside a TeamTurn, projected for display.
type CallOutput struct {
	CallID  string
	AgentID string
	Reply   string
	// Ops summarizes the workspace operations this call performed (commands,
	// reads, writes). Rendered as one compact line each instead of letting raw
	// command output flood the transcript.
	Ops []OpOutput
}

// OpOutput is one workspace operation, projected for display.
type OpOutput struct {
	Kind     string
	Subject  string
	ExitCode int
	Failed   bool
}

// ===== Message Types =====

// MessageRole defines the role of a message in the TUI display
type MessageRole string

const (
	RoleUser      MessageRole = "user"
	RoleAssistant MessageRole = "assistant"
	RoleAgent     MessageRole = "agent"
	RoleSystem    MessageRole = "system"
	RoleUsage     MessageRole = "usage"
)

// scrollLines is how many transcript lines one arrow-key press (or one wheel
// notch) scrolls.
const scrollLines = 3

// DisplayMessage is a message displayed in the TUI viewport
type DisplayMessage struct {
	Role       MessageRole
	CallID     string
	Content    string
	RoundNum   int
	Timestamp  time.Time
	AgentIndex int
	// AgentName / TeamName identify who produced a RoleAgent message, shown as
	// "team › agent". Empty for user/assistant/system messages.
	AgentName string
	TeamName  string
	// Ops are the workspace operations behind a RoleAgent message, shown as a
	// compact one-line-each summary so raw command output does not flood the
	// transcript.
	Ops []OpOutput
}

// ===== Slash Commands =====

// slashCommand represents an available slash command with its description
type slashCommand struct {
	Name        string
	Description string
}

// defaultCommands returns the list of all available slash commands
var defaultCommands = []slashCommand{
	{"/help", "Show help information"},
	{"/exit", "Exit TUI"},
	{"/clear", "Clear message list"},
	{"/model", "Show current model info"},
	{"/usage", "Show token usage summary"},
	{"/flow", "Show current flow config"},
	{"/agents", "List all agents"},
	{"/approve", "Approve the pending approval"},
	{"/deny", "Deny the pending approval"},
	{"/mouse", "Toggle mouse capture (on: wheel scrolls the transcript)"},
	{"/sessions", "List sessions"},
	{"/switch", "Switch session: /switch <n|id>"},
	{"/new", "Start a new conversation"},
	{"/recall", "Take back the latest user turn"},
	{"/recover", "Recover an interrupted execution"},
	{"/tasks", "List or close isolated tasks: /tasks [close <task_key>]"},
	{"/tree", "Print the session execution tree"},
	{"/trace", "Print turn timing"},
	{"/fold", "Fold or expand process details"},
	{"/find", "Jump to the next match: /find <text>"},
	{"/answers", "Jump to the next answer"},
	{"/open", "Preview a file: /open <path>"},
	{"/attach", "Attach a file to the next message: /attach <path>"},
	{"/model", "Show or set the default model: /model [name]"},
	{"/config", "Show the running configuration summary"},
	{"/cron", "List or toggle cron schedules: /cron [on|off <id>]"},
	{"/knowledge", "Show the knowledge summary"},
	{"/welcome", "Show the full welcome banner"},
}

// GetAvailableCommands returns the list of available slash commands
func GetAvailableCommands() []slashCommand {
	return defaultCommands
}

// ===== Styles =====

var (
	titleStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("205")).
			Padding(0, 1)

	statusBarStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("241")).
			Background(lipgloss.Color("236")).
			Padding(0, 1)

	inputStyle = lipgloss.NewStyle().
			Padding(0, 1)

	// User turns read as a distinct block: a cyan ">" gutter and a dim
	// left-accented body, so a prompt is never confused with model output.
	userMsgStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("252")).
			Padding(0, 1)

	userGutterStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("39")).
			Bold(true)

	// Assistant turns use a green "⏺" gutter; the body itself is rendered as
	// Markdown (see renderMarkdown), which is the primary visual difference.
	assistantMsgStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color("255")).
				Padding(0, 1)

	assistantGutterStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color("42")).
				Bold(true)

	systemMsgStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("241")).
			Italic(true).
			Align(lipgloss.Center)

	usageMsgStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("243")).
			Padding(0, 1)

	// Workspace-operation summary styles (the compact per-tool lines).
	opStyleKind = lipgloss.NewStyle().Foreground(lipgloss.Color("245"))
	opStyleDim  = lipgloss.NewStyle().Foreground(lipgloss.Color("243"))
	opStyleOK   = lipgloss.NewStyle().Foreground(lipgloss.Color("42"))
	opStyleFail = lipgloss.NewStyle().Foreground(lipgloss.Color("203"))

	// Round separator.
	separatorStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("238"))

	spinnerStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("39"))

	slashDropdownStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color("255")).
				Background(lipgloss.Color("237")).
				Padding(0, 1)

	slashHighlightStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color("0")).
				Background(lipgloss.Color("205")).
				Padding(0, 1)

	// Agent colors for multi-agent display
	agentHeaderStyles = []lipgloss.Style{
		lipgloss.NewStyle().Foreground(lipgloss.Color("39")).Bold(true),
		lipgloss.NewStyle().Foreground(lipgloss.Color("42")).Bold(true),
		lipgloss.NewStyle().Foreground(lipgloss.Color("220")).Bold(true),
		lipgloss.NewStyle().Foreground(lipgloss.Color("201")).Bold(true),
		lipgloss.NewStyle().Foreground(lipgloss.Color("51")).Bold(true),
	}
)

func agentStyle(index int) lipgloss.Style {
	if index < 0 || index >= len(agentHeaderStyles) {
		return agentHeaderStyles[0]
	}
	return agentHeaderStyles[index]
}

// ===== Welcome Banner =====
//
// The welcome card is drawn by lipgloss, not by hand: an earlier hard-coded
// ASCII-art banner mis-aligned its right border because the block-drawing
// glyphs (█ ╗ ═ …) are wider than their rune count suggests and manual space
// counting cannot keep a frame straight. lipgloss.Border measures the real
// display width, so the frame is correct by construction and adapts to the
// content.

var welcomeCardStyle = lipgloss.NewStyle().
	Border(lipgloss.RoundedBorder()).
	BorderForeground(lipgloss.Color("205")).
	Padding(0, 2)

var welcomeTitleStyle = lipgloss.NewStyle().
	Bold(true).
	Foreground(lipgloss.Color("205"))

var welcomeSubtitleStyle = lipgloss.NewStyle().
	Foreground(lipgloss.Color("241"))

var welcomeKeyStyle = lipgloss.NewStyle().
	Foreground(lipgloss.Color("39"))

var welcomeHintStyle = lipgloss.NewStyle().
	Foreground(lipgloss.Color("243"))

// ===== TUIModel =====

// TUIModel is the bubbletea model for the interactive TUI
type TUIModel struct {
	flowName   string
	modelName  string
	agentCount int
	teamCount  int
	// teams are the Flow-local binding names, so "@name" can be completed and
	// checked without asking the runtime mid-turn.
	teams []string

	viewport viewport.Model
	textarea textarea.Model
	spinner  spinner.Model

	runner FlowRunner
	ctx    context.Context

	messages   []DisplayMessage
	history    []string
	historyIdx int
	totalUsage types.TokenUsage
	roundNum   int
	sessionID  string

	// Status-bar extras, updated as turns complete.
	lastTeam     string
	lastDuration time.Duration

	running     bool
	ready       bool
	quitting    bool
	showWelcome bool
	// title is the session title shown in the header, when the session has one.
	title string
	// mouseCaptured mirrors the program's mouse tracking state: false means the
	// terminal handles drag-select natively; true means the wheel scrolls the
	// transcript and selection needs Shift/Option drag.
	mouseCaptured bool

	lastTurnID     string
	lastSeenSeq    int64
	sessionList    []SessionSummary
	pendingInput   *types.AgentPendingInput
	queuedWork     bool
	attachPaths    []string
	folded         bool
	findCursor     int
	answerCursor   int
	msgLineOffsets []int

	// Streaming run state (tui_stream.go). streamSaw records whether any frame
	// arrived: without frames the result falls back to the one-shot Team/Call
	// rendering.
	streamCh          chan StreamEvent
	streaming         bool
	streamSaw         bool
	streamUsageSeen   bool
	following         bool
	followNoticeShown bool
	cancelRequested   bool
	streamDrained     bool
	pendingResult     *flowResultMsg
	openMsgs          map[string]int
	callIdentity      map[string]streamCallIdentity
	openOps           map[string]streamOpRef
	deliveredIDs      map[string]bool
	pendingApprovals  []types.AgentPendingApproval

	// Slash command autocomplete
	slashMode bool
	slashCmds []slashCommand
	slashIdx  int

	width  int
	height int
}

// NewTUIModel creates a new TUI model
func NewTUIModel(flowName string, modelName string, agentCount int, teamCount int, runner FlowRunner) *TUIModel {
	ta := textarea.New()
	ta.Placeholder = "Type a message... (/help for commands, Ctrl+C to cancel / quit)"
	ta.ShowLineNumbers = false
	ta.SetHeight(3)
	ta.CharLimit = 4096
	ta.Focus()

	vp := viewport.New(80, 20)

	sp := spinner.New()
	sp.Spinner = spinner.Dot
	sp.Style = spinnerStyle

	return &TUIModel{
		flowName:      flowName,
		modelName:     modelName,
		agentCount:    agentCount,
		teamCount:     teamCount,
		viewport:      vp,
		textarea:      ta,
		spinner:       sp,
		runner:        runner,
		ctx:           context.Background(),
		history:       []string{},
		historyIdx:    -1,
		showWelcome:   true,
		mouseCaptured: false,
		slashCmds:     defaultCommands,
		slashIdx:      0,
	}
}

// Init initializes the model
func (m *TUIModel) Init() tea.Cmd {
	return tea.Batch(textarea.Blink, m.spinner.Tick)
}

// Update handles messages and updates the model
func (m *TUIModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd

	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height

		headerHeight := 1
		statusHeight := 1
		inputHeight := 3
		contentHeight := m.height - headerHeight - statusHeight - inputHeight - 1
		if contentHeight < 1 {
			contentHeight = 1
		}
		viewportWidth := msg.Width - 2
		if viewportWidth < 1 {
			viewportWidth = 1
		}
		inputWidth := msg.Width - 4
		if inputWidth < 1 {
			inputWidth = 1
		}

		if !m.ready {
			m.viewport = viewport.New(viewportWidth, contentHeight)
			m.textarea.SetWidth(inputWidth)
			m.ready = true

			if len(m.messages) > 0 {
				// History was seeded before the first size arrived (resume):
				// render it at the real width instead of the welcome banner.
				m.renderMessages()
			} else {
				m.viewport.SetContent(m.buildWelcome())
			}
			m.viewport.GotoBottom()
		} else {
			m.viewport.Width = viewportWidth
			m.viewport.Height = contentHeight
			m.textarea.SetWidth(inputWidth)

			// Re-wrap the current content at the new width. viewport.SetContent
			// wraps to the width in effect when it is called; updating Width
			// alone leaves previously wrapped (wider) lines in place and the
			// narrower viewport then *clips* them, dropping the tail of long
			// lines. Re-running the wrap is what keeps a resize (or a terminal
			// narrower than the default 80) from truncating message text.
			if len(m.messages) > 0 {
				m.renderMessages()
			} else {
				m.viewport.SetContent(m.buildWelcome())
			}
			m.viewport.GotoBottom()
		}

	case tea.MouseMsg:
		// Wheel scrolls the transcript. Drag events arrive too (mouse tracking
		// is on so the wheel works) but are ignored: we do not implement our
		// own selection. Users select text with Shift/Option+drag, which the
		// terminal handles natively by bypassing the capture.
		// msg.Button, not the deprecated msg.Type: bubbletea fills both from
		// the same button code, and Button is what distinguishes a wheel event
		// (MouseButtonWheelUp/Down) from a click.
		switch msg.Button {
		case tea.MouseButtonWheelUp:
			m.viewport.ScrollUp(scrollLines)
			return m, nil
		case tea.MouseButtonWheelDown:
			m.viewport.ScrollDown(scrollLines)
			return m, nil
		}
		return m, nil

	case tea.KeyMsg:
		if tuiDebugEnabled() {
			tuiLogf("key=%s alt=%v slashMode=%v historyLen=%d historyIdx=%d line=%d lineCount=%d value=%q",
				msg.String(), msg.Alt, m.slashMode, len(m.history), m.historyIdx,
				m.textarea.Line(), m.textarea.LineCount(), m.textarea.Value())
		}
		switch msg.Type {
		case tea.KeyCtrlC:
			if m.running {
				if runner, ok := m.runner.(StreamingRunner); ok {
					if !m.cancelRequested {
						m.cancelRequested = true
						m.addMessage(DisplayMessage{Role: RoleSystem, Content: "Cancelling the running turn…", Timestamp: time.Now()})
					}
					return m, m.cancelRun(runner)
				}
			}
			m.quitting = true
			m.saveDraft()
			return m, tea.Quit

		case tea.KeyCtrlL:
			m.clearMessages()
			return m, nil

		case tea.KeyCtrlP:
			// Alias for ↑ (readline-style). Both recall older input.
			m.recallHistory(1)
			return m, nil

		case tea.KeyCtrlN:
			// Alias for ↓. Both move toward newer input.
			m.recallHistory(-1)
			return m, nil

		case tea.KeyUp:
			if m.slashMode {
				if m.slashIdx > 0 {
					m.slashIdx--
				}
				return m, nil
			}
			if msg.Alt {
				// Alt+↑ scrolls the transcript (REPL-safe: plain ↑ is history).
				m.viewport.ScrollUp(scrollLines)
				return m, nil
			}
			// In a multi-line input, ↑ first moves the cursor up; only once it
			// is on the first line does it recall input history — the standard
			// readline / PSReadLine behaviour. A single-line input is always on
			// line 0, so ↑ recalls immediately.
			if m.textarea.Line() > 0 {
				break
			}
			m.recallHistory(1)
			return m, nil

		case tea.KeyDown:
			if m.slashMode {
				filtered := m.filterCommands()
				if len(filtered) > 0 && m.slashIdx < len(filtered)-1 {
					m.slashIdx++
				}
				return m, nil
			}
			if msg.Alt {
				m.viewport.ScrollDown(scrollLines)
				return m, nil
			}
			if m.textarea.Line() < m.textarea.LineCount()-1 {
				break
			}
			m.recallHistory(-1)
			return m, nil

		case tea.KeyHome:
			m.viewport.GotoTop()
			return m, nil

		case tea.KeyEnd:
			m.viewport.GotoBottom()
			return m, nil

		case tea.KeyTab:
			if m.slashMode {
				filtered := m.filterCommands()
				if len(filtered) > 0 {
					m.slashIdx = (m.slashIdx + 1) % len(filtered)
					m.textarea.SetValue(filtered[m.slashIdx].Name + " ")
				}
				return m, nil
			}
			// Tab on a half-typed "@name" completes it. The names come from the
			// Flow, so this is also the answer to "what can I address here" — a
			// person should not have to guess a binding name or read the YAML.
			if prefix, candidates := m.targetCandidates(); len(candidates) > 0 {
				m.textarea.SetValue("@" + candidates[0] + " ")
				return m, nil
			} else if prefix != "" {
				return m, nil
			}

		case tea.KeyEnter:
			// If in slash mode with active dropdown, select the highlighted command
			if m.slashMode {
				filtered := m.filterCommands()
				if len(filtered) > 0 && m.slashIdx >= 0 && m.slashIdx < len(filtered) {
					selected := filtered[m.slashIdx]
					m.slashMode = false
					m.slashIdx = 0
					m.textarea.SetValue("")
					cmdResult := m.handleCommand(selected.Name)
					if cmd, ok := m.startApprovalStream(cmdResult); ok {
						return m, cmd
					}
					if cmdResult.quit {
						m.quitting = true
						m.saveDraft()
						return m, tea.Quit
					}
					if cmdResult.message != "" {
						m.addMessage(DisplayMessage{Role: RoleSystem, Content: cmdResult.message, Timestamp: time.Now()})
					}
					if !cmdResult.keepScroll {
						m.viewport.GotoBottom()
					}
					if cmdResult.cmd != nil {
						return m, cmdResult.cmd
					}
					return m, nil
				}
			}

			input := strings.TrimSpace(m.textarea.Value())
			if input == "" {
				return m, nil
			}

			// Check for slash commands
			if strings.HasPrefix(input, "/") {
				m.slashMode = false
				m.slashIdx = 0
				cmdResult := m.handleCommand(input)
				m.textarea.SetValue("")
				if cmd, ok := m.startApprovalStream(cmdResult); ok {
					return m, cmd
				}
				if cmdResult.quit {
					m.quitting = true
					return m, tea.Quit
				}
				if cmdResult.message != "" {
					m.addMessage(DisplayMessage{Role: RoleSystem, Content: cmdResult.message, Timestamp: time.Now()})
				}
				if !cmdResult.keepScroll {
					m.viewport.GotoBottom()
				}
				if cmdResult.cmd != nil {
					return m, cmdResult.cmd
				}
				return m, nil
			}

			// A message sent while a turn runs steers that turn or queues for
			// the next one; a one-shot runner has no inbox to hand it to.
			if m.running {
				if m.streamingRunner() == nil || m.controller() == nil {
					return m, nil
				}
				return m, m.submitWhileRunning(input)
			}

			target, taskKey, newInstance, body, targeted := cutTargetWithTask(input)
			if targeted && !m.hasTeam(target) {
				m.addMessage(DisplayMessage{
					Role:      RoleSystem,
					Content:   fmt.Sprintf("No Team named %q. Try one of: %s", target, strings.Join(m.teams, ", ")),
					Timestamp: time.Now(),
				})
				m.textarea.SetValue("")
				return m, nil
			}

			// Add to history (persisted, so it survives a restart).
			m.history = appendHistory(m.history, input)
			m.historyIdx = -1

			// A round is one user input (and everything it triggers), so the
			// counter advances here, not per agent reply. One input can wake
			// several teams; counting replies split a single input into many
			// "rounds", which contradicted the user's model.
			m.roundNum++

			display := input
			if len(m.attachPaths) > 0 {
				display += "  (attached: " + strings.Join(baseNames(m.attachPaths), ", ") + ")"
			}
			m.addMessage(DisplayMessage{Role: RoleUser, Content: display, RoundNum: m.roundNum, Timestamp: time.Now()})

			attach := m.attachPaths
			m.attachPaths = nil
			m.textarea.SetValue("")
			m.saveDraft()
			text := input
			if targeted {
				text = body
			}
			if runner, ok := m.runner.(StreamingRunner); ok {
				in := RunInput{Text: text, Target: target, TaskKey: taskKey, NewInstance: newInstance, Attach: attach}
				return m, m.beginStream(func(emit func(StreamEvent)) (*FlowResult, error) {
					return runner.RunStream(m.ctx, in, emit)
				})
			}
			m.running = true
			if targeted {
				return m, tea.Batch(m.spinner.Tick, m.runFlowTarget(target, body))
			}
			return m, tea.Batch(m.spinner.Tick, m.runFlow(input))
		}

	case flowResultMsg:
		if m.streaming {
			// The producer closes the event channel after the run returns, so the
			// result and the queued frames can reach Update in either order. The
			// run ends only once both have been processed.
			pending := msg
			m.pendingResult = &pending
			if m.streamDrained {
				m.finishStreamRun()
				if m.queuedWork {
					return m, tea.Batch(m.spinner.Tick, m.beginFollow())
				}
			}
			return m, m.spinner.Tick
		}
		m.finishRun(msg)
		m.viewport.GotoBottom()
		return m, m.spinner.Tick

	case streamEventMsg:
		m.handleStreamEvent(msg.ev)
		if m.streaming && m.streamCh != nil {
			return m, m.waitStreamEvent(m.streamCh)
		}
		return m, nil

	case streamClosedMsg:
		m.streamDrained = true
		if m.pendingResult != nil {
			m.finishStreamRun()
			if m.queuedWork {
				return m, tea.Batch(m.spinner.Tick, m.beginFollow())
			}
		}
		return m, nil

	case commandTextMsg:
		m.handleCommandText(msg)
		m.viewport.GotoBottom()
		return m, nil

	case sessionListMsg:
		m.handleSessionList(msg)
		m.viewport.GotoBottom()
		return m, nil

	case sessionOpenedMsg:
		m.handleSessionOpened(msg)
		return m, nil

	case submitResultMsg:
		cmd := m.handleSubmitResult(msg)
		m.viewport.GotoBottom()
		return m, cmd

	case recallDoneMsg:
		m.handleRecallDone(msg)
		m.viewport.GotoBottom()
		return m, nil

	case sessionOpenedRecallMsg:
		m.handleRecallRefreshed(msg)
		return m, nil

	case modelSwitchedMsg:
		if msg.err != nil {
			m.addMessage(DisplayMessage{Role: RoleSystem, Content: fmt.Sprintf("Switch model failed: %v", msg.err), Timestamp: time.Now()})
		} else {
			m.addMessage(DisplayMessage{Role: RoleSystem, Content: fmt.Sprintf("Default model set to %s; restart the TUI or server for it to take effect.", msg.name), Timestamp: time.Now()})
		}
		m.viewport.GotoBottom()
		return m, nil

	case cancelResultMsg:
		if msg.err != nil {
			m.addMessage(DisplayMessage{Role: RoleSystem, Content: fmt.Sprintf("Cancel failed: %v", msg.err), Timestamp: time.Now()})
		}
		return m, nil

	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spinner, cmd = m.spinner.Update(msg)
		return m, cmd
	}

	// Update textarea and track slash mode
	oldValue := m.textarea.Value()
	var taCmd tea.Cmd
	m.textarea, taCmd = m.textarea.Update(msg)
	cmds = append(cmds, taCmd)

	newValue := m.textarea.Value()
	m.updateSlashMode(newValue, oldValue)

	// Update viewport
	var vpCmd tea.Cmd
	m.viewport, vpCmd = m.viewport.Update(msg)
	cmds = append(cmds, vpCmd)

	return m, tea.Batch(cmds...)
}

// updateSlashMode checks if slash mode should be activated/deactivated
func (m *TUIModel) updateSlashMode(newValue, oldValue string) {
	if strings.HasPrefix(newValue, "/") {
		m.slashMode = true
		// Reset index when filter changes
		if oldValue != newValue {
			m.slashIdx = 0
		}
	} else {
		m.slashMode = false
		m.slashIdx = 0
	}
}

// filterCommands returns slash commands matching the current input
func (m *TUIModel) filterCommands() []slashCommand {
	input := m.textarea.Value()
	if !strings.HasPrefix(input, "/") {
		return nil
	}

	query := strings.ToLower(strings.TrimPrefix(input, "/"))
	if query == "" {
		return m.slashCmds
	}

	// A name match outranks a description match: "/config" must offer /config
	// first even though /flow's description also mentions config.
	var prefix, containsName, containsDesc []slashCommand
	for _, cmd := range m.slashCmds {
		name := strings.ToLower(cmd.Name)
		switch {
		case strings.HasPrefix(name, "/"+query):
			prefix = append(prefix, cmd)
		case strings.Contains(name, query):
			containsName = append(containsName, cmd)
		case strings.Contains(strings.ToLower(cmd.Description), query):
			containsDesc = append(containsDesc, cmd)
		}
	}
	filtered := append(prefix, containsName...)
	filtered = append(filtered, containsDesc...)
	return filtered
}

// View renders the TUI
