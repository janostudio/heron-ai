<p align="center">
  <img src="assets/icon.png" alt="Heron AI" width="200">
</p>

# Heron AI

<p align="center">
  纯 Go 实现的多 Agent 引擎 —— Flow 负责路由，Team 负责调度，Call 负责执行。<br>
  全部配置就是 <code>.agents/</code> 下的普通文件：没有数据库，不依赖外部服务。
</p>

<p align="center">
  <a href="https://github.com/janostudio/heron-ai/actions/workflows/ci.yml"><img src="https://github.com/janostudio/heron-ai/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="https://github.com/janostudio/heron-ai/releases"><img src="https://img.shields.io/github/v/release/janostudio/heron-ai?color=blue" alt="Release"></a>
  <a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/janostudio/heron-ai" alt="Go version"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-blue.svg" alt="License"></a>
</p>

<p align="center">
  <a href="README.md">English</a> · <b>中文</b>
</p>

---

**目录** —— [这是什么](#这是什么) · [快速开始](#快速开始) · [架构](#架构) · [能力](#能力) · [文档](#文档) · [开发](#开发) · [路线图](#路线图)

## 这是什么

多数 Agent 框架的起点是"一个调工具的循环"，编排层是后来加上的。Heron 反过来：
编排是主体，循环保持很小。

```text
用户消息
  → Flow            按信号路由，持有整张编排图
    → Team          调度有依赖或并行的 Call
      → Call        一次执行项：Agent / shell 命令 / webhook / classify
        → AgentTurn 唯一会调模型的地方：模型 + 工具循环
```

- **编排是数据，不是代码。** 一个 Flow 就是一份 YAML：哪个 Team 跑、收到什么、
  产出交给谁。改变流水线形状是改配置，不是重构。
- **只有三层。** Flow 路由、Team 调度 Call、Call 执行。Call 是执行项而不是第四层，
  而且只有 Agent 的回合循环会调模型。
- **一切都是文件。** 会话是 append-only JSONL（归档后压缩），状态是 Markdown，
  知识是 Markdown，Team 是目录。一次运行可以用 `jq` 读完、可以直接 diff、
  可以重放，不需要专用工具。
- **天生可分享。** `heron teams` 把一个 Team 连同它引用的 Agent、Skill、规则打成一份
  带 manifest 和依赖闭包的包 —— 永远不打包你的 `models.json`，也永远不打包知识
  （知识是私有沉淀最容易积聚的地方，没有开关可开）。
- **结论挂在证据上。** 层与层之间传的是 `SharedRecord`，不是转述：谁产的（一直追到
  那次 call）、凭什么（`basis` 指回文件与行，或者某一轮的工具调用）、哪一版，都写在
  信封里。记录只追加不删除——被推翻时发布一个 `invalidated` 版本，还在进行中的只能
  是 `pending`，下游不许把它当答案读。Flow 作用域的记录另落一份 `evidence.jsonl`，
  一次运行跑完还查得回每条结论的来源。
- **协作靠契约。** 派发关系写在配置里：什么时候派、带哪些 record、产出哪个 record、
  什么算通过。跨 agent 只走 `Team` / `ListTeams` / `Spawn` 三个工具和 Flow 的
  `can_activate`——没有 `handoffs` 字段，也没有运行时协商出来的分工，因为协商出来的
  分支没法回放。
- **引擎可以被自己改。** `Define` 让 Agent 直接写 `.agents/`（先校验再落盘，改坏不碰
  树），`heron eval` 拿用例去跑这份配置并做确定性判定（出题有内置的 `heron-eval`
  skill），`heron knowledge` 把跑过的会话沉淀回知识。改自己、量自己、记住——三个部件
  都在；把它们串成一条自动循环的那一步还没做，见 [ROADMAP](ROADMAP.md)。

## 快速开始

源码构建需要 Go 1.26+，从 npm 安装需要 Node.js 18+。

### 1. 安装

```bash
npm install -g @jjworks/heron-ai
heron --version
```

二进制正常情况下由对应平台的 npm 包（`@jjworks/heron-ai-<platform>`）提供，
安装只访问 npm registry。`install.js` 保留了一条 GitHub Releases 下载作为回退，
用于平台包缺失的场合（`--no-optional`，或镜像还没同步到该版本）。

源码构建：

```bash
git clone git@github.com:janostudio/heron-ai.git
cd heron-ai
go build -o bin/heron ./cmd/server/
```

### 2. 脚手架出一个工作区

```bash
heron init my-agent      # 写 5 个预置文件：flows/default.yml、teams/help.yml、
                         # agents/help/AGENT.md、knowledge/index.md、settings.json
cd my-agent
```

在终端里 `heron init` 是交互式的：确认工作区目录（回车用当前目录）后写出这份预置，接着询问
是否配置模型——选协议、确认 `base_url`、填模型名和 API Key，直接把 `.agents/models.json`
写好（API Key 回车则引用 `${OPENAI_API_KEY}` / `${ANTHROPIC_API_KEY}`）。已有的
`models.json` 不会被动；非交互环境（管道、CI）或加 `--yes` 时只写预置并打印手动配置示例。

`models.json` 的模型地址和 key 属于你的环境，所以也可以自己写——写一条模型就够了。

```bash
cat > .agents/models.json <<'JSON'
{
  "model": "deepseek-v4.1-flash",
  "models": [
    {
      "id": "deepseek-v4.1-flash",
      "name": "deepseek-v4.1-flash",
      "protocol": "openai_chat",
      "base_url": "https://api.deepseek.com/v1",
      "api_key": "${DEEPSEEK_API_KEY}"
    }
  ]
}
JSON
```

`model` 按 `name` 选默认模型；留空则取第一条。`api_key` 支持 `${ENV_VAR}` 展开；
整段省略时按协议读约定的环境变量（`OPENAI_API_KEY` / `ANTHROPIC_API_KEY`）。
一个厂商的 key 不会被借给另一个厂商：`${VAR}` 展开为空时按未设置处理，直接以
「API key ... is not set」失败，而不是静默回退。

### 3. 跑起来

```bash
export DEEPSEEK_API_KEY=<your-key>
heron --serve           # HTTP 服务 + 内置 Web UI：http://127.0.0.1:8080
```

不用传 `--flow` 也不用传 `--port`：服务从当前目录读 `.agents/flows/default.yml`，监听
`127.0.0.1:8080`，只需第 2 步那一条模型。绑非回环 `--host` 时还必须带 `--auth-token` 或
`HERON_SERVE_TOKEN`。

其它入口，按需选用：

```bash
heron --check-config    # 可选：只加载与校验，不建模型客户端、不开会话、不花 token
heron                   # 交互式 TUI
heron --prompt "你好"    # 跑一轮就退出
```

`--check-config` 跑真实加载器，打印每个 Team 绑定解析出的 lifecycle，并把不认识的
settings 键连同最近的合法名一起报出来。退出码 0 表示配置合法。

不想用脚手架、要手写这些文件也可以 —— 结构与内容见
[docs/getting-started.md](docs/getting-started.md)。

## 架构

```mermaid
flowchart LR
    Flow["Flow<br/>信号路由"] --> Team["Team<br/>调度 Call"]
    Team --> A["Call：Agent"]
    Team --> C["Call：Command"]
    Team --> W["Call：Webhook"]
    Team --> K["Call：Classify"]
    A --> Turn["AgentTurn<br/>模型 + 工具循环"]
    Team -.->|SharedRecord| Flow
```

| 层 | 职责 | 会调模型吗 |
|---|---|---|
| **Flow** | 编排图：入口 Team、Team 绑定、信号路由 | 不会 |
| **Team** | 调度有依赖或并行的 Call，持有本轮的 record | 不会 |
| **Call** | 一个执行项 —— Agent、Command、Webhook 或 Classify | 取决于类型 |
| **AgentTurn** | 一个 Agent 的模型 + 工具循环 | **会** |

**Classify** 不是 agent call：它让决策模型回答几个带类型的问题，把判定写进一条 record
供 Flow 分支，因此不生成任何正文，也不会有散文流到用户面前。

Agent call 产出的信号与作用：

| 信号 | 作用 |
|---|---|
| `continue` | 进入下一步编排 |
| `wait_input` | 与 `continue` 相同 —— 等用户就是本轮结束，不是一条独立路由 |
| `goal_achieved` | 与 `continue` 相同 |
| `goal_failed` / `goal_impossible` | 本轮以失败结束 |

一轮结束后会话始终可续：失败只体现在那一轮的结果上，不会把会话变成死会话。

```text
.agents/
├── flows/         # Flow 定义（YAML）
├── teams/         # Team 定义（YAML）
├── agents/        # <id>/AGENT.md + knowledge/ + rules/
├── skills/        # SKILL.md + scripts/ + references/
├── knowledge/     # 知识库（Markdown）
├── rules/         # 全局规则
├── _teams/        # 已安装的 Team 包（由 `heron teams` 管理）
├── models.json    # 模型注册表
├── settings.json  # 引擎行为配置（可选）
└── data/          # 运行数据：sessions/、logs/（不要提交）
```

`settings.json` 可选，承载日志策略、runtime 安全上限、`WebSearch` / `WebFetch` 的
数据源、MCP 服务、额外的 Bash 策略短语，以及注入子进程的环境变量。已经没有任何代码
读取的配置段在
[docs/configuration/settings.md](docs/configuration/settings.md#inert-sections) 里
明确列出——免得有人去调一个不起作用的开关。

包结构、完整数据模型、每类事实落在磁盘哪里，见
[docs/architecture.md](docs/architecture.md)。

## 能力

| 能力 | 实现方式 |
|---|---|
| **编排** | `Flow → Team → Call → AgentTurn`，信号路由，层间用带类型的 record 传递数据，并行 Call 与 `depends_on`，`isolated` 生命周期 |
| **Agent** | Persona、按 agent 授权的工具面、Skill、Knowledge、Rules、Hooks、结构化输出、HITL 审批。跨 agent 委派走 `Team` / `ListTeams` / `Spawn` 工具与 Flow 的 `can_activate` —— 没有 `handoffs` 字段 |
| **工具** | 21 个常规内置、5 个条件可见、1 个显式开启 —— 清单见[下文](#内置工具) —— 另支持自定义工具与 MCP server |
| **运行方式** | 带 SSE 与内置 Web UI 的 HTTP server（`--serve`）· TUI · `--prompt` 单轮 · stdin/stdout 常驻 JSON-RPC · IM 接入（`--im`，飞书 / 企业微信）· `stream-json` 客户端 |
| **Team 包** | `heron teams` 列出已安装的包；`add` / `remove` / `export` 负责安装、卸载、导出，带 manifest、依赖闭包与脚本复核 |
| **知识** | `heron knowledge` 把已结束的会话提炼成 Markdown 条目，`gc` 按 `ExpiresAt` 归档。检索是 agentic search：模型用 `Read` / `Grep` / `Glob` 自己找，引擎不预置索引、不注入正文 |
| **内置 Skill** | `heron skill` 读取并运行编译进二进制的 Skill；不往工作区里装任何东西 |
| **多媒体** | HTTP 与 CLI 都接受图片 / 文件内容块 |
| **存储** | `.agents/data/sessions/<id>/{flow,team,agent}.jsonl`，Flow 作用域 record 发布后另有 `evidence.jsonl`（append-only，含 `kind` / `name` / `basis`）。归档会话的日志保持 gzip 存放，读取时透明解压 |
| **可观测** | `GET /metrics`（Prometheus 文本）报告回合开始 / 结束 / 进行中，以及唤醒触发 / 重排 / 待执行 —— 数值是本进程的，重启归零；`GET /api/health` 报告就绪状态，与 `/api/` 下其余路由一样需要 bearer token |

### 内置工具

工具要同时编译进二进制、并在 agent 的 `tools.builtin` 里声明，才会出现在模型面前。分三组：

**常规可用**（21 个）

`Read` · `Write` · `Bash` · `Grep` · `Glob` · `CodeNav` · `WebSearch` · `WebFetch` ·
`AskUserQuestion` · `TodoWrite` · `TodoRead` · `Spawn` · `Collect` · `ListTeams` ·
`Team` · `TeamSession` · `State` · `Config` · `Record` · `Logs` · `Define`

**条件可见**（5 个）

| 工具 | 打开条件 |
|---|---|
| `ScheduleWakeup` / `CancelWakeup` | 仅 `--serve` —— 唯一一种进程活得比回合长的模式 |
| `Image` / `Judge` / `Speech` | `settings.json` 里对应段开启 **且** 模型目录里有可用模型 |

**显式开启**（1 个）

| 工具 | 打开条件 |
|---|---|
| `REPL` | `settings.json` 的 `tools.repl.enabled`。程序本身没有独立权限设置：每一步都走 runtime 的 `permissions` 段，需要审批的一步会让整轮挂起 |

声明一个 registry 不认识的名字不会生效，加载期也不会报错。逐个工具的参数、以及把工具挪进
REPL 程序里的 `tools.direct` 写法，见 [docs/configuration/agent.md](docs/configuration/agent.md)。

## 文档

从 [docs/INDEX.md](docs/INDEX.md) 进 —— 它按"你要做什么"分流，并标注每篇的语言。

| 我想… | 读这篇 |
|---|---|
| 从零跑通一个能对话的 Agent | [快速开始](docs/getting-started.md) |
| 搞清分层、包结构、数据落在哪 | [架构](docs/architecture.md) |
| 配某个具体文件 | [配置总览](docs/CONFIGURATION.md) → [`AGENT.md`](docs/configuration/agent.md) · [Flow](docs/configuration/flow.md) · [Team](docs/configuration/team.md) · [`settings.json`](docs/configuration/settings.md) |
| 跑 HTTP server，或用 CLI / TUI / JSON-RPC / IM | [CLI 命令](docs/CLI.md) |
| 知道一次回合到底发给模型什么 | [上下文管理](docs/context-management.md) |
| 发图片和文件 | [多媒体输入](docs/MULTIMEDIA-INPUT.md) |
| 打包与安装一个 Team | [Team 分享](docs/generic-engine/30-team-sharing.md) |
| 排查一次没按预期跑的会话 | [运行排查](builtin/skills/heron-ai-config/SKILL.md) |

[`examples/`](examples/) 下每个目录都是一份完整的 `.agents/` 树，可以整目录复制当起点
—— [simple-qa](examples/simple-qa/)、[code-review](examples/code-review/)、
[blog-writer](examples/blog-writer/)、[novel-rp](examples/novel-rp/)。CI 会用真实
加载器逐个加载，哪个示例改坏了就构建失败，不会悄悄过期。模型与 key 属于使用方本地
环境，不随示例分发；见 [examples/README.md](examples/README.md)。

## 开发

```bash
go build ./...
go test ./...
golangci-lint run     # 配置见 .golangci.yml
```

改到文档时多跑一条：

```bash
python3 scripts/check-docs-links.py --verbose
```

CI 在每次 push 与 PR 上跑构建、文档链接检查、带 `-race` 的全量测试和 golangci-lint。
协作流程见 [CONTRIBUTING.md](CONTRIBUTING.md)；Web UI 的浏览器回归用例在 `web-e2e/`。

## 路线图

见 [ROADMAP.md](ROADMAP.md)。一句话版本：编排内核已完成，剩下的是扩展运行时
（Lua / WASM）、可浏览的文档站点、把 `internal/eval` 的事实派生接到 CLI / TUI，以及把
「出题 → 改配置 → 同题复测」接成一条自动循环。

蜂群式的对等协作（swarm）不在当前模型里：调度仍然是 `Flow → Team → Call` 的层级结构，
派给谁写在配置里，没有运行时自组织。要往那个方向走得先换调度模型，不是加一个字段，
所以它在 ROADMAP 的「远期」。

## 许可证

MIT —— 详见 [LICENSE](LICENSE)
