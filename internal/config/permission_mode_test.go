package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func loadPermissionModeFrom(t *testing.T, contents string) types.PermissionMode {
	t.Helper()
	InvalidateSettingsCache()
	t.Cleanup(InvalidateSettingsCache)

	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".agents"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".agents", "settings.json"), []byte(contents), 0o644))
	loader := &ConfigLoader{baseDir: dir, fileStore: storage.NewFileStore(dir)}
	return loader.LoadPermissionMode()
}

// 缺省或非法值都归一化为 default：内置底线保持生效，与没有这个配置项之前一致。
func TestLoadPermissionModeDefaultsToDefault(t *testing.T) {
	require.Equal(t, types.PermissionModeDefault, loadPermissionModeFrom(t, `{"permissions": {"bash": "allow"}}`))
	require.Equal(t, types.PermissionModeDefault, loadPermissionModeFrom(t, `{"permission_mode": "yolo"}`))
	require.Equal(t, types.PermissionModeDefault, loadPermissionModeFrom(t, `{"permission_mode": ""}`))
}

func TestLoadPermissionModeReadsBypass(t *testing.T) {
	require.Equal(t, types.PermissionModeBypass, loadPermissionModeFrom(t, `{"permission_mode": "bypass"}`))
}

// 非法值必须被 Validate 报出来，供 --check-config 在部署前拒绝。
func TestPermissionModeValidateRejectsUnknownValue(t *testing.T) {
	require.Empty(t, types.PermissionMode("").Validate())
	require.Empty(t, types.PermissionModeDefault.Validate())
	require.Empty(t, types.PermissionModeBypass.Validate())

	problems := types.PermissionMode("yolo").Validate()
	require.Len(t, problems, 1)
	require.Contains(t, problems[0], "permission_mode")
	require.Contains(t, problems[0], "yolo")
}

// permission_mode 必须是 --check-config 未知键清单认识的顶层键；写进 tools 或
// 沿用已删除的 tools.approval_floor 都要被报未知。
func TestCheckSettingsFieldsAcceptsPermissionMode(t *testing.T) {
	require.Empty(t, CheckSettingsFields([]byte(`{"permission_mode": "bypass"}`)))

	bad := CheckSettingsFields([]byte(`{"tools": {"approval_floor": {"bash": false}}}`))
	require.Len(t, bad, 1)
	require.Equal(t, "tools.approval_floor", bad[0].Path)
}
