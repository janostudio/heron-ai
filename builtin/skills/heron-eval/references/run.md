# 跑一次、读结果、排障

## 命令顺序

```bash
# 0) 当前目录是用户工作区根（有 .agents/）
# 1) 校验题目（不花 token，不调模型）
heron eval check .agents/evals/cases

# 2) 跑：默认 1 次，输出 <workspace>/.agents/data/evals/runs
heron eval run .agents/evals/cases --workspace . --epochs 1

# 3) 看结果（表格 + 层级汇总 + 逐条明细）
heron eval results .agents/data/evals/runs --detail
heron eval results .agents/data/evals/runs --json
```

常用参数：

| 参数 | 含义 |
|---|---|
| `--workspace DIR` | 被测工作区（默认当前目录）；它的 `.agents/` 会被复制进运行副本，原工作区不变 |
| `--epochs N` | 同一题跑几次（默认 1；统计对比才用 ≥3，由用户决定） |
| `--timeout S` | 单次运行的墙钟超时（默认 600s） |
| `--output DIR` | 结果目录（默认 `<workspace>/.agents/data/evals/runs`） |
| `--arm repl-on\|repl-off` | 只对运行副本翻转 `tools.repl.enabled` 与工具声明做 A/B；默认 `keep` 完全不动用户配置 |
| `--model` | 只作结果里的标签；**实际模型来自工作区自己的 `.agents/models.json`** |

## 运行前提（环境）

- `heron` 可执行文件：就是当前这个二进制。
- eval 脚本：在 heron-ai 仓库 checkout 根目录执行时自动找到 `./eval`；否则设 `HERON_EVAL_DIR` 指向该 `eval/` 目录。
- Python（含 `inspect_ai`）用于 `run`：`check`/`results`/`view` 只用标准库。
  - `HERON_EVAL_PYTHON`：指向带 `inspect_ai` 的 python（不设就用 `python3`）。
  - `HERON_EVAL_BIN`：被测二进制；不设时 `run` 会从 eval 脚本所在 checkout 构建。
- 这些前提缺失时，`heron eval run` 会直接报错退出——把缺的那一项告诉用户，不要绕过。

## 结果怎么读

`heron eval results <dir> --detail` 每条 run 打印：

```text
[PASS] l1-report-total  level=l1 arm=keep valid=True quality=1.0 tokens=1234 rounds=3 stop=end_turn
  check turn_status=pass: stop_reason=end_turn error=none
  check file_exists=pass: 1 file(s) match 'out/*.md': out/report.md (42B)
  tools: Bash=1, Read=1, Write=1
  reply: wrote out/report.md with total 42
```

- `valid`（`execution_valid`）= 这次跑**作不作数**：超时、没拿到 JSON-RPC 响应、模型端点连不上、workspace 缺文件都会是 `False`，
  `invalid:` 行写明原因。**先修 invalid，再谈通过率**。
- `check ...=pass|FAIL|n/a`：每条断言的结论与 detail（detail 里就是要的信号）。
- `tools:`：本次实际调到的工具名与次数——用来补/改断言（先观察再断言）。
- 结果表上方按 `arm` 汇总，下面按 `level`（l1/l2/l3）汇总。
- 通过 = `valid=True` 且所有 applicable check 为 pass。`quality` 是适用检查的通过比例。

## 失败分诊

| 现象 | 判什么 | 怎么办 |
|---|---|---|
| `invalid: timeout after ...` | 任务太难或超时太短 | 先确认不是 agent 死循环；必要时 `--timeout` 调大，或缩短题目 |
| `invalid: ... has no .agents directory` / `no .agents/models.json` | `--workspace` 指错了 | 指到真正的工作区根目录 |
| `target agent not found` / `target team not found` | target 名字写错 | 用 `Config` 或目录名核对后改 `target.name` |
| `invalid: json-rpc error: ...config...` | 包装 flow 或用户配置校验失败 | 先在运行目录还原 `heron --check-config --flow <flow>` 的输出定位 |
| check FAIL：`file_exists` | agent 没生成预期文件，或 `input` 没说清输出路径 | 先看 `reply` 和 `tools:`；若输入没说清，改题；否则是 agent 问题 |
| check FAIL：`final_text_contains` | 回答措辞变了，或内容确实不对 | 看 `reply` 判断：措辞问题 → 改断言；内容缺失 → agent 问题 |
| check FAIL：`no_failed_tool_calls` | 模型踩了真实错误 | 看 detail 里的错误类：`permission_policy`/`internal` 是 agent 行为问题；`command_failed` 是预期红测就加 `ignore_classes` |

## 成本

- 每题 1 次就是一次完整的模型会话（多轮、带工具）；跑完结果里的 `tokens` 就是实际用量。
- 跑之前把“题目数 × epochs”说给用户；不要擅自加 epoch 或批量扩题。
