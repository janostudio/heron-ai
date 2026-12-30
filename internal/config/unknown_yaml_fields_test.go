package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestCheckYAMLFieldsAcceptsKnownFlowKeys(t *testing.T) {
	data := []byte(`
id: demo
entry: frontdesk
teams:
  frontdesk:
    team: help
    can_activate: [research]
    lifecycle: shared
    inputs:
      user_message: true
      flow_records: [TaskBrief]
    on_proceed: [research]
  research:
    team: research
    inputs:
      - from: frontdesk
        record: TaskBrief
`)
	if got := CheckYAMLFields(data, types.Flow{}); len(got) != 0 {
		t.Fatalf("known flow keys reported as unknown: %v", got)
	}
}

func TestCheckYAMLFieldsAcceptsKnownTeamCallKeys(t *testing.T) {
	data := []byte(`
id: research
calls:
  ask:
    type: agent
    agent: researcher
    inputs:
      user_message: true
    output:
      record: ResearchReply
    responsibility: answer the question
  act:
    type: command
    command: "echo hi"
    allow_failure: true
  notify:
    type: webhook
    url: https://example.test/hook
    method: POST
    timeout: 5s
  route:
    type: classify
    state_from: user_message
    verdict_from: kind
    noul_threshold: 0.5
    model: decision-model
    questions:
      - id: kind
        type: choice
        instructions: pick one
        options: [a, b]
  nested:
    type: classify
    classify:
      state_from: user_message
      questions:
        - id: q
          instructions: pick
    depends_on: [ask]
`)
	if got := CheckYAMLFields(data, types.Team{}); len(got) != 0 {
		t.Fatalf("known team/call keys reported as unknown: %v", got)
	}
}

func TestCheckYAMLFieldsAcceptsKnownAgentFrontmatter(t *testing.T) {
	data := []byte(`
name: reviewer
persona:
  role: reviewer
  goal: find issues
  backstory: reviews diffs
model:
  model: m
  reasoning:
    effort: low
tools:
  builtin: [Read, Grep]
skills: [heron-prompt]
rules: [evidence]
loop:
  max_rounds: 0
hitl:
  enabled: true
`)
	if got := CheckYAMLFields(data, types.AgentConfig{}); len(got) != 0 {
		t.Fatalf("known agent keys reported as unknown: %v", got)
	}
}

func TestCheckYAMLFieldsReportsUnknownKeysWithSuggestion(t *testing.T) {
	flow := []byte(`
id: demo
entry: main
teams:
  main:
    team: help
    can_activte: [other]
`)
	got := CheckYAMLFields(flow, types.Flow{})
	if len(got) != 1 || got[0].Path != "teams.main.can_activte" || got[0].Suggestion != "can_activate" {
		t.Fatalf("got %v, want one unknown field teams.main.can_activte suggesting can_activate", got)
	}

	team := []byte(`
id: research
calls:
  ask:
    type: agent
    agent: researcher
    timeoutt: 5s
`)
	got = CheckYAMLFields(team, types.Team{})
	if len(got) != 1 || got[0].Path != "calls.ask.timeoutt" || got[0].Suggestion != "timeout" {
		t.Fatalf("got %v, want one unknown field calls.ask.timeoutt suggesting timeout", got)
	}
}

func TestCheckYAMLFieldsIgnoresMalformedAndEmpty(t *testing.T) {
	if got := CheckYAMLFields([]byte("id: [unclosed"), types.Flow{}); got != nil {
		t.Fatalf("malformed YAML: got %v, want nothing", got)
	}
	if got := CheckYAMLFields(nil, types.Flow{}); got != nil {
		t.Fatalf("empty document: got %v, want nothing", got)
	}
}

func TestUnknownDefinitionFieldsReadsThroughTheLoader(t *testing.T) {
	dir := t.TempDir()
	agents := filepath.Join(dir, ".agents")
	mustWrite(t, filepath.Join(agents, "flows", "default.yml"), `
id: demo
entry: main
teams:
  main:
    team: help
    can_activte: [other]
`)
	mustWrite(t, filepath.Join(agents, "teams", "help.yml"), `
id: help
calls:
  answer:
    type: agent
    agent: helper
    timeoutt: 5s
`)
	mustWrite(t, filepath.Join(agents, "agents", "helper", "AGENT.md"), `---
name: helper
lopp:
  max_rounds: 0
---
你是助手。
`)

	got := NewConfigLoader(dir).UnknownDefinitionFields(".agents/flows/default.yml")
	paths := make([]string, 0, len(got))
	for _, item := range got {
		paths = append(paths, item.Field.Path)
	}
	want := map[string]bool{
		"teams.main.can_activte": true,
		"calls.answer.timeoutt":  true,
		"lopp":                   true,
	}
	for _, path := range paths {
		if !want[path] {
			t.Fatalf("unexpected unknown field %q in %v", path, paths)
		}
		delete(want, path)
	}
	if len(want) != 0 {
		t.Fatalf("missing unknown fields %v in %v", want, paths)
	}
	for _, item := range got {
		if item.File == "" {
			t.Fatalf("warning has no file: %v", item)
		}
	}
}

// The shipped examples are the first files a new user copies; a warning on
// them would be a schema this check has not caught up with rather than a
// mistake in the configuration.
func TestRepositoryExamplesMatchTheYAMLSchema(t *testing.T) {
	root := filepath.Join("..", "..", "examples")
	checked := 0
	var out []DefinitionFieldWarning
	err := filepath.WalkDir(filepath.Join(root), func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() {
			return walkErr
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		rel, _ := filepath.Rel(root, path)
		switch {
		case entry.Name() == "AGENT.md":
			yamlText := extractFrontmatterYAML(data)
			if len(yamlText) == 0 {
				return nil
			}
			checked++
			for _, field := range CheckYAMLFields(yamlText, types.AgentConfig{}) {
				out = append(out, DefinitionFieldWarning{File: rel, Field: field})
			}
		case strings.HasSuffix(entry.Name(), ".yml") || strings.HasSuffix(entry.Name(), ".yaml"):
			// Flow and team files share the .yml suffix; tell them apart by the
			// directory they live in: teams/ holds Team definitions, flows/ and
			// the .agents root hold Flow definitions.
			target := any(types.Flow{})
			if filepath.Base(filepath.Dir(rel)) == "teams" {
				target = types.Team{}
			}
			checked++
			for _, field := range CheckYAMLFields(data, target) {
				out = append(out, DefinitionFieldWarning{File: rel, Field: field})
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk examples: %v", err)
	}
	if checked == 0 {
		t.Skip("no example definitions found")
	}
	if len(out) != 0 {
		t.Fatalf("example definitions reported unknown fields: %v", out)
	}
}

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}
