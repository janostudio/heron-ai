package call

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/decision"
	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// ClassifyExecutor runs a decision-model call.
//
// It is the producing half of record-driven routing: the verdict it writes is
// what `on_proceed.from_record` reads. Keeping the two apart means the routing
// rules are testable with a hand-written record, and the decision is testable
// without a Flow.
type ClassifyExecutor struct {
	capabilities []types.CapabilityModel
}

// NewClassifyExecutor wires the capability pool the call resolves its model
// against.
func NewClassifyExecutor(capabilities []types.CapabilityModel) *ClassifyExecutor {
	return &ClassifyExecutor{capabilities: capabilities}
}

func (e *ClassifyExecutor) Type() types.CallType { return types.CallClassify }

func (e *ClassifyExecutor) Execute(ctx context.Context, req types.CallRequest) (types.CallResult, error) {
	spec := req.Call.Classify
	if spec == nil {
		return failed("classify questions are required"), fmt.Errorf("classify call %q has no questions", req.Call.ID)
	}
	if err := spec.Validate(fmt.Sprintf("classify call %q", req.Call.ID)); err != nil {
		return failed(err.Error()), err
	}

	capability, ok := e.pickModel(spec.Model)
	if !ok {
		// A missing decision model is a configuration problem, not a transient
		// one: fail loudly instead of falling back to a chat model that would
		// answer in prose nobody can route on.
		return failed("no decision model is available: check providers[].discovery and models.json"),
			fmt.Errorf("classify call %q: no decision model available", req.Call.ID)
	}

	state, err := classifyState(req, spec.StateFrom)
	if err != nil {
		return failed(err.Error()), err
	}

	timeout := parseClassifyTimeout(spec.Timeout, req.Call.Timeout)
	client, ok := decision.NewClient(capability, spec.NoulThreshold, timeout)
	if !ok {
		return failed("decision model is not usable"), fmt.Errorf("classify call %q: unusable decision model", req.Call.ID)
	}

	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	result, err := client.Judge(callCtx, state, toDecisionQuestions(spec.Questions), spec.VerdictFrom)
	if err != nil {
		logging.Error("classify call failed", map[string]any{
			"flow_session_id": req.FlowSession.ID,
			"team_id":         req.TeamTurn.TeamID,
			"call_id":         req.Call.ID,
			"error":           err.Error(),
		})
		return failed(err.Error()), err
	}
	if strings.TrimSpace(result.Verdict) == "" {
		return failed("decision model returned no verdict"), fmt.Errorf("classify call %q: empty verdict", req.Call.ID)
	}

	reply := classifyReply(result)
	output := types.CallResult{
		Status: types.TurnCompleted,
		Reply:  reply,
		Usage: types.TokenUsage{
			// Decision models bill what they read; there is no completion side.
			PromptTokens: result.InputTokens,
			TotalTokens:  result.InputTokens,
		},
	}
	if recordName := strings.TrimSpace(req.Call.Output.Record); recordName != "" {
		output.Records = []types.SharedRecord{newCallRecord(
			req,
			recordName,
			"classify_result",
			reply,
			classifyRecordData(result),
		)}
	}
	return output, nil
}

// pickModel resolves "which decision model" per call: the named one, or the
// first the catalog offered.
func (e *ClassifyExecutor) pickModel(want string) (types.CapabilityModel, bool) {
	want = strings.TrimSpace(want)
	for _, capability := range e.capabilities {
		if capability.Type != "decision" || capability.BaseURL == "" {
			continue
		}
		if want == "" || capability.Name == want {
			return capability, true
		}
	}
	return types.CapabilityModel{}, false
}

// classifyState reads the material the questions are about.
//
// "user_message" (the default) is the turn input. Any other value names an
// earlier record: an agent call's findings are the usual source, because a
// judgement about an empty prompt is a guess.
func classifyState(req types.CallRequest, from string) (string, error) {
	name := strings.TrimSpace(from)
	if name == "" || name == "user_message" || name == "input" {
		state := strings.TrimSpace(req.Input)
		if state == "" {
			return "", fmt.Errorf("classify call %q: state_from %q resolved to an empty input", req.Call.ID, name)
		}
		return state, nil
	}

	// The newest record with that name wins, matching how a Route reads a
	// verdict: a loop produces the same record repeatedly and only the latest
	// one describes the current run.
	for index := len(req.Records) - 1; index >= 0; index-- {
		record := req.Records[index]
		if record.Name != name {
			continue
		}
		if text := recordStateText(record); text != "" {
			return text, nil
		}
	}
	return "", fmt.Errorf("classify call %q: no record named %q to read state from", req.Call.ID, name)
}

// recordStateText flattens a record into the text a decision model reads.
func recordStateText(record types.SharedRecord) string {
	if len(record.Data) > 0 {
		if encoded, err := json.Marshal(record.Data); err == nil && len(encoded) > 2 {
			return string(encoded)
		}
	}
	return strings.TrimSpace(record.Summary)
}

func toDecisionQuestions(questions []types.ClassifyQuestion) []decision.Question {
	out := make([]decision.Question, 0, len(questions))
	for _, question := range questions {
		out = append(out, decision.Question{
			ID:           question.ID,
			Kind:         question.Type,
			Instructions: question.Instructions,
			Options:      question.Options,
			Levels:       question.Levels,
		})
	}
	return out
}

// classifyRecordData is what the record carries: the verdict first, then every
// answer with its confidence. A reader debugging a branch needs to see which
// question produced the value, not just the value.
func classifyRecordData(result *decision.Result) map[string]any {
	answers := make([]map[string]any, 0, len(result.Answers))
	for _, answer := range result.Answers {
		entry := map[string]any{"id": answer.ID, "value": answer.Value, "type": answer.Kind}
		if answer.Confidence > 0 {
			entry["confidence"] = answer.Confidence
		}
		answers = append(answers, entry)
	}
	return map[string]any{
		types.RecordVerdictKey: result.Verdict,
		"answers":              answers,
		"model":                result.Model,
		"input_tokens":         result.InputTokens,
	}
}

func classifyReply(result *decision.Result) string {
	var builder strings.Builder
	fmt.Fprintf(&builder, "结论：%s", result.Verdict)
	for _, answer := range result.Answers {
		fmt.Fprintf(&builder, "\n- %s: %s", answer.ID, answer.Value)
		if answer.Confidence > 0 {
			fmt.Fprintf(&builder, "（置信度 %.2f）", answer.Confidence)
		}
	}
	return builder.String()
}

func parseClassifyTimeout(values ...string) time.Duration {
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if parsed, err := time.ParseDuration(value); err == nil && parsed > 0 {
			return parsed
		}
	}
	return 30 * time.Second
}

func failed(message string) types.CallResult {
	return types.CallResult{Status: types.TurnFailed, Error: message, Reply: message}
}
