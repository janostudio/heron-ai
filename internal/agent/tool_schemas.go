package agent

import (
	"context"
	"sort"
	"strings"

	"github.com/heron-ai/heron-engine/internal/definitions"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func (t *TurnLoop) buildToolSchemas(agent types.AgentConfig) []types.JSONSchema {
	return t.buildToolSchemasFiltered(context.Background(), agent, nil)
}

// buildToolSchemasFiltered is buildToolSchemas with the withheld-tool set
// subtracted, so a tool the policy layer will refuse is never advertised to the
// model in the first place.
//
// The distinction matters and is the reason this is not simply a policy check.
// A tool that is advertised and then refused at call time costs the model a
// wasted round trip and, worse, teaches it that the refusal is unreliable: it
// sees Bash in its schema, calls it, gets a refusal, and has no way to tell
// "this agent may not use Bash" from "that particular command was rejected".
// Removing it from the schema makes the capability genuinely absent.
//
// withheld is a set rather than a predicate so this function stays free of
// context and I/O: the caller computes the set once per turn and both
// enforcement points read the same answer.
// A nil set withholds nothing, which is what keeps the ~30 test call sites that
// use the public buildToolSchemas unaffected.
func (t *TurnLoop) buildToolSchemasFiltered(ctx context.Context, agent types.AgentConfig, withheld map[string]string) []types.JSONSchema {
	var schemas []types.JSONSchema

	// builtinSchemas is what makes a builtin tool VISIBLE to the model; the
	// tool registry (internal/app) is what makes it EXECUTABLE. Registering a
	// tool there and forgetting it here has no symptom at all — the loop below
	// skips an unknown name silently, the model never learns the tool exists,
	// and every test that only exercises the executor still passes.
	//
	// So: an entry here is a DUPLICATE of the tool's own Parameters(), and the
	// two must stay in sync. Parameters() is the source of truth; copy its
	// descriptions verbatim rather than paraphrasing them, because the
	// descriptions carry the semantics (when the effect lands, what this action
	// does NOT do) that make the model call the tool correctly. A thin
	// description degrades the model's behaviour invisibly.
	// TestBuildToolSchemasIncludesDefine guards the Define entry.
	builtinSchemas := map[string]types.JSONSchema{
		"Read": {
			Name: "Read", Type: "object",
			Description: "Read a file's contents. A path starting with heron:// names a definition built into the engine and is read from the binary, not from the workspace.\n\n" +
				"Use Read rather than a shell command (cat, head, tail) to inspect files: the shell's output is not a workspace read. " +
				"Defaults to the whole file; pass line_start/line_end or max_bytes when only a region is needed. " +
				"A missing file returns an error naming the path.",
			Properties: map[string]types.JSONProperty{
				"file":       {Type: "string", Description: "Path to the file to read"},
				"line_start": {Type: "integer", Description: "1-based first line to read"},
				"line_end":   {Type: "integer", Description: "1-based last line to read"},
				"max_bytes":  {Type: "integer", Description: "Maximum bytes to return"},
			},
			Required: []string{"file"},
		},
		"Write": {
			Name: "Write", Type: "object",
			Description: "Write a file in one of three modes. " +
				"mode=create writes a new file and FAILS if the path already exists. " +
				"mode=replace (the default) overwrites the whole file, so content must be the complete new text. " +
				"mode=edit replaces old_text with new_text inside an existing file: old_text must match exactly once " +
				"(zero matches and multiple matches both fail), and base_revision must be the revision a prior Read returned " +
				"so a concurrent change is detected instead of silently overwritten. " +
				"Prefer mode=edit for changing part of a file: replace requires knowing the whole file and silently drops " +
				"anything you leave out.",
			Properties: map[string]types.JSONProperty{
				"file":    {Type: "string", Description: "Path to write"},
				"content": {Type: "string", Description: "Complete file content. Required for create and replace; ignored in edit mode (edit derives content from old_text/new_text)"},
				"mode": {Type: "string", Enum: []string{"create", "replace", "edit"},
					Description: "create = new file only, fails if it exists; replace = overwrite the whole file (default); edit = surgical replacement of old_text"},
				"base_revision": {Type: "string", Description: "Revision returned by Read. Required in edit mode, optional elsewhere as an optimistic-lock check"},
				"old_text":      {Type: "string", Description: "Exact existing text to replace. Required in edit mode; must occur exactly once in the file"},
				"new_text":      {Type: "string", Description: "Replacement text for edit mode"},
			},
			Required: []string{"file"},
		},
		"Bash": {
			Name: "Bash", Type: "object",
			Description: "Run a shell command in the workspace and return its stdout, stderr and exit code. Every command has a deadline: timeout_ms defaults to 1800000 (30 minutes).\n\n" +
				"A foreground call waits up to yield_time_ms (default 120000 = 2 minutes) for the command to finish. If it is still running then, the call returns the output so far with a bash_id and the command keeps running: call Bash with bash_id (and optional yield_time_ms) to wait for new output or exit, or Bash with bash_id and stop=true to terminate it. Output returned by a poll is only what is new since the previous call.\n\n" +
				"Use Bash for builds, tests, package managers, git and other terminal work. For files use the dedicated tools instead: Read to read, Write to change, Grep to search contents, Glob to find paths — not cat/head/tail, sed/awk, find/ls, or echo redirection.\n" +
				"- Issue independent commands as separate Bash calls in one message; chain dependent steps with &&.\n" +
				"- Pass cwd (relative to the workspace root) instead of prefixing every command with `cd <dir> &&`.\n" +
				"- A non-zero exit code is a failed call even when stdout has text: read the exit code and stderr before retrying, and do not repeat an identical failing command.\n" +
				"- A refusal from permissions or a guard is final: do not retry the same effect through another command or tool.\n" +
				"- Never run commands that wait for input or open an editor. Start servers/background children with output redirected to a file and stop them by PID; never block reading a long-lived child's pipe.\n" +
				"- Long commands: pass a larger timeout_ms when you know the work is slow; poll a yielded bash_id with a generous yield_time_ms instead of re-running the command.",
			Properties: map[string]types.JSONProperty{
				"command":          {Type: "string", Description: "Shell command to execute"},
				"stdin":            {Type: "string", Description: "Optional standard input"},
				"cwd":              {Type: "string", Description: "Working directory relative to the workspace root; defaults to the workspace root"},
				"timeout_ms":       {Type: "integer", Description: "Optional timeout in milliseconds"},
				"max_output_bytes": {Type: "integer", Description: "Maximum stdout/stderr bytes returned"},
				"bash_id":          {Type: "string", Description: "Handle of a command returned earlier as still running: poll it or stop it instead of passing command"},
				"yield_time_ms":    {Type: "integer", Description: "Milliseconds to wait before returning control. For a new command: default 120000; for polling a bash_id: default 60000"},
				"stop":             {Type: "boolean", Description: "With bash_id: terminate the running command (process group) and return its final output"},
			},
			Required: []string{},
		},
		"WebSearch": {
			Name: "WebSearch", Type: "object",
			Properties: map[string]types.JSONProperty{
				"query":        {Type: "string", Description: "Search query"},
				"domains":      {Type: "array", Description: "Optional domains to restrict the search to"},
				"max_results":  {Type: "integer", Description: "Maximum number of results"},
				"recency_days": {Type: "integer", Description: "Optional recency window in days"},
			},
			Required: []string{"query"},
		},
		"WebFetch": {
			Name: "WebFetch", Type: "object",
			Properties: map[string]types.JSONProperty{
				"url":       {Type: "string", Description: "HTTP or HTTPS URL"},
				"max_bytes": {Type: "integer", Description: "Maximum response bytes"},
			},
			Required: []string{"url"},
		},
		"CodeNav": {
			Name: "CodeNav", Type: "object",
			Properties: map[string]types.JSONProperty{
				"operation": {Type: "string", Description: "definition, references, symbols, hover, or diagnostics", Enum: []string{"definition", "references", "symbols", "hover", "diagnostics"}},
				"file":      {Type: "string", Description: "Workspace-relative source file"},
				"line":      {Type: "integer", Description: "1-based line"},
				"column":    {Type: "integer", Description: "1-based column"},
				"symbol":    {Type: "string", Description: "Optional symbol name"},
			},
			Required: []string{"operation"},
		},
		"AskUserQuestion": {
			Name: "AskUserQuestion", Type: "object",
			Properties: map[string]types.JSONProperty{
				"question":     {Type: "string", Description: "Question to show the user"},
				"options":      {Type: "array", Description: "Optional answer choices. Use for a single choice; do not combine with fields"},
				"header":       {Type: "string", Description: "Optional short label"},
				"multi_select": {Type: "boolean", Description: "Whether multiple choices may be selected"},
				"fields":       {Type: "array", Description: `Structured form: collect several values in one pause. Each item is {"name": string (required, unique), "type": "string"|"number"|"boolean"|"enum" (default string), "description": string, "options": string[] (required when type is enum), "required": bool, "default": string}. Example: [{"name":"repo","description":"target repository"},{"name":"mode","type":"enum","options":["read","write"],"required":true}]`},
			},
			Required: []string{"question"},
		},
		"Grep": {
			Name: "Grep", Type: "object",
			Description: "Search file contents for a pattern (plain text unless regex=true) and return file:line matches. path limits the search to a file or directory; include filters by filename (e.g. *.go); ignore_case, regex, max_results and max_chars shape the result.\n" +
				"- Use Grep rather than a shell grep/rg: it applies the caller's path restrictions and returns matches in one place.\n" +
				"- Start narrow (a directory or an include pattern); widen only when the first search misses.\n" +
				"- An empty result means the pattern is not in the searched scope, not that the file is missing.",
			Properties: map[string]types.JSONProperty{
				"pattern":     {Type: "string", Description: "Text or regular expression to search for"},
				"path":        {Type: "string", Description: "File or directory to search in"},
				"include":     {Type: "string", Description: "Optional filename pattern such as *.go"},
				"regex":       {Type: "boolean", Description: "Interpret pattern as a regular expression"},
				"ignore_case": {Type: "boolean", Description: "Ignore case when matching"},
				"max_results": {Type: "integer", Description: "Maximum number of matching lines"},
				"max_chars":   {Type: "integer", Description: "Maximum result characters"},
			},
			Required: []string{"pattern"},
		},
		"Glob": {
			Name: "Glob", Type: "object",
			Description: "List paths matching a glob pattern (e.g. **/*.go), matched from the workspace root. include_dirs includes directories; max_results bounds the list.\n" +
				"- Use Glob to discover paths, then Read the one you need instead of guessing a path you have not seen.\n" +
				"- A narrow pattern is cheaper than a broad one that returns hundreds of paths.",
			Properties: map[string]types.JSONProperty{
				"pattern":      {Type: "string", Description: "Glob pattern (e.g., **/*.go)"},
				"max_results":  {Type: "integer", Description: "Maximum number of paths"},
				"include_dirs": {Type: "boolean", Description: "Include directories"},
			},
			Required: []string{"pattern"},
		},
		"TodoWrite": {Name: "TodoWrite", Type: "object", Properties: map[string]types.JSONProperty{"items": {Type: "array", Description: "List of todo items"}}},
		"TodoRead":  {Name: "TodoRead", Type: "object", Properties: map[string]types.JSONProperty{}},
		"Spawn": {
			Name: "Spawn", Type: "object",
			Description: "Spawn dynamic agent instances and execute them. wait=true blocks until children finish; wait=false returns handles immediately. Instances are reused by key and keep persistent state.",
			Properties: map[string]types.JSONProperty{
				"agent":   {Type: "string", Description: "Target agent id; defaults to the spawning agent itself"},
				"item":    {Type: "any", Description: "Single task item (any JSON value) delivered to the child instance"},
				"items":   {Type: "array", Description: "Multiple task items; one child instance per item, executed in parallel"},
				"wait":    {Type: "boolean", Description: "true: block until children finish; false: return handles immediately (deliver=parent collects later with Collect; deliver=downstream children run in the Team DAG)"},
				"deliver": {Type: "string", Enum: []string{"parent", "downstream"}, Description: "parent: results return to you; downstream: results are published as records of your call (downstream calls wait for you and all your spawned children)"},
				"key":     {Type: "string", Description: "Instance key to reuse a given instance number (with its state); only valid with a single item"},
			},
		},
		"ListTeams": {
			Name: "ListTeams", Type: "object",
			Description: "List the Teams you may hand work to: what each is for, what it can read, what record it produces and what the record's fields mean. Optional when the Team tool's subagent_type enum already names the targets.",
			Properties:  map[string]types.JSONProperty{},
		},
		"Team": {
			Name: "Team", Type: "object",
			Description: "Hand work to another Team. Runs in the background and returns a task handle immediately; the Team's answer arrives later as this call's result.",
			Properties: map[string]types.JSONProperty{
				"description":       {Type: "string", Description: "A short (3-5 word) description of the task, shown to the user while it runs"},
				"prompt":            {Type: "string", Description: "The task for the Team to perform: goal, evidence, scope, acceptance criteria, authorization"},
				"subagent_type":     {Type: "string", Description: "The Team to hand the work to; the enum lists every target this Agent may activate"},
				"task_key":          {Type: "string", Description: "Business key of this task (e.g. repoA-143). Required when the target Team uses lifecycle isolated: the same key continues the same Team instance later."},
				"continue_of":       {Type: "string", Description: "Continue an existing isolated task by its task_key, or \"last\" for the most recent task this instance dispatched to the target Team; the engine reopens a closed instance."},
				"run_in_background": {Type: "boolean", Description: "Run the Team without blocking this turn (default true)"},
				"params":            {Type: "object", Description: "Structured values this dispatch hands to the Team's command calls and prompt; a command call reads them as ${dispatch.<key>}"},
				"records":           {Type: "array", Description: "Flow record names to hand to the Team as structured input, in addition to what its binding inputs declare; name only records you can read or produced yourself"},
				"todo_refs":         {Type: "array", Description: "Open todo refs from your own State next_steps that this dispatch works on (e.g. [\"B1\",\"B3\"]); the engine rejects a ref that is not open and shows them on your task ledger"},
				"dedupe_key":        {Type: "string", Description: "Identity for one logical dispatch (e.g. \"check:task-1:rev-abc\"); a repeat with the same key returns the earlier outcome or handle instead of starting another turn"},
			},
			Required: []string{"description", "prompt", "subagent_type"},
		},
		"TeamSession": {
			Name: "TeamSession", Type: "object",
			Description: "Read or close the tasks you dispatched: status of one task by task_key, the list of all tasks this Team instance dispatched, or a soft close (records and transcript are kept; dispatching the same task_key again reopens it).",
			Properties: map[string]types.JSONProperty{
				"action":   {Type: "string", Enum: []string{"status", "list", "tree", "close"}, Description: "status: one task by task_key; list: every task this instance dispatched; tree: tasks grouped by task context; close: soft-close a task and its sub-tasks"},
				"task_key": {Type: "string", Description: "Business key of the task (required for action=status|close)"},
			},
			Required: []string{"action"},
		},
		"Collect": {
			Name: "Collect", Type: "object",
			Description: "Collect results of spawned children from asynchronous Spawn calls (wait=false) and of long-running MCP tool calls that returned a task handle. Team results are delivered automatically as a tool result — do not call Collect to wait for a Team. Running handles return pending entries instead of blocking; wait_ms bounds the wait (default 5000, max 30000). Failed children are reported per handle.",
			Properties: map[string]types.JSONProperty{
				"handles": {Type: "array", Description: "Handles (task ids) returned by asynchronous Spawn calls; not for Team tasks"},
				"wait_ms": {Type: "integer", Description: "Maximum milliseconds to wait for running Spawn children (default 5000, max 30000); 0 returns pending states immediately. Team handles never wait."},
			},
			Required: []string{"handles"},
		},
		"ScheduleWakeup": {
			Name: "ScheduleWakeup", Type: "object",
			Description: "Schedule a one-off wake-up for yourself at a later time. When it fires you get back your own note plus what changed meanwhile. It fires once — it is not a cron. Use it only for things nothing will notify you about; work handed to Team or Spawn already notifies you when it finishes.",
			Properties: map[string]types.JSONProperty{
				"when": {Type: "string", Description: "A duration like \"30m\", \"6h\", \"2d\", or an RFC3339 timestamp with a timezone"},
				"note": {Type: "string", Description: "What your future self should check, and what to do about what it finds. Handed back verbatim."},
			},
			Required: []string{"when", "note"},
		},
		"CancelWakeup": {
			Name: "CancelWakeup", Type: "object",
			Description: "Cancel a wake-up you scheduled earlier. Cancelling one that already fired is a no-op.",
			Properties: map[string]types.JSONProperty{
				"wakeup_id": {Type: "string", Description: "The wakeup_id returned by ScheduleWakeup"},
			},
			Required: []string{"wakeup_id"},
		},
		"State": {
			Name: "State", Type: "object",
			Description: "Read and update your own todo state (confirmed / open_questions / decisions / next_steps / goal). Use action=add to append a todo, action=remove to delete by id, action=update to rewrite an entry, action=list to list all entries of a field, and action=get to read one entry. Omit field with action=list to read the index of every block.",
			Properties: map[string]types.JSONProperty{
				"action": {Type: "string", Enum: []string{"add", "remove", "update", "list", "get"}, Description: "The state operation to perform"},
				"field":  {Type: "string", Enum: []string{"goal", "confirmed", "open_questions", "decisions", "next_steps", "workspace", "record_ids"}, Description: "Which state field to operate on"},
				"text":   {Type: "string", Description: "Entry content for add/update, or the new goal for action=add with field=goal"},
				"id":     {Type: "string", Description: "Entry id for remove/update/get (workspace path or record value where applicable)"},
			},
			Required: []string{"action"},
		},
		// ReadKnowledge used to live here: a tool that fetched one knowledge
		// entry by id from the in-memory index. It is gone with the index —
		// knowledge is read with Read/Grep/Glob at a path, and the pointer
		// block in internal/knowledge/pointer.go tells the model where those
		// paths are. See docs/configuration/knowledge.md.
		// Mirrors (*DefineTool).Parameters() in define_tool.go. The schema is
		// restated rather than derived because Parameters() builds a generic
		// map[string]any while this map is typed; the guard test asserts the
		// two agree on the parts that matter (names, required set, enums).
		"Config": {
			Name: "Config", Type: "object",
			Description: "Read the configuration this runtime is currently serving: the Flow graph (entry, bindings, " +
				"can_activate edges), each Team's calls and inputs, and each Agent's system prompt, model and tools. " +
				"Sections are optional; asking for none returns the Flow graph only, because that is the smallest " +
				"answer that still explains where a turn can go. This is the published snapshot, not the files on " +
				"disk: overrides from settings.json and bindings added by the engine are already applied.",
			Properties: map[string]types.JSONProperty{
				"section": {Type: "string", Enum: []string{"flow", "teams", "agents", "models", "all"},
					Description: "Which section to return. flow = the graph and its edges; teams = call definitions and inputs; " +
						"agents = system prompt text, model and tools; models = the registry overview without credentials; " +
						"all = every section in one response. Default flow."},
				"name": {Type: "string",
					Description: "Optional binding or Agent name. When set, only that entry is returned for teams/agents."},
			},
		},
		"Record": {
			Name: "Record", Type: "object",
			Description: "Read what already happened in this conversation: the ordered event timeline " +
				"(turn start/end, team turns with their next action, agent turns, tool calls) and the " +
				"Flow-scope records that were published. Use it to answer \"why did the last turn stop " +
				"where it did\" before changing any configuration. For the session the caller is part of " +
				"it returns the timeline; for another session id it returns only each turn's terminal " +
				"facts, so a thread found in the logs can be followed without reading that session's " +
				"raw output. Pass record=<name> to return one flow record in full: the copy rendered " +
				"into the conversation truncates long Data fields, this one does not.",
			Properties: map[string]types.JSONProperty{
				"layer": {Type: "string", Enum: []string{"all", "flow", "team", "agent", "trace"},
					Description: "Which layer to report. flow = turn and team-turn events (where the work went); " +
						"team = agent turns and command turns (who ran); agent = model responses and tool calls " +
						"(what was tried); trace = the same events paired into spans with durations, which is how " +
						"you answer where the time went; all = every layer. Default all."},
				"limit": {Type: "integer",
					Description: "How many of the most recent events to return. Default 40, maximum 200."},
				"session_id": {Type: "string",
					Description: "Optional. The current session returns its timeline. Another session id returns only its turns' terminal facts (turn_id, input, stop_reason, awaiting, reply) — enough to follow an id found with Logs(scope=all); its event timeline stays out of reach."},
				"record": {Type: "string",
					Description: "Optional. Return this flow record's full Data instead of the event timeline (e.g. AnalysisReport). The copy rendered into the conversation truncates Data; this one does not."},
				"revision": {Type: "integer",
					Description: "Optional, with record: pick this revision instead of the latest one."},
			},
		},
		"Logs": {
			Name: "Logs", Type: "object",
			Description: "Read the engine's own log for one day and filter it: by level, by this conversation's " +
				"session id, or by a substring. The log carries what the event stream does not — transport " +
				"errors, retries, compaction, budget checks — so it is where a failure that never became a " +
				"turn event shows up. Defaults to the current session; scope=all widens it to every session " +
				"in this workspace, which is what a periodic review wants.",
			Properties: map[string]types.JSONProperty{
				"date": {Type: "string",
					Description: "Day to read as YYYY-MM-DD. Default: today. Logs are split by day, not by session."},
				"scope": {Type: "string", Enum: []string{"session", "all"},
					Description: "session = only lines carrying this conversation's flow_session_id (the default); " +
						"all = every session in this workspace, for a periodic review."},
				"session_id": {Type: "string",
					Description: "Optional; must be the current session when set. Present so a caller that already has the id can pass it."},
				"level": {Type: "string", Enum: []string{"debug", "info", "warn", "error"},
					Description: "Minimum level to include. Default info: debug lines exist only when the workspace asked for debug logging."},
				"span_id": {Type: "string",
					Description: "Only lines written inside this span. A span id is what Record(layer=trace) and " +
						"GET /api/sessions/{id}/trace report as a span's id, so this is how one line of a log is tied " +
						"to the unit of work it happened in."},
				"contains": {Type: "string",
					Description: "Only lines whose raw text contains this substring, case-insensitive."},
				"limit": {Type: "integer",
					Description: "How many of the most recent matching lines to return. Default 100, maximum 500."},
			},
		},
		"Notify": {
			Name: "Notify", Type: "object",
			Description: "Send one IM message now, using the credentials in .agents/settings.json im[] (the same entries heron --im uses; values support ${ENV}). " +
				"The target (to) must appear in that im[] entry's allow list, which is the outbound allowlist as well as the inbound one; " +
				"otherwise the call is refused before any network request. platform is feishu or wecom; chat_type defaults to group; " +
				"instance is only needed when several im[] entries share the platform. " +
				"Shares the sending implementation with `heron notify send`; unlike the CLI it runs inside this turn and returns " +
				"JSON with instance, chat and, when the platform returns one, message_id (wecom proactive sends have none). " +
				"Sharing a bot with a running `heron --im` process competes for the same long connection (wecom especially).",
			Properties: map[string]types.JSONProperty{
				"platform": {Type: "string", Enum: []string{"feishu", "wecom"},
					Description: "IM platform: feishu or wecom. Credentials come from the matching .agents/settings.json im[] entry."},
				"to": {Type: "string",
					Description: "Target chat/group id. Must appear in that im[] entry's allow list (allow is also the outbound allowlist)."},
				"text": {Type: "string",
					Description: "Message text to send. Must be non-empty."},
				"chat_type": {Type: "string", Enum: []string{"group", "single"},
					Description: "Chat type: group (default) or single. Any other value is a parameter error."},
				"instance": {Type: "string",
					Description: "Optional instance id (IMConfig.InstanceID(), e.g. wecom:1a2b3c4d). Required when several im[] entries share the platform."},
			},
			Required: []string{"platform", "to", "text"},
		},
		"Knowledge": {
			Name: "Knowledge", Type: "object",
			Description: "Read, distill and curate the workspace knowledge wiki. " +
				"action=learn distills events added since the last checkpoint for one session (session_id) or every session " +
				"into structured Markdown pages under .agents/knowledge/<topic>/, overwriting an existing page when a matching one exists. " +
				"action=gc archives active pages whose expires_at has passed. " +
				"action=list returns page metadata filtered by scope, kind, topic, tag, status and a result limit. " +
				"action=find ranks question clusters (topics) for a free-text query by how many of the query's terms each cluster covers, " +
				"returning the best few clusters with their top entries. " +
				"action=read returns one page (id or topic/id) with transclusions ![[...]] expanded plus its links and backlinks; " +
				"pass a bare topic slug as id to read that topic's cluster page (question, phrasings, covered sub-questions, entries). " +
				"action=links returns a page's outbound links and backlinks. action=graph returns the link graph induced by the filters. " +
				"action=tags lists tags with counts. action=reindex rebuilds the derived search/link index from files. " +
				"action=curate asks the summary model to review page metadata and propose archive/merge operations; it only " +
				"plans unless apply=true. Returns a JSON report.",
			Properties: map[string]types.JSONProperty{
				"action": {Type: "string", Enum: []string{"learn", "gc", "list", "find", "read", "links", "graph", "tags", "reindex", "curate"},
					Description: "learn = distill new events into knowledge pages; gc = archive pages whose expires_at has passed; " +
						"list = return page metadata; find = rank question clusters for a query; read = read one page (or a topic's cluster page) with transclusions expanded and links; " +
						"links = outbound links and backlinks; graph = link graph; tags = tag counts; reindex = rebuild the derived index; curate = propose archive/merge operations."},
				"session_id": {Type: "string",
					Description: "Optional for learn: one session id to distill. Omit to distill every session in this workspace."},
				"model": {Type: "string",
					Description: "Optional summary/curation model name. Omit to use the configured summary model or the default model."},
				"scope": {Type: "string", Enum: []string{"flow", "team", "agent"},
					Description: "Optional scope filter for list, find, graph and curate."},
				"kind": {Type: "string", Enum: []string{"fact", "rule", "preference", "procedure", "decision", "lesson"},
					Description: "Optional kind filter for list, find, graph and curate."},
				"topic": {Type: "string",
					Description: "Optional topic slug filter for list, find, graph and curate."},
				"tag": {Type: "string",
					Description: "Optional tag slug filter for list, find, graph and curate."},
				"id": {Type: "string",
					Description: "Page id or topic/id, or a bare topic slug to read that topic's cluster page. Required for read and links."},
				"query": {Type: "string",
					Description: "Required for find: free-text question, matched against entry content and cluster phrasings. Optional for list."},
				"status": {Type: "string", Enum: []string{"active", "archived", "all"},
					Description: "Optional status filter for list; default active."},
				"limit": {Type: "integer",
					Description: "Optional maximum returned by list or find (default 50 entries / 5 clusters) or graph (maximum 200 entries / 1000 nodes)."},
				"apply": {Type: "boolean",
					Description: "For curate: apply the validated operations. Default false returns the plan only."},
			},
			Required: []string{"action"},
		},
		"Define": {
			Name: "Define", Type: "object",
			Description: "Create or update this engine's definitions and hot settings from a spec. " +
				"The definitions are written, validated and published immediately, but they take effect on the NEXT turn — " +
				"nothing already scheduled in the current turn can be retargeted to them. " +
				"action=create_agent writes one agent definition only: it is NOT added to any team and NOT bound into the flow, " +
				"so an agent created this way is valid but never scheduled until a create_team call references it. " +
				"action=create_team writes one team definition, creates any agent its calls reference but the tree does not have, " +
				"and binds the team into the flow when spec.bind is present. " +
				"action=create_cron writes one scheduled turn definition under .agents/crons (expr in six fields, prompt required); " +
				"it does not touch any team or flow binding. " +
				"action=create_skill writes .agents/skills/<name>/SKILL.md (name required; description, tools, allowed_tools, scripts, body, body_edits, optional files map relative skill-dir path -> content). " +
				"action=create_rule writes .agents/rules/<id>.md, or .agents/agents/<agent>/rules/<id>.md when spec.agent is set (id required; content, body_edits, scope, paths). " +
				"action=update_settings patches .agents/settings.json hot sections only: runtime, knowledge, permissions, agents, tools.restricted_bash_phrases — " +
				"other sections (permission_mode, server, logging, web, mcp, env, im, tools.bash/image/judge/speech/repl) need a restart and are rejected; " +
				"mode is not used by update_settings; objects merge by key and lists/scalars replace wholesale; unmentioned keys are kept. " +
				"mode=create fails if the target already exists; mode=upsert merges the spec into the existing definition " +
				"(nested objects merge by key; lists such as tools.builtin, skills, knowledge and rules are replaced wholesale; " +
				"body is replaced wholesale; omitted fields are preserved). " +
				"On mode=upsert, spec.body_edits ([{old_text, new_text}]) — or spec.body_edits on a rule's content — applies exact unique replacements to the existing body " +
				"instead of resending it, and cannot be combined with spec.body. " +
				"Delete actions: delete_agent, delete_team, delete_cron, delete_skill, delete_rule and unbind_team. " +
				"Each takes spec.name (or spec.id) and no mode; unbind_team's spec.id is the flow binding key, and delete_rule may also pass spec.agent for an agent-private rule. " +
				"Deletion cascades: references to the removed definition are cleaned up in the files that pointed at it (team calls referencing the agent, flow bindings for the team, " +
				"agent skills/rules lists, crons on an unbound team, settings.json agent overrides) so the config tree stays loadable. " +
				"Built-in definitions and the flow entry binding cannot be deleted.",
			Properties: map[string]types.JSONProperty{
				"action": {Type: "string", Enum: []string{"create_agent", "create_team", "create_cron", "create_skill", "create_rule", "update_settings", "delete_agent", "delete_team", "delete_cron", "delete_skill", "delete_rule", "unbind_team"}, Description: "What to do: create_agent writes one agent definition, create_team writes one team definition (plus the agents its calls need, plus its flow binding), create_cron writes one cron schedule definition, create_skill writes one skill definition, create_rule writes one rule definition, update_settings patches the hot sections of .agents/settings.json; delete_agent/delete_team/delete_cron/delete_skill/delete_rule delete one definition (cascading the references to it), unbind_team removes one flow binding (spec.id is the binding key) without deleting the team definition"},
				"mode":   {Type: "string", Enum: []string{"create", "upsert"}, Description: "create (default) fails if the name already exists; upsert merges the spec into the existing definition, preserving omitted fields"},
				"template": {Type: "string", Description: "Optional built-in template to start from. Valid names: " +
					strings.Join(definitions.TemplateNames(), ", ") +
					". Omit for the built-in default shape."},
				"spec": {Type: "object", Description: "The definition content. " +
					"create_agent: name (required), persona.role/persona.goal/persona.backstory, model, " +
					"tools.builtin (list), skills (list), knowledge (list), rules (list), loop, hitl, body (the system prompt markdown), " +
					"body_edits (upsert only: list of {old_text, new_text} applied in order to the existing body; each old_text must match exactly once; cannot be combined with body). " +
					"create_team: id (required), goal, state, output, " +
					"calls (map of callName -> {type, agent, responsibility, depends_on, output}), " +
					"agent_specs (map of agentID -> agent spec, for agents created alongside the team), " +
					"bind ({key, can_activate, depends_on, inputs, on_proceed}) to wire the team into the current flow. " +
					"create_cron: expr (required, six fields second minute hour day-of-month month day-of-week), " +
					"prompt (required, the task text for each fired turn), optional id, tz, team, enabled. " +
					"create_skill: name (required), description, tools (list), allowed_tools, scripts (list, relative to the skill directory and existing), " +
					"body (the skill markdown), body_edits (upsert only: same {old_text, new_text} semantics as agent body), " +
					"optional files (map of path relative to the skill directory -> file content, e.g. scripts/run.sh). " +
					"create_rule: id (required), content (the rule markdown), body_edits (upsert only: same semantics on content), " +
					"scope ({type: all|team|agents, teams, agents}), paths (list of workspace-relative patterns; an absolute or malformed pattern is rejected), " +
					"optional agent (write to .agents/agents/<agent>/rules/<id>.md instead of .agents/rules/<id>.md). " +
					"update_settings: a patch object of hot sections only — runtime, knowledge, permissions, agents, tools.restricted_bash_phrases; " +
					"objects merge by key, lists and scalars replace wholesale, unmentioned keys are kept; " +
					"any other section needs a restart and is rejected with an error saying so. " +
					"delete_agent/delete_team/delete_cron/delete_skill/delete_rule: name (or id) of the definition to delete; no other fields. " +
					"unbind_team: id (or name) is the flow binding key to remove; the team definition itself is kept. " +
					"Deletion cascades to references in other files and never touches built-in definitions or the flow entry binding. " +
					"name and id are interchangeable."},
			},
			Required: []string{"action", "spec"},
		},
		// The opt-in tools. Each is registered by internal/app only when its
		// settings section enables it, so an agent that does not declare it never
		// sees it either way; but registering without an entry here makes the tool
		// invisible with no symptom at all, which is exactly the failure this map
		// was warned about above. Mirrors Parameters() in image.go, judge.go and
		// speech.go — TestBuildToolSchemasCoversOptInTools keeps them in step.
		"Image": {
			Name: "Image", Type: "object",
			Description: "用配置的图像模型生成或编辑图片，返回保存路径。" +
				"生成的是文件，模型看不到画面内容；想看图用 Read 打开路径。",
			Properties: map[string]types.JSONProperty{
				"prompt":      {Type: "string", Description: "想要的画面或修改说明"},
				"action":      {Type: "string", Enum: []string{"generate", "edit"}, Description: "generate 生成新图（默认），edit 修改 source 指向的图片"},
				"source":      {Type: "string", Description: "action=edit 时的源图路径（相对工作区）"},
				"size":        {Type: "string", Description: "尺寸，如 1024x1024；默认取值见配置"},
				"quality":     {Type: "string", Enum: []string{"low", "medium", "high"}, Description: "low / medium / high，留空用服务商默认"},
				"output_path": {Type: "string", Description: "保存路径（相对工作区）；留空则写入 .agents/data/media/"},
			},
			Required: []string{"prompt"},
		},
		"Judge": {
			Name: "Judge", Type: "object",
			Description: "用配置的判定模型问一个能直接分支的结论（是/否、多选一、评分）。" +
				"它不生成解释，也改变不了下一个执行者是谁：需要流程分支时用 classify call + on_proceed.from_record。",
			Properties: map[string]types.JSONProperty{
				"state": {Type: "string", Description: "被判断的上下文：现象、证据、已知条件。判定模型只看这一段"},
				"questions": {Type: "array", Description: "要判定的问题，1 到 8 个。每项是 {id, type, instructions}：" +
					"id 是答案的键名（verdict_from 引用它），type 取 noul（是/否，默认）、choice（多选一，需 options）、" +
					"score（评分，需 levels 从低到高），instructions 说清要判什么、不要描述输出格式"},
				"verdict_from": {Type: "string", Description: "多个问题时指定用哪个问题的答案作为结论"},
			},
			Required: []string{"state", "questions"},
		},
		"Speech": {
			Name: "Speech", Type: "object",
			Description: "把文本合成语音并保存到工作区，返回音频文件路径。" +
				"生成的是文件，模型自己听不到内容；音频进上下文没有意义。",
			Properties: map[string]types.JSONProperty{
				"text":        {Type: "string", Description: "要合成的文本"},
				"voice":       {Type: "string", Description: "音色：openai 是名字（alloy/nova/…），elevenlabs 是 voice id；留空用配置里的"},
				"format":      {Type: "string", Description: "mp3 / wav / opus 等；留空用配置里的"},
				"speed":       {Type: "number", Description: "语速，0.25–4.0；留空用服务商默认"},
				"output_path": {Type: "string", Description: "保存路径（相对工作区）；留空写 .agents/data/media/"},
			},
			Required: []string{"text"},
		},
	}

	// Script is registered only when a describer is wired. The describer is what
	// carries the per-session catalog, so without it the tool would be an empty
	// promise: a code box with no list of callable tools.
	if t.scriptDescriber != nil {
		codeDescription := t.scriptDescriber(scriptVisibleTools(agent, t.deniedToolsFor(ctx)))
		// MCP tools are sandbox-only under the default hybrid surface, so the
		// REPL catalog is the one place the model learns their names and shapes.
		if t.mcpTools != nil && len(agent.Tools.MCP) > 0 {
			var lines []string
			for _, schema := range t.mcpTools.ToolSchemas(agent.Tools.MCP) {
				name := strings.TrimSpace(schema.Name)
				if name == "" {
					continue
				}
				if _, hidden := withheld[name]; hidden {
					continue
				}
				args := make([]string, 0, len(schema.Properties))
				for key := range schema.Properties {
					args = append(args, key)
				}
				sort.Strings(args)
				desc := strings.TrimSpace(schema.Description)
				if len(desc) > 200 {
					desc = desc[:200] + "…"
				}
				line := "- tools." + name + "({"
				if len(args) > 0 {
					line += strings.Join(args, ", ")
					line += "}): "
				} else {
					line += "}): "
				}
				line += desc
				lines = append(lines, line)
			}
			if len(lines) > 0 {
				codeDescription += "\n\nMCP tools callable inside this program:\n" + strings.Join(lines, "\n")
			}
		}
		builtinSchemas[ScriptToolName] = types.JSONSchema{
			Name: ScriptToolName, Type: "object",
			Description: "Run a JavaScript program that calls this session's tools synchronously. " +
				"Direct tools are also available in this session: call them directly for one-off or independent steps (several read-only calls can be issued in one response and run concurrently). " +
				"Use REPL for related multi-step work — the same operation over many items, loops, filtering/aggregation, or steps depending on earlier program results. " +
				"Intermediate results stay inside the program; only the returned value and console output come back.",
			Properties: map[string]types.JSONProperty{
				"code": {Type: "string", Description: codeDescription},
				"timeout_ms": {Type: "integer", Description: "Compute budget in milliseconds. Tool calls do not count against it. " +
					"Default 300000, max 1800000."},
			},
			Required: []string{"code"},
		}
	}

	// tools.direct narrows what is injected: a tool the definition moves into the
	// sandbox is still callable, just not from the conversation layer. Iterating
	// InjectedBuiltin() rather than Builtin() is what keeps the model from being
	// offered both a direct call and a program that reaches the same tool.
	toolNames := append([]string(nil), agent.Tools.InjectedBuiltin()...)
	sort.Strings(toolNames)
	seen := make(map[string]struct{}, len(toolNames))
	for _, toolName := range toolNames {
		if _, ok := seen[toolName]; ok {
			continue
		}
		seen[toolName] = struct{}{}
		// A withheld tool is skipped exactly like an unknown one: the model is
		// told nothing about it. The reason it was withheld is not added to the
		// schema — a schema has no place to carry it and the model cannot act
		// on it; the policy layer reports it if the model asks anyway.
		if _, hidden := withheld[toolName]; hidden {
			continue
		}
		if schema, ok := builtinSchemas[toolName]; ok {
			schemas = append(schemas, schema)
		}
	}
	// Keep visibility in step with execution: Collect is granted to any agent
	// that can Team or Spawn (see executeToolCalls), so the schema has to be
	// advertised too. Advertising without allowing was the original bug; here
	// the risk is the mirror image — allowing without advertising leaves the
	// model copying a call it never learned the parameters for.
	if _, teams := seen[TeamToolName]; teams {
		if _, already := seen["Collect"]; !already {
			seen["Collect"] = struct{}{}
			schemas = append(schemas, builtinSchemas["Collect"])
		}
	}
	if _, spawns := seen["Spawn"]; spawns {
		if _, already := seen["Collect"]; !already {
			seen["Collect"] = struct{}{}
			schemas = append(schemas, builtinSchemas["Collect"])
		}
	}
	// MCP tools are the second half of the same visibility contract as
	// builtinSchemas, and the reason it is stated again here: registering a
	// server and forgetting this loop has no symptom at all. The server
	// connects, tools/list succeeds, the executor can dispatch the tool — and
	// the model is never told the tool exists, so it never calls it. Every
	// test that exercises the adapter directly still passes, because the
	// adapter is genuinely wired; only the model's view is missing.
	//
	// Only names the agent declares are advertised, which is what tools.mcp
	// means: an agent that does not list a server's tools does not get them,
	// exactly as with builtin. Withheld names are dropped for the same reason
	// they are dropped above — a tool the policy layer will refuse has no
	// place in the schema.
	// Custom tools: registered and executable, but with no hand-written schema
	// entry, so the schema has to come from the Tool itself.
	if provider, ok := t.toolExecutor.(ToolSchemaProvider); ok && len(agent.Tools.Custom) > 0 {
		for _, toolName := range agent.Tools.Custom {
			if _, hidden := withheld[toolName]; hidden {
				continue
			}
			if _, dup := seen[toolName]; dup {
				continue
			}
			if schema, ok := provider.ToolSchema(toolName); ok && schema.Name != "" {
				seen[toolName] = struct{}{}
				schemas = append(schemas, schema)
			}
		}
	}
	mcpAdvertised := false
	// Default (hybrid) surface keeps MCP tools out of the top-level schema: they
	// live in the REPL catalog so a growing MCP tool set does not inflate every
	// request. Legacy definitions that explicitly set tools.direct keep MCP
	// tools advertised at the top level as before.
	if len(agent.Tools.Direct) > 0 && t.mcpTools != nil && len(agent.Tools.MCP) > 0 {
		for _, schema := range t.mcpTools.ToolSchemas(agent.Tools.MCP) {
			if schema.Name == "" {
				continue
			}
			if _, dup := seen[schema.Name]; dup {
				// A builtin already claimed the name; the builtin wins because
				// its Parameters() is the schema the executor validates
				// against.
				continue
			}
			if _, hidden := withheld[schema.Name]; hidden {
				continue
			}
			seen[schema.Name] = struct{}{}
			schemas = append(schemas, schema)
			mcpAdvertised = true
		}
	}
	// A long-running MCP call yields a task handle that the model collects with
	// Collect; the schema travels with the capability the same way it does for
	// Team and Spawn.
	if mcpAdvertised {
		if _, already := seen["Collect"]; !already {
			seen["Collect"] = struct{}{}
			schemas = append(schemas, builtinSchemas["Collect"])
		}
	}
	// A Team may hand work only to the targets its Flow binding declares. That
	// is a property of where the Team sits in the Flow, not of its Agent
	// definition: the same Agent is granted different reach in different Flows.
	// Projecting it into the schema keeps the list in configuration instead of
	// in a prompt that goes stale.
	if identity := spawnIdentityFromContext(ctx); identity != nil && len(identity.req.AllowedTeams) > 0 {
		allowed := append([]string(nil), identity.req.AllowedTeams...)
		for index := range schemas {
			if schemas[index].Name != TeamToolName {
				continue
			}
			if param, ok := schemas[index].Properties["subagent_type"]; ok {
				param.Enum = allowed
				schemas[index].Properties["subagent_type"] = param
			}
		}
	}
	// A structured Agent submits its result through a tool whose parameters are
	// the schema itself, so the fields arrive as tool arguments instead of as a
	// JSON envelope written inside a prose answer.
	if schema, ok := structuredSubmitSchema(agent.Structured); ok {
		if _, hidden := withheld[StructuredSubmitTool]; !hidden {
			if _, dup := seen[StructuredSubmitTool]; !dup {
				seen[StructuredSubmitTool] = struct{}{}
				schemas = append(schemas, schema)
			}
		}
	}
	return schemas
}

// toolRequiresHumanAnswer reports whether a tool is listed in hitl.require.
func toolRequiresHumanAnswer(hitl *types.HITLConfig, tool string) bool {
	if hitl == nil {
		return false
	}
	for _, name := range hitl.Require {
		if name == tool {
			return true
		}
	}
	return false
}
