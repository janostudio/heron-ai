package view

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// 页面必须能看到 approval_floor 的当前值（缺省 = 两个都生效），保存时两键可写。
func TestHandleConfigReportsApprovalFloor(t *testing.T) {
	body := getConfig(t, newConfigFixture(t))
	tools := body["tools"].(map[string]any)
	require.Equal(t, map[string]any{"bash": true, "env_file_write": true}, tools["approval_floor"],
		"absent keys report the floor as on")
}

func TestHandleConfigUpdateWritesApprovalFloor(t *testing.T) {
	handler := newConfigFixture(t)
	recorder := patchConfig(t, handler, `{"tools": {"approval_floor": {"bash": false}}}`)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	raw, err := handler.files.Read(settingsConfigPath)
	require.NoError(t, err)
	saved := map[string]any{}
	require.NoError(t, json.Unmarshal(raw, &saved))
	floor := saved["tools"].(map[string]any)["approval_floor"].(map[string]any)
	require.Equal(t, false, floor["bash"])
	require.NotContains(t, floor, "env_file_write", "untouched key stays absent")
}

// 键名写错或值不是布尔必须被拒绝，而不是写进一个没有读者认的值。
func TestHandleConfigUpdateRejectsBadApprovalFloor(t *testing.T) {
	for _, body := range []string{
		`{"tools": {"approval_floor": {"bash": "no"}}}`,
		`{"tools": {"approval_floor": {"shell": false}}}`,
		`{"tools": {"approval_floor": false}}`,
	} {
		handler := newConfigFixture(t)
		recorder := patchConfig(t, handler, body)
		require.Equal(t, http.StatusBadRequest, recorder.Code, body)
	}
}
