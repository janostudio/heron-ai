# 可选能力工具：Image、Judge、Speech

三个工具默认都**不存在**，写入配置才被注册。前两个要同时满足三件事，缺一件
模型就看不到它：

| 条件 | 检查方式 |
|---|---|
| `settings.json` 的 `tools.<name>.enabled: true` | 文件里有没有这一段 |
| 目录里有对应类型的模型（`type: image` / `type: decision`） | `--check-config` 的 `image tool` / `judge tool` 一行 |
| agent 的 `tools.builtin` 里列了 `Image` / `Judge` | 该 agent 的 AGENT.md；**写错工具名不报错**，只是模型看不见 |

`Speech` 走另一条路：它的 TTS 服务不会出现在 provider 的模型列表里，所以不需要
目录条目，而是把 `base_url` / `api_key` / `model` 直接写在 `tools.speech`。

三种输出要分清：

| `--check-config` 输出 | 含义 |
|---|---|
| 没有这一行 | `tools.<name>.enabled` 没开（默认就是没开） |
| `image tool: disabled (…)` | 开了，但目录里没有对应 `type` 的模型 |
| `image tool: enabled (model X)` | 注册就绪；agent 的 `tools.builtin` 里还要列 `Image` / `Judge` |
| `speech tool: disabled (…model is empty)` | 少了 `model`（它没有默认值）或 `base_url` |

派活类工具（`Team` / `Spawn` / `Collect` / `ListTeams` / `TeamSession`）不在这里，
见 `handoff.md`。

> **这三个键会被误报成未知设置**：`--check-config` 会打印
> `warning: unknown setting "tools.image"`（`judge` / `speech` 同理），因为它的未知键
> 清单只登记了 `tools.repl` 与 `tools.restricted_bash_phrases`。配置是生效的——以紧跟着
> 的那行 `image tool: …` / `judge tool: …` / `speech tool: …` 为准，忽略这条警告。

## Image：生成或编辑一张图

### 什么时候用

- 需要一张**图片产物**（插图、示意图、图标），且希望它落在工作区里。
- 基于已有图片做修改（透明背景、换风格、改构图）。

**不要**用它"看懂一张图"——那是 `Read` 的事：`Read` 能打开图片文件，模型能直接看到内容。

### 参数

| 参数 | 说明 |
|---|---|
| `prompt` | 必填。想要的画面或修改说明 |
| `action` | `generate`（默认）/ `edit` |
| `source` | `action=edit` 时必填：源图路径（相对工作区） |
| `size` | 如 `1024x1024`；留空用 `tools.image.size` |
| `quality` | `low` / `medium` / `high`；留空用服务商默认 |
| `output_path` | 保存路径（相对工作区）；留空写 `.agents/data/media/` |

### 它返回什么

**一个路径，不是图片字节**：

```
已生成图片（1024x1024，png，184 KB）：.agents/data/media/generate-20260101-120000.png（可用 Read 查看）
```

想看图就 `Read` 那个路径；想引用给用户就在回复里写路径。这样图片不会挤进上下文，只有真要看的回合才加载。

### 坑

- **不覆盖同名文件**：`hero.png` 存在时写 `hero-2.png`。所以"重新生成同一张"会得到新文件，旧文件还在。
- **超时默认 120 秒**。超时返回失败而不是挂住回合；重试或换更快的模型。
- **编辑是 multipart 上传**源图，源图必须在工作区内（`source` 走工作区路径解析）。
- **每次调用都计费**。是否值得由 agent 判断；调用量由 `loop.max_rounds` 与 `runtime.max_parallel` 兜住。

## Judge：问一个能分支的判定

### 什么时候用

需要一个**可直接分支的结论**，而不是一段解释：

- "这个改动要不要触发全量回归？" → `yes` / `no`
- "该谁处理？" → `backend` / `frontend`
- "紧急程度？" → 一档评分

### 什么时候不用

| 需求 | 该用什么 |
|---|---|
| 需要解释、推理过程、建议 | 普通模型（这个工具不生成文本） |
| 想让**流程**改走别的 Team | `call.type: classify` + `on_proceed.from_record`——工具结果只能回到模型，改变不了下一个执行者 |
| 确定性规则就能判 | 直接写代码/脚本，不必花钱调模型 |

### 参数

| 参数 | 说明 |
|---|---|
| `state` | 必填。判定**唯一**依据：现象、证据、已知条件。写成判定器能读懂的材料 |
| `questions` | 必填，1–8 个。每项含 `id`、`type`、`instructions`；`choice` 加 `options`，`score` 加 `levels` |
| `verdict_from` | 多个问题时建议指定：用哪个问题的答案作为结论 |

三种问题类型：

| `type` | 你问 | 你得到 |
|---|---|---|
| `noul` | 一个是否问题 | `yes` / `no`（概率按 `tools.judge.noul_threshold` 折算，原始概率在置信度里） |
| `choice` | 一组标签 | 选中的标签 + 各选项概率 |
| `score` | 有序档位 | 加权分 |

### 它返回什么

```
结论：yes
- needs_code: yes（置信度 0.82）
```

`state` 写得含糊，结论就含糊——它不会追问，也不会自己找证据。所以**先查清楚，再判定**：把查到的文件、错误、数据放进 `state`。

### 坑

- **`noul` 返回的是概率**，不是布尔。阈值在 settings 里，默认 0.5；调阈值会改变同类材料的结论。
- **多问题不写 `verdict_from` 时**，结论取"唯一那一个问题"；多个问题又没有指定，等于让调用方猜。
- **计费按输入 token 算**（判定模型的计费方式），别把整份日志塞进去。
- 它**不会**因为资料不足而拒绝回答。资料不足时它会给出一个低置信度的结论——所以置信度值得看。

## Speech：把文本变成音频文件

### 什么时候用

需要一个**能播放的音频产物**（配音、提示音、语音回复），并希望它落在工作区里。

模型自己听不到音频，所以这个工具交付的是"文件存在且多大"，不是"念得对不对"。

### 参数

| 参数 | 说明 |
|---|---|
| `text` | 必填。要合成的文本 |
| `voice` | 音色。`openai` 是名字（`alloy` / `nova` …），`elevenlabs` 是 voice id；留空用 `tools.speech.voice` |
| `format` | `mp3` / `wav` / `opus` 等；留空用 `tools.speech.format` |
| `speed` | 0.25–4.0；留空用服务商默认。**`elevenlabs` 没有这个字段**，传了也不会发 |
| `output_path` | 保存路径（相对工作区）；留空写 `.agents/data/media/speech-<时间戳>.<format>` |

### 它返回什么

**一个路径，不是音频字节**：

```
已生成语音（openai，mp3，96 KB）：.agents/data/media/speech-20260101-120000.mp3
```

metadata 带 `provider` / `model` / `voice` / `format` / `bytes` / `path`。

### 坑

- **不覆盖同名文件**：给固定 `output_path` 再生成一次，得到 `x-2.mp3`。
- **超时默认 60 秒**（`tools.speech.timeout_ms`）。长文本要么切段，要么抬超时。
- **`elevenlabs` 必须有 voice id**：`tools.speech.voice` 或调用时传，否则报
  `elevenlabs 需要一个 voice id`。它的输出格式是查询参数，不是请求体字段。
- **`speed` / `instructions` 只有 openai 形状有**：换 provider 后这两个值被忽略。
- **每次调用都计费**，调用量同样由 `loop.max_rounds` 与 `runtime.max_parallel` 兜住。

## 三者的共同点

- 都是**可选能力**，默认关闭；写入配置才存在。
- `Image` / `Judge` 需要模型目录里对应类型的模型（`type: image` / `type: decision`）；
  `Speech` 自带 endpoint，不进目录。
- 都**不能**改变下一个执行者是谁。
