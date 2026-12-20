package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// AGENT.md frontmatter is decoded by yaml.v2, which turns nested mappings
// into map[interface{}]interface{}. Structured output consumers type-assert
// map[string]any, so the loader has to publish the schema in that form.
func TestLoadAgentNormalizesStructuredSchema(t *testing.T) {
	root := t.TempDir()
	agentDir := filepath.Join(root, ".agents", "agents", "reporter")
	require.NoError(t, os.MkdirAll(agentDir, 0o755))
	content := `---
name: reporter
structured_output:
  type: json
  schema:
    reply:
      type: string
      required: true
    next:
      type: object
      required: true
      properties:
        action:
          type: string
        teams:
          type: array
          items:
            type: object
            properties:
              name:
                type: string
---
body
`
	require.NoError(t, os.WriteFile(filepath.Join(agentDir, "AGENT.md"), []byte(content), 0o644))

	agent, err := NewConfigLoader(root).loadAgent(".agents/agents/reporter/AGENT.md")
	require.NoError(t, err)
	require.NotNil(t, agent.Structured)

	reply, ok := agent.Structured.Schema["reply"].(map[string]any)
	require.True(t, ok, "schema field must be map[string]any, got %T", agent.Structured.Schema["reply"])
	require.Equal(t, "string", reply["type"])
	require.Equal(t, true, reply["required"])

	next, ok := agent.Structured.Schema["next"].(map[string]any)
	require.True(t, ok, "nested schema field must be map[string]any, got %T", agent.Structured.Schema["next"])
	properties, ok := next["properties"].(map[string]any)
	require.True(t, ok, "properties must be map[string]any, got %T", next["properties"])
	action, ok := properties["action"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "string", action["type"])

	teams, ok := properties["teams"].(map[string]any)
	require.True(t, ok)
	items, ok := teams["items"].(map[string]any)
	require.True(t, ok)
	itemProperties, ok := items["properties"].(map[string]any)
	require.True(t, ok, "maps inside arrays must be normalized, got %T", items["properties"])
	name, ok := itemProperties["name"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "string", name["type"])
}
