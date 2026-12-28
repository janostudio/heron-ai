# Agent Configuration

Agents are reusable model and prompt definitions. Every Agent uses a
directory. The main configuration file is always `AGENT.md`; private
knowledge, rules, state and future extensions live beside it.

## Standard Directory Form

```
.agents/agents/my_agent/
├── AGENT.md              # Required Agent definition
├── knowledge/            # Private knowledge
│   ├── index.md          # Knowledge index
│   └── domain.md
└── rules/                # Private rules
    └── guidelines.md
```

An Agent directory may also contain:

```text
.agents/agents/my_agent/
├── knowledge/            # Agent-private knowledge entries (loaded)
├── rules/                # Agent-private rules (loaded)
├── state/                # Optional persistent state files
├── scripts/              # Agent-local helper scripts
└── extensions/           # Optional Agent-specific extensions
```

Only `AGENT.md` is required. `knowledge/` and `rules/` are scanned by the
engine; other directories are not part of the load path — in particular a
`skills/` directory inside an agent is **not** loaded (skills come from
`.agents/skills/`, from an installed Team package, or from the engine binary).

### Canonical path

```text
.agents/agents/<agent-id>/AGENT.md
```

The `name` in frontmatter is the Agent's identity: it is the key other
definitions reference (`agent: <name>`) and the directory used for its private
knowledge. The directory name is only used to locate `AGENT.md`; a mismatch is
not rejected, but then `agent: <dir-name>` refers to nothing.

### Legacy compatibility

Older projects may still contain:

```text
.agents/agents/my_agent.md
```

Heron continues to read this path for migration compatibility. New projects
and new Agent definitions must use the directory form. A project should not
define both `my_agent.md` and `my_agent/AGENT.md` with the same Agent name.

Migration:

```text
my_agent.md
  → my_agent/AGENT.md
  → mkdir my_agent/knowledge
  → create my_agent/knowledge/index.md
```

## Overrides from settings.json

What this file declares is the default, not the last word. A deployment can
override any field from `.agents/settings.json`:

```json
{
  "agents": {
    "*": { "model": { "model": "gpt-4o-mini" } },
    "reviewer": {
      "model": { "model": "claude-sonnet-5" },
      "tools": { "builtin": ["Read", "Grep"] }
    }
  }
}
```

`"*"` is the baseline for every agent, a named entry wins over it on the fields
both set, and both win over this file. The merge is field-level, so overriding
the model leaves the rest of the model section as written here. Merge rules and
the `null`-deletes-a-key convention are in
[settings.json](settings.md#agents).

This is what lets one definition serve several deployments: this file says what
the agent is, the deployment says which model it runs and which tools it gets.

## Full Configuration

```yaml
---
name: my_agent
persona:
  role: "Researcher"
  goal: "Find relevant information"
  backstory: "Experienced researcher with 10 years of expertise"
model:
  model: deepseek-v4-flash   # 字面模型名，必须能在 models.json 里按 name 命中
  # 可选：未配置时从 models.json 继承
  # temperature: 0.3
  # max_output_tokens: 8192
tools:
  builtin:
    - Read
    - Write
    - Grep
    - Glob
    - TodoWrite
    - TodoRead
  custom: []
  mcp: []
skills:
  - deep_research
knowledge:
  - seo-guide
rules:
  - quality
loop:
  max_rounds: 5
  async_tools: []
context:
  # 按当前模型能力比例控制 Active Context
  target_ratio: 0.45
  compaction_threshold: 0.90
  max_tool_output_chars: 65536
budget:
  max_input_tokens: 100000
  max_output_tokens: 20000
  max_file_changes: 100
  max_tool_output: 1000000
structured_output:
  type: json
  schema:
    title:
      type: string
      required: true
hitl:
  enabled: false
  timeout: 5m
hooks:
  - event: on_start
    command: "echo 'Starting...'"
    timeout: 10s
---

Agent body text (plain Markdown). It is appended to the system prompt verbatim:
there is no template rendering, so `{{.Persona.Role}}` or any other placeholder
would reach the model as literal text. Use the `persona` fields and the `rules`
list for structured content.
```

The content above belongs in:

```text
.agents/agents/my_agent/AGENT.md
```

## Fields

### persona

| Field | Type | Description |
|-------|------|-------------|
| `role` | string | Agent's role name |
| `goal` | string | Primary objective |
| `backstory` | string | Background context |

### model

| Field | Type | Description |
|-------|------|-------------|
| `model` | string | Model name, matched literally against `name` in models.json. Environment variables are **not** expanded here |
| `temperature` | float | 覆盖 models.json 的默认值 |
| `top_p` | float | 覆盖模型默认 top-p |
| `top_k` | integer | 覆盖模型默认 top-k |
| `repetition_penalty` | float | 覆盖模型默认重复惩罚 |
| `reasoning` | object | 覆盖模型默认推理配置 |
| `max_output_tokens` | integer | 覆盖模型的单次输出上限 |
| `max_tokens` | integer | 旧字段兼容；新配置使用 `max_output_tokens` |
| `api_key` | string | 特殊场景覆盖模型 API Key |
| `base_url` | string | 特殊场景覆盖模型 API 地址 |

### tools

| Field | Type | Description |
|-------|------|-------------|
| `builtin` | array | Built-in tool names |
| `custom` | array | Custom tool names |
| `mcp` | array | MCP server tool names |
| `direct` | array | Overrides the derived surface: exactly these tools are injected, the rest of `builtin` stays reachable from inside a program. Rarely needed — see [REPL surface](#repl-surface-declaring-repl-switches-the-tool-surface) |

Built-in tools:

| Tool | Purpose | Notes |
|---|---|---|
| `Read` | Read a file, optionally a line range | |
| `Write` | Write a file | Classed as a write; passes policy and approval |
| `Grep` | Content search | |
| `Glob` | Path search | |
| `Bash` | Run a shell command | Extra blocked phrases via `settings.json` `tools.restricted_bash_phrases`; `permission_mode: "bypass"` skips the built-in floor and all approvals |
| `WebSearch` / `WebFetch` | Web data source | Configured on the engine, not the agent — see the `web` section below |
| `CodeNav` | Symbol navigation over the workspace | |
| `AskUserQuestion` | Ask the user and wait for an answer | |
| `TodoWrite` / `TodoRead` | Per-agent todo list | Held in process memory: not persisted, and every session the process serves shares one list |
| `Spawn` | Spawn a child agent | |
| `Collect` | Collect spawned results | Auto-granted when `Spawn` or `Team` is declared |
| `ListTeams` / `Team` / `TeamSession` | Discover and hand work to other Teams | Parameters, and how the answer comes back, are in `builtin/skills/heron-ai-config/references/handoff.md` |
| `State` | Read/write the agent's cross-session todo state (goal, next_steps, …) | Unfinished `next_steps` are injected each turn as a `[待办清单]` block; the other blocks are read on demand through the State tool (see [State Tool](#state-tool)) |
| `Config` | Read the configuration this runtime is serving: flow graph, team calls, agent prompts and models | The published snapshot, with `settings.json` overrides already applied — not the files on disk |
| `Record` | Read this conversation's event timeline and published records | `layer` = `all` / `flow` / `team` / `agent` / `trace`; another session id is refused |
| `Logs` | Read and filter the engine's log for one day | Filter by `level` / `span_id` / `contains`; defaults to the current session |
| `Knowledge` | Knowledge wiki: distill session events, search/list pages, read with transclusions expanded, inspect links/backlinks/graph/tags, archive expired pages, reindex, or propose/apply curation | `action` = `learn` / `gc` / `list` / `find` / `read` / `links` / `graph` / `tags` / `reindex` / `curate`; `session_id`, `model`, `scope`, `kind`, `topic`, `tag`, `id`, `query`, `status`, `limit`, `apply` are optional |
| `Define` | Create Agent/Team definitions from inside a conversation | See `builtin/skills/heron-ai-config/references/define.md` |
| `REPL` | Run a script that orchestrates several tool calls | **Only when** `settings.json` sets `tools.repl.enabled`. The program has no permission settings of its own: every step runs under the runtime's `permissions` section ([settings.md](./settings.md#permissions)) unless `permission_mode` is `bypass`, so a step marked `allow` runs unattended and a step marked `ask` **pauses the program there** — the turn parks as `waiting_approval`, and approving it resumes the same program with the finished steps replayed (that needs `hitl.enabled`) |
| `ScheduleWakeup` / `CancelWakeup` | Wake a session later | **Only under `--serve`**, the one mode whose process outlives its turns |

A tool must be both listed here and declared in the agent's `tools.builtin` to
be visible to the model. Declaring a name that the registry does not know has
no effect and produces no error at load time.

#### REPL surface (declaring `REPL` switches the tool surface)

Declaring `REPL` in `tools.builtin` is the whole switch. It moves the code tools
into the program, so the definition lists REPL plus the tools that are **not**
code work:

```yaml
tools:
  builtin: [REPL, Team, TeamSession]      # the code tools are implied
```

| | `REPL` declared | `REPL` not declared |
|---|---|---|
| Injected into the request | `builtin` minus the code tools | `builtin` unchanged |
| Callable from inside a program | `Bash` `Read` `Write` `Grep` `Glob` | nothing |
| Callable at all | `builtin` plus the code tools | `builtin` |

The code tools are a constant (`types.REPLCodeTools`), not a second config list:
"which tools are code tools" is a property of the engine, and repeating the set in
every definition is a second place to get wrong. Listing one of them next to
`REPL` is implied rather than wrong — `--check-config` prints a note for it and the
runtime moves it into the sandbox either way.

The two surfaces never overlap: a tool is either injected or bound inside the
program. `REPL`'s `code` parameter description lists exactly the sandbox half, and
a call to a sandbox tool at the conversation layer is refused with the call site
named (`call it inside a program as tools.Bash({...})`) instead of "not allowed".

Declaring REPL also grants the code tools: an Agent that declares only `[REPL]`
can still run `tools.Bash`. That is deliberate — the alternative is a code box with
nothing in it — but it means `builtin` no longer reads as a verbatim permission
list.

##### tools.direct (explicit override)

`direct` overrides the derivation, for a surface that is neither "everything
declared" nor "REPL only": the tools it leaves out stay callable from inside a
program. It is normally not written at all.

```yaml
tools:
  builtin: [Bash, Read, Write, REPL]
  direct:  [Bash, REPL]        # Bash stays a direct call, Write is sandbox-only
```

`--check-config` rejects the two `direct` shapes that would otherwise fail
silently:

- a `direct` name that `builtin`/`custom`/`mcp` do not declare — the schema loop
  skips unknown names, so the definition would lose a tool it claims to have;
- builtin tools left out of `direct` while `REPL` is not injected — those tools
  would have no caller at all (this includes a `builtin` that never declares REPL).

Two consequences worth knowing either way:

- **Hand-off tools never bind inside a program.** `Team`, `Spawn` and `Collect`
  dispatch work that finishes after the synchronous run ends, so the sandbox
  refuses to bind them. They have to be injected — listing them in `builtin`
  alongside `REPL` is what keeps them reachable.
- **Tools a Skill grants land on the `builtin` side.** A skill's `tools:` list is
  appended to `tools.builtin` for that call; under a REPL surface a granted code
  tool is reachable from inside a program, not as a direct call.

### web (data source for `WebSearch` / `WebFetch`)

The web tools' data source is **not** configured on the agent: it lives in the
`web` section of `.agents/settings.json` and is shared by every agent. The
default provider is keyless, so `WebSearch` works out of the box with an empty
`web` section; the smallest configuration that sets anything is a single key:

```json
{ "web": { "api_key": "..." } }
```

Note the trap: the snippet above does **not** switch providers — `provider` is
still `duckduckgo`, which is keyless, so the key is simply ignored. To use a
keyed provider you have to name it explicitly:

```json
{ "web": { "provider": "tinyfish", "api_key": "..." } }
```

| provider | WebSearch | WebFetch | key | built-in endpoint |
|----------|-----------|----------|-----|-------------------|
| `duckduckgo` | yes (**default**) | no | keyless | `https://api.duckduckgo.com/` |
| `tinyfish` | yes | yes | required | `api.search.tinyfish.ai` / `api.fetch.tinyfish.ai` |
| `brave` | yes | no | required | `https://api.search.brave.com/res/v1/web/search` |
| `tavily` | yes | yes | required | `api.tavily.com/search` / `api.tavily.com/extract` |
| `direct` | — | yes | keyless | local direct fetch, no external API |

`provider` governs search. Fetch follows it by default, and since `brave` and
`duckduckgo` expose no fetch API they fall back to `direct` (a local direct
fetch) instead of erroring. Write `fetch.provider: direct` to force local
fetching regardless of the search provider.

| Field | Type | Description |
|-------|------|-------------|
| `provider` | string | `duckduckgo` (default) / `tinyfish` / `brave` / `tavily` |
| `api_key` | string | Provider API key; required by `tinyfish`, `brave`, `tavily` |
| `search.url` | string | Override the search endpoint; empty = provider built-in |
| `search.max_results` | integer | Result cap, default `10` |
| `search.location` | string | Country code, `tinyfish` only |
| `search.language` | string | Language code, `tinyfish` only |
| `search.timeout_ms` | integer | Per-request timeout, default `30000` |
| `fetch.provider` | string | `tinyfish` / `tavily` / `direct`; empty = follow `provider` |
| `fetch.url` | string | Override the fetch endpoint; empty = built-in for the effective provider |
| `fetch.format` | string | `markdown` (default) / `html` / `json` |
| `fetch.timeout_ms` | integer | Per-request timeout, default `45000` |

`api_key` has three sources, highest priority first: `web.api_key` in
plaintext > the `WEB_SEARCH_API_KEY` environment variable >
`env.WEB_SEARCH_API_KEY` in `settings.json`. The `env` section means "inject
into child processes", which the in-process web tools cannot see, so the engine
lifts it up explicitly as the last resort. The variable name is deliberately
vendor-neutral: the provider and its key are swapped as a pair.

Behaviour worth knowing:

- **Fail-closed is per provider**: only providers that need a key (`tinyfish`,
  `brave`, `tavily`) report an error when the key is missing, and they never
  fire the request. `duckduckgo` and `direct` are keyless and pass through.
- **DuckDuckGo is not a web search engine**: the default hits the Instant
  Answer API, which only answers encyclopedic / entity-style queries. Ordinary
  search terms return nothing (`best web search api` yields an empty result
  set), so for real search results configure a key for `tinyfish`, `brave` or
  `tavily`.
- **Private URLs never leave the machine**: `localhost` / intranet targets are
  downgraded to a local direct fetch instead of being sent to a third-party
  provider. Downgrading and *allowing* are separate decisions — whether the
  direct fetch is permitted is still governed by `AllowPrivateHosts`.

### loop

| Field | Type | Description |
|-------|------|-------------|
| `max_rounds` | integer | Max LLM turns per execution. The single round ceiling; only `runtime.max_agent_rounds` (when this is unset) is consulted as a default |
| `tool_execution` | string | `sequential` forces one tool call at a time; omit it (default) to run read-only calls of one response in parallel |
| `async_tools` | array | Tool names allowed to create durable async tasks |
| `stuck` | object | Stall detection group: `max_same_tool_calls` (default 5), `max_no_progress_rounds` (10, counts rounds without new evidence), `max_same_model_texts` (3), `max_repeated_reads` (10), `max_same_failure_class` (3, consecutive failures of one tool with the same error class; warns once before stopping), `action` (`ask_user` default, or `fail`). Enabled by default |
| `max_model_retries` | integer | Retries for transient provider failures (context-limit recovery is separate and tried once) |

Removed keys are rejected at load with an error naming the key.

### context

`context` controls the bounded messages sent to the model. The complete
transcript remains available to the current AgentTurn, while the Active Context
may be compacted before the next model call.

| Field | Type | Description |
|-------|------|-------------|
| `max_input_tokens` | integer | Optional capacity **override** for runtimes that cannot expose the model profile. Omit it: the value comes from `models.json`, and writing a smaller number here shrinks the window (compaction then triggers proportionally earlier). It is not a token-cost cap — use `budget.max_input_tokens` for that. |
| `target_ratio` | number | Target Active Context ratio after compaction (default 0.45) |
| `compaction_threshold` | number | Ratio that triggers compaction (default 0.90); must stay above `target_ratio` or loading fails |
| `max_tool_output_chars` | integer | Per-tool-result character limit. Omit to derive it from the window (10% of capacity, in characters) |
| `compactor` | string | `llm` (default) or `mechanical` |

If `max_input_tokens` is omitted, the runtime uses the selected model profile's
`maxInputTokens` when available.

Compaction is the expensive path: each run costs one summarisation call over
everything dropped, resets the cached prompt prefix, and can interrupt a turn
mid-task. Trigger late and free a lot at once rather than creeping down in small
steps.

### budget

`budget` limits one AgentTurn independently from the context window:

| Field | Type | Description |
|-------|------|-------------|
| `max_input_tokens` | integer | Maximum cumulative model input tokens |
| `max_output_tokens` | integer | Maximum cumulative model output tokens |
| `max_file_changes` | integer | Maximum Workspace write operations |
| `max_tool_output` | integer | Maximum cumulative Tool output characters |

Zero means no explicit limit for that dimension. Round limits live only in
`loop.max_rounds`; `runtime.max_agent_rounds` is the default for definitions
that leave it unset (no min across fields).

### structured_output

| Field | Type | Description |
|-------|------|-------------|
| `type` | string | Output format, usually `json` |
| `schema` | object | JSON Schema definition |

### completion

Task-level completion evidence. All keys are opt-in, so a plain conversational
Agent keeps its current behaviour.

| Field | Type | Description |
|-------|------|-------------|
| `require_tool` | boolean | The turn must call at least one tool |
| `required_tools` | array | Which tools must be called |
| `require_tool_success` | boolean | At least one required tool must succeed |
| `require_workspace_read` | boolean | The workspace must have been read |
| `require_workspace_change` | boolean | The workspace must have been modified |
| `require_structured_output` | boolean | `structured_output` must have been produced |

### hitl

| Field | Type | Description |
|-------|------|-------------|
| `enabled` | boolean | Enable human-in-the-loop |
| `timeout` | string | Approval timeout |
| `require` | list of tool names | Tools that always need a human answer, beyond what the runtime already asks about. A tool listed here parks the turn as `waiting_approval` even when its own answer would be "routine" — this is how one Agent can treat `Define` as consequential while every other Agent keeps it unattended. Requires `enabled: true`; with HITL off the call is denied instead of silently running |

**`require` matches the name of the tool a step calls — nothing else.** That
distinction decides what a shell-writing program escapes: a step that writes a
file with `Bash` calls `Bash`, not `Write`, so `require: [Write]` leaves it
unattended. Requiring `Bash` closes that path but gates every read too, because
the entry is a tool name and the shell has no per-command granularity.
`restricted_bash_phrases` in `settings.json` is the only mechanism that inspects
what a command would do (the built-in floor is on by default; top-level
`permission_mode: "bypass"` skips it together with every other approval, a
restart-required operator setting);
`--check-config` warns when an Agent declares a program tool and still requires
only a write tool.

Approval is a durable checkpoint, not a blocking read from a terminal: the turn
ends as `waiting_approval`, the pending approval carries the tool, the reason and
the arguments, and the answer comes back through the host — `POST /api/sessions/{id}/approvals`
on a `--serve` instance, the JSON-RPC `approve` method, or `--approve <id>` on the
CLI. Without this flag an `ask` decision cannot be answered, and the call is
reported as denied instead of waiting forever.

### hooks

| Field | Type | Description |
|-------|------|-------------|
| `event` | string | Hook event: `on_start`, `on_tool_start`, `on_tool_end`, `on_error`, `on_end` |
| `command` | string | Shell command to execute |
| `timeout` | string | Command timeout; default `10m` |
| `async` | boolean | Run in the background: do not wait for it and do not abort the step on failure (failures are logged) |

### ~~handoffs~~ (not a field)

There is no `handoffs` field: `AgentConfig` does not define one, and a
`handoffs:` key in frontmatter is silently ignored by the YAML decoder. Cross-agent
delegation goes through the Flow's `can_activate` bindings plus the `Team` /
`ListTeams` / `Spawn` tools.

## State Tool

`State` 是 agent 的待办与备忘（区别于 knowledge 的固化知识）。它在磁盘上是一个**目录**：一个 block 一个文件，外加一份 `index.md` 摘要。状态按**agent 实例**隔离：共享 team 实例按会话一份（同一会话内该 agent 的多次调用共享），isolated 实例（`<flow_session_id>:<team>:<seq>`）各有一份，互不可见。

**只有未完成的 `next_steps` 每轮注入 prompt**（`state_todo` 上下文块，注入为 `[待办清单]`，最多 12 条、每条截断 120 字符，已完成的条目被隐藏）；其余 block 与指针仍按需：引擎注入一段固定指针（`state_pointer`，`Placement: system`、`Stability: stable`）说明目录位置和读取规则，条目靠 agent 调 `State` 按需读取。原因：把整份快照拼进 prompt 会把上一轮的结论当成这一轮的结果，实测导致多 agent 协作时答非所问；只注入未关闭的 todo 不带入已完成结论，并让待办清单随关闭项变短。

在 `tools.builtin` 声明 `State` 后，agent 可调用：

```text
State(action="list")                                        → 读索引：有哪些 block、条目数、in_progress 数、updated_at
State(action="list",   field=<block>[, include_completed])   → 读一个 block 的条目（next_steps 默认隐藏 completed）
State(action="add",    field=<block>, text=<内容>[, status=]) → 追加条目（id 自动生成），返回 id 与条目数
State(action="remove", field=<block>, id=<条目id>)           → 删除条目
State(action="update", field=<block>, id=<条目id>[, text=][, status=]) → 改文本/改状态；field="goal" 时改写 goal
State(action="get",    field=<block>, id=<条目id>)           → 读单条目
State(action="clear",  field=<block>[, status=completed])    → 清空整块或按状态清理
```

- `block` 取值：`goal` / `confirmed` / `open_questions` / `decisions` / `next_steps` / `workspace` / `record_ids`。
- agent 只能操作**自己的** state，无法越权访问其他 agent；同一 agent 实例的并发轮次共享该实例目录，写锁按实例 + block 隔离。
- 默认磁盘布局（agent 实例作用域）：

```
.agents/data/sessions/<flow_session_id>/agent-state/<instance>/<agentID>/
├── index.md
├── goal.md
├── next_steps.md
├── confirmed.md
├── decisions.md
├── open_questions.md
├── workspace.md
└── record_ids.md
```

其中 `<instance>` 取 `TeamSessionID` 去掉 flow 会话前缀后的片段（共享实例如 `dev-lead`，isolated 实例如 `analyze:19`）。会话归档或删除时整个会话 `agent-state/` 随之清理。
- 容量：team 的 `state.max_chars` / `state.max_items` 同时约束 State 工具块；未配置时每块默认 `max_chars=8000`、`max_items=20`。单条文本上限：`goal` 1000 字符、`next_steps` 300 字符、其他列表 500 字符。
- 写入是**校验后拒绝**：超文本上限、块已满或编码后超 `max_chars` 会返回可操作错误且不改已有输出，不再截断或静默丢弃条目。达到 `max_items` 时追加新条目会回收最老的 `completed` 条目并在结果中报告 id；没有可回收条目则拒绝，提示先 `clear`/`remove`。
- 条目 id 为随机短 id（`i-<8 hex>`），跨进程重启唯一；`update`/`remove`/`get` 遇到重复 id 返回歧义错误。
- `next_steps` 是 todo 列表，条目带 `status`：`pending` / `in_progress` / `completed`（默认 pending）。**任何时刻最多一条 `in_progress`**，第二次写入会被拒绝并提示先完成或标记已有条目。
- `status` 只在 `next_steps` 上生效；其他 block 传入会被忽略（`update` 会报错）。
- 每个条目记录 `added_by`（谁加的）和 `handled_by`（谁处理的），格式 `agent名(实例号)`，如 `role-actor(e-1)`。
- `goal` 由 agent 自己设（`action="add"` 或 `action="update"`, `field="goal"`），引擎不再用 call 的 `responsibility` 自动填充；任务切换时应覆盖 goal 并清理旧 block。没有跨会话全局 state 与旧文件迁移。
- 不要把本轮答复写进 state（引擎也不再自动写入），答复由 session/records 承载。长报告写 record 或文件，State 只放短句。

详见 `docs/generic-engine/26-state-redesign.md`。

## Private Knowledge

Private Agent knowledge belongs below the Agent directory:

```text
.agents/agents/my_agent/knowledge/
├── index.md                  # generated topic index
└── domain/
    ├── index.md              # generated index for this topic
    └── domain-rule.md
```

`index.md` (at the knowledge root and inside each `<topic>/`) is the generated
navigation file and is not itself treated as a knowledge entry. Agent-private
knowledge is loaded with the Agent's scope and is not automatically exposed to
other Agents.
