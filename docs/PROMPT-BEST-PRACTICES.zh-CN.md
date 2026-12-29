# 提示词最佳实践

本文是给"改引擎提示词 / 写工具描述 / 写派发提示"的人（和 agent）用的判据集，不是现状清单；
现状以 [PROMPT-SCHEME.zh-CN.md](./PROMPT-SCHEME.zh-CN.md) 为准。已落地与待讨论项见 §6。

## 1. 写模型读的文本

- 写**判据**，不写强调。"这条很重要 / 必须遵守"对模型不产生行为；"违反它会在哪一步出错、
  属于哪一类"才有用。
- 每轮都进上下文的句子，删掉哪句行为会变就保留，删掉不变的就是装饰。
- 理由不写进正文（除非理由本身就是判据——例如"输出会被 TTS 朗读"能推出全部标点规则）。
- 一个文件只回答一个问题；细节下沉到 skill references 或文档。

## 2. 工具描述

模型实际读到的工具说明有两个来源，必须一起改：

- `internal/agent/tool_schemas.go` 的 `builtinSchemas`：模型可见的 schema（顶层 `Description` + 参数）。
- `internal/tool/*.go` 的 `Description()`：只进 REPL 工具目录摘要，不进对话 schema。
- Read / Bash / Grep / Glob 的两处文本由 `TestBuiltinSchemasMirrorToolDescriptions` 校验一致；
  其它工具以 schema 为准。

一份好的工具描述回答四件事，而不是一句"执行 X"：

- **它做什么**（产出、边界）。
- **什么时候不要用它**：有更合适的工具就点名替代（读文件用 Read 不用 `cat`/`head`，找文件
  用 Glob 不用 `find`，改文件用 Write 不用 `sed`）。
- **失败了怎么处理**：非零退出码是失败；同样的失败命令不要重复；权限/护栏的拒绝是最终
  结论，不要换命令或换工具绕过。
- **结果怎么看**：空结果代表"搜过的范围里没有"，不是"文件不存在"。

## 3. 派发（Spawn / Team）

子实例看不到你的对话、读过的文件和做计划时的理由。所以：

- **任务单自包含**：目标、范围、路径与标识符、完成判据、要返回什么。用"基于你的发现"
  （based on your findings）就是把思考转包出去了。
- **自己综合**：报告说的是 worker 的判断，不是工作区当前的样子；要当作事实上报的东西先核对。
- **续跑还是新开**：下一步需要的上下文正是子实例已经持有的那部分时续跑；否则新开。
- **不派发自己能一次做完的事**，也不重复一个还在跑的子任务。

## 4. 引擎机制要在提示词里出现

模型只能看见自己收到的消息。以下都是引擎行为，不从消息里推断，就要在系统提示里写一句：

- `<system-reminder>` 标签里的内容是引擎注入的本轮背景，不是用户发言也不是同事回报。
- 路径触发的规则是另一条 `[rule-notes]` 开头的 system 消息，不属于 `<system-reminder>`，
  只在本轮生效。
- 长对话会被自动压缩：摘要替换掉分析过程；系统提示、提醒与任务台账每轮重建、不被压缩，
  与摘要冲突时以新鲜提醒为准。
- 压缩丢的是"当时怎么想的"，台账管"手上要做什么"（见 `docs/context-management.md`）。

## 5. 装配与稳定性

- 只有一部分 agent 需要的行为规则**条件装配**：`tool-usage` 看 `tools.builtin` 非空，
  `state-management` 看是否声明了 `State`，`delegation` 看是否声明了 `Spawn` 或 `Team`。
  无此能力的 agent 不会收到它（见 `internal/prompt/builtin.go` 的 `BuildSystemPrompt`）。
- 固定模板与 stable 上下文块必须逐轮字节相同——它们在缓存前缀里；会变的块标
  `semi_stable` / `dynamic`，排在最后（`TestBuildSystemPromptOrdersBlocksByStability`）。

## 6. 已落地与待讨论

### 6.1 授权/风险动作的引擎级提示（已落地）

模板 `permissions-and-approval`（`internal/prompt/builtin.go`，始终装配）说清：权限姿势
（allow / ask / deny，作用于 Bash / Write / WebSearch / WebFetch）与始终询问的硬护栏
（`rm -rf`、`sudo `、`shutdown`、`mkfs`、`git reset --hard`、写 `.env*`）、审批是等待不是
失败、拒绝是最终结论（换命令 / 换工具 / 写脚本重试都不行）、审批不可用时报告而不绕路、
先做完不需要审批的部分再让用户确认具体一步。

装配取舍：权限是**全运行时**姿态（不是"声明了某工具的 agent 才有"），且 `hitl.enabled=false`
时"需要审批"会直接变成拒绝——两种情形都需要这段文字，所以它始终装配，与 `Spawn`/`Team`
的按能力条件装配不同。

值得盯的指标：`waiting_approval` 等待次数、被拒后的重试次数、工具调用轮次。

### 6.2 上下文用量提示（方案 A，已落地）

`internal/agent/context_status.go` 的 `contextStatusMessage` 只在估算用量达到
`context.compaction_threshold`（默认 0.90，或配置的该值）时，以一条 system 消息附在本轮请求
尾部（不进 `MessageContextManager`，也不进历史）：`<context-status>` 给出 `usage_ratio`，并
说明压缩由引擎自动执行、无需调用工具、不要因此收尾或缩短任务。每个压缩周期最多出现一次
（由 `contextStatusAdvised` 控制，压缩成功 / `Reset` / 用量回落到阈值以下后重置）。低于阈值
或窗口未知（`MaxInputTokens <= 0`）时不出现；估算值来自 `MessageContextManager.UsageRatio()`。
早期版本曾在 0.50 / 0.80 两档给出 `consider_compaction` / `prioritize_compaction` 并每轮附加，
实测会让模型提前收尾，已移除。

已知风险：提醒不一定被照做；估算有误差（估算器口径与压缩阈值一致）。

### 6.3 让模型触发压缩：Compact 工具（方案 B，待讨论）

- 模型调用 `Compact`（无参数）→ 只登记请求，不立即压缩；runtime 在该工具批之后执行
  `CompactForce`，并让已有自动 / 手动压缩优先。
- 需要动的面：`internal/agent` 的工具注册与 `builtinSchemas`、`settings.permissions`
  字段（按工具名逐项配置）、测试、事件记录。
- 与 `task-ledger` 的取舍：压缩丢分析过程已被台账与 `Injected` 消息兜住，方案 B 的边际
  收益低于「写清压缩语义」与方案 A；先观察 A 的效果，再评估 B。
- 要定的点：`Compact` 是否默认关闭；与自动压缩撞上时的优先级细节；请求与结果如何记入事件。

## 7. 不采纳

- **多产品模板目录 / 按模型家族分变体 / 模板变量引擎**：heron 是单一引擎，模板是 Go 常量，
  拆成多份带来的同步面大于收益。
- **压缩提示的双段输出（先析后摘）**：压缩调用输出上限 1024 token，思维链会挤占摘要。
- **用自动召回替换知识指针**：知识走 agentic search + 渐进披露，指针块稳定、可缓存，
  注入式召回会破坏缓存前缀并随语料增长。
