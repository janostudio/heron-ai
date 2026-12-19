package types

import "context"

// TaskNodeView is one isolated task instance as exposed by the task tree
// endpoint and any reader that needs the derived task graph.
type TaskNodeView struct {
	ID            string   `json:"id"`
	TeamID        string   `json:"team_id"`
	TaskKey       string   `json:"task_key,omitempty"`
	ParentID      string   `json:"parent_id,omitempty"`
	Status        string   `json:"status,omitempty"`
	Awaiting      string   `json:"awaiting,omitempty"`
	Closed        bool     `json:"closed"`
	TaskDepth     int      `json:"task_depth,omitempty"`
	TaskContextID string   `json:"task_context_id,omitempty"`
	Authorization []string `json:"authorization_scopes,omitempty"`
	Children      []string `json:"children,omitempty"`
	DispatchCount int      `json:"dispatch_count,omitempty"`
}

// TaskTreeView is the derived task forest of one FlowSession.
type TaskTreeView struct {
	SessionID string              `json:"session_id"`
	Nodes     []TaskNodeView      `json:"nodes"`
	ByTaskKey map[string][]string `json:"by_task_key,omitempty"`
}

// TaskTreeRuntime is optional on top of FlowRuntime: it exposes the derived
// task tree for a session without requiring every runtime to implement it.
type TaskTreeRuntime interface {
	TaskTree(ctx context.Context, sessionID string) (TaskTreeView, error)
}
