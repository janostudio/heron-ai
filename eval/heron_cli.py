"""Command line entry for `heron eval`.

`check`, `results` and `view` use only the standard library so validating a
case file or reading a finished run does not need inspect_ai installed. `run`
is the only subcommand that imports it.
"""
from __future__ import annotations

import argparse
import json
import os
import re
import subprocess
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

from heron_cases import RUN_ARMS, CaseError, load_cases


def _cmd_check(args) -> int:
    try:
        cases = load_cases(args.cases)
    except CaseError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1
    print(f"ok: {len(cases)} case(s) in {args.cases}")
    for case in cases:
        heron = case["metadata"]["heron"]
        checks = case["metadata"]["checks"]
        target = heron.get("target") or {}
        detail = f"scaffold={heron['scaffold']}"
        if target:
            detail += f"  target={target.get('kind')}:{target.get('name') or 'default'}"
        print(f"  {case['id']}  {detail}  checks={len(checks)}")
    return 0



def repo_root() -> Path:
    return Path(__file__).resolve().parent.parent


def _git_value(root: Path, args: list[str]) -> str:
    proc = subprocess.run(["git", "-C", str(root), *args], capture_output=True, text=True)
    return proc.stdout.strip() if proc.returncode == 0 else ""


def build_repo_binary(output: Path) -> str:
    """Build the engine from this checkout so harness evaluation runs against the
    code being evaluated rather than whichever `heron` is on PATH."""
    root = repo_root()
    if not (root / "go.mod").is_file() or not (root / "cmd" / "server").is_dir():
        raise RuntimeError(
            f"eval runner at {root} is not inside a heron-ai checkout; "
            "set HERON_EVAL_BIN to the binary to evaluate"
        )
    commit = _git_value(root, ["rev-parse", "--short", "HEAD"]) or "unknown"
    dirty = bool(_git_value(root, ["status", "--porcelain"]))
    suffix = "-dirty" if dirty else ""
    version = f"eval-{commit}{suffix}"
    build_dir = output / ".heron-eval" / "bin"
    build_dir.mkdir(parents=True, exist_ok=True)
    binary = build_dir / f"heron-{commit}{suffix}"
    try:
        proc = subprocess.run(
            [
                "go", "build", "-trimpath",
                "-ldflags", f"-X main.version={version} -X main.commit={commit}{suffix}",
                "-o", str(binary), "./cmd/server",
            ],
            cwd=str(root),
            capture_output=True,
            text=True,
        )
    except FileNotFoundError as exc:
        raise RuntimeError("go toolchain not found: harness evaluation builds the engine from the repo") from exc
    if proc.returncode != 0:
        raise RuntimeError("go build failed: " + (proc.stderr or proc.stdout).strip()[-2000:])
    return str(binary)



CONFIG_REL = Path("eval") / "config.local.json"
WORKSPACE_MODELS_REL = Path(".agents") / "models.json"
_ENV_REF = re.compile(r"\$\{([A-Za-z_][A-Za-z0-9_]*)\}")


def find_config_path(explicit: str | None = None) -> Path | None:
    """Locate the uncommitted eval config.

    Order: --config, HERON_EVAL_CONFIG, <repo>/eval/config.local.json,
    <cwd>/eval/config.local.json, <cwd>/.agents/models.json (heron's own
    uncommitted model registry, accepted when the eval config is absent).
    """
    if explicit:
        path = Path(explicit).expanduser()
        if not path.is_file():
            raise ValueError(f"config file not found: {path}")
        return path
    from_env = os.environ.get("HERON_EVAL_CONFIG", "").strip()
    if from_env:
        path = Path(from_env).expanduser()
        if not path.is_file():
            raise ValueError(f"config file not found (HERON_EVAL_CONFIG): {path}")
        return path
    candidates = [
        repo_root() / CONFIG_REL,
        Path.cwd() / CONFIG_REL,
        Path.cwd() / WORKSPACE_MODELS_REL,
    ]
    seen: set[Path] = set()
    for candidate in candidates:
        resolved = candidate.resolve()
        if resolved in seen:
            continue
        seen.add(resolved)
        if resolved.is_file():
            return resolved
    return None


def load_config(explicit: str | None = None) -> tuple[dict, str]:
    path = find_config_path(explicit)
    if path is None:
        return {}, ""
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, ValueError) as exc:
        raise ValueError(f"cannot read eval config {path}: {exc}") from exc
    if not isinstance(data, dict):
        raise ValueError(f"eval config {path} must be a JSON object")
    return data, str(path)


def _expand_env_refs(value: str, env) -> str:
    def replace(match: re.Match) -> str:
        name = match.group(1)
        if not env.get(name):
            raise ValueError(f"environment variable {name} referenced by eval config is not set")
        return env[name]

    return _ENV_REF.sub(replace, value)


def resolve_model(config: dict, model_arg: str | None, env) -> tuple[str, dict]:
    """Pick the model id and its endpoint from CLI/env/config.

    Precedence: --model > HERON_EVAL_MODEL > config "model"; endpoint fields
    from the config entry with HERON_EVAL_* env vars overriding them.
    """
    model = (model_arg or env.get("HERON_EVAL_MODEL") or str(config.get("model") or "")).strip()
    entry = None
    if "models" in config:
        models = config.get("models")
        if not isinstance(models, list) or not models:
            raise ValueError('eval config "models" must be a non-empty list')
        if model:
            for item in models:
                if not isinstance(item, dict):
                    raise ValueError("eval config models[] entries must be objects")
                names = {str(item.get("name") or ""), str(item.get("id") or "")}
                if model in names:
                    entry = item
                    break
            if entry is None:
                raise ValueError(f"model {model!r} is not listed in the eval config's models")
        else:
            raise ValueError(
                'model is required: pass --model, set HERON_EVAL_MODEL, or set "model" in eval config'
            )
        base_url = str(entry.get("base_url") or "")
        api_key = str(entry.get("api_key") or "")
        protocol = str(entry.get("protocol") or "openai_chat")
    else:
        if not model:
            raise ValueError(
                'model is required: pass --model, set HERON_EVAL_MODEL, or set "model" in eval config'
            )
        base_url = str(config.get("base_url") or "")
        api_key = str(config.get("api_key") or "")
        protocol = str(config.get("protocol") or "openai_chat")

    base_url = _expand_env_refs(env.get("HERON_EVAL_BASE_URL") or base_url, env).strip()
    api_key = _expand_env_refs(env.get("HERON_EVAL_API_KEY") or api_key, env).strip()
    protocol = (env.get("HERON_EVAL_PROTOCOL") or protocol).strip() or "openai_chat"
    if not base_url or not api_key:
        raise ValueError(
            "missing model endpoint: set HERON_EVAL_BASE_URL / HERON_EVAL_API_KEY, "
            "or base_url / api_key in eval/config.local.json (see eval/config.example.json)"
        )
    return model, {
        "base_url": base_url,
        "api_key": api_key,
        "protocol": protocol,
        "entry": dict(entry) if entry else None,
    }


def resolve_run_defaults(config: dict, arm: str | None, epochs: int | None, timeout: float | None, output: str | None) -> dict:
    resolved_arm = arm if arm is not None else str(config.get("arm") or "repl-on")
    if resolved_arm not in RUN_ARMS:
        raise ValueError(f"arm must be one of {list(RUN_ARMS)}, got {resolved_arm!r}")
    resolved_epochs = epochs if epochs is not None else config.get("epochs", 1)
    if not isinstance(resolved_epochs, int) or isinstance(resolved_epochs, bool) or resolved_epochs < 1:
        raise ValueError(f"epochs must be a positive integer, got {resolved_epochs!r}")
    resolved_timeout = timeout if timeout is not None else config.get("timeout", 600.0)
    if (
        not isinstance(resolved_timeout, (int, float))
        or isinstance(resolved_timeout, bool)
        or resolved_timeout <= 0
    ):
        raise ValueError(f"timeout must be a positive number, got {resolved_timeout!r}")
    resolved_output = output or str(config.get("output") or "eval/runs")
    return {
        "arm": resolved_arm,
        "epochs": int(resolved_epochs),
        "timeout": float(resolved_timeout),
        "output": resolved_output,
    }


def _accumulate(buckets: dict, key: str, item: dict) -> None:
    bucket = buckets.setdefault(
        key, {"total": 0, "valid": 0, "passed": 0, "tokens": 0, "prompt_tokens": 0, "rounds": 0}
    )
    bucket["total"] += 1
    if item.get("execution_valid"):
        bucket["valid"] += 1
        if item.get("passed"):
            bucket["passed"] += 1
    tokens = item.get("tokens") or {}
    bucket["tokens"] += int(tokens.get("total_tokens") or 0)
    bucket["prompt_tokens"] += int(tokens.get("prompt_tokens") or 0)
    bucket["rounds"] += int(item.get("model_rounds") or 0)


def _bucket_summary(bucket: dict) -> dict:
    valid = bucket["valid"]
    return {
        "total": bucket["total"],
        "valid": valid,
        "passed": bucket["passed"],
        "pass_at_1": (bucket["passed"] / valid) if valid else 0.0,
        "total_tokens": bucket["tokens"],
        "prompt_tokens_per_round": (
            round(bucket["prompt_tokens"] / bucket["rounds"], 1) if bucket["rounds"] else 0.0
        ),
    }


def _detail_row(result: dict, result_path: Path) -> dict:
    observation: dict = {}
    obs_path = result_path.parent / "observation.json"
    if obs_path.is_file():
        try:
            loaded = json.loads(obs_path.read_text(encoding="utf-8"))
        except (OSError, ValueError):
            loaded = {}
        if isinstance(loaded, dict):
            observation = loaded
    tool_counts: dict[str, int] = {}
    for item in observation.get("tools") or []:
        name = str(item.get("name") or "")
        if name:
            tool_counts[name] = tool_counts.get(name, 0) + 1
    reply = str(observation.get("reply") or "")
    return {
        "sample_id": result.get("sample_id") or "",
        "level": result.get("level") or "",
        "arm": result.get("arm") or "",
        "target": result.get("target") or {},
        "passed": bool(result.get("passed")),
        "quality": result.get("quality"),
        "execution_valid": bool(result.get("execution_valid")),
        "invalid_reasons": list(result.get("invalid_reasons") or []),
        "checks": list(result.get("checks") or []),
        "tokens": int((result.get("tokens") or {}).get("total_tokens") or 0),
        "model_rounds": int(result.get("model_rounds") or 0),
        "stop_reason": result.get("stop_reason") or "",
        "tools": tool_counts,
        "records": observation.get("records") or [],
        "team_turns": observation.get("team_turns") or [],
        "reply": reply[:400],
    }


def collect_results(run_dir: str, detail: bool = False) -> dict:
    root = Path(run_dir)
    results: list[tuple[Path, dict]] = []
    if root.is_dir():
        for path in sorted(root.rglob("result.json")):
            try:
                results.append((path, json.loads(path.read_text(encoding="utf-8"))))
            except (OSError, ValueError):
                continue

    by_arm: dict[str, dict] = {}
    by_level: dict[str, dict] = {}
    details: list[dict] = []
    for path, item in results:
        _accumulate(by_arm, str(item.get("arm") or "unknown"), item)
        level = str(item.get("level") or "")
        if level:
            _accumulate(by_level, level, item)
        if detail:
            details.append(_detail_row(item, path))

    arms = {arm: _bucket_summary(bucket) for arm, bucket in sorted(by_arm.items())}
    levels = {level: _bucket_summary(bucket) for level, bucket in sorted(by_level.items())}
    summary = {
        "run_dir": str(root),
        "total": len(results),
        "total_tokens": sum(item["total_tokens"] for item in arms.values()),
        "arms": arms,
        "levels": levels,
    }
    if detail:
        summary["details"] = details
    return summary


def _print_table(summary: dict) -> None:
    print(f"run dir: {summary['run_dir']}")
    print(f"runs: {summary['total']}  tokens: {summary['total_tokens']}")
    if not summary["arms"]:
        print("(no result.json found)")
        return
    print(f"{'arm':<12} {'total':>5} {'valid':>5} {'passed':>6} {'pass@1':>7} {'tokens':>8}")
    for arm, item in summary["arms"].items():
        print(
            f"{arm:<12} {item['total']:>5} {item['valid']:>5} {item['passed']:>6} "
            f"{item['pass_at_1']:>7.3f} {item['total_tokens']:>8}"
        )
    levels = summary.get("levels") or {}
    if levels:
        print(f"{'level':<12} {'total':>5} {'valid':>5} {'passed':>6} {'pass@1':>7} {'tokens':>8}")
        for level, item in levels.items():
            print(
                f"{level:<12} {item['total']:>5} {item['valid']:>5} {item['passed']:>6} "
                f"{item['pass_at_1']:>7.3f} {item['total_tokens']:>8}"
            )


def _print_details(details: list[dict]) -> None:
    for item in details:
        status = "PASS" if item["passed"] else "FAIL"
        level = f" level={item['level']}" if item.get("level") else ""
        print(
            f"[{status}] {item['sample_id']}{level} arm={item['arm']} valid={item['execution_valid']} "
            f"quality={item['quality']} tokens={item['tokens']} rounds={item['model_rounds']} "
            f"stop={item['stop_reason'] or '-'}"
        )
        if item.get("invalid_reasons"):
            print("  invalid:", "; ".join(str(reason) for reason in item["invalid_reasons"]))
        for check in item.get("checks") or []:
            mark = "pass" if check.get("passed") else ("n/a" if not check.get("applicable", True) else "FAIL")
            print(f"  check {check.get('check')}={mark}: {check.get('detail')}")
        if item.get("tools"):
            print("  tools:", ", ".join(f"{name}={count}" for name, count in sorted(item["tools"].items())))
        if item.get("records"):
            print("  records:", ", ".join(str(name) for name in item["records"]))
        if item.get("reply"):
            print("  reply:", str(item["reply"]).replace("\n", " ")[:300])


def _cmd_results(args) -> int:
    want_detail = bool(getattr(args, "detail", False))
    summary = collect_results(args.run_dir, detail=want_detail)
    if args.json:
        print(json.dumps(summary, ensure_ascii=False, indent=2))
    else:
        _print_table(summary)
        if want_detail:
            _print_details(summary.get("details") or [])
    return 0


def _cmd_view(args) -> int:
    _print_table(collect_results(args.run_dir))
    return 0


def _workspace_model_name(workspace: Path) -> str:
    """Label a user-workspace run with the model the workspace selects."""
    try:
        data = json.loads((workspace / ".agents" / "models.json").read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return ""
    if not isinstance(data, dict):
        return ""
    if data.get("model"):
        return str(data["model"])
    models = data.get("models")
    if isinstance(models, list) and models and isinstance(models[0], dict):
        first = models[0]
        return str(first.get("name") or first.get("id") or "")
    return ""


def _cmd_run(args) -> int:
    try:
        from inspect_ai import eval as inspect_eval
    except ImportError:
        print(
            "error: inspect_ai is not installed; install it with: python3 -m pip install inspect_ai",
            file=sys.stderr,
        )
        return 1

    from heron_eval import heron_eval

    try:
        loaded = load_cases(args.cases)
    except CaseError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1
    all_user = all(case["metadata"]["heron"].get("scaffold") == "user" for case in loaded)
    workspace = Path(args.workspace or ".").resolve()

    try:
        if all_user:
            config, config_path, endpoint = {}, "", None
            model = (args.model or _workspace_model_name(workspace) or "workspace-config").strip()
        else:
            config, config_path = load_config(args.config)
            model, endpoint = resolve_model(config, args.model, os.environ)
        effective_config = dict(config)
        if all_user:
            if args.arm is None and not config.get("arm"):
                effective_config["arm"] = "keep"
            if args.output is None and not config.get("output"):
                effective_config["output"] = str(workspace / ".agents" / "data" / "evals" / "runs")
        defaults = resolve_run_defaults(effective_config, args.arm, args.epochs, args.timeout, args.output)
        if defaults["arm"] == "keep" and not all_user:
            raise ValueError('arm "keep" only applies when every case uses scaffold "user"')
    except ValueError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1
    if config_path:
        print(f"config: {config_path}", file=sys.stderr)

    if endpoint is not None:
        os.environ["HERON_EVAL_BASE_URL"] = endpoint["base_url"]
        os.environ["HERON_EVAL_API_KEY"] = endpoint["api_key"]
        os.environ["HERON_EVAL_PROTOCOL"] = endpoint["protocol"]
        if endpoint.get("entry"):
            os.environ["HERON_EVAL_MODEL_ENTRY"] = json.dumps(endpoint["entry"], ensure_ascii=False)
        else:
            os.environ.pop("HERON_EVAL_MODEL_ENTRY", None)

    output = Path(defaults["output"]).resolve()
    output.mkdir(parents=True, exist_ok=True)

    heron_bin = os.environ.get("HERON_EVAL_BIN", "").strip()
    if heron_bin:
        os.environ["HERON_EVAL_BIN"] = str(Path(heron_bin).expanduser().resolve())
    else:
        try:
            os.environ["HERON_EVAL_BIN"] = build_repo_binary(output)
        except RuntimeError as exc:
            print(f"error: {exc}", file=sys.stderr)
            return 1

    task = heron_eval(
        cases=str(Path(args.cases).resolve()),
        output=str(output),
        timeout=defaults["timeout"],
        arm=defaults["arm"],
        model=model,
        workspace=str(workspace),
    )
    try:
        inspect_eval(
            task,
            model="mockllm/model",
            epochs=defaults["epochs"],
            log_dir=str(output / "inspect-logs"),
            display="none",
        )
    except Exception as exc:  # noqa: BLE001 — report the failure and still show what ran
        print(f"error: inspect eval failed: {exc}", file=sys.stderr)
        _print_table(collect_results(str(output)))
        return 1
    _print_table(collect_results(str(output)))
    return 0


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(prog="heron eval", description="Evaluate heron harness behaviour.")
    sub = parser.add_subparsers(dest="command", required=True)

    check = sub.add_parser("check", help="validate case files without running a model")
    check.add_argument("cases")
    check.set_defaults(func=_cmd_check)

    run = sub.add_parser("run", help="run cases through Inspect")
    run.add_argument("cases")
    run.add_argument("--model", default=None, help='model id; defaults to config "model" or HERON_EVAL_MODEL')
    run.add_argument(
        "--arm",
        choices=list(RUN_ARMS),
        default=None,
        help='defaults to config "arm", "keep" for user cases, or repl-on',
    )
    run.add_argument("--epochs", type=int, default=None, help='defaults to config "epochs" or 1')
    run.add_argument("--timeout", type=float, default=None, help='defaults to config "timeout" or 600')
    run.add_argument("--output", default=None, help='defaults to config "output" or eval/runs')
    run.add_argument(
        "--workspace",
        default=".",
        help="workspace whose .agents is tested by scaffold user cases (default: current directory)",
    )
    run.add_argument(
        "--config",
        default=None,
        help="path to an uncommitted eval config (default: eval/config.local.json, then .agents/models.json)",
    )
    run.set_defaults(func=_cmd_run)

    results = sub.add_parser("results", help="aggregate result.json under a run dir")
    results.add_argument("run_dir")
    results.add_argument("--json", action="store_true")
    results.add_argument("--detail", action="store_true", help="print per-run checks, tools and reply excerpt")
    results.set_defaults(func=_cmd_results)

    view = sub.add_parser("view", help="print the result table for a run dir")
    view.add_argument("run_dir")
    view.set_defaults(func=_cmd_view)

    return parser


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    return int(args.func(args))


if __name__ == "__main__":
    raise SystemExit(main())
