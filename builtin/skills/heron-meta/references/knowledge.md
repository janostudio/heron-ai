# 整理知识与查历史会话

解决两类判断：知识条目怎么沉淀、归档、检索；历史会话怎么搜。知识的写入只走 `Knowledge` 工具，不用 `Bash` 调 CLI。

## Knowledge 工具

- `Knowledge(action="learn", session_id="<id>")`：把一个会话的新增事件蒸馏成 `.agents/knowledge/<topic>/` 条目；省略 `session_id` 则处理本工作区全部会话。已有同主题条目会被原地更新。
- `Knowledge(action="gc")`：归档 `expires_at` 已过的条目（不删文件）。
- `Knowledge(action="list"|"find", kind?, scope?, topic?, tag?, query?, status?, limit?)`：`list` 查元数据（id / title / summary / kind / topic / tags / scope / confidence / path）；`find` 按问题簇（topic）打分返回最好的几个簇（每簇带 question / aliases / covers 与最匹配的条目），不再平铺条目；拿到簇后用 `read` 读簇页或读具体条目。
- `Knowledge(action="read", id)`：读单页（id 或 `topic/id`），自动展开正文里的 `![[...]]` transclusion（支持 `![[id#标题]]`），并返回 `links`（出链，含解析结果）与 `backlinks`（反向链接）；`id` 直接传 topic slug 时返回该 topic 的簇页（`<topic>/index.md`：问句、问法别名、覆盖的子问题、条目列表），一次读完一个簇。
- `Knowledge(action="links", id)`：只看某页出链与反向链接；`action="graph", scope?, kind?, topic?, tag?, limit?`：看过滤后的链接图（nodes / edges）；`action="tags"`：标签及计数。
- `Knowledge(action="reindex")`：从 Markdown 文件重建派生索引（SQLite：`.agents/data/knowledge-index/knowledge.db`，含元数据、全文词项、链接、标签）；工具作用域只重建可见知识树，全量重建用 `heron knowledge reindex` / `POST /api/knowledge/reindex`。
- `Knowledge(action="curate", scope?, kind?, topic?, tag?)`：让模型看元数据提出 `archive` / `merge` 计划；默认只返回计划，`apply=true` 才执行归档。

`learn` 返回 JSON：每个会话的 `status`（`learned` / `no_new_events` / `no_distillable_events` / `no_new_knowledge` / `failed`）、新增条目、更新过的 id、warnings 与 `last_seq`。

## 页面写法

- 正文用 `[[id]]` / `[[topic/id|label]]` 链接页面，用 `![[id]]` / `![[id#标题]]` 嵌入。
- frontmatter 的 `tags: [slug, ...]` 生成标签页；根 `index.md` 的 Tags 段列出计数与 `.tags/<tag>.md`。

## learn 提示词

不配置就用内置默认。需要不同场景的总结规则时，在 `.agents/settings.json` 的 `knowledge` 段配 `prompt`（内联）或 `prompt_file`（工作区相对路径，每次 learn 读取），二选一即可；两个都配时以 `prompt` 为准。

- `prompt_file` 文件缺失或空白会令 learn 失败。
- 自定义提示词必须保留 frontmatter 字段与 `---KNOWLEDGE---` 分隔符，否则输出无法解析。
- 改内联 `prompt` 需重启或重载定义生效；改 `prompt_file` 文件内容下一次 learn 即生效。

## 周期整理

用户要周期整理时，用 `ScheduleWakeup` 排下一次，并在 note 里写明到点后调用 `Knowledge(action="learn")` 与结果的确认方式。

## 查历史会话

- 全文搜聊天记录：`heron sessions search "<词>" [--session <id>] [--limit N]`（或 `GET /api/sessions/search?q=&session_id=&limit=`）。索引在 `.agents/data/session-index/sessions.db`，JSONL 日志仍是真源。
- 会话索引损坏或需要全量重建：`heron sessions reindex`（或 `POST /api/sessions/reindex`）。
