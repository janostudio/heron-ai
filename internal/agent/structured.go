package agent

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// StructuredSubmitTool is the tool through which a structured Agent hands in
// its final document. Its parameters are the schema itself, so the model
// produces the structured fields as tool arguments — where the protocol already
// guarantees they parse — and writes the user-facing text in the reply argument,
// instead of emitting a JSON envelope that competes with prose in one reply.
const StructuredSubmitTool = "SubmitResult"

// structuredSubmitSchema builds the SubmitResult tool description from the
// Agent's structured_output schema: every declared field becomes a parameter,
// and a field marked required becomes a required parameter.
func structuredSubmitSchema(schema *types.StructuredOutput) (types.JSONSchema, bool) {
	if schema == nil || len(schema.Schema) == 0 {
		return types.JSONSchema{}, false
	}
	out := types.JSONSchema{
		Name: StructuredSubmitTool,
		Type: "object",
		Description: "Submit the final structured result for this turn. The arguments are the structured output fields; " +
			"put the user-facing text in the reply field. Call it once when the work is done instead of writing the JSON object as your answer.",
		Properties: map[string]types.JSONProperty{},
	}
	for key, raw := range schema.Schema {
		field, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		property := types.JSONProperty{Type: "string"}
		if value, ok := field["type"].(string); ok && value != "" {
			property.Type = value
		}
		if value, ok := field["description"].(string); ok && value != "" {
			property.Description = value
		}
		if values := stringValues(field["enum"]); len(values) > 0 {
			property.Enum = values
		}
		if nested, ok := field["properties"].(map[string]any); ok && len(nested) > 0 && property.Description == "" {
			keys := make([]string, 0, len(nested))
			for nestedKey := range nested {
				keys = append(keys, nestedKey)
			}
			sort.Strings(keys)
			property.Description = "object with keys: " + strings.Join(keys, ", ")
		}
		out.Properties[key] = property
		if required, ok := field["required"].(bool); ok && required {
			out.Required = append(out.Required, key)
		}
	}
	sort.Strings(out.Required)
	return out, len(out.Properties) > 0
}

// stringValues reads an enum list that arrives from YAML either as []any or
// []string.
func stringValues(raw any) []string {
	switch values := raw.(type) {
	case []string:
		return append([]string(nil), values...)
	case []any:
		out := make([]string, 0, len(values))
		for _, value := range values {
			if text, ok := value.(string); ok {
				out = append(out, text)
			}
		}
		return out
	default:
		return nil
	}
}

// structuredSubmitText turns a submit-tool call into the JSON text the rest of
// the structured path already validates, routes and records. It applies only
// when the response carries exactly one call and that call is the submit tool:
// a response that still has other calls is not a submission, because those
// calls have work left to do.
func structuredSubmitText(schema *types.StructuredOutput, calls []types.ToolCall) (string, bool) {
	if schema == nil || len(calls) != 1 || calls[0].Name != StructuredSubmitTool {
		return "", false
	}
	if len(calls[0].Arguments) == 0 {
		return "", false
	}
	data, err := json.Marshal(calls[0].Arguments)
	if err != nil {
		return "", false
	}
	return string(data), true
}

type StructuredOutputManager struct{}

const defaultStructuredOutputTokens = 4096

// structuredModelConfig tunes the model call for a structured agent.
//
// Two-phase by default (the same split OpenAI Agents SDK makes for output_type):
// during the tool loop the model keeps its normal sampling settings and gets no
// provider-level JSON mode. Some OpenAI-compatible gateways stop emitting
// tool_calls once response_format is present, so a routing agent told to
// produce a JSON envelope would never call Team and would fabricate "已派给…"
// inside the envelope instead (measured: four consecutive turns, tool_calls
// null, one of them a dispatch the user waited on). The schema remains
// authoritative at the end of the loop — ParseAndValidate checks the final
// text and the existing retry feeds validation errors back.
//
// Output budget stays capped: an envelope is small, and the truncated-reply
// path (isStructuredOutputTruncated) already knows how to recover when a
// provider still overruns it.
//
// enforce_provider_format opts back into single-phase behaviour for gateways
// that cannot produce JSON without response_format.
func structuredModelConfig(agent types.AgentConfig) types.ModelConfig {
	config := agent.Model
	if agent.Structured == nil {
		return config
	}

	limit := defaultStructuredOutputTokens
	if agent.Structured.MaxOutputTokens > 0 {
		limit = agent.Structured.MaxOutputTokens
	} else if explicit := config.OutputTokenLimit(); explicit != nil && *explicit > 0 {
		limit = *explicit
	}
	config.MaxOutputTokens = &limit

	if agent.Structured.EnforceProviderFormat {
		config.ResponseFormat = agent.Structured
		if config.Temperature == nil {
			value := 0.0
			config.Temperature = &value
		}
		if config.TopP == nil {
			value := 1.0
			config.TopP = &value
		}
		// Structured routing Agents should not inherit high reasoning defaults
		// unless they explicitly configure reasoning on the Agent.
		if config.Reasoning == nil {
			config.Reasoning = &types.ReasoningConfig{Type: "none"}
		}
	}
	return config
}

func NewStructuredOutputManager() *StructuredOutputManager {
	return &StructuredOutputManager{}
}

// structuredReply extracts the human-readable "reply" field from a
// structured-output document. Progress consumers relay what the model wrote
// for the user, not the JSON envelope it arrived in; the envelope also carries
// routing fields (next, repo, task) that mean nothing outside the engine.
//
// It returns "" when the document is not JSON, has no reply field, or the
// field is not a string, so a caller can fall back instead of showing "null".
func structuredReply(raw string) string {
	parsed, err := parseJSONDocument(raw)
	if err != nil {
		return ""
	}
	reply, ok := parsed["reply"].(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(reply)
}

// structuredOutputRetries bounds how many corrective turns a structured Agent
// gets before the turn fails. One was too few: a model that answered in prose
// once repeated the same shape, and the retry carried no reminder of which keys
// the schema requires.
const structuredOutputRetries = 2

// structuredRetryBudget bounds corrective turns across the whole run. A
// per-failure budget alone does not bound a long tool loop: every successful
// answer resets the consecutive count, so the total is what keeps the turn
// finite.
const structuredRetryBudget = 4

// structuredRetryInstruction is the corrective turn sent after a response that
// was not valid JSON. Naming the required keys is the part that makes it
// actionable — the model already knows a schema exists, not what is in it at
// this point in a long context.
//
// Carrying the previous answer is the other half: a model asked to convert its
// prose into an envelope tends to rewrite the envelope from the latest user
// message alone, dropping what the prose already told the user.
func structuredRetryInstruction(schema *types.StructuredOutput) string {
	keys := requiredStructuredKeys(schema)
	if len(keys) == 0 {
		return "The previous response was not valid JSON for the required schema. Return one complete JSON object only; do not explain, use Markdown, or omit required fields. Carry everything your previous response told the user into the reply field. Escape every double quote inside a string value as \\\" or quote the text with 「」."
	}
	return fmt.Sprintf(
		"The previous response was not valid JSON for the required schema. Call the %s tool with these required keys: %s, or return one complete JSON object with them. No prose, no Markdown, no code fences. Carry everything your previous response told the user into the reply field — do not drop or shorten it. Escape every double quote inside a string value as \\\" or quote the text with 「」.",
		StructuredSubmitTool, strings.Join(keys, ", "))
}

// emptyStructuredRetryInstruction is the corrective turn for an empty response.
// It says what actually happened (no output, not invalid JSON) and restates the
// required keys so the retry is actionable in a long context.
func emptyStructuredRetryInstruction(schema *types.StructuredOutput) string {
	keys := requiredStructuredKeys(schema)
	if len(keys) == 0 {
		return "The previous response was empty (no text and no tool calls). Return one complete JSON object only; with every required field, and no explanation or Markdown."
	}
	return fmt.Sprintf(
		"The previous response was empty (no text and no tool calls). Return one complete JSON object with these required keys: %s. No prose, no Markdown, no code fences.",
		strings.Join(keys, ", "))
}

// requiredStructuredKeys lists the schema's required fields in declaration order
// where the parser preserves it, sorted otherwise.
func requiredStructuredKeys(schema *types.StructuredOutput) []string {
	if schema == nil || len(schema.Schema) == 0 {
		return nil
	}
	keys := make([]string, 0, len(schema.Schema))
	for key, raw := range schema.Schema {
		field, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if required, ok := field["required"].(bool); ok && required {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	return keys
}

func (m *StructuredOutputManager) ParseAndValidate(raw string, schema *types.StructuredOutput) (any, error) {
	if schema == nil {
		return raw, nil
	}

	result, err := parseJSONDocument(raw)
	if err != nil {
		return nil, fmt.Errorf("parse structured output: %w", err)
	}

	normalizeStructuredAliases(result)
	for key, val := range schema.Schema {
		properties, ok := val.(map[string]any)
		if !ok {
			continue
		}
		if required, ok := properties["required"].(bool); ok && required {
			if _, exists := result[key]; !exists {
				return nil, fmt.Errorf("missing required field: %s", key)
			}
		}
	}
	return result, nil
}

// opensJSONDocument reports whether the text is a JSON document instead of
// prose: it starts with { or [, is a whole JSON value (including a scalar),
// or carries such a document in a fenced block. The distinction decides
// whether a structured-output error is a broken envelope that fails the turn
// or prose that may degrade to a plain reply.
func opensJSONDocument(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if isJSONDocument(trimmed) {
		return true
	}
	if strings.HasPrefix(trimmed, "```") {
		if newline := strings.IndexByte(trimmed, '\n'); newline >= 0 {
			body := trimmed[newline+1:]
			if end := strings.Index(body, "```"); end >= 0 {
				body = body[:end]
			}
			return isJSONDocument(strings.TrimSpace(body))
		}
	}
	return false
}

func isJSONDocument(text string) bool {
	if text == "" {
		return false
	}
	if text[0] == '{' || text[0] == '[' {
		return true
	}
	return json.Valid([]byte(text))
}

// degradedStructuredResult shapes a prose reply into a schema-conforming
// object so downstream record consumers still find every required key. reply
// carries the model text when the schema declares that field; every other
// declared required field gets the zero value of its declared type, and no key
// outside the schema is invented.
func degradedStructuredResult(schema *types.StructuredOutput, raw string) map[string]any {
	result := map[string]any{}
	if _, declared := schema.Schema["reply"]; declared {
		result["reply"] = strings.TrimSpace(raw)
	}
	for _, key := range requiredStructuredKeys(schema) {
		if _, exists := result[key]; exists {
			continue
		}
		field, _ := schema.Schema[key].(map[string]any)
		result[key] = zeroStructuredField(field)
	}
	return result
}

func zeroStructuredField(field map[string]any) any {
	switch field["type"] {
	case "object":
		return map[string]any{}
	case "array":
		return []any{}
	case "boolean":
		return false
	case "number", "integer":
		return 0
	default:
		return ""
	}
}

// parseJSONDocument accepts strict JSON as well as the common model response
// forms where JSON is surrounded by a short explanation or a Markdown
// ```json fenced block. Only a JSON object can be a structured output
// document: an array or scalar sliced out of prose (a quoted `[]`, for
// instance) is not an envelope and must not be mistaken for one. The
// OpenAI-compatible gateway does not guarantee response_format enforcement for
// every upstream model, so parsing belongs at this boundary rather than in
// every Agent definition.
func parseJSONDocument(raw string) (map[string]any, error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return nil, fmt.Errorf("empty response")
	}
	// A model can hit max_tokens while emitting a JSON object. In that case a
	// prefix of the object is not useful as a structured result; return a
	// clear error so the caller can coordinate rather than guessing fields.

	candidates := make([]string, 0, 4)
	appendCandidate := func(candidate string) {
		candidate = strings.TrimSpace(candidate)
		if candidate == "" {
			return
		}
		for _, existing := range candidates {
			if existing == candidate {
				return
			}
		}
		candidates = append(candidates, candidate)
	}

	appendCandidate(text)
	for _, candidate := range fencedJSONCandidates(text) {
		appendCandidate(candidate)
	}
	for _, candidate := range balancedJSONCandidates(text) {
		appendCandidate(candidate)
	}

	var firstErr error
	nonObjectKind := ""
	for _, candidate := range candidates {
		var result any
		if err := json.Unmarshal([]byte(candidate), &result); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if object, ok := result.(map[string]any); ok {
			return object, nil
		}
		if nonObjectKind == "" {
			nonObjectKind = jsonValueKind(result)
		}
	}
	if firstErr == nil {
		if nonObjectKind != "" {
			firstErr = fmt.Errorf("expected a JSON object, got %s", nonObjectKind)
		} else {
			firstErr = fmt.Errorf("no JSON object found")
		}
	}
	// The first candidate is the response itself: its error describes what the
	// model wrote. Reporting the last candidate's error described a fragment
	// extracted from prose, which read as a syntax typo in JSON the model never
	// emitted.
	return nil, fmt.Errorf("%w (response starts %q)", firstErr, leadingRunes(text, 24))
}

func jsonValueKind(value any) string {
	switch value.(type) {
	case []any:
		return "array"
	case string:
		return "string"
	case bool:
		return "boolean"
	case nil:
		return "null"
	default:
		return "number"
	}
}

// leadingRunes is the first n runes of s, for an error message that has to fit
// on one line.
func leadingRunes(s string, n int) string {
	runes := []rune(strings.TrimSpace(s))
	if len(runes) <= n {
		return string(runes)
	}
	return string(runes[:n]) + "…"
}

func fencedJSONCandidates(text string) []string {
	var candidates []string
	for offset := 0; ; {
		start := strings.Index(text[offset:], "```")
		if start < 0 {
			break
		}
		start += offset
		headerEnd := strings.IndexByte(text[start+3:], '\n')
		if headerEnd < 0 {
			break
		}
		bodyStart := start + 3 + headerEnd + 1
		end := strings.Index(text[bodyStart:], "```")
		if end < 0 {
			break
		}
		body := text[bodyStart : bodyStart+end]
		if strings.HasPrefix(strings.TrimSpace(text[start+3:start+3+headerEnd]), "json") {
			candidates = append(candidates, body)
		} else {
			candidates = append(candidates, body)
		}
		offset = bodyStart + end + 3
	}
	return candidates
}

func balancedJSONCandidates(text string) []string {
	var candidates []string
	start := -1
	depth := 0
	inString := false
	escaped := false

	for index, char := range text {
		if start < 0 {
			if char == '{' || char == '[' {
				start = index
				depth = 1
				inString = false
				escaped = false
			}
			continue
		}

		if inString {
			if escaped {
				escaped = false
				continue
			}
			if char == '\\' {
				escaped = true
				continue
			}
			if char == '"' {
				inString = false
			}
			continue
		}

		switch char {
		case '"':
			inString = true
		case '{', '[':
			depth++
		case '}', ']':
			depth--
			if depth == 0 {
				candidates = append(candidates, text[start:index+1])
				start = -1
			}
		}
	}
	return candidates
}

func normalizeStructuredAliases(object map[string]any) {
	if _, exists := object["reply"]; exists {
		return
	}
	for _, alias := range []string{"message_to_user", "reply_to_user", "message"} {
		if value, ok := object[alias].(string); ok && strings.TrimSpace(value) != "" {
			object["reply"] = value
			return
		}
	}
}

func (m *StructuredOutputManager) ToProviderFormat(schema *types.StructuredOutput) map[string]any {
	if schema == nil {
		return nil
	}

	return map[string]any{
		"type":        "json_schema",
		"json_schema": schema.Schema,
	}
}
