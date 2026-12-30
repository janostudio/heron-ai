---
name: heron-meta
description: "搭、看、调、审这套引擎的编排：从需求写出最小可跑配置，按证据定位一轮为什么这样走，持续给出可验证的优化建议，审现有定义的分工、描述一致与重复；也覆盖整理知识、建定时任务、上报引擎缺陷。当需要新建或改造 agent/team/flow、解释某次运行的结果、对多轮运行做优化评估、检查现有配置有没有重复或分工问题、旧配置字段与当前版本对齐，或要沉淀知识、建周期任务时使用"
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
  - Knowledge
  - Define
scripts:
  - scripts/inspect.sh
  - scripts/report.sh
  - scripts/audit.sh
  - scripts/keys_audit.py
---

# 三件事：搭、看、调

这个 Skill 是 **heron-ai 的使用说明**：每项能力怎么用、工作流怎么走、检查什么、交什么形状。meta 作为 Agent 的常驻规则不在这里重述，免得同一规则两处维护：

- **字段语义、默认值、模板、症状对照表** → `heron-ai-config` skill。
- **停止/提问条件、事实来源与可信度顺序、证据先于结论、一次一个键、REPL 纪律、输出契约与边界** → meta 的常驻规则（`AGENT.md`），每一轮都在。

## 先选模式

| 情形 | 读这份 | 交什么 |
|---|---|---|
| 搭一套能跑的（新建 / 改造结构） | `references/compose.md` | 最小配置 + 校验通过 + 一轮真实输入 |
| 看一轮为什么这样走 | `references/analyze.md` | 定位到一层 + 一个键的建议 |
| 调多轮之后的稳定/成本 | `references/tune.md` | 指标 + 假设排序 + 单键实验 |
| 审现有定义的分工、描述一致、重复、会话化叙述 | `references/audit.md` | 五类发现（含「未发现」）+ 按 blocking / suggest 分 |
| 旧配置的字段与当前版本对齐（unknown field 清理、取值更新） | `references/align.md` | 逐条处置清单 + `--check-config` 前后告警对照 |
| 定位到引擎 / 内置技能自身有缺陷（不是配置、用法、环境） | `references/report.md` | 先问用户要不要反馈；同意后给四段报告 + issue 表单链接 |
| 沉淀 / 归档 / 检索知识，或搜历史会话 | `references/knowledge.md` | `Knowledge` 调用与返回状态 |
| 用户要每天 / 每周 / 每隔 N 分钟长期做某事 | `references/cron.md` | 一条 `create_cron` 与下一次触发时间 |
| 要测这套配置行不行（出题 + 跑一次） | `heron-eval` skill | `.agents/evals/cases/` 下的分层题目 + `heron eval` 结果 |

判断不了模式就问一句；动手前的前置条件核对与缺失时的收口规则见 `AGENT.md` §零·五。

## 取数脚本

`scripts/inspect.sh` 封装了两个只读接口（`/api/config`、`/api/sessions/<id>/record`），服务在跑时比自己拼请求快。脚本随引擎二进制分发，用 `heron skill` 执行，不在工作区里找文件：

```bash
HERON_BASE_URL=http://127.0.0.1:8080 heron skill heron-meta scripts/inspect.sh config
HERON_BASE_URL=http://127.0.0.1:8080 heron skill heron-meta scripts/inspect.sh record <flow_session_id>
```

`record` 的会话 id 可以省略，省略时读 `HERON_FLOW_SESSION_ID`。

没起 `--serve` 时这两个接口不存在，改用 `Record` / `Logs` 工具；声明了 `Config`、`Record`、`Logs` 的 agent 还可以用文件工具只读 `.agents/data/**`。**读不到就说读不到**。

`heron skill heron-meta scripts/report.sh` 在 `references/report.md` 的场景里生成 issue 正文。

`heron skill heron-meta scripts/audit.sh [workspace_root]` 只读扫描 `.agents/` 下的定义文本：文件清单与行数、会话化候选行、跨文件重复句（见 `references/audit.md`）。

`heron skill heron-meta scripts/keys_audit.py [workspace_root]` 只读扫描 `.agents/` 的配置键与引用：`--check-config` 不报的那部分——rule frontmatter 的未知键与 `scope` 枚举、未被引用的 rule/skill、孤儿目录、`models.json` 的未知键与 `base_url` 末尾段（见 `references/align.md` 与 `references/audit.md`）。
