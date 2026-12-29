package view

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestProjectUsagePayloadProjectsCacheFields(t *testing.T) {
	t.Run("flagged with a hit", func(t *testing.T) {
		payload := map[string]any{
			"text": "hi",
			"usage": map[string]any{
				"prompt_tokens":           200,
				"completion_tokens":       20,
				"prompt_cache_hit_tokens": 50,
				"cache_reported":          true,
			},
		}
		out := projectUsagePayload(payload)
		usage := out["usage"].(map[string]any)
		assert.Equal(t, true, usage["cache_reported"])
		assert.InDelta(t, 25.0, usage["cache_hit_rate"], 0.001)
		// Other payload and usage fields survive.
		assert.Equal(t, "hi", out["text"])
		assert.Equal(t, float64(200), usage["prompt_tokens"])
		assert.Equal(t, float64(20), usage["completion_tokens"])
		assert.Equal(t, float64(50), usage["prompt_cache_hit_tokens"])
		// The input map is never mutated: the projected rate must not appear there.
		_, added := payload["usage"].(map[string]any)["cache_hit_rate"]
		assert.False(t, added, "projectUsagePayload must not mutate its input")
	})

	t.Run("legacy record without the flag but with a hit", func(t *testing.T) {
		out := projectUsagePayload(map[string]any{
			"usage": map[string]any{
				"prompt_tokens":           400,
				"cache_read_input_tokens": 100,
			},
		})
		usage := out["usage"].(map[string]any)
		assert.Equal(t, true, usage["cache_reported"], "a non-zero cache counter marks a legacy record as reported")
		assert.InDelta(t, 25.0, usage["cache_hit_rate"], 0.001)
	})

	t.Run("legacy record with only cache creation is reported with 0 hits", func(t *testing.T) {
		out := projectUsagePayload(map[string]any{
			"usage": map[string]any{
				"prompt_tokens":               100,
				"cache_creation_input_tokens": 30,
			},
		})
		usage := out["usage"].(map[string]any)
		assert.Equal(t, true, usage["cache_reported"])
		assert.InDelta(t, 0.0, usage["cache_hit_rate"], 0.001)
	})

	t.Run("no cache data at all is unreported", func(t *testing.T) {
		out := projectUsagePayload(map[string]any{
			"usage": map[string]any{"prompt_tokens": 120, "completion_tokens": 10},
		})
		usage := out["usage"].(map[string]any)
		assert.Equal(t, false, usage["cache_reported"])
		assert.InDelta(t, 0.0, usage["cache_hit_rate"], 0.001)
	})

	t.Run("over-reported hit clamps at 100", func(t *testing.T) {
		out := projectUsagePayload(map[string]any{
			"usage": map[string]any{"prompt_tokens": 100, "cache_read_input_tokens": 250, "cache_reported": true},
		})
		usage := out["usage"].(map[string]any)
		assert.Equal(t, true, usage["cache_reported"])
		assert.InDelta(t, 100.0, usage["cache_hit_rate"], 0.001)
	})

	t.Run("payload without usage passes through unchanged", func(t *testing.T) {
		payload := map[string]any{"text": "no usage here"}
		out := projectUsagePayload(payload)
		assert.Equal(t, payload, out)
	})
}

func TestWithProjectedUsageOnlyTouchesModelResponse(t *testing.T) {
	header := types.EventHeader{Seq: 3, Type: types.EventAgentModelResponse, FlowSessionID: "fs", FlowTurnID: "ft", CreatedAt: time.Now().UTC()}
	event := storage.SessionEvent{
		EventHeader: header,
		Payload:     map[string]any{"usage": map[string]any{"prompt_tokens": 50, "cache_read_input_tokens": 25}},
	}
	projected := withProjectedUsage(event)
	usage, ok := projected.Payload["usage"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, true, usage["cache_reported"])
	assert.InDelta(t, 50.0, usage["cache_hit_rate"], 0.001)
	// The original event keeps its payload untouched.
	_, added := event.Payload["usage"].(map[string]any)["cache_hit_rate"]
	assert.False(t, added)

	other := storage.SessionEvent{
		EventHeader: types.EventHeader{Seq: 4, Type: types.EventFlowTurnStarted, CreatedAt: time.Now().UTC()},
		Payload:     map[string]any{"usage": map[string]any{"prompt_tokens": 50}},
	}
	assert.Equal(t, other.Payload, withProjectedUsage(other).Payload, "non model-response events stay as they are")

	noUsage := storage.SessionEvent{
		EventHeader: types.EventHeader{Seq: 5, Type: types.EventAgentModelResponse, CreatedAt: time.Now().UTC()},
		Payload:     map[string]any{"text": "hi"},
	}
	assert.Equal(t, noUsage.Payload, withProjectedUsage(noUsage).Payload)
}

func TestProjectEventCarriesProjectedUsage(t *testing.T) {
	event := storage.SessionEvent{
		EventHeader: types.EventHeader{Seq: 9, Type: types.EventAgentModelResponse, FlowTurnID: "ft_x", CreatedAt: time.Now().UTC()},
		Payload: map[string]any{
			"usage": map[string]any{"prompt_tokens": 80, "prompt_cache_hit_tokens": 20},
		},
	}
	view := projectEvent(event, fieldsSummary)
	usage, ok := view.Payload["usage"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, true, usage["cache_reported"])
	assert.InDelta(t, 25.0, usage["cache_hit_rate"], 0.001)

	// A payload over the cap is still reported as truncated using the same
	// projected payload the view would carry.
	big := storage.SessionEvent{
		EventHeader: types.EventHeader{Seq: 10, Type: types.EventAgentModelResponse, CreatedAt: time.Now().UTC()},
		Payload: map[string]any{
			"usage": map[string]any{"prompt_tokens": 10},
			"blob":  string(make([]byte, maxPayloadBytes+16)),
		},
	}
	bigView := projectEvent(big, fieldsSummary)
	require.True(t, bigView.Truncated)
	assert.Equal(t, true, bigView.Payload["truncated"])
}

func TestWriteSessionEventProjectsUsage(t *testing.T) {
	event := storage.SessionEvent{
		EventHeader: types.EventHeader{Seq: 11, Type: types.EventAgentModelResponse, CreatedAt: time.Now().UTC()},
		Payload:     map[string]any{"usage": map[string]any{"prompt_tokens": 40, "cache_read_input_tokens": 10}},
	}
	raw, err := json.Marshal(withProjectedUsage(event))
	require.NoError(t, err)
	var decoded struct {
		Payload map[string]any `json:"payload"`
	}
	require.NoError(t, json.Unmarshal(raw, &decoded))
	usage := decoded.Payload["usage"].(map[string]any)
	assert.Equal(t, true, usage["cache_reported"])
	assert.InDelta(t, 25.0, usage["cache_hit_rate"], 0.001)
}
