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

func TestSendAllowMatchesTrimmedExact(t *testing.T) {
	cfg := feishuCfg("  oc_allowed  ")
	// 空 text 在 allow 通过后仍被拒绝，说明 allow 校验已通过。
	_, err := Send(context.Background(), cfg, "oc_allowed", "group", "   ")
	require.ErrorContains(t, err, "empty message")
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
