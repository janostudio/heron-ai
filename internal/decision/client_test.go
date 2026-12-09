package decision

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// judgeServer answers one decision call and captures the request body.
func judgeServer(t *testing.T, status int, payload string) (*httptest.Server, *map[string]any) {
	t.Helper()
	captured := map[string]any{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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

func testClient(t *testing.T, baseURL string, threshold float64) *Client {
	t.Helper()
	client, ok := NewClient(types.CapabilityModel{
		Name: "jev-test", Type: "decision", APIFamily: "systemone",
		BaseURL: baseURL, APIKey: "test-key",
	}, threshold, 5*time.Second)
	require.True(t, ok)
	return client
}

// TestNoulBecomesAVerdictByThreshold: the API answers a probability, a Route
// matches a string, so the collapse point is here and the raw value survives as
// confidence.
func TestNoulBecomesAVerdictByThreshold(t *testing.T) {
	server, _ := judgeServer(t, http.StatusOK,
		`{"answers":{"q":{"type":"noul","noul":0.62}}}`)

	client := testClient(t, server.URL, 0.5)
	result, err := client.Judge(context.Background(), "state", []Question{
		{ID: "q", Kind: KindNoul, Instructions: "yes or no?"},
	}, "")
	require.NoError(t, err)
	require.Equal(t, "yes", result.Verdict)
	require.Equal(t, 0.62, result.Answers[0].Confidence)

	// The same probability answers no once the threshold moves above it.
	stricter := testClient(t, server.URL, 0.8)
	result, err = stricter.Judge(context.Background(), "state", []Question{
		{ID: "q", Kind: KindNoul, Instructions: "yes or no?"},
	}, "")
	require.NoError(t, err)
	require.Equal(t, "no", result.Verdict)
}

func TestChoiceReturnsTheLabel(t *testing.T) {
	server, request := judgeServer(t, http.StatusOK, `{
	  "answers": {"owner": {"type": "choice", "choice": "backend", "confidence": 0.71,
	                        "probabilities": {"backend": 0.71, "frontend": 0.29}}}
	}`)

	result, err := testClient(t, server.URL, 0.5).Judge(context.Background(), "state", []Question{
		{ID: "owner", Kind: KindChoice, Instructions: "who", Options: []string{"backend", "frontend"}},
	}, "owner")
	require.NoError(t, err)
	require.Equal(t, "backend", result.Verdict)
	require.Equal(t, 0.71, result.Answers[0].Probabilities["backend"])

	// Choice labels travel as criteria: label → label.
	questions := (*request)["questions"].(map[string]any)
	criteria := questions["owner"].(map[string]any)["criteria"].(map[string]any)
	require.Contains(t, criteria, "backend")
}

func TestScoreIsFormattedForReading(t *testing.T) {
	server, request := judgeServer(t, http.StatusOK, `{
	  "answers": {
	    "urgency": {"type": "score", "score": 2},
	    "confidence": {"type": "score", "score": 1.44}
	  }
	}`)

	result, err := testClient(t, server.URL, 0.5).Judge(context.Background(), "state", []Question{
		{ID: "urgency", Kind: KindScore, Instructions: "how urgent", Levels: []string{"low", "mid", "high"}},
		{ID: "confidence", Kind: KindScore, Instructions: "how sure", Levels: []string{"low", "high"}},
	}, "urgency")
	require.NoError(t, err)
	require.Equal(t, "2", result.Verdict, "an integer score keeps no decimals")
	// Answers come back sorted by id, not in request order.
	values := map[string]string{}
	for _, answer := range result.Answers {
		values[answer.ID] = answer.Value
	}
	require.Equal(t, "1.44", values["confidence"])

	// Levels are indexed so the provider can map back to the labels.
	levels := (*request)["questions"].(map[string]any)["urgency"].(map[string]any)["criteria"].(map[string]any)
	require.Contains(t, levels, "0")
	require.Contains(t, levels, "2")
}

func TestVerdictFallsBackToTheOnlyQuestion(t *testing.T) {
	server, _ := judgeServer(t, http.StatusOK, `{"answers":{"only":{"type":"noul","noul":0.9}}}`)

	result, err := testClient(t, server.URL, 0.5).Judge(context.Background(), "state", []Question{
		{ID: "only", Kind: KindNoul, Instructions: "?"},
	}, "")
	require.NoError(t, err)
	require.Equal(t, "yes", result.Verdict)
}

func TestJudgeRejectsBadRequestsBeforeCalling(t *testing.T) {
	client := testClient(t, "https://api.example.com", 0.5)
	ctx := context.Background()

	_, err := client.Judge(ctx, "   ", []Question{{ID: "q", Instructions: "?"}}, "")
	require.Error(t, err, "empty state")

	_, err = client.Judge(ctx, "state", nil, "")
	require.Error(t, err, "no questions")

	_, err = client.Judge(ctx, "state", []Question{{ID: " ", Instructions: "?"}}, "")
	require.Error(t, err, "question without an id")

	_, err = client.Judge(ctx, "state", []Question{{ID: "q", Instructions: "?"}}, "other")
	require.Error(t, err, "verdict_from naming nothing")

	_, err = client.Judge(ctx, "state", []Question{
		{ID: "q", Kind: KindChoice, Instructions: "?", Options: []string{"only"}},
	}, "")
	require.Error(t, err, "choice needs two options")

	_, err = client.Judge(ctx, "state", []Question{
		{ID: "q", Kind: KindScore, Instructions: "?", Levels: []string{"high"}},
	}, "")
	require.Error(t, err, "score needs two levels")

	_, err = client.Judge(ctx, "state", []Question{
		{ID: "q", Kind: "ranking", Instructions: "?"},
	}, "")
	require.Error(t, err, "unknown question type")
}

func TestJudgeSurfacesProviderFailures(t *testing.T) {
	server, _ := judgeServer(t, http.StatusPaymentRequired,
		`{"error":{"type":"insufficient_credits","message":"balance is empty"}}`)
	_, err := testClient(t, server.URL, 0.5).Judge(context.Background(), "state",
		[]Question{{ID: "q", Instructions: "?"}}, "")
	require.Error(t, err)
	require.Contains(t, err.Error(), "402")

	empty, _ := judgeServer(t, http.StatusOK, `{"answers":{}}`)
	_, err = testClient(t, empty.URL, 0.5).Judge(context.Background(), "state",
		[]Question{{ID: "q", Instructions: "?"}}, "")
	require.Error(t, err)
	require.Contains(t, err.Error(), "no answers")
}

// TestJudgeTimesOutRatherThanHanging: a stuck provider must fail the call, not
// the turn.
func TestJudgeTimesOutRatherThanHanging(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		_, _ = w.Write([]byte(`{"answers":{"q":{"type":"noul","noul":0.9}}}`))
	}))
	t.Cleanup(server.Close)

	client, ok := NewClient(types.CapabilityModel{
		Name: "jev-test", Type: "decision", BaseURL: server.URL,
	}, 0.5, 50*time.Millisecond)
	require.True(t, ok)

	_, err := client.Judge(context.Background(), "state", []Question{{ID: "q", Instructions: "?"}}, "")
	require.Error(t, err)
	require.Contains(t, err.Error(), "没有返回")
}

func TestNewClientRejectsNonDecisionModels(t *testing.T) {
	_, ok := NewClient(types.CapabilityModel{Name: "chat", Type: "chat", BaseURL: "https://api.example.com"}, 0.5, time.Second)
	require.False(t, ok, "a chat model cannot serve decisions")

	_, ok = NewClient(types.CapabilityModel{Name: "d", Type: "decision"}, 0.5, time.Second)
	require.False(t, ok, "no endpoint, nothing to call")

	// Out-of-range thresholds fall back to the default rather than making every
	// answer yes or no.
	client, ok := NewClient(types.CapabilityModel{Name: "d", Type: "decision", BaseURL: "https://api.example.com"}, 3, time.Second)
	require.True(t, ok)
	require.Equal(t, 0.5, client.NoulThreshold)
}

// TestAnswersAreOrdered keeps output stable: a caller printing answers should not
// see a different order per run.
func TestAnswersAreOrdered(t *testing.T) {
	server, _ := judgeServer(t, http.StatusOK, `{
	  "answers": {
	    "zeta": {"type": "noul", "noul": 0.9},
	    "alpha": {"type": "noul", "noul": 0.9},
	    "middle": {"type": "noul", "noul": 0.9}
	  }
	}`)

	result, err := testClient(t, server.URL, 0.5).Judge(context.Background(), "state", []Question{
		{ID: "zeta", Instructions: "?"}, {ID: "alpha", Instructions: "?"}, {ID: "middle", Instructions: "?"},
	}, "zeta")
	require.NoError(t, err)
	require.Equal(t, []string{"alpha", "middle", "zeta"},
		[]string{result.Answers[0].ID, result.Answers[1].ID, result.Answers[2].ID})
	require.Equal(t, "yes", result.Verdict)
	require.True(t, strings.HasPrefix(result.Verdict, "y"))
}
