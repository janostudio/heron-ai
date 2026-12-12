package view

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// A refusal caused by the session's state is not a malformed request: the
// caller cannot repair a field, it has to recover or undo an earlier turn.
// 409 is what tells the two apart.
func TestWriteRuntimeErrorSeparatesStateFromRequestShape(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"request shape", errors.New("flow_turn_id is required"), http.StatusBadRequest},
		{"replay blocked", fmt.Errorf("%w: retry would re-execute call %q", types.ErrReplayBlocked, "prep"), http.StatusConflict},
		{"unfinished execution", fmt.Errorf("%w: nothing to continue", types.ErrUnfinishedExecution), http.StatusConflict},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			writeRuntimeError(recorder, testCase.err)
			require.Equal(t, testCase.want, recorder.Code)
			require.Contains(t, recorder.Body.String(), testCase.err.Error())
		})
	}
}
