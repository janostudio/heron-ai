package team

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// An external event's input block carries the turn's own origin as its source,
// so the conversation shows an event was not a person's message.
func TestBuildContextBlocksUsesTurnOriginAsInputSource(t *testing.T) {
	for _, tt := range []struct {
		origin string
		want   string
	}{
		{origin: "", want: "user"},
		{origin: "user", want: "user"},
		{origin: "event", want: "event"},
		{origin: "schedule", want: "schedule"},
		{origin: "mailbox", want: "mailbox"},
	} {
		t.Run("origin="+tt.origin, func(t *testing.T) {
			req := types.CallRequest{
				FlowTurn: types.FlowTurn{Origin: tt.origin},
				Input:    "event text",
			}
			blocks := buildContextBlocks(req)
			var input *types.ContextBlock
			for i := range blocks {
				if blocks[i].Kind == "input" {
					input = &blocks[i]
				}
			}
			require.NotNil(t, input, "an input block must be added")
			require.Equal(t, tt.want, input.Source)
		})
	}
}
