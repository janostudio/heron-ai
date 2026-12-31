package knowledge

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// --- AC-1: agent owner resolution -------------------------------------------

func TestEventOwnerAgentLayer(t *testing.T) {
	sessionEvent := storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventAgentSessionCreated, CallID: "call-1"},
		Payload: map[string]any{"agent_session": map[string]any{
			"call_id": "call-1", "agent_id": "agent-x",
		}},
	}
	require.Equal(t, "agent-x", eventOwner(sessionEvent, "agent", nil),
		"agent_session.created resolves its agent id from the payload")

	spawnEvent := storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventAgentTurnStarted, CallID: "call-2"},
		Payload:     map[string]any{"spawn": map[string]any{"agent": "agent-y"}},
	}
	require.Equal(t, "agent-y", eventOwner(spawnEvent, "agent", nil),
		"spawn child events resolve their agent id from payload.spawn.agent")

	// An ordinary agent-layer event carries no agent id; the owner comes from
	// the call_id index built while replaying the session.
	plain := storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventAgentTurnCompleted, CallID: "call-1"},
		Payload:     map[string]any{"reply": "done"},
	}
	require.Equal(t, "", eventOwner(plain, "agent", nil))
	require.Equal(t, "agent-x", eventOwner(plain, "agent", callAgentMap([]storage.SessionEvent{sessionEvent, plain})))

	teamEvent := storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventTeamTurnEnded, TeamID: "team-a"},
	}
	require.Equal(t, "team-a", eventOwner(teamEvent, "team", nil))
	require.Equal(t, "", eventOwner(teamEvent, "flow", nil))
}

func TestEventFragmentsFillAgentOwnerFromCallIndex(t *testing.T) {
	events := []storage.SessionEvent{
		{
			EventHeader: types.EventHeader{Seq: 1, Type: types.EventAgentSessionCreated, CallID: "call-1"},
			Payload: map[string]any{"agent_session": map[string]any{
				"call_id": "call-1", "agent_id": "agent-x",
			}},
		},
		{
			EventHeader: types.EventHeader{Seq: 2, Type: types.EventAgentTurnCompleted, CallID: "call-1"},
			Payload:     map[string]any{"reply": "did the work"},
		},
	}
	fragments := eventFragments(events, 4000, callAgentMap(events))
	require.Len(t, fragments, 2)
	for _, fragment := range fragments {
		require.Equal(t, "agent", fragment.source.Layer)
		require.Equal(t, "agent-x", fragment.source.Owner)
	}
}

func TestWithKnowledgeOwnerKeepsAgentScope(t *testing.T) {
	entry := types.KnowledgeEntry{Scope: types.Scope{Type: "agent"}}
	got := withKnowledgeOwner(entry, "agent-x", "")
	require.Equal(t, "agent", got.Scope.Type)
	require.Equal(t, []string{"agent-x"}, got.Scope.Agents)

	downgraded := withKnowledgeOwner(entry, "", "team-a")
	require.Equal(t, "flow", downgraded.Scope.Type,
		"an agent scope without an agent owner still downgrades to flow")
}

func TestLearnWritesAgentPrivateEntry(t *testing.T) {
	files, model, service := newDigestFixture(t)
	doc := strings.Replace(digestDoc("rule", "Agent Checklist", "only code-fixer checks this", []string{"slot", "gate"}),
		"scope:\n  type: flow", "scope:\n  type: agent", 1)
	model.responses = []string{doc}

	writer := storage.NewJSONLSessionWriter(files)
	_, err := writer.Append(context.Background(), "fs_alpha", storage.LayerAgent, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventAgentSessionCreated, FlowSessionID: "fs_alpha", CallID: "call-1"},
		Payload: map[string]any{"agent_session": map[string]any{
			"call_id": "call-1", "agent_id": "agent-x",
		}},
	})
	require.NoError(t, err)
	_, err = writer.Append(context.Background(), "fs_alpha", storage.LayerAgent, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventAgentTurnCompleted, FlowSessionID: "fs_alpha", CallID: "call-1"},
		Payload:     map[string]any{"reply": "learned"},
	})
	require.NoError(t, err)

	result, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	require.Equal(t, LearnStatusLearned, result.Sessions[0].Status)
	require.Len(t, result.Sessions[0].Entries, 1)
	entry := result.Sessions[0].Entries[0]
	require.Equal(t, "agent", entry.Scope)
	path := ".agents/agents/agent-x/knowledge/" + entry.Topic + "/" + entry.ID + ".md"
	require.True(t, files.Exists(path), "expected agent-private entry at %s", path)
	require.False(t, files.Exists(".agents/knowledge/"+entry.ID+".md"))

	// The agent-private tree loads without a scope/location conflict.
	entries, err := NewMarkdownStore(files, ".agents/agents/agent-x/knowledge").Load(context.Background())
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, "agent", entries[0].Scope.Type)
	require.Equal(t, []string{"agent-x"}, entries[0].Scope.Agents)
}

// --- AC-2: goal in the prompt, empty goal byte-identical -------------------

func TestSummarizeLayeredGoalSection(t *testing.T) {
	ctx := context.Background()
	sources := []LayeredSource{{Layer: "flow", Text: "source"}}

	baselineModel := &capturingSummarizerModel{text: "---\nkind: fact\nconfidence: high\n---\n\nbody"}
	baseline := NewKnowledgeSummarizer(baselineModel, "")
	_, err := baseline.SummarizeLayered(ctx, sources, nil, "", "", "")
	require.NoError(t, err)
	require.Equal(t, layeredSummarizerSystemPrompt, baselineModel.lastMessages[0].Content,
		"an empty goal and rule must send the built-in prompt byte-for-byte")

	goalModel := &capturingSummarizerModel{text: "---\nkind: fact\nconfidence: high\n---\n\nbody"}
	withGoal := NewKnowledgeSummarizer(goalModel, "")
	_, err = withGoal.SummarizeLayered(ctx, sources, nil, "写代码", "研发域", "")
	require.NoError(t, err)
	system := goalModel.lastMessages[0].Content
	require.Contains(t, system, "当前视角")
	require.Contains(t, system, "agent: 写代码")
	require.Contains(t, system, "team:  研发域")
	require.Equal(t, baselineModel.lastMessages[1].Content, goalModel.lastMessages[1].Content,
		"the user message must not change with the goal")

	halfModel := &capturingSummarizerModel{text: "---\nkind: fact\nconfidence: high\n---\n\nbody"}
	half := NewKnowledgeSummarizer(halfModel, "")
	_, err = half.SummarizeLayered(ctx, sources, nil, "", "研发域", "")
	require.NoError(t, err)
	require.Contains(t, halfModel.lastMessages[0].Content, "agent: 未声明")

	customModel := &capturingSummarizerModel{text: "---\nkind: fact\nconfidence: high\n---\n\nbody"}
	custom := NewKnowledgeSummarizerWithPrompt(customModel, "", "CUSTOM SYSTEM PROMPT")
	_, err = custom.SummarizeLayered(ctx, sources, nil, "写代码", "研发域", "RULE TEXT")
	require.NoError(t, err)
	require.Equal(t, "CUSTOM SYSTEM PROMPT", customModel.lastMessages[0].Content,
		"a configured system prompt must not get the goal or rule sections")
}

func TestLayeredSummarizerPromptHasLayeringRules(t *testing.T) {
	for _, want := range []string{
		"## Layering rules",
		"Goal-independent?",
		"Only for one agent?",
		"Only for one team?",
		"## Selection rules",
		"C1 Cross-session reusable",
		"C2 Verifiable source",
		"C3 A conclusion, not raw material",
		"D1 Existing is updated, not duplicated",
		"D2 Do not record what can be looked up on the spot",
		"D3 Do not record the process, record the conclusion",
		"D4 The output caps",
		"never downgrade it to a fact",
		"would this still hold in a different session, on another day?",
		"If undecidable after all steps, do not emit the entry",
		"may only narrow or refine these steps, never loosen them",
		"C1-C3 come first",
		"at most 30 entries",
		"[[<flow-id>]]",
		"Never record secrets, tokens, passwords",
		"question cluster the entry belongs to",
		"at most 20 entries",
		"expires_at by kind",
	} {
		require.Contains(t, layeredSummarizerSystemPrompt, want)
	}
	require.NotContains(t, layeredSummarizerSystemPrompt, "分层存疑",
		"undecidable scope must not fall back to flow")
	require.NotContains(t, layeredSummarizerSystemPrompt, "Set scope to the layer the source was tagged with")
	require.NotContains(t, layeredSummarizerSystemPrompt, "eight pieces qualify",
		"the per-response cap must be stated once, as 20")
}

func TestSummarizeLayeredRuleSection(t *testing.T) {
	model := &capturingSummarizerModel{text: "---\nkind: fact\nconfidence: high\n---\n\nbody"}
	s := NewKnowledgeSummarizer(model, "")
	_, err := s.SummarizeLayered(context.Background(), []LayeredSource{{Layer: "flow", Text: "x"}}, nil,
		"", "", "## 该记什么\n- 只记根因相关")
	require.NoError(t, err)
	system := model.lastMessages[0].Content
	require.Contains(t, system, "提取规则（参考）")
	require.Contains(t, system, "只记根因相关")
	require.Contains(t, system, "与当前 goal 冲突时以 goal 为准")
}

func TestLearnPassesGoalToSummarizer(t *testing.T) {
	files, model, _ := newDigestFixture(t)
	model.responses = []string{digestDoc("fact", "Goal Fact", "summary", []string{"goal"})}
	writer := storage.NewJSONLSessionWriter(files)
	_, err := writer.Append(context.Background(), "fs_alpha", storage.LayerTeam, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventTeamTurnEnded, FlowSessionID: "fs_alpha", TeamID: "team-a"},
		Payload:     map[string]any{"note": "team note"},
	})
	require.NoError(t, err)

	service := NewDigestService(DigestOptions{
		Files:        files,
		Provider:     model,
		SummaryModel: func() string { return "m" },
		TeamGoal:     func(id string) string { return "研发域" },
	})
	result, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	require.Equal(t, LearnStatusLearned, result.Sessions[0].Status)
	require.Contains(t, model.lastSystem, "team:  研发域")
}

func TestLearnEmptyGoalIsByteIdenticalToBuiltin(t *testing.T) {
	files, model, service := newDigestFixture(t)
	model.responses = []string{digestDoc("fact", "Plain Fact", "summary", []string{"plain"})}
	writer := storage.NewJSONLSessionWriter(files)
	appendDigestEvent(t, writer, "fs_alpha", map[string]any{"text": "nothing special"})

	_, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	require.Equal(t, layeredSummarizerSystemPrompt, model.lastSystem,
		"with no goal and no rule the system prompt must be the built-in text verbatim")
}

// --- AC-3: recall range and owner grouping ----------------------------------

func TestRelatedEntriesIncludesCurrentAgentRootOnly(t *testing.T) {
	files, _, service := newDigestFixture(t)
	ctx := context.Background()
	writeRawKnowledge(t, files, ".agents/knowledge/topic/t1.md", "---\nid: flow-1\nkind: fact\ntitle: Flow One\nsummary: flow summary\nstatus: active\nkeys: [slot]\n---\n\nflow body\n")
	writeRawKnowledge(t, files, ".agents/agents/agent-x/knowledge/topic/t1.md", "---\nid: ax-1\nkind: fact\ntitle: Agent X One\nsummary: agent x summary\nstatus: active\nkeys: [slot]\nscope:\n  type: agent\n  agents: [agent-x]\n---\n\nagent x body\n")
	writeRawKnowledge(t, files, ".agents/agents/agent-y/knowledge/topic/t1.md", "---\nid: ay-1\nkind: fact\ntitle: Agent Y One\nsummary: agent y summary\nstatus: active\nkeys: [slot]\nscope:\n  type: agent\n  agents: [agent-y]\n---\n\nagent y body\n")
	writeRawKnowledge(t, files, ".agents/teams/team-a/knowledge/topic/t1.md", "---\nid: tm-1\nkind: fact\ntitle: Team One\nsummary: team summary\nstatus: active\nkeys: [slot]\nscope:\n  type: team\n  teams: [team-a]\n---\n\nteam body\n")

	sources := []LayeredSource{{Layer: "agent", Text: "slot gate checklist", Owner: "agent-x"}}
	related := service.relatedEntries(ctx, sources, map[string]string{"agent": "agent-x", "team": "team-a"})
	ids := map[string]bool{}
	for _, entry := range related {
		ids[entry.ID] = true
	}
	require.True(t, ids["flow-1"], "the flow root is always a candidate")
	require.True(t, ids["ax-1"], "the current agent root is a candidate")
	require.True(t, ids["tm-1"], "the current team root is a candidate")
	require.False(t, ids["ay-1"], "another agent's private root must not be a candidate")
}

func TestBatchFragmentsGroupsByOwnerAndKeepsSeqOrder(t *testing.T) {
	fragments := []eventFragment{
		{seq: 1, source: LayeredSource{Layer: "agent", Text: "a1", Owner: "agent-x"}},
		{seq: 2, source: LayeredSource{Layer: "agent", Text: "a2", Owner: "agent-x"}},
		{seq: 3, source: LayeredSource{Layer: "agent", Text: "b1", Owner: "agent-y"}},
		{seq: 4, source: LayeredSource{Layer: "agent", Text: "c1", Owner: "agent-z"}},
	}
	batches := batchFragments(fragments, 48000)
	require.Len(t, batches, 3, "an owner change must cut the batch")
	owners := func(batch []eventFragment) string { return batch[0].source.Owner }
	require.Equal(t, "agent-x", owners(batches[0]))
	require.Equal(t, "agent-y", owners(batches[1]))
	require.Equal(t, "agent-z", owners(batches[2]))
	prev := int64(0)
	for _, batch := range batches {
		for _, fragment := range batch {
			require.Greater(t, fragment.seq, prev, "fragments must stay in increasing seq order")
			prev = fragment.seq
			require.Equal(t, batch[0].source.Owner, fragment.source.Owner, "a batch must hold one owner")
		}
	}
}

// --- AC-6: Jaccard duplicate detection --------------------------------------

func TestStrictDuplicateJaccardSubsetAndTopic(t *testing.T) {
	files, _, _ := newDigestFixture(t)
	ctx := context.Background()
	store := NewMarkdownStore(files, DigestRootDir)
	_, err := store.UpsertActive(ctx, types.KnowledgeEntry{
		ID: canonicalEntryID("rule", "Existing"), Topic: "general", Kind: "rule", Title: "Existing",
		Summary: "s", Content: "body", Keys: []string{"alpha", "beta", "gamma"},
		Scope: types.Scope{Type: "flow"}, SchemaVersion: KnowledgeSchemaVersion, Confidence: "high",
	})
	require.NoError(t, err)

	candidate := types.KnowledgeEntry{
		ID: canonicalEntryID("rule", "Candidate"), Topic: "general", Kind: "rule", Title: "Candidate",
		Summary: "s", Content: "body", Keys: []string{"alpha", "beta"},
		Scope: types.Scope{Type: "flow"}, Confidence: "high",
	}
	dup, err := strictDuplicate(ctx, store, candidate)
	require.NoError(t, err)
	require.NotNil(t, dup, "a subset of keys of the same topic and kind is a duplicate")
	require.Equal(t, canonicalEntryID("rule", "Existing"), dup.ID)

	candidate.Keys = []string{"alpha", "beta", "gamma", "delta", "epsilon"}
	dup, err = strictDuplicate(ctx, store, candidate)
	require.NoError(t, err)
	require.NotNil(t, dup, "3 of 5 shared keys is Jaccard 0.6")

	candidate.Keys = []string{"alpha", "other"}
	dup, err = strictDuplicate(ctx, store, candidate)
	require.NoError(t, err)
	require.Nil(t, dup)

	candidate.Topic = "payments"
	candidate.Keys = []string{"alpha", "beta", "gamma"}
	dup, err = strictDuplicate(ctx, store, candidate)
	require.NoError(t, err)
	require.Nil(t, dup, "a different topic is not a duplicate")
}

func TestKeySetsOverlap(t *testing.T) {
	set := func(values ...string) map[string]struct{} { return normalizeKeySet(values) }
	require.True(t, keySetsOverlap(set("a", "b"), set("a", "b", "c")), "subset counts as overlap")
	require.True(t, keySetsOverlap(set("a", "b", "c", "d"), set("a", "b", "c", "e")), "jaccard 0.6 counts")
	require.False(t, keySetsOverlap(set("a", "b", "c", "d", "e"), set("a", "b", "x", "y", "z")), "jaccard 0.25 does not")
	require.False(t, keySetsOverlap(set(), set("a")))
}

// --- AC-5: expires_at defaults, GC after learn ------------------------------

func TestDefaultExpiresAtByKind(t *testing.T) {
	now := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	parsed := func(value string) time.Time {
		t.Helper()
		got, err := time.Parse(time.RFC3339, value)
		require.NoError(t, err)
		return got
	}
	require.Equal(t, now.AddDate(0, 0, 90), parsed(defaultExpiresAt("fact", now)))
	require.Equal(t, now.AddDate(0, 0, 180), parsed(defaultExpiresAt("lesson", now)))
	require.Equal(t, now.AddDate(0, 0, 180), parsed(defaultExpiresAt("procedure", now)))
	require.Equal(t, now.AddDate(0, 0, 365), parsed(defaultExpiresAt("decision", now)))
	require.Equal(t, "", defaultExpiresAt("rule", now))
	require.Equal(t, "", defaultExpiresAt("preference", now))
}

func TestParseKnowledgeMarkdownFillsDefaultExpiry(t *testing.T) {
	doc := digestDoc("fact", "Expiring Fact", "fact summary", []string{"exp"})
	draft, err := parseKnowledgeMarkdown(doc, "fs_alpha")
	require.NoError(t, err)
	require.NotEmpty(t, draft.Entry.ExpiresAt, "a fact without expires_at gets the kind default")

	ruleDoc := digestDoc("rule", "Durable Rule", "rule summary", []string{"rule"})
	draft, err = parseKnowledgeMarkdown(ruleDoc, "fs_alpha")
	require.NoError(t, err)
	require.Empty(t, draft.Entry.ExpiresAt, "a rule is not time-bound")

	explicit := digestDoc("fact", "Explicit Fact", "fact summary", []string{"exp"}, "expires_at: 2027-01-01T00:00:00Z")
	draft, err = parseKnowledgeMarkdown(explicit, "fs_alpha")
	require.NoError(t, err)
	require.Equal(t, "2027-01-01T00:00:00Z", draft.Entry.ExpiresAt, "an explicit expires_at is kept")
}

func TestLearnRunsGCAfterwards(t *testing.T) {
	files, model, _ := newDigestFixture(t)
	expired := time.Now().UTC().Add(-48 * time.Hour).Format(time.RFC3339)
	writeRawKnowledge(t, files, ".agents/knowledge/general/expired-1.md", strings.Join([]string{
		"---",
		"id: expired-1",
		"kind: fact",
		"topic: general",
		"title: Expired",
		"summary: old fact",
		"status: active",
		"expires_at: " + expired,
		"scope:",
		"  type: flow",
		"schema_version: v1",
		"confidence: high",
		"---",
		"",
		"expired body",
	}, "\n"))
	model.responses = []string{digestDoc("fact", "Fresh Fact", "fresh", []string{"fresh"})}
	service := NewDigestService(DigestOptions{Files: files, Provider: model, SummaryModel: func() string { return "m" }})
	writer := storage.NewJSONLSessionWriter(files)
	appendDigestEvent(t, writer, "fs_alpha", map[string]any{"text": "fresh fact"})

	result, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	require.Equal(t, LearnStatusLearned, result.Sessions[0].Status)

	entries, err := NewMarkdownStore(files, DigestRootDir).LoadAll(context.Background())
	require.NoError(t, err)
	status := map[string]string{}
	for _, entry := range entries {
		status[entry.ID] = entry.Status
	}
	require.Equal(t, "archived", status["expired-1"], "an expired entry is archived by the learn-end GC")
	require.Equal(t, "active", status[canonicalEntryID("fact", "Fresh Fact")])
}

// --- AC-8: per-session cap and self-check warnings --------------------------

func TestLearnCapsEntriesPerSession(t *testing.T) {
	files, model, _ := newDigestFixture(t)
	docs := make([]string, 0, maxSessionEntries+1)
	for i := 0; i < maxSessionEntries+1; i++ {
		docs = append(docs, digestDoc("fact", fmt.Sprintf("Fact %02d", i), "summary", []string{fmt.Sprintf("key-%02d", i)}))
	}
	model.responses = []string{strings.Join(docs, "\n"+layeredSeparator+"\n")}
	writer := storage.NewJSONLSessionWriter(files)
	appendDigestEvent(t, writer, "fs_alpha", map[string]any{"text": "many facts"})

	service := NewDigestService(DigestOptions{Files: files, Provider: model, SummaryModel: func() string { return "m" }})
	result, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	session := result.Sessions[0]
	require.Equal(t, LearnStatusLearned, session.Status)
	require.Len(t, session.Entries, maxSessionEntries)
	require.Contains(t, strings.Join(session.Warnings, "\n"), "per-session entry cap")
	lastSeq, err := NewLearnProgress(files, DigestRootDir).LastSeq("fs_alpha")
	require.NoError(t, err)
	require.Equal(t, int64(0), lastSeq, "unlearned events stay for the next pass")
}

// Re-running a capped session must make progress: the entries the previous pass
// already wrote are re-saved as updates and no longer spend the cap, so the
// rest of the events get learned and the checkpoint advances.
func TestLearnCapAdvancesOnNextPass(t *testing.T) {
	files, model, _ := newDigestFixture(t)
	docs := make([]string, 0, maxSessionEntries+1)
	for i := 0; i < maxSessionEntries+1; i++ {
		docs = append(docs, digestDoc("fact", fmt.Sprintf("Fact %02d", i), "summary", []string{fmt.Sprintf("key-%02d", i)}))
	}
	model.responses = []string{strings.Join(docs, "\n"+layeredSeparator+"\n")}
	writer := storage.NewJSONLSessionWriter(files)
	appendDigestEvent(t, writer, "fs_alpha", map[string]any{"text": "many facts"})

	service := NewDigestService(DigestOptions{Files: files, Provider: model, SummaryModel: func() string { return "m" }})
	first, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	require.Len(t, first.Sessions[0].Entries, maxSessionEntries)

	second, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	require.Equal(t, LearnStatusLearned, second.Sessions[0].Status)
	require.Contains(t, second.Sessions[0].Entries, LearnedEntry{
		ID: canonicalEntryID("fact", fmt.Sprintf("Fact %02d", maxSessionEntries)), Kind: "fact", Topic: "general", Scope: "flow",
	}, "the last document of the same response is saved on the next pass")
	replay, err := storage.NewJSONLSessionWriter(files).Replay(context.Background(), "fs_alpha")
	require.NoError(t, err)
	lastSeq, err := NewLearnProgress(files, DigestRootDir).LastSeq("fs_alpha")
	require.NoError(t, err)
	require.Equal(t, replay.LastSeq, lastSeq, "the checkpoint must reach the end of the batch once the cap no longer blocks it")
}

// The call_id -> agent_id index has to cover the whole session: when an earlier
// pass already consumed agent_session.created, the later events of the same
// call still belong to that agent.
func TestLearnKeepsAgentOwnerAcrossPasses(t *testing.T) {
	files, model, _ := newDigestFixture(t)
	model.responses = []string{digestDoc("fact", "First Fact", "summary", []string{"first"})}
	writer := storage.NewJSONLSessionWriter(files)
	appendAgentCallEvents(t, writer, "fs_alpha", "call-1", "agent-x")

	service := NewDigestService(DigestOptions{Files: files, Provider: model, SummaryModel: func() string { return "m" }})
	first, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	require.Equal(t, LearnStatusLearned, first.Sessions[0].Status)

	_, err = writer.Append(context.Background(), "fs_alpha", storage.LayerAgent, storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventAgentTurnCompleted, FlowSessionID: "fs_alpha", CallID: "call-1"},
		Payload:     map[string]any{"reply": "later work"},
	})
	require.NoError(t, err)
	agentDoc := strings.Replace(digestDoc("fact", "Later Fact", "summary", []string{"later"}),
		"scope:\n  type: flow", "scope:\n  type: agent", 1)
	model.responses = []string{agentDoc}

	second, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	session := second.Sessions[0]
	require.Equal(t, LearnStatusLearned, session.Status, "the later event still carries the agent owner: %v", session.Warnings)
	require.Len(t, session.Entries, 1)
	require.Equal(t, "agent", session.Entries[0].Scope)
	require.True(t, files.Exists(".agents/agents/agent-x/knowledge/general/"+session.Entries[0].ID+".md"))
}

func TestLearnSelfCheckWarnsOnTopicAndExpiry(t *testing.T) {
	files, model, _ := newDigestFixture(t)
	// rule entries carry no default expires_at, so the coverage check fires too.
	docs := make([]string, 0, maxTopicEntries+1)
	for i := 0; i < maxTopicEntries+1; i++ {
		docs = append(docs, digestDoc("rule", fmt.Sprintf("Topic Fact %02d", i), "summary", []string{fmt.Sprintf("tf-%02d", i)}))
	}
	model.responses = []string{strings.Join(docs, "\n"+layeredSeparator+"\n")}
	writer := storage.NewJSONLSessionWriter(files)
	appendDigestEvent(t, writer, "fs_alpha", map[string]any{"text": "many facts"})

	service := NewDigestService(DigestOptions{Files: files, Provider: model, SummaryModel: func() string { return "m" }})
	result, err := service.Learn(context.Background(), LearnRequest{SessionID: "fs_alpha"})
	require.NoError(t, err)
	warnings := strings.Join(result.Sessions[0].Warnings, "\n")
	require.Contains(t, warnings, "has 31 entries (over 30)")
	require.Contains(t, warnings, "expires_at coverage")
}

// TestBatchFragmentsSplitsOwnerlessFragments is the B-1 guard: within one layer
// a fragment with no owner must not ride along in a batch that carries another
// owner, because sourceOwners keeps only the first non-empty owner per layer
// and would attribute the owner-less fragment to it. Owners of different layers
// are kept apart, so those layers may share a batch.
func TestBatchFragmentsSplitsOwnerlessFragments(t *testing.T) {
	fragments := []eventFragment{
		{seq: 1, source: LayeredSource{Layer: "flow", Text: "flow no owner", Owner: ""}},
		{seq: 2, source: LayeredSource{Layer: "agent", Text: "x1", Owner: "agent-x"}},
		{seq: 3, source: LayeredSource{Layer: "agent", Text: "x2", Owner: "agent-x"}},
		{seq: 4, source: LayeredSource{Layer: "agent", Text: "y1", Owner: "agent-y"}},
		{seq: 5, source: LayeredSource{Layer: "agent", Text: "no owner", Owner: ""}},
		{seq: 6, source: LayeredSource{Layer: "agent", Text: "x3", Owner: "agent-x"}},
	}
	batches := batchFragments(fragments, 48000)
	require.Len(t, batches, 4, "an owner conflict within a layer cuts the batch: %#v", batches)

	for _, batch := range batches {
		layerOwner := map[string]string{}
		sources := make([]LayeredSource, 0, len(batch))
		for _, fragment := range batch {
			layer := strings.TrimSpace(fragment.source.Layer)
			owner := strings.TrimSpace(fragment.source.Owner)
			if seen, ok := layerOwner[layer]; ok {
				require.Equal(t, seen, owner,
					"a batch holds one owner per layer; an owner-less fragment must not share a layer with an owned one")
			}
			layerOwner[layer] = owner
			sources = append(sources, fragment.source)
		}
		// sourceOwners must agree with each layer's owner: an owner-less layer
		// yields no owner for that layer, an owned layer yields exactly that owner.
		owners := sourceOwners(sources)
		for layer, owner := range layerOwner {
			if owner == "" {
				_, ok := owners[layer]
				require.False(t, ok, "an owner-less layer must not yield an owner")
				continue
			}
			require.Equal(t, owner, owners[layer])
		}
	}

	require.Equal(t, []int64{1, 2, 3}, batchSeqs(batches[0]), "flow and agent fragments may share a batch")
	require.Equal(t, []int64{4}, batchSeqs(batches[1]), "another agent is cut out")
	require.Equal(t, []int64{5}, batchSeqs(batches[2]), "the owner-less agent fragment stays alone")
	require.Equal(t, []int64{6}, batchSeqs(batches[3]))

	prev := int64(0)
	for _, batch := range batches {
		for _, fragment := range batch {
			require.Greater(t, fragment.seq, prev, "fragments must stay in increasing seq order across batches")
			prev = fragment.seq
		}
	}
}

// TestBatchFragmentsKeepsDistinctLayerOwnersTogether guards the cost side: a
// flow / team / agent stream alternates layers on every turn, so cutting a
// batch on a layer change turns one summarizer call into one per layer run.
func TestBatchFragmentsKeepsDistinctLayerOwnersTogether(t *testing.T) {
	fragments := []eventFragment{
		{seq: 1, source: LayeredSource{Layer: "flow", Text: "f1", Owner: ""}},
		{seq: 2, source: LayeredSource{Layer: "team", Text: "t1", Owner: "team-a"}},
		{seq: 3, source: LayeredSource{Layer: "agent", Text: "a1", Owner: "agent-x"}},
		{seq: 4, source: LayeredSource{Layer: "flow", Text: "f2", Owner: ""}},
		{seq: 5, source: LayeredSource{Layer: "team", Text: "t2", Owner: "team-a"}},
	}
	batches := batchFragments(fragments, 48000)
	require.Len(t, batches, 1, "a layer change alone must not cut the batch")
	require.Equal(t, []int64{1, 2, 3, 4, 5}, batchSeqs(batches[0]))

	sources := make([]LayeredSource, 0, len(fragments))
	for _, fragment := range fragments {
		sources = append(sources, fragment.source)
	}
	require.Equal(t, map[string]string{"team": "team-a", "agent": "agent-x"}, sourceOwners(sources))
}

func batchSeqs(batch []eventFragment) []int64 {
	seqs := make([]int64, 0, len(batch))
	for _, fragment := range batch {
		seqs = append(seqs, fragment.seq)
	}
	return seqs
}
