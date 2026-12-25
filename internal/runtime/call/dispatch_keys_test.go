package call

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestDispatchParamKeysMatchesExpansion(t *testing.T) {
	require.Equal(t, []string{"a", "b"}, DispatchParamKeys("${dispatch.a} x ${dispatch.b} ${dispatch.a}"))
	require.Equal(t, []string{"a"}, DispatchParamKeys("${dispatch.a}${dispatch.a}"))
	require.Nil(t, DispatchParamKeys("no placeholders"))
	require.Nil(t, DispatchParamKeys("${dispatch.unterminated"))

	keys := DispatchParamKeys("x${dispatch.branch}y${dispatch.query}z")
	require.Equal(t, []string{"branch", "query"}, keys)
	req := types.CallRequest{DispatchParams: map[string]string{"branch": "b", "query": "q"}}
	got, err := resolveTemplate("x${dispatch.branch}y${dispatch.query}z", req)
	require.NoError(t, err)
	require.Equal(t, "xbyqz", got)
}
