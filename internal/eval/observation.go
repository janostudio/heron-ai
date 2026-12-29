package eval

import (
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// SessionFacts is the Phase-1 observation of one FlowSession: the correlation
// graph plus the facts derived per FlowTurn.
//
// It is deliberately narrower than the Observation Report in
// docs/generic-engine/15 §4. That section also specifies goal/acceptance,
// budget limits, duplicate-read detection and basis completeness. None of
// those can be derived from the event stream alone — they need the Flow
// definition and the workspace revision history — so they stay out of Phase 1
// rather than being guessed at. What is here is everything the persisted
// events actually prove.
type SessionFacts struct {
	FlowSessionID string
	// Events is the merged three-layer timeline the facts were derived from.
	Events []storage.SessionEvent
	// Graph is the correlation index over Events.
	Graph *Graph
	// Evidence is the complete evidence.jsonl history: the Flow-scope
	// SharedRecords, including superseded revisions.
	Evidence  []types.SharedRecord
	FlowTurns []FlowTurnFact
}

// FlowTurnFact is one user-visible turn: which Teams it ran, what they cost,
// what they published and what they did to the workspace.
type FlowTurnFact struct {
	FlowTurnID string
	Input      string
	// Origin is who started the turn: "user", "mailbox" or a tool / approval
	// resume. One user message can leave several FlowTurns behind (a dispatch to
	// a downstream Team, the continuation after a tool result), so a count of
	// turns has to say which kind it is counting.
	Origin string
	// CausedBy is the FlowTurn whose action started this one when the events say
	// so: a dispatch turn points at the turn that called the Team tool, a resume
	// turn at the turn it continues. Empty for a user turn and whenever the
	// cause is not recorded.
	CausedBy string
	// StopReason / Awaiting answer "how did it end" and "who is it waiting
	// for" separately; a turn that ended while holding the session open for a
	// tool reports both.
	StopReason types.TurnStopReason
	Awaiting   types.TurnAwaiting
	Next       *types.Route
	// Teams are the Team ids activated during this turn, in execution order.
	Teams     []string
	TeamTurns []TeamTurnFact
	Usage     types.TokenUsage
	// Records are the SharedRecords published with this FlowTurn as their
	// producer, i.e. what the turn handed to its successors.
	Records    []RecordFact
	Workspace  WorkspaceFact
	StartedAt  time.Time
	FinishedAt time.Time
}

// TeamTurnFact is one Team invocation.
type TeamTurnFact struct {
	TeamTurnID    string
	TeamID        string
	TeamSessionID string
	StopReason    types.TurnStopReason
	Awaiting      types.TurnAwaiting
	Next          *types.Route
	Calls         []CallTurnFact
	Usage         types.TokenUsage
	Workspace     WorkspaceFact
	StartedAt     time.Time
	FinishedAt    time.Time
}

// CallTurnFact is one Call execution: an Agent, Command or Webhook turn.
type CallTurnFact struct {
	CallTurnID string
	CallID     string
	CallType   types.CallType
	AgentID    string
	Status     types.TurnStatus
	Usage      types.TokenUsage
	// ModelRequests counts the model requests the call reported. Requests[]
	// is the fact source for consumption, so this is also the number of
	// usage entries summed into Usage.
	ModelRequests int
	ToolCalls     int
	// ToolFailures counts `session.tool_call.failed` events in agent.jsonl. It is
	// not available from CallResult, which only reports successful tool
	// call counts.
	ToolFailures int
	// ToolFailureClasses counts the same failures by their error_class, so a
	// report can tell a bad-argument failure (the model can fix it) from a
	// permission refusal (retrying cannot help).
	ToolFailureClasses map[string]int
	Workspace          WorkspaceFact
	Records            []RecordFact
	// CheckpointID is non-empty when the call ended waiting and can be
	// resumed from a checkpoint.
	CheckpointID string
	Error        string
	StartedAt    time.Time
	FinishedAt   time.Time
}

// WorkspaceFact is the cwd side-effect summary of a turn or call. Paths are
// de-duplicated on the way up, so a FlowTurn reports each touched path once.
type WorkspaceFact struct {
	Operations int
	ReadPaths  []string
	// WrittenPaths are the paths a write operation targeted. Non-empty means
	// the turn had a real cwd side effect.
	WrittenPaths []string
	Commands     []WorkspaceCommand
	// HasSideEffects is true when at least one write was recorded.
	HasSideEffects bool
}

// WorkspaceCommand is one test or shell command run against the workspace.
type WorkspaceCommand struct {
	Kind     string // test | bash
	Command  string
	ExitCode int
}

// RecordFact is the observation view of a SharedRecord: the envelope the core
// owns, without the business Data payload.
type RecordFact struct {
	RecordID string
	Kind     string
	Name     string
	Scope    types.RecordScope
	Status   types.RecordStatus
	Revision int
	Producer types.ProducerRef
}

// IsUserTurn reports whether the turn started from a user message.
//
// Origin is the direct answer. Records written before Origin existed carry the
// user's text as Input and nothing else, so a non-empty Input stands in for
// them; a turn with neither is a Team dispatch the engine numbered as a Flow
// turn, and counting it would make one question look like four.
func (f FlowTurnFact) IsUserTurn() bool {
	switch f.Origin {
	case "user":
		return true
	case "":
		return strings.TrimSpace(f.Input) != ""
	default:
		return false
	}
}

// Usage returns the Flow-level token total, summed from the TeamTurns. There
// is no Flow-level usage field in the event stream; per the consumption model
// the consumer computes it, and this is where eval does.
func (s *SessionFacts) Usage() types.TokenUsage {
	var total types.TokenUsage
	for _, turn := range s.FlowTurns {
		addUsage(&total, turn.Usage)
	}
	return total
}

// factIndex holds the payloads a single pass over the timeline extracted,
// keyed so the graph walk can look them up without rescanning.
type factIndex struct {
	callResults        map[string]types.CallResult
	teamResults        map[string]types.TeamTurnResult
	flowTurns          map[string]types.FlowTurn
	teamTurns          map[string]types.TeamTurn
	toolFailures       map[string]int
	toolFailureClasses map[string]map[string]int
	records            map[string][]RecordFact
}

func newFactIndex(events []storage.SessionEvent) *factIndex {
	index := &factIndex{
		callResults:        make(map[string]types.CallResult),
		teamResults:        make(map[string]types.TeamTurnResult),
		flowTurns:          make(map[string]types.FlowTurn),
		teamTurns:          make(map[string]types.TeamTurn),
		toolFailures:       make(map[string]int),
		toolFailureClasses: make(map[string]map[string]int),
		records:            make(map[string][]RecordFact),
	}
	for _, event := range events {
		switch event.Type {
		case types.EventFlowTurnStarted, types.EventFlowTurnEnded:
			if turn, ok := payloadAs[types.FlowTurn](event.Payload, "turn"); ok && turn.ID != "" {
				// The terminal event does not repeat the input snapshot: it is
				// written once with the start event, which this fold has already
				// seen. Keep it, or the last write would silently drop the blocks
				// the record renders.
				if existing, seen := index.flowTurns[turn.ID]; seen && len(turn.ContextBlocks) == 0 {
					turn.ContextBlocks = existing.ContextBlocks
				}
				index.flowTurns[turn.ID] = turn
			}
		case types.EventTeamTurnStarted:
			if turn, ok := payloadAs[types.TeamTurn](event.Payload, "team_turn"); ok && turn.ID != "" {
				index.teamTurns[turn.ID] = turn
			}
		case types.EventTeamTurnEnded:
			if result, ok := payloadAsEvent[types.TeamTurnResult](event, "team_result"); ok {
				if result.Turn.ID != "" {
					index.teamResults[result.Turn.ID] = result
					index.teamTurns[result.Turn.ID] = result.Turn
				}
			}
		case types.EventAgentTurnCompleted, types.EventCommandTurnCompleted, types.EventWebhookTurnCompleted,
			types.EventAgentTurnWaitingInput, types.EventAgentTurnWaitingTool, types.EventAgentTurnWaitingApproval:
			// A retried call repeats its call_turn_id; the newest result wins,
			// which is also how the runtime folds state on resume.
			if result, ok := payloadAsEvent[types.CallResult](event, "call_result"); ok {
				id := event.CallTurnID
				if result.CallTurnID != "" {
					id = result.CallTurnID
				}
				index.callResults[id] = result
			}
		case types.EventToolCallFailed:
			if event.CallTurnID != "" {
				index.toolFailures[event.CallTurnID]++
				class := "unknown"
				if value, ok := event.Payload["error_class"].(string); ok && value != "" {
					class = value
				}
				if index.toolFailureClasses[event.CallTurnID] == nil {
					index.toolFailureClasses[event.CallTurnID] = make(map[string]int)
				}
				index.toolFailureClasses[event.CallTurnID][class]++
			}
		case types.EventSharedRecordPublished:
			if record, ok := payloadAs[types.SharedRecord](event.Payload, "record"); ok {
				index.records[event.FlowTurnID] = append(index.records[event.FlowTurnID], newRecordFact(record))
			}
		}
	}
	return index
}

func deriveFlowTurns(graph *Graph, events []storage.SessionEvent) []FlowTurnFact {
	index := newFactIndex(events)

	// Group by the graph's ownership links rather than by the scope fields
	// on the nodes: an event that carries both ids establishes the link even
	// if no single event ever carried the enclosing id for this node.
	teamTurnsByFlow := childrenOfKind(graph, NodeFlowTurn, NodeTeamTurn)
	callTurnsByTeam := childrenOfKind(graph, NodeTeamTurn, NodeCallTurn)

	facts := make([]FlowTurnFact, 0, len(graph.NodesOfKind(NodeFlowTurn)))
	for _, node := range graph.NodesOfKind(NodeFlowTurn) {
		fact := FlowTurnFact{
			FlowTurnID: node.ID,
			StopReason: node.StopReason,
			Awaiting:   node.Awaiting,
			StartedAt:  node.StartedAt,
			FinishedAt: node.FinishedAt,
			Records:    index.records[node.ID],
		}
		if turn, ok := index.flowTurns[node.ID]; ok {
			fact.Input = turn.Input
			fact.Next = turn.Next
			fact.Origin = turn.Origin
		}

		seenTeams := make(map[string]bool)
		for _, teamTurnNode := range teamTurnsByFlow[node.ID] {
			teamTurn := deriveTeamTurn(index, teamTurnNode, callTurnsByTeam[teamTurnNode.ID])
			fact.TeamTurns = append(fact.TeamTurns, teamTurn)
			addUsage(&fact.Usage, teamTurn.Usage)
			fact.Workspace = mergeWorkspace(fact.Workspace, teamTurn.Workspace)
			if teamTurn.TeamID != "" && !seenTeams[teamTurn.TeamID] {
				seenTeams[teamTurn.TeamID] = true
				fact.Teams = append(fact.Teams, teamTurn.TeamID)
			}
		}
		facts = append(facts, fact)
	}
	linkTurnCauses(facts, events)
	return facts
}

// linkTurnCauses records, for each execution turn, the turn that started it.
//
// A dispatched Team runs as its own FlowTurn (flow.RunTeam): the dispatching
// turn has usually ended by then — the dispatch is asynchronous, so the caller
// is not held open for the callee — and nesting the two in events would mean
// writing team events into a turn that already emitted its terminal event. The
// link survives elsewhere: the callee's TeamSession names the AgentTurn that
// created it, and that call turn belongs to the caller's turn. Reading it back
// is what lets a viewer show one user question with the turns it started,
// instead of four turns at the same level.
func linkTurnCauses(facts []FlowTurnFact, events []storage.SessionEvent) {
	flowOfTeamTurn := make(map[string]string)
	cause := make(map[string]string)
	for _, event := range events {
		switch event.Type {
		case types.EventTeamTurnStarted, types.EventTeamTurnEnded:
			if event.TeamTurnID != "" && event.FlowTurnID != "" {
				flowOfTeamTurn[event.TeamTurnID] = event.FlowTurnID
			}
		}
	}
	for _, event := range events {
		switch event.Type {
		case types.EventTeamSessionCreated, types.EventTeamSessionUpdated:
			session, ok := payloadAs[types.TeamSession](event.Payload, "team_session")
			if !ok || session.DispatchedBy == nil || event.FlowTurnID == "" {
				continue
			}
			// The caller's call turn reads "<team turn id>:<call id>"; its team
			// turn names the turn the dispatch came from.
			callTurn := session.DispatchedBy.AgentTurnID
			cut := strings.LastIndex(callTurn, ":")
			if cut <= 0 {
				continue
			}
			parent := flowOfTeamTurn[callTurn[:cut]]
			if parent == "" || parent == event.FlowTurnID {
				continue
			}
			cause[event.FlowTurnID] = parent
		}
	}

	// Facts arrive in first-event order, so a single pass finds the question a
	// turn belongs to. The explicit cause is preferred; the fallback covers the
	// resume turn, which the runtime starts without re-stating its dispatcher:
	// it is still running for the last question that was asked.
	lastUserTurn := ""
	for i := range facts {
		if facts[i].Origin == "user" {
			lastUserTurn = facts[i].FlowTurnID
			continue
		}
		facts[i].CausedBy = cause[facts[i].FlowTurnID]
		if facts[i].CausedBy == "" && lastUserTurn != "" {
			facts[i].CausedBy = lastUserTurn
		}
	}

	// A cause chain that loops back would make the tree unrenderable; drop the
	// link rather than trust it.
	byID := make(map[string]int, len(facts))
	for i := range facts {
		byID[facts[i].FlowTurnID] = i
	}
	for i := range facts {
		seen := map[string]bool{facts[i].FlowTurnID: true}
		id := facts[i].CausedBy
		for id != "" {
			if seen[id] {
				facts[i].CausedBy = ""
				break
			}
			seen[id] = true
			next, ok := byID[id]
			if !ok {
				break
			}
			id = facts[next].CausedBy
		}
	}
}

// childrenOfKind indexes the children of every node of parentKind by their
// parent id, keeping only children of childKind.
func childrenOfKind(graph *Graph, parentKind, childKind NodeKind) map[string][]*Node {
	out := make(map[string][]*Node)
	for _, parent := range graph.NodesOfKind(parentKind) {
		for _, child := range graph.Children(parent.ID) {
			if child.Kind == childKind {
				out[parent.ID] = append(out[parent.ID], child)
			}
		}
	}
	return out
}

func deriveTeamTurn(index *factIndex, node *Node, callNodes []*Node) TeamTurnFact {
	fact := TeamTurnFact{
		TeamTurnID:    node.ID,
		TeamID:        node.TeamID,
		TeamSessionID: node.TeamSessionID,
		StopReason:    node.StopReason,
		Awaiting:      node.Awaiting,
		StartedAt:     node.StartedAt,
		FinishedAt:    node.FinishedAt,
	}
	for _, callNode := range callNodes {
		call := deriveCallTurn(index, callNode)
		fact.Calls = append(fact.Calls, call)
		addUsage(&fact.Usage, call.Usage)
		fact.Workspace = mergeWorkspace(fact.Workspace, call.Workspace)
	}
	if result, ok := index.teamResults[node.ID]; ok {
		fact.Next = result.Next
		if fact.TeamID == "" {
			fact.TeamID = result.Turn.TeamID
		}
		if fact.TeamSessionID == "" {
			fact.TeamSessionID = result.Turn.TeamSessionID
		}
	}
	if fact.Next == nil {
		if turn, ok := index.teamTurns[node.ID]; ok {
			fact.Next = turn.Next
		}
	}
	return fact
}

func copyFailureClasses(source map[string]int) map[string]int {
	if len(source) == 0 {
		return nil
	}
	out := make(map[string]int, len(source))
	for class, count := range source {
		out[class] = count
	}
	return out
}

func deriveCallTurn(index *factIndex, node *Node) CallTurnFact {
	fact := CallTurnFact{
		CallTurnID:         node.ID,
		CallID:             node.CallID,
		CallType:           node.CallType,
		AgentID:            node.AgentID,
		Status:             types.TurnStatus(node.Status),
		ToolFailures:       index.toolFailures[node.ID],
		ToolFailureClasses: copyFailureClasses(index.toolFailureClasses[node.ID]),
		StartedAt:          node.StartedAt,
		FinishedAt:         node.FinishedAt,
	}
	result, ok := index.callResults[node.ID]
	if !ok {
		// Started but never completed: the turn is interrupted or still
		// running. It stays in the report with the status the graph knows,
		// because a vanished call is exactly what eval should surface.
		return fact
	}
	fact.Status = result.Status
	fact.ModelRequests = len(result.Requests)
	fact.ToolCalls = result.ToolCalls
	fact.CheckpointID = result.CheckpointID
	fact.Error = result.Error
	fact.Usage = requestUsage(result)
	fact.Workspace = workspaceFact(result.WorkspaceOps)
	fact.Records = recordFacts(result.Records)
	if result.AgentID != "" {
		fact.AgentID = result.AgentID
	}
	return fact
}

// requestUsage sums the per-request usage the provider reported.
//
// Requests[].usage is the fact source for consumption (see the consumption
// model in docs/architecture.md and session-files.md). CallResult.Usage is the
// executor's own total and is only used when a call reported no requests at
// all, which is the normal case for command and webhook calls.
func requestUsage(result types.CallResult) types.TokenUsage {
	if len(result.Requests) == 0 {
		return result.Usage
	}
	var total types.TokenUsage
	for _, request := range result.Requests {
		addUsage(&total, request.Usage)
	}
	return total
}

func workspaceFact(ops []types.WorkspaceOperation) WorkspaceFact {
	fact := WorkspaceFact{}
	for _, op := range ops {
		fact.Operations++
		switch op.Kind {
		case "write":
			fact.WrittenPaths = appendUnique(fact.WrittenPaths, op.Path)
			fact.HasSideEffects = true
		case "read", "search":
			fact.ReadPaths = appendUnique(fact.ReadPaths, op.Path)
		case "test", "bash":
			command := WorkspaceCommand{Kind: op.Kind, Command: op.Command, ExitCode: op.ExitCode}
			if !hasCommand(fact.Commands, command) {
				fact.Commands = append(fact.Commands, command)
			}
		}
	}
	return fact
}

func mergeWorkspace(dst, src WorkspaceFact) WorkspaceFact {
	if src.Operations == 0 {
		return dst
	}
	dst.Operations += src.Operations
	dst.HasSideEffects = dst.HasSideEffects || src.HasSideEffects
	for _, path := range src.ReadPaths {
		dst.ReadPaths = appendUnique(dst.ReadPaths, path)
	}
	for _, path := range src.WrittenPaths {
		dst.WrittenPaths = appendUnique(dst.WrittenPaths, path)
	}
	for _, command := range src.Commands {
		if !hasCommand(dst.Commands, command) {
			dst.Commands = append(dst.Commands, command)
		}
	}
	return dst
}

func recordFacts(records []types.SharedRecord) []RecordFact {
	facts := make([]RecordFact, 0, len(records))
	for _, record := range records {
		facts = append(facts, newRecordFact(record))
	}
	return facts
}

func newRecordFact(record types.SharedRecord) RecordFact {
	return RecordFact{
		RecordID: record.RecordID,
		Kind:     record.Kind,
		Name:     record.Name,
		Scope:    record.Scope,
		Status:   record.Status,
		Revision: record.Revision,
		Producer: record.Producer,
	}
}

func addUsage(dst *types.TokenUsage, src types.TokenUsage) {
	dst.Accumulate(src)
}

func appendUnique(values []string, value string) []string {
	if value == "" {
		return values
	}
	for _, existing := range values {
		if existing == value {
			return values
		}
	}
	return append(values, value)
}

func hasCommand(commands []WorkspaceCommand, command WorkspaceCommand) bool {
	for _, existing := range commands {
		if existing == command {
			return true
		}
	}
	return false
}
