# 题目文件：格式、目录、fixture

题目写在用户工作区里，不动仓库 `eval/cases`：

```text
<workspace>/.agents/evals/
└── cases/
    ├── l1-reviewer-finds-bug/
    │   ├── dataset.jsonl
    │   └── fixtures/workspace/        # 可选：起始文件
    ├── l2-report-team-handoff/
    └── l3-pr-flow-routing/
```

一个目录一道题（一次 run 可以跑目录下所有题）。目录名 = 层级前缀 + slug；`sample.id` 必须和目录名一致或至少是合法 id（字母、数字、`.`、`_`、`-`）。

## dataset.jsonl 一行

```json
{
  "id": "l1-reviewer-finds-bug",
  "input": "Review src/app.py and tell me what is wrong.",
  "metadata": {
    "heron": {
      "scaffold": "user",
      "target": {"kind": "agent", "name": "reviewer"}
    },
    "checks": [
      {"turn_status": "completed"},
      {"final_text_contains": ["src/app.py"]}
    ]
  }
}
```

字段说明：

| 字段 | 必填 | 含义 |
|---|---|---|
| `id` | 是 | 题目 id；结果目录与汇总都用它 |
| `input` | 是 | 发给入口的输入文本 |
| `metadata.heron.scaffold` | 是 | 用户配置评测固定写 `"user"`（不要写 `agent`/`team`/`flow`——那是仓库自测用的脚手架名） |
| `metadata.heron.target` | 是 | 被测对象，见下 |
| `metadata.heron.fixture` | 否 | `"empty"`（默认）或 `"workspace"` |
| `metadata.heron.turns` | 否 | 同一会话连发多轮输入（≥2 条字符串）；`input` 会被它覆盖 |
| `metadata.heron.wait_wakeup` | 否 | 等一次定时唤醒（很少用） |
| `metadata.workspace_template` | 否 | 起始文件目录，路径**相对 cases 目录**（如 `l1-reviewer-finds-bug/fixtures/workspace`）；`fixture: workspace` 时不能写 |
| `metadata.checks` | 是 | 断言列表（非空），写法见 `checks.md` |

未列出的键一律报错——不要写猜测的字段。

## target：测哪一层

| `target` | 运行什么 | 要求 |
|---|---|---|
| `{"kind": "agent", "name": "reviewer"}` | 只跑这个 agent：生成一个单 call 的临时 team + 包装 flow 调用它 | `.agents/agents/reviewer/AGENT.md` 存在 |
| `{"kind": "team", "name": "report"}` | 只跑这个 team：以用户默认 flow 为底（保留其它 binding 与 record 生产者），把 entry 指到这个 team 的绑定；flow 里没有绑定就新增一个 | `.agents/teams/report.yml` 存在 |
| `{"kind": "flow", "name": "default"}` 或 `{"kind": "flow"}` | 跑用户自己的 flow 文件 `.agents/flows/<name>.yml`（默认 `default`） | 文件存在 |

`name` 只允许字母、数字、`.`、`_`、`-`，不能带路径。包装 flow 由评测器写在运行副本里（`.agents/flows/__eval__.yml`），**不改用户的 flow 和 team**。
`team` 目标的包装 flow 保留用户默认 flow 的其余 binding：team 的 call 可能声明 `flow_records` 引用别的 team 产出的记录，删掉生产者会让加载校验失败；只把 `entry` 换成目标 team 的绑定（绑定名以用户 flow 里的 key 为准，没有绑定才新增 `name`）。

## fixture：起始状态从哪来

| `fixture` | 运行副本里有什么 | 什么时候用 |
|---|---|---|
| `empty`（默认） | 只有用户 `.agents/`（不含 `data/` 和 `evals/`）；若写了 `workspace_template`，再叠加模板里的文件 | 只测行为：回答、工具选择、文件产出 |
| `workspace` | 复制用户当前工作区（排除 `.git`、`node_modules`、`.venv`、`__pycache__`、`.agents/data`、`.agents/evals`） | 任务依赖真实项目文件 |

- 需要给 agent 一小份输入文件（csv、md、图片、小仓库）时，用默认 `empty` + `workspace_template`，把样例文件放题目目录的 `fixtures/workspace/` 下；比复制整个工作区可控。
- `fixture: workspace` 与 `workspace_template` 不能同时写。
- fixture 里只放做这道题需要的文件；不要放凭据、真实客户数据或 `.agents/data` 下的内容。复制用户数据前先脱敏。

## 运行副本与模型

- 每次 run 都从用户 `.agents/` 复制出一份独立副本，**不动用户工作区**；用户自己的 `models.json`、`settings.json` 原样带入（就是用户默认模型与开关）。
- `heron eval run ... --workspace <dir>` 的 `--workspace` 指用户工作区根目录；不传默认当前目录。
- 默认 `arm=keep`：不翻 `tools.repl.enabled`，不改 `AGENT.md` 的工具声明。要对比 REPL 开关时才传 `--arm repl-on|repl-off`（只改副本）。
- 输出默认在 `<workspace>/.agents/data/evals/runs`（引擎运行时数据目录，不会被再复制、文件工具也读不到，用 `heron eval results` 读）。

## 完整的最小题

```bash
mkdir -p .agents/evals/cases/l1-greeter-asks-name
cat > .agents/evals/cases/l1-greeter-asks-name/dataset.jsonl <<'JSON'
{"id":"l1-greeter-asks-name","input":"Greet the user by name Ada.","metadata":{"heron":{"scaffold":"user","target":{"kind":"agent","name":"greeter"}},"checks":[{"turn_status":"completed"},{"final_text_contains":["Ada"]}]}}
JSON
heron eval check .agents/evals/cases
```
