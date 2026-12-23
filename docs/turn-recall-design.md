# 会话轮次撤回（Turn Recall）技术方案

状态：草案，待评审
范围：引擎 + Web 会话页；不含 IM 通道
关联 Issue：#162

---

## 1. 背景与目标

Issue #162 问的是"能不能撤回一条消息"。IM 侧的平台撤回能力（飞书有、企业微信没有）与本文无关：**本方案只做 Web 侧**，IM 通道一律不动，已经投递出去的消息不撤回、不重发。

用户要求的形态（已确认）：

- 撤回按钮在用户消息气泡右下角；
- 撤回需要二次确认；
- 撤回后该条文字直接回填输入框，可改完再发；
- 那一轮不再出现在会话流里。

### 1.1 目标

1. 撤回最近一轮用户对话后，该轮从会话记录视图消失；
2. 撤回后该轮不再进入模型的对话历史——即"不污染上下文"；
3. 该轮派生的 Team / Agent 执行轮一并撤回，记录树上不留孤儿；
4. 该轮还在路上的输入（排队消息、已排期的唤醒）不会在撤回后又被消费。

### 1.2 非目标

- 不回滚文件改动、命令副作用、State、共享记录、外部消息投递；
- 不实现"撤回中间某一轮并重算后续"（等价于分支回退，另立项）；
- 不实现文件级回退（需要新建写前快照层，另立项）；
- 不做 IM 侧撤回；
- 不支持一次撤回多轮。

---

## 2. 现状：为什么撤回不是"删一行"

### 2.1 事件日志是唯一事实源，且只追加

`internal/storage/session.go` 把会话写成三个 per-layer 的 JSONL（`flow.jsonl` / `team.jsonl` / `agent.jsonl`），seq 由一个全局计数器分配，只追加。归档功能（`internal/view/web.go:101`）就是"在旁边放标记文件、不改历史"的先例：能表达状态，但表达不了"某段历史不再算数"。

### 2.2 对话历史跨轮累积，且能从日志重建

这是"污染上下文"的准确链路：

1. 每个 Agent 有一份 transcript（`.agents/data/sessions/<fs_id>/transcripts/<id>.json`，`internal/agent/transcript.go:89`），key 是 `TeamSession + Call`，因此**跨 FlowTurn 持续**；
2. 下一轮通过 `continueTranscript`（`internal/agent/transcript.go:143`）把这份 transcript 当作模型历史继续追加；
3. 缓存缺失或版本不符时，`rebuildTranscript`（`internal/agent/transcript.go:364`）从事件日志 `ReplayConversation`（`internal/agent/convlog.go:45`）重放整段对话。

由此得出两个硬约束：

- 只在页面上隐藏 = 没撤。下一轮重建会把那段带回来。
- 只删缓存 = 也不够。重建路径必须能跳过被撤回的轮。

### 2.3 一轮是一棵树，不是一个 turn

一次用户输入会派生多个 FlowTurn（派发下游 Team、工具结果后的续跑），父子关系由 `FlowTurnFact.CausedBy` 表达（`internal/eval/observation.go:43`）。撤父轮不做级联，树上就留下孤儿节点。

这个级联关系是**推导**出来的，不是显式记录：先看"某个 Team turn 的流首次出现在哪个 FlowTurn"，再对没有显式 cause 的轮回退到"最近一个用户轮"（`internal/eval/observation.go:307`）。对撤回来说推导偏保守（多收）是安全方向——最坏是把某个后续轮一起撤掉，而不是留下孤儿。

#### 2.3.1 三类会在 turn 结束后继续跑的东西

`Cancel` 的实现（`internal/runtime/flow/runtime.go:795`）把这一点写得很清楚，撤回同样要面对：

1. **当前 turn**：`cancelRunningTurn`；
2. **派发出去的 Team**："A dispatched Team outlives the turn that started it and runs on a context of its own"，`cancelSessionWork` 才停得住；
3. **durable Tool 任务**：Agent 层排队/运行中的任务，自己持有上下文，`cancelSessionTasks` 按 id 停。

因此"这一轮是否真的结束了"不能只看 FlowTurn 的 `FinishedAt`——一个用户轮可以先把活派出去、自己结束（`intermediate`），Team 和工具任务随后才跑完并通过 mailbox 唤醒新轮。撤回校验必须遍历派生 TeamSession / AgentSession / ToolTask 的状态（§5.1）。

### 2.4 撤不回的东西分两类，只有一类真的影响上下文

| 对象 | 现状 | 会不会进下一轮的 prompt | 处理 |
|---|---|---|---|
| 工作区文件 | `WorkspaceOperation` 只有元数据（`pkg/types/workspace.go:7`），无备份 | 不会（除非后续轮自己再读） | 不回滚，确认框点名改过的文件 |
| `state.md` | 覆盖写（`internal/state/store.go`） | 会（state 作为上下文注入） | 不回滚，确认框告示 |
| 共享记录 SharedRecord | 已发布给后继 Team | **会**（见 2.4.1） | 读取侧按 producer 过滤 |
| durable Tool 任务 | `ToolTask` 独立于 turn 运行（见 2.4.2） | **会**（任务账本注入） | 取消未完成的，标记已完成的 |
| agent checkpoint | 中断 / 等审批时落盘 | **会**（resume 时复活整段消息） | 按 call_turn_id 删除 |
| IM 投递 | 已发出 | 不会 | 不撤回 |
| 压缩摘要 | 见 2.5 | 会 | 已被覆盖的轮直接拒绝撤回 |

前两类（文件、state）是用户已明确接受不回滚的；后三类不同——它们不是"产物"，而是**下一轮会重新进上下文的残留**，不处理就等于没撤干净。

这些边界**不在 UI 上呈现**（§8.2）：确认框只交代"文字回到输入框"，残留信息留在记录与 `Workspace` 视图里供查证。

#### 2.4.1 共享记录会重新进 prompt

每轮开始时 `loadHistoricalFlowRecords`（`internal/runtime/flow/runtime.go:1111`）会把该会话的全部 flow 记录读出来交给 Team/Agent 组上下文。撤回一轮后，那一轮发布的记录仍在存储里，下一轮照样读得到——用户看不见，模型看得见。

好消息是 `SharedRecord.Producer` 带 `FlowTurnID` / `TeamTurnID` / `CallTurnID`（`pkg/types/record.go:31`），因此和 transcript 一样可以在**读取侧按被撤轮过滤**，不需要删数据。

#### 2.4.2 durable Tool 任务与任务账本

`TaskLedger`（`internal/runtime/flow/task_ledger.go`）每轮把"我派了什么、还欠什么"渲染进 prompt，它读的是 durable task store，不是事件流。撤回后：

- 仍在排队/运行的任务会继续跑，并在完成时唤醒会话 → 必须取消；
- 已完成但未被 `Acknowledged` 的任务会继续出现在账本里 → 必须标记。

`ToolTask` 带 `CallTurnID` / `TeamTurnID` / `AgentTurnID`（`pkg/types/agent_runtime.go:169`），可以精确按被撤轮匹配；现有 `cancelSessionTasks`（`internal/runtime/flow/runtime.go:828`）是"整个会话"粒度，撤回需要更细的一版。

### 2.5 压缩：两种位置，两种后果

压缩不是"把旧消息删掉"，而是"丢掉最旧的 N 个消息组，再插入一条 summary"（`applyCompaction`，`internal/agent/convlog.go:90`）。`dropped_count` 记的是**消息组数**，不是消息 id——重建时靠同一套确定性算法还原。这是本节所有结论的前提，也是判定能不能撤的依据。

压缩相对被撤回轮 A 只有两个位置：

**位置一：压缩发生在 A 之后**（A 之后又跑了别的轮，或 A 的派生执行轮里触发了压缩）

压缩丢掉的正是 A 的消息 → 摘要里必然含 A 的语义。撤 A 只能删掉消息本身，摘要删不掉，模型仍能看到概要。

**位置二：压缩发生在 A 轮内部**

- 若它丢的是 A 之前的旧历史，A 的消息落在保留区 → 撤 A 是干净的；
- 若 A 很长、轮内发生了多次压缩，后一次会把 A 自己的前置消息也丢进摘要 → 与位置一同样残留。

由此得出两条实现约束（v1 草案漏了这两条，本版补上）。

**约束一：压缩事件不能被过滤。**

`ReplayConversation` 正是遇到压缩事件才把消息集替换成"summary + 保留区"。如果按"跳过被撤轮的全部事件"把它一起跳掉，那些本该被丢弃的旧消息会重新出现在重建结果里——上下文不但没变小，反而比撤回前更大，可能直接撞模型窗口。因此**过滤只针对消息类事件**（`agent_turn.started` / `agent.model_response` / `tool_call.completed|failed`），压缩事件一律保留。

**约束二：判定"该轮是否已进摘要"要算，不能猜。**

草案里"目标轮最后消息 seq 早于最近一次压缩"只在位置一成立，位置二（轮内压缩）会被误判成安全。正确做法是撤回前做一次**对照重放**，用的是同一套确定性算法：

1. 完整重放，得到当前 `Messages`，以及每个压缩边界丢掉的组（按 `applyCompaction` 的同一套分组）；
2. 按被撤轮的消息在每个边界里的落点判三种情况：

| 落点 | 含义 | 结论 |
|---|---|---|
| 被该边界丢弃 | 摘要含该轮内容 | 拒绝 |
| 跨边界（一部分被丢、一部分留在保留区） | 摘要含该轮一部分 | 拒绝 |
| 全部落在边界之后的保留区 | 边界只是套在更早的组上 | 允许 |

第三种之所以安全：撤回只让保留区变短，边界丢的仍是同一批更早的组。反过来，如果被撤消息**在**丢弃集合里，过滤后重放会让同一个 `dropped_count` 继续往后吞掉本应保留的更早消息——那不只是摘要残留，而是重建结果与记录不一致。

这个过程不调模型、可单测，所以 P0 可以据此**直接拒绝撤回**，而不是"允许撤回但提示残留"：允许的那种，用户以为撤干净了，模型其实还记得概要，而且重建出的上下文已经偏了。

### 2.6 参考实现的取舍

同类 CLI 工具的回退（rewind）走的是两条腿：**对话侧"截断 + 墓碑"**（恢复时只保留到指定消息；编辑重发写墓碑并移动分支，原始记录不删）、**文件侧写前快照**。前者与本方案的"墓碑事件 + 读取侧过滤"同构；后者依赖 heron 目前没有的快照层，因此被划出 P0（§12 P2′）。

---

## 3. 语义定义

"撤回"在本方案里只有一种含义：

> **把指定的一轮从"对话记忆"和"记录视图"中移除，并作废它还没被消费的输入。**
> 不撤销它已经发生的副作用。

一次撤回的作用域（按此顺序计算）：

1. 目标用户轮本身；
2. 沿 `CausedBy` 链可达的全部执行轮（派发、续跑）；
3. 属于上述轮次、尚未被消费的 mailbox 消息；
4. 属于上述轮次、尚未触发的唤醒（wakeup）；
5. 上述轮次涉及的 Agent transcript 缓存；
6. 上述轮次涉及的 agent checkpoint；
7. 上述轮次发布、尚未被消费的 SharedRecord（读取侧过滤，不删数据）；
8. 上述轮次创建、尚未结束或尚未确认的 durable Tool 任务（取消或标记）。

第 7、8 项是"会重新进 prompt 的残留"，比文件和 state 更需要处理：用户看不见它们，模型看得见（§2.4）。

---

## 4. 数据模型

### 4.1 新增事件

写一条 **flow 层**事件，不加文件、不加旁车文件：

```jsonc
// flow.jsonl
{
  "type": "session.turn.recalled",
  "flow_session_id": "fs_xxx",
  "flow_turn_id": "<root turn id>",   // 事件头也指向根轮，便于按轮检索
  "created_at": "...",
  "payload": {
    "recall_id": "rc_01J...",         // 幂等键
    "root_turn_id": "ft_xxx",
    "flow_turn_ids": ["ft_xxx", "ft_yyy"],   // 级联后的全集，含根
    "call_turn_ids": ["tt_xxx:work"],        // 失效 transcript / checkpoint / 记录过滤用
    "task_ids": ["tk_xxx"],                  // 被取消或标记的 durable 任务
    "mailbox_ids": ["mb_xxx"],
    "wakeup_ids": ["wk_xxx"],
    "recalled_at": "...",
    "recalled_by": "web",             // web | tui | api
    "reason": ""                      // 可选，预留
  }
}
```

设计要点：

- **单条事件 = 一次原子操作**。一次 `Append` 落盘，seq 单调递增，订阅者按普通事件收到，天然具备广播能力。
- **承认撤回发生过**。记录里留痕，审计与"原始视图"都要用；不采用"物理删行"，避免并发追加、seq 空洞、以及和 append-only 语义冲突。
- **级联结果随事件一起落盘**。读取侧不需要重新推导一遍父子关系，也就不会因为后续事件补齐而算出不同的集合。
- **幂等键 `recall_id`**：重复请求（双击、两个标签页）返回同一结果，不写第二条事件。

### 4.2 为什么不是旁车文件

归档用标记文件是对的：它表达"列表里不显示"，不影响历史语义。撤回不同——它要改变**历史的解释方式**，而且必须让所有读取方（页面、列表、重建、外部消费者）看到。旁车文件会让"哪些轮被撤回"变成存储侧的隐藏状态，读取方各读各的，迟早不一致。

---

## 5. 写入路径

新增 `Runtime.Recall(ctx, sessionID, req)`（`internal/runtime/flow`），挂在现有 `loadSession` / `appendSessionEvent` / `Cancel` 的实现旁边复用同一套会话读写。

### 5.1 前置校验（全部通过才继续）

| 校验 | 判据 | 失败返回 |
|---|---|---|
| 目标存在且是用户轮 | `FlowTurnFact.Origin in {"user",""}` | `404 turn not found` / `400 not a user turn` |
| 目标是最近一个用户轮 | 无更新的 `origin=user` 轮 | `409 only the latest turn can be recalled` |
| 目标已结束 | `FinishedAt` 非零，且该轮没有 `running` 的 team/call | `409 turn is still running, cancel it first` |
| 没有活的派生执行体 | 遍历该轮涉及的 TeamSession / AgentSession / ToolTask，均无 `running`/`queued`（§2.3.1：Team 与工具任务会在 turn 结束后继续跑） | `409 background work is still running, cancel it first` |
| 无待审批 | 无 `session.approval.requested` 未 resolved | `409 turn is waiting for approval` |
| 该轮未被压缩摘要覆盖 | 对照重放后，被撤轮的消息组不出现在任何压缩边界的丢弃集合里（§2.5 约束二） | `409 turn is already folded into a compaction summary` |
| 会话可写 | 非归档只读、非损坏 | `409 session is not writable` |
| 幂等命中 | 已有同 `recall_id` 事件 | 直接返回既有结果（`200`） |

"最近一个用户轮"的限制是刻意的：撤回中间轮会让后续轮建立在被撤内容之上（"按上面那样改"），语义上必须连带撤回后续全部轮并重算——那是分支回退，另立项。

### 5.2 事务步骤（顺序不可换）

```
1. 加会话写锁（与运行中的 turn 互斥，复用 resume_lock 的机制）
2. 校验（§5.1）
3. 计算级联集合：CausedBy 链 + 涉及的 call_turn_id / team_turn_id
4. 写 session.turn.recalled（一次 Append，拿到 seq）
5. 作废 mailbox：对集合内轮的未消费消息写 EventMailboxMessageDead
6. 取消 wakeup：对集合内轮的未触发唤醒调 CancelWakeup（写 EventWakeupCancelled）
7. 处理 durable 任务：queued/running 在校验阶段已被拒，这里把 finished 未确认的标记 Acknowledged
8. 删除 transcript 缓存与 agent checkpoint（按 flow_session 前缀 + call_turn_id 匹配）
9. 释放锁，返回 {recall_id, seq, flow_turn_ids, pending_cleanup}
```

第 7、8 步都必须按**集合内的 call_turn_id** 精确匹配：`cancelSessionTasks` 现在是整个会话粒度（`runtime.go:828`），照搬会把同一会话里其它轮的任务一起停掉。第 8 步同理，不要清空整个 session 的 transcript（§6.3）。

SharedRecord 用"发布一个 invalidated 版本"而不是删除或读取侧逐条比对：记录是 append-only 的发布物，`loadHistoricalFlowRecords` 读到时按 RecordID 丢掉"最新版本为 invalidated"的整条（§6.4）。删除会让同一记录在 trace、导出里凭空消失；逐轮比对则要在每轮热路径上重放事件。

为什么第 4 步必须在 5–8 之前：撤回事件是墓碑，读取侧一看到它就改变解释。反过来（先删缓存后写事件）在中间失败时会出现"缓存没了但记录还当它存在"的状态，比"记录说撤回了但缓存还在"更难收拾——后者只需重试第 7–8 步，且可用 `recalled_at` 与文件 mtime 判断是否已处理。

### 5.3 失败与重试

| 失败点 | 状态 | 重试语义 |
|---|---|---|
| 4 之前任何一步 | 无副作用 | 直接重试 |
| 4 之后 5–8 失败 | 已撤回，残留待清理 | 以 `recall_id` 重试；步骤 5–8 幂等（Dead 事件按 message id 去重、CancelWakeup 对已取消是 no-op、任务标记对已确认是 no-op、缓存/检查点删除对不存在是成功） |

返回值里带 `pending_cleanup` 列表，让调用方知道是否需要重试；页面不阻塞。

### 5.4 与运行中轮互斥

撤回持会话写锁，与 `runMessageTurn` 的调度共用（`internal/runtime/flow/resume_lock.go` 已有同类机制）。运行中的轮先 `Cancel` 再撤回；撤回进行中到达的新输入排队等锁。

---

## 6. 读取路径

撤回语义在**读取侧**落地，一共五处。

**两套过滤口径，不要混用**：

| 消费者 | 过滤对象 | 理由 |
|---|---|---|
| 展示（record / sessionlist / 树 / 概览） | 属于被撤轮的**全部**事件 | 那一轮整块不该出现，压缩事件也一并消失 |
| 重建（`ReplayConversation` 及其调用方） | 属于被撤轮的**消息类**事件 | 压缩事件是折叠支点，丢了会让上下文反弹（§2.5 约束一） |
| 记录（`loadHistoricalFlowRecords`） | 最新版本为 `invalidated` 的整条记录 | 撤回时发布 invalidated 版本，读取方按 RecordID 整条丢弃（§2.4.1、§6.4） |

实现上把这三套口径各写成一个函数，共享"撤回集合"的计算，但过滤条件分开，避免有人日后图省事合成一个。

### 6.1 record API（页面数据源）

`buildRecordResponse`（`internal/view/web.go:290`）：

- 先扫事件得到 `recalled` 集合（`flow_turn_ids` 并集）；
- 跳过属于该集合的事件（保持 `after_seq` / `truncated` 的既有语义，不要把过滤后的事件数当成分页依据）；
- 撤回事件本身**默认不下发**给会话流视图，但通过 `include_recalled=1` 可下发，供"原始/事件"视图与审计使用；
- 新增响应字段 `recallable_turn_id`：后端算好的"最近可撤回轮"，前端不必自己判断"是否已结束"，避免两边规则漂移。它同时纳入 §5.1 的全部校验（含"未被压缩摘要覆盖"），所以按钮出现就一定点得动。

### 6.2 对话重建

`ReplayConversation`（`internal/agent/convlog.go:45`）先扫撤回事件得到集合，再按 `FlowTurnID` 跳过**消息类事件**。它已经是确定性折叠、已有按 `callTurnID` 过滤的先例，加同构过滤不改变"同一批事件必然折叠出同一结果"的性质。

**压缩事件（`session.context.compacted`）不参与过滤**，理由见 §2.5 约束一：它是折叠的支点，删掉它会把已经压掉的旧消息重新带回上下文。过滤后重放时，压缩边界仍按原来的 `dropped_count` 生效——这也是为什么 §5.1 要先拒绝"已被摘要覆盖的轮"，否则重放会把边界套在少了一轮的消息集上，丢弃结果与记录不一致。

`rebuildTranscript`（`internal/agent/transcript.go:364`）自动继承，无需改动。

### 6.3 transcript 缓存失效

`transcriptID` 形如 `<team_session>:<call>` 或 `<flow_session>:<team>:<call>`（`internal/agent/transcript.go:100`），删除按 `flow_session` / `team_session` 前缀 + 集合内 `call_turn_id` 匹配。删除后下一轮自动走重建路径。

注意：不要"清空整个 session 的 transcript"。同一 TeamSession 里可能还有更早轮次的对话，删多了会让模型丢掉它本来该记住的内容。

### 6.4 共享记录

`loadHistoricalFlowRecords` 读出的记录会在 `runtime.go:1111` 与 `scheduler.go:72` 被组装进 Team / Agent 的上下文。这是"另一份会进 prompt 的对话"，漏掉等于没撤。

撤回时**写一个 invalidated 版本**（同一 RecordID，`Revision+1`，`Status=invalidated`），读取侧按 RecordID 丢掉"最新版本为 invalidated"的整条：

- 不删数据：记录是 append-only 的发布物，删了会让它在 trace、导出里凭空消失，与日志语义冲突；
- 不在读取侧逐轮比对：那要在每轮热路径上重放事件，只为判断一条记录该不该出现；
- 过滤点收敛在 `loadHistoricalFlowRecords` 的返回值上，三个调用方自动一致；
- 判据是"最新版本"，不是"曾经出现过 invalidated"：一条记录被撤回后再被重新发布，仍然能读回来。

### 6.5 会话列表

`internal/sessionlist/list.go:189` 在无显式改名时用**首条用户轮的 input** 当标题，`:176` 用轮数做 `Turns` 统计。列表侧必须应用同一套过滤，否则：

- 撤回首轮后，列表和页头还挂着那句被撤回的话；
- 轮数把已撤回的算进去。

实现上让列表的 fold 也先扫撤回事件并跳过被撤轮即可。

### 6.6 KPI / 明细

建议口径：

- **轮数、工具调用数**：按撤回后的结果算（"这个会话有三轮"）；
- **token、耗时**：保留实际值（钱已经花了，账要对得上）。

两类数字同页出现时，明细分页脚注一句"含已撤回轮的实际消耗"。这是产品决策，若要求 token 也扣，改动只是过滤点，但成本统计会和账单对不上。

### 6.7 其它消费方

| 消费方 | 处理 |
|---|---|
| SSE `/api/sessions/{id}/stream` | 撤回事件照常广播，客户端据此重绘 |
| `/api/sessions/{id}/trace`、eval 报告 | 保持全量（它们是"发生了什么"的诊断视图，不是对话视图） |
| `Record` 工具 / 外部 JSON-RPC 客户端 | 保持全量，但事件里能读到撤回标记，由调用方决定 |
| heron-connect 的进度卡 | 不感知撤回（它消费的是推送帧，不是历史） |

---

## 7. API

```
POST /api/sessions/{id}/recall
Content-Type: application/json

{
  "flow_turn_id": "ft_xxx",      // 必填；必须是最近可撤回轮
  "recall_id": "rc_01J...",      // 可选；缺省由服务端生成，用于幂等重试
  "reason": ""                   // 可选
}
```

成功 `200`：

```json
{
  "recall_id": "rc_...",
  "seq": 4123,
  "flow_turn_ids": ["ft_xxx", "ft_yyy"],
  "draft": "被撤回轮的用户输入（供页面回填）",
  "pending_cleanup": []
}
```

`draft` 由服务端返回，而不是让前端从页面状态里取：撤回可能由另一个标签页触发，广播到达时前端手里没有那份文本。

错误：

| 状态码 | 场景 |
|---|---|
| 400 | `flow_turn_id` 缺失 / 非法 |
| 404 | 会话或轮不存在 |
| 409 | 不是最近一轮 / 仍在运行 / 等待审批 / 会话只读 |
| 503 | 会话存储不可写（只读进程） |

请求体与路径参数沿用 `sessionIDPattern` 校验（`internal/view/web.go:95`），与归档端点一致。

---

## 8. UI 设计

### 8.1 按钮

- 位置：用户消息气泡（`.msg.from-user`）**内侧右下角**，沿用 `.copy-msg` 的绝对定位 + hover 显现模式（`app.css:1361`）；触屏设备常显。
- 可见条件：`turn.id === record.recallable_turn_id` 且该轮未撤回。运行中的轮不显示（那时显示停止按钮）。
- 文案：`撤回`；`title` 说明"撤回这一轮对话"。

### 8.2 二次确认

确认框（复用页面已有的确认组件风格），只问一句、只交代用户接下来要做什么：

```
撤回这一轮对话？文字会回到输入框，可以改完再发。
[取消] [撤回]
```

**不列"不会撤回的东西"**。文件、state、IM 投递、任务这些残留是本方案的已知边界（§2.4），但它们不影响用户对"撤回"这个动作的判断——他要的是让模型忘掉这一轮。把四条免责声明堆进确认框，只会让一个两步操作变成一次阅读任务。

仅有的例外是输入框非空的时候，多一句"当前输入的内容会被替换"：这是唯一会被这个动作破坏的东西。

（早期草案里曾计划按 `WorkspaceFact.WrittenPaths` 列出改过的文件；评审决定不呈现，那些信息留在记录与 `Workspace` 视图里，需要时能查到。）

### 8.3 撤回后的前端动作

```
1. POST /recall
2. 把返回的 draft 写入草稿存储（localStorage，key 与 composer 现在用的同一个）
3. 重绘 record
4. 焦点落到输入框末尾
```

写草稿这一步是必须的：composer 渲染时从草稿回填（`features/composer.js`），只把文字塞进 DOM 不写存储，用户一刷新就又没了——和刚修的那个 bug 是同一种体验。

顺序上"先写草稿再重绘"，重绘时 composer 会自然读回填，不需要给 composer 加新接口。

### 8.4 记录视图

- 会话流里该轮**直接消失**，不留占位（按产品要求）。
- 「原始」/事件视图默认也过滤，提供"显示已撤回"开关；开关打开后显示事件并标出撤回事件本身。
- 概览与树视图跟随同一过滤（§6.1 同一数据源）。

### 8.5 广播

撤回事件经 SSE 推给所有订阅者。收到 `session.turn.recalled` 的页面：

- 若本地正在显示被撤轮 → 重绘（不要只删 DOM，分页游标与 turn 索引都会错位）；
- 不弹确认框、不改别人的输入框（草稿是本地状态，只有发起撤回的页面回填）。

### 8.6 附件

附件正文不在对话事件里（存 media，经 `/api/media` 取），撤回回填默认只带文字；确认框里说明"附件需要重新添加"。若评审要求连附件一起回填，前端可从 turn 的 `context_blocks[].parts[]` 拿元数据、逐个走 `/api/media` 取回并重建待发送项，约 50 行，但会引入"大文件撤回即下载"的行为，建议 P1。

---

## 9. 并发、幂等、失败

| 场景 | 行为 |
|---|---|
| 双击撤回 | 同 `recall_id`（或缺省时服务端按 `flow_turn_id` 去重）→ 只写一条事件 |
| 两个标签页同时撤回不同轮 | 后一个的目标不再是"最近一轮"→ 409 |
| 撤回与撤回并发 | 会话写锁串行 |
| 撤回与运行中轮并发 | 409，提示先停止 |
| 撤回中途进程退出 | 事件已写则视为已撤回，残留由重试清理（§5.3） |
| 撤回后立刻重发同一条 | 正常；记录里两条同文本轮，其中一条被撤回过滤 |

---

## 10. 兼容与迁移

- **旧记录**：没有撤回事件 → 行为不变；`ReplayConversation` 与 record 的过滤是"扫到才过滤"，对老数据零成本。
- **老前端**：不认 `recallable_turn_id` 时不显示按钮，其余不受影响。
- **跨版本读新记录**：未知事件类型会被现有事件循环忽略（页面 `applyEvent` 默认分支），不会报错。
- **降级**：若进程是只读模式（`h.sessions == nil`），端点返回 503，与归档一致。

---

## 11. 安全与审计

- 撤回是破坏性的历史改写操作，事件里留 `recalled_by` / `recalled_at` / `reason`，活动日志（`internal/view/access_log.go`）记录一次请求。
- 当前 serve 模式是单 token 本地访问，没有多用户权限模型；若将来多用户，撤回需要与"会话属主"绑定，另议。
- 不因撤回删除任何记录文件：被删的只有 transcript 缓存与 agent checkpoint，两者都是"可重建/未完成"的中间态，不是会话记录。

---

## 12. 分期

| 阶段 | 内容 | 估算 |
|---|---|---|
| **P0（已实现）** | 事件 + `RecallTurn` 事务（级联 / mailbox / wakeup / durable 任务 / transcript + checkpoint / 记录 invalidated）+ 压缩覆盖判定（§2.5 约束二，命中即拒绝）+ 四处读取过滤（record、replay、sessionlist、记录）+ `/api/sessions/{id}/recall` + 气泡按钮 + 二次确认 + 回填草稿 + 广播重绘 + 单测/e2e | 实际：Go 约 1000 行（含测试），前端约 75 行，e2e 1 个用例 |
| P1 | 撤回后重算摘要（替代拒绝，让长会话仍可撤）、附件回填、TUI 入口与已渲染块的撤回提示 | Go 200–300 行（重算摘要要调一次模型） |
| P2 | 中间轮"回退到此处"（等价分支回退）、编辑重发 | 独立立项 |
| P2′ | 文件回退：写前快照 + 按轮关联（参照同类工具 file-history 形态） | 独立立项，成本远大于前三期 |

---

## 13. 测试计划

**单元（Go）**

- Recall 事务：级联集合计算（含多 Team 并行派发、mailbox 唤醒轮）、最近轮校验、运行中拒绝、幂等重放、每步失败的残留状态；
- 派生执行体：TeamSession `running` / ToolTask `queued|running` 各一例被拒；ToolTask `finished` 未确认 → 被标记 `Acknowledged`；
- 压缩边界：`dropped_count` 覆盖被撤轮 → 拒绝；覆盖的是更早的轮、被撤轮落在保留区 → 允许（§2.5 两种情况各一例，含"轮内发生两次压缩"）；
- `ReplayConversation`：撤回轮的消息被跳过、压缩事件不被跳过（重放结果与撤回前同构、上下文长度不反弹）、撤回事件本身不产生消息、老数据行为不变；
- SharedRecord 过滤：被撤轮发布的记录不出现在 `loadHistoricalFlowRecords` 的返回值里，其它轮的记录不受影响；
- `buildRecordResponse`：过滤后分页游标、`recallable_turn_id` 计算（含"已被压缩覆盖时不返回"）、`include_recalled` 开关；
- sessionlist：撤回首轮后标题与轮数。

**集成（Go，temp workspace）**

- 造一个两轮会话（第二轮派发 Team），撤回第二轮 → 重建 transcript 不含该轮 → 再跑一轮，模型请求里看不到被撤内容的正文，也看不到它发布的记录；
- 造一个"第二轮派出的 Team 还在跑"的会话：撤回被拒（`409 background work is still running`）；取消后再撤成功；
- 造一个"第二轮内部触发压缩"的会话：撤回被拒绝，错误码与提示符合 §5.1；
- 撤回后 mailbox 里残留消息被标 Dead、wakeup 被取消，不会再驱动一轮；
- 撤回后任务账本不再列出被撤轮派出的任务（`TaskLedger` 输出断言）。

**web-e2e（Playwright）**

- 按钮只在最近一轮出现；点开有确认框，确认后行（不会误触即撤）；
- 确认后：该轮从流里消失、文字回到输入框、刷新后仍在草稿里；
- 另一个标签页收到广播后同步消失；
- 运行中不显示撤回按钮。

**手工**：长会话里"撤到被压缩轮"与"撤到未压缩轮"各一次，确认拒绝提示与允许撤回后的上下文长度都符合预期。

---

## 14. 风险与缓解

| 风险 | 影响 | 缓解 |
|---|---|---|
| transcript 缓存与日志不一致 | 撤回后模型仍带着旧记忆 | 事件先写、缓存后删，重试幂等（§5.3）；单测覆盖"删失败后重试" |
| 压缩事件被当成普通事件过滤掉 | 重建把已丢历史带回，上下文反而膨胀、可能撞窗口 | 过滤白名单只含消息类事件（§6.2）；单测断言"撤回前后重放的消息集与压缩边界一致" |
| 压缩摘要残留 | 用户以为撤干净了，模型仍记得概要 | P0 用对照重放判定并**拒绝**（§5.1）；P1 改为重算摘要 |
| 只撤了消息、没撤记录 / 任务账本 | 下一轮 prompt 里仍出现被撤内容（用户看不见） | SharedRecord 读取侧过滤、ToolTask 精确处理（§2.4.1、§2.4.2），并各有一条集成测试 |
| 派生 Team / 工具任务在 turn 之后才结束 | 撤回后它自己醒来接着干 | 校验阶段遍历 TeamSession / ToolTask 状态（§5.1）；先 cancel 再撤 |
| 断言"轮已结束"只看 FinishedAt | 漏掉异步派发场景 | 以派生执行体状态为准，不以 turn 状态为准（§2.3.1） |
| 会话列表与页面口径不一致 | 两处显示不同 | 过滤逻辑收敛到一个公共函数，列表与 record 共用 |
| 广播重绘打乱分页 | 页面错位 | 收到撤回事件一律走完整重绘，不做局部 DOM 删除 |
| 撤回被当成"撤销副作用" | 用户以为文件也回去了 | 确认框只讲"文字回到输入框"（§8.2），残留边界写在本文档；文件与 state 的信息仍在记录与 `Workspace` 视图里可查 |

---

## 15. 待评审决策

1. **附件**：P0 只回填文字（本方案默认），还是连附件一起恢复（+50 行，P1 更稳）？
2. **KPI 口径**：轮数按撤回后、token 保留实际值（本方案默认）；还是两者都按撤回后？
3. **已被压缩覆盖的轮**：P0 直接拒绝（本方案默认，判定见 §2.5 约束二），还是允许撤回但明示"概要仍在"，或直接做重算摘要（要调模型、改摘要事件，成本高）？
4. **TUI**：P0 只做 Web（本方案默认），TUI 收到撤回事件后如何表现（忽略 / 提示 / 回滚已渲染块）留到 P1？
