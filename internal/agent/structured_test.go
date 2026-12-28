package agent

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/logging"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// Two-phase default: the tool loop runs with the model's own sampling settings
// and no provider-level JSON mode, because response_format suppresses
// tool_calls on some gateways — a routing agent must be able to call Team
// before it emits its envelope.
func TestStructuredModelConfigKeepsToolLoopUnconstrained(t *testing.T) {
	agent := types.AgentConfig{
		Model: types.ModelConfig{
			Model: "gpt-4o-mini",
		},
		Structured: &types.StructuredOutput{
			Type:            "json",
			MaxOutputTokens: 2048,
		},
	}

	config := structuredModelConfig(agent)
	require.NotNil(t, config.MaxOutputTokens)
	require.Equal(t, 2048, *config.MaxOutputTokens)
	require.Nil(t, config.ResponseFormat, "loop rounds must not carry provider JSON mode")
	require.Nil(t, config.Temperature, "sampling overrides belong to the enforce path only")
	require.Nil(t, config.TopP)
	require.Nil(t, config.Reasoning)
}

// Opt-in for gateways that cannot produce JSON without response_format: the
// single-phase behaviour (provider JSON mode + sampling overrides) is restored.
func TestStructuredModelConfigEnforceProviderFormatRestoresOverrides(t *testing.T) {
	agent := types.AgentConfig{
		Model: types.ModelConfig{
			Model: "gpt-4o-mini",
		},
		Structured: &types.StructuredOutput{
			Type:                  "json",
			MaxOutputTokens:       2048,
			EnforceProviderFormat: true,
		},
	}

	config := structuredModelConfig(agent)
	require.NotNil(t, config.MaxOutputTokens)
	require.Equal(t, 2048, *config.MaxOutputTokens)
	require.Equal(t, agent.Structured, config.ResponseFormat)
	require.NotNil(t, config.Reasoning)
	require.Equal(t, "none", config.Reasoning.Type)
	require.NotNil(t, config.Temperature)
	require.Equal(t, 0.0, *config.Temperature)
	require.NotNil(t, config.TopP)
	require.Equal(t, 1.0, *config.TopP)
}

func TestStructuredModelConfigUsesSafeDefaultOutputBudget(t *testing.T) {
	config := structuredModelConfig(types.AgentConfig{
		Model:      types.ModelConfig{Model: "gpt-4o-mini"},
		Structured: &types.StructuredOutput{Type: "json"},
	})
	require.NotNil(t, config.MaxOutputTokens)
	require.Equal(t, defaultStructuredOutputTokens, *config.MaxOutputTokens)
}

func TestTurnLoopStructuredOutputStopsOnProviderLength(t *testing.T) {
	model := &mockModelProvider{
		responses: []types.ChatResponse{{
			Text:         `{"reply":"partial"`,
			FinishReason: "length",
		}},
	}
	loop := NewTurnLoop(
		model,
		&mockToolExecutor{},
		nil,
		NewRouteParser(),
		nil,
		NewHookExecutor(),
		&mockPromptRenderer{messages: []types.Message{{Role: "user", Content: "review"}}},
	)
	result, err := loop.Run(context.Background(), types.AgentConfig{
		Model: types.ModelConfig{Model: "gpt-4o-mini"},
		Loop:  types.LoopConfig{MaxRounds: 1},
		Structured: &types.StructuredOutput{
			Type:            "json",
			MaxOutputTokens: 1024,
			Schema: map[string]any{
				"reply": map[string]any{"type": "string", "required": true},
			},
		},
	}, types.AgentRequest{})
	require.NoError(t, err)
	require.Equal(t, types.TurnFailed, result.Status)
	require.Contains(t, result.Error, "structured output truncated")
	require.NotNil(t, model.lastConfig.MaxOutputTokens)
	require.Equal(t, 1024, *model.lastConfig.MaxOutputTokens)
}

func TestTurnLoopRetriesTruncatedStructuredResponse(t *testing.T) {
	model := &mockModelProvider{
		responses: []types.ChatResponse{
			{Text: `{"reply":"partial"`, FinishReason: "length"},
			{Text: `{"reply":"recovered"}`, FinishReason: "stop"},
		},
	}
	loop := NewTurnLoop(
		model,
		&mockToolExecutor{},
		nil,
		NewRouteParser(),
		nil,
		NewHookExecutor(),
		&mockPromptRenderer{messages: []types.Message{{Role: "user", Content: "review"}}},
	)
	result, err := loop.Run(context.Background(), types.AgentConfig{
		Model: types.ModelConfig{Model: "gpt-4o-mini"},
		Loop:  types.LoopConfig{MaxRounds: 2},
		Structured: &types.StructuredOutput{
			Type: "json",
			Schema: map[string]any{
				"reply": map[string]any{"type": "string", "required": true},
			},
		},
	}, types.AgentRequest{})
	require.NoError(t, err)
	require.Equal(t, types.TurnCompleted, result.Status)
	require.Equal(t, "recovered", result.Reply)
	require.Equal(t, 2, model.callCount)
}

func TestTurnLoopRetriesOneInvalidStructuredResponse(t *testing.T) {
	model := &mockModelProvider{
		responses: []types.ChatResponse{
			{Text: "I cannot provide that as JSON."},
			{Text: `{"reply":"ok"}`},
		},
	}
	loop := NewTurnLoop(
		model,
		&mockToolExecutor{},
		nil,
		NewRouteParser(),
		nil,
		NewHookExecutor(),
		&mockPromptRenderer{messages: []types.Message{{Role: "user", Content: "review"}}},
	)
	result, err := loop.Run(context.Background(), types.AgentConfig{
		Model: types.ModelConfig{Model: "gpt-4o-mini"},
		Loop:  types.LoopConfig{MaxRounds: 2},
		Structured: &types.StructuredOutput{
			Type: "json",
			Schema: map[string]any{
				"reply": map[string]any{"type": "string", "required": true},
			},
		},
	}, types.AgentRequest{})
	require.NoError(t, err)
	require.Equal(t, types.TurnCompleted, result.Status)
	require.Equal(t, "ok", result.Reply)
	require.Equal(t, 2, model.callCount)
}

// Progress consumers show text to a user, so the JSON envelope a structured
// Agent emits has to be reduced to its readable field.
func TestStructuredReplyExtractsReplyField(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "envelope with routing fields",
			raw:  `{"reply":"主分支是 master","repo":"heron-ai","next":{"action":"activate"}}`,
			want: "主分支是 master",
		},
		{name: "reply only", raw: `{"reply":"ok"}`, want: "ok"},
		{name: "trims surrounding space", raw: `{"reply":"  ok  "}`, want: "ok"},
		{name: "no reply field", raw: `{"next":{"action":"proceed"}}`, want: ""},
		{name: "reply is not a string", raw: `{"reply":{"text":"nested"}}`, want: ""},
		{name: "empty reply", raw: `{"reply":""}`, want: ""},
		{name: "not json", raw: "已经核实完毕，主分支是 master", want: ""},
		{name: "json array", raw: `["ok"]`, want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, structuredReply(tc.raw))
		})
	}
}

type degradeLogCapture struct {
	warnings []string
}

func (c *degradeLogCapture) Debug(string, map[string]any) {}
func (c *degradeLogCapture) Info(string, map[string]any)  {}
func (c *degradeLogCapture) Warn(msg string, _ map[string]any) {
	c.warnings = append(c.warnings, msg)
}
func (c *degradeLogCapture) Error(string, map[string]any) {}

func degradeTestSchema() *types.StructuredOutput {
	return &types.StructuredOutput{
		Type: "json",
		Schema: map[string]any{
			"reply":    map[string]any{"type": "string", "required": true},
			"verdict":  map[string]any{"type": "string", "required": true},
			"findings": map[string]any{"type": "array", "required": true},
			"next":     map[string]any{"type": "object", "required": true},
		},
	}
}

// A structured Agent that already called a tool and then answers in prose has
// done the work; failing the whole turn over the envelope loses the answer.
func TestTurnLoopDegradesStructuredParseFailureAfterToolCall(t *testing.T) {
	prose := "已核实完毕：结论是 A，未提交。"
	model := &mockModelProvider{
		responses: []types.ChatResponse{
			{Text: "reading", ToolCalls: []types.ToolCall{{ID: "call-1", Name: "Read", Arguments: map[string]any{"file": "a.txt"}}}},
			{Text: prose},
			{Text: prose},
			{Text: prose},
		},
	}
	loop := NewTurnLoop(
		model,
		&mockToolExecutor{},
		nil,
		NewRouteParser(),
		nil,
		NewHookExecutor(),
		&mockPromptRenderer{messages: []types.Message{{Role: "user", Content: "review"}}},
	)
	capture := &degradeLogCapture{}
	logging.SetDefault(capture)
	defer logging.SetDefault(nil)
	result, err := loop.Run(context.Background(), types.AgentConfig{
		Model:      types.ModelConfig{Model: "gpt-4o-mini"},
		Loop:       types.LoopConfig{MaxRounds: 4},
		Structured: degradeTestSchema(),
	}, types.AgentRequest{})
	require.NoError(t, err)
	require.Contains(t, capture.warnings, "structured output degraded to plain reply")
	require.Equal(t, types.TurnCompleted, result.Status)
	require.Equal(t, prose, result.Reply)
	require.Empty(t, result.Error)
	parsed, ok := result.Parsed.(map[string]any)
	require.True(t, ok)
	require.Equal(t, prose, parsed["reply"])
	require.Equal(t, "", parsed["verdict"])
	require.Equal(t, []any{}, parsed["findings"])
	require.Equal(t, map[string]any{}, parsed["next"])
	// The degraded envelope has no next.action, so routeFromParsed returns nil
	// and the turn falls through to the parser action, proceed.
	require.Equal(t, types.NextProceed, result.Next.Action)
	require.Equal(t, 4, model.callCount)
}

// Without a tool call nothing stands behind the answer: a prose "已转给…" must
// not be accepted as a completed turn.
func TestTurnLoopKeepsFailureForStructuredParseFailureWithoutToolCalls(t *testing.T) {
	model := &mockModelProvider{
		responses: []types.ChatResponse{
			{Text: "已转给执行侧，稍后给你结论。"},
			{Text: "已转给执行侧，稍后给你结论。"},
			{Text: "已转给执行侧，稍后给你结论。"},
		},
	}
	loop := NewTurnLoop(
		model,
		&mockToolExecutor{},
		nil,
		NewRouteParser(),
		nil,
		NewHookExecutor(),
		&mockPromptRenderer{messages: []types.Message{{Role: "user", Content: "review"}}},
	)
	result, err := loop.Run(context.Background(), types.AgentConfig{
		Model:      types.ModelConfig{Model: "gpt-4o-mini"},
		Loop:       types.LoopConfig{MaxRounds: 3},
		Structured: degradeTestSchema(),
	}, types.AgentRequest{})
	require.NoError(t, err)
	require.Equal(t, types.TurnFailed, result.Status)
	require.Contains(t, result.Error, "parse structured output")
	require.Equal(t, 3, model.callCount)
}

// Valid JSON that omits a required key is a schema violation, not prose: the
// model was told which keys are missing and must keep failing.
func TestTurnLoopKeepsFailureForMissingRequiredField(t *testing.T) {
	model := &mockModelProvider{
		responses: []types.ChatResponse{
			{Text: "reading", ToolCalls: []types.ToolCall{{ID: "call-1", Name: "Read"}}},
			{Text: "{\"reply\":\"only reply\"}"},
			{Text: "{\"reply\":\"only reply\"}"},
		},
	}
	loop := NewTurnLoop(
		model,
		&mockToolExecutor{},
		nil,
		NewRouteParser(),
		nil,
		NewHookExecutor(),
		&mockPromptRenderer{messages: []types.Message{{Role: "user", Content: "review"}}},
	)
	result, err := loop.Run(context.Background(), types.AgentConfig{
		Model:      types.ModelConfig{Model: "gpt-4o-mini"},
		Loop:       types.LoopConfig{MaxRounds: 3},
		Structured: degradeTestSchema(),
	}, types.AgentRequest{})
	require.NoError(t, err)
	require.Equal(t, types.TurnFailed, result.Status)
	require.Contains(t, result.Error, "missing required field")
	require.Equal(t, 3, model.callCount)
}

// A broken envelope is not prose: the half-written JSON must not reach the user
// as the answer, so the turn keeps failing the way it did before degradation.
func TestTurnLoopKeepsFailureForTruncatedJSONEnvelope(t *testing.T) {
	broken := `{"reply":"xx"`
	model := &mockModelProvider{
		responses: []types.ChatResponse{
			{Text: "reading", ToolCalls: []types.ToolCall{{ID: "call-1", Name: "Read"}}},
			{Text: broken},
			{Text: broken},
		},
	}
	loop := NewTurnLoop(
		model,
		&mockToolExecutor{},
		nil,
		NewRouteParser(),
		nil,
		NewHookExecutor(),
		&mockPromptRenderer{messages: []types.Message{{Role: "user", Content: "review"}}},
	)
	result, err := loop.Run(context.Background(), types.AgentConfig{
		Model:      types.ModelConfig{Model: "gpt-4o-mini"},
		Loop:       types.LoopConfig{MaxRounds: 3},
		Structured: degradeTestSchema(),
	}, types.AgentRequest{})
	require.NoError(t, err)
	require.Equal(t, types.TurnFailed, result.Status)
	require.Contains(t, result.Error, "parse structured output")
	require.Nil(t, result.Parsed)
	require.Equal(t, 3, model.callCount)
}

// A schema that declares no reply field must not get one invented by the
// degraded envelope; the prose answer still reaches the user as the reply.
func TestTurnLoopDegradesProseWithoutReplyFieldInSchema(t *testing.T) {
	prose := "已核实完毕：结论是 A，未提交。"
	model := &mockModelProvider{
		responses: []types.ChatResponse{
			{Text: "reading", ToolCalls: []types.ToolCall{{ID: "call-1", Name: "Read"}}},
			{Text: prose},
			{Text: prose},
		},
	}
	loop := NewTurnLoop(
		model,
		&mockToolExecutor{},
		nil,
		NewRouteParser(),
		nil,
		NewHookExecutor(),
		&mockPromptRenderer{messages: []types.Message{{Role: "user", Content: "review"}}},
	)
	result, err := loop.Run(context.Background(), types.AgentConfig{
		Model: types.ModelConfig{Model: "gpt-4o-mini"},
		Loop:  types.LoopConfig{MaxRounds: 3},
		Structured: &types.StructuredOutput{
			Type: "json",
			Schema: map[string]any{
				"verdict": map[string]any{"type": "string", "required": true},
				"next":    map[string]any{"type": "object", "required": true},
			},
		},
	}, types.AgentRequest{})
	require.NoError(t, err)
	require.Equal(t, types.TurnCompleted, result.Status)
	require.Equal(t, prose, result.Reply)
	parsed, ok := result.Parsed.(map[string]any)
	require.True(t, ok)
	_, hasReply := parsed["reply"]
	require.False(t, hasReply)
	require.Equal(t, "", parsed["verdict"])
	require.Equal(t, map[string]any{}, parsed["next"])
	require.Equal(t, types.NextProceed, result.Next.Action)
	require.Equal(t, 3, model.callCount)
}

// The parse-failure message stays distinct from a schema violation so callers
// can tell "not a JSON object" from "JSON object missing a field".
func TestParseAndValidateReportsErrorKinds(t *testing.T) {
	m := NewStructuredOutputManager()
	_, err := m.ParseAndValidate("not json", &types.StructuredOutput{Type: "json", Schema: map[string]any{}})
	require.Error(t, err)
	require.Contains(t, err.Error(), "parse structured output")

	_, err = m.ParseAndValidate(`["ok"]`, &types.StructuredOutput{
		Type: "json",
		Schema: map[string]any{
			"reply": map[string]any{"type": "string", "required": true},
		},
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "expected a JSON object, got array")

	_, err = m.ParseAndValidate(`{"reply":"only reply"}`, &types.StructuredOutput{
		Type: "json",
		Schema: map[string]any{
			"reply": map[string]any{"type": "string", "required": false},
			"next":  map[string]any{"type": "object", "required": true},
		},
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "missing required field: next")
}

// A prose answer that quotes an empty JSON array is prose, not an envelope:
// after a tool call it has to degrade like any other prose reply.
func TestTurnLoopDegradesProseQuotingJSONArrayAfterToolCall(t *testing.T) {
	prose := "进度更新：检查项 X 尚未完成，当前结果 pending=[]，稍后继续。"
	model := &mockModelProvider{
		responses: []types.ChatResponse{
			{Text: "reading", ToolCalls: []types.ToolCall{{ID: "call-1", Name: "Read"}}},
			{Text: prose},
			{Text: prose},
			{Text: prose},
		},
	}
	loop := NewTurnLoop(
		model,
		&mockToolExecutor{},
		nil,
		NewRouteParser(),
		nil,
		NewHookExecutor(),
		&mockPromptRenderer{messages: []types.Message{{Role: "user", Content: "review"}}},
	)
	capture := &degradeLogCapture{}
	logging.SetDefault(capture)
	defer logging.SetDefault(nil)
	result, err := loop.Run(context.Background(), types.AgentConfig{
		Model:      types.ModelConfig{Model: "gpt-4o-mini"},
		Loop:       types.LoopConfig{MaxRounds: 4},
		Structured: degradeTestSchema(),
	}, types.AgentRequest{})
	require.NoError(t, err)
	require.Contains(t, capture.warnings, "structured output degraded to plain reply")
	require.Equal(t, types.TurnCompleted, result.Status)
	require.Equal(t, prose, result.Reply)
	require.Empty(t, result.Error)
	parsed, ok := result.Parsed.(map[string]any)
	require.True(t, ok)
	require.Equal(t, prose, parsed["reply"])
	require.Equal(t, "", parsed["verdict"])
	require.Equal(t, []any{}, parsed["findings"])
	require.Equal(t, map[string]any{}, parsed["next"])
}

// A JSON object quoted inside prose is not an envelope either: the model wrote
// prose, so the turn degrades instead of failing on a schema the snippet never
// meant to satisfy.
func TestTurnLoopDegradesProseQuotingJSONObjectAfterToolCall(t *testing.T) {
	prose := `进度：配置示例 {"action":"proceed"} 只是引用，本轮仍未完成。`
	model := &mockModelProvider{
		responses: []types.ChatResponse{
			{Text: "reading", ToolCalls: []types.ToolCall{{ID: "call-1", Name: "Read"}}},
			{Text: prose},
			{Text: prose},
			{Text: prose},
		},
	}
	loop := NewTurnLoop(
		model,
		&mockToolExecutor{},
		nil,
		NewRouteParser(),
		nil,
		NewHookExecutor(),
		&mockPromptRenderer{messages: []types.Message{{Role: "user", Content: "review"}}},
	)
	capture := &degradeLogCapture{}
	logging.SetDefault(capture)
	defer logging.SetDefault(nil)
	result, err := loop.Run(context.Background(), types.AgentConfig{
		Model:      types.ModelConfig{Model: "gpt-4o-mini"},
		Loop:       types.LoopConfig{MaxRounds: 4},
		Structured: degradeTestSchema(),
	}, types.AgentRequest{})
	require.NoError(t, err)
	require.Contains(t, capture.warnings, "structured output degraded to plain reply")
	require.Equal(t, types.TurnCompleted, result.Status)
	require.Equal(t, prose, result.Reply)
}

// A JSON scalar is still a JSON document, not prose: answering `"ok"` or `true`
// to a schema that requires an object must fail the turn instead of degrading.
func TestTurnLoopKeepsFailureForJSONScalarAfterToolCall(t *testing.T) {
	for _, scalar := range []string{`"ok"`, `true`, `42`, `null`} {
		t.Run(scalar, func(t *testing.T) {
			model := &mockModelProvider{
				responses: []types.ChatResponse{
					{Text: "reading", ToolCalls: []types.ToolCall{{ID: "call-1", Name: "Read"}}},
					{Text: scalar},
					{Text: scalar},
				},
			}
			loop := NewTurnLoop(
				model,
				&mockToolExecutor{},
				nil,
				NewRouteParser(),
				nil,
				NewHookExecutor(),
				&mockPromptRenderer{messages: []types.Message{{Role: "user", Content: "review"}}},
			)
			result, err := loop.Run(context.Background(), types.AgentConfig{
				Model:      types.ModelConfig{Model: "gpt-4o-mini"},
				Loop:       types.LoopConfig{MaxRounds: 3},
				Structured: degradeTestSchema(),
			}, types.AgentRequest{})
			require.NoError(t, err)
			require.Equal(t, types.TurnFailed, result.Status)
			require.Contains(t, result.Error, "expected a JSON object")
		})
	}
}

// A fenced JSON block is an envelope even when it fails the schema: its
// content must not be relayed to the user as a prose reply.
func TestTurnLoopKeepsFailureForFencedJSONEnvelopeAfterToolCall(t *testing.T) {
	fenced := "```json\n[\"ok\"]\n```"
	model := &mockModelProvider{
		responses: []types.ChatResponse{
			{Text: "reading", ToolCalls: []types.ToolCall{{ID: "call-1", Name: "Read"}}},
			{Text: fenced},
			{Text: fenced},
		},
	}
	loop := NewTurnLoop(
		model,
		&mockToolExecutor{},
		nil,
		NewRouteParser(),
		nil,
		NewHookExecutor(),
		&mockPromptRenderer{messages: []types.Message{{Role: "user", Content: "review"}}},
	)
	result, err := loop.Run(context.Background(), types.AgentConfig{
		Model:      types.ModelConfig{Model: "gpt-4o-mini"},
		Loop:       types.LoopConfig{MaxRounds: 3},
		Structured: degradeTestSchema(),
	}, types.AgentRequest{})
	require.NoError(t, err)
	require.Equal(t, types.TurnFailed, result.Status)
	require.Contains(t, result.Error, "parse structured output")
}

func TestStructuredSubmitSchemaMapsFieldsAndRequired(t *testing.T) {
	schema, ok := structuredSubmitSchema(&types.StructuredOutput{Type: "json", Schema: map[string]any{
		"reply": map[string]any{"type": "string", "required": true},
		"phase": map[string]any{"type": "string", "enum": []any{"running", "done"}},
		"next": map[string]any{
			"type":     "object",
			"required": true,
			"properties": map[string]any{
				"action": map[string]any{"type": "string"},
				"reason": map[string]any{"type": "string"},
			},
		},
	}})
	require.True(t, ok)
	require.Equal(t, StructuredSubmitTool, schema.Name)
	require.Equal(t, []string{"next", "reply"}, schema.Required)
	require.Equal(t, "string", schema.Properties["reply"].Type)
	require.Equal(t, []string{"running", "done"}, schema.Properties["phase"].Enum)
	require.Contains(t, schema.Properties["next"].Description, "action")

	_, ok = structuredSubmitSchema(nil)
	require.False(t, ok)
}

func TestTurnLoopAcceptsStructuredResultFromSubmitTool(t *testing.T) {
	model := &mockModelProvider{
		responses: []types.ChatResponse{{
			ToolCalls: []types.ToolCall{{
				ID:   "call-submit",
				Name: StructuredSubmitTool,
				Arguments: map[string]any{
					"reply":  "已核实，一切正常。",
					"intent": "fact",
				},
			}},
		}},
	}
	loop := NewTurnLoop(
		model,
		&mockToolExecutor{},
		nil,
		NewRouteParser(),
		nil,
		NewHookExecutor(),
		&mockPromptRenderer{messages: []types.Message{{Role: "user", Content: "hello"}}},
	)
	result, err := loop.Run(context.Background(), types.AgentConfig{
		Name:  "structured-agent",
		Model: types.ModelConfig{Model: "gpt-4o-mini"},
		Loop:  types.LoopConfig{MaxRounds: 3},
		Structured: &types.StructuredOutput{
			Type: "json",
			Schema: map[string]any{
				"reply":  map[string]any{"type": "string", "required": true},
				"intent": map[string]any{"type": "string", "required": true},
			},
		},
	}, types.AgentRequest{})
	require.NoError(t, err)
	require.Equal(t, types.TurnCompleted, result.Status)
	require.Equal(t, "已核实，一切正常。", result.Reply)
	require.Equal(t, 1, model.callCount, "the submit call is the answer, not a tool round-trip")

	var advertised bool
	for _, schema := range model.lastTools {
		if schema.Name == StructuredSubmitTool {
			advertised = true
		}
	}
	require.True(t, advertised)
}
