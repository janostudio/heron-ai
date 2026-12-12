package flow

import "github.com/heron-ai/heron-engine/pkg/types"

// trimTeamResultBodies returns the team result reduced to what the flow-level
// event is read for.
//
// The same records and call results are written whole by the team layer
// (agent_turn.completed) and, for Flow-scope records, by record.published. The
// basis a record carries is the input snapshot it was produced from — by far
// the largest field — so repeating it in the summary event stores the same bytes
// twice per record and makes every replay read them again.
func trimTeamResultBodies(result types.TeamTurnResult) types.TeamTurnResult {
	out := result
	out.Records = withoutRecordBasis(result.Records)
	if len(result.CallResults) > 0 {
		calls := make(map[string]types.CallResult, len(result.CallResults))
		for id, call := range result.CallResults {
			trimmed := call
			trimmed.Records = withoutRecordBasis(call.Records)
			calls[id] = trimmed
		}
		out.CallResults = calls
	}
	return out
}

// withoutRecordBasis copies the slice and drops the basis from each record. The
// argument's records keep theirs: callers still hold the live result.
func withoutRecordBasis(records []types.SharedRecord) []types.SharedRecord {
	if len(records) == 0 {
		return records
	}
	out := make([]types.SharedRecord, len(records))
	copy(out, records)
	for index := range out {
		out[index].Basis = nil
	}
	return out
}
