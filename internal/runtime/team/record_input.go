package team

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func buildCallInput(
	input string,
	records []types.SharedRecord,
	previous map[string]types.CallResult,
	configured types.Call,
) string {
	// Records are passed separately through CallRequest. Keep this value as
	// raw user input; PromptRenderer is the single owner of Agent section
	// headings and formatting. This prevents "## Input" and
	// "## Shared Records" from being wrapped twice.
	if strings.TrimSpace(input) != "" && shouldReceiveInput(configured.Inputs) {
		return input
	}
	return ""
}

// originSource is the ContextBlock.Source an input block carries: the turn's
// own origin, so a turn triggered by an external event is readable as such in
// the conversation instead of looking like a person's message.
func originSource(origin string) string {
	if strings.TrimSpace(origin) == "" {
		return "user"
	}
	return origin
}

func buildContextBlocks(req types.CallRequest) []types.ContextBlock {
	blocks := make([]types.ContextBlock, 0, len(req.ContextBlocks)+3)
	hasInput := false
	for _, block := range req.ContextBlocks {
		if block.Kind == "input" {
			hasInput = true
			blocks = append(blocks, block)
			continue
		}
		if block.Kind != "responsibility" && block.Kind != "records" {
			blocks = append(blocks, block)
		}
	}
	add := func(kind, text, source, stability string, priority int, compressible bool) {
		if strings.TrimSpace(text) == "" {
			return
		}
		blocks = append(blocks, types.ContextBlock{
			Kind: kind, Text: text, Source: source, Stability: stability,
			Priority: priority, Compressible: compressible,
		})
	}
	// Responsibility is the framework's instruction for this call, not speech.
	// It belongs next to the persona in the system prompt instead of sharing a
	// message with the user's own words.
	if text := strings.TrimSpace(req.Call.Responsibility); text != "" {
		blocks = append(blocks, types.ContextBlock{
			Kind: "responsibility", Text: text, Source: "call", Placement: "system",
			Stability: "semi_stable", Priority: 100, Compressible: false,
		})
	}
	if !hasInput {
		add("input", req.Input, originSource(req.FlowTurn.Origin), "dynamic", 80, true)
	}
	// One block per producing team: the renderer turns each into its own
	// message named after that team. Splitting per record would be collapsed by
	// ContextPolicy.Normalize, which dedupes on kind+source.
	blocks = append(blocks, recordBlocks(req.Records)...)
	return blocks
}

func recordBlocks(records []types.SharedRecord) []types.ContextBlock {
	if len(records) == 0 {
		return nil
	}
	var order []string
	grouped := make(map[string][]types.SharedRecord, len(records))
	for _, record := range records {
		team := strings.TrimSpace(record.Producer.TeamID)
		if _, ok := grouped[team]; !ok {
			order = append(order, team)
		}
		grouped[team] = append(grouped[team], record)
	}
	blocks := make([]types.ContextBlock, 0, len(order))
	for _, team := range order {
		data, err := json.Marshal(grouped[team])
		if err != nil {
			continue
		}
		blocks = append(blocks, types.ContextBlock{
			Kind: "records", Text: string(data), Source: team,
			Stability: "dynamic", Priority: 50, Compressible: true,
		})
	}
	return blocks
}

func hasContextBlock(blocks []types.ContextBlock, kind string) bool {
	for _, block := range blocks {
		if block.Kind == kind {
			return true
		}
	}
	return false
}

func shouldReceiveInput(inputs types.InputSpec) bool {
	return inputs.UserMessage || inputs.TeamUserMessage
}

// selectCallRecords resolves one call's record bindings. A binding from B
// collects the records of B itself plus every member of B's spawn group
// (design 21 §4.4): synthetic children publish under the parent call's
// output.record name, and RecordID keeps the child call id so multiple
// children stay distinct. With an empty group registry the expansion is
// exactly the legacy single-producer lookup.
// appendCarriedRecords adds dispatch-carried records to the call's selected
// inputs regardless of the call's own inputs declaration. A carried record
// replaces a same-id or same-name record already selected.
func appendCarriedRecords(selected, carried []types.SharedRecord) []types.SharedRecord {
	if len(carried) == 0 {
		return selected
	}
	ids := make(map[string]struct{}, len(carried))
	names := make(map[string]struct{}, len(carried))
	for _, record := range carried {
		if record.RecordID != "" {
			ids[record.RecordID] = struct{}{}
		}
		if record.Name != "" {
			names[record.Name] = struct{}{}
		}
	}
	out := make([]types.SharedRecord, 0, len(selected)+len(carried))
	for _, record := range selected {
		if record.RecordID != "" {
			if _, ok := ids[record.RecordID]; ok {
				continue
			}
		}
		if record.Name != "" {
			if _, ok := names[record.Name]; ok {
				continue
			}
		}
		out = append(out, record)
	}
	return append(out, carried...)
}

func selectCallRecords(
	flowRecords []types.SharedRecord,
	previous map[string]types.CallResult,
	configured types.Call,
	groups *runState,
) []types.SharedRecord {
	inputs := configured.Inputs
	if inputs.FlowRecords == nil &&
		inputs.TeamRecords == nil &&
		inputs.Records == nil {
		return nil
	}

	allowedNames := make(map[string]struct{})
	for _, name := range inputs.FlowRecords {
		allowedNames[name] = struct{}{}
	}
	for _, name := range inputs.TeamRecords {
		allowedNames[name] = struct{}{}
	}

	var selected []types.SharedRecord
	for _, record := range flowRecords {
		if _, ok := allowedNames[record.Name]; ok {
			selected = append(selected, record)
		}
	}
	for _, binding := range inputs.Records {
		if binding.From == "" {
			for _, record := range flowRecords {
				if binding.Record == "" || record.Name == binding.Record {
					selected = append(selected, record)
				}
			}
			continue
		}
		if _, ok := previous[binding.From]; !ok {
			// A binding from a Flow Team (for example `from: research`) is
			// already promoted into req.Records by FlowRuntime. It does not
			// appear in the Team-local previous call map.
			for _, record := range flowRecords {
				if binding.Record == "" || record.Name == binding.Record {
					selected = append(selected, record)
				}
			}
			continue
		}
		for _, producerID := range groups.producersFrom(binding.From) {
			callResult, ok := previous[producerID]
			if !ok {
				continue
			}
			for _, record := range callResult.Records {
				if binding.Record == "" || record.Name == binding.Record {
					selected = append(selected, record)
				}
			}
		}
	}
	return deduplicateRecords(selected)
}

// selectTeamRecords promotes call results into the Team output. Output
// bindings from B aggregate B itself plus every member of B's spawn group
// (design 21 §4.4). With no group members registered, both output forms keep
// their exact legacy single-producer semantics.
func selectTeamRecords(team types.Team, results map[string]types.CallResult, all []types.SharedRecord, groups *runState) []types.SharedRecord {
	output := team.Output
	if output.IsZero() && !team.Outputs.IsZero() {
		output = team.Outputs
	}
	if len(output.Records) == 0 {
		if output.From != "" && output.Record != "" {
			producers := groups.producersFrom(output.From)
			if len(producers) == 1 {
				// No group members: keep the exact current single-record
				// semantics (first matching record of the one producer).
				if callResult, ok := results[output.From]; ok {
					for _, record := range callResult.Records {
						if record.Name == output.Record {
							applyOutputScope(&record, output.Scope)
							return []types.SharedRecord{record}
						}
					}
				}
				return all
			}
			var selected []types.SharedRecord
			for _, producerID := range producers {
				callResult, ok := results[producerID]
				if !ok {
					continue
				}
				for _, record := range callResult.Records {
					if record.Name == output.Record {
						applyOutputScope(&record, output.Scope)
						selected = append(selected, record)
					}
				}
			}
			if len(selected) > 0 {
				return selected
			}
			return all
		}
		return all
	}

	selected := make([]types.SharedRecord, 0, len(output.Records))
	for _, binding := range output.Records {
		for _, producerID := range groups.producersFrom(binding.From) {
			callResult, ok := results[producerID]
			if !ok {
				continue
			}
			for _, record := range callResult.Records {
				if record.Name == binding.Record {
					applyOutputScope(&record, binding.Scope)
					selected = append(selected, record)
				}
			}
		}
	}
	return selected
}

func applyOutputScope(record *types.SharedRecord, scope string) {
	if scope == "flow" {
		record.Scope = types.RecordScopeFlow
	}
}

// routeActionPriority ranks route actions by how strongly they must win the
// team-level arbitration when several calls of one TeamTurn return different
// non-proceed routes. Lower wins.
//
// Team.Calls is an unordered map, so the configuration carries no declaration
// order to arbitrate by. Ranking by severity is what makes the choice
// deterministic and independent of how the calls happen to be named: a
// terminal failure outranks an escalation to the activating Team, which outranks
// a blocking wait, which outranks the two onward routing actions.
func routeActionPriority(action types.NextAction) int {
	switch action {
	case types.NextFail:
		return 0
	case types.NextCoordinate:
		return 1
	case types.NextWaitApproval:
		return 2
	case types.NextWaitTool:
		return 3
	case types.NextActivate:
		return 4
	case types.NextReturn:
		return 5
	default:
		return 6
	}
}

// resolveNext collapses the per-call routes of one TeamTurn into the single
// Team route. Severity decides; the name-ordered walk only breaks ties
// between two equally severe routes, so renaming a call cannot change which
// route the Team takes.
// callAllowsFailure reports whether a failed call is a report for the caller
// rather than a failure of the Team turn.
func callAllowsFailure(team types.Team, name string) bool {
	call, ok := team.Calls[name]
	return ok && call.AllowFailure
}

func resolveNext(results map[string]types.CallResult) *types.Route {
	var best *types.Route
	var bestPriority int
	for _, name := range sortedCallResultNames(results) {
		result := results[name]
		if result.Next == nil || result.Next.Action == types.NextProceed {
			continue
		}
		priority := routeActionPriority(result.Next.Action)
		if best == nil || priority < bestPriority {
			best = result.Next
			bestPriority = priority
		}
	}
	if best == nil {
		return &types.Route{Action: types.NextProceed}
	}
	return best
}

func deduplicateRecords(records []types.SharedRecord) []types.SharedRecord {
	seen := make(map[string]struct{}, len(records))
	result := make([]types.SharedRecord, 0, len(records))
	for _, record := range records {
		key := record.RecordID
		if key == "" {
			key = record.Name + "\x00" + record.Summary
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, record)
	}
	return result
}

func recordIDs(records []types.SharedRecord) []string {
	ids := make([]string, 0, len(records))
	for _, record := range records {
		ids = append(ids, record.RecordID)
	}
	return ids
}

func contextErr(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
		return nil
	}
}

// summarizeCallNames renders up to limit Call names, sorted so the message is
// stable across runs, with a count of the remainder.
func summarizeCallNames(names []string, limit int) string {
	if len(names) == 0 {
		return "none"
	}
	sorted := append([]string(nil), names...)
	sort.Strings(sorted)
	shown := sorted
	rest := 0
	if len(shown) > limit {
		rest = len(shown) - limit
		shown = shown[:limit]
	}
	out := strings.Join(shown, ", ")
	if rest > 0 {
		out += fmt.Sprintf(" (+%d more)", rest)
	}
	return out
}

// terminalWriteContext detaches a terminal-event write from the caller's
// cancellation.
//
// A cancelled turn still has to record that it ended. The recovery check pairs
// started/completed events, so a call that only left a start reads as an
// unfinished execution — and a session with unfinished execution refuses new
// input until it is explicitly recovered. That made every cancel look like a
// crash to the user. The write is bounded so a stuck disk cannot hang the cancel
// path.
func terminalWriteContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
}
