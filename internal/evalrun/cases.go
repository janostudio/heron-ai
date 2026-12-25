package evalrun

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// A case is one JSONL sample. Validation is strict on purpose: an unknown key
// or a misspelled check name would become a check that never runs and a sample
// that passes for the wrong reason.

var scaffolds = []string{"agent", "agent-compact", "team", "team-isolation", "flow", "flow-route", "flow-handoff", "user"}

var targetKinds = []string{"agent", "team", "flow"}
var fixtureKinds = []string{"empty", "workspace"}
var idPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// Target names the definition a user case exercises.
type Target struct {
	Kind string
	Name string
}

// HeronConfig is metadata.heron.
type HeronConfig struct {
	Scaffold   string
	Turns      []string
	WaitWakeup bool
	Target     *Target
	Fixture    string
}

// Check is one validated deterministic check with its typed argument.
type Check struct {
	Name string
	Arg  any
}

// Case is one validated sample.
type Case struct {
	ID                string
	Input             string
	Heron             HeronConfig
	WorkspaceTemplate string
	Checks            []Check
}

// Check argument types. Each parser in parseCheck fills exactly one of these.

type TurnStatusArg struct{ Expected string }

type VerifyCommandArg struct {
	Command    string
	ExpectExit int
}

type ToolCallStreakArg struct {
	Tool string
	Max  int
}

type NoFailedCallsArg struct {
	Simple        bool
	Expected      bool
	Max           int
	IgnoreClasses []string
}

type SurvivesCompactionArg struct{ Text string }

type ToolCalledArg struct {
	Name string
	Min  *int
	Max  *int
}

type ToolArgumentsArg struct {
	Name  string
	Match map[string]any
}

type FinalTextContainsArg struct{ Needles []string }

type FinalTextMatchesArg struct{ Pattern string }

type FileExistsArg struct {
	Glob     string
	MinBytes int
}

type FileContainsArg struct {
	Glob string
	Text string
}

type TeamActivatedArg struct {
	Team string
	Min  *int
	Max  *int
}

type RecordConsumedArg struct{ Name string }

type TranscriptIsolatedArg struct {
	Calls   []string
	Markers []string
}

type NoParallelTeamTurnArg struct{ Expected bool }

type TurnOriginArg struct {
	Origin *string
	Order  []string
	Unique bool
}

type MailboxRoundtripArg struct{ Team string }

func containsString(list []string, item string) bool {
	for _, value := range list {
		if value == item {
			return true
		}
	}
	return false
}

func keysOf(m map[string]json.RawMessage) []string {
	out := make([]string, 0, len(m))
	for key := range m {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}

func unknownKeys(m map[string]json.RawMessage, allowed ...string) []string {
	var out []string
	for key := range m {
		if !containsString(allowed, key) {
			out = append(out, key)
		}
	}
	sort.Strings(out)
	return out
}

func decodeString(raw json.RawMessage) (string, bool) {
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return "", false
	}
	return text, true
}

func decodeInt(raw json.RawMessage) (int, bool) {
	var number int
	if err := json.Unmarshal(raw, &number); err != nil {
		return 0, false
	}
	return number, true
}

func decodeBool(raw json.RawMessage) (bool, bool) {
	var value bool
	if err := json.Unmarshal(raw, &value); err != nil {
		return false, false
	}
	return value, true
}

func decodeStringList(raw json.RawMessage, minLen int) ([]string, bool) {
	var items []string
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, false
	}
	if len(items) < minLen {
		return nil, false
	}
	for _, item := range items {
		if strings.TrimSpace(item) == "" {
			return nil, false
		}
	}
	return items, true
}

func parseObject(raw json.RawMessage, where, name string) (map[string]json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("%s: %s takes an object", where, name)
	}
	return m, nil
}

func parseTimes(m map[string]json.RawMessage, where, name string, object map[string]json.RawMessage) (*int, *int, error) {
	raw, ok := object["times"]
	if !ok {
		return nil, nil, nil
	}
	times, err := parseObject(raw, where, name+".times")
	if err != nil {
		return nil, nil, err
	}
	if unknown := unknownKeys(times, "min", "max"); len(unknown) > 0 {
		return nil, nil, fmt.Errorf("%s: %s.times has unknown keys %v", where, name, unknown)
	}
	out := [2]*int{}
	for index, bound := range []string{"min", "max"} {
		value, ok := times[bound]
		if !ok {
			continue
		}
		number, valid := decodeInt(value)
		if !valid || number < 0 {
			return nil, nil, fmt.Errorf("%s: %s.times.%s must be a non-negative integer", where, name, bound)
		}
		n := number
		out[index] = &n
	}
	_ = m
	return out[0], out[1], nil
}

func validateGlob(value, where, checkName string) error {
	text := strings.TrimSpace(value)
	if text == "" {
		return fmt.Errorf("%s: %s.glob must be a non-empty string", where, checkName)
	}
	if strings.HasPrefix(text, "/") || strings.HasPrefix(text, `\`) || filepath.IsAbs(text) {
		return fmt.Errorf("%s: %s.glob %q must stay inside the workspace", where, checkName, value)
	}
	for _, part := range strings.FieldsFunc(text, func(r rune) bool { return r == '/' || r == '\\' }) {
		if part == ".." {
			return fmt.Errorf("%s: %s.glob %q must stay inside the workspace", where, checkName, value)
		}
	}
	return nil
}

func parseCheck(spec map[string]json.RawMessage, where string) (Check, error) {
	if len(spec) != 1 {
		return Check{}, fmt.Errorf("%s: a check is a one-key object", where)
	}
	name := keysOf(spec)[0]
	raw := spec[name]
	switch name {
	case "turn_status":
		text, ok := decodeString(raw)
		if !ok || strings.TrimSpace(text) == "" {
			return Check{}, fmt.Errorf("%s: turn_status takes a non-empty string", where)
		}
		return Check{Name: name, Arg: TurnStatusArg{Expected: text}}, nil
	case "verify_command":
		object, err := parseObject(raw, where, name)
		if err != nil {
			return Check{}, err
		}
		if unknown := unknownKeys(object, "command", "expect_exit"); len(unknown) > 0 {
			return Check{}, fmt.Errorf("%s: verify_command has unknown keys %v", where, unknown)
		}
		command, ok := decodeString(object["command"])
		if !ok || strings.TrimSpace(command) == "" {
			return Check{}, fmt.Errorf("%s: verify_command.command must be a non-empty string", where)
		}
		expect := 0
		if value, present := object["expect_exit"]; present {
			number, valid := decodeInt(value)
			if !valid {
				return Check{}, fmt.Errorf("%s: verify_command.expect_exit must be an integer", where)
			}
			expect = number
		}
		return Check{Name: name, Arg: VerifyCommandArg{Command: command, ExpectExit: expect}}, nil
	case "tool_call_streak":
		object, err := parseObject(raw, where, name)
		if err != nil {
			return Check{}, err
		}
		if unknown := unknownKeys(object, "tool", "max"); len(unknown) > 0 {
			return Check{}, fmt.Errorf("%s: tool_call_streak has unknown keys %v", where, unknown)
		}
		tool, ok := decodeString(object["tool"])
		if !ok || tool == "" {
			return Check{}, fmt.Errorf("%s: tool_call_streak.tool must be a non-empty string", where)
		}
		limit, valid := decodeInt(object["max"])
		if !valid || limit < 0 {
			return Check{}, fmt.Errorf("%s: tool_call_streak.max must be a non-negative integer", where)
		}
		return Check{Name: name, Arg: ToolCallStreakArg{Tool: tool, Max: limit}}, nil
	case "no_failed_tool_calls":
		if value, ok := decodeBool(raw); ok {
			return Check{Name: name, Arg: NoFailedCallsArg{Simple: true, Expected: value}}, nil
		}
		object, err := parseObject(raw, where, name)
		if err != nil {
			return Check{}, fmt.Errorf("%s: no_failed_tool_calls takes a boolean or an object", where)
		}
		if unknown := unknownKeys(object, "max", "ignore_classes"); len(unknown) > 0 {
			return Check{}, fmt.Errorf("%s: no_failed_tool_calls has unknown keys %v", where, unknown)
		}
		arg := NoFailedCallsArg{}
		if value, present := object["max"]; present {
			number, valid := decodeInt(value)
			if !valid || number < 0 {
				return Check{}, fmt.Errorf("%s: no_failed_tool_calls.max must be a non-negative integer", where)
			}
			arg.Max = number
		}
		if value, present := object["ignore_classes"]; present {
			classes, valid := decodeStringList(value, 0)
			if !valid {
				return Check{}, fmt.Errorf("%s: no_failed_tool_calls.ignore_classes must be a list of strings", where)
			}
			arg.IgnoreClasses = classes
		}
		return Check{Name: name, Arg: arg}, nil
	case "survives_compaction":
		object, err := parseObject(raw, where, name)
		if err != nil {
			return Check{}, err
		}
		if unknown := unknownKeys(object, "text"); len(unknown) > 0 {
			return Check{}, fmt.Errorf("%s: survives_compaction has unknown keys %v", where, unknown)
		}
		text, ok := decodeString(object["text"])
		if !ok || strings.TrimSpace(text) == "" {
			return Check{}, fmt.Errorf("%s: survives_compaction.text must be a non-empty string", where)
		}
		return Check{Name: name, Arg: SurvivesCompactionArg{Text: text}}, nil
	case "tool_called", "team_activated":
		object, err := parseObject(raw, where, name)
		if err != nil {
			return Check{}, err
		}
		key := "name"
		if name == "team_activated" {
			key = "team"
		}
		if unknown := unknownKeys(object, key, "times"); len(unknown) > 0 {
			return Check{}, fmt.Errorf("%s: %s has unknown keys %v", where, name, unknown)
		}
		entity, ok := decodeString(object[key])
		if !ok || strings.TrimSpace(entity) == "" {
			return Check{}, fmt.Errorf("%s: %s.%s must be a non-empty string", where, name, key)
		}
		low, high, err := parseTimes(object, where, name, object)
		if err != nil {
			return Check{}, err
		}
		if name == "tool_called" {
			return Check{Name: name, Arg: ToolCalledArg{Name: entity, Min: low, Max: high}}, nil
		}
		return Check{Name: name, Arg: TeamActivatedArg{Team: entity, Min: low, Max: high}}, nil
	case "record_consumed":
		object, err := parseObject(raw, where, name)
		if err != nil {
			return Check{}, err
		}
		if unknown := unknownKeys(object, "name"); len(unknown) > 0 {
			return Check{}, fmt.Errorf("%s: record_consumed has unknown keys %v", where, unknown)
		}
		entity, ok := decodeString(object["name"])
		if !ok || strings.TrimSpace(entity) == "" {
			return Check{}, fmt.Errorf("%s: record_consumed.name must be a non-empty string", where)
		}
		return Check{Name: name, Arg: RecordConsumedArg{Name: entity}}, nil
	case "transcript_isolated":
		object, err := parseObject(raw, where, name)
		if err != nil {
			return Check{}, err
		}
		if unknown := unknownKeys(object, "calls", "markers"); len(unknown) > 0 {
			return Check{}, fmt.Errorf("%s: transcript_isolated has unknown keys %v", where, unknown)
		}
		calls, ok := decodeStringList(object["calls"], 2)
		if !ok {
			return Check{}, fmt.Errorf("%s: transcript_isolated.calls must be a list of at least two strings", where)
		}
		var markers []string
		if value, present := object["markers"]; present {
			list, valid := decodeStringList(value, 0)
			if !valid || len(list) != len(calls) {
				return Check{}, fmt.Errorf("%s: transcript_isolated.markers must be a list of strings matching calls", where)
			}
			markers = list
		}
		return Check{Name: name, Arg: TranscriptIsolatedArg{Calls: calls, Markers: markers}}, nil
	case "no_parallel_team_turn":
		value, ok := decodeBool(raw)
		if !ok {
			return Check{}, fmt.Errorf("%s: no_parallel_team_turn takes a boolean", where)
		}
		return Check{Name: name, Arg: NoParallelTeamTurnArg{Expected: value}}, nil
	case "turn_origin":
		object, err := parseObject(raw, where, name)
		if err != nil {
			return Check{}, err
		}
		if unknown := unknownKeys(object, "origin", "order", "unique"); len(unknown) > 0 {
			return Check{}, fmt.Errorf("%s: turn_origin has unknown keys %v", where, unknown)
		}
		arg := TurnOriginArg{}
		if value, present := object["origin"]; present {
			text, ok := decodeString(value)
			if !ok || strings.TrimSpace(text) == "" {
				return Check{}, fmt.Errorf("%s: turn_origin.origin must be a non-empty string", where)
			}
			arg.Origin = &text
		}
		if value, present := object["order"]; present {
			order, ok := decodeStringList(value, 2)
			if !ok {
				return Check{}, fmt.Errorf("%s: turn_origin.order must be a list of at least two strings", where)
			}
			arg.Order = order
		}
		if arg.Origin == nil && len(arg.Order) == 0 {
			return Check{}, fmt.Errorf("%s: turn_origin needs origin or order", where)
		}
		if value, present := object["unique"]; present {
			unique, ok := decodeBool(value)
			if !ok {
				return Check{}, fmt.Errorf("%s: turn_origin.unique takes a boolean", where)
			}
			arg.Unique = unique
		}
		return Check{Name: name, Arg: arg}, nil
	case "mailbox_roundtrip":
		object, err := parseObject(raw, where, name)
		if err != nil {
			return Check{}, err
		}
		if unknown := unknownKeys(object, "team"); len(unknown) > 0 {
			return Check{}, fmt.Errorf("%s: mailbox_roundtrip has unknown keys %v", where, unknown)
		}
		team, ok := decodeString(object["team"])
		if !ok || strings.TrimSpace(team) == "" {
			return Check{}, fmt.Errorf("%s: mailbox_roundtrip.team must be a non-empty string", where)
		}
		return Check{Name: name, Arg: MailboxRoundtripArg{Team: team}}, nil
	case "final_text_contains":
		needles, ok := decodeStringList(raw, 1)
		if !ok {
			return Check{}, fmt.Errorf("%s: final_text_contains takes a non-empty list of strings", where)
		}
		return Check{Name: name, Arg: FinalTextContainsArg{Needles: needles}}, nil
	case "final_text_matches":
		pattern, ok := decodeString(raw)
		if !ok || strings.TrimSpace(pattern) == "" {
			return Check{}, fmt.Errorf("%s: final_text_matches takes a non-empty regex string", where)
		}
		if _, err := regexp.Compile(pattern); err != nil {
			return Check{}, fmt.Errorf("%s: final_text_matches is not a valid regex: %v", where, err)
		}
		return Check{Name: name, Arg: FinalTextMatchesArg{Pattern: pattern}}, nil
	case "tool_arguments":
		object, err := parseObject(raw, where, name)
		if err != nil {
			return Check{}, err
		}
		if unknown := unknownKeys(object, "name", "match"); len(unknown) > 0 {
			return Check{}, fmt.Errorf("%s: tool_arguments has unknown keys %v", where, unknown)
		}
		tool, ok := decodeString(object["name"])
		if !ok || strings.TrimSpace(tool) == "" {
			return Check{}, fmt.Errorf("%s: tool_arguments.name must be a non-empty string", where)
		}
		var match map[string]any
		if err := json.Unmarshal(object["match"], &match); err != nil || len(match) == 0 {
			return Check{}, fmt.Errorf("%s: tool_arguments.match must be a non-empty object", where)
		}
		for key, value := range match {
			switch value.(type) {
			case string, float64, bool, int:
			default:
				return Check{}, fmt.Errorf("%s: tool_arguments.match[%q] must be a string, number or boolean", where, key)
			}
		}
		return Check{Name: name, Arg: ToolArgumentsArg{Name: tool, Match: match}}, nil
	case "file_exists":
		object, err := parseObject(raw, where, name)
		if err != nil {
			return Check{}, err
		}
		if unknown := unknownKeys(object, "glob", "min_bytes"); len(unknown) > 0 {
			return Check{}, fmt.Errorf("%s: file_exists has unknown keys %v", where, unknown)
		}
		pattern, ok := decodeString(object["glob"])
		if !ok {
			return Check{}, fmt.Errorf("%s: file_exists.glob must be a non-empty string", where)
		}
		if err := validateGlob(pattern, where, "file_exists"); err != nil {
			return Check{}, err
		}
		minBytes := 0
		if value, present := object["min_bytes"]; present {
			number, valid := decodeInt(value)
			if !valid || number < 0 {
				return Check{}, fmt.Errorf("%s: file_exists.min_bytes must be a non-negative integer", where)
			}
			minBytes = number
		}
		return Check{Name: name, Arg: FileExistsArg{Glob: pattern, MinBytes: minBytes}}, nil
	case "file_contains":
		object, err := parseObject(raw, where, name)
		if err != nil {
			return Check{}, err
		}
		if unknown := unknownKeys(object, "glob", "text"); len(unknown) > 0 {
			return Check{}, fmt.Errorf("%s: file_contains has unknown keys %v", where, unknown)
		}
		pattern, ok := decodeString(object["glob"])
		if !ok {
			return Check{}, fmt.Errorf("%s: file_contains.glob must be a non-empty string", where)
		}
		if err := validateGlob(pattern, where, "file_contains"); err != nil {
			return Check{}, err
		}
		text, ok := decodeString(object["text"])
		if !ok || strings.TrimSpace(text) == "" {
			return Check{}, fmt.Errorf("%s: file_contains.text must be a non-empty string", where)
		}
		return Check{Name: name, Arg: FileContainsArg{Glob: pattern, Text: text}}, nil
	default:
		return Check{}, fmt.Errorf("%s: unknown check %q", where, name)
	}
}

func validateHeron(heron map[string]json.RawMessage, where string) (HeronConfig, error) {
	var cfg HeronConfig
	if unknown := unknownKeys(heron, "scaffold", "turns", "wait_wakeup", "target", "fixture"); len(unknown) > 0 {
		return cfg, fmt.Errorf("%s: unknown metadata.heron keys %v", where, unknown)
	}
	scaffold, ok := decodeString(heron["scaffold"])
	if !ok || !containsString(scaffolds, scaffold) {
		return cfg, fmt.Errorf("%s: scaffold must be one of %v", where, scaffolds)
	}
	cfg.Scaffold = scaffold
	if raw, present := heron["turns"]; present {
		turns, valid := decodeStringList(raw, 2)
		if !valid {
			return cfg, fmt.Errorf("%s: metadata.heron.turns must be a list of at least two non-empty strings", where)
		}
		cfg.Turns = turns
	}
	if raw, present := heron["wait_wakeup"]; present {
		value, valid := decodeBool(raw)
		if !valid {
			return cfg, fmt.Errorf("%s: metadata.heron.wait_wakeup takes a boolean", where)
		}
		cfg.WaitWakeup = value
	}
	if scaffold == "user" {
		raw, present := heron["target"]
		if !present {
			return cfg, fmt.Errorf("%s: scaffold user requires metadata.heron.target", where)
		}
		var target map[string]json.RawMessage
		if err := json.Unmarshal(raw, &target); err != nil {
			return cfg, fmt.Errorf("%s: scaffold user requires metadata.heron.target", where)
		}
		if unknown := unknownKeys(target, "kind", "name"); len(unknown) > 0 {
			return cfg, fmt.Errorf("%s: target has unknown keys %v", where, unknown)
		}
		kind, ok := decodeString(target["kind"])
		if !ok || !containsString(targetKinds, kind) {
			return cfg, fmt.Errorf("%s: target.kind must be one of %v", where, targetKinds)
		}
		nameRaw, hasName := target["name"]
		name := ""
		if hasName {
			decoded, valid := decodeString(nameRaw)
			if !valid {
				return cfg, fmt.Errorf("%s: target.name must be a non-empty string", where)
			}
			name = decoded
		}
		if kind == "flow" {
			if hasName {
				if strings.TrimSpace(name) == "" {
					return cfg, fmt.Errorf("%s: target.name must be a non-empty string when given", where)
				}
				if !idPattern.MatchString(name) || strings.Contains(name, "..") {
					return cfg, fmt.Errorf("%s: target.name %q may only use letters, digits, '.', '_' and '-'", where, name)
				}
			}
		} else {
			if !hasName || strings.TrimSpace(name) == "" {
				return cfg, fmt.Errorf("%s: target.name must be a non-empty string for kind %s", where, kind)
			}
			if !idPattern.MatchString(name) || strings.Contains(name, "..") {
				return cfg, fmt.Errorf("%s: target.name %q may only use letters, digits, '.', '_' and '-'", where, name)
			}
		}
		cfg.Target = &Target{Kind: kind, Name: name}
		fixture := "empty"
		if raw, present := heron["fixture"]; present {
			value, ok := decodeString(raw)
			if !ok || !containsString(fixtureKinds, value) {
				return cfg, fmt.Errorf("%s: fixture must be one of %v", where, fixtureKinds)
			}
			fixture = value
		}
		cfg.Fixture = fixture
	} else {
		if _, present := heron["target"]; present {
			return cfg, fmt.Errorf("%s: metadata.heron.target is only valid with scaffold user", where)
		}
		if _, present := heron["fixture"]; present {
			return cfg, fmt.Errorf("%s: metadata.heron.fixture is only valid with scaffold user", where)
		}
	}
	return cfg, nil
}

func validateSample(rawLine []byte, where, casesRoot string, scaffoldsRoot string) (Case, error) {
	var item struct {
		ID           json.RawMessage `json:"id"`
		Input        json.RawMessage `json:"input"`
		Metadata     json.RawMessage `json:"metadata"`
		UnknownProbe map[string]json.RawMessage
	}
	if err := json.Unmarshal(rawLine, &item.UnknownProbe); err != nil {
		return Case{}, fmt.Errorf("%s: a sample is a JSON object", where)
	}
	if unknown := unknownKeys(item.UnknownProbe, "id", "input", "metadata"); len(unknown) > 0 {
		return Case{}, fmt.Errorf("%s: unknown sample keys %v", where, unknown)
	}
	var c Case
	id, ok := decodeString(item.UnknownProbe["id"])
	if !ok || id == "" {
		return Case{}, fmt.Errorf("%s: id must be a non-empty string", where)
	}
	if !idPattern.MatchString(id) || strings.Contains(id, "..") {
		return Case{}, fmt.Errorf("%s: id %q may only use letters, digits, '.', '_' and '-'", where, id)
	}
	input, ok := decodeString(item.UnknownProbe["input"])
	if !ok || strings.TrimSpace(input) == "" {
		return Case{}, fmt.Errorf("%s: input must be a non-empty string", where)
	}
	c.ID, c.Input = id, input

	var metadata map[string]json.RawMessage
	if err := json.Unmarshal(item.UnknownProbe["metadata"], &metadata); err != nil {
		return Case{}, fmt.Errorf("%s: metadata must be an object", where)
	}
	if unknown := unknownKeys(metadata, "heron", "workspace_template", "checks"); len(unknown) > 0 {
		return Case{}, fmt.Errorf("%s: unknown metadata keys %v", where, unknown)
	}
	var heron map[string]json.RawMessage
	if err := json.Unmarshal(metadata["heron"], &heron); err != nil {
		return Case{}, fmt.Errorf("%s: metadata.heron must be an object", where)
	}
	cfg, err := validateHeron(heron, where)
	if err != nil {
		return Case{}, err
	}
	c.Heron = cfg
	if cfg.Scaffold != "user" {
		scaffoldDir := filepath.Join(scaffoldsRoot, cfg.Scaffold, ".agents", "agents")
		matches, _ := filepath.Glob(filepath.Join(scaffoldDir, "*", "AGENT.md"))
		if len(matches) == 0 {
			return Case{}, fmt.Errorf("%s: scaffold %q has no agent definitions", where, cfg.Scaffold)
		}
	}
	template := ""
	if raw, present := metadata["workspace_template"]; present {
		value, ok := decodeString(raw)
		if !ok || value == "" {
			return Case{}, fmt.Errorf("%s: metadata.workspace_template must be a non-empty string", where)
		}
		if cfg.Scaffold == "user" && cfg.Fixture == "workspace" {
			return Case{}, fmt.Errorf("%s: workspace_template cannot be combined with fixture workspace", where)
		}
		template = value
	} else if cfg.Scaffold != "user" {
		return Case{}, fmt.Errorf("%s: metadata.workspace_template must be a non-empty string", where)
	}
	if template != "" {
		templatePath := filepath.Join(casesRoot, template)
		absTemplate, _ := filepath.Abs(templatePath)
		absRoot, _ := filepath.Abs(casesRoot)
		rel, relErr := filepath.Rel(absRoot, absTemplate)
		if relErr != nil || strings.HasPrefix(rel, "..") {
			return Case{}, fmt.Errorf("%s: workspace_template %q escapes the cases directory", where, template)
		}
		info, statErr := os.Stat(absTemplate)
		if statErr != nil || !info.IsDir() {
			return Case{}, fmt.Errorf("%s: workspace_template %q does not exist under %s", where, template, casesRoot)
		}
	}
	c.WorkspaceTemplate = template

	var checks []map[string]json.RawMessage
	if err := json.Unmarshal(metadata["checks"], &checks); err != nil || len(checks) == 0 {
		return Case{}, fmt.Errorf("%s: metadata.checks must be a non-empty list", where)
	}
	for index, spec := range checks {
		check, err := parseCheck(spec, fmt.Sprintf("%s: checks[%d]", where, index))
		if err != nil {
			return Case{}, err
		}
		c.Checks = append(c.Checks, check)
	}
	return c, nil
}

// LoadCases reads every <casesDir>/*/dataset.jsonl and validates the samples.
func LoadCases(casesDir string) ([]Case, error) {
	root, err := filepath.Abs(casesDir)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return nil, fmt.Errorf("cases directory not found: %s", casesDir)
	}
	scaffoldsRoot := findScaffoldsRoot(root)
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, entry := range entries {
		if entry.IsDir() {
			candidate := filepath.Join(root, entry.Name(), "dataset.jsonl")
			if stat, statErr := os.Stat(candidate); statErr == nil && !stat.IsDir() {
				files = append(files, candidate)
			}
		}
	}
	sort.Strings(files)
	if len(files) == 0 {
		return nil, fmt.Errorf("no dataset.jsonl found under %s", root)
	}
	var cases []Case
	seen := map[string]bool{}
	var firstErr error
	for _, file := range files {
		content, readErr := os.ReadFile(file)
		if readErr != nil {
			return nil, readErr
		}
		relPath, _ := filepath.Rel(root, file)
		for index, line := range strings.Split(string(content), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			where := fmt.Sprintf("%s:%d", filepath.ToSlash(relPath), index+1)
			sample, parseErr := validateSample([]byte(line), where, root, scaffoldsRoot)
			if parseErr != nil {
				if firstErr == nil {
					firstErr = parseErr
				}
				continue
			}
			if seen[sample.ID] {
				if firstErr == nil {
					firstErr = fmt.Errorf("%s: duplicate id %q", where, sample.ID)
				}
				continue
			}
			seen[sample.ID] = true
			cases = append(cases, sample)
		}
	}
	if firstErr != nil {
		return nil, firstErr
	}
	return cases, nil
}

// findScaffoldsRoot looks next to the cases directory first (a repository
// checkout keeps eval/cases and eval/scaffolds side by side), then at the
// caller's working directory.
func findScaffoldsRoot(casesRoot string) string {
	candidates := []string{
		filepath.Join(filepath.Dir(casesRoot), "scaffolds"),
		filepath.Join("eval", "scaffolds"),
	}
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			absolute, _ := filepath.Abs(candidate)
			return absolute
		}
	}
	return candidates[0]
}
