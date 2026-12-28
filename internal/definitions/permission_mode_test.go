package definitions

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/config"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// permission_mode 是运维冷配置：模型通过 update_settings 触碰它必须被拒绝，
// 拒绝后文件保持原样。
func TestUpdateSettingsRejectsPermissionMode(t *testing.T) {
	f, before := settingsFixture(t)

	_, err := f.writer(t).UpdateSettings(ctx(), UpdateSettingsRequest{Patch: map[string]any{
		"permission_mode": "bypass",
	}})
	require.Error(t, err)
	require.Contains(t, err.Error(), "该段需重启")
	require.Equal(t, before, snapshotTree(t, f.root), "a rejected patch must not write")
}

// 手改 settings.json 后经 LoadDefinitions 进入快照：顶层 permission_mode 要贯通。
func TestLoadDefinitionsCarriesPermissionMode(t *testing.T) {
	f := newFixture(t)
	f.write(t, "settings.json", `{"permission_mode": "bypass"}`)
	config.InvalidateSettingsCache()
	t.Cleanup(config.InvalidateSettingsCache)

	defs, err := config.NewConfigLoader(filepath.Dir(f.root)).LoadDefinitions(
		context.Background(),
		config.DefinitionsLoadRequest{FlowPath: f.flowPath},
	)
	require.NoError(t, err)
	require.Equal(t, types.PermissionModeBypass, defs.PermissionMode)
}
