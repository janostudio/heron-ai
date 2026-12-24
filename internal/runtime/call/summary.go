package call

import (
	"encoding/json"
	"strings"
)

// recordSummaryLimit bounds the one-line summary stored on a record. The full
// text stays in Data; the summary is what the model context prints before it.
const recordSummaryLimit = 200

// recordSummary builds the short human-readable summary for a call record. A
// JSON reply contributes its own reply/summary/description field when it has
// one; anything else falls back to a single line capped at recordSummaryLimit.
func recordSummary(text string) string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "{") {
		var object map[string]any
		if err := json.Unmarshal([]byte(trimmed), &object); err == nil {
			for _, key := range []string{"reply", "summary", "description", "reason", "message"} {
				if value, ok := object[key].(string); ok && strings.TrimSpace(value) != "" {
					trimmed = strings.TrimSpace(value)
					break
				}
			}
		}
	}
	oneLine := strings.Join(strings.Fields(trimmed), " ")
	runes := []rune(oneLine)
	if len(runes) <= recordSummaryLimit {
		return oneLine
	}
	return string(runes[:recordSummaryLimit]) + "…"
}
