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

SCAFFOLDS = ("agent", "team", "flow")
# Arms are named after the single switch each one sets: tools.repl.enabled.
ARMS = ("repl-on", "repl-off")

SAMPLE_KEYS = {"id", "input", "metadata"}
METADATA_KEYS = {"heron", "workspace_template", "checks"}
HERON_KEYS = {"scaffold"}
ID_PATTERN = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]*$")


class CaseError(ValueError):
    """Raised when cases cannot be loaded."""


def eval_dir() -> Path:
    return Path(__file__).resolve().parent


def _require(condition: bool, message: str) -> None:
    if not condition:
        raise CaseError(message)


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
        _require(isinstance(arg, bool), f"{where}: no_failed_tool_calls takes a boolean")
    elif name == "survives_compaction":
        _require(isinstance(arg, dict), f"{where}: survives_compaction takes an object")
        unknown = set(arg) - {"text"}
        _require(not unknown, f"{where}: survives_compaction has unknown keys {sorted(unknown)}")
        _require(
            isinstance(arg.get("text"), str) and bool(arg["text"].strip()),
            f"{where}: survives_compaction.text must be a non-empty string",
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
    scaffold = heron.get("scaffold")
    _require(scaffold in SCAFFOLDS, f"{where}: scaffold must be one of {list(SCAFFOLDS)}")
    scaffold_agents = eval_root / "scaffolds" / scaffold / ".agents" / "agents"
    _require(
        scaffold_agents.is_dir() and any(scaffold_agents.glob("*/AGENT.md")),
        f"{where}: scaffold {scaffold!r} has no agent definitions",
    )

    template = metadata.get("workspace_template")
    _require(
        isinstance(template, str) and bool(template),
        f"{where}: metadata.workspace_template must be a non-empty string",
    )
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
