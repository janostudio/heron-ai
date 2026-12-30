# 引擎提示词与工具描述

`agent.md` / `rule.md` / `skill.md` 管三类产物的正文；这份管**引擎注入模型的文本**：工具描述、
系统提示模板、派发提示。它们不是某个 agent 的配置，改它要按引擎文本的规矩来。

## 工具描述

模型读到的工具说明来自 `internal/agent/tool_schemas.go` 的 `builtinSchemas`（`Description` 与参数
描述）；`internal/tool/*.go` 的 `Description()` 只进 REPL 的工具目录摘要。Read / Bash /
Grep / Glob 的两处文本由 `TestBuiltinSchemasMirrorToolDescriptions` 校验一致；改其它工具的
描述时以 schema 为准。

一份描述要回答四件事（照 `Write`、`Bash` 看）：

- 做什么、边界在哪。
- 什么时候**不要**用它：点名替代工具（读文件用 Read 不用 `cat`/`head`/`tail`；找文件用
  Glob 不用 `find`；改文件用 Write 不用 `sed`/`awk`）。
- 失败怎么处理：非零退出码算失败；同一失败命令不重复；权限/护栏的拒绝是最终结论，
  不要换命令或换工具绕过。
- 结果怎么读：空结果 = 搜过的范围里没有，不是"文件不存在"。

## 派发提示（Spawn / Team）

子实例看不到对话、读过的文件和计划理由。

- 任务单自包含：目标、范围、路径与标识符、完成判据、要返回什么。写"基于你的发现"
  （based on your findings）就是把思考转包出去。
- 任务单带已知事实与所缺的决定性证据：用户给的字段 / 线索、record 里的既有结论、
  上一轮 probes（含 captured_at），并写明已有事实**勿重查**；还缺哪个字段才能定档，
  写出来——只写"排查一下"就是把自己的假设空间丢给下游。
- 一个派发只问一个可判定的问题（是非 / 数值 / 清单）：跨层多解拆成多个子任务，
  或先要"最少判别清单"。
- 报告是 worker 的判断，不是工作区的事实：要当结论上报的东西先核对。
- 续跑已有子实例还是新开：下一步需要的上下文正是它已持有的那部分时续跑，否则新开。
- 不派发一次就能做完的事，不重复一个还在跑的子任务。

## 引擎机制要写进系统提示

模型只能看见自己收到的消息。

- `<system-reminder>` 里是引擎注入的本轮背景（turn origin、知识指针、任务台账、待办清单），不是用户
  发言，也不是同事回报。
- 路径触发的规则是另一条 `[rule-notes]` 开头的 system 消息，只在本轮生效，不是对话内容。
- 长对话会被自动压缩：摘要替换掉分析过程；系统提示、提醒与任务台账每轮重建、不被压缩，
  与摘要冲突时以新鲜提醒为准。
- 权限与审批：allow / ask / deny 的权限姿势、始终询问的硬护栏、审批是等待不是失败、被拒
  是最终结论（见 `permissions-and-approval` 模板）。
- 接近窗口上限时，一条 system 消息 `<context-status>` 报告 `usage_ratio` 与
  `recommended_action`；它只影响模型何时收尾，压缩由引擎自动做。

这些行为不从消息里推断，所以要在系统提示里写一句（见 `internal/prompt/builtin.go` 的
`harness-reminders`、`permissions-and-approval`）。

## 分层与装配

- 只有部分 agent 需要的行为规则用**条件装配**：看 `agent.Tools`（`state-management` 看
  是否声明 `State`，`delegation` 看是否声明 `Spawn` 或 `Team`），不要塞进常驻模板。
- 固定模板与 `stable` 块必须逐轮字节相同（缓存前缀）；会变的块标 `semi_stable`/`dynamic`，
  排在最后（`TestBuildSystemPromptOrdersBlocksByStability`）。

## 写完自检

- 删掉哪一句话，模型行为会变？不变的句子是装饰。
- 写的是判据还是强调？强调删掉（"这条很重要"对模型不产生行为）。
- 与代码里的机制一致吗？不一致会教错模型（例如写了"可逆动作不必请示"而策略实际是 `ask`）。
