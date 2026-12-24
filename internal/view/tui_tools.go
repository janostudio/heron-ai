package view

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ===== Fold, find, open, attach, drafts =====

func (m *TUIModel) toggleFold() {
	m.folded = !m.folded
	m.renderMessages()
	m.viewport.GotoBottom()
	if m.folded {
		m.addMessage(DisplayMessage{Role: RoleSystem, Content: "Process folded — tool calls and tool-only steps are hidden. Run /fold to expand.", Timestamp: time.Now()})
		return
	}
	m.addMessage(DisplayMessage{Role: RoleSystem, Content: "Process expanded.", Timestamp: time.Now()})
}

func (m *TUIModel) jumpToMessage(index int) {
	if index < 0 || index >= len(m.messages) {
		return
	}
	m.renderMessages()
	if index < len(m.msgLineOffsets) {
		offset := m.msgLineOffsets[index]
		if offset > 0 {
			offset--
		}
		m.viewport.SetYOffset(offset)
	}
}

func (m *TUIModel) findNext(query string) string {
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" {
		return "Usage: /find <text>"
	}
	total := 0
	found := -1
	for index, message := range m.messages {
		// System/usage lines are the TUI's own notices (a previous match hint
		// quotes the query); matching them would jump to the notice, not content.
		if message.Role == RoleSystem || message.Role == RoleUsage {
			continue
		}
		if strings.Contains(strings.ToLower(message.Content), query) {
			total++
			if found < 0 && index > m.findCursor {
				found = index
			}
		}
	}
	if total == 0 {
		return fmt.Sprintf("No match for %q.", query)
	}
	if found < 0 {
		m.findCursor = 0
		for index, message := range m.messages {
			if message.Role == RoleSystem || message.Role == RoleUsage {
				continue
			}
			if strings.Contains(strings.ToLower(message.Content), query) {
				found = index
				break
			}
		}
	} else {
		m.findCursor = found
	}
	m.jumpToMessage(found)
	return fmt.Sprintf("Match at message %d of %d (run /find %s again for the next).", found+1, len(m.messages), query)
}

func (m *TUIModel) jumpToNextAnswer() string {
	answers := make([]int, 0)
	for index, message := range m.messages {
		if message.Role == RoleAssistant {
			answers = append(answers, index)
		}
	}
	if len(answers) == 0 {
		return "No answers in the transcript yet."
	}
	target := answers[0]
	for _, index := range answers {
		if index > m.answerCursor {
			target = index
			break
		}
	}
	if target <= m.answerCursor && m.answerCursor >= answers[len(answers)-1] {
		target = answers[0]
	}
	m.answerCursor = target
	m.jumpToMessage(target)
	excerpt := truncateRunes(strings.TrimSpace(m.messages[target].Content), 60)
	return fmt.Sprintf("Answer at message %d: %s", target+1, excerpt)
}

// previewFile renders the head of a file into the transcript. The TUI stays in
// the alternate screen, so opening a pager would tear down the conversation.
func (m *TUIModel) previewFile(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return "Usage: /open <path>"
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Sprintf("Open failed: %v", err)
	}
	if len(data) == 0 {
		return fmt.Sprintf("%s is empty.", path)
	}
	if strings.Contains(string(data[:minIntLocal(len(data), 8000)]), "\x00") {
		return fmt.Sprintf("%s looks like a binary file (%d bytes).", path, len(data))
	}
	const maxLines = 120
	lines := strings.Split(string(data), "\n")
	truncated := false
	if len(lines) > maxLines {
		lines = lines[:maxLines]
		truncated = true
	}
	out := strings.Join(lines, "\n")
	if len(out) > 24000 {
		out = out[:24000]
		truncated = true
	}
	header := fmt.Sprintf("── %s (%d bytes) ──", path, len(data))
	if truncated {
		header = fmt.Sprintf("── %s (%d bytes, truncated) ──", path, len(data))
	}
	return header + "\n" + out
}

func minIntLocal(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func (m *TUIModel) addAttachment(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return "Usage: /attach <path>"
	}
	if _, err := os.Stat(path); err != nil {
		return fmt.Sprintf("Attach failed: %v", err)
	}
	m.attachPaths = append(m.attachPaths, path)
	return fmt.Sprintf("Attached %s — it goes with the next message (/attach with no path lists, /drop clears).", path)
}

// Draft storage: per-session half-typed input survives a switch or an exit.
const tuiDraftRelPath = ".agents/data/tui-drafts.json"

func draftPath() string {
	if p := os.Getenv("HERON_TUI_DRAFT_FILE"); p != "" {
		return p
	}
	return tuiDraftRelPath
}

func loadDrafts() map[string]string {
	out := map[string]string{}
	data, err := os.ReadFile(draftPath())
	if err != nil {
		return out
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return map[string]string{}
	}
	return out
}

func (m *TUIModel) draftKey() string {
	if strings.TrimSpace(m.sessionID) == "" {
		return "_new"
	}
	return m.sessionID
}

func (m *TUIModel) saveDraft() {
	text := m.textarea.Value()
	drafts := loadDrafts()
	if strings.TrimSpace(text) == "" {
		delete(drafts, m.draftKey())
	} else {
		drafts[m.draftKey()] = text
	}
	if err := os.MkdirAll(filepath.Dir(draftPath()), 0o755); err != nil {
		return
	}
	if data, err := json.Marshal(drafts); err == nil {
		_ = os.WriteFile(draftPath(), append(data, '\n'), 0o644)
	}
}

func (m *TUIModel) restoreDraft() {
	drafts := loadDrafts()
	if text, ok := drafts[m.draftKey()]; ok {
		m.textarea.SetValue(text)
	}
}

// LoadDraft restores the half-typed input saved for this session. It is called
// by the entry point after the session id is known.
func (m *TUIModel) LoadDraft() { m.restoreDraft() }
