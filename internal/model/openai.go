package model

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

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
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
	// Pointer fields make "absent" distinguishable from a reported zero: a
	// gateway that omits cache counters must not look like a 0% hit rate.
	PromptCacheHitTokens     *int `json:"prompt_cache_hit_tokens"`
	PromptCacheMissTokens    *int `json:"prompt_cache_miss_tokens"`
	CacheReadInputTokens     *int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens *int `json:"cache_creation_input_tokens"`
	PromptTokensDetails      *struct {
		CachedTokens *int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionTokensDetails *struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

func intOrZero(value *int) int {
	if value == nil {
		return 0
	}
	return *value
}

// tokenUsage converts the wire report into the engine's usage type. Providers
// spell cached tokens three ways; whichever one arrives first wins.
func (u openAIUsage) tokenUsage() types.TokenUsage {
	usage := types.TokenUsage{
		PromptTokens:             u.PromptTokens,
		CompletionTokens:         u.CompletionTokens,
		TotalTokens:              u.TotalTokens,
		PromptCacheHitTokens:     intOrZero(u.PromptCacheHitTokens),
		PromptCacheMissTokens:    intOrZero(u.PromptCacheMissTokens),
		CacheReadInputTokens:     intOrZero(u.CacheReadInputTokens),
		CacheCreationInputTokens: intOrZero(u.CacheCreationInputTokens),
		CacheReported: u.PromptCacheHitTokens != nil ||
			u.PromptCacheMissTokens != nil ||
			u.CacheReadInputTokens != nil ||
			u.CacheCreationInputTokens != nil ||
			(u.PromptTokensDetails != nil && u.PromptTokensDetails.CachedTokens != nil),
	}
	if u.PromptTokensDetails != nil &&
		intOrZero(u.PromptTokensDetails.CachedTokens) > 0 &&
		usage.CacheReadInputTokens == 0 {
		usage.CacheReadInputTokens = intOrZero(u.PromptTokensDetails.CachedTokens)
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
		if err != nil {
			return nil, fmt.Errorf("openai chat: %w", err)
		}
		return withModel(convertOpenAIResponse(*wire), modelName), nil
	}

	var wire openAIResponse
	if err := p.post(ctx, effective, req, &wire); err != nil {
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
		req.Tools = convertOpenAITools(tools)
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
