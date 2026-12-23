# 判定：跑得对不对、错在哪

命令与字段位置在 `observe.md`。这里只给**判据**与**下一步**。

## 1. 定位顺序（按序，别跳）

```bash
S=.agents/data/sessions/$(ls -1t .agents/data/sessions | head -1)
```

| 步 | 看什么 | 判据 |
|---|---|---|
| 1 | `flow.jsonl` 的 `type` 序列 | `session.created` → `session.turn.started` → `session.team_turn.*` → `session.turn.ended` 走完就是收口了 |
| 2 | `session.turn.ended` 的 `stop_reason` / `awaiting` | `end_turn` 正常；`failed`/`cancelled`/`max_*` 看 `error` 与 `payload.limit` |
| 3 | `session.team_turn.ended` 的 `next.action` 链 | `proceed` 一路到底；出现 `activate`/`return` 是正常移交；`fail` 停下看原因 |
| 4 | `session.agent_turn.completed` 的 `status` 与 `requests` 长度 | 非 `completed` → `error`；`requests` 接近 `max_rounds` → 快撞上限 |
| 5 | `agent.jsonl` 的 `model_response` 序列与 `session.agent.feedback` | 模型为什么会那样答：看每轮 `text`、工具调用、结构化重试 |

## 2. 正常长什么样

| 检查项 | 预期 |
|---|---|
| 会话定位 | 一次提问/续聊追加进同一个 `sessions/<fs_id>/`；判先后用 `seq`，不是行号 |
| 轮次 | 一轮 = `call_result.requests` 里一个元素；同一 agent 多个元素说明它多轮调模型 |
| 终态 | `stop_reason=end_turn` 且 `awaiting=user` 是"答完等你"；`awaiting=tool/approval` 是**在等**，不是失败 |
| team 范围 | 寒暄类只激活 `entry`；出现专家 team 说明被当成任务路由了 |
| 消耗 | flow 级 = 各 `team_result.usage` 之和（与终端 `Tokens:` 同口径）；不要再加 call 层 |
| 证据 | record 同时出现在 `flow.jsonl` 的 `record.published` 与 `evidence.jsonl`；子 Team 的产出出现在 `evidence.jsonl` 是正常的（flow 作用域副本） |

## 3. 异常 → 看什么 → 下一步

| 现象 | 先看 | 下一步 |
|---|---|---|
| `stop_reason=failed` | `payload.error`；撞上限时看 `payload.limit`（哪条上限、实际到多少、最频繁的激活边、最近几跳） | 路由成环就先修路由；`limit.name` 指明的是引擎兜底，别急着调大 |
| `stop_reason=cancelled` + `error=interrupted…` | 这是**上一个**回合被进程中断后补写的终态 | 不是本轮的错误；找进程为什么退出（日志尾部） |
| `call_result.status` 非 completed | `call_result.error` | 工具报错看 `session.tool_call.failed`；模型报错看日志的 provider 错误 |
| `requests` 暴涨 | `session.context.compacted` 次数；单轮 `prompt_tokens` | 上下文膨胀：先删窗口覆盖，再加 `max_tool_output_chars`（见 `tuning.md`） |
| 压缩频繁出现 | `dropped_count`、窗口配置 | 同上；压缩本身不是错误，频繁才是 |
| 模型说"没有某工具" | `AGENT.md` 的 `tools.builtin` 拼写 | 改名字；写错不报错 |
| 模型输出为空 | 是否读了 `payload.text`；是否有 `session.agent.feedback` | 纯工具轮正常；有 feedback 是结构化重试，看 `raw_text` |
| command call 无输出 | `team.jsonl` 的 `session.command_turn.*` | 看退出码与 stderr |
| record 产出了但下游读不到 | `session.record.consumed` 有无对应事件 | 没有 → 下游 `inputs` 没声明或时间窗不对；有 → 看下游注入 |
| 下游 agent 说找不到任务、自己翻 `.agents/data/`；首条 user 是 `Continue from the state above...` | 该 call 的 `inputs` 有没有 `user_message: true`（Flow binding 只保证 team 层拿到派发文本，call 层要另写一份）；跨轮 record 有没有被时间窗过滤 | 补 call 级 `user_message: true`；跨轮 record 会被 `scopeSince` 窗口过滤，上游派发 prompt 要自带结论要点 |
| 子 agent 返回 `needs_input` | 派发文本是否给了完整目标 | 补目标；不要让它自己反查环境 |
| 一轮迟迟不结束 | `runtime.max_team_turns` 与路由是否成环 | 先确认不是成环，再考虑调高兜底 |
| 用户消息为什么到了某个 Team / 为什么没直达已有任务 | `flow.jsonl` 的 `session.user_input.routed`（`target_team`/`task_key`/`reason`）与 `GET /api/sessions/{id}/tasks` | `reason=entry` 且本该续派 → 检查 `allow_user_task_continue`、`task_key` 是否整词命中或是否多个等待任务；正常收口的任务不算 waiting，追问靠入口的 `Team(continue_of=…)` 续接，查派发参数里有没有 `continue_of`、上下文里有没有 `[可续任务]` 块；`reason=explicit_target` 看消息 `@` 前缀/请求 `team` 字段 |
| 派活之后没有任何回传 | `.agents/data/sessions/<flow_session_id>/tool-tasks/` 里任务的状态、日志里的 `async dispatch deferred` / `wake skipped` | 用 `--serve` 跑：一次性 `--prompt` 不回传；链路见 `handoff.md` |
| 模型反复派同一个任务、或在回复里"等结果" | 唤醒回合里有没有合成的 `Collect` 结果与 `[任务清单]` | 见 `handoff.md`：结果由引擎回传，不需要等也不需要再派一次 |

## 3.5 新能力的失败长什么样

| 现象 | 原因 | 下一步 |
|---|---|---|
| 模型说没有 Image / Judge / Speech | 前两个缺三个条件之一：`tools.<name>.enabled`、目录里有对应 `type` 的模型、agent 的 `builtin` 里列了它；`Speech` 不需要目录模型，但要 `base_url` 与 `model` | `--check-config`：无此行=没开；`disabled (…)`=缺模型或端点；`enabled (model X)`=就绪，只剩 `builtin` 没列 |
| `classify call "x": state_from "user_message" resolved to an empty input` | 输入没声明两次（Flow binding + Call 各要 `inputs: {user_message: true}`） | 补上缺的那一处 |
| `classify call "x": no decision model available` | 目录里没有 `type: decision` 的模型 | 开 discovery，或让 `classify.model` 指向存在的名字 |
| 判定永远走 `default` 分支 | record 里没有 `verdict` | 确认产出 verdict 的 call 真的执行过、`output.record` 与 `from_record` 同名 |
| 判定结论与预期相反 | `noul` 是概率，阈值决定折成 yes 还是 no | 看 record 里的 `confidence`；必要时调 `noul_threshold` |

## 4. 从配置预测"应该发生什么"

排查的前提是知道正常形态。先读配置再对照运行时，能立刻分出"配置错了"还是"运行错了"。

| 配置 | 决定 | 对照 |
|---|---|---|
| `flows/*.yml` 的 `teams` 与 `can_activate` | 有哪些 team、谁被允许派给谁 | 绑定了 `can_activate` 时，`flow.jsonl` 里的 `team_id` 必须是它的子集；没绑定则任意 team 都可能出现 |
| `teams/*.yml` 的 `calls` | 每个 team 跑哪些 call、依赖顺序 | `team.jsonl` 的 `agent_turn.*` / `command_turn.*` 应与 calls 对应 |
| `teams/*.yml` 的 `output.record` | 该 team 发布什么 record | `session.record.published` 的 `name` |
| `AGENT.md` 的 `loop.max_rounds` | 轮数上限（未写时用 `runtime.max_agent_rounds`） | `requests` 长度不应超过生效值 |
| `AGENT.md` 的 `structured_output` | 会不会有重试 | 有 `session.agent.feedback` = 模型没按 schema 输出 |
| `settings.json` 的 `runtime` | 编排兜底上限 | 触发时 `stop_reason=max_rounds` / `max_tokens`；触顶会带部分产出返回 |

典型结论：
- 实际激活的 team 不在 `can_activate` 里 → 要么加载的不是你以为的那份定义，要么这个绑定没写 `can_activate`（不写即无边界）。
- 配了 agent call 却只有 `command_turn.*` → 看 call 的 `type`。
- `requests` 接近 `max_rounds` → 该 agent 快撞上限：先收敛 prompt，或按 `tuning.md` 调一个键。

## 5. 划清边界

下结论时区分三类，别混：

| 类别 | 特征 | 处理 |
|---|---|---|
| 配置错 | 与 §4 的预测不一致、加载没报错但行为不对 | 改一个键，再跑一轮 |
| 引擎 bug | 配置自洽、事件与代码逻辑矛盾（例如终态缺失、字段为空） | 最小复现 + 事件片段，报给引擎维护方 |
| 环境/外部 | 网络、凭证、上游服务、沙箱不可达 | 不属配置问题，记录证据后交给对应系统 |

**不要把第三类记成第一类。** 配置改不好网络问题，只会多出一份无用的配置。
