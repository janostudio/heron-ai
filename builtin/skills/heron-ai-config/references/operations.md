# 安装 / 启动 / CLI

## 安装

```bash
# 用户：npm 全局（二进制随平台包分发，版本由 release tag 注入）
npm install -g @jjworks/heron-ai
heron --version

# 开发：源码构建（Go 1.26+）
go build -o bin/heron ./cmd/server/
heron skill heron-ai-config scripts/build.sh [输出路径]   # 在仓库根跑；也可用 HERON_REPO 指定
```

内置 skill 随二进制分发，正文与脚本都在里面：`heron skill` 列出有哪些，`heron skill <name>` 列出它带了哪些文件。工作区不需要装副本，也不存在"同步"这一步——`.agents/skills/` 只放这个项目自己的 skill。

## Key

```bash
export OPENAI_API_KEY=sk-...        # openai_chat
export ANTHROPIC_API_KEY=sk-ant-... # anthropic_messages
```

或写进 `models.json` 的 `api_key`，支持 `${ENV_VAR}`；展开为空直接报 `API key ... is not set`，不回退。
Agent 的 `model.model` 写 profile 的 **`name`**，那里不做 `${}` 展开。

## 启动

```bash
heron --serve                                # HTTP + Web UI，默认 127.0.0.1:8080（推荐入口）
heron                                       # TUI
heron --prompt "..." --flow .agents/flows/default.yml    # 非交互单次
heron --session <fs_id> --prompt "接着说"                  # 续聊
heron --list                                # 列会话并选一个
heron --json-rpc                            # 常驻 JSON-RPC（供 heron-connect）
heron --im all                              # IM bot（settings.json 里全部实例）
heron --serve --im wecom                    # HTTP 与 IM 同时开，各驱动自己的会话
```

`--flow` 省略时依次找 `.agents/flows/default.yml` / `.yaml`，`--port` 省略时依次取
`settings.json` 的 `server.port`、`$PORT`、`8080`，所以项目根就是 `.agents/` 的上一级、
flow 叫 default 时 `heron --serve` 就够；`heron init` 建好工作区后也只需要再配一个模型。

`init` 把一个空目录变成能跑的工作区：

```bash
heron init [dir]          # 写 flows/default.yml + teams/help.yml + agents/help/AGENT.md
heron init --force        # 覆盖已存在的同名文件；不加则保留并报告"kept"
```

后台（PID 管理）：

```bash
heron skill heron-ai-config scripts/serve.sh start --mode http --port 8080 --flow .agents/flows/default.yml
heron skill heron-ai-config scripts/serve.sh status
heron skill heron-ai-config scripts/serve.sh stop
```

脚本要在项目根跑（heron 按 cwd 找配置）；PID 与日志默认是 cwd 的
`heron-service.pid` / `heron-service.log`，可用 `HERON_PID` / `HERON_LOG` 改。

## 关闭

`Ctrl+C` 或进程自然退出；`--serve` / `--json-rpc` 是常驻进程，用 `serve.sh stop` 或 `kill <pid>`。

## 命令速查

| 命令 | 作用 |
|---|---|
| `--check-config` | 只加载并校验定义，打印每个 Team 绑定的 lifecycle；退出码 0 = 合法 |
| `--prompt <text>` | 非交互单次 |
| `--session <id>` | 续聊指定会话 |
| `--list` | 列会话（不能与 `--session` / `--prompt` 同用） |
| `--json-rpc` | JSON-RPC 常驻（不能与 `--prompt` / `--serve` 同用） |
| `--serve --port <p>` | HTTP + 内置 Web UI |
| `--serve --host 0.0.0.0 --auth-token <t>` | 对外暴露**必须**给 token（或 `HERON_SERVE_TOKEN`），否则拒绝启动 |
| `--im all` / `--im <platform>` | `settings.json` 里配了 `im` 段，`--serve` 启动时就会连上——`--im` 是**筛选**而不是开关：`all` 等同默认，`<platform>`（`wecom` / `feishu`）只连一个。不给 `--serve` 时它单独跑 IM、不监听端口 |
| `--session <id> --approve <approval_id>` | 替已挂起的会话批准一次审批；`--deny` 是拒绝。两者互斥，且不能与 `--prompt` 同用 |
| `--version` | 版本（含平台与 commit） |
| `init [dir]` | 生成最小可跑工作区（`--force` 覆盖同名文件） |
| `teams` | 列全部 Team（`teams/*.yml` 与已装包 `_teams/<scope>/`），带 VERSION / STATUS |
| `teams add <source> [--dry-run]` | 装 Team 包；`--dry-run` 只解析不写入 |
| `teams remove <name> [--keep-agents]` | 卸包；`--keep-agents` 保留 agents/skills/rules |
| `teams export <team> [-o dir] [--format tar.gz\|dir]` | 导出分享包 |
| `knowledge [<sid>]` / `knowledge gc` | 学知识 / 归档过期知识 |
| `sessions search <query> [--session <id>] [--limit N]` | 全文搜历史会话（索引在 `.agents/data/session-index/sessions.db`） |
| `sessions reindex` / `sessions delete <id> --yes` | 重建会话索引 / 删除会话 |
| `gc [--apply]` | 清理 `.agents/data` 的派生产物（checkpoint、tool-tasks、tmp 等），默认 dry-run |
| `eval check <cases>` / `eval run <cases>` / `eval results <dir>` / `eval view` | 评测题校验、运行、读结果、打开结果页（见 `heron-eval` skill） |
| `skill` / `skill <name> [script]` | 列出内置 skill / 列出其文件或运行随包脚本 |
| `notify send --platform <p> --to <chat> (--text <t> \| --stdin)` | 用 `settings.json` 的 `im[]` 凭证主动发一条 IM；`--to` 必须在该实例的 `allow` 里，`--chat-type`（`group` 默认 / `single`）与 `--instance` 可选；别与 `--im` 共用同一 bot |
| `config show [--section flow\|teams\|agents\|models\|all] [--name <n>]` | 打印本工作区生效配置快照的 JSON，与内置 `Config` 工具同构；不需要 API key |
| `cron ls [--json]` / `cron add --id <id> --expr <cron> --prompt <t> [--team] [--tz] [--disabled]` / `cron rm <id>` | 查看 / 新增 / 删除 `.agents/crons/<id>.yml`；写走 `definitions.Writer`，校验失败会回滚 |

| flag | 作用 |
|---|---|
| `--model <name>` | 覆盖 models.json 默认模型（写 profile 的 `name`） |
| `--log-level <level>` | 覆盖 `logging.level` |
| `--max-rounds <n>` | 覆盖 `loop.max_rounds`（0 = 用配置） |
| `--host` / `--auth-token` | 绑定地址 / Bearer token |
| `--exit-with-parent` | 父进程退出时自己也退出 |
| `--pprof` | 在 loopback 监听上暴露 `/debug/pprof/`（默认关） |
| `--input-format` / `--output-format stream-json` + `--server <url>` | stream-json 客户端模式连远端服务，需同时给 `--flow` |

几个坑：
- **`heron teams list` 不合法**：列表就是 `heron teams`。`teams add` 的 source 支持本地目录、
  本地归档、`https://github.com/<owner>/<repo>[#ref]`、`https://…/<pkg>.tgz`（远程只收 https，
  归档必须是 `.tgz`）；`--as` 改作用域，`--refresh` 忽略缓存，`--yes` 跳过脚本复核（等于跑别人的 shell）。
- **`knowledge` 的 flag 要写在 sid 之前**：Go flag 在第一个非 flag 参数处停止解析，
  `heron knowledge <sid> --flow x.yml` 会把 `--flow` 当第二个位置参数静默忽略。
- `--list` 与 `--check-config` 不依赖 flow 能跑通：前者在没有会话时打印「暂无会话」，
  后者不需要模型可用。
- **`notify` / `config` / `cron` 的 flag 也走 Go flag 语义**：flag 要写在子命令之后
  （`heron notify send --platform ...`），写到子命令前面不会被该子命令解析。
  `heron notify send` 与常驻的 `heron --im <platform>` 共用同一个 bot 会抢同一条长连接
  （wecom 尤其），换一个 bot 或先停 `--im`。

三个子命令的完整 flag 说明见仓库 `docs/CLI.md` 的 Notify / Config Show / Cron Commands 三节。

## 配置优先级

同名参数三处都能写，生效顺序固定是 **flag > `settings.json` > 内置默认**：

| 参数 | 链 |
|---|---|
| `host` / `port` | `--host` / `--port` > `server.host` / `server.port` > `127.0.0.1` / `8080` |
| token | `--auth-token` > `server.token` > `HERON_SERVE_TOKEN` |
| flow | `--flow` > `server.flow` > `.agents/flows/default.yml` 或 `.yaml` |
| 日志级别 | `--log-level` > `logging.level` > `info` |
| 默认模型 | `--model` > `models.json` 的 `model` |
| 轮次上限 | agent 写了 `loop.max_rounds` 用它；未写时用 `--max-rounds` > `runtime.max_agent_rounds`（默认 200） |

字段含义与默认值见 `settings.md`，模型侧见 `models.md`。

## 环境变量

| 变量 | 作用 |
|---|---|
| `HERON_SERVE_TOKEN` | `--serve` 的 Bearer token；flag 与 `server.token` 都没写时才用它 |
| `HERON_MODEL_DISCOVERY` | `off` / `false` / `0` / `disabled` 关闭模型目录发现 |
| `HERON_FEEDBACK_REPO` | Web UI 反馈按钮指向的仓库 |
| `HERON_TUI_HISTORY_FILE` | TUI 输入历史文件路径 |
| `OPENAI_API_KEY` / `ANTHROPIC_API_KEY` | 模型 key；也可写进 `models.json` 的 `api_key` |

IM 的凭证不走这些变量，写在 `settings.json` 的 `im[].credentials` 里并用 `${ENV_VAR}` 引用。

## HTTP 入口

| 路径 | 作用 |
|---|---|
| `GET /` | 内置 Web UI（会话 / 拓扑 / 对话） |
| `GET /api/health` | 健康检查（版本、commit、`pending_wakeups`、`sessions_loaded`） |
| `GET /api/sessions/{id}/topology` | 该会话的 flow 拓扑 |
| `GET /api/sessions/{id}/stream` | SSE 事件流 |
| `POST /api/sessions/{id}/turns` | 提交一轮（默认 202，`?wait=1` 同步返回） |

非 loopback 绑定必须给 token，否则**启动即拒绝**（不是先起后报）。

## 校验配置

```bash
cd <项目根>            # 必须在含 .agents/ 的目录：定义以 cwd 的 .agents 为根解析
heron --check-config
```

输出形如 `help team=help lifecycle=shared` / `flow main: 1 bindings ok (0 isolated)`。
能拦什么、拦不住什么见 `../SKILL.md` §5。校验通过后再 `--prompt "ping"` 试一轮——那一步会花 token，
但能暴露校验看不见的问题（模型名、key、MCP、工具被拒）。

运行时产物落在哪、怎么读，见 `observe.md`。这些文件是运行时产物，**勿提交**（`.gitignore` 已忽略 `.agents/data/`）。
