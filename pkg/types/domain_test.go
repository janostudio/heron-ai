package types

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestFlowValidateAcceptsMixedCalls(t *testing.T) {
	flow := Flow{
		ID:          "code-fix",
		EntryTeamID: "default",
		Teams: map[string]FlowTeamBinding{
			"default": {
				ID:          "default",
				TeamID:      "default-team",
				CanActivate: []string{"diagnose"},
			},
			"diagnose": {
				ID:        "diagnose",
				TeamID:    "diagnose-team",
				DependsOn: []string{"default"},
			},
		},
	}

	teams := map[string]Team{
		"default-team": {
			ID: "default-team",
			Calls: map[string]Call{
				"assistant": {
					ID:      "assistant",
					Type:    CallAgent,
					AgentID: "default-assistant",
				},
			},
		},
		"diagnose-team": {
			ID: "diagnose-team",
			Calls: map[string]Call{
				"inspect": {
					ID:   "inspect",
					Type: CallCommand,
					Command: &CommandSpec{
						Command: "go test ./...",
					},
				},
				"notify": {
					ID:   "notify",
					Type: CallWebhook,
					Webhook: &WebhookSpec{
						URL:    "https://example.com/hooks/diagnose",
						Method: "POST",
					},
				},
			},
		},
	}

	if err := flow.ValidateWithTeams(teams); err != nil {
		t.Fatalf("expected valid flow, got %v", err)
	}
}

// Teams are peers: a Flow needs no designated coordinator, and the engine does
// not care how many Teams can activate others.
func TestFlowValidateDoesNotRequireACoordinator(t *testing.T) {
	flow := Flow{
		ID:          "flow",
		EntryTeamID: "default",
		Teams: map[string]FlowTeamBinding{
			"default": {ID: "default", TeamID: "default-team", CanActivate: []string{"other"}},
			"other":   {ID: "other", TeamID: "other-team", CanActivate: []string{"default"}},
		},
	}
	if err := flow.Validate(); err != nil {
		t.Fatalf("expected a Flow of peer Teams to validate, got %v", err)
	}
}

// The removed `coordinator` binding key is reported with its replacement
// instead of being ignored, so an old Flow cannot load and quietly route
// differently.
func TestFlowBindingRejectsRemovedCoordinatorKey(t *testing.T) {
	var flow Flow
	err := yaml.Unmarshal([]byte(`
id: flow
entry: default
teams:
  default:
    team: default-team
    coordinator: true
`), &flow)
	if err == nil {
		t.Fatalf("expected the removed coordinator key to be rejected")
	}
	for _, want := range []string{"coordinator", "entry"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q should mention %q", err, want)
		}
	}
}

func TestFlowValidateRejectsUnknownReferencesAndCycles(t *testing.T) {
	tests := []struct {
		name string
		flow Flow
		want string
	}{
		{
			name: "unknown activation",
			flow: Flow{
				ID:          "flow",
				EntryTeamID: "default",
				Teams: map[string]FlowTeamBinding{
					"default": {
						ID:          "default",
						TeamID:      "default-team",
						CanActivate: []string{"missing"},
					},
				},
			},
			want: "can_activate references unknown team",
		},
		{
			name: "team cycle",
			flow: Flow{
				ID:          "flow",
				EntryTeamID: "default",
				Teams: map[string]FlowTeamBinding{
					"default": {
						ID:        "default",
						TeamID:    "default-team",
						DependsOn: []string{"worker"},
					},
					"worker": {
						ID:        "worker",
						TeamID:    "worker-team",
						DependsOn: []string{"default"},
					},
				},
			},
			want: "team dependency cycle detected",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.flow.Validate()
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("expected error containing %q, got %v", tt.want, err)
			}
		})
	}
}

func TestTeamValidateRejectsUnknownCallDependency(t *testing.T) {
	team := Team{
		ID: "review",
		Calls: map[string]Call{
			"reviewer": {
				ID:        "reviewer",
				Type:      CallAgent,
				AgentID:   "reviewer-definition",
				DependsOn: []string{"missing"},
			},
		},
	}

	err := team.Validate()
	if err == nil || !strings.Contains(err.Error(), "depends on unknown call") {
		t.Fatalf("expected unknown call dependency error, got %v", err)
	}
}

func TestTeamValidateRejectsCallDependencyCycle(t *testing.T) {
	team := Team{
		ID: "review",
		Calls: map[string]Call{
			"first": {
				ID:        "first",
				Type:      CallAgent,
				AgentID:   "first-definition",
				DependsOn: []string{"second"},
			},
			"second": {
				ID:        "second",
				Type:      CallAgent,
				AgentID:   "second-definition",
				DependsOn: []string{"first"},
			},
		},
	}

	err := team.Validate()
	if err == nil || !strings.Contains(err.Error(), "call dependency cycle detected") {
		t.Fatalf("expected call dependency cycle error, got %v", err)
	}
}

func TestTeamValidateRejectsUnknownOutputCall(t *testing.T) {
	team := Team{
		ID: "review",
		Calls: map[string]Call{
			"reviewer": {
				ID:      "reviewer",
				Type:    CallAgent,
				AgentID: "reviewer-definition",
			},
		},
		Output: OutputSpec{
			Records: []OutputBinding{
				{From: "missing", Record: "ReviewReport"},
			},
		},
	}

	err := team.Validate()
	if err == nil || !strings.Contains(err.Error(), "output references unknown call") {
		t.Fatalf("expected unknown output call error, got %v", err)
	}
}

func TestCallValidateRejectsMixedOrInvalidDefinitions(t *testing.T) {
	tests := []struct {
		name string
		call Call
		want string
	}{
		{
			name: "missing agent definition",
			call: Call{
				ID:   "worker",
				Type: CallAgent,
			},
			want: "agent is required",
		},
		{
			name: "command with agent",
			call: Call{
				ID:      "test",
				Type:    CallCommand,
				AgentID: "wrong",
				Command: &CommandSpec{Command: "go test ./..."},
			},
			want: "agent/webhook must be empty",
		},
		{
			name: "invalid webhook url",
			call: Call{
				ID:      "notify",
				Type:    CallWebhook,
				Webhook: &WebhookSpec{URL: "not a url"},
			},
			want: "invalid url",
		},
		{
			name: "unknown type",
			call: Call{
				ID:   "worker",
				Type: CallType("unknown"),
			},
			want: "unsupported type",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.call.Validate()
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("expected error containing %q, got %v", tt.want, err)
			}
		})
	}
}

func TestCallValidateRequiresIdempotencyKeyForIdempotentReplay(t *testing.T) {
	call := Call{
		ID:   "verify",
		Type: CallCommand,
		Command: &CommandSpec{
			Command:      "git status --short",
			ReplayPolicy: ReplayIdempotent,
		},
	}
	err := call.Validate()
	if err == nil || !strings.Contains(err.Error(), "idempotency_key") {
		t.Fatalf("expected idempotency key validation error, got %v", err)
	}
}

func TestCallValidateAcceptsIdempotentReplayWithKey(t *testing.T) {
	call := Call{
		ID:   "verify",
		Type: CallCommand,
		Command: &CommandSpec{
			Command:        "git status --short",
			ReplayPolicy:   ReplayIdempotent,
			IdempotencyKey: "verify-${flow_turn_id}",
		},
	}
	if err := call.Validate(); err != nil {
		t.Fatalf("expected valid idempotent command, got %v", err)
	}
}

func TestNewConfigFormsDecode(t *testing.T) {
	const config = `
id: code-fix
entry: default
teams:
  default:
    team: default-team
    can_activate: [verify]
    inputs:
      user_message: true
  verify:
    team: verify-team
    depends_on: [default]
    inputs:
      - from: default
        record: DiagnosisReport
teams_definitions:
  ignored: true
`

	var flow Flow
	if err := yaml.Unmarshal([]byte(config), &flow); err != nil {
		t.Fatalf("decode flow: %v", err)
	}
	flow.Normalize()

	if flow.Teams["default"].ID != "default" {
		t.Fatalf("expected flow-local team ID to be filled, got %q", flow.Teams["default"].ID)
	}
	if !flow.Teams["default"].Inputs.UserMessage {
		t.Fatal("expected user_message input to decode")
	}
	if len(flow.Teams["verify"].Inputs.Records) != 1 {
		t.Fatalf("expected one explicit input binding, got %d", len(flow.Teams["verify"].Inputs.Records))
	}

	var team Team
	if err := yaml.Unmarshal([]byte(`
id: verify-team
calls:
  unit_test:
    type: command
    command: "go test ./..."
    output:
      record: UnitTestResult
  notify:
    type: webhook
    url: "https://example.com/api/comment"
    method: POST
`), &team); err != nil {
		t.Fatalf("decode team: %v", err)
	}
	team.Normalize()

	if err := team.Validate(); err != nil {
		t.Fatalf("expected decoded team to be valid: %v", err)
	}
	if team.Calls["unit_test"].ID != "unit_test" {
		t.Fatalf("expected call ID to be filled, got %q", team.Calls["unit_test"].ID)
	}
	if team.Calls["notify"].Webhook == nil {
		t.Fatal("expected direct webhook URL to be decoded")
	}
}

func TestCallAllowFailureParsed(t *testing.T) {
	var call Call
	if err := yaml.Unmarshal([]byte("id: verify_write\ntype: command\ncommand: echo ok\nallow_failure: true\n"), &call); err != nil {
		t.Fatal(err)
	}
	if !call.AllowFailure {
		t.Fatal("allow_failure: true must parse onto the call")
	}
	var plain Call
	if err := yaml.Unmarshal([]byte("id: other\ntype: command\ncommand: echo ok\n"), &plain); err != nil {
		t.Fatal(err)
	}
	if plain.AllowFailure {
		t.Fatal("allow_failure defaults to false")
	}
}
