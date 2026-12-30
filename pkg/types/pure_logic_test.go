package types

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestContextConfigWithDefaults(t *testing.T) {
	tests := []struct {
		name string
		in   ContextConfig
		want ContextConfig
	}{
		{
			name: "all zero falls back to defaults",
			in:   ContextConfig{},
			want: ContextConfig{TargetRatio: 0.45, CompactionThreshold: 0.90},
		},
		{
			name: "ratio out of range clamps to default",
			in:   ContextConfig{TargetRatio: -1, CompactionThreshold: 1.5},
			want: ContextConfig{TargetRatio: 0.45, CompactionThreshold: 0.90},
		},
		{
			name: "valid ratios preserved",
			in:   ContextConfig{TargetRatio: 0.55, CompactionThreshold: 0.75},
			want: ContextConfig{TargetRatio: 0.55, CompactionThreshold: 0.75},
		},
		{
			name: "negative tool output chars clamps to zero",
			in:   ContextConfig{MaxToolOutputChars: -5},
			want: ContextConfig{TargetRatio: 0.45, CompactionThreshold: 0.90},
		},
		{
			name: "compactor preserved",
			in:   ContextConfig{Compactor: "mechanical"},
			want: ContextConfig{TargetRatio: 0.45, CompactionThreshold: 0.90, Compactor: "mechanical"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.in.WithDefaults()
			require.Equal(t, tt.want, got)
		})
	}
}

func TestModelConfigOutputTokenLimit(t *testing.T) {
	intPtr := func(v int) *int { return &v }

	t.Run("max_output_tokens takes priority", func(t *testing.T) {
		c := ModelConfig{MaxOutputTokens: intPtr(512), MaxTokens: 1024}
		got := c.OutputTokenLimit()
		require.NotNil(t, got)
		require.Equal(t, 512, *got)
	})

	t.Run("falls back to deprecated max_tokens", func(t *testing.T) {
		c := ModelConfig{MaxTokens: 1024}
		got := c.OutputTokenLimit()
		require.NotNil(t, got)
		require.Equal(t, 1024, *got)
	})

	t.Run("max_tokens zero ignored", func(t *testing.T) {
		c := ModelConfig{MaxTokens: 0}
		require.Nil(t, c.OutputTokenLimit())
	})

	t.Run("max_tokens negative ignored", func(t *testing.T) {
		c := ModelConfig{MaxTokens: -5}
		require.Nil(t, c.OutputTokenLimit())
	})

	t.Run("neither set returns nil", func(t *testing.T) {
		c := ModelConfig{}
		require.Nil(t, c.OutputTokenLimit())
	})
}

func TestRuntimeLimitsWithDefaults(t *testing.T) {
	t.Run("all zero falls back to defaults", func(t *testing.T) {
		got := (RuntimeLimits{}).WithDefaults()
		require.Equal(t, RuntimeLimits{
			MaxTeamTurns:                 100,
			MaxCallsPerTeamTurn:          100,
			MaxAgentRounds:               200,
			MaxParallel:                  20,
			MaxCoordinateRetries:         20,
			MaxActiveTeamSessions:        100,
			TaskSessionOverflow:          TaskSessionOverflowQueue,
			TaskSessionOverflowTimeoutMs: 60000,
			MaxTaskContextDepth:          10,
		}, got)
	})

	t.Run("each negative field falls back independently", func(t *testing.T) {
		in := RuntimeLimits{
			MaxTeamTurns:          -1,
			MaxCallsPerTeamTurn:   -1,
			MaxAgentRounds:        -1,
			MaxParallel:           -1,
			MaxCoordinateRetries:  -1,
			MaxActiveTeamSessions: -1,
			MaxTaskContextDepth:   -1,
		}
		got := in.WithDefaults()
		require.Equal(t, RuntimeLimits{
			MaxTeamTurns:                 100,
			MaxCallsPerTeamTurn:          100,
			MaxAgentRounds:               200,
			MaxParallel:                  20,
			MaxCoordinateRetries:         20,
			MaxActiveTeamSessions:        100,
			TaskSessionOverflow:          TaskSessionOverflowQueue,
			TaskSessionOverflowTimeoutMs: 60000,
			MaxTaskContextDepth:          10,
		}, got)
	})

	t.Run("positive values preserved", func(t *testing.T) {
		in := RuntimeLimits{
			MaxTeamTurns:                 5,
			MaxCallsPerTeamTurn:          6,
			MaxAgentRounds:               7,
			MaxParallel:                  9,
			MaxCoordinateRetries:         10,
			MaxActiveTeamSessions:        4,
			TaskSessionOverflow:          TaskSessionOverflowFail,
			TaskSessionOverflowTimeoutMs: 1234,
			MaxTaskContextDepth:          2,
		}
		got := in.WithDefaults()
		require.Equal(t, in, got)
	})
}

func TestContentPartMarshalUnmarshal(t *testing.T) {
	t.Run("text part roundtrip", func(t *testing.T) {
		in := ContentPart{Type: "text", Text: "hello"}
		data, err := json.Marshal(in)
		require.NoError(t, err)

		var out ContentPart
		require.NoError(t, json.Unmarshal(data, &out))
		require.Equal(t, in, out)
	})

	t.Run("image source roundtrip", func(t *testing.T) {
		in := ContentPart{
			Type: "image",
			Media: &MediaAttachment{
				ID:         "img-1",
				Name:       "photo.png",
				MIMEType:   "image/png",
				SizeBytes:  1024,
				SourceType: "base64",
				DataBase64: "aGVsbG8=",
			},
		}
		data, err := json.Marshal(in)
		require.NoError(t, err)

		// Marshal must emit the "source" form, not nested "media".
		var raw map[string]any
		require.NoError(t, json.Unmarshal(data, &raw))
		require.Contains(t, raw, "source")
		require.NotContains(t, raw, "media")

		var out ContentPart
		require.NoError(t, json.Unmarshal(data, &out))
		require.Equal(t, in.Type, out.Type)
		require.NotNil(t, out.Media)
		require.Equal(t, in.Media.ID, out.Media.ID)
		require.Equal(t, in.Media.Name, out.Media.Name)
		require.Equal(t, in.Media.MIMEType, out.Media.MIMEType)
		require.Equal(t, in.Media.SizeBytes, out.Media.SizeBytes)
		require.Equal(t, in.Media.SourceType, out.Media.SourceType)
		require.Equal(t, in.Media.DataBase64, out.Media.DataBase64)
	})

	t.Run("file roundtrip", func(t *testing.T) {
		in := ContentPart{
			Type: "file",
			Media: &MediaAttachment{
				ID:         "f-1",
				Name:       "report.pdf",
				MIMEType:   "application/pdf",
				SizeBytes:  2048,
				SourceType: "stored",
				StorageRef: "ref-123",
				SHA256:     "abc",
			},
		}
		data, err := json.Marshal(in)
		require.NoError(t, err)

		var raw map[string]any
		require.NoError(t, json.Unmarshal(data, &raw))
		require.Contains(t, raw, "file")
		require.NotContains(t, raw, "media")

		var out ContentPart
		require.NoError(t, json.Unmarshal(data, &out))
		require.NotNil(t, out.Media)
		require.Equal(t, "report.pdf", out.Media.Name)
		require.Equal(t, "ref-123", out.Media.StorageRef)
		require.Equal(t, "abc", out.Media.SHA256)
	})

	t.Run("unmarshal legacy media form", func(t *testing.T) {
		var out ContentPart
		err := json.Unmarshal([]byte(`{
			"type": "image",
			"media": {"id": "m-1", "name": "x.png", "mime_type": "image/png"}
		}`), &out)
		require.NoError(t, err)
		require.NotNil(t, out.Media)
		require.Equal(t, "m-1", out.Media.ID)
		require.Equal(t, "x.png", out.Media.Name)
	})

	t.Run("media kind filled from type", func(t *testing.T) {
		var out ContentPart
		err := json.Unmarshal([]byte(`{
			"type": "audio",
			"source": {"type": "base64", "data": "AAAA"}
		}`), &out)
		require.NoError(t, err)
		require.NotNil(t, out.Media)
		require.Equal(t, "audio", out.Media.Kind)
		require.Equal(t, "base64", out.Media.SourceType)
		require.Equal(t, "AAAA", out.Media.DataBase64)
	})
}

func TestRouteUnmarshalYAML(t *testing.T) {
	t.Run("short list form", func(t *testing.T) {
		var r Route
		err := yaml.Unmarshal([]byte("[research, fix]\n"), &r)
		require.NoError(t, err)
		require.Equal(t, NextProceed, r.Action)
		require.Equal(t, []string{"research", "fix"}, r.Teams)
	})

	t.Run("mapping form", func(t *testing.T) {
		var r Route
		err := yaml.Unmarshal([]byte(`
action: coordinate
teams: [research, fix]
reason: needs diagnosis
`), &r)
		require.NoError(t, err)
		require.Equal(t, NextCoordinate, r.Action)
		require.Equal(t, []string{"research", "fix"}, r.Teams)
		require.Equal(t, "needs diagnosis", r.Reason)
	})

	t.Run("mapping with caller team", func(t *testing.T) {
		var r Route
		err := yaml.Unmarshal([]byte(`
action: return
caller_team: coordinator
`), &r)
		require.NoError(t, err)
		require.Equal(t, NextReturn, r.Action)
		require.Equal(t, "coordinator", r.CallerTeam)
	})
}

func TestOutputSpecIsZero(t *testing.T) {
	tests := []struct {
		name string
		in   OutputSpec
		want bool
	}{
		{"empty", OutputSpec{}, true},
		{"from set", OutputSpec{From: "x"}, false},
		{"record set", OutputSpec{Record: "x"}, false},
		{"records set", OutputSpec{Records: []OutputBinding{{From: "a", Record: "b"}}}, false},
		{"scope only", OutputSpec{Scope: "flow"}, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, tt.in.IsZero())
		})
	}
}

func TestCallValidateRejectsInvalidReplayPolicy(t *testing.T) {
	tests := []struct {
		name string
		call Call
	}{
		{
			name: "command invalid policy",
			call: Call{
				ID:   "c",
				Type: CallCommand,
				Command: &CommandSpec{
					Command:      "go test ./...",
					ReplayPolicy: "bogus",
				},
			},
		},
		{
			name: "webhook invalid policy",
			call: Call{
				ID:   "w",
				Type: CallWebhook,
				Webhook: &WebhookSpec{
					URL:          "https://example.com/hook",
					ReplayPolicy: "bogus",
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.call.Validate()
			require.Error(t, err)
			require.Contains(t, err.Error(), "unsupported replay_policy")
		})
	}
}

func TestCallValidateAcceptsValidReplayPolicies(t *testing.T) {
	tests := []struct {
		name string
		call Call
	}{
		{
			name: "command never",
			call: Call{
				ID:   "c",
				Type: CallCommand,
				Command: &CommandSpec{
					Command:      "go test ./...",
					ReplayPolicy: ReplayNever,
				},
			},
		},
		{
			name: "command allow",
			call: Call{
				ID:   "c",
				Type: CallCommand,
				Command: &CommandSpec{
					Command:      "go test ./...",
					ReplayPolicy: ReplayAllow,
				},
			},
		},
		{
			name: "webhook allow",
			call: Call{
				ID:   "w",
				Type: CallWebhook,
				Webhook: &WebhookSpec{
					URL:          "https://example.com/hook",
					ReplayPolicy: ReplayAllow,
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.NoError(t, tt.call.Validate())
		})
	}
}

// 命中量不能把两个字段相加：有网关一次请求同时报 prompt_cache_hit_tokens 与
// cache_read_input_tokens，相加会让命中率翻倍（实测 10317 的 prompt 报出 20224）。
func TestTokenUsageCacheHitTokensTakesTheLargerField(t *testing.T) {
	both := TokenUsage{PromptCacheHitTokens: 10112, CacheReadInputTokens: 10112}
	require.Equal(t, 10112, both.CacheHitTokens(), "同一件事报了两遍，不能算两遍")

	openAI := TokenUsage{PromptCacheHitTokens: 800}
	require.Equal(t, 800, openAI.CacheHitTokens())

	anthropic := TokenUsage{CacheReadInputTokens: 900}
	require.Equal(t, 900, anthropic.CacheHitTokens())

	require.Zero(t, TokenUsage{PromptTokens: 100}.CacheHitTokens())
}
