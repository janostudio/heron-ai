# settings.json：运行时参数

`.agents/settings.json` 可选，缺文件即全默认。它管的不是"某个 agent 长什么样"
（那是 `AGENT.md`），而是**这台机器怎么跑**：监听在哪、日志写哪、上限多少、
权限多严、连哪些外部服务。

和 `fields.md` 的分工：**定义文件**（flow / team / call / agent / rules）看
`fields.md`，**运行时参数**看这一份。模型配置在 `models.json`，见 `models.md`。

## 段的清单

（排列按"先看安全边界、再看调优项"：`permission_mode` 与 `permissions` 被提到前面。）

| 段 | 管什么 | 缺省 |
|---|---|---|
| `server` | HTTP 监听地址、token、默认 flow、随父进程退出 | 全默认 |
| `logging` | 日志级别、目录、切分与保留 | 全默认 |
| `runtime` | 编排与并发的硬上限 | 全默认 |
| `permission_mode` | 运行时审批模式：`default` 保留内置底线 / `bypass` 跳过所有审批 | `default` |
| `permissions` | `Bash` / `Write` / `WebSearch` / `WebFetch` 的审批姿态 | 全 `allow` |
| `tools.restricted_bash_phrases` | 额外需要审批的命令片段 | 内置若干条 |
| `tools.bash` | Bash 工具的默认预算 | 宽松兜底（30 分钟 / 2 分钟让出 / 1 分钟轮询） |
| `tools.repl` | REPL 程序编排 | 关 |
| `tools.image` / `judge` / `speech` | 三个可选能力工具 | 全关，见 `tools.md` |
| `web` | `WebSearch` / `WebFetch` 的数据源 | `duckduckgo`（免 key） |
| `mcp` | MCP server 列表 | 空 |
| `knowledge` | 知识自动学习的摘要模型 | 默认模型 |
| `env` | 注入子进程的环境变量 | 空 |
| `agents` | 按 agent 名覆盖 `AGENT.md` | 空 |
| `im` | IM bot 实例（企业微信 / 飞书） | 空 |

命令行的同名 flag 覆盖这里的值，**不是反过来**。优先级一律是
`flag > settings.json > 内置默认`。

## server

```json
{
  "server": {
    "host": "127.0.0.1",
    "port": 8080,
    "token": "${HERON_SERVE_TOKEN}",
    "flow": ".agents/flows/default.yml",
    "exit_with_parent": true
  }
}
```

| 字段 | 默认 | 说明 |
|---|---|---|
| `host` | `127.0.0.1` | `--host` 覆盖。**非 loopback 且没有 token 时启动即拒绝** |
| `port` | `8080` | `--port` 覆盖 |
| `token` | 空 | Bearer token，支持 `${ENV_VAR}`（**别把长期令牌写进文件**）。优先级 `--auth-token` > `server.token` > `HERON_SERVE_TOKEN`；引用的变量为空时等于没配 token |
| `flow` | 空 | `--flow` 未给时用它；再缺就找 `.agents/flows/default.yml` / `.yaml` |
| `exit_with_parent` | `false` | 被 supervisor 拉起时写 `true`，父进程死则自己退出 |

写进配置的价值是"同一份工作区的监听参数是稳定的"：日常启动不必每次重复
`--port`，临时换端口仍可用 flag 覆盖。

## logging

| 字段 | 默认 | 说明 |
|---|---|---|
| `level` | `info` | `--log-level` 覆盖；`debug` 才有 `model request usage` 之类的细节 |
| `dir` | `.agents/data/logs` | 日志与轮转文件位置 |
| `max_file_size` | `50MB` | 单文件上限，人类可读写法（`10MB` / `1GB`） |
| `max_backups` | `0` | 每天保留几个轮转文件；`0` = 不限 |
| `retention_days` | `7` | 超过天数的文件被清理；**负值关闭清理** |
| `output` | —— | **写了不生效**，当前没有消费者；日志只写文件 |

要排查"为什么模型调不通"先把 `level` 调 `debug`，跑一轮再调回来：`debug` 的日志
体积按轮次线性增长。

## runtime

七个上限，全是**防跑飞的兜底**，不是编排旋钮。正常编排的计数远低于它们。

| 字段 | 默认 | 窗口 |
|---|---|---|
| `max_team_turns` | 100 | 每个 FlowTurn 内跑几个 TeamTurn |
| `max_calls_per_team_turn` | 100 | 每个 TeamTurn 内跑几个 Call |
| `max_agent_rounds` | 200 | agent 定义没写 `loop.max_rounds` 时的默认轮次上限 |
| `max_parallel` | 20 | 同时并行度：并行 Team / 并行 Call / 并行工具共用；超出的顺延到下一批，不丢弃 |
| `max_coordinate_retries` | 20 | 一个 Team 在一个 FlowTurn 内把决定交回激活者的次数；超了跳过该路由，不判失败 |
| `max_active_team_sessions` | 100 | `isolated` 实例上限，未关闭的实例一直占配额 |
| `max_task_context_depth` | 10 | `isolated` 任务的嵌套深度 |

`max_parallel` 写 `<= 0` 或省略都会取默认值，不存在"设成 0 表示不限制"。
什么时候才动这些值见 `tuning.md` §6。

## permission_mode

```json
{ "permission_mode": "bypass" }
```

| 取值 | 行为 |
|---|---|
| `default`（缺省） | `permissions` 姿态生效；内置安全底线（`rm -rf` / `sudo` / `shutdown` / `mkfs` / `git reset --hard`、写 `.env*`）仍然要求审批 |
| `bypass` | 跳过所有审批：内置底线、`permissions` 的 `ask`、`tools.restricted_bash_phrases` 都不再询问；显式 `deny` 仍拒绝 |

- 顶层键，与 `permissions` 平级。**冷配置**：启动时读一次，需重启；`update_settings` 不接受，热重载也不会改变启动时的 mode。
- `--check-config` 会拒绝 `default` / `bypass` 之外的值；未知值在运行时归一化为 `default`，不会静默放开。
- `bypass` 只表示不再弹审批，不提供文件或网络隔离。

## permissions

```json
{ "permissions": { "bash": "ask", "write": "allow", "websearch": "allow", "webfetch": "deny" } }
```

| 字段 | 取值 | 缺省 |
|---|---|---|
| `bash` / `write` / `websearch` / `webfetch` | `allow` / `ask` / `deny` | `allow` |

- 字段名就是工具名，不覆盖只读工具（`Read` / `Grep` / `Glob` / `CodeNav`）。
- **全局**：这个运行时里的所有 Flow / Agent 都继承，不能按 agent 单独放宽。
- 内置底线默认生效（受限 shell 短语、写 `.env` 之类），`restricted_bash_phrases` 只能加；要全局跳过审批，用顶层 `permission_mode: "bypass"`（运维冷配置，需重启，`update_settings` 不接受）。`bypass` 会跳过内置底线、`ask` 和 `restricted_bash_phrases`，但不覆盖显式 `deny`。
- `REPL` 没有单独的权限配置：程序内某一步命中 `ask` 就地暂停（回合进 `waiting_approval`），
  批准后重放已完成步骤、从该步继续。
- `ask` 需要有人能答：无人值守的常驻服务、Spawn 出来的子 agent 没有应答方，会一直挂起。

## tools

工具段下的子段，各自独立开关：

| 子段 | 字段 | 说明 |
|---|---|---|
| `restricted_bash_phrases` | 数组 | 额外需要审批的命令片段。按 shell 命令分词匹配：`grep "rm -rf"`、引号内或 heredoc 里的数据不算命中；`bash -c "rm -rf …"`、命令替换、续行会命中。`permission_mode: "bypass"` 时整条跳过 |
| `bash` | `timeout_ms`(1800000) / `yield_time_ms`(120000) / `poll_timeout_ms`(60000) | Bash 的三项默认预算。默认给得宽松：引擎不知道业务的合理时长；已知业务耗时更短就自己写小值 |
| `repl` | `enabled` / `timeout_ms`(300000，上限 1800000) / `max_steps`(200) / `max_output_bytes`(16384) / `catalog_budget`(8000) | REPL 程序编排；`enabled` 为 `false` 时只关掉 `REPL` 工具本身，直连的内置工具不受影响 |
| `image` / `judge` | `enabled` / `model` / `size` / `noul_threshold` 等 | 需要模型目录里有对应 `type` 的条目，见 `tools.md` |
| `speech` | `enabled` / `provider` / `base_url` / `api_key` / `model` / `voice` / `format` / `speed` / `instructions` / `timeout_ms` | 自带 endpoint，不依赖模型目录 |

`speech` 的默认值按 provider 分：`provider` 默认 `openai`，`base_url` 随之默认
`https://api.openai.com/v1`，`voice` 默认 `alloy`，`model` **没有默认值**（各网关命名不同，
猜一个会在首次调用 404）；`elevenlabs` 的 `base_url` 默认 `https://api.elevenlabs.io/v1`，
`model` 默认 `eleven_v4`。两者都是 `format` 默认 `mp3`、`timeout_ms` 默认 60000。

## web

`WebSearch` / `WebFetch` 的数据源，**全局**共享，不在 agent 上配。

| 字段 | 默认 | 说明 |
|---|---|---|
| `provider` | `duckduckgo` | `duckduckgo` / `brave` / `tavily` / `tinyfish`；空 = 默认 |
| `api_key` | 空 | 也接受 `${ENV_VAR}`；`duckduckgo` 免 key |
| `search.url` / `search.max_results` / `search.location` / `search.language` / `search.timeout_ms` | provider 内置 | 逐项覆盖搜索端点与结果数 |
| `fetch.provider` / `fetch.url` / `fetch.format` / `fetch.timeout_ms` | 跟随 `provider` | `fetch.format` 非法值不静默纠正，留给工具层报错 |

`duckduckgo` 是 Instant Answer API 而非网页搜索，**没有 fetch**；需要抓网页就把
`fetch.provider` 单独指到支持 fetch 的 provider。只写 `api_key` 不会切换 provider。

## mcp

数组，每项一个 server：

| 字段 | 必填 | 说明 |
|---|---|---|
| `name` | 是 | 工具名前缀，agent 用 `tools.mcp: [<name>]` 引用 |
| `transport` | 是 | `stdio` / `http`；`sse` 明确不支持（会提示改用 streamable HTTP） |
| `command` + `args` | `stdio` | 启动命令 |
| `url` + `headers` | `http` | 端点与鉴权头 |
| `env` | 否 | 传给子进程的环境变量 |
| `timeout_ms` | 否 | 该 server 单次 `tools/call` 的墙钟上限；不写 = 30 分钟宽松兜底 |
| `yield_time_ms` | 否 | 同步等多久后把仍在跑的调用移交后台任务并回任务句柄；不写 = 120000（2 分钟），负值 = 不让出 |
| `idle_timeout_ms` | 否 | 无响应且无进度通知多久判卡住并取消；不写 = 不启用（只按 `timeout_ms`） |

运行中的 `tools/call` 若收到 server 的 `notifications/progress` 会记一条
`mcp tool progress` 日志（server/tool/progress/message）；超过 `yield_time_ms`
仍在跑的调用转成持久后台任务，模型拿到任务句柄后用 `Collect(handles=[id],
wait_ms=...)` 取结果；让出窗口内完成的调用直接返回结果。声明了 MCP 工具的 agent
会自动获得 `Collect`。

这几点都在**建连时**才校验，不是加载期：`transport` 不认识、`stdio` 没有
`command`、`http` 没有 `url`，报错形如
`mcp server "x": transport "http" requires a url`。所以 `--check-config` 通过
不代表 MCP 能连上，要看启动日志。

## knowledge

| 字段 | 默认 | 说明 |
|---|---|---|
| `summary_model` | 空 | 知识自动学习用的摘要模型（`models.json` 里的 profile `name`）；空 = 默认模型 |
| `prompt` | 空 | 内联的 learn 总结提示词；非空时优先于 `prompt_file` 与内置默认 |
| `prompt_file` | 空 | 工作区相对路径，文件内容作为 learn 总结提示词；每次 learn 读取，缺失或空白令 learn 失败 |
| `extraction_rules` | `auto` | per-scope 提取规则：`auto`（默认，空值同 `auto`）自动编译并生效；`off` 不读不编译 |

## env

```json
{ "env": { "REPO_ROOT": "../repos", "CACHE_DIR": "/tmp/cache" } }
```

注入子进程（`Bash`、MCP、command call）的环境变量。**每个值都会被解析成绝对路径**：
相对值按工作区根拼接，空值保持空。所以它适合放路径锚点，不适合放普通字符串——
把一个 `mode=fast` 放进来会变成一个奇怪的路径。

## agents

按 agent 名覆盖 `AGENT.md`，不必改文件：

```json
{ "agents": { "*": { "loop": { "max_rounds": 120 } }, "reviewer": { "tools": { "builtin": ["Read", "Grep"] } } } }
```

- `"*"` 是全体基线，具名条目在它之后覆盖。
- 合并是**字段级**：对象递归合并，**数组整体替换**（`tools.builtin` 要写全），
  `null` 删除该键。
- 能覆盖 `model` / `tools` / `skills` / `rules` / `knowledge` / `loop` / `context` /
  `budget` / `completion` / `hitl` / `hooks` / `workspace`（与 `AGENT.md` 同构）。
- 写一个不存在的 agent 名 → 报错
  `.agents/settings.json: agents.<name> overrides an unknown agent`（写错名字不会被悄悄忽略）；
  `name` 不许改，改名要改 `AGENT.md`。
- 覆盖不了引擎内建的 agent（`meta`）：那需要工作区里放同名文件。

## im

数组，每项一个 bot 实例。**写了这段就等于开了接入**：任何 `heron --serve` 启动都会
读出全部实例并连上，`--im` 只用于筛选（`--im all` 等同默认，`--im wecom` 只连一个平台）。
单独给 `--im` 而不给 `--serve` 时只跑 IM、不监听端口。两种模式共用同一个 runtime，
HTTP 与 IM 看到的是同一批会话。

```json
{
  "im": [
    {
      "platform": "wecom",
      "credentials": { "bot_id": "${WECOM_BOT_ID}", "bot_secret": "${WECOM_BOT_SECRET}" },
      "allow": ["zhangsan", "chat_id_1"]
    }
  ]
}
```

| 字段 | 必填 | 说明 |
|---|---|---|
| `platform` | 是 | `wecom` / `feishu`。写未编入本二进制的平台 → 启动期报错并列出可用值 |
| `credentials` | 是 | 凭证按平台取：`wecom` 要 `bot_id` + `bot_secret`，`feishu` 要 `app_id` + `app_secret`。值支持 `${ENV_VAR}`，在加载时展开 |
| `allow` | 是 | 白名单：**用户 id 或会话 id 任一命中即放行**，`*` 全放行。空数组会被**拒绝加载**，不是"谁都不放行" |
| `show_thinking` | 否 | 语义是"过程中是否展示动作轨迹"，`null` 按 `true`。`false` 时受理后开的占位消息不再随工具步骤与模型轮次刷新，只在回合结束时写入终态结果 |

加载期校验（都由 `LoadIMSettings` + `ValidateIMSettings` 报出，错误带下标）：

| 报错 | 原因 |
|---|---|
| `im[0]: platform is required` | 没写 `platform` |
| `im[1]: unknown platform "slack" (available: feishu, wecom)` | 平台名不对或未编入本二进制 |
| `im[0]: credentials are required` | `credentials` 为空 |
| `im[0]: allow is required (an empty list would admit nobody, and is rejected rather than silently ignored)` | `allow` 为空数组 |
| `im[1]: duplicates im[0] (same platform and credentials); one bot may only appear once` | 同一个 bot 配了两次 |

校验在**每次加载这段的启动**里跑（`--serve` 也算，因为实例就是在那里挂上的）。校验不过会
让 `--serve` 在监听之后直接退出，错误走 stderr。

`im` 段**缺失或为空**是另一回事：`--serve` 照常起、只是不挂 IM；单独 `--im all` 而
`im` 段为空才启动失败：`No IM instance selected (available platforms: feishu, wecom)`
——那行里的平台名就是本二进制编进去的全部平台。

每个挂上的实例在执行日志里留一行 `msg="im: instance active"`，带 `platform`、
`instance`（平台 + 凭证算出的摘要，也是去重判据）与 `allow_entries`（白名单条数）。
上线没反应时先看这一行的 `allow_entries` 是不是 0，再看 `allow` 里写的是不是那个人的 id。

## 起手配置

新工作区什么都不写就能跑（`logging` / `runtime` / `permissions` 全默认）。要写，
按这个顺序加，一条一条验证：

```json
{
  "server": { "port": 8080, "token": "${HERON_SERVE_TOKEN}" },
  "logging": { "level": "info" },
  "permissions": { "bash": "ask" }
}
```

- `server`：只在需要固定端口或对外暴露时写。
- `logging`：只在排查时临时调 `debug`。
- `permissions`：**这是安全边界，按机器来定**，不要因为"跑着麻烦"就全 `allow`。
- `permission_mode`：只有确认整台机器上允许无人值守执行任何命令时才写 `bypass`（需重启）。
- `runtime` / `tools.repl` / `web` / `mcp` / `im` / `agents`：按需，不写就不存在。

## 写了也不生效的键

| 键 | 现状 |
|---|---|
| `logging.output` | 没有消费者，日志只写文件 |
| `paths.data` | 数据目录固定 `.agents/data/` |
| `agent`（单数） | 没有这个段；覆盖 agent 定义用 `agents`，默认轮次上限在 `runtime.max_agent_rounds` |
| `observability` | 没有这个段 |
