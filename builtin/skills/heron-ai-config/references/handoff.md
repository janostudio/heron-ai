# 派活：Team、ListTeams、Collect、TeamSession、Spawn

一个 Team 把活交给另一个 Team，靠的是**工具**而不是流程配置。`flow` 里的
`can_activate` 只决定"能交给谁"，调用本身发生在对话里。

这份文档是这五个工具的参数、返回值，以及"派出去之后到底发生了什么"——不写清
后半段，模型会以为 `Handed to …` 是结果，然后反复派同一个任务。

## 分工

| 工具 | 干什么 | 结果怎么回来 |
|---|---|---|
| `Team` | 把活交给 Flow 里的另一个 Team | 立即返回，答案在**之后的回合**作为工具结果回来 |
| `ListTeams` | 列出你能交给谁（含各自职责与产出） | 当场返回一个数组 |
| `Collect` | 按 handle 读完整结果 | 当场返回，阻塞到任务终态 |
| `TeamSession` | 查/关自己派出去的任务 | 当场返回 |
| `Spawn` | 在**同一个 Team 里**开动态 agent 实例 | `wait=true` 当场返回，`wait=false` 之后用 `Collect` |

跨 Team 用 `Team`；同一个 Team 里并行多份同类工作用 `Spawn`。`Spawn` 不跨 Team，
但 `deliver=downstream` 时它的产出会作为当前 call 的 record 对下游可见。

## 一次派发的完整链路

```text
模型调 Team
  → 工具立即返回 handle（"Handed to X. It runs in the background…"）
  → 调用方这一轮结束，用户继续说话
  → 引擎在后台跑那个 Team（durable task，重启可见）
  → 跑完：在调用方的对话里写入一条合成 Collect 调用 + 工具结果
  → 起一个新回合唤醒调用方，模型看到结果并总结
  → 这一回合成功后，任务从 [任务清单] 移出
```

两个容易看错的地方：

- **答案不是模型自己取回来的**。引擎把 `Collect(handles=[…])` 和结果成对写进
  transcript（`internal/runtime/flow/resume_tool_result.go`），模型要做的是读它、
  下结论。自己在对话里再调一次 `Collect` 只会重读同一份东西。
- **不需要"等"**。工具返回文案里的 `Do not wait for it and do not re-dispatch
  the same task` 是字面意思：调完就该结束这一轮，等引擎唤醒。

## Team

| 参数 | 必填 | 说明 |
|---|---|---|
| `subagent_type` | 是 | 派给哪个 Team。取 Flow 里绑定的 key，不是 `.agents/teams/` 的文件名 |
| `prompt` | 是 | 交给对方办的事。对方看到的是 `## Input <prompt>`，所以目标、证据、范围、验收、授权都要写进来 |
| `description` | 是 | 3–5 个词，运行期间显示给用户 |
| `task_key` | 否 | 目标 Team 是 `lifecycle: isolated` 时**必填**：同一个 key 续用同一个实例 |
| `fresh_context` | 否 | `true` 时该回合**不接续实例旧 transcript**：task_key、实例与 records 不变，新回合从输入与 records 重新渲染（经 dispatch params 的 `fresh_context` 传递）；用于同一任务进入新阶段/新一批时清上下文。默认 false（同批重试/返工接着旧上下文） |
| `continue_of` | 否 | 续接既有 isolated 任务：传它的 `task_key`，或 `"last"` 表示本实例派给该目标 Team 的最近一个任务。引擎解析成 `task_key`，已关闭的实例会重开；不能与不同的 `task_key` 同时传 |
| `records` | 否 | 随派发显式携带的 Flow record 名称列表。对方读得到这些 record，即使它自身的 `inputs` 没声明；调用方只能传自己读得到或自己产出的 record |
| `todo_refs` | 否 | 调用方 `State.next_steps` 里**未完成**的待办编号列表（条目文本的 `B<数字>` 前缀，或条目 id 如 `i-3f9a1c2d`）。引擎在派发时校验：引用已关闭或不存在的编号会被直接拒绝并回显当前未完成清单；合法的 refs 会随任务出现在调用方的 `[任务清单]` 行（`todo=B1,B3`） |
| `dedupe_key` | 否 | 一次逻辑派发的幂等键（如 `check:<task_key>:<revision>`）。同一调用方对同一 Team 再次用相同 key 派发时：已有成功结果则直接复用该结论、不再起新 turn；仍在排队/运行则返回原 handle 并提示不要重复派发；上次失败不拦，允许重试 |
| `run_in_background` | 否 | 见下面「形状与实现不一致的一处」 |

`Team` 的必填 dispatch 参数（目标 team 中**未设置 `allow_failure`** 的 command call 在 env 值 / args / idempotency_key 里引用的 `${dispatch.<key>}`）会出现在 `ListTeams` 返回的 `required_params` 中。调用 `Team` 时 `params` 必须给齐这些键，缺失会**当场被拒绝**并列出缺的键（确实要传空值就显式写 `""`），不会先起对方团队再在 command 里失败。`allow_failure: true` 的 call 自己容忍失败，它的占位符不算派发必填。


返回固定是这句话加 metadata：

```text
Handed to worker. It runs in the background; you will be notified when it finishes.
Do not wait for it and do not re-dispatch the same task.
Metadata: {"team_id":"worker","wait":false}
```

传了 `task_key` 时正文多一行 `(handle: task_key=… — keep it to continue the
same task)`。**除此之外返回里没有 handle**：handle 在下一轮唤醒时的 `[任务清单]`
里出现，或者在 `Collect` 的结果里。

人也可以按 `task_key` 直接续派既有任务：Flow 打开 `allow_user_task_continue: true`
后，用户消息整词命中唯一既有 `task_key`（或会话里唯一停在等用户输入、即
`awaiting=user` 的任务）会直达该实例，不经 `entry`；任务归属仍记在原 dispatcher 名下。
普通收口的任务不会变成 `awaiting=user`，追问仍走 `entry`，由入口用 `continue_of` 续接。任务结束时若 Flow 配了
`subscriptions`（只在 `allow_user_task_continue: true` 时生效），订阅 Team 会收到
一条有预算的 TaskSummary 邮箱消息并被唤醒（isolated 任务回合结束时都会发，含 Team
工具派发的任务；任务自身的 Team 与 activator 跳过）。

## 派出去之后，四种归宿

| 情况 | 调用方看到什么 |
|---|---|
| 对方跑完 | 一条工具结果：对方的答复正文；有 record 时追加 `(records: A, B)`；带 `(original task: …)` 回放你当初的 prompt |
| 对方失败 / 被取消 | 同样的位置，文字是错误原因；这一轮以失败结束，不会产出"已完成"的叙事 |
| 任务根本没跑起来 | 先收到 `Handed to …`，随后回传错误原文（目标不可用、缺 `task_key`、配额满…）。"已派出"不代表派对了 |
| 进程重启 | 还没开始跑的（queued）会重跑；**跑到一半的判失败**：`task was interrupted by process restart; explicit retry is required` |

最后一条是 `Team` 的取舍：派活有副作用，重启后不猜它做到哪一步，而是判失败让人
显式重试。所以长时间任务要能被打断后重来（把状态写进文件/记录，别只存在一轮对话里）。

## [任务清单]

任务跑完或还在跑时，调用方每轮开头会在 system-reminder 里收到一份清单：

```text
[任务清单] 你派出、还没收尾的任务（已完成待总结的排在前面）
- worker  done  <1m  「请计算 1+1」  结果：…  handle=tt_xxx:team:worker:1
已完成的任务可用 Collect(handles=[handle]) 重新读取完整结果；运行中的只回状态，不要等它。总结过的任务会自动移出本表。
```

- 每行：Team、状态（`queued` / `running` / `done` / `failed` / `cancelled`）、
  距今多久、任务首行（80 字）、结果首行（80 字）、`handle=`。
- 最多 12 行，超出显示"另有 N 条未列出"。
- **移出靠引擎，不靠模型**：唤醒回合成功后由运行时标记，模型无需（也无法）自己划掉。
- 只列**你自己这个实例**派出去的、还没收尾的任务。压缩把对话折掉后，这是"我还欠
  哪些活"的唯一来源。

## [可续任务]

入口每轮还会收到一份可续任务清单，列出**你自己这个实例派出去过**的 isolate 任务
（含已完成、已关闭的；每个 `task_key` 一行，最多 8 条）：

```text
[可续任务] 你派出过的任务（续问用 Team(..., continue_of=<task_key>) 回到同一实例，已关闭的会重开；新任务照常传新的 task_key）
- probe  done  「查某日请求总数」  task_key=t-1  结果：…
- probe  closed(可重开)  「排查超时」  task_key=t-2  结果：…
```

- 已总结的任务会从 `[任务清单]` 移出，但不会从这份清单消失——追问时不用翻对话历史找 key。
- 该块每轮重建、不参与压缩；只列本实例派发的任务，归属规则与 `TeamSession(action=list)` 一致。
- 续问传 `continue_of=<task_key>` 或 `continue_of="last"`；已关闭实例会按同一 `task_key` 重开
  （transcript 保留，`reopened=true`）。

## Collect

| 参数 | 必填 | 说明 |
|---|---|---|
| `handles` | 是 | 非空数组。元素可以是 handle 字符串，也可以是 `{"task_id": "…"}` |

返回一个 JSON 数组，按 handles 顺序对齐，每项含 `handle`、`task_id`、`status`，
子任务有答复时带 `reply`，执行体自带字段（如 `key`）时一并合并，非完成态带 `error`。

```json
[{"handle":"tt_xxx:team:worker:1","task_id":"tt_xxx:team:worker:1","status":"completed","reply":"…"}]
```

- `status` 是**任务状态**，不是业务成败：对方答"我做不到"时任务依然是 `completed`，
  失败要看 `reply` 里的文字或回传时的 `could not complete the task`。
- **阻塞到终态**（completed / failed / cancelled），已完成的立即返回。
- 部分 handle 取不到时，工具本身 `Success=false`，错误是
  `N of M handles could not be resolved`，数组里对应项单独报错。
- 走的是 durable task store，所以跨回合、跨压缩、跨重启都还能读。
- 它是 `serial` 类调用：不要和别的工具调用塞进同一批并行。

什么时候用：自动回传只给答复正文；要**全文、全部 record、或重读**（对话被压缩、
想对照上一次结论）时才自己调 `Collect`。

## TeamSession

| 参数 | 必填 | 说明 |
|---|---|---|
| `action` | 是 | `status` / `list` / `tree` / `close` |
| `task_key` | `status`、`close` 时必填 | 业务 key |

`status` 返回一条任务记录：

```json
{"task_key":"probe-task-1","team_id":"worker","team_session_id":"fs_xxx:worker:1",
 "status":"completed","dispatch_count":1,"reopen_count":0,"task_context_id":"fs_xxx:worker:1"}
```

- `list` / `tree` 读的是任务表：只有**带 `task_key` 的任务**（`isolated` 目标）有稳定
  归属，`shared` 目标的派发不带 key，查出来可能是空数组。
- `close` 是**软关闭**：只置 closed 状态，记录与 transcript 都保留；级联沿 dispatch 链向下——
  该任务是 task context 的根时关闭整个 context，不是根时只关闭它自己派发的后代
  （同一 context 下的祖先与兄弟不受影响）；同一个 `task_key` 再次派发会重开
  （`reopen_count` 加一，回传里带 `reopened=true`）；实例还在跑时拒绝（见下表
  `is still running` 行）。
- 关闭的实际用途是**腾配额**：`isolated` 实例有上限（`runtime.max_active_team_sessions`，
  默认 100），未关闭的实例一直占着。派不动时先 `close` 再派。

## ListTeams

无参数，返回数组：

```json
[{"subagent_type":"worker","responsibility":"完成被派发的任务。","receives":["user_message"],"produces":"WorkerReply","output_description":"passed(是否通过)、evidence(证据)","lifecycle":"shared"}]
```

- `subagent_type` 就是 `Team` 的入参值；`produces` 是对外的 record 名，`output_description` 是该 Team 在 `output.description` 里写的字段含义说明。
- 只列**你能交给的** Team。不确定该派给谁时先调它，别猜名字。

## Spawn

在**当前 Team 里**开动态 agent 实例。它不改变"谁执行下一个 call"，只是把一份工作
拆成多份并行跑。

| 参数 | 必填 | 说明 |
|---|---|---|
| `agent` | 否 | 目标 agent id；留空就是当前 agent 自己 |
| `item` | 二选一 | 单个任务项，任意 JSON；子实例收到的是 `## Your Item` |
| `items` | 二选一 | 任务项数组，每项一个实例，并行执行 |
| `wait` | 否 | 默认 `true`：等子实例跑完再返回；`false` 立刻返回 handles |
| `deliver` | 否 | 默认 `parent`：结果回到你；`downstream`：结果作为当前 call 的 record 发布，下游 call 会等你和所有子实例 |
| `key` | 否 | 复用某个实例号（连同它的状态）；只在单个 `item` 时合法 |

- `item` 与 `items` **同时给会报错**；`items` 给空数组也报错（空的 fanout 会掩盖业务 bug）。
- State 按 agent 实例隔离：同一 `TeamSessionID` 内同一 agent 的多次调用共享一份目录；不同会话或不同 isolated 实例各自独立。
- `wait=false` + `deliver=parent` 时，用 `Collect(handles=[...])` 收结果。

`Spawn` 与 `Team` 的区别只在边界：`Team` 走 Flow 的绑定、受 `can_activate` 约束、
产出是另一个 Team 的答复；`Spawn` 在当前 Team 内，目标是 agent 而不是 Team。

## 谁能派给谁：`can_activate` 的真实语义

| Flow 里的写法 | schema | 运行期 |
|---|---|---|
| 写了 `can_activate: [worker]` | `subagent_type` 的 enum 只有列表里的 key | 越界立即报 `team "x" is not reachable from "lead"; this Team may hand work to: worker` |
| 不写 / 写空 | `subagent_type` 是自由字符串，没有 enum | **不做 reach 校验**：flow 里任意 Team 都收单，连不存在的名字也会先收到 `Handed to …` |

也就是说 `can_activate` 是**收窄**，不是开关：写了才有边界，不写等于不设防，而且
错误要等任务真的跑起来才回传。要让"只能派给 story"成立，就把它写出来。

配套的三条加载期规则（`--check-config` 会拦）：

- `entry` 指向的 Team 不能声明 `user_only`：入口本来就只有人能起。
- `can_activate` 里不能出现 `user_only` 的 Team（如内置 `meta`）：
  `flow "probe": team "lead" lists user_only team "meta" in can_activate; a
  person-started Team cannot be dispatched to`。
- `routes` / `on_proceed` 也不能指向 `user_only` 的 Team。

`user_only` 是绑定的一个字段，含义是"只接受人发起的一轮"，这类 Team 不能被派活。

## 配额与嵌套

| 限制 | 默认 | 报错 |
|---|---|---|
| `runtime.max_active_team_sessions` | 100 | `session already has N active task instances (limit 100); close finished tasks with TeamSession(action=close) before dispatching more` |
| `runtime.max_task_context_depth` | 10 | `task nesting depth N exceeds the limit 10; hand the work back to the parent task instead of nesting further` |

两项都只作用于 `isolated` 实例。默认值够用，见 `tuning.md` 再决定要不要动。

## 什么算"干完了"

对方 Team 声明了工具、却一次都没调用，判没干活：

```text
team "worker" finished without calling any tool, so it did not do the work
```

判据只对**声明了工具**的 Team 生效。一个只负责答复、不查不写的 Team 应该不声明
任何工具——那样它回完话就算完成。反过来，只要声明了 `Read` 之类，纯文本答复就会
被判失败，调用方收到的是错误而不是结论。

另一条：跑完但一个字都没写时，回传的是 `The team finished without a written answer.`。

一个调用失败不会抹掉同一轮里已完成的调用：`Team` 工具与结果消息仍带着失败前完成的
回复与 record（`... could not complete the task: <失败原因>` 后附「已完成部分」），
据此判断是重派还是收口，不把已经做完的事当没做。

## 常见报错

只有三条能当场发现（工具直接返回失败，任务不建立）：

| 报错 | 原因 |
|---|---|
| `Team requires a subagent_type (the Team to hand the work to)` | 没传 `subagent_type` |
| `Team requires a prompt describing the task` | 没传 `prompt` |
| `team "x" is not reachable from "lead"; this Team may hand work to: worker` | 绑定了 `can_activate`，目标不在其中 |

其余全部**延后回传**：`Team` 先返回 `Handed to …`，任务跑起来才发现目标不可用，
错误出现在之后的工具结果里（`… could not complete the task: …`）。看到"已派出"
不等于派对了。

| 报错 | 原因 |
|---|---|
| `team "x" is not configured in flow` | 名字不是 Flow 里的绑定 key |
| `team "x" only accepts a turn started by a person; the Team tool cannot reach it` | 目标是 `user_only` 的绑定 |
| `team "x" uses lifecycle isolated; task_key is required so the task can be found again` | `isolated` 目标没给 `task_key` |
| `task "k" is frozen with a different authorization; continuing it may not change the granted scope` | 续用同一个 `task_key` 却换了授权范围 |
| `session already has N active task instances (limit 100); close finished tasks with TeamSession(action=close) before dispatching more` | `isolated` 实例占满配额 |
| `task nesting depth N exceeds the limit 10; hand the work back to the parent task instead of nesting further` | 嵌套太深 |
| `records X cannot be carried from team "Y": the caller may pass only active Flow records it reads or produces; available: …` | 携带了调用方读不到或不存在的 record |
| `task was interrupted by process restart; explicit retry is required` | 进程重启时任务正在跑 |
| `team "worker" finished without calling any tool, so it did not do the work` | 对方声明了工具却一次没调 |
| `TeamSession requires action=status\|list\|close` | 没传 `action`（`tree` 同样合法，只是这句提示没列它） |
| `TeamSession(action=status) requires task_key` | `status` / `close` 缺 key |
| `task "k" is still running (team "x" instance N); a task cannot be closed while its round is in flight` | 软关闭只收口已完成回合：实例还在跑时拒绝，等它结束再关，或先把实际运行状态回报用户 |

## 常驻前提

链路里的"唤醒调用方"是后台任务完成后的回调，要有进程活着才能发生：

| 跑法 | 派发 | 结果回到调用方 |
|---|---|---|
| `heron --serve`（任何进程不退出的常驻形态） | 会执行 | 会 |
| `heron --prompt "…"` | 会执行，但进程随后退出 | 不会：下一次启动时没跑完的任务按重启规则判失败 |

调试派活要在 `--serve` 下用会话跑，`--prompt` 只能验证"配置能不能派出去"。

## 形状与实现不一致的一处

`Team` 的 schema 里有 `run_in_background`（描述写 `default true`），但当前实现不
读它：`Execute` 建完 durable task 就返回，metadata 恒为 `"wait":false`。传 `false`
不会让调用变成同步，也不会改变返回文案。要同步拿结果只能靠下一轮的自动回传。
