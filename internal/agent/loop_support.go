package agent

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func parallelToolsEnabled(agent types.AgentConfig) bool {
	return strings.TrimSpace(agent.Loop.ToolExecution) != "sequential"
}

// contextLimitPhrases covers how providers word "the prompt is too large".
// OpenAI says context_length_exceeded, Anthropic says "prompt is too long",
// gateways say "reduce the length of the messages" — matching one vendor's
// wording means the others silently turn into plain 400s and never trigger
// compaction.
var contextLimitPhrases = []string{
	"context length",
	"context_length_exceeded",
	"context window",
	"maximum context",
	"max context",
	"too many tokens",
	"input too long",
	"input is too long",
	"prompt is too long",
	"prompt too long",
	"token limit",
	"reduce the length",
	"request too large",
	"exceeds the model's maximum context",
}

// contextLimitStatuses are the HTTP statuses a provider uses for an oversized
// prompt. A retryable status (429/5xx) is deliberately excluded: rate limiting
// and outages are handled by the retry path, and compacting the context there
// would throw away history for a problem that is not size-related.
var contextLimitStatuses = map[int]bool{
	0:                                true, // non-HTTP failure: judge by message
	http.StatusBadRequest:            true,
	http.StatusRequestEntityTooLarge: true,
	http.StatusUnprocessableEntity:   true,
}

func isContextLimitError(err error) bool {
	if err == nil {
		return false
	}
	var providerErr *types.ProviderError
	if errors.As(err, &providerErr) {
		// 结构化信号优先：provider 的 error.code 与 HTTP 413 是行业约定的
		// 超限标记，比匹配各家措辞可靠。
		if providerErr.IsContextLimit() {
			return true
		}
		if !contextLimitStatuses[providerErr.StatusCode] {
			return false
		}
	}
	message := strings.ToLower(err.Error())
	for _, phrase := range contextLimitPhrases {
		if strings.Contains(message, phrase) {
			return true
		}
	}
	return false
}

func isRetryableModelError(err error) bool {
	if err == nil {
		return false
	}
	// The provider layer already classifies every HTTP failure (429, any 5xx
	// including 500/529, timeouts, network resets). Prefer that over guessing
	// from the message text, which missed 500 because the phrase list only
	// carried 502/503/504.
	var providerErr *types.ProviderError
	if errors.As(err, &providerErr) {
		return providerErr.Retryable()
	}
	message := strings.ToLower(err.Error())
	for _, phrase := range []string{
		"timeout",
		"timed out",
		"temporarily unavailable",
		"service unavailable",
		"connection reset",
		"connection refused",
		"eof",
		"rate limit",
		"too many requests",
		"429",
		"502",
		"503",
		"504",
	} {
		if strings.Contains(message, phrase) {
			return true
		}
	}
	return false
}

// Model-call retry policy. Delays grow exponentially from a base of 200ms and
// stop at 8s; a Retry-After hint from the provider wins over the computed delay
// (capped so a bogus header cannot park the turn for hours). Jitter keeps
// concurrent agents from retrying in lockstep after a shared outage.
const (
	modelRetryBaseDelay       = 200 * time.Millisecond
	modelRetryMaxDelay        = 8 * time.Second
	modelRetryAfterCap        = 2 * time.Minute
	modelRetryWaitBudget      = 4 * time.Minute
	modelRetryJitterPermille  = 200 // ±20%
	modelRetryMaxBackoffShift = 6
)

// modelRetryDelay returns how long to wait before retry number attempt (1-based).
func modelRetryDelay(attempt int, err error) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	var providerErr *types.ProviderError
	if errors.As(err, &providerErr) && providerErr.RetryAfter > 0 {
		if providerErr.RetryAfter > modelRetryAfterCap {
			return modelRetryAfterCap
		}
		return providerErr.RetryAfter
	}
	delay := modelRetryBaseDelay << uint(minInt(attempt-1, modelRetryMaxBackoffShift))
	if delay > modelRetryMaxDelay {
		delay = modelRetryMaxDelay
	}
	spread := int64(delay) * modelRetryJitterPermille / 1000
	if spread <= 0 {
		return delay
	}
	return delay - time.Duration(spread) + time.Duration(rand.Int64N(2*spread))
}

// addProviderErrorFields copies the structured provider classification into a
// log entry so a failure is diagnosable without parsing the message text.
func addProviderErrorFields(fields map[string]any, err error) {
	var providerErr *types.ProviderError
	if !errors.As(err, &providerErr) {
		return
	}
	fields["error_kind"] = string(providerErr.Kind)
	fields["status_code"] = providerErr.StatusCode
	fields["retry_after_ms"] = providerErr.RetryAfter.Milliseconds()
	if providerErr.RetryForbidden {
		fields["retry_forbidden"] = true
	}
	if providerErr.DisplayMessage != "" {
		fields["display_message"] = providerErr.DisplayMessage
	}
	if providerErr.DisplayTip != "" {
		fields["display_tip"] = providerErr.DisplayTip
	}
	if len(providerErr.Actions) > 0 {
		fields["actions"] = strings.Join(providerErr.Actions, ",")
	}
}

func sleepModelRetry(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func minInt(left, right int) int {
	if left < right {
		return left
	}
	return right
}

func loopStateSnapshot(
	lastToolSignature string,
	sameToolCalls, noProgressRounds, sameModelTexts int,
	usedTools, successfulTools map[string]bool,
	failureStreaks map[string]int,
	softenedFailures map[string]bool,
) types.AgentLoopState {
	return types.AgentLoopState{
		LastToolSignature: lastToolSignature,
		SameToolCalls:     sameToolCalls,
		NoProgressRounds:  noProgressRounds,
		SameModelTexts:    sameModelTexts,
		FailureStreaks:    copyIntMap(failureStreaks),
		SoftenedFailures:  copyBoolMap(softenedFailures),
		UsedTools:         sortedBoolKeys(usedTools),
		SuccessfulTools:   sortedBoolKeys(successfulTools),
	}
}

func copyBoolMap(source map[string]bool) map[string]bool {
	if len(source) == 0 {
		return nil
	}
	out := make(map[string]bool, len(source))
	for key, value := range source {
		if value {
			out[key] = true
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func copyIntMap(source map[string]int) map[string]int {
	if len(source) == 0 {
		return nil
	}
	out := make(map[string]int, len(source))
	for key, value := range source {
		if value > 0 {
			out[key] = value
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func sortedBoolKeys(values map[string]bool) []string {
	keys := make([]string, 0, len(values))
	for key, value := range values {
		if value {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	return keys
}

// ensureToolCallIDs gives every call a stable id. The loop's event pairing and
// the provider's tool_call/tool message pairing both key on this value, so it has
// to be assigned exactly once, before either sees it.
func ensureToolCallIDs(calls []types.ToolCall, round int) []types.ToolCall {
	for i := range calls {
		if calls[i].ID == "" {
			calls[i].ID = fmt.Sprintf("tc-%d-%d", round, i)
		}
	}
	return calls
}

func toolCallSignature(calls []types.ToolCall) string {
	type stableToolCall struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments,omitempty"`
	}
	stable := make([]stableToolCall, 0, len(calls))
	for _, call := range calls {
		stable = append(stable, stableToolCall{Name: call.Name, Arguments: call.Arguments})
	}
	return hashJSON(stable)
}

// resetFailureStreaks clears the failure counters for one tool, called when a
// call to it succeeds: a working call means the failure mode is no longer
// blocking progress, even if the same class appears again later.
func resetFailureStreaks(streaks map[string]int, tool string) {
	prefix := tool + "\x00"
	for key := range streaks {
		if strings.HasPrefix(key, prefix) {
			delete(streaks, key)
		}
	}
}

// resetSoftenedFailures clears the warn-once marks for one tool, called when a
// call to it succeeds: the next failure streak should get its own warning.
func resetSoftenedFailures(softened map[string]bool, tool string) {
	prefix := tool + "\x00"
	for key := range softened {
		if strings.HasPrefix(key, prefix) {
			delete(softened, key)
		}
	}
}

// progressStallNoticeRounds is the streak length at which the model gets the
// stall reminder. It sits well below the stuck guard's default cap (10) so the
// reminder lands while the turn can still narrow its scope and finish.
const progressStallNoticeRounds = 2

// progressStallNotice is the one-time reminder handed to the model when rounds
// keep running without new evidence, long before the stuck guard ends the turn.
// The stuck guard fires on a hard cap; this one asks the model to shrink its
// open items itself while the turn can still be closed cleanly.
func progressStallNotice(rounds int) string {
	return fmt.Sprintf(
		"[system] no new evidence in the last %d rounds and the open-item list has not shrunk. "+
			"Do not widen the search: narrow it to what is still unresolved, answer with what you have, "+
			"or state the gap and stop.", rounds)
}

// failureStreakNotice is the one-time nudge handed to the model when a tool
// keeps failing with the same error class. It names the pattern and the way
// out, mirroring the repeated-read guard.
func failureStreakNotice(tool string, class types.ToolErrorClass, cap int) string {
	return fmt.Sprintf(
		"[system] %s has failed %d times in a row with %s errors. Read the error, change the approach "+
			"(different arguments, a different tool, or report the blocker), or stop and explain. "+
			"Repeating this class of failure again ends this turn with a stuck-guard failure.",
		tool, cap, class)
}

func maxFailureStreak(streaks map[string]int) int {
	max := 0
	for _, count := range streaks {
		if count > max {
			max = count
		}
	}
	return max
}

func sameFailureCap(stuck types.StuckConfig) int {
	if stuck.MaxSameFailureClass > 0 {
		return stuck.MaxSameFailureClass
	}
	return types.DefaultMaxSameFailureClass
}

func stuckReason(stuck types.StuckConfig, sameToolCalls, noProgressRounds, sameModelTexts, repeatedReads, sameFailures int) string {
	if stuck.MaxSameToolCalls > 0 && sameToolCalls >= stuck.MaxSameToolCalls {
		return fmt.Sprintf("same Tool call repeated %d times", sameToolCalls)
	}
	if stuck.MaxNoProgressRounds > 0 && noProgressRounds >= stuck.MaxNoProgressRounds {
		return fmt.Sprintf("no measurable progress for %d rounds", noProgressRounds)
	}
	if stuck.MaxSameModelTexts > 0 && sameModelTexts >= stuck.MaxSameModelTexts {
		return fmt.Sprintf("same model response repeated %d times", sameModelTexts)
	}
	// A read-only call that keeps returning the same bytes has nothing left to
	// tell the model. This is a different signal from "same Tool call": the
	// calls may be spread across rounds that each also did something else.
	if repeatedReads >= repeatedReadCap(stuck) {
		return fmt.Sprintf("the same read returned %d times with no write in between", repeatedReads)
	}
	if sameFailures >= sameFailureCap(stuck) {
		return fmt.Sprintf("the same tool kept failing with the same error class %d times", sameFailures)
	}
	return ""
}

// toolResultEvidenceKey identifies the content a tool result carries so the
// progress counter can tell a new answer from the same bytes again.
func toolResultEvidenceKey(result *types.ToolResult) string {
	content := toolResultContent(result)
	if content == "" && len(result.RecordRefs) == 0 {
		return ""
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(content))
	for _, ref := range result.RecordRefs {
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(ref))
	}
	return fmt.Sprintf("%x:%d", h.Sum64(), len(content))
}

// lastAssistantText returns the most recent non-empty assistant text already in
// the context, used as the partial answer when the round budget runs out.
func lastAssistantText(messages []types.Message) string {
	for i := len(messages) - 1; i >= 0; i-- {
		message := messages[i]
		if message.Role == "assistant" && strings.TrimSpace(message.Content) != "" {
			return strings.TrimSpace(message.Content)
		}
	}
	return ""
}

func completionFeedback(
	config types.CompletionConfig,
	structured *types.StructuredOutput,
	parsed any,
	usedTools map[string]bool,
	successfulTools map[string]bool,
	toolCalls int,
	workspaceOps []types.WorkspaceOperation,
) string {
	var missing []string
	if config.RequireTool && toolCalls == 0 {
		missing = append(missing, "at least one Tool call is required")
	}
	for _, name := range config.RequiredTools {
		if !usedTools[name] {
			missing = append(missing, fmt.Sprintf("Tool %q must be called", name))
		}
		if config.RequireToolSuccess && !successfulTools[name] {
			missing = append(missing, fmt.Sprintf("Tool %q must succeed", name))
		}
	}
	if config.RequireWorkspaceRead && !hasWorkspaceOperation(workspaceOps, "read") {
		missing = append(missing, "a Workspace read is required")
	}
	if config.RequireWorkspaceChange && !hasWorkspaceOperation(workspaceOps, "write") {
		missing = append(missing, "a Workspace write is required")
	}
	if config.RequireStructuredOutput && (structured == nil || parsed == nil) {
		missing = append(missing, "structured output is required")
	}
	return strings.Join(missing, "; ")
}

func hasWorkspaceOperation(operations []types.WorkspaceOperation, kind string) bool {
	for _, operation := range operations {
		if operation.Kind == kind {
			return true
		}
	}
	return false
}

func routeFromAction(action types.NextAction) *types.Route {
	if action == "" {
		action = types.NextProceed
	}
	return &types.Route{Action: action}
}

func routeFromParsed(parsed any) *types.Route {
	object, ok := parsed.(map[string]any)
	if !ok {
		return nil
	}
	value, ok := object["next"]
	if !ok {
		value = object
	}
	next, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	action, _ := next["action"].(string)
	if action == "" {
		return nil
	}
	route := &types.Route{
		Action:     normalizeRouteAction(action),
		Reason:     stringFromMap(next, "reason"),
		CallerTeam: stringFromMap(next, "caller_team"),
	}
	if rawTeams, ok := next["teams"].([]any); ok {
		for _, raw := range rawTeams {
			if team, ok := raw.(string); ok {
				route.Teams = append(route.Teams, team)
			}
		}
	}
	return route
}

func normalizeStructuredRoute(structured *types.StructuredOutput, route *types.Route) *types.Route {
	if structured == nil || route == nil {
		return route
	}
	if route.Action == types.NextAction("complete") ||
		route.Action == types.NextAction("wait_input") {
		return &types.Route{Action: types.NextProceed, Reason: "structured Agent completed"}
	}
	return route
}

// normalizeRouteAction preserves compatibility with older Agent prompts while
// keeping lifecycle terms out of Flow/Team orchestration.
func normalizeRouteAction(action string) types.NextAction {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "", "complete", "wait_input":
		return types.NextProceed
	default:
		return types.NextAction(action)
	}
}

// structuredSummary renders a structured result that declares no reply field.
// Returning the raw JSON would leak the envelope into the conversation, so the
// fields are flattened into one readable line instead.
func structuredSummary(parsed any) string {
	object, ok := parsed.(map[string]any)
	if !ok || len(object) == 0 {
		return ""
	}
	for _, key := range []string{"summary", "message", "text", "conclusion", "answer", "result"} {
		if value, isString := object[key].(string); isString && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}

	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		switch value := object[key].(type) {
		case string:
			if trimmed := strings.TrimSpace(value); trimmed != "" {
				parts = append(parts, key+"="+trimmed)
			}
		case bool, float64, int, int64:
			parts = append(parts, fmt.Sprintf("%s=%v", key, value))
		case []any:
			items := make([]string, 0, len(value))
			for i, item := range value {
				if i >= 3 {
					items = append(items, "…")
					break
				}
				if text := summarizeArrayItem(item); text != "" {
					items = append(items, text)
				}
			}
			if len(items) > 0 {
				parts = append(parts, key+"="+strings.Join(items, "; "))
			}
		}
	}
	if len(parts) == 0 {
		return ""
	}
	line := strings.Join(parts, " ")
	if runes := []rune(line); len(runes) > 300 {
		line = string(runes[:300]) + " …"
	}
	return line
}

// summarizeArrayItem renders one structured array element. Elements are often
// {question, answer} pairs (repo-info's checks), and %v would leak Go's
// map[...] syntax into the reply.
func summarizeArrayItem(item any) string {
	switch typed := item.(type) {
	case string:
		return typed
	case map[string]any:
		if answer, ok := typed["answer"].(string); ok && strings.TrimSpace(answer) != "" {
			if question, hasQuestion := typed["question"].(string); hasQuestion && strings.TrimSpace(question) != "" {
				return strings.TrimSpace(question) + "→" + strings.TrimSpace(answer)
			}
			return strings.TrimSpace(answer)
		}
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		pairs := make([]string, 0, len(keys))
		for _, key := range keys {
			if text, isString := typed[key].(string); isString && strings.TrimSpace(text) != "" {
				pairs = append(pairs, key+"="+strings.TrimSpace(text))
			}
		}
		return strings.Join(pairs, ",")
	case nil:
		return ""
	default:
		return fmt.Sprintf("%v", typed)
	}
}

func stringFromParsed(parsed any, key string) string {
	object, ok := parsed.(map[string]any)
	if !ok {
		return ""
	}
	return stringFromMap(object, key)
}

func stringFromMap(object map[string]any, key string) string {
	value, _ := object[key].(string)
	return value
}
