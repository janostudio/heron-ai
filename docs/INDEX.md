# 文档索引

按"你要做什么"进入，不要从头遍历。每篇文档标注语言：
**中** = 中文，**EN** = 英文。

## 我要先把引擎跑起来

| 文档 | 内容 |
|---|---|
| [getting-started.md](./getting-started.md)（中） | 安装 → 最小可运行配置 → 跑通第一轮 → 确认数据落点 |
| [../examples/README.md](../examples/README.md)（中） | 四个完整示例怎么补 `models.json` 并跑起来 |
| [configuration/flow.md](./configuration/flow.md)（EN） | Flow 配置：团队绑定、结果路由（routing / on_proceed / Classify） |
| [configuration/team.md](./configuration/team.md)（中） | Team 配置：并行/串行、isolated、策略，以及 Call 四种类型（agent / command / webhook / classify） |
| [configuration/models.md](./configuration/models.md)（中） | `models.json`：模型注册表、协议、key 与环境变量展开 |
| [configuration/settings.md](./configuration/settings.md)（EN） | `settings.json`：server、日志、runtime 上限、web、mcp、tools、permissions、agents、env、im |

## 我要用 CLI 或把 Heron 接进别的系统

| 文档 | 内容 |
|---|---|
| [CLI.md](./CLI.md)（EN） | 全部 flag、TUI、slash 命令、HTTP server、IM 接入（`--im`）、JSON-RPC、`stream-json`、`heron teams`、`heron knowledge` |
| [../eval/README.md](../eval/README.md)（EN） | 评测器 `heron eval`：给 agent / team / flow 三档出题、逐条断言清单、`repl-on/off` A/B、结果聚合与 run 产物 |
| [HTTP-API-PROTOCOL.md](./HTTP-API-PROTOCOL.md)（中） | `--serve` 的 HTTP/SSE 现状、重连可靠性、A/B/C 形态对比、命名规范与待定决策 |
| [CONNECT-CLI-JSONRPC.md](./CONNECT-CLI-JSONRPC.md)（中） | `heron-connect` 以子进程方式接入的 JSON-RPC 协议设计与边界 |
| [MULTIMEDIA-INPUT.md](./MULTIMEDIA-INPUT.md)（EN） | 图片/文件等多媒体输入的传输格式（HTTP 与 CLI） |

## 我要理解引擎怎么设计的

| 文档 | 内容 |
|---|---|
| [architecture.md](./architecture.md)（EN） | 设计立场（编排是主体、结论带证据、协作靠契约、引擎可自改）、三层编排模型、包结构、信号路由、Agent 能力全景 |
| [MODEL-DISCOVERY-AND-DECISIONS.md](./MODEL-DISCOVERY-AND-DECISIONS.md)（中） | 模型目录发现、按模型选协议、能力池，以及判定为什么拆成"流程分区 + 工具判事"两条路径 |
| [TEAM-CONCURRENCY.md](./TEAM-CONCURRENCY.md)（中） | Team 并发的实际边界：lifecycle、busy key、撞车时的两条路径与排队时机 |
| [context-management.md](./context-management.md)（中） | 单个 AgentTurn 的上下文组成、压缩锚定、与 State/Knowledge 的边界 |
| [context-caching-design.md](./context-caching-design.md)（中） | 对标 Claude Code 的上下文优化全景（缓存、裁剪、注入策略） |
| [skill-progressive-disclosure.md](./skill-progressive-disclosure.md)（中） | Skill / Knowledge 的渐进式披露：先给目录，再按需读正文 |
| [PROMPT-SCHEME.zh-CN.md](./PROMPT-SCHEME.zh-CN.md)（中） | 提示词分几层、每层现有哪些内容、知识如何进入上下文 |
| [PROMPT-BEST-PRACTICES.zh-CN.md](./PROMPT-BEST-PRACTICES.zh-CN.md)（中） | 写工具描述 / 派发提示 / 引擎提示词的判据，含待讨论项 |
| [generic-engine/26-state-redesign.md](./generic-engine/26-state-redesign.md)（中） | State 的当前实现：会话内工作状态如何落盘与注入 |
| [generic-engine/30-team-sharing.md](./generic-engine/30-team-sharing.md)（中） | Team 分享包：manifest、依赖闭包、安装与导出 |
| [turn-recall-design.md](./turn-recall-design.md)（中） | 会话轮次撤回：为什么不是删一行、墓碑事件与四处读取过滤、Team 级联与副作用边界 |
| [session-scaling-design.md](./session-scaling-design.md)（中） | 会话详情拉取慢的长期方案：O(T²) 快照根因、1G/2G/10G 容量推演、S0/S1/S2 路线与 API 契约（S0 已实现，S1/S2 待评审） |

## 我要配置某个具体文件

| 文档 | 对象 |
|---|---|
| [CONFIGURATION.md](./CONFIGURATION.md)（EN） | 配置总览与加载顺序，从这里跳到具体文件 |
| [configuration/agent.md](./configuration/agent.md)（EN） | `AGENT.md`：persona、tools、loop、hooks、guardrails |
| [configuration/skill.md](./configuration/skill.md)（EN） | `SKILL.md`：frontmatter、scripts、references |
| [configuration/knowledge.md](./configuration/knowledge.md)（EN） | `knowledge/`：条目格式、检索、`heron knowledge` 的产出 |
| [configuration/rules.md](./configuration/rules.md)（EN） | `rules/`：软/硬约束的写法与优先级 |
| [configuration/workspace.md](./configuration/workspace.md)（中） | 执行后端：本地或远程 SSH（把执行面放到另一台机器或沙箱上，引擎状态仍留本地） |
| [configuration/cron.md](./configuration/cron.md)（中） | 定时任务：`.agents/crons/<id>.yml` 字段、触发语义（leader / claim / 跳过与补跑边界）与接口 |

## 我要排查一次运行

配置工程的排查手册内置在引擎里，随 Skill 一起分发：

| 文件 | 什么时候读 |
|---|---|
| [../builtin/skills/heron-ai-config/SKILL.md](../builtin/skills/heron-ai-config/SKILL.md) | 入口：默认优先、三档字段、症状 → 改哪个键、自检范围 |
| [../builtin/skills/heron-ai-config/references/roles.md](../builtin/skills/heron-ai-config/references/roles.md) | 角色职责与派发怎么写：职责表、派发契约、证据契约、冲突消解、新增 team / agent 的增量清单 |
| [../builtin/skills/heron-ai-config/references/minimal.md](../builtin/skills/heron-ai-config/references/minimal.md) | 最小可跑模板（单 agent / 两跳 / command 链） |
| [../builtin/skills/heron-ai-config/references/tuning.md](../builtin/skills/heron-ai-config/references/tuning.md) | 哪个症状才该调哪个旋钮、代价与验证方式 |
| [../builtin/skills/heron-ai-config/references/diagnose.md](../builtin/skills/heron-ai-config/references/diagnose.md) | 判定标准、异常模式对照、配置 vs 运行 vs 环境的边界 |
| [../builtin/skills/heron-ai-config/references/observe.md](../builtin/skills/heron-ai-config/references/observe.md) | 数据落点、三层事件、payload、token 统计、ID 串联 |
| [../builtin/skills/heron-meta/SKILL.md](../builtin/skills/heron-meta/SKILL.md) | 内置 meta Team 的工作流：搭 / 看 / 调三种模式与输出契约 |
| [../builtin/skills/heron-prompt/SKILL.md](../builtin/skills/heron-prompt/SKILL.md) | 改 agent / rule / skill 的正文：分层判据、职责句、完成判据、references 切分 |
| [../builtin/skills/heron-eval/SKILL.md](../builtin/skills/heron-eval/SKILL.md) | 给用户自己的配置出评测题并跑一次：层级、四类通过标准、断言与结果解读 |
| [../builtin/skills/heron-eval/references/cases.md](../builtin/skills/heron-eval/references/cases.md) | 题目文件格式：target / fixture / workspace_template |
| [../builtin/skills/heron-eval/references/checks.md](../builtin/skills/heron-eval/references/checks.md) | 每条确定性断言的写法与坑 |
| [../builtin/skills/heron-eval/references/domains.md](../builtin/skills/heron-eval/references/domains.md) | 按领域定通过标准（coding / 办公 / 图片 / 检索 / 编排） |
| [../builtin/skills/heron-eval/references/run.md](../builtin/skills/heron-eval/references/run.md) | 运行顺序、结果解读、失败分诊、成本 |

CLI 侧的现象与命令见 [CLI.md](./CLI.md)；内置 Skill 怎么读、带的脚本怎么跑，见
[../builtin/skills/README.md](../builtin/skills/README.md)。

## 历史档案

这些文档记录的是**当时**的判断与计划，不代表当前实现。读它们是为了理解
"为什么变成现在这样"，不要当成现状说明。

| 文档 | 性质 |
|---|---|
| [AGENT-CAPABILITY-REVIEW.zh-CN.md](./AGENT-CAPABILITY-REVIEW.zh-CN.md)（中） | Agent 能力设计评估 |
| [AGENT-CORE-IMPROVEMENT-PLAN.zh-CN.md](./AGENT-CORE-IMPROVEMENT-PLAN.zh-CN.md)（中） | Agent 核心能力改进计划 |

## 维护约定

- 新增 `docs/` 下任何文档（含 `configuration/`、`generic-engine/` 等子目录）时，
  都在本索引对应分类下补一行，写清"什么时候读"；不另建子目录 INDEX。
- 文档里的相对链接必须指向真实文件；改文件名时同时改引用方。提交前跑一次：

  ```bash
  python3 scripts/check-docs-links.py --verbose
  ```

  CI 的 `Docs links` 步骤跑的是同一个脚本，链接断了会直接构建失败。

- 配置字段说明以源码为准：字段名改动后，同步 `docs/configuration/`。
  不生效的配置段应当明确标注，而不是留着让人以为能调（见
  [configuration/settings.md](./configuration/settings.md) 的 Inert sections）。
