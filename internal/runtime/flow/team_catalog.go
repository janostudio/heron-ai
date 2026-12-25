package flow

import (
	"context"

	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func (r *Runtime) ListTeams(ctx context.Context, spec types.TeamCatalogSpec) ([]types.TeamCatalogEntry, error) {
	if spec.FlowSessionID == "" {
		return nil, fmt.Errorf("team catalog requires a flow session")
	}
	if _, err := r.loadSession(ctx, spec.FlowSessionID); err != nil {
		return nil, err
	}
	defs := r.definitions.Snapshot()
	if _, ok := defs.Flow.Teams[spec.CallerTeam]; !ok {
		return nil, fmt.Errorf("team %q is not configured in flow", spec.CallerTeam)
	}
	targets := effectiveAllowedTeams(defs.Flow, spec.CallerTeam)
	entries := make([]types.TeamCatalogEntry, 0, len(targets))
	for _, target := range targets {
		targetBinding, ok := defs.Flow.Teams[target]
		if !ok {
			continue
		}
		entry := types.TeamCatalogEntry{
			TeamID:    target,
			Receives:  receivesOf(targetBinding.Inputs),
			Lifecycle: string(targetBinding.EffectiveLifecycle()),
		}
		if team, found := defs.Teams[targetBinding.TeamID]; found {
			entry.Responsibility = teamResponsibility(team)
			entry.Produces = team.Output.Record
			entry.OutputDescription = strings.TrimSpace(team.Output.Description)
			entry.RequiredParams = requiredDispatchParamsOf(team)
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// effectiveAllowedTeams resolves a binding's reachable targets. A binding that
// declares no can_activate is unrestricted: every Team in the Flow except the
// user_only entrances, which the Team tool must never reach. The catalog and
// the Agent's Team tool enum both read this list, so what the model can see and
// what the runtime allows cannot drift apart.
func effectiveAllowedTeams(flow types.Flow, caller string) []string {
	binding, ok := flow.Teams[caller]
	if !ok {
		return nil
	}
	if len(binding.CanActivate) > 0 {
		return append([]string(nil), binding.CanActivate...)
	}
	names := make([]string, 0, len(flow.Teams))
	for name, target := range flow.Teams {
		if target.UserOnly {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// callerVisibleRecordNames lists the Flow records a Team may read or produce:
// the names declared in its binding inputs plus its own Team output record.
func callerVisibleRecordNames(defs *types.Definitions, caller string) map[string]struct{} {
	visible := make(map[string]struct{})
	if defs == nil {
		return visible
	}
	binding, ok := defs.Flow.Teams[caller]
	if !ok {
		return visible
	}
	for _, name := range binding.Inputs.FlowRecords {
		if trimmed := strings.TrimSpace(name); trimmed != "" {
			visible[trimmed] = struct{}{}
		}
	}
	for _, input := range binding.Inputs.Records {
		if trimmed := strings.TrimSpace(input.Record); trimmed != "" {
			visible[trimmed] = struct{}{}
		}
	}
	if team, ok := defs.Teams[binding.TeamID]; ok {
		if output := strings.TrimSpace(team.Output.Record); output != "" {
			visible[output] = struct{}{}
		}
	}
	return visible
}

// resolveCarriedRecords resolves record names a dispatch carries to the latest
// active revision of each named Flow record. Any name outside the caller's
// visible set, or with no active record, is returned in unknown.
func resolveCarriedRecords(records []types.SharedRecord, names []string, visible map[string]struct{}) ([]types.SharedRecord, []string) {
	latestRevision := make(map[string]int, len(records))
	for index, record := range records {
		latestRevision[record.RecordID] = index
	}
	byName := make(map[string]types.SharedRecord)
	for index, record := range records {
		if latestRevision[record.RecordID] != index {
			continue
		}
		if record.Status != "" && record.Status != types.RecordActive {
			continue
		}
		if existing, ok := byName[record.Name]; !ok || record.CreatedAt.After(existing.CreatedAt) {
			byName[record.Name] = record
		}
	}
	carried := make([]types.SharedRecord, 0, len(names))
	seen := make(map[string]struct{}, len(names))
	var unknown []string
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}
		if _, duplicate := seen[name]; duplicate {
			continue
		}
		seen[name] = struct{}{}
		if _, ok := visible[name]; !ok {
			unknown = append(unknown, name)
			continue
		}
		record, ok := byName[name]
		if !ok {
			unknown = append(unknown, name)
			continue
		}
		carried = append(carried, record)
	}
	return carried, unknown
}

func sortedStringSet(set map[string]struct{}) []string {
	names := make([]string, 0, len(set))
	for name := range set {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// withCarriedRecords adds dispatch-carried records to the binding-selected set;
// a carried record wins over a same-id or same-name record from the binding.
func withCarriedRecords(selected, carried []types.SharedRecord) []types.SharedRecord {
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
	out = append(out, carried...)
	return out
}

// receivesOf lists what a binding lets the target read, using the same words the
// configuration uses so a caller can match it against what it just produced.
func receivesOf(inputs types.InputSpec) []string {
	receives := make([]string, 0, len(inputs.FlowRecords)+1)
	if inputs.UserMessage {
		receives = append(receives, "user_message")
	}
	receives = append(receives, inputs.FlowRecords...)
	return receives
}

// requiredDispatchParamsOf lists the dispatch params a Team's command calls
// reference as ${dispatch.<key>}. Those keys are expanded at execution time
// (command env values, args, idempotency keys and webhook idempotency keys),
// so leaving one out fails the call; surfacing the list in the catalog lets the
// caller reject a dispatch before any callee work starts.
func requiredDispatchParamsOf(team types.Team) []string {
	required := make(map[string]struct{})
	ids := make([]string, 0, len(team.Calls))
	for id := range team.Calls {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		call := team.Calls[id]
		if call.Command != nil {
			for _, value := range call.Command.Env {
				collectDispatchKeys(value, required)
			}
			for _, arg := range call.Command.Args {
				collectDispatchKeys(arg, required)
			}
			collectDispatchKeys(call.Command.IdempotencyKey, required)
		}
		if call.Webhook != nil {
			collectDispatchKeys(call.Webhook.IdempotencyKey, required)
		}
	}
	if len(required) == 0 {
		return nil
	}
	names := make([]string, 0, len(required))
	for key := range required {
		names = append(names, key)
	}
	sort.Strings(names)
	return names
}

func collectDispatchKeys(value string, out map[string]struct{}) {
	rest := value
	for {
		start := strings.Index(rest, "${dispatch.")
		if start < 0 {
			return
		}
		rest = rest[start+len("${dispatch."):]
		end := strings.IndexByte(rest, '}')
		if end < 0 {
			return
		}
		if key := strings.TrimSpace(rest[:end]); key != "" {
			out[key] = struct{}{}
		}
		rest = rest[end+1:]
	}
}

// teamResponsibility returns the Team's own statement of what it does. Calls are
// a map, so the smallest id wins: the entry call is the one that describes the
// Team, and this keeps the answer stable across runs.
func teamResponsibility(team types.Team) string {
	if strings.TrimSpace(team.Goal) != "" {
		return strings.TrimSpace(team.Goal)
	}
	ids := make([]string, 0, len(team.Calls))
	for id := range team.Calls {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		call := team.Calls[id]
		if text := strings.TrimSpace(call.Responsibility); text != "" {
			return text
		}
	}
	return ""
}

// teamSlotPollInterval is how often a waiting dispatch re-checks the slot. The
// holder clears it in a defer, so the wait ends within one interval of the
// previous round finishing.
const teamSlotPollInterval = 200 * time.Millisecond

// teamSettlePollInterval and teamSettlePollMaxInterval pace the settle wait.
// The wait itself has no deadline: a callee that handed work further down is
// allowed to take as long as the work takes. Each poll re-reads the task store
// and the event log, so the interval backs off instead of running at a fixed
// rate for hours.
const (
	teamSettlePollInterval    = 500 * time.Millisecond
	teamSettlePollMaxInterval = 10 * time.Second
)

// acquireTeamSlot takes the Team instance's execution slot, waiting for it when
// it is held.
//
// Refusing the second dispatch was the wrong shape for every path that reaches
// here: the work was real, it just had to happen after the round in flight. The
// caller saw "team X is already running in this session" and reported the task
// as failed, while the previous round went on to finish and the retry succeeded
// — one turn marked failed for work that was done. Waiting is what a queue looks
// like from the caller's side, and the caller is already asynchronous (a durable
// task or a mailbox wake-up), so nothing is held up by it. There is no deadline
// on the wait: a round that runs for an hour is normal for long-horizon work,
// and only cancellation ends the wait early.
