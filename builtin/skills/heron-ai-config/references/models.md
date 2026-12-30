# 模型配置：手写、发现、覆盖

模型有三处来源，分清楚再动手：

| 来源 | 写在哪 | 谁用 |
|---|---|---|
| 手写 | `models.json` 的 `models[]` | 对话（agent 用的模型） |
| 目录发现 | `providers[].discovery` 从 `/models` 拉 | 对话（同左，合并后一起进注册表） |
| 能力池 | 目录里 `type != chat` 的条目，自动 | 工具（`Image` / `Judge`），**不进模型选择器** |

## 最小配置

```json
{
  "model": "model-a",
  "models": [
    { "name": "model-a", "base_url": "https://api.example.com/v1", "protocol": "openai_chat" }
  ]
}
```

`model` 是**默认模型**：没有在 AGENT.md 里声明 model 的 agent 用它。

顶层还有两个引擎级默认（跟 `model` 同级）：

| 顶层字段 | 默认 | 说明 |
|---|---|---|
| `default_max_output_tokens` | `32000` | 未在 Agent 或模型 profile 写 `max_output_tokens` 时的单次输出上限；模型自己的 `maxOutputTokens` 更小时取更小值 |
| `default_reasoning_effort` | `medium` | 未写 `reasoning.effort` 时的推理档位；只对声明了 `supportsReasoning` / `onlyReasoning` 且 `reasoning_efforts` 接受该档位的模型生效 |

## models[] 的字段

最小配置只用到五个，其余按需：

| 字段 | 必填 | 说明 |
|---|---|---|
| `name` | 是 | 引用名：agent 的 `model.model`、`--model`、`classify.model` 都用它，不是 `id` |
| `id` | 否 | 发给网关的模型名（wire 的 `model` 字段）；空则退回 `name` |
| `protocol` | 是 | `openai_chat` / `anthropic_messages` / `openai_responses` |
| `base_url` / `api_key` | 是 | 端点与凭据；`api_key` 支持 `${ENV_VAR}`；用 `provider_ref` 时可省 |
| `provider_ref` | 否 | 继承 `providers[]` 模板的 `base_url` / `api_key` / `protocol` / `headers`；逐字段继承，profile 赢 |
| `maxInputTokens` | **建议写** | 上下文容量。`context.max_input_tokens` 不写时就用它当容量；缺了预算与压缩线算不出来 |
| `maxOutputTokens` | 否 | 模型自身的单次输出上限；未显式配置时引擎默认取它与 `default_max_output_tokens` 的较小值 |
| `stream` | 否 | 网关只接受流式调用时开；引擎会把 SSE 聚合成一条响应 |
| `temperature` / `top_p` / `top_k` / `repetition_penalty` | 否 | **不写就不发给网关**，不是"用默认值" |
| `supportsToolCall` / `supportsStructuredOutput` / `supportsTemperature` / `supportsTopP` / `supportsTopK` / `supportsRepetitionPenalty` / `supportsImages` / `supportsAudio` / `supportsVideo` / `supportsDocuments` / `supportsReasoning` | 否 | 能力标记；显式 `false` 让引擎不去发、不去用 |
| `reasoning` / `onlyReasoning` / `reasoning_efforts` | 否 | 推理档位；`reasoning_efforts` 空 = 未声明，选择器给一档通用值；不写 `reasoning.effort` 时用顶层 `default_reasoning_effort`（默认 `medium`） |
| `fallback` | 否 | 可重试错误（限流 / 5xx / 超时 / 网络）时按顺序换下一个模型。日志里对应 `model fallback triggered` 与 `all fallback models exhausted`；没配 fallback（链上只有一个模型）时只记 `model call failed`，没有「fallback 耗尽」这一行 |
| `cooldown_seconds` | 否 | 失败模型被当作被动 fallback 跳过多久，默认 600 |
| `prompt_cache` | 否 | Anthropic 形状请求上显式加 `cache_control` 断点（system prompt 与最后一个工具定义）；默认 false，不写时请求体与旧线格式逐字节相同 |
| `headers` | 否 | 网关自定义请求头（见下一节） |

`models[]` 上的 `models_url` **没有读取方**（写了不生效）：目录发现写在 `providers[].discovery.models_url`。

两条容易误判的：

- **采样参数"不写"与"写默认值"是两件事**：不写 = 请求里没有这个键，网关用自己的；写 `temperature: 0.7` = 每次都发。
- **`fallback` 只对可重试错误生效**：参数错、模型名错这类 4xx 不会切模型，切了也一样错。

## 加一个网关：用目录发现

手写 30 个模型不现实，让引擎去读网关的 `/models`：

```json
{
  "providers": [{
    "name": "gw",
    "base_url": "https://api.example.com/v1",
    "protocol": "openai_chat",
    "discovery": {
      "enabled": true,
      "models_url": "https://api.example.com/v1/models",
      "include": ["model-*", "gpt-*"],
      "exclude": ["*-preview"],
      "require_tool_call": true,
      "max_models": 32
    }
  }],
  "models": []
}
```

`models` 可以为空——只要发现能拿到至少一个模型，启动就不失败。

`models_url` 的 **host 必须与 `base_url` 相同**，否则请求被拒：key 不会发往别的域名。

### 过滤链的顺序（决定了你看不到某个模型的原因）

```
type ≠ chat              → unsupported_type
family 引擎不支持         → unsupported_api
include / exclude        → include / exclude
不支持工具调用            → tool_call
上下文容量为 0            → no_context
低于 min_input_tokens     → min_input_tokens
超过 max_models           → max_models
```

`--check-config` 会打印 `models: source=network fetched=… kept=… unsupported_type -N …`。先看计数，再决定改哪个键：

| 计数 | 含义 | 该怎么做 |
|---|---|---|
| `unsupported_type -N` | 那些根本不是对话模型（图片/向量/视频/决策） | 不用管，它们进了能力池 |
| `unsupported_api -N` | 是对话模型，但协议引擎不会（如 Gemini generateContent） | 换个模型，或等支持 |
| `include -N` | 你没选它 | 放宽 `include` |
| `tool_call -N` | 网关说它不支持工具 | 确认后把 `require_tool_call` 设 false（多数 agent 离不开工具） |
| `no_context -N` | 网关没给上下文容量 | 用 `discovery.defaults` 补，否则无法做上下文预算 |

缓存写在 `.agents/data/models-cache.json`（不含凭据）。改 `include` 不需要删缓存——过滤在缓存之后做。**条目结构变了才需要**（版本号会自己作废旧缓存）。

## 协议与端点：别按厂商填

`protocol` 有三个取值，且**端点跟着它走**：

| protocol | 请求路径 | 典型模型 |
|---|---|---|
| `openai_chat` | `{base_url}/chat/completions` | 大多数兼容网关 |
| `anthropic_messages` | `{base_url}/messages` | Claude、Qwen 等 Messages API |
| `openai_responses` | `{base_url}/responses` | OpenAI GPT 系列 |

同一个主机常常三条路径并存（`/openai/v1`、`/anthropic/v1`）。所以：

- **开了 discovery 就不要手写这两个字段**：目录里的 `api` family 会决定 protocol 与 base_url，手写反而容易写错一半。
- 手写时按**模型**填，不按厂商填：把 Claude 模型指到 `/openai/v1` 会 404。

## 自定义请求头：网关的额外要求

有些网关要求自己的头——来源站点、租户、按会话路由的 id。写在 `headers` 里，**不用改代码**：

```json
{
  "providers": [
    {
      "name": "gw",
      "base_url": "https://api.example.com/v1",
      "api_key": "${GW_KEY}",
      "headers": { "HTTP-Referer": "https://example.com", "X-Title": "my-agent" }
    }
  ],
  "models": [
    {
      "name": "model-a",
      "provider_ref": "gw",
      "headers": { "x-session-affinity": "{{session_id}}" }
    }
  ]
}
```

| 写法 | 含义 |
|---|---|
| `providers[].headers` | 该 provider 下所有模型都带，被 profile 同名键覆盖 |
| `models[].headers` | 只对该模型生效；与模板**按键合并**，profile 胜 |
| `{{session_id}}` | 当前会话 id（同一会话稳定，用于按会话路由/缓存） |
| `{{api_key}}` | 该模型解析后的 key |
| `{{model}}` | 实际发送的模型名 |

规则：

- 这里只写**网关额外要的**东西。`Authorization`、`Content-Type`、`anthropic-version` 由协议适配器负责，别重复写。
- 想换掉协议默认（例如 key 走 `api-key` 头而不是 `Authorization`），**显式覆盖**即可：`{"api-key": "{{api_key}}", "Authorization": ""}`。
- 头名大小写不敏感；值不做除上述三个占位符外的任何替换。

## 换模型：三种场景

### 1. 全局默认

```json
{ "model": "model-b" }
```

只影响**没有自己声明 model 的 agent**。所有 agent 都写了 model 时，改它没有效果——这一点先确认，否则会以为改坏了。

改完要**重启**：路由在启动时按这份文件建一次。

### 2. 某个 agent

两种写法，选一种：

```yaml
# .agents/agents/reviewer/AGENT.md
model:
  model: model-b
```

```json
// .agents/settings.json —— 同一个 agent 在别的环境换模型
{ "agents": { "reviewer": { "model": { "model": "model-c" } } } }
```

区别：AGENT.md 跟着定义走（谁拿到这份定义都一样）；`settings.agents` 跟着**部署**走（同一份定义在 CI 和生产用不同模型）。后者优先。

### 3. 一个环境一批 agent

```json
{ "agents": { "*": { "model": { "model": "model-a" } } } }
```

`"*"` 是全体基线，具名条目在其后覆盖。对象递归合并、数组整体替换、`null` 删除该键。**合并后才校验**，所以覆盖不会引入非法值。写成不存在的 agent 名会加载报错——拼错时立刻知道，而不是"配了没生效"。

## 排查

| 现象 | 先确认 | 再看 |
|---|---|---|
| 模型列表比网关少 | `--check-config` 的各档计数 | 是类型不支持、协议不支持，还是你没 include |
| 某个模型完全没出现 | 它在不在目录响应的前 `max_models` 条里 | 调大上限，或用 `include` 收窄 |
| 配置里写了模型，启动却报没有模型 | `providers[].discovery` 是否真的拿到东西 | `on_error: fail` 会把网络问题变成启动失败，排查期先用 `static_only` |
| 首次调用 404 | 该模型的 protocol 与 base_url 是否匹配 | 手写的协议可能和网关实际路径不符 |
| 换了模型没生效 | 那个 agent 是否自己声明了 model | 见上一节 |

## 凭据

- `api_key` 支持 `${ENV_VAR}` 展开；留空按协议回落到 `OPENAI_API_KEY` / `ANTHROPIC_API_KEY`。
- 配置页只显示"已配置 / 未配置"，不回显 key。
- 目录发现的 key 与对话共用同一个 provider 凭据；能力池里的非对话模型也用它。
