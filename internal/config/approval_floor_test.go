package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func loadApprovalFloorFrom(t *testing.T, contents string) types.ToolApprovalFloor {
	t.Helper()
	InvalidateSettingsCache()
	t.Cleanup(InvalidateSettingsCache)

	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".agents"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".agents", "settings.json"), []byte(contents), 0o644))
	loader := &ConfigLoader{baseDir: dir, fileStore: storage.NewFileStore(dir)}
	return loader.LoadApprovalFloor()
}

// 键缺失 = 底线的指针是 nil，语义与没有这个配置项之前一致（底线生效）。
func TestLoadApprovalFloorAbsentMeansDefault(t *testing.T) {
	floor := loadApprovalFloorFrom(t, `{"tools": {"restricted_bash_phrases": ["dropdb"]}}`)
	require.Nil(t, floor.Bash)
	require.Nil(t, floor.EnvFileWrite)
	require.True(t, floor.BashFloorEnabled())
	require.True(t, floor.EnvFileWriteFloorEnabled())
}

// 显式 false 只关掉对应的那一个底线；没写的键仍是 nil。
func TestLoadApprovalFloorReadsExplicitFalse(t *testing.T) {
	floor := loadApprovalFloorFrom(t, `{"tools": {"approval_floor": {"bash": false}}}`)
	require.NotNil(t, floor.Bash)
	require.False(t, *floor.Bash)
	require.Nil(t, floor.EnvFileWrite)
	require.False(t, floor.BashFloorEnabled())
	require.True(t, floor.EnvFileWriteFloorEnabled())

	other := loadApprovalFloorFrom(t, `{"tools": {"approval_floor": {"env_file_write": false, "bash": true}}}`)
	require.NotNil(t, other.Bash)
	require.True(t, *other.Bash)
	require.NotNil(t, other.EnvFileWrite)
	require.False(t, *other.EnvFileWrite)
}

// approval_floor 的两个键必须被 --check-config 的未知键清单接受，否则新配置项
// 会被报 unknown setting；键名写错仍要报。
func TestCheckSettingsFieldsAcceptsApprovalFloor(t *testing.T) {
	data := []byte(`{"tools": {"approval_floor": {"bash": false, "env_file_write": true}}}`)
	require.Empty(t, CheckSettingsFields(data))

	bad := CheckSettingsFields([]byte(`{"tools": {"approval_floor": {"bash_floor": false}}}`))
	require.Len(t, bad, 1)
	require.Equal(t, "tools.approval_floor.bash_floor", bad[0].Path)
}
