package evalrun

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeSessionEvents(t *testing.T, events []map[string]any) *Observation {
	t.Helper()
	dir := t.TempDir()
	var lines []string
	for _, event := range events {
		data, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, string(data))
	}
	if err := os.WriteFile(filepath.Join(dir, "agent.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	obs, err := observeSession(dir)
	if err != nil {
		t.Fatal(err)
	}
	return obs
}

func baseEvents() []map[string]any {
	return []map[string]any{
		{"seq": 1, "type": "session.turn.started", "flow_session_id": "fs_demo", "payload": map[string]any{"turn": map[string]any{"origin": "user"}}},
		{"seq": 2, "type": "session.turn.ended", "flow_session_id": "fs_demo", "payload": map[string]any{"stop_reason": "end_turn", "reply": "done: total=42", "session": map[string]any{"status": "idle"}}},
	}
}

func toolEvents(calls []map[string]any) []map[string]any {
	events := []map[string]any{}
	seq := 1
	for index, call := range calls {
		events = append(events,
			map[string]any{
				"seq": seq, "type": "session.tool_call.started", "flow_session_id": "fs_demo",
				"payload": map[string]any{"tool_call_id": "c" + string(rune('0'+index)), "tool_name": call["name"], "arguments": call["args"]},
			})
		seq++
		events = append(events, map[string]any{
			"seq": seq, "type": "session.tool_call.completed", "flow_session_id": "fs_demo",
			"payload": map[string]any{"tool_call_id": "c" + string(rune('0'+index)), "tool_name": call["name"], "exit_code": 0},
		})
		seq++
	}
	return events
}

func TestLoadRepositoryCases(t *testing.T) {
	cases, err := LoadCases(filepath.Join("..", "..", "eval", "cases"))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(cases) != 11 {
		t.Fatalf("cases = %d, want 11", len(cases))
	}
	ids := map[string]bool{}
	for _, sample := range cases {
		ids[sample.ID] = true
	}
	for _, want := range []string{"l1-convergence-rename", "l2-record-handoff", "l3-mailbox-roundtrip"} {
		if !ids[want] {
			t.Fatalf("missing case %s", want)
		}
	}
}

func writeUserCase(t *testing.T, root string, sample map[string]any) {
	t.Helper()
	caseDir := filepath.Join(root, "l1-demo")
	if err := os.MkdirAll(caseDir, 0o755); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(sample)
	if err := os.WriteFile(filepath.Join(caseDir, "dataset.jsonl"), append(data, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

func userSample() map[string]any {
	return map[string]any{
		"id":    "l1-demo",
		"input": "do the thing",
		"metadata": map[string]any{
			"heron":  map[string]any{"scaffold": "user", "target": map[string]any{"kind": "agent", "name": "coder"}},
			"checks": []any{map[string]any{"turn_status": "completed"}},
		},
	}
}

func TestUserScaffoldValidation(t *testing.T) {
	root := t.TempDir()
	writeUserCase(t, root, userSample())
	cases, err := LoadCases(root)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cases[0].Heron.Target == nil || cases[0].Heron.Target.Kind != "agent" || cases[0].Heron.Fixture != "empty" {
		t.Fatalf("unexpected heron: %+v", cases[0].Heron)
	}

	bad := func(mutate func(map[string]any)) error {
		root := t.TempDir()
		sample := userSample()
		mutate(sample)
		writeUserCase(t, root, sample)
		_, err := LoadCases(root)
		return err
	}
	sample := func() map[string]any { return userSample() }

	if err := bad(func(s map[string]any) {
		heron := s["metadata"].(map[string]any)["heron"].(map[string]any)
		delete(heron, "target")
	}); err == nil || !strings.Contains(err.Error(), "requires metadata.heron.target") {
		t.Fatalf("expected missing target error, got %v", err)
	}
	if err := bad(func(s map[string]any) {
		heron := s["metadata"].(map[string]any)["heron"].(map[string]any)
		heron["target"] = map[string]any{"kind": "team", "name": "../escape"}
	}); err == nil || !strings.Contains(err.Error(), "may only use") {
		t.Fatalf("expected unsafe name error, got %v", err)
	}
	if err := bad(func(s map[string]any) {
		heron := s["metadata"].(map[string]any)["heron"].(map[string]any)
		heron["fixture"] = "workspace"
		s["metadata"].(map[string]any)["workspace_template"] = "l1-demo/fixtures/workspace"
	}); err == nil || !strings.Contains(err.Error(), "cannot be combined") {
		t.Fatalf("expected fixture/template conflict, got %v", err)
	}
	if err := bad(func(s map[string]any) {
		s["metadata"].(map[string]any)["checks"] = []any{map[string]any{"no_such_check": true}}
	}); err == nil || !strings.Contains(err.Error(), "unknown check") {
		t.Fatalf("expected unknown check error, got %v", err)
	}
	if err := bad(func(s map[string]any) {
		s["metadata"].(map[string]any)["checks"] = []any{map[string]any{"final_text_matches": "("}}
	}); err == nil || !strings.Contains(err.Error(), "valid regex") {
		t.Fatalf("expected regex error, got %v", err)
	}
	_ = sample
}

func TestTargetRejectedForRepositoryScaffold(t *testing.T) {
	root := t.TempDir()
	caseDir := filepath.Join(root, "demo-case")
	if err := os.MkdirAll(filepath.Join(caseDir, "fixtures", "repo"), 0o755); err != nil {
		t.Fatal(err)
	}
	sample := map[string]any{
		"id":    "demo-case",
		"input": "x",
		"metadata": map[string]any{
			"heron":              map[string]any{"scaffold": "agent", "target": map[string]any{"kind": "agent", "name": "coder"}},
			"workspace_template": "demo-case/fixtures/repo",
			"checks":             []any{map[string]any{"turn_status": "completed"}},
		},
	}
	data, _ := json.Marshal(sample)
	if err := os.WriteFile(filepath.Join(caseDir, "dataset.jsonl"), append(data, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadCases(root); err == nil || !strings.Contains(err.Error(), "only valid with scaffold user") {
		t.Fatalf("expected target rejection, got %v", err)
	}
}

func TestChecksBasicAndNewOnes(t *testing.T) {
	events := append(toolEvents([]map[string]any{
		{"name": "Write", "args": map[string]any{"file": "out/report.md", "mode": "replace", "max_bytes": 10}},
		{"name": "Bash", "args": map[string]any{"command": "echo hi"}},
	}), baseEvents()...)
	obs := writeSessionEvents(t, events)
	workdir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workdir, "out"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workdir, "out", "report.md"), []byte("total=42\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	checks, err := parseChecksFromJSON(t, []any{
		map[string]any{"turn_status": "completed"},
		map[string]any{"tool_called": map[string]any{"name": "Write", "times": map[string]any{"min": 1}}},
		map[string]any{"tool_arguments": map[string]any{"name": "Write", "match": map[string]any{"file": "report.md", "max_bytes": 10}}},
		map[string]any{"file_exists": map[string]any{"glob": "out/*.md", "min_bytes": 1}},
		map[string]any{"file_contains": map[string]any{"glob": "out/*.md", "text": "total=42"}},
		map[string]any{"final_text_contains": []any{"total=42"}},
		map[string]any{"final_text_matches": `total=\d+`},
		map[string]any{"no_failed_tool_calls": true},
	})
	if err != nil {
		t.Fatal(err)
	}
	results := Evaluate(checks, obs, workdir, time.Second)
	for _, result := range results {
		if result.Passed == nil || !*result.Passed {
			t.Fatalf("check %s failed: %s", result.Check, result.Detail)
		}
	}
	// Failure cases: wrong text, missing argument, non-matching regex.
	badChecks, err := parseChecksFromJSON(t, []any{
		map[string]any{"file_contains": map[string]any{"glob": "out/*.md", "text": "nope"}},
		map[string]any{"tool_arguments": map[string]any{"name": "Write", "match": map[string]any{"file": "missing.md"}}},
		map[string]any{"final_text_matches": "^sum="},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, result := range Evaluate(badChecks, obs, workdir, time.Second) {
		if result.Passed != nil && *result.Passed {
			t.Fatalf("check %s should fail", result.Check)
		}
	}
	// A glob escaping the workspace is rejected at load time.
	if _, err := parseChecksFromJSON(t, []any{map[string]any{"file_exists": map[string]any{"glob": "../*"}}}); err == nil ||
		!strings.Contains(err.Error(), "must stay inside the workspace") {
		t.Fatalf("expected escaping glob rejection, got %v", err)
	}
}

func parseChecksFromJSON(t *testing.T, raw []any) ([]Check, error) {
	t.Helper()
	var checks []Check
	for index, item := range raw {
		data, _ := json.Marshal(item)
		var spec map[string]json.RawMessage
		if err := json.Unmarshal(data, &spec); err != nil {
			return nil, err
		}
		check, err := parseCheck(spec, "checks["+string(rune('0'+index))+"]")
		if err != nil {
			return nil, err
		}
		checks = append(checks, check)
	}
	return checks, nil
}

func TestToolCallStreakAndFailedClasses(t *testing.T) {
	events := []map[string]any{
		{"seq": 1, "type": "session.tool_call.started", "flow_session_id": "fs_demo", "payload": map[string]any{"tool_call_id": "c1", "tool_name": "Bash", "arguments": map[string]any{"command": "a"}}},
		{"seq": 2, "type": "session.tool_call.failed", "flow_session_id": "fs_demo", "payload": map[string]any{"tool_call_id": "c1", "tool_name": "Bash", "error": "exit 1", "error_class": "command_failed"}},
		{"seq": 3, "type": "session.tool_call.started", "flow_session_id": "fs_demo", "payload": map[string]any{"tool_call_id": "c2", "tool_name": "Bash", "arguments": map[string]any{"command": "b"}}},
		{"seq": 4, "type": "session.tool_call.failed", "flow_session_id": "fs_demo", "payload": map[string]any{"tool_call_id": "c2", "tool_name": "Bash", "error": "denied", "error_class": "permission_policy"}},
		{"seq": 5, "type": "session.turn.ended", "flow_session_id": "fs_demo", "payload": map[string]any{"stop_reason": "end_turn"}},
	}
	obs := writeSessionEvents(t, events)
	checks, err := parseChecksFromJSON(t, []any{
		map[string]any{"no_failed_tool_calls": map[string]any{"max": 0, "ignore_classes": []any{"command_failed", "not_found"}}},
		map[string]any{"tool_call_streak": map[string]any{"tool": "Bash", "max": 1}},
		map[string]any{"turn_status": "completed"},
	})
	if err != nil {
		t.Fatal(err)
	}
	results := Evaluate(checks, obs, t.TempDir(), time.Second)
	if results[0].Passed == nil || *results[0].Passed {
		t.Fatalf("no_failed_tool_calls should fail on permission_policy: %+v", results[0])
	}
	if results[1].Passed == nil || !*results[1].Passed {
		t.Fatalf("streak should pass with distinct arguments: %+v", results[1])
	}
}

func TestTeamFlowChecks(t *testing.T) {
	events := []map[string]any{
		{"seq": 1, "type": "session.turn.started", "flow_session_id": "fs_demo", "payload": map[string]any{"turn": map[string]any{"origin": "user"}}},
		{"seq": 2, "type": "session.record.published", "flow_session_id": "fs_demo", "payload": map[string]any{"record": map[string]any{"name": "DiagnosisReport"}}},
		{"seq": 3, "type": "session.record.consumed", "flow_session_id": "fs_demo", "payload": map[string]any{"record": map[string]any{"name": "DiagnosisReport"}}},
		{"seq": 4, "type": "session.team_turn.started", "flow_session_id": "fs_demo", "team_id": "analyze", "team_turn_id": "tt_1", "payload": map[string]any{}},
		{"seq": 5, "type": "session.team_turn.ended", "flow_session_id": "fs_demo", "team_id": "analyze", "team_turn_id": "tt_1", "payload": map[string]any{}},
		{"seq": 6, "type": "session.turn.started", "flow_session_id": "fs_demo", "payload": map[string]any{"turn": map[string]any{"origin": "tool"}}},
		{"seq": 7, "type": "session.team_turn.started", "flow_session_id": "fs_demo", "team_id": "front", "team_turn_id": "tt_2", "payload": map[string]any{}},
		{"seq": 8, "type": "session.turn.ended", "flow_session_id": "fs_demo", "payload": map[string]any{"stop_reason": "end_turn"}},
	}
	obs := writeSessionEvents(t, events)
	checks, err := parseChecksFromJSON(t, []any{
		map[string]any{"record_consumed": map[string]any{"name": "DiagnosisReport"}},
		map[string]any{"team_activated": map[string]any{"team": "analyze", "times": map[string]any{"min": 1}}},
		map[string]any{"no_parallel_team_turn": true},
		map[string]any{"turn_origin": map[string]any{"origin": "user"}},
		map[string]any{"mailbox_roundtrip": map[string]any{"team": "analyze"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, result := range Evaluate(checks, obs, t.TempDir(), time.Second) {
		if result.Passed == nil || !*result.Passed {
			t.Fatalf("check %s failed: %s", result.Check, result.Detail)
		}
	}
}

func writeTranscript(t *testing.T, workspace, sessionID, callID, text string) {
	t.Helper()
	dir := filepath.Join(workspace, ".agents", "data", "sessions", sessionID, "transcripts")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{
		"version": 1,
		"id":      sessionID + ":main:" + callID,
		"call_id": callID,
		"messages": []map[string]any{
			{"role": "assistant", "content": text},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	name := sessionID + ":main:" + callID + ".json"
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestTranscriptIsolatedReadsSessionTranscripts(t *testing.T) {
	checks, err := parseChecksFromJSON(t, []any{
		map[string]any{"transcript_isolated": map[string]any{
			"calls":   []any{"a", "b"},
			"markers": []any{"FACT_A", "FACT_B"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	obs := writeSessionEvents(t, baseEvents())

	workspace := t.TempDir()
	writeTranscript(t, workspace, "fs_demo", "a", "my fact is FACT_A")
	writeTranscript(t, workspace, "fs_demo", "b", "my fact is FACT_B")
	if results := Evaluate(checks, obs, workspace, time.Second); results[0].Passed == nil || !*results[0].Passed {
		t.Fatalf("isolated transcripts should pass: %s", results[0].Detail)
	}

	workspace = t.TempDir()
	writeTranscript(t, workspace, "fs_demo", "a", "my facts are FACT_A and FACT_B")
	writeTranscript(t, workspace, "fs_demo", "b", "my fact is FACT_B")
	if results := Evaluate(checks, obs, workspace, time.Second); results[0].Passed == nil || *results[0].Passed {
		t.Fatalf("cross-call marker should fail: %s", results[0].Detail)
	}

	workspace = t.TempDir()
	writeTranscript(t, workspace, "fs_demo", "a", "my fact is FACT_A")
	results := Evaluate(checks, obs, workspace, time.Second)
	if results[0].Passed == nil || *results[0].Passed || !strings.Contains(results[0].Detail, "missing transcripts for calls: b") {
		t.Fatalf("missing transcript should fail: %s", results[0].Detail)
	}
}

func sourceWorkspace(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	source := filepath.Join(root, "user-ws")
	agents := filepath.Join(source, ".agents")
	mustWrite := func(rel, body string) {
		path := filepath.Join(agents, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("agents/coder/AGENT.md", "---\nname: coder\ntools:\n  builtin:\n    - Bash\n    - Write\n---\n\nFix things.\n")
	mustWrite("teams/report.yml", "id: report\ngoal: Make a report.\n\ncalls:\n  work:\n    type: agent\n    agent: coder\n    inputs:\n      user_message: true\n    output:\n      record: TaskResult\n\noutput:\n  from: work\n  record: TaskResult\n")
	mustWrite("teams/frontdesk.yml", "id: frontdesk\ngoal: answer\n\ncalls:\n  receptionist:\n    type: agent\n    agent: coder\n    inputs:\n      user_message: true\n      flow_records: [OwnerReply]\n    output:\n      record: CoordinatorReply\n\noutput:\n  from: receptionist\n  record: CoordinatorReply\n")
	mustWrite("teams/dev_lead.yml", "id: dev-lead\ngoal: lead\n\ncalls:\n  work:\n    type: agent\n    agent: coder\n    inputs:\n      user_message: true\n    output:\n      record: OwnerReply\n\noutput:\n  from: work\n  record: OwnerReply\n")
	mustWrite("flows/default.yml", "id: default\nentry: frontdesk\nteams:\n  frontdesk:\n    team: frontdesk\n    inputs:\n      user_message: true\n  dev-lead:\n    team: dev-lead\n    inputs:\n      user_message: true\n")
	mustWrite("models.json", "{\"model\":\"m1\",\"models\":[]}")
	mustWrite("settings.json", "{\"logging\":{\"level\":\"info\"},\"tools\":{\"repl\":{\"enabled\":true}}}")
	mustWrite("data/sessions/old/flow.jsonl", "{}\n")
	if err := os.MkdirAll(filepath.Join(agents, "evals", "cases"), 0o755); err != nil {
		t.Fatal(err)
	}
	// symlinked skill pointing outside the workspace
	external := filepath.Join(root, "shared-skills", "ext")
	if err := os.MkdirAll(external, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(external, "SKILL.md"), []byte("---\nname: ext\n---\n\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(agents, "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, filepath.Join(agents, "skills", "ext")); err != nil {
		t.Fatal(err)
	}
	return source
}

func TestPrepareUserWorkspaceAgentAndSymlink(t *testing.T) {
	source := sourceWorkspace(t)
	workspace := t.TempDir()
	heron := HeronConfig{Scaffold: "user", Target: &Target{Kind: "agent", Name: "coder"}, Fixture: "empty"}
	reasons, flow := prepareUserWorkspace(workspace, source, heron, "keep")
	if len(reasons) > 0 {
		t.Fatalf("reasons: %v", reasons)
	}
	if flow != evalFlowRel {
		t.Fatalf("flow = %s", flow)
	}
	if _, err := os.Stat(filepath.Join(workspace, flow)); err != nil {
		t.Fatalf("wrapper flow missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(workspace, ".agents", "skills", "ext", "SKILL.md")); err != nil {
		t.Fatalf("symlinked skill not copied: %v", err)
	}
	if _, err := os.Stat(filepath.Join(workspace, ".agents", "data")); err == nil {
		t.Fatalf("runtime data must not be copied")
	}
	if _, err := os.Stat(filepath.Join(workspace, ".agents", "evals")); err == nil {
		t.Fatalf("eval cases must not be copied")
	}
}

func TestPrepareUserWorkspaceTeamKeepsFlowBindings(t *testing.T) {
	source := sourceWorkspace(t)
	workspace := t.TempDir()
	heron := HeronConfig{Scaffold: "user", Target: &Target{Kind: "team", Name: "frontdesk"}}
	reasons, flow := prepareUserWorkspace(workspace, source, heron, "keep")
	if len(reasons) > 0 {
		t.Fatalf("reasons: %v", reasons)
	}
	raw, err := os.ReadFile(filepath.Join(workspace, flow))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if !strings.Contains(text, "entry: frontdesk") || !strings.Contains(text, "dev-lead:") {
		t.Fatalf("wrapper flow must keep other bindings and point entry at the target:\n%s", text)
	}
}

func TestPrepareUserWorkspaceArmMergesSettings(t *testing.T) {
	source := sourceWorkspace(t)
	workspace := t.TempDir()
	heron := HeronConfig{Scaffold: "user", Target: &Target{Kind: "agent", Name: "coder"}}
	if _, _ = prepareUserWorkspace(workspace, source, heron, "repl-on"); false {
		t.Fatal("unreachable")
	}
	if _, err := os.Stat(filepath.Join(workspace, ".agents", "agents", "coder", "AGENT.md")); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(workspace, ".agents", "agents", "coder", "AGENT.md"))
	if !strings.Contains(string(raw), "REPL") {
		t.Fatalf("repl-on arm must rewrite tool declarations:\n%s", raw)
	}
	settingsRaw, _ := os.ReadFile(filepath.Join(workspace, ".agents", "settings.json"))
	var settings map[string]any
	if err := json.Unmarshal(settingsRaw, &settings); err != nil {
		t.Fatal(err)
	}
	logging := settings["logging"].(map[string]any)
	if logging["level"] != "info" {
		t.Fatalf("other settings keys must survive: %v", settings)
	}
}

func TestMissingTargetReportsReason(t *testing.T) {
	source := sourceWorkspace(t)
	workspace := t.TempDir()
	heron := HeronConfig{Scaffold: "user", Target: &Target{Kind: "agent", Name: "missing"}}
	reasons, _ := prepareUserWorkspace(workspace, source, heron, "keep")
	if len(reasons) == 0 || !strings.Contains(strings.Join(reasons, ";"), "target agent not found") {
		t.Fatalf("expected missing target reason, got %v", reasons)
	}
}

func TestResolveRunDefaultsAndConfig(t *testing.T) {
	cfg := evalConfig{Arm: "repl-off", Output: "custom"}
	defaults, err := resolveRunDefaults(cfg, "", 3, 30, "", false, ".")
	if err != nil {
		t.Fatal(err)
	}
	if defaults.Arm != "repl-off" || defaults.Epochs != 3 || defaults.Timeout != 30 || defaults.Output != "custom" {
		t.Fatalf("unexpected defaults: %+v", defaults)
	}
	defaults, err = resolveRunDefaults(evalConfig{}, "repl-on", 0, 0, "cli-out", false, ".")
	if err != nil || defaults.Arm != "repl-on" || defaults.Output != "cli-out" {
		t.Fatalf("unexpected defaults: %+v err=%v", defaults, err)
	}
	// user cases default to keep and a workspace output dir
	defaults, err = resolveRunDefaults(evalConfig{}, "", 0, 0, "", true, "/tmp/ws")
	if err != nil || defaults.Arm != "keep" || !strings.Contains(defaults.Output, ".agents") {
		t.Fatalf("unexpected user defaults: %+v err=%v", defaults, err)
	}
}

func TestResolveModelRegistryAndEnvExpansion(t *testing.T) {
	cfg := evalConfig{
		Model: "m1",
		Models: []map[string]any{
			{"name": "m1", "protocol": "openai_chat", "base_url": "https://example.com/v1", "api_key": "k1", "extra": "kept"},
		},
	}
	model, endpoint, err := resolveModel(cfg, "")
	if err != nil || model != "m1" || endpoint.APIKey != "k1" {
		t.Fatalf("resolve: %+v err=%v", endpoint, err)
	}
	if endpoint.Entry["extra"] != "kept" {
		t.Fatalf("entry extras must be preserved: %v", endpoint.Entry)
	}
	if _, _, err := resolveModel(cfg, "missing"); err == nil || !strings.Contains(err.Error(), "not listed") {
		t.Fatalf("expected not listed error, got %v", err)
	}
	t.Setenv("MY_KEY", "secret")
	flat := evalConfig{Model: "m1", BaseURL: "https://example.com/v1", APIKey: "${MY_KEY}"}
	_, endpoint, err = resolveModel(flat, "")
	if err != nil || endpoint.APIKey != "secret" {
		t.Fatalf("env expansion: %+v err=%v", endpoint, err)
	}
}

func TestCollectResultsLevelsAndDetail(t *testing.T) {
	root := t.TempDir()
	run := filepath.Join(root, "l1-demo", "keep", "run-1")
	if err := os.MkdirAll(run, 0o755); err != nil {
		t.Fatal(err)
	}
	result := map[string]any{
		"sample_id": "l1-demo", "arm": "keep", "level": "l1", "passed": true, "quality": 1.0,
		"execution_valid": true, "invalid_reasons": []any{},
		"checks": []any{map[string]any{"check": "turn_status", "passed": true, "applicable": true, "detail": "ok"}},
		"tokens": map[string]any{"total_tokens": 10, "prompt_tokens": 8}, "model_rounds": 1,
		"stop_reason": "end_turn", "target": map[string]any{"kind": "agent", "name": "coder"},
	}
	data, _ := json.Marshal(result)
	if err := os.WriteFile(filepath.Join(run, "result.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	observation, _ := json.Marshal(map[string]any{
		"reply":   "all done",
		"tools":   []any{map[string]any{"name": "Write"}, map[string]any{"name": "Bash"}},
		"records": []any{}, "team_turns": []any{},
	})
	if err := os.WriteFile(filepath.Join(run, "observation.json"), observation, 0o644); err != nil {
		t.Fatal(err)
	}
	summary, err := CollectResults(root, true)
	if err != nil {
		t.Fatal(err)
	}
	if summary["total"].(int) != 1 {
		t.Fatalf("total = %v", summary["total"])
	}
	arms := summary["arms"].(map[string]any)
	if arms["keep"].(map[string]any)["passed"].(int) != 1 {
		t.Fatalf("arms = %v", arms)
	}
	levels := summary["levels"].(map[string]any)
	if levels["l1"].(map[string]any)["passed"].(int) != 1 {
		t.Fatalf("levels = %v", levels)
	}
	details := summary["details"].([]map[string]any)
	if details[0]["reply"] != "all done" {
		t.Fatalf("detail reply = %v", details[0]["reply"])
	}
	tools := details[0]["tools"].(map[string]int)
	if tools["Write"] != 1 || tools["Bash"] != 1 {
		t.Fatalf("detail tools = %v", tools)
	}
}
