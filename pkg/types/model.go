package types

import (
	"context"
	"encoding/json"
)

// ModelProvider interface defines the LLM provider contract
type ModelProvider interface {
	Chat(ctx context.Context, messages []Message, tools []JSONSchema, config ModelConfig) (*ChatResponse, error)
	ChatStream(ctx context.Context, messages []Message, tools []JSONSchema, config ModelConfig) (<-chan ChatChunk, error)
}

// MediaResolver loads a durable media reference when a provider is about to
// construct its wire request. Runtime state keeps metadata and a storage
// reference; providers resolve bytes at the last possible moment.
type MediaResolver interface {
	ResolveMedia(ctx context.Context, attachment MediaAttachment) ([]byte, error)
}

// MediaStore persists inbound attachments and resolves durable references.
// Large inline payloads must not be written to session events/checkpoints.
type MediaStore interface {
	Store(ctx context.Context, attachment MediaAttachment) (MediaAttachment, error)
	MediaResolver
}

// MediaResolverSetter is implemented by providers (or a provider router)
// that can resolve durable media references while constructing a request.
type MediaResolverSetter interface {
	SetMediaResolver(resolver MediaResolver)
}

// ContentPart is the provider-neutral representation of one message part.
// Text remains a fast path; non-text content is represented by Media.
type ContentPart struct {
	Type  string           `json:"type" yaml:"type"`
	Text  string           `json:"text,omitempty" yaml:"text,omitempty"`
	Media *MediaAttachment `json:"media,omitempty" yaml:"media,omitempty"`
}

// MarshalJSON emits common provider-neutral content blocks in a CLI-friendly
// shape. Incoming wire formats remain accepted by internal/media.
func (p ContentPart) MarshalJSON() ([]byte, error) {
	type alias ContentPart
	if p.Media == nil {
		return json.Marshal(alias(p))
	}
	out := map[string]any{
		"type": p.Type,
	}
	media := *p.Media
	switch p.Type {
	case "image", "audio", "video":
		source := map[string]any{"type": media.SourceType}
		if media.ID != "" {
			source["id"] = media.ID
		}
		if media.Name != "" {
			source["name"] = media.Name
		}
		if media.MIMEType != "" {
			source["media_type"] = media.MIMEType
		}
		if media.SizeBytes > 0 {
			source["size_bytes"] = media.SizeBytes
		}
		if media.DataBase64 != "" {
			source["data"] = media.DataBase64
		}
		if media.URL != "" {
			source["url"] = media.URL
		}
		if media.Path != "" {
			source["path"] = media.Path
		}
		if media.StorageRef != "" {
			source["storage_ref"] = media.StorageRef
		}
		if media.SHA256 != "" {
			source["sha256"] = media.SHA256
		}
		out["source"] = source
	case "document", "file":
		file := map[string]any{}
		if media.ID != "" {
			file["id"] = media.ID
		}
		if media.Name != "" {
			file["filename"] = media.Name
		}
		if media.SizeBytes > 0 {
			file["size_bytes"] = media.SizeBytes
		}
		if media.DataBase64 != "" {
			file["file_data"] = media.DataBase64
		}
		if media.Path != "" {
			file["path"] = media.Path
		}
		if media.URL != "" {
			file["url"] = media.URL
		}
		if media.MIMEType != "" {
			file["mime_type"] = media.MIMEType
		}
		if media.SourceType != "" {
			file["source_type"] = media.SourceType
		}
		if media.StorageRef != "" {
			file["storage_ref"] = media.StorageRef
		}
		if media.SHA256 != "" {
			file["sha256"] = media.SHA256
		}
		out["file"] = file
	default:
		out["media"] = media
	}
	return json.Marshal(out)
}

// UnmarshalJSON accepts the same provider-neutral shape emitted by
// MarshalJSON as well as the internal {"media": ...} representation. This is
// required for Flow/session/checkpoint replay to retain durable media refs.
func (p *ContentPart) UnmarshalJSON(data []byte) error {
	var raw struct {
		Type   string           `json:"type"`
		Text   string           `json:"text"`
		Media  *MediaAttachment `json:"media"`
		Source json.RawMessage  `json:"source"`
		File   json.RawMessage  `json:"file"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}

	result := ContentPart{Type: raw.Type, Text: raw.Text, Media: raw.Media}
	if result.Media == nil && len(raw.Source) > 0 && string(raw.Source) != "null" {
		var source struct {
			Type       string `json:"type"`
			ID         string `json:"id"`
			Name       string `json:"name"`
			MediaType  string `json:"media_type"`
			MIMEType   string `json:"mime_type"`
			SizeBytes  int64  `json:"size_bytes"`
			Data       string `json:"data"`
			URL        string `json:"url"`
			Path       string `json:"path"`
			StorageRef string `json:"storage_ref"`
			SHA256     string `json:"sha256"`
		}
		if err := json.Unmarshal(raw.Source, &source); err != nil {
			return err
		}
		result.Media = &MediaAttachment{
			ID:         source.ID,
			Name:       source.Name,
			MIMEType:   firstNonEmpty(source.MediaType, source.MIMEType),
			Kind:       raw.Type,
			SizeBytes:  source.SizeBytes,
			SHA256:     source.SHA256,
			SourceType: source.Type,
			URL:        source.URL,
			Path:       source.Path,
			StorageRef: source.StorageRef,
			DataBase64: source.Data,
		}
	}
	if result.Media == nil && len(raw.File) > 0 && string(raw.File) != "null" {
		var file struct {
			Type       string `json:"type"`
			ID         string `json:"id"`
			Filename   string `json:"filename"`
			Name       string `json:"name"`
			MIMEType   string `json:"mime_type"`
			SizeBytes  int64  `json:"size_bytes"`
			FileData   string `json:"file_data"`
			URL        string `json:"url"`
			Path       string `json:"path"`
			SourceType string `json:"source_type"`
			StorageRef string `json:"storage_ref"`
			SHA256     string `json:"sha256"`
		}
		if err := json.Unmarshal(raw.File, &file); err != nil {
			return err
		}
		result.Media = &MediaAttachment{
			ID:         file.ID,
			Name:       firstNonEmpty(file.Filename, file.Name),
			MIMEType:   file.MIMEType,
			Kind:       raw.Type,
			SizeBytes:  file.SizeBytes,
			SHA256:     file.SHA256,
			SourceType: file.SourceType,
			URL:        file.URL,
			Path:       file.Path,
			StorageRef: file.StorageRef,
			DataBase64: file.FileData,
		}
	}
	if result.Media != nil && result.Media.Kind == "" {
		result.Media.Kind = result.Type
	}
	*p = result
	return nil
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// MediaAttachment is durable metadata for an uploaded or referenced object.
// DataBase64 is accepted at API boundaries and cleared after persistence.
type MediaAttachment struct {
	ID         string `json:"id,omitempty" yaml:"id,omitempty"`
	Name       string `json:"name,omitempty" yaml:"name,omitempty"`
	MIMEType   string `json:"mime_type,omitempty" yaml:"mime_type,omitempty"`
	Kind       string `json:"kind,omitempty" yaml:"kind,omitempty"`
	SizeBytes  int64  `json:"size_bytes,omitempty" yaml:"size_bytes,omitempty"`
	SHA256     string `json:"sha256,omitempty" yaml:"sha256,omitempty"`
	SourceType string `json:"source_type,omitempty" yaml:"source_type,omitempty"` // path | url | base64 | stored
	Path       string `json:"path,omitempty" yaml:"path,omitempty"`
	URL        string `json:"url,omitempty" yaml:"url,omitempty"`
	StorageRef string `json:"storage_ref,omitempty" yaml:"storage_ref,omitempty"`
	DataBase64 string `json:"data_base64,omitempty" yaml:"data_base64,omitempty"`
}

// ModelProfile describes the capabilities and defaults advertised for one
// model by the global .agents/models.json registry. Optional generation
// values are pointers so "not declared" is different from an explicit zero.
type ModelProfile struct {
	// ID is the model identifier sent to the API (the wire `model` field).
	// When empty, providers fall back to Name for backwards compatibility.
	ID string `json:"id,omitempty"`
	// Name is the display and unique match key: agents reference it via
	// `model: xxx` and the router indexes profiles/providers by it.
	Name      string `json:"name,omitempty"`
	Provider  string `json:"provider,omitempty"`
	Protocol  string `json:"protocol,omitempty"`
	BaseURL   string `json:"base_url,omitempty"`
	ModelsURL string `json:"models_url,omitempty"`
	APIKey    string `json:"api_key,omitempty"`

	// Headers are extra request headers for gateways that ask for their own.
	// Providers set what the protocol requires (Authorization, Content-Type,
	// anthropic-version); everything else varies by platform — a routing
	// session, a referer, a tenant id — and belongs in configuration rather
	// than in an adapter. Placeholders: {{session_id}}, {{api_key}}, {{model}}.
	Headers map[string]string `json:"headers,omitempty" yaml:"headers,omitempty"`

	MaxAllowedSize  int `json:"maxAllowedSize,omitempty"`
	MaxInputTokens  int `json:"maxInputTokens,omitempty"`
	MaxOutputTokens int `json:"maxOutputTokens,omitempty"`
	MaxTokens       int `json:"max_tokens,omitempty"` // Deprecated registry alias.

	// Stream indicates the provider requires/supports streaming calls. When
	// true, OpenAIProvider.Chat issues a streaming request and aggregates the
	// SSE chunks into a single ChatResponse.
	Stream bool `json:"stream,omitempty"`

	Temperature       *float64         `json:"temperature,omitempty"`
	TopP              *float64         `json:"top_p,omitempty"`
	TopK              *int             `json:"top_k,omitempty"`
	RepetitionPenalty *float64         `json:"repetition_penalty,omitempty"`
	OnlyReasoning     bool             `json:"onlyReasoning,omitempty"`
	Reasoning         *ReasoningConfig `json:"reasoning,omitempty"`

	SupportsImages    *bool `json:"supportsImages,omitempty"`
	SupportsAudio     *bool `json:"supportsAudio,omitempty"`
	SupportsVideo     *bool `json:"supportsVideo,omitempty"`
	SupportsDocuments *bool `json:"supportsDocuments,omitempty"`
	SupportsReasoning *bool `json:"supportsReasoning,omitempty"`
	// ReasoningEfforts lists the effort values this model accepts, in the order a
	// picker should offer them. Empty means "not declared": callers fall back to a
	// generic set instead of refusing to configure anything, because most models
	// in the wild never announce this.
	ReasoningEfforts          []string `json:"reasoning_efforts,omitempty" yaml:"reasoning_efforts,omitempty"`
	SupportsToolCall          *bool    `json:"supportsToolCall,omitempty"`
	SupportsTemperature       *bool    `json:"supportsTemperature,omitempty"`
	SupportsTopP              *bool    `json:"supportsTopP,omitempty"`
	SupportsTopK              *bool    `json:"supportsTopK,omitempty"`
	SupportsRepetitionPenalty *bool    `json:"supportsRepetitionPenalty,omitempty"`
	SupportsStructuredOutput  *bool    `json:"supportsStructuredOutput,omitempty"`

	// Fallback is an ordered list of alternative model names to try when this
	// model fails with a retryable error (rate limit, 5xx, timeout, network).
	Fallback []string `json:"fallback,omitempty" yaml:"fallback,omitempty"`
	// CooldownSeconds is how long a failed model is skipped as a passive
	// fallback before it is retried. 0 means the default (600s).
	CooldownSeconds int `json:"cooldown_seconds,omitempty" yaml:"cooldown_seconds,omitempty"`

	// PromptCache enables explicit Anthropic cache_control breakpoints on the
	// system prompt and the last tool definition. Default false keeps the
	// request body byte-identical to the previous wire shape.
	PromptCache bool `json:"prompt_cache,omitempty"`

	// ProviderRef names the providers[] template this profile inherits
	// base_url/api_key/protocol from. Empty means the profile is
	// self-contained, which is how every models.json written before
	// providers[] existed keeps working unchanged.
	ProviderRef string `json:"provider_ref,omitempty" yaml:"provider_ref,omitempty"`
}

// ProviderTemplate holds the connection settings one provider shares across
// every model it serves.
//
// Why a separate section instead of repeating base_url/api_key on each model:
// discovery is a provider-level operation — one request returns a whole
// catalog — so hanging models_url off individual models would mean either N
// duplicated requests or an arbitrary "first model wins" rule. Static profiles
// opt in by naming the template in provider_ref; profiles that keep writing
// their own base_url are unaffected.
type ProviderTemplate struct {
	// Name is the reference key used by ModelProfile.ProviderRef.
	Name string `json:"name"`
	// Protocol is openai_chat (default) or anthropic_messages.
	Protocol string `json:"protocol,omitempty"`
	// BaseURL is the provider API root; requests are sent to
	// BaseURL + "/chat/completions".
	BaseURL string `json:"base_url,omitempty"`
	// APIKey supports ${ENV_VAR} like a ModelProfile's api_key.
	APIKey string `json:"api_key,omitempty"`
	// Headers are inherited by every profile that names this template. A
	// profile's own headers merge over them, key by key, so a template can
	// carry what the whole provider needs and one model can add its own.
	Headers map[string]string `json:"headers,omitempty"`

	// Discovery enables the provider's /models catalog. Nil or
	// Enabled=false means static only.
	Discovery *DiscoveryPolicy `json:"discovery,omitempty"`
}

// DiscoveryPolicy controls how a provider's model catalog is fetched, cached
// and filtered into registry profiles.
//
// Filters are applied on every start rather than at fetch time, so a cached
// catalog can be re-interpreted after editing include/exclude/overrides without
// waiting for the cache to expire or paying another request.
type DiscoveryPolicy struct {
	Enabled bool `json:"enabled,omitempty"`
	// ModelsURL is the catalog endpoint. Empty derives BaseURL + "/models",
	// which is only right for providers whose catalog sits next to the API
	// root; a gateway with a split path (opencode serves
	// /inference/v1/models for a /inference/openai/v1 base) must set it.
	ModelsURL string `json:"models_url,omitempty"`
	// TimeoutMS bounds one catalog request. 0 means 5000.
	TimeoutMS int `json:"timeout_ms,omitempty"`
	// CacheTTLSeconds is how long a fetched catalog is reused. 0 means the
	// default (86400); -1 means never cache.
	CacheTTLSeconds int `json:"cache_ttl_seconds,omitempty"`
	// OnError is static_only (default) or fail. static_only keeps the engine
	// bootable when a provider catalog is unreachable; fail makes a broken
	// discovery configuration visible at startup.
	OnError string `json:"on_error,omitempty"`
	// Include/Exclude are globs matched against the catalog id. Exclude wins.
	Include []string `json:"include,omitempty"`
	Exclude []string `json:"exclude,omitempty"`
	// RequireToolCall defaults to true: a model that cannot call tools cannot
	// run an agent, and registering it only produces a runtime failure later.
	RequireToolCall *bool `json:"require_tool_call,omitempty"`
	// MinInputTokens drops catalog entries below this context budget.
	MinInputTokens int `json:"min_input_tokens,omitempty"`
	// MaxModels caps how many entries one provider contributes. 0 means 64.
	MaxModels int `json:"max_models,omitempty"`
	// NamePrefix is prepended to the discovered name (not the wire id), so two
	// providers serving the same model id stay distinguishable.
	NamePrefix string `json:"name_prefix,omitempty"`
	// Defaults are applied to every discovered entry before Overrides.
	Defaults *ModelProfile `json:"defaults,omitempty"`
	// Overrides patches individual catalog entries, keyed by catalog id.
	Overrides map[string]ModelProfile `json:"overrides,omitempty"`
}

// Message represents a chat message
// ContinuePrompt closes an Agent turn that has no input of its own: a turn
// started only to let the model act on something already in its conversation.
// It is a placeholder, not a question, and a consumer that recognises it must
// not treat it as new input.
const ContinuePrompt = "Continue from the state above. There is no new user message: this is an engine wake-up, and earlier user instructions still apply."

// BlockTypeHarnessReminder stamps the message that carries the per-turn
// harness context (turn origin, knowledge pointer, outstanding tasks). The
// marker is persisted, unlike Injected, which is runtime-only: the next turn
// needs to find the previous copy and replace it instead of appending a second
// one. Without it a rebuilt block whose text changes per turn — the task list
// carries how long each task has been running — never matches the content-hash
// dedup and stacks up in the conversation.
const BlockTypeHarnessReminder = "harness_reminder"

type Message struct {
	ID         string        `json:"id,omitempty"`
	RoundNum   int           `json:"round_num,omitempty"`
	CallID     string        `json:"call_id,omitempty"`
	TeamID     string        `json:"team_id,omitempty"`
	Role       string        `json:"role"`
	Content    string        `json:"content"`
	Parts      []ContentPart `json:"parts,omitempty"`
	ToolCalls  []ToolCall    `json:"tool_calls,omitempty"`
	ToolCallID string        `json:"tool_call_id,omitempty"`
	ToolName   string        `json:"tool_name,omitempty"`
	CreatedAt  string        `json:"created_at,omitempty"`
	// Injected marks a message the harness assembled for this turn (user input,
	// a collaborator's output, memory, knowledge) rather than something the
	// model produced. Compaction must not fold these into a summary: they are
	// rebuilt from source every turn, and folding them would erase who said
	// what. Runtime-only, never persisted.
	Injected bool `json:"-"`
	// BlockType names the harness block this message carries, if any. Unlike
	// Injected it is persisted, which is what lets a later turn recognise and
	// replace the previous copy of a rebuilt block.
	BlockType string `json:"block_type,omitempty"`
}

// ToolCall represents an LLM tool call request
type ToolCall struct {
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
}

// ChatResponse represents an LLM chat response
type ChatResponse struct {
	Text         string     `json:"text"`
	Reasoning    string     `json:"reasoning,omitempty"`
	FinishReason string     `json:"finish_reason,omitempty"`
	ToolCalls    []ToolCall `json:"tool_calls,omitempty"`
	Usage        TokenUsage `json:"usage"`
	// Model is the actual model name that produced this response. It may
	// differ from the configured primary model when fallback was triggered.
	Model string `json:"model,omitempty"`
}

// ChatChunk represents a streaming chat response chunk
type ChatChunk struct {
	Text      string `json:"text"`
	Reasoning string `json:"reasoning,omitempty"`
	Finished  bool   `json:"finished"`
}

// TokenUsage tracks token consumption
type TokenUsage struct {
	PromptTokens             int `json:"prompt_tokens"`
	CompletionTokens         int `json:"completion_tokens"`
	ReasoningTokens          int `json:"reasoning_tokens,omitempty"`
	TotalTokens              int `json:"total_tokens"`
	PromptCacheHitTokens     int `json:"prompt_cache_hit_tokens,omitempty"`
	PromptCacheMissTokens    int `json:"prompt_cache_miss_tokens,omitempty"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens,omitempty"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens,omitempty"`
	// CacheReported records whether the provider actually reported cache
	// counters. False with all counters zero means "not reported", which is
	// different from a reported zero-hit (0%). Aggregates keep it true only
	// when every contributor reported (AND).
	CacheReported bool `json:"cache_reported,omitempty"`
}

// CacheHitTokens is how much of PromptTokens the provider served from its
// prompt cache.
//
// Providers name the same fact differently: OpenAI-compatible gateways report
// prompt_cache_hit_tokens, Anthropic-compatible ones cache_read_input_tokens,
// and at least one gateway in use reports both for a single request. The larger
// of the two is the only reading that is right in all three cases — summing
// would double count the gateway that reports both, which is exactly what a
// "cache hit rate" number must not do.
func (u TokenUsage) CacheHitTokens() int {
	if u.CacheReadInputTokens > u.PromptCacheHitTokens {
		return u.CacheReadInputTokens
	}
	return u.PromptCacheHitTokens
}

// Empty reports whether no token count has been recorded yet.
func (u TokenUsage) Empty() bool {
	return u.PromptTokens == 0 &&
		u.CompletionTokens == 0 &&
		u.ReasoningTokens == 0 &&
		u.TotalTokens == 0 &&
		u.PromptCacheHitTokens == 0 &&
		u.PromptCacheMissTokens == 0 &&
		u.CacheReadInputTokens == 0 &&
		u.CacheCreationInputTokens == 0 &&
		!u.CacheReported
}

// Accumulate folds other into u field by field. CacheReported follows AND
// across contributors: an aggregate counts as reported only when every
// contributor reported, and an empty accumulator takes the first one's flag.
func (u *TokenUsage) Accumulate(other TokenUsage) {
	if u == nil || other.Empty() {
		return
	}
	if u.Empty() {
		u.CacheReported = other.CacheReported
	} else {
		u.CacheReported = u.CacheReported && other.CacheReported
	}
	u.PromptTokens += other.PromptTokens
	u.CompletionTokens += other.CompletionTokens
	u.ReasoningTokens += other.ReasoningTokens
	u.TotalTokens += other.TotalTokens
	u.PromptCacheHitTokens += other.PromptCacheHitTokens
	u.PromptCacheMissTokens += other.PromptCacheMissTokens
	u.CacheReadInputTokens += other.CacheReadInputTokens
	u.CacheCreationInputTokens += other.CacheCreationInputTokens
}

// CacheHitRate returns the prompt-cache hit size as a percentage of
// PromptTokens (0-100, clamped) and whether the provider reported cache
// counters at all. Legacy records predate CacheReported: any non-zero cache
// counter counts as reported.
func (u TokenUsage) CacheHitRate() (float64, bool) {
	hit := u.CacheHitTokens()
	reported := u.CacheReported || hit > 0 || u.CacheCreationInputTokens > 0 || u.PromptCacheHitTokens > 0
	if !reported || u.PromptTokens <= 0 {
		return 0, false
	}
	rate := float64(hit) / float64(u.PromptTokens) * 100
	if rate > 100 {
		rate = 100
	}
	if rate < 0 {
		rate = 0
	}
	return rate, true
}

// DiscoverySnapshot reports one provider's catalog as the configuration page
// shows it.
//
// It exists so the page can distinguish "the provider offers these models" from
// "this deployment registers these models": a list of registered names alone
// cannot explain why a model the provider lists is missing, which is the
// question discovery raises the moment it is switched on.
type DiscoverySnapshot struct {
	Provider  string `json:"provider"`
	Source    string `json:"source"`
	ModelsURL string `json:"models_url,omitempty"`
	Fetched   int    `json:"fetched"`
	Kept      int    `json:"kept"`
	// Dropped counts the entries each filter rejected, keyed by reason.
	Dropped   map[string]int `json:"dropped,omitempty"`
	Error     string         `json:"error,omitempty"`
	ElapsedMS int64          `json:"elapsed_ms"`
	Catalog   []CatalogModel `json:"catalog,omitempty"`
}

// CatalogModel is one entry of a provider catalog.
type CatalogModel struct {
	ID string `json:"id"`
	// Type and APIFamily are what decide whether this entry could be registered
	// at all: only chat models on a protocol the engine speaks become profiles.
	Type      string `json:"type,omitempty"`
	APIFamily string `json:"api_family,omitempty"`
	// FamilyBaseURL is the endpoint this family is served under. It is what a
	// tool needs in order to call a non-chat surface: those models are not
	// registered as chat profiles, so their endpoint cannot be read from one.
	FamilyBaseURL string `json:"family_base_url,omitempty"`
	ContextTokens int    `json:"context_tokens,omitempty"`
	OutputTokens  int    `json:"output_tokens,omitempty"`
	ToolCall      *bool  `json:"tool_call,omitempty"`
	// Cost is what the provider charges, in USD per one million tokens. Nil when
	// the provider published no price for this entry — which is not the same as
	// free, so the page says "未公布" rather than "$0".
	Cost *ModelCost `json:"cost,omitempty"`
}

// ModelCost is the price list of one model, in the shape providers publish:
// per million tokens, split by modality and direction.
type ModelCost struct {
	Text *ModelTextCost `json:"text,omitempty"`
}

type ModelTextCost struct {
	Input  *ModelTokenPrice `json:"input,omitempty"`
	Output *ModelTokenPrice `json:"output,omitempty"`
}

type ModelTokenPrice struct {
	Price float64 `json:"price"`
	// CacheRead is the discounted price for a cache hit on input tokens.
	CacheRead float64 `json:"cache_read,omitempty"`
	// Overrides raise the price once the request grows past a context size.
	Overrides []ModelCostOverride `json:"overrides,omitempty"`
}

type ModelCostOverride struct {
	WhenContextGT int     `json:"when_context_gt,omitempty"`
	Price         float64 `json:"price"`
	CacheRead     float64 `json:"cache_read,omitempty"`
}

// CapabilityModel is a non-chat model a tool can call: an image generator, a
// decision model, an embedding model.
//
// They are deliberately not ModelProfiles. A profile is something an agent can
// hold a conversation with, and registering a video model as one produces a
// configuration that fails on the first turn. A capability is addressed by a
// tool that knows the shape of that call instead.
type CapabilityModel struct {
	// Name is the catalog id, which is what a tool's config names.
	Name string `json:"name"`
	// Type is the catalog classification: image, decision, embedding, video,
	// realtime, transcription.
	Type string `json:"type"`
	// APIFamily is the wire surface: images, systemone, embeddings, videos.
	APIFamily string `json:"api_family"`
	BaseURL   string `json:"base_url"`
	// APIKey is the provider credential. It never reaches a page or a log.
	APIKey string `json:"-"`
}

// ImageToolConfig is the settings.json tools.image section.
type ImageToolConfig struct {
	// Enabled turns the Image tool on. Off by default: every call costs money at
	// the provider, and a tool that spends money should be asked for.
	Enabled bool `json:"enabled"`
	// Model names a capability model. Empty means "the first image model the
	// catalog offers", which is what most deployments want.
	Model string `json:"model,omitempty"`
	Size  string `json:"size,omitempty"`
	// Quality and Format are passed through when set. Empty means the provider's
	// own default, which is the only value that stays correct as models change.
	Quality string `json:"quality,omitempty"`
	Format  string `json:"format,omitempty"`
	// TimeoutMS bounds one generation, including the wait. Default 120000.
	TimeoutMS int `json:"timeout_ms,omitempty"`
}

// SpeechToolConfig is the settings.json tools.speech section: text-to-speech.
//
// It carries its own endpoint and key instead of resolving a model from the
// catalog, because speech synthesis has no shared model directory — the
// provider's /models lists chat, image and decision models, and a TTS service
// (OpenAI audio, ElevenLabs) is reached by its own path and its own auth header.
type SpeechToolConfig struct {
	Enabled bool `json:"enabled"`
	// Provider selects the wire shape: "openai" (/audio/speech, bearer token) or
	// "elevenlabs" (/text-to-speech/{voice}, xi-api-key). OpenAI's shape is the
	// de facto one: most gateways that offer TTS copy it.
	Provider string `json:"provider,omitempty"`
	BaseURL  string `json:"base_url,omitempty"`
	// APIKey takes a literal or ${ENV_VAR}.
	APIKey string `json:"api_key,omitempty"`
	Model  string `json:"model,omitempty"`
	// Voice is a voice name for openai and a voice id for elevenlabs.
	Voice  string  `json:"voice,omitempty"`
	Format string  `json:"format,omitempty"`
	Speed  float64 `json:"speed,omitempty"`
	// Instructions is delivery guidance; only some models honour it.
	Instructions string `json:"instructions,omitempty"`
	TimeoutMS    int    `json:"timeout_ms,omitempty"`
}

// JudgeToolConfig is the settings.json tools.judge section.
//
// Like the image tool it is off by default: a decision call is billed, and an
// agent that can spend money should be given that ability deliberately.
type JudgeToolConfig struct {
	Enabled bool `json:"enabled"`
	// Model names a capability model of type decision. Empty means the first one
	// the catalog offered.
	Model string `json:"model,omitempty"`
	// NoulThreshold turns P(yes) into yes/no. Default 0.5. A verdict has to be
	// one of two strings because a Route matches on a string, so the probability
	// is collapsed here and the raw value is kept in the answer.
	NoulThreshold float64 `json:"noul_threshold,omitempty"`
	// TimeoutMS bounds one call. Default 30000.
	TimeoutMS int `json:"timeout_ms,omitempty"`
}
