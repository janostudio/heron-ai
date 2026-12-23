"""Workspace preparation for cases that evaluate a user's own configuration.

A user case runs the workspace's real `.agents/` tree (definitions, model
registry, settings) instead of a scaffold shipped with the harness. Only the
layer a case targets is synthesised: a wrapper flow reusing the user's own
teams and agents, plus a one-call team when the target is a single agent.
"""
from __future__ import annotations

import json
import re
import shutil
from pathlib import Path

import yaml

CODE_TOOLS = {"Bash", "Read", "Write", "Grep", "Glob"}
FRONTMATTER = re.compile(r"\A---\s*\n(.*?)\n---\s*\n?(.*)\Z", re.S)
EVAL_TEAM_ID = "__eval_agent_team__"
EVAL_FLOW_REL = ".agents/flows/__eval__.yml"


def _write_json(path: Path, payload: dict) -> None:
    path.write_text(json.dumps(payload, ensure_ascii=False, indent=2), encoding="utf-8")


def apply_arm(workspace: Path, arm: str) -> None:
    """Switch an agent between the code-tool surface and the REPL surface.

    Declaring REPL moves the code tools into the program and removes them from
    the injected surface, so the two arms differ in tools.builtin as well as in
    settings.json; flipping only settings.json would leave one arm without any
    code tool at all.
    """
    for agent_md in sorted((workspace / ".agents" / "agents").glob("*/AGENT.md")):
        text = agent_md.read_text(encoding="utf-8")
        match = FRONTMATTER.match(text)
        if not match:
            continue
        meta = yaml.safe_load(match.group(1)) or {}
        tools = meta.setdefault("tools", {})
        builtin = list(tools.get("builtin") or [])
        if arm == "repl-on" and CODE_TOOLS & set(builtin):
            tools["builtin"] = [name for name in builtin if name not in CODE_TOOLS] + ["REPL"]
        elif arm == "repl-off":
            tools["builtin"] = [name for name in builtin if name != "REPL"]
        dumped = yaml.safe_dump(meta, sort_keys=False, allow_unicode=True).strip()
        agent_md.write_text(f"---\n{dumped}\n---\n\n{match.group(2)}", encoding="utf-8")


def set_repl_setting(workspace: Path, enabled: bool) -> None:
    """Merge tools.repl.enabled into the run workspace's settings.json.

    Other keys in the user's settings survive: an arm switch changes one switch,
    not the whole file.
    """
    path = workspace / ".agents" / "settings.json"
    settings: dict = {}
    if path.is_file():
        try:
            loaded = json.loads(path.read_text(encoding="utf-8"))
        except (OSError, ValueError):
            loaded = {}
        if isinstance(loaded, dict):
            settings = loaded
    tools = settings.get("tools")
    if not isinstance(tools, dict):
        tools = {}
        settings["tools"] = tools
    repl = tools.get("repl")
    if not isinstance(repl, dict):
        repl = {}
        tools["repl"] = repl
    repl["enabled"] = bool(enabled)
    _write_json(path, settings)


def _ignore_user_paths(source: Path):
    """Skip runtime data, eval cases/runs and dependency trees when copying."""

    def ignore(directory: str, names: list[str]) -> set[str]:
        rel = Path(directory).resolve().relative_to(source)
        ignored: set[str] = set()
        if rel == Path("."):
            ignored |= {".git", "node_modules", ".venv", "__pycache__"}
        elif rel == Path(".agents"):
            ignored |= {"data", "evals"}
        return ignored & set(names)

    return ignore


def copy_user_workspace(source: str | Path, workspace: Path) -> None:
    """Copy the user's whole workspace for `fixture: workspace` cases."""
    root = Path(source).resolve()
    shutil.copytree(root, workspace, ignore=_ignore_user_paths(root), dirs_exist_ok=True)


def _team_definition_id(team_file: Path, fallback: str) -> tuple[str, str]:
    try:
        data = yaml.safe_load(team_file.read_text(encoding="utf-8")) or {}
    except (OSError, yaml.YAMLError) as exc:
        return fallback, f"cannot read {team_file.name}: {exc}"
    if isinstance(data, dict) and data.get("id"):
        return str(data["id"]), ""
    return fallback, ""


def apply_target(workspace: Path, target: dict) -> tuple[str, list[str]]:
    """Resolve the flow a case runs, writing a wrapper flow when the target is
    a single team or agent. Returns (flow path relative to workspace, reasons)."""
    reasons: list[str] = []
    kind = str(target.get("kind") or "")
    name = str(target.get("name") or "").strip()
    agents_dir = workspace / ".agents" / "agents"
    teams_dir = workspace / ".agents" / "teams"
    flows_dir = workspace / ".agents" / "flows"

    if kind == "flow":
        flow_name = name or "default"
        rel = f".agents/flows/{flow_name}.yml"
        if not (workspace / rel).is_file():
            reasons.append(f"target flow not found: {rel}")
        return rel, reasons

    if kind == "team":
        team_file = teams_dir / f"{name}.yml"
        if not team_file.is_file():
            reasons.append(f"target team not found: .agents/teams/{name}.yml")
            return EVAL_FLOW_REL, reasons
        team_id, problem = _team_definition_id(team_file, name)
        if problem:
            reasons.append(problem)
            return EVAL_FLOW_REL, reasons
        flows_dir.mkdir(parents=True, exist_ok=True)
        flow = {
            "id": "__eval__",
            "entry": name,
            "teams": {name: {"team": team_id, "inputs": {"user_message": True}}},
        }
        (workspace / EVAL_FLOW_REL).write_text(
            yaml.safe_dump(flow, sort_keys=False, allow_unicode=True), encoding="utf-8"
        )
        return EVAL_FLOW_REL, reasons

    if kind == "agent":
        if not (agents_dir / name / "AGENT.md").is_file():
            reasons.append(f"target agent not found: .agents/agents/{name}/AGENT.md")
            return EVAL_FLOW_REL, reasons
        teams_dir.mkdir(parents=True, exist_ok=True)
        flows_dir.mkdir(parents=True, exist_ok=True)
        team = {
            "id": EVAL_TEAM_ID,
            "goal": "Evaluate the target agent on one task.",
            "calls": {
                "work": {
                    "type": "agent",
                    "agent": name,
                    "responsibility": "Answer the user's request.",
                    "inputs": {"user_message": True},
                    "output": {"record": "TaskResult"},
                }
            },
            "output": {"from": "work", "record": "TaskResult"},
        }
        (teams_dir / f"{EVAL_TEAM_ID}.yml").write_text(
            yaml.safe_dump(team, sort_keys=False, allow_unicode=True), encoding="utf-8"
        )
        flow = {
            "id": "__eval__",
            "entry": "target",
            "teams": {"target": {"team": EVAL_TEAM_ID, "inputs": {"user_message": True}}},
        }
        (workspace / EVAL_FLOW_REL).write_text(
            yaml.safe_dump(flow, sort_keys=False, allow_unicode=True), encoding="utf-8"
        )
        return EVAL_FLOW_REL, reasons

    reasons.append(f"unknown target kind {kind!r}")
    return EVAL_FLOW_REL, reasons


def prepare_user_workspace(
    workspace: Path,
    source_workspace: str | Path,
    heron_cfg: dict,
    arm: str,
) -> tuple[list[str], str]:
    """Copy the user's `.agents` into the run workspace and resolve its flow."""
    reasons: list[str] = []
    source = Path(source_workspace).resolve()
    if not (source / ".agents").is_dir():
        reasons.append(f"workspace {source} has no .agents directory")
        return reasons, EVAL_FLOW_REL
    shutil.copytree(
        source / ".agents",
        workspace / ".agents",
        ignore=_ignore_user_paths(source),
        dirs_exist_ok=True,
    )
    if arm == "repl-on":
        apply_arm(workspace, "repl-on")
        set_repl_setting(workspace, True)
    elif arm == "repl-off":
        apply_arm(workspace, "repl-off")
        set_repl_setting(workspace, False)
    if not (workspace / ".agents" / "models.json").is_file():
        reasons.append("workspace has no .agents/models.json (the run uses the workspace's own model registry)")
    flow, target_reasons = apply_target(workspace, dict(heron_cfg.get("target") or {}))
    reasons.extend(target_reasons)
    return reasons, flow
