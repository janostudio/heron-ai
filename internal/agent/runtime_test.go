package agent

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/tool"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// TestBuildToolSchemasCoversOptInTools: the opt-in tools are registered by
// internal/app when their settings section enables them, and this map is what
// makes them visible to the model. Registering without an entry here has no
// symptom — the loop skips unknown names silently — so the guard is a test
// rather than a comment.
func TestBuildToolSchemasCoversOptInTools(t *testing.T) {
	loop := &TurnLoop{}
	// Only declared tools are advertised, so the agent has to ask for them: this
	// test is about the map having an entry to find, not about the filter.
	schemas := loop.buildToolSchemas(types.AgentConfig{
		Tools: types.ToolConfig{Builtin: []string{"Image", "Judge", "Speech"}},
	})
	byName := map[string]types.JSONSchema{}
	for _, schema := range schemas {
		byName[schema.Name] = schema
	}

	cases := []struct {
		name     string
		required []string
		// Properties the tool's Parameters() declares; kept here so a renamed or
		// dropped parameter shows up as a failure instead of a thinner schema.
		properties []string
	}{
		{"Image", []string{"prompt"}, []string{"prompt", "action", "source", "size", "quality", "output_path"}},
		{"Judge", []string{"state", "questions"}, []string{"state", "questions", "verdict_from"}},
		{"Speech", []string{"text"}, []string{"text", "voice", "format", "speed", "output_path"}},
	}

	for _, want := range cases {
		schema, ok := byName[want.name]
		require.True(t, ok, "%s has no schema: an agent declaring it would see nothing", want.name)
		require.Equal(t, want.required, schema.Required, "%s required set", want.name)
		for _, property := range want.properties {
			_, present := schema.Properties[property]
			require.True(t, present, "%s is missing property %q", want.name, property)
		}
		require.NotEmpty(t, schema.Description, "%s needs a description the model can act on", want.name)
	}
}

// builtinSchemas restates what each tool implementation declares, and the two
// are edited by hand. A description changed on one side only is a contract the
// model and the in-script tool catalog read differently.
func TestBuiltinSchemasMirrorToolDescriptions(t *testing.T) {
	descriptions := map[string]string{
		"Read": tool.NewReadTool(nil).Description(),
		"Bash": tool.NewBashTool(nil).Description(),
		"Grep": tool.NewGrepTool(nil).Description(),
		"Glob": tool.NewGlobTool(nil).Description(),
	}
	schemas := (&TurnLoop{}).buildToolSchemas(types.AgentConfig{
		Tools: types.ToolConfig{Builtin: []string{"Read", "Bash", "Grep", "Glob"}},
	})
	require.Len(t, schemas, len(descriptions))

	for _, schema := range schemas {
		require.Equal(t, descriptions[schema.Name], schema.Description,
			"%s description must match the tool implementation", schema.Name)
		require.NotEmpty(t, schema.Description)
	}
}
