package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func writeBashSettings(t *testing.T, content string) string {
	t.Helper()
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, ".agents"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, ".agents", "settings.json"), []byte(content), 0o644))
	return root
}

// 默认给得宽松：引擎不知道业务，缺省不应等于“很短就杀”。
func TestLoadBashToolSettingsDefaultsAreGenerous(t *testing.T) {
	cfg := NewConfigLoader(writeBashSettings(t, `{}`)).LoadBashToolSettings()
	require.Equal(t, 1800000, cfg.TimeoutMS)
	require.Equal(t, 120000, cfg.YieldTimeMS)
	require.Equal(t, 60000, cfg.PollTimeoutMS)
}

func TestLoadBashToolSettingsHonorsOverrides(t *testing.T) {
	root := writeBashSettings(t, `{"tools":{"bash":{"timeout_ms":600000,"yield_time_ms":30000,"poll_timeout_ms":15000}}}`)
	cfg := NewConfigLoader(root).LoadBashToolSettings()
	require.Equal(t, 600000, cfg.TimeoutMS)
	require.Equal(t, 30000, cfg.YieldTimeMS)
	require.Equal(t, 15000, cfg.PollTimeoutMS)
}

func TestToolsBashIsAKnownSetting(t *testing.T) {
	data := []byte(`{"tools":{"bash":{"timeout_ms":600000}}}`)
	require.Empty(t, CheckSettingsFields(data))
}
