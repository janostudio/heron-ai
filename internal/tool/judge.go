package tool

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/decision"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// JudgeTool lets the agent ask a decision model a typed question mid-turn.
//
// It answers "what should I do next in this turn", not "which Team runs next".
// The latter is a Flow decision and lives in `on_proceed`, because a tool result
// can only come back to the model — the model cannot activate a Team.
type JudgeTool struct {
	client     *decision.Client
	threshold  float64
	timeout    time.Duration
	modelLabel string
}

// NewJudgeTool returns nil when nothing can answer: the section is off, or the
// catalog offered no decision model.
func NewJudgeTool(capabilities []types.CapabilityModel, config types.JudgeToolConfig) *JudgeTool {
	if !config.Enabled {
		return nil
	}
	capability, ok := pickDecisionModel(capabilities, config.Model)
	if !ok {
		return nil
	}
	timeout := time.Duration(config.TimeoutMS) * time.Millisecond
	client, ok := decision.NewClient(capability, config.NoulThreshold, timeout)
	if !ok {
		return nil
	}
	return &JudgeTool{client: client, threshold: client.NoulThreshold, timeout: timeout, modelLabel: capability.Name}
}

func pickDecisionModel(capabilities []types.CapabilityModel, want string) (types.CapabilityModel, bool) {
	want = strings.TrimSpace(want)
	for _, capability := range capabilities {
		if capability.Type != "decision" || capability.BaseURL == "" {
			continue
		}
		if want == "" || capability.Name == want {
			return capability, true
		}
	}
	return types.CapabilityModel{}, false
}

func (t *JudgeTool) Name() string { return "Judge" }

func (t *JudgeTool) Description() string {
	return "对一个状态提出若干结构化判定问题（是/否、选项、评分），返回可以直接分支的结论。" +
		"适合「我该不该做 X」这类不需要文字回答的判断；结论只影响当前这一轮怎么走，不会改变下一个执行者。"
}

func (t *JudgeTool) NeedsApproval() bool { return false }

func (t *JudgeTool) Execution() types.ToolExecutionSpec {
	// Cheap and read-only in the workspace sense: several judges may run at once.
	return types.ToolExecutionSpec{Class: types.ToolReadOnly}
}

func (t *JudgeTool) Parameters() map[string]any {
	return map[string]any{
		"state": map[string]any{
			"type":        "string",
			"description": "被判断的上下文：现象、证据、已知条件。判定模型只看这一段",
			"required":    true,
		},
		"questions": map[string]any{
			"type":        "array",
			"description": "要判定的问题，1 到 8 个",
			"required":    true,
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id": map[string]any{
						"type":        "string",
						"description": "问题标识，答案按它返回；verdict_from 引用它",
					},
					"type": map[string]any{
						"type":        "string",
						"description": "noul（是/否，默认）、choice（多选一）、score（评分）",
						"enum":        []string{decision.KindNoul, decision.KindChoice, decision.KindScore},
					},
					"instructions": map[string]any{
						"type":        "string",
						"description": "问题的自然语言描述，说清要判什么，不要描述输出格式",
					},
					"options": map[string]any{
						"type":        "array",
						"description": "type=choice 时的候选标签",
						"items":       map[string]any{"type": "string"},
					},
					"levels": map[string]any{
						"type":        "array",
						"description": "type=score 时的评分档位，从低到高",
						"items":       map[string]any{"type": "string"},
					},
				},
			},
		},
		"verdict_from": map[string]any{
			"type":        "string",
			"description": "用哪个问题的答案作为结论；只有一个问题时可省略",
		},
	}
}

func (t *JudgeTool) Execute(ctx context.Context, params map[string]any) (*types.ToolResult, error) {
	state := strings.TrimSpace(stringParam(params, "state"))
	if state == "" {
		return failure("state is required"), nil
	}

	questions, err := parseJudgeQuestions(params["questions"])
	if err != nil {
		return failure(err.Error()), nil
	}

	callCtx, cancel := context.WithTimeout(ctx, t.timeout)
	defer cancel()

	result, err := t.client.Judge(callCtx, state, questions, strings.TrimSpace(stringParam(params, "verdict_from")))
	if err != nil {
		return failure(err.Error()), nil
	}

	return &types.ToolResult{
		Success: true,
		Content: judgeSummary(result),
		Metadata: map[string]any{
			"model":        result.Model,
			"verdict":      result.Verdict,
			"answers":      result.Answers,
			"input_tokens": result.InputTokens,
			"latency_ms":   result.LatencyMS,
			"threshold":    t.threshold,
		},
	}, nil
}

// judgeSummary puts the verdict first: that is the value the agent branches on,
// and everything else is evidence for it.
func judgeSummary(result *decision.Result) string {
	var builder strings.Builder
	fmt.Fprintf(&builder, "结论：%s", result.Verdict)
	for _, answer := range result.Answers {
		if answer.ID == "" {
			continue
		}
		fmt.Fprintf(&builder, "\n- %s: %s", answer.ID, answer.Value)
		if answer.Confidence > 0 {
			fmt.Fprintf(&builder, "（置信度 %.2f）", answer.Confidence)
		}
	}
	return builder.String()
}

// parseJudgeQuestions accepts the array shape the schema declares. A model may
// send options as []any, so each field is read defensively rather than decoded
// into a struct once.
func parseJudgeQuestions(raw any) ([]decision.Question, error) {
	items, ok := raw.([]any)
	if !ok || len(items) == 0 {
		return nil, fmt.Errorf("questions is required")
	}
	if len(items) > 8 {
		return nil, fmt.Errorf("at most 8 questions per call")
	}

	questions := make([]decision.Question, 0, len(items))
	for index, item := range items {
		entry, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("questions[%d] is not an object", index)
		}
		question := decision.Question{
			ID:           strings.TrimSpace(stringParam(entry, "id")),
			Kind:         strings.TrimSpace(stringParam(entry, "type")),
			Instructions: strings.TrimSpace(stringParam(entry, "instructions")),
			Options:      judgeStringSlice(entry["options"]),
			Levels:       judgeStringSlice(entry["levels"]),
		}
		if question.ID == "" {
			return nil, fmt.Errorf("questions[%d] needs an id", index)
		}
		if question.Instructions == "" {
			return nil, fmt.Errorf("questions[%d] needs instructions", index)
		}
		questions = append(questions, question)
	}
	return questions, nil
}

func judgeStringSlice(raw any) []string {
	items, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if text, ok := item.(string); ok && strings.TrimSpace(text) != "" {
			out = append(out, text)
		}
	}
	return out
}
