<p align="center">
  <img src="assets/icon.png" alt="Heron AI" width="200">
</p>

# Heron AI

<p align="center">
  A multi-agent engine in pure Go — Flow routes, Team schedules, Call executes.<br>
  All configuration is plain files under <code>.agents/</code>: no database, no external service.
</p>

<p align="center">
  <a href="https://github.com/janostudio/heron-ai/actions/workflows/ci.yml"><img src="https://github.com/janostudio/heron-ai/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="https://github.com/janostudio/heron-ai/releases"><img src="https://img.shields.io/github/v/release/janostudio/heron-ai?color=blue" alt="Release"></a>
  <a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/janostudio/heron-ai" alt="Go version"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-blue.svg" alt="License"></a>
</p>

<p align="center">
  <b>English</b> · <a href="README.zh-CN.md">中文</a>
</p>

---

**Contents** — [What it is](#what-it-is) · [Quick start](#quick-start) · [Architecture](#architecture) · [Capabilities](#capabilities) · [Documentation](#documentation) · [Development](#development) · [Roadmap](#roadmap)

## What it is

Most agent frameworks start from "a loop that calls tools" and grow an
orchestration layer on top. Heron starts from the orchestration and keeps the
loop small:

```text
user message
  → Flow            routes by signal, holds the whole orchestration graph
    → Team          schedules dependent or parallel Calls
      → Call        one Agent, shell command, webhook, or classify
        → AgentTurn the one place a model is called: LLM + tool loop
```

- **The orchestration is data, not code.** A Flow is a YAML file describing
  which Team runs, what it receives, and where its output goes. Changing the
  shape of your pipeline is a config edit, not a refactor.
- **Three layers, no more.** Flow routes, Team schedules Calls, Call executes.
  `Call` is an execution item, not a fourth layer, and only the Agent's turn
  loop talks to a model.
- **Everything is a file.** Sessions are append-only JSONL (compressed once
  archived), state is Markdown, knowledge is Markdown, Teams are directories.
  You can read a whole run with `jq`, diff it, or replay it without a special
  tool.
- **Shareable by construction.** `heron teams` packs a Team with the Agents,
  Skills and rules it references into one artifact with a manifest and a
  dependency closure — and never packs your `models.json`, and never packs
  knowledge (knowledge is where private data accumulates; there is no opt-in).
- **Conclusions carry their evidence.** What crosses a layer boundary is a
  `SharedRecord`, not a paraphrase: who produced it (down to the call turn), on
  what grounds (`basis` points back to a file and line range, or to one turn's
  tool call), and which revision. Records are append-only — a retracted
  conclusion is republished as `invalidated`, a producer that is still running
  only reaches `pending`, and no downstream reader may take that for an answer.
  Flow-scope records are also appended to `evidence.jsonl`, so a finished run
  can still be checked against where each conclusion came from.
- **Collaboration is contracted.** Who dispatches to whom is configuration:
  when to dispatch, which records to carry, which record comes back, what counts
  as passing. An Agent reaches another Team only through the `Team` /
  `ListTeams` / `Spawn` tools and the Flow's `can_activate` — there is no
  `handoffs` field and no runtime-negotiated division of labour, because a
  negotiated branch cannot be replayed.
- **The harness can rewrite itself.** `Define` lets an Agent write `.agents/`
  directly (validate first, commit second; a broken edit never touches the
  tree), `heron eval` runs authored cases against that configuration and judges
  them with deterministic checks (the `heron-eval` skill writes the cases), and
  `heron knowledge` distills finished sessions back into knowledge. Rewrite,
  measure, remember — all three parts exist; wiring them into one automatic loop
  has not been done, see [ROADMAP](ROADMAP.md).

## Quick start

Go 1.26+ to build from source, or Node.js 18+ to install from npm.

### 1. Install

```bash
npm install -g @jjworks/heron-ai
heron --version
```

The binary normally comes from a per-platform npm package
(`@jjworks/heron-ai-<platform>`), so installation talks to the npm
registry only. `install.js` keeps a GitHub Releases download as the fallback for
the cases where the platform package is absent (`--no-optional`, or a mirror
that has not synced this version yet).

From source:

```bash
git clone git@github.com:janostudio/heron-ai.git
cd heron-ai
go build -o bin/heron ./cmd/server/
```

### 2. Scaffold a workspace

```bash
heron init my-agent      # writes 5 preset files: flows/default.yml, teams/help.yml,
                         # agents/help/AGENT.md, knowledge/index.md, settings.json
cd my-agent
```

In a terminal `heron init` is interactive: it asks for the workspace directory (Enter
keeps the current one), writes that preset, then offers to configure a model — pick
the protocol, confirm `base_url`, enter the model name and API key, and it writes
`.agents/models.json` for you (Enter for the key stores `${OPENAI_API_KEY}` /
`${ANTHROPIC_API_KEY}` instead). An existing `models.json` is left untouched, and
non-interactive runs (pipes, CI, or `--yes`) only write the preset and print the
manual example.

The addresses and keys in `models.json` belong to your environment, so writing it
by hand works too — one model entry is enough.

```bash
cat > .agents/models.json <<'JSON'
{
  "model": "deepseek-v4.1-flash",
  "models": [
    {
      "id": "deepseek-v4.1-flash",
      "name": "deepseek-v4.1-flash",
      "protocol": "openai_chat",
      "base_url": "https://api.deepseek.com/v1",
      "api_key": "${DEEPSEEK_API_KEY}"
    }
  ]
}
JSON
```

`model` selects the default profile by `name`; with it empty, the first entry
wins. `api_key` expands `${ENV_VAR}`; when omitted, the protocol's conventional
variable (`OPENAI_API_KEY` / `ANTHROPIC_API_KEY`) is used, and a key for one
provider is never borrowed for another. A `${VAR}` that expands to nothing counts
as unset and fails with `API key for default model "..." is not set`, instead of
silently borrowing another provider's key.

### 3. Run it

```bash
export DEEPSEEK_API_KEY=<your-key>
heron --serve           # HTTP server + bundled Web UI at http://127.0.0.1:8080
```

No `--flow` and no `--port` needed: the server reads
`.agents/flows/default.yml` from the working directory and binds `127.0.0.1:8080`.
It only needs the one model entry from step 2. A non-loopback `--host` also
requires `--auth-token` or `HERON_SERVE_TOKEN`.

Other entry points, if you prefer them:

```bash
heron --check-config    # optional: load and validate; no model client, no session, no tokens
heron                   # interactive TUI
heron --prompt "hello"  # one turn, then exit
```

`--check-config` runs the real loader, prints the resolved lifecycle of every Team
binding, and reports unknown settings keys with the closest accepted name. Exit
code 0 means the configuration is valid.

Writing the files by hand instead of scaffolding works too — the structure and
contents are in [docs/getting-started.md](docs/getting-started.md).

## Architecture

```mermaid
flowchart LR
    Flow["Flow<br/>signal routing"] --> Team["Team<br/>schedules Calls"]
    Team --> A["Call: Agent"]
    Team --> C["Call: Command"]
    Team --> W["Call: Webhook"]
    Team --> K["Call: Classify"]
    A --> Turn["AgentTurn<br/>model + tool loop"]
    Team -.->|SharedRecord| Flow
```

| Layer | Job | Talks to a model? |
|---|---|---|
| **Flow** | The orchestration graph: entry Team, Team bindings, signal routing | No |
| **Team** | Schedules dependent or parallel Calls, owns the turn's records | No |
| **Call** | One execution item — Agent, Command, Webhook, or Classify | Depends on the type |
| **AgentTurn** | One Agent's LLM + tool loop | **Yes** |

A **Classify** call is not an agent call: it asks a decision model a few typed
questions and writes the verdict into a record the Flow can branch on, so
nothing is generated and no prose reaches the user.

Signals an Agent call produces, and what they do:

| Signal | Effect |
|---|---|
| `continue` | Proceed with the next orchestration step |
| `wait_input` | Same as `continue` — waiting for the user is the end of the turn, not a route |
| `goal_achieved` | Same as `continue` |
| `goal_failed` / `goal_impossible` | End the turn as failed |

A finished turn always leaves the session resumable: a failure is reported on
that turn's result, never as a dead session.

```text
.agents/
├── flows/         # Flow definitions (YAML)
├── teams/         # Team definitions (YAML)
├── agents/        # <id>/AGENT.md + knowledge/ + rules/
├── skills/        # SKILL.md + scripts/ + references/
├── knowledge/     # Knowledge base (Markdown)
├── rules/         # Global rules
├── _teams/        # Installed Team packages (managed by `heron teams`)
├── models.json    # Model registry
├── settings.json  # Engine settings (optional)
└── data/          # Runtime data: sessions/, logs/ (do not commit)
```

`settings.json` is optional and carries log policy, runtime safety backstops,
the `WebSearch` / `WebFetch` data source, MCP servers, extra Bash policy
phrases, and env vars for subprocesses. Sections that no longer have a reader are
listed explicitly in
[docs/configuration/settings.md](docs/configuration/settings.md#inert-sections) —
so nobody tunes a knob that does nothing.

Package layout, the full data model, and where each fact lands on disk are in
[docs/architecture.md](docs/architecture.md).

## Capabilities

| Capability | How |
|---|---|
| **Orchestration** | `Flow → Team → Call → AgentTurn`, signal routing, typed records passed between layers, parallel Calls with `depends_on`, `isolated` lifecycle |
| **Agents** | Persona, per-agent tool surface, skills, knowledge, rules, hooks, structured output, HITL approvals. An Agent reaches other Teams through the `Team` / `ListTeams` / `Spawn` tools and the Flow's `can_activate` — there is no `handoffs` field |
| **Tools** | 21 built-in tools, 5 conditional, 1 opt-in — inventory [below](#built-in-tools) — plus custom tools and MCP servers |
| **Run modes** | HTTP server with SSE and a bundled Web UI (`--serve`) · TUI · one-shot `--prompt` · long-lived JSON-RPC over stdin/stdout · IM transport (`--im` for Feishu / WeCom) · `stream-json` client |
| **Team packages** | `heron teams` lists installed packages; `add` / `remove` / `export` manage them, with manifest, dependency closure and script review |
| **Knowledge** | `heron knowledge` distills finished sessions into Markdown entries; `gc` archives by `ExpiresAt`. Retrieval is agentic search: the model finds entries with `Read` / `Grep` / `Glob`, and the engine ships no index and injects no bodies |
| **Built-in skills** | `heron skill` reads and runs the Skills compiled into the binary; nothing is installed into the workspace |
| **Multimedia** | Image / file content blocks over HTTP and CLI |
| **Storage** | `.agents/data/sessions/<id>/{flow,team,agent}.jsonl`, plus `evidence.jsonl` once a Flow-scope record is published (append-only, carries `kind` / `name` / `basis`). An archived session keeps its logs gzipped and reads back transparently |
| **Observability** | `GET /metrics` (Prometheus text) reports turns started / finished / in flight and wake-ups fired / rescheduled / pending — process-local, reset on restart; `GET /api/health` reports readiness and sits behind the same bearer token as the rest of `/api/` |

### Built-in tools

A tool reaches the model only when it is both compiled in and declared in the
agent's `tools.builtin`. Every declared builtin is injected as a direct call;
`REPL` is added automatically for an agent that declares a scriptable builtin or
an MCP tool, and MCP tools are called inside a `REPL` program only. Three groups:

**Always available** (21)

`Read` · `Write` · `Bash` · `Grep` · `Glob` · `CodeNav` · `WebSearch` · `WebFetch` ·
`AskUserQuestion` · `TodoWrite` · `TodoRead` · `Spawn` · `Collect` · `ListTeams` ·
`Team` · `TeamSession` · `State` · `Config` · `Record` · `Logs` · `Define`

**Conditional** (5)

| Tool | Switched on by |
|---|---|
| `ScheduleWakeup` / `CancelWakeup` | `--serve` only — the one mode whose process outlives its turns |
| `Image` / `Judge` / `Speech` | The `settings.json` section is enabled **and** the model catalog offers a usable model |

**Opt-in** (1)

| Tool | Switched on by |
|---|---|
| `REPL` | `tools.repl.enabled` in `settings.json` — then injected automatically when there is a scriptable builtin or an MCP tool to call. A program has no permission settings of its own: every step runs under the runtime `permissions` section, and a step that needs approval parks the turn |

Declaring a name the registry does not know has no effect and no load-time error.
Per-tool parameters and the surface rules are in
[docs/configuration/agent.md](docs/configuration/agent.md); `tools.direct` is a
legacy split-surface override that new definitions do not need.

## Documentation

Start at [docs/INDEX.md](docs/INDEX.md) — it routes by task and marks each
document's language.

| I want to… | Read |
|---|---|
| Go from nothing to a working agent | [Getting Started](docs/getting-started.md) |
| Understand the layers, package structure, where data lives | [Architecture](docs/architecture.md) |
| Configure one file | [Configuration](docs/CONFIGURATION.md) → [`AGENT.md`](docs/configuration/agent.md) · [Flow](docs/configuration/flow.md) · [Team](docs/configuration/team.md) · [`settings.json`](docs/configuration/settings.md) |
| Run the HTTP server, or the CLI / TUI / JSON-RPC / IM modes | [CLI](docs/CLI.md) |
| Know what one turn sends to the model | [Context Management](docs/context-management.md) |
| Send images and files | [Multimedia Input](docs/MULTIMEDIA-INPUT.md) |
| Pack and install a Team | [Team Sharing](docs/generic-engine/30-team-sharing.md) |
| Diagnose a run that did not do what I meant | [Troubleshooting](builtin/skills/heron-ai-config/SKILL.md) |

Every directory under [`examples/`](examples/) is a complete `.agents/` tree to
copy as a starting point — [simple-qa](examples/simple-qa/),
[code-review](examples/code-review/), [blog-writer](examples/blog-writer/),
[novel-rp](examples/novel-rp/). CI loads all of them through the real config
loader, so one that stops validating fails the build instead of rotting. Models
and keys are local to the receiving side and never shipped with a sample; see
[examples/README.md](examples/README.md).

## Development

```bash
go build ./...
go test ./...
golangci-lint run     # config in .golangci.yml
```

Touching docs adds one more:

```bash
python3 scripts/check-docs-links.py --verbose
```

CI runs build, docs-link check, full tests with `-race`, and golangci-lint on
every push and pull request. See [CONTRIBUTING.md](CONTRIBUTING.md) for the
workflow, and `web-e2e/` for the browser regression suite over the Web UI.

## Roadmap

See [ROADMAP.md](ROADMAP.md). The short version: the orchestration core is done.
Open items are the extension runtime (Lua / WASM), a browsable docs site,
surfacing `internal/eval` fact derivation in CLI / TUI, and wiring
"author cases → edit the config → re-run the same cases" into one automatic
loop.

Peer-to-peer swarm collaboration is not in the current model: scheduling is
still the `Flow → Team → Call` hierarchy with dispatch written in configuration
and no runtime self-organisation. Getting there starts with replacing the
scheduling model rather than adding a field, so it sits under Future in the
roadmap.

## License

MIT — see [LICENSE](LICENSE).
