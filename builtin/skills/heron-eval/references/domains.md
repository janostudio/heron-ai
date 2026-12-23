# 按领域定“怎么算过”

用户的场景不同，通过标准的来源也不同。先问清楚这是哪一类，再照下表挑断言——**不要**拿一个领域的写法套另一个领域。

| 领域 | 典型题 | 起始状态（fixture） | 通过标准从哪来 | 断言组合 | 不能测（不出题或说明只能人工看） |
|---|---|---|---|---|---|
| Coding / 改代码 | 修 bug、加功能、重构、改测试 | `fixture: workspace` 或小仓库模板 | 仓库自带的测试/构建命令 | `verify_command`（`go test ./...` / `pytest` / `npm test`）+ `tool_called` + `no_failed_tool_calls`（过滤版）+ 必要时 `final_text_contains` 路径 | 代码风格、注释质量、“优雅” |
| 办公文档 | 汇总 CSV 成 xlsx/报表、写 PPT 大纲、改合同、批量整理文件 | 输入文件放 `fixtures/workspace/` | 产出文件存在 + 结构可机检（单元格、行数、关键字） | `file_exists`（`glob` + `min_bytes`）+ `file_contains`；有验证脚本时 `verify_command` | 排版好不好看、措辞是否得体 |
| 图片 / 多模态 | 出海报、改图、批量出图 | 参考图（可选）放 `fixtures/workspace/` | 产物文件/链接存在且非空；调了绘图工具 | `tool_called`（绘图工具名）+ `file_exists`（`out/*.png`, `min_bytes`）；有宽度/尺寸命令时 `verify_command` | 画质、审美、构图 |
| 检索 / 问答 | 查资料、总结文档、对比数据 | 无或小夹具 | 回答里必须出现的确定性字段 | `final_text_contains`（路径、数字、名称）+ `final_text_matches`（正则） | 观点是否有深度、是否全面 |
| 自动化 / 脚本 | 批处理、调 API、生成定时任务 | 输入数据文件 | 退出码 / 输出文件 / 日志 | `verify_command` + `file_exists` | 副作用是否“合理” |
| 纯编排（无模型） | command/webhook 型 team、路由、记录传递 | 无 | 事件流记录 | `team_activated`、`record_consumed`、`turn_origin`、`mailbox_roundtrip` | —（这类题不产生模型 token） |

## 各领域常写错的点

### Coding

- 第一次跑测试必然是红的 / `grep` 没命中必然 exit 1：`no_failed_tool_calls` 必须写
  `{"max": 0, "ignore_classes": ["command_failed", "not_found"]}`。
- `verify_command` 要能在**运行副本**（工作区根）里跑：写 `go test ./...`，不要写绝对路径或假设别的目录。
- 题目只改一处、且能用一个命令判定；不要一题塞多个需求。

### 办公文档

- 先决定输出文件名（写在 `input` 里，如 `把结果写到 out/report.md`），再用 `file_exists` 断言它；
  断言用 `glob` 容忍用户加后缀，但不要宽到 `**/*`。
- “写对了没有”用**结构**断言（`file_contains` 查关键字/数字、或 fixture 自带的校验脚本），不要用整段标点对比。
- 用户环境不一定有 python/openpyxl：不确定就把结构写成纯文本（md/csv），断言只用 `file_contains`。

### 图片 / 多模态

- 工具名从哪来：第一版只带 `turn_status` 跑一次，用 `heron eval results --detail` 看 `tools:` 里的真实工具名，
  再写 `tool_called`。MCP 工具在事件里就是工具自己的名字（不带 server 前缀）。
- 不判画质；能判的是“调了生成工具 + 产物文件存在且非空（`min_bytes`）+ 可能还有文件名/尺寸”。
- 如果工具返回的是 URL 而没落盘：不要写 `file_exists` 去赌它落盘，改用 `tool_called` + 回复里的链接断言（`final_text_contains` 一段稳定 URL 前缀，注意别把临时签名参数写进去）。

### 检索 / 问答

- 断言写模型回答里**不会变**的东西：文件名、数字、标识符；不要写“根据文档”“综上所述”这类词。
- 回答格式不固定时，`final_text_matches` 比 `final_text_contains` 稳（`r"total\s*[:=]\s*42"`）。
- 题目输入要能离线复现：不依赖实时网页/报价/当前日期。

### 编排类

- L2（team）：测「多 call / record 传递 / 隔离」时用 `target.kind=team`，断言 `record_consumed` 或 `transcript_isolated`。
- L3（flow）：测路由或跨 team 派发用 `target.kind=flow`（跑用户自己的 flow 文件），断言 `team_activated`；
  异步派发用 `mailbox_roundtrip`。
- 纯 command/webhook 的 team 没有模型轮次，不要写 `final_text_contains`。

## 什么时候不该出题

- 用户只能说“感觉不太对”：先按「看」模式定位问题，再针对那个行为出题。
- 验收标准只有人眼能判（审美、文案语气、开放结论）：明说“这部分测不了”，不要硬造断言。
- 要跑很久或很贵（批量生成上百张图）：把题目里的数量写小，并在跑之前提醒用户成本。
