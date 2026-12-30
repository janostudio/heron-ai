# 对：配置字段对齐与迁移

解决的是「这套配置写于旧版本，要跟当前 heron 的字段表对齐」的工作流：找出没人在读的键、按当前三档判据决定去留、改完用机器可检的证据验证。只做有依据的键，不凭印象动配置。

## 1. 取数与候选

- `Config`：当前生效的定义；`Read` / `Bash`：磁盘上的 flow / team / agent / settings / models。
- 跑校验拿候选清单（stderr 每条 `unknown field` 都是一个键）：

```bash
heron --check-config --flow .agents/flows/<flow>.yml
```

- `--check-config` 只报 flow / team / agent 的 YAML 与 frontmatter 以及 `settings.json` 的未知键。**rule frontmatter、skill frontmatter 与 `models.json` 的未知键它不报**——这几处先跑脚本拿候选（只给候选，判不判由你）：

```bash
heron skill heron-meta scripts/keys_audit.py .
```

输出按组列出：rule frontmatter 的未知键与写错的 `scope.type`、未被任何 agent 列出的 rule/skill、孤儿目录、`models.json` 的未知键与以 `/chat/completions` 结尾的 `base_url`。

- 字段语义与三档判据查 `heron-ai-config` skill 的 `references/fields.md`（settings / models 分别看 `settings.md`、`models.md`）；审计判据表与处置规则见 `heron-ai-config` 的 `references/migrate.md`。

## 2. 逐条定性

按 `references/migrate.md` 的三类表给每条候选定性，**每条都要有依据**（`--check-config` 输出原文或 `fields.md` 的键）：

- 不在字段表 → 删；
- 在表里但「别写」→ 取舍（有具体已发生问题才留）；
- 等价 / 冗余写法 → 收紧成标准写法。

判不出的标「待确认」写进交付，不猜。

## 3. 修改与验证

- 「删静默无效键」同一判据可批量清理，验证判据是 `--check-config` 的 unknown 告警归零且加载仍通过（这类键不影响任何事件字段，不要求「预期哪个字段会变」）。
- 会改变行为的键（「别写」取舍、等价替换影响实际调用）仍按 `references/tune.md`：一次一个键，写预期、验证与回滚。
- 改完再跑一次 `--check-config`，把前后告警数写进交付；不要只贴结论。

## 4. 改不了的交给谁

`settings.json` 非热段与 `models.json` 无法经 `Define` 写入（见 `heron-ai-config` 的 `references/define.md`、`references/migrate.md`）：在交付里列「路径 + 键 + 建议值 + 需重启」，交人修改。

## 5. 完成判据

- 候选逐条有「删 / 留 / 待人工」结论与依据；
- 改完 `--check-config` 通过且未知字段告警消失；
- 待人工项已列出（路径、键、建议值、重启要求）。

## 6. 边界

- 不对没依据的键动手；不把风格偏好当「过时」。
- 不做无证据的预防性配置清理：候选只认 `--check-config` 与 `fields.md`。
- 改定义只走 `Define`，不用文件工具或 `Bash` 绕过。
