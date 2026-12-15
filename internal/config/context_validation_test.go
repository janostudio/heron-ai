package config

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// 默认配置必须通过：0.45 < 0.90 < 1.0。
func TestValidateContextConfigDefaultsPass(t *testing.T) {
	require.NoError(t, validateContextConfig("default-agent", types.ContextConfig{}))
}

// 已移除的 context 键要报错，而不是被非严格 YAML 解码静默丢弃。
func TestValidateContextConfigRejectsRemovedKeys(t *testing.T) {
	cases := []struct {
		name   string
		config types.ContextConfig
		field  string
	}{
		{"hard limit", types.ContextConfig{HardLimitRatio: 0.80}, "context.hard_limit_ratio"},
		{"output reserve", types.ContextConfig{OutputReserveRatio: 0.15}, "context.output_reserve_ratio"},
		{"tool output ratio", types.ContextConfig{ToolOutputRatio: 0.2}, "context.tool_output_ratio"},
		{"microcompact threshold", types.ContextConfig{MicrocompactThresholdChars: 1024}, "context.microcompact_threshold_chars"},
		{"microcompact max", types.ContextConfig{MicrocompactMaxChars: 512}, "context.microcompact_max_chars"},
		{"recent message groups", types.ContextConfig{RecentMessageGroups: 8}, "context.recent_message_groups"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateContextConfig("legacy", tc.config)
			require.Error(t, err)
			require.Contains(t, err.Error(), tc.field)
		})
	}
}

// 压缩目标必须在触发点之下，否则压缩会朝更大的体积去压。
func TestValidateContextConfigRejectsTargetAboveThreshold(t *testing.T) {
	err := validateContextConfig("inverted", types.ContextConfig{TargetRatio: 0.60, CompactionThreshold: 0.50})
	require.Error(t, err)
	require.Contains(t, err.Error(), "target_ratio")
}

// 显式把目标位设在阈值之下就合法。
func TestValidateContextConfigAcceptsOrderedRatios(t *testing.T) {
	require.NoError(t, validateContextConfig("ordered", types.ContextConfig{
		TargetRatio:         0.40,
		CompactionThreshold: 0.75,
	}))
}
