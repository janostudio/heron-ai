# 判定：现象 → 哪一层 → 唯一该改的键

先分层，再谈键。**同一现象落在两层时，先报上游那层**——改下游只是把症状挪个地方。

## 五层

```
入口   这一轮是谁起的？用户消息默认只进 entry
 │
路由   next.action / on_proceed / from_record 的 verdict
 │
输入   inputs 声明与实际产出的 record 名对不上
 │
执行   agent_turn 失败、判停、预算到顶
 │
表达   答复内容与 responsibility 冲突
```

## 对照表

| 现象（事件里看到的） | 先确认 | 层 | 才改 |
|---|---|---|---|
| 用户提问，回答它的却是另一个 Team | 消息是否带了目标 Team | 入口 | 目标名写错或被解析成了普通文本 |
| 该走的下一步没走 | `next.action` 是不是 `return`；`on_proceed` 有没有写 | 路由 | `on_proceed` 的固定列表 |
| 判定永远落 `default` | record 里有没有 `verdict` | 路由 | 产出 verdict 的 call 是否真的执行、`output.record` 与 `from_record` 是否同名 |
| 报 record not found / not found among call inputs | 产出方是否声明了 `output.record` | 输入 | `inputs` 的名字与产出方对齐 |
| Team 起不来，提示缺依赖 | 依赖的 Team 有没有产出 | 输入 | 不要自动补跑，让用户决定先跑谁 |
| `stop_reason=max_rounds` | 任务真大，还是提示词没收口 | 执行 | 先修 prompt，确需更久再抬 `loop.max_rounds` |
| 反复读同一个文件被判停 | 是否压缩导致重读 | 执行 | 删 `context.max_input_tokens` 覆盖；确属只读任务再放宽 `loop.max_repeated_reads` |
| `budget exceeded: max_input_tokens` | 累计 prompt token 到顶 | 执行 | 抬或删 `budget.max_input_tokens` |
| 模型说"没有某工具" | `tools.builtin` 拼写 | 执行 | 改名字（写错不报错，只是看不见） |
| 答复与职责不符 | prompt 里有没有写完成判据 | 表达 | Agent 的 prompt 正文 |

## 两条判据要点

1. **`1 bindings ok` 只证明引用对得上，不证明配得对**：加载校验拦不住"窗口写小、预算写紧"这类语义错误。
2. **未知键会被静默丢弃**：YAML 非严格解码，写错的键不报错、也不生效——所以"改了没变化"先怀疑键名拼错，而不是先怀疑引擎。
