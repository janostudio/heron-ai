package model

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/pkg/types"
)

const (
	defaultAnthropicVersion = "2023-06-01"
	// defaultAnthropicMaxOutputTokens is the fallback when neither the profile
	// nor the request says how many output tokens the model accepts. 8192 is the
	// lowest documented output cap among the Claude models this engine targets;
	// 32768 (the previous value) exceeded claude-3-5's cap and turned every turn
	// into a 400 that the classifier refuses to retry.
	defaultAnthropicMaxOutputTokens = 8192
	// anthropicMaxTokensFloor bounds the downgrade retry below.
	anthropicMaxTokensFloor = 1024
)

// anthropicMaxTokensDowngrade halves an oversized max_tokens after the provider
// rejected it, once. Anthropic words that rejection as
// "max_tokens: 32768 > 8192, which is the maximum allowed number of output
// tokens for <model>", and it carries HTTP 400 — classified as bad request, so
// nothing else in the retry path would ever see it.
func anthropicMaxTokensDowngrade(req anthropicRequest, err error) (anthropicRequest, bool) {
	if err == nil || req.MaxTokens <= anthropicMaxTokensFloor {
		return req, false
	}
	message := strings.ToLower(err.Error())
	if !strings.Contains(message, "max_tokens") {
		return req, false
	}
	if !strings.Contains(message, "maximum") &&
		!strings.Contains(message, "too large") &&
		!strings.Contains(message, "exceed") {
		return req, false
	}
	req.MaxTokens /= 2
	if req.MaxTokens < anthropicMaxTokensFloor {
		req.MaxTokens = anthropicMaxTokensFloor
	}
	return req, true
}

// AnthropicProvider speaks the native Anthropic Messages API. It converts the
// engine's provider-neutral messages and tool calls into Anthropic content
// blocks, and maps the model profile defaults to Anthropic's field names.
type AnthropicProvider struct {
	client    *http.Client
	apiKey    string
	baseURL   string
	modelName string
	profile   types.ModelProfile
	version   string
	media     types.MediaResolver
}

func NewAnthropicProvider(apiKey, baseURL, modelName string) *AnthropicProvider {
	return NewAnthropicProviderWithProfile(apiKey, baseURL, modelName, types.ModelProfile{
		ID:       modelName,
		Name:     modelName,
		BaseURL:  baseURL,
		APIKey:   apiKey,
		Protocol: "anthropic_messages",
	})
}

func NewAnthropicProviderWithProfile(apiKey, baseURL, modelName string, profile types.ModelProfile) *AnthropicProvider {
	if profile.Name == "" {
		profile.Name = modelName
	}
	if profile.ID == "" {
		profile.ID = profile.Name
	}
	if profile.BaseURL == "" {
		profile.BaseURL = baseURL
	}
	if profile.APIKey == "" {
		profile.APIKey = apiKey
	}
	return &AnthropicProvider{
		client:    defaultModelClient,
		apiKey:    apiKey,
		baseURL:   strings.TrimRight(baseURL, "/"),
		modelName: modelName,
		profile:   profile,
		version:   defaultAnthropicVersion,
	}
}

func (p *AnthropicProvider) SetMediaResolver(resolver types.MediaResolver) {
	p.media = resolver
}

type anthropicRequest struct {
	Model        string                 `json:"model"`
	MaxTokens    int                    `json:"max_tokens"`
	System       any                    `json:"system,omitempty"`
	Messages     []anthropicMessage     `json:"messages"`
	Tools        []anthropicTool        `json:"tools,omitempty"`
	Temperature  *float64               `json:"temperature,omitempty"`
	TopP         *float64               `json:"top_p,omitempty"`
	TopK         *int                   `json:"top_k,omitempty"`
	Thinking     *anthropicThinking     `json:"thinking,omitempty"`
	OutputConfig *anthropicOutputConfig `json:"output_config,omitempty"`
	Stream       bool                   `json:"stream,omitempty"`
}

type anthropicMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

type anthropicBlock struct {
	Type      string                `json:"type"`
	Text      string                `json:"text,omitempty"`
	Thinking  string                `json:"thinking,omitempty"`
	Signature string                `json:"signature,omitempty"`
	ID        string                `json:"id,omitempty"`
	Name      string                `json:"name,omitempty"`
	Input     map[string]any        `json:"input,omitempty"`
	ToolUseID string                `json:"tool_use_id,omitempty"`
	Content   string                `json:"content,omitempty"`
	Source    *anthropicMediaSource `json:"source,omitempty"`
	// CacheControl marks a prompt-cache breakpoint on this block. Nil leaves
	// the field out of the JSON entirely.
	CacheControl *anthropicCacheControl `json:"cache_control,omitempty"`
}

type anthropicCacheControl struct {
	Type string `json:"type"`
}

type anthropicMediaSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type,omitempty"`
	Data      string `json:"data,omitempty"`
	URL       string `json:"url,omitempty"`
}

type anthropicTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"input_schema"`
	// CacheControl marks the prompt-cache breakpoint on the last tool.
	CacheControl *anthropicCacheControl `json:"cache_control,omitempty"`
}

type anthropicThinking struct {
	Type         string `json:"type"`
	BudgetTokens int    `json:"budget_tokens,omitempty"`
}

type anthropicOutputConfig struct {
	Effort *string                `json:"effort,omitempty"`
	Format *anthropicOutputFormat `json:"format,omitempty"`
}

type anthropicOutputFormat struct {
	Type   string         `json:"type"`
	Schema map[string]any `json:"schema"`
}

type anthropicResponse struct {
	Content []struct {
		Type      string          `json:"type"`
		Text      string          `json:"text"`
		Thinking  string          `json:"thinking"`
		Signature string          `json:"signature"`
		ID        string          `json:"id"`
		Name      string          `json:"name"`
		Input     json.RawMessage `json:"input"`
	} `json:"content"`
	StopReason string `json:"stop_reason"`
	Usage      struct {
		InputTokens              int `json:"input_tokens"`
		OutputTokens             int `json:"output_tokens"`
		CacheReadInputTokens     int `json:"cache_read_input_tokens"`
		CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	} `json:"usage"`
}

type anthropicErrorResponse struct {
	Error struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

func (p *AnthropicProvider) Chat(ctx context.Context, messages []types.Message, tools []types.JSONSchema, config types.ModelConfig) (*types.ChatResponse, error) {
	modelName := p.modelName
	if config.Model != "" {
		modelName = config.Model
	}
	if id := requestModelName(p.profile); id != "" {
		modelName = id
	}
	effective := MergeProfileDefaults(p.profile, config)
	if warning, err := ApplyReasoningPolicy(p.profile, &effective); err != nil {
		return nil, err
	} else if warning != "" {
		logging.Warn(warning, map[string]any{"model": modelName})
	}
	req, err := p.buildRequest(ctx, modelName, messages, tools, config, effective, false)
	if err != nil {
		return nil, err
	}

	var wire anthropicResponse
	if err := p.post(ctx, effective, req, &wire); err != nil {
		// A max_tokens above the model's cap is a hard 400 that the error
		// classifier treats as non-retryable, so one over-large default would
		// fail every turn against that model. Halve it once and retry.
		if downgraded, ok := anthropicMaxTokensDowngrade(req, err); ok {
			req = downgraded
			if retryErr := p.post(ctx, effective, req, &wire); retryErr == nil {
				return withModel(convertAnthropicResponse(wire), modelName), nil
			} else {
				err = retryErr
			}
		}
		if isUnsupportedParameterError(err) && hasAnthropicOptionalParameters(req) {
			req = withoutAnthropicOptionalParameters(req)
			if retryErr := p.post(ctx, effective, req, &wire); retryErr == nil {
				return withModel(convertAnthropicResponse(wire), modelName), nil
			} else {
				err = retryErr
			}
		}
		return nil, fmt.Errorf("anthropic messages: %w", err)
	}
	return withModel(convertAnthropicResponse(wire), modelName), nil
}

func (p *AnthropicProvider) ChatStream(ctx context.Context, messages []types.Message, tools []types.JSONSchema, config types.ModelConfig) (<-chan types.ChatChunk, error) {
	resp, err := p.Chat(ctx, messages, tools, config)
	if err != nil {
		return nil, err
	}
	ch := make(chan types.ChatChunk, 1)
	ch <- types.ChatChunk{Text: resp.Text, Reasoning: resp.Reasoning, Finished: true}
	close(ch)
	return ch, nil
}

func (p *AnthropicProvider) buildRequest(
	ctx context.Context,
	modelName string,
	messages []types.Message,
	tools []types.JSONSchema,
	override types.ModelConfig,
	effective types.ModelConfig,
	stream bool,
) (anthropicRequest, error) {
	req := anthropicRequest{
		Model:  modelName,
		Stream: stream,
	}
	var err error
	system, messagesOut, err := p.convertMessages(ctx, messages)
	if err != nil {
		return anthropicRequest{}, err
	}
	req.Messages = messagesOut
	if system != "" {
		req.System = system
	}
	if profileAllowsToolCalls(p.profile, len(tools) > 0) {
		req.Tools = convertAnthropicTools(tools)
	}
	if p.profile.PromptCache && req.System != nil {
		// A breakpoint has to sit on the last block of the prefix it covers,
		// so the system prompt becomes a single block carrying it.
		req.System = []anthropicBlock{{
			Type:         "text",
			Text:         system,
			CacheControl: &anthropicCacheControl{Type: "ephemeral"},
		}}
	}
	if p.profile.PromptCache && len(req.Tools) > 0 {
		req.Tools[len(req.Tools)-1].CacheControl = &anthropicCacheControl{Type: "ephemeral"}
	}
	if limit := effective.OutputTokenLimit(); limit != nil && *limit > 0 {
		req.MaxTokens = *limit
	} else {
		req.MaxTokens = defaultAnthropicMaxOutputTokens
	}
	if effective.Temperature != nil && anthropicOptionAllowed(
		override.Temperature != nil,
		p.profile.SupportsTemperature,
	) {
		req.Temperature = effective.Temperature
	}
	if effective.TopP != nil && anthropicOptionAllowed(
		override.TopP != nil,
		p.profile.SupportsTopP,
	) {
		req.TopP = effective.TopP
	}
	if effective.TopK != nil && anthropicOptionAllowed(
		override.TopK != nil,
		p.profile.SupportsTopK,
	) {
		req.TopK = effective.TopK
	}
	if effective.Reasoning != nil && profileAllowsReasoning(p.profile, override.Reasoning != nil) {
		req.Thinking, req.OutputConfig = anthropicReasoning(effective.Reasoning)
	}
	if effective.ResponseFormat != nil && profileAllowsStructuredOutput(p.profile) {
		if req.OutputConfig == nil {
			req.OutputConfig = &anthropicOutputConfig{}
		}
		req.OutputConfig.Format = anthropicStructuredFormat(effective.ResponseFormat)
	}
	// Anthropic's thinking mode is mutually exclusive with sampling controls.
	// Prefer the explicit reasoning profile and let the provider fallback
	// remove it if the endpoint does not implement that mode.
	if req.Thinking != nil {
		req.Temperature = nil
		req.TopP = nil
		req.TopK = nil
	}
	return req, nil
}

func (p *AnthropicProvider) post(ctx context.Context, effective types.ModelConfig, req anthropicRequest, output *anthropicResponse) error {
	data, err := json.Marshal(req)
	if err != nil {
		return err
	}
	baseURL := p.baseURL
	if effective.BaseURL != "" {
		baseURL = strings.TrimRight(effective.BaseURL, "/")
	}
	url := baseURL
	if !strings.HasSuffix(url, "/messages") {
		url += "/messages"
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		return err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("anthropic-version", p.version)
	apiKey := p.apiKey
	if effective.APIKey != "" {
		apiKey = effective.APIKey
	}
	if apiKey != "" {
		httpReq.Header.Set("x-api-key", apiKey)
	}
	applyProfileHeaders(httpReq, p.profile, apiKey, req.Model, types.ModelSessionFromContext(ctx))

	resp, err := p.client.Do(httpReq)
	if err != nil {
		if isTimeoutError(err) {
			logging.Warn("model request timeout", withTrace(ctx, map[string]any{
				"model": req.Model,
				"error": err.Error(),
			}))
			return types.NewProviderTimeoutError(err)
		}
		return types.NewProviderNetworkError(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		if isTimeoutError(err) {
			logging.Warn("model response read timeout", withTrace(ctx, map[string]any{
				"model": req.Model,
				"error": err.Error(),
			}))
			return types.NewProviderTimeoutError(err)
		}
		return types.NewProviderNetworkError(err)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		var apiErr anthropicErrorResponse
		if json.Unmarshal(body, &apiErr) == nil && apiErr.Error.Message != "" {
			pe := classifyRejection(resp.StatusCode, apiErr.Error.Type, "", body, resp.Header)
			pe.Message = apiErr.Error.Type + ": " + apiErr.Error.Message
			return pe
		}
		return classifyRejection(resp.StatusCode, "", "", body, resp.Header)
	}
	if err := json.Unmarshal(body, output); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	return nil
}

func (p *AnthropicProvider) convertMessages(ctx context.Context, messages []types.Message) (string, []anthropicMessage, error) {
	result := make([]anthropicMessage, 0, len(messages))
	var system []string
	for _, msg := range messages {
		switch msg.Role {
		case "system":
			if strings.TrimSpace(msg.Content) != "" {
				system = append(system, msg.Content)
			}
		case "tool":
			result = append(result, anthropicMessage{
				Role: "user",
				Content: []anthropicBlock{{
					Type:      "tool_result",
					ToolUseID: msg.ToolCallID,
					Content:   msg.Content,
				}},
			})
		case "assistant":
			blocks := make([]anthropicBlock, 0, 1+len(msg.ToolCalls))
			if msg.Content != "" {
				blocks = append(blocks, anthropicBlock{Type: "text", Text: msg.Content})
			}
			for _, call := range msg.ToolCalls {
				blocks = append(blocks, anthropicBlock{
					Type:  "tool_use",
					ID:    call.ID,
					Name:  call.Name,
					Input: call.Arguments,
				})
			}
			mediaBlocks, err := p.convertParts(ctx, msg.Parts)
			if err != nil {
				return "", nil, err
			}
			blocks = append(blocks, mediaBlocks...)
			if len(blocks) > 0 {
				result = append(result, anthropicMessage{Role: "assistant", Content: blocks})
			}
		default:
			blocks, err := p.convertParts(ctx, msg.Parts)
			if err != nil {
				return "", nil, err
			}
			if msg.Content != "" {
				blocks = append([]anthropicBlock{{Type: "text", Text: msg.Content}}, blocks...)
			}
			if len(blocks) == 0 {
				// An empty user message (no content and no parts) would produce
				// an empty content string, which the Anthropic Messages API
				// rejects with a 400. Skip it rather than emit an invalid entry.
				continue
			}
			result = append(result, anthropicMessage{Role: "user", Content: blocks})
		}
	}
	return strings.Join(system, "\n\n"), mergeAnthropicMessages(result), nil
}

func (p *AnthropicProvider) convertParts(ctx context.Context, parts []types.ContentPart) ([]anthropicBlock, error) {
	result := make([]anthropicBlock, 0, len(parts))
	for _, part := range parts {
		if part.Media == nil {
			if part.Text != "" {
				result = append(result, anthropicBlock{Type: "text", Text: part.Text})
			}
			continue
		}
		kind := mediaKind(part)
		if kind != "image" && kind != "document" && kind != "file" {
			return nil, unsupportedMedia(kind)
		}
		if kind == "image" && !capabilityEnabled(p.profile.SupportsImages, true) {
			return nil, unsupportedMedia(kind)
		}
		if (kind == "document" || kind == "file") && !capabilityEnabled(p.profile.SupportsDocuments, true) {
			return nil, unsupportedMedia(kind)
		}
		payload, err := resolveMediaPayload(ctx, p.media, *part.Media)
		if err != nil {
			return nil, err
		}
		if kind != "image" {
			// A text attachment travels as text. The document block takes PDF
			// only, and a .txt has nothing to gain from being boxed as a
			// document — it is text the model can read as text.
			inlined, ok, inlineErr := inlineDocumentText(part.Media, payload, p.profile)
			if inlineErr != nil {
				return nil, inlineErr
			}
			if ok {
				result = append(result, anthropicBlock{Type: "text", Text: inlined})
				continue
			}
			if strings.ToLower(part.Media.MIMEType) != "application/pdf" {
				return nil, unsupportedAttachment(part.Media, modelName(p.profile))
			}
		}
		source := &anthropicMediaSource{Type: "base64", MediaType: part.Media.MIMEType}
		if payload.URL != "" {
			source.Type = "url"
			source.URL = payload.URL
		} else {
			source.Data = base64.StdEncoding.EncodeToString(payload.Data)
		}
		blockType := "image"
		if kind != "image" {
			blockType = "document"
		}
		result = append(result, anthropicBlock{Type: blockType, Source: source})
	}
	return result, nil
}

func mergeAnthropicMessages(messages []anthropicMessage) []anthropicMessage {
	if len(messages) < 2 {
		return messages
	}
	result := make([]anthropicMessage, 0, len(messages))
	for _, message := range messages {
		if len(result) > 0 && result[len(result)-1].Role == message.Role {
			result[len(result)-1].Content = appendAnthropicContent(
				result[len(result)-1].Content,
				message.Content,
			)
			continue
		}
		result = append(result, message)
	}
	return result
}

func appendAnthropicContent(left, right any) any {
	leftBlocks, leftOK := left.([]anthropicBlock)
	rightBlocks, rightOK := right.([]anthropicBlock)
	if leftOK && rightOK {
		return append(leftBlocks, rightBlocks...)
	}
	leftText, leftOK := left.(string)
	rightText, rightOK := right.(string)
	if leftOK && rightOK {
		return leftText + "\n\n" + rightText
	}
	blocks := make([]anthropicBlock, 0, 2)
	if leftOK {
		blocks = append(blocks, anthropicBlock{Type: "text", Text: leftText})
	} else if leftBlocks, ok := left.([]anthropicBlock); ok {
		blocks = append(blocks, leftBlocks...)
	}
	if rightOK {
		blocks = append(blocks, anthropicBlock{Type: "text", Text: rightText})
	} else if rightBlocks, ok := right.([]anthropicBlock); ok {
		blocks = append(blocks, rightBlocks...)
	}
	if len(blocks) > 0 {
		return blocks
	}
	return []any{left, right}
}

func convertAnthropicTools(tools []types.JSONSchema) []anthropicTool {
	result := make([]anthropicTool, len(tools))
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
		schema := map[string]any{
			"type":       tool.Type,
			"properties": properties,
		}
		if len(tool.Required) > 0 {
			schema["required"] = tool.Required
		}
		result[i] = anthropicTool{
			Name:        tool.Name,
			Description: tool.Description,
			InputSchema: schema,
		}
	}
	return result
}

func anthropicReasoning(reasoning *types.ReasoningConfig) (*anthropicThinking, *anthropicOutputConfig) {
	if reasoning == nil {
		return nil, nil
	}
	thinkingType := strings.ToLower(strings.TrimSpace(reasoning.Type))
	if thinkingType == "" || thinkingType == "auto" {
		if reasoning.BudgetTokens != nil && *reasoning.BudgetTokens > 0 {
			thinkingType = "enabled"
		} else if reasoning.Effort != "" {
			thinkingType = "adaptive"
		}
	}
	if thinkingType == "" || thinkingType == "none" || thinkingType == "disabled" {
		return nil, nil
	}
	thinking := &anthropicThinking{Type: thinkingType}
	if reasoning.BudgetTokens != nil && *reasoning.BudgetTokens > 0 {
		thinking.BudgetTokens = *reasoning.BudgetTokens
	}
	var output *anthropicOutputConfig
	if reasoning.Effort != "" {
		effort := reasoning.Effort
		output = &anthropicOutputConfig{Effort: &effort}
	}
	return thinking, output
}

func anthropicStructuredFormat(schema *types.StructuredOutput) *anthropicOutputFormat {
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
	return &anthropicOutputFormat{
		Type: "json_schema",
		Schema: map[string]any{
			"type":                 "object",
			"properties":           properties,
			"required":             required,
			"additionalProperties": true,
		},
	}
}

func convertAnthropicResponse(resp anthropicResponse) *types.ChatResponse {
	// Anthropic's input_tokens excludes cached reads and cache writes, while
	// PromptTokens everywhere else in the engine is the full prompt. Folding
	// both back in keeps the hit rate and the budget on one denominator.
	promptTokens := resp.Usage.InputTokens + resp.Usage.CacheReadInputTokens + resp.Usage.CacheCreationInputTokens
	result := &types.ChatResponse{
		Usage: types.TokenUsage{
			PromptTokens:             promptTokens,
			CompletionTokens:         resp.Usage.OutputTokens,
			TotalTokens:              promptTokens + resp.Usage.OutputTokens,
			CacheReadInputTokens:     resp.Usage.CacheReadInputTokens,
			CacheCreationInputTokens: resp.Usage.CacheCreationInputTokens,
			CacheReported:            true,
		},
	}
	result.FinishReason = resp.StopReason
	for _, block := range resp.Content {
		switch block.Type {
		case "text":
			result.Text += block.Text
		case "thinking":
			result.Reasoning += block.Thinking
		case "tool_use":
			var args map[string]any
			if len(block.Input) > 0 {
				if err := json.Unmarshal(block.Input, &args); err != nil {
					args = map[string]any{"_raw": string(block.Input)}
				}
			}
			result.ToolCalls = append(result.ToolCalls, types.ToolCall{
				ID:        block.ID,
				Name:      block.Name,
				Arguments: args,
			})
		}
	}
	return result
}

func hasAnthropicOptionalParameters(req anthropicRequest) bool {
	return req.Temperature != nil ||
		req.TopP != nil ||
		req.TopK != nil ||
		req.Thinking != nil ||
		req.OutputConfig != nil ||
		hasAnthropicCacheControl(req)
}

func hasAnthropicCacheControl(req anthropicRequest) bool {
	if blocks, ok := req.System.([]anthropicBlock); ok {
		for _, block := range blocks {
			if block.CacheControl != nil {
				return true
			}
		}
	}
	for _, tool := range req.Tools {
		if tool.CacheControl != nil {
			return true
		}
	}
	return false
}

func withoutAnthropicOptionalParameters(req anthropicRequest) anthropicRequest {
	req.Temperature = nil
	req.TopP = nil
	req.TopK = nil
	req.Thinking = nil
	req.OutputConfig = nil
	if blocks, ok := req.System.([]anthropicBlock); ok {
		for i := range blocks {
			blocks[i].CacheControl = nil
		}
		req.System = blocks
	}
	if len(req.Tools) > 0 {
		tools := append([]anthropicTool(nil), req.Tools...)
		for i := range tools {
			tools[i].CacheControl = nil
		}
		req.Tools = tools
	}
	return req
}

func anthropicOptionAllowed(explicit bool, capability *bool) bool {
	if capability != nil && !*capability {
		return false
	}
	if explicit {
		return true
	}
	// A nil capability means the model profile did not publish a separate
	// capability flag. Presence of a model default is enough to use it; the
	// endpoint-level fallback handles stale metadata.
	return capability == nil
}
