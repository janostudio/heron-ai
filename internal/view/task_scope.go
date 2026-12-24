package view

import (
	"encoding/json"
	"errors"
	"net/url"
	"strings"

	"github.com/heron-ai/heron-engine/internal/eval"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// taskKeyFromQuery reads the optional task_key filter the task-scoped
// endpoints accept. An empty value means "the whole session", the answer those
// endpoints gave before tasks existed.
func taskKeyFromQuery(query url.Values) (string, error) {
	raw := strings.TrimSpace(query.Get("task_key"))
	if raw == "" {
		return "", nil
	}
	if len(raw) > 200 || strings.ContainsAny(raw, "\x00\r\n") {
		return "", errors.New("task_key is not a valid task key")
	}
	return raw, nil
}

// filterNodesForTask keeps the tree nodes the task's thread owns: the Flow
// session root, the question turns that started the task, the turns its
// instances ran, the instances themselves and the calls/agents inside them.
// Everything the shared entry or another task did is left out, the same line
// the record filter draws.
func filterNodesForTask(nodes []nodeView, thread *taskThread) []nodeView {
	keep := make(map[string]bool, len(nodes))
	for _, node := range nodes {
		switch eval.NodeKind(node.Kind) {
		case eval.NodeFlowSession:
			keep[node.ID] = true
		case eval.NodeFlowTurn:
			keep[node.ID] = thread.roots[node.ID] || thread.flowTurns[node.ID]
		case eval.NodeTeamSession:
			keep[node.ID] = thread.instanceSet[node.ID]
		case eval.NodeTeamTurn, eval.NodeCallTurn, eval.NodeAgentSession:
			keep[node.ID] = thread.instanceSet[node.TeamSessionID] || thread.flowTurns[node.FlowTurnID]
		}
	}
	kept := make([]nodeView, 0, len(nodes))
	for _, node := range nodes {
		if !keep[node.ID] {
			continue
		}
		// Children name nodes of the same tree: one that was filtered out must
		// not stay listed under a kept parent.
		if len(node.Children) > 0 {
			children := make([]string, 0, len(node.Children))
			for _, id := range node.Children {
				if keep[id] {
					children = append(children, id)
				}
			}
			node.Children = children
		}
		kept = append(kept, node)
	}
	return kept
}

// taskTopology narrows the session's Flow graph to one task: the Teams the
// task's instances belong to, only the task's instances, and the Call state
// those instances reported. A task page shows the part of the Flow that did
// this work, not every Team the workspace declares.
func taskTopology(facts *eval.SessionFacts, thread *taskThread, topology types.FlowTopology) types.FlowTopology {
	teams := make(map[string]bool, len(thread.teams))
	for _, name := range thread.teams {
		teams[name] = true
	}
	scoped := topology
	scoped.Teams = make([]types.TopologyTeam, 0, len(thread.teams))
	for _, team := range topology.Teams {
		if !teams[team.Name] {
			continue
		}
		scoped.Teams = append(scoped.Teams, scopeTopologyTeam(facts, thread, team))
	}
	return scoped
}

// scopeTopologyTeam keeps one Team of a task: its call wiring stays whole, its
// instances are only the task's own, and status/counts are folded from those
// instances instead of from every instance the Team has in the session.
func scopeTopologyTeam(facts *eval.SessionFacts, thread *taskThread, team types.TopologyTeam) types.TopologyTeam {
	if len(team.InstanceList) > 0 {
		kept := make([]types.TopologyInstance, 0, len(team.InstanceList))
		running := 0
		for _, instance := range team.InstanceList {
			if !thread.instanceSet[instance.Instance] {
				continue
			}
			kept = append(kept, instance)
			if instance.Status == types.SessionRunning {
				running++
			}
		}
		team.InstanceList = kept
		team.Instances = len(kept)
		team.RunningInstances = running
		switch {
		case running > 0:
			team.Status = "running"
		case len(kept) > 0:
			team.Status = "idle"
		default:
			team.Status = "never"
		}
	}
	team.CallStatus = taskCallStatus(facts, thread)
	return team
}

// taskCallStatus rebuilds the per-Call status of a task from the agent session
// events its instances wrote. The session's own Call state folds every
// instance of the Team, which says more than this task ran.
func taskCallStatus(facts *eval.SessionFacts, thread *taskThread) map[string]string {
	latest := make(map[string]types.AgentSession)
	order := make([]string, 0, 4)
	for _, event := range facts.Events {
		switch event.Type {
		case types.EventAgentSessionCreated, types.EventAgentSessionUpdated:
			session, ok := decodeAgentSessionEvent(event.Payload)
			if !ok || session.ID == "" || !thread.instanceSet[session.TeamSessionID] {
				continue
			}
			if _, seen := latest[session.ID]; !seen {
				order = append(order, session.ID)
			}
			latest[session.ID] = session
		}
	}
	status := make(map[string]string)
	for _, id := range order {
		session := latest[id]
		if session.CallID == "" {
			continue
		}
		value := "idle"
		if session.Status == types.SessionRunning {
			value = "running"
		}
		if status[session.CallID] != "running" {
			status[session.CallID] = value
		}
	}
	if len(status) == 0 {
		return nil
	}
	return status
}

// decodeAgentSessionEvent reads the AgentSession an event payload carries. The
// record can arrive as the typed struct (in memory) or as a generic map (after
// a JSONL round-trip), so the map form is re-marshalled into the struct.
func decodeAgentSessionEvent(payload map[string]any) (types.AgentSession, bool) {
	var session types.AgentSession
	raw, ok := payload["agent_session"]
	if !ok || raw == nil {
		return session, false
	}
	if typed, ok := raw.(types.AgentSession); ok {
		return typed, typed.ID != "" || typed.TeamSessionID != ""
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return session, false
	}
	if err := json.Unmarshal(encoded, &session); err != nil {
		return session, false
	}
	return session, session.ID != "" || session.TeamSessionID != ""
}
