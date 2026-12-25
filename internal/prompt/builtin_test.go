package prompt

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestBuiltinTemplates(t *testing.T) {
	expected := []string{"execution-management", "tool-usage", "state-management", "knowledge-query", "perspective-isolation", "output-format", "file-references", "harness-reminders", "delegation", "permissions-and-approval"}
	if len(BuiltinTemplates) != len(expected) {
		t.Fatalf("templates=%d want=%d", len(BuiltinTemplates), len(expected))
	}
	for _, name := range expected {
		if GetTemplate(name) == "" {
			t.Fatalf("template %q is empty", name)
		}
	}
}

func TestGetTemplateNonExistent(t *testing.T) {
	if got := GetTemplate("missing"); got != "" {
		t.Fatalf("got %q", got)
	}
}

// Independent read-only calls belong in one assistant message: the engine runs
// the batch and returns every result in that round, and splitting them across
// rounds re-sends the whole conversation for each one. The templates have to
// say that, and must not tell the model to run steps one at a time.
func TestBuiltinTemplatesTellModelToBatchIndependentCalls(t *testing.T) {
	usage := GetTemplate("tool-usage")
	require.Contains(t, usage, "same response")
	require.Contains(t, usage, "do not depend on an earlier result")

	execution := GetTemplate("execution-management")
	require.Contains(t, execution, "same response")
	require.NotContains(t, execution, "one at a time")

	require.Contains(t, GetTemplate("state-management"), "read them together in the same")
}

// A response with no tool call is the Agent's final answer and goes straight
// into the structured parser; without this, a model that wants to report
// progress answers with prose and fails the turn on JSON parsing.
func TestOutputFormatTemplateExplainsTextEndsTurn(t *testing.T) {
	require.Contains(t, GetTemplate("output-format"), "without a tool call ends the turn")
	require.Contains(t, GetTemplate("output-format"), "Never send a prose-only progress update")
}

func TestBuildSystemPromptWithPersonaAndSystemContext(t *testing.T) {
	r := NewPromptRenderer(nil)
	prompt := r.BuildSystemPrompt(types.AgentConfig{
		Persona: types.PersonaConfig{Role: "Software Engineer", Goal: "Write clean code", Backstory: "Experienced in Go"},
		Tools:   types.ToolConfig{Builtin: []string{"Read"}},
	}, RenderContext{ContextBlocks: []types.ContextBlock{{
		Kind: "rules", Text: "Do not expose secrets", Placement: "system", Source: "rule",
	}}})
	for _, expected := range []string{"You are Software Engineer.", "Your goal: Write clean code", "Background: Experienced in Go", "Tool Usage", "Do not expose secrets"} {
		if !strings.Contains(prompt, expected) {
			t.Errorf("missing %q:\n%s", expected, prompt)
		}
	}
}

func TestBuildUserPromptUsesContextBlocksOnly(t *testing.T) {
	r := NewPromptRenderer(nil)
	prompt := r.BuildUserPrompt(types.AgentConfig{}, types.AgentRequest{}, RenderContext{ContextBlocks: []types.ContextBlock{
		{Kind: "responsibility", Text: "Analyze the data", Source: "call", Priority: 100},
		{Kind: "input", Text: "Hello, world", Source: "user", Priority: 80},
		{Kind: "team_state", Text: "Already inspected the loader", Source: "team_state", Priority: 70},
	}})
	for _, expected := range []string{"## Responsibility", "Analyze the data", "## Input", "Hello, world"} {
		if !strings.Contains(prompt, expected) {
			t.Errorf("missing %q:\n%s", expected, prompt)
		}
	}
	// Memory is the Agent's own and travels as its own assistant message.
	if strings.Contains(prompt, "Already inspected the loader") {
		t.Errorf("team state leaked into the user turn:\n%s", prompt)
	}
	if strings.Contains(prompt, "## Task") {
		t.Error("removed Task concept appeared")
	}
}

// A reply_task block names the task a message answers. It is harness context:
// the model reads it inside the reminder, while the trailing user turn keeps
// only the words the reader typed.
func TestReplyTaskBlockRendersAsSystemReminder(t *testing.T) {
	r := NewPromptRenderer(nil)
	messages, err := r.Render(types.AgentConfig{}, types.AgentRequest{}, RenderContext{ContextBlocks: []types.ContextBlock{
		{Kind: types.ContextBlockReplyTask, ID: "task-a", Text: "用户这条消息是在回复任务 task_key=task-a。",
			Placement: "user", Stability: "dynamic"},
		{Kind: "input", Text: "继续一下", Placement: "user", Stability: "dynamic"},
	}})
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(messages), 3)
	require.Contains(t, messages[1].Content, systemReminderOpen)
	require.Contains(t, messages[1].Content, "task_key=task-a")
	last := messages[len(messages)-1]
	require.Contains(t, last.Content, "继续一下")
	require.NotContains(t, last.Content, "task_key=task-a",
		"the hidden reminder must not repeat in the user turn")
}

func TestBuildUserPromptExcludesProvenanceBlocks(t *testing.T) {
	r := NewPromptRenderer(nil)
	data, err := json.Marshal([]types.SharedRecord{{Name: "DiagnosisReport", Summary: "The parser is missing a null check."}})
	require.NoError(t, err)
	prompt := r.BuildUserPrompt(types.AgentConfig{}, types.AgentRequest{}, RenderContext{ContextBlocks: []types.ContextBlock{
		{Kind: "knowledge", Text: "The repository uses JSONL sessions.", Source: "knowledge"},
		{Kind: "agent_state", Text: "Keep changes small.", Source: "agent_state"},
		{Kind: "records", Text: string(data), Source: "owner"},
		{Kind: "input", Text: "Read project/src/config.js", Source: "user"},
	}})
	require.Contains(t, prompt, "Read project/src/config.js")
	for _, unexpected := range []string{"JSONL sessions", "Keep changes small", "DiagnosisReport", "null check"} {
		require.NotContains(t, prompt, unexpected,
			"provenance-bearing blocks must become their own messages, not part of the user turn")
	}
}

func TestBuildUserPromptKeepsUnattributedContext(t *testing.T) {
	r := NewPromptRenderer(nil)
	prompt := r.BuildUserPrompt(types.AgentConfig{}, types.AgentRequest{}, RenderContext{ContextBlocks: []types.ContextBlock{
		{Kind: "fanout_item", Text: `{"file":"a.go"}`, Source: "spawn", Priority: 85},
		{Kind: "input", Text: "fix the assigned file", Source: "user"},
	}})
	require.Contains(t, prompt, "## Your Item")
	require.Contains(t, prompt, "fix the assigned file")
}

// The whole point of the split: a collaborator's output is a message from that
// Team (assistant + name), the Agent's own memory is an unnamed assistant
// message, knowledge is harness context, and the task is the last user turn.
func TestRenderCarriesProvenanceInProtocol(t *testing.T) {
	data, err := json.Marshal([]types.SharedRecord{{
		Name:    "OwnerReply",
		Summary: "仓库 heron-connect 的主分支是 main",
		Data:    map[string]any{"repo": "heron-connect", "nested": map[string]any{"branch": "main"}},
	}})
	require.NoError(t, err)

	messages, err := NewPromptRenderer(nil).Render(
		types.AgentConfig{Persona: types.PersonaConfig{Role: "Coordinator"}},
		types.AgentRequest{TeamID: "default"},
		RenderContext{ContextBlocks: []types.ContextBlock{
			{Kind: "knowledge", Text: "repo layout", Placement: "user", Source: "knowledge"},
			{Kind: "team_state", Text: "Goal: answer the user", Placement: "user", Source: "team_state"},
			{Kind: "records", Text: string(data), Placement: "user", Source: "owner"},
			{Kind: "input", Text: "查看仓库heron-connect，目前主分支是什么", Placement: "user", Source: "user"},
		}})
	require.NoError(t, err)
	require.Len(t, messages, 5)

	require.Equal(t, "system", messages[0].Role)
	require.Contains(t, messages[0].Content, "Your team is default.")

	require.Equal(t, "user", messages[1].Role)
	require.Contains(t, messages[1].Content, systemReminderOpen)
	require.Contains(t, messages[1].Content, "repo layout")

	require.Equal(t, "assistant", messages[2].Role)
	require.Empty(t, messages[2].TeamID, "memory is the Agent's own, so it carries no name")
	require.Contains(t, messages[2].Content, "Goal: answer the user")

	require.Equal(t, "assistant", messages[3].Role)
	require.Equal(t, "owner", messages[3].TeamID)
	require.Contains(t, messages[3].Content, "主分支是 main")
	require.Contains(t, messages[3].Content, "repo=heron-connect")
	require.Contains(t, messages[3].Content, "nested.branch=main", "Data is flattened, not JSON")
	require.NotContains(t, messages[3].Content, "{")

	require.Equal(t, "user", messages[4].Role)
	require.Contains(t, messages[4].Content, "查看仓库heron-connect")

	for _, message := range messages[1:] {
		require.True(t, message.Injected, "injected context must not be folded by compaction")
	}
}

// A result delivered through the mailbox and the record it produced are the
// same content. The record is structured and wins; the mailbox copy is only a
// fallback, otherwise the user sees the answer twice.
func TestRenderPrefersRecordOverMailboxResult(t *testing.T) {
	data, err := json.Marshal([]types.SharedRecord{{Name: "OwnerReply", Summary: "主分支是 main"}})
	require.NoError(t, err)
	messages, err := NewPromptRenderer(nil).Render(types.AgentConfig{}, types.AgentRequest{TeamID: "default"},
		RenderContext{ContextBlocks: []types.ContextBlock{
			{Kind: "records", Text: string(data), Source: "owner"},
			{Kind: "mailbox_result", Text: "主分支是 main", Source: "owner"},
			{Kind: "input", Text: "查看主分支", Source: "user"},
		}})
	require.NoError(t, err)

	ownerMessages := 0
	for _, message := range messages {
		if message.TeamID == "owner" {
			ownerMessages++
			require.Equal(t, 1, strings.Count(message.Content, "主分支是 main"))
		}
	}
	require.Equal(t, 1, ownerMessages)
}

// A record with no producer cannot be attributed, and an unnamed assistant
// message would read as the model's own words. It stays in the user turn.
func TestRenderKeepsUnattributedRecordInUserTurn(t *testing.T) {
	data, err := json.Marshal([]types.SharedRecord{{Name: "Mystery", Summary: "谁都不知道这条从哪来"}})
	require.NoError(t, err)
	messages, err := NewPromptRenderer(nil).Render(types.AgentConfig{}, types.AgentRequest{TeamID: "default"},
		RenderContext{ContextBlocks: []types.ContextBlock{
			{Kind: "records", Text: string(data)},
			{Kind: "input", Text: "任务", Source: "user"},
		}})
	require.NoError(t, err)
	for _, message := range messages {
		if message.Role == "assistant" {
			require.NotContains(t, message.Content, "谁都不知道这条从哪来")
		}
	}
	last := messages[len(messages)-1]
	require.Equal(t, "user", last.Role)
	require.Contains(t, last.Content, "谁都不知道这条从哪来")
	require.Contains(t, last.Content, "任务")
}

// A Team that receives no user input still needs a user turn to answer.
func TestRenderAlwaysEndsWithUserTurn(t *testing.T) {
	messages, err := NewPromptRenderer(nil).Render(types.AgentConfig{}, types.AgentRequest{TeamID: "owner"},
		RenderContext{ContextBlocks: []types.ContextBlock{
			{Kind: "team_state", Text: "Goal: g", Placement: "user", Source: "team_state"},
		}})
	require.NoError(t, err)
	require.Equal(t, "user", messages[len(messages)-1].Role)
}

func TestRenderAlwaysReturnsTwoMessages(t *testing.T) {
	messages, err := NewPromptRenderer(nil).Render(types.AgentConfig{}, types.AgentRequest{}, RenderContext{ContextBlocks: []types.ContextBlock{{Kind: "input", Text: "What is Go?"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 2 || messages[0].Content == "" || messages[1].Content == "" {
		t.Fatalf("messages=%#v", messages)
	}
}

// The structured-output contract must tell the model that newlines inside
// string fields are allowed. Without it, every rule is a prohibition and the
// model collapses multi-point replies onto one line
// (ISSUE-structured-output-forces-single-line).
func TestStructuredOutputContractAllowsNewlines(t *testing.T) {
	got := structuredOutputContract(&types.StructuredOutput{Type: "json"})
	require.Contains(t, got, `\n`, "the contract must mention \\n so the model uses it")
	require.Contains(t, got, "readable", "and explain why")
}

func TestStructuredOutputContractRequiresEscapingInnerQuotes(t *testing.T) {
	got := structuredOutputContract(&types.StructuredOutput{Type: "json"})
	require.Contains(t, got, `\"`, "the contract must show the escaped form")
	require.Contains(t, got, "「」", "and name a quote-free alternative")
}

func TestStructuredOutputContractNilIsEmpty(t *testing.T) {
	require.Empty(t, structuredOutputContract(nil))
}

// A Team publishes an intermediate reply ("dispatching a lookup") before its
// final answer arrives through the mailbox. Dropping the delivered result just
// because the source already has a record hid the answer from the caller, which
// then re-dispatched the same task in a loop.
func TestRenderKeepsDeliveredResultWhenRecordIsIntermediate(t *testing.T) {
	data, err := json.Marshal([]types.SharedRecord{{
		Name:    "OwnerReply",
		Summary: "我来查 repo-a 仓库的主分支，已派事实查询。",
	}})
	require.NoError(t, err)

	const finalAnswer = "repo-a 仓库的主分支是 main。"
	messages, err := NewPromptRenderer(nil).Render(types.AgentConfig{}, types.AgentRequest{TeamID: "default"},
		RenderContext{ContextBlocks: []types.ContextBlock{
			{Kind: "records", Text: string(data), Source: "owner"},
			{Kind: "mailbox_result", Text: finalAnswer, Source: "owner"},
			{Kind: "input", Text: "查看仓库repo-a，目前主分支是什么", Source: "user"},
		}})
	require.NoError(t, err)

	var ownerText string
	for _, message := range messages {
		if message.TeamID == "owner" {
			ownerText += message.Content
		}
	}
	require.Contains(t, ownerText, "已派事实查询", "the intermediate record is kept")
	require.Contains(t, ownerText, finalAnswer, "the delivered answer must survive")
}

// 被上游结果唤醒的回合是继续，不是新提问：用户原话保持它原来的位置（在
// 报告之前），最后一条不能又是那句问题。否则模型看到末尾是提问，会把刚
// 回来的结果当成背景，重新判断这一轮该做什么，于是重复派发同一个任务。
func TestRenderPutsContinuedTaskBeforeCollaborators(t *testing.T) {
	const task = "查看服务日志，example.com 的日请求数有多少"

	messages, err := NewPromptRenderer(nil).Render(
		types.AgentConfig{Persona: types.PersonaConfig{Role: "Coordinator"}},
		types.AgentRequest{TeamID: "default"},
		RenderContext{ContextBlocks: []types.ContextBlock{
			{Kind: "user_task", Text: task, Placement: "user", Source: "user"},
			{Kind: "mailbox_result", Text: "缺日志索引与时间范围，无法取证", Placement: "user", Source: "owner"},
		}})
	require.NoError(t, err)
	require.Len(t, messages, 4)

	require.Equal(t, "system", messages[0].Role)

	require.Equal(t, "user", messages[1].Role,
		"the question comes first, where the user said it")
	require.Equal(t, task, messages[1].Content)

	require.Equal(t, "assistant", messages[2].Role,
		"a Team's report is a message from that Team, not from the user")
	require.Equal(t, "owner", messages[2].TeamID)
	require.Contains(t, messages[2].Content, "缺日志索引")

	require.Equal(t, "user", messages[3].Role)
	require.NotContains(t, messages[3].Content, task,
		"the old question must not come back as this turn's request")
	require.Contains(t, messages[3].Content, "owner has reported back",
		"the trailing turn states what happened instead of saying \"continue\"")
}

// A state pointer is policy: it says where the store is and how to read it, so
// it belongs in the system prompt. The entries themselves are read on demand
// and never travel with the pointer.
func TestStatePointerRendersAsSystemPolicy(t *testing.T) {
	pointer := "## Persistent State\nYour cross-session state is a file: .agents/data/agents/a/state/state.md\nRead it with the State tool."
	agent := types.AgentConfig{Name: "a", Tools: types.ToolConfig{Builtin: []string{"State"}}}

	messages, err := NewPromptRenderer(nil).Render(agent, types.AgentRequest{}, RenderContext{ContextBlocks: []types.ContextBlock{
		{Kind: "state_pointer", Text: pointer, Placement: "system", Stability: "stable", Source: "agent_state"},
		{Kind: "input", Text: "do the task", Placement: "user", Source: "user"},
	}})
	require.NoError(t, err)

	require.Equal(t, "system", messages[0].Role)
	require.Contains(t, messages[0].Content, ".agents/data/agents/a/state/state.md")
	require.Contains(t, messages[0].Content, "## State Management")
	for _, message := range messages[1:] {
		require.NotContains(t, message.Content, "## Persistent State",
			"the pointer is policy, not conversation")
	}
}

// The policy is dead weight without the tool: it tells the Agent to use
// something it cannot call.
func TestStateManagementPolicyRequiresTool(t *testing.T) {
	withTool := NewPromptRenderer(nil).BuildSystemPrompt(
		types.AgentConfig{Tools: types.ToolConfig{Builtin: []string{"State"}}}, RenderContext{})
	withoutTool := NewPromptRenderer(nil).BuildSystemPrompt(
		types.AgentConfig{Tools: types.ToolConfig{Builtin: []string{"Read"}}}, RenderContext{})

	require.Contains(t, withTool, "## State Management")
	require.NotContains(t, withoutTool, "## State Management")
}

// A provider caches the longest prefix that is byte-identical to the previous
// request. A block that can change per turn therefore must not sit above the
// fixed templates: one changed byte there invalidates every cached token below.
func TestBuildSystemPromptOrdersBlocksByStability(t *testing.T) {
	prompt := NewPromptRenderer(nil).BuildSystemPrompt(types.AgentConfig{}, RenderContext{
		ContextBlocks: []types.ContextBlock{
			{Kind: "wakeup_facts", Text: "dynamic-marker", Placement: types.ContextPlacementSystem, Stability: types.ContextStabilityDynamic, Priority: 90},
			{Kind: "rules", Text: "stable-marker", Placement: types.ContextPlacementSystem, Stability: types.ContextStabilityStable, Priority: 90},
			{Kind: "responsibility", Text: "semi-marker", Placement: types.ContextPlacementSystem, Stability: types.ContextStabilitySemiStable, Priority: 100},
		},
	})

	stable := strings.Index(prompt, "stable-marker")
	semi := strings.Index(prompt, "semi-marker")
	dynamic := strings.Index(prompt, "dynamic-marker")
	templates := strings.Index(prompt, "## Execution Management")
	require.NotEqual(t, -1, stable, "the stable block must be rendered")
	require.NotEqual(t, -1, semi, "the semi-stable block must be rendered")
	require.NotEqual(t, -1, dynamic, "the dynamic block must be rendered")
	require.NotEqual(t, -1, templates, "the fixed templates must be rendered")

	require.Less(t, stable, templates, "a stable block belongs in the cached prefix, above the fixed templates")
	require.Less(t, templates, semi, "a semi-stable block belongs below the templates")
	require.Less(t, semi, dynamic, "dynamic blocks come last")
}

// An unannotated block has no declared stability. Rendering is reachable without
// going through the policy, so it must not silently disappear.
func TestBuildSystemPromptKeepsUnannotatedSystemBlock(t *testing.T) {
	prompt := NewPromptRenderer(nil).BuildSystemPrompt(types.AgentConfig{}, RenderContext{
		ContextBlocks: []types.ContextBlock{
			{Kind: "rules", Text: "unannotated-marker", Placement: types.ContextPlacementSystem},
		},
	})
	require.Contains(t, prompt, "unannotated-marker")
}

// 任务清单必须作为注入消息进入上下文：注入消息会被压缩保护，普通消息不会。
// 这正是"压缩掉派发对话后仍然知道手上有哪些活"的实现方式。
//
// 同时只能有一份：清单曾经既走专用注入、又被 BuildUserPrompt 拼进尾部 user
// 消息，于是每一轮都发两遍，第二份还顶替了"本轮任务必须最后"的位置。
func TestRenderInjectsTaskListExactlyOnce(t *testing.T) {
	r := NewPromptRenderer(nil)
	list := "[任务清单] 你派出、还没收尾的任务\n- dev  done  「修 heron-ai#61」  handle=tt-b"

	messages, err := r.Render(types.AgentConfig{}, types.AgentRequest{}, RenderContext{
		ContextBlocks: []types.ContextBlock{
			{Kind: types.ContextBlockTurnOrigin, Text: "user — the message below is the user's own request.", Source: "harness"},
			{Kind: "knowledge", Text: "## Knowledge Base\n知识按需检索。"},
			{Kind: types.ContextBlockTaskLedger, Text: list, Source: "harness", Priority: 70},
		},
	})
	require.NoError(t, err)

	var carriers []types.Message
	occurrences := 0
	for _, message := range messages {
		if !strings.Contains(message.Content, "[任务清单]") {
			continue
		}
		carriers = append(carriers, message)
		occurrences += strings.Count(message.Content, "[任务清单]")
	}
	require.Len(t, carriers, 1, "清单只能由一条消息承载，重复投递会让它每轮出现两遍")
	require.Equal(t, 1, occurrences, "清单在同一份上下文里只能出现一次")
	require.True(t, carriers[0].Injected, "清单必须是注入消息，否则压缩会把它折叠掉")
	require.Equal(t, types.BlockTypeHarnessReminder, carriers[0].BlockType,
		"清单消息要带持久化标记，下一轮才能替换掉旧的那份")

	// 本回合来源、知识库指针、任务清单合成一条消息：它们都是"本轮的背景"，
	// 拆成多条会让唤醒回合读起来像用户又发了一次消息。
	require.Contains(t, carriers[0].Content, "## Turn Origin")
	require.Contains(t, carriers[0].Content, "## Knowledge Base")
	require.Contains(t, carriers[0].Content, list)
}

// The engine injects <system-reminder> content every turn and compacts long
// conversations automatically. Both are engine behaviour the model cannot
// observe from its own messages: without naming them, a reminder reads like
// another request to answer and a summary reads like the whole history.
func TestBuildSystemPromptExplainsRemindersAndCompaction(t *testing.T) {
	prompt := NewPromptRenderer(nil).BuildSystemPrompt(types.AgentConfig{}, RenderContext{})

	require.Contains(t, prompt, "## Harness Reminders")
	require.Contains(t, prompt, "<system-reminder>")
	require.Contains(t, prompt, "compacted automatically")
	require.Contains(t, prompt, "survive compaction")
}

// The session identity belongs in the per-turn reminder so a model can name
// its own temp directory without guessing, and must not also ride the trailing
// user turn.
func TestSessionEnvBlockTravelsInHarnessReminder(t *testing.T) {
	blocks := []types.ContextBlock{{
		Kind:      types.ContextBlockSessionEnv,
		Text:      "- flow_session_id: fs_demo (Bash: $HERON_FLOW_SESSION_ID)\n- session temp dir, workspace-relative: .agents/data/sessions/fs_demo/tmp/ (Bash: $HERON_TMP_DIR is its absolute path)",
		Source:    "harness",
		Stability: "dynamic",
	}}
	reminder := harnessReminder(blocks)
	require.Contains(t, reminder, "## Session Environment")
	require.Contains(t, reminder, "fs_demo")
	require.Contains(t, reminder, ".agents/data/sessions/fs_demo/tmp/")

	body := NewPromptRenderer(nil).BuildUserPrompt(types.AgentConfig{}, types.AgentRequest{}, RenderContext{ContextBlocks: blocks})
	require.NotContains(t, body, "fs_demo", "the same block must not be rendered a second time in the trailing user turn")
}

func TestReadFilesBlockTravelsInHarnessReminder(t *testing.T) {
	blocks := []types.ContextBlock{{
		Kind:      types.ContextBlockReadFiles,
		Text:      "- docs/spec.md (read, revision sha256:aaa)",
		Source:    "harness",
		Stability: "dynamic",
	}}
	reminder := harnessReminder(blocks)
	require.Contains(t, reminder, "## Files Already Opened")
	require.Contains(t, reminder, "docs/spec.md")

	body := NewPromptRenderer(nil).BuildUserPrompt(types.AgentConfig{}, types.AgentRequest{}, RenderContext{ContextBlocks: blocks})
	require.NotContains(t, body, "docs/spec.md")
}

// Delegation policy only binds an Agent that can hand work to a spawned
// instance or another Team; handing it to a lone Agent is an instruction it
// cannot follow.
func TestDelegationPolicyRequiresDelegatingTools(t *testing.T) {
	withSpawn := NewPromptRenderer(nil).BuildSystemPrompt(
		types.AgentConfig{Tools: types.ToolConfig{Builtin: []string{"Spawn"}}}, RenderContext{})
	withTeam := NewPromptRenderer(nil).BuildSystemPrompt(
		types.AgentConfig{Tools: types.ToolConfig{Builtin: []string{"Team"}}}, RenderContext{})
	without := NewPromptRenderer(nil).BuildSystemPrompt(
		types.AgentConfig{Tools: types.ToolConfig{Builtin: []string{"Read", "Bash"}}}, RenderContext{})

	require.Contains(t, withSpawn, "## Delegating Work")
	require.Contains(t, withTeam, "## Delegating Work")
	require.NotContains(t, without, "## Delegating Work")
}

// The file-reference convention has to reach every Agent's prompt: it is the one
// place the model can learn that [label](path) is a link the reader can click,
// because the renderer is not part of the conversation.
func TestBuildSystemPromptStatesFileReferences(t *testing.T) {
	renderer := NewPromptRenderer(nil)
	prompt := renderer.BuildSystemPrompt(types.AgentConfig{}, RenderContext{})

	require.Contains(t, prompt, "Referring to files")
	require.Contains(t, prompt, "[label](path/to/file)")
	require.Contains(t, prompt, "![alt](path/to/image.png)")
	require.Contains(t, prompt, "relative to the workspace root")
}

// The permission posture and approval pauses are runtime behaviour the model
// cannot infer: without naming them, a refusal reads as a defect to work
// around and the model pre-empts the system by asking the user for permission.
func TestBuildSystemPromptStatesPermissionBoundaries(t *testing.T) {
	prompt := NewPromptRenderer(nil).BuildSystemPrompt(types.AgentConfig{}, RenderContext{})

	require.Contains(t, prompt, "## Permissions and Approval")
	require.Contains(t, prompt, "allow, ask or deny")
	require.Contains(t, prompt, "A refusal is final")
	require.Contains(t, prompt, "rm -rf")
}

// The continuable-task list rides with the other per-turn reminders, exactly
// once: it is the stable place a caller finds the task_key of a finished task,
// so it must not also be repeated in the trailing user turn.
func TestRenderInjectsContinuableTasksInReminder(t *testing.T) {
	r := NewPromptRenderer(nil)
	block := "[可续任务] 你派出过的任务\n- dev  closed(可重开)  「查 A 仓库」  task_key=repoA-143"

	messages, err := r.Render(types.AgentConfig{}, types.AgentRequest{}, RenderContext{
		ContextBlocks: []types.ContextBlock{
			{Kind: types.ContextBlockContinuableTasks, Text: block, Source: "harness", Priority: 65},
		},
	})
	require.NoError(t, err)

	occurrences := 0
	carriers := 0
	for _, message := range messages {
		if !strings.Contains(message.Content, "[可续任务]") {
			continue
		}
		carriers++
		occurrences += strings.Count(message.Content, "[可续任务]")
		if carriers == 1 {
			require.True(t, message.Injected)
			require.Equal(t, types.BlockTypeHarnessReminder, message.BlockType)
		}
	}
	require.Equal(t, 1, carriers)
	require.Equal(t, 1, occurrences)
}
