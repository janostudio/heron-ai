---
name: heron-prompt
description: "写 agent / rule / skill 三类产物的正文，以及引擎级提示词（工具描述、派发提示、系统模板）。当要新写或改写这些文字、或不确定一段话该放常驻还是按需读时使用"
tools:
  - Read
  - Grep
  - Glob
  - Define
---

# 三类产物的正文

管**文字**，不管**字段**。同一份文件的 frontmatter 归 `heron-ai-config`（`references/fields.md`）；这里只回答"这几百字怎么组织"。

三类产物都是「frontmatter + 正文」，但引擎读它们的时机不同，写法就必须不同：

| 产物 | 正文在哪 | 什么时候进上下文 | 成本 |
|---|---|---|---|
| agent | `AGENT.md` 的 body | 每轮都进 system prompt | 全量，每轮付 |
| rule | `.agents/rules/<name>.md` 的正文 | 不写 `paths` 就常驻；写了 `paths` 则在工具触达匹配路径时注入 | 常驻部分每轮付 |
| skill | `SKILL.md` 正文 + `references/*` | 只有 description 常驻；正文由模型按需 `Read` | 索引一行 |

**写之前先定一件事：这段话会被读几次。** 判据与取舍见 `references/layers.md`。

三类产物都走 `Define` 落盘，文件工具对这些路径的写入会被拒绝：

| 产物 | 怎么落盘 |
|---|---|
| agent 的 `AGENT.md` | `Define({action: "create_agent", mode: "upsert", spec: {name, body, ...}})`；只改几句用 `body_edits` |
| rule | `Define({action: "create_rule", spec: {id, content, scope, paths}})`；挂在某个 agent 名下时加 `spec.agent` |
| skill 的 `SKILL.md` 与 `references/*` | `Define({action: "create_skill", spec: {name, description, body, files, ...}})`；`files` 的键是 skill 目录内的相对路径 |

`Define` 带结构校验，写完 reload。用 `Bash` 绕过文件工具的拒绝去改这些文件，等于绕过校验。

**只改正文不用跑 `--check-config`。** 它校验的是结构（frontmatter、引用、字段），正文是它读不到的字符串。改 body、改 rule 的规则正文、改 references——改完就可以报结果。只有把一段话**换了位置**（从 body 挪进 rule、给常驻 rule 加 `paths` 变成条件 rule）才动到了结构，那种才算"改了配置"。

## 先选情形

| 情形 | 读这份 | 交什么 |
|---|---|---|
| 从职责写出一段 `AGENT.md` body | `references/agent.md` | 职责句 + 完成判据 + 与工具清单的一致性 |
| 写一条 rule 的正文 | `references/rule.md` | 常驻还是条件触发的决定 + 判据式正文 |
| 写 `SKILL.md`、或把一份长正文拆成 references | `references/skill.md` | description + 入口正文 + 分层后的参考表 |
| 写工具描述、派发提示或引擎级提示词模板 | `references/best-practices.md` | 判据式文本 + 装配条件 |
| 不确定某句话该放哪一层 | `references/layers.md` | 层归属 + 它凭什么在这一层 |

判断不了就问一句，不要三条路一起走。

## 一条贯穿全部的规矩

正文的读者是**模型**，不是人。

- 人需要理由，模型需要**判据**和**归类**。"这条很重要，请务必遵守"对模型无用；"那不是另一种读法，那是绕过隔离"有用，因为它把没被列举的情况挂到了已知类别上，模型遇到新手法时能自己归类。
- 理由写在给人读的那一层：本 skill 的 references、配置注释、PR 描述、`knowledge/`。
- 唯一例外：**理由本身就是判据**时写进正文。"输出会被 TTS 朗读"能推出全部标点规则，它省的是穷举，所以要写。

## 写给未来的读者，不是写给本次会话

持久文本（`AGENT.md`、rule 正文、`SKILL.md` 与 references）由以后的会话和后来的人阅读，他们没有这次对话。

- 不写只对本次对话或本次改动成立的话：日期、「本次 / 这次 / 刚才 / 之前 / 按要求」、「改成了 …」、排查或事故经过。
- 判据：换一个从未见过本次对话的读者，这段话仍然成立、不必追问。
- 需要留下的信息改写成事实陈述；理由与经过写在回复、PR、`knowledge/` 或 references 里。

## 写完之后自检四句

1. **它会不会每轮都被读到？** 会——那么长度和里面每一句"为什么"都要再过一遍。
2. **它和 frontmatter 互相抵消吗？** 正文说"不要读代码"，`tools.builtin` 里有 `Read`，模型会去读。
3. **违反它会在哪个可观测项上露出来？** `stop_reason`、record、tool_call 计数都答不出，说明这是愿望，不是判据。
4. **换一个没见过本次对话的读者，它仍然成立吗？** 不成立就是面向会话的交代——删掉或改写成事实陈述。

四句都答得出再交给用户。
