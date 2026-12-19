package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/heron-ai/heron-engine/internal/knowledge"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// KnowledgeToolName is the model-facing name of the knowledge digest tool.
const KnowledgeToolName = "Knowledge"

// KnowledgeTool exposes incremental knowledge distillation and expiry
// archiving to the model, so a session can turn what it learned into durable
// workspace knowledge without shelling out to the CLI.
type KnowledgeTool struct {
	digest *knowledge.DigestService
}

// NewKnowledgeTool builds the tool over the shared digest service.
func NewKnowledgeTool(digest *knowledge.DigestService) *KnowledgeTool {
	return &KnowledgeTool{digest: digest}
}

func (t *KnowledgeTool) Name() string { return KnowledgeToolName }

func (t *KnowledgeTool) Description() string {
	return "Distill durable knowledge from recorded session events into the workspace knowledge store, " +
		"or archive expired entries. action=learn reads one session (session_id) or every session when " +
		"session_id is omitted: it processes events added since the last checkpoint, asks the summary model " +
		"for structured entries, skips duplicates of active entries and writes Markdown files under " +
		".agents/knowledge. action=gc archives entries whose expires_at has passed. Returns a JSON report " +
		"listing each session's status, saved entries, duplicates and warnings."
}

func (t *KnowledgeTool) NeedsApproval() bool { return false }

func (t *KnowledgeTool) Execution() types.ToolExecutionSpec {
	return types.ToolExecutionSpec{Class: types.ToolSerial}
}

func (t *KnowledgeTool) Parameters() map[string]any {
	return map[string]any{
		"action": map[string]any{
			"type":        "string",
			"enum":        []string{"learn", "gc"},
			"description": "learn = distill new events into knowledge entries; gc = archive entries whose expires_at has passed.",
		},
		"session_id": map[string]any{
			"type":        "string",
			"description": "Optional for learn: one session id to distill. Omit to distill every session in this workspace.",
		},
		"model": map[string]any{
			"type":        "string",
			"description": "Optional for learn: summary model name. Omit to use the configured summary model or the default model.",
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
		data, marshalErr := json.MarshalIndent(result, "", "  ")
		if marshalErr != nil {
			return &types.ToolResult{Success: false, Error: marshalErr.Error()}, nil
		}
		return &types.ToolResult{Success: true, Content: string(data)}, nil
	case "gc":
		result, err := t.digest.GC(ctx)
		if err != nil {
			return &types.ToolResult{Success: false, Error: err.Error()}, nil
		}
		data, marshalErr := json.MarshalIndent(result, "", "  ")
		if marshalErr != nil {
			return &types.ToolResult{Success: false, Error: marshalErr.Error()}, nil
		}
		return &types.ToolResult{Success: true, Content: string(data)}, nil
	default:
		return &types.ToolResult{
			Success: false,
			Error:   fmt.Sprintf("unknown action %q; use learn or gc", action),
		}, nil
	}
}
