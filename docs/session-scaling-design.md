# 会话详情拉取慢：长期根治技术方案

状态：S0 已实现；S1 / S2 待评审
日期：2026-12-25
基线 commit：a4f413b（`feat/session-scaling-design`）
版本：v2 —— 本版补入内存与并发约束（2026-12-25 评估）
范围：storage（jsonl 落盘与读取）、sessionlist（SQLite 索引）、runtime/flow（状态推导）、eval（派生视图）、view（会话页 API）；不含 IM 通道。

---

## 0. 结论先行

1. 会话详情拉取慢的根因是**存储形态**，不是缓存没加。会话体积随轮次呈 **O(T²)** 增长（每条 `team_turn.ended` / `waiting_approval` 事件内联整份 `checkpoint.messages`），读路径又按 **O(总字节)** 整份重解这份快照，所以响应时间与输出大小无关（53KB 响应仍是 0.59s）。
2. 容量拐点很近：实测单会话 96.4MB，按拟合 `总字节 ≈ 0.0323 × n²`，**约 178 次快照（≈1GB）、252 次（≈2GB）、563 次（≈10GB）**，从现状只差 3 倍路程。
3. 路线图分三阶段，按阈值推进，每阶段不推倒重来：
   - **S0 止血**（容量目标 ~200MB/会话）：去掉请求期冗余重算，加常驻内存淘汰；
   - **S1 结构化**（~2GB/会话）：大 payload 外置去重 + 分段日志 + byte offset 索引 + 派生索引落盘；
   - **S2 架构**（~10GB/会话）：写读分离、每会话分库、跨进程写一致性、大 payload 按需取。
4. **已拍板：不做历史会话迁移**。新格式从新会话起生效，旧格式保持只读兼容；不写懒迁移、不做后台迁移、不留双读兼容期、不做迁移工具。代价是旧会话不会变快，见 §4.4。
5. 待评审勾选项见 §7（落盘格式是否改 Q-1、前端是否接受新契约 Q-4 仍待决；容量口径 Q-3 已按「单会话」建议值写入，待评审确认）。

> 行号口径：本文 `file:line` 以代码基线 commit `5e191ce` 为准并已逐处抽查（文档基线段 `a4f413b` 仅含文档改动）；与分析稿不一致处以仓库实际为准（分析稿的 `internal/storage/file.go:48` 实际为 `:57`，本文已改正）。S0 落地后部分行号已偏移，定位以函数名为准。

### S0 落地现状（与 §4.1 的差异）

- Status 没有按每会话 `lastSeq` 缓存：新增 `Runtime.SessionStatus`，busy 时与 `Status` 同路，非 busy 仍走同一套恢复折叠，结果与 `Status` 逐字段一致；其中需要解码 `team_result` 的等待项按会话 `lastSeq` 缓存（`pendingTeamResumeSummaries`），事件未新增时不重复解码。
- `loadSession` 改为从事件尾部反向扫描，只解最后一条 `session` 负载；更早条目损坏不再报错，最后一条损坏仍报错。
- `decodeValue` 增加 `json.RawMessage` 直解与同类型拷贝；重放事件对 `team_result` / `call_result` 保留原始字节，读侧不再重编码整棵解码树。
- `storage.replays` 与 view 的 `recordCache` 共用 256MB 预算（LRU 淘汰，`recordCache` 另有条数上限），`recordCache` 条目不再持有事件切片。
- 单条记录大于预算上限时拒绝并通知 owner 丢弃，不驱逐其他条目。
- 新增 `--pprof` 开关（默认关，仅 loopback 独立监听）。

---

## 1. 问题与实测现状

样本会话 `fs_sample_96mb`（分析阶段的一次性实测样本，本文直接引用其数字）。

### 1.1 体积构成

| 项 | 实测值 | 依据 |
|---|---|---|
| 会话总字节 | 96.4MB | 会话目录 |
| flow.jsonl | 46,006,431B / 537 行 | 同上 |
| team.jsonl | 45,550,508B / 258 行 | 同上 |
| agent.jsonl | 4,807,951B / 2104 行 | 同上 |
| flow 中的 `session.team_turn.ended` | 55 条 / 45.6MB，占 flow 99.1% | `pkg/types/event.go:60` |
| team 中的 `session.agent_turn.waiting_approval` | 28 条 / 44.5MB，占 team 97.7% | `pkg/types/event.go:148` |
| checkpoint 快照 | 56 次，单份 `messages` 1.30MB → 2.41MB，消息数 431 → 820 | 抽样统计 |
| 快照合计 vs 日志合计 | ~101MB > 91.5MB（快照字节超过日志本身） | 同上 |

**56 次快照去重后只有 1 份对话**——同一段对话随轮次变长，被反复整份写入每条事件。

### 1.2 读路径耗时

| 路径 | 实测 | 依据 |
|---|---|---|
| `RecoveryStatus`（每次请求） | 0.59s（45MB 快照，约 76MB/s） | `internal/runtime/flow/session_entry.go:378` |
| `Replay` 冷解析 | 3.99s | `internal/storage/session.go:329`、`decodeEventLines` `:523` |
| 会话页响应 53KB（`limit_turns=1`） | 仍 0.59s —— 耗时与输出大小无关 | `internal/view/web_record.go:116` |
| 会话列表刷新 | 0.14s（文件一变就重读整份 46MB+45MB） | `internal/sessionlist/list.go:142` |
| 进程常驻（122 会话） | RSS 1,574,708kB / HWM 1.86GB | 运行观测 |
| 全局索引库 | sessions.db 597,827,584B，events 139,865 行，text 列 234,369,441B | `internal/sessionlist/sqlite_index.go:114`–`:165` |

结论：瓶颈在「每次请求重解整份快照」，不在输出体积，也不在 JSON 序列化速度；单纯把页切小换不到服务端成本。


---

## 2. 根因分析

| # | 根因 | 机制 | 依据 |
|---|---|---|---|
| R1 | **事件内联全量状态（O(T²) 源头）** | `CallResult.Checkpoint` 与 `AgentCheckpoint.Messages` 是整个对话，却被塞进每条 `team_turn.ended` / `waiting_approval`；checkpoint 本已有独立落盘目录 | `pkg/types/execution.go:238`、`pkg/types/agent_runtime.go:155`、`internal/agent/checkpoint.go:135` |
| R2 | **jsonl 不可随机访问** | `Read` 是 `os.ReadFile` 全量；`ReadFrom` 也是 `io.ReadAll` 到文件尾；没有 seq → offset 索引 | `internal/storage/file.go:57`（`os.ReadFile` 在 `:62`）、`:198` |
| R3 | **请求期重算 + 派生结果不落盘** | `RecoveryStatus` 每请求走 `loadSession` → `Replay` → `pendingTeamResumes` → `pendingTeamResumeFromEvent` → `decodeValue`（先 `json.Marshal` 再 `Unmarshal` 整棵 2MB 消息树）；`eval` 建图每请求从 0 折叠；`recordCache` 只在进程内、`maxKeep=8`、且抱着全量 Events | `session_entry.go:378`、`:406`、`runtime_recovery.go:351` / `:468` / `:479`、`turn_state.go:557`、`runtime.go:441`、`record_cache.go:12` / `:36` |
| R4 | **单库 SQLite 写锁与 FTS 重建互踩** | sessions / events / FTS5 / event_state 同在一个 597MB 库；FTS 重建占写锁，读侧 `busy_timeout` 只有 300ms | `internal/sessionlist/sqlite_index.go:114`–`:165`、`:38`、`:71` |
| R5 | **分页只切输出不切输入** | `buildTurnPageView` 先把全部事件装进 `SessionFacts.Events`；`estimateEventBytes` 还要对候选 turn 逐条 `json.Marshal` | `internal/view/record_page.go:137`、`:312`、`:341` |
| R6 | **常驻内存无淘汰** | 常驻两处共用同一份上限：`storage.replays`（每会话一份 state，只增不删，map 展开 4~8×）与 `recordCache`（上限 8 但每份含全量 Events —— `internal/eval/source.go:121` 把 events 切片塞进 `SessionFacts.Events`，缓存条目会钉住已被淘汰的切片）。S0 起两处共用一个 **256MB（解码后字节）** 常驻预算并按 **LRU** 淘汰，`recordCache` 条目不再持有 Events | `internal/storage/session.go:105`、`:347`–`:352`、`internal/view/record_cache.go:24`–`:47`、`internal/eval/source.go:121` |

补充：`internal/agent/task.go:138` 的 `listLocked` 遍历所有会话目录读 tool-tasks（实测 6ms，非当前瓶颈，但被 list / Status 每请求触发）；`internal/view/web_record.go:194` 让 `/record` 每次顺带调 `runtime.Status`，把 R3 的成本带进了对话页。

---

## 3. 容量推演（1G / 2G / 10G）与容量目标

拟合式（基于 96.4MB 样本的 56 次快照）：`总字节 ≈ 0.0323 × n²`，n 为快照数。

| 路径 | 复杂度 | 96MB 实测 | 10G 推演 |
|---|---|---|---|
| `RecoveryStatus` 每请求（decode team_result） | O(总字节) | 0.59s | **~61s/请求**，分配峰值单事件 2MB×N |
| `Replay` 冷解析（逐行 decode → `map[string]any`） | O(总字节) | 3.99s | **~415s**，内存 10GB×4~8 = 40~80GB |
| `state.events` 常驻不淘汰 | O(总字节) | 单会话 ~500MB | **40~80GB → 最先 OOM** |
| `sessionlist.readSession`（文件一变就整文件读） | O(总字节) | 0.14s | **~15s/次列表刷新**，长 turn 期间每轮都踩 |
| `syncEvents → readLayerForIndex`（整文件 `fs.Read`）+ `eventText`（逐事件反序列化） | O(总字节) | 建库秒~分钟级 | events 表 text 上 GB，FTS 重建小时级 |
| `eval.NewGraph` + `deriveFlowTurns` | O(事件数) | 含在 3.99s 内 | 事件数 ~30 万 → 建图秒级 + 节点内存 |
| `task.go:138 listLocked` | O(会话数×任务数) | 6ms | 不变但每请求触发 |

**最先崩的顺序**：① 常驻内存 `replays` / `recordCache`（无淘汰、全量 map）→ OOM；② 每请求 `decodeValue` 的重编码（CPU + 瞬时分配）；③ `readLayerForIndex` 整文件读（10G 单次 `[]byte` 直接 OOM）。

### 3.1 容量目标与阶段对应

| 阶段 | 单会话目标容量（口径已按 Q-3 建议值定为单会话） | 触发时点 | 对应冲突点 |
|---|---|---|---|
| S0 | ~200MB | 现在 | ① 内存 ② 每请求重算 |
| S1 | ~2GB | 单会话 > 500MB 或快照 > 100 | O(T²) 体积、全量重解 |
| S2 | ~10GB | 单会话 > 2GB 或 sessions.db > 1GB | 单库锁、跨进程、单文件读 |

---


## 4. 长期方案分阶段（S0 / S1 / S2）

### 4.1 S0 止血（1~2 周，目标容量 ~200MB/会话）

**改法**

- `/record` 不再调 `runtime.Status`（`internal/view/web_record.go:194`）；Status 按会话 `lastSeq` 缓存，未新增事件时不重取。
- `loadSession`（`internal/runtime/flow/runtime.go:441`）改为从事件尾部反向扫描取最后一条 `session.*`，不折叠全量。
- `decodeValue`（`turn_state.go:557`）去掉 `Marshal → Unmarshal` 双编解码：事件解码时保留 `team_result` 的原始字节，直接反序列化到目标结构。
- **常驻内存预算：`storage.replays`（`internal/storage/session.go:105`、`:347`–`:352`）与 `recordCache`（`internal/view/record_cache.go:24`–`:47`）共用同一个 256MB（解码后字节）上限**，超出按 **LRU** 淘汰最近最少访问的会话。
- `recordCache` 条目**不持有 Events**：`internal/eval/source.go:121` 把 events 切片塞进 `SessionFacts.Events`，会让缓存条目钉住已被淘汰的切片；改为共享同一引用计数的视图或只保留轻量派生视图（turns / 图 / 计数），Events 只回落到 `replays` 取。

**改动面**：`internal/view`、`internal/runtime/flow`、`internal/storage`。**无迁移**，不改落盘格式，风险低。

**判据与验收**

- 验收：`/record` 热请求 P95 ≤ 200ms；`status` P95 ≤ 200ms；**122 会话、5 个大会话各 10 次 `/record` 之后进程 RSS ≤ 800MB**（采集点：`/debug/pprof/heap` + `runtime.MemStats` 采样）；RSS 不再线性随会话数增长。
- 不变量：全部现有 `internal/view` 测试通过；旧格式会话读结果与改造前一致。

### 4.2 S1 结构化（3~6 周，目标容量 ~2GB/会话）

**改法**

1. **大 payload 外置去重**：`checkpoint.messages` / `tool_call` 结果写 `blobs/<sha256前2>/<sha256>.gz`，事件内只留 `{"messages_blob":"sha256:…","count":820,"bytes":2412649}`；checkpoint 本体落 `checkpoints/`，事件只留 `checkpoint_id`。56 份快照 → 1 份 blob，样本会话 96MB 预计降到 <10MB。
   **解码约束**：blob 读取强制**流式解码**（`gzip.NewReader` → `json.Decoder` 直读目标结构，禁止 `io.ReadAll` 整份读出，见 `internal/storage/pack.go:81`）；**单 blob 解压后 ≤ 64MB**，超限只返回元数据（count / bytes / hash）不返回正文；**单请求解压峰值 ≤ 32MB**。
2. **分段日志 + byte offset 索引**：写满 N 事件或 ~8MB 切出 immutable `segments/seg-<n>.jsonl`；`manifest.json` 记 `{file, first_seq, last_seq, size, sha256}` 与每 K 事件一个 byte offset；读侧 `seq → (seg, offset)` 后用新增 `ReadRange(path, off, len)` 只读命中段（取代 `Read` / `ReadFrom` 的整文件读）。
3. **派生索引落盘**：`turn_index(session_id, turn_id, root, first_seq, last_seq, awaiting, stop_reason, usage, input_preview, event_count)` 与 `session_state(last_seq, status, interrupted, recovery_history, tokens, turns)`；写侧在 Append 尾部 O(1) 更新（可攒批），读侧 O(1)。`eval` 建图改为增量 checkpoint（可序列化的 graph/facts state + lastSeq）。
4. **列表与证据路径切到分段/ReadRange**：三处整文件读在同一阶段（S1）完成切换——`internal/sessionlist/list.go:142` 与 `:259`（summary 改走 manifest + 索引，不读整份 jsonl）、`internal/sessionlist/sqlite_index.go:440`（`readLayerForIndex` 不再 `fs.Read` 整文件）、`internal/storage/evidence.go:113`–`:145`（`listAll` 改为按段分页读）。

**改动面**：`internal/storage`（新写入路径 + 兼容读）、`internal/sessionlist`（新表）、`internal/view`。
**新格式从新会话起生效**；旧格式读路径保留（只读兼容），不迁移、不改写旧文件——见 §4.4。

**判据与验收**

- 验收：2GB 会话（构造用例）首屏 ≤ 1s；进程 RSS 不随会话总体积增长；56 次快照样本去重后单会话 < 10MB。
- 不变量：旧格式会话仍能完整读出 turns / 树 / 事件；新旧格式混合目录下 list / Search 结果一致。

### 4.3 S2 架构（持续，目标容量 ~10GB/会话）

**改法**

- **写读分离**：日志是唯一真相（分段 + blob store + 可选段内压缩），一切面向页面的数据（turn 索引、KPI、Status）都是可删可重建的**派生读模型**，按 generation / lastSeq 幂等重建（复用 `sessionFileSignature` 思路 `sqlite_index.go:172`），重建可按段并行。
- **每会话分库**：`.agents/data/sessions/<sid>/index.db`（每会话一个 SQLite，≤ 几十 MB）；全局只留很小的 `workspace.db`（sessions 行 + FTS 分片），解决 597MB 单库写锁与 list 互踩（R4）。
- **跨进程写一致性**：当前 `sessionLock` 只是进程内 `sync.Map`（`internal/storage/session.go:110`–`:120`）；改为每会话文件锁 / lease + 原子 rename（`internal/storage/file.go:72` 起已有 temp+rename 范式）。
- **大 payload 按需取**：`?with_blob=1` 才解 blob；默认页绝不携带 checkpoint。
- **内存与并发闸门**：每连接 `PRAGMA cache_size=-2000`；同时打开 **≤ 16** 个会话 db（超出按 LRU 关闭）；进程设 **`GOMEMLIMIT=1.5GB`**；同会话读取走 **singleflight**（合并并发同会话重建）；全局并发导出上限 **4**。

**改动面**：`internal/storage` + 索引层新增，API 向后兼容。

**判据与验收**

- 验收：10GB 会话（构造用例）`/turns` 首屏 ≤ 1s；崩溃恢复只依赖命中区间段而非全量重放；多进程并发写同一会话不丢事件。

### 4.4 旧会话处置（不迁移）

已拍板**不做任何形式的历史会话迁移**：不写懒迁移、不做一次性后台迁移、不留双读兼容期、不做迁移工具。处置如下：

- 新格式**从新会话起生效**；已存在的旧格式 jsonl / 快照**原样保留、只读兼容**，按旧路径解码。
- 代价：**已存在的超大旧会话在 S0 后仍受 O(T²) 影响，不会变快，也无法回缩**。它们只能靠「新建会话」或「归档」（`SetArchived`，`sqlite_index.go:409`）绕开：归档后不进默认列表，点进去仍按旧格式读取、首屏仍慢。
- 边界：旧格式解码路径保留 **2 个发布版本**后评估移除；移除前需确认归档会话与导出/回溯能力仍可用，移除动作另开任务评审，不在本方案范围内。
- 由此简化的成本：不需要双读期、不需要迁移进度/回滚状态机、不需要迁移期间的写拦截；旧格式读路径只需保持只读可用。

---


## 5. API 契约建议

### 5.1 新增 / 调整的接口

| 接口 | 语义 |
|---|---|
| `GET /api/sessions/{id}/turns?before_seq=&limit=&fields=summary\|full` | **游标分页，从 turn 索引出页，不加载事件**。行含 `{turn_id, first_seq, last_seq, input_preview, awaiting, stop_reason, usage}`；`fields=summary` 默认，`full` 才带正文 |
| `GET /api/sessions/{id}/turns/{turn_id}/events?after_seq=&limit=` | 已有（`web_record.go:264`）；内部改为按 `seq` seek 单段 + `ReadRange`，不整读文件 |
| `GET /api/sessions/{id}/events?from_seq=&to_seq=` | 支持 `application/x-ndjson` 流式，大 turn 不一次性拼成一棵 JSON 树；逐事件 `Encode` + `Flush`、**不累积切片**、受 `max_bytes` 上限约束、禁止先 `json.Marshal` 整 payload（对应 `internal/view/web_record.go:769`） |
| `fields=` 投影白名单 | 默认投影去掉 payload；`projectEvent`（`web_record.go:755`）不再对每个事件 `json.Marshal(event.Payload)` 再截断（`:769`） |
| `with_blob=1` / `blob=sha256:…` | 显式取大对象，默认页不带 checkpoint / blob |

### 5.2 现有参数的定位

- **保留（有效、正交）**：`limit_turns`、`before`（已是 seq 游标）、`max_events`、`max_bytes`（`record_page.go:34`–`:66`）——它们是对**输出**的限流，改造后依然有效；`with_tree` 分离到 `/nodes`（`web_record.go:207`）已是对的方向。
- **治标、不足以解决问题**：靠把 page 变小换不到服务端成本（实测 53KB 响应仍 0.59s）。
- **建议淘汰**：`?limit=500` 平铺分页（`web_record.go:385` 的默认 500）统一到 `before_seq` / `after_seq` 游标；保留旧参数一个兼容窗口，前端切完再移除。

---

## 6. 已拍板的决策

| # | 决策 | 状态 | 影响 |
|---|---|---|---|
| D-1 | **不做历史会话迁移**（无懒迁移、无后台迁移、无双读兼容期、无迁移工具） | 已决 | 旧会话不变快、不可回缩；简化迁移成本；见 §4.4 |
| D-2 | 是否改事件落盘格式（blob 外置 + 分段落盘 + checkpoint 只留 id） | **待决**（Q-1） | S1 的唯一根治动作，需评审拍板 |

**撤销的选项（不再讨论）**：历史会话懒迁移（打开时迁移）、一次性后台迁移、双读兼容期、迁移工具。

**被这个决策放弃的**：旧会话的读性能不会随 S0/S1/S2 改善；能拿到改善的只有新建会话。

---

## 7. 待决项

### Q-1 是否接受改事件落盘格式？

- **问题**：是否改落盘格式（blob 外置 + 分段落盘 + checkpoint 只留 id）？
- **选项 A（建议）**：改，新会话起生效，旧格式只读兼容（§4.4）。收益最大，直接砍 90%+ 字节；代价是动写入路径与读侧兼容层。
- **选项 B**：不改落盘格式，只在读路径加索引与缓存。O(T²) 体积仍会到 10G，S1/S2 收益有限。
- **影响面**：`internal/storage` 写入路径、`internal/sessionlist`、`internal/view`。

### Q-2 历史会话迁移方式

- **已决 = 不迁移**（见 §6 D-1、§4.4）。此条关闭。

### Q-3 1G / 2G / 10G 的容量口径？

- **问题**：容量目标是**单会话**还是**多会话合计**？
- **选项 A（建议）**：单会话口径（S0 200MB / S1 2GB / S2 10GB），多会话合计靠 RSS 上限与 LRU 兜。
- **选项 B**：合计口径，则需要更激进的 blob 外置与按需加载。
- **影响面**：决定 S2 是否必须上 blob store + 每会话 `index.db`（若单会话 10G 是真实需求，则应上）。
- **状态**：**已按建议值（单会话口径）写入 §3 / §4 / §8，待评审确认**。

### Q-4 前端是否对接新 `/turns` 游标契约？

- **问题**：前端是否接受 cursor 化（`before_seq` / `after_seq`）+ 默认去 payload 投影 + `fields=` 白名单？
- **选项 A（建议）**：接受，按 §5.1 迁移；旧参数保留兼容窗口。
- **选项 B**：暂不对接，新契约只对内；前端继续用 `limit_turns` 分页（收益局限在服务端 seek）。
- **影响面**：`internal/view` + 前端会话页。

---

## 8. 落地顺序与判据指标

指标到哪就上哪一阶段，不提前做。

| 阶段 | 触发阈值（任一命中即开工） | 顺序 | 验收指标 | RSS 目标 |
|---|---|---|---|---|
| **S0** | `status` P95 > 200ms；单会话 jsonl > 200MB；进程 RSS > 2GB（现 1.57GB） | 立即做 | `/record` 热 P95 ≤ 200ms；`status` P95 ≤ 200ms | **≤800MB @122 会话** |
| **S1** | 单会话 > 500MB；或快照数 > 100（现最大 56）；或进程冷启 > 10s | 先 blob 外置（收益最大）→ 分段 + manifest → 派生索引 | 2GB 会话首屏 ≤ 1s | **单会话 2GB 内存增量 ≤200MB** |
| **S2** | 单会话 > 2GB；sessions.db > 1GB（现 597MB）；需要多进程/多端并发写；或 FTS 重建 > 10min | 写读分离 → 每会话分库 → 跨进程锁 → 按需 blob | 10GB 会话 `/turns` 首屏 ≤ 1s；崩溃恢复只依赖区间段 | **10GB 会话 RSS ≤1.5GB** |

内存验收点统一用 pprof：`/debug/pprof/heap` 看 `heap_inuse`（稳态常驻），`runtime.MemStats` 的 `TotalAlloc` 差值看单次请求的 `alloc_space`。

---

## 9. 依据索引（file:line）

- 事件类型：`pkg/types/event.go:60`、`:148`；checkpoint 类型：`pkg/types/execution.go:238`、`pkg/types/agent_runtime.go:155`、`internal/agent/checkpoint.go:135`
- 存储读取：`internal/storage/file.go:57`（`os.ReadFile` :62）、`:198`、`internal/storage/session.go:329`、`:347`–`:352`、`:523`
- 状态推导：`internal/runtime/flow/session_entry.go:378`、`:406`、`:692`、`runtime_recovery.go:351`、`:392`、`:468`、`:479`、`turn_state.go:557`、`runtime.go:441`
- 索引：`internal/sessionlist/sqlite_index.go:38`、`:71`、`:114`–`:165`、`:172`、`:409`、`:440`、`:469`、`list.go:142`、`:259`
- 会话页：`internal/view/web_record.go:116`、`:194`、`:207`、`:264`、`:385`、`:755`、`:769`、`record_page.go:137`、`:312`、`:341`、`record_cache.go:12`、`:24`–`:47`、`internal/agent/task.go:138`
- 内存/常驻与流式解码：`internal/storage/session.go:105`、`internal/eval/source.go:121`、`internal/storage/pack.go:81`、`internal/storage/evidence.go:113`–`:145`

