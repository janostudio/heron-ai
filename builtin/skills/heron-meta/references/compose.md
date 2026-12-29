# 搭：从需求到一套能跑的配置

目标不是"配得多"，而是**用最小的结构装下用户的要求**。默认值就是设计，只在默认做不到时才加东西。

## 0. 先说明，再动手

按 `AGENT.md` §零：方案说清后直接做，不逐步等用户点头；前置条件的核对与缺失时的收口见 §零·五。

```text
1) 复述需求 + 模式（一句）
2) 结构方案（3-5 行：谁调谁、靠什么交接、会创建/修改哪些文件、怎么验收）+ 要改哪些文件
3) 直接做最小骨架 → --check-config → 报结果
4) 按需扩展，每加一步说清"加了什么、解决什么"
```

## 1. 先把需求压成一句话

问清三件事就够动手：

1. **输入是什么**：一句话问题 / 一份文档 / 一个仓库路径 / 定期触发的检查。
2. **要谁来做**：一个角色能干完，还是要两种视角（写 + 审、查 + 改）。
3. **交什么**：一段答复，还是一个具名 record（后面要按它分支）。

第三件决定要不要 record，第一件与第二件决定结构。

## 2. 选结构（从小到大，够用就停）

| 需求形状 | 结构 | 为什么 |
|---|---|---|
| 一个问题、一个角色 | 1 Agent + 1 Team + 1 Call，`inputs.user_message: true` | 最小可跑；大多数"帮我做个 X"都在这一档 |
| 需要并行或分工（写 + 审、多语言、多文件） | 1 Team，多 Call，`inputs` 分别声明 | Call 之间是 Team 内部调度，不需要 flow 边 |
| 步骤有先后、后一步读前一步的产物 | 多 Call + `output.record` + 下一步 `inputs.flow_records` | 交接靠 record，不靠 prompt 里"上一步说了什么" |
| 需要人中途决定 / 多阶段不同入口 | 多 Team + `can_activate` / `depends_on` / `on_proceed` | 图上的边决定谁能调谁、什么时候能跑 |
| 长期周期任务 | Team + `Define(action="create_cron")`（`.agents/crons/<id>.yml`） | 独立会话按计划触发，持久，可在「定时」tab 查看与启停 |
| 事件触发 / 会话内一次性提醒 | Team + `events:`；`ScheduleWakeup`（`--serve` 下）只做一次性自唤醒 | 不引入外部调度器 |
| 用户会对已有任务按 task_key 继续跟进 | Flow 加 `allow_user_task_continue: true` + 可选 `subscriptions`（`subscriber`/`of`/`events`） | 续派直达任务实例、不经 entry；用户直派任务结束按订阅发 TaskSummary 并唤醒，见 `heron-ai-config/references/fields.md` 与 `handoff.md` |

三条默认建议：

- **能一个 Agent 解决就不要拆 Team**：每多一层，就多一次上下文重组与一个可能错的路由。
- **record 只在被读时才声明**：没人读的 record 只是多写一份日志。
- **不要预防性配置**：`max_rounds`、`loop.stuck.*`、`context.max_input_tokens` 这些键，没有具体症状就不要写。

## 3. 写最小配置

三份文件，顺序固定：

```text
.agents/agents/<agent>/AGENT.md      # frontmatter（name/tools/model）+ 正文（职责与完成判据）
.agents/teams/<team>.yml             # calls + inputs + output
.agents/flows/<flow>.yml             # entry + teams（binding、can_activate、on_proceed）
```

模板照 `heron-ai-config` 的 `references/minimal.md` 抄，字段含义查 `references/fields.md`；需要在工具调用前后跑检查（hooks）时看那份 skill 的 `references/hooks.md`。正文写法只有一条要求：**写清"什么算完成"**，否则模型会用自己的标准收尾。这一句怎么落成可自测的判据、职责句和边界怎么写，见 `heron-prompt` 的 `references/agent.md`。

有一组组合在写文件时就要排掉，它不会在 `AGENT.md` 里报任何错，只在任务跑到一半时失败：

- **私有 knowledge 的写不走文件工具**：`Write`（含 REPL 里的 `tools.Write`）对 `.agents/knowledge/`、`.agents/teams/<id>/knowledge/`、`.agents/agents/<id>/knowledge/` 一律拒绝，报 `refusing to write ... with Write: knowledge pages are maintained by the Knowledge tool`；`Bash` 不受影响，也可读这些目录。知识条目由 `Knowledge(action="learn")` / `curate` 维护。
- **派发文本只写在 Flow binding，call 的 `inputs` 没写 `user_message: true`**：team 初始化收得到派发文本，但每个 agent call 建输入时会按自己声明的 `inputs` 取，没写就拿空串——agent 的第一条 user 消息是 `Continue from the state above...`，只能自己去 `.agents/data/` 里翻任务，表现为空转、轮次暴涨。创建/改造 team 时逐个 call 核对 `inputs.user_message: true`；`lifecycle: isolated` 同样要在 Flow binding 与 call 两处各写一份。

## 4. 交付前三件事

```bash
heron --check-config --flow .agents/flows/<flow>.yml   # 引用层面合法
heron --prompt "一个真实的输入"                          # 一轮真跑，看它是否按职责收口
heron --prompt "@<另一个入口> 同样的问题"                 # 多入口时确认路由
```

跑完必须能回答：这一轮的 `stop_reason` 是什么、走了哪个 Team、产出哪个 record。答不上来说明还没配完。

## 5. 交付时说什么

- 结构图（谁调谁、靠什么交接），三行以内。
- 每个文件的位置与它解决的问题。
- 一轮真实运行的结果（`stop_reason`、走了谁、用时/轮次）。
- 已知取舍：为什么没拆得更细、为什么没加某个键。

## 别做

- 不要一上来就写完整套 flow + 三个 team + 五个 agent：结构越复杂，第一次跑不通时越难定位。
- 不要把"我希望它稳一点"翻译成一堆预算键，先把职责与完成判据写清。
- 不要用 `Write` / `Bash` 手写 `.agents/` 配置：`Define` 会给校验与发布，手写只给一个可能是错的文件；文件工具对 `.agents/{agents,teams,flows,skills,rules,crons}/`、`.agents/settings.json`、`.agents/models.json` 与知识树 `.agents/knowledge/` 的写入都会被拒绝。`Define` 的 `action`：`create_agent` / `create_team` / `create_cron` / `create_skill` / `create_rule` / `update_settings`（settings 仅热段 runtime/knowledge/permissions/agents/tools.restricted_bash_phrases；`permission_mode` 等其余需重启，meta 不动 `permissions`）。flow 只能随 `create_team` 的 `spec.bind` 写入绑定，其余手写后重启；`models.json` 手写后重启。
