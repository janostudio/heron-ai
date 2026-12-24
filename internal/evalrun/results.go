package evalrun

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type resultFile struct {
	SampleID       string         `json:"sample_id"`
	Arm            string         `json:"arm"`
	Level          string         `json:"level"`
	HeronCommit    string         `json:"heron_commit"`
	HeronDirty     bool           `json:"heron_dirty"`
	CasesHash      string         `json:"cases_hash"`
	Target         map[string]any `json:"target"`
	Passed         bool           `json:"passed"`
	Quality        float64        `json:"quality"`
	ExecutionValid bool           `json:"execution_valid"`
	InvalidReasons []string       `json:"invalid_reasons"`
	Checks         []CheckResult  `json:"checks"`
	Tokens         map[string]any `json:"tokens"`
	ModelRounds    int            `json:"model_rounds"`
	StopReason     string         `json:"stop_reason"`
}

type bucket struct {
	total        int
	valid        int
	passed       int
	tokens       int
	promptTokens int
	rounds       int
}

func (b *bucket) add(item resultFile) {
	b.total++
	if item.ExecutionValid {
		b.valid++
		if item.Passed {
			b.passed++
		}
	}
	b.tokens += int(asIntFloat(item.Tokens["total_tokens"]))
	b.promptTokens += int(asIntFloat(item.Tokens["prompt_tokens"]))
	b.rounds += item.ModelRounds
}

func (b *bucket) summary() map[string]any {
	passAt1 := 0.0
	if b.valid > 0 {
		passAt1 = float64(b.passed) / float64(b.valid)
	}
	perRound := 0.0
	if b.rounds > 0 {
		perRound = float64(int(float64(b.promptTokens)/float64(b.rounds)*10+0.5)) / 10
	}
	return map[string]any{
		"total":                   b.total,
		"valid":                   b.valid,
		"passed":                  b.passed,
		"pass_at_1":               passAt1,
		"total_tokens":            b.tokens,
		"prompt_tokens_per_round": perRound,
	}
}

type runEntry struct {
	path   string
	result resultFile
}

// CollectResults aggregates every result.json under runDir.
func CollectResults(runDir string, detail bool) (map[string]any, error) {
	root, err := filepath.Abs(runDir)
	if err != nil {
		return nil, err
	}
	var entries []runEntry
	if info, err := os.Stat(root); err == nil && info.IsDir() {
		var paths []string
		_ = filepath.WalkDir(root, func(current string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil || entry.IsDir() || entry.Name() != "result.json" {
				return nil
			}
			paths = append(paths, current)
			return nil
		})
		sort.Strings(paths)
		for _, path := range paths {
			raw, readErr := os.ReadFile(path)
			if readErr != nil {
				continue
			}
			var item resultFile
			if json.Unmarshal(raw, &item) != nil {
				continue
			}
			entries = append(entries, runEntry{path: path, result: item})
		}
	}
	byArm := map[string]*bucket{}
	byLevel := map[string]*bucket{}
	commits := map[string]bool{}
	casesHashes := map[string]bool{}
	dirty := false
	var details []map[string]any
	for _, entry := range entries {
		arm := entry.result.Arm
		if arm == "" {
			arm = "unknown"
		}
		if entry.result.HeronCommit != "" {
			commits[entry.result.HeronCommit] = true
		}
		if entry.result.HeronDirty {
			dirty = true
		}
		if entry.result.CasesHash != "" {
			casesHashes[entry.result.CasesHash] = true
		}
		if byArm[arm] == nil {
			byArm[arm] = &bucket{}
		}
		byArm[arm].add(entry.result)
		if entry.result.Level != "" {
			if byLevel[entry.result.Level] == nil {
				byLevel[entry.result.Level] = &bucket{}
			}
			byLevel[entry.result.Level].add(entry.result)
		}
		if detail {
			details = append(details, detailRow(entry))
		}
	}
	arms := map[string]any{}
	totalTokens := 0
	for arm, b := range byArm {
		arms[arm] = b.summary()
		totalTokens += b.tokens
	}
	levels := map[string]any{}
	for level, b := range byLevel {
		levels[level] = b.summary()
	}
	summary := map[string]any{
		"run_dir":       root,
		"total":         len(entries),
		"total_tokens":  totalTokens,
		"arms":          arms,
		"levels":        levels,
		"heron_commits": sortedKeys(commits),
		"heron_dirty":   dirty,
		"cases_hashes":  sortedKeys(casesHashes),
	}
	if detail {
		if details == nil {
			details = []map[string]any{}
		}
		summary["details"] = details
	}
	return summary, nil
}

func detailRow(entry runEntry) map[string]any {
	item := entry.result
	observation := map[string]any{}
	obsPath := filepath.Join(filepath.Dir(entry.path), "observation.json")
	if raw, err := os.ReadFile(obsPath); err == nil {
		_ = json.Unmarshal(raw, &observation)
	}
	toolCounts := map[string]int{}
	if tools, ok := observation["tools"].([]any); ok {
		for _, raw := range tools {
			if tool, ok := raw.(map[string]any); ok {
				name := asString(tool["name"])
				if name != "" {
					toolCounts[name]++
				}
			}
		}
	}
	reply := asString(observation["reply"])
	runes := []rune(reply)
	if len(runes) > 400 {
		reply = string(runes[:400])
	}
	checks := make([]map[string]any, 0, len(item.Checks))
	for _, check := range item.Checks {
		var passed any
		if check.Passed != nil {
			passed = *check.Passed
		}
		checks = append(checks, map[string]any{
			"check":      check.Check,
			"passed":     passed,
			"applicable": check.Applicable,
			"detail":     check.Detail,
		})
	}
	invalidReasons := item.InvalidReasons
	if invalidReasons == nil {
		invalidReasons = []string{}
	}
	target := item.Target
	if target == nil {
		target = map[string]any{}
	}
	return map[string]any{
		"sample_id":       item.SampleID,
		"level":           item.Level,
		"arm":             item.Arm,
		"heron_commit":    item.HeronCommit,
		"heron_dirty":     item.HeronDirty,
		"cases_hash":      item.CasesHash,
		"target":          target,
		"passed":          item.Passed,
		"quality":         item.Quality,
		"execution_valid": item.ExecutionValid,
		"invalid_reasons": invalidReasons,
		"checks":          checks,
		"tokens":          int(asIntFloat(item.Tokens["total_tokens"])),
		"model_rounds":    item.ModelRounds,
		"stop_reason":     item.StopReason,
		"tools":           toolCounts,
		"records":         observation["records"],
		"team_turns":      observation["team_turns"],
		"reply":           reply,
	}
}

func describeBucketTable(title string, buckets map[string]any) string {
	keys := make([]string, 0, len(buckets))
	for key := range buckets {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var b strings.Builder
	fmt.Fprintf(&b, "%-12s %5s %5s %6s %7s %8s\n", title, "total", "valid", "passed", "pass@1", "tokens")
	for _, key := range keys {
		item, _ := buckets[key].(map[string]any)
		total := asIntFloat(item["total"])
		valid := asIntFloat(item["valid"])
		passed := asIntFloat(item["passed"])
		passAt1, _ := item["pass_at_1"].(float64)
		tokens := asIntFloat(item["total_tokens"])
		fmt.Fprintf(&b, "%-12s %5d %5d %6d %7.3f %8d\n", key, int(total), int(valid), int(passed), passAt1, int(tokens))
	}
	return b.String()
}

func sortedKeys(values map[string]bool) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// PrintTable writes the arm and level summaries.
func PrintTable(out *strings.Builder, summary map[string]any) {
	fmt.Fprintf(out, "run dir: %s\n", asString(summary["run_dir"]))
	fmt.Fprintf(out, "runs: %d  tokens: %d\n", int(asIntFloat(summary["total"])), int(asIntFloat(summary["total_tokens"])))
	commits, _ := summary["heron_commits"].([]string)
	if len(commits) > 0 {
		shown := make([]string, 0, len(commits))
		for _, commit := range commits {
			shown = append(shown, shortDigest(commit))
		}
		line := "commit: " + strings.Join(shown, ", ")
		if dirty, _ := summary["heron_dirty"].(bool); dirty {
			line += " (dirty)"
		}
		out.WriteString(line + "\n")
	}
	casesHashes, _ := summary["cases_hashes"].([]string)
	if len(casesHashes) > 0 {
		shown := make([]string, 0, len(casesHashes))
		for _, hash := range casesHashes {
			shown = append(shown, shortDigest(hash))
		}
		out.WriteString("cases: " + strings.Join(shown, ", ") + "\n")
	}
	arms, _ := summary["arms"].(map[string]any)
	if len(arms) == 0 {
		out.WriteString("(no result.json found)\n")
		return
	}
	out.WriteString(describeBucketTable("arm", arms))
	if levels, ok := summary["levels"].(map[string]any); ok && len(levels) > 0 {
		out.WriteString(describeBucketTable("level", levels))
	}
}

// PrintDetails writes the per-run lines produced by results --detail.
func PrintDetails(out *strings.Builder, details []map[string]any) {
	for _, item := range details {
		status := "FAIL"
		if passed, _ := item["passed"].(bool); passed {
			status = "PASS"
		}
		level := ""
		if value := asString(item["level"]); value != "" {
			level = " level=" + value
		}
		stop := asString(item["stop_reason"])
		if stop == "" {
			stop = "-"
		}
		commitPart := ""
		if commit := asString(item["heron_commit"]); commit != "" {
			commitPart = " commit=" + shortDigest(commit)
			if dirty, _ := item["heron_dirty"].(bool); dirty {
				commitPart += "+dirty"
			}
		}
		fmt.Fprintf(out, "[%s] %s%s arm=%s valid=%v quality=%v tokens=%d rounds=%d stop=%s%s\n",
			status, asString(item["sample_id"]), level, asString(item["arm"]),
			item["execution_valid"], item["quality"], int(asIntFloat(item["tokens"])),
			int(asIntFloat(item["model_rounds"])), stop, commitPart)
		if reasons, ok := item["invalid_reasons"].([]any); ok && len(reasons) > 0 {
			parts := make([]string, 0, len(reasons))
			for _, reason := range reasons {
				parts = append(parts, fmt.Sprintf("%v", reason))
			}
			out.WriteString("  invalid: " + strings.Join(parts, "; ") + "\n")
		}
		if checks, ok := item["checks"].([]map[string]any); ok {
			for _, check := range checks {
				mark := "FAIL"
				if passed, isBool := check["passed"].(bool); isBool {
					if passed {
						mark = "pass"
					}
				} else if applicable, ok := check["applicable"].(bool); ok && !applicable {
					mark = "n/a"
				}
				fmt.Fprintf(out, "  check %s=%s: %s\n", asString(check["check"]), mark, asString(check["detail"]))
			}
		}
		if tools, ok := item["tools"].(map[string]int); ok && len(tools) > 0 {
			names := make([]string, 0, len(tools))
			for name := range tools {
				names = append(names, name)
			}
			sort.Strings(names)
			parts := make([]string, 0, len(names))
			for _, name := range names {
				parts = append(parts, fmt.Sprintf("%s=%d", name, tools[name]))
			}
			out.WriteString("  tools: " + strings.Join(parts, ", ") + "\n")
		}
		if records, ok := item["records"].([]any); ok && len(records) > 0 {
			parts := make([]string, 0, len(records))
			for _, record := range records {
				parts = append(parts, fmt.Sprintf("%v", record))
			}
			out.WriteString("  records: " + strings.Join(parts, ", ") + "\n")
		}
		if reply := asString(item["reply"]); reply != "" {
			clean := strings.ReplaceAll(reply, "\n", " ")
			runes := []rune(clean)
			if len(runes) > 300 {
				clean = string(runes[:300])
			}
			out.WriteString("  reply: " + clean + "\n")
		}
	}
}
