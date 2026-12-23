"""Deterministic checks over a heron run's observation and workspace.

Every check returns `{check, passed, applicable, detail}`. Quality is the share
of applicable checks that passed; a check that cannot apply reports
`applicable: false` instead of failing.
"""
from __future__ import annotations

import json
import re
import subprocess
from pathlib import Path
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


def _times_bounds(arg: dict) -> tuple[int | None, int | None]:
    times = arg.get("times")
    if not isinstance(times, dict):
        return None, None
    low = times.get("min")
    high = times.get("max")
    return (
        int(low) if isinstance(low, int) and not isinstance(low, bool) else None,
        int(high) if isinstance(high, int) and not isinstance(high, bool) else None,
    )


def check_tool_called(arg: dict, obs: Observation) -> dict:
    name = str(arg.get("name") or "")
    low, high = _times_bounds(arg)
    count = sum(1 for call in obs.tool_calls if call.name.lower() == name.lower())
    passed = (low is None or count >= low) and (high is None or count <= high)
    return result("tool_called", passed, f"{name} called {count} time(s) (min={low}, max={high})")


def check_final_text_contains(arg: list, obs: Observation) -> dict:
    reply = " ".join(str(obs.reply or "").lower().split())
    missing = []
    for needle in arg:
        normalized = " ".join(str(needle).lower().split())
        if normalized and normalized not in reply:
            missing.append(str(needle))
    detail = "missing: " + ", ".join(missing) if missing else "all expected text found in final reply"
    return result("final_text_contains", not missing, detail)


def check_team_activated(arg: dict, obs: Observation) -> dict:
    team = str(arg.get("team") or "")
    low, high = _times_bounds(arg)
    count = sum(1 for item in obs.team_turns if item == team)
    passed = (low is None or count >= low) and (high is None or count <= high)
    return result("team_activated", passed, f"team {team} activated {count} time(s) (min={low}, max={high})")


def check_record_consumed(arg: dict, obs: Observation) -> dict:
    name = str(arg.get("name") or "")
    consumed = list(obs.records_consumed)
    passed = name in consumed
    detail = f"record {name!r} consumed={passed}; consumed records: {consumed}"
    return result("record_consumed", passed, detail)


def check_transcript_isolated(arg: dict, workspace: str) -> dict:
    calls = [str(item) for item in (arg.get("calls") or [])]
    markers = [str(item) for item in (arg.get("markers") or [])]
    root = Path(workspace) / ".agents" / "data" / "agent-transcripts"
    transcripts: dict[str, str] = {}
    if root.is_dir():
        for path in sorted(root.glob("*.json")):
            try:
                data = json.loads(path.read_text(encoding="utf-8"))
            except (OSError, ValueError):
                continue
            call_id = str(data.get("call_id") or "")
            if call_id in calls:
                transcripts[call_id] = json.dumps(data, ensure_ascii=False)
    missing = [call for call in calls if call not in transcripts]
    if missing:
        return result("transcript_isolated", False, f"missing transcripts for calls: {', '.join(missing)}")
    if markers:
        if len(markers) != len(calls):
            return result("transcript_isolated", False, "markers length must match calls")
        for index, call in enumerate(calls):
            text = transcripts[call].lower()
            own = markers[index].lower()
            if own not in text:
                return result("transcript_isolated", False, f"transcript {call} missing its marker {markers[index]!r}")
            for other_index, other in enumerate(markers):
                if other_index == index:
                    continue
                if other.lower() in text:
                    return result(
                        "transcript_isolated",
                        False,
                        f"transcript {call} contains marker {other!r} from {calls[other_index]}",
                    )
        return result("transcript_isolated", True, f"{len(calls)} transcripts isolated by markers")
    if len(set(transcripts.values())) != len(calls):
        return result("transcript_isolated", False, "transcripts for distinct calls are identical")
    return result("transcript_isolated", True, f"{len(calls)} transcripts present and distinct")


def check_no_parallel_team_turn(arg: bool, obs: Observation) -> dict:
    overlaps = list(obs.team_turn_overlaps)
    passed = (len(overlaps) == 0) if arg else (len(overlaps) > 0)
    return result("no_parallel_team_turn", passed, f"overlapping team turns: {len(overlaps)} {overlaps[:3]}")


def check_turn_origin(arg: dict, obs: Observation) -> dict:
    origins = list(obs.turn_origins)
    expected = arg.get("origin")
    if expected is not None:
        if not origins or origins[0] != str(expected):
            return result("turn_origin", False, f"first turn origin={origins[:1]} want {expected!r}")
    order = [str(item) for item in (arg.get("order") or [])]
    if order:
        positions: list[int] = []
        for item in order:
            try:
                positions.append(origins.index(item))
            except ValueError:
                return result("turn_origin", False, f"origin {item!r} missing from {origins}")
        if positions != sorted(positions):
            return result("turn_origin", False, f"origins {origins} do not follow order {order}")
        if arg.get("unique"):
            for item in order:
                count = origins.count(item)
                if count != 1:
                    return result("turn_origin", False, f"origin {item!r} appears {count} times in {origins}, want 1")
    return result("turn_origin", True, f"turn origins: {origins}")


def check_mailbox_roundtrip(arg: dict, obs: Observation) -> dict:
    team = str(arg.get("team") or "").strip()
    if not team:
        return result("mailbox_roundtrip", False, "team is required")
    per_message: dict[str, set[str]] = {}
    for event in obs.mailbox_events:
        if event.get("to_team") == team and event.get("message_id"):
            per_message.setdefault(str(event["message_id"]), set()).add(str(event.get("type")))
    needed = {
        "session.mailbox.message.enqueued",
        "session.mailbox.message.claimed",
        "session.mailbox.message.delivered",
    }
    for message_id, types in per_message.items():
        if needed <= types:
            return result("mailbox_roundtrip", True, f"mailbox message {message_id} delivered to {team}")
    target_spans = [
        span for span in obs.team_turn_spans
        if span.get("team_id") == team and span.get("end_seq") is not None
    ]
    if target_spans:
        first_end = min(int(span["end_seq"]) for span in target_spans)
        later_turn = any(int(item.get("seq") or 0) > first_end for item in obs.turn_starts)
        later_team = any(
            span.get("team_id") != team and int(span.get("start_seq") or 0) > first_end
            for span in obs.team_turn_spans
        )
        if later_turn and later_team:
            return result(
                "mailbox_roundtrip",
                True,
                f"{team} finished then its activator was woken by a later turn",
            )
    return result(
        "mailbox_roundtrip",
        False,
        f"no completed mailbox/delivery roundtrip for {team}; mailbox events: {len(obs.mailbox_events)}",
    )


def _workspace_files(workspace: str, pattern: Any) -> tuple[list[Path], str]:
    """Files matching a workspace-relative glob; rejects patterns escaping it."""
    text = str(pattern or "").strip()
    if not text:
        return [], "glob is required"
    rel = Path(text)
    if rel.is_absolute() or ".." in rel.parts:
        return [], f"glob {text!r} must stay inside the workspace"
    root = Path(workspace).resolve()
    try:
        candidates = list(root.glob(text))
    except (ValueError, NotImplementedError) as exc:
        return [], f"invalid glob {text!r}: {exc}"
    files: list[Path] = []
    for candidate in candidates:
        try:
            resolved = candidate.resolve()
        except OSError:
            continue
        if resolved.is_file() and resolved.is_relative_to(root):
            files.append(resolved)
    return files, ""


def check_file_exists(arg: dict, workspace: str) -> dict:
    pattern = str(arg.get("glob") or "")
    min_bytes = arg.get("min_bytes", 0)
    if not isinstance(min_bytes, int) or isinstance(min_bytes, bool) or min_bytes < 0:
        min_bytes = 0
    files, problem = _workspace_files(workspace, pattern)
    if problem:
        return result("file_exists", False, problem)
    root = Path(workspace).resolve()
    kept: list[tuple[str, int]] = []
    for path in files:
        try:
            size = path.stat().st_size
        except OSError:
            continue
        if size >= min_bytes:
            kept.append((path.relative_to(root).as_posix(), size))
    passed = bool(kept)
    if kept:
        shown = ", ".join(f"{rel} ({size}B)" for rel, size in kept[:3])
        detail = f"{len(kept)} file(s) match {pattern!r}: {shown}"
    else:
        detail = f"no file matching {pattern!r} has at least {min_bytes} bytes (matched {len(files)})"
    return result("file_exists", passed, detail)


def check_file_contains(arg: dict, workspace: str) -> dict:
    pattern = str(arg.get("glob") or "")
    text = str(arg.get("text") or "")
    if not text:
        return result("file_contains", False, "text is required")
    files, problem = _workspace_files(workspace, pattern)
    if problem:
        return result("file_contains", False, problem)
    root = Path(workspace).resolve()
    for path in files:
        try:
            content = path.read_text(encoding="utf-8", errors="replace")
        except OSError:
            continue
        if text in content:
            return result("file_contains", True, f"{path.relative_to(root).as_posix()} contains {text!r}")
    return result(
        "file_contains",
        False,
        f"none of {len(files)} file(s) matching {pattern!r} contains {text!r}",
    )


def _argument_value_matches(actual: Any, want: Any) -> bool:
    if isinstance(want, str):
        text = actual if isinstance(actual, str) else json.dumps(actual, ensure_ascii=False)
        return want in text
    return actual == want


def check_tool_arguments(arg: dict, obs: Observation) -> dict:
    name = str(arg.get("name") or "").lower()
    expected = dict(arg.get("match") or {})
    calls = [call for call in obs.tool_calls if call.name.lower() == name]
    for call in calls:
        arguments = call.arguments or {}
        if all(_argument_value_matches(arguments.get(key), want) for key, want in expected.items()):
            return result("tool_arguments", True, f"{name} call matched {sorted(expected)}")
    return result(
        "tool_arguments",
        False,
        f"{len(calls)} {name} call(s); none matched {expected}",
    )


def check_final_text_matches(arg: str, obs: Observation) -> dict:
    pattern = str(arg or "")
    try:
        matcher = re.compile(pattern)
    except re.error as exc:
        return result("final_text_matches", False, f"invalid regex: {exc}")
    passed = bool(matcher.search(str(obs.reply or "")))
    detail = f"pattern {pattern!r} {'found' if passed else 'not found'} in final reply"
    return result("final_text_matches", passed, detail)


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


def check_no_failed_tool_calls(arg: Any, obs: Observation) -> dict:
    if isinstance(arg, bool):
        failures = obs.failed_tool_calls
        passed = failures == 0 if arg else failures > 0
        detail = f"failed tool calls: {failures}"
        if obs.tool_failure_classes:
            detail += f" ({obs.tool_failure_classes})"
        return result("no_failed_tool_calls", passed, detail)

    ignore = {str(item).lower() for item in (arg.get("ignore_classes") or [])}
    limit = int(arg.get("max", 0))
    calls = obs.failed_calls()
    ignored = [call for call in calls if (call.error_class or "unknown").lower() in ignore]
    counted = [call for call in calls if (call.error_class or "unknown").lower() not in ignore]
    classes: dict[str, int] = {}
    for call in counted:
        key = call.error_class or "unknown"
        classes[key] = classes.get(key, 0) + 1
    passed = len(counted) <= limit
    detail = f"failed tool calls: {len(counted)} (max {limit})"
    if classes:
        detail += f" ({classes})"
    if ignored:
        detail += f"; ignored {len(ignored)} ({', '.join(sorted(ignore))})"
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
            results.append(check_no_failed_tool_calls(arg, obs))
        elif name == "survives_compaction":
            results.append(check_survives_compaction(arg, obs))
        elif name == "tool_called":
            results.append(check_tool_called(arg, obs))
        elif name == "final_text_contains":
            results.append(check_final_text_contains(arg, obs))
        elif name == "final_text_matches":
            results.append(check_final_text_matches(arg, obs))
        elif name == "tool_arguments":
            results.append(check_tool_arguments(arg, obs))
        elif name == "file_exists":
            results.append(check_file_exists(arg, workspace))
        elif name == "file_contains":
            results.append(check_file_contains(arg, workspace))
        elif name == "team_activated":
            results.append(check_team_activated(arg, obs))
        elif name == "record_consumed":
            results.append(check_record_consumed(arg, obs))
        elif name == "transcript_isolated":
            results.append(check_transcript_isolated(arg, workspace))
        elif name == "no_parallel_team_turn":
            results.append(check_no_parallel_team_turn(bool(arg), obs))
        elif name == "turn_origin":
            results.append(check_turn_origin(arg, obs))
        elif name == "mailbox_roundtrip":
            results.append(check_mailbox_roundtrip(arg, obs))
        else:
            raise ValueError(f"unknown check {name!r}")
    return results


def summarize(results: list[dict]) -> tuple[float, bool]:
    applicable = [item for item in results if item.get("applicable", True)]
    if not applicable:
        return 0.0, False
    passed = sum(1 for item in applicable if item.get("passed"))
    return passed / len(applicable), passed == len(applicable)
