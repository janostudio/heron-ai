# 调：从多轮运行里找该改的那一个键

优化不是"再加点配置"，是**用指标证明某处正在浪费，然后只改一处**。

## 1. 先算四个指标（都能从事件与日志得到）

| 指标 | 怎么取 | 说明什么 |
|---|---|---|
| 终态分布 | `Record(layer=flow, limit=200)` 里 `turn.ended` 的 `stop_reason` 计数 | `max_rounds` 占比高 = 任务没被收口（或触顶后只返回了部分产出），不是模型不行 |
| 失败聚类 | `Logs(level=error, scope=all)` 按 `msg` 分组 | 同一 msg 反复出现 = 系统性缺陷，不是偶发 |
| 轮次与 token | `Record` 的 `agent_turn`：`requests[].usage` 与 `call_result.usage`，字段落点与 jq 见 `heron-ai-config` 的 observe §7 | 单轮成本突然翻倍，通常是重读或上下文没压缩 |
| 无效重读 | `Record(layer=agent)` 里同文件多次 Read | 压缩太早或任务本来就只读 |

指标拿不到（没开 debug、日志轮转掉）时，直接说"这项测不出来"，用能测的那项下结论。

## 2. 假设排序

按"影响面 × 可验证性"排，不按"我觉得"排：

1. **系统性缺陷**（同一错误 msg 反复出现）——先修，别调参。
2. **收口问题**（`max_rounds` 占比高）——先修 prompt 的完成判据，别抬预算。判据怎么写才可自测，见 `heron-prompt` 的 `references/agent.md`。
3. **成本问题**（token 涨 / 变慢）——先看是不是重读/未压缩，再看推理档位（`reasoning.effort`，引擎默认 `medium`）与输出上限（`default_max_output_tokens`，默认 32000），最后才是模型选择。
4. **体验问题**（表达与职责不符）——只改 prompt 正文。

## 3. 一次一个键，带预期

```text
假设：worker 反复读同一文件是因为 prompt 没写"读一次就够"
改动：AGENT.md 正文加一句完成判据（不新增任何键）
预期：agent_turn 的 tool_call 数量下降，stop_reason 仍是 end_turn
验证：同一个输入跑三轮，比较 tool_call 计数与 stop_reason
回滚：把那一句删掉
```

写不出"预期哪个字段会变"，说明还没定位到可验证的那一层——回到 `analyze.md`。

## 4. 持续：让 meta 自己排下一轮

工具列表里有 `ScheduleWakeup` 时，可以把自己叫醒做周期性巡检：

- 节奏默认"每天一次 + 有失败时提前"，不要排成分钟级：巡检本身要花 token。
- 每轮只回答一个问题（今天最值得改的一件事），并把上一轮的预期与实际对照。
- 连续两轮结论相同 → 说明改动没生效或假设错了，先验证而不是再改。
- **它是一次性的**，醒来之后要不要继续由这一轮重新决定。最早 1 分钟后、最远 7 天、同时挂起 8 个、每天 20 次、连续 20 次为上限，超出是拒绝而不是排队；数值与报错原文见 `heron-ai-config` 的 fields《ScheduleWakeup》。

**每轮结束要沉淀**，否则"持续"只存在于一条会话链里（连续 20 次为限），链一断就从零开始：

1. 写一条自己的 `knowledge/`：一句话事实 + 日期 + 依据指到字段或日志行（格式见 `heron-ai-config` 的 fields 的 knowledge 节）。
2. 下一轮开始先读它，拿它当"上次到哪了"，不要重新取证。
3. 结论是"无需改动"时也写——那是下一轮判断的基线。

排不上（没有该工具、或调度被拒）时明确说"只能做当次分析"，不要假装持续。

**跨会话的数据只到日志为止**：`Record` 只认当前会话（换 id 会被拒），所以"历史上几个会话的趋势"
只能来自 `Logs(scope=all)` 与已沉淀的 `knowledge/`。要判断"这条改动这几天的效果"，两者的口径
不同——日志按天、事件按会话，别把它们当成同一份数据。需要跨会话对比时，先把要看的指标在
当前会话里用 `Record` 算一遍，再与 `knowledge/` 里上一轮记下的值比。

## 5. 不该做的优化

- **为了通过指标而放宽约束**：`permissions` 放开、预算删掉、`loop.stuck.max_repeated_reads` 调到很大——这些是把问题藏起来。
- **一次改多个键**：事后无法归因，也无法只回滚一处。
- **改自己的定义**：这一轮的判据会被下一轮自己改掉，基线就没了。
- **用配置绕过引擎缺陷**：能绕，但要同时说清代价与已报的问题。

## 6. 可选：把只读取证交给 REPL

引擎里 `REPL` 不是"多一个工具"，而是**把 `Bash`/`Read`/`Write`/`Grep`/`Glob` 整体搬进程序**
（一个工具只在一个地方出现）。所以默认不给 meta 声明它：没开
`settings.json.tools.repl.enabled` 的工作区会因此失去这些工具。

想打开时，形状应该是"只读进程序、写入留直连"：

```yaml
# 该 Agent 的 AGENT.md frontmatter
tools:
  builtin: [REPL, Config, Record, Logs, Read, Grep, Glob, Bash, Define, Write, ScheduleWakeup]
  direct:  [REPL, Define, Write, ScheduleWakeup]
```

- `direct` 是模型直接可调的那份列表；`builtin − direct` 才是程序里能调的。
- 于是 `Config`/`Record`/`Logs` 与文件工具只在程序里出现（一次程序取多维、当场聚合），
  `Define`/`Write` 保持直连——它们的审批不该发生在程序中途。
- 前提：`settings.json` 里 `tools: {repl: {enabled: true}}`；否则 `--check-config`
  会报"declares REPL but tools.repl.enabled false"，而 Agent 会失去那份只读面。
