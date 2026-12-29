# Define 工具：Agent 自建 Agent / Team / 定时任务 / Skill / Rule，并改 settings 热段

## 它是什么

`Define` 是内置工具，让一个正在运行的 Agent **在对话中**创建或修改
Agent / Team 定义、定时任务（cron）、skill、rule，以及 `settings.json` 的热段。调用一次 = 写文件 + 校验 + 发布到运行中的引擎。
文件工具对这些路径的写入会被拒绝并指向对应的 `Define` action。

没有 `Define` 时，扩展编排只能靠人改 `.agents/` 再重启；有了它，Agent
可以在解决一个具体问题的过程中，把「我需要的那个角色/那条流水线」写成
定义，下一轮就用上。

## 前置：必须声明才可见

`Define` **不是默认工具**，Agent 必须在 `AGENT.md` 里显式声明：

```yaml
tools:
  builtin:
    - Read
    - Define
```

三条链路缺一不可，任一条缺失的表现都是「模型从不知道有这个工具」：

1. 引擎启动时把工具注册进工具注册表（内置，恒真）；
2. 引擎内置的 schema 表里有 `Define`（内置，恒真）；
3. **`AGENT.md` 的 `tools.builtin` 里有 `Define`**（配置方负责）。

第 3 条同时决定「模型是否被提供该工具」和「调用是否被允许执行」：
未声明的调用会被运行时的允许清单拦掉，报
`tool is not allowed for this Agent`。

## 参数

| 参数 | 必填 | 说明 |
|---|---|---|
| `action` | 是 | `create_agent`、`create_team`、`create_cron`、`create_skill`、`create_rule` 或 `update_settings` |
| `spec` | 是 | 定义内容，形状见下 |
| `mode` | 否 | `create`（默认）或 `upsert` |
| `template` | 否 | 内置模板名：`agent.generic` / `team.sequential` / `team.fanout` |

### `action=create_agent` 的 spec

```yaml
name: reviewer                     # 必填（也可写 id）
persona:
  role: "代码审查员"
  goal: "找出真实缺陷并给出可执行修复建议"
  backstory: "..."
model:
  model: gpt-4o-mini                   # 省略则继承 models.json
tools:
  builtin: [Read, Grep, Glob]
skills: [code-review]
knowledge: [review-guide]
rules: [privacy]
loop: { max_rounds: 14 }
hitl: { enabled: true }
body: |                            # 正文 = System Prompt
  你是代码审查员……
```

**`create_agent` 只写 Agent 定义，不做别的事**——不加入任何 Team、
不绑定进 Flow。这样产生的 Agent 是**合法但永不被调度**的。
必须再用 `create_team` 在 `spec.calls` 里引用它（并给 `spec.bind`），
它才会进编排图。

`mode=upsert` 时，只想改正文里的一处/几处，用 `body_edits` 代替整段 `body`：

```yaml
name: reviewer
body_edits:
  - old_text: "旧的句子"
    new_text: "新的句子"
```

每条 `old_text` 在**应用那一刻**的正文里必须恰好出现一次：0 次或多次都报错、
不写盘；按列表顺序应用，后一条可以修改前一条刚写进去的文本。`body_edits`
只能用于已存在的 Agent，且不能与 `spec.body` 同时给。

### `action=create_team` 的 spec

```yaml
id: qa_team                        # 必填（也可写 name）
goal: "回答用户问题并给出依据"
state: { enabled: true, max_items: 20 }
calls:
  answer:
    type: agent
    agent: assistant               # 树里没有会自动创建
    responsibility: "理解诉求并答复"
    inputs: { user_message: true }
    output: { record: Answer }
agent_specs:                       # 与 team 一并创建的 agent 定义
  assistant: { persona: { role: "助手" }, body: "你是一个简洁的助手。" }
bind:                              # 绑定进当前 flow（省略则不绑定）
  key: qa
```

`create_team` 一次调用可能落三类文件：Team 定义、`calls` 里引用但树里
不存在的 Agent 定义、当前 Flow 里的绑定。**合并成一次调用是刻意的**：
一个引用了不存在 Agent 的 Team 是加载不通过的树，拆成多次调用会让树在
中间态坏掉。

`spec.bind` 决定新 Team 是否可路由：

| `bind` 字段 | 含义 |
|---|---|
| `key` | 在 Flow 里的局部名（必填，不能与已有绑定重复；也可用 `bind_key`） |
| `can_activate` | 本绑定能派给哪些 Team。任何 Team 都可以声明；不声明则不设边界（Flow 里任意 Team 都收得到派发），见 `handoff.md` |
| `depends_on` | 前置 Team |
| `inputs` | 输入声明 |
| `on_proceed` | 结束后的固定路由 |

> **`bind` 没有 `lifecycle` 键**：Define 建不出 `isolated` 绑定（写了也会被忽略，
> 最终是 `shared`）。确实需要 `isolated`，只能手写 flow 文件——而且它要求同时声明
> `inputs.user_message: true`，否则加载期报错。
>
> `bind.inputs` 与 `spec.calls.<name>.inputs` 是两层：`user_message: true` 在两层各要写一次。只写 `bind.inputs` 时 team 层拿得到派发文本，但 call 的 agent 拿到空输入；只写 call 一侧时 classify 路径报 `state_from "user_message" resolved to an empty input`。

### `action=create_cron` 的 spec

写一条定时任务到 `.agents/crons/<id>.yml`，由引擎调度器按计划在该任务的独立会话里起一轮：

```yaml
id: daily-review                   # 可选；省略自动生成 cron-<时间>；写了必须与文件名一致
expr: "0 0 8 * * *"                # 必填，6 段：秒 分 时 日 月 周，最小粒度 1 秒
prompt: "扫描过去 24 小时的会话，归纳问题并写 reports/YYYYMMDD/daily-review.md"  # 必填，每一拍的任务文本
tz: "Asia/Shanghai"                # 可选；缺省 = 宿主本地时区
team: dev-lead                     # 可选；缺省 = flow 的 entry；必须是 shared 绑定（含 meta），不能是 isolated
enabled: true                      # 可选；缺省 true；false = 先不触发
```

- `expr` 是 **6 段**（`秒 分 时 日 月 周`），**不接受 5 段简写**，也不认 `@daily` / `@every`。常见写法：
  - 每天 08:00 → `0 0 8 * * *`；工作日 09:30 → `0 30 9 * * 1-5`
  - 每小时整点 → `0 0 * * * *`；每 5 分钟 → `0 */5 * * * *`
  - 每 10 秒 → `*/10 * * * * *`；每月 1 号 00:00 → `0 0 0 1 * *`
- `prompt` 写清「做什么、范围、产出位置 / 怎么回报」；每次触发在**独立会话**里以 `origin=schedule` 起一轮，不会混入当前对话。
- `team` 省略就是 flow 的 entry；可选值为 shared binding（含内置 `meta` 这类 `user_only` 入口），`isolated` 绑定会被拒绝。
- `mode=upsert` + `spec.id`（或 `name`）可修改已存在的 cron：只改 spec 里给出的字段（`expr` / `prompt` / `tz` / `team` / `enabled`），其余保留。
- 没有删除 action：停用用 `enabled: false`；彻底删除需人工删 `.agents/crons/<id>.yml` 并 reload / 重启。
- 与 `ScheduleWakeup` 的分工：`ScheduleWakeup` 是当前会话里的一次性 / 短周期自唤醒；**长期周期任务用 `create_cron`**，它持久、可在配置页「定时」tab 查看 / 编辑 / 启停。

### `action=create_skill` 的 spec

写 `.agents/skills/<name>/SKILL.md`。`name` 必填；可选 `description`、`tools`、`allowed_tools`、`scripts`（相对 skill 目录且文件必须存在）、`body`（skill 正文）、`body_edits`（仅 upsert，语义同 agent 正文）。`files` 是 `相对 skill 目录的路径 → 文件内容` 的映射，用来一并写入 `references/*`、`scripts/*`。

### `action=create_rule` 的 spec

写 `.agents/rules/<id>.md`；设了 `spec.agent` 则写 `.agents/agents/<agent>/rules/<id>.md`。`id` 必填；可选 `content`（规则正文）、`body_edits`（仅 upsert，作用于 `content`）、`scope`（`{type: all|team|agents, teams, agents}`）、`paths`（工作区相对模式，绝对路径或格式错误会被拒绝）。

### `action=update_settings` 的 spec

`spec` 是一个补丁对象，只接受热段：`runtime`、`knowledge`、`permissions`、`agents`、`tools.restricted_bash_phrases`。对象按 key 合并，列表与标量整体替换，未提到的 key 保留；不使用 `mode`。其余段（`permission_mode`、`server`、`logging`、`web`、`mcp`、`env`、`im`、`tools.bash/image/judge/speech/repl`）需要重启，会被拒绝并提示。

## create 与 upsert

| mode | 目标已存在时 |
|---|---|
| `create`（默认） | 报错，提示改用 `upsert` |
| `upsert` | 把 spec **合并**进已有定义，未提到的字段保留 |

upsert 的合并规则（容易误判，务必记住）：

- **标量与嵌套对象按 key 深合并**：只写 `persona.role` 不会清掉
  `persona.goal`。
- **列表整体替换**：`tools.builtin`、`skills`、`knowledge`、`rules`
  都是整体替换，不是追加。想保留原值必须在 spec 里写全。
- **正文（`body`）整体替换**；只改局部用 `body_edits`（见上），不要为了改一句重发整段正文。
- **未提到的字段保留**。

没有 `patch` 模式：upsert 本身就已经是「只改给定的字段」。

## 生效时机：下一轮

定义写入后**立即**校验并发布，但**下一轮才生效**：

- 当前这一轮里已经排好的调用**不会**改指向新定义；
- 下一轮开始时，引擎从已发布的定义里重新解析，新 Agent/Team 才可见；
- 新 Team 的绑定 key 从下一轮起可被路由引用。

这个延迟是安全性质而非实现限制：它保证一次定义变更不会在读取该定义的
那一轮中途改写它。

## 失败与回滚

每次调用走一条固定的流水线：读原文件 → 在影子树里应用变更 → 用真实
配置加载器校验整棵候选树 → 提交 → 发布。因此：

- spec 不合法（字段名错、引用了不存在的 skill、绑定了重复的 key）时
  **什么都不写**，错误直接回给模型，模型可以改 spec 重试；
- 提交阶段失败会按逆序回滚已落盘的文件；
- 提交成功后重载失败不会回滚——文件是用户/模型要的，错误信息会指明
  文件路径并提示 reload 或重启。

## 串行执行

`Define` 声明的执行类别是 `serial`：并发调用会交错同一个 Flow 文件的
读-改-写，第二个调用会基于第一个已作废的快照做合并。

## 排查

| 现象 | 原因 |
|---|---|
| 模型从不调用 `Define` | `AGENT.md` 的 `tools.builtin` 里没写 `Define` |
| 调用返回 `tool is not allowed for this Agent` | 同上（允许清单拦截） |
| 调用返回 `define tool is only available inside an Agent execution context` | 不在 Agent 轮次内调用 |
| 建了 Agent 但没人调用它 | `create_agent` 不负责调度，需 `create_team` 引用 |
| `create_cron` 报 `must have 6 fields` | `expr` 写了 5 段；补上秒位（`秒 分 时 日 月 周`） |
| `create_cron` 报 `team ... lifecycle isolated` | 定时目标必须是 shared 绑定，不能是 isolated |
| upsert 后 `tools.builtin` 变少了 | 列表是整体替换，spec 里要写全 |
| `body_edits` 报 `old_text matches N times` | 要改的片段在正文里不唯一，把上下文写宽一点再试 |
| 改完当轮看不到效果 | 正常，下一轮才生效 |

验证某次调用是否真的落地，读会话日志里的 `session.tool_call.completed` 事件
（`payload.tool_name == "Define"`），并检查 `payload.effective == "next_turn"`。
