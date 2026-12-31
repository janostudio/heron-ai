# CLI Usage

## Commands

```bash
# HTTP server + bundled Web UI (recommended entry point)
# reads .agents/flows/default.yml from the cwd, binds 127.0.0.1:8080
heron --serve

# TUI interactive mode (what a bare `heron` does)
heron
heron --flow .agents/flows/default.yml

# Non-interactive mode
heron --prompt "Hello" --flow .agents/flows/default.yml

# Long-lived JSON-RPC over stdin/stdout
heron --json-rpc --flow .agents/flows/default.yml

# IM transport only (no HTTP port): every instance in settings.json
heron --im all --flow .agents/flows/default.yml

# HTTP and IM together; --im narrows the server to one platform
heron --serve --im wecom --flow .agents/flows/default.yml

# Resume a waiting FlowSession
heron --prompt "Continue..." --session <flow_session_id> --flow .agents/flows/default.yml

# Answer a pending approval of a parked session (the id comes from the output)
heron --approve <approval_id> --session <flow_session_id> --flow .agents/flows/default.yml
heron --deny <approval_id> --session <flow_session_id> --flow .agents/flows/default.yml

# Knowledge: learn one session (incremental). Flags must come BEFORE the id:
# `heron knowledge <id> --flow X` would silently ignore --flow.
heron knowledge --flow .agents/flows/default.yml <flow_session_id>

# Knowledge: learn all unlearned sessions (incremental).
# No flags accepted: it always uses .agents/flows/default.yml from the cwd.
heron knowledge

# Knowledge: archive expired knowledge (ExpiresAt in the past).
# `gc` takes no flags at all.
heron knowledge gc

# Knowledge: list entry metadata (id, kind, topic, scope, confidence, title, path)
heron knowledge list --scope flow --kind rule --topic payments --status active --query payment --limit 50

# Knowledge: read one page with transclusions expanded and links/backlinks
heron knowledge read <id|topic/id>

# Knowledge: outbound links + backlinks, filtered link graph, tag counts
heron knowledge links <id|topic/id>
heron knowledge graph --scope flow --topic payments --limit 200
heron knowledge tags

# Knowledge: rebuild the derived SQLite index from Markdown files
heron knowledge reindex

# Knowledge: ask the summary model for archive/merge operations
# (dry run by default; add --apply to archive the validated drops)
heron knowledge curate --flow .agents/flows/default.yml --scope flow --apply

# Teams: list local + installed teams / install / remove / export
heron teams
heron teams add <source>
heron teams remove <name>
heron teams export <team>

# Skills: list the packages built into the engine, list one, run a script
heron skill
heron skill heron-meta
heron skill heron-meta scripts/inspect.sh config

# Sessions: list and pick one to resume
heron --list

# Evaluation: validate cases, run them against this binary, read the results.
# Built into the binary; no external scripts, interpreters or environment variables.
heron eval check eval/cases
heron eval run eval/cases --model <id> --arm repl-on --epochs 1
heron eval results eval/runs --json
heron eval view eval/runs

# Notify: send one IM message with the credentials from settings.json im[]
heron notify send --platform wecom --to <chat_id> --text "deploy done"
echo "report body" | heron notify send --platform feishu --to <chat_id> --stdin

# Config: print the effective configuration snapshot as JSON
heron config show
heron config show --section agents

# Cron: list, add and remove cron definitions under .agents/crons/<id>.yml
heron cron ls
heron cron add --id daily-report --expr "0 0 9 * * *" --prompt "write the report"
heron cron rm daily-report

# Validate configuration without starting a turn
heron --check-config --flow .agents/flows/default.yml

# Version
heron --version
```

See [eval/README.md](../eval/README.md) for `heron eval` setup, configuration and result layout.

## Flag reference

| Flag | Type | Default | Meaning |
|------|------|---------|---------|
| `--flow` | string | `.agents/flows/default.yml` | Flow config path. `default.yaml` is also accepted. |
| `--prompt` | string | empty | Run one FlowTurn and exit (non-interactive). |
| `--session` | string | empty | Resume an existing FlowSession by id. **Only honoured together with `--prompt`**; the TUI branch ignores it |
| `--model` | string | empty | Override the default model from `models.json`. |
| `--log-level` | string | from `settings.json` | `debug`, `info`, `warn`, `error`. |
| `--max-rounds` | int | `0` (use config) | Default per-Agent max rounds for definitions that do not set `loop.max_rounds`. |
| `--list` | bool | false | List sessions and pick one to resume. |
| `--approve` | string | empty | Approve a pending approval by id. Requires `--session`. |
| `--deny` | string | empty | Refuse a pending approval by id. Requires `--session`. |
| `--check-config` | bool | false | Load flow/team/agent definitions and validate the `permissions` section, print each Team binding's lifecycle, exit 0 on valid. |
| `--json-rpc` | bool | false | Long-lived JSON-RPC 2.0 over stdin/stdout. |
| `--serve` | bool | false | Start HTTP server mode. |
| `--host` | string | `127.0.0.1` | Bind address for `--serve`; resolved as flag → `settings.server.host` → `127.0.0.1`. |
| `--port` | string | `8080` | Port for `--serve`; resolved as flag → `settings.server.port` → `$PORT` → `8080`. |
| `--auth-token` | string | `$HERON_SERVE_TOKEN` | Bearer token required by `--serve`; resolved as flag → `settings.server.token` → `$HERON_SERVE_TOKEN`. |
| `--exit-with-parent` | bool | false | `--serve` only: exit when the parent process goes away (use it when a supervisor started you). Also settable as `settings.server.exit_with_parent`. |
| `--im` | string | empty | Run the IM transport: `all` starts every instance in `settings.json`, or pass a platform name (`wecom`, `feishu`). Composes with `--serve`. |
| `--input-format` | string | empty | Machine input format; only `stream-json`. |
| `--output-format` | string | empty | Machine output format; only `stream-json`. |
| `--server` | string | empty | HTTP Heron server URL for `stream-json` client mode. |
| `--version` | bool | false | Print version and exit. |

Some combinations are refused at startup rather than resolved silently:

- `--list` cannot be combined with `--session` or `--prompt`.
- `--json-rpc` cannot be combined with `--prompt` or `--serve`.
- `--input-format` / `--output-format` cannot be combined with `--prompt`,
  `--serve` or `--json-rpc`; `stream-json` requires both flags, plus `--flow`
  and `--server`.

`--host`, `--port` and `--auth-token` are only meaningful with `--serve`.

A started server prints the addresses it can be reached at, plus the token when
one is configured. A wildcard bind (`0.0.0.0`, `::`) lists this machine's LAN
IPv4 addresses and loopback, since the wildcard itself is not an address you can
open. The token is printed when it comes from `--auth-token` or `settings.json`,
and when stdout is a terminal; a token that exists only in `HERON_SERVE_TOKEN`
is withheld from a redirected stdout, because that variable exists to keep it out
of process arguments and a redirected stdout ends up in a log file.

Creating a workspace is `heron init`'s job, not a side effect of running one:
every mode that needs a Flow fails with the same message when neither `--flow`,
`settings.server.flow` nor `.agents/flows/default.yml` names one, and that
message names `heron init`. A `--flow` that points at a missing file is an
error too — the engine never substitutes a preset for a path you chose.

`--im` selects IM instances, it does not enable them: a `--serve` start always
connects whatever `settings.json`'s `im` section lists, and `--im wecom` narrows
that to one platform. Without `--serve`, `--im` runs IM on its own and binds no
port. See [configuration/settings.md](./configuration/settings.md#im).

Mode selection is by precedence, not by error: `--json-rpc` → `--serve` (with an
optional `--im`) → `--im` alone → `--prompt` → `--approve` / `--deny` → TUI.

## TUI Mode

```
+----------------------------------------------------------+
|  Heron AI - blog_writer_flow         Tokens: 1,234       |
+----------------------------------------------------------+
|                                                          |
|  [research_stage]                                        |
|  researcher: Found 7 key facts...                        |
|  planner: Outline complete...                            |
|  [writing_stage]                                         |
|  writer: Blog post ready (1320 words)...                 |
|  [review_stage]                                          |
|  editor: Quality score: 8/10...                          |
|                                                          |
+----------------------------------------------------------+
|  Model: deepseek-v4-flash | Round: 3 | Ctrl+C: cancel   |
+----------------------------------------------------------+
|  >                                                       |
+----------------------------------------------------------+
```

### Slash Commands

| Command | Description |
|---------|-------------|
| `/help` | Show available commands |
| `/exit` (`/quit`) | Exit TUI |
| `/clear` | Clear message list |
| `/model [name]` | Show models, or set the default model |
| `/usage` | Show token usage |
| `/flow` | Show flow config |
| `/agents` | List agents |
| `/teams` | List the Teams this Flow binds, i.e. the names `@` can address |
| `/approve [id]` | Approve the pending approval (defaults to the only pending one) |
| `/deny [id]` | Deny the pending approval |
| `/mouse` | Turn mouse capture on/off (on: wheel scrolls; off: drag selects text) |
| `/sessions` | List sessions |
| `/switch <n\|id>` | Switch to a session (`n` from the last `/sessions` list) |
| `/new` | Start a new conversation |
| `/recall` | Take back the latest user turn; its text returns to the input |
| `/recover` | Recover an interrupted execution of this session |
| `/tasks [close <task_key>]` | List isolated task instances, or close one |
| `/tree` | Print the session execution tree |
| `/trace` | Print turn and team timing |
| `/fold` | Fold or expand process details (tool calls) |
| `/find <text>` | Jump to the next message containing the text |
| `/answers` | Jump to the next answer |
| `/open <path>` | Preview a file's head in the transcript |
| `/attach <path>` | Attach a file to the next message |
| `/drop` | Clear pending attachments |
| `/config` | Show the running configuration summary |
| `/cron [on\|off <id>]` | List cron schedules, or toggle one |
| `/knowledge` | Show the knowledge summary |
| `/welcome` | Redraw the welcome banner |

### Live process and background answers

A turn streams into the transcript while it runs: each agent message, tool call
and tool result appears as it happens, with the same fields the JSON-RPC
`progress` notification carries. When a turn only dispatches work to the
background it says so and keeps following the session, so the answer and the
`deliveries` produced by later turns land in the transcript on their own. While
it follows, the status bar reads `following background work`.

Sending a message while a turn runs does not wait for it: the runtime steers the
running turn (the message becomes part of it) or queues the message for the next
turn, and the transcript keeps following so the queued turn's answer arrives.

A turn parked at an approval is answered in place with `/approve` or `/deny`;
an AskUserQuestion pause is printed as a card (question, options, fields) and
the answer is sent as an ordinary message. A session waiting on durable tool
tasks says so and points at `/tasks`. The resumed turn streams the same way.

Ctrl+C inside a running turn cancels it (the same cancel as
`POST /api/sessions/{id}/cancel`), it does not exit. When no turn is running,
Ctrl+C exits the TUI.

### Sessions, history and navigation

`/sessions` lists the workspace conversations with title, state and turn count;
`/switch <n>` (or `/switch <session id>`) replaces the transcript with that
session's history — the same history `--list` resumes into — and `/new` starts
an empty conversation. The header shows the session title once known.

`/find <text>` searches the transcript and jumps the viewport to the next match;
`/answers` cycles through answers. `/fold` hides tool calls and tool-only steps
so a long session reads as messages only. `/recall` takes back the latest user
turn (refusing while a turn runs or is parked) and puts its text back in the
input; `/recover` inspects interrupted executions and asks the entry Team to
continue. `/open <path>` prints the head of a file (text only, binary detected);
`/attach <path>` carries a workspace file with the next message as an input
attachment, `/drop` clears pending attachments.

### Configuration, schedules and knowledge

`/model` lists the registered models and marks the default; `/model <name>`
rewrites the default in `models.json` (restart required for the running process
to route to it). `/config` prints the flow, definition counts and runtime
limits. `/cron` lists the workspace schedules and `/cron on|off <id>` toggles
one through the same definition writer the page uses. `/knowledge` reports the
active entry count and the newest entries.

### Aiming a turn at a Team

A message whose first token is `@name` starts the turn at that Team instead of
the Flow's entry Team:

```text
@review why did the last turn stop                 # TUI, --prompt, HTTP, JSON-RPC
```

- Only the first token counts, and only a name bound in the current Flow is
  accepted. Anything else is ordinary text, so an address like `foo@example.com`
  in the body is left alone.
- An unknown name is refused with the list of names that do exist — it is not
  quietly sent to the entry Team.
- The prefix is addressing, not content: the Team reads the message without it.
- `@` chooses where a turn **starts**; it does not isolate it. The Team's own
  `on_proceed` still applies, so `@review` on a Team that routes onward means
  "continue from review", not "run review alone".
- A Team whose `depends_on` has not produced anything in this session cannot be
  started: the refusal names the missing record and nothing runs.
- An isolated Team is addressed with its task key: `@coder#task-1 continue` runs
  inside task `task-1`, and `@coder! new task` starts a new instance.
- Typing `@` in the TUI lists the matches; Tab completes the name.

### Keyboard Shortcuts

| Key | Action |
|-----|--------|
| Enter | Send message (while a turn runs: steer it or queue for the next turn) |
| Up / Down | Recall older / newer input (in a multi-line input, Up first moves the cursor to the top line) |
| Ctrl+P / Ctrl+N | Aliases for Up / Down |
| Alt+Up / Alt+Down | Scroll the transcript (plain Up/Down is reserved for history) |
| Ctrl+L | Clear the message list (same as `/clear`; the display is not recoverable) |
| Home / End | Jump to the top / bottom of the transcript |
| Ctrl+C | Cancel the running turn; when idle, exit |

### Mouse and text selection

Mouse capture starts off, so a plain drag selects text natively in the
terminal. `/mouse` turns capture on and the wheel scrolls the transcript; while
it is on, hold Shift (Option on some terminals) while dragging to select, or
run `/mouse` again to turn capture off.

## Approvals

An `ask` decision — a restricted shell phrase, a write to `.env`, or a governed tool the
runtime's `permissions` section marks `ask` — parks the turn instead of failing it.
Inside a `REPL` program the program itself pauses at that step and resumes after the
answer, so the parking can happen mid-program:

```
Status: waiting_approval
Approval needed: Bash — permissions: bash=ask in this runtime
  Script: script-... (step 3); approving resumes the program from that step
  approval id: fs_test_session:approval:tc-1-0
  this turn is parked, not failed: answer it with `--approve <id> --session <session>`,
  or POST /api/sessions/<session>/approvals on a --serve instance
```

The terminal has no dialog, which is why the id is printed: the CLI needs the
id for `--approve` / `--deny` (or the HTTP API). The TUI prints the same line
above the status bar and answers the approval in place with `/approve` or
`/deny`. A denied approval is not a failed turn — the reason goes back to the
model, which can re-plan — but nothing runs.

When the question comes from inside a program, the approval names the tool and the
step, and approving it re-issues the same program with the finished steps served
from the replay log — no side effect repeats. A second `ask` later in the program
parks it again, which is what lets `permissions` stay a per-tool decision instead of
a per-program negotiation.

## Non-Interactive Mode

```bash
# Single prompt
heron --prompt "Write a Hello World in Go" --flow .agents/flows/default.yml

# Pipe output to file
heron --prompt "Review this code..." --flow .agents/code_review.yml > review.md
```

## HTTP Server Mode

```bash
heron --serve
```

`--flow` and `--port` are optional: without `--flow` the server picks up
`.agents/flows/default.yml` (or `.yaml`) from the working directory, and the port
falls back to `server.port` in `settings.json`, then `$PORT`, then `8080`.

A directory with no Flow at all fails the same way as any other mode: the process
prints "no Flow config found for --serve: run `heron init` in this directory to
create a workspace, or pass --flow <path>" and exits 1.

### Bind address and authentication

The server binds `127.0.0.1` by default. Every route on this server can start
an Agent turn, and an Agent turn runs Bash and Write on the host, so exposing
it is a deliberate act:

| Flag | Default | Meaning |
|------|---------|---------|
| `--host` | `127.0.0.1` | Interface to bind. Any non-loopback value requires a token. |
| `--auth-token` | `$HERON_SERVE_TOKEN` | Bearer token every request must present. |

A non-loopback `--host` without a token is refused at startup
(`refusing to serve on a non-loopback interface without --auth-token`, exit 1)
rather than warned about. With a token, requests need
`Authorization: Bearer <token>`; a missing or wrong token returns 401.

```bash
# local only, no token needed (127.0.0.1:8080)
heron --serve

# reachable from the network, token required
HERON_SERVE_TOKEN=$(openssl rand -hex 24) \
  heron --serve --host 0.0.0.0
```

Endpoints (registered in `cmd/server/main.go`):

| Method | Path | Purpose |
|--------|------|---------|
| GET | `/` | Web UI (static assets, served from the same process) |
| GET | `/api/health` | Readiness plus `pending_wakeups` and `sessions_loaded` |
| GET | `/api/crons` | Scheduled turns: each definition plus the last run state from `.agents/data/cron/state.json` |
| POST | `/api/crons` | Create a cron: validates and writes `.agents/crons/<id>.yml`, picked up on the next reload |
| POST | `/api/crons/preview` | Validate one `expr` / `tz` and return the next few fire times (default 3, max 5); writes nothing |
| PATCH | `/api/crons/{id}` | Merge the given fields into an existing cron definition |
| GET | `/metrics` | Process counters in Prometheus text (turns, wake-ups); needs the same bearer token as the rest of the API |
| GET | `/api/sessions` | Session index: active conversations plus `archived_count` (`?archived=1` lists only the archived ones, `?include_archived=1` returns both; served from the derived SQLite session index) |
| GET | `/api/sessions/search` | Full-text search across indexed chat events (`?q=`, `?session_id=`, `?limit=`) |
| POST | `/api/sessions/reindex` | Delete and rebuild the derived session/event SQLite index from JSONL logs |
| POST | `/api/sessions` | Start a new session: runs a first turn, or opens an empty conversation when the body carries no input |
| GET | `/api/sessions/states` | Compact state poll for a drawn list: `id`, `state`, `latest_seq`, counters and `archived_count` (no titles) |
| GET | `/api/sessions/stream` | Workspace SSE: a `snapshot` of active rows on connect, then `update` frames carrying only rows that changed |
| PATCH | `/api/sessions/{id}` | Edit one session attribute: `{"title": "..."}` renames it, `{"archived": true\|false}` archives or restores it |
| POST | `/api/sessions/{id}/turns` | Send a turn: answers **202** and the turn reports on the event stream; `?wait=1` waits for the turn and answers with its result |
| GET | `/api/sessions/{id}/record` | Paged session records (`?after_seq=`, `?limit=`, `?limit_turns=`, `?before=`, `?task_key=`) — the Web UI reads this. The execution tree is left out; `turn_parents` and `call_agents` carry what the transcript groups by (`?with_tree=1` includes the tree). `?task_key=` restricts the page to one task's thread (events, facts, pending state, and a `task` header) and filters before paging |
| GET | `/api/sessions/{id}/nodes` | The session's execution tree, for the tree view |
| GET | `/api/sessions/{id}/turns/{turn_id}/events` | All events of one turn (`?task_key=` keeps only the events that belong to that task's thread) |
| GET | `/api/sessions/{id}/trace` | One session's span tree |
| GET | `/api/sessions/{id}/topology` | The Flow's Teams and their execution state in this session |
| GET | `/api/sessions/{id}/tasks` | Derived isolated task tree of this session (nodes, parent/children, awaiting, owner index); `?view=sidebar` answers the tasks folded by `task_key` with state counts and title/conclusion for the task rail; each task also carries an optional `parent_task_key`, the task that dispatched it when that parent is in this view (omitted for a shared-entry dispatcher, a missing parent, or a cycle) |
| POST | `/api/sessions/{id}/tasks/{task_key}/close` | Close an isolated task instance: its transcript and records stay, and it stops counting toward the session's open-instance limit. Only an instance a person started (the session itself is the dispatcher) can be closed here; an instance a Team tool dispatched answers not found |
| GET | `/api/sessions/{id}/status` | Session status |
| GET | `/api/sessions/{id}/state` | Durable current session state |
| GET | `/api/sessions/{id}/stream` | SSE stream of session events (`?follow=1` keeps it open across turns, `Last-Event-ID` resumes after a sequence) |
| POST | `/api/sessions/{id}/resume` | Resume a waiting session |
| POST | `/api/sessions/{id}/approvals` | Answer a pending approval (body needs `approval_id`) |
| POST | `/api/sessions/{id}/cancel` | Cancel a session. Also stops the Teams this process dispatched for it and the durable Tool tasks it still owns, and keeps the cancelled status from being overwritten by the turn that was in flight |
| GET | `/api/sessions/{id}/recovery` | Recovery status |
| POST | `/api/sessions/{id}/recovery` | Trigger recovery (body = `RecoveryRequest`) |
| POST | `/api/sessions/{id}/recall` | Take back the latest user turn |
| GET | `/api/tool-tasks/{task_id}` | Async Tool task state |
| POST | `/api/tool-tasks/{task_id}/cancel` | Cancel an async Tool task |
| GET | `/api/tool-tasks/{task_id}/stream` | SSE stream for one Tool task |
| GET | `/api/config` | Settings snapshot the page shows behind its config entry |
| PATCH | `/api/config` | Edit the fields the page can change |
| POST | `/api/knowledge/learn` | Incremental knowledge digest: body `{"session_id"?, "model"?}`; omitting `session_id` processes every session. Answers with the per-session report |
| POST | `/api/knowledge/gc` | Archive active knowledge entries whose `expires_at` has passed |
| GET | `/api/knowledge` | Knowledge page metadata (`?q=`, `?scope=`, `?kind=`, `?topic=`, `?tag=`, `?status=`, `?limit=`); `q` searches metadata + body via the derived index |
| GET | `/api/knowledge/pages/{id}` | One page with transclusions expanded plus resolved links and backlinks |
| GET | `/api/knowledge/pages/{id}/links` | Outbound links and backlinks for one page |
| GET | `/api/knowledge/graph` | Link graph (`?scope=`, `?kind=`, `?topic=`, `?tag=`, `?limit=`) |
| GET | `/api/knowledge/tags` | Tag counts across visible pages |
| POST | `/api/knowledge/reindex` | Delete and rebuild the derived SQLite index from Markdown files |
| POST | `/api/knowledge/curate` | Ask the summary model for archive/merge operations: body `{"scope"?, "kind"?, "topic"?, "tag"?, "model"?, "apply"?}`; dry run unless `apply` is true |
| PUT | `/api/agents/{id}/model` | Switch one Agent's model in its definition file (body `{"model", "reasoning"?}`) |
| PUT | `/api/models/default` | Switch the workspace default model |
| POST | `/api/feedback` | Publish a feedback report |
| GET | `/api/media` | Serve an attachment/image referenced by a message (`?path=`) |
| GET | `/api/preview`, `/api/preview/roots`, `/api/preview/list`, `/api/preview/raw` | Read-only file preview panel |

Session-scoped routes put the session id in the path (`/api/sessions/{id}/...`);
no route takes a `session_id` query parameter. `POST /api/sessions` only starts a
new session: a body or query that names an existing one (`flow_session_id` or
`session_id`) is refused with 400, because continuing it is
`POST /api/sessions/{id}/turns`.

`POST /api/sessions` and `POST /api/sessions/{id}/turns` take `input` (or
`message`, or `content`/`attachments`) in the JSON body; `POST /api/sessions`
additionally accepts `flow_id` in the body.

## JSON-RPC CLI Mode

`--json-rpc` starts a long-lived CLI process for external callers such as
`heron-connect`. It uses JSON-RPC 2.0 messages framed as JSONL/NDJSON:

```bash
heron --json-rpc --flow .agents/flows/default.yml
```

stdin:

```json
{"jsonrpc":"2.0","id":1,"method":"turn","params":{"input":"检查项目"}}
```

stdout:

```json
{"jsonrpc":"2.0","id":1,"result":{"session_id":"fs_001","flow_turn_id":"ft_001","status":"idle","reply":"已完成检查。"}}
```

Rules:

- one complete JSON object per line;
- stdout contains protocol messages only;
- logs go to stderr;
- the first `turn` without `session_id` creates a FlowSession;
- later turns send the returned `session_id`; a normally finished turn
  leaves the session in `idle`, so the same `session_id` can be
  reused as a permanent chat thread ID;
- `flow.jsonl`, `team.jsonl` and `agent.jsonl` remain internal storage
  formats and are not sent directly over stdout.

## stream-json Client Mode

`--input-format stream-json --output-format stream-json` turns the CLI into a
thin client of a running `--serve` instance. Both flags are required together,
and so are `--flow` and `--server`; the Flow itself runs on the server, the
client only translates stdin/stdout JSONL into HTTP calls.

```bash
heron --input-format stream-json --output-format stream-json \
      --flow .agents/flows/default.yml \
      --server http://127.0.0.1:8080
```

Input lines are objects discriminated by `type`:

| `type` | Payload | Effect |
|--------|---------|--------|
| `user` | `message`, `content` or `input` | Starts a new session via `POST /api/sessions`, or continues one via `POST /api/sessions/{id}/turns?wait=1`. Text and content blocks (text/image/file) are both accepted. |
| `approval` / `permission_response` | `approval_id` + `approved` (`true`/`false`), optional `reason`, `approver`, `channel` | Answers a pending approval via `POST /api/sessions/{id}/approvals`. |
| `resume` / `poll` | `session_id` (carried from earlier turns by default) | Re-reads durable state via `GET /api/sessions/{id}/state`. |

Output lines are one of:

```json
{"type":"result","subtype":"input_required","session_id":"fs_001","status":"idle","reply":"...","error":"","pending_approvals":[],"pending_tool_tasks":[],"records":[]}
{"type":"error","subtype":"parse_error","error":"..."}
```

`subtype` on a `result` tells the caller how the turn ended:
`success`, `input_required`, `permission_required`, `tool_waiting`, `failure`.
Error subtypes are `parse_error`, `invalid_content`, `invalid_input`,
`request_failed`, `invalid_approval`, `approval_failed`, `invalid_resume` and
`unsupported_input`.

`session_id` is sticky: once a result carries one, later `user` lines continue
that session without repeating it.

## Configuration Check

```bash
heron --check-config --flow .agents/flows/default.yml
```

Loads the same definitions the runtime loads, without building a model
provider and without touching a session, validates the `permissions` section
(an unknown decision is an error here, not a warning), then prints
every Team binding's resolved lifecycle:

```
default      team=qa_team      lifecycle=shared
flow default: 1 bindings ok (0 isolated)
```

Exit code 0 means the configuration is valid; 1 prints the loader error to
stderr. Use it as a pre-deployment gate: a binding that declares
`lifecycle: isolated` without `inputs.user_message` fails here instead of on
the first real turn.

## Teams Commands

`heron teams` is a definition-management command: it lives next to the Teams you
wrote yourself and the ones installed from packages, and it runs before any Flow
config is resolved, so it works in a directory with no `.agents/` at all.
Packages install under `.agents/_teams/<scope>/`, which `LoadDefinitions` scans
in addition to `.agents/teams/`. Design and trade-offs:
`docs/generic-engine/30-team-sharing.md`.

```bash
# List installed packages (also the default when no subcommand is given)
heron teams

# Install from a local path or a remote source
heron teams add ./my-team-package
heron teams add https://github.com/<owner>/<repo>
heron teams add https://github.com/<owner>/<repo>#<ref>
heron teams add https://example.com/team.tar.gz

# Preview the parse without writing anything
heron teams add ./my-team-package --dry-run

# Remove an installed package
heron teams remove <name>
heron teams remove <name> --keep-agents

# Export a team as a package (tar.gz by default)
heron teams export <team>
heron teams export <team> -o dist/ --format dir --version 1.2.0
```

| Usage | Flags | Notes |
|-------|-------|-------|
| `heron teams` | — | Lists every Team from both roots — `.agents/teams/*.yml` (`source=local`) and `.agents/_teams/<scope>/` (installed packages) — as `TEAM / SOURCE / VERSION / STATUS`. `heron teams list` is rejected on purpose: list is the bare command. An empty result prints `no teams`. |
| `heron teams add <source>` | `--dry-run`, `--yes`, `--as <name>`, `--refresh` | `<source>` is a local directory, `https://github.com/<owner>/<repo>` (optional `#ref`), or an `https` `.tar.gz` / `.tgz` URL. |
| `heron teams remove <name>` | `--keep-agents` | Deletes the package directory; `--keep-agents` keeps `agents/`, `skills/` and `rules/` and removes only `teams/`. |
| `heron teams export <team>` | `-o`, `--format tar.gz\|dir`, `--version` | `-o` is a directory or a full path ending in `.tar.gz`. |

Source rules are enforced, not guessed:

- `http://` is refused; remote sources must be `https`.
- A non-GitHub URL must end in `.tar.gz` or `.tgz`.
- A GitHub source must be exactly `https://github.com/<owner>/<repo>`. The
  optional `#fragment` is the git ref (branch, tag or commit); it defaults to
  `HEAD` and is part of the download cache key, so two branches of one
  repository do not overwrite each other.

A package declares itself in `heron-team.yml`:

```yaml
apiVersion: heron/v1
kind: team
name: review-team
version: 0.1.0
description: Multi-reviewer code review team
runtime:
  lifecycle: shared      # shared (default) | isolated
provides:
  teams: [review_team]
  agents: [lead-reviewer, security-reviewer]
  skills: []
  rules: [review-standards]
requires: {}
```

`models.json` is never packaged: models, keys and endpoints belong to the
receiving side. Skill scripts can execute arbitrary commands, so `add` shows
them for review — `--yes` is what skips that prompt, and `sandbox.scripts`
(`allow` / `deny` / `review`) is what the package itself declares.

## Skills Commands

The engine ships six Skills — `heron-ai-config`, `heron-meta`, `heron-prompt`,
`heron-eval`, plus upstream copies of `find-skills` and `skill-creator` — compiled into the
binary. Nothing is installed into a workspace: an Agent that declares one gets
an index line naming the virtual path `heron://skills/<name>/SKILL.md`, and the
file tools resolve that against the binary instead of the filesystem.

```bash
# List the built-in Skills (also the default when no argument is given)
heron skill

# List the files one Skill ships
heron skill heron-meta

# Run one of its scripts; everything after the script path is passed through
heron skill heron-meta scripts/inspect.sh config
heron skill heron-ai-config scripts/build.sh /tmp/heron
```

`heron skill <name> <script>` unpacks that Skill to a temporary directory, runs
the script there, and removes the copy on exit. The working directory stays the
caller's, so a script reading `.agents/flows/default.yml` means your project. The
interpreter comes from the script's shebang, so `#!/usr/bin/env bash` runs bash
and `#!/bin/sh` runs sh.

A Skill under `.agents/skills/` wins over a built-in one of the same name — that
is how a project overrides one. There is no sync step: the text an Agent reads
is the text of the binary that is running.

## Session List

```bash
heron --list
```

Lists FlowSessions from `.agents/data/sessions/` and, on a terminal, opens a
picker; the selected session resumes in TUI with the current `--flow`. When
stdin or stdout is not a terminal — pipes, CI, `--prompt` wrappers — the same
command prints a text table instead of opening a picker.

`--list` runs before any Flow config is resolved, so it works in a directory
that has no `.agents/` yet. An empty store prints `暂无会话` and exits 0.

The session list and chat search are backed by a derived SQLite index at
`.agents/data/session-index/sessions.db` (tables `sessions`, `events`, and the
FTS5 `event_search` table), built incrementally from the JSONL logs. The logs
remain the source of truth; the database can be rebuilt at any time.

```bash
# Full-text search across chat events (ASCII words + Chinese bigrams)
heron sessions search "支付 重试" --limit 20
heron sessions search idempotency --session fs_test_session

# Delete and rebuild the derived session/event index from JSONL logs
heron sessions reindex

# Delete one session: its logs, transcripts, checkpoints, tasks and temporary
# directory, plus its index rows. Requires --yes.
heron sessions delete fs_test_session --yes
```

`heron gc` cleans derived runtime data under `.agents/data/` and is a dry run
unless `--apply` is passed. It reports file counts and sizes per category:

```bash
heron gc                       # dry run with default windows
heron gc --apply
heron gc --apply --session-days 30 --search-days 30
```

| Flag | Default | What it removes |
|---|---|---|
| `--checkpoint-days N` | 7 | non-waiting checkpoints older than N days (checkpoints of archived/gone sessions are always removed) |
| `--task-days N` | 7 | terminal durable tool tasks older than N days |
| `--search-days N` | 30 | event/full-text index rows of sessions archived more than N days ago, then VACUUMs the index |
| `--session-days N` | 0 | archived sessions older than N days (0 keeps them forever) |
| `--tmp-days N` | 7 | per-session temporary directories older than N days |
| `--cache-days N` | 30 | REPL replay scripts and saved tool results older than N days |

Setting a window to 0 disables age-based removal for that category. Active
sessions are never deleted by `--session-days`; only archived sessions qualify.

## Knowledge Commands

Knowledge 是"跨会话固化知识"（区别于 state 的"待办"）。生产 = 从 session 事件提炼，
消费 = 模型用 Read/Grep/Glob 自取（agentic search，没有注入器）。配置与语义见
`docs/configuration/knowledge.md`。

```bash
# 学一个会话（增量：只学上次之后的新事件）。flag 必须写在 id 之前
heron knowledge --flow .agents/flows/default.yml <flow_session_id>

# 学所有未学过的会话（增量，逐个处理）。不接受任何 flag，用 cwd 的默认 flow
heron knowledge

# 归档过期知识（只按 ExpiresAt 判断：已过期即降级 archived）。不接受任何 flag
heron knowledge gc
```

语义：

- **学习**：从 session 事件流（raw knowledge）提炼 → LLM 按统一 schema 总结成知识页面
  → 按归属与 topic 落盘：flow 级落 `.agents/knowledge/<topic>/<id>.md`，
  team/agent 私有条目落 `.agents/{teams,agents}/<owner>/knowledge/<topic>/<id>.md`；
  根 `index.md`、`<topic>/index.md`、`.tags/<tag>.md` 自动重建。
- **增量**：记录每个 session 学到哪个 seq（`.agents/knowledge/learn-progress.jsonl`），续聊后只学新增部分。
- **gc**：归档不是删除。知识降级为 `archived`，文件保留。

**gc 只有一个判据**：条目自身的 `ExpiresAt` 已过（RFC3339、UTC now 之后）。
没有 `--window` 参数，也不再有"年龄 + 0 命中"规则 —— 检索已改为 agentic
search（模型用 Read/Grep/Glob 直接读知识文件），没有 injector 能观察到"命中"，
命中统计（`stats.jsonl`）连同旧检索路径一起删除了。**年龄本身不再触发归档**：
没有 `ExpiresAt` 的条目会被永久保留，这是刻意取的保守方向。

## Notify Command

`heron notify send` sends one IM message and exits. It resolves no Flow config
and reads credentials from `.agents/settings.json`'s `im[]` section (the same
entries `heron --im` uses; values support `${ENV}` expansion).

```bash
heron notify send --platform wecom --to <chat_id> --text "deploy done"
echo "report body" | heron notify send --platform feishu --to <chat_id> --stdin
heron notify send --platform wecom --instance <instance_id> --to <chat_id> --chat-type group --text "hi"
```

| Flag | Default | Meaning |
|------|---------|---------|
| `--platform` | required | `feishu` or `wecom` |
| `--to` | required | Target chat/group id; must appear in that entry's `allow` list |
| `--chat-type` | `group` | `group` or `single` |
| `--instance` | first match | Instance id (`feishu:xxxxxxxx` / `wecom:xxxxxxxx`); required when several entries share the platform |
| `--text` | — | Message text; mutually exclusive with `--stdin` |
| `--stdin` | false | Read the message text from stdin |

- `allow` is both the inbound and the outbound allowlist: `--to` must be listed
  in the matching `im[]` entry's `allow`, otherwise the command fails before any
  network request.
- On success it prints `instance=<id> chat=<id>` (plus `message_id=<id>` when
  the platform returns one; wecom proactive sends do not) and exits 0.
- Errors go to stderr without echoing credentials, and exit 1. No `im[]` entry,
  missing flags, both or neither of `--text`/`--stdin`, and a target outside
  `allow` are all errors.
- Sharing a bot with a running `heron --im <platform>` process competes for the
  same long connection (wecom especially); use a different bot or stop `--im`
  before sending.
- An agent can send through the same implementation with the built-in `Notify`
  tool, once its `tools.builtin` declares it; the allow-list rule is the same
  (see `docs/configuration/agent.md`).

## Config Show

`heron config show` prints the effective configuration snapshot for the
workspace as JSON, in the same shape the built-in `Config` tool returns. It
loads the definitions from the definition tree now — no runtime or model
provider is built — so `settings.json` overrides and engine-added bindings are
already applied, and it works in a workspace with no API key.

```bash
heron config show
heron config show --section flow|teams|agents|models|all
heron config show --section agents --name <agent>
heron config show --flow path/to/flow.yml --section teams
```

| Flag | Default | Meaning |
|------|---------|---------|
| `--section` | `flow` | Which section to return: `flow`, `teams`, `agents`, `models`, `all`; any other value is an error |
| `--name` | — | Optional binding or Agent name; passed to the Config tool (teams/agents) |
| `--flow` | `.agents/flows/default.yml` | Flow config path, resolved like `--check-config` |

- Output is the Config tool's `content` verbatim (already indented JSON); it is
  not reformatted and field names are unchanged.
- Errors (unknown section, missing Flow config, invalid config) go to stderr and
  exit 1. Running `heron config` with no subcommand or an unknown subcommand
  prints usage and exits 2.

## Cron Commands

`heron cron` manages the scheduled-turn definitions in `.agents/crons/<id>.yml`
without starting a server. `add` and `rm` go through the same
`definitions.Writer` the Define tool uses: the tree is re-validated after the
write and the change is rolled back if it does not load, so a refused spec never
leaves a broken cron on disk.

```bash
heron cron ls
heron cron ls --json
heron cron add --id daily-report --expr "0 0 9 * * *" --prompt "write the report"
heron cron add --id quiet --expr "0 0 9 * * *" --prompt "hi" --team work --tz Asia/Shanghai --disabled
heron cron rm daily-report
```

| Usage | Flags | Notes |
|-------|-------|-------|
| `heron cron ls` | `--json`, `--flow <path>` | Reads the loaded definitions plus `.agents/data/cron/state.json`. Rows carry the same fields as `GET /api/crons` (`id`, `expr`, `tz`, `team`, `prompt`, `enabled`, `session_id`, `next_fire_at`, `last_scheduled_for`, `last_fired_at`, `last_status`, `last_error`); there is no `leader` column — scheduler leadership only means something inside the serving process |
| `heron cron add` | `--id`, `--expr`, `--prompt` (all required), `--team`, `--tz`, `--disabled`, `--flow` | `--expr` is a six-field cron expression (`sec min hour day month dow`); invalid expr, duplicate id, or a reload failure exits 1 with the error on stderr |
| `heron cron rm <id>` | `--id`, `--flow` | Also accepts `--id <id>` instead of the positional argument; a missing id exits 2, an unknown id exits 1 |

- Cron definitions are files at `.agents/crons/<id>.yml`; last-run state lives
  in `.agents/data/cron/state.json`.
- Missing Flow config reports the `heron init` hint and exits 1; an unknown or
  missing subcommand prints usage and exits 2.

## Runtime Data

Each FlowSession produces data in `.agents/data/sessions/<flow_session_id>/`:

```
.agents/data/sessions/<flow_session_id>/
├── flow.jsonl                    # session.* / session.turn.* / session.team_turn.* / session.record.* / mailbox.* / recovery.*
├── team.jsonl                    # session.agent_turn.* / command_turn / webhook_turn / approval.*（call 层与 token 消耗的事实源）
├── agent.jsonl                   # session.agent.model_response / session.agent.model_retry / session.tool_call.* / session.agent.feedback / session.context.compacted
├── teams/<team_id>/state.md      # Team 状态快照
├── agents/<team_id>/<call_id>/state.md   # Agent 状态快照
└── evidence.jsonl                # Flow-scope SharedRecord（有 Flow 级记录时才出现）
```

The lists above are representative, not exhaustive: an event is routed by the
layer that produced it, so anything the Agent layer emits (`tool_call.*`,
`agent.feedback`, `context.compacted`) lands in `agent.jsonl`, and anything the
Team layer emits (`approval.*`, command/webhook turns) lands in `team.jsonl`.

A derived SQLite database at `.agents/data/session-index/sessions.db` indexes
these logs (session summaries, events, and the FTS5 `event_search` table) for
listing, chat search and fast aggregation; it is rebuilt incrementally by file
size and never replaces the JSONL logs above. `heron gc` can drop event rows of
old archived sessions and VACUUM the database while keeping their summary rows.

Derived session artifacts have bounded lifetimes:

All four derived artifacts live inside `.agents/data/sessions/<fs_id>/`:
`transcripts/`, `checkpoints/`, `tool-tasks/`, `tmp/`.

- `checkpoints/` — resume points of a single turn. A checkpoint is deleted
  when its turn reaches a terminal status, when its session is archived/deleted,
  and when `heron gc` finds non-waiting leftovers past their age window. Waiting
  checkpoints on live sessions are kept.
- `transcripts/` — compact cached conversations, rebuilt from the event
  logs when absent. Archiving or deleting a session drops its transcripts.
- `tool-tasks/` — durable async task records. Archiving/deleting a session
  drops its records; `heron gc` drops terminal tasks past their age window.
- `tmp/<flow_session_id>/` — the per-session temporary directory from
  `$HERON_TMP_DIR`; removed on archive and past its age window.

The three jsonl files are one append-only log split by producing layer: each
event goes to the file of the layer that produced it, but sequence numbers come
from a single per-session counter, so the three can always be re-merged into
one monotonic timeline. `flow.jsonl` carries the Flow/Team orchestration
timeline including `session.record.*`; `team.jsonl` carries the per-Agent call
timeline (`session.agent_turn.completed` → `payload.call_result.requests[]` is where
token usage lives); `agent.jsonl` carries model responses.

`evidence.jsonl` is separate from the three event streams: it holds the
append-only history of Flow-scope `SharedRecord`s (`kind` / `name` / `basis`),
and only appears once a Flow-scope record is published. These storage files are
separate from the JSON-RPC/JSONL stdin/stdout transport.
