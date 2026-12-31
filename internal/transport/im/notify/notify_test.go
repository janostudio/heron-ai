package notify

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func feishuCfg(allow ...string) types.IMConfig {
	return types.IMConfig{
		Platform:    "feishu",
		Credentials: map[string]string{"app_id": "cli_a", "app_secret": "s"},
		Allow:       allow,
	}
}

func TestSendRejectsTargetNotInAllow(t *testing.T) {
	cfg := feishuCfg("oc_allowed")
	_, err := SendAt(context.Background(), cfg, 2, "oc_other", "group", "hi")
	require.Error(t, err)
	var notAllowed *TargetNotAllowedError
	require.True(t, errors.As(err, &notAllowed))
	require.Equal(t, 2, notAllowed.Index)
	require.Equal(t, `target "oc_other" is not in im[2].allow; add it to .agents/settings.json im[].allow`, err.Error())
}

// The allow list is matched after trimming the chat id, and the rejection has
// to be the allowlist one (not a text check that happens to run first).
func TestSendAllowMatchesTrimmedExact(t *testing.T) {
	cfg := types.IMConfig{Platform: "slack", Credentials: map[string]string{"x": "y"}, Allow: []string{"c1"}}
	// A non-empty text passes the empty-text check, so getting to the platform
	// dispatch means the allow check accepted the trimmed chat id.
	_, err := Send(context.Background(), cfg, "  c1  ", "group", "hi")
	require.Error(t, err)
	require.Contains(t, err.Error(), `unsupported platform "slack"`, "must pass allow and reach platform dispatch")

	_, err = Send(context.Background(), cfg, "c2", "group", "hi")
	require.Error(t, err)
	require.Contains(t, err.Error(), `target "c2" is not in im[].allow`)
}

func TestTargetAllowedTrimmedExact(t *testing.T) {
	cfg := types.IMConfig{Allow: []string{"  c1  ", "oc_2"}}
	cases := []struct {
		name   string
		chatID string
		want   bool
	}{
		{"exact match after trim", "c1", true},
		{"second entry", "oc_2", true},
		{"substring is not a match", "c", false},
		{"prefix is not a match", "c1x", false},
		{"suffix is not a match", "xc1", false},
		{"empty is not a match", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, targetAllowed(cfg, tc.chatID))
		})
	}
}

func TestSendRejectsEmptyText(t *testing.T) {
	cfg := feishuCfg("oc_allowed")
	_, err := Send(context.Background(), cfg, "oc_allowed", "group", " \n ")
	require.ErrorContains(t, err, "empty message")
}

func TestSendUnknownPlatform(t *testing.T) {
	cfg := types.IMConfig{Platform: "slack", Credentials: map[string]string{"x": "y"}, Allow: []string{"c1"}}
	_, err := Send(context.Background(), cfg, "c1", "group", "hi")
	require.Error(t, err)
	require.Contains(t, err.Error(), `unsupported platform "slack"`)
	require.Contains(t, err.Error(), "feishu")
	require.Contains(t, err.Error(), "wecom")
}

func TestSendRejectsEmptyChat(t *testing.T) {
	cfg := feishuCfg("oc_allowed")
	_, err := Send(context.Background(), cfg, " ", "group", "hi")
	require.ErrorContains(t, err, "empty target chat")
}
