# 断言（checks）写法与坑

`metadata.checks` 是一个非空数组，每条是 `{<断言名>: <参数>}`。全部 applicable 断言通过才算这道题 passed。
断言是确定性的：**没有任何一条会调用模型来判分**。

每条断言写出来之后先跑 `heron eval check <cases>`，参数错会在这一步直接报文件名与位置。

## 全部断言

| 断言 | 参数 | 判什么 |
|---|---|---|
| `turn_status` | `"completed"` 或某个 `stop_reason`（`end_turn`/`max_rounds`/…） | 这一轮正常结束（`completed` = `stop_reason=end_turn` 且无 error） |
| `verify_command` | `{"command": "...", "expect_exit": 0}` | 在运行副本里执行命令并比对退出码（默认 120s 超时） |
| `tool_called` | `{"name": "Grep", "times": {"min": 1, "max": 5}}` | 工具被调用的次数（`min`/`max` 均可省；REPL 内层步骤也算） |
| `tool_arguments` | `{"name": "Write", "match": {"file": "out/report.md"}}` | 某次该工具调用里，这些参数依次匹配；字符串参数按**子串**匹配，数字/布尔按**相等**匹配 |
| `final_text_contains` | `["Ada", "out/report.md"]` | 最终回复包含所有给定字符串（大小写不敏感） |
| `final_text_matches` | `"total\\s*=\\s*\\d+"` | 最终回复匹配该正则（RE2 语法，不支持 lookahead / 反向引用） |
| `file_exists` | `{"glob": "out/*.xlsx", "min_bytes": 1024}` | 运行副本里有文件匹配 glob（`min_bytes` 可省，默认 0） |
| `file_contains` | `{"glob": "out/*.md", "text": "total=42"}` | 任一匹配 glob 的文本文件包含该文本 |
| `no_failed_tool_calls` | `true`，或 `{"max": 0, "ignore_classes": ["command_failed", "not_found"]}` | 失败工具调用数不超过上限（可忽略指定错误类） |
| `tool_call_streak` | `{"tool": "Bash", "max": 3}` | 同一工具「相同参数」连续重复不超过上限 |
| `team_activated` | `{"team": "analyze", "times": {"min": 1}}` | 某 team 被激活的次数（`team` 是 flow 里的**绑定名**） |
| `record_consumed` | `{"name": "DiagnosisReport"}` | 下游消费了某 record |
| `transcript_isolated` | `{"calls": ["a", "b"], "markers": ["FACT_A", "FACT_B"]}` | 两个 call 的 transcript 互不含对方的 marker |
| `no_parallel_team_turn` | `true` | 同一 team 没有重叠运行的两个回合 |
| `turn_origin` | `{"origin": "user"}` 或 `{"order": ["user", "wakeup"], "unique": true}` | 回合来源顺序 |
| `mailbox_roundtrip` | `{"team": "analyze"}` | 派发 → 结果回投 → 激活者被唤醒 |
| `survives_compaction` | `{"text": "..."}` | 压缩发生后该文本仍在上下文里；未压缩时记 n/a（不算失败） |

## 坑（按出错频率排）

1. **`no_failed_tool_calls: true` 会误杀“初始就是红的”任务**：修 bug 类题里第一次 `go test` 必然非零、探索性 `grep` 无命中会 exit 1。改成
   `{"max": 0, "ignore_classes": ["command_failed", "not_found"]}`，仍能抓住 `permission_policy`、`internal` 这类真错误。
2. **`team_activated` 用绑定名，不是 team 定义 id**：flow 文件里 `teams:` 下的 key 才是绑定名（`analyze`），`team:` 后面的才是 team id。
   用 `target.kind=team` 时 entry 指向该 team 在用户 flow 里的绑定；绑定名通常等于 `target.name`，不同时以 flow 文件里的 key 为准（`target.kind=flow` 时同理看用户 flow 的绑定名）。
3. **`final_text_contains` 只查最终回复**，不查中间消息；放整句自由回答会因措辞变化而假失败。只放路径、数字、名称这类稳定词；需要模糊匹配用 `final_text_matches`。
4. **`file_exists` 的 glob 只能在工作区内**，写 `../x` 或绝对路径直接判失败。`min_bytes` 用来区分“生成了空文件”和“真写了内容”。
5. **`verify_command` 依赖宿主环境**：只在 fixture 或项目本身确定了命令存在时写（如项目就是 Go 仓库时写 `go test ./...`）。不确定就改用 `file_exists` / `file_contains` 等不依赖工具链的断言，别赌用户机器上有某个解释器或库。
6. **`tool_arguments` 字符串是子串匹配**：`{"file": "report.md"}` 能匹配 `out/report.md`；要精确就写完整值。REPL 模式下工具参数在 `REPL` 的 `code` 里，断言目标工具参数仍然有效（内层步骤单独记录），但断言 `REPL` 自己的参数要看 `code` 子串。
7. **`record_consumed` 用 record 名**（`output.record` 里那个名字），不是 call 名。
8. **`transcript_isolated` / `no_parallel_team_turn` 只在多 call / 多轮场景有意义**；单 agent 题别用。
9. **`survives_compaction` 在 1M 上下文模型上通常是 n/a**：不触发压缩是合理行为，不会让题失败；它只能证明“发生过压缩且文本还在”。

## 最小检查集

不确定怎么写时，先只写：

```json
[{"turn_status": "completed"}]
```

跑一次看 `--detail`，再把观察到的稳定事实加成第二条、第三条断言。多数题 2–3 条断言就够。
