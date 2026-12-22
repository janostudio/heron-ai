"""Inspect solver that runs one heron eval sample in an isolated workspace.

One sample = copy the workspace template + scaffold, start `heron --json-rpc`,
send one turn, copy the session logs back to the run directory, run the checks
and record everything. Solver failures never raise: they become an invalid run
with the reason attached, so one broken sample cannot abort a batch.
"""
from __future__ import annotations

import asyncio
import json
import os
import queue
import re
import shutil
import signal
import subprocess
import threading
import time
import uuid
from pathlib import Path

import yaml
from inspect_ai.solver import Generate, TaskState, solver

from heron_checks import evaluate, summarize
from heron_events import build_messages, observe, summary

EVAL_DIR = Path(__file__).resolve().parent
CODE_TOOLS = {"Bash", "Read", "Write", "Grep", "Glob"}
FRONTMATTER = re.compile(r"\A---\s*\n(.*?)\n---\s*\n?(.*)\Z", re.S)

RESULT_LIFECYCLE_KEYS = (
    "run_id",
    "run_dir",
    "execution_valid",
    "invalid_reasons",
    "checks",
    "quality",
    "passed",
    "tokens",
    "model_rounds",
    "tool_calls",
    "stop_reason",
    "session_id",
)


def _write_json(path: Path, payload: dict) -> None:
    path.write_text(json.dumps(payload, ensure_ascii=False, indent=2), encoding="utf-8")


def _apply_arm(workspace: Path, arm: str) -> None:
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
        if arm == "heron" and CODE_TOOLS & set(builtin):
            tools["builtin"] = [name for name in builtin if name not in CODE_TOOLS] + ["REPL"]
        elif arm == "heron-lite":
            tools["builtin"] = [name for name in builtin if name != "REPL"]
        dumped = yaml.safe_dump(meta, sort_keys=False, allow_unicode=True).strip()
        agent_md.write_text(f"---\n{dumped}\n---\n\n{match.group(2)}", encoding="utf-8")


def _prepare_workspace(workspace: Path, scaffold: str, arm: str, model: str) -> list[str]:
    reasons: list[str] = []
    scaffold_dir = EVAL_DIR / "scaffolds" / scaffold / ".agents"
    shutil.copytree(scaffold_dir, workspace / ".agents")
    _apply_arm(workspace, arm)

    base_url = os.environ.get("HERON_EVAL_BASE_URL", "")
    api_key = os.environ.get("HERON_EVAL_API_KEY", "")
    if not base_url or not api_key:
        reasons.append("missing model endpoint: set HERON_EVAL_BASE_URL and HERON_EVAL_API_KEY")
    else:
        _write_json(
            workspace / ".agents" / "models.json",
            {
                "model": model,
                "models": [
                    {
                        "id": model,
                        "name": model,
                        "protocol": os.environ.get("HERON_EVAL_PROTOCOL", "openai_chat"),
                        "base_url": base_url,
                        "api_key": api_key,
                    }
                ],
            },
        )
    _write_json(
        workspace / ".agents" / "settings.json",
        {"tools": {"repl": {"enabled": arm == "heron"}}},
    )
    return reasons


def _stop_process(proc: subprocess.Popen) -> None:
    if proc.poll() is not None:
        return
    try:
        os.killpg(os.getpgid(proc.pid), signal.SIGTERM)
    except (ProcessLookupError, PermissionError):
        pass
    try:
        proc.wait(timeout=5)
    except subprocess.TimeoutExpired:
        try:
            os.killpg(os.getpgid(proc.pid), signal.SIGKILL)
        except (ProcessLookupError, PermissionError):
            pass
        try:
            proc.wait(timeout=5)
        except subprocess.TimeoutExpired:
            pass


def _run_turn(
    workspace: Path,
    prompt: str,
    timeout: float,
    stream_path: Path,
    stderr_path: Path,
) -> tuple[dict | None, bool]:
    heron_bin = os.environ.get("HERON_EVAL_BIN") or "heron"
    command = [heron_bin, "--json-rpc", "--flow", ".agents/flows/default.yml"]
    response: dict | None = None
    timed_out = False

    with open(stderr_path, "w", encoding="utf-8") as err_file, open(stream_path, "w", encoding="utf-8") as stream_file:
        proc = subprocess.Popen(
            command,
            cwd=str(workspace),
            stdin=subprocess.PIPE,
            stdout=subprocess.PIPE,
            stderr=err_file,
            text=True,
            bufsize=1,
            start_new_session=True,
        )
        lines: "queue.Queue[str | None]" = queue.Queue()

        def _reader() -> None:
            try:
                assert proc.stdout is not None
                for line in proc.stdout:
                    lines.put(line)
            finally:
                lines.put(None)

        threading.Thread(target=_reader, daemon=True).start()
        try:
            assert proc.stdin is not None
            request = {
                "jsonrpc": "2.0",
                "id": 1,
                "method": "turn",
                "params": {"session_id": "", "input": prompt},
            }
            proc.stdin.write(json.dumps(request, ensure_ascii=False) + "\n")
            proc.stdin.flush()
        except (BrokenPipeError, OSError):
            pass

        deadline = time.time() + timeout
        while True:
            remaining = deadline - time.time()
            if remaining <= 0:
                timed_out = True
                break
            try:
                line = lines.get(timeout=min(0.5, remaining))
            except queue.Empty:
                if proc.poll() is not None and lines.empty():
                    break
                continue
            if line is None:
                break
            stream_file.write(line)
            stream_file.flush()
            try:
                message = json.loads(line)
            except ValueError:
                continue
            if message.get("id") == 1:
                response = message
                break

        _stop_process(proc)
        try:
            if proc.stdin is not None:
                proc.stdin.close()
        except OSError:
            pass

    return response, timed_out


def _run_sample(
    state: TaskState,
    cases_dir: str,
    output_dir: str,
    timeout: float,
    arm: str,
    model: str,
) -> TaskState:
    metadata = dict(state.metadata or {})
    sample_id = str(state.sample_id)
    heron_cfg = dict(metadata.get("heron") or {})
    scaffold = str(heron_cfg.get("scaffold") or "agent")
    checks = list(metadata.get("checks") or [])
    template_rel = str(metadata.get("workspace_template") or "")
    epoch = int(getattr(state, "epoch", 0) or 0)

    safe_id = re.sub(r"[^A-Za-z0-9._-]", "_", sample_id).strip(".") or "sample"
    run_id = f"{safe_id}-{arm}-e{epoch}-{uuid.uuid4().hex[:6]}"
    run_dir = Path(output_dir) / safe_id / arm / run_id
    workspace = run_dir / "workspace"
    started_at = time.time()

    result: dict = {
        "sample_id": sample_id,
        "arm": arm,
        "model": model,
        "epoch": epoch,
        "run_id": run_id,
        "execution_valid": False,
        "invalid_reasons": [],
        "checks": [],
        "quality": 0.0,
        "passed": False,
        "tokens": {},
        "model_rounds": 0,
        "tool_calls": 0,
        "stop_reason": "",
        "session_id": "",
    }
    run_dir.mkdir(parents=True, exist_ok=True)

    try:
        shutil.copytree(Path(cases_dir) / template_rel, workspace)
        invalid = _prepare_workspace(workspace, scaffold, arm, model)
        result["invalid_reasons"].extend(invalid)

        if not invalid:
            response, timed_out = _run_turn(
                workspace,
                state.input_text,
                timeout,
                run_dir / "stream.jsonl",
                run_dir / "heron.stderr",
            )
            if timed_out:
                result["invalid_reasons"].append(f"timeout after {timeout:g}s")
            elif response is None:
                result["invalid_reasons"].append("no json-rpc response")
            elif "error" in response:
                err = response.get("error") or {}
                result["invalid_reasons"].append(
                    f"json-rpc error: {err.get('message') or err}"
                )
            else:
                payload = response.get("result") or {}
                session_id = str(payload.get("session_id") or "")
                result["session_id"] = session_id
                session_src = workspace / ".agents" / "data" / "sessions" / session_id
                if session_id and session_src.is_dir():
                    shutil.copytree(session_src, run_dir / "session")
                else:
                    result["invalid_reasons"].append(
                        f"session log not found for {session_id or '<empty>'}"
                    )

            if not result["invalid_reasons"]:
                obs = observe(run_dir / "session")
                _write_json(run_dir / "observation.json", summary(obs))
                check_results = evaluate(
                    checks,
                    obs,
                    str(workspace),
                    verify_timeout=float(os.environ.get("HERON_EVAL_VERIFY_TIMEOUT", "120")),
                )
                quality, all_passed = summarize(check_results)
                result["checks"] = check_results
                result["quality"] = quality
                result["passed"] = bool(all_passed)
                result["execution_valid"] = True
                result["tokens"] = obs.usage
                result["model_rounds"] = len(obs.model_responses)
                result["tool_calls"] = len(obs.tool_calls)
                result["stop_reason"] = obs.stop_reason
                try:
                    state.messages = build_messages(state.input_text, obs)
                except Exception:
                    pass
    except Exception as exc:  # noqa: BLE001 — one broken sample must not abort the batch
        result["invalid_reasons"].append(f"solver error: {type(exc).__name__}: {exc}")

    result["duration_ms"] = int((time.time() - started_at) * 1000)
    result["run_dir"] = str(run_dir)
    _write_json(run_dir / "result.json", result)
    _write_json(
        run_dir / "meta.json",
        {
            "sample_id": sample_id,
            "arm": arm,
            "model": model,
            "epoch": epoch,
            "run_id": run_id,
            "scaffold": scaffold,
            "timeout": timeout,
            "workspace_template": template_rel,
        },
    )

    updated = dict(state.metadata or {})
    updated["heron_result"] = {key: result[key] for key in RESULT_LIFECYCLE_KEYS}
    state.metadata = updated
    return state


@solver
def heron_solver(cases_dir: str, output_dir: str, timeout: float, arm: str, model: str):
    async def solve(state: TaskState, generate: Generate) -> TaskState:
        return await asyncio.to_thread(
            _run_sample, state, cases_dir, output_dir, float(timeout), arm, model
        )

    return solve
