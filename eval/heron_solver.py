"""Inspect solver that runs one heron eval sample in an isolated workspace.

One sample = copy the workspace template + scaffold, start `heron --json-rpc`,
send one turn, copy the session logs back to the run directory, run the checks
and record everything. Solver failures never raise: they become an invalid run
with the reason attached, so one broken sample cannot abort a batch.
"""
from __future__ import annotations

import asyncio
import functools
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

from inspect_ai.solver import Generate, TaskState, solver

from heron_checks import evaluate, summarize
from heron_events import build_messages, observe, summary
from heron_user import apply_arm as _apply_arm, copy_user_workspace, prepare_user_workspace

EVAL_DIR = Path(__file__).resolve().parent
LEVEL_BY_KIND = {"agent": "l1", "team": "l2", "flow": "l3"}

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
    "top_level_tool_calls",
    "script_steps",
    "prompt_tokens_per_round",
    "cache_hit_tokens",
    "stop_reason",
    "session_id",
)


def _write_json(path: Path, payload: dict) -> None:
    path.write_text(json.dumps(payload, ensure_ascii=False, indent=2), encoding="utf-8")


def _prepare_workspace(
    workspace: Path,
    scaffold: str,
    arm: str,
    model: str,
    heron_cfg: dict | None = None,
    source_workspace: str | None = None,
) -> tuple[list[str], str]:
    """Prepare the run workspace and return (invalid reasons, flow path)."""
    if scaffold == "user":
        return prepare_user_workspace(workspace, source_workspace or ".", heron_cfg or {}, arm)
    reasons: list[str] = []
    flow = ".agents/flows/default.yml"
    scaffold_dir = EVAL_DIR / "scaffolds" / scaffold / ".agents"
    shutil.copytree(scaffold_dir, workspace / ".agents")
    _apply_arm(workspace, arm)

    base_url = os.environ.get("HERON_EVAL_BASE_URL", "")
    api_key = os.environ.get("HERON_EVAL_API_KEY", "")
    if not base_url or not api_key:
        reasons.append("missing model endpoint: set HERON_EVAL_BASE_URL and HERON_EVAL_API_KEY")
    else:
        entry: dict = {
            "id": model,
            "name": model,
            "protocol": os.environ.get("HERON_EVAL_PROTOCOL", "openai_chat"),
            "base_url": base_url,
            "api_key": api_key,
        }
        raw_entry = os.environ.get("HERON_EVAL_MODEL_ENTRY", "").strip()
        if raw_entry:
            try:
                extra = json.loads(raw_entry)
            except ValueError:
                extra = None
            if isinstance(extra, dict):
                entry = dict(extra)
                entry.setdefault("id", model)
                entry["name"] = model
                entry["protocol"] = os.environ.get("HERON_EVAL_PROTOCOL", "openai_chat")
                entry["base_url"] = base_url
                entry["api_key"] = api_key
        _write_json(workspace / ".agents" / "models.json", {"model": model, "models": [entry]})
    _write_json(
        workspace / ".agents" / "settings.json",
        {"tools": {"repl": {"enabled": arm == "repl-on"}}},
    )
    return reasons, flow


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


def _heron_bin() -> str:
    """Return the binary under test.

    Harness evaluation must run against the engine built from the checkout
    being evaluated. Falling back to `heron` on PATH would silently evaluate
    whichever global install happens to be there.
    """
    heron_bin = os.environ.get("HERON_EVAL_BIN", "").strip()
    if not heron_bin:
        raise RuntimeError(
            "HERON_EVAL_BIN is not set: harness evaluation runs against the binary built "
            "from the repository under test (invoke `heron eval run`, which builds it)"
        )
    return heron_bin


@functools.lru_cache(maxsize=4)
def _binary_version(binary: str) -> str:
    try:
        proc = subprocess.run([binary, "--version"], capture_output=True, text=True, timeout=10)
        return (proc.stdout or proc.stderr).strip()
    except Exception:  # noqa: BLE001 — a missing version line must not hide the real result
        return ""


def _copy_latest_session(workspace: Path, run_dir: Path) -> None:
    """Keep the session logs a failed/timed-out run already wrote, for diagnosis."""
    target = run_dir / "session"
    if target.exists():
        return
    sessions_root = workspace / ".agents" / "data" / "sessions"
    if not sessions_root.is_dir():
        return
    candidates = [p for p in sessions_root.iterdir() if p.is_dir()]
    if not candidates:
        return
    latest = max(candidates, key=lambda p: p.stat().st_mtime)
    try:
        shutil.copytree(latest, target)
    except OSError:
        pass


def _send_turn(proc: subprocess.Popen, request_id: int, session_id: str, prompt: str) -> None:
    assert proc.stdin is not None
    request = {
        "jsonrpc": "2.0",
        "id": request_id,
        "method": "turn",
        "params": {"session_id": session_id, "input": prompt, "follow_async": True},
    }
    proc.stdin.write(json.dumps(request, ensure_ascii=False) + "\n")
    proc.stdin.flush()


def _wait_for_wakeup(workspace: Path, session_id: str, deadline: float) -> str:
    """Wait for a scheduled wake-up turn to end; returns fired/none/timeout."""
    path = workspace / ".agents" / "data" / "sessions" / session_id / "flow.jsonl"
    seen_created = False
    while time.time() < deadline:
        try:
            text = path.read_text(encoding="utf-8")
        except OSError:
            text = ""
        if not seen_created:
            if "session.wakeup.created" in text:
                seen_created = True
            else:
                return "none"
        for line in text.splitlines():
            try:
                event = json.loads(line)
            except ValueError:
                continue
            if event.get("type") != "session.turn.ended":
                continue
            payload = event.get("payload") or {}
            turn = payload.get("turn") or {}
            origin = str(turn.get("origin") or payload.get("origin") or "")
            if origin == "wakeup":
                time.sleep(0.2)
                return "fired"
        time.sleep(0.5)
    return "timeout"


def _run_turn(
    workspace: Path,
    prompts: list[str],
    timeout: float,
    stream_path: Path,
    stderr_path: Path,
    wait_wakeup: bool = False,
    flow: str = ".agents/flows/default.yml",
) -> tuple[dict | None, bool]:
    heron_bin = _heron_bin()
    command = [heron_bin, "--json-rpc", "--flow", flow]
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
        prompt_index = 0
        current_id = 1
        session_id = ""
        try:
            _send_turn(proc, current_id, "", prompts[prompt_index])
        except (BrokenPipeError, OSError):
            pass

        deadline = time.time() + timeout
        initial_turn = ""
        awaiting_async = False
        turn_completed = False
        wakeup_seen = False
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
            if message.get("id") == current_id and (
                message.get("result") is not None or message.get("error") is not None
            ):
                response = message
                result = message.get("result") or {}
                if result.get("session_id"):
                    session_id = str(result["session_id"])
                if message.get("error") is not None:
                    turn_completed = True
                elif result.get("intermediate"):
                    # A dispatch turn answers "handed off"; the real reply
                    # arrives on a later FlowTurn carried by progress frames.
                    awaiting_async = True
                    initial_turn = str(result.get("flow_turn_id") or "")
                    continue
                else:
                    turn_completed = True
            elif awaiting_async and message.get("method") == "progress":
                params = message.get("params") or {}
                if (
                    params.get("type") == "status"
                    and str(params.get("flow_turn_id") or "") != initial_turn
                    and not params.get("intermediate")
                ):
                    turn_completed = True
                    if wait_wakeup and params.get("origin") == "wakeup":
                        wakeup_seen = True
            elif wait_wakeup and message.get("method") == "progress":
                params = message.get("params") or {}
                if params.get("type") == "status" and params.get("origin") == "wakeup":
                    wakeup_seen = True
                    turn_completed = True

            if turn_completed:
                if wait_wakeup and not wakeup_seen and prompt_index + 1 >= len(prompts):
                    outcome = _wait_for_wakeup(workspace, session_id, deadline)
                    if outcome == "fired":
                        wakeup_seen = True
                    elif outcome == "none":
                        break
                    else:
                        break
                    turn_completed = True
                if prompt_index + 1 < len(prompts):
                    prompt_index += 1
                    current_id += 1
                    try:
                        _send_turn(proc, current_id, session_id, prompts[prompt_index])
                    except (BrokenPipeError, OSError):
                        break
                    awaiting_async = False
                    turn_completed = False
                    initial_turn = ""
                    continue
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
    workspace_dir: str = ".",
) -> TaskState:
    metadata = dict(state.metadata or {})
    sample_id = str(state.sample_id)
    heron_cfg = dict(metadata.get("heron") or {})
    scaffold = str(heron_cfg.get("scaffold") or "agent")
    checks = list(metadata.get("checks") or [])
    template_rel = str(metadata.get("workspace_template") or "")
    target = dict(heron_cfg.get("target") or {}) if scaffold == "user" else {}
    fixture = str(heron_cfg.get("fixture") or ("empty" if scaffold == "user" else ""))
    level = LEVEL_BY_KIND.get(str(target.get("kind") or ""), "") if scaffold == "user" else ""
    epoch = int(getattr(state, "epoch", 0) or 0)

    safe_id = re.sub(r"[^A-Za-z0-9._-]", "_", sample_id).strip(".") or "sample"
    run_id = f"{safe_id}-{arm}-e{epoch}-{uuid.uuid4().hex[:6]}"
    run_dir = Path(output_dir) / safe_id / arm / run_id
    workspace = run_dir / "workspace"
    started_at = time.time()

    heron_bin = os.environ.get("HERON_EVAL_BIN", "").strip()
    heron_version = _binary_version(heron_bin) if heron_bin else ""
    result: dict = {
        "sample_id": sample_id,
        "arm": arm,
        "model": model,
        "heron_bin": heron_bin,
        "heron_version": heron_version,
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
        "top_level_tool_calls": 0,
        "script_steps": 0,
        "prompt_tokens_per_round": 0.0,
        "cache_hit_tokens": 0,
        "stop_reason": "",
        "session_id": "",
        "target": target,
        "level": level,
        "fixture": fixture,
    }
    run_dir.mkdir(parents=True, exist_ok=True)

    try:
        cases_root = Path(cases_dir)
        if scaffold == "user":
            if fixture == "workspace":
                copy_user_workspace(workspace_dir, workspace)
            else:
                workspace.mkdir(parents=True, exist_ok=True)
            if template_rel:
                shutil.copytree(cases_root / template_rel, workspace, dirs_exist_ok=True)
        else:
            shutil.copytree(cases_root / template_rel, workspace)
        invalid, flow = _prepare_workspace(
            workspace, scaffold, arm, model, heron_cfg=heron_cfg, source_workspace=workspace_dir
        )
        result["invalid_reasons"].extend(invalid)

        if not invalid:
            prompts = [str(state.input_text)]
            turns = heron_cfg.get("turns")
            if isinstance(turns, list) and turns:
                prompts = [str(item) for item in turns]
            response, timed_out = _run_turn(
                workspace,
                prompts,
                timeout,
                run_dir / "stream.jsonl",
                run_dir / "heron.stderr",
                wait_wakeup=bool(heron_cfg.get("wait_wakeup")),
                flow=flow,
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
                result["top_level_tool_calls"] = len(obs.top_level_calls)
                result["script_steps"] = len(obs.script_steps)
                prompt_tokens = int((obs.usage or {}).get("prompt_tokens") or 0)
                result["prompt_tokens_per_round"] = round(
                    prompt_tokens / max(1, len(obs.model_responses)), 1
                )
                cache_hit = (
                    obs.usage.get("prompt_cache_hit_tokens")
                    or obs.usage.get("cache_read_input_tokens")
                    or 0
                )
                result["cache_hit_tokens"] = int(cache_hit)
                result["stop_reason"] = obs.stop_reason
                try:
                    state.messages = build_messages(state.input_text, obs)
                except Exception:
                    pass
        if not (run_dir / "session").exists():
            _copy_latest_session(workspace, run_dir)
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
            "target": target,
            "fixture": fixture,
            "timeout": timeout,
            "workspace_template": template_rel,
            "heron_bin": heron_bin,
            "heron_version": heron_version,
        },
    )

    updated = dict(state.metadata or {})
    updated["heron_result"] = {key: result[key] for key in RESULT_LIFECYCLE_KEYS}
    state.metadata = updated
    return state


@solver
def heron_solver(
    cases_dir: str,
    output_dir: str,
    timeout: float,
    arm: str,
    model: str,
    workspace: str = ".",
):
    async def solve(state: TaskState, generate: Generate) -> TaskState:
        return await asyncio.to_thread(
            _run_sample, state, cases_dir, output_dir, float(timeout), arm, model, workspace
        )

    return solve
