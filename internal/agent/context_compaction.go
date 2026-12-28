package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func (m *MessageContextManager) compactLocked(ctx context.Context, force ...bool) (string, int, error) {
	if err := contextErr(ctx); err != nil {
		return "", 0, err
	}
	forced := len(force) > 0 && force[0]
	if !forced && !m.needsCompactionLocked() {
		if m.exceedsHardLimitLocked() {
			return "", 0, fmt.Errorf("%w: estimated %d tokens", ErrContextLimit, m.estimateMessagesLocked())
		}
		return "", 0, nil
	}

	system, anchor, existingSummary, groups := splitContextLayers(m.active)
	groups = microcompactGroups(groups, len(groups)-types.DefaultRecentMessageGroups, 0, 0, &m.microcompacts)
	prefix := cloneMessages(system)
	prefix = append(prefix, anchor...)
	target := m.targetLimitTokens()
	if target <= 0 {
		target = m.compactionLimitTokens()
	}
	if target <= 0 {
		target = m.hardLimitTokens()
	}

	prefixTokens := m.estimator.EstimateMessages(prefix)
	remaining := target - prefixTokens - m.estimator.EstimateTools(m.tools)
	if remaining < 0 {
		remaining = 0
	}

	var selected []types.Message
	selectedTokens := 0
	dropped := make([][]types.Message, 0)
	// The loop walks newest-first because the budget does (keep the tail), but
	// `dropped` must come out oldest-first: every consumer reads it
	// chronologically — the mechanical summary, the LLM compactor's
	// "Errors / Current Work / Next Step" template, and the message the model
	// finally reads. Prepending reverses the order for free, and unlike a
	// post-hoc reverse it stays correct on the forced branch below, where
	// dropped is filled by appending a prefix of groups.
	for i := len(groups) - 1; i >= 0; i-- {
		if err := contextErr(ctx); err != nil {
			return "", 0, err
		}
		group := groups[i]
		groupTokens := m.estimator.EstimateMessages(group)
		if len(selected) == 0 || selectedTokens+groupTokens <= remaining {
			selected = append(cloneMessages(group), selected...)
			selectedTokens += groupTokens
			continue
		}
		dropped = append([][]types.Message{group}, dropped...)
	}

	if forced && len(dropped) == 0 && len(groups) > types.DefaultRecentMessageGroups {
		keepFrom := len(groups) - types.DefaultRecentMessageGroups
		dropped = append(dropped, groups[:keepFrom]...)
		selected = flattenMessageGroups(groups[keepFrom:])
	}
	if len(dropped) == 0 && len(selected) == 0 {
		dropped = groups
	}
	if len(dropped) == 0 && strings.TrimSpace(existingSummary) == "" && !m.exceedsHardLimitLocked() {
		// Nothing falls outside the budget and there is no summary to shrink, so
		// there is no conversation to summarise. Compact anyway and the manager
		// would pay for a summary call whose only effect is to rewrite the same
		// context. Above the hard limit the trims below are what rescue the
		// request, so that case falls through.
		return "", 0, nil
	}

	// Refuse a compaction that would drop almost nothing. It costs a
	// summarisation call over everything dropped plus a prefix-cache reset, and
	// in exchange the model loses detail it will re-read.
	//
	// A context already past the hard limit still compacts: the trims below are
	// what rescue it, and skipping them would fail the turn.
	if !forced && !m.exceedsHardLimitLocked() {
		droppedTokens := m.estimateMessagesLocked() - prefixTokens - selectedTokens
		if droppedTokens < m.minCompactionSavingLocked() {
			return "", 0, nil
		}
	}

	candidate := cloneMessages(prefix)
	nextSummary, err := m.compactor.Compact(ctx, dropped)
	if err != nil || strings.TrimSpace(nextSummary) == "" {
		nextSummary = buildContextSummary(dropped, 0)
	}
	summary := mergeCompactionSummary(existingSummary, nextSummary)
	if summary != "" {
		// The summary budget follows the same rule as hardLimit below: with no
		// configured capacity `target` is 0, and fitCompactionSummary treats a
		// non-positive budget as "no room", silently dropping the summary
		// while the messages it describes have already been dropped. Fall back
		// to a fixed budget so a compression still hands the model an account
		// of what it lost.
		summaryBudget := target - m.estimator.EstimateTools(m.tools)
		if summaryBudget <= 0 {
			summaryBudget = defaultSummaryTokenBudget
		}
		if compacted := fitCompactionSummary(
			summary,
			prefix,
			m.estimator,
			summaryBudget,
		); compacted != nil {
			candidate = append(candidate, *compacted)
		}
	}
	candidate = append(candidate, selected...)

	hardLimit := m.hardLimitTokens() - m.estimator.EstimateTools(m.tools)
	if hardLimit < 0 {
		hardLimit = 0
	}
	// hardLimit == 0 means the manager has no input capacity to budget
	// against: contextConfig falls back to the provider's MaxInputTokens, and
	// a provider that does not implement ModelContextSizer leaves it at zero.
	// Trimming to a zero limit is not "make it fit" — trimToolMessagesToLimit
	// would empty every tool result and then the summary would be removed
	// too, producing a conversation with the history deleted. This is the path
	// CompactForce takes after a provider reports the prompt is too large, so
	// the degraded outcome is a silently emptied context followed by a retry
	// of the same request. Drop what the window rule selected and keep the
	// rest verbatim instead.
	if hardLimit > 0 {
		if m.estimator.EstimateMessages(candidate) > hardLimit {
			candidate, _ = trimToolMessagesToLimit(candidate, m.estimator, hardLimit)
		}
		if m.estimator.EstimateMessages(candidate) > hardLimit {
			candidate, _ = trimCompactionSummaryToLimit(candidate, m.estimator, hardLimit)
		}
		if m.estimator.EstimateMessages(candidate) > hardLimit && hasCompactionSummary(candidate) {
			// A summary is useful but never more important than preserving the
			// current active messages. Remove its text once more before failing.
			candidate = removeCompactionSummary(candidate)
			candidate, _ = trimToolMessagesToLimit(candidate, m.estimator, hardLimit)
		}
	}

	m.active = candidate
	m.compactions++
	m.contextStatusAdvised = false
	// Compaction rewrites the context, so the cached prefix is gone either way:
	// masking starts over from the rebuilt messages.
	m.emitted = 0
	if m.exceedsHardLimitLocked() {
		return contextSummaryOf(candidate), len(dropped), fmt.Errorf("%w after compaction: estimated %d tokens", ErrContextLimit, m.estimateMessagesLocked())
	}
	return contextSummaryOf(candidate), len(dropped), nil
}

func (m *MessageContextManager) applyMicrocompactLocked() {
	system, anchor, existingSummary, groups := splitContextLayers(m.active)
	before := len(groups) - types.DefaultRecentMessageGroups
	if before <= 0 {
		return
	}
	masked := 0
	for _, group := range groups {
		masked += len(group)
	}
	offset := len(m.active) - masked
	compactedGroups := microcompactGroups(groups, before, offset, m.emitted, &m.microcompacts)
	if m.microcompacts == 0 {
		return
	}

	candidate := cloneMessages(system)
	candidate = append(candidate, anchor...)
	if existingSummary != "" {
		candidate = append(candidate, types.Message{
			Role:    "user",
			Content: appendCompactionSummary("", existingSummary),
		})
	}
	candidate = append(candidate, flattenMessageGroups(compactedGroups)...)
	m.active = candidate
}

// microcompactGroups masks the tool results of the groups before the recent
// window. offset is the active-context index of groups[0][0] and emitted is the
// count of messages already sent: anything below that boundary keeps its bytes,
// so a request stays a cacheable prefix of the one before it.
func microcompactGroups(groups [][]types.Message, before, offset, emitted int, count *int) [][]types.Message {
	if before <= 0 {
		return groups
	}
	result := make([][]types.Message, len(groups))
	position := offset
	for i, group := range groups {
		result[i] = cloneMessages(group)
		for j, message := range result[i] {
			index := position
			position++
			if i >= before || index < emitted || message.Role != "tool" {
				continue
			}
			original := message.Content
			compacted := microcompactToolContent(message.ToolName, original)
			if compacted != original {
				result[i][j].Content = compacted
				if count != nil {
					(*count)++
				}
			}
		}
	}
	return result
}

func flattenMessageGroups(groups [][]types.Message) []types.Message {
	var result []types.Message
	for _, group := range groups {
		result = append(result, cloneMessages(group)...)
	}
	return result
}

func microcompactToolContent(toolName, content string) string {
	if utf8.RuneCountInString(content) <= types.DefaultMicrocompactThresholdChars {
		return content
	}
	limit := types.DefaultMicrocompactMaxChars
	lines := strings.Split(content, "\n")
	if len(lines) <= 4 {
		return truncateContextText(content, limit)
	}
	lineBudget := limit / 120
	if lineBudget < 2 {
		lineBudget = 2
	}
	if lineBudget*2 >= len(lines) {
		return truncateContextText(content, limit)
	}
	head := strings.Join(lines[:lineBudget], "\n")
	tail := strings.Join(lines[len(lines)-lineBudget:], "\n")
	if toolName == "" {
		toolName = "Tool"
	}
	return truncateContextText(
		fmt.Sprintf("[%s result microcompacted]\n%s\n...\n%s", toolName, head, tail),
		limit,
	)
}

func hasCompactionSummary(messages []types.Message) bool {
	for _, message := range messages {
		if message.Role == "user" && strings.Contains(message.Content, compactedContextMarker) {
			return true
		}
	}
	return false
}

// contextSummaryOf returns the compaction summary that is actually present in
// messages, or "" when none is. The text handed to the compactor is not the
// same thing: a later budget step can shorten the summary away entirely (see
// trimCompactionSummaryToLimit and the removeCompactionSummary branch in
// compactLocked), and the dropped groups themselves may carry no text worth
// summarising. Recording what landed in the context keeps a later replay in
// step with what the model actually read.
func contextSummaryOf(messages []types.Message) string {
	for _, message := range messages {
		if message.Role != "user" || !strings.Contains(message.Content, compactedContextMarker) {
			continue
		}
		if _, summary := stripCompactionSummary(message.Content); summary != "" {
			return summary
		}
	}
	return ""
}

func removeCompactionSummary(messages []types.Message) []types.Message {
	result := make([]types.Message, 0, len(messages))
	for _, message := range messages {
		if message.Role == "user" && strings.Contains(message.Content, compactedContextMarker) {
			continue
		}
		result = append(result, cloneMessage(message))
	}
	return result
}

const compactedContextMarker = "## Compacted Agent Context\n"

// compactedContextPreamble is prepended to a compaction summary so the model
// understands the session continued across a context reset.
const compactedContextPreamble = "This session is being continued from a previous conversation that ran out of context. The summary below covers the earlier portion of the conversation."

func trimToolMessagesToLimit(messages []types.Message, estimator ContextTokenEstimator, maxTokens int) ([]types.Message, bool) {
	result := cloneMessages(messages)
	for estimator.EstimateMessages(result) > maxTokens {
		index := -1
		longest := 0
		for i, message := range result {
			if message.Role != "tool" {
				continue
			}
			length := utf8.RuneCountInString(message.Content)
			if length > longest {
				longest = length
				index = i
			}
		}
		if index < 0 || longest == 0 {
			return result, false
		}

		low, high := 0, longest-1
		best := -1
		for low <= high {
			mid := low + (high-low)/2
			candidate := cloneMessages(result)
			candidate[index].Content = truncateContextText(result[index].Content, mid)
			if estimator.EstimateMessages(candidate) <= maxTokens {
				best = mid
				low = mid + 1
			} else {
				high = mid - 1
			}
		}
		if best < 0 {
			result[index].Content = ""
		} else {
			result[index].Content = truncateContextText(result[index].Content, best)
		}
	}
	return result, true
}

func trimCompactionSummaryToLimit(messages []types.Message, estimator ContextTokenEstimator, maxTokens int) ([]types.Message, bool) {
	result := cloneMessages(messages)
	for estimator.EstimateMessages(result) > maxTokens {
		index := -1
		var base, summary string
		for i, message := range result {
			if message.Role != "user" || !strings.Contains(message.Content, compactedContextMarker) {
				continue
			}
			index = i
			base, summary = stripCompactionSummary(message.Content)
			break
		}
		if index < 0 || summary == "" {
			return result, false
		}

		runes := []rune(summary)
		low, high := 0, len(runes)
		best := -1
		for low <= high {
			mid := low + (high-low)/2
			candidate := cloneMessages(result)
			candidate[index].Content = appendCompactionSummary(base, string(runes[:mid]))
			if estimator.EstimateMessages(candidate) <= maxTokens {
				best = mid
				low = mid + 1
			} else {
				high = mid - 1
			}
		}
		if best < 0 {
			result[index].Content = base
		} else {
			result[index].Content = appendCompactionSummary(base, string(runes[:best]))
		}
	}
	return result, true
}

func contextErr(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
		return nil
	}
}

func splitContextLayers(messages []types.Message) ([]types.Message, []types.Message, string, [][]types.Message) {
	var system []types.Message
	index := 0
	for index < len(messages) && messages[index].Role == "system" {
		system = append(system, cloneMessage(messages[index]))
		index++
	}

	var anchor []types.Message
	var existingSummary string
	if index < len(messages) {
		first := cloneMessage(messages[index])
		base, summary := stripCompactionSummary(first.Content)
		if summary != "" {
			first.Content = base
			existingSummary = summary
		}
		anchor = append(anchor, first)
		index++
		// Everything the harness injected for this turn stays with the anchor.
		// Those messages carry who said what (role + name) and are rebuilt from
		// records, state and mailbox every turn, so folding them into a summary
		// would erase the provenance they exist to express.
		for index < len(messages) && messages[index].Injected {
			anchor = append(anchor, cloneMessage(messages[index]))
			index++
		}
	}

	var groups [][]types.Message
	for index < len(messages) {
		message := messages[index]
		if message.Role == "user" && strings.Contains(message.Content, compactedContextMarker) {
			_, summary := stripCompactionSummary(message.Content)
			existingSummary = mergeCompactionSummary(existingSummary, summary)
			index++
			continue
		}
		group := []types.Message{cloneMessage(message)}
		index++
		if message.Role == "assistant" && len(message.ToolCalls) > 0 {
			for index < len(messages) && messages[index].Role == "tool" {
				group = append(group, cloneMessage(messages[index]))
				index++
			}
		}
		groups = append(groups, group)
	}
	return system, anchor, existingSummary, groups
}

func buildContextSummary(groups [][]types.Message, maxChars int) string {
	var parts []string
	for _, group := range groups {
		for _, message := range group {
			if len(message.ToolCalls) > 0 {
				names := make([]string, 0, len(message.ToolCalls))
				for _, call := range message.ToolCalls {
					names = append(names, call.Name)
				}
				parts = append(parts, fmt.Sprintf("assistant requested tools: %s", strings.Join(names, ", ")))
				continue
			}
			content := strings.TrimSpace(message.Content)
			if content == "" {
				continue
			}
			// User messages carry the original intent and constraint changes.
			// Preserve them verbatim to prevent goal drift; only truncate
			// assistant/tool content which is more disposable.
			if message.Role == "user" {
				parts = append(parts, fmt.Sprintf("%s: %s", message.Role, content))
				continue
			}
			parts = append(parts, fmt.Sprintf("%s: %s", message.Role, truncateContextText(content, 500)))
		}
	}
	summary := strings.Join(parts, "\n")
	if maxChars > 0 {
		return truncateContextText(summary, maxChars)
	}
	return summary
}

func fitCompactionSummary(
	summary string,
	base []types.Message,
	estimator ContextTokenEstimator,
	maxTokens int,
) *types.Message {
	if strings.TrimSpace(summary) == "" || maxTokens <= 0 {
		return nil
	}

	runes := []rune(summary)
	low, high := 1, len(runes)
	var best *types.Message
	for low <= high {
		mid := low + (high-low)/2
		message := types.Message{
			Role:    "user",
			Content: appendCompactionSummary("", truncateContextMiddle(summary, mid)),
		}
		candidate := append(cloneMessages(base), message)
		if estimator.EstimateMessages(candidate) <= maxTokens {
			copyMessage := cloneMessage(message)
			best = &copyMessage
			low = mid + 1
		} else {
			high = mid - 1
		}
	}
	return best
}

func splitCompactionSummary(content string) (string, string) {
	index := strings.Index(content, compactedContextMarker)
	if index < 0 {
		return content, ""
	}
	return strings.TrimSpace(content[:index]), strings.TrimSpace(content[index+len(compactedContextMarker):])
}

func stripCompactionSummary(content string) (string, string) {
	return splitCompactionSummary(content)
}

func appendCompactionSummary(base, summary string) string {
	base = strings.TrimSpace(base)
	summary = strings.TrimSpace(summary)
	if summary == "" {
		return base
	}
	prefixed := compactedContextPreamble + "\n\n" + compactedContextMarker + summary
	if base == "" {
		return prefixed
	}
	return base + "\n\n" + prefixed
}

// compactionSummaryMergeBudget is how much text the merged summary may carry
// before the fit step trims it. It is characters, not tokens, so it is a
// sanity bound rather than the real budget.
const compactionSummaryMergeBudget = 16000

// mergeCompactionSummary folds a new summary into the one already in the
// conversation. The newest summary stays intact and the older one is cut first:
// it describes work that is already finished, while "Current Work" and
// "Optional Next Step" live at the tail of the new one. Trimming from the tail
// used to delete exactly those sections, so a session compacted three times
// remembered its original goal and forgot what it was doing.
func mergeCompactionSummary(existing, next string) string {
	existing = strings.TrimSpace(existing)
	next = strings.TrimSpace(next)
	switch {
	case existing == "":
		return next
	case next == "":
		return existing
	}
	nextRunes := len([]rune(next))
	carryLimit := compactionSummaryMergeBudget - nextRunes
	if carryLimit <= 0 {
		// The new summary alone fills the budget; the old one has nothing left
		// to contribute.
		return next
	}
	carry := truncateContextText(existing, carryLimit)
	if carry == "" {
		return next
	}
	return carry + "\n\n" + next
}

type defaultContextTokenEstimator struct{}

func (defaultContextTokenEstimator) EstimateMessages(messages []types.Message) int {
	total := 0
	for _, message := range messages {
		total += estimateContextText(message.Role) + estimateContextText(message.Content) + 4
		// The participant name travels in the request (OpenAI `name`), so it is
		// billed input like any other field.
		total += estimateContextText(message.TeamID)
		if len(message.ToolCalls) > 0 {
			data, _ := json.Marshal(message.ToolCalls)
			total += estimateContextText(string(data))
		}
		total += estimateContextText(message.ToolCallID)
		total += estimateContextText(message.ToolName)
		for _, part := range message.Parts {
			if part.Media != nil {
				total += estimateMediaTokens(part)
				continue
			}
			total += estimateContextText(part.Text)
		}
	}
	return total
}

// defaultImageTokenEstimate charges one image part a fixed budget. Providers
// bill an image by its pixels, not by its stored byte count, and the bytes
// never appear in the prompt text — without a charge here a turn full of
// screenshots looks free to the local context budget until the provider rejects
// the request as too long. Over-estimating compacts earlier, which is the safe
// direction.
const defaultImageTokenEstimate = 1024

// estimateMediaTokens charges a media part that is sent to the model. Kinds
// that stay as stored references (never attached to a request) cost nothing.
func estimateMediaTokens(part types.ContentPart) int {
	if contentPartKind(part) == "image" {
		return defaultImageTokenEstimate
	}
	return 0
}

func (defaultContextTokenEstimator) EstimateTools(tools []types.JSONSchema) int {
	total := 0
	for _, tool := range tools {
		data, _ := json.Marshal(tool)
		total += estimateContextText(string(data)) + 8
	}
	return total
}

// estimateContextText approximates the token count of one string.
//
// "Four characters per token" holds for English and is wrong by a factor of
// three to four for Chinese, Japanese and Korean: those are roughly one token
// per character to the tokenizers the providers use. Dividing their rune count
// by four under-reported the prompt size, so a CJK conversation hit the provider
// with "prompt is too long" long before the local budget noticed — and the local
// budget is what decides when to compact.
//
// ASCII keeps the 4:1 ratio; every other rune is charged one token. Over-
// estimating is the safe direction here: it compacts sooner, never later.
func estimateContextText(text string) int {
	if text == "" {
		return 0
	}
	ascii := 0
	other := 0
	for _, r := range text {
		if r < utf8.RuneSelf {
			ascii++
			continue
		}
		other++
	}
	return (ascii+3)/4 + other
}

// truncateContextMiddle keeps the beginning and the end of a text and drops the
// middle.
//
// Compaction summaries are ordered: the goal and the file list sit at the top,
// the current work and the next step at the bottom. Cutting only the tail kept
// the stale half and discarded the half the next turn acts on — the failure mode
// was a session that remembered its original goal and forgot what it was doing.
func truncateContextMiddle(text string, maxChars int) string {
	if maxChars <= 0 {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= maxChars {
		return text
	}
	const marker = "\n...[middle omitted]...\n"
	keep := maxChars - len([]rune(marker))
	if keep <= 0 {
		return truncateContextText(text, maxChars)
	}
	head := keep * 2 / 5
	tail := keep - head
	return string(runes[:head]) + marker + string(runes[len(runes)-tail:])
}

func truncateContextText(text string, maxChars int) string {
	if maxChars <= 0 || utf8.RuneCountInString(text) <= maxChars {
		return text
	}
	runes := []rune(text)
	const suffix = "\n...[truncated]"
	suffixRunes := []rune(suffix)
	if maxChars <= len(suffixRunes) {
		return string(runes[:maxChars])
	}
	return string(runes[:maxChars-len(suffixRunes)]) + suffix
}

func cloneMessage(message types.Message) types.Message {
	message.ToolCalls = append([]types.ToolCall(nil), message.ToolCalls...)
	if len(message.Parts) > 0 {
		// Take the source slice before replacing the field: ranging over
		// message.Parts after `make` walks the fresh, all-zero slice, which
		// silently replaced every part with an empty one — every attachment
		// dropped its media and reached the provider as an empty text part.
		parts := message.Parts
		message.Parts = make([]types.ContentPart, len(parts))
		for i, part := range parts {
			message.Parts[i] = part
			if part.Media != nil {
				media := *part.Media
				message.Parts[i].Media = &media
			}
		}
	}
	return message
}

func cloneMessages(messages []types.Message) []types.Message {
	if messages == nil {
		return nil
	}
	result := make([]types.Message, len(messages))
	for i, message := range messages {
		result[i] = cloneMessage(message)
	}
	return result
}

func cloneSchemas(schemas []types.JSONSchema) []types.JSONSchema {
	if schemas == nil {
		return nil
	}
	result := make([]types.JSONSchema, len(schemas))
	copy(result, schemas)
	return result
}
