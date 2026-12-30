# 审：检查现有定义的分工、描述一致与重复

解决的是「这套配置现在健康吗」：角色之间有没有重复或缺口、各处描述是否一致、有没有只对当次会话成立的话和多余的话。只读，不改定义；要改走 `tune` 模式的单键实验。

## 1. 取数：生效定义 + 磁盘正文

- `Config`：当前生效的 flow / team calls / agent（看到的与运行时一致，且已含 settings 覆盖）。
- `Read` / `Grep`：磁盘上的 `AGENT.md`、team yml、`SKILL.md` 与 `references/*`、`rules/*`。
- 两者对不上时以 `Config` 为准（"改了没 reload" 本身就是一条发现）。
- 机械扫描先跑一遍（只给候选，判不判由你）：

```bash
heron skill heron-meta scripts/audit.sh .
heron skill heron-meta scripts/keys_audit.py .
```

`audit.sh` 输出三段：文件清单与行数、会话化候选行（高精度词：本次会话 / 当前会话 / 刚才 / 按要求 / 上一版 / 今天 / 昨天 等；漏的靠读正文时人工判）、跨文件重复句（归一化后 ≥ 24 字符、出现在 ≥ 2 个文件的行）。

`keys_audit.py` 输出分组候选：rule frontmatter 的未知键与写错的 `scope.type`（写错则 `ruleVisible` 恒 false，规则永不注入）、没有任何 agent `rules:` 列出的 rule、没被任何 agent `skills:` 列出的 skill 与没有 `AGENT.md` / 同名 yml 的目录、`models.json` 的未知键与以 `/chat/completions` 结尾的 `base_url`（字段语义是 API root）、以及各 agent 的空值写法。它只列候选——分工重叠/缺口、描述一致与否仍按下面五类检查逐条判。

## 2. 五类检查

### 2.1 分工重叠 / 缺口

把 `team.calls[].responsibility` 与每个 call 对应 agent 的职责句并排列出来：

- 两个 call / 两个 agent 对同一对象做同一决定（如两道 call 都各自判"要不要继续"、各自重查同一份数据）→ 分工重叠；
- 一件事没有任何角色认领，或产出没人消费（声明的 record 没人读、call 的输出没人接）→ 分工缺口；
- 两个 skill 的 `description` 触发条件互相覆盖，模型无法只凭问题挑中一个 → 合并或收窄触发条件（写法见 `heron-prompt` 的 `references/skill.md` §一）。

### 2.2 描述一致

- agent：`persona.role/goal/backstory` ↔ 正文职责句 ↔ team 里该 call 的 `responsibility`，三处说的是不是同一件事；结论不同就是不一致。
- skill：`description` 的「何时用 + 默认动作」↔ 正文分流表与 `references` 的实际内容。
- rule：`scope` / `paths` 与正文约束的对象一致。
- 完成判据与工具面一致：正文禁止的事，`tools.builtin` 里不应有对应工具。

### 2.3 重复

- 同一规则、字段表或流程出现在多处：常驻 body ↔ skill / references、多个 skill 之间、多个 agent 之间；
- 同一事实双写：留一处正文，其余用引用（"字段语义见 `heron-ai-config` 的 fields"）；
- 常驻 body 每轮付费，重复在常驻里代价最高；下沉是安全的。

### 2.4 会话化叙述

- 持久文本的读者是未来的模型与开发者，不是当次对话；候选行逐条判「换一个没见过那次对话的读者，这句话还成立吗」；
- 只对当时成立的交代（日期、「本次 / 刚才 / 之前 / 按要求」、「改成了 …」、排查或事故经过）删掉或改写成事实陈述；
- 判据与写法见 `heron-prompt` 的 SKILL.md「正文的读者」一节。

### 2.5 多余描述

- 「为什么这条重要」这类解释、装饰句：删掉模型行为不变的，删；
- 只出现一次的细节不该常驻 body（能下沉 skill references 就下沉）；
- 用词与 `heron-prompt` 的 `agent.md` §四同一条判据：**删掉哪一句，模型行为会变？**

## 3. 输出形状

一条发现一行：`[类别] file:line — 问题 → 建议动作`，类别取「分工重叠 / 分工缺口 / 描述不一致 / 重复 / 会话化 / 装饰」。

- 按 `blocking`（会让行为错、路由断、承接错）与 `suggest`（可改进）两档分；
- 五个类别逐类给结论，没发现的写「未发现」；判断不了的标「待确认」；
- 不贴整份文件，引用给到 `file:line`；
- 用户要求修时才动手：一次一个键，写预期与回滚（同 `tune.md`）。

## 4. 边界

- 只读审计，不改用户定义；改定义走 `Define`。
- 不把风格偏好当问题（用词、排版、示例措辞都不算缺陷）。
- 会话化候选里 `之前` / `上面` 可能出现在一般条件句里（"之前提过的场景"可接受，指向本次对话/本次改动的不行）——逐条判断，不批量删。
