package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/heron-ai/heron-engine/pkg/types"
)

var ErrContextLimit = errors.New("agent context exceeds hard limit")

// defaultSummaryTokenBudget bounds the compaction summary when the manager has
// no configured input capacity to derive one from. Small on purpose: it is a
// recap of what was dropped, not a replacement for the history.
const defaultSummaryTokenBudget = 4096

// ContextManager separates the complete Agent transcript from the bounded
// message list sent to the model. CanonicalMessages is never compacted;
// Messages returns the active model context.
type ContextManager interface {
	AddMessage(message types.Message) error
	Messages() []types.Message
	CanonicalMessages() []types.Message
	RestoreActive(messages []types.Message) error
	SetToolSchemas(schemas []types.JSONSchema)
	EstimateTokens() int
	NeedsCompaction() bool
	Compact(ctx context.Context) error
	CompactForce(ctx context.Context) error
	Reset() error
}

// ContextTokenEstimator is intentionally small so a provider-specific token
// counter can be injected without coupling the Agent runtime to one model
// implementation.
type ContextTokenEstimator interface {
	EstimateMessages(messages []types.Message) int
	EstimateTools(tools []types.JSONSchema) int
}

type MessageContextManager struct {
	mu            sync.RWMutex
	config        types.ContextConfig
	estimator     ContextTokenEstimator
	compactor     Compactor
	canonical     []types.Message
	active        []types.Message
	tools         []types.JSONSchema
	compactions   int
	microcompacts int
	// emitted is how many leading active messages have already gone out in a
	// request. Rewriting one of them changes bytes the provider has cached, so
	// microcompaction only touches the messages after this boundary.
	emitted     int
	compactHook func(summary string, droppedCount int)
	// contextStatusAdvised records that the compaction-lead hint has already
	// gone out in the current cycle, so it is sent once instead of on every
	// request while usage stays in the band.
	contextStatusAdvised bool
}

func NewContextManager(config types.ContextConfig) *MessageContextManager {
	return NewContextManagerWithEstimator(config, defaultContextTokenEstimator{})
}

func NewContextManagerWithEstimator(config types.ContextConfig, estimator ContextTokenEstimator) *MessageContextManager {
	return NewContextManagerWithCompactor(config, estimator, nil)
}

func NewContextManagerWithCompactor(config types.ContextConfig, estimator ContextTokenEstimator, compactor Compactor) *MessageContextManager {
	if estimator == nil {
		estimator = defaultContextTokenEstimator{}
	}
	if compactor == nil {
		compactor = mechanicalCompactor{}
	}
	return &MessageContextManager{
		config:    config.WithDefaults(),
		estimator: estimator,
		compactor: compactor,
	}
}

// ReplaceToolResult rewrites the body of an earlier tool result, keeping its
// call id so the assistant/tool pairing stays valid.
//
// It exists for repeats: a read-only call issued twice with the same arguments
// returns the same bytes, and keeping both copies makes every following request
// pay for them again. The caller replaces the older one with a pointer to the
// newer one.
func (m *MessageContextManager) ReplaceToolResult(toolCallID, content string) bool {
	if m == nil || strings.TrimSpace(toolCallID) == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for index := range m.active {
		if m.active[index].Role != "tool" || m.active[index].ToolCallID != toolCallID {
			continue
		}
		m.active[index].Content = content
		return true
	}
	return false
}

// AddMessage appends one message and compacts when the threshold is crossed.
// It is AddMessageContext without a cancellation scope; callers inside a turn
// pass the turn's context instead, so a compaction cannot outlive the turn.
func (m *MessageContextManager) AddMessage(message types.Message) error {
	return m.AddMessageContext(context.Background(), message)
}

// AddMessageContext is AddMessage with a context that bounds the compaction.
//
// The compaction can call the model (LLM compactor). Running it on a
// context.Background() meant a stalled provider held the manager — and the
// turn waiting on it — past the turn's own deadline, with nothing able to stop
// it. Passing the turn context bounds it.
func (m *MessageContextManager) AddMessageContext(ctx context.Context, message types.Message) error {
	if ctx == nil {
		ctx = context.Background()
	}
	m.mu.Lock()

	message = cloneMessage(message)
	m.canonical = append(m.canonical, cloneMessage(message))
	if message.Role == "tool" {
		message.Content = truncateContextText(message.Content, m.toolOutputLimitChars())
	}

	m.active = append(m.active, message)
	m.applyMicrocompactLocked()

	var (
		summary    string
		dropped    int
		compactErr error
		hardErr    error
	)
	if m.needsCompactionLocked() {
		summary, dropped, compactErr = m.compactLocked(ctx)
	}
	if compactErr == nil && m.exceedsHardLimitLocked() {
		hardErr = fmt.Errorf("%w: estimated %d tokens", ErrContextLimit, m.estimateMessagesLocked())
	}
	hook := m.compactHook
	m.mu.Unlock()

	// Outside the lock: the hook writes a session event, and holding the
	// manager mutex across that append serialised every reader behind disk IO.
	//
	// Dropped groups without a summary still fire: the context lost messages,
	// and a compaction that leaves no trace cannot be replayed or explained
	// afterwards. The summary stays empty in that case, which is the truth of
	// what the model was handed.
	if compactErr == nil && (summary != "" || dropped > 0) && hook != nil {
		hook(summary, dropped)
	}
	if compactErr != nil {
		return compactErr
	}
	return hardErr
}

// MarkRequestEmitted records that every message currently in the active
// context has been sent to the provider. Later microcompaction must not rewrite
// them: the request is only a cache hit while its prefix is byte for byte what
// was already sent.
func (m *MessageContextManager) MarkRequestEmitted() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.emitted = len(m.active)
}

// MarkEmittedCount declares that the next count messages appended are history
// the provider has already seen — a prior turn's transcript being loaded back.
// Their bytes stay untouched too, for the same reason.
func (m *MessageContextManager) MarkEmittedCount(count int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if count > m.emitted {
		m.emitted = count
	}
}

func (m *MessageContextManager) Messages() []types.Message {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return cloneMessages(m.active)
}

func (m *MessageContextManager) CanonicalMessages() []types.Message {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return cloneMessages(m.canonical)
}

func (m *MessageContextManager) RestoreActive(messages []types.Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.active = nil
	for _, message := range messages {
		message = cloneMessage(message)
		if message.Role == "tool" {
			message.Content = truncateContextText(message.Content, m.toolOutputLimitChars())
		}
		m.active = append(m.active, message)
	}
	m.emitted = len(m.active)
	if m.exceedsHardLimitLocked() {
		return fmt.Errorf("%w: estimated %d tokens", ErrContextLimit, m.estimateMessagesLocked())
	}
	return nil
}

func (m *MessageContextManager) SetToolSchemas(schemas []types.JSONSchema) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tools = cloneSchemas(schemas)
}

// DefaultMaxContextImages bounds how many messages carrying image attachments
// stay in the active context. Long visual sessions would otherwise pay for
// every screenshot on every later request.
const DefaultMaxContextImages = 8

// TrimImageHistory replaces the oldest image attachments once the active
// context holds more than max image messages. The messages themselves stay so
// tool_call pairing and message order remain valid; only the attachments become
// a text note. A non-positive max uses DefaultMaxContextImages.
func (m *MessageContextManager) TrimImageHistory(max int) {
	if m == nil {
		return
	}
	if max <= 0 {
		max = DefaultMaxContextImages
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sanitizeImagesLocked(true, max)
}

// SanitizeImages enforces the image policy on the active context: a model that
// does not accept images keeps none, and at most max image messages keep their
// attachments. Dropped attachments become a text note; the messages stay so
// tool_call pairing and order remain valid.
func (m *MessageContextManager) SanitizeImages(acceptImages bool, max int) {
	if m == nil {
		return
	}
	if max <= 0 {
		max = DefaultMaxContextImages
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sanitizeImagesLocked(acceptImages, max)
}

func (m *MessageContextManager) sanitizeImagesLocked(acceptImages bool, max int) {
	withImages := make([]int, 0, len(m.active))
	for index := range m.active {
		if hasImageParts(m.active[index]) {
			withImages = append(withImages, index)
		}
	}
	if !acceptImages {
		for _, index := range withImages {
			m.active[index] = dropImageParts(m.active[index])
		}
		return
	}
	for len(withImages) > max {
		index := withImages[0]
		withImages = withImages[1:]
		m.active[index] = dropImageParts(m.active[index])
	}
}

// contentPartKind resolves one part's media kind the way the model converters
// do: Media.Kind wins, and an empty Kind falls back to the part type.
func contentPartKind(part types.ContentPart) string {
	if part.Media != nil && strings.TrimSpace(part.Media.Kind) != "" {
		return strings.ToLower(strings.TrimSpace(part.Media.Kind))
	}
	return strings.ToLower(strings.TrimSpace(part.Type))
}

func hasImageParts(message types.Message) bool {
	for _, part := range message.Parts {
		if part.Media != nil && contentPartKind(part) == "image" {
			return true
		}
	}
	return false
}

func dropImageParts(message types.Message) types.Message {
	kept := make([]types.ContentPart, 0, len(message.Parts))
	removed := 0
	for _, part := range message.Parts {
		if part.Media != nil && contentPartKind(part) == "image" {
			removed++
			continue
		}
		kept = append(kept, part)
	}
	if removed == 0 {
		return message
	}
	message.Parts = kept
	note := fmt.Sprintf("[%d earlier image(s) omitted to bound context size]", removed)
	if message.Content == "" {
		message.Content = note
	} else {
		message.Content += "\n" + note
	}
	return message
}

func (m *MessageContextManager) ToolSchemaHash() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return hashJSON(m.tools)
}

func (m *MessageContextManager) EstimateTokens() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.estimateMessagesLocked()
}

// UsageRatio is the estimated share of the model's input window this request
// occupies. It is 0 when the window is unknown (MaxInputTokens <= 0): a ratio
// against an unknown denominator is not a fact the model should act on.
func (m *MessageContextManager) UsageRatio() float64 {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.config.MaxInputTokens <= 0 {
		return 0
	}
	return float64(m.estimateMessagesLocked()) / float64(m.config.MaxInputTokens)
}

// CompactionThreshold is the share of the input window at which the engine
// compacts on its own. A caller that warns the model ahead of compaction reads
// it from here so the warning and the compaction cannot drift apart.
func (m *MessageContextManager) CompactionThreshold() float64 {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.config.CompactionThreshold
}

func (m *MessageContextManager) NeedsCompaction() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.needsCompactionLocked()
}

func (m *MessageContextManager) Compact(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	m.mu.Lock()
	summary, dropped, err := m.compactLocked(ctx)
	hook := m.compactHook
	m.mu.Unlock()
	// Outside the lock: the hook writes a session event, and doing that while
	// holding the manager mutex serialised every other reader (Messages, Stats)
	// behind a disk append.
	if err == nil && (summary != "" || dropped > 0) && hook != nil {
		hook(summary, dropped)
	}
	return err
}

// CompactForce performs one deterministic compaction even when the local
// estimator did not cross the configured threshold. It is used by the Agent
// loop after a provider reports that the request is too large.
func (m *MessageContextManager) CompactForce(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	m.mu.Lock()
	summary, dropped, err := m.compactLocked(ctx, true)
	hook := m.compactHook
	m.mu.Unlock()
	if err == nil && (summary != "" || dropped > 0) && hook != nil {
		hook(summary, dropped)
	}
	return err
}

func (m *MessageContextManager) Reset() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.canonical = nil
	m.active = nil
	m.emitted = 0
	m.contextStatusAdvised = false
	return nil
}

// CompactionCount returns the number of active-context compactions performed
// by this manager. It is used for request observability only.
func (m *MessageContextManager) CompactionCount() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.compactions
}

// SetCompactHook installs an optional callback invoked after a compaction that
// changed the active context. It receives the summary that is in effect —
// empty when the dropped groups produced no text, or when the budget trimmed
// the summary away — and the number of dropped message groups. The hook runs
// without the manager lock held, so it may read the manager.
func (m *MessageContextManager) SetCompactHook(hook func(summary string, droppedCount int)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.compactHook = hook
}

// ContextStats describes the bounded context currently sent to the model.
// It is intentionally a summary; callers should not persist full prompt
// contents merely to observe context behavior.
type ContextStats struct {
	MessageCount      int
	EstimatedTokens   int
	CompactionCount   int
	MicrocompactCount int
	CanonicalCount    int
	ToolSchemaCount   int
}

func (m *MessageContextManager) Stats() ContextStats {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return ContextStats{
		MessageCount:      len(m.active),
		EstimatedTokens:   m.estimateMessagesLocked(),
		CompactionCount:   m.compactions,
		MicrocompactCount: m.microcompacts,
		CanonicalCount:    len(m.canonical),
		ToolSchemaCount:   len(m.tools),
	}
}

func (m *MessageContextManager) estimateMessagesLocked() int {
	// Media bytes are resolved only in the provider adapter. They are not
	// prompt text and must never be charged as base64 characters here.
	return m.estimator.EstimateMessages(m.active) + m.estimator.EstimateTools(m.tools)
}

func (m *MessageContextManager) needsCompactionLocked() bool {
	limit := m.compactionLimitTokens()
	return limit > 0 && m.estimateMessagesLocked() > limit
}

func (m *MessageContextManager) exceedsHardLimitLocked() bool {
	limit := m.hardLimitTokens()
	return limit > 0 && m.controllableTokensLocked() > limit
}

// controllableTokensLocked estimates what compaction can actually act on. The
// harness-injected prefix is rebuilt from records, state and mailbox every turn
// and must not be folded away (that would erase who said what), so counting it
// toward the hard limit would fail a turn over content the engine assembled
// itself.
func (m *MessageContextManager) controllableTokensLocked() int {
	controllable := make([]types.Message, 0, len(m.active))
	for _, message := range m.active {
		if message.Injected {
			continue
		}
		controllable = append(controllable, message)
	}
	return m.estimator.EstimateMessages(controllable) + m.estimator.EstimateTools(m.tools)
}

// minCompactionSavingLocked is the smallest saving worth a summarisation call:
// five percent of the input window. Expressed as a share rather than a constant
// so it scales with the model; a window that is mostly harness-injected context
// (which compaction must not fold) simply never reaches it, and the turn relies
// on the hard-limit trims instead of compacting in a loop.
func (m *MessageContextManager) minCompactionSavingLocked() int {
	if m.config.MaxInputTokens <= 0 {
		return 0
	}
	return m.config.MaxInputTokens / 20
}

func (m *MessageContextManager) targetLimitTokens() int {
	return m.ratioTokens(m.config.TargetRatio)
}

func (m *MessageContextManager) compactionLimitTokens() int {
	return m.ratioTokens(m.config.CompactionThreshold)
}

// hardLimitTokens is the most that may be sent: the window minus the room kept
// for the response. It is derived, not configured — a second knob for the same
// boundary could disagree with this one, and the disagreement was invisible
// until a turn failed.
func (m *MessageContextManager) hardLimitTokens() int {
	return m.ratioTokens(m.config.HardLimit())
}

func (m *MessageContextManager) ratioTokens(ratio float64) int {
	if m.config.MaxInputTokens <= 0 || ratio <= 0 {
		return 0
	}
	return int(float64(m.config.MaxInputTokens) * ratio)
}

func (m *MessageContextManager) toolOutputLimitChars() int {
	if m.config.MaxToolOutputChars > 0 {
		return m.config.MaxToolOutputChars
	}
	if m.config.MaxInputTokens > 0 {
		limit := int(float64(m.config.MaxInputTokens) * types.DefaultToolOutputRatio * 4)
		if limit > 0 {
			return limit
		}
	}
	return 64 * 1024
}

// compactLocked rewrites the active context and reports what it dropped. It
// returns the summary that ended up in the context (empty when the dropped
// groups produced none, or when the budget trimmed it away) and the number of
// dropped groups instead of invoking the hook itself: the hook is
// caller-facing state (a session write) and must not run under m.mu. Callers
// hold the lock.
