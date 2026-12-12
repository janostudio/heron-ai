package flow

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/agent"
	"github.com/heron-ai/heron-engine/internal/eval"
	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// Recall takes back the latest user turn: the conversation is rebuilt without
// it and the reader stops seeing it.
//
// It writes one tombstone event and then clears the caches that would otherwise
// rebuild the turn (transcript, checkpoint) or wake it up again (mailbox,
// wake-up). Side effects are not undone — files written, state saved and records
// published stay — because there is nothing to restore them from, and pretending
// otherwise would be worse than saying so.
//
// Only the latest user turn is accepted: recalling a turn in the middle leaves
// every later turn standing on something that no longer exists.
func (r *Runtime) RecallTurn(ctx context.Context, sessionID string, req types.FlowTurnRecallRequest) (types.FlowTurnRecallResult, error) {
	if r == nil || r.sessions == nil {
		return types.FlowTurnRecallResult{}, types.ErrRecallSessionNotFound
	}
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(req.FlowTurnID) == "" {
		return types.FlowTurnRecallResult{}, types.ErrRecallTurnNotFound
	}

	session, err := r.loadSession(ctx, sessionID)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return types.FlowTurnRecallResult{}, types.ErrRecallSessionNotFound
		}
		return types.FlowTurnRecallResult{}, err
	}

	facts, err := recallFacts(ctx, r, sessionID)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return types.FlowTurnRecallResult{}, types.ErrRecallSessionNotFound
		}
		return types.FlowTurnRecallResult{}, err
	}
	events := facts.Events
	if len(events) == 0 {
		return types.FlowTurnRecallResult{}, types.ErrRecallSessionNotFound
	}

	// A retry of an accepted recall answers with what the first attempt wrote.
	if id := strings.TrimSpace(req.RecallID); id != "" {
		if existing, ok := existingRecall(events, id); ok {
			return *existing, nil
		}
	}

	target := findFlowTurn(facts.FlowTurns, req.FlowTurnID)
	if target == nil {
		return types.FlowTurnRecallResult{}, types.ErrRecallTurnNotFound
	}
	if target.Origin != "" && target.Origin != "user" {
		return types.FlowTurnRecallResult{}, types.ErrRecallNotUserTurn
	}
	// A turn recalled earlier is no longer the latest anything: the candidate is
	// the most recent user turn that still exists, which is what makes two
	// recalls in a row work.
	alreadyRecalled := agent.RecalledTurnIDs(events)
	if latest := latestUserTurn(facts.FlowTurns, alreadyRecalled); latest != target.FlowTurnID {
		return types.FlowTurnRecallResult{}, types.ErrRecallNotLatest
	}
	if target.FinishedAt.IsZero() {
		return types.FlowTurnRecallResult{}, types.ErrRecallRunning
	}
	if r.isTurnRunning(sessionID) {
		return types.FlowTurnRecallResult{}, types.ErrRecallRunning
	}

	cascade := cascadeTurns(facts.FlowTurns, target.FlowTurnID)
	callTurnIDs, teamSessionCalls := recallCallTurns(facts.FlowTurns, cascade)

	// Work that outlives the turn: a dispatched Team, or a durable Tool task.
	// Either one would keep running (and wake the session) after everything the
	// reader sees has been removed.
	inCascade := make(map[string]bool, len(cascade))
	for _, id := range cascade {
		inCascade[id] = true
	}
	for i := range facts.FlowTurns {
		if !inCascade[facts.FlowTurns[i].FlowTurnID] {
			continue
		}
		for _, teamTurn := range facts.FlowTurns[i].TeamTurns {
			if teamTurn.FinishedAt.IsZero() {
				return types.FlowTurnRecallResult{}, types.ErrRecallRunning
			}
		}
	}
	if pending := r.pendingRecallTasks(ctx, sessionID, callTurnIDs); len(pending) > 0 {
		return types.FlowTurnRecallResult{}, types.ErrRecallRunning
	}
	if hasPendingApproval(events, cascade) {
		return types.FlowTurnRecallResult{}, types.ErrRecallPendingApproval
	}

	recalled := make(map[string]bool, len(cascade))
	for _, id := range cascade {
		recalled[id] = true
	}
	// A turn the summary already carries cannot be taken back: the messages
	// would go and the summary would stay, so the model would still know.
	if agent.CompactionCoversRecall(events, callTurnIDs, recalled) {
		return types.FlowTurnRecallResult{}, types.ErrRecallCompacted
	}

	recallID := strings.TrimSpace(req.RecallID)
	if recallID == "" {
		recallID = newRecallID()
	}
	recalledBy := strings.TrimSpace(req.RecalledBy)
	if recalledBy == "" {
		recalledBy = "api"
	}

	mailboxIDs := r.pendingRecallMailboxIDs(ctx, sessionID, recalled)
	wakeupIDs := r.pendingRecallWakeupIDs(sessionID, callTurnIDs)
	taskIDs := r.pendingRecallTaskIDs(ctx, sessionID, callTurnIDs)

	now := time.Now().UTC()
	payload := map[string]any{
		"recall_id":     recallID,
		"root_turn_id":  target.FlowTurnID,
		"flow_turn_ids": cascade,
		"call_turn_ids": callTurnIDs,
		"mailbox_ids":   mailboxIDs,
		"wakeup_ids":    wakeupIDs,
		"task_ids":      taskIDs,
		"recalled_at":   now.Format(time.RFC3339Nano),
		"recalled_by":   recalledBy,
		"reason":        strings.TrimSpace(req.Reason),
		// The text the page puts back in the composer travels with the tombstone:
		// a recall triggered from one tab has to fill another tab's box, and that
		// tab has no copy of the message.
		"draft": target.Input,
	}
	appended, err := r.sessions.Append(ctx, session.ID, storage.LayerFlow, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type:          types.EventTurnRecalled,
			FlowSessionID: session.ID,
			FlowTurnID:    target.FlowTurnID,
			CreatedAt:     now,
		},
		Payload: payload,
	})
	if err != nil {
		return types.FlowTurnRecallResult{}, err
	}

	result := types.FlowTurnRecallResult{
		RecallID:    recallID,
		Seq:         appended.Seq,
		FlowTurnIDs: cascade,
		Draft:       target.Input,
	}

	// From here on the record already says the turn is gone; the remaining steps
	// only clear the caches that would rebuild it. They are idempotent, and a
	// failure is reported rather than rolled back: a tombstone that says "this
	// turn is gone" must not be un-written because a cache delete failed.
	if err := r.killRecalledMailbox(ctx, session, target.FlowTurnID, recalled); err != nil {
		result.PendingCleanup = append(result.PendingCleanup, "mailbox: "+err.Error())
	}
	for _, wakeupID := range wakeupIDs {
		if err := r.CancelWakeup(ctx, session.ID, wakeupID); err != nil {
			result.PendingCleanup = append(result.PendingCleanup, "wakeup "+wakeupID+": "+err.Error())
		}
	}
	if err := r.ackRecalledTasks(ctx, sessionID, callTurnIDs); err != nil {
		result.PendingCleanup = append(result.PendingCleanup, "tasks: "+err.Error())
	}
	if err := r.invalidateRecalledRecords(ctx, sessionID, recalled); err != nil {
		result.PendingCleanup = append(result.PendingCleanup, "records: "+err.Error())
	}
	if err := r.pruneRecalledTranscripts(ctx, sessionID, teamSessionCalls); err != nil {
		result.PendingCleanup = append(result.PendingCleanup, "transcripts: "+err.Error())
	}
	if err := r.deleteRecalledCheckpoints(ctx, callTurnIDs); err != nil {
		result.PendingCleanup = append(result.PendingCleanup, "checkpoints: "+err.Error())
	}
	if len(result.PendingCleanup) > 0 {
		logging.Warn("turn recalled with cleanup pending", map[string]any{
			"flow_session_id": sessionID,
			"flow_turn_id":    target.FlowTurnID,
			"recall_id":       recallID,
			"pending":         strings.Join(result.PendingCleanup, "; "),
		})
	}
	return result, nil
}

// recallFactSource reads the session through the runtime's own stores: the
// observer then derives turns, causes and the graph exactly as the viewer does.
type recallFactSource struct {
	sessions storage.SessionWriter
	evidence storage.EvidenceStore
}

func (s recallFactSource) Events(ctx context.Context, flowSessionID string) ([]storage.SessionEvent, error) {
	replay, err := s.sessions.Replay(ctx, flowSessionID)
	if errors.Is(err, storage.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return replay.Events, nil
}

func (s recallFactSource) Records(ctx context.Context, flowSessionID string) ([]types.SharedRecord, error) {
	if s.evidence == nil {
		return nil, nil
	}
	records, err := s.evidence.List(ctx, flowSessionID, "")
	if errors.Is(err, storage.ErrNotFound) {
		return nil, nil
	}
	return records, err
}

func recallFacts(ctx context.Context, r *Runtime, sessionID string) (*eval.SessionFacts, error) {
	source := recallFactSource{sessions: r.sessions, evidence: r.evidence}
	return eval.NewObserver(source).Observe(ctx, sessionID)
}

func findFlowTurn(turns []eval.FlowTurnFact, flowTurnID string) *eval.FlowTurnFact {
	for i := range turns {
		if turns[i].FlowTurnID == flowTurnID {
			return &turns[i]
		}
	}
	return nil
}

func latestUserTurn(turns []eval.FlowTurnFact, recalled map[string]bool) string {
	for i := len(turns) - 1; i >= 0; i-- {
		if turns[i].Origin != "" && turns[i].Origin != "user" {
			continue
		}
		if recalled[turns[i].FlowTurnID] {
			continue
		}
		return turns[i].FlowTurnID
	}
	return ""
}

// cascadeTurns returns the root and every turn the record says it started, in
// first-seen order. The chain is what keeps a dispatch from leaving an orphan
// node behind.
func cascadeTurns(turns []eval.FlowTurnFact, root string) []string {
	children := make(map[string][]string, len(turns))
	for i := range turns {
		if cause := turns[i].CausedBy; cause != "" {
			children[cause] = append(children[cause], turns[i].FlowTurnID)
		}
	}
	out := []string{root}
	seen := map[string]bool{root: true}
	for i := 0; i < len(out); i++ {
		for _, child := range children[out[i]] {
			if seen[child] {
				continue
			}
			seen[child] = true
			out = append(out, child)
		}
	}
	return out
}

// recallCallTurns collects the agent calls the recalled turns ran, and the
// transcript identities they own. Both are needed: the first answers "did a
// summary already swallow this", the second answers "which caches to drop".
type transcriptIdentity struct {
	teamSessionID string
	teamID        string
	callID        string
}

func recallCallTurns(turns []eval.FlowTurnFact, cascade []string) ([]string, []transcriptIdentity) {
	recalled := make(map[string]bool, len(cascade))
	for _, id := range cascade {
		recalled[id] = true
	}
	var callTurnIDs []string
	var identities []transcriptIdentity
	seen := map[string]bool{}
	for i := range turns {
		if !recalled[turns[i].FlowTurnID] {
			continue
		}
		for _, teamTurn := range turns[i].TeamTurns {
			for _, call := range teamTurn.Calls {
				if call.CallTurnID != "" && !seen[call.CallTurnID] {
					seen[call.CallTurnID] = true
					callTurnIDs = append(callTurnIDs, call.CallTurnID)
				}
				if call.CallID == "" {
					continue
				}
				identities = append(identities, transcriptIdentity{
					teamSessionID: teamTurn.TeamSessionID,
					teamID:        teamTurn.TeamID,
					callID:        call.CallID,
				})
			}
		}
	}
	return callTurnIDs, identities
}

func hasPendingApproval(events []storage.SessionEvent, cascade []string) bool {
	recalled := make(map[string]bool, len(cascade))
	for _, id := range cascade {
		recalled[id] = true
	}
	pending := make(map[string]bool)
	for _, event := range events {
		if !recalled[event.FlowTurnID] {
			continue
		}
		requestID := payloadApprovalID(event.Payload)
		if requestID == "" {
			continue
		}
		switch event.Type {
		case types.EventApprovalRequested:
			pending[requestID] = true
		case types.EventApprovalResolved:
			delete(pending, requestID)
		}
	}
	return len(pending) > 0
}

func payloadApprovalID(payload map[string]any) string {
	if payload == nil {
		return ""
	}
	raw, ok := payload["approval"].(map[string]any)
	if !ok {
		return ""
	}
	if id, ok := raw["request_id"].(string); ok {
		return id
	}
	return ""
}

// pendingRecallTasks reports tasks that would keep working after the recall.
func (r *Runtime) pendingRecallTasks(ctx context.Context, sessionID string, callTurnIDs []string) []types.ToolTask {
	if r.tasks == nil || len(callTurnIDs) == 0 {
		return nil
	}
	owned := make(map[string]bool, len(callTurnIDs))
	for _, id := range callTurnIDs {
		owned[id] = true
	}
	tasks, err := r.tasks.List(ctx)
	if err != nil {
		return nil
	}
	var out []types.ToolTask
	for _, task := range tasks {
		if task.FlowSessionID != sessionID || !owned[task.CallTurnID] {
			continue
		}
		if task.Status == types.ToolTaskQueued || task.Status == types.ToolTaskRunning {
			out = append(out, task)
		}
	}
	return out
}

func (r *Runtime) pendingRecallTaskIDs(ctx context.Context, sessionID string, callTurnIDs []string) []string {
	tasks := r.pendingRecallTasks(ctx, sessionID, callTurnIDs)
	if len(tasks) == 0 {
		return nil
	}
	out := make([]string, 0, len(tasks))
	for _, task := range tasks {
		out = append(out, task.ID)
	}
	return out
}

// ackRecalledTasks retires finished tasks so the task ledger stops offering
// them to the next turn. There is nothing to cancel here: a queued or running
// task made the recall fail its checks earlier.
func (r *Runtime) ackRecalledTasks(ctx context.Context, sessionID string, callTurnIDs []string) error {
	if r.tasks == nil || len(callTurnIDs) == 0 {
		return nil
	}
	owned := make(map[string]bool, len(callTurnIDs))
	for _, id := range callTurnIDs {
		owned[id] = true
	}
	tasks, err := r.tasks.List(ctx)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil
		}
		return err
	}
	for _, task := range tasks {
		if task.FlowSessionID != sessionID || !owned[task.CallTurnID] || task.Acknowledged {
			continue
		}
		task.Acknowledged = true
		task.UpdatedAt = time.Now().UTC()
		if saveErr := r.tasks.Save(ctx, task); saveErr != nil {
			return saveErr
		}
	}
	return nil
}

func (r *Runtime) pendingRecallMailboxIDs(ctx context.Context, sessionID string, recalled map[string]bool) []string {
	box, err := r.loadMailbox(ctx, sessionID)
	if err != nil {
		return nil
	}
	var out []string
	for _, msg := range box {
		if msg.Status != types.MailboxPending || !recalled[msg.CauseFlowTurnID] {
			continue
		}
		out = append(out, msg.MessageID)
	}
	return out
}

// invalidateRecalledRecords retires the SharedRecords the recalled turn
// published. They are append-only, so "gone" is a new revision with an
// invalidated status rather than a delete — and every reader of
// loadHistoricalFlowRecords then sees a record set that no longer carries the
// recalled turn.
func (r *Runtime) invalidateRecalledRecords(ctx context.Context, sessionID string, recalled map[string]bool) error {
	if r.evidence == nil || len(recalled) == 0 {
		return nil
	}
	records, err := r.evidence.List(ctx, sessionID, "")
	if errors.Is(err, storage.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	for _, record := range records {
		if !recalled[record.Producer.FlowTurnID] || record.Status == types.RecordInvalidated {
			continue
		}
		next := record
		next.Revision = record.Revision + 1
		next.Status = types.RecordInvalidated
		next.CreatedAt = now
		if err := r.evidence.Publish(ctx, sessionID, next); err != nil {
			return err
		}
	}
	return nil
}

// killRecalledMailbox marks the recalled turn's unconsumed messages dead, so the
// scheduler cannot pick them up and run the turn again after it was taken back.
func (r *Runtime) killRecalledMailbox(ctx context.Context, session types.FlowSession, rootTurnID string, recalled map[string]bool) error {
	box, err := r.loadMailbox(ctx, session.ID)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil
		}
		return err
	}
	cause := types.FlowTurn{ID: rootTurnID}
	for _, msg := range box {
		if msg.Status != types.MailboxPending || !recalled[msg.CauseFlowTurnID] {
			continue
		}
		msg.Status = types.MailboxDead
		msg.UpdatedAt = time.Now().UTC()
		if err := r.appendMailboxEvent(ctx, types.EventMailboxMessageDead, session, cause, msg, map[string]any{}); err != nil {
			return err
		}
	}
	return nil
}

func (r *Runtime) pendingRecallWakeupIDs(sessionID string, callTurnIDs []string) []string {
	if len(callTurnIDs) == 0 {
		return nil
	}
	owned := make(map[string]bool, len(callTurnIDs))
	names := make(map[string]bool, len(callTurnIDs))
	for _, id := range callTurnIDs {
		owned[id] = true
		// call_turn_id is "<team_turn_id>:<call name>"; the wake-up record keeps
		// the call name alone.
		if cut := strings.LastIndex(id, ":"); cut >= 0 && cut+1 < len(id) {
			names[id[cut+1:]] = true
		}
	}
	var out []string
	for _, wakeup := range r.pendingWakeups() {
		if wakeup.FlowSessionID != sessionID {
			continue
		}
		if wakeup.CallID != "" && !names[wakeup.CallID] {
			continue
		}
		out = append(out, wakeup.ID)
	}
	return out
}

// pruneRecalledTranscripts deletes the cached conversations the recalled turn
// took part in. The next turn rebuilds them from the log, which is where the
// recalled turn is left out.
func (r *Runtime) pruneRecalledTranscripts(ctx context.Context, sessionID string, identities []transcriptIdentity) error {
	if r.transcripts == nil || len(identities) == 0 {
		return nil
	}
	pruner, ok := r.transcripts.(types.AgentTranscriptPruner)
	if !ok {
		return nil
	}
	ids := make([]string, 0, len(identities))
	seen := make(map[string]bool, len(identities))
	for _, identity := range identities {
		id := transcriptIDFor(sessionID, identity)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	_, err := pruner.Prune(ctx, ids)
	return err
}

// transcriptIDFor mirrors agent.transcriptID: the Team instance leads the key,
// and a call without one falls back to the Flow session and Team.
func transcriptIDFor(sessionID string, identity transcriptIdentity) string {
	if identity.callID == "" {
		return ""
	}
	if identity.teamSessionID != "" {
		return identity.teamSessionID + ":" + identity.callID
	}
	team := identity.teamID
	if team == "" {
		team = "flow"
	}
	return sessionID + ":" + team + ":" + identity.callID
}

func (r *Runtime) deleteRecalledCheckpoints(ctx context.Context, callTurnIDs []string) error {
	if r.checkpoints == nil || len(callTurnIDs) == 0 {
		return nil
	}
	owned := make(map[string]bool, len(callTurnIDs))
	for _, id := range callTurnIDs {
		owned[id] = true
	}
	checkpoints, err := r.checkpoints.List(ctx)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil
		}
		return err
	}
	for _, checkpoint := range checkpoints {
		// A checkpoint predates the call_turn_id field on the same object: it
		// carries team_turn_id and call_id apart, and its agent_turn_id is the
		// joined form. Either spelling belongs to the recalled turn.
		joined := checkpoint.TeamTurnID
		if checkpoint.CallID != "" {
			joined = joined + ":" + checkpoint.CallID
		}
		if !owned[checkpoint.AgentTurnID] && !owned[joined] {
			continue
		}
		if delErr := r.checkpoints.Delete(ctx, checkpoint.ID); delErr != nil && !errors.Is(delErr, storage.ErrNotFound) {
			return delErr
		}
	}
	return nil
}

// existingRecall answers a retried request from the tombstone the first attempt
// wrote.
func existingRecall(events []storage.SessionEvent, recallID string) (*types.FlowTurnRecallResult, bool) {
	for _, event := range events {
		if event.Type != types.EventTurnRecalled {
			continue
		}
		if id, _ := event.Payload["recall_id"].(string); id != recallID {
			continue
		}
		result := &types.FlowTurnRecallResult{RecallID: recallID, Seq: event.Seq}
		if ids := payloadStrings(event.Payload, "flow_turn_ids"); len(ids) > 0 {
			result.FlowTurnIDs = ids
		}
		if root, _ := event.Payload["root_turn_id"].(string); root != "" {
			result.FlowTurnIDs = append([]string{root}, result.FlowTurnIDs...)
		}
		if draft, _ := event.Payload["draft"].(string); draft != "" {
			result.Draft = draft
		}
		return result, true
	}
	return nil, false
}

func payloadStrings(payload map[string]any, key string) []string {
	if payload == nil {
		return nil
	}
	switch value := payload[key].(type) {
	case []string:
		return value
	case []any:
		out := make([]string, 0, len(value))
		for _, item := range value {
			if text, ok := item.(string); ok {
				out = append(out, text)
			}
		}
		return out
	}
	return nil
}

func newRecallID() string {
	buf := make([]byte, 6)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("rc_%d", time.Now().UnixNano())
	}
	return "rc_" + hex.EncodeToString(buf)
}
