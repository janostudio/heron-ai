package eval

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// FactSource reads the persisted fact sources of one FlowSession.
//
// Phase 1 of the eval capability (see docs/generic-engine/15 §10) needs
// exactly two of them: the merged event timeline that the runtime writes to
// flow.jsonl / team.jsonl / agent.jsonl, and the Flow-scope SharedRecord
// history in evidence.jsonl. Everything eval derives comes from these; eval
// never asks the runtime for in-memory state, so it works equally well on a
// live session and on an archived one.
type FactSource interface {
	// Events returns the FlowSession timeline, ordered by the globally
	// monotonic Seq the storage layer allocated across the three layer files.
	// A session with no persisted events yet yields an empty slice, not an
	// error.
	Events(ctx context.Context, flowSessionID string) ([]storage.SessionEvent, error)
	// Records returns the complete evidence.jsonl history, including
	// superseded and invalidated revisions.
	Records(ctx context.Context, flowSessionID string) ([]types.SharedRecord, error)
}

// FileFactSource is the on-disk FactSource. It delegates to the same storage
// primitives the runtime writes through, so eval reads the exact bytes the
// runtime produced instead of a parallel parser.
type FileFactSource struct {
	writer   *storage.JSONLSessionWriter
	evidence *storage.JSONLEvidenceStore
}

// NewFileFactSource builds a FileFactSource over a FileStore whose base
// directory is the configuration directory containing .agents/data.
//
// The source has no memory budget: a fact source is often built for one call,
// and a transient writer must not attach itself to a process-wide budget. A
// long-lived source that should share the budget is built with
// NewFileFactSourceWithBudget and released when its owner is done.
func NewFileFactSource(store storage.FileStore) *FileFactSource {
	return &FileFactSource{
		writer:   storage.NewJSONLSessionWriter(store),
		evidence: storage.NewJSONLEvidenceStore(store),
	}
}

// NewFileFactSourceWithBudget is the bounded form: its replay writer charges
// the caller's budget and listens for eviction.
func NewFileFactSourceWithBudget(store storage.FileStore, budget *storage.MemoryBudget) *FileFactSource {
	return &FileFactSource{
		writer:   storage.NewJSONLSessionWriterWithBudget(store, budget),
		evidence: storage.NewJSONLEvidenceStore(store),
	}
}

// NewFileFactSourceWithWriter builds a FileFactSource over an existing replay
// writer, so its reads reuse that writer's replay cache and budget charge
// instead of charging a second copy of the same session's timeline. The caller
// keeps ownership of the writer: Release on the returned source releases the
// shared writer too.
func NewFileFactSourceWithWriter(store storage.FileStore, writer *storage.JSONLSessionWriter) *FileFactSource {
	return &FileFactSource{
		writer:   writer,
		evidence: storage.NewJSONLEvidenceStore(store),
	}
}

// Release releases the replay cache's budget charge and listener. Calling it
// on a source without a budget is a no-op.
func (s *FileFactSource) Release() {
	if s == nil || s.writer == nil {
		return
	}
	s.writer.Release()
}

// Writer exposes the replay writer for callers that need to share its budget
// (tests inspect the charges; view passes the shared budget at construction).
func (s *FileFactSource) Writer() *storage.JSONLSessionWriter {
	if s == nil {
		return nil
	}
	return s.writer
}

// Events replays the three per-layer files into one timeline.
func (s *FileFactSource) Events(ctx context.Context, flowSessionID string) ([]storage.SessionEvent, error) {
	replay, err := s.writer.Replay(ctx, flowSessionID)
	if errors.Is(err, storage.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return replay.Events, nil
}

// Records reads evidence.jsonl. A session that never published a Flow-scope
// SharedRecord has no such file; that is an empty history, not an error.
func (s *FileFactSource) Records(ctx context.Context, flowSessionID string) ([]types.SharedRecord, error) {
	records, err := s.evidence.List(ctx, flowSessionID, "")
	if errors.Is(err, storage.ErrNotFound) {
		return nil, nil
	}
	return records, err
}

// EstimateFactsBytes returns a cheap estimate of the decoded size of the
// derived facts a record cache keeps resident. It deliberately skips Events:
// that timeline is owned by the storage replay cache, and charging it here
// would count the same session twice in a shared memory budget. Like
// storage.EstimateEventsBytes it walks the strings instead of marshaling and
// adds a fixed per-value cost for the struct overhead strings do not cover.
func EstimateFactsBytes(facts *SessionFacts) int64 {
	if facts == nil {
		return 0
	}
	total := int64(64) + textBytes(facts.FlowSessionID)
	if graph := facts.Graph; graph != nil {
		for _, id := range graph.order {
			if node := graph.nodes[id]; node != nil {
				total += estimateNodeBytes(node)
			}
		}
	}
	for i := range facts.FlowTurns {
		total += estimateFlowTurnBytes(&facts.FlowTurns[i])
	}
	for i := range facts.Evidence {
		total += estimateRecordBytes(&facts.Evidence[i])
	}
	return total
}

// textBytes sums the string contents of the given fields. It exists so the
// accounting reads as one expression per struct instead of a block of adds.
func textBytes(parts ...string) int64 {
	var total int64
	for _, part := range parts {
		total += int64(len(part))
	}
	return total
}

func estimateNodeBytes(node *Node) int64 {
	total := int64(320) + textBytes(string(node.Kind), node.ID, node.Parent,
		node.FlowSessionID, node.FlowTurnID, node.TeamSessionID, node.TeamTurnID,
		node.TeamID, node.CallID, string(node.CallType), node.AgentID, node.Status,
		string(node.StopReason), string(node.Awaiting))
	for _, child := range node.Children {
		total += int64(len(child)) + 16
	}
	return total
}

func estimateFlowTurnBytes(turn *FlowTurnFact) int64 {
	total := int64(400) + textBytes(turn.FlowTurnID, turn.Input, turn.Origin, turn.CausedBy,
		string(turn.StopReason), string(turn.Awaiting)) + estimateRouteBytes(turn.Next)
	for _, team := range turn.Teams {
		total += int64(len(team)) + 16
	}
	for i := range turn.TeamTurns {
		total += estimateTeamTurnBytes(&turn.TeamTurns[i])
	}
	for i := range turn.Records {
		total += estimateRecordFactBytes(&turn.Records[i])
	}
	return total + estimateWorkspaceBytes(&turn.Workspace)
}

func estimateTeamTurnBytes(turn *TeamTurnFact) int64 {
	total := int64(300) + textBytes(turn.TeamTurnID, turn.TeamID, turn.TeamSessionID,
		string(turn.StopReason), string(turn.Awaiting)) + estimateRouteBytes(turn.Next)
	for i := range turn.Calls {
		total += estimateCallTurnBytes(&turn.Calls[i])
	}
	return total + estimateWorkspaceBytes(&turn.Workspace)
}

func estimateCallTurnBytes(call *CallTurnFact) int64 {
	total := int64(260) + textBytes(call.CallTurnID, call.CallID, string(call.CallType),
		call.AgentID, string(call.Status), call.CheckpointID, call.Error)
	for class := range call.ToolFailureClasses {
		total += int64(len(class)) + 16
	}
	for i := range call.Records {
		total += estimateRecordFactBytes(&call.Records[i])
	}
	return total + estimateWorkspaceBytes(&call.Workspace)
}

func estimateWorkspaceBytes(ws *WorkspaceFact) int64 {
	total := int64(64)
	for _, path := range ws.ReadPaths {
		total += int64(len(path)) + 16
	}
	for _, path := range ws.WrittenPaths {
		total += int64(len(path)) + 16
	}
	for i := range ws.Commands {
		total += int64(32) + textBytes(ws.Commands[i].Kind, ws.Commands[i].Command)
	}
	return total
}

func estimateRouteBytes(route *types.Route) int64 {
	if route == nil {
		return 0
	}
	total := int64(96) + textBytes(string(route.Action), route.CallerTeam, route.Reason,
		route.FromRecord, route.FromField)
	for _, team := range route.Teams {
		total += int64(len(team)) + 16
	}
	for verdict, teams := range route.Routes {
		total += int64(len(verdict)) + 16
		for _, team := range teams {
			total += int64(len(team)) + 16
		}
	}
	for _, team := range route.Default {
		total += int64(len(team)) + 16
	}
	return total
}

func estimateProducerBytes(producer *types.ProducerRef) int64 {
	return textBytes(producer.FlowSessionID, producer.FlowTurnID, producer.TeamID,
		producer.TeamTurnID, producer.CallID, producer.CallTurnID,
		producer.TeamSessionID, producer.TaskContextID)
}

func estimateRecordFactBytes(fact *RecordFact) int64 {
	return int64(140) + textBytes(fact.RecordID, fact.Kind, fact.Name,
		string(fact.Scope), string(fact.Status)) + estimateProducerBytes(&fact.Producer)
}

func estimateRecordBytes(record *types.SharedRecord) int64 {
	total := int64(200) + textBytes(record.RecordID, record.Kind, record.Name,
		string(record.Scope), record.Summary, string(record.Status)) +
		estimateProducerBytes(&record.Producer) + estimateDataBytes(record.Data)
	for i := range record.Basis {
		basis := &record.Basis[i]
		total += int64(64) + textBytes(basis.Kind, basis.Path, basis.Revision,
			basis.Excerpt, basis.SourceTurnID, basis.SourceToolCallID) + int64(len(basis.Lines))*8
	}
	return total
}

func estimateDataBytes(value map[string]any) int64 {
	var total int64
	for key, item := range value {
		total += int64(len(key)) + estimateAnyBytes(item)
	}
	return total
}

func estimateAnyBytes(value any) int64 {
	switch typed := value.(type) {
	case nil:
		return 0
	case string:
		return int64(len(typed))
	case []byte:
		return int64(len(typed))
	case map[string]any:
		return estimateDataBytes(typed)
	case []any:
		var total int64
		for _, item := range typed {
			total += estimateAnyBytes(item)
		}
		return total
	default:
		return 16
	}
}

// Observer derives eval observations from a FlowSession's fact sources.
type Observer struct {
	source FactSource
}

// NewObserver builds an Observer over a FactSource.
func NewObserver(source FactSource) *Observer {
	return &Observer{source: source}
}

// Observe loads one FlowSession and derives both the correlation graph and
// the per-turn observations from it.
func (o *Observer) Observe(ctx context.Context, flowSessionID string) (*SessionFacts, error) {
	if strings.TrimSpace(flowSessionID) == "" {
		return nil, errors.New("flow session id is required")
	}

	events, err := o.source.Events(ctx, flowSessionID)
	if err != nil {
		return nil, fmt.Errorf("read session events: %w", err)
	}
	records, err := o.source.Records(ctx, flowSessionID)
	if err != nil {
		return nil, fmt.Errorf("read evidence: %w", err)
	}
	return factsFrom(flowSessionID, events, records), nil
}

// ObserveEvents derives the same facts from a timeline the caller already holds.
// The event log is read incrementally by the storage layer, so a caller that
// re-reads it on every request would pay for the merge twice; this is how it
// hands the timeline over instead.
func (o *Observer) ObserveEvents(ctx context.Context, flowSessionID string, events []storage.SessionEvent) (*SessionFacts, error) {
	if strings.TrimSpace(flowSessionID) == "" {
		return nil, errors.New("flow session id is required")
	}
	records, err := o.source.Records(ctx, flowSessionID)
	if err != nil {
		return nil, fmt.Errorf("read evidence: %w", err)
	}
	return factsFrom(flowSessionID, events, records), nil
}

// factsFrom builds the derived view of one session. Everything here is a
// function of the events and the evidence, which is what lets callers cache the
// result against the session's last sequence number.
func factsFrom(flowSessionID string, events []storage.SessionEvent, records []types.SharedRecord) *SessionFacts {
	graph := NewGraph(events)
	facts := &SessionFacts{
		FlowSessionID: flowSessionID,
		Events:        events,
		Graph:         graph,
		Evidence:      records,
	}
	facts.FlowTurns = deriveFlowTurns(graph, events)
	return facts
}
