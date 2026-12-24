package evalrun

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestHashCaseSetStableAndSensitive(t *testing.T) {
	write := func(root, rel, content string) {
		t.Helper()
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	build := func(t *testing.T) (string, string) {
		t.Helper()
		base := t.TempDir()
		cases := filepath.Join(base, "cases")
		scaffolds := filepath.Join(base, "scaffolds")
		write(cases, "l1-a/dataset.jsonl", `{"id":"l1-a"}`+"\n")
		write(cases, "l1-a/fixtures/repo/main.go", "package main\n")
		write(scaffolds, "agent/.agents/agents/fixer/AGENT.md", "fix it\n")
		return cases, scaffolds
	}
	firstCases, firstScaffolds := build(t)
	first := hashCaseSet(firstCases, firstScaffolds)
	if len(first) != 64 {
		t.Fatalf("digest should be sha256 hex, got %q", first)
	}
	if again := hashCaseSet(firstCases, firstScaffolds); again != first {
		t.Fatalf("digest is not stable: %q vs %q", first, again)
	}
	// The same content under a different checkout must hash alike.
	secondCases, secondScaffolds := build(t)
	if moved := hashCaseSet(secondCases, secondScaffolds); moved != first {
		t.Fatalf("digest must not depend on the checkout path: %q vs %q", first, moved)
	}
	write(secondCases, "l1-a/dataset.jsonl", `{"id":"l1-a","input":"changed"}`+"\n")
	if changed := hashCaseSet(secondCases, secondScaffolds); changed == first {
		t.Fatal("editing a case must change the digest")
	}
	write(secondScaffolds, "agent/.agents/agents/fixer/AGENT.md", "fix it differently\n")
	if changed := hashCaseSet(secondCases, secondScaffolds); changed == first {
		t.Fatal("editing a scaffold must change the digest")
	}
}

func TestResolveCodeCommitReportsHeadAndDirty(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not available")
	}
	dir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		command := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-q")
	runGit("config", "user.email", "eval@example.com")
	runGit("config", "user.name", "eval")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "README.md")
	runGit("commit", "-q", "-m", "init")

	commit, dirty := resolveCodeCommit(dir)
	if len(commit) != 40 || dirty {
		t.Fatalf("clean checkout: commit=%q dirty=%v", commit, dirty)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	commitAgain, dirtyAgain := resolveCodeCommit(dir)
	if commitAgain != commit || !dirtyAgain {
		t.Fatalf("modified checkout: commit=%q dirty=%v", commitAgain, dirtyAgain)
	}
	if commit, dirty := resolveCodeCommit(t.TempDir()); commit != "" || dirty {
		t.Fatalf("non-repo dir must report empty, got commit=%q dirty=%v", commit, dirty)
	}
}

func TestCollectResultsShowsCommitAndCasesHash(t *testing.T) {
	root := t.TempDir()
	run := filepath.Join(root, "l1-demo", "repl-on", "run-1")
	if err := os.MkdirAll(run, 0o755); err != nil {
		t.Fatal(err)
	}
	result := map[string]any{
		"sample_id": "l1-demo", "arm": "repl-on", "passed": true, "quality": 1.0,
		"execution_valid": true, "invalid_reasons": []any{}, "checks": []any{},
		"tokens": map[string]any{"total_tokens": 10}, "model_rounds": 1,
		"stop_reason": "end_turn", "heron_commit": "0123456789abcdef0123456789abcdef01234567",
		"heron_dirty": true, "cases_hash": "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789",
	}
	data, _ := json.Marshal(result)
	if err := os.WriteFile(filepath.Join(run, "result.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	summary, err := CollectResults(root, true)
	if err != nil {
		t.Fatal(err)
	}
	commits, _ := summary["heron_commits"].([]string)
	if len(commits) != 1 || commits[0] != "0123456789abcdef0123456789abcdef01234567" {
		t.Fatalf("heron_commits = %v", summary["heron_commits"])
	}
	if dirty, _ := summary["heron_dirty"].(bool); !dirty {
		t.Fatalf("heron_dirty = %v", summary["heron_dirty"])
	}
	hashes, _ := summary["cases_hashes"].([]string)
	if len(hashes) != 1 || !strings.HasPrefix(hashes[0], "abcdef012345") {
		t.Fatalf("cases_hashes = %v", summary["cases_hashes"])
	}
	details, _ := summary["details"].([]map[string]any)
	if details[0]["heron_commit"] != "0123456789abcdef0123456789abcdef01234567" {
		t.Fatalf("detail heron_commit = %v", details[0]["heron_commit"])
	}
	var table strings.Builder
	PrintTable(&table, summary)
	if !strings.Contains(table.String(), "commit: 0123456789ab (dirty)") {
		t.Fatalf("table missing commit line:\n%s", table.String())
	}
	if !strings.Contains(table.String(), "cases: abcdef012345") {
		t.Fatalf("table missing cases line:\n%s", table.String())
	}
	var detail strings.Builder
	PrintDetails(&detail, details)
	if !strings.Contains(detail.String(), "commit=0123456789ab+dirty") {
		t.Fatalf("detail line missing commit:\n%s", detail.String())
	}
}
