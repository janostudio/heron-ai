package types

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestPermissionDecisionsAndPosture(t *testing.T) {
	require.Equal(t, 3, PermissionDeny.Rank())
	require.Equal(t, 2, PermissionAsk.Rank())
	require.Equal(t, 1, PermissionAllow.Rank())
	require.Equal(t, 0, PermissionDecision("bogus").Rank())
	require.True(t, PermissionAsk.Valid())
	require.False(t, PermissionDecision("bogus").Valid())

	require.True(t, Governed("Bash"))
	require.False(t, Governed("Read"))
	require.Contains(t, GovernedTools(), "Write")

	posture := PermissionsConfig{Bash: PermissionAsk, Write: "bogus"}
	require.Equal(t, []string{`permissions.write: unknown decision "bogus" (want allow, ask or deny)`}, posture.Validate())
	normalized := posture.Normalize()
	require.Equal(t, PermissionAllow, normalized.Write)
	require.Equal(t, PermissionAsk, normalized.Bash)
	require.Equal(t, PermissionAsk, posture.DecisionFor("Bash"))
	require.Equal(t, PermissionAllow, posture.DecisionFor("Read"))
	require.Equal(t, "bash=ask", posture.DescribeTool("Bash"))
	require.Equal(t, "write=allow", posture.DescribeTool("Write"))
}

func TestEventTriggerValidationHelpers(t *testing.T) {
	require.NoError(t, ValidateTrigger("", nil))
	require.NoError(t, ValidateTrigger("user", nil))
	require.Error(t, ValidateTrigger("event", nil))
	require.Error(t, ValidateTrigger("event", &TriggerInfo{Source: "github"}))
	require.Error(t, ValidateTrigger("event", &TriggerInfo{EventID: "e1"}))
	require.NoError(t, ValidateTrigger("event", &TriggerInfo{Source: "github", EventID: "e1"}))
	require.Error(t, ValidateTrigger("webhook", nil))

	require.Error(t, ValidateEventPath(""))
	require.NoError(t, ValidateEventPath("trigger.source"))
	require.Error(t, ValidateEventPath("trigger.unknown"))
	require.NoError(t, ValidateEventPath("payload.a.b"))
	require.Error(t, ValidateEventPath("payload."))
	require.Error(t, ValidateEventPath("payload.a..b"))
	require.Error(t, ValidateEventPath("other.field"))

	path, want, ok := SplitEventFilter("payload.action == open")
	require.True(t, ok)
	require.Equal(t, "payload.action", path)
	require.Equal(t, "open", want)
	_, _, ok = SplitEventFilter("payload.action = open")
	require.False(t, ok)
	_, _, ok = SplitEventFilter("trigger.nope == x")
	require.False(t, ok)

	require.NoError(t, ValidateEventTargeting("user", "work", "k", true))
	require.Error(t, ValidateEventTargeting("event", "work", "", false))
	require.Error(t, ValidateEventTargeting("event", "", "k", false))
	require.Error(t, ValidateEventTargeting("schedule", "", "", true))
	require.NoError(t, ValidateEventTargeting("schedule", "", "", false))
}

func TestWakeupLimitsDefaults(t *testing.T) {
	defaults := DefaultWakeupLimits()
	require.Equal(t, 8, defaults.MaxPending)
	require.Equal(t, time.Minute, defaults.MinAfter)
	require.Equal(t, defaults, (WakeupLimits{}).WithDefaults())

	custom := WakeupLimits{MinAfter: 2 * time.Minute, MaxPending: 3}
	got := custom.WithDefaults()
	require.Equal(t, 2*time.Minute, got.MinAfter)
	require.Equal(t, 3, got.MaxPending)
	require.Equal(t, defaults.MaxFiresPerDay, got.MaxFiresPerDay)
	require.Equal(t, defaults.MaxAge, got.MaxAge)
}

func TestContextScopeCarriers(t *testing.T) {
	require.Zero(t, RecordScopeSinceFromContext(nil))                                             //nolint:staticcheck // 这些用例断言函数对 nil ctx 的容错
	require.True(t, RecordScopeSinceFromContext(WithRecordScopeSince(nil, time.Time{})).IsZero()) //nolint:staticcheck // 这些用例断言函数对 nil ctx 的容错
	since := time.Now().UTC()
	ctx := WithRecordScopeSince(context.Background(), since)
	require.Equal(t, since, RecordScopeSinceFromContext(ctx))

	require.Empty(t, ModelSessionFromContext(nil))                       //nolint:staticcheck // 这些用例断言函数对 nil ctx 的容错
	require.Empty(t, ModelSessionFromContext(WithModelSession(nil, ""))) //nolint:staticcheck // 这些用例断言函数对 nil ctx 的容错
	sctx := WithModelSession(ctx, "fs-1")
	require.Equal(t, "fs-1", ModelSessionFromContext(sctx))

	_, ok := ToolScopeFromContext(nil) //nolint:staticcheck // 这些用例断言函数对 nil ctx 的容错
	require.False(t, ok)
	scope := ToolScope{FlowSessionID: "fs", FlowTurnID: "ft", TeamID: "t", TeamSessionID: "ts", AgentID: "a", AgentTurnID: "at"}
	tc := WithToolScope(context.Background(), scope)
	got, ok := ToolScopeFromContext(tc)
	require.True(t, ok)
	require.Equal(t, scope, got)
	env := scope.ToolEnv()
	require.Equal(t, "fs", env["HERON_FLOW_SESSION_ID"])
	require.Equal(t, "at", env["HERON_AGENT_TURN_ID"])
	require.NotContains(t, (ToolScope{AgentID: "a"}).ToolEnv(), "HERON_FLOW_SESSION_ID")
}

func TestServerConfigWithDefaults(t *testing.T) {
	cfg := ServerConfig{Host: " 127.0.0.1 ", Port: -1, Token: " tok ", Flow: " .agents/flows/default.yml "}
	got := cfg.WithDefaults()
	require.Equal(t, "127.0.0.1", got.Host)
	require.Equal(t, 0, got.Port)
	require.Equal(t, "tok", got.Token)
	require.Equal(t, ".agents/flows/default.yml", got.Flow)
	require.Equal(t, 8080, (ServerConfig{Port: 8080}).WithDefaults().Port)
}

func TestAuthorizationGrantScopesEqual(t *testing.T) {
	var nilGrant *AuthorizationGrant
	require.True(t, nilGrant.ScopesEqual(nil))
	empty := &AuthorizationGrant{}
	require.False(t, nilGrant.ScopesEqual(empty))
	require.False(t, empty.ScopesEqual(nilGrant))
	a := &AuthorizationGrant{Scopes: []string{"read", "write"}}
	b := &AuthorizationGrant{Scopes: []string{"write", "read"}}
	require.True(t, a.ScopesEqual(b))
	require.False(t, a.ScopesEqual(&AuthorizationGrant{Scopes: []string{"read"}}))
	require.False(t, a.ScopesEqual(&AuthorizationGrant{Scopes: []string{"read", "other"}}))
}

func TestToolConfigAndStuckDefaults(t *testing.T) {
	tools := ToolConfig{Builtin: []string{"Read", "Bash"}}
	require.True(t, tools.HasBuiltin("Bash"))
	require.False(t, tools.HasBuiltin("Write"))

	stuck := (StuckConfig{}).WithDefaults()
	require.Equal(t, DefaultMaxSameToolCalls, stuck.MaxSameToolCalls)
	require.Equal(t, DefaultMaxNoProgressRounds, stuck.MaxNoProgressRounds)
	require.Equal(t, DefaultMaxSameModelTexts, stuck.MaxSameModelTexts)
	require.Equal(t, DefaultMaxRepeatedReads, stuck.MaxRepeatedReads)
	require.Equal(t, DefaultMaxSameFailureClass, stuck.MaxSameFailureClass)
	require.Equal(t, DefaultStuckAction, stuck.Action)

	custom := StuckConfig{MaxSameToolCalls: 2, Action: "fail"}.WithDefaults()
	require.Equal(t, 2, custom.MaxSameToolCalls)
	require.Equal(t, "fail", custom.Action)
}

func TestClassifyToolError(t *testing.T) {
	require.Equal(t, ToolErrorInternal, ClassifyToolError(""))
	require.Equal(t, ToolErrorPermission, ClassifyToolError("permission denied by policy"))
	require.Equal(t, ToolErrorTimeout, ClassifyToolError("request timed out"))
	require.Equal(t, ToolErrorInvalidInput, ClassifyToolError("file is required"))
	require.Equal(t, ToolErrorInvalidInput, ClassifyToolError("script error: TypeError: Object has no member 'map'"))
	require.Equal(t, ToolErrorNotFound, ClassifyToolError("no such file or directory"))
	require.Equal(t, ToolErrorCommandFailed, ClassifyToolError("command exited with code 2"))
}

func TestIMConfigHelpers(t *testing.T) {
	cfg := IMConfig{Platform: "feishu", Credentials: map[string]string{"app_id": "a", "app_secret": "b"}}
	require.True(t, cfg.ThinkingEnabled())
	off := false
	cfg.ShowThinking = &off
	require.False(t, cfg.ThinkingEnabled())
	id := cfg.InstanceID()
	require.Contains(t, id, "feishu:")
	require.Equal(t, cfg.CredentialFingerprint(), id[len("feishu:"):])
	require.Len(t, cfg.CredentialFingerprint(), 8)
	other := IMConfig{Platform: "feishu", Credentials: map[string]string{"app_id": "a", "app_secret": "c"}}
	require.NotEqual(t, cfg.CredentialFingerprint(), other.CredentialFingerprint())
}
