package view

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

type turnEventsPage struct {
	Events    []eventView `json:"events"`
	LatestSeq int64       `json:"latest_seq"`
	Truncated int         `json:"truncated"`
}

func readTurnEventsPage(t *testing.T, handler *Handler, sessionID, turnID, query string) turnEventsPage {
	t.Helper()
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet,
		"/api/sessions/"+sessionID+"/turns/"+turnID+"/events?"+query, nil)
	request.SetPathValue("id", sessionID)
	request.SetPathValue("turn_id", turnID)
	handler.HandleTurnEvents(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code)
	var page turnEventsPage
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &page))
	return page
}

// A turn paged by after_seq reads only the part the caller has not seen: the
// pages line up with the whole turn and latest_seq stays the turn's last seq.
func TestHandleTurnEventsPagesByAfterSeq(t *testing.T) {
	handler, _, sessionID := newIndexedTurnFixture(t)

	all := readTurnEventsPage(t, handler, sessionID, "ft_1", "limit=100")
	require.Greater(t, len(all.Events), 1)

	first := readTurnEventsPage(t, handler, sessionID, "ft_1", "limit=1")
	require.Len(t, first.Events, 1)
	require.Equal(t, all.LatestSeq, first.LatestSeq)
	require.Equal(t, len(all.Events)-1, first.Truncated)

	rest := readTurnEventsPage(t, handler, sessionID, "ft_1",
		fmt.Sprintf("limit=100&after_seq=%d", first.Events[0].Seq))
	require.Len(t, rest.Events, len(all.Events)-1)
	for i, event := range rest.Events {
		require.Equal(t, all.Events[i+1].Seq, event.Seq, "the next page starts after after_seq")
	}
	require.Equal(t, all.LatestSeq, rest.LatestSeq)
	require.Zero(t, rest.Truncated)

	empty := readTurnEventsPage(t, handler, sessionID, "ft_1",
		fmt.Sprintf("limit=100&after_seq=%d", all.LatestSeq))
	require.Empty(t, empty.Events)
	require.Equal(t, all.LatestSeq, empty.LatestSeq)
	require.Zero(t, empty.Truncated)
}

// An old session pages the same way: the first read backfills its derived
// index, and the following page answers from the range.
func TestHandleTurnEventsOldSessionPagesByAfterSeq(t *testing.T) {
	handler, sessionID, _ := oldFormatSession(t)

	all := readTurnEventsPage(t, handler, sessionID, "ft_1", "limit=100")
	require.Greater(t, len(all.Events), 2)

	first := readTurnEventsPage(t, handler, sessionID, "ft_1", "limit=2")
	require.Len(t, first.Events, 2)
	require.Equal(t, all.LatestSeq, first.LatestSeq)

	rest := readTurnEventsPage(t, handler, sessionID, "ft_1",
		fmt.Sprintf("limit=100&after_seq=%d", first.Events[1].Seq))
	require.Len(t, rest.Events, len(all.Events)-2)
	for i, event := range rest.Events {
		require.Equal(t, all.Events[i+2].Seq, event.Seq)
	}
}
