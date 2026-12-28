package definitions

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/config"
)

// approval_floor 是运维冷配置：模型通过 update_settings 触碰它必须被拒绝，
// 拒绝后文件保持原样。
func TestUpdateSettingsRejectsApprovalFloor(t *testing.T) {
	f, before := settingsFixture(t)

	_, err := f.writer(t).UpdateSettings(ctx(), UpdateSettingsRequest{Patch: map[string]any{
		"tools": map[string]any{"approval_floor": map[string]any{"bash": false}},
	}})
	require.Error(t, err)
	require.Contains(t, err.Error(), "该段需重启")
	require.Equal(t, before, snapshotTree(t, f.root), "a rejected patch must not write")
}

// 手改 settings.json 后经 LoadDefinitions 进入快照：两个键的 *bool 语义要贯通。
func TestLoadDefinitionsCarriesApprovalFloor(t *testing.T) {
	f := newFixture(t)
	f.write(t, "settings.json", `{"tools": {"approval_floor": {"bash": false}}}`)
	config.InvalidateSettingsCache()
	t.Cleanup(config.InvalidateSettingsCache)

	defs, err := config.NewConfigLoader(filepath.Dir(f.root)).LoadDefinitions(
		context.Background(),
		config.DefinitionsLoadRequest{FlowPath: f.flowPath},
	)
	require.NoError(t, err)
	require.NotNil(t, defs.ApprovalFloor.Bash)
	require.False(t, *defs.ApprovalFloor.Bash)
	require.Nil(t, defs.ApprovalFloor.EnvFileWrite)
	require.False(t, defs.ApprovalFloor.BashFloorEnabled())
	require.True(t, defs.ApprovalFloor.EnvFileWriteFloorEnabled())
}
