# Flow Configuration

A flow binds Team definitions into one collaboration network and identifies the
entry Team. Teams are peers: no Team has a special role, and the only
structural difference between them is which one the Flow enters first. Flow execution state belongs to FlowSession and is persisted in
`.agents/data/sessions/<flow_session_id>/{flow,team,agent}.jsonl` (three
per-layer event streams; `evidence.jsonl` holds Flow-scope SharedRecords).

## Structure

```yaml
id: blog_writer_flow
entry: research

teams:
  research:
    team: research_team
    inputs:
      user_message: true
    on_proceed: [writing]

  writing:
    team: writing_team
    depends_on: [research]
    inputs:
      - from: research
        record: ResearchReport
    on_proceed: [review]

  review:
    team: review_team
    depends_on: [writing]
    inputs:
      - from: writing
        record: BlogDraft
```

## Fields

| Field | Type | Description |
|-------|------|-------------|
| `id` | string | Flow identifier |
| `entry` | string | Flow-local name of the Team every FlowTurn starts at. It is the only Team nobody activated, so it has no one to return to |
| `teams` | map | Team bindings, keyed by Flow-local Team name |
| `workspace` | object | Execution backend (local / remote SSH), 见 [workspace](./workspace.md) |
| `allow_user_task_continue` | bool | Optional, default `false`. When true, a user message that names an existing isolated task's `task_key` is routed straight to that task instance, bypassing `entry`; a session with exactly one open task waiting for the user (a task whose latest turn stopped awaiting user input) also routes to that task; a normally finished task is not waiting and is continued through the entry Team with `Team(continue_of=...)`; naming two different `task_key`s, or a message with an explicit target, still follows the normal path. Several instances under one `task_key` are not ambiguous: the instance waiting for the user wins when it is the only one waiting, otherwise the most recently active open instance, and failing that the most recently touched one. The task keeps its original dispatcher as owner |
| `subscriptions` | list | Optional, and only acted on when `allow_user_task_continue` is true. Teams to wake with a bounded `TaskSummary` whenever an isolated task turn ends (a user-started direct task or a Team tool dispatch). Each entry: `subscriber` (flow binding; skipped when it names the task's own Team, the task's activator, or no binding in this Flow), optional `of` (source Team names), optional `events` (`done` / `failed` / `need_authorization`; `waiting` is never delivered), optional `mode` and `user_facing` (accepted but not read by the runtime) |
| `events` | list | Optional external triggers: which event starts a turn at which Team, separate from `subscriptions` (that one is team-to-team milestone mail, this one is an external entry point). Each entry: `id` (unique within the flow), `on` (with `source` exact and `type` exact or a trailing `*` prefix), `team` (a shared binding — an isolated one is refused at load), optional `filter` (one field comparison `path == value` over `payload.` or `trigger.` fields), optional `dispatch` (maps a `${dispatch.<key>}` name to such a field path; a path the event does not carry is left out, so a command call referencing it fails on the missing param rather than running with an empty value) Field paths are `payload.a.b` or one of the closed trigger fields `trigger.source` / `trigger.event_id` / `trigger.type` / `trigger.fired_at` / `trigger.kind`. `inputs` is **Inert**: the key is not read (unknown keys are dropped by the decoder); input visibility comes from the target Team binding's `inputs.user_message`. Idempotency key is `(source, event_id)` at workspace scope: unique across flows and sessions, the first delivery runs and later ones answer `duplicate`. `origin: schedule` has no scheduler inside the engine (cron-team is a design draft); it is a reserved external marker a caller may set explicitly. |

Permissions are **not** here: they are one global posture in
`settings.json` ([settings.md](./settings.md#permissions)), because "may a run on
this machine execute commands" is a property of the machine, not of the job.

### Team binding

| Field | Type | Description |
|-------|------|-------------|
| `team` | string | Team definition under `.agents/teams/` |
| `can_activate` | []string | Teams this binding may hand work to. Any Team may declare it. Declaring it narrows the `Team` tool's `subagent_type` enum and rejects every other target at runtime; a binding that declares nothing is **not** restricted — any Team in the Flow can be dispatched to |
| `depends_on` | []string | Teams that must finish first |
| `lifecycle` | string | `shared` (default: one session per FlowSession, reused by every dispatch) or `isolated` (one instance per task). 加载期拒绝两种非法组合（`--check-config` 同样报错）：`isolated` 未声明 `inputs.user_message: true`，以及**入口 Team**（`entry`）声明 `isolated` |
| `inputs` | object/list | User message and SharedRecord inputs |
| `on_proceed` | list or object | Fixed routing when the Team ends with `proceed` |

### How a result is routed

Routing follows from who activated whom. There is no designated coordinator.

```text
entry ──activate──▶ A ──activate──▶ B
                    ▲                │
                    └──── result ────┘   B returns to A, the Team that activated it
```

- **activate**: a Team names Teams in `next.teams`. They must be listed in its
  `can_activate`; naming anything else fails the FlowTurn. Several targets run
  in parallel.
- **Return**: when a Team finishes with `proceed` and its binding has no
  `on_proceed`, its result goes back to the Team that activated it. The Team it
  returns to is woken once per batch, however many of its siblings finish
  together, and sees all of their records.
- **Entry**: nothing activated the entry, so when it finishes there is no one to
  return to. The FlowTurn ends and the FlowSession waits for the next user
  message.
- **Same Team, different activators**: a Team returns to whoever activated it
  this time, so one Team can be activated by the entry directly and by another
  Team in the same Flow.

### User continuation of an isolated task

By default a dispatched isolated task belongs to the dispatcher that created it:
naming its `task_key` in a user message is refused by the ownership check. A
flow that sets `allow_user_task_continue: true` accepts such a message as a
continuation:

- When the message has no explicit `Team`/`TaskKey`/`NewInstance` and names an
  existing isolated task's `task_key` as a whole token, the runtime routes it
  straight to that task's instance instead of starting at `entry`. Naming two
  different keys stays on the normal path; several instances sharing one key
  resolve to the single instance waiting for the user, else the most recently
  active open instance, else the most recently touched one.
- If no task key is named, a session with exactly one open task whose latest
  turn is waiting for the user (`awaiting: user`) also routes to that task; two
  willing candidates are ambiguous and left to the entry team.
- The instance keeps its original dispatcher (the continuation does not take
  ownership), and its `TaskKey`/task context/authorization are reused.
- A direct task turn's answer is returned in `session.turn.ended.reply` (and
  the task's own result records such as `AnalysisReport`/`ChangeSet`); it does
  not publish a `CoordinatorReply`, because `entry` is not in the path. A
  reader that relays user-facing replies has to read `turn.ended.reply` for
  these turns.
- While the flag is on, a direct task turn publishes a `TaskBrief` flow record
  (task identity + user text + authorization) and each isolated task execution
  publishes a bounded `TaskSummary` flow record (`status`, ≤200-char summary,
  artifact names, metrics) — for a Team-tool dispatch as well as a direct task.
- Every isolated task turn finishing with `done` / `failed` /
  `need_authorization` (a `waiting` turn is not delivered) posts a summary
  mailbox message to every Team listed in `subscriptions` whose `of`/`events`
  match, then wakes the session (a pending
  summary for the same subscriber and task is coalesced into one message).
  The task's activator is skipped: its dispatch outcome already delivers the
  result.
- Every user message records a `session.user_input.routed` event carrying
  `target_team`, `task_key`, `new_instance` and `reason`
  (`task_key_reference` / `unique_waiting_owner` / `explicit_target` / `entry`).
- `GET /api/sessions/{id}/tasks` returns the derived task tree of a session
  (`nodes` with team/task_key/parent/status/awaiting/children, plus
  `by_task_key` owner index).

### on_proceed

`on_proceed` fixes the next step when a TeamTurn ends with the default
`proceed` route, instead of returning to the activator. The list form means
"activate these Teams":

```yaml
on_proceed: [writing, review]
```

The mapping form may set `action` and `teams` explicitly. `action` only
allows orchestration actions: `proceed`, `return`, `coordinate`,
`activate`, `fail`.

Session lifecycle is not configurable: a normally finished turn always
leaves the FlowSession in `idle` so the client can continue the
same `session_id`. Configuring `complete` or `wait_input` in `on_proceed`
is a load-time validation error.

### Classify calls

A Team can ask a decision model to decide something before it hands control on:

```yaml
calls:
  judge:
    type: classify
    state_from: Findings        # 或 user_message（默认）
    questions:
      - id: needs_code
        type: noul
        instructions: 这个问题需要修改代码吗？
    output:
      record: Judgement
```

`state_from` names where the material comes from: `user_message` (the default) is
the turn input, anything else is the name of an earlier record — the usual shape
being "an agent investigates, a classifier decides".

Reading `user_message` takes two declarations, not one: the Flow binding and the
Call each have to ask for it. Without them the turn input never reaches the Team,
and the call fails with `state_from "user_message" resolved to an empty input`
rather than classifying an empty prompt.

```yaml
teams:
  triage:
    team: triage
    inputs: { user_message: true }      # Flow → Team
```

```yaml
calls:
  judge:
    type: classify
    inputs: { user_message: true }      # Team → Call
```

Question types are the ones the decision API defines:

| type | you ask | you get | verdict |
|---|---|---|---|
| `noul` | a yes/no question | P(yes) 0..1 | `yes` / `no` by `noul_threshold` (default 0.5) |
| `choice` | a set of labels | the chosen label | that label |
| `score` | ordered levels | a weighted score | the score |

With more than one question, `verdict_from` must name the one whose answer becomes
the verdict — a Route matches a single value.

`output.record` is required: a classify call without it is a billed request nobody
consumes. The record's `data` carries `verdict`, plus every answer with its
confidence, so a branch can be explained after the fact.

The model is a catalog entry with `type: decision`; leave `model` empty to use the
first one offered. A missing decision model fails the call with that message
rather than falling back to a chat model that would answer in prose.

`classify` cannot be used for routing by itself — pair it with
`on_proceed.from_record`:

```yaml
on_proceed:
  from_record: Judgement
  routes: { "yes": [coding], "no": [answer] }
  default: [answer]
```

### Record-driven routing

A Team can hand the routing decision to a value produced during its own run
instead of naming the next Teams up front:

```yaml
on_proceed:
  from_record: Judgement
  routes:
    "yes": [coding]
    "no": [answer]
  default: [answer]
```

The verdict is read from `Data["verdict"]` of the record named by
`from_record` — the latest such record wins. An unmatched verdict goes to
`default`. If no record with that name exists yet, it also goes to `default`.

This is generic: any Call that writes a `verdict` field can drive routing, so a
classifier does not need its own routing syntax. The rules are checked at load
time — `from_record` cannot be combined with a fixed `teams` list, `routes`
requires `default`, and every Team named in `routes` or `default` has to be a
binding in the same Flow.

### Team failure

A failed intermediate Team is not an automatic replay request:

```text
Agent/model retry
  → AgentTurn failed
  → CallResult failed
  → TeamTurn failed
  → the Team that activated it
```

`Agent` may retry a transient model request inside the current AgentTurn.
After those retries are exhausted, the containing Team reports the failure to
the Team that activated it with `next.action=coordinate`. The Flow runtime
publishes a Flow-scope `TeamFailureReport` containing the failed Team, failed
Calls, and reason, and preserves successful sibling Team results.

`TeamFailureReport` is an ordinary record. A Team sees it only if it lists it in
its `inputs`, like any other record; the engine does not inject it. A Team that
activates others and wants to react to their failures should list it.

The activator is woken once for the batch and can aggregate:

- successful sibling SharedRecords;
- `TeamFailureReport` records, if listed in its inputs;
- records already persisted for the Flow.

If the entry itself fails there is no activator to report to, so the FlowTurn
fails. The failed Team is not automatically executed again. A dependent Team
whose inputs require the failed Team is skipped because its prerequisites are
not valid. Independent sibling Teams may complete normally. Running it again
requires an explicit new activation, normally from a new user turn.

A Team that reacts to a `TeamFailureReport` should treat it as an execution
result:

```text
- summarize the failed Team and reason;
- include successful sibling results;
- do not activate the failed Team again automatically;
- only activate it when the user explicitly asks to retry or there is a
  concrete, non-replay recovery plan.
```

### Background dispatch

When the runtime enables mailbox dispatch, the entry Team's `activate` may hand
a target to a background goroutine and end the FlowTurn at once; the result is
posted to the entry Team's inbox and the session is woken. It applies only to
targets that finish on their own: a target that declares `can_activate` runs
inside the current turn, because its own activations and their returns must be
handled.

## File Location

Flows are YAML files in `.agents/flows/`:
```
.agents/flows/
├── default.yml
└── blog.yml
```
