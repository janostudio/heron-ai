# 模型目录、协议与判定

> 这份文档记录一组改造的**设计**：为什么把模型分成注册表与能力池、为什么协议跟着模型走、判定为什么拆成流程与工具两条路径。配置写法见 `configuration/models.md`、`configuration/flow.md`、`configuration/settings.md`；这里只讲取舍。

## 1. 三个具体问题

改造前，部署者会遇到三件事：

1. **模型清单要手写**。网关明明有 `/models`，配置里还得逐个抄 id 和端点；网关加一个模型，配置不改就看不到。
2. **同一个主机、不同路径**。`/openai/v1/chat/completions`、`/anthropic/v1/messages`、`/openai/v1/responses`、`/google/v1beta/...:generateContent` 是四套不同的线上格式，而 `protocol` 只有两个取值、`base_url` 只有一个。
3. **"要不要做某件事"的判断没有位置**。它既不属于对话（模型说了不算），也不属于确定性脚本（规则写不死）。

前两个问题决定了模型层要重做，第三个决定了要新增一种 Call 和一种路由。

## 2. 三层，而不是一层

```
注册表（profile）      能力池（capability）      判定（decision）
──────────────        ──────────────────       ──────────────
能对话的模型            能被工具调用的模型          能被流程调用的判定
有 protocol + base_url 只有 type + family 端点   只有一次问答
进 router，可被选中     不进 router，不被选中       不进注册表
```

分开的理由不是洁癖：把视频模型注册成 chat profile，第一次调用必然失败，而失败点在运行时而非加载时。分层之后，"这个模型能不能对话"在**注册**时就定了。

## 3. 目录发现：过滤链的顺序是有意的

```
/models 响应
   ↓ 规范化：id、上下文、输出上限、工具能力、type、api family
   ↓ 缓存（版本号变了就整份作废，不迁移）
   ↓ 过滤
     ① type ≠ chat          → unsupported_type
     ② family 不在支持列表   → unsupported_api
     ③ include / exclude    → include / exclude
     ④ 不支持工具            → tool_call
     ⑤ 上下文容量为 0        → no_context
     ⑥ 低于 min_input_tokens → min_input_tokens
     ⑦ 超过 max_models       → max_models
   ↓ 合并（与手写 models[] 按名字去重，手写优先）
```

①② 放在最前面，因为它们与"这个部署想要什么"无关——那是模型类型本身的事实，先筛掉才不会让 include 的统计失真（否则 include -115 会把"根本不是对话模型"混进"你没选它"）。

每一档丢弃都计数，`--check-config` 和配置页都把它读出来。"为什么模型 X 不见了"必须能一句话回答，而不是去翻日志。

缓存带版本号：条目结构一改，旧缓存被忽略、重拉一次。比迁移旧缓存便宜，也比"读到缺字段的旧条目后行为悄悄变了"安全。

## 4. 协议由模型决定

目录条目带 `type` 和 `api` map，注册时据此定 `protocol` 与 `base_url`：

| 目录里的 family | protocol | 端点 |
|---|---|---|
| `chat-completions` | `openai_chat` | `{base}/chat/completions` |
| `messages` | `anthropic_messages` | `{base}/messages` |
| `responses` | `openai_responses` | `{base}/responses` |
| `generate-content` | 不支持 | — |
| `images` / `systemone` / `embeddings` … | 非对话，进能力池 | — |

**端点也来自 family**，不是来自厂商。同一个主机下 `/openai/v1` 与 `/anthropic/v1` 并存，按厂商填 `base_url` 必然有一半是错的。

`openai_responses` 是第三个 transport，与 chat 的差别不只是路径：

- 请求用 `input` 项，`system` 塌成顶层 `instructions`，工具结果变成 `function_call_output` 项；
- 工具声明是扁平的（`{type:"function", name, parameters}`），没有 `function` 嵌套；
- 回答是 `output` 列表：`message` 项拼文本，`function_call` 项还原成工具调用。

它固定走非流式聚合：Agent 循环要完整回答才能决定工具调用，再写一遍 SSE 解析只多一个 parser，换不来引擎能用的行为。

## 5. 能力池：工具需要端点，≠ 模型需要被选中

非对话模型不进注册表，但它们的 `type` 与 family 端点留在能力池里。工具按 `type` 查：

- `Image` → `type: image` 的条目
- `Judge` → `type: decision` 的条目
- 以后的 `Embed`、`Transcribe` 同理

能力池不暴露给模型选择器——那不是"可以对话的对象"。但它得存在，否则工具拿不到地址。

## 6. `settings.agents`：覆盖，而不是复制

```json
{ "agents": {
    "*":        { "model": { "model": "model-a" } },
    "reviewer": { "model": { "model": "model-b" } }
} }
```

合并语义：对象递归、数组替换、`null` 删除；`*` 先应用，具名条目后应用。

两个约束值得记住：

- **合并后才校验**。覆盖不能引入一个 loader 会拒绝的值，否则"配置文件合法但运行行为非法"。
- **指向不存在的 agent 是错误**。名字打错时静默不生效，比报错更坏——你会以为模型已经钉住了。

这条能力存在的理由是：同一个 `.agents` 要跑在不同环境（本地 / CI / 生产），差别只在少数几个模型，不该为此维护三份 AGENT.md。

## 7. 判定：两条路径，一个客户端

```
                    ┌─ 流程：call.type: classify
决策模型（一次问答）──┤   问题写死在 team 配置里
                    │   结果写进 record → on_proceed.from_record 分流
                    │
                    └─ 工具：Judge
                        问题由 agent 运行时给
                        结果回到对话，agent 自己分支
```

为什么是两条而不是一条：

**工具的结果只能回到模型**。而"下一个执行者是谁"只有 flow runtime 能决定（`activate` 派发已退役，Team 之间靠 Team 工具协作）。所以判定一旦用于**路由**，就必须在流程里；判定如果只用于**这一轮怎么做**，工具就够了。

两者共用同一个 decision 客户端，答案形状一致：`noul`（是/否概率，按阈值折成 `yes`/`no`）、`choice`（选中的标签）、`score`（加权分）。

`noul` 必须折成字符串：Route 匹配的是字符串。原始概率保留为 confidence，否则"为什么判成 yes"就没有证据了。

## 8. record 驱动路由

```yaml
on_proceed:
  from_record: Judgement
  routes: { "yes": [coding], "no": [answer] }
  default: [answer]
```

约定：读 `record.Data["verdict"]`；同名 record 取**最新**一个（循环里只认最新判定）；未命中或没有 record 走 `default`。

`default` 是必填的：判定器可以给出一个流程没预料的值，那个值需要去处而不是死路。

这条路由是**通用的**，不绑定 classify——任何往 record 写 `verdict` 的 Call 都能驱动它。所以它长在 `Route` 上，而不是长在分类器上。

校验在加载期做：`from_record` 不能与固定 `teams` 并存、`routes` 必须有 `default`、`routes`/`default` 里的每个 team 必须是本 flow 的 binding。最后一条尤其重要——指向不存在 team 的路由，只会在那条分支第一次被走到时失败。

## 9. 配置页读什么

页面不解析文件，读的是运行时快照：

- **注册表** + 每个 profile 的来源（手写 / 目录发现）与设置；
- **目录发现**的原始条目 + 每档丢弃计数；
- **定义**（flow/team/agent）的合并后结果，含 agent 覆盖来源。

写入是两条路径，都做**最小改写**：agent 模型写 AGENT.md 的 YAML 时保留注释、引号与正文，一个字的变化就是一行 diff；`settings.json` 走字段级 PATCH，只带改动的键。

凭据只显示"已配置 / 未配置"：页面由持有 key 的同一进程提供，回显等于给了一个批量收集入口。

## 10. 明确不做的

| 不做 | 原因 |
|---|---|
| 把非对话模型注册成 profile | 首次调用必失败，且失败点在运行时 |
| Responses 走流式 | 引擎需要完整回答，多一个 parser 没有收益 |
| 判定用 `routes` 表达组合条件 | 会变成小型表达式语言；让判定器把多维合成一个值更省 |
| 目录发现支持 Gemini `generateContent` | 需要新 transport；收益低于 GPT 系列 |
| 页面上编辑 team 定义 | 当前编辑面是字段级；team 引用关系需要另一套校验 |

## 11. 边界与已知缺口

- **真实付费调用**没有验证过：判定与图像都只做到"请求发出、错误可读"。请求形状按公开契约实现，解析由打桩测试覆盖。
- `command` 的 record 仍只有 `exit_code/stdout/stderr/passed`，没有 `verdict`；想让脚本参与路由需要单独加一步解析。
- 目录条目只保留 id / 上下文 / 输出 / 工具能力 / type / family。cost、模态细节在规范化时被丢弃——要展示它们得改缓存版本。
