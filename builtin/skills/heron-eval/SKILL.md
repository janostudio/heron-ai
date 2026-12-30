---
name: heron-eval
description: "给用户自己的 agent / team / flow 出评测题并跑起来：按层级（L1 agent / L2 team / L3 flow）把“怎么算做对了”落成确定性断言，写到 .agents/evals/cases/，用 heron eval check/run 跑一次并读结果。当用户说“评测一下我的 flow / team / agent 效果”“帮我造几道题评测一下”“这套配置跑得对不对”时使用"
# The workflow depends on these tools; the Agent's own tool list still decides
# what it can call.
tools:
  - Read
  - Write
  - Bash
  - Grep
  - Glob
---

# 评：给这套配置出题并跑一次

评测没有通用题库：用户做的是 coding、办公文档、图片生成、检索还是纯编排，只有用户和工件知道“怎么算做对了”（§2）。题目是工作区资产，写在 `.agents/evals/cases/`；仓库里 `eval/cases` 的题只是引擎自测，**不要拿来当模板**。

## 0. 九条规则（每道题都适用）

1. **先观察再断言**：第一版只写 `{"turn_status":"completed"}` 跑一次，从 `heron eval results --detail` 拿到实际调了哪些工具、产物落在哪、回复怎么说，再补 1–2 条断言。禁止凭想象写工具名、文件名或句子。
2. **一题一维**：一道题只测一个判断（做完了 / 用了某工具 / 产物内容对不对 / 派给了某 team / 记录有没有传下去）；否则失败无法归因。
3. **断言只选稳定事实**：文件路径、数字、结构、工具名、record 名、事件字段；`final_text_contains` 只放标识性词（`out/report.md`、`42`），不要放整句自由回答。
4. **不自己编通过标准**：用户说不清“怎么算过”时，只能按规则 1 先观察，再向用户确认一条。合法来源只有 §2 的四类。
5. **起始状态可复现**：题目的输入文件放 `fixtures/workspace/`，或 `fixture: workspace` 复制用户当前工作区；不依赖用户临时文件、外部网络、当前日期；从用户文件拷入要脱敏、控制大小。
6. **默认 1 题 × 1 次**：跑前告诉用户会调用真实模型（token/积分）；需要多次才有统计意义，由用户明确要求再加。
7. **失败先分诊**：`execution_valid=false` 是环境/端点/超时，不是判 agent；`passed=false` 先看是不是断言写错（fixture 缺文件、措辞变了、工具名不对）→ 改题；两者都不是才是 agent 的问题，进「调」模式。
8. **改了断言就重跑**：按规则 1 观察到工具名或产物后回填的断言，要再跑一次同一题才算交付；没重跑的必须在结论里写“断言未验证”，不能拿观察那一轮的结果冒充。
9. **`fixture: empty` 不认副本外的事实**：副本只有 `.agents/`，轨迹里出现用绝对路径读工作区之外的目录（`../`、`/abs/path`）时，这一题的通过不作为证据——换一个副本内就能判定的输入重出。

## 1. 三步走

1. **定层与目标**：用 `Config` 读出生效定义，按 §3 选 `target`。
2. **定“怎么算过”**：按 §2 问用户或从工件里取，落成 `metadata.checks`。
3. **写题 → 校验 → 跑 → 读结果**：

```bash
# 1) Write .agents/evals/cases/<level>-<slug>/dataset.jsonl（格式见 references/cases.md）
# 2) 校验（不花 token）
heron eval check .agents/evals/cases
# 3) 跑 1 次（默认输出 <workspace>/.agents/data/evals/runs）
heron eval run .agents/evals/cases --workspace . --epochs 1
# 4) 看结果
heron eval results .agents/data/evals/runs --detail
```

评测器编译在 `heron` 二进制里：被测引擎就是当前这个 `heron`，case 加载、断言与结果聚合都在二进制内，
不需要外部脚本、Python 或环境变量。细节见 `references/run.md`。

## 2. 通过标准只能来自四类来源

| 来源 | 什么时候用 | 断言 |
|---|---|---|
| 仓库 / 工件自带检查 | 代码任务有测试或构建命令 | `verify_command` |
| 产出物可机检 | 办公文档、报表、图片等落了文件 | `file_exists`（`glob` / `min_bytes`）、`file_contains`；（有脚本时）`verify_command` |
| 回答里的确定性事实 | 检索、问答 | `final_text_contains`、`final_text_matches`（正则） |
| 过程 / 编排事实 | 多 team、记录、异步、唤醒 | `team_activated`、`record_consumed`、`turn_origin`、`mailbox_roundtrip`、`transcript_isolated`、`no_parallel_team_turn` |

四类都不成立（“写得好不好”“图好不好看”“语气对不对”）→ **不出题**，或明确说明这只能人工看。不要用 LLM judge，也不要自造一条标准凑断言。

按领域的组合与反例见 `references/domains.md`；每条断言的写法与坑见 `references/checks.md`。

## 3. 三档层级

| 层级 | `target.kind` | 测什么 | 常用断言 |
|---|---|---|---|
| L1 Agent | `agent` | 单 agent 能不能完成、选对工具、错误后换策略 | `turn_status` + 产物 / 回答断言 |
| L2 Team | `team` | 一个 team 的多个 call、record 传递、隔离 | `turn_status` + `record_consumed` / `transcript_isolated` |
| L3 Flow | `flow` | 入口路由、跨 team 派发、异步回投 | `turn_status` + `team_activated` / `mailbox_roundtrip` |

用例目录按层级前缀命名：`l1-<slug>` / `l2-<slug>` / `l3-<slug>`，与 `target.kind` 一致。结果表按 `level`（l1/l2/l3）汇总。

## 4. 读结果与收口

- `heron eval results <run-dir> --detail`：每条 run 的 checks、invalid 原因、工具调用统计、回复摘要；加 `--json` 给机器读。
- `heron eval view <run-dir>`：只打汇总表（不含 detail），快速看通过/失败分布。
- 通过判据：`execution_valid=true` **且** checks 全部通过。先是 `invalid` 就修环境（模型端点、超时、workspace 缺文件），不算 agent 失败。
- 确认是 agent 的问题后，按 `heron-meta` 的 `references/tune.md`：一次只改一个键，写清“预期哪个字段会变、怎么验证、怎么回滚”。
- 收口时交：题目路径 + `heron eval results` 的结论（通过 / 未通过 + 失败断言原文）+ 若要改配置的一个键。

## 5. 红线

- 不改用户已有的 `AGENT.md` / team / flow / `models.json` / `settings.json` 权限——要改配置是「调」模式的事，不是出题。
- 不手工读写 `.agents/data/**` 里的评测产物，不论文件工具是否放行；跑出来的结果只用 `heron eval results` 读。
- 不把 `.agents/data`、`.agents/evals`、凭据或客户隐私拷进 fixture。
- 不跑大批次：默认 1 题 1 次；跑前说明成本。
- 结果留在默认目录：`eval run` 用默认输出（`<workspace>/.agents/data/evals/runs`），不要为“不污染”改写到临时目录；用户明确指定 `--output` 时，收口里要给那个路径。
- 不拿实时单跑当交付：只想确认能跑能回话不算评，一次实时对话即可；一旦要评效果，就落题并用 `heron eval run` 的断言结果说话。
- 不把仓库 `eval/cases` 的 Go 题照搬成用户题。
