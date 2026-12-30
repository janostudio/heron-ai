# Architecture

Heron is a multi-agent orchestration engine with a three-layer orchestration
model. `Call` is a Team execution item, not an additional orchestration layer.

## Design stance

The three-layer shape is not the only way to build this; these are the
constraints the tree is built to keep.

**Orchestration is the artifact and the loop stays small.** A Flow is a YAML
file: which Team runs, what it receives, where its output goes. Changing the
shape of a pipeline is a config edit, and a finished run can be re-read,
diffed and replayed from plain files.

**A conclusion carries its evidence.** Everything that crosses a Team or call
boundary is a `SharedRecord` envelope (`pkg/types/record.go`): `kind` / `name` /
`summary` / `data`, a `producer` ref resolved down to the call turn, a `basis`
list of `BasisRef` (workspace path + revision + line range + excerpt, or the
source turn and tool call), a `revision` and a `status`. The envelope is
append-only: a retracted conclusion is republished as `invalidated`, a
`superseded` version no longer counts as current, and a `pending` record marks a
progress line rather than an answer — a consumer must not read it as one.
Flow-scope records are additionally appended to `evidence.jsonl`
(`internal/storage/evidence.go`), so the conclusions of a finished run stay
auditable. The engine owns the envelope and the status machine; it does not
police the content. A deployment that wants "no record, no claim" writes that as
a contract — the schema-gate pattern is in
`builtin/skills/heron-ai-config/references/roles.md`.

**Collaboration is contracted, not negotiated.** An Agent reaches another Team
only through the `Team` / `ListTeams` / `Spawn` tools and the Flow's
`can_activate`; a dispatch names the records it carries (`records: [...]`), and
the producing Team's `output.description` tells the consumer how to read them.
There is no `handoffs` field and no runtime peer negotiation: who dispatches to
whom stays in configuration, which is what keeps the delegation readable,
diffable and replayable. A peer-to-peer swarm is not expressible in this model
today — see ROADMAP.

**The harness is itself configuration.** `Define` writes `.agents/` through a
staged tree, loader validation, a commit and a reload, under a cross-process
lock (see Configuration Lifecycle below), so an Agent can change its own
definition without a human editing files. `heron eval` runs a workspace's
configuration through `heron --json-rpc` and judges it with deterministic
checks: the harness measuring itself. `heron knowledge` distills finished
sessions into Markdown entries: the harness remembering. All three exist; the
loop that would connect them (evaluate, rewrite, re-evaluate) is not built yet.

## Runtime Model

```
Flow (signal routing)
  └── Team (Call scheduling)
        ├── Call → Agent
        │          └── AgentTurn (LLM + tool loop)
        ├── Call → Shell Command
        └── Call → Webhook
```

| Layer | Description | Has LLM? |
|-------|------------|----------|
| **Flow** | Complete orchestration graph and routing | No |
| **Team** | Schedules dependent or parallel Calls | No |
| **Call** | One Agent, Command, or Webhook execution | Depends on type |
| **AgentTurn** | One Agent LLM/tool loop | **Yes** |

## Package Structure

`cmd/server` is the only binary. `pkg/types` is the shared vocabulary;
everything else is `internal/`, grouped by the job it does.

```
heron-ai/
├── cmd/server/          # CLI entry point: flags, subcommands, HTTP handlers
├── pkg/types/           # Shared types and interfaces (the import boundary)
├── builtin/skills/      # Skills compiled into the binary (read via heron:// paths)
├── examples/            # Complete .agents/ trees, loaded by CI
└── internal/
```

| Package | Responsibility |
|---|---|
| `runtime/flow` | FlowSession / FlowTurn lifecycle, routing, mailbox dispatch, task ledger, record selection, recovery, cron scheduling (leader lock, claim, per-cron session) |
| `runtime/team` | TeamTurn scheduling, call batching, per-call record inputs, spawn insertion |
| `runtime/call` | Agent / Command / Webhook / Classify executors, durable tool tasks |
| `agent` | One AgentTurn: LLM/tool loop, tool schemas, prompt assembly hooks, guardrail, signal parser, HITL, structured output, spawn handling |
| `agentstore` | Spawned-call insertion, per-agent-instance state locks, call record registry |
| `prompt` | Builtin prompt fragments and prompt provenance |
| `model` | Provider abstraction (`openai_chat`, `anthropic_messages`), profile defaults, fallback router |
| `tool` | Tool registry, executor, builtin tools, Bash policy, path scope |
| `skill` | Skill registry, loader, and the injector that renders a skill index (name, purpose, path) and grants each declared skill's tools; bodies are read on demand, only pathless skills are inlined |
| `knowledge` | Markdown knowledge wiki (topics, tags, `[[links]]`, `![[transclusions]]`, generated indexes), derived SQLite search/link index, knowledge pointer, learn progress and summarizer (agentic search; no injector) |
| `state` | Session state snapshots (`state.md`) plus per-agent-instance state blocks under `.agents/data/sessions/<fs_id>/agent-state/<instance>/<agent>/` |
| `storage` | File store and run-state persistence (append-only JSONL) |
| `logging` | Rotating execution log (one of the fact sources) |
| `config` | Config loader: flows / teams / agents / skills / rules / settings / models |
| `definitions` | Definition merge, templates, validation and writing (backs the `Define` tool) |
| `teamspkg` | Team package manifest, dependency closure and compatibility checks |
| `view` | TUI (bubbletea), HTTP handler, SSE, session picker |
| `app` | Runtime wiring: builds and connects everything above for a run |
| `mcp` | MCP client (stdio + http; `sse` is unsupported and rejected at startup) |
| `media` | Multimedia content blocks and attachment store |
| `workspace` | Execution backend: local process or remote SSH, with path restriction |
| `osenv` | Merges `settings.json` `env` into every subprocess environment |
| `sessionlist` | Session list, history and chat-event search backed by a derived SQLite index (`.agents/data/session-index/sessions.db`) over the JSONL logs |
| `eval` | Correlation IDs and fact derivation; consumed by the Web record view (`/api/sessions/{id}/record`), not surfaced in CLI/TUI |
| `evalrun` | Eval case loading, workspace preparation, model mock observation and result reporting |
| `decision` | Decision-model client for `classify` calls (yes/no, choice, score) |
| `flowtarget` | Splits the optional `@team` prefix from user messages (shared by terminal, HTTP, JSON-RPC) |
| `metrics` | Process-local counters and `GET /metrics` text rendering |
| `trace` | Trace ID propagation helpers |
| `searchtext` | Query/text tokenisation shared by search surfaces |
| `tool/script` | REPL script runtime: execution engine, sandboxed bindings, permission pauses |
| `transport/im` | IM transport core, platform adapters (Feishu / WeCom), rendering |
| `extension` | Extension registry (registration only; no script runtime is bundled) |
| `slotyield` | Context-carried callback letting a running task yield its instance slot to the next queued task |

Two of these are easy to misread:

- `agentstore` does not store agents. It writes the synthetic call that makes a
  spawned child join the parent's Team DAG.
- `extension` is a registry, not a plugin runtime. Nothing in the engine loads
  Lua or WASM; a tool that is not builtin or MCP-backed has to be registered in
  `internal/app`.

## Where things live

| What | Path | Notes |
|---|---|---|
| Configuration | `.agents/` | Resolved relative to the process cwd, never upward |
| Session events | `.agents/data/sessions/<fs_id>/{flow,team,agent}.jsonl` | One append-only log split by producing layer |
| Flow-scope records | `.agents/data/sessions/<fs_id>/evidence.jsonl` | Appears once a Flow-scope record is published |
| State snapshots | `.agents/data/sessions/<fs_id>/teams/…/state.md` | Human-readable, **never injected**: only a stable pointer reaches the prompt and the `State` tool reads the snapshot on demand |
| Execution log | `.agents/data/logs/YYYY-MM-DD.log` | JSON lines; `debug` adds request usage |
| Session temp dir | `.agents/data/sessions/<fs_id>/tmp/` | Per-session temporary directory for intermediate files (`$HERON_TMP_DIR`); removed when the session is archived |
| Installed Team packages | `.agents/_teams/<scope>/` | Scanned in addition to `.agents/` |

The data directory is fixed; `settings.json` has no key that moves it.

## Configuration Lifecycle

The active definitions tree is published by `types.DefinitionStore` and read
per turn: a FlowTurn takes one `Snapshot()` at its start, a TeamTurn takes one
for its agents/skills/rules, and a TurnLoop pins its permission policy for the
turn. Reload publishes a fresh tree and runs the store's `OnChange` callbacks
outside the publish lock.

The only hot-reload entry point is the `Define` tool: its actions
(`create_agent`, `create_team`, `create_cron`, `create_skill`,
`create_rule`, `update_settings`, and the removals `delete_agent`,
`delete_team`, `delete_cron`, `delete_skill`, `delete_rule`, `unbind_team`)
write through `internal/definitions`
(staging tree → real loader validation → commit → reload) under a cross-process
write lock, so a failed change never touches the tree and two processes on one
workspace cannot overwrite each other. `update_settings` accepts only the hot
`settings.json` sections (`runtime`, `knowledge`, `permissions`, `agents`,
`tools.restricted_bash_phrases`); the remaining sections (including
`permission_mode`), `models.json` and manual edits to `.agents/` need a restart. File tools refuse writes to the
Define-owned config paths and `models.json`.

## Signal Routing

Agent Calls produce signals that control Flow execution:

| Signal | Effect |
|--------|--------|
| `continue` | Proceed with the next orchestration step |
| `wait_input` | Same as `continue`. The marker no longer selects a route: a finished turn always leaves the session `idle`, so "wait for the user" is the end of the turn, not a separate signal (`internal/agent/signal.go:23-28`) |
| `goal_achieved` | Same as `continue` (same code path) |
| `goal_failed` | End the turn as failed; the session stays continuable |
| `goal_impossible` | End the turn as failed; the session stays continuable |

The runtime's own route set is wider than what the model can emit: `proceed` /
`return` / `coordinate` / `activate` / `fail` / `wait_tool` / `wait_approval`
(`pkg/types/turn.go`). The last two are set by the runtime for an async Tool
task and for a HITL gate; the model cannot produce them.

Session lifecycle is a runtime decision: every turn, including a failed one,
leaves the FlowSession continuable, and Flow configuration (`on_proceed`)
may only choose orchestration actions (`proceed` / `return` / `coordinate` /
`activate` / `fail`). A failure is reported on that turn's result (its `error`,
plus the turn's own failed status); the session itself goes back to `idle`, so a
failed turn never turns the conversation into a dead session.

## Agent Capabilities

Each agent can be configured with:

- **Persona**: Role, goal, backstory
- **Tools**: Builtin tool schemas are declared in `internal/agent/tool_schemas.go`
  (`builtinSchemas`) — Read, Write, Bash, WebSearch, WebFetch, CodeNav,
  AskUserQuestion, Grep, Glob, TodoWrite, TodoRead, Spawn, ListTeams, Team,
  TeamSession, Collect, ScheduleWakeup, CancelWakeup, State, Define, Knowledge. An agent
  only gets the subset listed in its `tools.builtin` (all of it is injected as a
  direct call); a name that is registered but missing from `builtinSchemas` runs
  but stays invisible to the model. MCP tools are sandbox-only: they stay out of
  the top-level schema and are called inside a `REPL` program. Two tools are
  conditional: `REPL` is injected automatically when `settings.json` sets
  `tools.repl.enabled` and the agent has a scriptable tool or an MCP tool; and
  `ScheduleWakeup` /
  `CancelWakeup` only exist under `--serve`, the one mode whose process
  outlives its turns. `REPL` has no permission settings of its own: a program is
  bound to the tools its Agent may call, minus the tools the runtime's
  `permissions` section denies. A step that needs approval pauses the program — the
  sandbox stops the VM, the turn parks, and the resumed run replays the finished
  steps and executes the approved one (`internal/agent/policy.go`,
  `internal/agent/script_gate.go`, `internal/tool/script/pause.go`).
  `WebSearch` and `WebFetch` additionally read their data source from the `web`
  section of `.agents/settings.json` — the provider defaults to `duckduckgo`
  (keyless, search only); `tinyfish`, `brave` and `tavily` need an `api_key`
  and fail closed without one, while `direct` fetches locally. See
  `docs/configuration/settings.md` and `docs/configuration/agent.md`.
- **Skills**: Packaged tool + prompt combinations. The injector appends a skill
  index (name, purpose, path) to the prompt and the model reads the body on
  demand; a skill with no known path still has its body inlined.
- **Knowledge**: Markdown entries reached by agentic search (the model uses
  `Read` / `Grep` / `Glob`; a pointer block names the directories). There is no
  engine-side index or injector.
- **Rules**: Prompt-level constraints injected under `## rules`. `type` is only
  a label in the heading; `priority` is not read.
- **Guardrails**: The checker exists in `internal/agent/guardrail.go`, but no
  Agent configuration reaches it — there is no `guardrails:` field to set.
- **Hooks**: Lifecycle event handlers
- **Structured Output**: JSON schema enforcement
- **Delegation**: an Agent reaches other Teams through the `Team` / `ListTeams` /
  `Spawn` tools and the Flow's `can_activate` bindings. There is no separate
  `handoffs` field — configuring one is silently ignored.
- **HITL**: Human-in-the-loop approval gates. What an `ask` decision covers is the
  `permissions` section's business (`settings.json`, merged with a builtin floor;
  top-level `permission_mode: "bypass"` skips approval except explicit `deny`):
  the loop only routes on `allow` / `ask` / `deny`.
  `PosturePolicy` answers which tools the posture refuses; a step that needs a human
  becomes a durable approval rather than a blocked dialog.
- **MCP**: Tools discovered from configured MCP servers, listed per agent under
  `tools.mcp`
