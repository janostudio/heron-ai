# heron eval

`heron eval` evaluates the harness itself: it runs case workspaces through
`heron --json-rpc`, normalizes the session event logs, evaluates deterministic
checks, and writes per-run artifacts.

Everything needed to run it lives in this repository:

- `eval/cases/` — repository benchmark cases and fixture workspaces
- `eval/scaffolds/` — `.agents/` templates for `agent` / `team` / `flow` cases
- `eval/heron_*.py` — runner, event normalizer, checks, CLI
- `eval/test_heron_eval.py` — Python unit tests (no model or `inspect_ai` needed)

The same runner also evaluates **a user's own workspace** (`scaffold: "user"`,
cases under `.agents/evals/cases/`), using the workspace's own `.agents/`
definitions, model registry and settings. The authoring rules for that mode are
the built-in `heron-eval` skill (`builtin/skills/heron-eval/SKILL.md`); see
[Evaluating a user workspace](#evaluating-a-user-workspace) below.

## Requirements

- Go toolchain matching `go.mod` (the runner builds the engine from the current
  checkout automatically)
- Python 3.10+
- Python package `inspect_ai` (tested with `0.3.298`) — only needed by
  `heron eval run`; `check`, `results` and `view` use the standard library
- A model endpoint (base URL, API key, model id) that speaks `openai_chat` or
  another supported protocol

## Quick start

Run from the repository root.

```bash
# 1. Python environment for inspect_ai
python3 -m venv .venv-eval
.venv-eval/bin/pip install "inspect_ai==0.3.298"

# 2. Local, uncommitted eval config (gitignored)
cp eval/config.example.json eval/config.local.json
# edit eval/config.local.json: model, base_url, api_key, protocol

# 3. Build the CLI wrapper (the runner builds the engine under test too)
go build -o bin/heron ./cmd/server

# 4. Validate cases without a model
./bin/heron eval check eval/cases

# 5. Run all cases with the default arm (repl-on)
HERON_EVAL_PYTHON=.venv-eval/bin/python \
  ./bin/heron eval run eval/cases --arm repl-on --epochs 1 --output eval/runs

# 6. Read the result table or JSON
./bin/heron eval results eval/runs
./bin/heron eval results eval/runs --json
./bin/heron eval results eval/runs --detail
./bin/heron eval view eval/runs
```

Notes:

- `heron eval` looks for `eval/heron_cli.py` relative to the working directory.
  Run it from the repository root, or set `HERON_EVAL_DIR=/path/to/repo/eval`.
- `heron eval run` builds the binary under test from the current checkout into
  `<output>/.heron-eval/bin/heron-<commit>[-dirty]` and records its version in
  each `result.json`. Set `HERON_EVAL_BIN` to evaluate a prebuilt binary
  instead.
- `eval/config.local.json` and `eval/runs*/` are gitignored. Run workspaces
  contain `.agents/models.json` with the configured API key — do not commit or
  share run directories.

## Configuration

Config lookup order:

1. `--config <path>`
2. `HERON_EVAL_CONFIG=<path>`
3. `<repo>/eval/config.local.json`
4. `<cwd>/eval/config.local.json`
5. `<cwd>/.agents/models.json`

`eval/config.example.json` (top-level endpoint):

```json
{
  "model": "gpt-4o-mini",
  "base_url": "https://api.openai.com/v1",
  "protocol": "openai_chat",
  "api_key": "sk-your-key",
  "arm": "repl-on",
  "epochs": 1,
  "timeout": 600,
  "output": "eval/runs"
}
```

A `models` list is also accepted (the same shape as `.agents/models.json`):

```json
{
  "model": "your-model-id",
  "models": [
    {
      "id": "your-model-id",
      "name": "your-model-id",
      "protocol": "openai_chat",
      "base_url": "https://api.openai.com/v1",
      "api_key": "sk-your-key"
    }
  ]
}
```

Any string value may reference an environment variable with `${NAME}`; it is
expanded from the environment and an unset variable is an error.

CLI flags override the config: `--model`, `--arm`, `--epochs`, `--timeout`,
`--output`, `--config`, `--workspace`.

Environment variables:

| Variable | Purpose |
|---|---|
| `HERON_EVAL_PYTHON` | Python interpreter used to run `heron_cli.py` (default `python3`) |
| `HERON_EVAL_DIR` | Directory containing `heron_cli.py` (default `./eval`) |
| `HERON_EVAL_CONFIG` | Config file path when `--config` is not passed |
| `HERON_EVAL_MODEL` | Model id override |
| `HERON_EVAL_BASE_URL` | Endpoint override |
| `HERON_EVAL_API_KEY` | API key override |
| `HERON_EVAL_PROTOCOL` | Protocol override (default `openai_chat`) |
| `HERON_EVAL_BIN` | Prebuilt binary under test (skips auto-build) |
| `HERON_EVAL_VERIFY_TIMEOUT` | Per-`verify_command` check timeout in seconds (default `120`) |

## Arms

| Arm | Meaning |
|---|---|
| `repl-on` (default for repository cases) | `tools.repl.enabled: true`; code tools are exposed through the `REPL` tool |
| `repl-off` | `tools.repl.enabled: false`; code tools (`Bash`, `Read`, `Write`, `Grep`, `Glob`) are called directly |
| `keep` (default for user cases) | run copy keeps the workspace's own tools and settings untouched; `--arm repl-on/off` overrides it on the copy only |

The two REPL arms use the same binary, model, cases and fixtures; only the REPL
switch differs. Use `--arm repl-off` only when you explicitly need the A/B
baseline.

## Cases

Each case lives in `eval/cases/<id>/`:

```text
eval/cases/<id>/
  dataset.jsonl        one sample definition
  fixtures/repo/       copied into the run workspace (workspace_template)
  solution/solve.sh    optional reference solution for fixture sanity checks
```

`dataset.jsonl` schema:

```json
{
  "id": "l1-convergence-rename",
  "input": "user prompt sent to heron",
  "metadata": {
    "heron": {
      "scaffold": "agent",
      "turns": ["optional", "multi-turn inputs"],
      "wait_wakeup": false
    },
    "workspace_template": "l1-convergence-rename/fixtures/repo",
    "checks": [
      {"turn_status": "completed"},
      {"verify_command": {"command": "go test ./...", "expect_exit": 0}},
      {"tool_call_streak": {"tool": "Bash", "max": 6}},
      {"no_failed_tool_calls": true}
    ]
  }
}
```

- `scaffold`: template directory under `eval/scaffolds/`
  (`agent`, `team`, `team-isolation`, `flow`, `flow-route`, `flow-handoff`), or
  `user` to evaluate the workspace's own `.agents/` (see below)
- `turns` (optional): when present, `heron eval run` sends each entry as a
  consecutive turn on the same session instead of using `input` once
- `workspace_template`: path under `eval/cases/` (optional with `scaffold: user`)
- `target` / `fixture` (only with `scaffold: user`): see
  [Evaluating a user workspace](#evaluating-a-user-workspace)

Run `heron eval check eval/cases` after editing a case; it validates every
check name, argument shape, scaffold and fixture path.

## Checks

| Check | Argument | Meaning |
|---|---|---|
| `turn_status` | `"completed"` or a stop reason | Final turn ended with the expected status (`completed` means `stop_reason=end_turn` and no error) |
| `verify_command` | `{"command", "expect_exit"}` | Run a shell command in the run workspace and compare the exit code |
| `tool_call_streak` | `{"tool", "max"}` | Longest consecutive repeat of the same tool with identical arguments |
| `no_failed_tool_calls` | `true`/`false` or `{"max", "ignore_classes"}` | Count failed tool calls after optionally ignoring error classes |
| `tool_called` | `{"name", "times": {"min", "max"}}` | Tool call count bounds |
| `tool_arguments` | `{"name", "match": {"arg": "value"}}` | Some call of that tool matches every listed argument (strings are substring-matched, other values compared for equality) |
| `final_text_contains` | `["text", ...]` | Required substrings in the final reply (case-insensitive) |
| `final_text_matches` | `"regex"` | Regex that must match the final reply |
| `file_exists` | `{"glob", "min_bytes"}` | At least one workspace file matching the glob (and reaching `min_bytes`) |
| `file_contains` | `{"glob", "text"}` | Some workspace file matching the glob contains the text |
| `team_activated` | `{"team", "times": {"min", "max"}}` | Team turn activation count bounds |
| `record_consumed` | `{"name"}` | A shared record with this name was consumed (`session.record.consumed`) |
| `transcript_isolated` | `{"calls", "markers"}` | Per-call transcripts exist and only contain their own marker |
| `no_parallel_team_turn` | `true`/`false` | No two turns of the same team overlap |
| `turn_origin` | `{"origin"}` or `{"order", "unique"}` | First turn origin / ordered unique origins |
| `mailbox_roundtrip` | `{"team"}` | Dispatch → result → activator wake-up roundtrip for a team |
| `survives_compaction` | `{"text"}` | After a compaction event, the text is still in retained input/summary (`applicable=false` when no compaction occurred) |

Checks that cannot apply report `applicable=false`; quality is the fraction of
applicable checks that passed.

## Evaluating a user workspace

A user case tests the workspace's own configuration rather than a shipped
scaffold. It lives in the workspace (usually written by the `meta` agent from
the `heron-eval` skill):

```text
<workspace>/.agents/evals/cases/<level>-<slug>/dataset.jsonl
```

```json
{
  "id": "l1-reviewer-finds-bug",
  "input": "Review src/app.py and tell me what is wrong.",
  "metadata": {
    "heron": {
      "scaffold": "user",
      "target": {"kind": "agent", "name": "reviewer"},
      "fixture": "empty"
    },
    "checks": [
      {"turn_status": "completed"},
      {"final_text_contains": ["src/app.py"]}
    ]
  }
}
```

- `scaffold: "user"` copies the workspace's `.agents/` (excluding `data/` and
  `evals/`) into the run workspace, and does **not** overwrite `models.json` or
  `settings.json` — the run uses the user's own model and switches.
- `target` names what is exercised: `{"kind": "agent", "name": "<agent id>"}`,
  `{"kind": "team", "name": "<team id>"}` or `{"kind": "flow", "name": "default"}`
  (name optional). For an agent or team target the runner writes a wrapper flow
  (`.agents/flows/__eval__.yml`) in the run copy that reuses the user's own
  definitions; user files are never edited.
- `fixture`: `"empty"` (default; only `.agents` plus an optional
  `workspace_template`) or `"workspace"` (copy the user's workspace root minus
  `.git`, `node_modules`, `.venv`, `__pycache__`, `.agents/data`, `.agents/evals`).
- `arm` defaults to `keep`; pass `--arm repl-on|repl-off` to A/B only the copy.
- `--workspace <dir>` selects the user workspace (default `.`); when every case
  uses `scaffold: user`, no eval config is needed and the output defaults to
  `<workspace>/.agents/data/evals/runs`.

```bash
heron eval check .agents/evals/cases
heron eval run .agents/evals/cases --workspace . --epochs 1
heron eval results .agents/data/evals/runs --detail
```

`results` adds a per-level table (l1/l2/l3 from `target.kind`) and, with
`--detail`, per-run checks, invalid reasons, tool name counts and a reply
excerpt. Cases are validated the same way as repository cases.

## Run outputs

`--output <dir>` contains:

```text
<output>/
  <case-id>/<arm>/<run-id>/
    result.json         checks, pass/fail, token/round/tool metrics
    observation.json    normalized events summary
    meta.json           sample/arm/model/scaffold/commit metadata
    session/            copied session logs (flow/team/agent jsonl)
    workspace/          final workspace (contains .agents/models.json)
    stream.jsonl        raw JSON-RPC stream
    heron.stderr        stderr of the engine run
  inspect-logs/         Inspect AI logs
  .heron-eval/bin/      built binary under test
```

`heron eval results <dir>` and `heron eval view <dir>` aggregate all
`result.json` files under `<dir>`.

## Tests

The Python unit tests need only the standard library:

```bash
python3 -m unittest discover -s eval -p "test_*.py"
```

CI runs this step together with `go build ./...`, `go test ./...`,
`golangci-lint run` and the docs link check.
