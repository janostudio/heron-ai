package view

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// 页面必须能看到当前权限模式（缺省 = default），保存时顶层 permission_mode 可写。
func TestHandleConfigReportsPermissionMode(t *testing.T) {
	body := getConfig(t, newConfigFixture(t))
	require.Equal(t, "default", body["permission_mode"])

	handler := newConfigFixture(t)
	require.NoError(t, handler.files.Write(settingsConfigPath, []byte(`{"permission_mode": "bypass"}`)))
	body = getConfig(t, handler)
	require.Equal(t, "bypass", body["permission_mode"])
}

func TestHandleConfigUpdateWritesPermissionMode(t *testing.T) {
	handler := newConfigFixture(t)
	recorder := patchConfig(t, handler, `{"permission_mode": "bypass"}`)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	raw, err := handler.files.Read(settingsConfigPath)
	require.NoError(t, err)
	saved := map[string]any{}
	require.NoError(t, json.Unmarshal(raw, &saved))
	require.Equal(t, "bypass", saved["permission_mode"])

	var response map[string]any
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	require.Equal(t, true, response["restart_required"])
}

// 非法枚举值或旧的 tools.approval_floor 必须被拒绝，而不是写进一个没有读者认的值。
func TestHandleConfigUpdateRejectsBadPermissionMode(t *testing.T) {
	for _, body := range []string{
		`{"permission_mode": "yolo"}`,
		`{"permission_mode": false}`,
		`{"tools": {"approval_floor": {"bash": false}}}`,
	} {
		handler := newConfigFixture(t)
		recorder := patchConfig(t, handler, body)
		require.Equal(t, http.StatusBadRequest, recorder.Code, body)
	}
}
