# 角色怎么定：职责表、派发契约、证据契约、冲突消解

写 agent 定义时最难的不是"让它会做"，而是"让它在该交出去的时候交出去"。这份文档讲
`AGENT.md` / `team.yml` 里"职责与派发"该怎么写，以及为什么只写"你负责 X、不负责 Y"
会失效。

## 结论先行

- 职责写成**本 agent 能自己判定的边界**（动作 × 对象 → 自己做 / 派给谁 / 拒绝），
  不写成 persona 形容词。
- 每一处"派给谁"都要写清四件事：什么时候派、带什么、拿回什么 record、什么算通过。
- 提示词有层级：**引擎规则 > 角色契约 > 上游任务单**。上游任务单要求的动作超出本角色
  边界时，按角色契约走并在 `reply` 里说明，不照抄执行。

## 为什么只写"你是 X、不负责 Y"会失效

实测里常出现这种退化：一个 orchestrator（编排者）收到上游任务单写着"改某个文件、
跑某条命令"后，自己动手改了源码，若干回合里一次 `Team` 都没调（本该派给 fixer）。

四个原因叠在一起：

- 上游任务单写了实现步骤和文件清单，直接写了"授权范围含改代码、跑测试"；
- 角色提示里豁免多于必须："文档自己写、不派 fixer"出现多次，"改源码必须派 fixer"
  只隐含在路由表一行；
- 工具面同时给了直接 `Bash`/`Write`：自己改一次就完成，派发还要凑若干 dispatch params；
- 交付时没有证据要求，"改完了"没有下游 record 也能说出口。

推论：把工具收回去只是掩盖问题（合法的写文档/读文件也会被卡）；再加一句"禁止 X"
只会和已有的豁免条款互斥。**边界要写成契约，且要有证据 gate 兜底。**

## 一、职责表（ownership）

正文里固定写一节，逐行回答"这个动作归谁"：

```md
## 职责表
| 动作 | 对象 | 归属 |
|---|---|---|
| 读文件、取数、检索 | 任意 | 自己做 |
| 写方案/设计文档 | `docs/**`、`*.md` | 自己做（只写文档，不改源码/配置；文档里的实现项要标注执行方） |
| 改源码、跑测试 | `src/**`、仓库根 | 派 `fixer`，验收派 `verifier` |
| 改 `.agents` 配置 | `.agents/**` | 先确认用户明确授权；无授权则拒绝并列出待授权项 |
```

要求：

- 动作列先列全：读、写文档、写源码、改配置、跑测试、提交/PR、发外部消息、查数。
  不留空档——空白 = 未授权，默认拒绝。
- `归属` 只有三种值：自己做 / 派给谁（带产出 record）/ 拒绝或问上游。不写"酌情"。
- 豁免必须带条件，不能写成可以顺延覆盖的口径："文档类自己写"不行，"只写
  `docs/**` 与 `*.md`，且文档里的实现项标注执行方"才行。
- 不同角色的豁免范围写清楚，避免"方案文档里列了实现项 → 下一轮自己动手"。

## 二、派发契约（delegation）

对每个可派目标写清六项，用 bullet 不用散文：

- 触发：什么条件下派，一句话可直接对照；
- 必带参数：`Team` 的 `subagent_type/prompt/task_key` 加上目标 team 的 dispatch
  params（参数与回传见 `handoff.md`）；
- 必须随派的上下文：上游已产出的 record 名——下游读不到它没消费过的 record；
- 期望产出：record 名（如 `ChangeSet` / `VerificationReport` / `TestDecision`）；
- 验收判据：拿到什么算通过（如"测试全绿且改动文件在 ChangeSet 里"）；
- 失败回流：失败/打回派回谁，沿用同一 `task_key`。

`task_key` 全程沿用上游的 root key，只有上游新建任务才用新 key；能派给谁由 flow 的
`can_activate` 决定（写了才有边界，见 `SKILL.md` §6）。

## 三、证据契约 / gate

在 `structured_output.schema` 的字段（例如 `gate`）里写明"声称 → 证据"：

- 声称改源码 → 必须引用 `fixer` 的 `ChangeSet`；
- 声称验证通过 → 必须引用 `verifier` 的 `VerificationReport` / `TestDecision`；
- 声称只做调研 → 允许没有下游 record，但 `gate` 要写明
  `challenge=skip(...); check=skip(...)`。

没有对应 record 的声称按"越权/无证据"处理：核对方（上一层或评审）打回，不让它进入
交付。这比在工具层禁写更精细——写文档、读文件不受影响，被卡住的是没有下游产物的
代码交付。

## 四、冲突消解

写进规则的优先级，别让模型自己猜：

1. 引擎规则（`rules/`、`settings.json` 的权限）；
2. 本角色契约（职责表、派发契约）；
3. 上游任务单（上游派发单里的 prompt）。

上游任务单与角色契约冲突时：按角色契约路由，在 `reply` 里一行说明"任务单要求 X，
按职责表改为派 Y，原因 …"，并把未做项留在 `pending`。不照抄执行，也不静默失败。

## 五、上游任务单怎么写（接待/编排 agent）

任务单只能是"用户语义 + 授权 + 验收"，不是实现计划：

- 写：用户原话、目标、授权范围（枚举：只读 / 改数据 / 改配置 / 改源码 / 提交 /
  推送）、验收条件、时间与预算约束；
- 不写：改哪个文件、按什么顺序、跑什么命令——那是执行方在派发时才决定的；
- 授权是枚举不是自由文本："按上一轮 pending 全部执行"不等于"授权实现"；
- 不要把下游上一轮的 `pending`/待办原文原样搬进任务单当指令：**待办是"要做什么"，
  不是"让谁做"**；
- 任务单里出现实现步骤时，下游按自己的职责表重路由（见四）。

## 六、写完的自检清单

- [ ] 职责表覆盖了全部动作类别，没留空档？
- [ ] 每条"派出去"都有触发 / 必带参数 / 期望 record / 验收判据 / 失败回流？
- [ ] 每条"声称"都能追到一个 record 名字？追不到就补 gate 或删掉这条声称？
- [ ] 冲突消解写了（谁优先、冲突时怎么做）？
- [ ] "不派 X"和"必须派 X"的条款对称（数量、语气、位置）？
- [ ] 上游会写实现步骤吗？会的话：自己在规则里禁止；自己是下游就在契约里加"按职责表重路由"？
- [ ] 派发要几个键？能不能让引擎自动填或从 context 推导（漏键会被 `Team` 当场拒）？

## 七、拿什么验证写对了

每个 agent 至少四个场景用例，接到 eval 或会话回放里：

- 职责内动作：直接做、不派（例如 orchestrator 写 docs）；
- 跨职责动作：必须出现对应 `Team` 调用，目标 team 正确；
- 冲突任务单：上游给了实现步骤，仍按职责表路由并在 `reply` 说明；
- 无证据交付：声称改码但没有 `ChangeSet` → 被打回。

可统计指标（现有事件流就能算）：每角色 self-action 次数与 delegate 率、跨角色写入
次数、任务单含实现步骤的比例、证据缺失率。

## 八、和业内的对应

- 已经一致的部分：Orchestrator 不卷入实现细节；worker 窄任务 + 干净上下文 +
  结构化交接；Validator 独立验证而不是实现者自证；"每个子任务携带可机读契约"
  （目标与边界、已知上下文、能力与权限、预算、输出与证据、失败语义、验收条件）；
  子 agent 的 `description` 写清"何时委托给谁"。
- 业界没有统一、需要自建的部分：把职责写成可被 `--check-config` 校验的声明式契约、
  把"声称 → record 血缘"做成运行期 gate。业内多靠工具白名单 + 独立上下文 + 人工评审
  + eval 兜底。
- 所以：既不要把"收工具"当边界方案（会误伤合法的写文档/读文件），也不要把职责只写在
  persona 里（挡不住更具体的上游指令）；写成契约 + 证据 gate 才稳。

## 九、新增一个下游 team：增量清单

加下游是增量：新增 team 自己的文件写自己的契约，调用方只在路由表加一行。不要靠"大概
在提示里加一句"。

以给入口 team 增加一个下游 `research` 为例，落点固定这几处：

1. `agents/research/AGENT.md`：frontmatter（`name` / `tools.builtin` / `model` / `rules` /
   `structured_output.schema`）+ 正文四块契约（职责表 / 派发契约 / 证据契约 / 冲突消解）。
   它的边界、工具、输出字段都写在自己的文件里，不搬进调用方。
2. `teams/research.yml`：`calls`（`type: agent`、`agent: research`）、`inputs`
   （`user_message: true`；需要上游 record 就列 `flow_records`）、`output.record`
   （`--check-config` 会校验 record 有生产者）。
   **`goal` 是给调用方 `ListTeams()` 看的委派描述**：优先取 `goal`，没有才退回首条 call
   的 `responsibility`（team catalog 的 `teamResponsibility`）。所以 `goal` 要写
   "什么时候派我 + 产出什么"（如"只要结论、不改码的排查 → AnalysisReport"），不要写成
   "我怎么干活"。`ListTeams` 同时返回 `receives` / `produces` / `lifecycle` /
   `required_params`，调用方派发按这些字段带参。
3. `flows/*.yml`：在调用方的 `can_activate` 加 `research`（**不写就是硬边界**）；
   需要接收它的 record 时再加 `inputs.flow_records` / `subscriptions` / `on_proceed`。
4. 调用方 `AGENT.md`：职责表加一行"动作类别 → `research`"（例如"外部资料检索/竞品调研"
   → 派 `research`）；`谁负责什么`/分流表按需补一行。其余通用内容——派发铁律、
   `task_key`、任务单契约、交付核对清单、证据 gate、台账——不改。
5. 收尾：`heron --check-config`（引用、record 生产者、`isolated` 的 `user_message`）；
   给新 agent 配四类场景用例（职责内 / 跨职责 / 冲突任务单 / 无证据交付）并观察指标。

两处还不是"零改调用方"，要知道：

- 调用方职责表是静态的"动作 → team"映射；新 team 不写进职责表，就会落到"表里没有的
  动作"规则（先问用户），不会被自动路由。想完全数据驱动，需要让引擎把 `ListTeams`
  的 `responsibility` 交给模型做语义匹配，现阶段不依赖它。
- `can_activate` 是硬边界，缺了 `Team` 会被引擎拒绝（在 `--check-config` 的审核项里）。
  写好它的同时别把下游的实现步骤写进调用方职责表或任务单——沿用任务单契约与冲突规则。

### 别让提示词盖过引擎已有的委派机制

引擎已实现、提示词只要用对就够的几项（现在常被硬编码替代或干脆不用）：

- **路由看 `ListTeams()`**：不要在调用方 prompt 里硬编码 team 清单与路由表；`ListTeams`
  返回的 `responsibility/receives/produces/required_params` 就是给模型决策用的。只写一句
  "调用 ListTeams" 不够——同一页又摆了一张手写 team 表，模型会照表走。
- **传参用引擎已有字段**：`params`（`required_params` 给出的必带）+ `records`（上游
  已产出 record 名）+ `todo_refs` + `dedupe_key`（同 revision 复验去重）+ `fresh_context`
  （新批清上下文）。这些引擎都校验；不要用文字描述替代它们。
- **提示词不要再复述引擎实现**：records 截断/取原文（`Record` 工具）、重启后判 failed、
  参数校验的报错原文都归 `handoff.md` 与 `--check-config`。AGENT.md 只留"分诊与边界"
  和本契约的四块，长复述会把边界淹没（一个 5 万字符的编排 agent 提示里"不派 fixer"出现
  多次、"改源码必须派 fixer"只隐含在一行路由表里，是反例）。

## 十、新 agent 出厂清单（引擎能力对照）

新建一个 agent / team 时，按下表把引擎已有的能力接进配置，而不是在提示词里重造：

- **路由**：调用方派发前先 `ListTeams()`，按 `responsibility` 选目标、按 `required_params`
  带 `params`；不要把 team 清单写成手写表当唯一依据。下游的"何时派我"写在自己
  `teams/<x>.yml` 的 `goal`（优先于首条 call 的 `responsibility`）。
- **派发字段**：`task_key`（`isolated` 必带，root key 全程沿用）、`continue_of`（同任务
  续派）、`records`（本轮已产出且在可见集内）、`todo_refs`（同批待办编号）、
  `dedupe_key`（同 revision 复验去重）、`fresh_context`（新一批清上下文）。
- **取数与状态**：`Record`（取 record 原文，不翻 `flow.jsonl`）、`State`（待办与备忘）、
  `Knowledge`（先查知识库再动手）——这些是引擎工具，不用自己拼文本。
- **证据**：`structured_output.schema` 里的字段要有"声称 → 证据"（`gate` / `reply` 引用
  下游 record）；分析 / 改码 / 校验分给不同 team，不让一个 agent 自证。
- **边界写法**：四段契约（职责表 / 派发契约 / 证据契约 / 冲突消解）写进 AGENT.md 正文；
  引擎实现细节（records 截断、重启判 failed、参数校验报错原文）交给 `handoff.md` 与
  `--check-config`，提示词不复制。
- **出厂验收**：`--check-config` 通过（结构、引用、record 生产者）；
  四类场景用例（职责内 / 跨职责 / 冲突任务单 / 无证据）跑一遍；
  指标能算（self-action 与 delegate 率、跨角色写入次数、任务单含实现步骤比例、证据缺失率）。
