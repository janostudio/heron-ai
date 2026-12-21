# hooks：在 Agent 的固定时刻跑一条命令

`AGENT.md` 的 `hooks` 字段。它回答的是"这个 agent 在什么时候该先过一道检查"，
而不是"这个 agent 能做什么"——后者是 `tools`。

```yaml
hooks:
  - event: on_tool_start
    command: 'test -z "$(git status --porcelain)" || exit 1'
    timeout: "10s"          # Go duration；不写 10m（宽松默认）
    async: false            # true = 后台跑，不等它、失败也不中止步骤
```

| `event` | 什么时候跑 |
|---|---|
| `on_start` | AgentTurn 开始 |
| `on_end` | AgentTurn 结束 |
| `on_tool_start` | 每次工具调用前 |
| `on_tool_end` | 每次工具调用后 |
| `on_error` | 出错时 |

事件是**闭集**，写别的直接报错
`unknown hook event "x": want one of on_start, on_end, on_tool_start, on_tool_end, on_error`；
`command` 为空、`timeout` 非法或非正数同样在加载期报错，不会等到运行时才发现。

## 与 permissions 的分工

两者都能拦下动作，但拦的位置不同，选错会让问题迟到：

| 想做的事 | 用哪个 |
|---|---|
| 某个工具整体要问、要拒 | `settings.json` 的 `permissions`（`allow` / `ask` / `deny`） |
| 每次调用前检查一个条件（工作树是否干净、目录是否已存在锁） | `hooks` 的 `on_tool_start` |
| 一轮结束后做一次收口（跑测试、写审计行） | `hooks` 的 `on_end` |

`permissions` 决定"模型能不能调"，`hooks` 决定"调的时候环境是否允许它继续"。
前者是策略，后者是现场条件。

## 执行环境

- 命令是 `/bin/sh -c`，跑在**引擎主机**上——不是 workspace backend，远程工作区也一样。
  写在 hook 里的路径是引擎宿主看到的路径。
- 环境变量：`HERON_HOOK_EVENT` / `HERON_AGENT_ID` / `HERON_TOOL_NAME` / `HERON_ROUND`，
  外加 `settings.env` 注入的变量。按工具名或轮次做区分时读这些，不要靠命令里再猜。
- 失败语义分两档：`on_start` 与 `on_tool_start` 的失败**中止该步骤**；`on_end`、
  `on_tool_end`、`on_error` 的失败只记录。
- 超时会向整个进程组发 SIGTERM，再 SIGKILL，不会留下占着管道的子进程。
- 默认超时 10 分钟（宽松兜底，引擎不知道你的命令要跑多久）；需要收紧就写 `timeout`。
- `async: true` 的命令在后台执行，不阻塞当前步骤，失败只写日志——适合 `on_end` /
  `on_tool_end` 的收口命令，不适合要拦住动作的 `on_tool_start`。

## 它不属于模型面

hooks 是运维配置：模型既看不到也改不了，上下文压缩也不会把它丢掉。所以它适合放
"无论模型怎么想都必须成立"的条件，而不是"希望模型遵守"的叮嘱——后者写进正文。

## 什么时候不值得写

- 一次性检查：直接让模型跑那条命令更省事，hook 会跟着每一次工具调用重复付费。
- 需要看懂语义才能判断的条件（"这次改动是否破坏兼容"）：hook 只认退出码，
  把判断压成一个 `test` 往往既脆又难读。

字段速查见 `fields.md` 的 agent 字段表；`agents/<name>/AGENT.md` 的完整形状见 `define.md`。
