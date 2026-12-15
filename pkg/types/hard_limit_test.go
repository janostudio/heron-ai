package types

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// 硬限是引擎常量（当前不预留输出比例，可发送整个窗口）；阈值与目标仍可配。
func TestHardLimitIsEngineConstant(t *testing.T) {
	require.InDelta(t, 1.0, ContextConfig{}.HardLimit(), 1e-9)
}

// 默认阈值必须落在硬限以下，否则压缩没有可用落点。
func TestDefaultThresholdBelowHardLimit(t *testing.T) {
	resolved := ContextConfig{}.WithDefaults()
	require.Less(t, resolved.CompactionThreshold, resolved.HardLimit())
}
