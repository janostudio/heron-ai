package types

import "context"

// FlowTopology is the configuration graph of one Flow together with the
// execution state of one session.
//
// It answers a question the event stream cannot: which Teams and Calls exist
// before anything has run. A board built only from events can show what has
// already happened; it cannot show the shape of the graph, so Teams that never
// ran are invisible and the reader has to remember the config to notice.
type FlowTopology struct {
	FlowID string         `json:"flow_id"`
	Entry  string         `json:"entry"`
	Teams  []TopologyTeam `json:"teams"`
}

// TopologyTeam is one Flow-local Team binding: what it is made of, and whether
// it is running in the session being asked about.
type TopologyTeam struct {
	// Name is the Flow-local binding name, the same identifier the event
	// stream carries in team_session.team_id.
	Name string `json:"name"`
	// TeamID is the reusable definition under .agents/teams/.
	TeamID    string `json:"team_id"`
	Goal      string `json:"goal,omitempty"`
	Entry     bool   `json:"entry"`
	Lifecycle string `json:"lifecycle"`
	// Builtin marks a binding the engine added for a definition it ships, so a
	// graph view can separate it from what this workspace declared.
	Builtin bool `json:"builtin,omitempty"`
	// Reachable reports whether this binding can be reached from the entry Team
	// by following can_activate and on_proceed. A binding nobody can reach is an
	// entrance a person addresses by name (the built-in meta Team is one): it
	// belongs in the list of names "@" accepts, not in a picture of how work
	// flows.
	Reachable   bool           `json:"reachable"`
	CanActivate []string       `json:"can_activate,omitempty"`
	Calls       []TopologyCall `json:"calls"`

	// Status is running, idle, or never:
	//   running — at least one instance is executing a turn right now
	//   idle    — it has run in this session and none is executing
	//   never   — it has not run in this session
	Status string `json:"status"`
	// CallStatus maps a Call name to running or idle for Calls that have run.
	// A Call absent from the map has never run in this session.
	CallStatus map[string]string `json:"call_status,omitempty"`

	// Instances is how many Team instances this session has created for the
	// binding (1 for a shared Team, N for isolated); RunningInstances is how
	// many of them are executing right now. An isolated Team can run several
	// tasks at once, and a board that shows only "running" would hide that.
	Instances        int `json:"instances,omitempty"`
	RunningInstances int `json:"running_instances,omitempty"`

	// InstanceList names each instance behind the counts, so a client can offer
	// one to continue instead of only saying how many there are. Instances stays
	// a count because an older board reads it as one.
	InstanceList []TopologyInstance `json:"instance_list,omitempty"`
}

// TopologyInstance is one Team instance of a session, identified by the task_key
// a message has to name to continue it.
type TopologyInstance struct {
	TaskKey       string        `json:"task_key,omitempty"`
	Instance      string        `json:"instance"`
	Status        SessionStatus `json:"status"`
	DispatchedBy  string        `json:"dispatched_by,omitempty"`
	DispatchCount int           `json:"dispatch_count,omitempty"`
	// IsMine reports whether the person in this session dispatched it.
	IsMine bool `json:"is_mine,omitempty"`
	// Continuable reports whether a message naming this task_key is accepted
	// here. It is the engine's own rule rather than a second reading of the
	// fields above: the flow may allow continuing a task a Team dispatched.
	Continuable bool `json:"continuable"`
}

// TopologyCall is one execution item of a Team.
type TopologyCall struct {
	Name string `json:"name"`
	// Type is agent, command, or webhook.
	Type string `json:"type"`
	// Agent is the agent definition a type=agent Call runs ("" otherwise).
	Agent string `json:"agent,omitempty"`
	// DependsOn names the Calls that must finish before this one starts. It is
	// the team's internal wiring: the board can draw who hands work to whom
	// instead of listing members in alphabetical order.
	DependsOn []string `json:"depends_on,omitempty"`
	// Responsibility is the one-line description the Team declares for this Call.
	Responsibility string `json:"responsibility,omitempty"`
}

// TopologyRuntime is an optional runtime extension. A transport that wants the
// configuration graph asks for it; a runtime that does not implement it can
// still serve every other endpoint.
type TopologyRuntime interface {
	// Topology returns the Flow graph and, when sessionID is non-empty, the
	// execution state of that session.
	Topology(ctx context.Context, sessionID string) (FlowTopology, error)
}
