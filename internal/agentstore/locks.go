package agentstore

import "sync"

// AgentStateLocks is a non-blocking lock set keyed by "agentID/block" (see
// Store.withBlockLock). It serializes whole load-merge-save cycles on one
// state block: two instances editing different blocks do not contend, and two
// writers on the same block do not interleave.
//
// It does not serialize turns. Multiple instances of the same agent share one
// state directory, so their turns can run concurrently; they collide only on
// the same block, and the loser gets a busy error instead of waiting.
type AgentStateLocks struct {
	locks sync.Map // key -> *sync.Mutex
}

// NewAgentStateLocks creates an empty lock set.
func NewAgentStateLocks() *AgentStateLocks {
	return &AgentStateLocks{}
}

// TryLock acquires the agent's turn lock. It returns the unlock function and
// true when acquired; (nil, false) when another turn of the agent is in
// flight. A nil lock set never blocks (locking is disabled).
func (l *AgentStateLocks) TryLock(agentID string) (func(), bool) {
	if l == nil {
		return func() {}, true
	}
	stored, _ := l.locks.LoadOrStore(agentID, &sync.Mutex{})
	agentMu := stored.(*sync.Mutex)
	if !agentMu.TryLock() {
		return nil, false
	}
	return agentMu.Unlock, true
}
