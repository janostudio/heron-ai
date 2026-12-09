package tool

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// decisionServer stands in for a decision model and records the request so the
// test can assert the shape the tool sends.
func decisionServer(t *testing.T, status int, payload string) (*httptest.Server, *map[string]any) {
	t.Helper()
	captured := map[string]any{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/systemone/v1/systemone", r.URL.Path)
		require.Equal(t, "Bearer test-key", r.Header.Get("Authorization"))
		raw, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(raw, &captured))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(payload))
	}))
	t.Cleanup(server.Close)
	return server, &captured
}

func decisionCapability(baseURL string) []types.CapabilityModel {
	return []types.CapabilityModel{{
		Name: "jev-test", Type: "decision", APIFamily: "systemone",
		BaseURL: baseURL + "/systemone/v1", APIKey: "test-key",
	}}
}

// TestJudgeToolReadsANoulVerdict covers the common case: a yes/no question comes
// back as a probability, and the tool has to collapse it to one of two strings
// because that is what a caller can branch on.
func TestJudgeToolReadsANoulVerdict(t *testing.T) {
	server, request := decisionServer(t, http.StatusOK, `{
	  "model": "jev-test",
	  "answers": {"needs_code": {"type": "noul", "noul": 0.82}},
	  "usage": {"input_tokens": 143},
	  "latency_ms": 210
	}`)

	tool := NewJudgeTool(decisionCapability(server.URL), types.JudgeToolConfig{
		Enabled: true, NoulThreshold: 0.5, TimeoutMS: 5000,
	})
	require.NotNil(t, tool)

	result, err := tool.Execute(context.Background(), map[string]any{
		"state": "改一行也会牵动三个模块，回归面很大",
		"questions": []any{
			map[string]any{"id": "needs_code", "type": "noul", "instructions": "这个问题需要改代码吗？"},
		},
	})
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	require.Equal(t, "yes", result.Metadata["verdict"])
	require.Contains(t, result.Content, "结论：yes")
	require.Equal(t, 143, result.Metadata["input_tokens"])

	// The wire request carries model, state and the typed question.
	require.Equal(t, "jev-test", (*request)["model"])
	require.Equal(t, "改一行也会牵动三个模块，回归面很大", (*request)["state"])
	questions, ok := (*request)["questions"].(map[string]any)
	require.True(t, ok)
	question := questions["needs_code"].(map[string]any)
	require.Equal(t, "noul", question["type"])
}

// TestJudgeToolThresholdFlipsTheVerdict: the same probability must answer "no"
// once the threshold moves above it. Without this the threshold would be a
// configuration value nobody could observe.
func TestJudgeToolThresholdFlipsTheVerdict(t *testing.T) {
	server, _ := decisionServer(t, http.StatusOK,
		`{"answers":{"needs_code":{"type":"noul","noul":0.62}}}`)

	tool := NewJudgeTool(decisionCapability(server.URL), types.JudgeToolConfig{
		Enabled: true, NoulThreshold: 0.8, TimeoutMS: 5000,
	})
	require.NotNil(t, tool)

	result, err := tool.Execute(context.Background(), map[string]any{
		"state":     "x",
		"questions": []any{map[string]any{"id": "needs_code", "type": "noul", "instructions": "改代码吗"}},
	})
	require.NoError(t, err)
	require.Equal(t, "no", result.Metadata["verdict"])
}

func TestJudgeToolReadsChoiceAndScore(t *testing.T) {
	server, request := decisionServer(t, http.StatusOK, `{
	  "answers": {
	    "owner": {"type": "choice", "choice": "backend", "confidence": 0.71,
	              "probabilities": {"backend": 0.71, "frontend": 0.29}},
	    "urgency": {"type": "score", "score": 2}
	  }
	}`)

	tool := NewJudgeTool(decisionCapability(server.URL), types.JudgeToolConfig{Enabled: true, TimeoutMS: 5000})
	require.NotNil(t, tool)

	result, err := tool.Execute(context.Background(), map[string]any{
		"state":        "登录接口 500，影响所有用户",
		"verdict_from": "owner",
		"questions": []any{
			map[string]any{"id": "owner", "type": "choice", "instructions": "谁来处理",
				"options": []any{"backend", "frontend"}},
			map[string]any{"id": "urgency", "type": "score", "instructions": "紧急程度",
				"levels": []any{"低", "中", "高"}},
		},
	})
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	require.Equal(t, "backend", result.Metadata["verdict"])
	require.Contains(t, result.Content, "urgency: 2")

	// Choice questions travel with their labels as criteria; score questions with
	// their levels, keyed by index.
	questions := (*request)["questions"].(map[string]any)
	choice := questions["owner"].(map[string]any)
	require.Equal(t, "choice", choice["type"])
	require.Contains(t, choice["criteria"], "backend")
	score := questions["urgency"].(map[string]any)
	require.Equal(t, "score", score["type"])
	require.Contains(t, score["criteria"], "0")
}

func TestJudgeToolIsAbsentWithoutADecisionModel(t *testing.T) {
	chatOnly := []types.CapabilityModel{{Name: "some-chat", Type: "chat", BaseURL: "https://api.example.com/v1"}}
	require.Nil(t, NewJudgeTool(chatOnly, types.JudgeToolConfig{Enabled: true}))
	require.Nil(t, NewJudgeTool(decisionCapability("https://api.example.com"), types.JudgeToolConfig{}))
}

func TestJudgeToolRejectsBadInput(t *testing.T) {
	tool := NewJudgeTool(decisionCapability("https://api.example.com"), types.JudgeToolConfig{Enabled: true, TimeoutMS: 5000})
	require.NotNil(t, tool)

	missingState, err := tool.Execute(context.Background(), map[string]any{
		"questions": []any{map[string]any{"id": "q", "instructions": "x"}},
	})
	require.NoError(t, err)
	require.False(t, missingState.Success)
	require.Contains(t, missingState.Error, "state")

	missingQuestions, err := tool.Execute(context.Background(), map[string]any{"state": "x"})
	require.NoError(t, err)
	require.False(t, missingQuestions.Success)
	require.Contains(t, missingQuestions.Error, "questions")
}

func TestJudgeToolReportsProviderFailure(t *testing.T) {
	server, _ := decisionServer(t, http.StatusPaymentRequired, `{"error":{"message":"insufficient credits"}}`)

	tool := NewJudgeTool(decisionCapability(server.URL), types.JudgeToolConfig{Enabled: true, TimeoutMS: 5000})
	require.NotNil(t, tool)

	result, err := tool.Execute(context.Background(), map[string]any{
		"state":     "x",
		"questions": []any{map[string]any{"id": "q", "instructions": "y"}},
	})
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, "402")
}
