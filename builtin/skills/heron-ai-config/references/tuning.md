# 旋钮：什么时候才需要动

`../SKILL.md` §2 说这些键"别写"。这一份是例外手册：**先有症状，再来这里找一个键**。
每个键都给出默认值、触发条件、代价与验证方式——一次只改一个。

## 0. 先理解一个总规则：轮次只有一个上限

```
生效轮次 = loop.max_rounds        # agent 定义写了就用它
         ? settings.runtime.max_agent_rounds   # agent 没写时的默认值（默认 200）
```

轮次只有一个字段，写下就是生效值；已删除的旧字段会在加载时报错。

## 0.5 起手值：一组，不分类型

| `max_rounds` | `loop.stuck`（默认一组） |
|---|---|
| 120 | `max_repeated_reads: 10`、`action: ask_user`，其余取默认 |

1. **`max_rounds` 是唯一轮次上限**。写 120 就是 120，不会被 settings 里更大的默认值顶掉，也不会被别的字段压小。
2. **卡死检测默认开启**：同参数工具 5 次 / 无新证据 10 轮 / 同文回复 3 次 / 重复读 10 次，命中后按 `action`（默认 `ask_user`）停下来问。默认值已经为只读分析留了余量，通常不用改。
3. **触顶不再丢弃成果**：轮次用尽时返回最后一次文本（或已有答复摘要）作为部分产出，并在回复里标明已达到轮次上限。要在收口窗口前主动收口，见 §7 的轮次观测。

内置 agent 的取值写在各自的 `AGENT.md` 里（如 `meta` 的 120），`settings.json` 的 `agents` 段只对文件定义的 agent 生效，覆盖不了内建定义。

**内置 agent 也有写死值**：`meta`（引擎内建）是 120，且 `settings.json` 的 `agents` 段覆盖不了它（具名报 `overrides an unknown agent`，`"*"` 只作用于文件定义的 agent）。要改就在工作区放同名 `.agents/agents/<name>/AGENT.md`。

## 1. 上下文与压缩

| 键 | 默认 | 什么时候改 | 代价 |
|---|---|---|---|
| `context.max_input_tokens` | 模型容量 | **永不主动写**。只有模型 profile 缺失容量时才对 | 写小了压缩提前、历史被折；这是最常见自伤 |
| `context.max_tool_output_chars` | 容量 × 0.10 × 4（1000K 窗口约 40 万字符，**等于不限制**） | 单条工具输出过大（整读日志/大文件），压缩频繁但窗口没被覆盖。分析型 agent 直接给 24000 | 截断后模型看不到全文，只能重读或换手段 |
| `context.target_ratio` | 0.45 | 压缩后上下文仍太满，且压缩本身成为主要成本 | 压得越浅，压缩次数越多（每次都付摘要调用 + 缓存重置） |
| `context.compaction_threshold` | 0.90 | 需要更早压缩以留出长工具输出空间 | 同上；且必须低于硬限，否则加载报错 |
| `context.compactor` | `llm` | 只想裁剪不想付摘要调用（廉价、质量低） | `mechanical` 不调模型，信息损失更大 |

**判断顺序**：先看 `session.context.compacted` 出现次数 → 再看窗口是否被覆盖 → 最后才调 `max_tool_output_chars`。

## 1.5 推理档位与输出上限

引擎已有一组统一默认，**没有症状不要写**：

| 键 | 默认 | 什么时候改 | 代价 |
|---|---|---|---|
| `reasoning.effort`（Agent 或模型 profile） | `medium`（`models.json` 顶层 `default_reasoning_effort`） | 需要更深推理 → `high`；要更快 → `low` | 推理 token 与回复共用输出上限且按输出计费；档位越高越慢 |
| `max_output_tokens`（Agent）/ `default_max_output_tokens`（`models.json` 顶层） | `32000`（不高于模型自己的 `maxOutputTokens`） | 出现 `finish_reason=length` 或答案被截断 | 设太小会在 thinking 阶段就耗尽预算，返回空回复 |

## 2. 判停

| 键 | 默认 | 什么时候改 | 代价 |
|---|---|---|---|
| `loop.stuck.max_repeated_reads` | 10 | 纯只读任务（取证、分析），第一次触顶提示后仍合理重读 | 放宽后真的原地打转时更晚被发现 |
| `loop.stuck.max_same_failure_class` | 3 | 确认同一错误类的连续失败仍在有效推进（如连续调试命令） | 放宽后同一面墙反复撞更晚被发现 |
| `loop.stuck.action` | `ask_user` | 无人应答的子 agent 希望直接失败时改 `fail` | `ask_user` 需要有人能回答；Spawn 出来的子 agent 无人可答，会挂起 |
| `loop.stuck.max_same_tool_calls` / `max_no_progress_rounds` / `max_same_model_texts` | 5 / 10 / 3 | 只在确认"模型在有效推进但被判停"时 | 与 `max_repeated_reads` 同 |

五个阈值都默认开启；"无进展"只认新证据（新内容的工具结果或写操作），重复返回旧内容的成功调用不计进展。

注意：判停前引擎已经会先给一次提示（"同一内容已返回 N 次…"）。看到提示不等于要改配置，
先确认是不是压缩导致重读同一文件——那种情况该改的是窗口，不是阈值。

## 3. 预算

| 键 | 默认 | 什么时候改 | 代价 |
|---|---|---|---|
| `budget.max_input_tokens` | 0（不限） | 有明确成本上限（如"这个 agent 每次最多 X token"） | 它是**累计** prompt token，不是窗口。按窗口 × 轮数估：24 轮 × 25K ≈ 600K；写 120000 会在第 5 轮左右中止 |
| `budget.max_file_changes` | 0 | 只读 agent 想硬性禁止写 | 读工具的"写"计数口径要确认（改文件才计） |

不再有工具调用次数预算：轮次和并发上限已经给出上界，需要限制工具量时调 `max_rounds` 或 `runtime.max_parallel`。

## 4. 工具与执行模式

| 键 | 默认 | 什么时候改 | 代价 |
|---|---|---|---|
| `tools.builtin` | 无 | 需要能力时加；只在**确认不需要**时减 | 工具定义常驻上下文；写错名字不报错，只是模型看不见 |
| `loop.tool_execution` | 默认并行 | 只有需要限制同批只读工具并发（例如外部检索限流）时写 `sequential` | 串行会让同批只读调用逐个执行、墙钟变长，上下文总量不变 |
| `loop.async_tools` | 空 | 需要长任务脱离本轮（下载、构建） | 异步任务的生命周期要自己收 |
| `loop.max_model_retries` | 引擎默认 | provider 抖动导致失败 | 与"上下文超限恢复"是两套机制，后者只试一次 |

## 5. 结构化输出与完成证据

| 键 | 默认 | 什么时候改 | 代价 |
|---|---|---|---|
| `structured_output` | 无 | 下游要按字段取值（`${records.X.Data.<field>}`） | 模型必须输出合法 JSON；不合法会触发一次重试，仍失败则该轮 failed |
| `completion.require_tool` / `required_tools` | 关 | prompt 已明确"必须先查证"，模型仍直接作答 | 误伤：模型用了别的方式达成同样效果也会被判未完成 |
| `completion.require_workspace_change` | 关 | 任务必须改代码才算完成 | 只读任务开了会必然失败 |
| `hitl.enabled` | 关 | **交互式入口（有人能应答）建议开**；危险动作要人工确认 | 关 = 需要审批的调用直接被拒（不挂起），命中内置受限短语也直接失败；开 = 停在该轮等应答，没人答就一直停（无人值守的子 agent 不要开） |

## 6. 编排兜底（`settings.json`）

| 段 | 默认 | 什么时候改 | 代价 |
|---|---|---|---|
| `runtime.max_team_turns` | 100 / 每 FlowTurn | 合法的长编排被截断（先确认不是路由成环） | 调高会掩盖成环问题 |
| `runtime.max_agent_rounds` | 200 | agent 没写 `loop.max_rounds` 时的默认值；要全局收紧只能改各 agent 的定义 | 不再覆盖 agent 显式写的值 |
| `runtime.max_parallel` | 20 | 同时并行的 Team / Call / 工具不够用 | 调高会同时产生多条大输出，上下文与耗时一起涨 |
| `runtime.max_active_team_sessions` | 100 | `isolated` 实例不够用（未关闭的实例计入配额） | 太高会累积未关闭实例 |
| `logging.level` | `info` | 要 `model request usage` 之类细节 | 日志体积上涨 |
| `tools.restricted_bash_phrases` | 内置 5 条 | 需要额外禁用某类命令 | 命中是"需审批"而非拒绝，无人审批时挂起。按 shell 命令分词匹配：`grep "rm -rf"`、引号内或 heredoc 里的数据不算命中；`bash -c "rm -rf …"`、命令替换、续行会命中，`rm -r -f` 不匹配 `rm -rf`。整机无人值守放行用 `permission_mode: "bypass"` |
| `tools.repl.enabled` | 关（**默认建议开**） | 批量任务（同类调用 ≥3 次或中间结果 >10KB） | 单次调用写成程序反而更贵；程序内无法暂停等审批。关掉后声明了 `REPL` 的 agent 连 `Bash`/`Read` 一起失去，回落写法见 `fields.md` 的 `direct` |
| `permissions`（settings） | 四个工具全 `allow` + 内置底线 | 要让这台机器上的 Bash / Write / 联网走审批或被禁 | `ask` 对 REPL 是"程序跑到该步暂停、批准后续跑"；逐条命令仍受内置底线约束 |
| `permission_mode` | `default`（保留内置底线） | 无人值守任务里 `rm -rf tmp/` 或写 `.env` 反复弹审批，需要整机放行审批 | 顶层 `permission_mode: "bypass"` 跳过所有审批（冷配置需重启）；显式 `deny` 仍拒绝；不提供文件/网络隔离 |

## 7. 改完怎么验证

```bash
S=.agents/data/sessions/$(ls -1t .agents/data/sessions | head -1)

# 判停 / 预算 / 上限：看终态与 stop_reason
jq -r 'select(.type=="session.turn.ended") | "\(.payload.stop_reason) awaiting=\(.payload.awaiting) err=\(.payload.error // "-")"' $S/flow.jsonl

# 压缩：改了窗口/输出上限后，次数应下降
jq -r 'select(.type=="session.context.compacted") | .payload.dropped_count' $S/agent.jsonl | wc -l

# 轮次：改了上限后，是否仍在同一轮数上撞停
jq -r 'select(.type=="session.agent_turn.completed") | .payload.call_result.requests | length' $S/team.jsonl
```

一次只改一个键，跑一轮，对比上面三条。**改完没有变化，就回滚那个键**——
留下一个不生效的配置，比没有配置更难排查。
