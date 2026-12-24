# 会话列表与会话读取性能：问题、方案与收益

> 状态：方案草案（待评审），**描述现状问题与计划，不代表已实现**
> 范围：`GET /api/sessions` 列表、会话页读取链路（`/record` 等派生视图）、会话 SSE 与索引层
> 行号以 `caee8cb` 之后的 master 为准（取证日期 2026-12-24）

---

## 1. 问题

**一句话**：`/api/sessions` 与打开会话的耗时随会话数量与单会话日志体积线性恶化——列表每请求都要对仍在追加的会话重读整份 `flow.jsonl` / `team.jsonl`，打开会话则对同一份日志全量重放并重算执行图。

取证样本（真实工作区）：

| 指标 | 数值 |
|---|---|
| 会话数 | 104 个 |
| 会话数据总大小 | 362 MB |
| 最大单会话 | `flow.jsonl` 49.7 MB + `team.jsonl` 17.5 MB + `agent.jsonl` 75.0 MB + evidence 6.4 MB ≈ **148 MB** |

现象：

- 列表接口的延迟随会话总量增加；只要有一个会话在跑，它的每一行日志写入都会让下一次列表请求重新解析整份日志。
- 打开大会话时，首次渲染要等到全量 Replay + 全量建图完成，期间页面为空。
- 同一会话的 `/record`、`/nodes`、`/trace`、`/tasks?view=sidebar` 并发到达时，各自把同一份日志重算一遍。

---

## 2. 根因

### 2.1 列表主路径：缓存失效键只有文件 size

- 列表入口：`HandleSessionList` → `sessionlist.List`（[internal/view/web.go:83](../internal/view/web.go#L83)、[internal/view/web.go:88](../internal/view/web.go#L88)）。
- `list` 持全局互斥锁 `indexMu`（[internal/sessionlist/list.go:121-122](../internal/sessionlist/list.go#L121)），并在锁内 `openSessionIndex` 后调用 `syncSummaries`（[internal/sessionlist/list.go:125](../internal/sessionlist/list.go#L125)、[internal/sessionlist/list.go:130](../internal/sessionlist/list.go#L130)）。
- `syncSummaries`（[internal/sessionlist/sqlite_index.go:272](../internal/sessionlist/sqlite_index.go#L272)）对每个会话计算 `flowSize`/`teamSize` 签名（[internal/sessionlist/sqlite_index.go:305-306](../internal/sessionlist/sqlite_index.go#L305)），签名就是文件字节数（[internal/sessionlist/sqlite_index.go:152-158](../internal/sessionlist/sqlite_index.go#L152)）；只有 `row.matchesSizes(...)` 为真才命中缓存（[internal/sessionlist/sqlite_index.go:307](../internal/sessionlist/sqlite_index.go#L307)）。
- 结果：**一个活跃会话每追加一行，size 就变，下一次 `GET /api/sessions` 必然 cache miss**，于是走 `readSession`（[internal/sessionlist/sqlite_index.go:319](../internal/sessionlist/sqlite_index.go#L319)）：
  - `readEvents` 用 `fs.Read` **整读** `flow.jsonl`（[internal/sessionlist/list.go:143](../internal/sessionlist/list.go#L143)、[internal/sessionlist/list.go:301-302](../internal/sessionlist/list.go#L301)）；
  - `sumTeamTokens` 再**整读** `team.jsonl`（[internal/sessionlist/list.go:250](../internal/sessionlist/list.go#L250)、[internal/sessionlist/list.go:259](../internal/sessionlist/list.go#L259)）。

对一个 49.7 MB 的活跃 flow 会话，一次列表刷新就是整文件读 + 逐行 JSON 解析。

### 2.2 打开会话：全量 Replay + 全量建图，且 4 个端点各算一遍

- `sessionFacts` 先调 `h.sessions.Replay`（[internal/view/record_cache.go:74-75](../internal/view/record_cache.go#L74)）；`Replay` 对 flow/team/agent 三层走增量引擎，但**进程内首次**没有 offset（[internal/storage/session.go:308](../internal/storage/session.go#L308)、[internal/storage/session.go:329](../internal/storage/session.go#L329)），等价于整读三层文件；`decodeEventLines` 把每行 `Payload` 解成 `map[string]any`（[internal/storage/session.go:46](../internal/storage/session.go#L46)、[internal/storage/session.go:497](../internal/storage/session.go#L497)）。
- 然后 `eval.Observer.ObserveEvents` → `factsFrom` 做 `NewGraph(events)` 全量建图（[internal/eval/source.go:103](../internal/eval/source.go#L103)、[internal/eval/source.go:117](../internal/eval/source.go#L117)、[internal/eval/correlation.go:101](../internal/eval/correlation.go#L101)）。
- 同一份 `sessionFacts` 被四个端点分别调用：`HandleRecord`（[internal/view/web.go:557](../internal/view/web.go#L557)、调用点 [internal/view/web.go:586](../internal/view/web.go#L586)）、`HandleSessionNodes`（[internal/view/web.go:648](../internal/view/web.go#L648)、调用点 [internal/view/web.go:658](../internal/view/web.go#L658)）、`HandleTrace`（[internal/view/web.go:777](../internal/view/web.go#L777)、调用点 [internal/view/web.go:788](../internal/view/web.go#L788)）、`writeSidebarTasks`（[internal/view/task_thread.go:574](../internal/view/task_thread.go#L574)、调用点 [internal/view/task_thread.go:579](../internal/view/task_thread.go#L579)）。
- 而 `/topology` 与 `/recovery` 不走 `sessionFacts`，各自再 `Replay` 一次（`loadTeamInstances`/`loadAgentSessions` 在 [internal/runtime/flow/session_state.go:28](../internal/runtime/flow/session_state.go#L28)、[internal/runtime/flow/session_state.go:92](../internal/runtime/flow/session_state.go#L92)，`RecoveryStatus` 在 [internal/runtime/flow/runtime.go:715](../internal/runtime/flow/runtime.go#L715)）——同一份日志的折叠被反复重算。
- `recordCache` 每进程最多保留 `maxKeep = 8` 个会话（[internal/view/record_cache.go:36](../internal/view/record_cache.go#L36)），且 `get` 只认 `lastSeq` 相同（[internal/view/record_cache.go:42](../internal/view/record_cache.go#L42)），**没有 single-flight**：同一会话的并发请求在首次 miss 时全部各自全量计算，然后各自 `put`。

### 2.3 SSE：`ReadOne` 绕开索引，整读脏会话

- `HandleSessionStream` 收到变更通知后，对每个脏会话调用 `sessionlist.ReadOne`（[internal/view/session_stream.go:134](../internal/view/session_stream.go#L134)）。
- `ReadOne` 直接 `readSession`（[internal/sessionlist/list.go:90](../internal/sessionlist/list.go#L90)、[internal/sessionlist/list.go:142](../internal/sessionlist/list.go#L142)），**完全不经过 sessions 索引表**，每条 SSE 事件都整读 `flow.jsonl` + `team.jsonl`。
- 前端：SSE `update` 消息进入 `applySessionUpdates`（[internal/view/webassets/features/sidebar.js:950](../internal/view/webassets/features/sidebar.js#L950)），只要行里有 archived 变化或 DOM 行缺失就走 `scheduleListRefresh()`（[internal/view/webassets/features/sidebar.js:946](../internal/view/webassets/features/sidebar.js#L946)、[internal/view/webassets/features/sidebar.js:961](../internal/view/webassets/features/sidebar.js#L961)），300ms 后 `refreshSidebar` 重新 `GET /api/sessions`（[internal/view/webassets/features/sidebar.js:852-859](../internal/view/webassets/features/sidebar.js#L852)、[internal/view/webassets/features/sidebar.js:976](../internal/view/webassets/features/sidebar.js#L976)）。会话集合每变化一次（例如归档、新建）就多一轮全量列表。

### 2.4 结构性开销：串行 + 全局锁 + 每请求 open + 整读持锁 + 列表全扫任务

| 开销 | 证据 |
|---|---|
| 每请求 `sqlite.Open` + 建表语句 | [internal/sessionlist/sqlite_index.go:39](../internal/sessionlist/sqlite_index.go#L39) `openSessionIndex` 每次 `sql.Open`（:52），并调 `ensureSchema`（:81）：`CREATE TABLE IF NOT EXISTS` ×3（sessions/events/event_state）+ `CREATE INDEX` + `CREATE VIRTUAL TABLE`（fts5）（[internal/sessionlist/sqlite_index.go:93-141](../internal/sessionlist/sqlite_index.go#L93)），请求结束即 `idx.Close()`（[internal/sessionlist/list.go:128](../internal/sessionlist/list.go#L128)）；`SetMaxOpenConns(1)`（:56） |
| 索引版本一变就 DROP 全表再重建 | [internal/sessionlist/sqlite_index.go:86-92](../internal/sessionlist/sqlite_index.go#L86) |
| 全局锁串行全部列表/索引维护 | `indexMu`：[internal/sessionlist/list.go:122](../internal/sessionlist/list.go#L122)、[internal/sessionlist/sqlite_index.go:364](../internal/sessionlist/sqlite_index.go#L364)、[internal/sessionlist/retention.go:30](../internal/sessionlist/retention.go#L30) 等 |
| 全文读持 `fs.mu.RLock` | `FileStoreImpl.Read` 在锁内 `os.ReadFile`（[internal/storage/file.go:57-62](../internal/storage/file.go#L57)）；`ReadFrom` 也在锁内 `io.ReadAll`（[internal/storage/file.go:198-211](../internal/storage/file.go#L198)） |
| 列表 busy 判断全扫 tool-tasks | `BusySessions` → `pendingToolTaskSessions` → `tasks.List`（[internal/runtime/flow/runtime.go:3003](../internal/runtime/flow/runtime.go#L3003)、[internal/runtime/flow/runtime.go:3023](../internal/runtime/flow/runtime.go#L3023)）→ `FileToolTaskStore.listLocked` 逐会话列目录并读 JSON（[internal/agent/task.go:137-168](../internal/agent/task.go#L137)） |

---

## 3. 方案

六项改动，不改 API 契约、不改前端交互。

### ① 索引表持久化 `flow_offset` / `team_offset`，做增量摘要

- **做什么**：`sessions` 表新增 `flow_offset`、`team_offset` 两列（`ALTER TABLE`），记录上次摘要已消费到的字节偏移。`syncSummaries` 发现 size 变了但行存在时，不再 `readSession` 整读，而是从 offset 调用已有的增量读接口 `ReadFrom`（[internal/storage/file.go:25-28](../internal/storage/file.go#L25)、[internal/storage/file.go:198](../internal/storage/file.go#L198)），只解析追加的完整行（沿用 `completeLineBytes` 的语义，[internal/storage/session.go:477](../internal/storage/session.go#L477)），把 title/turns/tokens/state/latest_seq 叠加上去，并把 offset 推进到最后一个换行处。
- **为什么**：2.1 的根因是「失效键只有 size，miss 就整读」；把重算成本从 O(文件大小) 降到 O(追加字节)。`ReadFrom` 已在 storage 层存在并被 Replay 使用（[internal/storage/session.go:439](../internal/storage/session.go#L439)），不需要造新接口。
- **落点**：`internal/sessionlist/sqlite_index.go`（schema、`syncSummaries`、`sessionRow`、`loadSessions`/`upsertSession`）。迁移用 `ALTER TABLE ADD COLUMN ... DEFAULT -1` + 一次性判断，**不要 bump `sessionIndexVersion`**——bump 会走 [internal/sessionlist/sqlite_index.go:86-92](../internal/sessionlist/sqlite_index.go#L86) 的 DROP 全表路径，104 个会话全量重建一次，还把 events 与 FTS 索引一起清空。
- **风险与边界**：文件被截断/重写（size < offset）时回退为整读；归档打包后的 `*.gz` 走原有签名路径不参与 offset 增量（归档不可变）；offset 为 -1 表示尚未建立，首次仍整读一次后写回。

### ② `sessionFacts` 按 sessionID 做 single-flight

- **做什么**：在 `recordCache` 旁加一张按 `sessionID` 合并的 in-flight 表（`go.mod` 未引入 `golang.org/x/sync`，用 `map[string]*call` + 等待 + 结果广播手写），`sessionFacts`（[internal/view/record_cache.go:74](../internal/view/record_cache.go#L74)）在缓存 miss 时只让一个调用方真正执行 `ObserveEvents`，其余等待同一结果。
- **为什么**：2.2 的「多端点并发重复算」在首次打开会话时同时发生；single-flight 把 N 次全量 Replay+建图压成 1 次，且不改缓存淘汰策略与返回值语义。
- **落点**：`internal/view/record_cache.go`（`sessionFacts` 外层包一层 per-session 合并；注意单个调用方的 ctx 取消不应取消共享计算）。
- **风险与边界**：缓存命中仍走原路径（不经过 in-flight 表）；返回的 `*eval.SessionFacts` 已约定只读（见 [internal/view/record_cache.go:13-19](../internal/view/record_cache.go#L13) 的注释），合并共享结果不新增共享写入。

### ③ SSE 脏会话改走索引化读取

- **做什么**：`sessionlist` 增加 `ReadOneIndexed`（或让现有 `ReadOne` 先查 `sessions` 表、size 未变直接返回行，size 变了走 ① 的增量路径），`changedSessionRows`（[internal/view/session_stream.go:134](../internal/view/session_stream.go#L134)）改用它。
- **为什么**：SSE 每收到一条会话变更就整读该会话日志；① 落地后索引行本身就是最新的增量摘要，脏会话读取应复用同一路径，而不是绕开索引再解析一遍（`ReadOne` 当前唯一调用方在 [internal/view/session_stream.go:134](../internal/view/session_stream.go#L134)）。
- **落点**：`internal/sessionlist/list.go`、`internal/view/session_stream.go`。
- **风险与边界**：`ReadOne` 要求「文件不存在返回 ok=false」（[internal/sessionlist/list.go:95-97](../internal/sessionlist/list.go#L95)），索引化实现须保留该行为（不能仅凭索引行存在就返回）；加锁需避免与 `syncSummaries` 的 `indexMu` 死锁。

### ④ 缩短 `file.go` 的 RLock 持有

- **做什么**：`FileStoreImpl.Read` / `ReadFrom` 在锁内做 `os.ReadFile` / `io.ReadAll`（[internal/storage/file.go:57-62](../internal/storage/file.go#L57)、[internal/storage/file.go:198-211](../internal/storage/file.go#L198)），把 `fs.mu` 的 RLock 缩小到只护路径解析（`baseDir` 不可变即可，拷贝到局部变量），实际 I/O 在锁外进行。
- **为什么**：一次 49.7MB 的整读会把所有并发 `Write`/`Append`（需要写锁）挡住，拖慢整个进程的日志追加；缩锁低风险、全局受益。
- **落点**：`internal/storage/file.go`（`Read`、`ReadFrom`，必要时 `Exists`/`Size`）。
- **风险与边界**：`Write` 走原子替换（rename），锁外读可能读到旧文件或新文件，但不会是半写文件——与现有注释一致（[internal/storage/file.go:75-79](../internal/storage/file.go#L73)）。不移除 `fs.mu`，写锁仍用于同一路径写入串行。

### ⑤ SQLite 连接进程内常驻，不再每请求 open + 建表

- **做什么**：把 `openSessionIndex` + `ensureSchema`（[internal/sessionlist/sqlite_index.go:39](../internal/sessionlist/sqlite_index.go#L39)、[internal/sessionlist/sqlite_index.go:81](../internal/sessionlist/sqlite_index.go#L81)）的结果按 store root 缓存为进程级单例，`list`/`SetArchived` 复用同一 `*sql.DB`，不再每请求 `sql.Open` 与 5 条 DDL、请求结束 `Close`。
- **为什么**：2.4 的每请求 open+建表是纯固定开销，且 `SetMaxOpenConns(1)` 下每次重建还丢连接状态。
- **落点**：`internal/sessionlist/sqlite_index.go`（`sessionIndex` 生命周期）、`internal/sessionlist/list.go`（去掉 `defer idx.Close()`）。
- **风险与边界**：测试里用 `:memory:`（无 `Root()`）的场景仍按请求新建并在最后关闭（[internal/sessionlist/sqlite_index.go:40-48](../internal/sessionlist/sqlite_index.go#L40)）；跨进程写入仍靠 SQLite WAL + `busy_timeout`（[internal/sessionlist/sqlite_index.go:57-65](../internal/sessionlist/sqlite_index.go#L57)）。

### ⑥ `syncSummaries` 受控并行 + 缩小 `indexMu` 持有范围

- **做什么**：`list` 的 `indexMu`（[internal/sessionlist/list.go:122](../internal/sessionlist/list.go#L122)）只护索引表读写，不护逐会话的磁盘读；`syncSummaries` 里按会话读取与增量摘要用固定 worker 数（如 GOMAXPROCS 或 4）并行，结果收集后单线程 `upsertSession`。
- **为什么**：2.4 中锁 + 串行让 104 个会话的磁盘 I/O 无法并行；① 把单会话成本降下来之后，并行是剩余线性项的唯一减法。
- **落点**：`internal/sessionlist/list.go:121-130`、`internal/sessionlist/sqlite_index.go:272`。
- **风险与边界**：数据库操作必须在单 goroutine（或串行段）内，避免 `database/sql` 并发写与 SQLITE_BUSY 抖动；并行度上限固定；结果排序保持既有 `UpdatedAt` 降序（[internal/sessionlist/sqlite_index.go:353-355](../internal/sessionlist/sqlite_index.go#L353)）。

---

## 4. 分期与验收

| 期 | 内容 | 依赖 |
|---|---|---|
| **P0** | ② `sessionFacts` single-flight；③ SSE 走索引化 `ReadOneIndexed`；④ `file.go` 缩短 RLock | 无 |
| **P1** | ① offset 增量摘要 + `ALTER TABLE` 迁移；⑤ SQLite 连接常驻；⑥ 受控并行 + 缩小 `indexMu` | ① 依赖 P0 的 ④ 缩锁 |
| **P2** | `/record` 冷启预热（打开会话时后台把 ① 的摘要推进到最新）、流式解码 / 延迟解析 `Payload`（避免把大 `Payload` 直接解成 `map[string]any`） | 依赖 P1 |

**验收指标**（P1 完成后）：

- 104 会话 / 148 MB 会话规模下，`GET /api/sessions` **P95 < 50 ms**；
- 单次列表请求的读取字节数 **< 新增字节 + 64 KB**（即只读追加部分，不整读 history）；
- 摘要结果与「全量重算」（`readSession` 从头读）golden 一致：title / turns / tokens / state / latest_seq 逐字段相等；回归测试覆盖「追加一行后增量摘要 == 全量重算」。

---

## 5. 不建议做的方向

| 方向 | 为什么不建议 |
|---|---|
| 前端加 loading 骨架 / 直接分页 | 不减少服务端工作量，只是把等待变好看；且列表契约（快照 + SSE）已被前端依赖，分页要改协议。 |
| bump `sessionIndexVersion` 重建索引 | 会 DROP sessions/events/event_state/event_search/FTS 全表（[internal/sessionlist/sqlite_index.go:86-92](../internal/sessionlist/sqlite_index.go#L86)），104 会话全量重建一次，把 O(增量) 问题换成 O(全量) 的一次性卡顿。 |
| 放开 SQLite 多连接 / 去掉 `indexMu` | 进程内多个 writer 并发写同一 SQLite 文件，`SetMaxOpenConns(1)`（[internal/sessionlist/sqlite_index.go:56](../internal/sessionlist/sqlite_index.go#L56)）与 `indexMu` 正是为避免这一点；收益不如 offset 增量，风险却是并发写坏索引。 |
| 大文件常驻内存 / mmap | 148 MB 会话常驻会挤占进程内存且要失效管理；`ReadFrom` 已以流式读取提供增量能力，不需要 mmap 复杂度。 |
| 单用 mtime 作失效键 | 同一秒内多次追加 mtime 粒度可能相同，会漏掉变更；已有 size 签名且可补 offset，mtime 只能作为辅助（打包归档路径已把 mtime 折进哈希，[internal/sessionlist/sqlite_index.go:150-180](../internal/sessionlist/sqlite_index.go#L150)）。 |

---

## 6. 待确认项

- **pprof 分解**：当前没有剖面数据，无法把列表耗时拆到「读文件 / 解析 / SQLite / busy 扫描」四段；建议消融实验后再定 P0 顺序。
- **线上规模与磁盘类型**：104 会话 / 362 MB 是单机样本，尚不确定典型工作区规模（几百 vs 几千会话）与部署磁盘（NVMe / 网络盘），影响并行度与 50 ms 目标是否保守。
- **并发客户端数**：浏览器标签数、SSE 连接数、脚本轮询速率未知，影响 single-flight 的收益估算与单连接串行是否可接受。
- **`agent.jsonl` 是否参与 `NewGraph`**：`Replay` 会读三层（[internal/storage/session.go:329](../internal/storage/session.go#L329)），但 `NewGraph` 是否消费 agent 层事件、列表摘要是否也该对 `agent.jsonl` 做 offset 增量，尚未逐事件类型核实；证据见 [internal/eval/correlation.go:101](../internal/eval/correlation.go#L101)。
- **`/topology`、`/recovery` 的 Replay 是否可共享**：两者直接调 `Replay`（[internal/runtime/flow/session_state.go:28](../internal/runtime/flow/session_state.go#L28)、[internal/runtime/flow/runtime.go:715](../internal/runtime/flow/runtime.go#L715)），是否可复用 ② 的 single-flight 待评估。

---

本文基于 2026-12-24 的取证，行号以 `caee8cb` 后 master 为准。
