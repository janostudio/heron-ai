# 旧配置审计与迁移

解决的是「手上的配置写于旧版本，字段表变了」这类判断：哪些键已经没人读、哪些键属「别写」，哪些只是写法冗余。写新配置看 `SKILL.md` 的三档判据；这份用于**反过来查旧配置**。

## 1. 先拿到机器清单

```bash
heron --check-config --flow .agents/flows/<flow>.yml
```

stderr 里每条 `warning: <file>: unknown field "<path>"`（可能带 `did you mean ...`）就是一个当前加载器不认识的键：flow / team / agent 的 YAML 与 frontmatter 都会被报。它是候选清单，不阻断启动。已移除但仍声明进结构体的旧键不在这条告警里——加载会直接失败并指出替代（第 2 节第四类），以错误文案为准。旧版本没有这条告警时，逐文件读 flow / team / agent 的 YAML 与 frontmatter，对照 `references/fields.md` 逐键核。

这条告警不覆盖 rule frontmatter、skill frontmatter 与 `models.json` 的未知键：先跑 `heron skill heron-meta scripts/keys_audit.py .` 拿这几处的候选清单，再逐条定性。

再读 `references/fields.md`（字段清单唯一定义处），必要时补 `references/settings.md`（settings 各段与「写了也不生效」的键）、`references/models.md`（models.json）。

## 2. 四类「对不上」的处置

| 对不上 | 判据 | 怎么处理 |
|---|---|---|
| 不在当前字段表 | `--check-config` 报 unknown field，或 `fields.md` 没有这个键 | **删**。YAML 非严格解码，写了也不生效 |
| 在表里但属「别写」/「默认即设计」 | `fields.md` 标别写；写了会缩小能力或制造失败面 | **取舍**：没有具体症状就删；确有症状才保留，并写出它解决的已发生问题 |
| 等价 / 冗余写法 | 默认就会自动注入（如声明 builtin 即直连、REPL 自动注入）、把默认值抄出来、旧别名 | **收紧**成更短的标准写法，行为不变 |
| 已移除但仍声明进结构体的旧键 | 加载直接报错，错误里写明替代（`loop.timeout`、`loop.max_parallel_tools`、`loop.max_same_tool_calls` / `max_no_progress_rounds` / `max_same_model_texts` / `max_repeated_reads` / `stuck_action`、`budget.max_model_rounds` / `max_tool_calls` / `max_wall_time`、`context.hard_limit_ratio` / `output_reserve_ratio` / `tool_output_ratio` / `microcompact_threshold_chars` / `microcompact_max_chars` / `recent_message_groups`） | **按报错里的替代改**：旧判停键挪进 `loop.stuck.*`，旧上下文比率删掉取引擎默认，余下看错误文案（见 `fields.md` 的 loop / context 节） |

## 3. 两类改动的验证不同

- **清理静默无效键**（第一类）：删了不改行为，验证判据是改完再跑 `--check-config` —— 告警归零、仍加载通过。这类可以按同一判据批量清理，不受「一次一个键」约束。
- **会改行为的键**（「别写」取舍、等价替换影响实际用法时）：仍按 `tune.md` 一次一个键，写清预期哪个字段变、怎么验证、怎么回滚。
- **已移除旧键**（第四类）：当前是加载失败，改成替代键后 `--check-config` 通过、且替代键声明的行为在事件里出现（如 `loop.stuck.*` 的判停事件）。

## 4. 改不了的：只报告

- `settings.json` 的非热段（`references/define.md` 里列的 `permission_mode` / `server` / `logging` / `web` / `mcp` / `env` / `im` / `tools.bash|image|judge|speech|repl`）：`update_settings` 拒绝写入，只能列出「文件 + 键 + 改成什么」交人工改并重启。
- `models.json` 同样只报告。

## 5. 完成判据（收口前逐条对）

- 候选清单每条都有结论：**删 / 留 / 待人工**，且依据指到 `--check-config` 输出或 `fields.md` 的键。
- 改完再跑一次 `--check-config`：未知字段告警消失、加载仍通过。
- 有非热段 settings 或 models.json 的待人工项时，在交付里列清路径、键与建议值。
