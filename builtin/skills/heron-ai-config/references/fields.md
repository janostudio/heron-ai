# 配置字段字典

查名字、类型、默认值、档位用这一份；**不要按这份逐项配**。档位含义与"为什么不配"见
`../SKILL.md` §2，具体旋钮的触发条件见 `tuning.md`。

| 档 | 含义 |
|---|---|
| 必 | 不写跑不起来或跑错对象 |
| 选 | 默认够用；有明确目标才写 |
| 别 | 默认即设计；写了会缩小能力 |
| 禁 | 已移除或不存在；写已移除的加载报错，自造键静默丢弃 |

本文件是字段清单的唯一定义处。与代码冲突时以代码为准，并把冲突回报出来。

---

## 编排层次

```text
Flow → Team 绑定 → Call(agent | command | webhook) → Agent
```

`Call` 是执行项，不是层级。Team 平权：没有 coordinator，入口由 `entry` 决定。

## Flow（`.agents/flows/<name>.yml`）

| 档 | 字段 | 类型 | 含义 |
|---|---|---|---|
| 必 | `id` | string | Flow 标识 |
| 必 | `entry` | string | 入口 Team 的 Flow 局部名；写错 → `entry team "x" not found` |
| 必 | `teams` | map | Team 绑定表，key 为 Flow 局部名 |
| 选 | `workspace` | object | 工作区覆盖（见 workspace 节） |
| 选 | `allow_user_task_continue` | bool，默认 `false`。开启后，用户消息若以整词命中某个既有 isolated 任务的 `task_key`（且没有显式 Team/TaskKey/NewInstance 目标），直接路由到该任务实例、不经 `entry`；无 task_key 匹配但全会话只有一个停在等用户输入（`awaiting=user`，由 `waiting_input` 的调用产生）的任务时也直达；普通收口的任务不是 waiting user，追问仍走入口，由入口用 `Team(continue_of=…)` 续接；命中两个不同 `task_key`/多个等待任务仍走入口。同一个 `task_key` 落在多个实例上不算歧义：只有一个实例在等用户时选它，否则选最近活跃的未关闭实例，再否则选最近被触达的实例。续派不改变任务原本的 dispatcher 归属 |
| 选 | `subscriptions` | 列表，可选，且只在 `allow_user_task_continue: true` 时生效。`subscriber`（Flow 绑定名，等于任务自身 Team、任务 activator，或不是本 Flow 的绑定时跳过）+ 可选 `of`（来源 Team）/ `events`（`done`/`failed`/`need_authorization`；`waiting` 不投递）/ `mode`/`user_facing`（后两个当前运行时不读）。isolated 任务回合结束（用户直派或 Team 工具派发）时，按匹配项给 subscriber 发一条有预算的 TaskSummary 邮箱消息并唤醒会话 |

> `allow_user_task_continue` / `subscriptions` 是 Flow 顶层键，目前只能手写 flow 文件；`Define` 的 `bind` 只改 Team 绑定，不写这两个键（与 `lifecycle` 的限制相同）。

### Team 绑定（`teams` 下每个条目）

| 档 | 字段 | 含义 |
|---|---|---|
| 必 | `team` | 指向 `.agents/teams/` 下的真实 Team id |
| 选 | `can_activate` | 本绑定能派给哪些 Team。**写了才有边界**：`subagent_type` 的 enum 收窄成这几个 key，越界运行期拒绝；**不写 = 不设防**，Flow 里任意 Team（连不存在的名字）都会先收到派发。用法见 `handoff.md` |
| 选 | `user_only` | 只接受人发起的一轮，不能被 `Team` 或路由指向。写在 `entry` 上是多余（加载报错），出现在 `can_activate` 或 `routes` 里同样是加载报错 |
| 选 | `depends_on` | 前置 Team（完成后本 Team 才执行） |
| 选 | `lifecycle` | `shared`（默认，一个 FlowSession 一个 TeamSession）/ `isolated`（每任务一个）。**entry 禁止 isolated**；`isolated` 必须同时 `inputs.user_message: true`，否则加载报错 |
| 选 | `inputs` | 用户消息 + SharedRecord 输入 |
| 选 | `on_proceed` | Team 以 `proceed` 结束后的固定路由 |
| 禁 | `coordinator` | 已移除；写了加载报错并给出替代写法 |

## workspace（Flow / Team / Agent 三级继承）

| 档 | 字段 | 含义 |
|---|---|---|
| 选 | `type` | `local`（默认）/ `ssh` |
| 选 | `ssh` | 远程工作区（`host` / `user` / `key` …） |
| 选 | `read_roots` | 只读扩展根：根外目录对 `Read`/`Grep`/`Glob`/`CodeNav` 放行，写仍拒绝 |
| 选 | `write_roots` | 读写扩展根：根外目录可 `Read` 也可 `Write`（如工作区外的 worktree 池）；路径仍按普通工作区路径解析 |

- 工作区根 = 进程 cwd = `.agents/` 的上一级；继承顺序 Agent > Team > Flow。
- `read_roots` / `write_roots` 相对**进程 cwd** 解析，不按配置文件位置；条目失效被**跳过**（不报错），代价是读不到（写不到）。同一目录同时出现在两者时按可写处理。
- **Bash 不受路径限制**（它是 `shell -c`，无法约束）——所以"放行读取"不等于"限制执行"。
- **知识目录只能由 `Knowledge` 工具写**：`Write`/`Edit`（含 REPL 里的 `tools.Write`）对 `.agents/knowledge/`、`.agents/teams/<id>/knowledge/`、`.agents/agents/<id>/knowledge/` 一律拒绝，报 `refusing to write ... with Write: knowledge pages are maintained by the Knowledge tool`；条目由 `Knowledge(action="learn")` 蒸馏、`Knowledge(action="curate", apply=true)` 归档、`reindex` 重建索引。`Bash` 不受影响：私有 knowledge 不会收回 `Bash`，`Bash` 也可以读这些目录。
- **对文件工具关闭的是两处**（与 `read_roots` 无关，改配置也打不开）：每个 owner 的私有 knowledge 子树（`.agents/agents/*/knowledge/`、`.agents/teams/*/knowledge/`，自己那份除外），以及整个 `.agents/data/`（唯一例外是调用方自己会话的临时目录，见下）。`Read`/`Write`/`Grep`/`Glob`/`CodeNav` 对它们报 `path is outside what this tool can read: <path>`——**不是** `file not found`，这个措辞是为了让调用方去换工具，而不是去改路径。
- **会话临时目录**：每次会话在 `.agents/data/sessions/<flow_session_id>/tmp/` 有一个可写目录，Bash 里路径取自 `$HERON_TMP_DIR`（绝对路径），文件工具用工作区相对路径。它只对当前会话放行——别的会话目录与 `.agents/data/` 其余部分仍被拒绝；会话归档时删除，启动时清理超过 7 天的残留。中间脚本与查询结果写这里，不要写工作区根。
- **定义不是私有的**：`.agents/agents/*/AGENT.md`、`.agents/teams/*/TEAM.md` 对文件工具可读——维护这棵树的人需要看别人怎么写的。写仍然走 `Define`（结构化 + 校验 + 写完 reload），不是 `Write`。
- `.agents/data/**` 默认读写都关。**声明了 `Config` + `Record` + `Logs` 三个工具的 agent 例外**：它们已经通过工具持有全库事实（本会话事件、跨会话终态、全库日志），文件工具对它们开**只读**——`Read`/`Grep`/`Glob` 读得进 `*.jsonl`，写仍然拒绝，因为写会让一个回合往它正被审计的那份事件日志里追加。判定看工具声明，不看 agent 名：三个少一个就回到默认。
- 其余角色读 data 只有 `Record` / `Logs` 两条路；`Bash` 也能读，但那条路在事件流里只留一条命令字符串，不像 `Read` 会留带路径的 `tool_call`。
- `heron://` 是**文件工具专有**的虚拟路径（指向编进二进制的内置树）；写进 `Bash` 命令会被当普通字符串传给 shell，`stat` 把 `://` 当分隔符，报出一个 `<cwd>/heron:/...` 的"文件不存在"。

```yaml
workspace:
  type: local
  read_roots:
    - ../repos
    - ../shared-config
  write_roots:
    - ../repos/.pool
```

## Team（`.agents/teams/<name>.yml`）

| 档 | 字段 | 含义 |
|---|---|---|
| 选 | `id` | Team 标识；不写用文件名 |
| 选 | `goal` | Team 目标（进提示词） |
| 必 | `calls` | 执行项集合；没有 call 的 team 跑不起来 |
| 选 | `inputs` | Team 级输入，语义同 Call |
| 选 | `output` / `outputs` | 对外发布 SharedRecord（`from` + `record` + `scope`） |
| 选 | `state` | State 扩展（`enabled` 控制会话快照落盘；`max_items`/`max_chars` 同时约束快照与 State 工具块；`inject_summary` 保留字段） |
| 选 | `workspace` | Team 级工作区覆盖 |

### Call（`calls` 下每个条目）

| 档 | 字段 | 含义 |
|---|---|---|
| 必 | `type` | `agent` / `command` / `webhook` |
| 必 | `agent` | （agent）Agent 定义名；引用不存在 → 加载报错 |
| 必 | `command` | （command）shell 命令，字符串或 `{command, env, args, ...}` |
| 必 | `webhook` / `url` | （webhook）URL 与方法等 |
| 选 | `depends_on` | 同 Team 内依赖的 call |
| 选 | `inputs` | 显式输入与 SharedRecord（见下节，写错是高频坑） |
| 选 | `output` | 本次调用发布的 SharedRecord |
| 选 | `responsibility` | 职责说明（进提示词） |
| 选 | `timeout` | command/webhook 的超时；agent call 不看墙钟 |
| 选 | `command.env` / `command.args` | 注入环境变量 / 位置参数，值支持 `${...}` 模板 |
| 选 | `command.replay_policy` / `webhook.replay_policy` | `never` / `idempotent` / `allow`；`idempotent` 时 `idempotency_key` **必填** |

调度：无依赖的 call 自动并行；有依赖的等依赖完成；依赖多个时先读声明的 record。

### 把上游记录传进 command（`${records.*}`）

command 不读对话，只能靠 `inputs` 声明 + 模板取值（`internal/runtime/call/policy.go`）：

| 写法 | 取什么 |
|---|---|
| `${records.<Name>}` / `${records.<Name>.Summary}` | Summary |
| `${records.<Name>.RecordID}` / `.Name` | 对应字段 |
| `${records.<Name>.Data.<field>}` | `Data` 的**顶层**字段 |

固定占位符：`${flow_session_id}` / `${flow_turn_id}` / `${team_id}` / `${team_turn_id}` / `${call_id}` / `${call_turn_id}` / `${attempt}` / `${recovery_of}`。

三条硬事实：
1. 被引用的 record **必须在该 call 的 `inputs` 里声明**，否则 `record "X" not found among call inputs`。
2. 取不存在的字段**直接失败**：`record "X" has no data field "y"`（有意设计，传空更危险）。
3. 只能取 `Data` 顶层；`${records.X.Data.a.b}` → `too deep`。非标量以 JSON 字符串传递。

`Data` 形状按产出方不同：

| 产出方 | `Data` 顶层 | 取业务值 |
|---|---|---|
| agent | schema 字段（已展开到顶层） | `${...Data.<schema字段>}` |
| command | `{exit_code, stdout, stderr, passed}` | 业务 JSON 在 `stdout` **字符串**里，取出来再解析 |

### 脚本怎么知道自己在哪个会话（`HERON_*` 环境变量）

`${flow_session_id}` 这类占位符是**配置层**的插值，只在 `command` 的 `command` / `args` / `env` 里生效。agent 自己用 `Bash` 跑脚本时没有配置层——所以引擎把调用者身份放进子进程环境：

| 变量 | 值 |
|---|---|
| `HERON_FLOW_SESSION_ID` | 会话 id |
| `HERON_FLOW_TURN_ID` | 用户可见的那一轮 id（一次用户输入连带的所有调用共用） |
| `HERON_TEAM_ID` | team id |
| `HERON_TEAM_SESSION_ID` | team 实例 id；同一个 team 的两个 `isolated` 实例在这里分开，`HERON_TEAM_ID` 分不开 |
| `HERON_AGENT_ID` | 发起这次工具调用的 agent |
| `HERON_AGENT_TURN_ID` | 这个 agent 自己的那一轮（比 `HERON_FLOW_TURN_ID` 窄，一次用户输入可能跑好几轮） |

三条性质：

- **空的字段不导出**。没设的变量是 unset，不是空串——脚本用 `${HERON_FLOW_TURN_ID-unset}` 能区分"引擎没给"和"给了空值"。这是 `command` 的 `${...}` 插值做不到的（那里解析不到就是空串）。
- **引擎注入的覆盖 `settings.json` 的 `env` 同名项**。它们是事实而不是配置：一个能改 `HERON_AGENT_ID` 的配置会让脚本报告一个自己没有的身份。
- 只对**起子进程的工具**成立（`Bash`、`CodeNav`）。`Read` / `Grep` / `Glob` 由引擎直接实现，不经过 shell。

有了这组变量，`command` 那套"写指针文件 → agent 读指针文件 → agent 再读面板"的绕行可以去掉：脚本直接 `os.environ["HERON_FLOW_SESSION_ID"]`，不需要猜，也不会在多会话并发时读到别人的。

### `inputs` 的三种写法（高频坑）

| 写法 | 匹配范围 | 什么时候用 |
|---|---|---|
| `user_message: true` | 用户本轮原始输入（派发文本） | 需要用户输入的 call；**Flow binding 与 call 两处都要写** |
| `flow_records: [X]` | **Flow 级** record 集合 | 引用其他 team 的产出，或已提升为 flow 的 record |
| `records: [{from, record}]` | **指定 call 的产出**（含同 team 内） | 同 team 内的顺序依赖 |

**`user_message: true` 要写两遍**：Flow 里该 team 的 binding（`flows/*.yml` 的 `teams.<team>.inputs`）和每个 agent call（`teams/*.yml` 的 `calls.<name>.inputs`）。只写 Flow 一处时，team 层收得到派发文本，但 call 的 agent 拿到的是空输入（首条 user 消息是 `Continue from the state above...`），只能自己去 `.agents/data/` 翻任务；只写 call 一处时 classify 路径会报 `state_from "user_message" resolved to an empty input`。

`flow_records` 与 `team_records` 都只在 Flow 级集合里按名匹配，所以**同 team 内"前一个 call 刚产出、后一个要引用"必须用 `records` + `from`**：

```yaml
# ❌ TaskCandidates 此刻还是 team scope
acquire:
  depends_on: [search]
  inputs: { flow_records: [TaskCandidates] }
# → record "TaskCandidates" not found among call inputs

# ✅ 用 from 指到同 team 的产出方
acquire:
  depends_on: [search]
  inputs:
    records:
      - from: search
        record: TaskCandidates
```

## Agent（`.agents/agents/<id>/AGENT.md`）

frontmatter 之后是正文：**原样拼进 system prompt**，不做模板渲染。

| 档 | 字段 | 说明 |
|---|---|---|
| 必 | `name` | 空 → `agent definition name is required`；Team/Spawn 按它引用 |
| 选 | `persona` | `{role, goal, backstory}`，进 system prompt |
| 必 | `model.model` | models.json 里 profile 的 **`name`**（不是 `id`）；**不支持 `${ENV}`** |
| 选 | `tools.builtin` | 见 tools 节 |
| 选 | `skills` / `rules` | 引用不存在的 → 加载报错 |
| 选 | `knowledge` | 条目 ID 列表；**只做引用校验**，不决定注入了什么（见下） |
| 选 | `loop` / `context` / `budget` / `completion` | 默认够用，见 `tuning.md` |
| 选 | `structured_output` / `hitl` / `hooks` / `workspace` | 有明确目标才写 |
| 禁 | 任何自造键（`handoffs` 等） | 静默丢弃 |

### model（未写的字段从 models.json 继承）

| 档 | 字段 | 含义 |
|---|---|---|
| 选 | `provider` | 覆盖 protocol |
| 选 | `temperature` / `top_p` / `top_k` / `repetition_penalty` | 覆盖采样参数；**不写就不发送给网关** |
| 选 | `reasoning` | 推理配置 |
| 选 | `max_output_tokens` | 单次输出上限 |
| 选 | `api_key` / `base_url` | 特殊场景覆盖 |

### tools

| 档 | 字段 | 含义 |
|---|---|---|
| 选 | `builtin` | `Read` `Write` `Grep` `Glob` `Bash` `WebSearch` `WebFetch` `CodeNav` `AskUserQuestion` `TodoWrite` `TodoRead` `Spawn` `Collect` `ListTeams` `Team` `TeamSession` `State` `Config` `Record` `Logs` `Define` `Knowledge` `REPL` `ScheduleWakeup` `CancelWakeup` `Image` `Judge` `Speech` |
| 选 | `custom` / `mcp` | 自定义 / MCP 工具 |
| 选 | `direct` | 覆盖推导：只有这些注入，其余 `builtin` 只进沙箱。一般不用写 |

- **没有 `Edit`**：改文件用 `Read` → `Write`（整文件覆盖）。
- **`Config` / `Record` / `Logs` 是三个只读自查工具**：分别读"当前生效的配置快照"、"本会话的事件时间线"、"引擎执行日志"。排查时先让 agent 自己读，比让它猜或让人翻文件快；三者的参数见 `observe.md`。

#### 内置工具速查（选哪个）

| 组 | 工具 | 一句话 |
|---|---|---|
| 读 | `Read` / `Grep` / `Glob` | 读文件 / 按内容搜 / 按路径找。`Read` 受 `context.max_tool_output_chars` 截断 |
| 读 | `CodeNav` | 类型化代码导航：`definition` / `references` / `symbols` / `hover` / `diagnostics`。它调外部 `codels` 命令，没装时返回 `codenav failed: exec: "codels": …`，模型要退回 Read/Grep/Bash |
| 读 | `Config` / `Record` / `Logs` | 生效配置 / 本会话事件 / 执行日志，见 `observe.md` |
| 写 | `Write` | 整文件覆盖（没有 `Edit`） |
| 写 | `Bash` | 宿主 shell，受 `permissions.bash` 与 `restricted_bash_phrases` 约束；`permission_mode: "bypass"` 时跳过审批（显式 `deny` 仍拒绝） |
| 写 | `REPL` | 代码模式：把只读工具搬进一次程序，见 `tools.md` |
| 派活 | `Team` / `ListTeams` | 把活交给别的 Team / 列出当前 Flow 能交给谁，见 `handoff.md` |
| 派活 | `Spawn` / `Collect` | 同一 Team 内开动态实例 / 收结果，见 `handoff.md` |
| 派活 | `TeamSession` | 查/关自己派出去的任务（`status` / `list` / `tree` / `close`） |
| 改配置 | `Define` | 改 flow / team / agent 定义，或用 `action=create_cron` 建 / 改定时任务，受 `hitl` 约束 |
| 知识 | `Knowledge` | 知识 wiki：`learn` 增量蒸馏、`gc` 归档过期、`list`/`find` 元数据与全文检索、`read` 展开 transclusion 的页面、`links` 反向链接、`graph` 链接图、`tags` 标签、`reindex` 重建派生索引、`curate` 提出/应用整理计划（默认只出计划） |
| 状态 | `State` | agent 自己的结构化 todo（`goal` / `confirmed` / `open_questions` / `decisions` / `next_steps`），**按 agent 实例落在会话目录的 `agent-state/<instance>/<agent>/`，重启不丢**；未完成的 `next_steps` 每轮以 `[待办清单]` 注入 prompt（最多 12 条，已完成的不显示），其余 block 按需 `State(list)` 读；派发下游可用 `Team(todo_refs=[...])` 引用未完成条目（`B<n>` 前缀或条目 id） |
| 状态 | `TodoWrite` / `TodoRead` | **进程内存**的简单待办，重启即丢；要活过重启用 `State` |
| 时间 | `ScheduleWakeup` / `CancelWakeup` | 一次性自唤醒，**只在 `--serve` 下可用**（见上）；长期周期任务用 `Define(action="create_cron")` |
| 问人 | `AskUserQuestion` | 挂起会话等输入：`options` 单项选择，或 `fields` 批量取值，二者互斥。无人值守时就是"停在这里" |
| 联网 | `WebSearch` / `WebFetch` | 数据源在 `settings.web`；`duckduckgo` 没有 fetch |
| 能力 | `Image` / `Judge` / `Speech` | 见 `tools.md` |

三条容易选错的：

- **要活过重启的状态，只有 `State`**；`TodoWrite` 是进程内存，重启后模型会"忘了待办"，而它自己看不出这是重启导致的。
- **`AskUserQuestion` 不是"随便问一句"**：它把会话挂起（`awaiting=user`），无人值守的常驻服务与 Spawn 出来的子 agent 没有应答方。
- **`CodeNav` 不给能力保证**：只有装了 `codels` 才有类型化查询，否则调用就失败（引擎不会替它降级），模型得自己换 Read/Grep。给它配上时别当默认手段。
- 写错工具名**不报错**，只是模型看不见 → "模型说没有某能力"先核名字。
- `Spawn` / `State` / `Define` 按需开启；不写进 `builtin` 就没有。
- **`Collect` 自动授予**：声明了 `Team`、`Spawn` 或 MCP 工具（`mcp` 非空）时引擎自动加入允许清单，不用手写。
- **派活类工具怎么调**：`Team` / `ListTeams` / `Collect` / `TeamSession` / `Spawn` 的参数、返回与"结果怎么回来"见 `handoff.md`。
- **声明 `REPL` 就是代码模式**：`Bash` / `Read` / `Write` / `Grep` / `Glob` 自动进沙箱（引擎常量，不必列），模型面只留 `builtin` 里剩下的工具（`Team`、`TodoWrite`、`WebSearch`…）。"模型只有 REPL"因此是一行：`builtin: [REPL, Team, TeamSession, …]`。
- **`REPL` 同时授予那五个工具**：只写 `[REPL]` 也能跑 shell，所以 `builtin` 不再逐项等于权限清单；把 `Bash` 写在 `REPL` 旁边是多余的（加载时打一条提示，运行时照样移进沙箱）。
- **私有 knowledge 不影响 `Bash` / `REPL` 的可用性**：知识树靠写收口（`Write` 拒绝写知识目录，改走 `Knowledge` 工具），读仍按路径可见范围决定；不再因为私有知识收回 `Bash` 或沙箱里的 shell。
- **不声明 `REPL` = 老行为**：`builtin` 全量注入，没有沙箱。
- **`direct` 只在需要第三种形态时写**（比如 `builtin: [Bash, Read, REPL]` + `direct: [Bash, REPL]` 让 `Bash` 保持直连、`Read` 只在沙箱）。写了就以它为准；`--check-config` 会拦两种静默失效：`direct` 里有没声明的名字，或藏了工具却没注入 `REPL`。
- **关掉 `REPL` 不会自动回落**：`settings.tools.repl.enabled=false` 时，声明了 `REPL` 的 agent 连 `Bash` / `Read` / `Write` / `Grep` / `Glob` 一起失去，模型面只剩非沙箱工具。要两种形态都成立（开着走程序批量，关着逐条直连），把同一份全量清单写进 `builtin` 和 `direct`，`direct` 里必须含 `REPL`，否则加载报错。
- `WebSearch` / `WebFetch` 的数据源在 `settings.json` 的 `web` 段：默认 `duckduckgo`（免 key，仅 search）；换 provider 必须显式写 `{"web": {"provider": "tinyfish", "api_key": "..."}}`——只写 api_key **不会**切换 provider。key 三级来源：`web.api_key` > `WEB_SEARCH_API_KEY` > `env` 段。

### loop

| 档 | 字段 | 默认 | 含义 |
|---|---|---|---|
| 选 | `max_rounds` | 未写时用 `runtime.max_agent_rounds`（200） | 单次执行最大模型轮次，唯一轮次上限 |
| 选 | `tool_execution` | 默认并行 | 同批只读工具并发执行；写 `sequential` 强制逐条执行，一般不需要写 |
| 选 | `async_tools` | 空 | 允许创建持久异步任务的工具 |
| 选 | `stuck.max_same_tool_calls` | 5 | 同参数工具调用连续重复几轮判停 |
| 选 | `stuck.max_no_progress_rounds` | 10 | 连续几轮没有新证据判停（重复返回旧内容不计进展） |
| 选 | `stuck.max_same_model_texts` | 3 | 相同模型回复连续出现几次判停 |
| 选 | `stuck.max_repeated_reads` | 10 | 同一只读调用（同参数）重复几次判停；**写操作后的重复不计** |
| 选 | `stuck.max_same_failure_class` | 3 | 同一工具同一错误类连续失败几次判停；**第一次触顶只提示模型换手段，再次触顶才判停** |
| 选 | `stuck.action` | `ask_user` | `ask_user` / `fail`（`ask_user` 在无人可答的子 agent 会挂起） |
| 别 | `max_model_retries` | 引擎默认 | provider 瞬时失败重试 |
| 禁 | `timeout` | — | 已移除，写了加载报错 |

### context

| 档 | 字段 | 默认 | 含义 |
|---|---|---|---|
| 别 | `max_input_tokens` | 模型容量 | 容量**覆盖**；写小 = 窗口变小、压缩提前 |
| 别 | `target_ratio` | 0.45 | 压缩后目标比例 |
| 别 | `compaction_threshold` | 0.90 | 触发压缩的比例；必须低于硬限 |
| 选 | `max_tool_output_chars` | 容量 × 0.10 × 4 | 单条工具结果字符上限 |
| 别 | `compactor` | `llm` | `llm` / `mechanical` |

### completion（默认全关）

| 档 | 字段 | 含义 |
|---|---|---|
| 选 | `require_tool` / `required_tools` | 必须调用过工具 / 其中某个 |
| 选 | `require_tool_success` | 工具调用必须成功 |
| 选 | `require_workspace_read` / `require_workspace_change` | 必须读过 / 改过工作区 |
| 选 | `require_structured_output` | 必须产出符合 schema 的结果 |

### budget（0 = 不限）

| 档 | 字段 | 含义 |
|---|---|---|
| 选 | `max_input_tokens` / `max_output_tokens` | **累计** token 上限（不是窗口） |
| 选 | `max_file_changes` | 最大写操作数 |
| 选 | `max_tool_output` | 累计工具输出字符上限 |

### 其他

| 档 | 字段 | 含义 |
|---|---|---|
| 选 | `structured_output` | `{type, schema, max_output_tokens, enforce_provider_format}` |
| 选 | `hitl` | `{enabled, timeout}` 人工审批 |
| 选 | `hooks` | **列表**，每项 `{event, command, timeout, async}`；写成映射会解码失败。见 `hooks.md` |
| 选 | `skills` / `rules` | 引用的清单 |

- **`skills`**：system prompt 只多一行索引（名字 + description + `SKILL.md` 路径），正文按需 `Read`；但 `tools`/`allowed-tools` 是**声明即授予**，只声明真正需要的。
- **`hitl.require`**：按**工具名**匹配，不是按副作用。声明 `REPL` 或用 `Bash` 写文件时，那一脚的工具名是 `Bash`，`require: [Write]` 拦不住它；要拦只能 `require: [Bash]`，代价是读也一起拦。`--check-config` 对"声明了程序工具又只 require 写工具"这种组合给 warning。
- **`knowledge`**：注入的是"可读哪些知识目录"的**固定指路块**，不是条目内容；读法是 `Glob` + `Read`，或用 `Knowledge(action="list"|"find")` 先查元数据（按 `scope` / `kind` / `topic` 过滤）再 `Read` 正文。可读目录由 agent / team 归属决定，**列表本身不参与注入**——它只用于 `Define` 写 spec 时校验条目 ID 是否存在（手写 `AGENT.md` 不走这条校验）。目录三处：`.agents/knowledge/`（Flow 共享）、`.agents/teams/<team>/knowledge/`、`.agents/agents/<agent>/knowledge/`，条目在各自 `<topic>/<id>.md`。**私有目录里一旦有可加载条目，这个 agent 就拿不到 `Bash`**（`REPL` 也不行），见 knowledge 节。

### ScheduleWakeup / CancelWakeup（自唤醒）

**一次性**定时唤醒，不是 cron：到点触发一次，把 `note` 原样交回那一轮，之后要自己再排下一次。长期周期任务（每天 / 每周 / 每隔 N 分钟）用 `Define(action="create_cron")` 写 `.agents/crons/<id>.yml`，见 `define.md` 的《action=create_cron》。

| 参数 | 说明 |
|---|---|
| `when` | 时长（`30m` / `6h` / `2d`）或带时区的 RFC3339 时间 |
| `note` | 到期要检查什么、发现什么该怎么做；≤ 2000 字符，原样回到未来的那一轮 |

成功时返回一个带 `fire_at` 与 `instruction` 的对象，`instruction` 的字面意思是
"Registered. End the turn if you have nothing else to do; you will be woken with this note."
——排完就结束这一轮，不要在原地等。`note` 超长会被拒绝：
`wake-up note is N characters, over the 2000 limit; shorten it instead of relying on truncation`。

`CancelWakeup` 只收 `wakeup_id`（`ScheduleWakeup` 的返回值）；取消一个已经触发过的唤醒是空操作，不报错。

硬边界全部是**拒绝**而不是排队：

| 限制 | 默认 | 拒绝时 |
|---|---|---|
| 最早 | 1 分钟后 | `wake-up must be at least 1m0s from now` |
| 最远 | 7 天 | `wake-up must be within 168h0m0s` |
| 同时挂起 | 8 个 / 会话 | `this session already has N pending wake-ups (limit 8); cancel one with CancelWakeup first` |
| 每天次数 | 20 次 / UTC 日 | `this session already woke up N times today (limit 20)` |
| 连续链 | 20 次 | `this session reached 20 consecutive wake-ups (limit 20); ask the user how to proceed instead` |
| 用户刚说过话 | 5 分钟内到期则延后 | 不报错，静默延后（后台检查不打断对话） |

**只在 `--serve` 下真正可用**：其它形态（`--prompt`、TUI、`--json-rpc`）的进程活不过这一轮，
也没有把到期结果送出去的通道，所以引擎不注册这两个工具。它们的 schema 仍然会出现在请求里，
调用只会得到 `tool "ScheduleWakeup" not found`——看到这条就说明当前不是常驻模式。

- 记录写在会话事件流（`session.wakeup.*`），进程重启后从事件重放，不会丢。
- **连续链**按"上次用户发言之后触发了几次"计。链满说明这一轮在自问自答，该转人工而不是再排一次。
- 派活（`Team` / `Spawn`）完成时本来就会回传，不要用唤醒去轮询它们。

## SharedRecord（跨层数据契约）

- 产出：`output.record` 声明名字；消费：`inputs` 里按名声明。
- **名字是自由字符串**，拼错在加载期报"没有生产者"。
- scope：`team`（默认，产出者自用）/ `flow`（整个 Flow 可见）。
- 被派发的子 Team 产出的记录会以 **flow 作用域副本**写进 `evidence.jsonl`，调用方 `flow_records` 才读得到。
- 被工具结果唤醒的回合只读**派发那一刻之后**产生的记录（上一轮结论不会被当成本轮事实）。

## models.json（`.agents/models.json`）

**唯一必需文件**：缺它或 `models` 为空，启动直接失败。

```json
{
  "model": "gpt-4o-mini",
  "models": [
    { "name": "gpt-4o-mini", "id": "gpt-4o-mini", "protocol": "openai_chat",
      "base_url": "http://127.0.0.1:15721/v1", "api_key": "${OPENAI_API_KEY}",
      "maxInputTokens": 128000, "maxOutputTokens": 64000 }
  ]
}
```

| 档 | 字段 | 含义 |
|---|---|---|
| 必 | `models[]` | 合并后至少一条；为空且无发现结果则启动失败 |
| 选 | `model` | 默认模型，按 **`name`** 匹配；空则用第一条 |
| 必 | `name` | 匹配键、显示名，也是 Agent `model.model` 要写的值 |
| 选 | `id` | 发给 API 的 wire model；空则用 `name` |
| 选 | `protocol` | `openai_chat`（默认）/ `anthropic_messages`；不认识按 openai |
| 必 | `base_url` | Provider 地址；写 `provider_ref` 时可从模板继承 |
| 选 | `provider_ref` | 引用 `providers[].name`，继承其 `base_url`/`api_key`/`protocol`；条目显式值优先 |
| 禁 | `models_url` | 模型条目上的这个字段**无读取方**；目录发现写在 `providers[].discovery.models_url` |
| 选 | `api_key` | 直接写值或 `${ENV_VAR}`；`${VAR}` 展开为空会报 `API key ... is not set`，不回退 |
| 选 | `maxInputTokens` | **上下文预算**，`context.*` 各比率的**分母** |
| 选 | `maxOutputTokens` | 单次输出上限 |
| 选 | `stream` | 需要把 SSE 聚合成一个响应时 |
| 选 | `temperature` / `top_p` / `top_k` / `repetition_penalty` | 缺省**不发送** |
| 选 | `reasoning` / `onlyReasoning` | 推理配置 |
| 选 | `supports*` | 能力声明（`supportsImages` / `supportsToolCall` 等） |
| 选 | `fallback` | 可重试错误时按序尝试的备用模型名 |
| 选 | `cooldown_seconds` | 失败模型被跳过的时长，默认 600 |
| 禁 | `maxAllowedSize` | 结构体有声明但**无人读取**；预算看 `maxInputTokens` |

### providers[]（共享连接配置 + 目录发现）

一个 Provider 的连接信息收成一份模板，`models[].provider_ref` 引用它；打开 discovery
后还能把该 Provider 的 `/models` 目录自动变成模型条目。静态与动态可以混用，**静态在前、
同名字段级覆盖**。完整语义与示例见 `references/models.md`。

| 档 | 字段 | 含义 |
|---|---|---|
| 必 | `name` | 引用键 |
| 必 | `base_url` | 请求发往 `base_url + /chat/completions` |
| 选 | `protocol` | `openai_chat`（默认）/ `anthropic_messages` |
| 选 | `api_key` | 支持 `${ENV_VAR}`；空则按协议回落 `OPENAI_API_KEY` / `ANTHROPIC_API_KEY` |
| 选 | `discovery.enabled` | 默认 false |
| 选 | `discovery.models_url` | 缺省 `base_url + "/models"`；**host 必须与 `base_url` 相同**，否则请求被拒（key 不能发往别的域名） |
| 选 | `discovery.on_error` | `static_only`（默认，保留静态模型继续启动）/ `fail` |
| 选 | `discovery.include` / `exclude` | 按目录 `id` 的 glob，`exclude` 优先 |
| 选 | `discovery.require_tool_call` | 默认 **true**：不支持工具调用的模型直接丢弃 |
| 选 | `discovery.min_input_tokens` / `max_models` | 上下文下限 / 单 Provider 条数上限（默认 64） |
| 选 | `discovery.name_prefix` | 加到匹配键前，避免多 Provider 同名 |
| 选 | `discovery.defaults` / `overrides` | 批量补字段 / 按 `id` 单条打补丁（都不能改 `name`、`id`） |
| 选 | `discovery.timeout_ms` / `cache_ttl_seconds` | 默认 5000 / 86400；`-1` 表示不缓存 |

目录缓存在 `.agents/data/models-cache.json`，不含凭据。`--check-config` 会打印每个
Provider 的 `source/fetched/kept` 与各过滤原因；`HERON_MODEL_DISCOVERY=off` 可全局关闭。

## settings.json（`.agents/settings.json`）

运行时参数：监听地址、日志、编排上限、权限、MCP / Web / IM 接入。**全部字段、
默认值与"写了不生效"的清单在 `settings.md`**，这里只留一条与定义文件交叉的规则：

- `agents` 段能按名字覆盖 `AGENT.md`（`"*"` 是全体基线）：合并是字段级——对象递归、
  **数组整体替换**、`null` 删除该键。改定义优先改文件，覆盖只用于"同一个 agent 在不同
  部署里换模型或上限"。

## rules（`.agents/rules/<name>.md`）

```markdown
---
scope:
  type: all         # all / team / agents
  # team 时必配 teams: [<team 局部名>]；agents 时必配 agents: [<agent id>]
paths:              # 可选：命中这些路径才注入；不写=常驻
  - "internal/**"
---
规则正文。
```

- 没有 severity，也没有 `priority`：一条规则要么常驻、要么条件，它在 Agent `rules:` 列表里的位置就是它的顺序。想表达"更重要"只能把正文写明确。
- `scope.type` 写 `team`/`agents` 却不给名单 → **永远不命中且不报错**（注意是复数 `agents`）。
- `paths` 匹配**本轮工具实际触及的路径**（工具参数，含 shell 命令的重定向、`tee`、`-C`/`cd` 目标），不是用户说的话。只有结尾的 `/**` 被理解为递归，`internal/**/*.go` 这类中间 `**` 永不匹配，`--check-config` 会报。
- 不写 `paths` 的规则每轮渲染进 system prompt 的 `## rules` 段；写了 `paths` 的在工具命中时作为独立 system message 注入。两种改完都不需要重启。

## skills（`.agents/skills/<name>/SKILL.md`）

引擎自带五个 skill：`heron-ai-config`、`heron-meta`、`heron-prompt` 三个自研，
`find-skills`、`skill-creator` 两份上游副本。它们编译在二进制里，路径是虚拟的
`heron://skills/<name>/SKILL.md`，由文件工具直接解析，工作区不需要安装也不存在同步。工作区同名目录优先，
这是覆盖内置 skill 的唯一方式。

```markdown
---
name: deploy-check
description: "发布前核对版本号、配置项与回滚方案。当需要判断这次改动能不能发时使用"
tools:          # 声明即授予：这些工具对该 skill 的调用生效
  - Read
  - Bash
allowed-tools: WebSearch, WebFetch   # 同上，逗号分隔的字符串形式（两种写法等价）
scripts:        # 随包脚本，路径相对 skill 目录；引擎不会自动执行
  - scripts/verify.sh
---
正文：什么时候用、步骤、判据。
```

- `name` / `description` 必写：system prompt 里每个 skill **只占一行**（名字 + description + `SKILL.md` 路径），正文由模型按需 `Read`。
- `tools` / `allowed-tools` 都是**声明即授予**，不是"建议"：只声明真正需要的，否则等于给该调用加权限。前者是数组、后者是逗号分隔的字符串，效果相同。
- **skill 没有 `knowledge` 字段**：能读到哪些知识由条目的目录位置和调用方身份决定，与 skill 无关。skill 需要知识时在正文里指路（"知识在 `.agents/knowledge/`，用 `Knowledge(action="list"|"find")` 查元数据，用 `Read` 读正文"）。
- `scripts` 只是清单，执行仍要走 `Bash`（受 `permissions` 与受限短语约束；`permission_mode: "bypass"` 时跳过审批）。
- 正文超过约 500 行就拆到同目录的 `references/`，正文只留纲要与指向。

## knowledge（`.agents/knowledge/**/*.md`）

```markdown
---
id: rollback-playbook
title: 回滚手册
summary: 发布失败时的回滚顺序与责任人
scope:
  type: flow        # flow / team / agent；team / agent 时配 teams / agents 名单
---
正文：可核对的事实、命令、判据。
```

- 只强制 `id`；`title` / `summary` 供模型判断该不该打开这一条。
- `scope` 省略 = 对所有人可见；写成 `agent` / `team` 却不给名单会被拒绝（写了私密却没人能读等于死条目）。
- **内容不进 prompt**：注入的只是"可读哪些知识目录"的指路块，模型用 `Glob` / `Read` 自己取。
- 三个位置：`.agents/knowledge/`（Flow 共享）、`.agents/teams/<team>/knowledge/`、`.agents/agents/<agent>/knowledge/`。目录与 `scope` 冲突时加载报错。
- **三处用的是同一套解析，frontmatter 要求不因位置而变**。唯一的硬约束是 `scope` 不能与所在目录矛盾（私有目录里的 `scope: flow` 会被读成"私有，仅归属方可见"）；其余可省略并有派生规则：缺 `id` 取文件名（`foo.md` → `foo`），缺 `summary` 取正文第一段，缺 `status` 当 `active`。所以把条目在共享与私有之间搬动不会因为 frontmatter 少字段而失效。
- **知识目录的写只走 `Knowledge` 工具**：`.agents/knowledge/`、`.agents/teams/<id>/knowledge/`、`.agents/agents/<id>/knowledge/` 下的页面、自动生成的 `index.md` 与派生索引都由 `Knowledge` 维护；`Write`/`Edit` 对这些路径报 `refusing to write ... with Write: knowledge pages are maintained by the Knowledge tool`。`Bash` 不受影响，也可以读这些目录；读的可见范围仍按位置与调用方身份决定。
- `status` 可取 `active` / `archived`。`heron knowledge gc` 只归档**`status: active` 且 `expires_at`（RFC3339）已过期**的条目：不写 `expires_at` 就永不归档，写坏的字符串按"无过期"处理。条目按 `<topic>/<id>.md` 分组，索引在各知识根 `index.md`、`<topic>/index.md`、`.tags/<tag>.md` 自动生成；正文支持 `[[id]]` 页面链接与 `![[id]]` transclusion；派生 SQLite 索引在 `.agents/data/knowledge-index/knowledge.db`（可从文件重建）。
- **文件工具的读范围按位置走**：`.agents/knowledge/`（Flow 共享）任何 agent 都能读；`.agents/agents/<自己>/knowledge/` 与 `.agents/teams/<自己的 team>/knowledge/` 只有归属方能读；别人的读不到，`Read` 报 `file not found`。写则一律不开放给文件工具（见上一条）。

## hooks

列表，每项 `{event, command, timeout, async}`；写成映射会解码失败。它是"在固定时刻跑一条
命令"的机制：5 个事件、与 permissions 的分工、失败语义与执行环境见 `hooks.md`。
