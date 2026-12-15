package model

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestValidateReasoning(t *testing.T) {
	alwaysOn := types.ModelProfile{Name: "always-on", SupportsReasoning: boolPtr(true), OnlyReasoning: true}
	plain := types.ModelProfile{Name: "plain", SupportsReasoning: boolPtr(true)}
	noReasoning := types.ModelProfile{Name: "no-reasoning", SupportsReasoning: boolPtr(false)}
	declared := types.ModelProfile{Name: "declared", SupportsReasoning: boolPtr(true), ReasoningEfforts: []string{"low", "high"}}

	cases := []struct {
		name    string
		profile types.ModelProfile
		cfg     *types.ReasoningConfig
		wantErr string
	}{
		{name: "nil config", profile: alwaysOn},
		{name: "off on always-on model", profile: alwaysOn, cfg: &types.ReasoningConfig{Effort: "none"}, wantErr: "always reasons"},
		{name: "default on always-on model", profile: alwaysOn, cfg: &types.ReasoningConfig{Effort: "default"}, wantErr: "always reasons"},
		{name: "declared effort", profile: declared, cfg: &types.ReasoningConfig{Effort: "HIGH"}},
		{name: "undeclared effort", profile: declared, cfg: &types.ReasoningConfig{Effort: "minimal"}, wantErr: `accepts low/high, not "minimal"`},
		{name: "effort on model that does not reason", profile: noReasoning, cfg: &types.ReasoningConfig{Effort: "low"}, wantErr: "does not take a reasoning effort"},
		{name: "off on model that does not reason", profile: noReasoning, cfg: &types.ReasoningConfig{Effort: "off"}},
		{name: "no effort", profile: plain, cfg: &types.ReasoningConfig{Type: "enabled"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateReasoning(tc.profile, tc.cfg)
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
		})
	}
}

func TestNormalizeReasoning(t *testing.T) {
	alwaysOn := types.ModelProfile{Name: "always-on", OnlyReasoning: true}
	plain := types.ModelProfile{Name: "plain"}

	dropped, warning := NormalizeReasoning(alwaysOn, &types.ReasoningConfig{Type: "none", Effort: "off"})
	require.NotNil(t, dropped)
	assert.Empty(t, dropped.Type)
	assert.Empty(t, dropped.Effort)
	assert.Contains(t, warning, "always reasons")
	assert.Contains(t, warning, "instead of sending it")

	untouched, warning := NormalizeReasoning(plain, &types.ReasoningConfig{Type: "none"})
	require.NotNil(t, untouched)
	assert.Equal(t, "none", untouched.Type)
	assert.Empty(t, warning)

	high, warning := NormalizeReasoning(alwaysOn, &types.ReasoningConfig{Effort: "high"})
	assert.Equal(t, "high", high.Effort, "a declared effort is not an attempt to turn reasoning off")
	assert.Empty(t, warning)
}

func TestFitReasoningEffort(t *testing.T) {
	declaredDefault := types.ModelProfile{
		Name: "declared", SupportsReasoning: boolPtr(true),
		Reasoning: &types.ReasoningConfig{Effort: "high"}, ReasoningEfforts: []string{"low", "high", "max"},
	}
	declaredNoDefault := types.ModelProfile{
		Name: "declared", SupportsReasoning: boolPtr(true), ReasoningEfforts: []string{"low", "high"},
	}
	undeclared := types.ModelProfile{Name: "plain", SupportsReasoning: boolPtr(true)}
	noReasoning := types.ModelProfile{Name: "no-reasoning", SupportsReasoning: boolPtr(false)}

	cases := []struct {
		name        string
		profile     types.ModelProfile
		effort      string
		want        string
		wantWarning string
	}{
		{name: "declared effort kept", profile: declaredDefault, effort: "low", want: "low"},
		{name: "undeclared effort uses the model default", profile: declaredDefault, effort: "medium", want: "high",
			wantWarning: `replaced effort="medium" with "high"`},
		{name: "undeclared effort without a default is dropped", profile: declaredNoDefault, effort: "medium", want: "",
			wantWarning: `ignored effort="medium"`},
		{name: "no declared list leaves the effort alone", profile: undeclared, effort: "medium", want: "medium"},
		{name: "off is left to normalize", profile: declaredDefault, effort: "none", want: "none"},
		{name: "model that does not reason drops the effort", profile: noReasoning, effort: "low", want: "",
			wantWarning: "does not take a reasoning effort"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, warning := FitReasoningEffort(tc.profile, tc.effort)
			assert.Equal(t, tc.want, got)
			if tc.wantWarning == "" {
				assert.Empty(t, warning)
				return
			}
			assert.Contains(t, warning, tc.wantWarning)
		})
	}
}

// TestFitReasoningClearsDisabledType pins that a replaced effort is not
// shadowed by a thinking type that turns reasoning off: providers read that
// type before they look at the effort.
func TestFitReasoningClearsDisabledType(t *testing.T) {
	profile := types.ModelProfile{
		Name: "declared", SupportsReasoning: boolPtr(true),
		Reasoning: &types.ReasoningConfig{Effort: "high"}, ReasoningEfforts: []string{"low", "high"},
	}
	fitted, warning := FitReasoning(profile, &types.ReasoningConfig{Type: "none", Effort: "medium"})
	require.NotEmpty(t, warning)
	require.Equal(t, "high", fitted.Effort)
	assert.Empty(t, fitted.Type)
}

// TestChatDropsDisabledReasoningWhenModelAlwaysReasons is the regression test for
// the configuration that used to reach the provider: an always-reasoning model
// received reasoning_effort "none", which it rejects.
func TestChatDropsDisabledReasoningWhenModelAlwaysReasons(t *testing.T) {
	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	}))
	defer server.Close()

	provider := NewOpenAIProviderWithProfile("key", server.URL, "always-on", types.ModelProfile{
		Name: "always-on", SupportsReasoning: boolPtr(true), OnlyReasoning: true,
	})
	_, err := provider.Chat(context.Background(),
		[]types.Message{{Role: "user", Content: "hi"}}, nil,
		types.ModelConfig{Model: "always-on", Reasoning: &types.ReasoningConfig{Type: "none"}})
	require.NoError(t, err)
	assert.NotContains(t, body, "reasoning_effort",
		"a model that always reasons must not receive an explicit 'none'")
}

// TestChatFitsUndeclaredEffort pins the static link between a model and its
// thinking levels: an effort the model no longer declares is replaced by the
// model's default (or dropped) before the request is built, so the turn runs on
// the model that was selected instead of failing at the provider.
func TestChatFitsUndeclaredEffort(t *testing.T) {
	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	}))
	defer server.Close()

	provider := NewOpenAIProviderWithProfile("key", server.URL, "declared", types.ModelProfile{
		Name: "declared", SupportsReasoning: boolPtr(true),
		Reasoning:        &types.ReasoningConfig{Effort: "high"},
		ReasoningEfforts: []string{"low", "high"},
	})
	_, err := provider.Chat(context.Background(),
		[]types.Message{{Role: "user", Content: "hi"}}, nil,
		types.ModelConfig{Model: "declared", Reasoning: &types.ReasoningConfig{Effort: "minimal"}})
	require.NoError(t, err)
	assert.Equal(t, "high", body["reasoning_effort"], "the model's declared default replaces the undeclared effort")
}

func TestChatOmitsUndeclaredEffortWithoutDefault(t *testing.T) {
	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	}))
	defer server.Close()

	provider := NewOpenAIProviderWithProfile("key", server.URL, "declared", types.ModelProfile{
		Name: "declared", SupportsReasoning: boolPtr(true), ReasoningEfforts: []string{"low", "high"},
	})
	_, err := provider.Chat(context.Background(),
		[]types.Message{{Role: "user", Content: "hi"}}, nil,
		types.ModelConfig{Model: "declared", Reasoning: &types.ReasoningConfig{Effort: "minimal"}})
	require.NoError(t, err)
	assert.NotContains(t, body, "reasoning_effort", "without a declared default the parameter is left off the request")
}
