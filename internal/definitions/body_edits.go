package definitions

import (
	"fmt"
	"strings"
)

// bodyEditsKey is the spec directive that carries partial body replacements.
//
// It is a writer directive like body itself: it is read before the merge and
// sanitizeAgentSpec drops it, so it never becomes a frontmatter field.
const bodyEditsKey = "body_edits"

// bodyEdit is one exact replacement in an agent's markdown body.
type bodyEdit struct {
	OldText string
	NewText string
}

// parseBodyEdits decodes and validates spec.body_edits.
//
// Every rejection names the offending index and field: the model's next action
// is to resend the list with that entry fixed, and an error that only says
// "invalid spec" leaves it guessing which of several edits it got wrong.
func parseBodyEdits(raw any) ([]bodyEdit, error) {
	items, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("spec.%s must be a list of {old_text, new_text} objects", bodyEditsKey)
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("spec.%s must contain at least one edit", bodyEditsKey)
	}
	edits := make([]bodyEdit, 0, len(items))
	for i, item := range items {
		entry, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("spec.%s[%d] must be an object with old_text and new_text", bodyEditsKey, i)
		}
		for key := range entry {
			if key != "old_text" && key != "new_text" {
				// A misspelled key would otherwise be ignored and the edit would
				// silently do something different from what was asked.
				return nil, fmt.Errorf("spec.%s[%d]: unsupported field %q (only old_text and new_text are accepted)", bodyEditsKey, i, key)
			}
		}
		oldText, ok := entry["old_text"].(string)
		if !ok || oldText == "" {
			return nil, fmt.Errorf("spec.%s[%d].old_text is required and must be a non-empty string", bodyEditsKey, i)
		}
		newRaw, present := entry["new_text"]
		if !present {
			return nil, fmt.Errorf("spec.%s[%d].new_text is required (use an empty string to delete the matched text)", bodyEditsKey, i)
		}
		newText, ok := newRaw.(string)
		if !ok {
			return nil, fmt.Errorf("spec.%s[%d].new_text must be a string", bodyEditsKey, i)
		}
		edits = append(edits, bodyEdit{OldText: oldText, NewText: newText})
	}
	return edits, nil
}

// applyBodyEdits applies the edits in order to the current body.
//
// Each edit is checked against the text produced by the edits before it, so a
// later edit may target text an earlier one introduced. old_text must occur
// exactly once at the moment its edit runs: zero matches means the edit is
// stale or not verbatim, and two matches would make the result depend on an
// arbitrary choice. Both are refused before anything is written — the same
// contract Write's edit mode uses, so a model has one rule to remember for
// both.
func applyBodyEdits(body string, edits []bodyEdit, agentName string) (string, error) {
	current := body
	for i, edit := range edits {
		count := countOverlapping(current, edit.OldText)
		switch count {
		case 0:
			return "", fmt.Errorf(
				"spec.%s[%d].old_text does not match the %q body: pass text that appears verbatim, or pass the full body via spec.body",
				bodyEditsKey, i, agentName)
		case 1:
			current = strings.Replace(current, edit.OldText, edit.NewText, 1)
		default:
			return "", fmt.Errorf(
				"spec.%s[%d].old_text matches %d times in the %q body: include more surrounding text so it matches exactly once",
				bodyEditsKey, i, count, agentName)
		}
	}
	return current, nil
}

// countOverlapping counts every starting position where sub occurs in text.
//
// strings.Count only counts non-overlapping matches, so "aaa" would report one
// occurrence of "aa" even though replacing "the" occurrence would be ambiguous.
// Uniqueness is a question about positions, so the scan advances by one.
func countOverlapping(text, sub string) int {
	if sub == "" {
		return 0
	}
	count := 0
	for from := 0; from+len(sub) <= len(text); {
		offset := strings.Index(text[from:], sub)
		if offset < 0 {
			break
		}
		count++
		from += offset + 1
	}
	return count
}
