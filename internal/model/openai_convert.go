package model

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func (p *OpenAIProvider) convertMessages(ctx context.Context, messages []types.Message) ([]openAIMessage, error) {
	result := make([]openAIMessage, len(messages))
	for i, msg := range messages {
		content, err := p.convertContent(ctx, msg)
		if err != nil {
			return nil, err
		}
		result[i] = openAIMessage{
			Role:       msg.Role,
			Name:       msg.TeamID,
			Content:    content,
			ToolCallID: msg.ToolCallID,
		}
		if len(msg.ToolCalls) > 0 {
			result[i].ToolCalls = convertOpenAIToolCalls(msg.ToolCalls)
		}
	}
	return result, nil
}

func (p *OpenAIProvider) convertContent(ctx context.Context, msg types.Message) (any, error) {
	if len(msg.Parts) == 0 {
		return msg.Content, nil
	}
	parts := make([]openAIContentPart, 0, len(msg.Parts)+1)
	if msg.Content != "" {
		parts = append(parts, openAIContentPart{Type: "text", Text: msg.Content})
	}
	for _, part := range msg.Parts {
		if part.Media == nil {
			if part.Text != "" {
				parts = append(parts, openAIContentPart{Type: "text", Text: part.Text})
			}
			continue
		}
		kind := mediaKind(part)
		switch kind {
		case "image":
			if !capabilityEnabled(p.profile.SupportsImages, true) {
				return nil, unsupportedMedia(kind)
			}
			payload, err := resolveMediaPayload(ctx, p.media, *part.Media)
			if err != nil {
				return nil, err
			}
			imageURL := payload.URL
			if imageURL == "" {
				imageURL = dataURL(part.Media.MIMEType, payload.Data)
			}
			parts = append(parts, openAIContentPart{
				Type: "image_url", ImageURL: &openAIImageURL{URL: imageURL},
			})
		case "document", "file":
			payload, err := resolveMediaPayload(ctx, p.media, *part.Media)
			if err != nil {
				return nil, err
			}
			// A text-shaped attachment travels as text. Every gateway accepts a
			// text block; the `file` block is implemented by only some of them
			// (one in use answers 400 "unsupported content type … file"), and a
			// .txt loses nothing by arriving as the text it already is.
			inlined, ok, inlineErr := inlineDocumentText(part.Media, payload, p.profile)
			if inlineErr != nil {
				return nil, inlineErr
			}
			if ok {
				parts = append(parts, openAIContentPart{Type: "text", Text: inlined})
				continue
			}
			// A kind=file attachment is neither text to inline nor a document
			// one; sending it as a file block gets the whole request rejected
			// by gateways that do not implement that content type, so the model
			// is told where the bytes are instead.
			if kind == "file" {
				parts = append(parts, openAIContentPart{Type: "text", Text: storedFileNotice(part.Media)})
				continue
			}
			if !capabilityEnabled(p.profile.SupportsDocuments, false) {
				return nil, unsupportedAttachment(part.Media, modelName(p.profile))
			}
			if payload.URL != "" {
				return nil, fmt.Errorf("OpenAI file content requires inline bytes, not a URL")
			}
			parts = append(parts, openAIContentPart{
				Type: "file",
				File: &openAIFileContent{
					Filename: part.Media.Name,
					FileData: dataURL(part.Media.MIMEType, payload.Data),
				},
			})
		default:
			return nil, unsupportedMedia(kind)
		}
	}
	if len(parts) == 1 && parts[0].Type == "text" {
		return parts[0].Text, nil
	}
	return parts, nil
}

// inlineTextBudget is how many bytes of attachment this model can take as text.
//
// It follows the model, not a constant: a 200k-window model can hold a longer
// file than an 8k one, and the limit exists so the attachment cannot crowd out
// the conversation. A quarter of the input window is the share set aside for
// one attachment; without a declared window the conservative default applies.
func inlineTextBudget(profile types.ModelProfile) int {
	const (
		minBudget     = 8 * 1024
		maxBudget     = 512 * 1024
		defaultBudget = 64 * 1024
	)
	if profile.MaxInputTokens <= 0 {
		return defaultBudget
	}
	// One token is about four bytes of English and about one of CJK; taking the
	// token count as the byte budget keeps the CJK case honest while staying a
	// quarter of the window for the English one.
	budget := profile.MaxInputTokens
	if budget < minBudget {
		return minBudget
	}
	if budget > maxBudget {
		return maxBudget
	}
	return budget
}

// isTextDocument reports whether an attachment is text the model can read as-is.
func isTextDocument(mimeType string) bool {
	mime := strings.ToLower(strings.TrimSpace(strings.Split(mimeType, ";")[0]))
	if strings.HasPrefix(mime, "text/") {
		return true
	}
	switch mime {
	case "application/json", "application/xml", "application/yaml",
		"application/x-yaml", "application/csv":
		return true
	}
	return false
}

// inlineDocumentText renders a text attachment as one prompt block.
//
// It carries the file's name and type so the answer can refer to "the file", and
// wraps the body so the boundary between instruction and attachment is visible
// in the transcript as well as to the model. A text file larger than the model's
// budget is an error rather than something to send as a document block: the
// gateway either rejects the block or the model gets a file it cannot read, and
// neither tells the reader what actually went wrong.
func inlineDocumentText(attachment *types.MediaAttachment, payload mediaPayload, profile types.ModelProfile) (string, bool, error) {
	if attachment == nil || payload.URL != "" || len(payload.Data) == 0 {
		return "", false, nil
	}
	if !isTextDocument(attachment.MIMEType) {
		return "", false, nil
	}
	if !utf8.Valid(payload.Data) || bytes.IndexByte(payload.Data, 0) >= 0 {
		return "", false, nil
	}
	budget := inlineTextBudget(profile)
	if len(payload.Data) > budget {
		name := attachment.Name
		if name == "" {
			name = "attachment"
		}
		return "", false, fmt.Errorf(
			"attachment %q (%s, %d bytes) exceeds the %d bytes this model takes inline; send a smaller file or split it",
			name, attachment.MIMEType, len(payload.Data), budget)
	}
	name := attachment.Name
	if name == "" {
		name = "attachment"
	}
	return fmt.Sprintf("<document name=%q mime=%q>\n%s\n</document>",
		name, attachment.MIMEType, string(payload.Data)), true, nil
}

// storedFileNotice names a stored attachment the model cannot receive as a file
// block: where it lives and how to reach it. Read/Grep/Glob are denied on
// .agents/data, so Bash is the only route to the bytes.
func storedFileNotice(attachment *types.MediaAttachment) string {
	name := attachment.Name
	if name == "" {
		name = "attachment"
	}
	mime := attachment.MIMEType
	if mime == "" {
		mime = "unknown"
	}
	location := attachment.StorageRef
	if location == "" {
		location = "unknown"
	}
	return fmt.Sprintf(
		"<attachment name=%q mime=%q bytes=%d>\n"+
			"this attachment cannot be sent as a file block; it is stored at %q. "+
			"Read/Grep/Glob are denied on that path: read it with Bash (e.g. unzip -l / unzip -p).\n"+
			"</attachment>",
		name, mime, attachment.SizeBytes, location)
}

// unsupportedAttachment names the type and the model: "not supported" without
// either leaves the reader guessing which of the two refused.
func unsupportedAttachment(attachment *types.MediaAttachment, model string) error {
	mime := ""
	if attachment != nil {
		mime = attachment.MIMEType
	}
	if mime == "" {
		mime = "unknown"
	}
	return fmt.Errorf("attachment type %q is not supported by model %q", mime, model)
}

func convertOpenAIToolCalls(toolCalls []types.ToolCall) []openAIToolCall {
	result := make([]openAIToolCall, len(toolCalls))
	for i, tc := range toolCalls {
		args, _ := json.Marshal(tc.Arguments)
		result[i] = openAIToolCall{
			ID:   tc.ID,
			Type: "function",
			Function: openAIFunctionCall{
				Name:      tc.Name,
				Arguments: string(args),
			},
		}
	}
	return result
}

func convertOpenAITools(tools []types.JSONSchema) []openAITool {
	result := make([]openAITool, len(tools))
	for i, tool := range tools {
		properties := make(map[string]any, len(tool.Properties))
		for name, property := range tool.Properties {
			item := map[string]any{}
			// An empty or "any" type means the parameter accepts any JSON
			// value; providers have no such native type, so the constraint is
			// simply omitted.
			if property.Type != "" && property.Type != "any" {
				item["type"] = property.Type
			}
			if property.Description != "" {
				item["description"] = property.Description
			}
			if len(property.Enum) > 0 {
				item["enum"] = property.Enum
			}
			properties[name] = item
		}
		parameters := map[string]any{
			"type":       tool.Type,
			"properties": properties,
		}
		if len(tool.Required) > 0 {
			parameters["required"] = tool.Required
		}
		result[i] = openAITool{
			Type: "function",
			Function: openAIFunctionDef{
				Name:        tool.Name,
				Description: tool.Description,
				Parameters:  parameters,
			},
		}
	}
	return result
}

func convertOpenAIResponse(resp openAIResponse) *types.ChatResponse {
	result := &types.ChatResponse{
		Usage: resp.Usage.tokenUsage(),
	}
	if len(resp.Choices) == 0 {
		return result
	}
	choice := resp.Choices[0]
	result.Text = choice.Message.Content
	result.Reasoning = choice.Message.ReasoningContent
	result.FinishReason = choice.FinishReason
	for _, call := range choice.Message.ToolCalls {
		var args map[string]any
		if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err != nil {
			args = map[string]any{"_raw": call.Function.Arguments}
		}
		result.ToolCalls = append(result.ToolCalls, types.ToolCall{
			ID:        call.ID,
			Name:      call.Function.Name,
			Arguments: args,
		})
	}
	return result
}

// logRejectedRequest records the shape of a request the provider rejected with
// a non-2xx status. The failure path historically logged only the error, which
// made a whole class of protocol errors undiagnosable — e.g. the 400 "tool
// calls and tool results do not match" in ISSUE-replay-missing-tool-call-failed,
// where the only way to see the cause is to inspect what was actually sent.
//
// It logs a *structural* summary, not user content: the per-message role
// sequence, the tool_call ids each assistant emitted, and the tool_call_id each
// tool result answered. That pinpoints a call with no result, a result with no
// call, a duplicate id, or a misordering — all of which make a strict provider
// reject the request. Content is deliberately excluded.
func logRejectedRequest(ctx context.Context, msg string, status int, req openAIRequest, respBody []byte) {
	descriptions := make([]string, 0, len(req.Messages))
	var callIDs, answeredIDs []string
	for _, m := range req.Messages {
		switch {
		case len(m.ToolCalls) > 0:
			ids := make([]string, 0, len(m.ToolCalls))
			for _, tc := range m.ToolCalls {
				ids = append(ids, tc.ID)
			}
			callIDs = append(callIDs, ids...)
			descriptions = append(descriptions, fmt.Sprintf("assistant(tool_calls=%d:%s)", len(m.ToolCalls), strings.Join(ids, ",")))
		case m.Role == "tool":
			answeredIDs = append(answeredIDs, m.ToolCallID)
			descriptions = append(descriptions, fmt.Sprintf("tool(%s)", orNone(m.ToolCallID)))
		default:
			descriptions = append(descriptions, m.Role)
		}
	}
	unanswered := diffIDs(callIDs, answeredIDs) // calls with no matching result
	orphaned := diffIDs(answeredIDs, callIDs)   // results with no matching call
	logging.Warn(msg, withTrace(ctx, map[string]any{
		"status":           status,
		"model":            req.Model,
		"message_count":    len(req.Messages),
		"roles":            strings.Join(descriptions, " → "),
		"tool_call_ids":    strings.Join(callIDs, ","),
		"tool_result_ids":  strings.Join(answeredIDs, ","),
		"unanswered_calls": strings.Join(unanswered, ","),
		"orphaned_results": strings.Join(orphaned, ","),
		"tool_pairing_ok":  len(unanswered) == 0 && len(orphaned) == 0,
		"response_body":    truncateForLog(string(respBody), 500),
	}))
}

func orNone(s string) string {
	if strings.TrimSpace(s) == "" {
		return "<none>"
	}
	return s
}

// diffIDs returns the entries of want absent from have, preserving order and
// ignoring blanks — the "missing pairing" set for the log.
func diffIDs(want, have []string) []string {
	haveSet := make(map[string]struct{}, len(have))
	for _, id := range have {
		haveSet[id] = struct{}{}
	}
	var missing []string
	for _, id := range want {
		if strings.TrimSpace(id) == "" {
			continue
		}
		if _, ok := haveSet[id]; !ok {
			missing = append(missing, id)
		}
	}
	return missing
}

// truncateForLog bounds a string for a log field.
func truncateForLog(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}

func responseFormat(schema *types.StructuredOutput) map[string]any {
	if schema == nil || len(schema.Schema) == 0 {
		return nil
	}
	properties := make(map[string]any, len(schema.Schema))
	required := make([]string, 0)
	for name, value := range schema.Schema {
		if property, ok := value.(map[string]any); ok {
			clean := make(map[string]any, len(property))
			if requiredFlag, ok := property["required"].(bool); ok && requiredFlag {
				required = append(required, name)
			}
			for key, item := range property {
				if key != "required" {
					clean[key] = normalizeJSONValue(item)
				}
			}
			properties[name] = clean
			continue
		}
		properties[name] = normalizeJSONValue(value)
	}
	raw := map[string]any{
		"type": "json_schema",
		"json_schema": map[string]any{
			"name": "heron_structured_output",
			"schema": map[string]any{
				"type":                 "object",
				"properties":           properties,
				"required":             required,
				"additionalProperties": true,
			},
			"strict": false,
		},
	}
	return raw
}

// normalizeJSONValue deep-converts values decoded from YAML frontmatter into
// types encoding/json can serialize. adrg/frontmatter parses YAML with
// gopkg.in/yaml.v2, which decodes nested mappings as map[interface{}]interface{}
// (non-string keys) rather than map[string]any. Those maps make json.Marshal
// fail with "unsupported type: map[interface {}]interface {}", so they must be
// recursively rewritten before entering the request body.
func normalizeJSONValue(v any) any {
	switch x := v.(type) {
	case map[interface{}]interface{}:
		out := make(map[string]any, len(x))
		for k, val := range x {
			key, ok := k.(string)
			if !ok {
				key = fmt.Sprint(k)
			}
			out[key] = normalizeJSONValue(val)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = normalizeJSONValue(val)
		}
		return out
	case []interface{}:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = normalizeJSONValue(val)
		}
		return out
	default:
		return v
	}
}

func generationAllowed(explicit bool, value any, capability *bool) bool {
	if capability != nil && !*capability {
		return false
	}
	if explicit {
		return value != nil
	}
	return value != nil
}

func profileAllowsToolCalls(profile types.ModelProfile, requested bool) bool {
	if !requested {
		return false
	}
	return profile.SupportsToolCall == nil || *profile.SupportsToolCall
}

func profileAllowsStructuredOutput(profile types.ModelProfile) bool {
	// Unknown remains enabled so compatible gateways can use it and the
	// request-level fallback can remove it. An explicit false is authoritative.
	return profile.SupportsStructuredOutput == nil || *profile.SupportsStructuredOutput
}

func profileAllowsReasoning(profile types.ModelProfile, explicit bool) bool {
	if explicit && profile.SupportsReasoning == nil {
		return true
	}
	if profile.SupportsReasoning != nil {
		return *profile.SupportsReasoning
	}
	return explicit || profile.Reasoning != nil
}

func hasOptionalGenerationParameters(req openAIRequest) bool {
	return req.Temperature != nil ||
		req.TopP != nil ||
		req.TopK != nil ||
		req.RepetitionPenalty != nil ||
		req.ReasoningEffort != ""
}

func withoutOptionalGenerationParameters(req openAIRequest) openAIRequest {
	req.Temperature = nil
	req.TopP = nil
	req.TopK = nil
	req.RepetitionPenalty = nil
	req.ReasoningEffort = ""
	return req
}

func isUnsupportedParameterError(err error) bool {
	if err == nil {
		return false
	}
	var providerErr *types.ProviderError
	if errors.As(err, &providerErr) && providerErr.IsUnsupportedParameter() {
		return true
	}
	message := strings.ToLower(err.Error())
	for _, phrase := range []string{
		"unsupported",
		"not supported",
		"unknown parameter",
		"unrecognized parameter",
		"invalid parameter",
		"does not support",
	} {
		if strings.Contains(message, phrase) {
			return true
		}
	}
	return false
}
