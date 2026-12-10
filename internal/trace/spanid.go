package trace

import "fmt"

// The span ids are built here, in one place, because two very different readers
// have to agree on them: the assembler names the units of work, and a log line
// names the unit it happened in. If each side derived its own id, a grep for a span
// would return nothing and the log would look unrelated to the trace.
//
// The shape is "<agent turn>:<what>", where an agent turn is the call turn id the
// event header already carries.

// AgentSpanID is one CallTurn: the unit an Agent runs inside.
func AgentSpanID(callTurnID string) string {
	return callTurnID
}

// ModelSpanID is one model round inside an agent turn.
func ModelSpanID(agentSpanID string, round int) string {
	if agentSpanID == "" {
		return ""
	}
	return fmt.Sprintf("%s:round:%d", agentSpanID, round)
}

// ToolSpanID is one tool call inside an agent turn.
func ToolSpanID(agentSpanID, toolCallID string) string {
	if agentSpanID == "" || toolCallID == "" {
		return ""
	}
	return fmt.Sprintf("%s:%s", agentSpanID, toolCallID)
}
