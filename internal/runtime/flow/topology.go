package flow

import (
	"context"
	"errors"
	"sort"
	"strings"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// Topology reports the Flow's configuration graph, plus the execution state of
// one session when sessionID is non-empty.
//
// The graph comes from the definitions in force right now, not from the event
// stream: a Team that has never run still belongs on the board. Execution state
// is folded from the same session events the scheduler reads, so a restarted
// process answers the same way it did before the restart.
func (r *Runtime) Topology(ctx context.Context, sessionID string) (types.FlowTopology, error) {
	if r.definitions == nil {
		return types.FlowTopology{}, errors.New("definitions are nil")
	}
	defs := r.definitions.Snapshot()
	if defs == nil {
		return types.FlowTopology{}, errors.New("definitions are not loaded")
	}

	teamInstances := map[string][]types.TeamSession{}
	agentSessions := map[string]types.AgentSession{}
	if sessionID != "" {
		var err error
		teamInstances, err = r.loadTeamInstances(ctx, sessionID)
		if err != nil {
			return types.FlowTopology{}, err
		}
		agentSessions, err = r.loadAgentSessions(ctx, sessionID)
		if err != nil {
			return types.FlowTopology{}, err
		}
	}

	topology := types.FlowTopology{
		FlowID: defs.Flow.ID,
		Entry:  defs.Flow.EntryTeamID,
	}

	reachable := reachableBindings(defs.Flow)

	names := make([]string, 0, len(defs.Flow.Teams))
	for name := range defs.Flow.Teams {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		binding := defs.Flow.Teams[name]
		definition := defs.Teams[binding.TeamID]

		team := types.TopologyTeam{
			Name:        name,
			TeamID:      binding.TeamID,
			Reachable:   reachable[name],
			Goal:        definition.Goal,
			Entry:       name == defs.Flow.EntryTeamID,
			Lifecycle:   string(binding.EffectiveLifecycle()),
			Builtin:     binding.Builtin,
			CanActivate: binding.CanActivate,
			Calls:       topologyCalls(definition),
			Status:      topologyStatusNever,
			CallStatus:  map[string]string{},
		}

		// isolated Teams can have several instances at once: the Team is running
		// when any of them is, and a Call is running when any instance runs it.
		instances := teamInstances[name]
		if len(instances) > 0 {
			team.Instances = len(instances)
			team.Status = topologyStatusIdle
		}
		for _, instance := range instances {
			if instance.Status != types.SessionRunning {
				continue
			}
			team.RunningInstances++
			team.Status = topologyStatusRunning
		}
		if sessionID != "" {
			for _, instance := range instances {
				isMine := dispatchedByID(instance) == sessionID
				team.InstanceList = append(team.InstanceList, types.TopologyInstance{
					TaskKey:       instance.TaskKey,
					Instance:      instance.ID,
					Status:        instance.Status,
					DispatchedBy:  dispatchedByID(instance),
					DispatchCount: instance.DispatchCount,
					IsMine:        isMine,
					// Same condition resolveTaskDispatch applies to a message the
					// person sent: a task_key is what names an instance, and the
					// flow may allow continuing one a Team dispatched.
					Continuable: instance.TaskKey != "" && (isMine || defs.Flow.AllowUserTaskContinue),
				})
			}
		}
		for _, agentSession := range agentSessions {
			if teamBindingOf(agentSession.TeamSessionID) != name || agentSession.CallID == "" {
				continue
			}
			status := topologyStatusOf(agentSession.Status)
			// running wins over idle: with two instances of the same Call, one
			// finished and one executing, the Team is still busy.
			if team.CallStatus[agentSession.CallID] == topologyStatusRunning {
				continue
			}
			team.CallStatus[agentSession.CallID] = status
		}
		if len(team.CallStatus) == 0 {
			team.CallStatus = nil
		}

		topology.Teams = append(topology.Teams, team)
	}

	if sessionID != "" {
		// The event fold only knows a Team_session row up to its last written
		// update; a background round executing in this process is live even
		// before any event refresh. Overlay live Teams so the board reads the
		// same running state as the session itself.
		liveTeams := r.liveTeamsFor(sessionID)
		for index := range topology.Teams {
			if !liveTeams[topology.Teams[index].Name] {
				continue
			}
			topology.Teams[index].Status = topologyStatusRunning
			if topology.Teams[index].RunningInstances == 0 {
				topology.Teams[index].RunningInstances = 1
			}
		}
	}
	return topology, nil
}

const (
	topologyStatusRunning = "running"
	topologyStatusIdle    = "idle"
	topologyStatusNever   = "never"
)

// topologyStatusOf maps a session status onto the three states the board shows.
// Anything that is not currently running reads as idle: a failed or cancelled
// turn is over, and calling it "running" would keep the board lying.
func topologyStatusOf(status types.SessionStatus) string {
	if status == types.SessionRunning {
		return topologyStatusRunning
	}
	return topologyStatusIdle
}

// dispatchedByID reads the TeamSessionID of the instance that dispatched this
// one, empty when it was reached without a dispatcher (the entry Team, say).
func dispatchedByID(instance types.TeamSession) string {
	if instance.DispatchedBy == nil {
		return ""
	}
	return instance.DispatchedBy.TeamSessionID
}

// teamBindingOf reads the Flow-local Team name out of a TeamSessionID, which
// reads "<flow session>:<team name>".
func teamBindingOf(teamSessionID string) string {
	if index := strings.LastIndex(teamSessionID, ":"); index >= 0 {
		return teamSessionID[index+1:]
	}
	return teamSessionID
}

func topologyCalls(team types.Team) []types.TopologyCall {
	names := make([]string, 0, len(team.Calls))
	for name := range team.Calls {
		names = append(names, name)
	}
	sort.Strings(names)

	calls := make([]types.TopologyCall, 0, len(names))
	for _, name := range names {
		call := team.Calls[name]
		calls = append(calls, types.TopologyCall{
			Name:           name,
			Type:           string(call.Type),
			Agent:          call.AgentID,
			DependsOn:      call.DependsOn,
			Responsibility: call.Responsibility,
		})
	}
	return calls
}

// reachableBindings walks the Flow from its entry Team along both kinds of edge
// — can_activate and on_proceed — and returns the bindings a person can reach by
// letting the Flow run.
//
// A binding outside that set is an entrance, not a step: it is startable only by
// naming it. Keeping the answer here rather than in each surface means the graph,
// the team list and any future reader agree on which nodes belong to the picture.
func reachableBindings(flow types.Flow) map[string]bool {
	reachable := make(map[string]bool, len(flow.Teams))
	entry := flow.EntryTeamID
	if _, ok := flow.Teams[entry]; !ok {
		return reachable
	}
	reachable[entry] = true
	queue := []string{entry}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		binding, ok := flow.Teams[current]
		if !ok {
			continue
		}
		targets := append([]string(nil), binding.CanActivate...)
		if binding.OnProceed != nil {
			targets = append(targets, binding.OnProceed.Targets()...)
		}
		for _, target := range targets {
			if reachable[target] {
				continue
			}
			if _, bound := flow.Teams[target]; !bound {
				continue
			}
			reachable[target] = true
			queue = append(queue, target)
		}
	}
	return reachable
}
