package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// LogsToolName is the model-facing name of the read-only log tool.
const LogsToolName = "Logs"

// LogsTool reads the engine's own log file for one day and filters it down to the
// lines that explain a turn.
//
// The log lives under the runtime data directory, which every workspace tool is
// refused access to (it holds other sessions' transcripts). A dedicated tool is
// the supported way in: it can filter by session, and it never exposes a path.
type LogsTool struct {
	files storage.FileStore
}

// NewLogsTool builds the tool over the same FileStore the logger writes through.
func NewLogsTool(files storage.FileStore) *LogsTool {
	return &LogsTool{files: files}
}

func (t *LogsTool) Name() string { return LogsToolName }

func (t *LogsTool) Description() string {
	return "Read the engine's own log for one day and filter it: by level, by this conversation's " +
		"session id, or by a substring. The log carries what the event stream does not — transport " +
		"errors, retries, compaction, budget checks — so it is where a failure that never became a " +
		"turn event shows up. Defaults to the current session; scope=all widens it to every session " +
		"in this workspace, which is what a periodic review wants."
}

func (t *LogsTool) NeedsApproval() bool { return false }

func (t *LogsTool) Execution() types.ToolExecutionSpec {
	return types.ToolExecutionSpec{Class: types.ToolReadOnly}
}

func (t *LogsTool) Parameters() map[string]any {
	return map[string]any{
		"date": map[string]any{
			"type":        "string",
			"description": "Day to read as YYYY-MM-DD. Default: today. Logs are split by day, not by session.",
		},
		"scope": map[string]any{
			"type": "string",
			"enum": []string{"session", "all"},
			"description": "session = only lines carrying this conversation's flow_session_id (the default); " +
				"all = every session in this workspace, for a periodic review.",
		},
		"session_id": map[string]any{
			"type":        "string",
			"description": "Optional; must be the current session when set. Present so a caller that already has the id can pass it.",
		},
		"level": map[string]any{
			"type":        "string",
			"enum":        []string{"debug", "info", "warn", "error"},
			"description": "Minimum level to include. Default info: debug lines exist only when the workspace asked for debug logging.",
		},
		"span_id": map[string]any{
			"type": "string",
			"description": "Only lines written inside this span. A span id is what Record(layer=trace) and " +
				"GET /api/sessions/{id}/trace report as a span's id, so this is how one line of a log is tied " +
				"to the unit of work it happened in.",
		},
		"contains": map[string]any{
			"type":        "string",
			"description": "Only lines whose raw text contains this substring, case-insensitive.",
		},
		"limit": map[string]any{
			"type":        "integer",
			"description": "How many of the most recent matching lines to return. Default 100, maximum 500.",
		},
	}
}

func (t *LogsTool) Execute(ctx context.Context, params map[string]any) (*types.ToolResult, error) {
	if t == nil || t.files == nil {
		return &types.ToolResult{Success: false, Error: "logs tool is not configured"}, nil
	}
	scope, _ := types.ToolScopeFromContext(ctx)
	scopeName := strings.TrimSpace(stringParam(params, "scope"))
	if scopeName == "" {
		scopeName = "session"
	}
	asked := strings.TrimSpace(stringParam(params, "session_id"))
	if asked != "" && scope.FlowSessionID != "" && asked != scope.FlowSessionID {
		return &types.ToolResult{Success: false, Error: fmt.Sprintf(
			"this tool reads the session it runs in (%s), not %s; use scope=all for a workspace-wide read",
			scope.FlowSessionID, asked)}, nil
	}
	if scopeName == "session" && scope.FlowSessionID == "" {
		return &types.ToolResult{Success: false, Error: "logs tool is only available inside a Flow session context"}, nil
	}

	day := strings.TrimSpace(stringParam(params, "date"))
	if day == "" {
		day = time.Now().UTC().Format("2006-01-02")
	}
	level := strings.TrimSpace(stringParam(params, "level"))
	if level == "" {
		level = "info"
	}
	limit := numberParam(params, "limit")
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	contains := strings.ToLower(strings.TrimSpace(stringParam(params, "contains")))
	spanID := strings.TrimSpace(stringParam(params, "span_id"))

	raw, err := t.files.Read(path.Join(".agents", "data", "logs", day+".log"))
	if err != nil {
		return &types.ToolResult{Success: false, Error: fmt.Sprintf(
			"no log for %s in this workspace (logs exist only for days the engine ran, and only where it could write)", day)}, nil
	}

	minRank := levelRank(level)
	lines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	matched := make([]map[string]any, 0, limit)
	total := 0
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			// A partially written line is still evidence — it is what a crash
			// leaves behind — so it is kept as text rather than dropped. It still
			// has to pass the same filters, or "session only" would leak a line
			// that cannot even prove whose it was.
			if contains != "" && !strings.Contains(strings.ToLower(line), contains) {
				continue
			}
			if spanID != "" && !strings.Contains(line, spanID) {
				continue
			}
			if scopeName == "session" && !strings.Contains(line, scope.FlowSessionID) {
				continue
			}
			matched = appendCapped(matched, map[string]any{"raw": line}, limit)
			total++
			continue
		}
		if levelRank(fmt.Sprint(entry["level"])) < minRank {
			continue
		}
		if scopeName == "session" && fmt.Sprint(entry["flow_session_id"]) != scope.FlowSessionID {
			continue
		}
		if spanID != "" && fmt.Sprint(entry["span_id"]) != spanID {
			continue
		}
		if contains != "" && !strings.Contains(strings.ToLower(line), contains) {
			continue
		}
		total++
		matched = appendCapped(matched, entry, limit)
	}

	out := map[string]any{
		"date":      day,
		"scope":     scopeName,
		"min_level": level,
		"span_id":   spanID,
		"matched":   total,
		"returned":  len(matched),
		"truncated": total > len(matched),
		"lines":     matched,
	}
	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return &types.ToolResult{Success: false, Error: err.Error()}, nil
	}
	return &types.ToolResult{Success: true, Content: string(data)}, nil
}

// appendCapped keeps the newest `limit` entries while scanning forwards.
func appendCapped(entries []map[string]any, entry map[string]any, limit int) []map[string]any {
	if len(entries) < limit {
		return append(entries, entry)
	}
	copy(entries, entries[1:])
	entries[len(entries)-1] = entry
	return entries
}

func levelRank(level string) int {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		return 0
	case "info":
		return 1
	case "warn", "warning":
		return 2
	case "error":
		return 3
	default:
		return 1
	}
}
