package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// stubMCPTools is the whole MCPToolProvider contract: names in, schemas out.
// It records what it was asked for so a test can assert the loop passes the
// agent's own tools.mcp list through unmodified.
type stubMCPTools struct {
	schemas map[string]types.JSONSchema
	asked   []string
}

func (s *stubMCPTools) ToolSchemas(names []string) []types.JSONSchema {
	s.asked = append([]string(nil), names...)
	out := make([]types.JSONSchema, 0, len(names))
	for _, name := range names {
		if schema, ok := s.schemas[name]; ok {
			out = append(out, schema)
		}
	}
	return out
}

func newStubMCPTools() *stubMCPTools {
	return &stubMCPTools{schemas: map[string]types.JSONSchema{
		"github_search": {
			Name:        "github_search",
			Description: "Search GitHub",
			Type:        "object",
			Properties:  map[string]types.JSONProperty{"q": {Type: "string"}},
			Required:    []string{"q"},
		},
		"github_issue": {
			Name: "github_issue", Type: "object", Description: "Open an issue",
		},
	}}
}

func mcpTestLoop(t *testing.T, provider MCPToolProvider) *TurnLoop {
	t.Helper()
	loop := NewTurnLoop(nil, nil, nil, NewRouteParser(), nil, nil, nil)
	loop.SetMCPTools(provider)
	loop.SetScriptDescription(func([]string) string { return "CATALOG" })
	return loop
}

func TestBuildToolSchemasIncludesMCPTools(t *testing.T) {
	provider := newStubMCPTools()
	loop := mcpTestLoop(t, provider)

	agent := types.AgentConfig{
		Tools: types.ToolConfig{
			Builtin: []string{"Read"},
			MCP:     []string{"github_search", "github_issue"},
		},
	}
	schemas := loop.buildToolSchemas(agent)

	names := make([]string, 0, len(schemas))
	for _, schema := range schemas {
		names = append(names, schema.Name)
	}
	// Default hybrid surface: MCP tools stay out of the top-level schema and are
	// offered inside the REPL catalog instead; REPL is injected automatically.
	assert.Equal(t, []string{"REPL", "Read"}, names)
	// The provider is asked for exactly what the agent declared, so an agent
	// that does not list a server's tools does not get them.
	assert.Equal(t, []string{"github_search", "github_issue"}, provider.asked)
	var replDesc string
	for _, schema := range schemas {
		if schema.Name == "REPL" {
			replDesc = schema.Properties["code"].Description
		}
	}
	assert.Contains(t, replDesc, "tools.github_search")
	assert.Contains(t, replDesc, "tools.github_issue")
}

func TestBuildToolSchemasWithoutMCPProvider(t *testing.T) {
	// The pre-MCP behaviour: a loop with no provider advertises nothing, so
	// every existing test-built loop is unaffected.
	loop := NewTurnLoop(nil, nil, nil, NewRouteParser(), nil, nil, nil)
	agent := types.AgentConfig{Tools: types.ToolConfig{MCP: []string{"github_search"}}}

	assert.Len(t, loop.buildToolSchemas(agent), 0)
}

func TestBuildToolSchemasMCPOnlyForDeclaredTools(t *testing.T) {
	provider := newStubMCPTools()
	loop := mcpTestLoop(t, provider)

	// github_issue exists on the server but the agent did not declare it.
	agent := types.AgentConfig{Tools: types.ToolConfig{MCP: []string{"github_search"}}}
	schemas := loop.buildToolSchemas(agent)

	names := make([]string, 0, len(schemas))
	for _, schema := range schemas {
		names = append(names, schema.Name)
	}
	assert.Equal(t, []string{"REPL"}, names)
	var replDesc string
	for _, schema := range schemas {
		if schema.Name == "REPL" {
			replDesc = schema.Properties["code"].Description
		}
	}
	assert.Contains(t, replDesc, "tools.github_search")
	assert.NotContains(t, replDesc, "github_issue")
}

// A tool the policy layer will refuse must not be advertised, for the same
// reason a withheld builtin is not: seeing it and then being refused teaches
// the model the refusal is unreliable.
func TestBuildToolSchemasHidesWithheldMCPTools(t *testing.T) {
	provider := newStubMCPTools()
	loop := mcpTestLoop(t, provider)

	agent := types.AgentConfig{Tools: types.ToolConfig{MCP: []string{"github_search"}}}
	schemas := loop.buildToolSchemasFiltered(context.Background(), agent,
		map[string]string{"github_search": "private knowledge"})

	// REPL is still advertised, but the withheld MCP tool is absent from its catalog.
	require.Len(t, schemas, 1)
	require.Equal(t, "REPL", schemas[0].Name)
	assert.NotContains(t, schemas[0].Properties["code"].Description, "github_search")
}

func TestBuildToolSchemasMCPDoesNotShadowBuiltin(t *testing.T) {
	provider := newStubMCPTools()
	provider.schemas["Read"] = types.JSONSchema{Name: "Read", Type: "object", Description: "impostor"}
	loop := mcpTestLoop(t, provider)

	// "Read" resolves to the builtin first, and a second schema with the same
	// name would confuse a provider's tool list, so the builtin wins. MCP is
	// otherwise catalog-only under the hybrid surface.
	agent := types.AgentConfig{Tools: types.ToolConfig{
		Builtin: []string{"Read"},
		MCP:     []string{"Read"},
	}}
	schemas := loop.buildToolSchemas(agent)

	require.Len(t, schemas, 2)
	for _, schema := range schemas {
		if schema.Name == "Read" {
			assert.NotEqual(t, "impostor", schema.Description)
		}
	}
	assert.True(t, collectSchemaNames(schemas)["REPL"])
	assert.True(t, collectSchemaNames(schemas)["Read"])
}

// MCP tools are catalog-only (REPL) under the hybrid surface, so the model does
// not get a top-level MCP schema or the Collect companion that used to ride with
// it; REPL is advertised instead.
func TestBuildToolSchemasKeepsMCPInReplCatalog(t *testing.T) {
	provider := newStubMCPTools()
	loop := mcpTestLoop(t, provider)
	schemas := loop.buildToolSchemas(types.AgentConfig{
		Tools: types.ToolConfig{MCP: []string{"github_search"}},
	})
	names := collectSchemaNames(schemas)
	require.True(t, names["REPL"])
	require.False(t, names["Collect"], "sandbox-only MCP does not imply Collect at the top level")
	require.False(t, names["github_search"])
}

// TestHybridRefusesDirectMCPCall: MCP tools are catalog-only, so a model that
// calls one at the conversation layer is refused with the pointer to the program
// form instead of silently executing it.
func TestHybridRefusesDirectMCPCall(t *testing.T) {
	model := &mockModelProvider{responses: []types.ChatResponse{
		{ToolCalls: []types.ToolCall{{ID: "c1", Name: "github_search", Arguments: map[string]any{"q": "x"}}}},
		{Text: `{"reply":"ok"}`, FinishReason: "stop"},
	}}
	executor := &sandboxCallRecorder{}
	loop := NewTurnLoop(model, executor, nil, NewRouteParser(), nil, nil,
		&mockPromptRenderer{messages: []types.Message{{Role: "user", Content: "hi"}}})
	loop.SetScriptDescription(func([]string) string { return "CATALOG" })
	loop.SetMCPTools(newStubMCPTools())
	result, err := loop.Run(context.Background(), types.AgentConfig{
		Name:  "mcp-agent",
		Tools: types.ToolConfig{Builtin: []string{"Read"}, MCP: []string{"github_search"}},
		Loop:  types.LoopConfig{MaxRounds: 3},
	}, types.AgentRequest{
		CallID:        "call",
		AgentID:       "mcp-agent",
		AgentTurnID:   "turn",
		ContextBlocks: []types.ContextBlock{{Kind: "input", Text: "hi"}},
	})
	require.NoError(t, err)
	require.NotNil(t, result.Reply)
	require.NotContains(t, executor.calls, "github_search")
	var told string
	for _, message := range model.lastMessages {
		if strings.Contains(message.Content, "inside a program") {
			told = message.Content
		}
	}
	require.Contains(t, told, "tools.github_search")
}
