package config

import (
	"fmt"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// DefinitionFieldWarning is one key in a flow / team / agent definition file
// that the loader never reads.
//
// It is a report, not an error: unknown keys have always been silently dropped
// by the YAML decoder, and turning that into a load failure would break every
// workspace carrying a key from a newer build. Reporting it gives the audit
// workflow a machine checklist instead of asking the reader to notice the key
// is missing from a field table.
type DefinitionFieldWarning struct {
	// File is the definition file the key appears in.
	File string
	// Field is the key path and optional suggestion.
	Field UnknownField
}

// String renders one line a person can act on.
func (w DefinitionFieldWarning) String() string {
	if w.Field.Suggestion == "" {
		return fmt.Sprintf("%s: unknown field %q", w.File, w.Field.Path)
	}
	return fmt.Sprintf("%s: unknown field %q (did you mean %q?)", w.File, w.Field.Path, w.Field.Suggestion)
}

// CheckYAMLFields reports keys in a YAML document that target's type does not
// accept. Malformed YAML reports nothing: the loader is the place that turns a
// parse failure into an error.
func CheckYAMLFields(data []byte, target any) []UnknownField {
	if len(data) == 0 || target == nil {
		return nil
	}
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil
	}
	node := &root
	if node.Kind == yaml.DocumentNode {
		if len(node.Content) == 0 {
			return nil
		}
		node = node.Content[0]
	}
	var out []UnknownField
	walkUnknownYAML(node, reflect.TypeOf(target), "", &out)
	return out
}

// UnknownDefinitionFields reports unknown keys in the flow, team and agent
// definition files reachable from flowPath. Like UnknownSettingsFields it is
// advisory: the engine keeps loading the workspace.
func (l *ConfigLoader) UnknownDefinitionFields(flowPath string) []DefinitionFieldWarning {
	if l == nil || strings.TrimSpace(flowPath) == "" {
		return nil
	}
	var out []DefinitionFieldWarning

	if data, err := l.fileStore.Read(flowPath); err == nil {
		for _, field := range CheckYAMLFields(data, types.Flow{}) {
			out = append(out, DefinitionFieldWarning{File: flowPath, Field: field})
		}
	}

	configRoot := l.configRootForFlow(flowPath)

	teamsDir := filepath.Join(configRoot, "teams")
	if names, err := l.fileStore.List(teamsDir); err == nil {
		for _, name := range names {
			ext := filepath.Ext(name)
			if ext != ".yml" && ext != ".yaml" {
				continue
			}
			path := filepath.Join(teamsDir, name)
			data, readErr := l.fileStore.Read(path)
			if readErr != nil {
				continue
			}
			for _, field := range CheckYAMLFields(data, types.Team{}) {
				out = append(out, DefinitionFieldWarning{File: path, Field: field})
			}
		}
	}

	agentsDir := filepath.Join(configRoot, "agents")
	if names, err := l.fileStore.List(agentsDir); err == nil {
		for _, name := range names {
			path := filepath.Join(agentsDir, name)
			if filepath.Ext(name) == ".md" {
				// Flat layout kept for migration compatibility.
				out = append(out, l.checkAgentFileFields(path)...)
				continue
			}
			if filepath.Ext(name) != "" {
				continue
			}
			agentPath := filepath.Join(path, "AGENT.md")
			if !l.fileStore.Exists(agentPath) {
				continue
			}
			out = append(out, l.checkAgentFileFields(agentPath)...)
		}
	}

	return out
}

func (l *ConfigLoader) checkAgentFileFields(path string) []DefinitionFieldWarning {
	data, err := l.fileStore.Read(path)
	if err != nil {
		return nil
	}
	yamlText := extractFrontmatterYAML(data)
	if len(yamlText) == 0 {
		return nil
	}
	var out []DefinitionFieldWarning
	for _, field := range CheckYAMLFields(yamlText, types.AgentConfig{}) {
		out = append(out, DefinitionFieldWarning{File: path, Field: field})
	}
	return out
}

// extractFrontmatterYAML returns the YAML block of a markdown definition file
// (the text between the leading "---" and the next "---" line). Files without
// frontmatter have nothing to check.
func extractFrontmatterYAML(data []byte) []byte {
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	if !strings.HasPrefix(text, "---\n") {
		return nil
	}
	rest := text[len("---\n"):]
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return nil
	}
	return []byte(rest[:end])
}

// yamlCustomFields lists the keys custom UnmarshalYAML methods accept beyond
// what the struct's own tags describe.
//
// Call is the only type in the definition tree whose YAML surface differs from
// its struct: it accepts the direct webhook form (url/method/headers/...) and
// the flat classify form (state_from/verdict_from/questions/model), both of
// which are validated by Call.UnmarshalYAML and never stored as struct fields.
var yamlCallFields = map[string]reflect.Type{
	"id":              reflect.TypeOf(""),
	"type":            reflect.TypeOf(types.CallType("")),
	"agent":           reflect.TypeOf(""),
	"command":         reflect.TypeOf(types.CommandSpec{}),
	"webhook":         reflect.TypeOf(types.WebhookSpec{}),
	"classify":        reflect.TypeOf(types.ClassifySpec{}),
	"state_from":      reflect.TypeOf(""),
	"verdict_from":    reflect.TypeOf(""),
	"noul_threshold":  reflect.TypeOf(float64(0)),
	"questions":       reflect.TypeOf([]types.ClassifyQuestion{}),
	"model":           reflect.TypeOf(""),
	"url":             reflect.TypeOf(""),
	"method":          reflect.TypeOf(""),
	"headers":         nil,
	"idempotency_key": reflect.TypeOf(""),
	"replay_policy":   reflect.TypeOf(""),
	"depends_on":      reflect.TypeOf([]string{}),
	"inputs":          reflect.TypeOf(types.InputSpec{}),
	"output":          reflect.TypeOf(types.OutputSpec{}),
	"responsibility":  reflect.TypeOf(""),
	"timeout":         reflect.TypeOf(""),
	"allow_failure":   reflect.TypeOf(false),
}

func walkUnknownYAML(node *yaml.Node, target reflect.Type, path string, out *[]UnknownField) {
	if node == nil {
		return
	}
	target = indirectType(target)
	if target == nil {
		return
	}

	if node.Kind == yaml.SequenceNode {
		if target.Kind() != reflect.Slice && target.Kind() != reflect.Array {
			return
		}
		elem := target.Elem()
		for i, item := range node.Content {
			walkUnknownYAML(item, elem, fmt.Sprintf("%s[%d]", path, i), out)
		}
		return
	}
	if node.Kind != yaml.MappingNode {
		return
	}

	if target == reflect.TypeOf(types.Call{}) {
		walkUnknownCallYAML(node, path, out)
		return
	}

	switch target.Kind() {
	case reflect.Map:
		elem := indirectType(target.Elem())
		if elem == nil || elem.Kind() != reflect.Struct {
			// Map values are user data (or scalars); no struct schema to check.
			return
		}
		for i := 0; i+1 < len(node.Content); i += 2 {
			key := node.Content[i].Value
			walkUnknownYAML(node.Content[i+1], elem, joinFieldPath(path, key), out)
		}
	case reflect.Struct:
		fields := yamlFieldsOf(target)
		accepted := make([]string, 0, len(fields))
		for name := range fields {
			accepted = append(accepted, name)
		}
		for i := 0; i+1 < len(node.Content); i += 2 {
			key := node.Content[i].Value
			value := node.Content[i+1]
			if field, ok := fields[key]; ok {
				walkUnknownYAML(value, field.Type, joinFieldPath(path, key), out)
				continue
			}
			*out = append(*out, UnknownField{
				Path:       joinFieldPath(path, key),
				Suggestion: nearestName(key, accepted),
			})
		}
	}
}

func walkUnknownCallYAML(node *yaml.Node, path string, out *[]UnknownField) {
	accepted := make([]string, 0, len(yamlCallFields))
	for name := range yamlCallFields {
		accepted = append(accepted, name)
	}
	sort.Strings(accepted)
	for i := 0; i+1 < len(node.Content); i += 2 {
		key := node.Content[i].Value
		value := node.Content[i+1]
		fieldType, ok := yamlCallFields[key]
		if !ok {
			*out = append(*out, UnknownField{
				Path:       joinFieldPath(path, key),
				Suggestion: nearestName(key, accepted),
			})
			continue
		}
		if fieldType == nil {
			continue
		}
		walkUnknownYAML(value, fieldType, joinFieldPath(path, key), out)
	}
}

// yamlFieldsOf maps the YAML name of each settable field to the field itself.
// It mirrors yaml.v3: the tag name wins, `-` removes the field, and a field
// without a tag answers to its lowercased Go name.
func yamlFieldsOf(t reflect.Type) map[string]reflect.StructField {
	out := make(map[string]reflect.StructField, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		if field.PkgPath != "" { // unexported
			continue
		}
		tag := field.Tag.Get("yaml")
		if tag == "-" {
			continue
		}
		name := strings.Split(tag, ",")[0]
		if name == "" {
			name = strings.ToLower(field.Name)
		}
		out[name] = field
	}
	return out
}
