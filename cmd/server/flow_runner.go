package main

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/definitions"
	"github.com/heron-ai/heron-engine/internal/knowledge"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/internal/view"
	"github.com/heron-ai/heron-engine/pkg/types"
)

type sessionFlowRunner struct {
	runtime   types.FlowRuntime
	flowID    string
	sessions  storage.SessionWriter
	sessionID string

	files        storage.FileStore
	definitions  *types.Definitions
	store        *types.DefinitionStore
	writer       *definitions.Writer
	knowledge    *knowledge.DigestService
	models       []string
	defaultModel string
}

func (r *sessionFlowRunner) Run(ctx context.Context, input string) (*view.FlowResult, error) {
	var (
		result types.FlowTurnResult
		err    error
	)
	if r.sessionID == "" {
		result, err = r.runtime.Start(ctx, types.StartFlowRequest{Input: input})
	} else {
		result, err = r.runtime.HandleInput(ctx, r.sessionID, input)
	}
	if err != nil {
		return nil, err
	}
	r.sessionID = result.Session.ID
	return r.projectTurn(result)
}

// RunTarget starts the turn at a named Team. A targeted message needs a session
// to be aimed inside, so an empty one is created first; Start has no way to say
// where the turn should begin.
func (r *sessionFlowRunner) RunTarget(ctx context.Context, target, input string) (*view.FlowResult, error) {
	targeted, ok := r.runtime.(types.TargetedFlowRuntime)
	if !ok {
		return nil, fmt.Errorf("this runtime cannot start a turn at team %q", target)
	}
	if r.sessionID == "" {
		creator, ok := r.runtime.(types.SessionCreator)
		if !ok {
			return nil, fmt.Errorf("this runtime cannot open a session for team %q", target)
		}
		session, err := creator.CreateSession(ctx, "")
		if err != nil {
			return nil, err
		}
		r.sessionID = session.ID
	}
	result, err := targeted.HandleUserInput(ctx, r.sessionID, types.UserInput{Text: input, Team: target})
	if err != nil {
		return nil, err
	}
	r.sessionID = result.Session.ID
	return r.projectTurn(result)
}

// flowTeamNames lists the Flow's bindings in a stable order so the terminal can
// offer them and reject a name before a turn starts.
func flowTeamNames(defs *types.Definitions) []string {
	if defs == nil {
		return nil
	}
	names := make([]string, 0, len(defs.Flow.Teams))
	for name := range defs.Flow.Teams {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// projectTurn maps a FlowTurnResult onto the view's display model, shared by
// Run and Recover.
func (r *sessionFlowRunner) projectTurn(result types.FlowTurnResult) (*view.FlowResult, error) {
	outputs := make([]view.TeamOutput, 0, len(result.TeamResults))
	for _, teamResult := range result.TeamResults {
		outputs = append(outputs, view.TeamOutput{
			TeamID:   teamResult.Turn.TeamID,
			Reply:    teamResult.Reply,
			Records:  teamResult.Records,
			Duration: teamTurnDuration(teamResult.Turn),
			Calls:    callOutputs(teamResult),
		})
	}
	out := &view.FlowResult{
		Teams:            outputs,
		Status:           result.Session.Status,
		Usage:            aggregateTeamUsage(result.TeamResults),
		SessionID:        result.Session.ID,
		PendingApprovals: result.PendingApprovals,
		FinalReply:       replyForCaller(result),
		Deliveries:       result.Deliveries,
		Intermediate:     result.Turn.Intermediate,
		TurnID:           result.Turn.ID,
		PendingToolTasks: result.PendingToolTasks,
		Queued:           result.Queued,
		Steered:          result.Steered,
	}
	if r.sessions != nil && result.Session.ID != "" {
		if replay, err := r.sessions.Replay(context.Background(), result.Session.ID); err == nil {
			out.PendingInput = view.PendingInputFromEvents(replay.Events)
		}
	}
	return out, nil
}

// teamTurnDuration returns how long a TeamTurn took, or 0 if it has not
// finished (FinishedAt is a pointer so a running turn is distinguishable).
func teamTurnDuration(turn types.TeamTurn) time.Duration {
	if turn.FinishedAt == nil {
		return 0
	}
	return turn.FinishedAt.Sub(turn.StartedAt)
}

// callOutputs projects a TeamTurn's calls into display order: sorted by call
// name. CallResults is a map, so without an explicit order the UI would shuffle
// between runs; the call name is the map key and is stable across replay.
func callOutputs(teamResult types.TeamTurnResult) []view.CallOutput {
	if len(teamResult.CallResults) == 0 {
		return nil
	}
	names := make([]string, 0, len(teamResult.CallResults))
	for name := range teamResult.CallResults {
		names = append(names, name)
	}
	sort.Strings(names)

	out := make([]view.CallOutput, 0, len(names))
	for _, name := range names {
		call := teamResult.CallResults[name]
		reply := strings.TrimSpace(call.Reply)
		// A call with nothing to show (no reply and no operations) would render
		// an empty header, so drop it.
		if reply == "" && len(call.WorkspaceOps) == 0 {
			continue
		}
		out = append(out, view.CallOutput{
			CallID:  name,
			AgentID: call.AgentID,
			Reply:   call.Reply,
			Ops:     opOutputs(call.WorkspaceOps),
		})
	}
	return out
}

// opOutputs projects workspace operations into one-line display entries.
func opOutputs(ops []types.WorkspaceOperation) []view.OpOutput {
	if len(ops) == 0 {
		return nil
	}
	out := make([]view.OpOutput, 0, len(ops))
	for _, op := range ops {
		subject := strings.TrimSpace(op.Command)
		if subject == "" {
			subject = strings.TrimSpace(op.Path)
		}
		if subject == "" {
			subject = strings.TrimSpace(op.Summary)
		}
		out = append(out, view.OpOutput{
			Kind:     op.Kind,
			Subject:  subject,
			ExitCode: op.ExitCode,
			Failed:   op.ExitCode != 0,
		})
	}
	return out
}

func aggregateTeamUsage(results []types.TeamTurnResult) types.TokenUsage {
	var usage types.TokenUsage
	for _, result := range results {
		usage.PromptTokens += result.Usage.PromptTokens
		usage.CompletionTokens += result.Usage.CompletionTokens
		usage.ReasoningTokens += result.Usage.ReasoningTokens
		usage.TotalTokens += result.Usage.TotalTokens
		usage.PromptCacheHitTokens += result.Usage.PromptCacheHitTokens
		usage.PromptCacheMissTokens += result.Usage.PromptCacheMissTokens
		usage.CacheReadInputTokens += result.Usage.CacheReadInputTokens
		usage.CacheCreationInputTokens += result.Usage.CacheCreationInputTokens
	}
	return usage
}

// cliOverrides carries command-line overrides for settings that normally come
// from .agents/settings.json or .agents/models.json.
