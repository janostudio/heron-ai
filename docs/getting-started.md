# 快速开始

从零到一个能对话的 Agent，只需要四个文件。本文每一步都给可复制的完整内容，
写完后就能跑通，不需要再额外查配置。

## 1. 安装

```bash
# 通过 npm（推荐）
npm install -g @jjworks/heron-ai
heron --version

# 或从源码构建
git clone git@github.com:janostudio/heron-ai.git
cd heron-ai
go build -o bin/heron ./cmd/server/
```

`heron --version` 会打印 `Heron AI v<版本> (<os>/<arch>)`。源码构建不带版本号时
显示 `dev` 或 `-local`，这是正常的。

## 2. 准备工作区

Heron 的全部配置都在**工作区根目录**的 `.agents/` 下。工作区根就是启动
`heron` 时所在的目录，引擎按当前目录解析配置，不做向上查找。

```bash
mkdir -p my-agent/.agents/{flows,teams,agents/assistant}
cd my-agent
```

目录里每个位置都有固定含义，多一层少一层都会加载不到：

| 路径 | 内容 |
|---|---|
| `.agents/models.json` | 模型注册表：id、协议、endpoint、key |
| `.agents/settings.json` | 引擎行为配置（可选，不写就用默认值） |
| `.agents/flows/default.yml` | Flow 定义，`--flow` 省略时读这个 |
| `.agents/teams/*.yml` | Team 定义 |
| `.agents/agents/<id>/AGENT.md` | Agent 定义；标识取 frontmatter 的 `name`，目录名只用于定位文件 |
| `.agents/skills/`、`knowledge/`、`rules/` | 按需添加，用于 skill / 知识 / 规则 |

建工作区只有一个入口：

```bash
cd my-agent
heron init
```

在终端里 `heron init` 是交互式的：先确认工作区目录（直接回车用当前目录），写出下面这份
预置文件，然后询问是否现在配置模型——选协议（`openai_chat` / `anthropic_messages`）、
确认 `base_url`、填模型名和 API Key（回车则写入 `${OPENAI_API_KEY}` /
`${ANTHROPIC_API_KEY}`，从环境变量读取），直接把 `.agents/models.json` 写好（权限 600）。
已经存在的 `models.json` 不会被动，跳过模型配置也会给出手动配置的入口。

它写出这份预置：`flows/default.yml`（`entry: help`）、`teams/help.yml`、
`agents/help/AGENT.md`、`knowledge/index.md`（长期记忆的入口与写法），以及一份打开
`tools.repl` 的 `settings.json`。已有文件默认不覆盖，`--force` 才重写——所以 init 也是
"把缺的那几个补回来"的命令。**`--serve` 不会替你建工作区**：目录里没有 Flow 时它直接报错，
并告诉你先跑 `heron init`。

非交互环境（管道、CI，或显式加 `--yes`）不提问：只写预置文件，并把 `models.json` 的示例与
启动命令打印出来。

下面几节是这份预置的内容，也是手写时要对齐的结构；交互式 init 会顺手把 `models.json` 写
好，跳过模型配置（或非交互运行）时它是唯一还需要你写的文件。

预置里的 `help` 是**个人助手**：它先看 `.agents/knowledge/` 里关于你的条目（称谓、偏好、
常用路径、项目约定），把「下次还用得上」的记在那儿，一次性的任务细节和凭据不写；它也能读、能改、
能跑命令，边界写在正文里——编排定义归 `@meta`，对外发送、删除、推送先问一句。

persona、工具集、回合预算、记忆规则都在 `agents/help/AGENT.md` 与 `knowledge/index.md` 里，
想让它更贴合你，改这两个文件。

入口是通用的 `help`，不是 `meta`：`meta` 回答的是"这套配置哪里不对、该改哪个键"，一条业务
任务不该落到它身上。你直接说"帮我加一个审 PR 的 agent"，`help` 会用 `Team` 工具把这件事派给
`meta`（异步：先把任务交出去，结果回来再转述给你）；也可以自己点名 `@meta`（Web 侧栏有一个
只和 meta 对话的入口）。`meta` 写下的 team / agent 落盘即生效，不用重启。

这条派发通道依赖预置 `flows/default.yml` 里显式声明的 `meta` 绑定：加载器自动补的那份带
`user_only`，只有人能点名、模型派不过去，所以 init 会替你把这一条写进去。

`@help`、`@meta` 是 Agent 名，不是命令；查命令行用法是 `heron --help`。

## 3. 配置模型

`.agents/models.json`：

```json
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
```

两点容易踩：

- **`model` 要和某个条目的 `name` 对齐**。Agent 里的 `model: xxx` 也按 `name` 找；
  `name` 缺省时取 `id`。
- **`api_key` 可以写 `${ENV_VAR}`**，引擎会展开；也可以整段省略，此时按协议读
  `OPENAI_API_KEY`（openai）或 `ANTHROPIC_API_KEY`（anthropic）。
  `${VAR}` 展开失败**不会**回退到别的变量，而是直接报 key 未设置 —— 这是刻意的，
  避免把 A 厂商的 key 发给 B 厂商。

其他模型字段（`maxInputTokens`、`temperature`、多模型 fallback 等）见
[configuration/models.md](./configuration/models.md)。

## 4. 写最小三件套

Flow 决定"谁先跑"，Team 决定"跑哪些 call"，Agent 决定"这一个角色是什么"。

`.agents/flows/default.yml`：

```yaml
id: default
entry: default

teams:
  default:
    team: hello_team
    inputs:
      user_message: true
```

`.agents/teams/hello_team.yml`：

```yaml
id: hello_team
goal: 回答用户的问题

calls:
  answer:
    type: agent
    agent: assistant
    responsibility: 回答用户的问题
    inputs:
      user_message: true
    output:
      record: Answer

output:
  from: answer
  record: Answer
```

`.agents/agents/assistant/AGENT.md`：

```markdown
---
name: assistant
persona:
  role: "助手"
  goal: "准确、简洁地回答用户问题"
model:
  model: deepseek-v4.1-flash
tools:
  builtin:
    - Read
    - Grep
---

你是一个简洁可靠的助手。不知道就说不知道，不要编造。
```

`AGENT.md` 由 frontmatter 和正文两部分组成：frontmatter 是配置，正文是这个 Agent
的常驻系统提示。`model.model` 可以整段省略，此时用 `models.json` 的默认模型。

`agent: assistant` 这个名字来自 `AGENT.md` 的 `name`，不是目录名 —— 但两者保持一致
是最省事的选择。

## 5. 跑起来

```bash
heron --serve
```

不用传 `--flow` 也不用传 `--port`：服务从当前目录读 `.agents/flows/default.yml`，默认监听
`127.0.0.1:8080`，起来后打开 `http://127.0.0.1:8080` 就是内置的 Web UI。回环地址不需要
token；要对外监听才需要：

```bash
heron --serve --host 0.0.0.0 --auth-token <token>
```

TUI（不带 flag 就是它）与单轮 `--prompt` 仍然可用，见下一节。

启动后打印能访问的地址：绑 `127.0.0.1` 只列本机地址；绑 `0.0.0.0` 列出本机各网卡的局域网
IPv4 地址加回环地址（`0.0.0.0` 本身没法直接打开）。配了 token 会一起打印，省得再去翻配置——
例外是 token 只来自 `HERON_SERVE_TOKEN`、且 stdout 被重定向（服务单元、日志收集）时不打印值，
只提示来源：那种场景下 stdout 会进日志，而终端不会。

## 6. 其它可选入口

`--check-config` 不是必需步骤，但它是最便宜的一道门禁：它加载 flow / team / agent 定义，
构建模型客户端以外的一切，然后打印每个 Team 绑定的生命周期：

```
default      team=hello_team   lifecycle=shared
flow default: 1 bindings ok (0 isolated)
```

```bash
heron --check-config
```

退出码 0 表示配置合法；非 0 会把 loader 的错误打到 stderr，例如 agent 名对不上、
record 引用未声明、`isolated` 绑定缺 `inputs.user_message`。改完配置跑一次，
比跑一整轮对话再猜原因快得多。

非交互模式，适合脚本和 CI：

```bash
heron --prompt "用一句话介绍你自己"
```

替代入口：交互式 TUI 仍然是 `heron`（不带 flag 就是它），`/help` 看命令，`/usage` 看
**累计** token 消耗（续聊会话会把历史轮次一起累加，不是单轮值），`Ctrl+C` 退出。

## 7. 结果落在哪

每一轮都会在 `.agents/data/sessions/<flow_session_id>/` 下追加记录：

```bash
ls -1dt .agents/data/sessions/fs_* | head -3

S=$(ls -1dt .agents/data/sessions/fs_* | head -1)

# 用户每一轮问了什么
jq -r 'select(.type=="session.turn.started") | .payload.turn.input' $S/flow.jsonl

# 模型每一轮原始回复
jq -r 'select(.type=="session.agent.model_response") | .payload.text' $S/agent.jsonl

# 本轮 token 消耗（team.jsonl 是消耗的事实源）
jq -s '[.[]|select(.type=="session.agent_turn.completed")|.payload.call_result.usage.total_tokens]|add' $S/team.jsonl
```

三份 jsonl 按**产生它的层级**分流，不是同级混放：`flow.jsonl` 是 flow + team turn，
`team.jsonl` 是 call 层（agent/command 调用与消耗），`agent.jsonl` 是 agent 内部的模型
回复与工具调用。找不到某类事件时先确认文件选对了。逐层排查手法见
[排查入口](../builtin/skills/heron-ai-config/SKILL.md)。

## 8. 续聊与换会话

```bash
# 列出历史会话，选中后带着上下文继续
heron --list

# 直接续指定会话
heron --prompt "继续，把刚才的结论整理成三条" --session fs_xxxx
```

一个 FlowSession 是永久可续的：正常结束、失败、等待输入都只是本轮的状态，不会让会话
变成死会话。

## 9. 配不明白时：问引擎自己

引擎自带一个入口 Team `meta`：不产出业务结果，只回答"这套配置哪里和它的意图不一致、
该改哪一个键"。它带四个工具——`Config`（生效配置）、`Record`（本会话事件）、`Logs`
（执行日志）三个只读工具，以及 `Knowledge`（把会话的新增事件蒸馏成知识、归档过期条目），
以及四个内置 skill（配置知识 / 工作流 / 正文写法 / 评测）。这些 skill
编译在二进制里，`heron skill` 可以列出它们，工作区不需要安装副本。

把它设成入口，要**显式声明绑定**：

```yaml
# .agents/flows/default.yml
id: default
entry: meta
teams:
  meta:                      # 必须自己写这一条：引擎补的那份带 user_only，作入口会报错
    team: meta
    inputs:
      user_message: true
  help:                      # 其余 team 照旧
    team: help
    inputs:
      user_message: true
```

`heron init` 的预置就是这么写的（`help` 是入口，`meta` 是它派活的对象），下面这段是同一个形状。

只写 `entry: meta` 而不声明绑定，会得到
`entry team "meta" is declared user_only, which the entry already implies; drop the flag`
——那句 "drop the flag" 指的是引擎补的绑定，不是你写的配置。

它能做四类事，都可以直接问：

| 你说 | 它交什么 |
|---|---|
| "帮我做一个审 PR 的 agent" | 最小可跑配置，`--check-config` 通过，跑一轮真实输入 |
| "刚才为什么没进 review" | 定位到入口 / 路由 / 输入 / 执行 / 表达中的一层，给一个键的建议 |
| "跑了几天，怎么更省" | 指标 + 假设排序 + 单键实验方案 + 回滚方式 |
| "测测这个 agent 行不行" | `.agents/evals/cases/` 下按层级出的题 + `heron eval` 跑一次的结果 |

两个边界先知道：**写配置定义与写普通文件都直接落盘**，只有引擎的命令底线（`rm -rf` / `sudo` /
`shutdown` / `mkfs` / `git reset --hard`，以及写 `.env*`）命中时才停下来等人工确认；在
`settings.json` 顶层设置 `permission_mode: "bypass"` 可以跳过这些审批（需重启，显式 `deny` 仍拒绝）。
它不改自己的定义，不碰 `models.json` 的凭据与 `settings.json` 的 `permissions`。

只想知道"某个字段是什么"就不用找它，直接读
[`builtin/skills/heron-ai-config`](../builtin/skills/heron-ai-config/SKILL.md)。

## 常见错误

| 现象 | 原因 | 处理 |
|---|---|---|
| `no Flow config found for …` | 当前目录还没有工作区（没有 `.agents/flows/default.yml`），也没传 `--flow` | 先跑 `heron init`（会写一份预置工作区）；确认在**工作区根**执行；或用 `--flow` 指相对路径 |
| `load .agents/models.json: no such file` | 缺少模型注册表 | 按第 3 步创建 |
| `model "xxx" not found in models.json` | `model` / Agent 的 `model.model` 与条目的 `name` 不一致 | 对齐 `name` |
| `API key for default model "xxx" is not set` | `${VAR}` 指向的环境变量为空，且没有其他 key 来源 | `export` 该变量，或直接写 key |
| `config invalid: ...` | `--check-config` 报的定义错误 | 按报错里的 agent / team / record 名逐项对齐 |
| `entry team "meta" is declared user_only, which the entry already implies` | 把内置 `meta` 设成 `entry`，但没自己声明绑定：引擎补的那份带 `user_only` | 显式写 `teams.meta` 绑定（第 9 步的例子） |
| 想看执行日志但终端里没有 | 日志只写文件，不进终端 | 打开 `.agents/data/logs/YYYY-MM-DD.log`；需要更详细就设 `logging.level: debug` |
