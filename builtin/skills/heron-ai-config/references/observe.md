# 看运行时：数据在哪、怎么读

排查时先确认自己读的是**哪一层**。三个错误最常见：按 Go 字段名 jq（得到 `null`）、
在 `team.jsonl` 找 team turn（分层不在那里）、按事件名找"失败"（终态统一叫 `ended`）。

## 0. 先看当下生效的是什么

`heron --serve` 起的配置页（`/config`）读的是**运行时快照**，不是重新解析文件：全局 Tab 的字段、每个 agent 实际用的模型、模型目录返回了什么，都在那一页。排查"我配了但没生效"时先看它，比读文件快——页面显示的就是这一轮真正在跑的值。用法见 `console.md`。

## 1. 落点

```text
.agents/data/                       # 工作区根（进程 cwd）下
├── logs/<YYYY-MM-DD>.log           # 全局执行日志，JSON 行，不按会话分文件
├── sessions/<fs_id>/               # 一次对话一个目录，续聊继续追加
│   ├── flow.jsonl                  # flow 层 + team turn 层
│   ├── team.jsonl                  # call 层（agent / command / webhook）
│   ├── agent.jsonl                 # agent 内部（模型输出、工具调用）
│   ├── evidence.jsonl              # Flow-scope SharedRecord（成品与依据）
│   ├── transcripts/<call>.json     # 由 agent.jsonl 重建的对话视图（不是第二份数据）
│   ├── checkpoints/<id>.json       # 续跑检查点
│   ├── tool-tasks/<id>.json        # 异步工具任务
│   ├── tmp/                        # 会话临时目录（$HERON_TMP_DIR）
│   ├── agent-state/<instance>/<agent>/ # 按 agent 实例隔离的 State 块
│   └── teams|agents/<...>/state.md # 状态快照
└── uploads/<hash>
```

`transcripts/` `checkpoints/` `tool-tasks/` `tmp/` `agent-state/` `uploads/` **按需生成**，不要假定存在。

## 2. 三层分流

| 文件 | 只包含 |
|---|---|
| `flow.jsonl` | `session.*`（会话与 turn）、`session.team_session.*`、`session.team_turn.*`、`session.record.*`、`session.recovery.*`、`session.mailbox.*`、`session.wakeup.*` |
| `team.jsonl` | `session.agent_session.*`、`session.agent_turn.*`、`session.command_turn.*`、`session.webhook_turn.*`、`session.approval.*` |
| `agent.jsonl` | `session.agent.model_response`、`session.agent.model_retry`、`session.tool_call.*`、`session.agent.feedback`、`session.context.compacted`、`session.rule.injected` |

两个高频误判：

- **`session.team_turn.ended` 在 `flow.jsonl`**，不在 `team.jsonl`。
- **`session.command_turn.*` 在 `team.jsonl`**（command 是 call），不在 `flow.jsonl`。

每行共有字段：`seq`（判先后用它，不要用行号）、`event_id`、`type`、`flow_session_id`、
`flow_turn_id`、`team_session_id`、`team_turn_id`、`team_id`（flow 局部名）、`call_id`、
`call_turn_id`、`call_type`、`attempt`、`recovery_of`、`created_at`、`payload`。
用不到的字段是 `null`，不代表数据不全。

## 3. 事件清单

**flow.jsonl**

| type | 含义 |
|---|---|
| `session.created` / `.updated` | 会话创建 / 更新 |
| `session.turn.started` / `.ended` | 一轮 flow turn 的生命周期。**终态只有一个事件**，怎么结束看 `stop_reason`，在等谁看 `awaiting` |
| `session.team_session.created` / `.updated` | team 会话（`isolated` 下同一 team 多个） |
| `session.team_turn.started` / `.ended` | team turn；**路由结果在这里** |
| `session.record.published` / `.consumed` | record 发布 / 被消费 |
| `session.recovery.*` / `session.mailbox.*` / `session.wakeup.*` | 恢复、信箱、自唤醒 |

**team.jsonl**

| type | 含义 |
|---|---|
| `session.agent_session.created` / `.updated` | agent call 的会话 |
| `session.agent_turn.started` / `.completed` | agent call 轮次；**消耗事实源在这里** |
| `session.command_turn.started` / `.completed` | command call |
| `session.approval.requested` / `.resolved` | 人工审批 |

**agent.jsonl**

| type | 关键字段 |
|---|---|
| `session.agent.model_response` | `payload.text`（**不是 `content`**）、`round`、`tool_calls`、`finish_reason`、`model`、`usage` |
| `session.tool_call.started` / `.completed` / `.failed` | `tool_name`、`arguments`、`content`、`exit_code` |
| `session.agent.feedback` | `content`（引擎追加的内部提示）、`round`、`raw_text`（结构化重试丢弃的原文） |
| `session.context.compacted` | `summary`、`dropped_count` |
| `session.agent.model_retry` | `round`、`attempt`、`delay_ms`、`reason`（`provider_error` / `empty_response`）、`error` / `error_class` |
| `session.rule.injected` | 条件规则按路径命中注入：`round`、`rule_id`、`trigger_path`、`trigger_kind` |

## 4. 关键 payload

| 事件 | 字段 | 含义 |
|---|---|---|
| `session.turn.started` | `payload.turn.input` | 本轮输入原文 |
| `session.turn.started` | `payload.turn.origin` | `user`（用户提问）/ `mailbox` / `wakeup` / `resume` / `tool` / `event`（外部事件）/ `schedule`（定时任务）。**只有 `user` 是用户提问** |
| `session.turn.ended` | `payload.stop_reason` | `end_turn` / `max_rounds` / `max_tool_calls` / `max_tokens` / `cancelled` / `refusal` / `failed` |
| `session.turn.ended` | `payload.awaiting` | `user` / `tool` / `approval` / 空（不再等任何人）。等工具、等审批**不是失败** |
| `session.turn.ended` | `payload.reply` | 给用户的答复；`intermediate=true` 时为空（那是进度） |
| `session.turn.ended` | `payload.team` | 写这条答复的 Team（`origin` 只说怎么被唤醒，不是归属） |
| `session.turn.ended` | `payload.limit` | 撞兜底上限时的结构化事实：`name` / `value` / `observed` / `top_pairs` / `recent` |
| `session.turn.ended` | `payload.deliveries[]` | 需独立送达用户的结果：`message_id` / `team_id` / `text` |
| `session.team_turn.ended` | `payload.team_result.turn.next.action` | `proceed` / `activate` / `return` / `coordinate` / `fail` / `wait_tool` / `wait_approval` |
| `session.team_turn.ended` | `payload.team_result.turn.stop_reason` / `.awaiting` | team turn 的两维终态（同名字段也在 payload 顶层） |
| `session.team_turn.ended` | `payload.team_result.reply` / `.records[]` / `.call_results[]` | team 的文本、产出、各 call 结果 |
| `session.agent_turn.completed` | `payload.call_result.status` | 非 `completed` 就看 `error` |
| `session.agent_turn.completed` | `payload.call_result.requests[]` | **消耗事实源**：一个元素 = 一轮模型调用 |
| `session.agent_turn.completed` | `payload.spawn` | 子 agent 回合：`{agent, key, parent_call_id}` |
| `session.record.published` | `payload.record.producer` | 归属（顶层 `team_id` 为空，看这里） |
| `session.record.consumed` | `payload.consumer_team` | 这条 record 交给了谁 |

字段一律 **snake_case**（`team_result` / `call_result` / `requests` / `usage` 也是）。
写成 Go 的 `Usage.PromptTokens` 会得到 `null` 且不报错。

## 5. 对话在哪看

| 你要看 | 去哪读 | 字段 |
|---|---|---|
| 用户提问 | `flow.jsonl` `session.turn.started` + `origin=="user"` | `payload.turn.input` |
| 模型每轮原始输出 | `agent.jsonl` `session.agent.model_response` | `payload.text` |
| 这一轮答了什么、谁写的 | `flow.jsonl` `session.turn.ended` | `payload.reply` + `payload.team` |
| 成品与依据 | `evidence.jsonl` | `summary` / `basis[]` |
| 工具过程 | `agent.jsonl` `session.tool_call.*` | `tool_name` / `arguments` / `content` |

下面这些是 `Bash` + `jq` 的写法，**任何角色都能跑**（`Bash` 不受路径限制）。能不能换成 `Read` 取决于你是谁：`.agents/data/**` 默认对文件工具关闭（报 `path is outside what this tool can read`），只有同时声明了 `Config` + `Record` + `Logs` 三个工具的运维角色拿到只读——那种情况下 `Read` 也读得到，而且它在事件流里留一条带路径的 `tool_call`，比 `Bash` 的命令字符串更好追溯。反过来，`heron://` 只有文件工具认，别写进 shell。

```bash
S=.agents/data/sessions/<fs_id>

# 人真正问的（排除 mailbox / wakeup / resume / tool / event / schedule 等非 user 来源）
jq -r 'select(.type=="session.turn.started" and .payload.turn.origin=="user") | .payload.turn.input' $S/flow.jsonl

# 每轮答复（intermediate 的进度行没有 reply）
jq -r 'select(.type=="session.turn.ended" and (.payload.reply // "") != "") | "\(.payload.team // "-")\t\(.payload.reply)"' $S/flow.jsonl

# 模型原始输出
jq -r 'select(.type=="session.agent.model_response") | "[r\(.payload.round)] \(.payload.text)"' $S/agent.jsonl

# 工具退出码
jq -r 'select(.type=="session.tool_call.completed") | "\(.payload.tool_name) exit=\(.payload.exit_code // "?")"' $S/agent.jsonl
```

一条用户消息会派生多个 turn（派发、结果唤醒、自唤醒各一轮）。按 `origin=user` 取提问，
按 `reply` 非空且 `intermediate=false` 取答复，中间那些是引擎自己接着跑。

### 5.1 三层的产出物对账

排"产出了但没接上"时，先确认看的是哪一层的产出：

| 层 | 产出字段 | 落盘位置 | 对账对象 |
|---|---|---|---|
| flow turn | `payload.reply`、`payload.team`、`payload.deliveries[]` | `flow.jsonl` 的 `session.turn.ended` | 用户实际看到的答复（含独立送达的进度/结果） |
| team turn | `payload.team_result.reply`、`.records[]`、`.call_results[]` | `flow.jsonl` 的 `session.team_turn.ended` | binding 的 `output.record`、下游 call 的 `inputs` |
| agent call | `payload.call_result.reply`、`.records[]`、`.tool_calls` | `team.jsonl` 的 `session.agent_turn.completed` | team 的 `calls.<name>.output` |
| record | `payload.record.name` / `.summary` / `.basis[]` / `.producer` | `flow.jsonl` 的 `session.record.published` + `evidence.jsonl` | 消费侧的 `session.record.consumed`（`consumer_team`） |

- `evidence.jsonl` 是 **Flow 作用域**的 record 副本；子 Team 的产出出现在那里是正常的，不代表它被提升过。
- `records[]` 是"这次调用发布了什么"，不是"这次调用读到了什么"；读了什么看 `session.record.consumed`。
- 同一份产出会在三层各出现一次（team 的 records、agent 的 records、record.published），**它们是同一件事的三个视角，不是三份数据**。

## 6. `round` 与空 `text`

- `payload.round` 在**每个 `agent_turn` 内从 0 重数**。`round=0` 会反复出现，别当成数据重复；
  区分 turn 用 `team_turn_id`。从检查点续跑时首轮 `round` 不从 0 开始，那是 resume，不是错乱。
- 子 agent（`Spawn`）复用父调用的 `call_turn_id`，`round` 也从 0 起 → 必须再加
  `payload.spawn.parent_call_id` 才能区分父子回合。
- `text` 为空串有三种**正常**情况：

| 情况 | `finish_reason` | `tool_calls` |
|---|---|---|
| 纯工具调用轮 | `tool_calls` | 有 |
| 结构化重试丢弃原文 | `stop` | 无（原文在 `session.agent.feedback.payload.raw_text`） |
| 结构化输出已解析 | `stop` | 无（成品在 `evidence.jsonl`） |

结构化重试：agent 配了 `structured_output` 但模型没按 schema 输出 → 丢弃该轮文本、追加一条
`session.agent.feedback`（`raw_text` 是被丢弃的原文）、下一轮重试，最多 1 次。

## 7. 消耗：token、工具次数、模型轮次

| 要回答 | 字段 | 在哪 |
|---|---|---|
| 这一轮花了多少 token | `call_result.usage` | `team.jsonl` 的 `session.agent_turn.completed` |
| 调了几次**工具** | `call_result.tool_calls` | 同上（现成计数，不用数事件） |
| 调了几次**模型** | `len(call_result.requests)` | 同上；一个元素 = 一次模型调用 |
| 每个 team 花了多少 | `team_result.usage` | `flow.jsonl` 的 `session.team_turn.ended` |
| 终端那个 `Tokens:` | 各 `team_result.usage.total_tokens` 之和 | 消费方算的，不是落盘字段 |

工具次数**只在** `call_result.tool_calls` 上：执行日志没有逐次工具调用的 `info` 行，只有
`tool call failed`，所以不要试图从日志里数。

```text
requests[].usage  →  call_result.usage  →  team_result.usage  →  终端 Tokens 行（各 team 求和）
```

- flow 层**没有**聚合好的 usage；终端那个 `Tokens:` 是消费方对 `team_result.usage` 求和的结果。
- `team_result.usage` 已含本轮所有 call（含插入成合成 call 的子任务）→ **team 层与 call 层只能二选一，相加就是重复计**。
- 缓存命中量取 `prompt_cache_hit_tokens` 与 `cache_read_input_tokens` 的**较大值**，不能相加：这是同一个事实的两种命名（OpenAI 兼容 / Anthropic 形状）。

```bash
S=.agents/data/sessions/<fs_id>

# 每次 agent_turn：谁、几轮模型、几次工具、多少 token
jq -r 'select(.type=="session.agent_turn.completed") | .payload.call_result
  | "\(.agent_id)\t轮次=\(.requests|length)\t工具=\(.tool_calls)\tprompt=\(.usage.prompt_tokens)\tcompletion=\(.usage.completion_tokens)\tcache=\(.usage.cache_read_input_tokens // .usage.prompt_cache_hit_tokens // 0)"' $S/team.jsonl

# 总计（与终端 Tokens 行同口径）
jq -s '[.[]|select(.type=="session.team_turn.ended")|.payload.team_result.usage.total_tokens]|add' $S/flow.jsonl

# 按 team
jq -r -s '[.[]|select(.type=="session.team_turn.ended")]
  | group_by(.team_id)
  | .[] | "\(.[0].team_id)\ttoken=\([.[].payload.team_result.usage.total_tokens]|add)"' $S/flow.jsonl

# 按 agent（粒度在 call 层）
jq -r -s '[.[]|select(.type=="session.agent_turn.completed")]
  | group_by(.payload.call_result.agent_id)
  | .[] | "\(.[0].payload.call_result.agent_id)\ttoken=\([.[].payload.call_result.usage.total_tokens]|add)\t工具=\([.[].payload.call_result.tool_calls]|add)"' $S/team.jsonl
```

### 7.1 一次模型调用里放了什么

`requests[]` 不只带 usage，它是"这一轮 prompt 由什么构成"的快照：

| 字段 | 读法 |
|---|---|
| `message_count` | 历史消息条数 |
| `system_chars` / `user_chars` / `assistant_chars` / `tool_message_chars` | 四类内容各占多少字符。**`tool_message_chars` 一路涨**说明上下文是被工具输出吃掉的，先于窗口覆盖处理它 |
| `tool_schema_count` | 注入了几个工具定义；工具越多 `system_chars` 越胖，而它每轮都付费 |
| `estimated_prompt_tokens` vs `usage.prompt_tokens` | 发送前估算与实际计费。差得多说明估算没算准（工具 schema、非英文比例），**决策按实际值** |
| `prompt_hash` / `stable_prefix_hash` / `tool_schema_hash` | 前缀稳定性。两轮之间 `stable_prefix_hash` 变了 → 缓存**必然**失效；`tool_schema_hash` 变了 → 工具集合动过 |
| `compacted` | 这一轮开始前压过：`message_count` 会突然变小、`prompt_tokens` 随之跳变——不是模型或配置出了问题 |
| `duration_ms` | 这次模型调用耗时 |

```bash
# 逐轮：上下文构成 + 估算与实际 + 前缀 hash
jq -r 'select(.type=="session.agent_turn.completed") | .payload.call_result.requests[]
  | "r\(.round) system=\(.system_chars) toolmsg=\(.tool_message_chars) schema=\(.tool_schema_count) est=\(.estimated_prompt_tokens) real=\(.usage.prompt_tokens) dur=\(.duration_ms // 0)ms"' $S/team.jsonl

# 前缀为什么每轮都变：看 hash 在哪一轮换的
jq -r 'select(.type=="session.agent_turn.completed") | .payload.call_result.requests[]
  | "r\(.round) prefix=\(.stable_prefix_hash // "-") schema=\(.tool_schema_hash // "-") finish=\(.finish_reason // "-")"' $S/team.jsonl
```

`prompt ≫ completion` 是常态（每轮重发前序内容）；命中率突然为 0 通常是前缀每轮都在变
（时间戳、随机 ID、每轮重排的列表），用上面第二条确认。

### 7.2 按一次提问汇总

一条用户消息会派生多个 flow_turn（派发、结果唤醒、自唤醒各一轮）。要"这次提问总共多少"，
按 `flow_turn_id` 分组，不要按 turn 行数相加：

```bash
# 每个 flow_turn：token 与 call 数
jq -s -r 'map(select(.type=="session.team_turn.ended"))
  | group_by(.flow_turn_id)[]
  | "\(.[0].flow_turn_id)\ttoken=\([.[].payload.team_result.usage.total_tokens]|add)\tcalls=\([.[].payload.team_result.call_results[]?]|length)"' $S/flow.jsonl
```

要同时看"这次提问调了几次工具"，把它与上面按 agent 的 `工具=` 相加：工具次数只在
`call_result` 上，`flow_turn` 层没有现成聚合。

## 8. ID 串联

```text
flow_session_id  → sessions/<fs_id>/
  flow_turn_id (ft_…)   一次 flow 执行（一次提问会派生多个）
    team_session_id     某个 Team 的会话（isolated 下同一 team 多个）
      team_turn_id (tt_…)  某个 team 的一次执行
        call_turn_id       <tt>:<call_id>
```

| 文件 | 事件 | flow_session | flow_turn | team_id | team_turn | call_id | call_turn |
|---|---|---|---|---|---|---|---|
| flow | `session.turn.*` | ✓ | ✓ | | | | |
| flow | `session.team_turn.*` | ✓ | ✓ | ✓ | ✓ | | |
| flow | `session.record.published` | ✓ | ✓ | **✗** | ✓ | | |
| flow | `session.record.consumed` | ✓ | ✓ | ✓ | ✓ | | |
| team | `session.agent_turn.*` / `.command_turn.*` | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| agent | `session.agent.model_response` | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |

两个反直觉点：`session.record.published` **顶层没有 `team_id`**（用 `payload.record.producer`，
那里八个 ID 最全）；**只有 agent call 写 `agent.jsonl`**，command 的输出在
`session.command_turn.completed.payload`。

```bash
S=.agents/data/sessions/<fs_id>

# ft → tt：一次提问激活了哪些 team
jq -r 'select(.type=="session.team_turn.started")|"\(.flow_turn_id) → \(.team_turn_id) [\(.team_id)]"' $S/flow.jsonl

# tt → call
TT=$(jq -r 'select(.type=="session.team_turn.started")|.team_turn_id' $S/flow.jsonl | head -1)
jq -r --arg tt "$TT" 'select(.team_turn_id==$tt and (.type|endswith(".started")))|"\(.call_type)\t\(.call_id)\t\(.call_turn_id)"' $S/team.jsonl

# record 归属
jq -r 'select(.type=="session.record.published")|"\(.payload.record.name) ← \(.payload.record.producer.team_id)/\(.payload.record.producer.call_id)"' $S/flow.jsonl

# 反查：某轮模型输出属于哪次提问
FT=$(jq -r 'select(.type=="session.agent.model_response")|.flow_turn_id' $S/agent.jsonl | head -1)
jq -r --arg ft "$FT" 'select(.type=="session.turn.started" and .payload.turn.id==$ft)|"\(.payload.turn.origin)\t\(.payload.turn.input)"' $S/flow.jsonl
```

## 8.5 时间花在哪：用 span 看，不要自己配对

一轮的耗时由若干执行单元组成，事件是扁平的，配对留给服务端做：

```bash
curl -s "$BASE/api/sessions/<fs_id>/trace" -H "Authorization: Bearer $TOKEN"
# 或让 Agent 自己读
Record(layer="trace")
```

`kind` 五档：`flow_turn` → `team_turn` → `agent_turn` → `model_round` / `tool_call`，
每行带 `parent_id`、`duration_ms`、`status`、`timing`。`totals` 直接给
`wall_ms / model_ms / tool_ms / orchestration_ms`。

两个读法：

- **慢**：先看 `totals.model_ms` 占比。模型占大头 → 换模型或减上下文；`tool_ms` 占大头
  → 看是哪类工具（`tool_call` 的 `detail`）；两者都不大但 `wall_ms` 高 → `orchestration_ms`，
  也就是调度、压缩、审批等待。
- **断了**：`status=failed` 的 span 与 `detail.error`；`timing=unknown` 说明这条记录没有
  可用的起止（没有回答的回合），不要当成"瞬间完成"。

## 9. 执行日志

`logs/<YYYY-MM-DD>.log`：JSON 行，固定 `ts` / `level` / `msg`，其余键由调用方附带
（`round` / `agent_id` / `call_id` / `team_id` / `model` / `error`，部分行带 `flow_session_id`）
——**不是固定 schema**，别假定某字段每行都有。

```bash
grep '"flow_session_id":"<fs_id>"' .agents/data/logs/*.log
```

没有 `flow_session_id` 的行用时间窗 + `team_id` / `call_id` 定位。`logging.level=debug`
才有 `model request usage`。启动期校验失败**不写日志**，只在 stderr。

### 9.1 三类行先看这三个

| 你要回答的问题 | 看哪类行 | 关键字段 |
|---|---|---|
| 这个请求进来了吗？耗时？回了什么码？ | `msg="http request"`（4xx 是 `http request refused`，5xx 是 `http request failed`） | `method` `path` `status` `duration_ms` `bytes` `flow_session_id`（能从路径解析时才有） |
| 模型为什么失败/降级？ | `model request timeout` / `model response read timeout` / `model call failed`（单模型、没配 fallback 时）/ `model fallback triggered` / `all fallback models exhausted` | `model` `kind` `status_code` `from_model`→`to_model`，以及 `flow_session_id` / `agent_id` / `team_id` |
| 结果回来了为什么没动？ | `async dispatch deferred` / `drain team inbox: user message pending` / `wake skipped` / `wake deferred` | `flow_session_id` `message_id` `team_id` |
| 这一行属于哪个执行单元？花了多久？ | `model request usage` / `model call failed, retrying` / `tool call failed` / `tool execution failed` | `span_id`（与 `GET /api/sessions/{id}/trace` 里的 `spans[].id` 是同一个值） |

### 9.1.1 span_id：把一行日志钉到一次执行上

叶子单元（模型轮次、工具调用）的事件载荷与相关日志行都带 `span_id`：

- 模型轮次：`<call_turn_id>:round:<n>`
- 工具调用：`<call_turn_id>:<tool_call_id>`
- 团队回合/Agent 回合不重复写：它们的 `span_id` 就是事件头里的 `team_turn_id` / `call_turn_id`

于是"这一行是哪次调用"和"这次调用花了多久"可以互查：

```bash
# 先看这次会话的时间分布
Record(layer="trace")          # 或 curl /api/sessions/<fs_id>/trace

# 再只看某一个 span 的日志行
Logs(span_id="<call_turn_id>:round:0")
```

反过来也成立：从日志里挑一个 `span_id`，拿去 trace 里找同名 span，就能拿到它的
`duration_ms` / `status` / `parent_id`。两者是同一个字符串，不是两套编号。

这三类都在默认 `info` 级出现；`/api/health`、`/metrics`、`/static/**` 压到 `debug`，
所以 info 里剩下的基本是"有人真的做了这件事"。

服务起不来时先看日志，而不是先看终端：

| 行 | 含义 |
|---|---|
| `serve: failed to start` + `reason=build-runtime` | 定义加载失败（flow/team/agent 校验或 skill 缺失），`error` 里有具体文件与原因 |
| `serve: failed to start` + `reason=refused-exposure` | 非 loopback 且没 token，`hint` 给出解法 |
| `serve: failed to listen` + `reason=address-in-use` | 端口被占 |
| `serve: failed to start` + `reason=no-flow` | 既没 `--flow` 也没找到默认 flow |

启动失败会**同时**写日志与 stderr；`--check-config` 的失败仍只走 stdout/stderr（它不启动服务）。

查询串**不进日志**（可能带 token 与文件路径）；要按参数找请求，用 `path` + `status` + 时间窗。
