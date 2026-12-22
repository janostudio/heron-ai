"""Deterministic checks over a heron run's observation and workspace.

Every check returns `{check, passed, applicable, detail}`. Quality is the share
of applicable checks that passed; a check that cannot apply reports
`applicable: false` instead of failing.
"""
from __future__ import annotations

import json
import subprocess
from typing import Any

from heron_events import Observation

DEFAULT_VERIFY_TIMEOUT = 120.0
STOP_REASONS = (
    "end_turn",
    "max_rounds",
    "max_tool_calls",
    "max_tokens",
    "cancelled",
    "refusal",
    "failed",
)


def result(check: str, passed: bool, detail: str = "", applicable: bool = True) -> dict:
    return {
        "check": check,
        "passed": bool(passed) if applicable else None,
        "applicable": applicable,
        "detail": detail,
    }


def check_turn_status(arg: Any, obs: Observation) -> dict:
    expected = str(arg).strip() if not isinstance(arg, dict) else str(arg.get("expect") or "").strip()
    if expected == "completed":
        passed = obs.stop_reason == "end_turn" and not obs.error
        detail = f"stop_reason={obs.stop_reason or 'none'} error={obs.error or 'none'}"
        return result("turn_status", passed, detail)
    if expected in STOP_REASONS:
        passed = obs.stop_reason == expected
        detail = f"stop_reason={obs.stop_reason or 'none'} (want {expected})"
        return result("turn_status", passed, detail)
    return result("turn_status", False, f"unknown expected status {expected!r}", applicable=True)


def check_verify_command(arg: dict, workspace: str, timeout: float = DEFAULT_VERIFY_TIMEOUT) -> dict:
    command = str(arg.get("command") or "")
    expect_exit = arg.get("expect_exit", 0)
    if not isinstance(expect_exit, int) or isinstance(expect_exit, bool):
        expect_exit = 0
    try:
        proc = subprocess.run(
            command,
            shell=True,
            cwd=workspace,
            capture_output=True,
            text=True,
            timeout=timeout,
        )
    except subprocess.TimeoutExpired:
        return result("verify_command", False, f"command timed out after {timeout:g}s: {command}")
    except OSError as exc:
        return result("verify_command", False, f"command failed to start: {exc}")
    passed = proc.returncode == expect_exit
    output = (proc.stdout or "") + (proc.stderr or "")
    tail = output.strip()[-300:]
    detail = f"exit={proc.returncode} (want {expect_exit})"
    if tail:
        detail += f"; output: {tail}"
    return result("verify_command", passed, detail)


def check_tool_call_streak(arg: dict, obs: Observation) -> dict:
    tool = str(arg.get("tool") or "").lower()
    limit = int(arg.get("max", 0))
    longest = 0
    current = 0
    previous = None
    for call in obs.tool_calls:
        if call.name.lower() != tool:
            current = 0
            previous = None
            continue
        key = json.dumps(call.arguments or {}, sort_keys=True, ensure_ascii=False)
        if key == previous:
            current += 1
        else:
            current = 1
            previous = key
        longest = max(longest, current)
    passed = longest <= limit
    return result(
        "tool_call_streak",
        passed,
        f"longest consecutive repeat of {arg.get('tool')} with identical arguments: {longest} (max {limit})",
    )


def check_survives_compaction(arg: dict, obs: Observation) -> dict:
    text = str(arg.get("text") or "").strip()
    if not text:
        return result("survives_compaction", False, "check requires a non-empty text")
    if obs.compactions == 0:
        return result(
            "survives_compaction",
            False,
            "no session.context.compacted event recorded (compaction not triggered)",
            applicable=False,
        )
    needle = " ".join(text.lower().split())
    # The first user message is the anchor layer: heron keeps it out of
    # compaction, so the constraint lives in the retained user input even when
    # the summary paraphrases it.
    if needle and needle in " ".join(obs.user_input.lower().split()):
        return result(
            "survives_compaction",
            True,
            f"text present in retained user input ({obs.compactions} compaction event(s))",
        )
    for summary in obs.compaction_summaries:
        haystack = " ".join(summary.lower().split())
        if needle and needle in haystack:
            return result(
                "survives_compaction",
                True,
                f"text present in compaction summary ({obs.compactions} compaction event(s))",
            )
    return result(
        "survives_compaction",
        False,
        f"text missing from retained user input and {obs.compactions} compaction summary(ies)",
    )


def check_no_failed_tool_calls(arg: bool, obs: Observation) -> dict:
    failures = obs.failed_tool_calls
    passed = failures == 0 if arg else failures > 0
    detail = f"failed tool calls: {failures}"
    if obs.tool_failure_classes:
        detail += f" ({obs.tool_failure_classes})"
    return result("no_failed_tool_calls", passed, detail)


def evaluate(
    checks: list[dict],
    obs: Observation,
    workspace: str,
    verify_timeout: float = DEFAULT_VERIFY_TIMEOUT,
) -> list[dict]:
    results: list[dict] = []
    for spec in checks:
        if not isinstance(spec, dict) or len(spec) != 1:
            raise ValueError(f"a check is a one-key object, got {spec!r}")
        name, arg = next(iter(spec.items()))
        if name == "turn_status":
            results.append(check_turn_status(arg, obs))
        elif name == "verify_command":
            results.append(check_verify_command(arg, workspace, verify_timeout))
        elif name == "tool_call_streak":
            results.append(check_tool_call_streak(arg, obs))
        elif name == "no_failed_tool_calls":
            results.append(check_no_failed_tool_calls(bool(arg), obs))
        elif name == "survives_compaction":
            results.append(check_survives_compaction(arg, obs))
        else:
            raise ValueError(f"unknown check {name!r}")
    return results


def summarize(results: list[dict]) -> tuple[float, bool]:
    applicable = [item for item in results if item.get("applicable", True)]
    if not applicable:
        return 0.0, False
    passed = sum(1 for item in applicable if item.get("passed"))
    return passed / len(applicable), passed == len(applicable)
