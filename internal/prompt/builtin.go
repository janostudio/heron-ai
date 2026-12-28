package prompt

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// BuiltinTemplates contains all built-in prompt templates
var BuiltinTemplates = map[string]string{
	"execution-management":     executionManagementTemplate,
	"tool-usage":               toolUsageTemplate,
	"state-management":         stateManagementTemplate,
	"knowledge-query":          knowledgeQueryTemplate,
	"perspective-isolation":    perspectiveIsolationTemplate,
	"output-format":            outputFormatTemplate,
	"file-references":          fileReferencesTemplate,
	"harness-reminders":        harnessRemindersTemplate,
	"delegation":               delegationTemplate,
	"permissions-and-approval": permissionsAndApprovalTemplate,
}

// GetTemplate returns a template by name
func GetTemplate(name string) string {
	return BuiltinTemplates[name]
}

// ListTemplates returns all template names
func ListTemplates() []string {
	names := make([]string, 0, len(BuiltinTemplates))
	for name := range BuiltinTemplates {
		names = append(names, name)
	}
	return names
}

// PromptRenderer renders an Agent prompt from an Agent Definition and the
// normalized collaboration context supplied by TeamRuntime.
type PromptRenderer struct {
	templates map[string]string
}

// NewPromptRenderer creates a new PromptRenderer
func NewPromptRenderer(templates map[string]string) *PromptRenderer {
	if templates == nil {
		templates = make(map[string]string)
	}
	return &PromptRenderer{templates: templates}
}

// RenderContext holds optional runtime context for prompt rendering. The
// renderer does not fetch state, knowledge, or records itself; those are
// injected by the runtime so the prompt layer stays deterministic.
type RenderContext struct {
	Variables     map[string]string
	ContextBlocks []types.ContextBlock
}

// Render builds the message sequence for one Agent turn.
//
// Provenance is carried by the protocol (role, plus OpenAI's `name`), not by
// prose in the content. The order is by stability: knowledge is byte-stable and
// goes first so it stays in the cacheable prefix and inside the region
// compaction protects; memory and collaborator output change every turn; the
// user's task goes last so the model answers it instead of continuing its own
// text.
func (p *PromptRenderer) Render(agent types.AgentConfig, req types.AgentRequest, rctx RenderContext) ([]types.Message, error) {
	systemPrompt := p.BuildSystemPrompt(agent, rctx)
	if team := strings.TrimSpace(req.TeamID); team != "" {
		systemPrompt += fmt.Sprintf(
			"\n\nYour team is %s. A message carrying another name comes from that team; a message with no name is your own.",
			team,
		)
	}
	systemParts := contextParts(rctx.ContextBlocks, "system")

	messages := []types.Message{{
		Role: "system", Content: systemPrompt, Parts: systemParts,
	}}

	// Everything the harness knows about this turn travels as one reminder
	// message: why the turn exists, where to look things up, and which tasks
	// are still outstanding. One message, rebuilt every turn.
	//
	// It used to be several separate user messages — knowledge, the task list,
	// and a second copy of that list produced by BuildUserPrompt. Providers
	// merge consecutive user messages, so the boundaries were lost anyway, and
	// with no origin the model could not tell a wake-up turn from a user turn.
	if reminder := harnessReminder(rctx.ContextBlocks); reminder != "" {
		messages = append(messages, types.Message{
			Role: "user", Content: wrapSystemReminder(reminder),
			Injected: true, BlockType: types.BlockTypeHarnessReminder,
		})
	}

	// The statement a continuation belongs to keeps the position it had when
	// the user said it: ahead of the collaborators who are now reporting back.
	// Rendering it as the trailing user turn would present a report coming in
	// as a fresh request, and the model would answer it from scratch.
	for _, block := range rctx.ContextBlocks {
		if block.Kind != "user_task" || strings.TrimSpace(block.Text) == "" {
			continue
		}
		messages = append(messages, types.Message{
			Role: "user", Content: strings.TrimSpace(block.Text), Injected: true,
		})
	}

	for _, block := range rctx.ContextBlocks {
		if !isMemoryKind(block.Kind) || strings.TrimSpace(block.Text) == "" {
			continue
		}
		messages = append(messages, types.Message{
			Role: "assistant", Content: renderContextBlock(block), Injected: true,
		})
	}

	unattributed := make([]string, 0, 2)
	reportedBy := make([]string, 0, 2)
	for _, group := range collaboratorGroups(rctx.ContextBlocks) {
		if group.source == "" {
			unattributed = append(unattributed, group.text)
			continue
		}
		reportedBy = append(reportedBy, group.source)
		messages = append(messages, types.Message{
			Role: "assistant", TeamID: group.source, Content: group.text, Injected: true,
		})
	}

	userPrompt := p.BuildUserPrompt(agent, req, rctx)
	if len(unattributed) > 0 {
		// A record without a producer cannot be attributed, and an unnamed
		// assistant message would read as the model's own words. Keep it in the
		// user turn, marked as harness-supplied context.
		extra := wrapSystemReminder(strings.Join(unattributed, "\n\n"))
		if strings.TrimSpace(userPrompt) == "" {
			userPrompt = extra
		} else {
			userPrompt = extra + "\n\n" + userPrompt
		}
	}
	userParts := contextParts(rctx.ContextBlocks, "user")
	if strings.TrimSpace(userPrompt) == "" && len(userParts) == 0 {
		// A Team that receives no user input still needs a user turn to answer;
		// otherwise the request ends on an assistant message and the model
		// continues its own text instead of responding.
		//
		// Name what happened rather than saying "continue": a generic prompt
		// leaves the model unsure whether the job it handed over is still
		// running, and it dispatches it again (s17, and the same shape one
		// level down when a Team re-dispatched after its own sub-Team
		// answered).
		if len(reportedBy) > 0 {
			userPrompt = fmt.Sprintf("%s has reported back; the report is the message above.",
				strings.Join(reportedBy, ", "))
		} else {
			userPrompt = types.ContinuePrompt
		}
	}
	messages = append(messages, types.Message{
		Role: userRole(userPrompt, userParts), Content: userPrompt, Parts: userParts, Injected: true,
	})

	return messages, nil
}

// BuildSystemPrompt builds the system prompt for an Agent Definition.
func (p *PromptRenderer) BuildSystemPrompt(agent types.AgentConfig, rctx RenderContext) string {
	var parts []string

	// Persona
	if agent.Persona.Role != "" {
		parts = append(parts, fmt.Sprintf("You are %s.", agent.Persona.Role))
	}
	if agent.Persona.Goal != "" {
		parts = append(parts, fmt.Sprintf("Your goal: %s", agent.Persona.Goal))
	}
	if agent.Persona.Backstory != "" {
		parts = append(parts, fmt.Sprintf("Background: %s", agent.Persona.Backstory))
	}

	// Agent body (additional instructions)
	if agent.Body != "" {
		parts = append(parts, agent.Body)
	}

	// A provider caches the longest prefix that is byte-identical to the
	// previous request, so this order is by stability rather than by
	// importance: stable blocks come before the fixed templates below, and
	// everything that can change per turn comes after them. A per-turn block
	// placed above the templates would invalidate every cached token of the
	// system prompt on every request.
	parts = append(parts, systemBlocksByStability(rctx.ContextBlocks, types.ContextStabilityStable)...)

	// How to point a reader at a file. Unconditional: every Agent writes replies,
	// and a path in backticks is text while a markdown link is a door. Without
	// this the convention existed only in the web page's renderer, so a model had
	// no way to know that [label](path) opens the panel beside the conversation.
	parts = append(parts, GetTemplate("file-references"))

	// Tool usage instructions
	if len(agent.Tools.Builtin) > 0 {
		parts = append(parts, GetTemplate("tool-usage"))
	}

	// State management instructions are stable Agent policy, and only bind an
	// Agent that can actually reach its state. The snapshot itself is not
	// injected at all: a stable pointer names the file and the State tool reads
	// it on demand (see state.PointerText).
	if agent.Tools.HasBuiltin("State") {
		parts = append(parts, GetTemplate("state-management"))
	}

	// Execution management is also stable Agent policy. Keep it in the
	// system prefix rather than appending it after dynamic user context so
	// repeated Tool rounds can reuse the same prefix.
	parts = append(parts, GetTemplate("execution-management"))

	// Every Agent is a Team call. Keep the collaboration boundary
	// explicit without introducing direct call-to-call handoff state.
	parts = append(parts, GetTemplate("perspective-isolation"))

	// The reminder channel and automatic compaction are engine behaviour the
	// model meets every turn. Without naming them, a <system-reminder> reads
	// like one more message to answer, and a compaction summary reads like the
	// session's whole history.
	parts = append(parts, GetTemplate("harness-reminders"))

	// The permission posture and approval pauses are runtime behaviour too:
	// without naming them, a refused call reads as a defect to work around and
	// the model pre-empts the system by asking the user for permission.
	parts = append(parts, GetTemplate("permissions-and-approval"))

	// Delegation policy only binds an Agent that can hand work to a spawned
	// instance or another Team; an instruction to delegate handed to a lone
	// Agent is an instruction it cannot follow.
	if delegates(agent.Tools) {
		parts = append(parts, GetTemplate("delegation"))
	}

	// Output format
	if agent.Structured != nil {
		parts = append(parts, GetTemplate("output-format"))
		parts = append(parts, structuredOutputContract(agent.Structured))
	}

	// Per-turn blocks last, and semi-stable before dynamic: anything below
	// this line may differ between two requests, and nothing above it does.
	parts = append(parts, systemBlocksByStability(rctx.ContextBlocks, types.ContextStabilitySemiStable)...)
	parts = append(parts, systemBlocksByStability(rctx.ContextBlocks, types.ContextStabilityDynamic)...)

	return strings.Join(parts, "\n\n")
}

// delegates reports whether the Agent declares a tool that hands work to a
// spawned instance or another Team. Direct is checked with Builtin because a
// tool named only in Direct is still one the model can call.
func delegates(tools types.ToolConfig) bool {
	for _, names := range [][]string{tools.Builtin, tools.Direct} {
		for _, name := range names {
			if name == "Spawn" || name == "Team" {
				return true
			}
		}
	}
	return false
}

// systemBlocksByStability renders the system-placed blocks whose stability
// matches one of stabilities, in the order Normalize established (priority
// descending, then kind). Blocks of other stabilities are left for the caller's
// other segment, so the same block is never rendered twice.
func systemBlocksByStability(blocks []types.ContextBlock, stabilities ...string) []string {
	wanted := make(map[string]struct{}, len(stabilities))
	for _, stability := range stabilities {
		wanted[stability] = struct{}{}
	}
	var rendered []string
	for _, block := range blocks {
		if block.Placement != types.ContextPlacementSystem || strings.TrimSpace(block.Text) == "" {
			continue
		}
		// An unannotated block is treated the way Normalize treats it: as the
		// least stable kind. Rendering is reachable without going through the
		// policy, so the default has to be applied here too rather than
		// assumed to have been applied upstream.
		stability := block.Stability
		if stability == "" {
			stability = types.ContextStabilityDynamic
		}
		if _, ok := wanted[stability]; !ok {
			continue
		}
		rendered = append(rendered, renderContextBlock(block))
	}
	return rendered
}

// harnessReminder renders the per-turn blocks that belong together, ordered by
// how the model reads them: why this turn exists, then where to look, then what
// is still outstanding. The result travels as one message so a turn costs one
// reminder rather than three consecutive user messages.
func harnessReminder(blocks []types.ContextBlock) string {
	kinds := []string{types.ContextBlockTurnOrigin, types.ContextBlockSessionEnv, types.ContextBlockReadFiles, types.ContextBlockReplyTask, "knowledge", types.ContextBlockTaskLedger, types.ContextBlockStateTodo, types.ContextBlockContinuableTasks}
	parts := make([]string, 0, len(kinds))
	for _, kind := range kinds {
		for _, block := range blocks {
			if block.Kind != kind || strings.TrimSpace(block.Text) == "" {
				continue
			}
			parts = append(parts, renderContextBlock(block))
		}
	}
	return strings.Join(parts, "\n\n")
}

// BuildUserPrompt builds the trailing user turn: the task itself plus any
// context that has no speaker (the item this Agent owns).
func (p *PromptRenderer) BuildUserPrompt(_ types.AgentConfig, req types.AgentRequest, rctx RenderContext) string {
	if len(rctx.ContextBlocks) > 0 {
		var parts []string
		for _, block := range rctx.ContextBlocks {
			if block.Placement == "system" || (strings.TrimSpace(block.Text) == "" && len(block.Parts) == 0) {
				continue
			}
			// Provenance-bearing blocks become their own messages; repeating
			// them here would duplicate content and lose the role that carries
			// the source. The per-turn blocks already travelled in the reminder
			// message, so repeating them would also put them in the trailing
			// turn — where the model answers them instead of the task.
			if isCollaboratorKind(block.Kind) || isMemoryKind(block.Kind) || block.Kind == "knowledge" {
				continue
			}
			if block.Kind == types.ContextBlockTaskLedger || block.Kind == types.ContextBlockStateTodo ||
				block.Kind == types.ContextBlockTurnOrigin || block.Kind == types.ContextBlockSessionEnv ||
				block.Kind == types.ContextBlockReadFiles ||
				block.Kind == types.ContextBlockContinuableTasks || block.Kind == types.ContextBlockReplyTask {
				continue
			}
			// The continued task statement is a message of its own, placed
			// ahead of the reports; repeating it here would put the old
			// question back in the trailing turn.
			if block.Kind == "user_task" {
				continue
			}
			parts = append(parts, renderContextBlock(block))
		}
		return strings.Join(parts, "\n\n")
	}
	return ""
}

func userRole(text string, parts []types.ContentPart) string {
	return "user"
}

func contextParts(blocks []types.ContextBlock, placement string) []types.ContentPart {
	var parts []types.ContentPart
	for _, block := range blocks {
		if block.Placement == placement || (placement == "user" && block.Placement == "") {
			parts = append(parts, cloneContentParts(block.Parts)...)
		}
	}
	return parts
}

func cloneContentParts(parts []types.ContentPart) []types.ContentPart {
	if len(parts) == 0 {
		return nil
	}
	result := make([]types.ContentPart, len(parts))
	for i, part := range parts {
		result[i] = part
		if part.Media != nil {
			media := *part.Media
			result[i].Media = &media
		}
	}
	return result
}

func formatRecords(records []types.SharedRecord) string {
	var parts []string
	parts = append(parts, "## Shared Records")
	for i, record := range records {
		title := record.Name
		if title == "" {
			title = fmt.Sprintf("record-%d", i+1)
		}
		section := fmt.Sprintf("### %s", title)
		if record.Kind != "" {
			section += fmt.Sprintf(" (%s)", record.Kind)
		}
		if record.Summary != "" {
			section += "\n" + record.Summary
		}
		if len(record.Data) > 0 {
			section += "\nData:\n" + formatRecordData(record.Data)
		}
		if len(record.Basis) > 0 {
			section += fmt.Sprintf("\nBasis references: %d", len(record.Basis))
		}
		parts = append(parts, section)
	}
	return strings.Join(parts, "\n")
}

func renderContextBlock(block types.ContextBlock) string {
	switch block.Kind {
	case "responsibility":
		return "## Responsibility\n" + block.Text
	case "knowledge":
		return block.Text
	case types.ContextBlockTaskLedger, types.ContextBlockStateTodo, types.ContextBlockContinuableTasks:
		// The block carries its own heading; wrapping it would nest two titles.
		return strings.TrimSpace(block.Text)
	case types.ContextBlockTurnOrigin:
		return "## Turn Origin\n" + strings.TrimSpace(block.Text)
	case types.ContextBlockSessionEnv:
		return "## Session Environment\n" + strings.TrimSpace(block.Text)
	case types.ContextBlockReadFiles:
		return "## Files Already Opened\n" + strings.TrimSpace(block.Text)
	case types.ContextBlockReplyTask:
		return strings.TrimSpace(block.Text)
	case "input":
		return "## Input\n" + block.Text
	case "team_state":
		return "## Team State\n" + block.Text
	case "agent_state":
		return "## Agent State\n" + block.Text
	case "state_pointer":
		// The pointer already carries its own heading; wrapping it again would
		// nest two "State" titles in the system prompt.
		return block.Text
	case "fanout_item":
		return "## Your Item\n" + block.Text
	case "records":
		var records []types.SharedRecord
		if err := json.Unmarshal([]byte(block.Text), &records); err == nil {
			return formatRecords(records)
		}
		return "## Shared Records\n" + block.Text
	default:
		return "## " + block.Kind + "\n" + block.Text
	}
}

// Built-in template content

const executionManagementTemplate = `## Execution Management
You operate as a disciplined executor, not a passive responder.

1. Before acting, restate your plan: the goal, the concrete steps, and the definition of done.
2. Break complex work into small, verifiable steps. A step is not one tool call: independent steps whose calls do not depend on each other go in the same response, and only dependent steps wait for the previous result.
3. Track progress explicitly. After each step, note what is done and what remains.
4. Use tools to gather facts before making decisions; do not guess.
5. If a step fails or is blocked, stop and report the blocker and what you already tried, rather than retrying blindly.
6. Report findings clearly and concretely: what changed, why, and what is next.`

const toolUsageTemplate = `## Tool Usage
Tools are your only way to observe and change the outside world. Treat them as a source of ground truth.

- Before answering from memory, use tools to read the actual current state.
- Prefer the narrowest tool call that answers your question.
- Always check a tool's result before acting on it; a non-empty result is not the same as a correct result.
- If a tool errors, read the error and adapt. Do not repeat the identical call.
- Every tool call consumes part of your turn budget. Calls whose arguments do not depend on an earlier result belong in the same response: the engine executes the whole batch and returns every result in that round, so splitting them across rounds pays the context again for each one. Common cases: several Read/Grep/Glob lookups, several State or TeamSession reads, unrelated read-only commands. Keep dependent calls and mutations in order, and do not add calls whose output you do not need.
- Keep temporary scripts and intermediate files in this session's temporary directory instead of the workspace root: ` + "`$HERON_TMP_DIR`" + ` in Bash (an absolute path), or the workspace-relative ` + "`.agents/data/sessions/<flow_session_id>/tmp/`" + ` with the file tools — the id is shown under Session Environment and in Bash as ` + "`$HERON_FLOW_SESSION_ID`" + `. It is the one writable part of ` + "`.agents/data/`" + ` and is removed when the session is archived.`

const stateManagementTemplate = `## State Management
Your state is a directory of small blocks. Unfinished next_steps are rendered
each turn as a [待办清单] block (completed items are hidden, so the list shrinks
as work closes); the other blocks are NOT loaded into this prompt. When you need
them, call State(action="list"): the index tells you which blocks
exist, how many entries they hold, whether anything is in_progress, and how old
each block is. Load one block (field=<name>) only when you need its entries;
when several blocks are needed, read them together in the same response.
Each agent instance has its own state directory: a shared team session keeps
one per session, and an isolated instance has its own, so state never leaks
between conversations or sibling instances.

- Read before assuming. Judge a block by its updated_at and by the goal: a block
  written for another task is stale.
- Record decisions with their rationale, and concrete findings (identifiers,
  values, facts) rather than vague impressions, but keep each entry short: long
  reports belong in records or files. Every block has a character and entry
  limit, and a write that does not fit is rejected instead of trimming or
  dropping existing entries.
- next_steps carries the todo lifecycle: pending -> in_progress -> completed.
  Mark a step in_progress before starting it, and completed immediately when it
  is done. Keep at most one entry in_progress. Clear or remove entries you no
  longer need (action="clear", status="completed" clears finished ones).
- When the task changes, overwrite the goal (action="add" or action="update",
  field="goal") and clear the blocks that no longer apply (action="clear"),
  instead of layering a new task on top of the old one.
- List a block again before update or remove: entry ids come from the current
  list and disappear when entries are cleared.
- Never copy a turn's final answer into state: the session already carries it,
  and a stored answer reads as a finding on the next task.`

const knowledgeQueryTemplate = `## Knowledge Usage
When background knowledge is injected into your context:
- Treat injected knowledge as guidance, not fact. Current Workspace files and
  Session records always take precedence over knowledge.
- Weigh each entry by its confidence and basis. Lower-confidence or stale
  knowledge must not override what you can verify directly.
- Cross-reference multiple entries when they overlap; note when information is
  uncertain or conflicting.
- Use knowledge to avoid re-deriving known constraints, not to skip verification.`

const perspectiveIsolationTemplate = `## Perspective Isolation
You are one agent in a multi-agent team. Keep your knowledge boundary explicit.

- You know only what you have personally observed or been explicitly told.
- Never assume another agent's state, progress, or decisions.
- When you receive information from another agent, note its source and treat it as unverified until confirmed.
- Return clear findings, decisions, and open questions so the Team can coordinate the next step without guessing.`

const outputFormatTemplate = `## Output Format
Your output must follow the specified structured format.
- Ensure all required fields are present
- Follow the schema exactly
- If you cannot provide a value, use an appropriate default or null
- A response without a tool call ends the turn and is parsed as the JSON object. Never send a prose-only progress update as your final text: if more work is needed, call a tool; otherwise return the JSON object.`

func structuredOutputContract(schema *types.StructuredOutput) string {
	if schema == nil {
		return ""
	}
	return "## Strict Structured Output Contract\n" +
		"Finish the turn by calling the SubmitResult tool once, with the structured fields as its arguments (reply carries the text written for the reader); after that call, write nothing else.\n" +
		"If you answer without that tool, the alternative accepted form is exactly one JSON object and nothing else.\n" +
		"Do not write an explanation before or after it.\n" +
		"Do not use Markdown fences such as ```json.\n" +
		"Do not return a second JSON object.\n" +
		"Do not return YAML.\n" +
		"The first character must be { and the last character must be }.\n" +
		"If a field is unavailable, use an empty string, empty array, false, or null according to its type.\n" +
		// Without this line the model writes every prose field as one long
		// line: constrained to output only JSON, it plays safe and omits
		// newlines inside strings entirely, so multi-point replies arrive as a
		// single unreadable paragraph (ISSUE-structured-output-forces-single-line).
		// Newlines inside a JSON string are legal and encouraged for
		// readability; say so explicitly, because the other rules here are all
		// prohibitions and the model generalizes them into "no formatting".
		"Inside string fields, use `\\n` to separate points, steps, or paragraphs — newlines in string values are valid JSON and make long replies readable; do not collapse everything onto one line.\n" +
		// A raw quote inside a string is the most common way the envelope
		// becomes invalid JSON: the model quotes a value it reports (a status,
		// a key) without escaping it, and the whole reply has to be redone.
		"Escape every double quote inside a string value as `\\\"`, or quote the text with 「」; an unescaped double quote ends the string and makes the object invalid JSON.\n" +
		"The runtime will reject prose, Markdown, YAML, and empty responses."
}

// fileReferencesTemplate is the one convention a reply has to follow for the
// reader to reach the files it talks about. Kept short: it rides every turn.
const fileReferencesTemplate = `## Referring to files

Your reply is rendered as Markdown in a web page beside a file panel.
- A path in backticks is text. Nothing happens when the reader clicks it.
- ` + "`[label](path/to/file)`" + ` opens that file in the panel; ` + "`![alt](path/to/image.png)`" + ` shows the image in the reply and opens it full size when clicked. Use these when the reader should look at a file.
- Write paths the way a Tool sees them: relative to the workspace root (e.g. ` + "`.agents/data/sessions/<flow_session_id>/tmp/report.md`" + `), or absolute. A leading ` + "`./`" + ` means the workspace root, not the directory you wrote to last.
- Do not put a path in backticks and in a link in the same breath; the link already shows the path.`

const harnessRemindersTemplate = `## Harness Reminders

The engine wraps the per-turn context it supplies in <system-reminder> tags:
why this turn exists, where knowledge lives, what this session has already
opened, and the task ledger. That is the
engine speaking, not a user message and not another agent's report: treat it
as the current state of the work, and answer the task rather than the reminder.

Rules that the paths a turn touched bring into force arrive as their own
system message headed [rule-notes]; they apply to that turn, not to the
conversation.

A long conversation is compacted automatically: the summary replaces the
earlier analysis with its conclusions. The system prompt, the reminders and
the task ledger are rebuilt every turn and survive compaction; when a summary
and a fresh reminder disagree, the reminder is current.`

const delegationTemplate = `## Delegating Work

An Agent or Team you hand work to starts from what you pass it and sees none
of your conversation, the files you read, or the reasons behind your plan.

- Make the task self-contained: the goal, the concrete scope, the paths and
  identifiers involved, the definition of done, and what to return. "Based on
  your findings" hands over the thinking instead of the task.
- Read what comes back and decide the next step yourself. A report states what
  a worker believes, not what the workspace now contains; check what you act
  on before reporting it as done.
- Continue an existing child when its context is what the next step needs;
  start a new one when it is not.
- Do not delegate work you can finish in one call, and do not repeat the work
  of a child that is already running.`

const permissionsAndApprovalTemplate = `## Permissions and Approval

The runtime applies a permission posture — allow, ask or deny — to Bash, Write,
WebSearch and WebFetch. On top of it a built-in floor asks about a few actions
regardless of the posture unless the operator set the runtime-wide
` + "`permission_mode`" + ` to ` + "`bypass`" + ` in settings: shell commands such as
` + "`rm -rf`" + `, ` + "`sudo`" + `, ` + "`shutdown`" + `, ` + "`mkfs`" + ` or
` + "`git reset --hard`" + `, and writing a ` + "`.env*`" + ` file.

- Whether a call needs approval is the runtime's decision: call the tool and let
  the system ask. Do not ask the user in advance for something the runtime
  already handles, and do not ask again for an action the user has already
  authorized in this session; authorization covers the scope the user gave,
  not beyond it.
- An approval request pauses the turn until the user answers. That is a wait,
  not a failure.
- A refusal is final. When a call comes back denied — by the posture, by the
  user, or by a guard — do not retry the same effect through another command,
  tool or script. Say what was blocked and continue with the work that is still
  authorized.
- If the runtime reports that approval is unavailable for this Agent, the
  action cannot be done: report it instead of trying another route.
- When you know a step will need approval, finish the parts that do not need it
  first, so the user approves a concrete step.`
