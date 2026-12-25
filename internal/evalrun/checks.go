package evalrun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
)

// DefaultVerifyTimeout bounds one verify_command check.
const DefaultVerifyTimeout = 120 * time.Second

// CheckResult is the per-check outcome stored in result.json.
type CheckResult struct {
	Check      string `json:"check"`
	Passed     *bool  `json:"passed"`
	Applicable bool   `json:"applicable"`
	Detail     string `json:"detail"`
}

func checkResult(name string, passed bool, detail string) CheckResult {
	value := passed
	return CheckResult{Check: name, Passed: &value, Applicable: true, Detail: detail}
}

func notApplicable(name, detail string) CheckResult {
	return CheckResult{Check: name, Passed: nil, Applicable: false, Detail: detail}
}

// Evaluate runs every check against one run's observation and workspace.
func Evaluate(checks []Check, obs *Observation, workspace string, verifyTimeout time.Duration) []CheckResult {
	results := make([]CheckResult, 0, len(checks))
	for _, check := range checks {
		result := evaluateOne(check, obs, workspace, verifyTimeout)
		results = append(results, result)
	}
	return results
}

func evaluateOne(check Check, obs *Observation, workspace string, verifyTimeout time.Duration) CheckResult {
	switch arg := check.Arg.(type) {
	case TurnStatusArg:
		return checkTurnStatus(arg, obs)
	case VerifyCommandArg:
		return checkVerifyCommand(arg, workspace, verifyTimeout)
	case ToolCallStreakArg:
		return checkToolCallStreak(arg, obs)
	case NoFailedCallsArg:
		return checkNoFailedToolCalls(arg, obs)
	case SurvivesCompactionArg:
		return checkSurvivesCompaction(arg, obs)
	case ToolCalledArg:
		return checkToolCalled(arg, obs)
	case ToolArgumentsArg:
		return checkToolArguments(arg, obs)
	case FinalTextContainsArg:
		return checkFinalTextContains(arg, obs)
	case FinalTextMatchesArg:
		return checkFinalTextMatches(arg, obs)
	case FileExistsArg:
		return checkFileExists(arg, workspace)
	case FileContainsArg:
		return checkFileContains(arg, workspace)
	case TeamActivatedArg:
		return checkTeamActivated(arg, obs)
	case RecordConsumedArg:
		return checkRecordConsumed(arg, obs)
	case TranscriptIsolatedArg:
		return checkTranscriptIsolated(arg, workspace)
	case NoParallelTeamTurnArg:
		return checkNoParallelTeamTurn(arg, obs)
	case TurnOriginArg:
		return checkTurnOrigin(arg, obs)
	case MailboxRoundtripArg:
		return checkMailboxRoundtrip(arg, obs)
	default:
		return checkResult(check.Name, false, "unknown check argument")
	}
}

func checkTurnStatus(arg TurnStatusArg, obs *Observation) CheckResult {
	expected := strings.TrimSpace(arg.Expected)
	if expected == "completed" {
		passed := obs.StopReason == "end_turn" && obs.Error == ""
		stop := obs.StopReason
		if stop == "" {
			stop = "none"
		}
		errText := obs.Error
		if errText == "" {
			errText = "none"
		}
		return checkResult("turn_status", passed, fmt.Sprintf("stop_reason=%s error=%s", stop, errText))
	}
	passed := obs.StopReason == expected
	stop := obs.StopReason
	if stop == "" {
		stop = "none"
	}
	return checkResult("turn_status", passed, fmt.Sprintf("stop_reason=%s (want %s)", stop, expected))
}

func checkVerifyCommand(arg VerifyCommandArg, workspace string, timeout time.Duration) CheckResult {
	if timeout <= 0 {
		timeout = DefaultVerifyTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(ctx, "cmd", "/C", arg.Command)
	} else {
		cmd = exec.CommandContext(ctx, "sh", "-c", arg.Command)
	}
	cmd.Dir = workspace
	output, err := cmd.CombinedOutput()
	exitCode := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else if ctx.Err() == context.DeadlineExceeded {
			return checkResult("verify_command", false,
				fmt.Sprintf("command timed out after %gs: %s", timeout.Seconds(), arg.Command))
		} else {
			return checkResult("verify_command", false, fmt.Sprintf("command failed to start: %v", err))
		}
	}
	passed := exitCode == arg.ExpectExit
	text := strings.TrimSpace(string(output))
	if len(text) > 300 {
		text = text[len(text)-300:]
	}
	detail := fmt.Sprintf("exit=%d (want %d)", exitCode, arg.ExpectExit)
	if text != "" {
		detail += "; output: " + text
	}
	return checkResult("verify_command", passed, detail)
}

func canonicalArguments(arguments map[string]any) string {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(arguments)
	return strings.TrimSpace(buf.String())
}

func checkToolCallStreak(arg ToolCallStreakArg, obs *Observation) CheckResult {
	tool := strings.ToLower(arg.Tool)
	longest, current := 0, 0
	previous := ""
	hasPrevious := false
	for _, call := range obs.ToolCalls {
		if strings.ToLower(call.Name) != tool {
			current = 0
			hasPrevious = false
			continue
		}
		key := canonicalArguments(call.Arguments)
		if hasPrevious && key == previous {
			current++
		} else {
			current = 1
			previous = key
			hasPrevious = true
		}
		if current > longest {
			longest = current
		}
	}
	passed := longest <= arg.Max
	return checkResult("tool_call_streak", passed,
		fmt.Sprintf("longest consecutive repeat of %s with identical arguments: %d (max %d)",
			arg.Tool, longest, arg.Max))
}

func checkNoFailedToolCalls(arg NoFailedCallsArg, obs *Observation) CheckResult {
	calls := obs.failedCalls()
	if arg.Simple {
		passed := len(calls) > 0
		if arg.Expected {
			passed = len(calls) == 0
		}
		detail := fmt.Sprintf("failed tool calls: %d", len(calls))
		if classes := obs.failureClasses(); len(classes) > 0 {
			detail += " (" + formatClassCounts(classes) + ")"
		}
		return checkResult("no_failed_tool_calls", passed, detail)
	}
	ignore := map[string]bool{}
	for _, item := range arg.IgnoreClasses {
		ignore[strings.ToLower(item)] = true
	}
	ignored, counted := 0, 0
	classes := map[string]int{}
	for _, call := range calls {
		class := strings.ToLower(call.ErrorClass)
		if class == "" {
			class = "unknown"
		}
		if ignore[class] {
			ignored++
			continue
		}
		counted++
		key := call.ErrorClass
		if key == "" {
			key = "unknown"
		}
		classes[key]++
	}
	passed := counted <= arg.Max
	detail := fmt.Sprintf("failed tool calls: %d (max %d)", counted, arg.Max)
	if len(classes) > 0 {
		detail += " (" + formatClassCounts(classes) + ")"
	}
	if ignored > 0 {
		sorted := append([]string(nil), arg.IgnoreClasses...)
		sort.Strings(sorted)
		detail += fmt.Sprintf("; ignored %d (%s)", ignored, strings.Join(sorted, ", "))
	}
	return checkResult("no_failed_tool_calls", passed, detail)
}

func formatClassCounts(classes map[string]int) string {
	keys := make([]string, 0, len(classes))
	for key := range classes {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, fmt.Sprintf("%s:%d", key, classes[key]))
	}
	return strings.Join(parts, ", ")
}

func normalizeText(value string) string {
	return strings.Join(strings.Fields(strings.ToLower(value)), " ")
}

func checkSurvivesCompaction(arg SurvivesCompactionArg, obs *Observation) CheckResult {
	text := strings.TrimSpace(arg.Text)
	if text == "" {
		return checkResult("survives_compaction", false, "check requires a non-empty text")
	}
	if obs.Compactions == 0 {
		return notApplicable("survives_compaction", "no session.context.compacted event recorded (compaction not triggered)")
	}
	needle := normalizeText(text)
	if needle != "" && strings.Contains(normalizeText(obs.UserInput), needle) {
		return checkResult("survives_compaction", true,
			fmt.Sprintf("text present in retained user input (%d compaction event(s))", obs.Compactions))
	}
	for _, summary := range obs.CompactionSummarys {
		if needle != "" && strings.Contains(normalizeText(summary), needle) {
			return checkResult("survives_compaction", true,
				fmt.Sprintf("text present in compaction summary (%d compaction event(s))", obs.Compactions))
		}
	}
	return checkResult("survives_compaction", false,
		fmt.Sprintf("text missing from retained user input and %d compaction summary(ies)", obs.Compactions))
}

func checkToolCalled(arg ToolCalledArg, obs *Observation) CheckResult {
	count := 0
	target := strings.ToLower(arg.Name)
	for _, call := range obs.ToolCalls {
		if strings.ToLower(call.Name) == target {
			count++
		}
	}
	passed := (arg.Min == nil || count >= *arg.Min) && (arg.Max == nil || count <= *arg.Max)
	return checkResult("tool_called", passed,
		fmt.Sprintf("%s called %d time(s) (min=%s, max=%s)", arg.Name, count, boundText(arg.Min), boundText(arg.Max)))
}

func boundText(bound *int) string {
	if bound == nil {
		return "None"
	}
	return fmt.Sprintf("%d", *bound)
}

func checkToolArguments(arg ToolArgumentsArg, obs *Observation) CheckResult {
	target := strings.ToLower(arg.Name)
	var calls []*ToolCall
	for _, call := range obs.ToolCalls {
		if strings.ToLower(call.Name) == target {
			calls = append(calls, call)
		}
	}
	for _, call := range calls {
		matched := true
		for key, want := range arg.Match {
			if !argumentMatches(call.Arguments[key], want) {
				matched = false
				break
			}
		}
		if matched {
			keys := make([]string, 0, len(arg.Match))
			for key := range arg.Match {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			return checkResult("tool_arguments", true, fmt.Sprintf("%s call matched %v", arg.Name, keys))
		}
	}
	return checkResult("tool_arguments", false,
		fmt.Sprintf("%d %s call(s); none matched %v", len(calls), arg.Name, arg.Match))
}

func argumentMatches(actual, want any) bool {
	if expected, ok := want.(string); ok {
		var text string
		if value, isString := actual.(string); isString {
			text = value
		} else {
			encoded, err := json.Marshal(actual)
			if err != nil {
				return false
			}
			text = string(encoded)
		}
		return strings.Contains(text, expected)
	}
	if wantNumber, ok := want.(float64); ok {
		if actualNumber, ok := actual.(float64); ok {
			return actualNumber == wantNumber
		}
		return false
	}
	return fmt.Sprintf("%v", actual) == fmt.Sprintf("%v", want)
}

func checkFinalTextContains(arg FinalTextContainsArg, obs *Observation) CheckResult {
	reply := normalizeText(obs.Reply)
	var missing []string
	for _, needle := range arg.Needles {
		normalized := normalizeText(needle)
		if normalized != "" && !strings.Contains(reply, normalized) {
			missing = append(missing, needle)
		}
	}
	detail := "all expected text found in final reply"
	if len(missing) > 0 {
		detail = "missing: " + strings.Join(missing, ", ")
	}
	return checkResult("final_text_contains", len(missing) == 0, detail)
}

func checkFinalTextMatches(arg FinalTextMatchesArg, obs *Observation) CheckResult {
	matcher, err := regexp.Compile(arg.Pattern)
	if err != nil {
		return checkResult("final_text_matches", false, "invalid regex: "+err.Error())
	}
	passed := matcher.MatchString(obs.Reply)
	detail := fmt.Sprintf("pattern %q not found in final reply", arg.Pattern)
	if passed {
		detail = fmt.Sprintf("pattern %q found in final reply", arg.Pattern)
	}
	return checkResult("final_text_matches", passed, detail)
}

// globPattern converts a workspace-relative glob (with ** support) to a regexp
// over slash-separated relative paths.
func globToRegexp(pattern string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		switch c {
		case '*':
			if i+1 < len(pattern) && pattern[i+1] == '*' {
				i++
				if i+1 < len(pattern) && pattern[i+1] == '/' {
					i++
					b.WriteString("(?:.*/)?")
				} else {
					b.WriteString(".*")
				}
			} else {
				b.WriteString("[^/]*")
			}
		case '?':
			b.WriteString("[^/]")
		case '[', ']', '.', '+', '(', ')', '{', '}', '^', '$', '|', '\\':
			b.WriteString("\\")
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}

func workspaceFiles(workspace, pattern string) ([]string, string) {
	text := strings.TrimSpace(pattern)
	if text == "" {
		return nil, "glob is required"
	}
	if strings.HasPrefix(text, "/") || filepath.IsAbs(text) {
		return nil, fmt.Sprintf("glob %q must stay inside the workspace", pattern)
	}
	for _, part := range strings.FieldsFunc(text, func(r rune) bool { return r == '/' || r == '\\' }) {
		if part == ".." {
			return nil, fmt.Sprintf("glob %q must stay inside the workspace", pattern)
		}
	}
	matcher, err := globToRegexp(filepath.ToSlash(text))
	if err != nil {
		return nil, fmt.Sprintf("invalid glob %q: %v", pattern, err)
	}
	root, err := filepath.Abs(workspace)
	if err != nil {
		return nil, err.Error()
	}
	var files []string
	_ = filepath.WalkDir(root, func(current string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		rel, relErr := filepath.Rel(root, current)
		if relErr != nil || rel == "." {
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		resolved, resolveErr := filepath.EvalSymlinks(current)
		if resolveErr != nil {
			return nil
		}
		resolvedAbs, _ := filepath.Abs(resolved)
		relToRoot, relErr2 := filepath.Rel(root, resolvedAbs)
		if relErr2 != nil || strings.HasPrefix(relToRoot, "..") {
			return nil
		}
		if matcher.MatchString(filepath.ToSlash(rel)) {
			files = append(files, resolvedAbs)
		}
		return nil
	})
	sort.Strings(files)
	return files, ""
}

func checkFileExists(arg FileExistsArg, workspace string) CheckResult {
	files, problem := workspaceFiles(workspace, arg.Glob)
	if problem != "" {
		return checkResult("file_exists", false, problem)
	}
	root, _ := filepath.Abs(workspace)
	var kept []string
	for _, file := range files {
		info, err := os.Stat(file)
		if err != nil {
			continue
		}
		if int(info.Size()) >= arg.MinBytes {
			rel, relErr := filepath.Rel(root, file)
			if relErr != nil {
				rel = file
			}
			kept = append(kept, fmt.Sprintf("%s (%dB)", filepath.ToSlash(rel), info.Size()))
		}
	}
	if len(kept) > 0 {
		shown := kept
		if len(shown) > 3 {
			shown = shown[:3]
		}
		return checkResult("file_exists", true,
			fmt.Sprintf("%d file(s) match %q: %s", len(kept), arg.Glob, strings.Join(shown, ", ")))
	}
	return checkResult("file_exists", false,
		fmt.Sprintf("no file matching %q has at least %d bytes (matched %d)", arg.Glob, arg.MinBytes, len(files)))
}

func checkFileContains(arg FileContainsArg, workspace string) CheckResult {
	files, problem := workspaceFiles(workspace, arg.Glob)
	if problem != "" {
		return checkResult("file_contains", false, problem)
	}
	root, _ := filepath.Abs(workspace)
	for _, file := range files {
		content, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		if strings.Contains(string(content), arg.Text) {
			rel, relErr := filepath.Rel(root, file)
			if relErr != nil {
				rel = file
			}
			return checkResult("file_contains", true,
				fmt.Sprintf("%s contains %q", filepath.ToSlash(rel), arg.Text))
		}
	}
	return checkResult("file_contains", false,
		fmt.Sprintf("none of %d file(s) matching %q contains %q", len(files), arg.Glob, arg.Text))
}

func checkTeamActivated(arg TeamActivatedArg, obs *Observation) CheckResult {
	count := 0
	for _, team := range obs.TeamTurns {
		if team == arg.Team {
			count++
		}
	}
	passed := (arg.Min == nil || count >= *arg.Min) && (arg.Max == nil || count <= *arg.Max)
	return checkResult("team_activated", passed,
		fmt.Sprintf("team %s activated %d time(s) (min=%s, max=%s)", arg.Team, count, boundText(arg.Min), boundText(arg.Max)))
}

func checkRecordConsumed(arg RecordConsumedArg, obs *Observation) CheckResult {
	passed := false
	for _, name := range obs.RecordsConsumed {
		if name == arg.Name {
			passed = true
			break
		}
	}
	detail := fmt.Sprintf("record %q consumed=%v; consumed records: %v", arg.Name, passed, obs.RecordsConsumed)
	return checkResult("record_consumed", passed, detail)
}

func checkTranscriptIsolated(arg TranscriptIsolatedArg, workspace string) CheckResult {
	transcripts := map[string]string{}
	sessionsRoot := filepath.Join(workspace, ".agents", "data", "sessions")
	sessions, err := os.ReadDir(sessionsRoot)
	if err == nil {
		for _, session := range sessions {
			if session.IsDir() {
				readTranscripts(filepath.Join(sessionsRoot, session.Name(), "transcripts"), arg.Calls, transcripts)
			}
		}
	}
	var missing []string
	for _, call := range arg.Calls {
		if _, ok := transcripts[call]; !ok {
			missing = append(missing, call)
		}
	}
	if len(missing) > 0 {
		return checkResult("transcript_isolated", false, "missing transcripts for calls: "+strings.Join(missing, ", "))
	}
	if len(arg.Markers) > 0 {
		if len(arg.Markers) != len(arg.Calls) {
			return checkResult("transcript_isolated", false, "markers length must match calls")
		}
		for index, call := range arg.Calls {
			text := strings.ToLower(transcripts[call])
			own := strings.ToLower(arg.Markers[index])
			if !strings.Contains(text, own) {
				return checkResult("transcript_isolated", false,
					fmt.Sprintf("transcript %s missing its marker %q", call, arg.Markers[index]))
			}
			for otherIndex, other := range arg.Markers {
				if otherIndex == index {
					continue
				}
				if strings.Contains(text, strings.ToLower(other)) {
					return checkResult("transcript_isolated", false,
						fmt.Sprintf("transcript %s contains marker %q from %s", call, other, arg.Calls[otherIndex]))
				}
			}
		}
		return checkResult("transcript_isolated", true, fmt.Sprintf("%d transcripts isolated by markers", len(arg.Calls)))
	}
	seen := map[string]bool{}
	for _, text := range transcripts {
		seen[text] = true
	}
	if len(seen) != len(arg.Calls) {
		return checkResult("transcript_isolated", false, "transcripts for distinct calls are identical")
	}
	return checkResult("transcript_isolated", true, fmt.Sprintf("%d transcripts present and distinct", len(arg.Calls)))
}

func readTranscripts(root string, calls []string, transcripts map[string]string) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		raw, readErr := os.ReadFile(filepath.Join(root, entry.Name()))
		if readErr != nil {
			continue
		}
		var data map[string]any
		if json.Unmarshal(raw, &data) != nil {
			continue
		}
		callID := asString(data["call_id"])
		for _, wanted := range calls {
			if callID == wanted {
				encoded, _ := json.Marshal(data)
				transcripts[callID] = string(encoded)
			}
		}
	}
}

func checkNoParallelTeamTurn(arg NoParallelTeamTurnArg, obs *Observation) CheckResult {
	overlaps := obs.TeamTurnOverlaps
	passed := len(overlaps) > 0
	if arg.Expected {
		passed = len(overlaps) == 0
	}
	shown := overlaps
	if len(shown) > 3 {
		shown = shown[:3]
	}
	return checkResult("no_parallel_team_turn", passed,
		fmt.Sprintf("overlapping team turns: %d %v", len(overlaps), shown))
}

func checkTurnOrigin(arg TurnOriginArg, obs *Observation) CheckResult {
	origins := obs.TurnOrigins
	if arg.Origin != nil {
		if len(origins) == 0 || origins[0] != *arg.Origin {
			return checkResult("turn_origin", false,
				fmt.Sprintf("first turn origin=%v want %q", firstN(origins, 1), *arg.Origin))
		}
	}
	if len(arg.Order) > 0 {
		positions := make([]int, 0, len(arg.Order))
		for _, item := range arg.Order {
			index := -1
			for i, origin := range origins {
				if origin == item {
					index = i
					break
				}
			}
			if index < 0 {
				return checkResult("turn_origin", false, fmt.Sprintf("origin %q missing from %v", item, origins))
			}
			positions = append(positions, index)
		}
		for i := 1; i < len(positions); i++ {
			if positions[i] < positions[i-1] {
				return checkResult("turn_origin", false,
					fmt.Sprintf("origins %v do not follow order %v", origins, arg.Order))
			}
		}
		if arg.Unique {
			for _, item := range arg.Order {
				count := 0
				for _, origin := range origins {
					if origin == item {
						count++
					}
				}
				if count != 1 {
					return checkResult("turn_origin", false,
						fmt.Sprintf("origin %q appears %d times in %v, want 1", item, count, origins))
				}
			}
		}
	}
	return checkResult("turn_origin", true, fmt.Sprintf("turn origins: %v", origins))
}

func firstN(values []string, n int) []string {
	if len(values) < n {
		return values
	}
	return values[:n]
}

func checkMailboxRoundtrip(arg MailboxRoundtripArg, obs *Observation) CheckResult {
	team := strings.TrimSpace(arg.Team)
	if team == "" {
		return checkResult("mailbox_roundtrip", false, "team is required")
	}
	perMessage := map[string]map[string]bool{}
	for _, event := range obs.MailboxEvents {
		if event.ToTeam == team && event.MessageID != "" {
			if perMessage[event.MessageID] == nil {
				perMessage[event.MessageID] = map[string]bool{}
			}
			perMessage[event.MessageID][event.Type] = true
		}
	}
	needed := []string{
		"session.mailbox.message.enqueued",
		"session.mailbox.message.claimed",
		"session.mailbox.message.delivered",
	}
	for messageID, types := range perMessage {
		complete := true
		for _, item := range needed {
			if !types[item] {
				complete = false
				break
			}
		}
		if complete {
			return checkResult("mailbox_roundtrip", true,
				fmt.Sprintf("mailbox message %s delivered to %s", messageID, team))
		}
	}
	var firstEnd int64 = -1
	for _, span := range obs.TeamTurnSpans {
		if span.TeamID != team || span.EndSeq == nil {
			continue
		}
		if firstEnd == -1 || *span.EndSeq < firstEnd {
			firstEnd = *span.EndSeq
		}
	}
	if firstEnd >= 0 {
		laterTurn := false
		for _, start := range obs.TurnStarts {
			if start.Seq > firstEnd {
				laterTurn = true
				break
			}
		}
		laterTeam := false
		for _, span := range obs.TeamTurnSpans {
			if span.TeamID != team && span.StartSeq > firstEnd {
				laterTeam = true
				break
			}
		}
		if laterTurn && laterTeam {
			return checkResult("mailbox_roundtrip", true,
				fmt.Sprintf("%s finished then its activator was woken by a later turn", team))
		}
	}
	return checkResult("mailbox_roundtrip", false,
		fmt.Sprintf("no completed mailbox/delivery roundtrip for %s; mailbox events: %d", team, len(obs.MailboxEvents)))
}

// summarize computes quality (share of applicable checks passed) and whether
// every applicable check passed.
func summarize(results []CheckResult) (float64, bool) {
	applicable, passed := 0, 0
	for _, item := range results {
		if !item.Applicable {
			continue
		}
		applicable++
		if item.Passed != nil && *item.Passed {
			passed++
		}
	}
	if applicable == 0 {
		return 0, false
	}
	return float64(passed) / float64(applicable), passed == applicable
}

var _ = path.Join
