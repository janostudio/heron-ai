package view

import (
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

func (m *TUIModel) View() string {
	if m.quitting {
		if m.sessionID != "" {
			return fmt.Sprintf("Goodbye!  Resume with: heron --session %s\n", m.sessionID)
		}
		return "Goodbye!\n"
	}
	if !m.ready {
		return "Initializing...\n"
	}

	// Header
	headerText := fmt.Sprintf("Heron AI - %s", m.flowName)
	if strings.TrimSpace(m.title) != "" {
		headerText += " [" + m.title + "]"
	}
	headerText += fmt.Sprintf(" | Tokens: %d", m.totalUsage.TotalTokens)
	header := titleStyle.Render(headerText)
	header = lipgloss.NewStyle().Width(m.width).Render(header)

	// Content area (viewport)
	content := m.viewport.View()

	// Status bar
	// Status bar: model, last team, round, elapsed, tokens on the left; key
	// hints on the right.
	statusLeft := fmt.Sprintf("Model: %s", m.modelName)
	if m.lastTeam != "" {
		statusLeft += fmt.Sprintf(" | Team: %s", m.lastTeam)
	}
	statusLeft += fmt.Sprintf(" | Round: %d", m.roundNum)
	if m.lastDuration > 0 {
		statusLeft += fmt.Sprintf(" | %s", formatDuration(m.lastDuration))
	}
	if m.totalUsage.TotalTokens > 0 {
		statusLeft += fmt.Sprintf(" | %s tok", formatTokens(int64(m.totalUsage.TotalTokens)))
	}
	if m.following {
		statusLeft += " | following background work"
	}
	if m.folded {
		statusLeft += " | folded"
	}
	if m.running {
		statusLeft = m.spinner.View() + " " + statusLeft
	}
	statusRight := "↑↓ history | Ctrl+C: quit"
	if m.running {
		statusRight = "↑↓ history | Ctrl+C: cancel"
	}
	statusLeftWidth := lipgloss.Width(statusLeft)
	statusRightWidth := lipgloss.Width(statusRight)
	middleWidth := m.width - statusLeftWidth - statusRightWidth
	if middleWidth < 0 {
		middleWidth = 0
	}
	status := statusBarStyle.Width(m.width).Render(
		lipgloss.JoinHorizontal(lipgloss.Left, statusLeft,
			lipgloss.NewStyle().Width(middleWidth).Render(""),
			statusRight),
	)

	// Input area
	input := inputStyle.Render(m.textarea.View())

	// Target hint: while the input is a bare "@prefix", show what can follow it.
	var targetHint string
	if prefix, candidates := m.targetCandidates(); prefix != "" && len(candidates) > 0 {
		targetHint = slashDropdownStyle.Render(fmt.Sprintf("  @%s  →  %s  (Tab to complete)",
			prefix, strings.Join(candidates, ", ")))
	}

	// Slash command dropdown
	var slashDropdown string
	if m.slashMode {
		filtered := m.filterCommands()
		if len(filtered) > 0 {
			var ddLines []string
			for i, cmd := range filtered {
				line := fmt.Sprintf("  %-12s  %s", cmd.Name, cmd.Description)
				if i == m.slashIdx {
					ddLines = append(ddLines, slashHighlightStyle.Render(line))
				} else {
					ddLines = append(ddLines, slashDropdownStyle.Render(line))
				}
			}
			slashDropdown = lipgloss.JoinVertical(lipgloss.Top, ddLines...)
		}
	}

	if slashDropdown != "" {
		return lipgloss.JoinVertical(lipgloss.Top,
			header,
			content,
			status,
			input,
			slashDropdown,
		)
	}
	if targetHint != "" {
		return lipgloss.JoinVertical(lipgloss.Top,
			header,
			content,
			status,
			input,
			targetHint,
		)
	}

	return lipgloss.JoinVertical(lipgloss.Top,
		header,
		content,
		status,
		input,
	)
}

func (m *TUIModel) buildWelcome() string {
	title := welcomeTitleStyle.Render("Heron AI")
	subtitle := welcomeSubtitleStyle.Render("Multi-Agent Generic Engine")

	info := fmt.Sprintf("%s  %s  %s  %s",
		welcomeKeyStyle.Render("Flow:")+" "+m.flowName,
		welcomeKeyStyle.Render("Model:")+" "+m.modelName,
		welcomeKeyStyle.Render("Agents:")+" "+fmt.Sprintf("%d", m.agentCount),
		welcomeKeyStyle.Render("Teams:")+" "+fmt.Sprintf("%d", m.teamCount),
	)

	hints := strings.Join([]string{
		welcomeKeyStyle.Render("/help") + welcomeHintStyle.Render(" commands") +
			welcomeHintStyle.Render("   ") +
			welcomeKeyStyle.Render("↑↓") + welcomeHintStyle.Render(" history") +
			welcomeHintStyle.Render("   ") +
			welcomeKeyStyle.Render("Enter") + welcomeHintStyle.Render(" send") +
			welcomeHintStyle.Render("   ") +
			welcomeKeyStyle.Render("Ctrl+C") + welcomeHintStyle.Render(" cancel / exit"),
		welcomeHintStyle.Render("Drag to select text; /mouse turns on wheel scrolling (Shift/Option+drag selects while it is on)."),
	}, "\n")

	// Constrain the card to the viewport so a narrow terminal wraps instead of
	// clipping, and a very wide one does not sprawl.
	cardStyle := welcomeCardStyle
	if w := m.viewport.Width; w > 0 {
		inner := w - cardStyle.GetHorizontalFrameSize()
		if inner < 20 {
			inner = 20
		}
		if inner > 72 {
			inner = 72
		}
		cardStyle = cardStyle.Width(inner)
	}

	card := cardStyle.Render(strings.Join([]string{
		title,
		subtitle,
		"",
		info,
		"",
		hints,
	}, "\n"))

	// A blank line so the card sits a little below the header.
	return "\n" + card
}

func (m *TUIModel) addMessage(msg DisplayMessage) {
	m.messages = append(m.messages, msg)
	m.renderMessages()
}

// recallHistory moves through the input history. dir +1 recalls an older entry
// (↑ / Ctrl+P), dir -1 moves toward the newest (↓ / Ctrl+N, then clears).
func (m *TUIModel) recallHistory(dir int) {
	if len(m.history) == 0 {
		tuiLogf("recall dir=%d -> no history", dir)
		return
	}
	if m.historyIdx == -1 {
		// Not browsing yet: start from the most recent entry.
		if dir < 0 {
			tuiLogf("recall dir=%d -> already newest, nothing to do", dir)
			return
		}
		m.historyIdx = 0
	} else {
		next := m.historyIdx + dir
		if next < 0 {
			// Walked past the newest entry: clear the input.
			m.historyIdx = -1
			m.textarea.SetValue("")
			tuiLogf("recall dir=%d -> past newest, cleared", dir)
			return
		}
		if next >= len(m.history) {
			tuiLogf("recall dir=%d -> at oldest", dir)
			return // already at the oldest entry
		}
		m.historyIdx = next
	}
	value := m.history[len(m.history)-1-m.historyIdx]
	m.textarea.SetValue(value)
	tuiLogf("recall dir=%d -> idx=%d value=%q", dir, m.historyIdx, value)
}

func (m *TUIModel) clearMessages() {
	m.messages = nil
	m.msgLineOffsets = nil
	m.renderMessages()
}

func (m *TUIModel) renderMessages() {
	var lines []string

	// bubbles/viewport v1.0.0 does not soft-wrap: SetContent splits on '\n'
	// only and visibleLines() *cuts* any line wider than the viewport. A long
	// message rendered as a single line is therefore hard-truncated at the
	// viewport width. Give every styled line an explicit width so lipgloss
	// wraps it to fit before it reaches the viewport.
	width := m.viewport.Width
	if width <= 0 {
		width = 80
	}
	// Styles carry Padding(0, 1) (two columns); systemMsgStyle carries none.
	paddedWidth := width - 2
	if paddedWidth < 1 {
		paddedWidth = 1
	}

	// Gutter is "> " / "⏺ " (2 columns). Body styles carry Padding(0, 1), so
	// the body gets width minus gutter minus its own padding.
	gutterWidth := 2
	bodyWidth := paddedWidth - gutterWidth
	if bodyWidth < 1 {
		bodyWidth = 1
	}

	prevRound := 0
	m.msgLineOffsets = make([]int, len(m.messages))
	for index, msg := range m.messages {
		m.msgLineOffsets[index] = len(lines)
		if m.folded && msg.Role == RoleAgent && strings.TrimSpace(msg.Content) == "" {
			continue
		}
		// Round boundary: a light separator with the round number.
		if msg.RoundNum > 0 && msg.RoundNum != prevRound {
			if prevRound != 0 {
				lines = append(lines, renderRoundSeparator(msg.RoundNum, width))
			}
			prevRound = msg.RoundNum
		}

		switch msg.Role {
		case RoleUser:
			lines = append(lines, renderGutterMessage(
				userGutterStyle.Render(">"),
				userMsgStyle.Width(bodyWidth).Render(msg.Content),
			))
		case RoleAssistant:
			lines = append(lines, renderGutterMessage(
				assistantGutterStyle.Render("⏺"),
				assistantMsgStyle.Width(bodyWidth).Render(renderMarkdown(msg.Content, bodyWidth-2)),
			))
		case RoleAgent:
			// Header identifies who spoke: "team › agent", falling back to
			// whichever of the two is known, then to the call id.
			header := agentHeader(msg)
			lines = append(lines, agentStyle(msg.AgentIndex).Width(paddedWidth).Render(header))
			// Compact one-line-per-op summary (tool calls, commands) instead of
			// letting raw output flood the body.
			if !m.folded {
				for _, op := range msg.Ops {
					lines = append(lines, renderOpLine(op, bodyWidth))
				}
			}
			if strings.TrimSpace(msg.Content) != "" {
				lines = append(lines, renderGutterMessage(
					assistantGutterStyle.Render("⏺"),
					assistantMsgStyle.Width(bodyWidth).Render(renderMarkdown(msg.Content, bodyWidth-2)),
				))
			}
		case RoleSystem:
			lines = append(lines, systemMsgStyle.Width(width).Render(msg.Content))
		case RoleUsage:
			lines = append(lines, usageMsgStyle.Width(paddedWidth).Render(msg.Content))
		}
	}

	m.viewport.SetContent(strings.Join(lines, "\n"))
}

// formatDuration renders a turn's wall time compactly (e.g. 120ms / 1.2s / 2m03s).
func formatDuration(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	if d < time.Minute {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
}

// renderRoundSeparator draws the light rule shown between rounds, labeled with
// the round number so a long transcript has visible structure.
func renderRoundSeparator(round, width int) string {
	label := fmt.Sprintf(" Round %d ", round)
	ruleWidth := maxInt(width-lipgloss.Width(label), 2)
	left := ruleWidth / 2
	right := ruleWidth - left
	line := strings.Repeat("─", maxInt(left, 1)) + label + strings.Repeat("─", maxInt(right, 1))
	return separatorStyle.Width(width).Render(ansi.Truncate(line, maxInt(width, 1), ""))
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// agentHeader renders the speaker label for a RoleAgent message:
// "team › agent", degrading gracefully when only one side is known.
func agentHeader(msg DisplayMessage) string {
	switch {
	case msg.TeamName != "" && msg.AgentName != "":
		return fmt.Sprintf("%s › %s", msg.TeamName, msg.AgentName)
	case msg.AgentName != "":
		return msg.AgentName
	case msg.TeamName != "":
		return msg.TeamName
	default:
		return fmt.Sprintf("[%s]", msg.CallID)
	}
}

// renderOpLine renders one workspace operation as a compact line:
//
//	⏺ Bash  go test ./...  ✓
//	⏺ Bash  grep -rn foo .  ✗ exit 1
//
// The subject is truncated to the available width so a long command cannot
// push the line past the viewport.
func renderOpLine(op OpOutput, width int) string {
	mark := opStyleOK.Render("✓")
	if op.Failed {
		mark = opStyleFail.Render(fmt.Sprintf("✗ exit %d", op.ExitCode))
	}
	kind := op.Kind
	if kind == "" {
		kind = "op"
	}
	subject := strings.TrimSpace(op.Subject)

	// Budget for the subject: width minus the indent, the kind label, the two
	// gaps, and the trailing mark.
	fixed := 2 + lipgloss.Width(opStyleKind.Render(kind)) + 2 + lipgloss.Width(mark)
	avail := width - fixed
	if avail < 4 {
		avail = 4
	}
	if lipgloss.Width(subject) > avail {
		subject = ansi.Truncate(subject, avail-1, "…")
	}

	line := fmt.Sprintf("  %s %s  %s", opStyleKind.Render(kind), opStyleDim.Render(subject), mark)
	return lipgloss.NewStyle().Width(width).Render(line)
}

// renderGutterMessage puts a fixed-width gutter in the first column and the
// (possibly multi-line) body beside it, so continuation lines stay indented
// under the message text rather than wrapping back under the gutter.
func renderGutterMessage(gutter, body string) string {
	return lipgloss.JoinHorizontal(lipgloss.Top,
		lipgloss.NewStyle().Width(2).Render(gutter),
		" ",
		body,
	)
}

type commandResult struct {
	message    string
	quit       bool
	approve    *approveRequest
	cmd        tea.Cmd
	keepScroll bool
}
