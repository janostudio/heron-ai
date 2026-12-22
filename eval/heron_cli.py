"""Command line entry for `heron eval`.

`check`, `results` and `view` use only the standard library so validating a
case file or reading a finished run does not need inspect_ai installed. `run`
is the only subcommand that imports it.
"""
from __future__ import annotations

import argparse
import json
import os
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

from heron_cases import ARMS, CaseError, load_cases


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
        print(f"  {case['id']}  scaffold={heron['scaffold']}  checks={len(checks)}")
    return 0


def collect_results(run_dir: str) -> dict:
    root = Path(run_dir)
    results: list[dict] = []
    if root.is_dir():
        for path in sorted(root.rglob("result.json")):
            try:
                results.append(json.loads(path.read_text(encoding="utf-8")))
            except (OSError, ValueError):
                continue

    by_arm: dict[str, dict] = {}
    for item in results:
        arm = str(item.get("arm") or "unknown")
        bucket = by_arm.setdefault(arm, {"total": 0, "valid": 0, "passed": 0, "tokens": 0})
        bucket["total"] += 1
        if item.get("execution_valid"):
            bucket["valid"] += 1
            if item.get("passed"):
                bucket["passed"] += 1
        tokens = item.get("tokens") or {}
        bucket["tokens"] += int(tokens.get("total_tokens") or 0)

    arms = {}
    for arm, bucket in sorted(by_arm.items()):
        valid = bucket["valid"]
        arms[arm] = {
            "total": bucket["total"],
            "valid": valid,
            "passed": bucket["passed"],
            "pass_at_1": (bucket["passed"] / valid) if valid else 0.0,
            "total_tokens": bucket["tokens"],
        }
    return {
        "run_dir": str(root),
        "total": len(results),
        "total_tokens": sum(item["total_tokens"] for item in arms.values()),
        "arms": arms,
    }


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


def _cmd_results(args) -> int:
    summary = collect_results(args.run_dir)
    if args.json:
        print(json.dumps(summary, ensure_ascii=False, indent=2))
    else:
        _print_table(summary)
    return 0


def _cmd_view(args) -> int:
    _print_table(collect_results(args.run_dir))
    return 0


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

    missing = [name for name in ("HERON_EVAL_BASE_URL", "HERON_EVAL_API_KEY") if not os.environ.get(name)]
    if missing:
        print(f"error: missing model endpoint env: {', '.join(missing)}", file=sys.stderr)
        return 1

    output = Path(args.output).resolve()
    output.mkdir(parents=True, exist_ok=True)
    task = heron_eval(
        cases=str(Path(args.cases).resolve()),
        output=str(output),
        timeout=float(args.timeout),
        arm=args.arm,
        model=args.model,
    )
    try:
        inspect_eval(
            task,
            model="mockllm/model",
            epochs=int(args.epochs),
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
    run.add_argument("--model", required=True, help="model id used in each run's models.json")
    run.add_argument("--arm", choices=list(ARMS), default="heron")
    run.add_argument("--epochs", type=int, default=1)
    run.add_argument("--timeout", type=float, default=600.0, help="per-sample turn timeout in seconds")
    run.add_argument("--output", default="eval/runs")
    run.set_defaults(func=_cmd_run)

    results = sub.add_parser("results", help="aggregate result.json under a run dir")
    results.add_argument("run_dir")
    results.add_argument("--json", action="store_true")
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
