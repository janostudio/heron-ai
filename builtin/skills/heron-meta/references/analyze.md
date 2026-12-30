# 看：这一轮为什么这样走

一次运行留下的三类证据，各回答不同的问题。**先取事件，再补日志，最后看配置文件。**

## 1. 取数

```text
Record(layer=trace)                                    # 时间花在哪：spans + totals（先看这个）
Record(session_id 默认本会话, layer=flow,  limit=40)   # 走了谁、在哪停、下一步是谁
Record(layer=team)                                     # 谁在跑、agent_turn 成败
Logs(level=warn, contains=<关键词>)                    # 事件里没有的：重试、压缩、预算、崩溃前一行
Logs(span_id="<trace 里的 span id>")                   # 只看某一次模型轮次/工具调用的日志
Config(section=flow|teams|agents, name=…)              # 这件事发生时，生效的是哪份定义
```

`Record` 只认当前会话，换 id 会被拒；`Logs` 默认也只读当前会话，`scope=all` 用于巡检。

读事件只看四个字段：`stop_reason`、`awaiting`、`next_action`、工具失败的 `error`。

拿不准是哪一次调用时，用 `span_id` 串：trace 给出 `spans[].id` 与耗时，`Logs(span_id=…)`
给出那次调用写过的行——两边是同一个字符串。

## 2. 落到一层（先上游后下游）

| 现象 | 先确认 | 层 |
|---|---|---|
| 回答它的不是它自己 | 这一轮的入口是谁（`team_turn.started` 的第一个 team） | 入口 |
| 消息没到预期 Team / 本该续派已有任务却没直达 | `session.user_input.routed` 的 `target_team`/`task_key`/`reason`；`GET /api/sessions/{id}/tasks` 看任务树（awaiting/owner） | 入口 / 路由 |
| 该走的下一步没走 | `next_action` 是 `return` 还是 `proceed`；binding 有没有写 `on_proceed` | 路由 |
| 永远落 `default` | 分支读的 record 里有没有 `verdict`；`from_record` 与产出名是否同名 | 路由 |
| record not found / not among call inputs | 产出方有没有 `output.record`；消费方 `inputs` 名字是否对齐 | 输入 |
| 下游 Agent 空转、自己翻 `.agents/data/` 找任务（首条 user 是 `Continue from the state above...`） | `team_turn.started.input` 是否非空；该 call 的 `inputs` 有没有 `user_message: true`（Flow binding 只保证 team 层）；有无对应的 `session.record.consumed` | 输入：call 级缺 `user_message`，或跨轮 record 被时间窗过滤 |
| Team 起不来，提示缺依赖 | 依赖在这一会话有没有产出过 | 输入 |
| 一轮明显变慢 | `trace.totals`：`model_ms` 大还是 `tool_ms` 大；两者都小则是 `orchestration_ms`（调度/压缩/审批等待） | 执行 |
| `stop_reason=max_rounds` | 任务真大，还是提示词不收口 | 执行 |
| `max_input_tokens` | 预算键是被显式写的，还是默认值撞上了 | 执行 |
| 反复读同一个文件被判停 | 压缩导致重读，还是任务本来就只读 | 执行 |
| 模型说"没有某工具" | `tools.builtin` 拼写（写错不报错，只是看不见） | 执行 |
| 答复与 responsibility 不符 | prompt 里有没有写完成判据 | 表达 |

一次只报一层。同一现象落在两层时，先报上游那层——改下游只是把症状挪个位置。

## 3. 三个容易误判的地方

1. **`--check-config` 通过 ≠ 配得对**：它只证明引用对得上，拦不住"窗口写小、预算写紧、判据没写"这类语义错误。
2. **未知键被静默丢弃**：YAML 非严格解码，键名写错不报错也不生效；`--check-config` 与启动日志会给 `unknown field` warning，但不阻断。所以"改了没变化"先看有没有这条告警、再怀疑键名，别先怀疑引擎。
3. **`awaiting=user` 不代表成功**：它只说明收口在等人；要看 `stop_reason` 与答复内容是否真的回答了问题。

## 4. 结论的形状

按 `AGENT.md` §五 的输出契约（结论 → 证据 → 建议），三行以内；建议要带改哪个键、改成什么、怎么验证、怎么回滚，或写「无需改动」。不要贴大段日志；引用日志时给"哪天 + msg + 关键字段"即可，原文让用户自己去 `Logs` 看。
