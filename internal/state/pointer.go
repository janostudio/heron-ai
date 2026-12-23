package state

import (
	"path"
	"strings"
)

// PointerText renders the fixed pointer block that replaces snapshot injection.
//
// The state is a memory, and a memory replayed into every prompt is read as the
// current task's finding. That is not hypothetical: with the snapshot
// injected, a previous turn's verdict came back verbatim as the answer to a
// different question, and both teams that carry cross-turn work had to switch
// State off to stop it.
//
// The memory-tool pattern fixes the cause instead of the symptom: keep only a
// stable pointer in the prompt, and let the agent read the store on demand.
// The pointer is byte-stable for a given agent instance, so callers can mark
// it stable and keep it in the cached prefix. It names the directory and the
// rules for reading it; it never carries an entry.
func PointerText(agentID, flowSessionID, teamSessionID, teamID string) string {
	agentID = strings.TrimSpace(agentID)
	if agentID == "" {
		return ""
	}
	stateDir, err := instanceStateDir(strings.TrimSpace(flowSessionID), InstanceKey(flowSessionID, teamSessionID, teamID), agentID)
	if err != nil || stateDir == "" {
		stateDir = path.Join(".agents", "data", "sessions", "<flow_session_id>", "agent-state", "<instance>", agentID)
	}
	return `## Persistent State
Your state for this agent instance is a directory, not part of this prompt: ` + stateDir + `/
Call the State tool with action="list" (no field) to read the index: which
blocks exist, how many entries each has, whether anything is in_progress, and
how old each block is. Load one block (field=<name>) only when you need its
entries; when several blocks are needed, read them together in the same
response. A shared agent keeps one state per team session; an isolated
instance has its own, separate from other instances.

- State is a memory, not the result of the current task. Verify before reusing it.
- Judge a block by its updated_at and by the goal: a block written for another
  task is stale, and must not be quoted as this task's outcome.
- Keep entries short (one sentence each); put long reports in records or files.
  Every block has a character and entry limit, and a write that does not fit is
  rejected instead of trimming existing entries.
- When the task changes, overwrite the goal (action="add" or action="update",
  field="goal") and clear the blocks that no longer apply (action="clear"),
  instead of layering a new task on the old one.
- next_steps carries the todo lifecycle: pending -> in_progress -> completed.
  Only one entry may be in_progress at a time. Clear or remove entries you no
  longer need.
- Always list a block before update or remove: entry ids must be re-read from
  the current list.
- Never write a turn's final answer here: the session already carries it.`
}
