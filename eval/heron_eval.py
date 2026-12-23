"""Inspect AI task for evaluating heron harness behaviour on deterministic cases."""
from __future__ import annotations

import os
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

from inspect_ai import Task, task
from inspect_ai.dataset import MemoryDataset, Sample
from inspect_ai.scorer import Score, Target, accuracy, scorer
from inspect_ai.solver import TaskState

from heron_cases import RUN_ARMS, load_cases
from heron_solver import heron_solver


@scorer(metrics=[accuracy()])
def quality():
    async def score(state: TaskState, target: Target) -> Score:
        result = (state.metadata or {}).get("heron_result") or {}
        checks = result.get("checks") or []
        if checks:
            parts = []
            for item in checks:
                status = "pass" if item.get("passed") else (
                    "n/a" if not item.get("applicable", True) else "fail"
                )
                parts.append(f"{item.get('check')}={status}")
            detail = "; ".join(parts)
        else:
            detail = "no checks recorded"
        return Score(value=float(result.get("quality", 0.0)), explanation=detail)

    return score


@scorer(metrics=[accuracy()])
def execution_valid():
    async def score(state: TaskState, target: Target) -> Score:
        result = (state.metadata or {}).get("heron_result") or {}
        valid = bool(result.get("execution_valid", False))
        reasons = result.get("invalid_reasons") or []
        explanation = "valid" if valid else "; ".join(str(reason) for reason in reasons)
        return Score(value=1.0 if valid else 0.0, explanation=explanation)

    return score


@task
def heron_eval(
    cases: str = "eval/cases",
    output: str = "eval/runs",
    timeout: float = 600.0,
    arm: str = "repl-on",
    model: str = "",
    workspace: str = ".",
) -> Task:
    if arm not in RUN_ARMS:
        raise ValueError(f"arm must be one of {list(RUN_ARMS)}, got {arm!r}")
    cases_path = Path(cases).resolve()
    loaded = load_cases(cases_path)
    all_user = all(case["metadata"]["heron"].get("scaffold") == "user" for case in loaded)
    model_id = model or os.environ.get("HERON_EVAL_MODEL", "")
    if not model_id:
        if all_user:
            model_id = "workspace-config"
        else:
            raise ValueError("model is required: pass -T model=<id> or set HERON_EVAL_MODEL")

    samples = [
        Sample(id=item["id"], input=item["input"], metadata=item["metadata"])
        for item in loaded
    ]
    return Task(
        dataset=MemoryDataset(
            samples,
            name=Path(cases).name,
            location=str(cases_path),
        ),
        solver=heron_solver(
            cases_dir=str(cases_path),
            output_dir=str(Path(output).resolve()),
            timeout=float(timeout),
            arm=arm,
            model=model_id,
            workspace=str(Path(workspace).resolve()),
        ),
        scorer=[quality(), execution_valid()],
        metadata={"kind": "heron", "arm": arm, "model": model_id},
    )
