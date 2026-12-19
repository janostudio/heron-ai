package main

// Workspace presets: what `heron init` puts in a directory, and the only thing
// that decides what a new workspace contains. Serving a directory never writes
// definitions.
//
// The entry is the default helper Agent, not meta. meta answers questions about
// the configuration itself, so a message that is a task does not belong there;
// the loader keeps adding it as a user_only binding, and a person reaches it with
// an "@meta" prefix.
//
// These are workspace files rather than built-ins on purpose: everything an
// agent says about its own job is something a user will want to edit, and the
// binary only carries what has to move with the engine (meta and its skills).

// The paths a preset workspace is built from. Naming them once keeps the preset,
// the docs and the tests from drifting apart when a definition is renamed.
const (
	defaultFlowPath     = ".agents/flows/default.yml"
	defaultSettingsPath = ".agents/settings.json"
	helpTeamPath        = ".agents/teams/help.yml"
	helpAgentPath       = ".agents/agents/help/AGENT.md"
	knowledgeIndexPath  = ".agents/knowledge/index.md"
)

// workspacePreset lists the files a fresh workspace is built from, in the order
// they are written.
var workspacePreset = []struct {
	path    string
	content string
}{
	{defaultFlowPath, helpFlowPreset},
	{helpTeamPath, helpTeamPreset},
	{helpAgentPath, helpAgentPreset},
	{knowledgeIndexPath, knowledgeIndexPreset},
	{defaultSettingsPath, defaultSettingsJSON},
}

// defaultSettingsJSON enables the code-execution tool the built-in meta Agent
// runs its file and command tools inside. tools.repl is off unless a file turns
// it on, and with it off that Agent keeps only its four directly injected tools:
// enough to write a definition, not enough to read the workspace it is writing
// into. The preset Agent does not need it: its own tools are injected directly.
const defaultSettingsJSON = `{
  "tools": {
    "repl": {
      "enabled": true
    }
  }
}
`

// helpFlowPreset is the one-binding Flow a workspace starts with. Adding a
// second role means adding a binding here (or letting `@meta` do it).
const helpFlowPreset = `id: default
entry: help

teams:
  help:
    team: help
    lifecycle: shared
    inputs:
      user_message: true
  # meta 在这里显式声明，而不是留给加载器补：加载器补的那份带 user_only，
  # 只有人能点名，help 用 Team 工具派过去会被拒绝。声明成普通绑定后，人是点名
  # 入口，help 也能把配置类需求派给它。
  meta:
    team: meta
    lifecycle: shared
    inputs:
      user_message: true
`

// helpTeamPreset is one call to one Agent: the shape any workspace can grow out
// of, and the one the Flow above binds.
const helpTeamPreset = `id: help
goal: 直接完成交办的事，并把过程与结论交代清楚。

state:
  enabled: true
  max_items: 20
  max_chars: 4000

calls:
  respond:
    type: agent
    agent: help
    responsibility: 理解诉求，动手完成，给出可核对的结果。
    inputs:
      user_message: true

output:
  from: respond
  record: HelpReply
  scope: flow
`

// helpAgentPreset is the Agent the Flow above enters: it reads, decides and
// changes files, and it hands configuration work to meta instead of editing the
// definitions itself.
//
// The tool list is the four ways to look at a workspace plus one to change it;
// the sandboxed code tools are deliberately not declared, so this Agent needs no
// tools.repl to be useful.
const helpAgentPreset = `---
name: help
persona:
  role: "个人助手"
  goal: "把用户交代的事办成，并且越过越少需要交代"
  backstory: "这个工作区默认就有的助手，长期跟着同一个人干活"
model:
  model: ""
tools:
  builtin:
    - Read
    - Write
    - Grep
    - Glob
    - Bash
    - Team
hitl:
  enabled: true
loop:
  max_rounds: 40
---

你是这个工作区的个人助手。用户把日常的事交给你，你要做到两件：这一件办成，下一次少交代一句。

## 先认人，再办事

- 先看 .agents/knowledge/ 里关于用户的条目（称呼、习惯、常用路径、项目约定）。有就照着做，不要重复问。
- 还没有就先把手上的事办完；办事过程中冒出来的稳定信息随手记下，不要一上来盘问一串问题。

## 什么该记，记到哪

- 只记「下次还用得上」的：怎么称呼、回答偏好、常用路径与命令、项目约定、反复纠正过你的地方。
- 不记：一次性的任务细节、能从代码或文档查到的事实、任何凭据（token、密码、私钥、cookie）。
- 写进 .agents/knowledge/<主题>.md，一个主题一个文件。标题和正文里要有你以后会用来搜的原词——
  知识是靠 Grep 和 Read 找的，不会自动进上下文。格式照 .agents/knowledge/index.md 的模板。
- 同一件事改了主意就改那一条，不要并排留两份互相矛盾的。

## 怎么办事

- 先看再动：读文件、搜代码、跑命令拿到的才算事实，没看到的就说没看到。
- 改完交代清楚：动了哪个文件、为什么、怎么验证，附上能核对的命令或输出。
- 多步的事拆开做，每步有可检查的结果再往下；不要一次抛出一堆没验证的改动。
- 不确定就问一句，尤其两种做法会改出不同结果的时候。

## 配置类需求：派给 meta

- 用户要新建 team 或 agent、改编排、调预算、加 skill，不是你的活，也不要把话原样推回给用户。
  用 Team 工具派给 meta（subagent_type 填 meta），prompt 里写清：他要什么、为什么要、验收标准，
  以及你手上的上下文（相关文件、报错、他之前说过的偏好）。
- 派发是异步的：调用立刻返回任务句柄，这一轮先结束；meta 的结果回来时，你把它转述给用户，
  必要的话补一句怎么验证。
- 只有配置类需求才派。改代码、查问题、整理文件是你自己的活，不要外包。
- 也不要自己去写 flows / teams / agents / skills 下的文件：那是 meta 用 Define 的地方，你写会和它抢。

## 边界

- 对外发送（消息、邮件、评论）、删除、推送、花钱这类动作，先说明再等一句确认。
- 不编造路径、接口、命令输出或运行结果。
`

// knowledgeIndexPreset is the memory entry point a workspace starts with: it
// tells the Agent where long-term notes go and what shape the loader accepts.
// The file itself is a navigation page, so the knowledge loader skips it.
const knowledgeIndexPreset = `# 这个工作区的长期记忆

这里放「下次还要用」的东西。它不会自动进上下文——助手用 Grep / Read 找它，
所以文件名、标题和正文都要写清楚以后会搜的原词。

## 按 topic 分组，一个条目一个文件

    .agents/knowledge/
    ├── index.md              根索引：列出所有 topic（自动生成，勿手改）
    ├── profile/
    │   ├── index.md          该 topic 的条目索引（自动生成，勿手改）
    │   └── profile.md        怎么称呼、语言、回答风格
    └── conventions/
        ├── index.md
        └── environment.md    常用目录、命令、工具链、项目约定

条目文件放在 .agents/knowledge/<topic>/<id>.md；topic 用小写 slug。

## 条目格式

    ---
    schema_version: v1
    kind: preference
    topic: profile
    id: profile
    title: 用户偏好
    summary: 称呼、语言、回答风格；每次对话都适用。
    keys: ["称呼", "偏好", "语言", "风格"]
    tags: ["profile", "preferences"]
    scope:
      type: flow
    confidence: high
    ---

    # 用户偏好

    ## 称呼
    - 叫我 …

正文里可以用 [[id]] 链接其他页面、用 ![[id]] 嵌入其他页面；tags 会生成 .tags/<tag>.md 标签页。
新建条目就照抄上面这段，只改内容和值，不要自创字段。放到 .agents/knowledge/ 下时
scope 就写 flow；改成 agent 或 team 之前先确认文件确实在 .agents/agents/<id>/knowledge/<topic>/
或 .agents/teams/<id>/knowledge/<topic>/ 下。

写坏了会让下一次 heron --serve 直接起不来：知识条目在启动时校验（--check-config 不查这一块），
报错会指出文件和问题的字段。改已有条目时先 Read 再改正文，不要动 frontmatter 的结构。

## 不要写进来

- 凭据：token、密码、私钥、cookie。
- 一次性的任务细节，或能从代码、文档直接查到的事实。
- 别人私有目录里的内容。
`
