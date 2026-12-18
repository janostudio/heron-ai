package model

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// OpenAIProvider speaks the OpenAI Chat Completions wire format. It is also
// used for OpenAI-compatible gateways, including self-hosted ones.
// ModelProfile is kept here so model defaults are applied centrally instead
// of being repeated in every Agent file.
type OpenAIProvider struct {
	client    *http.Client
	apiKey    string
	baseURL   string
	modelName string
	profile   types.ModelProfile
	media     types.MediaResolver
	// fallbackSession is sent when the caller did not mark a conversation.
	// Gateways that route per conversation answer 400 when the header is
	// missing, and a caller that legitimately has no session (a one-off
	// summarizer) must still be served.
	fallbackSession string
	// strictToolsDisabled is set once a provider rejects strict tool schemas so
	// later calls skip a request that would fail again.
	strictToolsDisabled atomic.Bool
}

func NewOpenAIProvider(apiKey, baseURL, modelName string) *OpenAIProvider {
	return NewOpenAIProviderWithProfile(apiKey, baseURL, modelName, types.ModelProfile{
		ID:      modelName,
		Name:    modelName,
		BaseURL: baseURL,
		APIKey:  apiKey,
	})
}

func NewOpenAIProviderWithProfile(apiKey, baseURL, modelName string, profile types.ModelProfile) *OpenAIProvider {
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
	return &OpenAIProvider{
		client:          defaultModelClient,
		apiKey:          apiKey,
		baseURL:         strings.TrimRight(baseURL, "/"),
		modelName:       modelName,
		profile:         profile,
		fallbackSession: newFallbackSessionID(),
	}
}

func (p *OpenAIProvider) SetMediaResolver(resolver types.MediaResolver) {
	p.media = resolver
}

type openAIRequest struct {
	Model               string          `json:"model"`
	Messages            []openAIMessage `json:"messages"`
	Tools               []openAITool    `json:"tools,omitempty"`
	MaxCompletionTokens *int            `json:"max_completion_tokens,omitempty"`
	Temperature         *float64        `json:"temperature,omitempty"`
	TopP                *float64        `json:"top_p,omitempty"`
	TopK                *int            `json:"top_k,omitempty"`
	RepetitionPenalty   *float64        `json:"repetition_penalty,omitempty"`
	ReasoningEffort     string          `json:"reasoning_effort,omitempty"`
	ResponseFormat      map[string]any  `json:"response_format,omitempty"`
	Stream              bool            `json:"stream,omitempty"`
	// StreamOptions asks the provider to emit a final usage-only chunk. Without
	// it the SSE stream carries no usage at all, and every token counter —
	// including the Agent budget that stops runaway turns — reads zero.
	StreamOptions *openAIStreamOptions `json:"stream_options,omitempty"`
}

// openAIStreamOptions is the subset of stream_options this engine sends.
type openAIStreamOptions struct {
	IncludeUsage bool `json:"include_usage,omitempty"`
}

type openAIMessage struct {
	Role       string           `json:"role"`
	Name       string           `json:"name,omitempty"`
	Content    any              `json:"content,omitempty"`
	ToolCalls  []openAIToolCall `json:"tool_calls,omitempty"`
	ToolCallID string           `json:"tool_call_id,omitempty"`
}

type openAIContentPart struct {
	Type     string             `json:"type"`
	Text     string             `json:"text,omitempty"`
	ImageURL *openAIImageURL    `json:"image_url,omitempty"`
	File     *openAIFileContent `json:"file,omitempty"`
}

type openAIImageURL struct {
	URL string `json:"url"`
}

type openAIFileContent struct {
	Filename string `json:"filename,omitempty"`
	FileData string `json:"file_data,omitempty"`
}

type openAITool struct {
	Type     string            `json:"type"`
	Function openAIFunctionDef `json:"function"`
}

type openAIFunctionDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters"`
	// Strict asks the provider to constrain the arguments to Parameters. It is
	// omitted when false so providers that know nothing about the field keep
	// seeing the same request they always did.
	Strict bool `json:"strict,omitempty"`
}

type openAIToolCall struct {
	ID       string             `json:"id"`
	Type     string             `json:"type"`
	Function openAIFunctionCall `json:"function"`
}

type openAIFunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// openAIUsage is the provider's usage report. One type for both paths: the
// streaming chunk used to carry only prompt/completion/total, so every streamed
// call — and this engine streams everything — recorded cache hits as zero even
// when the gateway reported them.
type openAIUsage struct {
	PromptTokens             int `json:"prompt_tokens"`
	CompletionTokens         int `json:"completion_tokens"`
	TotalTokens              int `json:"total_tokens"`
	PromptCacheHitTokens     int `json:"prompt_cache_hit_tokens"`
	PromptCacheMissTokens    int `json:"prompt_cache_miss_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	PromptTokensDetails      *struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionTokensDetails *struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

// tokenUsage converts the wire report into the engine's usage type. Providers
// spell cached tokens three ways; whichever one arrives first wins.
func (u openAIUsage) tokenUsage() types.TokenUsage {
	usage := types.TokenUsage{
		PromptTokens:             u.PromptTokens,
		CompletionTokens:         u.CompletionTokens,
		TotalTokens:              u.TotalTokens,
		PromptCacheHitTokens:     u.PromptCacheHitTokens,
		PromptCacheMissTokens:    u.PromptCacheMissTokens,
		CacheReadInputTokens:     u.CacheReadInputTokens,
		CacheCreationInputTokens: u.CacheCreationInputTokens,
	}
	if u.PromptTokensDetails != nil &&
		u.PromptTokensDetails.CachedTokens > 0 &&
		usage.CacheReadInputTokens == 0 {
		usage.CacheReadInputTokens = u.PromptTokensDetails.CachedTokens
	}
	if u.CompletionTokensDetails != nil {
		usage.ReasoningTokens = u.CompletionTokensDetails.ReasoningTokens
	}
	return usage
}

type openAIResponse struct {
	Choices []struct {
		Message struct {
			Content          string           `json:"content"`
			ReasoningContent string           `json:"reasoning_content"`
			ToolCalls        []openAIToolCall `json:"tool_calls"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage openAIUsage `json:"usage"`
}

// errorCodeString renders the provider's error.code, which may be a string or a
// number depending on the vendor.
func errorCodeString(code any) string {
	switch typed := code.(type) {
	case string:
		return typed
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	case int:
		return strconv.Itoa(typed)
	case nil:
		return ""
	default:
		return fmt.Sprintf("%v", typed)
	}
}

type openAIErrorResponse struct {
	Error struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    any    `json:"code"`
	} `json:"error"`
}

// openAIStreamToolCall mirrors the wire delta.tool_calls entries during
// streaming. Unlike the non-streaming openAIToolCall, streaming fragments are
// identified by an `index` (stable across chunks) rather than an id, which only
// appears on the first fragment.
type openAIStreamToolCall struct {
	Index    int                `json:"index"`
	ID       string             `json:"id"`
	Type     string             `json:"type"`
	Function openAIFunctionCall `json:"function"`
}

type openAIStreamChunk struct {
	Choices []struct {
		Delta struct {
			Content          string                 `json:"content"`
			ReasoningContent string                 `json:"reasoning_content"`
			ToolCalls        []openAIStreamToolCall `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *openAIUsage `json:"usage"`
}

func (p *OpenAIProvider) Chat(ctx context.Context, messages []types.Message, tools []types.JSONSchema, config types.ModelConfig) (*types.ChatResponse, error) {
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
	req, err := p.buildRequest(ctx, modelName, messages, tools, config, effective, p.profile.Stream)
	if err != nil {
		return nil, err
	}

	if p.profile.Stream {
		wire, err := p.postStream(ctx, effective, req)
		if err != nil && hasStrictTools(req) && isStrictSchemaRejection(err) {
			p.strictToolsDisabled.Store(true)
			req = withoutStrictTools(req)
			wire, err = p.postStream(ctx, effective, req)
		}
		if err != nil {
			return nil, fmt.Errorf("openai chat: %w", err)
		}
		return withModel(convertOpenAIResponse(*wire), modelName), nil
	}

	var wire openAIResponse
	if err := p.post(ctx, effective, req, &wire); err != nil {
		// strict mode needs a schema provider-side validation accepts; its
		// rejection is a schema complaint, not a failure of the call, so retry
		// once in best-effort mode and stop sending the flag to this provider.
		if hasStrictTools(req) && isStrictSchemaRejection(err) {
			p.strictToolsDisabled.Store(true)
			req = withoutStrictTools(req)
			if retryErr := p.post(ctx, effective, req, &wire); retryErr == nil {
				return withModel(convertOpenAIResponse(wire), modelName), nil
			} else {
				err = retryErr
			}
		}
		// response_format is an optional optimization. The structured-output
		// validator remains authoritative when a compatible gateway omits it,
		// so dropping it and retrying is the right recovery — but only when the
		// gateway actually rejected the parameter. Retrying on every error made
		// a rate limit or an auth failure pay for two extra round trips, which
		// tripled traffic exactly when the provider was already pushing back.
		if len(req.ResponseFormat) > 0 && isUnsupportedParameterError(err) {
			req.ResponseFormat = nil
			if retryErr := p.post(ctx, effective, req, &wire); retryErr == nil {
				return withModel(convertOpenAIResponse(wire), modelName), nil
			} else {
				err = retryErr
			}
		}
		if isUnsupportedParameterError(err) && hasOptionalGenerationParameters(req) {
			req = withoutOptionalGenerationParameters(req)
			if retryErr := p.post(ctx, effective, req, &wire); retryErr == nil {
				return withModel(convertOpenAIResponse(wire), modelName), nil
			} else {
				err = retryErr
			}
		}
		return nil, fmt.Errorf("openai chat: %w", err)
	}
	return withModel(convertOpenAIResponse(wire), modelName), nil
}

// ChatStream keeps the ModelProvider contract for callers that want a stream.
// The V1 Agent loop uses Chat because tool calls and structured output need the
// complete response. Returning one completed chunk here keeps the provider
// compatible with both execution modes without duplicating protocol logic.
func (p *OpenAIProvider) ChatStream(ctx context.Context, messages []types.Message, tools []types.JSONSchema, config types.ModelConfig) (<-chan types.ChatChunk, error) {
	resp, err := p.Chat(ctx, messages, tools, config)
	if err != nil {
		return nil, err
	}
	ch := make(chan types.ChatChunk, 1)
	ch <- types.ChatChunk{Text: resp.Text, Reasoning: resp.Reasoning, Finished: true}
	close(ch)
	return ch, nil
}

func (p *OpenAIProvider) buildRequest(
	ctx context.Context,
	modelName string,
	messages []types.Message,
	tools []types.JSONSchema,
	override types.ModelConfig,
	effective types.ModelConfig,
	stream bool,
) (openAIRequest, error) {
	converted, err := p.convertMessages(ctx, messages)
	if err != nil {
		return openAIRequest{}, err
	}
	req := openAIRequest{
		Model:    modelName,
		Messages: converted,
		Stream:   stream,
	}
	if stream {
		req.StreamOptions = &openAIStreamOptions{IncludeUsage: true}
	}

	if profileAllowsToolCalls(p.profile, len(tools) > 0) {
		strict := profileAllowsStrictTools(p.profile) && !p.strictToolsDisabled.Load()
		req.Tools = convertOpenAITools(tools, strict)
	}
	if schema := responseFormat(effective.ResponseFormat); schema != nil && profileAllowsStructuredOutput(p.profile) {
		req.ResponseFormat = schema
	}
	if limit := effective.OutputTokenLimit(); limit != nil && *limit > 0 {
		req.MaxCompletionTokens = limit
	}
	if generationAllowed(override.Temperature != nil, effective.Temperature, p.profile.SupportsTemperature) {
		req.Temperature = effective.Temperature
	}
	if generationAllowed(override.TopP != nil, effective.TopP, p.profile.SupportsTopP) {
		req.TopP = effective.TopP
	}
	if generationAllowed(override.TopK != nil, effective.TopK, p.profile.SupportsTopK) {
		req.TopK = effective.TopK
	}
	if generationAllowed(override.RepetitionPenalty != nil, effective.RepetitionPenalty, p.profile.SupportsRepetitionPenalty) {
		req.RepetitionPenalty = effective.RepetitionPenalty
	}
	if effective.Reasoning != nil && profileAllowsReasoning(p.profile, override.Reasoning != nil) {
		req.ReasoningEffort = effective.Reasoning.Effort
		if req.ReasoningEffort == "" {
			switch strings.ToLower(strings.TrimSpace(effective.Reasoning.Type)) {
			case "none", "disabled", "off":
				// OpenAI-compatible gateways commonly inherit the model
				// registry's reasoning default when this field is omitted.
				// Send an explicit "none" for small structured routing calls.
				req.ReasoningEffort = "none"
			}
		}
	}
	return req, nil
}

// applyRoutingHeaders identifies the caller and the conversation.
func (p *OpenAIProvider) applyRoutingHeaders(httpReq *http.Request, ctx context.Context) {
	setRoutingHeaders(httpReq, ctx, p.fallbackSession)
}

// setRoutingHeaders identifies the caller and the conversation on a request.
//
// Some OpenAI-compatible gateways route per conversation: they need a stable id
// so a follow-up lands on the machine that holds its prompt cache, and they refuse
// the request outright when it is absent — "MissingSessionID: Request is missing
// x-opencode-session". The id comes from the context, which the turn loop marks
// with the session; a caller without one falls back to this provider's own stable
// id rather than sending nothing.
//
// Every protocol sends these, not just chat: the gateways that ask for them
// route the Responses API the same way.
func setRoutingHeaders(httpReq *http.Request, ctx context.Context, fallbackSession string) {
	httpReq.Header.Set("User-Agent", modelUserAgent)
	session := types.ModelSessionFromContext(ctx)
	if session == "" {
		session = fallbackSession
	}
	if session != "" {
		httpReq.Header.Set("x-opencode-session", session)
		httpReq.Header.Set("x-session-id", session)
	}
}

// modelUserAgent names this client. Gateways that watch for abuse ask clients to
// identify themselves instead of arriving as a bare HTTP library.
const modelUserAgent = "heron-ai-engine/1.0"

// newFallbackSessionID is stable for the life of the process, not per request:
// a fresh id per call would defeat the routing it exists to enable.
func newFallbackSessionID() string {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return ""
	}
	return "heron-" + hex.EncodeToString(raw[:])
}

func (p *OpenAIProvider) post(ctx context.Context, effective types.ModelConfig, req openAIRequest, output *openAIResponse) error {
	data, err := json.Marshal(req)
	if err != nil {
		return err
	}
	baseURL := p.baseURL
	if effective.BaseURL != "" {
		baseURL = strings.TrimRight(effective.BaseURL, "/")
	}
	url := baseURL + "/chat/completions"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		return err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	apiKey := p.apiKey
	if effective.APIKey != "" {
		apiKey = effective.APIKey
	}
	if apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+apiKey)
	}
	p.applyRoutingHeaders(httpReq, ctx)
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
		var apiErr openAIErrorResponse
		if json.Unmarshal(body, &apiErr) == nil && apiErr.Error.Message != "" {
			pe := classifyRejection(resp.StatusCode, apiErr.Error.Type, errorCodeString(apiErr.Error.Code), body, resp.Header)
			pe.Message = apiErr.Error.Type + ": " + apiErr.Error.Message
			logRejectedRequest(ctx, "model request rejected", resp.StatusCode, req, body)
			return pe
		}
		logRejectedRequest(ctx, "model request rejected", resp.StatusCode, req, body)
		return classifyRejection(resp.StatusCode, "", "", body, resp.Header)
	}
	if err := json.Unmarshal(body, output); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	return nil
}

// postStream issues a streaming chat completions request and aggregates the
// SSE chunks into a single openAIResponse. It mirrors post's URL/header/auth
// construction but reads the body as an event stream and reconstructs the
// message from per-chunk deltas (content, reasoning, and tool-call fragments).
func (p *OpenAIProvider) postStream(ctx context.Context, effective types.ModelConfig, req openAIRequest) (*openAIResponse, error) {
	data, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	baseURL := p.baseURL
	if effective.BaseURL != "" {
		baseURL = strings.TrimRight(effective.BaseURL, "/")
	}
	url := baseURL + "/chat/completions"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	apiKey := p.apiKey
	if effective.APIKey != "" {
		apiKey = effective.APIKey
	}
	if apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+apiKey)
	}
	p.applyRoutingHeaders(httpReq, ctx)
	applyProfileHeaders(httpReq, p.profile, apiKey, req.Model, types.ModelSessionFromContext(ctx))

	resp, err := p.client.Do(httpReq)
	if err != nil {
		if isTimeoutError(err) {
			return nil, types.NewProviderTimeoutError(err)
		}
		return nil, types.NewProviderNetworkError(err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		body, readErr := io.ReadAll(resp.Body)
		if readErr != nil {
			return nil, types.NewProviderNetworkError(readErr)
		}
		var apiErr openAIErrorResponse
		if json.Unmarshal(body, &apiErr) == nil && apiErr.Error.Message != "" {
			pe := classifyRejection(resp.StatusCode, apiErr.Error.Type, errorCodeString(apiErr.Error.Code), body, resp.Header)
			pe.Message = apiErr.Error.Type + ": " + apiErr.Error.Message
			logRejectedRequest(ctx, "model request rejected", resp.StatusCode, req, body)
			return nil, pe
		}
		logRejectedRequest(ctx, "model request rejected", resp.StatusCode, req, body)
		return nil, classifyRejection(resp.StatusCode, "", "", body, resp.Header)
	}

	result := &openAIResponse{}
	var content, reasoning strings.Builder
	toolCalls := make(map[int]*openAIToolCall)
	var finishReason string

	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" {
			continue
		}
		if payload == "[DONE]" {
			break
		}
		var chunk openAIStreamChunk
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			continue
		}
		// Usage arrives in its own final chunk with an empty choices array, so
		// it has to be read before the choices check skips this chunk.
		if chunk.Usage != nil {
			// Carry every field, not just the token counts: cache hits are the
			// only evidence that the stable prefix is being reused, and the
			// streaming path is the only path this engine uses.
			result.Usage = *chunk.Usage
		}
		if len(chunk.Choices) == 0 {
			continue
		}
		delta := chunk.Choices[0].Delta
		if delta.Content != "" {
			content.WriteString(delta.Content)
		}
		if delta.ReasoningContent != "" {
			reasoning.WriteString(delta.ReasoningContent)
		}
		for _, tc := range delta.ToolCalls {
			// Streaming tool-call fragments are keyed by their stable index;
			// the id only appears on the first fragment, and later fragments
			// carry just the incremental arguments (and often an empty name).
			call := toolCalls[tc.Index]
			if call == nil {
				call = &openAIToolCall{}
				toolCalls[tc.Index] = call
			}
			if call.ID == "" && tc.ID != "" {
				call.ID = tc.ID
			}
			if call.Type == "" && tc.Type != "" {
				call.Type = tc.Type
			}
			if call.Function.Name == "" && tc.Function.Name != "" {
				call.Function.Name = tc.Function.Name
			}
			if tc.Function.Arguments != "" {
				call.Function.Arguments += tc.Function.Arguments
			}
		}
		if chunk.Choices[0].FinishReason != "" {
			finishReason = chunk.Choices[0].FinishReason
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, types.NewProviderNetworkError(err)
	}

	// Reconstruct tool calls in index order.
	var orderedToolCalls []openAIToolCall
	for i := 0; i < len(toolCalls); i++ {
		if call, ok := toolCalls[i]; ok {
			orderedToolCalls = append(orderedToolCalls, *call)
		}
	}

	result.Choices = []struct {
		Message struct {
			Content          string           `json:"content"`
			ReasoningContent string           `json:"reasoning_content"`
			ToolCalls        []openAIToolCall `json:"tool_calls"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	}{
		{
			Message: struct {
				Content          string           `json:"content"`
				ReasoningContent string           `json:"reasoning_content"`
				ToolCalls        []openAIToolCall `json:"tool_calls"`
			}{
				Content:          content.String(),
				ReasoningContent: reasoning.String(),
				ToolCalls:        orderedToolCalls,
			},
			FinishReason: finishReason,
		},
	}
	return result, nil
}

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

func convertOpenAITools(tools []types.JSONSchema, strict bool) []openAITool {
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
				Strict:      strict,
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

// profileAllowsStrictTools reports whether tool definitions carry strict:true.
// Unknown remains enabled so compatible gateways get constrained arguments and
// a rejection drops the flag at request time; an explicit false is authoritative.
func profileAllowsStrictTools(profile types.ModelProfile) bool {
	return profile.SupportsStrictTools == nil || *profile.SupportsStrictTools
}

// hasStrictTools reports whether any tool in the request asks for strict mode.
func hasStrictTools(req openAIRequest) bool {
	for _, tool := range req.Tools {
		if tool.Function.Strict {
			return true
		}
	}
	return false
}

// withoutStrictTools clears strict on every tool so a provider that refuses the
// schema can still serve the request in best-effort mode.
func withoutStrictTools(req openAIRequest) openAIRequest {
	if len(req.Tools) == 0 {
		return req
	}
	tools := make([]openAITool, len(req.Tools))
	copy(tools, req.Tools)
	for i := range tools {
		tools[i].Function.Strict = false
	}
	req.Tools = tools
	return req
}

// isStrictSchemaRejection reports a provider refusing the request because a
// tool schema cannot be served with strict mode. OpenAI answers 400 "Invalid
// schema for function ..." and names the missing constraint; other gateways
// name the strict flag or structured outputs.
func isStrictSchemaRejection(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	for _, phrase := range []string{
		"invalid schema",
		"strict",
		"structured output",
		"additionalproperties",
	} {
		if strings.Contains(message, phrase) {
			return true
		}
	}
	return false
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
