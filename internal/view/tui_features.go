package view

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// ===== Session / task / tree command helpers =====

func (m *TUIModel) requestSessions() tea.Cmd {
	controller := m.controller()
	return func() tea.Msg {
		items, err := controller.ListSessions()
		return sessionListMsg{items: items, err: err}
	}
}

func (m *TUIModel) openSession(id string) tea.Cmd {
	controller := m.controller()
	summary := SessionSummary{ID: id}
	for _, item := range m.sessionList {
		if item.ID == id {
			summary = item
			break
		}
	}
	return func() tea.Msg {
		turns, err := controller.OpenSession(id)
		return sessionOpenedMsg{summary: summary, turns: turns, err: err}
	}
}

func (m *TUIModel) requestTaskList() tea.Cmd {
	controller := m.controller()
	return func() tea.Msg {
		items, err := controller.Tasks(context.Background())
		if err != nil {
			return commandTextMsg{title: "Tasks", err: err}
		}
		if len(items) == 0 {
			return commandTextMsg{title: "Tasks", text: "No isolated tasks in this session."}
		}
		lines := []string{"Isolated tasks (close with /tasks close <task_key>):"}
		for _, item := range items {
			state := item.Status
			if item.Closed {
				state = "closed"
			}
			if item.Awaiting != "" {
				state += ", awaiting " + item.Awaiting
			}
			lines = append(lines, fmt.Sprintf("- %s (team %s) %s — runs %d — id %s",
				nonEmptyOr(item.TaskKey, "(no key)"), item.TeamID, state, item.DispatchCount, item.ID))
		}
		return commandTextMsg{title: "Tasks", text: strings.Join(lines, "\n")}
	}
}

func (m *TUIModel) closeTask(taskKey string) tea.Cmd {
	controller := m.controller()
	return func() tea.Msg {
		if err := controller.CloseTask(context.Background(), taskKey); err != nil {
			return commandTextMsg{title: "Close task", err: err}
		}
		return commandTextMsg{title: "Close task", text: fmt.Sprintf("Closed task %s.", taskKey)}
	}
}

func (m *TUIModel) requestTree() tea.Cmd {
	controller := m.controller()
	return func() tea.Msg {
		text, err := controller.Tree(context.Background())
		return commandTextMsg{title: "Tree", text: text, err: err}
	}
}

func (m *TUIModel) requestTrace() tea.Cmd {
	controller := m.controller()
	return func() tea.Msg {
		text, err := controller.Trace(context.Background())
		return commandTextMsg{title: "Trace", text: text, err: err}
	}
}

func (m *TUIModel) requestRecover() tea.Cmd {
	controller := m.controller()
	return func() tea.Msg {
		text, err := controller.Recover(context.Background())
		return commandTextMsg{title: "Recover", text: text, err: err}
	}
}

func (m *TUIModel) requestConfig() string {
	controller, fail := m.requireController()
	if controller == nil {
		return fail
	}
	return controller.ConfigSummary()
}

func (m *TUIModel) requestSwitchModel(name string) tea.Cmd {
	controller := m.controller()
	return func() tea.Msg {
		err := controller.SwitchModel(context.Background(), name)
		return modelSwitchedMsg{name: name, err: err}
	}
}

func (m *TUIModel) requestCronList() tea.Cmd {
	controller := m.controller()
	return func() tea.Msg {
		items, err := controller.CronList()
		if err != nil {
			return commandTextMsg{title: "Cron", err: err}
		}
		if len(items) == 0 {
			return commandTextMsg{title: "Cron", text: "No cron schedules in this workspace."}
		}
		lines := []string{"Scheduled tasks (/cron on|off <id> to toggle):"}
		for _, item := range items {
			state := "enabled"
			if !item.Enabled {
				state = "disabled"
			}
			tz := item.Timezone
			if tz == "" {
				tz = "local"
			}
			lines = append(lines, fmt.Sprintf("- %s: %s (%s) %s — %s", item.ID, item.Expr, tz, state, truncateRunes(item.Prompt, 60)))
		}
		return commandTextMsg{title: "Cron", text: strings.Join(lines, "\n")}
	}
}

func (m *TUIModel) setCronEnabled(id string, enabled bool) tea.Cmd {
	controller := m.controller()
	return func() tea.Msg {
		if err := controller.SetCronEnabled(context.Background(), id, enabled); err != nil {
			return commandTextMsg{title: "Cron", err: err}
		}
		state := "enabled"
		if !enabled {
			state = "disabled"
		}
		return commandTextMsg{title: "Cron", text: fmt.Sprintf("Cron %s is now %s.", id, state)}
	}
}

func (m *TUIModel) requestKnowledge() tea.Cmd {
	controller := m.controller()
	return func() tea.Msg {
		text, err := controller.KnowledgeSummary(context.Background())
		return commandTextMsg{title: "Knowledge", text: text, err: err}
	}
}

func nonEmptyOr(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

// parseTargetToken splits "@team#task_key" / "@team!" into its parts. The
// plain "@team" form keeps working unchanged.
func parseTargetToken(token string) (name, taskKey string, newInstance bool) {
	name = token
	if strings.HasSuffix(name, "!") {
		newInstance = true
		name = strings.TrimSuffix(name, "!")
	}
	if at := strings.Index(name, "#"); at >= 0 {
		taskKey = name[at+1:]
		name = name[:at]
	}
	return name, taskKey, newInstance
}

func isNameToken(token string) bool {
	if token == "" {
		return false
	}
	for _, r := range token {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '_' || r == '-' || r == '.':
		default:
			return false
		}
	}
	return true
}

func isTaskKeyToken(token string) bool {
	if token == "" {
		return false
	}
	for _, r := range token {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '_' || r == '-' || r == '.' || r == ':':
		default:
			return false
		}
	}
	return true
}

// cutTargetWithTask reads the leading "@name[#task_key][!]" token. Anything
// that does not fit the grammar is ordinary text, matching flowtarget.Cut.
func cutTargetWithTask(input string) (name, taskKey string, newInstance bool, body string, ok bool) {
	trimmed := strings.TrimLeft(input, " \t")
	if !strings.HasPrefix(trimmed, "@") {
		return "", "", false, "", false
	}
	rest := trimmed[1:]
	end := strings.IndexFunc(rest, func(r rune) bool { return r == ' ' || r == '\t' || r == '\n' || r == '\r' })
	token := rest
	if end >= 0 {
		token = rest[:end]
		body = strings.TrimLeft(rest[end:], " \t")
	}
	name, taskKey, newInstance = parseTargetToken(token)
	if !isNameToken(name) || (taskKey != "" && !isTaskKeyToken(taskKey)) {
		return "", "", false, "", false
	}
	return name, taskKey, newInstance, body, true
}

func baseNames(paths []string) []string {
	out := make([]string, 0, len(paths))
	for _, path := range paths {
		out = append(out, filepath.Base(path))
	}
	return out
}

func containsStringFold(values []string, target string) bool {
	for _, value := range values {
		if strings.EqualFold(value, target) {
			return true
		}
	}
	return false
}

// submitWhileRunning hands a message to the running session: the runtime
// steers the active turn or queues the message for the next one.
func (m *TUIModel) submitWhileRunning(input string) tea.Cmd {
	name, taskKey, newInstance, body, targeted := cutTargetWithTask(input)
	if targeted && !m.hasTeam(name) {
		m.addMessage(DisplayMessage{
			Role:      RoleSystem,
			Content:   fmt.Sprintf("No Team named %q. Try one of: %s", name, strings.Join(m.teams, ", ")),
			Timestamp: time.Now(),
		})
		m.textarea.SetValue("")
		return nil
	}
	m.history = appendHistory(m.history, input)
	m.historyIdx = -1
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
	return m.beginSubmit(RunInput{Text: text, Target: name, TaskKey: taskKey, NewInstance: newInstance, Attach: attach})
}

type recallDoneMsg struct {
	draft string
	err   error
}

func (m *TUIModel) recallCmd() tea.Cmd {
	controller := m.controller()
	turnID := m.lastTurnID
	sessionID := m.sessionID
	return func() tea.Msg {
		draft, err := controller.Recall(context.Background(), turnID)
		if err != nil {
			return recallDoneMsg{err: err}
		}
		if sessionID != "" {
			// Refresh the transcript so the recalled turns disappear.
			if turns, historyErr := controller.OpenSession(sessionID); historyErr == nil {
				return sessionOpenedRecallMsg{draft: draft, turns: turns, sessionID: sessionID}
			}
		}
		return recallDoneMsg{draft: draft}
	}
}

type sessionOpenedRecallMsg struct {
	draft     string
	turns     []HistoryTurn
	sessionID string
}

func (m *TUIModel) handleRecallDone(msg recallDoneMsg) {
	if msg.err != nil {
		m.addMessage(DisplayMessage{Role: RoleSystem, Content: fmt.Sprintf("Recall failed: %v", msg.err), Timestamp: time.Now()})
		return
	}
	if strings.TrimSpace(msg.draft) != "" {
		m.textarea.SetValue(msg.draft)
	}
	m.lastTurnID = ""
	m.addMessage(DisplayMessage{Role: RoleSystem, Content: "Recalled the latest turn; its text is back in the input.", Timestamp: time.Now()})
}

func (m *TUIModel) handleRecallRefreshed(msg sessionOpenedRecallMsg) {
	m.messages = nil
	m.roundNum = 0
	m.lastTurnID = ""
	m.SeedHistory(msg.turns)
	if strings.TrimSpace(msg.draft) != "" {
		m.textarea.SetValue(msg.draft)
	}
	m.addMessage(DisplayMessage{Role: RoleSystem, Content: "Recalled the latest turn; its text is back in the input.", Timestamp: time.Now()})
	m.viewport.GotoBottom()
}

func (m *TUIModel) switchToIndex(index int) tea.Cmd {
	if index < 1 || index > len(m.sessionList) {
		m.addMessage(DisplayMessage{Role: RoleSystem, Content: fmt.Sprintf("No session %d in the last /sessions list.", index), Timestamp: time.Now()})
		return nil
	}
	return m.openSession(m.sessionList[index-1].ID)
}

func (m *TUIModel) newSession() tea.Cmd {
	return m.openSession("")
}
