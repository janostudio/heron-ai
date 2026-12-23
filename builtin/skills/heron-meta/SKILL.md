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
  - Knowledge
scripts:
  - scripts/inspect.sh
  - scripts/report.sh
---

# 三件事：搭、看、调

这个 Skill 只放**工作流**：每一步怎么做、检查什么、交什么形状。另外两类内容不在这里重述，免得同一规则两处维护、两处漂移：

- **字段语义、默认值、模板、症状对照表** → `heron-ai-config` skill。
- **事实来源与可信度顺序、证据先于结论、一次一个键、默认不写盘、REPL 纪律** → meta 的常驻规则（`AGENT.md`），每一轮都在，不必在这里重复。

## 先选模式

| 情形 | 读这份 | 交什么 |
|---|---|---|
| 搭一套能跑的（新建 / 改造结构） | `references/compose.md` | 最小配置 + 校验通过 + 一轮真实输入 |
| 看一轮为什么这样走 | `references/analyze.md` | 定位到一层 + 一个键的建议 |
| 调多轮之后的稳定/成本 | `references/tune.md` | 指标 + 假设排序 + 单键实验 |
| 定位到引擎 / 内置技能自身有缺陷（不是配置、用法、环境） | `references/report.md` | 先问用户要不要反馈；同意后给四段报告 + issue 表单链接 |
| 要测这套配置行不行（出题 + 跑一次） | `heron-eval` skill | `.agents/evals/cases/` 下的分层题目 + `heron eval` 结果 |

判断不了模式就问一句。

## 取数脚本

`scripts/inspect.sh` 封装了两个只读接口（`/api/config`、`/api/sessions/<id>/record`），服务在跑时比自己拼请求快。脚本随引擎二进制分发，用 `heron skill` 执行，不在工作区里找文件：

```bash
HERON_BASE_URL=http://127.0.0.1:8080 heron skill heron-meta scripts/inspect.sh config
HERON_BASE_URL=http://127.0.0.1:8080 heron skill heron-meta scripts/inspect.sh record <flow_session_id>
```

没起 `--serve` 时这两个接口不存在；`.agents/data/**` 对文件工具是关闭的，只能走 `Record`/`Logs` 工具——**读不到就说读不到**。

`heron skill heron-meta scripts/report.sh` 在 `report.md` 的场景里生成 issue 正文。

## 整理知识

知识沉淀与归档走 `Knowledge` 工具，不要 shell 出去调 CLI：

- `Knowledge(action="learn", session_id="<id>")`：把一个会话的新增事件蒸馏成 `.agents/knowledge/<topic>/` 条目；省略 `session_id` 则处理本工作区全部会话。已有同主题条目会被原地更新。
- `Knowledge(action="gc")`：归档 `expires_at` 已过的条目（不删文件）。
- `Knowledge(action="list"|"find", kind?, scope?, topic?, tag?, query?, status?, limit?)`：`list` 查元数据（id / title / summary / kind / topic / tags / scope / confidence / path）；`find` 走派生索引全文检索（title/summary/keys/tags/正文）；找到后用 `read` 或 `Read` 读正文。
- `Knowledge(action="read", id)`：读单页（id 或 `topic/id`），自动展开正文里的 `![[...]]` transclusion（支持 `![[id#标题]]`），并返回 `links`（出链，含解析结果）与 `backlinks`（反向链接）。
- `Knowledge(action="links", id)`：只看某页出链与反向链接；`action="graph", scope?, kind?, topic?, tag?, limit?`：看过滤后的链接图（nodes/edges）；`action="tags"`：标签及计数。
- `Knowledge(action="reindex")`：从 Markdown 文件重建派生索引（SQLite：`.agents/data/knowledge-index/knowledge.db`，含元数据、全文词项、链接、标签）；工具作用域只重建可见知识树，全量重建用 `heron knowledge reindex` / `POST /api/knowledge/reindex`。
- `Knowledge(action="curate", scope?, kind?, topic?, tag?)`：让模型看元数据提出 `archive` / `merge` 计划；默认只返回计划，`apply=true` 才执行归档。
- Wiki 写法：正文用 `[[id]]` / `[[topic/id|label]]` 链接页面，用 `![[id]]` / `![[id#标题]]` 嵌入（transclusion）；frontmatter 的 `tags: [slug, ...]` 生成标签页，根 `index.md` 的 Tags 段列出计数与 `.tags/<tag>.md`。
- 返回 JSON：每个会话的 `status`（`learned` / `no_new_events` / `no_distillable_events` / `no_new_knowledge` / `failed`）、新增条目、更新过的 id、warnings 与 `last_seq`。
- 定时：若用户要周期整理，用 `ScheduleWakeup` 排下一次，并在 note 里写明到点后调用 `Knowledge(action="learn")` 与结果的确认方式。

## 查历史会话

- 全文搜聊天记录：`heron sessions search "<词>" [--session <id>] [--limit N]`（或 `GET /api/sessions/search?q=&session_id=&limit=`）。索引在 `.agents/data/session-index/sessions.db`，JSONL 日志仍是真源。
- 会话索引损坏或需要全量重建：`heron sessions reindex`（或 `POST /api/sessions/reindex`）。
