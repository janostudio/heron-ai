package call

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func classifyServer(t *testing.T, payload string) (*httptest.Server, *map[string]any) {
	t.Helper()
	captured := map[string]any{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/systemone/v1/systemone", r.URL.Path)
		raw, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(raw, &captured))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(payload))
	}))
	t.Cleanup(server.Close)
	return server, &captured
}

func classifyCapabilities(baseURL string) []types.CapabilityModel {
	return []types.CapabilityModel{{
		Name: "jev-test", Type: "decision", APIFamily: "systemone",
		BaseURL: baseURL + "/systemone/v1", APIKey: "test-key",
	}}
}

func classifyRequest() types.CallRequest {
	return types.CallRequest{
		FlowSession: types.FlowSession{ID: "fs_test_session"},
		FlowTurn:    types.FlowTurn{ID: "tt_test_turn"},
		TeamSession: types.TeamSession{ID: "ts_test"},
		TeamTurn:    types.TeamTurn{ID: "ttm_test", TeamID: "triage"},
		Input:       "这段改动会牵动三个模块",
		Call: types.Call{
			ID:   "judge",
			Type: types.CallClassify,
			Classify: &types.ClassifySpec{
				StateFrom: "user_message",
				Questions: []types.ClassifyQuestion{
					{ID: "needs_code", Type: "noul", Instructions: "需要改代码吗？"},
				},
			},
			Output: types.OutputSpec{Record: "Judgement"},
		},
	}
}

// TestClassifyExecutorWritesARoutableVerdict is the contract with the Flow: the
// record it writes is what on_proceed.from_record reads.
func TestClassifyExecutorWritesARoutableVerdict(t *testing.T) {
	server, request := classifyServer(t, `{
	  "model": "jev-test",
	  "answers": {"needs_code": {"type": "noul", "noul": 0.81}},
	  "usage": {"input_tokens": 96}
	}`)

	executor := NewClassifyExecutor(classifyCapabilities(server.URL))
	require.Equal(t, types.CallClassify, executor.Type())

	result, err := executor.Execute(context.Background(), classifyRequest())
	require.NoError(t, err)
	require.Equal(t, types.TurnCompleted, result.Status)
	require.Len(t, result.Records, 1)

	record := result.Records[0]
	require.Equal(t, "Judgement", record.Name)
	require.Equal(t, "classify_result", record.Kind)
	require.Equal(t, "yes", record.Data[types.RecordVerdictKey])

	// The record is enough for a Route to make a decision without the executor.
	route := types.Route{
		FromRecord: "Judgement",
		Routes:     map[string][]string{"yes": {"coding"}, "no": {"answer"}},
		Default:    []string{"answer"},
	}
	require.Equal(t, []string{"coding"}, route.ResolveFromRecords(result.Records))

	// The turn input travelled as state; questions travelled typed.
	require.Equal(t, "这段改动会牵动三个模块", (*request)["state"])
	require.Equal(t, 96, result.Usage.PromptTokens)
}

// TestClassifyExecutorReadsStateFromARecord is the two-step shape: an agent
// produces findings, the judgement reads them. A judgement about an empty prompt
// would be a guess, so the record is the only sensible source.
func TestClassifyExecutorReadsStateFromARecord(t *testing.T) {
	server, request := classifyServer(t, `{"answers":{"needs_code":{"type":"noul","noul":0.2}}}`)

	req := classifyRequest()
	req.Call.Classify.StateFrom = "Findings"
	req.Input = ""
	req.Records = []types.SharedRecord{{
		Name: "Findings",
		Data: map[string]any{"files": 3, "risk": "high"},
	}}

	result, err := NewClassifyExecutor(classifyCapabilities(server.URL)).Execute(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, types.TurnCompleted, result.Status)
	require.Equal(t, "no", result.Records[0].Data[types.RecordVerdictKey])

	state, _ := (*request)["state"].(string)
	require.Contains(t, state, "\"risk\":\"high\"", "the record is serialized into the state")
}

func TestClassifyExecutorUsesVerdictFrom(t *testing.T) {
	server, _ := classifyServer(t, `{
	  "answers": {
	    "owner": {"type": "choice", "choice": "backend", "confidence": 0.7},
	    "urgency": {"type": "score", "score": 2}
	  }
	}`)

	req := classifyRequest()
	req.Call.Classify.VerdictFrom = "owner"
	req.Call.Classify.Questions = []types.ClassifyQuestion{
		{ID: "owner", Type: "choice", Instructions: "谁来处理", Options: []string{"backend", "frontend"}},
		{ID: "urgency", Type: "score", Instructions: "多急", Levels: []string{"低", "中", "高"}},
	}

	result, err := NewClassifyExecutor(classifyCapabilities(server.URL)).Execute(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, "backend", result.Records[0].Data[types.RecordVerdictKey])
}

func TestClassifyExecutorFailsWithoutADecisionModel(t *testing.T) {
	executor := NewClassifyExecutor(nil)
	result, err := executor.Execute(context.Background(), classifyRequest())
	require.Error(t, err)
	require.Equal(t, types.TurnFailed, result.Status)
	require.Contains(t, result.Error, "no decision model")
}

func TestClassifyExecutorFailsWhenStateCannotBeResolved(t *testing.T) {
	executor := NewClassifyExecutor(classifyCapabilities("https://api.example.com"))
	req := classifyRequest()
	req.Call.Classify.StateFrom = "Missing"
	req.Input = ""

	result, err := executor.Execute(context.Background(), req)
	require.Error(t, err)
	require.Equal(t, types.TurnFailed, result.Status)
	require.Contains(t, result.Error, "no record named")
}

func TestClassifyExecutorHonoursTheTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		_, _ = w.Write([]byte(`{"answers":{"needs_code":{"type":"noul","noul":0.9}}}`))
	}))
	t.Cleanup(server.Close)

	req := classifyRequest()
	req.Call.Classify.Timeout = "50ms"

	result, err := NewClassifyExecutor(classifyCapabilities(server.URL)).Execute(context.Background(), req)
	require.Error(t, err)
	require.Equal(t, types.TurnFailed, result.Status)
}
