// Package agentstore carries the coordination pieces that live alongside
// Agent turns: inserted spawned child calls, per-agent-instance state locks,
// and the call record registry. It does not store Agent definitions; those
// live in internal/config and internal/definitions.
package agentstore
