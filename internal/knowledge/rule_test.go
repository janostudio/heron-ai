package knowledge

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestRuleFingerprintChangesWithInputs(t *testing.T) {
	baseAgent := AgentProfile{Goal: "写代码", Role: "执行者", Backstory: "b", Body: "body", Tools: []string{"Read", "Bash"}, Skills: []string{"skill-a"}, Rules: []string{"rule-a"}}
	base := ruleFingerprint("agent", baseAgent, TeamProfile{})

	require.Equal(t, base, ruleFingerprint("agent", baseAgent, TeamProfile{}), "the fingerprint must be deterministic")

	reordered := baseAgent
	reordered.Tools = []string{"Bash", "Read"}
	require.Equal(t, base, ruleFingerprint("agent", reordered, TeamProfile{}), "tool order is normalised away")

	for name, mutate := range map[string]func(*AgentProfile){
		"goal":      func(p *AgentProfile) { p.Goal = "别的目标" },
		"role":      func(p *AgentProfile) { p.Role = "别的角色" },
		"backstory": func(p *AgentProfile) { p.Backstory = "别的背景" },
		"body":      func(p *AgentProfile) { p.Body = "别的正文" },
		"tools":     func(p *AgentProfile) { p.Tools = []string{"Read"} },
		"skills":    func(p *AgentProfile) { p.Skills = []string{"skill-b"} },
		"rules":     func(p *AgentProfile) { p.Rules = []string{"rule-b"} },
	} {
		changed := baseAgent
		mutate(&changed)
		require.NotEqual(t, base, ruleFingerprint("agent", changed, TeamProfile{}), "field %s must enter the fingerprint", name)
	}

	teamA := ruleFingerprint("team", AgentProfile{}, TeamProfile{Goal: "研发域", Members: []string{"a", "b"}})
	teamOrder := ruleFingerprint("team", AgentProfile{}, TeamProfile{Goal: "研发域", Members: []string{"b", "a"}})
	require.Equal(t, teamA, teamOrder, "member order is normalised away")
	require.NotEqual(t, teamA, ruleFingerprint("team", AgentProfile{}, TeamProfile{Goal: "研发域", Members: []string{"a", "b", "c"}}))
	require.NotEqual(t, teamA, ruleFingerprint("team", AgentProfile{}, TeamProfile{Goal: "别的", Members: []string{"a", "b"}}))
}

func TestRulePathAndLoadSaveRoundTrip(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	root := ".agents/knowledge"

	require.Equal(t, ".agents/knowledge/.rules/agents/code-fixer.md", RulePath(root, "agent", "code-fixer"))
	require.Equal(t, ".agents/knowledge/.rules/teams/coding.md", RulePath(root, "team", "coding"))

	rule := ExtractionRule{Scope: "agent", Owner: "code-fixer", Fingerprint: "fp-1", GeneratedAt: "2026-12-25T00:00:00Z", Body: "## 该记什么\n- 判据", SchemaVersion: KnowledgeSchemaVersion}
	require.NoError(t, SaveRule(files, root, rule))
	require.True(t, files.Exists(RulePath(root, "agent", "code-fixer")))

	loaded, err := LoadRule(files, root, "agent", "code-fixer")
	require.NoError(t, err)
	require.NotNil(t, loaded)
	require.Equal(t, "fp-1", loaded.Fingerprint)
	require.Equal(t, "code-fixer", loaded.Owner)
	require.Equal(t, "agent", loaded.Scope)
	require.Contains(t, loaded.Body, "判据")

	entries, err := NewMarkdownStore(files, root).Load(context.Background())
	require.NoError(t, err)
	require.Empty(t, entries, ".rules/ must stay out of Load")

	rule.Fingerprint = "fp-2"
	rule.Body = "## 该记什么\n- 新判据"
	require.NoError(t, SaveRule(files, root, rule))
	history, err := files.Read(".agents/knowledge/.rules/.history/agents/code-fixer.md")
	require.NoError(t, err)
	require.Contains(t, string(history), "fp-1", "history keeps the previous version")

	require.NoError(t, SaveRule(files, root, rule))
	names, err := files.List(".agents/knowledge/.rules/.history/agents")
	require.NoError(t, err)
	require.Len(t, names, 1, "history is a single file per owner")

	// An agent and a team may share an owner id; each keeps its own history.
	teamRule := ExtractionRule{Scope: "team", Owner: "code-fixer", Fingerprint: "fp-t1", GeneratedAt: "2026-12-25T00:00:00Z", Body: "## 该记什么\n- team 判据", SchemaVersion: KnowledgeSchemaVersion}
	require.NoError(t, SaveRule(files, root, teamRule))
	teamRule.Fingerprint = "fp-t2"
	require.NoError(t, SaveRule(files, root, teamRule))
	agentHistory, err := files.Read(".agents/knowledge/.rules/.history/agents/code-fixer.md")
	require.NoError(t, err)
	require.Contains(t, string(agentHistory), "fp-2", "the team rule must not overwrite the agent history")
	teamHistory, err := files.Read(".agents/knowledge/.rules/.history/teams/code-fixer.md")
	require.NoError(t, err)
	require.Contains(t, string(teamHistory), "fp-t1")
}

func TestLoadRuleMissingOrBrokenIsAbsent(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	root := ".agents/knowledge"
	loaded, err := LoadRule(files, root, "agent", "nobody")
	require.NoError(t, err)
	require.Nil(t, loaded)

	require.NoError(t, files.Write(RulePath(root, "agent", "broken"), []byte("not a rule file")))
	loaded, err = LoadRule(files, root, "agent", "broken")
	require.NoError(t, err)
	require.Nil(t, loaded, "an unreadable rule is treated as absent, not as a failure")
}

// ruleStubModel answers the rule-compile call with a canned rule and can fail
// on demand; summarize calls get summarizeText.
type ruleStubModel struct {
	summarizeText string
	ruleText      string
	ruleErr       error
	ruleCalls     int
	lastSystem    string
	lastUser      string
	compileUser   string
	compileSystem string
}

func (m *ruleStubModel) Chat(_ context.Context, messages []types.Message, _ []types.JSONSchema, _ types.ModelConfig) (*types.ChatResponse, error) {
	if len(messages) > 0 {
		m.lastSystem = messages[0].Content
		m.lastUser = messages[len(messages)-1].Content
	}
	if len(messages) > 0 && strings.Contains(messages[0].Content, "extraction rule") {
		m.ruleCalls++
		m.compileSystem = messages[0].Content
		m.compileUser = messages[len(messages)-1].Content
		if m.ruleErr != nil {
			return nil, m.ruleErr
		}
		return &types.ChatResponse{Text: m.ruleText}, nil
	}
	return &types.ChatResponse{Text: m.summarizeText}, nil
}

func (m *ruleStubModel) ChatStream(context.Context, []types.Message, []types.JSONSchema, types.ModelConfig) (<-chan types.ChatChunk, error) {
	return nil, nil
}

func appendAgentCallEvents(t *testing.T, writer storage.SessionWriter, sessionID, callID, agentID string) {
	t.Helper()
	_, err := writer.Append(context.Background(), sessionID, storage.LayerAgent, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventAgentSessionCreated, FlowSessionID: sessionID, CallID: callID},
		Payload: map[string]any{"agent_session": map[string]any{
			"call_id": callID, "agent_id": agentID,
		}},
	})
	require.NoError(t, err)
	_, err = writer.Append(context.Background(), sessionID, storage.LayerAgent, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventAgentTurnCompleted, FlowSessionID: sessionID, CallID: callID},
		Payload:     map[string]any{"reply": "done"},
	})
	require.NoError(t, err)
}

func TestLearnCompilesRuleOnceAndReusesIt(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	model := &ruleStubModel{
		summarizeText: digestDoc("fact", "A Fact", "summary", []string{"slot"}),
		ruleText:      "## 该记什么\n- 只记根因相关",
	}
	service := NewDigestService(DigestOptions{
		Files:        files,
		Provider:     model,
		SummaryModel: func() string { return "m" },
		AgentGoal:    func(string) string { return "写代码" },
		AgentProfile: func(string) AgentProfile {
			return AgentProfile{Goal: "写代码", Role: "执行者", Tools: []string{"Bash"}}
		},
	})
	writer := storage.NewJSONLSessionWriter(files)
	appendAgentCallEvents(t, writer, "fs_alpha", "call-1", "agent-x")

	first, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	require.Equal(t, LearnStatusLearned, first.Sessions[0].Status)
	require.Equal(t, 1, model.ruleCalls, "the rule is compiled once")
	require.Contains(t, model.compileUser, "Goal: 写代码", "the compile input is the persona, not old rules")
	require.NotContains(t, model.compileUser, "只记根因相关", "old rules are never fed back")
	require.NotEmpty(t, first.Sessions[0].Rules)
	require.Equal(t, RuleStatusCompiled, first.Sessions[0].Rules[0].Status)
	require.True(t, files.Exists(".agents/knowledge/.rules/agents/agent-x.md"))

	appendAgentCallEvents(t, writer, "fs_alpha", "call-1", "agent-x")
	second, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	require.Equal(t, 1, model.ruleCalls, "an unchanged fingerprint must not recompile")
	require.Equal(t, RuleStatusReused, second.Sessions[0].Rules[0].Status)
}

func TestLearnRuleCompileFailureFallsBack(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	model := &ruleStubModel{
		summarizeText: digestDoc("fact", "A Fact", "summary", []string{"slot"}),
		ruleErr:       context.DeadlineExceeded,
	}
	service := NewDigestService(DigestOptions{
		Files:        files,
		Provider:     model,
		SummaryModel: func() string { return "m" },
		AgentGoal:    func(string) string { return "写代码" },
		AgentProfile: func(string) AgentProfile { return AgentProfile{Goal: "写代码"} },
	})
	writer := storage.NewJSONLSessionWriter(files)
	appendAgentCallEvents(t, writer, "fs_alpha", "call-1", "agent-x")

	result, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	session := result.Sessions[0]
	require.Equal(t, LearnStatusLearned, session.Status, "a rule compile failure must not fail the learn pass")
	require.Contains(t, strings.Join(session.Warnings, "\n"), "falling back to the generic rules")
	require.Equal(t, RuleStatusFailed, session.Rules[0].Status)
	require.False(t, files.Exists(".agents/knowledge/.rules/agents/agent-x.md"))
	require.Contains(t, model.lastSystem, "写代码", "the goal is still injected without a rule")
}

func TestLearnRulesOffSkipsCompilation(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	model := &ruleStubModel{
		summarizeText: digestDoc("fact", "A Fact", "summary", []string{"slot"}),
		ruleText:      "## 该记什么\n- x",
	}
	service := NewDigestService(DigestOptions{
		Files:           files,
		Provider:        model,
		SummaryModel:    func() string { return "m" },
		AgentProfile:    func(string) AgentProfile { return AgentProfile{Goal: "写代码"} },
		ExtractionRules: func() string { return ExtractionRulesOff },
	})
	writer := storage.NewJSONLSessionWriter(files)
	appendAgentCallEvents(t, writer, "fs_alpha", "call-1", "agent-x")

	result, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	require.Equal(t, 0, model.ruleCalls, "extraction_rules=off must not compile")
	require.Empty(t, result.Sessions[0].Rules)
	require.False(t, files.Exists(".agents/knowledge/.rules/agents/agent-x.md"))
}

func TestResolveOwnerRuleUnchangedUpdatesFingerprint(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	root := ".agents/knowledge"
	body := "## 该记什么\n- 只记根因相关"
	profile := AgentProfile{Goal: "写代码"}
	fp := ruleFingerprint("agent", profile, TeamProfile{})
	require.NoError(t, SaveRule(files, root, ExtractionRule{Scope: "agent", Owner: "agent-x", Fingerprint: "old", GeneratedAt: "t0", Body: body}))

	model := &ruleStubModel{ruleText: body}
	service := NewDigestService(DigestOptions{
		Files:        files,
		Provider:     model,
		AgentProfile: func(string) AgentProfile { return profile },
	})
	text, state := service.resolveOwnerRule(context.Background(), "agent", "agent-x", "m", map[string]ruleEntry{}, &LearnSessionResult{})
	require.Equal(t, RuleStatusUnchanged, state.Status)
	require.Equal(t, fp, state.Fingerprint)
	require.Contains(t, text, "只记根因相关")

	loaded, err := LoadRule(files, root, "agent", "agent-x")
	require.NoError(t, err)
	require.Equal(t, fp, loaded.Fingerprint, "the fingerprint is updated even when the body did not change")
	require.NotEqual(t, "t0", loaded.GeneratedAt)
}

func TestRuleCompileInputCarriesNoOldRule(t *testing.T) {
	require.NotContains(t, ruleCompileSystemPrompt, "Bash or REPL",
		"private knowledge no longer costs an agent Bash")
	require.Contains(t, ruleCompileSystemPrompt, "never create a near-synonym topic")
	require.Contains(t, ruleCompileSystemPrompt, "at most 30 entries per topic")
	require.Contains(t, ruleCompileSystemPrompt, "Secret, token, password")
	require.Contains(t, ruleCompileSystemPrompt, "C1 cross-session reusable")
	require.Contains(t, ruleCompileSystemPrompt, "C2 verifiable source")
	require.Contains(t, ruleCompileSystemPrompt, "C3 a conclusion, not raw material")
	require.Contains(t, ruleCompileSystemPrompt, "never downgrade to fact")
	require.Contains(t, ruleCompileSystemPrompt, "undecidable after all steps -> do not record")
	require.Contains(t, ruleCompileSystemPrompt, "never loosen them")
}

func TestEngineRulesVersionBumpedForLayeringRules(t *testing.T) {
	require.Equal(t, 2, engineRulesVersion,
		"changing the layering rules requires a bump so compiled .rules recompile")
}

// One owner spanning several batches must still report what this pass did with
// its rule: the later batches reuse the rule without rewriting the state.
func TestRuleStateStaysCompiledAcrossBatches(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	model := &ruleStubModel{
		summarizeText: digestDoc("fact", "A Fact", "summary", []string{"slot"}),
		ruleText:      "## 该记什么\n- 只记根因相关",
	}
	profile := AgentProfile{Goal: "写代码", Role: "执行者"}
	service := NewDigestService(DigestOptions{
		Files:         files,
		Provider:      model,
		SummaryModel:  func() string { return "m" },
		MaxBatchChars: 50,
		AgentProfile:  func(string) AgentProfile { return profile },
	})
	writer := storage.NewJSONLSessionWriter(files)
	appendAgentCallEvents(t, writer, "fs_alpha", "call-1", "agent-x")
	_, err := writer.Append(context.Background(), "fs_alpha", storage.LayerAgent, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventAgentModelResponse, FlowSessionID: "fs_alpha", CallID: "call-1"},
		Payload:     map[string]any{"reply": strings.Repeat("x", 200)},
	})
	require.NoError(t, err)

	result, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	session := result.Sessions[0]
	require.Greater(t, session.Batches, 1, "the fixture must span several batches")
	require.Equal(t, 1, model.ruleCalls, "the rule is compiled once per pass")
	require.Len(t, session.Rules, 1)
	require.Equal(t, RuleStatusCompiled, session.Rules[0].Status,
		"a later batch must not downgrade the state to reused")
	require.Equal(t, ruleFingerprint("agent", profile, TeamProfile{}), session.Rules[0].Fingerprint)
}

// An owner the workspace knows nothing about has nothing to compile a rule
// from; the pass must not spend a model call on an empty definition.
func TestLearnSkipsRuleForUnknownOwner(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	model := &ruleStubModel{
		summarizeText: digestDoc("fact", "A Fact", "summary", []string{"slot"}),
		ruleText:      "## 该记什么\n- x",
	}
	service := NewDigestService(DigestOptions{
		Files:        files,
		Provider:     model,
		SummaryModel: func() string { return "m" },
		AgentProfile: func(string) AgentProfile { return AgentProfile{} },
	})
	writer := storage.NewJSONLSessionWriter(files)
	appendAgentCallEvents(t, writer, "fs_alpha", "call-1", "agent-x")

	result, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	session := result.Sessions[0]
	require.Equal(t, 0, model.ruleCalls, "an empty profile must not trigger a compile call")
	require.Equal(t, RuleStatusFailed, session.Rules[0].Status)
	require.Contains(t, strings.Join(session.Warnings, "\n"), "the definition is empty")
	require.False(t, files.Exists(".agents/knowledge/.rules/agents/agent-x.md"))
}
