# Team Configuration

`Flow` 负责调度 Team，Team 负责组织自己的 Call。
Call 是 Team 内部的一次执行定义，目标可以是 Agent、Shell Command、Webhook 或 Classify。
Call 不是额外的编排层，用户需要理解的主层级仍然是：

```text
Flow → Team → Call → Agent / Command / Webhook / Classify
```

## Structure

```yaml
id: diagnose_team
goal: 通过快照、探索和分析形成诊断结论。

calls:
  snapshot:
    type: command
    command:
      command: bash .agents/skills/<skill-id>/scripts/git_snapshot.sh
      timeout: 30s
    output:
      record: GitSnapshot

  explorer:
    type: agent
    agent: explorer
    responsibility: 只读检查 Workspace，补充诊断事实。
    output:
      record: ExplorationReport

  diagnose:
    type: agent
    agent: root-cause-analyst
    depends_on: [snapshot, explorer]
    inputs:
      flow_records: [GitSnapshot, ExplorationReport]
    output:
      record: DiagnosisReport

output:
  from: diagnose
  record: DiagnosisReport
  scope: flow
  description: "root_cause(根因一句话)、affected_files(涉及文件)、evidence(证据引用)"
```

`calls` 只是 Team 内配置的调用集合，不是一个额外的协作层级。
调用的类型由 `type` 决定：

```text
agent → 调用本地 Agent，内部运行 Model / Tool Loop
command  → 调用固定 Shell
webhook  → 调用固定 URL
classify → 让决策模型回答几个带类型的问题，判定写进 record 供 Flow 分支（见 flow.md）
```

Command 脚本可以由 Skill 打包。推荐不要使用全局
`.agents/scripts/`：

```text
.agents/skills/<skill-id>/
├── SKILL.md
└── scripts/
    └── check.sh
```

Team 调用：

```yaml
command:
  command: bash .agents/skills/<skill-id>/scripts/check.sh
```

这样 Skill 可以作为一个完整目录复制到另一个 Flow 中复用。

### Command 的参数与模板

`command` 支持 `args`（位置参数）与 `env`（环境变量），两者的值都支持
`${...}` 占位符。占位符分两类：

**会话标识**（固定字段）：

| 占位符 | 取值 |
|---|---|
| `${flow_session_id}` | 当前 FlowSession ID |
| `${flow_turn_id}` | 当前 FlowTurn ID |
| `${team_id}` / `${team_turn_id}` | 当前 Team / TeamTurn ID |
| `${call_id}` / `${call_turn_id}` | 当前 Call / CallTurn ID |
| `${attempt}` | 当前尝试次数 |
| `${recovery_of}` | 被恢复的 CallTurn ID（无则为空） |

**SharedRecord 字段**（把上游记录的值传进确定性命令）：

| 占位符 | 取值 |
|---|---|
| `${records.<Name>.Summary}` | 名为 `<Name>` 的记录的 `summary` |
| `${records.<Name>.Data.<field>}` | 该记录 `data` 里的 `<field>` |
| `${records.<Name>}` | 简写，等价于 `.Summary` |
| `${records.<Name>.RecordID}` / `.Name` | 记录 ID / 名称 |

`<Name>` 必须是该 call 在 `inputs` 里声明为输入的记录（`flow_records` /
`team_records` / `records`）。

三种写法不是同义词，选错会静默拿不到数据：

| 写法 | 匹配范围 | 什么时候用 |
|---|---|---|
| `user_message: true` | 用户本轮原始输入 | 需要用户输入的 call |
| `flow_records: [X]` | **Flow 级**记录集合 | 引用其他 Team 的产出，或已被提升到 Flow 的记录 |
| `records: [{from, record}]` | 指定 call 的产出（含同 Team 内的前序 call） | 同 Team 内的顺序依赖 |

`flow_records` 与 `team_records` 都只在 **Flow 级**集合里按名字匹配（`internal/runtime/team`
的 `selectCallRecords`）；同一 Team 里"前一个 call 刚产出、后一个 call 要引用"必须用
`records` + `from`，写 `flow_records` 会报 `record "X" not found among call inputs`。

示例——把上游记录里的目标值传给 shell 脚本：

```yaml
build_target:
  type: command
  command:
    command: "bash .agents/skills/build/scripts/build.sh"
    env:
      BUILD_TARGET: "${records.BuildTarget.Data.repo}"
      HERON_FLOW_SESSION_ID: "${flow_session_id}"
  inputs:
    flow_records: [BuildTarget]
```

> **缺字段 = 报错**。若 `${records.X.Y}` 引用的记录或字段不存在，该 command call
> 以 `failed` 结束，**不会**替换成空字符串。这是有意为之：静默传空会让命令带着
> 错误的值继续跑（正是这个议题要消灭的失败模式）。请确保 `inputs` 声明了需要的记录。

### Webhook call

`type: webhook` 把这一跳交给一个 HTTP 端点：不碰工作区、不启动模型，收到响应就结束。
用于"走到这一步就通知/触发外部系统"，以及把外部服务的返回带回成下一条 call 的输入。

```yaml
calls:
  notify:
    type: webhook
    webhook:
      url: "https://example.com/hooks/review-done"   # 必填
      method: POST                 # 缺省 POST
      headers:
        X-Source: heron
      timeout: 15s                 # 未写 call 级 timeout 时生效
      idempotency_key: "${flow_session_id}:${team_turn_id}"
      replay_policy: idempotent    # never（缺省）| idempotent | allow
    inputs:
      flow_records: [DiagnosisReport]
    output:
      record: NotifyReceipt        # 响应写进这条记录

  ping:                            # 只要一个 URL 时可以写成缩写形式
    type: webhook
    url: "https://example.com/hooks/ping"
```

**请求体固定为这份 JSON**，和 `inputs` 的写法无关：

| 字段 | 内容 |
|---|---|
| `input` | 本次 call 收到的输入文本 |
| `records` | 本次 call 声明的输入记录（完整的 `SharedRecord`） |
| `flow_session_id` / `flow_turn_id` | 当前会话与轮次 |
| `team_id` / `team_turn_id` | 当前 Team 与 TeamTurn |
| `call_id` | 本次 call 的名称 |

- 请求头总会带 `Content-Type: application/json`，`headers` 里的键值原样覆盖。
  **只有 `idempotency_key` 会展开 `${...}` 占位符**（会话标识与 `${records.*}`，
  同 command 的占位符表），`url` / `method` / `headers` 都按字面值发送。
- 超时先看 call 级 `timeout`，再看 `webhook.timeout`；都没写时按 60 分钟兜底。
- **2xx 才算完成**。响应体被整段读回作为本次 call 的 `reply`；非 2xx 判 `failed`，
  错误是 `webhook returned status <N>`，网络错误与超时同样判 `failed`。
- 配了 `output.record` 时，只要收到响应就写记录（不论状态码）：`kind` 是
  `webhook_result`，`summary` 是去掉首尾空白的响应体，`data` 是 `{status_code, body}`。
  连不上或超时没有响应，也就没有记录。
- **重放策略**：恢复一轮（`recovery`）时默认拒绝重发 —— `replay_policy` 缺省即 `never`，
  该 call 直接判 `failed`（`webhook replay is not allowed by replay_policy`）；`allow`
  允许重发；`idempotent` 要求同时写 `idempotency_key`，它作为请求头 `Idempotency-Key`
  发出，重复请求由对端按这个键去重。校验在加载期，缺 key 报
  `replay_policy idempotent requires idempotency_key`。

## Fields

| Field | Type | Description |
|---|---|---|
| `id` | string | Team identifier |
| `goal` | string | Team 目标 |
| `calls` | object | Team 内的 Agent、Command、Webhook 配置 |
| `output` | object | Team 对外发布的 SharedRecord |
| `state` | object | State 扩展配置：`enabled` 控制会话级快照落盘；`max_items` / `max_chars` 同时约束该快照与 State 工具块 |
| `workspace` | object | 执行后端（local / 远程 SSH），见 [workspace](./workspace.md) |

`output.description` 是自由文本：说明产出 record 的 `data` 里每个字段的含义。外层
`SharedRecord` 字段由引擎固定；`data` 内部字段不校验，但写进 `description` 会随
`produces` 一起出现在 `ListTeams` 目录中，下一个调用方据此知道怎么读。

> Team State 与 per-call Agent State 只落盘，**不再拼进 prompt**：把上一轮的答复当作
> `next_steps` 注入，会让它成为下一轮任务的"结论"。Agent 的 state 是一个目录
> （`state/index.md` + 每 block 一个文件），按 agent 实例隔离存储，未完成的
> `next_steps` 每轮以 `[待办清单]` 注入 prompt，其余 block 走 `State` 工具按需读取（见
> [agent.md](./agent.md#state-tool)）；Team/per-call state 没有读取
> 工具，仅作为审计与恢复记录保留 `record_ids` / `workspace` 引用。

### Call

| Field | Type | Description |
|---|---|---|
| `type` | string | `agent`、`command`、`webhook` 或 `classify` |
| `agent` | string | `agent` 使用的 Agent 定义 |
| `command` | string/object | `command` 类型使用的 Shell |
| `webhook` / `url` | object/string | `webhook` 类型使用的 URL |
| `depends_on` | array | Team 内其他调用的名称 |
| `inputs` | object/array | 显式输入和 SharedRecord |
| `output` | object | 本次调用发布的 SharedRecord |
| `responsibility` | string | Agent 的职责说明 |
| `timeout` | string | 本次调用超时时间 |

## 调度规则

```text
没有依赖的调用 → 自动并行
有依赖的调用   → 依赖完成后执行
依赖多个调用   → 读取声明的 SharedRecord 后执行
```

Team 不要求必须有默认 Agent，也不要求必须有汇总 Agent：

```text
Review Team
  ├── Security Agent
  ├── Performance Agent
  └── Maintainability Agent
```

如果需要汇总，配置一个普通的 Agent 即可，不需要特殊的
`default_agent`、`worker` 或 `aggregator` 类型。

## SharedRecord

Team 内外的信息通过 SharedRecord 传递：

```text
Diagnose Team
  → DiagnosisReport

Fix Team
  ← DiagnosisReport
  → ChangeSet

Test Team
  ← ChangeSet
  → VerificationReport
```

调用不会自动读取全部历史。需要什么信息，就在 `inputs` 中声明什么信息。

`Team` 工具派发时还可以用 `records: [名称]` 显式携带 Flow record：对方无需在 `inputs`
中声明也能读到，调用方只能传自己读得到或自己产出的 record。

## Terminology

`Call` 是 Team 的执行项，不是独立的协作实体：

```text
Team
├── Call: Agent
├── Call: Shell Command
└── Call: Webhook
```

运行时不再使用 `Member` 作为核心概念。历史 session 中的
`member_id`、`member_turn_id` 等字段只作为旧数据迁移输入，不作为当前
配置或运行时 API。
