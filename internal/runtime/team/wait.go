package team

import "sort"

// callWait explains why a scheduled call started when it did. It travels on the
// call-start event and the scheduling log, so a turn that serialised shows
// which dependency or which sibling held each call back.
type callWait struct {
	// Reason is "dependency" (an earlier call had not finished) or
	// "parallel_slots" (every parallel slot was held by a running call). Empty
	// means the call started on the first pass with nothing ahead of it.
	Reason string `json:"reason,omitempty"`
	// BlockedBy names what the call waited on in its last waiting pass: the
	// unfinished dependencies, or the calls holding the slots.
	BlockedBy []string `json:"blocked_by,omitempty"`
	// WaitedMs is the time from the team turn's first scheduling pass to this
	// call's start.
	WaitedMs int64 `json:"waited_ms,omitempty"`
}

// pendingWaits reports why each call that is not running cannot start: the
// unfinished dependencies when there are any, otherwise the running calls that
// hold the parallel slots.
func pendingWaits(state *runState, inFlight map[string]bool) map[string]callWait {
	remaining := state.remainingSnapshot()
	out := make(map[string]callWait, len(remaining))
	running := make([]string, 0, len(inFlight))
	for name := range inFlight {
		running = append(running, name)
	}
	sort.Strings(running)
	for name, configured := range remaining {
		if inFlight[name] {
			continue
		}
		if deps := state.pendingDependencies(configured); len(deps) > 0 {
			out[name] = callWait{Reason: "dependency", BlockedBy: deps}
			continue
		}
		if len(running) > 0 {
			out[name] = callWait{Reason: "parallel_slots", BlockedBy: append([]string(nil), running...)}
		}
	}
	return out
}
