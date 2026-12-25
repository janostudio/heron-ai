package flow

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestRequiredDispatchParamsOfScansCommandTemplates(t *testing.T) {
	team := types.Team{Calls: map[string]types.Call{
		"slot": {
			Type: types.CallCommand,
			Command: &types.CommandSpec{
				Command:        "bash manage.sh",
				Args:           []string{"--repo=${dispatch.repo}"},
				Env:            map[string]string{"AUTO_BRANCH": "${dispatch.branch}", "PLAIN": "plain"},
				IdempotencyKey: "key-${dispatch.action}",
			},
		},
		"hook": {
			Type:    types.CallWebhook,
			Webhook: &types.WebhookSpec{URL: "https://example.com/hook", IdempotencyKey: "hook-${dispatch.token}"},
		},
		"dup": {
			Type: types.CallCommand,
			Command: &types.CommandSpec{
				Command: "echo",
				Env:     map[string]string{"B": "${dispatch.branch}-${dispatch.}"},
			},
		},
		"soft": {
			Type:         types.CallCommand,
			AllowFailure: true,
			Command: &types.CommandSpec{
				Command: "echo",
				Env:     map[string]string{"OPTIONAL": "${dispatch.optional}"},
			},
		},
	}}

	got := requiredDispatchParamsOf(team)
	require.Equal(t, []string{"action", "branch", "repo", "token"}, got)
	require.Nil(t, requiredDispatchParamsOf(types.Team{}))
}
