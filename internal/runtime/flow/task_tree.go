package flow

import (
	"context"
	"sort"
	"strings"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// TaskNode is one isolated task instance as the runtime derives it from the
// event stream. It is a view, not a second store: the TeamSession events and
// the TeamTurn ended events already hold every field, and deriving them keeps
// the tree consistent with replay after a restart.
type TaskNode struct {
	ID            string
	TeamID        string
	TaskKey       string
	ParentID      string
	Status        types.SessionStatus
	Awaiting      types.TurnAwaiting
	Closed        bool
	TaskDepth     int
	TaskContextID string
	Authorization *types.AuthorizationGrant
	Children      []string
	DispatchCount int
	// DispatchedBy is the instance that owns the task. Continuations are
	// resolved only among the tasks this caller dispatched.
	DispatchedBy string
	// Goal and Conclusion are the first dispatch text and the latest written
	// answer of the instance, kept so a continuation list can identify a task
	// without replaying the whole transcript.
	Goal       string
	Conclusion string
	// EventSeq is the last event sequence that touched this instance. Routing
	// uses it to pick the most recently active owner when one task_key has
	// instances in several Teams.
	EventSeq int64
}

// TaskTree is the derived task forest of one FlowSession: every isolated task
// instance is a node, parent/child edges come from DispatchedBy, and ByTaskKey
// is the owner index routing and continuation lookups use.
type TaskTree struct {
	Nodes     map[string]*TaskNode
	ByTaskKey map[string][]*TaskNode
}

// loadTaskTree derives the session's isolated tasks from replay. A task awaiting
// the user is the candidate an unaddressed follow-up would go to; the node keeps
// the latest turn's awaiting value so a task that already finished does not stay
// a candidate forever.
func (r *Runtime) loadTaskTree(ctx context.Context, sessionID string) (*TaskTree, error) {
	events, err := r.replayFlowEvents(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	sessions := make(map[string]types.TeamSession)
	order := make([]string, 0)
	awaiting := make(map[string]types.TurnAwaiting)
	goals := make(map[string]string)
	conclusions := make(map[string]string)
	activity := make(map[string]int64)
	for _, event := range events {
		switch event.Type {
		case types.EventTeamSessionCreated, types.EventTeamSessionUpdated:
			session, ok := decodeTeamSession(event.Payload)
			if !ok || session.ID == "" {
				continue
			}
			if _, seen := sessions[session.ID]; !seen {
				order = append(order, session.ID)
			}
			sessions[session.ID] = session
			if event.Seq > activity[session.ID] {
				activity[session.ID] = event.Seq
			}
		case types.EventTeamTurnStarted:
			if event.TeamSessionID == "" {
				continue
			}
			if strings.TrimSpace(goals[event.TeamSessionID]) == "" {
				if input := strings.TrimSpace(payloadString(event.Payload, "input")); input != "" {
					goals[event.TeamSessionID] = input
				}
			}
		case types.EventTeamTurnEnded:
			if event.TeamSessionID == "" {
				continue
			}
			awaiting[event.TeamSessionID] = types.TurnAwaiting(payloadString(event.Payload, "awaiting"))
			if result, ok := decodeTeamResult(event.Payload); ok {
				if reply := strings.TrimSpace(result.Reply); reply != "" {
					conclusions[event.TeamSessionID] = reply
				}
			}
			if event.Seq > activity[event.TeamSessionID] {
				activity[event.TeamSessionID] = event.Seq
			}
		}
	}

	tree := &TaskTree{
		Nodes:     make(map[string]*TaskNode, len(sessions)),
		ByTaskKey: make(map[string][]*TaskNode),
	}
	for _, id := range order {
		session := sessions[id]
		if !session.IsIsolated() || session.TaskKey == "" {
			continue
		}
		parent := ""
		if session.DispatchedBy != nil && session.DispatchedBy.TeamSessionID != "" &&
			session.DispatchedBy.TeamSessionID != sessionID {
			parent = session.DispatchedBy.TeamSessionID
		}
		dispatchedBy := ""
		if session.DispatchedBy != nil {
			dispatchedBy = session.DispatchedBy.TeamSessionID
		}
		node := &TaskNode{
			ID:            session.ID,
			TeamID:        session.TeamID,
			TaskKey:       session.TaskKey,
			ParentID:      parent,
			Status:        session.Status,
			Awaiting:      awaiting[session.ID],
			Closed:        session.ClosedAt != nil || session.Status == types.SessionClosed,
			TaskDepth:     session.TaskDepth,
			TaskContextID: session.TaskContextID,
			Authorization: session.Authorization,
			DispatchCount: session.DispatchCount,
			DispatchedBy:  dispatchedBy,
			Goal:          goals[session.ID],
			Conclusion:    conclusions[session.ID],
			EventSeq:      activity[session.ID],
		}
		tree.Nodes[node.ID] = node
		tree.ByTaskKey[node.TaskKey] = append(tree.ByTaskKey[node.TaskKey], node)
	}
	for _, node := range tree.Nodes {
		if parent, ok := tree.Nodes[node.ParentID]; ok {
			parent.Children = append(parent.Children, node.ID)
		}
	}
	for _, node := range tree.Nodes {
		sort.Strings(node.Children)
	}
	return tree, nil
}

// uniqueWaitingTask returns the single open task whose latest turn stopped
// waiting for the user's input (awaiting=user). A normally finished task is not
// waiting and is never a candidate here: follow-ups to it go through the entry
// Team. Two such tasks are ambiguous and return nil: an unaddressed message must
// not pick one at random.
func (t *TaskTree) uniqueWaitingTask(defs *types.Definitions) *TaskNode {
	if t == nil {
		return nil
	}
	var found *TaskNode
	for _, node := range t.Nodes {
		if node.Closed || node.Awaiting != types.AwaitingUser {
			continue
		}
		if defs != nil {
			binding, ok := defs.Flow.Teams[node.TeamID]
			if !ok || !binding.EffectiveLifecycle().IsIsolated() {
				continue
			}
		}
		if found != nil && (found.TeamID != node.TeamID || found.TaskKey != node.TaskKey) {
			return nil
		}
		if found == nil {
			found = node
		}
	}
	return found
}

// TaskTree exposes the derived task forest for a session. It is a read-only
// view: nothing here starts or changes a task.
func (r *Runtime) TaskTree(ctx context.Context, sessionID string) (types.TaskTreeView, error) {
	tree, err := r.loadTaskTree(ctx, sessionID)
	if err != nil {
		return types.TaskTreeView{}, err
	}
	view := types.TaskTreeView{
		SessionID: sessionID,
		Nodes:     make([]types.TaskNodeView, 0, len(tree.Nodes)),
		ByTaskKey: make(map[string][]string),
	}
	ids := make([]string, 0, len(tree.Nodes))
	for id := range tree.Nodes {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		node := tree.Nodes[id]
		item := types.TaskNodeView{
			ID:            node.ID,
			TeamID:        node.TeamID,
			TaskKey:       node.TaskKey,
			ParentID:      node.ParentID,
			Status:        string(node.Status),
			Awaiting:      string(node.Awaiting),
			Closed:        node.Closed,
			TaskDepth:     node.TaskDepth,
			TaskContextID: node.TaskContextID,
			Children:      append([]string(nil), node.Children...),
			DispatchCount: node.DispatchCount,
		}
		if node.Authorization != nil {
			item.Authorization = append([]string(nil), node.Authorization.Scopes...)
		}
		view.Nodes = append(view.Nodes, item)
		if node.TaskKey != "" {
			view.ByTaskKey[node.TaskKey] = append(view.ByTaskKey[node.TaskKey], node.ID)
		}
	}
	return view, nil
}
