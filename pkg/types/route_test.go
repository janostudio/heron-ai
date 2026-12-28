package types

import (
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func verdictRecord(name, verdict string) SharedRecord {
	return SharedRecord{Name: name, Data: map[string]any{RecordVerdictKey: verdict}}
}

// TestResolveFromRecordsPicksTheVerdictsTeams is the whole point of the field:
// a judgement written by one Call decides where the Flow goes next.
func TestResolveFromRecordsPicksTheVerdictsTeams(t *testing.T) {
	route := Route{
		Action:     NextProceed,
		FromRecord: "Judgement",
		Routes: map[string][]string{
			"yes": {"coding"},
			"no":  {"answer"},
		},
		Default: []string{"answer"},
	}

	require.Equal(t, []string{"coding"}, route.ResolveFromRecords([]SharedRecord{
		verdictRecord("Judgement", "yes"),
	}))
	require.Equal(t, []string{"answer"}, route.ResolveFromRecords([]SharedRecord{
		verdictRecord("Judgement", "no"),
	}))
}

// TestResolveFromRecordsFallsBackToDefault: a classifier can answer with
// something the Flow did not anticipate, and that answer still needs somewhere
// to go.
func TestResolveFromRecordsFallsBackToDefault(t *testing.T) {
	route := Route{
		FromRecord: "Judgement",
		Routes:     map[string][]string{"yes": {"coding"}},
		Default:    []string{"answer"},
	}

	require.Equal(t, []string{"answer"}, route.ResolveFromRecords([]SharedRecord{
		verdictRecord("Judgement", "maybe"),
	}))
	// No record at all is the same situation: no verdict, so the default.
	require.Equal(t, []string{"answer"}, route.ResolveFromRecords(nil))
	// A record without a verdict field is also "no verdict".
	require.Equal(t, []string{"answer"}, route.ResolveFromRecords([]SharedRecord{
		{Name: "Judgement", Data: map[string]any{"note": "unstructured"}},
	}))
}

// TestResolveFromRecordsUsesTheNewestJudgement: a loop produces the same record
// name repeatedly, and only the latest verdict describes the current state.
func TestResolveFromRecordsUsesTheNewestJudgement(t *testing.T) {
	route := Route{
		FromRecord: "Judgement",
		Routes:     map[string][]string{"yes": {"coding"}, "no": {"answer"}},
		Default:    []string{"answer"},
	}

	require.Equal(t, []string{"coding"}, route.ResolveFromRecords([]SharedRecord{
		verdictRecord("Judgement", "no"),
		verdictRecord("Judgement", "yes"),
	}))
}

func TestResolveFromRecordsKeepsFixedTeamsWhenNoRecordIsNamed(t *testing.T) {
	route := Route{Action: NextProceed, Teams: []string{"review"}}
	// Records present but unused: a fixed route must not start reading them.
	require.Equal(t, []string{"review"}, route.ResolveFromRecords([]SharedRecord{
		verdictRecord("Judgement", "yes"),
	}))
}

func TestValidateRoutingRejectsContradictions(t *testing.T) {
	// A fixed list and a record cannot both decide the destination.
	require.Error(t, Route{FromRecord: "J", Teams: []string{"a"}, Routes: map[string][]string{"x": {"a"}}, Default: []string{"a"}}.
		ValidateRouting("flow"))
	// A verdict map with no destination for the unlisted case.
	require.Error(t, Route{FromRecord: "J", Routes: map[string][]string{"x": {"a"}}}.
		ValidateRouting("flow"))
	// Routes without from_record: nothing would ever select them.
	require.Error(t, Route{Routes: map[string][]string{"x": {"a"}}}.ValidateRouting("flow"))
	// from_field only means something once a record is named.
	require.Error(t, Route{FromField: "phase", Routes: map[string][]string{"x": {"a"}}, Default: []string{"a"}}.
		ValidateRouting("flow"))
	// An entry with no teams is a deliberate stop, not a contradiction.
	require.NoError(t, Route{FromRecord: "J", Routes: map[string][]string{"x": {}}, Default: []string{"a"}}.
		ValidateRouting("flow"))

	require.NoError(t, Route{FromRecord: "J", Routes: map[string][]string{"x": {"a"}}, Default: []string{"b"}}.
		ValidateRouting("flow"))
	require.NoError(t, Route{Action: NextProceed, Teams: []string{"a"}}.ValidateRouting("flow"))
}

// TestResolveTargetsReadsTheNamedFieldAndStopsOnEmptyEntry covers the two
// behaviours a routing table needs beyond a classifier verdict: picking a value
// out of a field the producing Call already writes, and saying "wake nobody"
// for one of its values.
func TestResolveTargetsReadsTheNamedFieldAndStopsOnEmptyEntry(t *testing.T) {
	route := Route{
		Action:     NextProceed,
		FromRecord: "OwnerReply",
		FromField:  "phase",
		Routes: map[string][]string{
			"done":    {"desk"},
			"blocked": {"desk"},
			"running": {},
		},
		Default: []string{"desk"},
	}
	phase := func(value string) SharedRecord {
		return SharedRecord{Name: "OwnerReply", Data: map[string]any{"phase": value}}
	}

	teams, explicit := route.ResolveTargets([]SharedRecord{phase("done")})
	require.Equal(t, []string{"desk"}, teams)
	require.True(t, explicit)

	teams, explicit = route.ResolveTargets([]SharedRecord{phase("running")})
	require.Empty(t, teams)
	require.True(t, explicit, "an empty entry is an explicit stop, not a fallback")

	teams, explicit = route.ResolveTargets([]SharedRecord{phase("unknown")})
	require.Equal(t, []string{"desk"}, teams)
	require.False(t, explicit)

	teams, explicit = route.ResolveTargets(nil)
	require.Equal(t, []string{"desk"}, teams)
	require.False(t, explicit)
}

// TestRouteYAMLKeepsBothExistingForms guards the compatibility the writer and
// every existing flow file depend on.
func TestRouteYAMLKeepsBothExistingForms(t *testing.T) {
	var short Route
	require.NoError(t, yaml.Unmarshal([]byte("[research, fix]"), &short))
	require.Equal(t, NextProceed, short.Action)
	require.Equal(t, []string{"research", "fix"}, short.Teams)

	var long Route
	require.NoError(t, yaml.Unmarshal([]byte("action: coordinate\nteams: [a]"), &long))
	require.Equal(t, NextCoordinate, long.Action)
	require.Equal(t, []string{"a"}, long.Teams)

	var routed Route
	require.NoError(t, yaml.Unmarshal([]byte(`
from_record: Judgement
routes:
  "yes": [coding]
  "no": [answer]
default: [answer]
`), &routed))
	require.Equal(t, "Judgement", routed.FromRecord)
	require.Equal(t, []string{"coding"}, routed.Routes["yes"])
	require.Equal(t, []string{"answer"}, routed.Default)
}

// TestFlowValidationChecksRouteTargets: a verdict pointing at a Team that does
// not exist would only fail once that branch was taken.
func TestFlowValidationChecksRouteTargets(t *testing.T) {
	flow := Flow{
		ID:          "flow",
		EntryTeamID: "judge",
		Teams: map[string]FlowTeamBinding{
			"judge": {
				TeamID: "judge",
				OnProceed: &Route{
					FromRecord: "Judgement",
					Routes:     map[string][]string{"yes": {"missing"}},
					Default:    []string{"judge"},
				},
			},
		},
	}
	teams := map[string]Team{"judge": {ID: "judge", Calls: map[string]Call{
		"work": {ID: "work", Type: CallAgent, AgentID: "assistant",
			Output: OutputSpec{Record: "Reply"}},
	}}}

	err := flow.ValidateWithTeams(teams)
	require.Error(t, err)
	require.Contains(t, err.Error(), "not a team binding")
}

// TestCallParsesClassify covers both accepted shapes: the flat one a reader
// writes when the call is only a classification, and a nested block.
func TestCallParsesClassify(t *testing.T) {
	flatYAML := `
id: judge
type: classify
state_from: Findings
verdict_from: needs_code
questions:
  - id: needs_code
    type: noul
    instructions: 需要改代码吗？
output:
  record: Judgement
`
	var flat Call
	require.NoError(t, yaml.Unmarshal([]byte(flatYAML), &flat))
	require.Equal(t, CallClassify, flat.Type)
	require.NotNil(t, flat.Classify)
	require.Equal(t, "Findings", flat.Classify.StateFrom)
	require.Equal(t, "needs_code", flat.Classify.VerdictFrom)
	require.Len(t, flat.Classify.Questions, 1)
	require.NoError(t, flat.Validate())

	nestedYAML := `
id: judge
type: classify
classify:
  questions:
    - id: owner
      type: choice
      instructions: 谁来处理
      options: [backend, frontend]
output:
  record: Judgement
`
	var nested Call
	require.NoError(t, yaml.Unmarshal([]byte(nestedYAML), &nested))
	require.NotNil(t, nested.Classify)
	require.Len(t, nested.Classify.Questions, 1)
	require.Equal(t, []string{"backend", "frontend"}, nested.Classify.Questions[0].Options)
	require.NoError(t, nested.Validate())
}

// TestClassifyCallValidationRejectsUnroutableConfigurations: each of these would
// load and then fail to produce a verdict a Route can use.
func TestClassifyCallValidationRejectsUnroutableConfigurations(t *testing.T) {
	base := func(spec *ClassifySpec, record string) Call {
		return Call{ID: "judge", Type: CallClassify, Classify: spec, Output: OutputSpec{Record: record}}
	}
	noul := ClassifyQuestion{ID: "q", Type: "noul", Instructions: "x"}

	require.Error(t, base(&ClassifySpec{}, "Judgement").Validate(), "no questions")
	require.Error(t, base(&ClassifySpec{Questions: []ClassifyQuestion{noul}}, "").Validate(),
		"no output.record means a billed call nobody consumes")
	require.Error(t, base(&ClassifySpec{Questions: []ClassifyQuestion{
		noul, {ID: "second", Type: "noul", Instructions: "y"},
	}}, "Judgement").Validate(), "several questions need verdict_from")
	require.Error(t, base(&ClassifySpec{
		Questions: []ClassifyQuestion{noul}, VerdictFrom: "other",
	}, "Judgement").Validate(), "verdict_from must name a question")
	require.Error(t, base(&ClassifySpec{Questions: []ClassifyQuestion{
		{ID: "q", Type: "choice", Instructions: "x", Options: []string{"only-one"}},
	}}, "Judgement").Validate(), "choice needs two options")

	require.NoError(t, base(&ClassifySpec{Questions: []ClassifyQuestion{noul}}, "Judgement").Validate())
}

// TestClassifyFlatFormKeepsModel: the model has to survive parsing, or a call
// that names a free model silently runs the first decision entry instead — which
// is a different price and a different answer.
func TestClassifyFlatFormKeepsModel(t *testing.T) {
	var call Call
	require.NoError(t, yaml.Unmarshal([]byte(`
id: judge
type: classify
model: decision-free
questions:
  - id: q
    type: noul
    instructions: ok?
output:
  record: Judgement
`), &call))
	require.NotNil(t, call.Classify)
	require.Equal(t, "decision-free", call.Classify.Model)

	// The nested form keeps it too.
	var nested Call
	require.NoError(t, yaml.Unmarshal([]byte(`
id: judge
type: classify
classify:
  model: decision-free
  questions:
    - id: q
      type: noul
      instructions: ok?
output:
  record: Judgement
`), &nested))
	require.Equal(t, "decision-free", nested.Classify.Model)
}
