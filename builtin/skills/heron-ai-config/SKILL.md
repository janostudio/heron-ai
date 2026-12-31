---
name: heron-ai-config
description: "写、改 heron 的 .agents 配置（Flow / Team / Call / Agent / models / settings / rules）并排查运行结果不符合预期。默认优先：先不配，出现具体症状才改一个键。当需要新建或修改 agent、team、flow、模型列表，或某次运行失败、卡住、答非所问、旧配置字段与当前版本对不上时使用"
tools:
  - Read
  - Write
  - Glob
  - Grep
  - Bash
scripts:
  - scripts/build.sh
  - scripts/serve.sh
---

# 写 heron 配置：默认优先

引擎的默认值是**设计出来的**，不是"还没配"。只在两种情况下动配置：默认做不到，或者有具体证据说明默认做错了。

## 0. 三条规则

1. **默认即设计**：§2「别写」档里的键，默认就是最优。改它们只会缩小能力或增加失败面。
2. **症状驱动**：先跑一轮看结果，从 §3 找到唯一该改的键。不做预防性配置。
3. **配置预算**：一个 agent 的 frontmatter 超过约 15 行，就要能对每行说出它解决的**具体已发生问题**；说不出就删掉。

## 1. 最小可用

一个能跑的 agent 只有两项必写（`name` 与 `tools.builtin`）；`model.model` 可省，不写就跟随 `models.json` 顶层 `model`：

```yaml
---
name: reviewer                  # 必写：Team / Spawn 按它引用，事件里也用它
model:
  model: gpt-4o-mini            # 仅当要把这个 agent 钉在某个模型上；不写跟随默认
tools:
  builtin: [Read, Grep, Glob]   # 必写：不写 = 没有工具
---
你是代码评审员。给出问题清单与修改建议。
```

`flow` / `team` 各一份最小形态见 `references/minimal.md`。**先让它跑起来，再按症状加配置。**

## 2. 三档字段

起手值（一组统一推荐 + 配比规则，不分 agent 类型）：见 `references/tuning.md` §0.5。

| 档 | 判据 |
|---|---|
| 必写 | 不写跑不起来或跑错对象 |
| 有目标才写 | 默认够用；出现对应症状、且你明确要那个效果时才写 |
| 别写 | 默认即设计；写了会缩小能力或制造新的失败面 |
| 不能写 | 引擎没有的键；YAML 非严格解码，**静默丢弃**（`--check-config` 与启动日志会打 unknown field 告警） |

### 必须写

| 键 | 不写会怎样 |
|---|---|
| `name` | 加载失败 `agent definition name is required` |
| `tools.builtin` | 没有工具。写错名字**不报错**，只是模型看不见那个工具；声明的工具全部直连，可脚本化工具同时在 REPL 程序里可调（`REPL` 自动注入，见 `references/fields.md` 的 tools 节） |

### 有目标才写

| 键 | 什么时候才写 |
|---|---|
| `model.model` | 只有要把某个 agent 钉在特定模型上时才写。**不写就跟随 `models.json` 顶层 `model`**，这是多数 agent 想要的行为；写了则固定，全局换模型时它不跟着变 |
| `context.max_tool_output_chars` | 单条工具输出会挤掉上下文（日志、大文件）；先跑，看到压缩频繁再加 |
| `loop.max_rounds` | 没写时用 `runtime.max_agent_rounds`（200）；只在"确实要更早停"时写 |
| `budget.max_input_tokens` | 有明确的单轮成本上限要求时（按窗口 × 轮数估，别凭感觉给数） |
| `budget.max_file_changes` | 只读任务想硬性禁写时 |
| `completion.*` | 只在 prompt 已写清完成判据、模型仍反复不收口时开 |
| `hitl` | 只有需要人工审批的动作才开 |
| `workspace.read_roots` | agent 必须读工作区根之外的目录时 |
| `workspace.write_roots` | agent 必须**写**工作区根之外的目录（如 worktree 池）时 |
| `skills` / `rules` | 需要该能力时（引用不存在的会加载报错） |

### 别写（默认即设计）

| 键 | 默认 | 为什么 |
|---|---|---|
| `context.max_input_tokens` | 模型容量（如 960000） | 它是**容量覆盖**。写 40000 = 窗口砍到 1/24，压缩线落到 36K，长任务的历史被反复折掉——最常见的自伤 |
| `context.target_ratio` / `compaction_threshold` | 0.45 / 0.90 | 晚压压狠是算过成本的：每次压缩 = 一次摘要调用 + 一次缓存重置 |
| `context.compactor` | `llm` | 内部旋钮；调之前先有压缩相关的证据 |
| `loop.stuck.*` | 见下 | 判停守卫，默认全部开启；只在被判停、且确认模型在有效推进时才放宽对应那一项 |

`loop.stuck` 的默认值：

- `max_same_tool_calls`：5
- `max_no_progress_rounds`：10
- `max_same_model_texts`：3
- `max_repeated_reads`：10
- `max_same_failure_class`：3
- `action`：`ask_user`

### 不能写

| 键 | 现状 |
|---|---|
| `handoffs` / `spawn_targets` 等自造键 | 引擎没有这些字段；YAML 非严格解码 → **静默丢弃**，不报错也不生效 |

## 3. 症状 → 改哪个键

| 症状（日志 / 事件里看到） | 先确认 | 才改 |
|---|---|---|
| 启动日志 `narrows the model window` | 是否写了 `max_input_tokens` | 删掉它 |
| `agent budget exceeded: max_input_tokens` | 累计 prompt token 到顶 | 抬 `budget.max_input_tokens` 或删除 |
| `session.context.compacted` 出现得频繁 | 窗口是否被覆盖；单条工具输出是否过大 | 删 `max_input_tokens`；仍频繁再加 `max_tool_output_chars` |
| `agent stuck: same read returned N times` | 是否压缩导致重读同一文件 | 删窗口覆盖；确属只读任务再放宽 `loop.stuck.max_repeated_reads` |
| `agent stuck: the same tool kept failing with the same error class N times` | 是否同一错误类连续失败（被拒、超时、参数错） | 先看错误文案；确属调试循环再放宽 `loop.stuck.max_same_failure_class` 或改成软提示策略 |
| 模型说"没有某工具" | `tools.builtin` 名字拼写 | 改名字（写错不报错） |
| 模型说"不能判定" | `tools.judge` 是否启用 | 看 `--check-config` 的 `judge tool`：**无此行**=没开；`disabled (…)`=开了但目录里没有 `type: decision` 的模型；`enabled (model X)`=还要在 `tools.builtin` 里列 `Judge` |
| 判定永远走 `default` 分支 | record 里有没有 `verdict` | 检查产出 verdict 的 call 是否真的执行、`output.record` 与 `from_record` 是否同名 |
| 模型说"不能发声 / 不能生成语音" | `tools.speech` 是否启用、`model` 是否填了 | 看 `--check-config` 的 `speech tool`：**无此行**=没开；`disabled (…model is empty)`=缺 model（`elevenlabs` 有默认 `eleven_v4`，`openai` 没有默认值）；`enabled`=还要在 `tools.builtin` 里列 `Speech` |
| 配了 `speed` / `instructions` 但没变化 | provider 是不是 `elevenlabs` | 这两个字段只有 openai 形状有；换 `provider: openai` 或接受忽略（加载时会提示） |
| 子 agent 返回 `needs_input` / 找不到文件 | 路径是否相对**进程 cwd** | 改路径，或补 `read_roots` |
| 模型反复声称完成但不收口 | prompt 是否已写清完成判据 | 才考虑 `completion.require_*` |
| 答复开头标"已达到轮次上限 N 轮" | 任务真的大，还是提示词/路由有问题 | 先修提示词；确需更久再抬 `loop.max_rounds`。触顶会返回已有产出，不判失败 |
| 模型每轮都重发大段工具输出、token 涨得快 | 是否整读文件 | 加 `max_tool_output_chars`，或改用 Grep 定位 |
| 模型反复派同一个任务，或在回复里"等结果" | 有没有看到自动回传的 `Collect` 结果与 `[任务清单]` | 先读 `references/handoff.md`：结果由引擎回传，不需要等也不需要再派一次 |
| 派活之后没有任何下文 | 这次是 `--prompt` 一次性运行还是 `--serve` | 换 `--serve`：回传靠常驻进程的唤醒 |
| 派给不存在的 Team 也返回"已派出" | `can_activate` 写没写 | 不写就没有边界，错误要等任务跑起来才回传；见 `handoff.md` |
| 配置改了但行为没变 | 改的是不是需要重启的项（`permission_mode`、模型路由、默认模型、`server` 段、flow/team 定义） | 重启；`settings.json` 的热段见 `references/settings.md`，运行期其余热生效的是规则与已装 skill 的正文 |
| 不确定该改哪个键，或想让引擎自己判断 | — | 用内置 `meta` 入口 Team：把它显式声明成绑定并把 flow 的 `entry` 指过去，它能读生效配置／事件／日志并给出证据。**不声明绑定会把 `entry: meta` 报成 `declared user_only`** |

## 4. 必须配的例外（安全边界，不是调优）

- **`models.json` 是唯一必需文件**：缺它启动直接失败；`models` 为空时只有配了 `providers[].discovery` 并从目录拿到模型才不失败（合并后仍为空同样失败）。
- **`workspace.read_roots` / `workspace.write_roots`**：根外扩展根，相对**进程 cwd** 解析；`read_roots` 只读、`write_roots` 可读写（如同目录在建 worktree 池）。条目失效被跳过（不报错），代价是那一刻读/写不到。
- **`lifecycle: isolated`** 必须同时 `inputs.user_message: true`，否则加载报错。这条只保证 Flow/Team 层通过加载：**每个 agent call 的 `inputs` 也要自己写一次 `user_message: true`**，否则派发文本进不了 agent——team 层收到了，call 拿到的是空输入（见 `references/fields.md` 的 inputs 节）。
- **`settings.json` 的 `permissions`**：全局权限，`bash` / `write` / `websearch` / `webfetch` 各取 `allow`/`ask`/`deny`，缺省 `allow`，本运行时所有 Flow / Agent 继承。字段名即工具名，不覆盖只读工具；内置底线（受限 shell 短语、写 `.env`）默认生效；`REPL` 无单独权限配置：程序内某一步命中 `ask` 就地暂停（回合进入 waiting_approval），批准后重放已完成步骤、从该步继续。完整字段见 `references/settings.md`。
- **`settings.json` 的 `tools.restricted_bash_phrases`**：只增不减，命中变"需审批"，是逐条命令的兜底。
- **`settings.json` 顶层 `permission_mode`**：`default`（缺省）= 保留内置安全底线；`bypass` = 跳过所有审批（内置底线、`ask`、`restricted_bash_phrases` 都不再询问，显式 `deny` 仍拒绝）。冷配置需重启，模型不能通过 `update_settings` 修改。

## 5. 自检：`--check-config` 能拦什么

```bash
heron --check-config      # 退出码 0 才算合法
```

**它校验的是结构，不是文字。** 改了 frontmatter、加删字段、动引用、新增或删除定义文件——跑。只改 body、rule 的规则正文、skill 的 references 这些纯 markdown——不用跑，它读不到那些内容，跑了只是把"没动结构"重复确认一遍。判断很简单：**这次改动会不会改变某个 YAML 键的值或有无。**

| 能拦 | 拦不住 |
|---|---|
| `entry` / `agent` / `skill` / `rule` / `record` 引用缺失 | 未知键只打 warning、不阻断（`unknown field ...`）；旧的已移除键会报错 |
| `isolated` 缺 `inputs.user_message`、entry 用 `isolated` | 数值语义（窗口写小、预算写紧） |
| 比率顺序（`target < threshold`） | 字段缺失带来的默认行为 |
| `can_activate` / `routes` 指向 `user_only` 的 team | MCP 的连接参数（`transport` / `command` / `url` 在建连时才校验） |
| `settings.json` 的 `agents` 覆盖了不存在的 agent | skill 脚本运行期失败（只校验声明与文件存在） |

**`1 bindings ok` 只证明引用对得上，不证明配得对。**

## 6. 编排心智模型

```text
Flow(entry) → Team 绑定 → Call(agent | command | webhook) → Agent
```

- Team 平权：没有 coordinator；能派给谁看绑定的 `can_activate`（**写了才有边界，不写等于不设防**），结果以工具结果回到派活者。调用形状与回传链路见 `references/handoff.md`。
- 数据靠 SharedRecord：`output.record` 产出，`inputs` 显式声明消费；名字是自由字符串，拼错在**加载期**报"没有生产者"。
- 无依赖的 call 自动并行，有依赖的自动串行。
- **判定有两个位置，按消费方选**：改变"下一个执行者是谁"用 `call.type: classify` + `on_proceed.from_record`；只是改变"这一轮怎么做"用 `Judge` 工具。工具结果到不了 flow，所以路由判断必须在流程里。
- **决定下一个执行者的两种写法**：固定列表 `on_proceed: [code, review]`，或按 record 的 `verdict` 选 `routes`（未命中走 `default`，必填）。
- **工具的模型有两种来源**：从模型目录取（`Image` 要目录里有 `type: image` 的模型）与自带 endpoint（`Speech` 的 TTS 不在 `/models` 里，`base_url`/`api_key` 写在 `tools.speech`）。判断标准是"这类服务会不会出现在 provider 的模型列表里"。
- **职责与派发**：职责写成可判定的动作边界（自己做 / 派给谁 / 拒绝）、派发带 record 契约与证据 gate、冲突时优先级（引擎规则 > 角色契约 > 上游任务单），写法与自检清单见 `references/roles.md`。下游"何时派我"写在 `teams/<x>.yml` 的 `goal`（`ListTeams()` 读它），调用方路由以 `ListTeams()` 为准、不要硬编码 team 表。

## 7. 参考索引

配置分四层，先分清你要改哪一层：**定义文件**（flow / team / call / agent / rules /
skills / knowledge）、**运行时参数**（`settings.json`）、**模型**（`models.json`）、
**命令行与环境变量**。下面三组按"你要做的事"分：改配置去第一组，让引擎做某事去第二组，
结果不符合预期去第三组。

**写配置**

| 你要做的事 | 读哪份 |
|---|---|
| 抄一份最小可跑的 flow / team / agent | `references/minimal.md` |
| 写 agent 的职责边界与派发契约（该不该派、怎么派、拿什么证据） | `references/roles.md` |
| 配模型：手写、目录发现、换某个 agent / 某个环境的模型 | `references/models.md` |
| 查字段名、类型、默认值、三档归属 | `references/fields.md` |
| 选内置工具、写 skill / knowledge 文件、配自唤醒 | `references/fields.md` |
| 在工具调用前后跑检查、拦住不满足条件的动作 | `references/hooks.md` |
| 配 `settings.json`：监听、日志、上限、权限、MCP / Web / IM | `references/settings.md` |
| 用配置页看当前生效的配置、改字段或模型 | `references/console.md` |

**用能力**

| 你要做的事 | 读哪份 |
|---|---|
| 把一个 Team 的活交给另一个 Team，并拿回结果 | `references/handoff.md` |
| 让 agent 生图、做判定，或把文本变成语音 | `references/tools.md` |
| 让 agent 在对话里自建 agent / team / cron / skill / rule，或改 settings 热段 | `references/define.md` |
| 主动发 IM、看生效配置、查改 cron | `heron notify send` / `heron config show` / `heron cron ls\|add\|rm`（或内置 `Notify` 工具，须在 `tools.builtin` 声明）；flag 时查 `references/operations.md` |
| 跑内置 skill 带的脚本 | `heron skill <name> <script>`，包内有什么用 `heron skill <name>` 看 |
| 改 agent / rule / skill 的正文 | `heron-prompt` skill |

**查问题**

| 你要做的事 | 读哪份 |
|---|---|
| 结果不对 / 卡住 / 报错 | `references/diagnose.md` |
| 某个症状该调哪个旋钮、代价是什么 | `references/tuning.md` |
| 找聊天记录、事件、每轮 token 与工具次数、三层产出、调用链 | `references/observe.md` |
| 启停服务、CLI 参数、校验 | `references/operations.md` |
| 旧配置字段对不上当前版本（unknown field、废弃键、冗余写法） | `references/migrate.md` |
