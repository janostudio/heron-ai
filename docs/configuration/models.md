# models.json

`models.json` 是全局模型注册表，也是 Agent 的默认模型配置来源。
Agent 文件只需要指定模型名称；没有在 Agent 上显式配置的参数，会从当前
模型条目继承。

## Structure

```json
{
  "model": "gpt-4o-mini",
  "models": [
    {
      "id": "gpt-4o-mini",
      "name": "gpt-4o-mini",
      "protocol": "openai_chat",
      "base_url": "http://127.0.0.1:15721/v1",
      "api_key": "${OPENAI_API_KEY}",
      "stream": true,
      "maxInputTokens": 192000,
      "maxOutputTokens": 64000,
      "temperature": 0.7,
      "top_p": 0.8,
      "supportsReasoning": true,
      "supportsToolCall": true
    },
    {
      "id": "claude-sonnet-4.6",
      "name": "claude-sonnet-4.6",
      "protocol": "anthropic_messages",
      "base_url": "https://api.anthropic.com/v1",
      "api_key": "${ANTHROPIC_API_KEY}",
      "maxOutputTokens": 24000
    }
  ]
}
```

## Fields

| Field | Type | Description |
|-------|------|-------------|
| `model` | string | 默认模型，必须匹配某个模型的 `name`（`id` 不参与匹配；`name` 缺省时由 router 在加载后回填，但默认模型的选择发生在这之前） |
| `default_max_output_tokens` | integer | 引擎级单次输出上限（默认 `32000`）：Agent 与模型 profile 都没显式配置 `max_output_tokens` 时生效，模型自身的 `maxOutputTokens` 更小时以更小者为准 |
| `default_reasoning_effort` | string | 引擎级默认推理档位（默认 `medium`）：Agent 与模型 profile 都没写 `reasoning.effort` 时使用；只对声明 `supportsReasoning`/`onlyReasoning` 且 `reasoning_efforts` 接受该档位的模型生效 |
| `models` | array | 可用模型 profile 列表 |

### Model Entry

| Field | Type | Description |
|-------|------|-------------|
| `id` / `name` | string | 模型标识；`name` 缺省时使用 `id` |
| `protocol` | string | `openai_chat`、`anthropic_messages` 或 `openai_responses` |

`protocol` 决定请求走哪种线上格式，三种互不兼容：

| 取值 | 请求路径 | 何时用 |
|---|---|---|
| `openai_chat` | `{base_url}/chat/completions` | 大多数开源模型与兼容网关（Chat Completions） |
| `anthropic_messages` | `{base_url}/messages` | Claude、Qwen 等 Messages API 模型，`max_tokens` 必填 |
| `openai_responses` | `{base_url}/responses` | OpenAI 的 GPT 系列：请求用 `input` 项，工具声明是扁平的，响应是 `output` 列表 |

同一个主机常常三种路径并存（`/openai/v1`、`/anthropic/v1`、`/openai/v1/responses`），所以
`base_url` 要跟着 `protocol` 选，不能只按厂商填。`providers[].discovery` 打开时，模型目录里
的 `recommended_api` 会自动决定这两项，用不着手写。
| `base_url` | string | Provider API 基地址 |
| `api_key` | string | API Key，支持 `${ENV_VAR}` |
| `stream` | boolean | 仅 `openai_chat` 生效：为 `true` 时发流式请求（SSE）并在本地聚合，同时用 `stream_options` 取 usage；缺省 `false` 走非流式请求。只接受流式的兼容网关必须打开（`heron init` 生成的 `openai_chat` 条目默认写 `true`） |
| `maxAllowedSize` | integer | 预留字段，**当前无读取方**；上下文上限实际取 `maxInputTokens` |
| `maxInputTokens` | integer | 最大输入 token 数 |
| `maxOutputTokens` | integer | 模型自身的单次输出上限；未显式配置时的引擎默认取它与 `default_max_output_tokens` 的较小值 |
| `temperature` | number | 模型默认 temperature；缺省则不发送 |
| `top_p` | number | 模型默认 top-p；缺省则不发送 |
| `top_k` | integer | 模型默认 top-k；缺省则不发送 |
| `repetition_penalty` | number | 模型默认重复惩罚；缺省则不发送 |
| `reasoning` | object | Provider-neutral 推理配置 |
| `supportsReasoning` | boolean | 是否允许推理配置 |
| `supportsToolCall` | boolean | 是否发送工具定义 |
| `supportsTemperature` | boolean | 是否允许发送 temperature |
| `supportsTopP` | boolean | 是否允许发送 top-p |
| `supportsTopK` | boolean | 是否允许发送 top-k |
| `supportsRepetitionPenalty` | boolean | 是否允许发送重复惩罚 |
| `supportsStructuredOutput` | boolean | 是否声明支持结构化输出 |
| `fallback` | string[] | 有序备选模型名列表；本模型失败时按顺序切换 |
| `cooldown_seconds` | integer | 失败后作为被动备选被跳过的秒数；缺省 600 |

能力字段没有配置时表示“未知”，不是“支持”或“不支持”。Provider 会根据
协议选择安全的发送策略；服务端明确返回不支持参数时，会尝试移除可选参数重试。

## 模型故障转移（fallback）

当模型因可重试错误（限流 429 / 服务端 5xx / 超时 / 网络故障）失败时，
引擎会按 `fallback` 声明的顺序切换备选模型。认证错误（401/403）、参数
错误（400）与额度/账单耗尽（`insufficient_quota` 等）不会重试，也不会触发切换；
错误体带 `retry_policy.retry: false` 时同样视为不可重试。
429 的 `retry_after` / `Retry-After` 会作为该模型共享的限流窗口，窗口内同模型的
其他调用等待窗口结束再发请求，不再各自撞一次限流。

```json
{
  "id": "gpt-4o",
  "name": "gpt-4o",
  "protocol": "openai_chat",
  "base_url": "https://api.openai.com/v1",
  "api_key": "${OPENAI_API_KEY}",
  "fallback": ["claude-sonnet", "deepseek-v3"],
  "cooldown_seconds": 60
}
```

完整的多级链示例（主 → 备 → 兜底）：

```json
{
  "model": "gpt-4o",
  "models": [
    {
      "id": "gpt-4o",
      "name": "gpt-4o",
      "protocol": "openai_chat",
      "base_url": "https://api.openai.com/v1",
      "api_key": "${OPENAI_API_KEY}",
      "fallback": ["claude-sonnet", "deepseek-v3"],
      "cooldown_seconds": 60
    },
    {
      "id": "claude-sonnet",
      "name": "claude-sonnet",
      "protocol": "anthropic_messages",
      "base_url": "https://api.anthropic.com",
      "api_key": "${ANTHROPIC_API_KEY}",
      "fallback": ["deepseek-v3"],
      "cooldown_seconds": 120
    },
    {
      "id": "deepseek-v3",
      "name": "deepseek-v3",
      "protocol": "openai_chat",
      "base_url": "https://api.deepseek.com/v1",
      "api_key": "${DEEPSEEK_API_KEY}"
    }
  ]
}
```

注意：即使 `claude-sonnet` 自己也声明了 `fallback`，调度时**只会遍历
`gpt-4o` 直接声明的链**（`claude-sonnet` → `deepseek-v3`），不会递归展开
`claude-sonnet` 的 `fallback`。最终兜底模型（`deepseek-v3`）通常不再声明
`fallback`，链在此自然终止。

语义：

- `fallback` 是扁平链，只遍历主模型直接声明的列表，不递归展开备选自身的
  `fallback`。
- 失败后该模型进入 cooldown 冷却（时长由 `cooldown_seconds` 决定，缺省
  600 秒），到期自动恢复。
- 冷却只影响被动备选的跳过；用户显式指定的主模型始终会尝试。
- cooldown 状态保存在进程内存中，不持久化，重启后重置。
- 实际使用的模型名会记录在 team.jsonl 的 `session.agent_turn.completed` 事件里，路径是
  `payload.call_result.requests[].model`（`requests` 是 snake_case，见
  `docs/context-management.md` §6.4）。

## providers[]：共享连接配置与动态发现

一个 Provider 通常服务多个模型，连接信息（`base_url`、`api_key`、`protocol`）
对所有模型相同。`providers[]` 把这份共享配置收成一份，并可选地把该 Provider
的 `/models` 目录拉下来，直接变成可用的模型条目。

两种来源可以混用：

- **静态条目**：写在 `models[]` 里，逐字段明确。
- **动态条目**：`providers[].discovery.enabled = true` 时，启动阶段从
  `models_url` 拉取目录并自动生成条目。

静态条目优先，动态条目补齐。一个模型只写一条静态条目、其余交给发现，是最常见
的用法。

### 结构

```json
{
  "model": "gw/model-a",
  "providers": [
    {
      "name": "gw",
      "protocol": "openai_chat",
      "base_url": "https://gateway.example.com/openai/v1",
      "api_key": "${GATEWAY_API_KEY}",
      "discovery": {
        "enabled": true,
        "models_url": "https://gateway.example.com/catalog/v1/models",
        "timeout_ms": 5000,
        "cache_ttl_seconds": 86400,
        "on_error": "static_only",
        "include": ["model-a*", "model-b*"],
        "exclude": ["*-deprecated"],
        "require_tool_call": true,
        "min_input_tokens": 64000,
        "max_models": 16,
        "name_prefix": "gw/",
        "defaults": { "maxOutputTokens": 32000, "stream": true },
        "overrides": { "model-a": { "maxOutputTokens": 128000 } }
      }
    }
  ],
  "models": [
    {
      "name": "gw/model-a",
      "provider_ref": "gw",
      "maxOutputTokens": 128000,
      "fallback": ["gw/model-b", "static-backup"]
    },
    {
      "name": "static-backup",
      "protocol": "openai_chat",
      "base_url": "https://api.example.net/v1",
      "api_key": "${BACKUP_API_KEY}",
      "maxInputTokens": 128000
    }
  ]
}
```

上例中 `gw/model-a` 同时出现在两份来源里：静态条目钉住输出上限与 fallback 链，
其余字段（上下文容量、能力位）来自目录。`gw/model-b` 只有动态来源。

### providers[] 字段

| Field | 必/选 | Description |
|-------|------|-------------|
| `name` | 必 | 引用键，`models[].provider_ref` 指向它 |
| `protocol` | 选 | `openai_chat`（默认）/ `anthropic_messages` |
| `base_url` | 必 | Provider API 根地址，请求发往 `base_url + "/chat/completions"` |
| `api_key` | 选 | 支持 `${ENV_VAR}`；留空时按协议回落到 `OPENAI_API_KEY` / `ANTHROPIC_API_KEY` |
| `discovery` | 选 | 见下表；缺省不发现，只提供共享连接配置 |

### discovery 字段

| Field | 默认 | Description |
|-------|------|-------------|
| `enabled` | `false` | 是否拉取目录 |
| `models_url` | `base_url + "/models"` | 目录地址；目录与 API 根不同路径的网关必须显式写 |
| `timeout_ms` | `5000` | 单次目录请求上限 |
| `cache_ttl_seconds` | `86400` | 目录缓存有效期；`-1` 表示不缓存 |
| `on_error` | `static_only` | `static_only` 保留静态模型继续启动；`fail` 让目录故障直接失败 |
| `include` / `exclude` | 空 | 按目录 `id` 匹配的 glob，`exclude` 优先。`include` 为空表示不筛选 |
| `require_tool_call` | `true` | 目录声明不支持工具调用的模型直接丢弃——它跑不了 Agent |
| `min_input_tokens` | `0` | 上下文容量低于此值的模型丢弃 |
| `max_models` | `64` | 单 Provider 最多贡献多少条，按 `id` 排序截断 |
| `name_prefix` | 空 | 加到模型匹配键前（不改 wire model id），避免多 Provider 同名冲突 |
| `defaults` | 空 | 给所有发现条目补的字段 |
| `overrides` | 空 | 按目录 `id` 给单条发现结果打补丁 |

`defaults` 与 `overrides` 不能修改 `name` 和 `id`：前者作用于所有条目，可改名字
会让整份目录塌成同一个键；要钉不同的 wire model，写一条静态条目。

### 目录字段如何映射

| 目录字段 | 注册表字段 |
|----------|-----------|
| `id` | `id`（wire model）与匹配键（加 `name_prefix`） |
| `limit.input`，缺省回退 `limit.context` | `maxInputTokens`；两者都缺的条目丢弃（没有上下文预算就无法调度） |
| `limit.output` | `maxOutputTokens` |
| `capabilities.tools.supported` | `supportsToolCall` |
| `capabilities.reasoning.supported` | `supportsReasoning` |
| `capabilities.structured_output` | `supportsStructuredOutput` |
| `capabilities.temperature` | `supportsTemperature` |
| `modalities.input` 含 `image` | `supportsImages` |
| `api["chat-completions"].base_url` | `base_url`（仅当 Provider 未声明时采用） |

能力字段缺省表示"未知"，不是"支持"也不是"不支持"；目录显式给出 `false` 时会
保留成"不支持"，引擎据此不发该参数。

`temperature` / `top_p` / `top_k` 不会从目录推断：能力为 `false` 的模型设了会被
服务端拒绝，能力为 `true` 的模型该用多少是人的决定。

### 合并语义

```text
静态条目（models[]，按文件顺序）
    +
动态条目（目录，按 id 排序）
    ↓
按 name 去重，静态在前
```

- 同名时静态条目为底、目录只补它没写的字段（`0` / `""` / `null` 视为未配置）。
- 静态条目的顺序不变：`model` 缺省时默认模型取第一条，把动态条目插到前面会
  悄悄改变部署实际跑的模型。
- 静态条目内部重名：保留第一条，其余丢弃。
- 不同 Provider 发现出同名模型：保留先声明的那个，并给出告警（用 `name_prefix` 区分）。

### 失败与缓存

| 情况 | `static_only`（默认） | `fail` |
|------|----------------------|--------|
| 超时 / 网络错误 / 5xx | 用缓存；无缓存则只剩静态模型，告警 | 启动失败 |
| 401 / 403 | 同上，错误日志指出 Key 未生效 | 启动失败 |
| 响应不是可识别的模型列表 | 同上，告警附响应摘要 | 启动失败 |
| 缓存可用但已过期、网络又失败 | 用过期缓存（`cache-stale`），保留目录条目 | 启动成功：模型池完整，只有数据可能过期 |

缓存文件是 `.agents/data/models-cache.json`，只存目录条目、不存任何凭据；文件
损坏按"没有缓存"处理，不阻断启动。Provider 的 `base_url` 或 `models_url` 变更会让
旧缓存失效——换了端点还沿用旧目录是最难排查的一类错配。

### 凭据边界

目录请求会带 `Authorization: Bearer <api_key>`，因此：

- `models_url` 的 host 必须与 `base_url` 一致，否则该 Provider 的发现被拒绝；
- `base_url` 是 `https` 时 `models_url` 不允许降级成 `http`；
- 日志只记 host、路径、状态码与条数，不记 Key。

### 观测

`--check-config` 会打印每个 Provider 的发现结果，包括过滤掉了多少条、为什么：

```text
gw           models: source=network fetched=116 kept=8 include -58 require_tool_call -41 min_input_tokens -9 elapsed=340ms
model pool: 9 profiles (static+discovery), default gw/model-a
```

离线或 CI 环境用 `HERON_MODEL_DISCOVERY=off` 关掉发现，只走静态条目与缓存。

## Agent 覆盖规则

参数合并优先级如下：

```text
settings.json 的 agents.<name> 覆盖
    >
settings.json 的 agents["*"] 覆盖
    >
Agent 显式配置（AGENT.md）
    >
models.json 当前模型条目
    >
Provider 默认值
    >
省略该参数
```

前两层是**部署策略**：它让同一个 `AGENT.md` 在不同部署里跑不同模型，而不必改
文件。字段级合并，只覆盖写了的字段；规则见
[settings.json 的 agents 段](settings.md#agents)。

推荐的 Agent 配置：

```yaml
model:
  model: gpt-4o-mini
```

只有需要特殊行为时才覆盖：

```yaml
model:
  model: gpt-4o-mini
  temperature: 0
  max_output_tokens: 8192
```

`max_tokens` 仍然可以读取，但只是旧配置兼容字段；新配置使用
`max_output_tokens`。

## Provider 差异

Heron 使用统一的内部模型配置，但不同 Provider 会转换成不同请求协议：

| 内部概念 | OpenAI-compatible | Anthropic |
|-----------|-------------------|-----------|
| 输出上限 | `max_completion_tokens` | `max_tokens` |
| 工具 | `tools` | `tools` + `input_schema` |
| 系统消息 | `system` message | 顶层 `system` |
| 推理 | `reasoning_effort` | `thinking` / `output_config` |
| 结构化输出 | `response_format` | `output_config.format` |

模型名称不会决定协议。`protocol` 和 `base_url` 才决定使用哪个 Provider。
例如通过 OpenAI-compatible Gateway 调用 Claude，仍然应该配置
`protocol: openai_chat`。

## Environment Variables

```json
{ "api_key": "${OPENAI_API_KEY}" }
```

如果配置显式引用了一个不存在的环境变量，Heron 不会静默使用其他 Provider
的 API Key。

## Override via CLI

```bash
export OPENAI_API_KEY=sk-xxx
heron --flow .agents/flows/blog.yml
```
