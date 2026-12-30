package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/heron-ai/heron-engine/internal/knowledge"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// KnowledgeToolName is the model-facing name of the knowledge base tool.
const KnowledgeToolName = "Knowledge"

// KnowledgeTool exposes the workspace knowledge base to the model: incremental
// distillation, expiry archiving, metadata listing/search and curation plans.
type KnowledgeTool struct {
	digest *knowledge.DigestService
}

// NewKnowledgeTool builds the tool over the shared digest service.
func NewKnowledgeTool(digest *knowledge.DigestService) *KnowledgeTool {
	return &KnowledgeTool{digest: digest}
}

func (t *KnowledgeTool) Name() string { return KnowledgeToolName }

func (t *KnowledgeTool) Description() string {
	return "Read, distill and curate the workspace knowledge wiki. " +
		"action=learn distills events added since the last checkpoint for one session (session_id) or every session " +
		"into structured Markdown pages under .agents/knowledge/<topic>/, overwriting an existing page when a matching one exists. " +
		"learn stops at a per-call time budget and returns remaining_sessions; call learn again to continue. " +
		"action=gc archives active pages whose expires_at has passed. " +
		"action=list returns page metadata filtered by scope, kind, topic, tag, status and a result limit. " +
		"action=find ranks question clusters (topics) for a free-text query by how many of the query's terms each cluster covers, " +
		"returning the best few clusters with their top entries. " +
		"action=read returns one page (id or topic/id) with transclusions ![[...]] expanded plus its links and backlinks; " +
		"pass a bare topic slug as id to read that topic's cluster page (question, phrasings, covered sub-questions, entries). " +
		"action=links returns a page's outbound links and backlinks. action=graph returns the link graph induced by the filters. " +
		"action=tags lists tags with counts. action=reindex rebuilds the derived search/link index from files. " +
		"action=curate asks the summary model to review page metadata and propose archive/merge operations; it only " +
		"plans unless apply=true. Returns a JSON report."
}

func (t *KnowledgeTool) NeedsApproval() bool { return false }

func (t *KnowledgeTool) Execution() types.ToolExecutionSpec {
	return types.ToolExecutionSpec{Class: types.ToolSerial}
}

func (t *KnowledgeTool) Parameters() map[string]any {
	return map[string]any{
		"action": map[string]any{
			"type": "string",
			"enum": []string{"learn", "gc", "list", "find", "read", "links", "graph", "tags", "reindex", "curate"},
			"description": "learn = distill new events into knowledge entries; gc = archive entries whose expires_at " +
				"has passed; list = return entry metadata; find = rank question clusters for a query; curate = propose archive/merge operations.",
		},
		"session_id": map[string]any{
			"type":        "string",
			"description": "Optional for learn: one session id to distill. Omit to distill every session in this workspace.",
		},
		"model": map[string]any{
			"type":        "string",
			"description": "Optional summary/curation model name. Omit to use the configured summary model or the default model.",
		},
		"scope": map[string]any{
			"type":        "string",
			"enum":        []string{"flow", "team", "agent"},
			"description": "Optional scope filter for list, find and curate.",
		},
		"kind": map[string]any{
			"type":        "string",
			"enum":        knowledge.KnowledgeKinds,
			"description": "Optional kind filter for list, find and curate.",
		},
		"topic": map[string]any{
			"type":        "string",
			"description": "Optional topic slug filter for list, find, graph and curate.",
		},
		"tag": map[string]any{
			"type":        "string",
			"description": "Optional tag slug filter for list, find, graph and curate.",
		},
		"id": map[string]any{
			"type":        "string",
			"description": "Page id or topic/id, or a bare topic slug to read that topic's cluster page. Required for read and links.",
		},
		"query": map[string]any{
			"type":        "string",
			"description": "Required for find: free-text question, matched against entry content and cluster phrasings. Optional for list.",
		},
		"status": map[string]any{
			"type":        "string",
			"enum":        []string{"active", "archived", "all"},
			"description": "Optional status filter for list; default active.",
		},
		"limit": map[string]any{
			"type":        "integer",
			"description": "For list: maximum entries (default 50, maximum 200). For find: maximum clusters (default 5, maximum 20).",
		},
		"apply": map[string]any{
			"type":        "boolean",
			"description": "For curate: apply the validated operations. Default false returns the plan only.",
		},
	}
}

func (t *KnowledgeTool) Execute(ctx context.Context, params map[string]any) (*types.ToolResult, error) {
	if t == nil || t.digest == nil {
		return &types.ToolResult{Success: false, Error: "knowledge tool is not configured"}, nil
	}
	action := strings.TrimSpace(stringParam(params, "action"))
	switch action {
	case "learn":
		result, err := t.digest.Learn(ctx, knowledge.LearnRequest{
			SessionID: strings.TrimSpace(stringParam(params, "session_id")),
			Model:     strings.TrimSpace(stringParam(params, "model")),
		})
		if err != nil {
			return &types.ToolResult{Success: false, Error: err.Error()}, nil
		}
		return jsonToolResult(result)
	case "gc":
		result, err := t.digest.GC(ctx)
		if err != nil {
			return &types.ToolResult{Success: false, Error: err.Error()}, nil
		}
		return jsonToolResult(result)
	case "list":
		result, err := t.digest.List(ctx, knowledge.ListRequest{
			Scope:  strings.TrimSpace(stringParam(params, "scope")),
			Kind:   strings.TrimSpace(stringParam(params, "kind")),
			Topic:  strings.TrimSpace(stringParam(params, "topic")),
			Tag:    strings.TrimSpace(stringParam(params, "tag")),
			Query:  strings.TrimSpace(stringParam(params, "query")),
			Status: strings.TrimSpace(stringParam(params, "status")),
			Limit:  knowledgeIntParam(params, "limit"),
		})
		if err != nil {
			return &types.ToolResult{Success: false, Error: err.Error()}, nil
		}
		return jsonToolResult(result)
	case "find":
		query := strings.TrimSpace(stringParam(params, "query"))
		if query == "" {
			return &types.ToolResult{Success: false, Error: "find requires a non-empty query"}, nil
		}
		result, err := t.digest.Find(ctx, knowledge.ListRequest{
			Scope:  strings.TrimSpace(stringParam(params, "scope")),
			Kind:   strings.TrimSpace(stringParam(params, "kind")),
			Topic:  strings.TrimSpace(stringParam(params, "topic")),
			Tag:    strings.TrimSpace(stringParam(params, "tag")),
			Query:  query,
			Status: strings.TrimSpace(stringParam(params, "status")),
			Limit:  knowledgeIntParam(params, "limit"),
		})
		if err != nil {
			return &types.ToolResult{Success: false, Error: err.Error()}, nil
		}
		return jsonToolResult(result)
	case "curate":
		result, err := t.digest.Curate(ctx, knowledge.CurateRequest{
			Scope: strings.TrimSpace(stringParam(params, "scope")),
			Kind:  strings.TrimSpace(stringParam(params, "kind")),
			Topic: strings.TrimSpace(stringParam(params, "topic")),
			Tag:   strings.TrimSpace(stringParam(params, "tag")),
			Model: strings.TrimSpace(stringParam(params, "model")),
			Apply: knowledgeBoolParam(params, "apply"),
		})
		if err != nil {
			return &types.ToolResult{Success: false, Error: err.Error()}, nil
		}
		return jsonToolResult(result)
	case "read":
		id := strings.TrimSpace(stringParam(params, "id"))
		if id == "" {
			return &types.ToolResult{Success: false, Error: "read requires a non-empty id"}, nil
		}
		result, err := t.digest.ReadPage(ctx, id)
		if err != nil {
			return toolErrorFromDigest(err), nil
		}
		return jsonToolResult(result)
	case "links":
		id := strings.TrimSpace(stringParam(params, "id"))
		if id == "" {
			return &types.ToolResult{Success: false, Error: "links requires a non-empty id"}, nil
		}
		result, err := t.digest.Links(ctx, id)
		if err != nil {
			return toolErrorFromDigest(err), nil
		}
		return jsonToolResult(result)
	case "graph":
		result, err := t.digest.Graph(ctx, knowledge.GraphRequest{
			Scope: strings.TrimSpace(stringParam(params, "scope")),
			Kind:  strings.TrimSpace(stringParam(params, "kind")),
			Topic: strings.TrimSpace(stringParam(params, "topic")),
			Tag:   strings.TrimSpace(stringParam(params, "tag")),
			Limit: knowledgeIntParam(params, "limit"),
		})
		if err != nil {
			return toolErrorFromDigest(err), nil
		}
		return jsonToolResult(result)
	case "tags":
		result, err := t.digest.Tags(ctx)
		if err != nil {
			return toolErrorFromDigest(err), nil
		}
		return jsonToolResult(result)
	case "reindex":
		result, err := t.digest.Reindex(ctx)
		if err != nil {
			return toolErrorFromDigest(err), nil
		}
		return jsonToolResult(result)
	default:
		return &types.ToolResult{
			Success: false,
			Error:   fmt.Sprintf("unknown action %q; use learn, gc, list, find, read, links, graph, tags, reindex or curate", action),
		}, nil
	}
}

func jsonToolResult(value any) (*types.ToolResult, error) {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return &types.ToolResult{Success: false, Error: err.Error()}, nil
	}
	return &types.ToolResult{Success: true, Content: string(data)}, nil
}

func knowledgeIntParam(params map[string]any, name string) int {
	value, ok := params[name]
	if !ok {
		return 0
	}
	switch typed := value.(type) {
	case float64:
		return int(typed)
	case int:
		return typed
	case int64:
		return int(typed)
	default:
		return 0
	}
}

func knowledgeBoolParam(params map[string]any, name string) bool {
	value, ok := params[name]
	if !ok {
		return false
	}
	flag, _ := value.(bool)
	return flag
}

func toolErrorFromDigest(err error) *types.ToolResult {
	if errors.Is(err, knowledge.ErrPageNotFound) {
		return &types.ToolResult{Success: false, Error: "knowledge page not found"}
	}
	return &types.ToolResult{Success: false, Error: err.Error()}
}
