# Roadmap

按能力分组，不绑定版本号——版本号会过期，能力清单不会。已完成的条目在代码里都有
对应实现，未完成的条目在括号里注明现状。

## 已完成

**编排**

- [x] 三层编排：`Flow → Team → Call → Agent` / `Command` / `Webhook`
- [x] 信号路由：`continue` / `wait_input` / `goal_achieved` / `goal_failed` / `goal_impossible`
- [x] Team 内并行 call 与 `depends_on` 依赖
- [x] 层间 `SharedRecord` 传递，含 `${records.*}` 模板与 flow 作用域副本
- [x] record 带 `basis` 指回支撑证据（文件 + 版本 + 行区间，或来源轮次的工具调用）；
      Flow 作用域副本 append-only 落在 `evidence.jsonl`，状态按
      `active` / `pending` / `superseded` / `invalidated` 演进
- [x] `isolated` 生命周期与嵌套深度限制
- [x] 每轮结束保持会话可续，失败只作用于当轮

**Agent 运行时**

- [x] 模型/工具回合循环，20 个内置工具（`REPL` 为第 21 个，需显式开启）
- [x] Guardrail、Hooks、结构化输出、Handoff、HITL 审批
- [x] 上下文压缩与缓存锚定
- [x] 子 agent：`Spawn` / `Collect`，以及 Team 间派发与结果回流
- [x] Skill 渐进式披露（`SKILL.md` + `references/`）

**接入与运行**

- [x] 交互 TUI（bubbletea）
- [x] `--prompt` 单轮、`--session` 续聊、`--list` 会话选择
- [x] `--json-rpc`：stdin/stdout JSON-RPC，供 `heron-connect` 等外部调用
- [x] `--serve`：HTTP + SSE，含内置 Web UI
- [x] `stream-json` 客户端模式
- [x] `--check-config`：不建模型客户端的配置门禁
- [x] 未知配置键报告：启动日志与 `--check-config` 点名，带最近合法键建议
- [x] `GET /metrics`：进程计数器（回合、唤醒），Prometheus 文本格式

**工具与生态**

- [x] MCP（stdio + http）
- [x] 多媒体输入（图片 / 文件内容块）
- [x] 知识：`heron knowledge` 增量学习与 `gc` 归档
- [x] 评测：`heron eval` 拿用例跑一份配置并做确定性断言（仓库用例与用户工作区用例
      两套；`check` 校验用例，`results` / `view` 汇总）
- [x] Team 分享包：`heron teams` 安装 / 卸载 / 导出，含依赖闭包与脚本复核
- [x] npm 分发（tag 触发，版本由 CI 注入）
- [x] 文档链接检查接入 CI

## 下一步

- [ ] **扩展运行时**：`internal/extension` 目前只有注册表。Lua / WASM 的执行器与
      能力沙箱均未实现；配置里写扩展键会被当作未知键报告，不会生效
- [ ] **文档站点**：把 `docs/` 发布成可搜索的站点。当前入口是 [docs/INDEX.md](docs/INDEX.md)
- [ ] **eval 能力对外化**：`internal/eval` 已有关联 ID 与事实派生，但还没有 CLI/TUI 入口
- [ ] **Team 包版本与兼容性**：manifest 已声明 `version` 与 `apiVersion`，尚未做升级路径
- [ ] **harness 自我改进闭环**：三个部件各自可用——`Define` 改 `.agents/`、`heron eval`
      跑题判定、`heron knowledge` 沉淀——但把它们串起来的那一步今天由人（或一次对话）
      完成：没有一条流程会拿 eval 的失败用例去改配置，再用同一批题复测

## 远期

- [ ] 分布式执行：把 Team 调度扩展到多进程 / 多机
- [ ] 蜂群式协作（swarm）：对等、无中心的多 agent 协作。现在的派发关系写在 Flow / Team
      配置里，没有运行时发现，也没有自组织分工；这个方向要先换调度模型，不是在现有
      结构上加字段
- [ ] 更多 provider 协议适配

## 不打算做

- 常驻数据库：状态与会话继续以文件为事实源，可读、可 diff、可重放是刻意选择
- 把编排逻辑写进代码：Flow/Team 保持声明式配置
