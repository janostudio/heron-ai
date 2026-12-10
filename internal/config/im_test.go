package config

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// im 段是数组：一项一个 bot 实例。
func TestLoadIMSettingsReadsArray(t *testing.T) {
	root := writeSpeechSettings(t, `{
	  "im": [
	    {"platform": "feishu", "credentials": {"app_id": "cli_a", "app_secret": "${TEST_IM_SECRET}"}, "allow": ["ou_a"]},
	    {"platform": "feishu", "credentials": {"app_id": "cli_b", "app_secret": "s2"}, "allow": ["ou_b"], "show_thinking": false}
	  ]
	}`)
	t.Setenv("TEST_IM_SECRET", "expanded-secret")

	cfgs, err := NewConfigLoader(root).LoadIMSettings()
	require.NoError(t, err)
	require.Len(t, cfgs, 2)
	require.Equal(t, "feishu", cfgs[0].Platform)
	require.Equal(t, "expanded-secret", cfgs[0].Credentials["app_secret"], "凭证里的 ${ENV} 应被展开")
	require.True(t, cfgs[0].ThinkingEnabled())
	require.False(t, cfgs[1].ThinkingEnabled())
}

// 段缺失不是错误：没有 im 段等于不启用 IM。
func TestLoadIMSettingsMissingSection(t *testing.T) {
	root := writeSpeechSettings(t, `{"logging": {"level": "info"}}`)
	cfgs, err := NewConfigLoader(root).LoadIMSettings()
	require.NoError(t, err)
	require.Empty(t, cfgs)
}

// 同一 platform 同一凭证出现两次会抢同一条长连接，必须在启动前拒绝。
func TestValidateIMSettingsRejectsDuplicateBot(t *testing.T) {
	root := writeSpeechSettings(t, `{
	  "im": [
	    {"platform": "feishu", "credentials": {"app_id": "cli_a", "app_secret": "s"}, "allow": ["ou_a"]},
	    {"platform": "feishu", "credentials": {"app_id": "cli_a", "app_secret": "s"}, "allow": ["ou_b"]}
	  ]
	}`)
	cfgs, err := NewConfigLoader(root).LoadIMSettings()
	require.NoError(t, err)
	err = ValidateIMSettings(cfgs, []string{"feishu"})
	require.ErrorContains(t, err, "duplicates")
}

// 空白名单等于"谁都不能用"，配置意图是反的，直接拒绝而不是静默忽略。
func TestValidateIMSettingsRequiresAllow(t *testing.T) {
	cfg := imConfigForTest("feishu", "cli_a", "s")
	cfg.Allow = nil
	err := ValidateIMSettings([]types.IMConfig{cfg}, []string{"feishu"})
	require.ErrorContains(t, err, "allow is required")
}

// 配置里写了未编入二进制的平台时，错误要说明可用平台。
func TestValidateIMSettingsUnknownPlatform(t *testing.T) {
	cfg := imConfigForTest("wecom", "bot", "s")
	err := ValidateIMSettings([]types.IMConfig{cfg}, []string{"feishu"})
	require.ErrorContains(t, err, "unknown platform")
	require.ErrorContains(t, err, "feishu")
}

func imConfigForTest(platform, key, secret string) types.IMConfig {
	return types.IMConfig{
		Platform:    platform,
		Credentials: map[string]string{"app_id": key, "app_secret": secret},
		Allow:       []string{"ou_test"},
	}
}
