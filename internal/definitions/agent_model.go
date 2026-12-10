package definitions

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// SetAgentModelRequest names one agent and the model it should run.
type SetAgentModelRequest struct {
	Agent string
	Model string
	// Effort sets model.reasoning.effort: "", "low", "medium", "high", or "off"
	// to turn reasoning off. Empty leaves whatever the file already says, so a
	// model switch does not silently change how hard the agent thinks.
	Effort string
}

// SetAgentModel rewrites model.model in one Agent's frontmatter.
//
// It edits the YAML document in place rather than re-rendering the file. An
// AGENT.md carries hand-written comments and a persona that grew over time;
// round-tripping it through a template would delete both, and the person who
// asked to switch a model did not ask to rewrite their definition.
//
// The write goes through the same apply pipeline as definition creation —
// staging tree, real loader validation, compare-and-swap commit, reload — so a
// model that would make the tree unloadable never reaches disk.
func (w *Writer) SetAgentModel(ctx context.Context, req SetAgentModelRequest) (*ApplyResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	root, flowPath, cur, err := w.prepare()
	if err != nil {
		return nil, err
	}

	name := strings.TrimSpace(req.Agent)
	model := strings.TrimSpace(req.Model)
	if name == "" {
		return nil, errors.New("agent name is required")
	}
	if model == "" {
		return nil, errors.New("model is required")
	}
	if _, ok := cur.Agents[name]; !ok {
		return nil, fmt.Errorf("agent %q is not defined", name)
	}

	relPath, err := w.agentFile(root, name)
	if err != nil {
		return nil, err
	}
	current, err := os.ReadFile(filepath.Join(root, relPath))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", relPath, err)
	}
	updated, err := setFrontmatterModel(current, model, req.Effort)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", relPath, err)
	}
	if bytes.Equal(current, updated) {
		return &ApplyResult{Action: "set-model", Mode: string(WriteReplace), UpdatedAgents: []string{name}}, nil
	}

	plan := &WritePlan{}
	if err := plan.Add(WriteOp{Path: relPath, Data: updated, Mode: WriteReplace}); err != nil {
		return nil, err
	}
	result := &ApplyResult{Action: "set-model", Mode: string(WriteReplace), UpdatedAgents: []string{name}}
	if err := w.apply(ctx, root, flowPath, plan, result); err != nil {
		return nil, err
	}
	return result, nil
}

// agentFile locates one agent definition inside the config root, accepting the
// flat <name>.md layout that predates the directory form.
func (w *Writer) agentFile(root, name string) (string, error) {
	canonical := filepath.Join("agents", name, "AGENT.md")
	if _, err := os.Stat(filepath.Join(root, canonical)); err == nil {
		return canonical, nil
	}
	flat := filepath.Join("agents", name+".md")
	if _, err := os.Stat(filepath.Join(root, flat)); err == nil {
		return flat, nil
	}
	return "", fmt.Errorf("agent %q has no definition file under agents/", name)
}

// setFrontmatterModel returns data with model.model replaced, keeping the
// document's comments, key order and body.
func setFrontmatterModel(data []byte, model, effort string) ([]byte, error) {
	front, body, err := splitFrontmatter(string(data))
	if err != nil {
		return nil, err
	}

	// A scalar swap is done on the text, not by re-encoding the document: YAML
	// encoding drops the blank lines that separate sections in these files, and a
	// model switch has no business reformatting the rest of the definition.
	if rewritten, ok := replaceModelScalar(front, model); ok {
		withReasoning, err := setReasoningInFrontmatter(rewritten, effort)
		if err != nil {
			return nil, err
		}
		return assembleAgentFile(withReasoning, body), nil
	}

	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(front), &doc); err != nil {
		return nil, fmt.Errorf("decode frontmatter: %w", err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("frontmatter is not a mapping")
	}
	root := doc.Content[0]

	modelNode := mappingValue(root, "model")
	if modelNode == nil {
		modelNode = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		root.Content = append(root.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "model"}, modelNode)
	}
	if modelNode.Kind != yaml.MappingNode {
		return nil, errors.New("model section is not a mapping")
	}

	if nameNode := mappingValue(modelNode, "model"); nameNode != nil {
		nameNode.Kind = yaml.ScalarNode
		nameNode.Tag = "!!str"
		nameNode.Value = model
		nameNode.Style = 0
	} else {
		modelNode.Content = append(modelNode.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "model"},
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: model})
	}

	if err := setReasoningNode(modelNode, effort); err != nil {
		return nil, err
	}

	encoded, err := marshalYAML(&doc)
	if err != nil {
		return nil, fmt.Errorf("encode frontmatter: %w", err)
	}

	return assembleAgentFile(string(encoded), body), nil
}

// assembleAgentFile puts a frontmatter block back together the way the file had
// it: one newline after the opening delimiter, one before the closing one.
//
// splitFrontmatter hands back the block with its leading newline still attached
// and none of its trailing one, so both edges have to be normalized here — a
// stray blank line after "---" changes nothing semantically but makes every
// future diff of this file start with noise.
func assembleAgentFile(front, body string) []byte {
	front = strings.TrimPrefix(front, "\n")
	if !strings.HasSuffix(front, "\n") {
		front += "\n"
	}
	var out bytes.Buffer
	out.WriteString("---\n")
	out.WriteString(front)
	out.WriteString("---\n")
	out.WriteString(body)
	return out.Bytes()
}

// mappingValue returns the value node for key in a YAML mapping node.
func mappingValue(node *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

// replaceModelScalar rewrites model.model in place, matching the value's quoting
// so the line looks the way the author wrote it.
//
// It reports false when the structure is not the plain block mapping this
// rewrite understands — a flow-style `model: {model: x}`, a missing section, or
// a comment where the key should be — and the caller falls back to re-encoding
// the document for those cases.
func replaceModelScalar(front, model string) (string, bool) {
	lines := strings.Split(front, "\n")
	inModel := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]

		if !inModel {
			if indent == "" && trimmed == "model:" {
				inModel = true
			}
			continue
		}
		// A new top-level key closes the model section.
		if indent == "" && trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			return "", false
		}
		if !strings.HasPrefix(trimmed, "model:") {
			continue
		}
		value := strings.TrimSpace(strings.TrimPrefix(trimmed, "model:"))
		quote := ""
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') {
			quote = string(value[0])
		}
		lines[i] = indent + "model: " + quote + model + quote
		return strings.Join(lines, "\n"), true
	}
	return "", false
}

// setReasoningNode writes model.reasoning.effort inside a decoded frontmatter,
// used when the document is not the plain block mapping the text rewrite
// understands.
func setReasoningNode(modelNode *yaml.Node, effort string) error {
	if strings.TrimSpace(effort) == "" {
		return nil
	}
	reasoning := mappingValue(modelNode, "reasoning")
	if offEffort(effort) {
		if reasoning != nil {
			removeMappingKey(modelNode, "reasoning")
		}
		return nil
	}
	if reasoning == nil {
		reasoning = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		modelNode.Content = append(modelNode.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "reasoning"}, reasoning)
	}
	if reasoning.Kind != yaml.MappingNode {
		return errors.New("model.reasoning is not a mapping")
	}
	// type: none would override an effort, so it goes when an effort is set.
	removeMappingKey(reasoning, "type")
	if node := mappingValue(reasoning, "effort"); node != nil {
		node.Kind = yaml.ScalarNode
		node.Tag = "!!str"
		node.Value = effort
		node.Style = 0
	} else {
		reasoning.Content = append(reasoning.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "effort"},
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: effort})
	}
	return nil
}

func removeMappingKey(node *yaml.Node, key string) {
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			node.Content = append(node.Content[:i], node.Content[i+2:]...)
			return
		}
	}
}

// offEffort reports the spelling that means "no reasoning": the page sends it
// for the option that turns the feature off rather than picking a level.
func offEffort(effort string) bool {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "off", "none", "default":
		return true
	}
	return false
}

// setReasoningInFrontmatter patches the model block of a text frontmatter so it
// carries reasoning.effort. Lines are edited rather than re-encoded: these files
// carry hand-written comments that a round-trip would delete.
func setReasoningInFrontmatter(front, effort string) (string, error) {
	effort = strings.TrimSpace(effort)
	if effort == "" {
		return front, nil
	}
	lines := strings.Split(front, "\n")
	modelStart := -1
	modelEnd := len(lines)
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
		if modelStart < 0 {
			if indent == "" && trimmed == "model:" {
				modelStart = i
			}
			continue
		}
		if indent == "" && trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			modelEnd = i
			break
		}
	}

	if modelStart < 0 {
		// No model block at all: the caller's yaml fallback writes one, so an
		// effort alone has nothing to attach to.
		return front, nil
	}

	// Find an existing reasoning block inside model:.
	reasonStart := -1
	reasonEnd := modelEnd
	childIndent := ""
	for i := modelStart + 1; i < modelEnd; i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
		if childIndent == "" {
			childIndent = indent
		}
		if reasonStart < 0 && trimmed == "reasoning:" {
			reasonStart = i
			continue
		}
		if reasonStart >= 0 && indent == childIndent && !strings.HasPrefix(trimmed, "effort:") {
			reasonEnd = i
			break
		}
	}
	if childIndent == "" {
		childIndent = "  "
	}
	effortIndent := childIndent + "  "

	if offEffort(effort) {
		if reasonStart < 0 {
			return front, nil
		}
		lines = append(lines[:reasonStart], lines[reasonEnd:]...)
		return strings.Join(lines, "\n"), nil
	}

	if reasonStart < 0 {
		block := []string{childIndent + "reasoning:", effortIndent + "effort: " + effort}
		lines = append(lines[:modelStart+1], append(block, lines[modelStart+1:]...)...)
		return strings.Join(lines, "\n"), nil
	}

	for i := reasonStart + 1; i < reasonEnd; i++ {
		trimmed := strings.TrimSpace(lines[i])
		if strings.HasPrefix(trimmed, "effort:") {
			lines[i] = effortIndent + "effort: " + effort
			return strings.Join(lines, "\n"), nil
		}
	}
	lines = append(lines[:reasonStart+1], append([]string{effortIndent + "effort: " + effort}, lines[reasonStart+1:]...)...)
	return strings.Join(lines, "\n"), nil
}
