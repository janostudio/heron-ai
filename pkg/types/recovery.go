package types

import (
	"context"
	"errors"
	"time"
)

// Errors a recovery refusal can be classified by, so a caller can tell "your
// request was malformed" apart from "the session is in a state that forbids it".
var (
	// ErrReplayBlocked refuses a retry whose Team turn would re-execute a
	// command or webhook that did not opt into replay.
	ErrReplayBlocked = errors.New("retry not allowed")
	// ErrUnfinishedExecution refuses new input while an earlier turn was never
	// finished. Recovering or undoing that turn is the only way forward.
	ErrUnfinishedExecution = errors.New("session has an unfinished execution")
)

// RecoveryAction is explicit because a crashed call must never be
// re-executed implicitly during ordinary session replay.
type RecoveryAction string

const (
	RecoveryInspect RecoveryAction = "inspect"
	RecoveryWait    RecoveryAction = "wait"
	RecoveryRetry   RecoveryAction = "retry"
	// RecoveryCoordinate resumes at the entry Team so it can decide what to do
	// about the interrupted execution, instead of replaying it.
	RecoveryCoordinate RecoveryAction = "coordinate"
)

// RecoveryRequest is submitted after inspecting interrupted executions.
//
// TargetTurnID may be a TeamTurnID or CallTurnID. V1 retries the containing
// Team as a unit, never an individual side-effecting call.
type RecoveryRequest struct {
	Action                RecoveryAction `json:"action"`
	TargetTurnID          string         `json:"target_turn_id,omitempty"`
	Input                 string         `json:"input,omitempty"`
	Reason                string         `json:"reason,omitempty"`
	AllowSideEffectReplay bool           `json:"allow_side_effect_replay,omitempty"`
}

// InterruptedExecution describes a started execution that has no matching
// completed event in session.jsonl. It is a recovery signal, not a checkpoint.
type InterruptedExecution struct {
	Kind       string `json:"kind"` // flow_turn | team_turn | call_turn
	FlowTurnID string `json:"flow_turn_id,omitempty"`
	TeamID     string `json:"team_id,omitempty"`
	// TeamSessionID names the instance that was interrupted. Recovery targets
	// the instance, not the Team: a still-running sibling of the same Team must
	// not be resumed (or reported) twice.
	TeamSessionID string    `json:"team_session_id,omitempty"`
	TeamTurnID    string    `json:"team_turn_id,omitempty"`
	CallID        string    `json:"call_id,omitempty"`
	CallTurnID    string    `json:"call_turn_id,omitempty"`
	CallType      CallType  `json:"call_type,omitempty"`
	Attempt       int       `json:"attempt"`
	RecoveryOf    string    `json:"recovery_of,omitempty"`
	StartedSeq    int64     `json:"started_seq,omitempty"`
	StartedAt     time.Time `json:"started_at,omitempty"`
	Input         string    `json:"input,omitempty"`
	CallerTeam    string    `json:"caller_team,omitempty"`
	StartedEvent  string    `json:"started_event"`
	SafeToRetry   bool      `json:"safe_to_retry"`
	RetryReason   string    `json:"retry_reason,omitempty"`
}

type RecoveryStatus struct {
	Session         FlowSession            `json:"session"`
	Interrupted     []InterruptedExecution `json:"interrupted,omitempty"`
	RecoveryHistory []RecoveryEvent        `json:"recovery_history,omitempty"`
	// Running says this process is running a turn for the session right now.
	// Without it a caller cannot tell "nothing interrupted" from "busy" — both
	// return an empty Interrupted list, and the page needs the difference to
	// decide whether a started-but-unfinished turn is a leftover or the turn in
	// front of it.
	Running bool `json:"running"`
}

type RecoveryEvent struct {
	Seq          int64          `json:"seq"`
	EventID      string         `json:"event_id"`
	Status       string         `json:"status"` // requested | completed | failed | abandoned
	Action       RecoveryAction `json:"action"`
	TargetTurnID string         `json:"target_turn_id,omitempty"`
	Attempt      int            `json:"attempt,omitempty"`
	Reason       string         `json:"reason,omitempty"`
	CreatedAt    time.Time      `json:"created_at"`
}

// RecoveryFlag is the per-session recovery summary a session list row carries:
// whether this process is running the session, and whether a previous run left
// an unfinished execution behind. It is the row-sized form of RecoveryStatus.
type RecoveryFlag struct {
	Running     bool `json:"running,omitempty"`
	Interrupted bool `json:"interrupted,omitempty"`
	Count       int  `json:"count,omitempty"`
}

// RecoveryFlagRuntime is optional on top of FlowRuntime: the batch form of the
// recovery question, so a list of rows does not cost one recovery read per row.
type RecoveryFlagRuntime interface {
	RecoveryFlags(ctx context.Context, sessionIDs []string) map[string]RecoveryFlag
}

// RecoveryRuntime is optional on top of FlowRuntime. It keeps normal chat
// APIs small while exposing explicit crash recovery to operators and UIs.
type RecoveryRuntime interface {
	RecoveryStatus(ctx context.Context, sessionID string) (RecoveryStatus, error)
	Recover(ctx context.Context, sessionID string, req RecoveryRequest) (FlowTurnResult, error)
}

// InterruptedReconciler marks the executions a previous process left behind.
//
// Without it, a restart leaves the session at whatever status the dead process
// wrote last — "running" — and every reader (list, page, recovery endpoint)
// draws its own conclusion from that. Marking once at startup turns it into a
// state a person can act on.
type InterruptedReconciler interface {
	ReconcileInterrupted(ctx context.Context, sessionIDs []string) int
}
