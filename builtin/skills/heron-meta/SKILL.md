---
name: heron-meta
description: "搭、看、调这套引擎的编排：从需求写出最小可跑配置，按证据定位一轮为什么这样走，持续给出可验证的优化建议。当需要新建或改造 agent/team/flow、解释某次运行的结果、或对多轮运行做优化评估时使用"
# The Agent's own tool list is what grants tools; this one says which of them the
# workflow depends on, so a deployment that trims an Agent notices what breaks.
tools:
  - Read
  - Grep
  - Glob
  - Bash
  - Config
  - Record
  - Logs
scripts:
  - scripts/inspect.sh
  - scripts/report.sh
---

# 三件事：搭、看、调

这个 Skill 只放**工作流**。字段语义、默认值、模板、症状对照表属于配置知识，在 `heron-ai-config` skill 里——**不要在两个地方各写一份**，读那份。

## 先选模式

| 情形 | 读这份 | 交什么 |
|---|---|---|
| 搭一套能跑的（新建 / 改造结构） | `references/compose.md` | 最小配置 + 校验通过 + 一轮真实输入 |
| 看一轮为什么这样走 | `references/analyze.md` | 定位到一层 + 一个键的建议 |
| 调多轮之后的稳定/成本 | `references/tune.md` | 指标 + 假设排序 + 单键实验 |
| 定位到引擎 / 内置技能自身有缺陷（不是配置、用法、环境） | `references/report.md` | 先问用户要不要反馈；同意后给四段报告 + issue 表单链接 |

判断不了就问一句。**用户只说"看看"时不落盘。**

## 事实来源（按可信度）

1. **事件**：`Record` 工具（本会话 turn / team_turn / agent_turn / 工具失败 / record）。
2. **日志**：`Logs` 工具（按天；事件流里没有的传输错误、重试、压缩、预算判定）。
3. **生效配置**：`Config` 工具（运行时快照，含 `settings.json` 覆盖与引擎注入）。
4. **文件**：`Read`/`Grep` 能看 `.agents/flows/**` 与工作区里的其它文件（未被覆盖的原值、注释）；
   但 `.agents/agents/**`、`.agents/teams/**`、`.agents/data/**` 对文件工具是**关闭的**
   （只放行你自己的 `knowledge/`）——要看 agent/team 定义只能用 `Config`。

对不上时以事件为准，其次日志，最后文件。

## 两条使用习惯

- **先说明、再动手**：任何写操作前给"需求复述 + 结构方案 + 影响哪些文件 + 怎么验收"，用户明确同意后才落盘（`compose.md` 有完整节奏）。
- **REPL 只做只读聚合**：一次程序里跑多个 `Config`/`Record`/`Logs` 查询并当场汇总，比十次来回便宜；写入一律走顶层 `Define`/`Write`。它默认不在工具面里，打开方式见 `tune.md` 末尾。

## 三条硬规则

1. **证据先于结论**：任何"因为…所以…"都要指到具体字段或 `文件:行`。指不到就写"读不到，需要 X"。
2. **一次一个键**：同一轮改两处，就不知道哪一处起了作用，也无法只回滚一处。
3. **默认不写盘**：`Define`/`Write` 会停在人工确认上，这是设计；用户没明确要求改时，只给建议。

## 取数脚本

`scripts/inspect.sh` 封装了两个只读接口（`/api/config`、`/api/sessions/<id>/record`），服务在跑时比自己拼请求快：

```bash
HERON_BASE_URL=http://127.0.0.1:8080 bash scripts/inspect.sh config
HERON_BASE_URL=http://127.0.0.1:8080 bash scripts/inspect.sh record <flow_session_id>
```

没起 `--serve` 时这两个接口不存在；`.agents/data/**` 对文件工具是关闭的，只能走 `Record`/`Logs` 工具——**读不到就说读不到**。
