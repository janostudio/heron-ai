package flow

import (
	"context"
	"fmt"
	"strings"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// maxReadFiles bounds the ledger: it rides the prompt every turn, and the file
// a model needs next is almost always among the most recent ones.
const maxReadFiles = 20

type readFileEntry struct {
	path     string
	revision string
	written  bool
}

// ReadFilesLedger lists the workspace files this team session has already
// opened, newest last, with the revision the last call left behind. It is
// rebuilt every turn and injected as a non-compressible block so a compacted
// conversation still knows what it has read instead of re-reading the same
// files from scratch.
func (r *Runtime) ReadFilesLedger(ctx context.Context, sessionID, teamSessionID string) string {
	if r == nil || strings.TrimSpace(sessionID) == "" {
		return ""
	}
	events, err := r.replayFlowEvents(ctx, sessionID)
	if err != nil {
		return ""
	}
	index := map[string]int{}
	var entries []readFileEntry
	for _, event := range events {
		if event.Type != types.EventToolCallCompleted {
			continue
		}
		if strings.TrimSpace(teamSessionID) != "" && event.TeamSessionID != "" && event.TeamSessionID != teamSessionID {
			continue
		}
		tool := payloadString(event.Payload, "tool_name")
		if tool != "Read" && tool != "Write" {
			continue
		}
		file := strings.TrimSpace(payloadString(event.Payload, "file"))
		if file == "" {
			continue
		}
		entry := readFileEntry{
			path:     file,
			revision: payloadString(event.Payload, "revision"),
			written:  tool == "Write",
		}
		if at, ok := index[file]; ok {
			entry.written = entries[at].written || entry.written
			entries[at] = entry
			continue
		}
		index[file] = len(entries)
		entries = append(entries, entry)
	}
	if len(entries) == 0 {
		return ""
	}
	if len(entries) > maxReadFiles {
		entries = entries[len(entries)-maxReadFiles:]
	}
	lines := make([]string, 0, len(entries)+1)
	lines = append(lines,
		"Already opened in this session (newest last). Do not open a file again only because earlier context was compacted; read it when you expect it changed or need an earlier slice, and a revision listed here is valid as Write base_revision.")
	for _, entry := range entries {
		action := "read"
		if entry.written {
			action = "written"
		}
		line := fmt.Sprintf("- %s (%s", entry.path, action)
		if entry.revision != "" {
			line += ", revision " + entry.revision
		}
		line += ")"
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}
