"""Normalize a heron FlowSession's three-layer logs into one observation.

The three jsonl files (flow/team/agent) share a globally monotonic `seq`, so a
single observation is built by merging them in that order. Only events the
evaluator relies on are folded into fields; the merged event list stays
available for checks that need to inspect raw payloads later.
"""
from __future__ import annotations

import json
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

LAYERS = ("flow", "team", "agent")


@dataclass
class ToolCall:
    tool_call_id: str
    name: str
    arguments: dict
    round: int = 0
    ok: bool | None = None
    error: str = ""
    error_class: str = ""
    exit_code: int | None = None
    content: str = ""


@dataclass
class ModelResponse:
    round: int
    finish_reason: str
    text: str
    tool_calls: list[dict]
    usage: dict
    duration_ms: int


@dataclass
class Observation:
    session_id: str = ""
    events: list[dict] = field(default_factory=list)
    tool_calls: list[ToolCall] = field(default_factory=list)
    model_responses: list[ModelResponse] = field(default_factory=list)
    usage: dict = field(default_factory=dict)
    stop_reason: str = ""
    awaiting: str = ""
    origin: str = ""
    error: str = ""
    reply: str = ""
    status: str = ""
    records: list[str] = field(default_factory=list)
    compactions: int = 0
    team_turns: list[str] = field(default_factory=list)

    @property
    def failed_tool_calls(self) -> int:
        return sum(1 for call in self.tool_calls if call.ok is False)

    @property
    def tool_failure_classes(self) -> dict[str, int]:
        counts: dict[str, int] = {}
        for call in self.tool_calls:
            if call.ok is False:
                key = call.error_class or "unknown"
                counts[key] = counts.get(key, 0) + 1
        return counts


def load_events(session_dir: str | Path) -> list[dict]:
    events: list[dict] = []
    for layer in LAYERS:
        path = Path(session_dir) / f"{layer}.jsonl"
        if not path.is_file():
            continue
        for line in path.read_text(encoding="utf-8").splitlines():
            line = line.strip()
            if not line:
                continue
            events.append(json.loads(line))
    events.sort(key=lambda event: event.get("seq", 0))
    return events


def _add_usage(total: dict, usage: dict) -> None:
    for key, value in usage.items():
        if isinstance(value, (int, float)) and not isinstance(value, bool):
            total[key] = total.get(key, 0) + value


def observe(session_dir: str | Path) -> Observation:
    events = load_events(session_dir)
    obs = Observation(events=events)
    calls: dict[str, ToolCall] = {}
    order: list[str] = []

    for event in events:
        etype = str(event.get("type") or "")
        payload = event.get("payload") or {}
        if not obs.session_id:
            obs.session_id = str(event.get("flow_session_id") or "")

        if etype == "session.turn.started":
            turn = payload.get("turn") or {}
            obs.origin = str(turn.get("origin") or obs.origin)
        elif etype == "session.turn.ended":
            obs.stop_reason = str(payload.get("stop_reason") or "")
            obs.awaiting = str(payload.get("awaiting") or "")
            obs.error = str(payload.get("error") or "")
            obs.reply = str(payload.get("reply") or "")
            obs.origin = str(payload.get("origin") or obs.origin)
            session = payload.get("session") or {}
            obs.status = str(session.get("status") or obs.status)
        elif etype == "session.record.published":
            record = payload.get("record") or {}
            name = record.get("name")
            if name:
                obs.records.append(str(name))
        elif etype == "session.context.compacted":
            obs.compactions += 1
        elif etype == "session.team_turn.started":
            team_id = event.get("team_id")
            if team_id:
                obs.team_turns.append(str(team_id))
        elif etype == "session.agent.model_response":
            response = ModelResponse(
                round=int(payload.get("round") or 0),
                finish_reason=str(payload.get("finish_reason") or ""),
                text=str(payload.get("text") or ""),
                tool_calls=list(payload.get("tool_calls") or []),
                usage=dict(payload.get("usage") or {}),
                duration_ms=int(payload.get("duration_ms") or 0),
            )
            obs.model_responses.append(response)
            _add_usage(obs.usage, response.usage)
        elif etype == "session.tool_call.started":
            call_id = str(payload.get("tool_call_id") or "")
            call = ToolCall(
                tool_call_id=call_id,
                name=str(payload.get("tool_name") or ""),
                arguments=dict(payload.get("arguments") or {}),
                round=int(payload.get("round") or 0),
            )
            calls[call_id] = call
            order.append(call_id)
        elif etype in ("session.tool_call.completed", "session.tool_call.failed"):
            call_id = str(payload.get("tool_call_id") or "")
            call = calls.get(call_id)
            if call is None:
                call = ToolCall(tool_call_id=call_id, name=str(payload.get("tool_name") or ""), arguments={})
                calls[call_id] = call
                order.append(call_id)
            if not call.name:
                call.name = str(payload.get("tool_name") or "")
            if etype == "session.tool_call.completed":
                call.ok = True
                call.content = str(payload.get("content") or payload.get("stdout") or "")
                if isinstance(payload.get("exit_code"), int):
                    call.exit_code = int(payload["exit_code"])
            else:
                call.ok = False
                call.error = str(payload.get("error") or "")
                call.error_class = str(payload.get("error_class") or "")

    obs.tool_calls = [calls[call_id] for call_id in order]
    if not obs.session_id:
        for event in events:
            session_id = event.get("flow_session_id")
            if session_id:
                obs.session_id = str(session_id)
                break
    return obs


def summary(obs: Observation) -> dict:
    """The JSON-serializable view written to observation.json."""
    return {
        "session_id": obs.session_id,
        "status": obs.status,
        "stop_reason": obs.stop_reason,
        "awaiting": obs.awaiting,
        "origin": obs.origin,
        "error": obs.error,
        "reply": obs.reply,
        "model_rounds": len(obs.model_responses),
        "tool_calls": len(obs.tool_calls),
        "tool_failures": obs.failed_tool_calls,
        "tool_failure_classes": obs.tool_failure_classes,
        "usage": obs.usage,
        "records": obs.records,
        "compactions": obs.compactions,
        "team_turns": obs.team_turns,
        "tools": [
            {
                "name": call.name,
                "tool_call_id": call.tool_call_id,
                "round": call.round,
                "ok": call.ok,
                "error_class": call.error_class,
                "exit_code": call.exit_code,
            }
            for call in obs.tool_calls
        ],
    }


def build_messages(user_input: str, obs: Observation) -> list:
    """Build Inspect chat messages from the observation for the log viewer."""
    from inspect_ai.model import ChatMessageAssistant, ChatMessageTool, ChatMessageUser
    from inspect_ai.tool import ToolCall as MessageToolCall

    messages: list[Any] = [ChatMessageUser(content=user_input)]
    results = {call.tool_call_id: call for call in obs.tool_calls}
    for response in obs.model_responses:
        tool_calls = []
        for raw in response.tool_calls:
            raw = raw or {}
            tool_calls.append(
                MessageToolCall(
                    id=str(raw.get("id") or ""),
                    function=str(raw.get("name") or ""),
                    arguments=dict(raw.get("arguments") or {}),
                )
            )
        messages.append(ChatMessageAssistant(content=response.text, tool_calls=tool_calls or None))
        for raw in response.tool_calls:
            raw = raw or {}
            call = results.get(str(raw.get("id") or ""))
            if call is None:
                continue
            messages.append(
                ChatMessageTool(
                    content=call.content or call.error or "",
                    tool_call_id=call.tool_call_id,
                    function=call.name,
                )
            )
    return messages
