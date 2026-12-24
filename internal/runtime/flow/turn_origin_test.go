package flow

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// 每个回合的来源都要说清楚：唤醒回合会把用户原话原样再填一次 input，
// 只靠那句话模型分不出"用户又说话了"和"派出去的活回来了"。
func TestTurnOriginTextExplainsWakeups(t *testing.T) {
	require.Contains(t, turnOriginText(turnOriginUser), "user's own request")
	require.Contains(t, turnOriginText(turnOriginMailbox), "reported back")
	require.Contains(t, turnOriginText(turnOriginMailbox), "did not send a new message")
	require.Contains(t, turnOriginText(turnOriginResume), "paused")
	require.Contains(t, turnOriginText(turnOriginWakeup), "no new user message")
	require.Equal(t, "", turnOriginText(""), "未知来源不编造说明")
}

// tool 这个来源同时挂在被派发 Team 自己的回合上（它在干活，不是在转述），
// 所以转述说明只能由结果回流那一轮自己带，不能写进 turnOriginText。
func TestResultRelayBlocksExplainRelayTurn(t *testing.T) {
	blocks := resultRelayBlocks()
	require.Len(t, blocks, 1)
	require.Equal(t, types.ContextBlockTurnOrigin, blocks[0].Kind)
	require.Contains(t, blocks[0].Text, "relay that conclusion")
	require.Contains(t, blocks[0].Text, "did not send a new message")
	require.Equal(t, "", turnOriginText(turnOriginTool),
		"tool 来源的文字不能进 turnOriginText，被派发 Team 的回合是同一来源")
}
