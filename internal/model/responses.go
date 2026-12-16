package model

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// ResponsesProvider speaks OpenAI's Responses API.
//
// It is a third protocol, not a parameter on the chat one: the request carries
// `input` items instead of `messages`, tools are declared flat rather than under
// a `function` key, and the answer arrives as an `output` list whose items are
// either messages, function calls or reasoning. Providers that serve their chat
// models this way (GPT models on most gateways) cannot be reached with a chat
// request at all, which is why a profile has to name its protocol.
type ResponsesProvider struct {
	apiKey    string
	baseURL   string
	modelName string
	profile   types.ModelProfile
	client    *http.Client
	media     types.MediaResolver
	// fallbackSession is sent when the caller did not mark a conversation, for
	// the same reason the chat provider has one: a gateway that routes per
	// conversation refuses the request when the id is absent, and a caller
	// without a session must still be served.
	fallbackSession string
	// strictToolsDisabled is set once a provider rejects strict tool schemas so
	// later calls skip a request that would fail again.
	strictToolsDisabled atomic.Bool
}

// NewResponsesProvider builds a provider without a profile: every capability is
// unknown, which the media path treats as "allowed".
func NewResponsesProvider(apiKey, baseURL, modelName string) *ResponsesProvider {
	return &ResponsesProvider{
		apiKey:          apiKey,
		baseURL:         strings.TrimRight(baseURL, "/"),
		modelName:       modelName,
		client:          defaultModelClient,
		fallbackSession: newFallbackSessionID(),
	}
}

func NewResponsesProviderWithProfile(apiKey, baseURL, modelName string, profile types.ModelProfile) *ResponsesProvider {
	provider := NewResponsesProvider(apiKey, baseURL, modelName)
	provider.profile = profile
	return provider
}

func (p *ResponsesProvider) SetMediaResolver(resolver types.MediaResolver) {
	p.media = resolver
}

type responsesRequest struct {
	Model           string               `json:"model"`
	Input           []responsesInputItem `json:"input"`
	Instructions    string               `json:"instructions,omitempty"`
	Tools           []responsesTool      `json:"tools,omitempty"`
	MaxOutputTokens *int                 `json:"max_output_tokens,omitempty"`
	Temperature     *float64             `json:"temperature,omitempty"`
	TopP            *float64             `json:"top_p,omitempty"`
	Reasoning       *responsesReasoning  `json:"reasoning,omitempty"`
	Text            map[string]any       `json:"text,omitempty"`
	Stream          bool                 `json:"stream,omitempty"`
}

type responsesReasoning struct {
	Effort string `json:"effort,omitempty"`
}

// responsesInputItem is one entry of `input`. A tool result is its own item type
// rather than a message with a role, which is the part that has no equivalent in
// the chat protocol.
type responsesInputItem struct {
	Type    string             `json:"type,omitempty"`
	Role    string             `json:"role,omitempty"`
	Content []responsesContent `json:"content,omitempty"`
	CallID  string             `json:"call_id,omitempty"`
	// Name and Arguments belong to a function_call item. A function_call_output
	// is only accepted when the matching function_call appears before it, so
	// dropping this side of the pair makes every tool round fail validation.
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
	Output    string `json:"output,omitempty"`
}

type responsesContent struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	ImageURL string `json:"image_url,omitempty"`
	// A document travels as input_file: the API reads the bytes itself, so the
	// filename and the inline data URL are the whole item.
	Filename string `json:"filename,omitempty"`
	FileData string `json:"file_data,omitempty"`
}

// responsesTool declares a function flat: name/description/parameters sit at the
// top level, unlike the chat protocol's nested `function` object.
type responsesTool struct {
	Type        string         `json:"type"`
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters,omitempty"`
	// Strict asks the provider to constrain the arguments to Parameters; false
	// is omitted so providers that do not know the field see no change.
	Strict bool `json:"strict,omitempty"`
}

type responsesResponse struct {
	ID                string                `json:"id"`
	Model             string                `json:"model"`
	Status            string                `json:"status"`
	Output            []responsesOutputItem `json:"output"`
	Usage             *responsesUsage       `json:"usage"`
	Error             *responsesError       `json:"error"`
	IncompleteDetails *struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
}

type responsesOutputItem struct {
	Type      string                   `json:"type"`
	Role      string                   `json:"role"`
	Content   []responsesOutputContent `json:"content"`
	CallID    string                   `json:"call_id"`
	Name      string                   `json:"name"`
	Arguments string                   `json:"arguments"`
}

type responsesOutputContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type responsesUsage struct {
	InputTokens        int `json:"input_tokens"`
	OutputTokens       int `json:"output_tokens"`
	InputTokensDetails struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"input_tokens_details"`
	OutputTokensDetails struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
}

type responsesError struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    any    `json:"code"`
}

func (u responsesUsage) tokenUsage() types.TokenUsage {
	return types.TokenUsage{
		PromptTokens:         u.InputTokens,
		CompletionTokens:     u.OutputTokens,
		TotalTokens:          u.InputTokens + u.OutputTokens,
		PromptCacheHitTokens: u.InputTokensDetails.CachedTokens,
		ReasoningTokens:      u.OutputTokensDetails.ReasoningTokens,
	}
}

// Chat sends one request and returns the aggregated answer.
//
// The response protocol is aggregated server-side even when `stream` is set on
// the profile: the Agent loop needs the complete answer to decide on tool calls,
// and a second streaming implementation would be a second parser to keep correct
// for no behaviour the engine can use.
func (p *ResponsesProvider) Chat(ctx context.Context, messages []types.Message, tools []types.JSONSchema, config types.ModelConfig) (*types.ChatResponse, error) {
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

	req, err := p.buildRequest(ctx, modelName, messages, tools, effective)
	if err != nil {
		return nil, err
	}

	var wire responsesResponse
	if err := p.post(ctx, effective, req, &wire); err != nil {
		// strict mode needs a schema provider-side validation accepts; its
		// rejection is a schema complaint, not a failure of the call, so retry
		// once in best-effort mode and stop sending the flag to this provider.
		if hasStrictResponsesTools(req) && isStrictSchemaRejection(err) {
			p.strictToolsDisabled.Store(true)
			req = withoutStrictResponsesTools(req)
			wire = responsesResponse{}
			if retryErr := p.post(ctx, effective, req, &wire); retryErr == nil {
				return withModel(convertResponsesResponse(wire), modelName), nil
			} else {
				err = retryErr
			}
		}
		return nil, fmt.Errorf("openai responses: %w", err)
	}
	return withModel(convertResponsesResponse(wire), modelName), nil
}

// ChatStream keeps the ModelProvider contract: the answer is complete already, so
// it is delivered as one chunk.
func (p *ResponsesProvider) ChatStream(ctx context.Context, messages []types.Message, tools []types.JSONSchema, config types.ModelConfig) (<-chan types.ChatChunk, error) {
	resp, err := p.Chat(ctx, messages, tools, config)
	if err != nil {
		return nil, err
	}
	ch := make(chan types.ChatChunk, 1)
	ch <- types.ChatChunk{Text: resp.Text, Reasoning: resp.Reasoning, Finished: true}
	close(ch)
	return ch, nil
}

func (p *ResponsesProvider) buildRequest(
	ctx context.Context,
	modelName string,
	messages []types.Message,
	tools []types.JSONSchema,
	effective types.ModelConfig,
) (responsesRequest, error) {
	input, instructions, err := p.convertMessages(ctx, messages)
	if err != nil {
		return responsesRequest{}, err
	}

	strict := profileAllowsStrictTools(p.profile) && !p.strictToolsDisabled.Load()
	req := responsesRequest{
		Model:        modelName,
		Input:        input,
		Instructions: instructions,
		Tools:        convertResponsesTools(tools, strict),
	}
	if effective.MaxOutputTokens != nil && *effective.MaxOutputTokens > 0 {
		req.MaxOutputTokens = effective.MaxOutputTokens
	}

	if effective.Temperature != nil {
		req.Temperature = effective.Temperature
	}
	if effective.TopP != nil {
		req.TopP = effective.TopP
	}
	if effective.Reasoning != nil {
		if effort := strings.TrimSpace(effective.Reasoning.Effort); effort != "" {
			req.Reasoning = &responsesReasoning{Effort: effort}
		}
	}
	return req, nil
}

// convertMessages splits the transcript into the two places the Responses API
// expects it: system text becomes `instructions`, everything else becomes input
// items, and a tool result becomes its own item type.
func (p *ResponsesProvider) convertMessages(ctx context.Context, messages []types.Message) ([]responsesInputItem, string, error) {
	input := make([]responsesInputItem, 0, len(messages))
	var instructions []string

	for _, msg := range messages {
		switch msg.Role {
		case "system", "developer":
			text := strings.TrimSpace(msg.Content)
			if text != "" {
				instructions = append(instructions, text)
			}
			continue
		case "tool":
			input = append(input, responsesInputItem{
				Type:   "function_call_output",
				CallID: msg.ToolCallID,
				Output: msg.Content,
			})
			continue
		}

		// An assistant turn that called a tool carries the calls, not the results:
		// the API requires each function_call to be present before its output, and
		// this transcript role is the only place the call arguments exist.
		if msg.Role == "assistant" {
			for _, call := range msg.ToolCalls {
				arguments := "{}"
				if len(call.Arguments) > 0 {
					if encoded, marshalErr := json.Marshal(call.Arguments); marshalErr == nil {
						arguments = string(encoded)
					}
				}
				input = append(input, responsesInputItem{
					Type:      "function_call",
					CallID:    call.ID,
					Name:      call.Name,
					Arguments: arguments,
				})
			}
		}

		content, err := p.convertContent(ctx, msg)
		if err != nil {
			return nil, "", err
		}
		if len(content) == 0 {
			continue
		}
		role := msg.Role
		if role == "" {
			role = "user"
		}
		input = append(input, responsesInputItem{Role: role, Content: content})
	}
	return input, strings.Join(instructions, "\n\n"), nil
}

func (p *ResponsesProvider) convertContent(ctx context.Context, msg types.Message) ([]responsesContent, error) {
	content := make([]responsesContent, 0, len(msg.Parts)+1)
	if strings.TrimSpace(msg.Content) != "" {
		content = append(content, responsesContent{Type: "input_text", Text: msg.Content})
	}
	for _, part := range msg.Parts {
		if part.Media == nil {
			if part.Text != "" {
				content = append(content, responsesContent{Type: "input_text", Text: part.Text})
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
			url := payload.URL
			if url == "" {
				url = dataURL(part.Media.MIMEType, payload.Data)
			}
			content = append(content, responsesContent{Type: "input_image", ImageURL: url})
		case "document", "file":
			if !capabilityEnabled(p.profile.SupportsDocuments, true) {
				return nil, unsupportedAttachment(part.Media, modelName(p.profile))
			}
			payload, err := resolveMediaPayload(ctx, p.media, *part.Media)
			if err != nil {
				return nil, err
			}
			// A text attachment goes in as text here too: input_file would work,
			// but the model reads a .txt better as the text it is, and all three
			// protocols then behave the same way for the same file.
			inlined, ok, inlineErr := inlineDocumentText(part.Media, payload, p.profile)
			if inlineErr != nil {
				return nil, inlineErr
			}
			if ok {
				content = append(content, responsesContent{Type: "input_text", Text: inlined})
				continue
			}
			// The API accepts the file inline (input_file) and reads it itself;
			// there is no remote-URL form, so a resolved URL is a contract error
			// rather than something to send and hope for.
			if payload.URL != "" {
				return nil, fmt.Errorf("file content for the Responses API requires inline bytes, not a URL")
			}
			content = append(content, responsesContent{
				Type:     "input_file",
				Filename: part.Media.Name,
				FileData: dataURL(part.Media.MIMEType, payload.Data),
			})
		default:
			// Audio and video have no input type on this API; dropping one would
			// change what the model was asked.
			return nil, unsupportedMedia(kind)
		}
	}
	return content, nil
}

func convertResponsesTools(tools []types.JSONSchema, strict bool) []responsesTool {
	if len(tools) == 0 {
		return nil
	}
	out := make([]responsesTool, 0, len(tools))
	for _, tool := range tools {
		if strings.TrimSpace(tool.Name) == "" {
			continue
		}
		parameters := map[string]any{
			"type":       "object",
			"properties": tool.Properties,
		}
		if len(tool.Required) > 0 {
			parameters["required"] = tool.Required
		}
		out = append(out, responsesTool{
			Type:        "function",
			Name:        tool.Name,
			Description: tool.Description,
			Parameters:  parameters,
			Strict:      strict,
		})
	}
	return out
}

// hasStrictResponsesTools reports whether any tool in the request asks for
// strict mode.
func hasStrictResponsesTools(req responsesRequest) bool {
	for _, tool := range req.Tools {
		if tool.Strict {
			return true
		}
	}
	return false
}

// withoutStrictResponsesTools clears strict on every tool so a provider that
// refuses the schema can still serve the request in best-effort mode.
func withoutStrictResponsesTools(req responsesRequest) responsesRequest {
	if len(req.Tools) == 0 {
		return req
	}
	tools := make([]responsesTool, len(req.Tools))
	copy(tools, req.Tools)
	for i := range tools {
		tools[i].Strict = false
	}
	req.Tools = tools
	return req
}

func (p *ResponsesProvider) post(ctx context.Context, effective types.ModelConfig, req responsesRequest, output *responsesResponse) error {
	data, err := json.Marshal(req)
	if err != nil {
		return err
	}
	baseURL := p.baseURL
	if effective.BaseURL != "" {
		baseURL = strings.TrimRight(effective.BaseURL, "/")
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/responses", bytes.NewReader(data))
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
	setRoutingHeaders(httpReq, ctx, p.fallbackSession)
	applyProfileHeaders(httpReq, p.profile, apiKey, req.Model, types.ModelSessionFromContext(ctx))

	resp, err := p.client.Do(httpReq)
	if err != nil {
		if isTimeoutError(err) {
			logging.Warn("model request timeout", withTrace(ctx, map[string]any{"model": req.Model, "error": err.Error()}))
			return types.NewProviderTimeoutError(err)
		}
		return types.NewProviderNetworkError(err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		if isTimeoutError(err) {
			logging.Warn("model response read timeout", withTrace(ctx, map[string]any{"model": req.Model, "error": err.Error()}))
			return types.NewProviderTimeoutError(err)
		}
		return types.NewProviderNetworkError(err)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		var apiErr openAIErrorResponse
		if json.Unmarshal(body, &apiErr) == nil && apiErr.Error.Message != "" {
			return classifyRejection(resp.StatusCode, apiErr.Error.Type, errorCodeString(apiErr.Error.Code), body, resp.Header)
		}
		var wireErr responsesResponse
		if json.Unmarshal(body, &wireErr) == nil && wireErr.Error != nil && wireErr.Error.Message != "" {
			return classifyRejection(resp.StatusCode, wireErr.Error.Type, errorCodeString(wireErr.Error.Code), body, resp.Header)
		}
		return classifyRejection(resp.StatusCode, "", "", body, resp.Header)
	}

	if err := json.Unmarshal(body, output); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	if output.Error != nil && output.Error.Message != "" {
		return fmt.Errorf("%s", output.Error.Message)
	}
	return nil
}

// convertResponsesResponse flattens the output list into the engine's one-shot
// answer: text from message items, tool calls from function_call items.
func convertResponsesResponse(wire responsesResponse) *types.ChatResponse {
	var builder strings.Builder
	toolCalls := make([]types.ToolCall, 0, 2)
	var reasoning strings.Builder

	for _, item := range wire.Output {
		switch item.Type {
		case "reasoning":
			for _, part := range item.Content {
				reasoning.WriteString(part.Text)
			}
		case "function_call":
			arguments := map[string]any{}
			if strings.TrimSpace(item.Arguments) != "" {
				if err := json.Unmarshal([]byte(item.Arguments), &arguments); err != nil {
					// A malformed argument blob is still a tool call the model
					// asked for; passing it through with no arguments lets the
					// tool report the problem instead of the transport eating it.
					arguments = map[string]any{}
				}
			}
			toolCalls = append(toolCalls, types.ToolCall{ID: item.CallID, Name: item.Name, Arguments: arguments})
		default:
			for _, part := range item.Content {
				if part.Type == "output_text" || part.Type == "text" {
					builder.WriteString(part.Text)
				}
			}
		}
	}

	finish := "stop"
	if len(toolCalls) > 0 {
		finish = "tool_calls"
	}
	if wire.Status == "incomplete" && wire.IncompleteDetails != nil && wire.IncompleteDetails.Reason == "max_output_tokens" {
		finish = "length"
	}

	result := &types.ChatResponse{
		Text:         builder.String(),
		Reasoning:    reasoning.String(),
		ToolCalls:    toolCalls,
		FinishReason: finish,
	}
	if wire.Usage != nil {
		result.Usage = wire.Usage.tokenUsage()
	}
	return result
}
