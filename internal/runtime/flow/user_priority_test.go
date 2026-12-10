package flow

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// A person's follow-up outranks starting more work: while a user message is
// pending, the Team's queued work stays queued. Without this the backlog of a
// Team is served first and the person waits behind work they may have just
// invalidated.
func TestTeamInboxDefersToPendingUserInput(t *testing.T) {
	rt, fake := newIsolatedRuntime(t)
	session, turn := mailboxTestSession(t)
	writeFlowSession(t, rt, session)
	ctx := context.Background()

	// One queued work message for the Team, and one pending message from a person.
	// The Team's own backlog is drained by drainTeamInbox; this is the gate that
	// decides whether it may start.
	work, err := rt.enqueueMessage(ctx, session, turn, addr("dev", ""), mailboxKindWork, map[string]any{"input": "do the work"})
	require.NoError(t, err)
	user, err := rt.enqueueMessage(ctx, session, turn, addr("default", ""), mailboxKindUser, map[string]any{"input": "wait, look at this"})
	require.NoError(t, err)

	// The drain is what the scheduler calls when the Team's slot frees up.
	rt.drainTeamInbox(ctx, session, "dev")

	// Nothing may have run, and the work message must still be waiting.
	require.Empty(t, fake.allSessions, "the Team must not start while a user message is pending")

	box, err := rt.loadMailbox(ctx, session.ID)
	require.NoError(t, err)
	require.Equal(t, types.MailboxPending, box[work.MessageID].Status)
	require.Equal(t, types.MailboxPending, box[user.MessageID].Status)
}
