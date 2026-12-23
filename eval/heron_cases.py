"""Load and validate heron eval cases.

A case file is one JSONL sample per line. Validation is strict on purpose: an
unknown key or a misspelled check name would otherwise become a check that
never runs and a sample that passes for the wrong reason.
"""
from __future__ import annotations

import json
import re
from pathlib import Path
from typing import Any

SCAFFOLDS = ("agent", "team", "team-isolation", "flow", "flow-route", "flow-handoff", "user")
# Arms are named after the single switch each one sets: tools.repl.enabled.
# "keep" leaves the run copy's tools and settings untouched (the default for
# scaffold "user", where the switch belongs to the workspace under test).
ARMS = ("repl-on", "repl-off")
RUN_ARMS = (*ARMS, "keep")
# A user case names the definition it exercises: one agent, one team or the
# flow entry the workspace already runs.
TARGET_KINDS = ("agent", "team", "flow")
FIXTURES = ("empty", "workspace")

SAMPLE_KEYS = {"id", "input", "metadata"}
METADATA_KEYS = {"heron", "workspace_template", "checks"}
HERON_KEYS = {"scaffold", "turns", "wait_wakeup", "target", "fixture"}
ID_PATTERN = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]*$")


class CaseError(ValueError):
    """Raised when cases cannot be loaded."""


def eval_dir() -> Path:
    return Path(__file__).resolve().parent


def _require(condition: bool, message: str) -> None:
    if not condition:
        raise CaseError(message)


def _validate_counted_entity(arg: Any, where: str, check_name: str, key: str) -> None:
    _require(isinstance(arg, dict), f"{where}: {check_name} takes an object")
    unknown = set(arg) - {key, "times"}
    _require(not unknown, f"{where}: {check_name} has unknown keys {sorted(unknown)}")
    _require(
        isinstance(arg.get(key), str) and bool(arg[key].strip()),
        f"{where}: {check_name}.{key} must be a non-empty string",
    )
    if "times" in arg:
        times = arg["times"]
        _require(isinstance(times, dict), f"{where}: {check_name}.times takes an object")
        unknown = set(times) - {"min", "max"}
        _require(not unknown, f"{where}: {check_name}.times has unknown keys {sorted(unknown)}")
        for bound in ("min", "max"):
            if bound in times:
                value = times[bound]
                _require(
                    isinstance(value, int) and not isinstance(value, bool) and value >= 0,
                    f"{where}: {check_name}.times.{bound} must be a non-negative integer",
                )


def _validate_glob(value: Any, where: str, check_name: str) -> None:
    _require(
        isinstance(value, str) and bool(value.strip()),
        f"{where}: {check_name}.glob must be a non-empty string",
    )
    rel = Path(value)
    _require(
        not rel.is_absolute() and ".." not in rel.parts,
        f"{where}: {check_name}.glob {value!r} must stay inside the workspace",
    )


def _validate_check(check: Any, where: str) -> None:
    _require(isinstance(check, dict) and len(check) == 1, f"{where}: a check is a one-key object")
    name, arg = next(iter(check.items()))
    if name == "turn_status":
        _require(isinstance(arg, str) and bool(arg.strip()), f"{where}: turn_status takes a non-empty string")
    elif name == "verify_command":
        _require(isinstance(arg, dict), f"{where}: verify_command takes an object")
        unknown = set(arg) - {"command", "expect_exit"}
        _require(not unknown, f"{where}: verify_command has unknown keys {sorted(unknown)}")
        _require(
            isinstance(arg.get("command"), str) and bool(arg["command"].strip()),
            f"{where}: verify_command.command must be a non-empty string",
        )
        if "expect_exit" in arg:
            _require(
                isinstance(arg["expect_exit"], int) and not isinstance(arg["expect_exit"], bool),
                f"{where}: verify_command.expect_exit must be an integer",
            )
    elif name == "tool_call_streak":
        _require(isinstance(arg, dict), f"{where}: tool_call_streak takes an object")
        unknown = set(arg) - {"tool", "max"}
        _require(not unknown, f"{where}: tool_call_streak has unknown keys {sorted(unknown)}")
        _require(
            isinstance(arg.get("tool"), str) and bool(arg["tool"]),
            f"{where}: tool_call_streak.tool must be a non-empty string",
        )
        _require(
            isinstance(arg.get("max"), int) and not isinstance(arg.get("max"), bool) and arg["max"] >= 0,
            f"{where}: tool_call_streak.max must be a non-negative integer",
        )
    elif name == "no_failed_tool_calls":
        _require(
            isinstance(arg, bool) or isinstance(arg, dict),
            f"{where}: no_failed_tool_calls takes a boolean or an object",
        )
        if isinstance(arg, dict):
            unknown = set(arg) - {"max", "ignore_classes"}
            _require(
                not unknown,
                f"{where}: no_failed_tool_calls has unknown keys {sorted(unknown)}",
            )
            if "max" in arg:
                value = arg["max"]
                _require(
                    isinstance(value, int) and not isinstance(value, bool) and value >= 0,
                    f"{where}: no_failed_tool_calls.max must be a non-negative integer",
                )
            if "ignore_classes" in arg:
                classes = arg["ignore_classes"]
                _require(
                    isinstance(classes, list)
                    and all(isinstance(item, str) and item.strip() for item in classes),
                    f"{where}: no_failed_tool_calls.ignore_classes must be a list of strings",
                )
    elif name == "survives_compaction":
        _require(isinstance(arg, dict), f"{where}: survives_compaction takes an object")
        unknown = set(arg) - {"text"}
        _require(not unknown, f"{where}: survives_compaction has unknown keys {sorted(unknown)}")
        _require(
            isinstance(arg.get("text"), str) and bool(arg["text"].strip()),
            f"{where}: survives_compaction.text must be a non-empty string",
        )
    elif name == "tool_called":
        _validate_counted_entity(arg, where, "tool_called", "name")
    elif name == "team_activated":
        _validate_counted_entity(arg, where, "team_activated", "team")
    elif name == "record_consumed":
        _require(isinstance(arg, dict), f"{where}: record_consumed takes an object")
        unknown = set(arg) - {"name"}
        _require(not unknown, f"{where}: record_consumed has unknown keys {sorted(unknown)}")
        _require(
            isinstance(arg.get("name"), str) and bool(arg["name"].strip()),
            f"{where}: record_consumed.name must be a non-empty string",
        )
    elif name == "transcript_isolated":
        _require(isinstance(arg, dict), f"{where}: transcript_isolated takes an object")
        unknown = set(arg) - {"calls", "markers"}
        _require(not unknown, f"{where}: transcript_isolated has unknown keys {sorted(unknown)}")
        calls = arg.get("calls")
        _require(
            isinstance(calls, list) and len(calls) >= 2
            and all(isinstance(item, str) and item.strip() for item in calls),
            f"{where}: transcript_isolated.calls must be a list of at least two strings",
        )
        if "markers" in arg:
            markers = arg["markers"]
            _require(
                isinstance(markers, list) and len(markers) == len(calls)
                and all(isinstance(item, str) and item.strip() for item in markers),
                f"{where}: transcript_isolated.markers must be a list of strings matching calls",
            )
    elif name == "no_parallel_team_turn":
        _require(isinstance(arg, bool), f"{where}: no_parallel_team_turn takes a boolean")
    elif name == "turn_origin":
        _require(isinstance(arg, dict), f"{where}: turn_origin takes an object")
        unknown = set(arg) - {"origin", "order", "unique"}
        _require(not unknown, f"{where}: turn_origin has unknown keys {sorted(unknown)}")
        if "origin" in arg:
            _require(
                isinstance(arg["origin"], str) and bool(arg["origin"].strip()),
                f"{where}: turn_origin.origin must be a non-empty string",
            )
        if "order" in arg:
            order = arg["order"]
            _require(
                isinstance(order, list) and len(order) >= 2
                and all(isinstance(item, str) and item.strip() for item in order),
                f"{where}: turn_origin.order must be a list of at least two strings",
            )
        _require("origin" in arg or "order" in arg, f"{where}: turn_origin needs origin or order")
        if "unique" in arg:
            _require(isinstance(arg["unique"], bool), f"{where}: turn_origin.unique takes a boolean")
    elif name == "mailbox_roundtrip":
        _require(isinstance(arg, dict), f"{where}: mailbox_roundtrip takes an object")
        unknown = set(arg) - {"team"}
        _require(not unknown, f"{where}: mailbox_roundtrip has unknown keys {sorted(unknown)}")
        _require(
            isinstance(arg.get("team"), str) and bool(arg["team"].strip()),
            f"{where}: mailbox_roundtrip.team must be a non-empty string",
        )
    elif name == "file_exists":
        _require(isinstance(arg, dict), f"{where}: file_exists takes an object")
        unknown = set(arg) - {"glob", "min_bytes"}
        _require(not unknown, f"{where}: file_exists has unknown keys {sorted(unknown)}")
        _validate_glob(arg.get("glob"), where, "file_exists")
        if "min_bytes" in arg:
            value = arg["min_bytes"]
            _require(
                isinstance(value, int) and not isinstance(value, bool) and value >= 0,
                f"{where}: file_exists.min_bytes must be a non-negative integer",
            )
    elif name == "file_contains":
        _require(isinstance(arg, dict), f"{where}: file_contains takes an object")
        unknown = set(arg) - {"glob", "text"}
        _require(not unknown, f"{where}: file_contains has unknown keys {sorted(unknown)}")
        _validate_glob(arg.get("glob"), where, "file_contains")
        _require(
            isinstance(arg.get("text"), str) and bool(arg["text"].strip()),
            f"{where}: file_contains.text must be a non-empty string",
        )
    elif name == "tool_arguments":
        _require(isinstance(arg, dict), f"{where}: tool_arguments takes an object")
        unknown = set(arg) - {"name", "match"}
        _require(not unknown, f"{where}: tool_arguments has unknown keys {sorted(unknown)}")
        _require(
            isinstance(arg.get("name"), str) and bool(arg["name"].strip()),
            f"{where}: tool_arguments.name must be a non-empty string",
        )
        match = arg.get("match")
        _require(
            isinstance(match, dict) and bool(match),
            f"{where}: tool_arguments.match must be a non-empty object",
        )
        for key, value in match.items():
            _require(
                isinstance(value, (str, int, float, bool)),
                f"{where}: tool_arguments.match[{key!r}] must be a string, number or boolean",
            )
    elif name == "final_text_matches":
        _require(
            isinstance(arg, str) and bool(arg.strip()),
            f"{where}: final_text_matches takes a non-empty regex string",
        )
        try:
            re.compile(arg)
        except re.error as exc:
            raise CaseError(f"{where}: final_text_matches is not a valid regex: {exc}") from exc
    elif name == "final_text_contains":
        _require(
            isinstance(arg, list) and bool(arg),
            f"{where}: final_text_contains takes a non-empty list of strings",
        )
        _require(
            all(isinstance(item, str) and bool(item.strip()) for item in arg),
            f"{where}: final_text_contains entries must be non-empty strings",
        )
    else:
        raise CaseError(f"{where}: unknown check {name!r}")


def _validate_sample(sample: Any, where: str, cases_root: Path, eval_root: Path) -> None:
    _require(isinstance(sample, dict), f"{where}: a sample is a JSON object")
    unknown = set(sample) - SAMPLE_KEYS
    _require(not unknown, f"{where}: unknown sample keys {sorted(unknown)}")
    sample_id = sample.get("id")
    _require(isinstance(sample_id, str) and bool(sample_id), f"{where}: id must be a non-empty string")
    _require(
        bool(ID_PATTERN.fullmatch(sample_id)) and ".." not in sample_id,
        f"{where}: id {sample_id!r} may only use letters, digits, '.', '_' and '-'",
    )
    _require(
        isinstance(sample.get("input"), str) and bool(sample["input"].strip()),
        f"{where}: input must be a non-empty string",
    )

    metadata = sample.get("metadata")
    _require(isinstance(metadata, dict), f"{where}: metadata must be an object")
    unknown = set(metadata) - METADATA_KEYS
    _require(not unknown, f"{where}: unknown metadata keys {sorted(unknown)}")

    heron = metadata.get("heron")
    _require(isinstance(heron, dict), f"{where}: metadata.heron must be an object")
    unknown = set(heron) - HERON_KEYS
    _require(not unknown, f"{where}: unknown metadata.heron keys {sorted(unknown)}")
    if "turns" in heron:
        turns = heron["turns"]
        _require(
            isinstance(turns, list) and len(turns) >= 2
            and all(isinstance(item, str) and item.strip() for item in turns),
            f"{where}: metadata.heron.turns must be a list of at least two non-empty strings",
        )
    if "wait_wakeup" in heron:
        _require(isinstance(heron["wait_wakeup"], bool), f"{where}: metadata.heron.wait_wakeup takes a boolean")
    scaffold = heron.get("scaffold")
    _require(scaffold in SCAFFOLDS, f"{where}: scaffold must be one of {list(SCAFFOLDS)}")
    if scaffold == "user":
        target = heron.get("target")
        _require(
            isinstance(target, dict),
            f"{where}: scaffold user requires metadata.heron.target",
        )
        unknown = set(target) - {"kind", "name"}
        _require(not unknown, f"{where}: target has unknown keys {sorted(unknown)}")
        kind = target.get("kind")
        _require(
            kind in TARGET_KINDS,
            f"{where}: target.kind must be one of {list(TARGET_KINDS)}",
        )
        name = target.get("name")
        if kind == "flow":
            _require(
                name is None or (isinstance(name, str) and bool(name.strip())),
                f"{where}: target.name must be a non-empty string when given",
            )
            if isinstance(name, str) and name.strip():
                _require(
                    bool(ID_PATTERN.fullmatch(name)) and ".." not in name,
                    f"{where}: target.name {name!r} may only use letters, digits, '.', '_' and '-'",
                )
        else:
            _require(
                isinstance(name, str) and bool(name.strip()),
                f"{where}: target.name must be a non-empty string for kind {kind}",
            )
            _require(
                bool(ID_PATTERN.fullmatch(name)) and ".." not in name,
                f"{where}: target.name {name!r} may only use letters, digits, '.', '_' and '-'",
            )
        fixture = heron.get("fixture", "empty")
        _require(fixture in FIXTURES, f"{where}: fixture must be one of {list(FIXTURES)}")
    else:
        _require("target" not in heron, f"{where}: metadata.heron.target is only valid with scaffold user")
        _require("fixture" not in heron, f"{where}: metadata.heron.fixture is only valid with scaffold user")
        scaffold_agents = eval_root / "scaffolds" / scaffold / ".agents" / "agents"
        _require(
            scaffold_agents.is_dir() and any(scaffold_agents.glob("*/AGENT.md")),
            f"{where}: scaffold {scaffold!r} has no agent definitions",
        )

    template = metadata.get("workspace_template")
    if scaffold == "user":
        if template is not None:
            _require(
                isinstance(template, str) and bool(template),
                f"{where}: metadata.workspace_template must be a non-empty string when given",
            )
            _require(
                heron.get("fixture", "empty") == "empty",
                f"{where}: workspace_template cannot be combined with fixture workspace",
            )
    else:
        _require(
            isinstance(template, str) and bool(template),
            f"{where}: metadata.workspace_template must be a non-empty string",
        )
    if isinstance(template, str) and template:
        template_path = (cases_root / template).resolve()
        _require(
            template_path.is_relative_to(cases_root),
            f"{where}: workspace_template {template!r} escapes the cases directory",
        )
        _require(template_path.is_dir(), f"{where}: workspace_template {template!r} does not exist under {cases_root}")

    checks = metadata.get("checks")
    _require(isinstance(checks, list) and bool(checks), f"{where}: metadata.checks must be a non-empty list")
    for index, check in enumerate(checks):
        _validate_check(check, f"{where}: checks[{index}]")


def load_cases(cases_dir: str | Path) -> list[dict]:
    root = Path(cases_dir)
    if not root.is_dir():
        raise CaseError(f"cases directory not found: {root}")
    root = root.resolve()
    files = sorted(root.glob("*/dataset.jsonl"))
    if not files:
        raise CaseError(f"no dataset.jsonl found under {root}")

    errors: list[str] = []
    samples: list[dict] = []
    seen: set[str] = set()
    for file in files:
        for line_no, line in enumerate(file.read_text(encoding="utf-8").splitlines(), 1):
            if not line.strip():
                continue
            where = f"{file.relative_to(root)}:{line_no}"
            try:
                sample = json.loads(line)
                _validate_sample(sample, where, root, eval_dir())
            except json.JSONDecodeError as exc:
                errors.append(f"{where}: invalid JSON: {exc}")
                continue
            except CaseError as exc:
                errors.append(str(exc))
                continue
            if sample["id"] in seen:
                errors.append(f"{where}: duplicate id {sample['id']!r}")
                continue
            seen.add(sample["id"])
            samples.append(sample)

    if errors:
        raise CaseError("\n".join(errors))
    return samples
