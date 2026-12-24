package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/knowledge"
	"github.com/heron-ai/heron-engine/internal/sessionlist"
	"github.com/heron-ai/heron-engine/internal/view"
	"github.com/heron-ai/heron-engine/pkg/types"
)

const tuiModelsPath = ".agents/models.json"

// Follow subscribes from afterSeq and waits until the session is idle, so a
// turn that starts after the previous RunStream returned still reaches the TUI.
// The returned result carries whatever the session is parked on afterwards.
func (r *sessionFlowRunner) Follow(ctx context.Context, afterSeq int64, emit func(view.StreamEvent)) (*view.FlowResult, error) {
	if strings.TrimSpace(r.sessionID) == "" || r.sessions == nil {
		return &view.FlowResult{}, nil
	}
	pump := r.startStreamPumpFrom(ctx, afterSeq, emit)
	if pump == nil {
		return &view.FlowResult{}, nil
	}
	pump.waitForIdle(ctx, r.sessionID, 0)
	pump.Stop()
	out := &view.FlowResult{SessionID: r.sessionID}
	if replay, err := r.sessions.Replay(ctx, r.sessionID); err == nil {
		out.PendingInput = view.PendingInputFromEvents(replay.Events)
		out.PendingApprovals = view.PendingApprovalsFromEvents(replay.Events)
	}
	return out, nil
}

// Submit accepts a message without running its turn inline: the runtime steers
// a running turn or queues the message for the next one.
func (r *sessionFlowRunner) Submit(ctx context.Context, in view.RunInput) (*view.FlowResult, error) {
	if err := r.ensureSession(ctx); err != nil {
		return nil, err
	}
	user := types.UserInput{
		Text:        in.Text,
		Team:        in.Target,
		TaskKey:     in.TaskKey,
		NewInstance: in.NewInstance,
		Blocks:      attachmentBlocks(in.Text, in.Attach),
	}
	targeted, ok := r.runtime.(types.TargetedFlowRuntime)
	if !ok {
		if user.Team != "" || user.TaskKey != "" || user.NewInstance {
			return nil, errors.New("runtime cannot start a turn at a named team")
		}
		async, ok := r.runtime.(types.AsyncFlowRuntime)
		if !ok {
			return nil, errors.New("runtime does not support asynchronous input")
		}
		result, err := async.SubmitInput(ctx, r.sessionID, in.Text, user.Blocks)
		if err != nil {
			return nil, err
		}
		r.sessionID = result.Session.ID
		return r.projectTurn(result)
	}
	result, err := targeted.SubmitUserInput(ctx, r.sessionID, user)
	if err != nil {
		return nil, err
	}
	r.sessionID = result.Session.ID
	return r.projectTurn(result)
}

func (r *sessionFlowRunner) ListSessions() ([]view.SessionSummary, error) {
	if r.files == nil {
		return nil, errors.New("session store is not configured")
	}
	sessions, err := sessionlist.List(r.files, sessionlist.SessionsDir)
	if err != nil {
		return nil, err
	}
	out := make([]view.SessionSummary, 0, len(sessions))
	for _, session := range sessions {
		out = append(out, view.SessionSummary{
			ID:        session.ID,
			Title:     session.Title,
			State:     string(session.State),
			Turns:     session.Turns,
			UpdatedAt: session.UpdatedAt,
			Archived:  session.Archived,
		})
	}
	return out, nil
}

func (r *sessionFlowRunner) OpenSession(id string) ([]view.HistoryTurn, error) {
	if strings.TrimSpace(id) == "" {
		r.sessionID = ""
		return nil, nil
	}
	if r.files == nil {
		return nil, errors.New("session store is not configured")
	}
	turns, err := sessionlist.History(r.files, filepath.Join(sessionlist.SessionsDir, id))
	if err != nil {
		return nil, err
	}
	r.sessionID = id
	return historyTurns(turns), nil
}

func (r *sessionFlowRunner) Recall(ctx context.Context, turnID string) (string, error) {
	if strings.TrimSpace(r.sessionID) == "" {
		return "", errors.New("no session to recall in")
	}
	recaller, ok := r.runtime.(types.FlowTurnRecaller)
	if !ok {
		return "", errors.New("recall is not supported by this runtime")
	}
	if strings.TrimSpace(turnID) == "" {
		return "", errors.New("no recent turn to recall")
	}
	result, err := recaller.RecallTurn(ctx, r.sessionID, types.FlowTurnRecallRequest{FlowTurnID: turnID})
	if err != nil {
		return "", err
	}
	return result.Draft, nil
}

func (r *sessionFlowRunner) Recover(ctx context.Context) (string, error) {
	if strings.TrimSpace(r.sessionID) == "" {
		return "", errors.New("no session to recover")
	}
	recovery, ok := r.runtime.(types.RecoveryRuntime)
	if !ok {
		return "", errors.New("recovery is not supported by this runtime")
	}
	status, err := recovery.RecoveryStatus(ctx, r.sessionID)
	if err != nil {
		return "", err
	}
	if len(status.Interrupted) == 0 {
		return "Nothing to recover: no interrupted execution in this session.", nil
	}
	first := status.Interrupted[0]
	result, err := recovery.Recover(ctx, r.sessionID, types.RecoveryRequest{
		Action:       types.RecoveryCoordinate,
		TargetTurnID: first.FlowTurnID,
		Input:        "The previous execution was interrupted. Check the current state and continue.",
	})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Recovery requested for %d interrupted execution(s); session status is %s.",
		len(status.Interrupted), result.Session.Status), nil
}

func (r *sessionFlowRunner) Tasks(ctx context.Context) ([]view.TaskItem, error) {
	if strings.TrimSpace(r.sessionID) == "" {
		return nil, nil
	}
	tasks, ok := r.runtime.(types.TaskTreeRuntime)
	if !ok {
		return nil, errors.New("task tree is not supported by this runtime")
	}
	tree, err := tasks.TaskTree(ctx, r.sessionID)
	if err != nil {
		return nil, err
	}
	out := make([]view.TaskItem, 0, len(tree.Nodes))
	for _, node := range tree.Nodes {
		out = append(out, view.TaskItem{
			ID:            node.ID,
			TaskKey:       node.TaskKey,
			TeamID:        node.TeamID,
			Status:        node.Status,
			Awaiting:      node.Awaiting,
			Closed:        node.Closed,
			DispatchCount: node.DispatchCount,
		})
	}
	return out, nil
}

func (r *sessionFlowRunner) CloseTask(ctx context.Context, taskKey string) error {
	if strings.TrimSpace(r.sessionID) == "" {
		return errors.New("no session to close a task in")
	}
	closer, ok := r.runtime.(types.TaskCloser)
	if !ok {
		return errors.New("closing tasks is not supported by this runtime")
	}
	_, err := closer.CloseTask(ctx, types.TaskCatalogSpec{
		FlowSessionID:       r.sessionID,
		CallerTeamSessionID: r.sessionID,
	}, taskKey)
	return err
}

func (r *sessionFlowRunner) Tree(ctx context.Context) (string, error) {
	return r.renderEventView(ctx, "tree")
}

func (r *sessionFlowRunner) Trace(ctx context.Context) (string, error) {
	return r.renderEventView(ctx, "trace")
}

func (r *sessionFlowRunner) renderEventView(ctx context.Context, mode string) (string, error) {
	if strings.TrimSpace(r.sessionID) == "" || r.sessions == nil {
		return "", errors.New("no session events to read")
	}
	replay, err := r.sessions.Replay(ctx, r.sessionID)
	if err != nil {
		return "", err
	}
	var lines []string
	started := map[string]time.Time{}
	for _, event := range replay.Events {
		switch event.Type {
		case types.EventFlowTurnStarted:
			started["flow:"+event.FlowTurnID] = event.CreatedAt
			lines = append(lines, fmt.Sprintf("turn %s  %s", shortEventID(event.FlowTurnID), event.CreatedAt.Format("15:04:05")))
		case types.EventFlowTurnEnded:
			if at, ok := started["flow:"+event.FlowTurnID]; ok {
				lines = append(lines, fmt.Sprintf("  done %s after %s", shortEventID(event.FlowTurnID), event.CreatedAt.Sub(at).Round(time.Millisecond)))
			}
		case types.EventTeamTurnStarted:
			started["team:"+event.TeamTurnID] = event.CreatedAt
			lines = append(lines, fmt.Sprintf("  team %s  %s  started", event.TeamID, event.CreatedAt.Format("15:04:05")))
		case types.EventTeamTurnEnded:
			if at, ok := started["team:"+event.TeamTurnID]; ok {
				lines = append(lines, fmt.Sprintf("  team %s  done after %s (%s)", event.TeamID, event.CreatedAt.Sub(at).Round(time.Millisecond), payloadTurnStatus(event.Payload)))
			}
		case types.EventAgentTurnStarted, types.EventCommandTurnStarted, types.EventWebhookTurnStarted:
			lines = append(lines, fmt.Sprintf("    call %s  %s", event.CallID, event.CreatedAt.Format("15:04:05")))
		case types.EventAgentTurnCompleted, types.EventCommandTurnCompleted, types.EventWebhookTurnCompleted:
			lines = append(lines, fmt.Sprintf("    call %s  done", event.CallID))
		}
	}
	if len(lines) == 0 {
		return "No events recorded for this session yet.", nil
	}
	_ = mode
	return strings.Join(lines, "\n"), nil
}

func shortEventID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func (r *sessionFlowRunner) Models() (string, []string) {
	return r.defaultModel, append([]string(nil), r.models...)
}

func (r *sessionFlowRunner) SwitchModel(ctx context.Context, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("model name is required")
	}
	if len(r.models) > 0 {
		found := false
		for _, candidate := range r.models {
			if candidate == name {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("model %q is not registered", name)
		}
	}
	if r.files == nil {
		return errors.New("models.json is not writable in this process")
	}
	current, err := r.files.Read(tuiModelsPath)
	if err != nil {
		return err
	}
	document := map[string]any{}
	if err := json.Unmarshal(current, &document); err != nil {
		return fmt.Errorf("models.json is not valid JSON: %w", err)
	}
	document["model"] = name
	updated, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return err
	}
	if err := r.files.Write(tuiModelsPath, append(updated, '\n')); err != nil {
		return err
	}
	r.defaultModel = name
	return nil
}

func (r *sessionFlowRunner) ConfigSummary() string {
	defs := r.snapshotDefinitions()
	if defs == nil {
		return "No configuration loaded."
	}
	limits := defs.Limits.WithDefaults()
	lines := []string{
		fmt.Sprintf("Flow: %s", defs.Flow.ID),
		fmt.Sprintf("Teams: %d  Agents: %d  Skills: %d  Rules: %d  Crons: %d",
			len(defs.Flow.Teams), len(defs.Agents), len(defs.Skills), len(defs.Rules), len(defs.Crons)),
		fmt.Sprintf("Limits: max_team_turns=%d max_calls_per_team_turn=%d max_agent_rounds=%d max_parallel=%d max_active_team_sessions=%d max_task_context_depth=%d",
			limits.MaxTeamTurns, limits.MaxCallsPerTeamTurn, limits.MaxAgentRounds, limits.MaxParallel, limits.MaxActiveTeamSessions, limits.MaxTaskContextDepth),
		fmt.Sprintf("Default model: %s", r.defaultModel),
	}
	return strings.Join(lines, "\n")
}

func (r *sessionFlowRunner) CronList() ([]view.CronItem, error) {
	defs := r.snapshotDefinitions()
	if defs == nil {
		return nil, errors.New("no configuration loaded")
	}
	out := make([]view.CronItem, 0, len(defs.Crons))
	for _, spec := range defs.Crons {
		out = append(out, view.CronItem{
			ID:       spec.ID,
			Expr:     spec.Expr,
			Timezone: spec.Timezone,
			Prompt:   spec.Prompt,
			Enabled:  spec.IsEnabled(),
		})
	}
	return out, nil
}

func (r *sessionFlowRunner) SetCronEnabled(ctx context.Context, id string, enabled bool) error {
	if r.writer == nil {
		return errors.New("definitions are not writable in this process")
	}
	_, err := r.writer.UpdateCron(ctx, strings.TrimSpace(id), map[string]any{"enabled": enabled})
	return err
}

func (r *sessionFlowRunner) KnowledgeSummary(ctx context.Context) (string, error) {
	if r.knowledge == nil {
		return "", errors.New("knowledge is not configured in this process")
	}
	result, err := r.knowledge.List(ctx, knowledge.ListRequest{Limit: 5})
	if err != nil {
		return "", err
	}
	lines := []string{fmt.Sprintf("Knowledge entries: %d active", result.Total)}
	for _, entry := range result.Entries {
		lines = append(lines, fmt.Sprintf("- [%s/%s] %s", entry.Scope, entry.Kind, nonEmptyText(entry.Title, entry.ID)))
	}
	lines = append(lines, "Learn or archive entries with the `heron knowledge` commands.")
	return strings.Join(lines, "\n"), nil
}

func nonEmptyText(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

func (r *sessionFlowRunner) snapshotDefinitions() *types.Definitions {
	if r.store != nil {
		if snapshot := r.store.Snapshot(); snapshot != nil {
			return snapshot
		}
	}
	return r.definitions
}

// attachmentBlocks turns the TUI's /attach paths into the same input block the
// HTTP path builds from attachments.
func attachmentBlocks(text string, paths []string) []types.ContextBlock {
	if len(paths) == 0 {
		return nil
	}
	parts := make([]types.ContentPart, 0, len(paths))
	for _, path := range paths {
		parts = append(parts, types.ContentPart{
			Type: "file",
			Media: &types.MediaAttachment{
				Name:       filepath.Base(path),
				Kind:       "file",
				SourceType: "path",
				Path:       path,
			},
		})
	}
	return []types.ContextBlock{{
		Kind:         "input",
		Text:         text,
		Parts:        parts,
		Source:       "tui",
		Stability:    "dynamic",
		Priority:     80,
		Compressible: true,
	}}
}

var _ view.SessionController = (*sessionFlowRunner)(nil)
