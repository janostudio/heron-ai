package config

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func eventFlow(subs ...types.FlowEventSub) types.Flow {
	return types.Flow{
		ID:          "code-fix",
		EntryTeamID: "default",
		Teams: map[string]types.FlowTeamBinding{
			"default": {ID: "default", TeamID: "default-team", Inputs: types.InputSpec{UserMessage: true}},
			"dev": {
				ID: "dev", TeamID: "dev-team", Lifecycle: types.TeamLifecycleIsolated,
				Inputs: types.InputSpec{UserMessage: true},
			},
		},
		Events: subs,
	}
}

func validEventSub() types.FlowEventSub {
	return types.FlowEventSub{
		ID:     "pr-review",
		On:     types.EventMatch{Source: "gh", Type: "pull_request.review_comment.*"},
		Team:   "default",
		Filter: "payload.number == 143",
		Dispatch: map[string]string{
			"number": "payload.number",
		},
	}
}

// A well-formed subscription loads.
func TestValidateEventSubscriptionsAcceptsValid(t *testing.T) {
	require.NoError(t, validateEventSubscriptions(eventFlow(validEventSub())))
}

// Each malformed subscription is refused with a message naming what is wrong:
// a misspelled subscription would otherwise be dropped silently by the decoder.
func TestValidateEventSubscriptionsRejectsInvalid(t *testing.T) {
	tests := []struct {
		name string
		sub  types.FlowEventSub
	}{
		{
			name: "missing id",
			sub:  types.FlowEventSub{On: types.EventMatch{Source: "gh", Type: "x"}, Team: "default"},
		},
		{
			name: "missing source",
			sub:  types.FlowEventSub{ID: "e1", On: types.EventMatch{Type: "x"}, Team: "default"},
		},
		{
			name: "missing type",
			sub:  types.FlowEventSub{ID: "e1", On: types.EventMatch{Source: "gh"}, Team: "default"},
		},
		{
			name: "wildcard not at the end",
			sub:  types.FlowEventSub{ID: "e1", On: types.EventMatch{Source: "gh", Type: "pull_*_created"}, Team: "default"},
		},
		{
			name: "unknown team",
			sub:  types.FlowEventSub{ID: "e1", On: types.EventMatch{Source: "gh", Type: "x"}, Team: "nope"},
		},
		{
			name: "isolated team",
			sub:  types.FlowEventSub{ID: "e1", On: types.EventMatch{Source: "gh", Type: "x"}, Team: "dev"},
		},
		{
			name: "unparseable filter",
			sub: types.FlowEventSub{
				ID: "e1", On: types.EventMatch{Source: "gh", Type: "x"}, Team: "default",
				Filter: "payload.number > 143",
			},
		},
		{
			name: "filter on an unknown root",
			sub: types.FlowEventSub{
				ID: "e1", On: types.EventMatch{Source: "gh", Type: "x"}, Team: "default",
				Filter: "number == 143",
			},
		},
		{
			name: "empty dispatch key",
			sub: types.FlowEventSub{
				ID: "e1", On: types.EventMatch{Source: "gh", Type: "x"}, Team: "default",
				Dispatch: map[string]string{"": "payload.number"},
			},
		},
		{
			name: "empty dispatch path",
			sub: types.FlowEventSub{
				ID: "e1", On: types.EventMatch{Source: "gh", Type: "x"}, Team: "default",
				Dispatch: map[string]string{"number": ""},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Error(t, validateEventSubscriptions(eventFlow(tt.sub)))
		})
	}
}

// Duplicate ids are refused: two subscriptions with one id would make the trace
// of which one ran ambiguous.
func TestValidateEventSubscriptionsRejectsDuplicateID(t *testing.T) {
	first := validEventSub()
	second := validEventSub()
	require.Error(t, validateEventSubscriptions(eventFlow(first, second)))
}

// A Flow with no events keeps loading as before.
func TestValidateEventSubscriptionsNoEvents(t *testing.T) {
	require.NoError(t, validateEventSubscriptions(eventFlow()))
}

// A filter or dispatch path that names an unknown trigger field, or a payload
// path that is not under payload., is refused at load: a path that can never
// resolve would silently never match.
func TestValidateEventSubscriptionsRejectsDeepPaths(t *testing.T) {
	badFilter := validEventSub()
	badFilter.Filter = "trigger.foo == x"
	err := validateEventSubscriptions(eventFlow(badFilter))
	require.Error(t, err)
	require.Contains(t, err.Error(), "trigger.foo")
	require.Contains(t, err.Error(), "source")

	badDispatch := validEventSub()
	badDispatch.Dispatch = map[string]string{"k": "payloads.x"}
	err = validateEventSubscriptions(eventFlow(badDispatch))
	require.Error(t, err)
	require.Contains(t, err.Error(), "payloads.x")
	require.Contains(t, err.Error(), "payload. or trigger.")

	good := validEventSub()
	good.Dispatch = map[string]string{
		"number": "payload.number",
		"event":  "trigger.event_id",
		"deep":   "payload.pull_request.number",
	}
	require.NoError(t, validateEventSubscriptions(eventFlow(good)))
}
