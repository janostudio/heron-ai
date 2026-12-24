package types

import (
	"fmt"
	"net/url"
	"strings"

	"gopkg.in/yaml.v3"
)

// CallType identifies the execution target of one Team call.
//
// A Call is a Team execution item. It may invoke an Agent, a Shell Command,
// or a Webhook. It is not an additional orchestration layer.
type CallType string

const (
	CallAgent   CallType = "agent"
	CallCommand CallType = "command"
	CallWebhook CallType = "webhook"
	// CallClassify asks a decision model a few typed questions about a state and
	// writes the verdict into a record. It is not an agent call: nothing is
	// generated, and the answer is a label the Flow can branch on.
	CallClassify CallType = "classify"
)

// CommandSpec describes a command call.
type CommandSpec struct {
	Command        string            `yaml:"command" json:"command"`
	Args           []string          `yaml:"args,omitempty" json:"args,omitempty"`
	Env            map[string]string `yaml:"env,omitempty" json:"env,omitempty"`
	Timeout        string            `yaml:"timeout,omitempty" json:"timeout,omitempty"`
	IdempotencyKey string            `yaml:"idempotency_key,omitempty" json:"idempotency_key,omitempty"`
	ReplayPolicy   string            `yaml:"replay_policy,omitempty" json:"replay_policy,omitempty"` // never | idempotent | allow
}

// WebhookSpec describes a webhook call.
type WebhookSpec struct {
	URL            string            `yaml:"url" json:"url"`
	Method         string            `yaml:"method,omitempty" json:"method,omitempty"`
	Headers        map[string]string `yaml:"headers,omitempty" json:"headers,omitempty"`
	Timeout        string            `yaml:"timeout,omitempty" json:"timeout,omitempty"`
	IdempotencyKey string            `yaml:"idempotency_key,omitempty" json:"idempotency_key,omitempty"`
	ReplayPolicy   string            `yaml:"replay_policy,omitempty" json:"replay_policy,omitempty"` // never | idempotent | allow
}

const (
	ReplayNever      = "never"
	ReplayIdempotent = "idempotent"
	ReplayAllow      = "allow"
)

// InputSpec describes the context a Team or Call may receive.
//
// V1 accepts both a compact mapping form and an explicit list of bindings:
//
//	inputs:
//	  user_message: true
//	  flow_records: [DiagnosisReport]
//
//	inputs:
//	  - from: diagnose
//	    record: DiagnosisReport
//
// The loader normalizes both forms into this structure.
type InputSpec struct {
	UserMessage     bool           `yaml:"user_message,omitempty" json:"user_message,omitempty"`
	TeamUserMessage bool           `yaml:"team_user_message,omitempty" json:"team_user_message,omitempty"`
	FlowRecords     []string       `yaml:"flow_records,omitempty" json:"flow_records,omitempty"`
	TeamRecords     []string       `yaml:"team_records,omitempty" json:"team_records,omitempty"`
	Records         []InputBinding `yaml:"records,omitempty" json:"records,omitempty"`
}

// UnmarshalYAML supports both the compact map and explicit list forms.
func (s *InputSpec) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.SequenceNode {
		var records []InputBinding
		if err := node.Decode(&records); err != nil {
			return err
		}
		s.Records = records
		return nil
	}

	type inputSpec InputSpec
	var decoded inputSpec
	if err := node.Decode(&decoded); err != nil {
		return err
	}
	*s = InputSpec(decoded)
	return nil
}

// InputBinding selects one named SharedRecord visible to a Team or Call.
//
// From is intentionally a string reference for now. The config validator will
// resolve whether it refers to the flow, team, call, or a named producer.
type InputBinding struct {
	From            string `yaml:"from,omitempty" json:"from,omitempty"`
	Record          string `yaml:"record,omitempty" json:"record,omitempty"`
	As              string `yaml:"as,omitempty" json:"as,omitempty"`
	UserMessage     bool   `yaml:"user_message,omitempty" json:"user_message,omitempty"`
	TeamUserMessage bool   `yaml:"team_user_message,omitempty" json:"team_user_message,omitempty"`
}

// OutputSpec describes which results a Call or Team publishes.
//
// Record is the convenient one-record form. Records is the explicit form used
// when a Team publishes several named records.
type OutputSpec struct {
	From   string `yaml:"from,omitempty" json:"from,omitempty"`
	Record string `yaml:"record,omitempty" json:"record,omitempty"`
	Scope  string `yaml:"scope,omitempty" json:"scope,omitempty"`
	// Description is the natural-language account of the record's fields: what
	// each field means and when to use it. It is shown to callers in the Team
	// catalog and never enforced.
	Description string          `yaml:"description,omitempty" json:"description,omitempty"`
	Records     []OutputBinding `yaml:"records,omitempty" json:"records,omitempty"`
}

// OutputBinding promotes a call result to a named SharedRecord.
type OutputBinding struct {
	From   string `yaml:"from" json:"from"`
	Record string `yaml:"record" json:"record"`
	Scope  string `yaml:"scope,omitempty" json:"scope,omitempty"`
}

// ClassifySpec declares one decision-model call.
//
// The questions are configuration, not model output: what needs deciding is a
// property of the process, and pinning it here is what makes the branch testable.
// The material it decides about comes from StateFrom — the turn input or an
// earlier record.
type ClassifySpec struct {
	// StateFrom names where the state comes from: "" or "user_message" for the
	// turn input, otherwise the name of an earlier record.
	StateFrom string `yaml:"state_from,omitempty" json:"state_from,omitempty"`
	// Model names a capability model of type decision. Empty means the first the
	// catalog offered.
	Model string `yaml:"model,omitempty" json:"model,omitempty"`
	// VerdictFrom names the question whose answer becomes the verdict. Empty
	// means "the only question"; several questions with no verdict_from is a
	// configuration error, because the Route needs one value.
	VerdictFrom string `yaml:"verdict_from,omitempty" json:"verdict_from,omitempty"`
	// NoulThreshold turns P(yes) into yes/no. Default 0.5.
	NoulThreshold float64            `yaml:"noul_threshold,omitempty" json:"noul_threshold,omitempty"`
	Questions     []ClassifyQuestion `yaml:"questions,omitempty" json:"questions,omitempty"`
	// Timeout bounds the call, as a duration string ("30s").
	Timeout string `yaml:"timeout,omitempty" json:"timeout,omitempty"`
}

// ClassifyQuestion is one typed question.
type ClassifyQuestion struct {
	ID           string `yaml:"id" json:"id"`
	Type         string `yaml:"type,omitempty" json:"type,omitempty"`
	Instructions string `yaml:"instructions" json:"instructions"`
	// Options applies to type=choice.
	Options []string `yaml:"options,omitempty" json:"options,omitempty"`
	// Levels applies to type=score, lowest first.
	Levels []string `yaml:"levels,omitempty" json:"levels,omitempty"`
}

// Validate rejects a classify call that cannot produce a routable verdict.
func (c ClassifySpec) Validate(context string) error {
	if len(c.Questions) == 0 {
		return fmt.Errorf("%s: classify needs at least one question", context)
	}
	ids := make(map[string]bool, len(c.Questions))
	for _, question := range c.Questions {
		if strings.TrimSpace(question.ID) == "" {
			return fmt.Errorf("%s: every classify question needs an id", context)
		}
		if ids[question.ID] {
			return fmt.Errorf("%s: duplicate classify question id %q", context, question.ID)
		}
		ids[question.ID] = true
		if strings.TrimSpace(question.Instructions) == "" {
			return fmt.Errorf("%s: classify question %q needs instructions", context, question.ID)
		}
		switch strings.ToLower(strings.TrimSpace(question.Type)) {
		case "", "noul":
		case "choice":
			if len(question.Options) < 2 {
				return fmt.Errorf("%s: classify question %q needs at least two options", context, question.ID)
			}
		case "score":
			if len(question.Levels) < 2 {
				return fmt.Errorf("%s: classify question %q needs at least two levels", context, question.ID)
			}
		default:
			return fmt.Errorf("%s: classify question %q has unknown type %q (noul, choice, score)",
				context, question.ID, question.Type)
		}
	}
	if len(c.Questions) > 1 && strings.TrimSpace(c.VerdictFrom) == "" {
		return fmt.Errorf("%s: classify with several questions needs verdict_from (a Route matches one value)", context)
	}
	if from := strings.TrimSpace(c.VerdictFrom); from != "" && !ids[from] {
		return fmt.Errorf("%s: verdict_from %q is not one of the questions", context, from)
	}
	return nil
}

// Call is one Team execution definition.
//
// AgentID points to an Agent Definition when Type is CallAgent. Command and
// Webhook contain the corresponding deterministic execution specification.
type Call struct {
	ID             string        `yaml:"id" json:"id"`
	Type           CallType      `yaml:"type" json:"type"`
	AgentID        string        `yaml:"agent,omitempty" json:"agent,omitempty"`
	Command        *CommandSpec  `yaml:"command,omitempty" json:"command,omitempty"`
	Webhook        *WebhookSpec  `yaml:"webhook,omitempty" json:"webhook,omitempty"`
	Classify       *ClassifySpec `yaml:"classify,omitempty" json:"classify,omitempty"`
	DependsOn      []string      `yaml:"depends_on,omitempty" json:"depends_on,omitempty"`
	Inputs         InputSpec     `yaml:"inputs,omitempty" json:"inputs,omitempty"`
	Output         OutputSpec    `yaml:"output,omitempty" json:"output,omitempty"`
	Responsibility string        `yaml:"responsibility,omitempty" json:"responsibility,omitempty"`
	Timeout        string        `yaml:"timeout,omitempty" json:"timeout,omitempty"`
	// AllowFailure keeps a failed call from failing the whole Team turn: the
	// call still records its failure for the caller to route on. For a gate
	// command whose verdict travels in its record, a failed check is a report,
	// not a reason to discard work the earlier calls already produced.
	AllowFailure bool `yaml:"allow_failure,omitempty" json:"allow_failure,omitempty"`
}

// UnmarshalYAML accepts the documented direct webhook form:
//
//	type: webhook
//	url: https://example.test/hook
//
// as well as the nested form:
//
//	webhook:
//	  url: https://example.test/hook
func (c *Call) UnmarshalYAML(node *yaml.Node) error {
	var raw struct {
		ID             string             `yaml:"id"`
		Type           CallType           `yaml:"type"`
		AgentID        string             `yaml:"agent"`
		Command        yaml.Node          `yaml:"command"`
		Webhook        yaml.Node          `yaml:"webhook"`
		Classify       yaml.Node          `yaml:"classify"`
		StateFrom      string             `yaml:"state_from"`
		VerdictFrom    string             `yaml:"verdict_from"`
		NoulThreshold  float64            `yaml:"noul_threshold"`
		Questions      []ClassifyQuestion `yaml:"questions"`
		ClassifyModel  string             `yaml:"model"`
		URL            string             `yaml:"url"`
		Method         string             `yaml:"method"`
		Headers        map[string]string  `yaml:"headers"`
		IdempotencyKey string             `yaml:"idempotency_key"`
		ReplayPolicy   string             `yaml:"replay_policy"`
		DependsOn      []string           `yaml:"depends_on"`
		Inputs         InputSpec          `yaml:"inputs"`
		Output         OutputSpec         `yaml:"output"`
		Responsibility string             `yaml:"responsibility"`
		Timeout        string             `yaml:"timeout"`
		AllowFailure   bool               `yaml:"allow_failure"`
	}
	if err := node.Decode(&raw); err != nil {
		return err
	}

	var command *CommandSpec
	if raw.Command.Kind != 0 {
		switch raw.Command.Kind {
		case yaml.ScalarNode:
			var commandText string
			if err := raw.Command.Decode(&commandText); err != nil {
				return fmt.Errorf("call %q: decode command: %w", raw.ID, err)
			}
			command = &CommandSpec{Command: commandText}
		case yaml.MappingNode:
			var spec CommandSpec
			if err := raw.Command.Decode(&spec); err != nil {
				return fmt.Errorf("call %q: decode command: %w", raw.ID, err)
			}
			command = &spec
		default:
			return fmt.Errorf("call %q: command must be a string or mapping", raw.ID)
		}
	}

	var webhook *WebhookSpec
	if raw.Webhook.Kind != 0 {
		if raw.Webhook.Kind != yaml.MappingNode {
			return fmt.Errorf("call %q: webhook must be a mapping", raw.ID)
		}
		var spec WebhookSpec
		if err := raw.Webhook.Decode(&spec); err != nil {
			return fmt.Errorf("call %q: decode webhook: %w", raw.ID, err)
		}
		webhook = &spec
	}

	// classify accepts the flat form (`type: classify` with questions beside it)
	// as well as a nested `classify:` block, because the flat one is what a
	// reader writes when the call is only a classification.
	var classify *ClassifySpec
	if raw.Type == CallClassify {
		spec := ClassifySpec{}
		if raw.Classify.Kind != 0 {
			if raw.Classify.Kind != yaml.MappingNode {
				return fmt.Errorf("call %q: classify must be a mapping", raw.ID)
			}
			if err := raw.Classify.Decode(&spec); err != nil {
				return fmt.Errorf("call %q: decode classify: %w", raw.ID, err)
			}
		} else {
			spec = ClassifySpec{
				StateFrom:     raw.StateFrom,
				VerdictFrom:   raw.VerdictFrom,
				NoulThreshold: raw.NoulThreshold,
				Questions:     raw.Questions,
				Model:         raw.ClassifyModel,
			}
		}
		classify = &spec
	}

	*c = Call{
		ID:             raw.ID,
		Type:           raw.Type,
		AgentID:        raw.AgentID,
		Command:        command,
		Webhook:        webhook,
		Classify:       classify,
		DependsOn:      raw.DependsOn,
		Inputs:         raw.Inputs,
		Output:         raw.Output,
		Responsibility: raw.Responsibility,
		Timeout:        raw.Timeout,
		AllowFailure:   raw.AllowFailure,
	}
	if c.Webhook == nil && strings.TrimSpace(raw.URL) != "" {
		c.Webhook = &WebhookSpec{
			URL:            raw.URL,
			Method:         raw.Method,
			Headers:        raw.Headers,
			Timeout:        raw.Timeout,
			IdempotencyKey: raw.IdempotencyKey,
			ReplayPolicy:   raw.ReplayPolicy,
		}
	}
	return nil
}

// Validate checks the type-specific invariants that are independent of the
// complete Flow graph.
func (c Call) Validate() error {
	if strings.TrimSpace(c.ID) == "" {
		return fmt.Errorf("call id is required")
	}

	switch c.Type {
	case CallAgent:
		if strings.TrimSpace(c.AgentID) == "" {
			return fmt.Errorf("agent call %q: agent is required", c.ID)
		}
		if c.Command != nil || c.Webhook != nil {
			return fmt.Errorf("agent call %q: command/webhook must be empty", c.ID)
		}
	case CallCommand:
		if c.Command == nil || strings.TrimSpace(c.Command.Command) == "" {
			return fmt.Errorf("command call %q: command is required", c.ID)
		}
		if err := validateReplayPolicy(c.Command.ReplayPolicy, c.Command.IdempotencyKey); err != nil {
			return fmt.Errorf("command call %q: %w", c.ID, err)
		}
		if strings.TrimSpace(c.AgentID) != "" || c.Webhook != nil {
			return fmt.Errorf("command call %q: agent/webhook must be empty", c.ID)
		}
	case CallWebhook:
		if c.Webhook == nil || strings.TrimSpace(c.Webhook.URL) == "" {
			return fmt.Errorf("webhook call %q: url is required", c.ID)
		}
		if err := validateReplayPolicy(c.Webhook.ReplayPolicy, c.Webhook.IdempotencyKey); err != nil {
			return fmt.Errorf("webhook call %q: %w", c.ID, err)
		}
		if _, err := url.ParseRequestURI(c.Webhook.URL); err != nil {
			return fmt.Errorf("webhook call %q: invalid url: %w", c.ID, err)
		}
		if strings.TrimSpace(c.AgentID) != "" || c.Command != nil {
			return fmt.Errorf("webhook call %q: agent/command must be empty", c.ID)
		}
	case CallClassify:
		if c.Classify == nil {
			return fmt.Errorf("classify call %q: questions are required", c.ID)
		}
		if err := c.Classify.Validate(fmt.Sprintf("classify call %q", c.ID)); err != nil {
			return err
		}
		// The verdict has to land somewhere the routing can read: a classify call
		// without output.record is a billed request nobody consumes.
		if strings.TrimSpace(c.Output.Record) == "" {
			return fmt.Errorf("classify call %q: output.record is required", c.ID)
		}
		if strings.TrimSpace(c.AgentID) != "" || c.Command != nil || c.Webhook != nil {
			return fmt.Errorf("classify call %q: agent/command/webhook must be empty", c.ID)
		}
	default:
		return fmt.Errorf("call %q: unsupported type %q", c.ID, c.Type)
	}

	return nil
}

func validateReplayPolicy(policy, idempotencyKey string) error {
	switch policy {
	case "", ReplayNever, ReplayAllow:
		return nil
	case ReplayIdempotent:
		if strings.TrimSpace(idempotencyKey) == "" {
			return fmt.Errorf("replay_policy idempotent requires idempotency_key")
		}
		return nil
	default:
		return fmt.Errorf("unsupported replay_policy %q", policy)
	}
}
