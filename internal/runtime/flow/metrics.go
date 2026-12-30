package flow

import "github.com/heron-ai/heron-engine/internal/metrics"

// Metric names this package publishes.
//
// They are constants rather than literals at the call sites so a dashboard and
// the code cannot drift apart, and so the set is greppable in one place.
const (
	metricTurnsStarted   = "turns_started_total"
	metricTurnsFinished  = "turns_finished_total"
	metricTurnsInflight  = "turns_inflight_current"
	metricWakeupsFired   = "wakeups_fired_total"
	metricWakeupResched  = "wakeup_reschedules_total"
	metricWakeupsPending = "wakeups_pending_current"
	// Event deliveries: one per delivery, split by outcome. The metric model
	// is a flat name-to-counter map, so the outcome lives in the name.
	metricEventsReceived  = "events_received_total"
	metricEventsDuplicate = "events_duplicate_total"
	metricEventsFiltered  = "events_filtered_total"
	// One per claimed cron occurrence, whatever the turn's outcome. A claim
	// that lost the race is not counted: it did no work.
	metricCronFires = "cron_fires_total"
	// Earliest next occurrence across enabled crons, as a Unix timestamp; 0
	// when there is nothing scheduled.
	metricCronNextFire = "cron_next_fire_timestamp_seconds"
	// 1 while this process holds the cron leader lock, 0 otherwise.
	metricCronLeaderHeld = "cron_leader_held"
	// Waiting for a Team instance execution slot (acquireTeamSlot), in
	// milliseconds, and how many waits were counted. Only a dispatch that
	// actually waited contributes: an uncontended acquisition adds neither.
	metricTeamSlotWaitMS    = "team_slot_wait_ms_total"
	metricTeamSlotWaitCount = "team_slot_wait_count_total"
	// Task dispatches refused because the session held
	// max_active_team_sessions active instances.
	metricTaskSessionRejected = "task_session_rejected_total"
	// Cost attribution folded per TeamTurn: wall-clock milliseconds, model
	// rounds, tool calls and tokens. Observation only — no limit reads them.
	metricTeamTurnDurationMS = "team_turn_duration_ms_total"
	metricModelRounds        = "model_rounds_total"
	metricToolCalls          = "tool_calls_total"
	metricTokensInput        = "tokens_input_total"
	metricTokensOutput       = "tokens_output_total"
)

// trackTurn counts a turn from entry to return.
//
// It returns the function to defer, rather than a defer inside itself, because
// the caller owns the return paths: a turn refused by validation still counts
// as attempted, and the in-flight gauge has to come back down on every one of
// them.
func trackTurn() func() {
	metrics.Inc(metricTurnsStarted)
	metrics.Add(metricTurnsInflight, 1)
	return func() {
		metrics.Add(metricTurnsInflight, -1)
		metrics.Inc(metricTurnsFinished)
	}
}
