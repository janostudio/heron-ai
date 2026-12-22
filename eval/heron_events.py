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
    script_call_id: str = ""
    script_step: int | None = None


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
    user_input: str = ""
    records: list[str] = field(default_factory=list)
    records_consumed: list[str] = field(default_factory=list)
    turn_origins: list[str] = field(default_factory=list)
    turn_starts: list[dict] = field(default_factory=list)
    team_turn_spans: list[dict] = field(default_factory=list)
    team_turn_overlaps: list[str] = field(default_factory=list)
    mailbox_events: list[dict] = field(default_factory=list)
    compactions: int = 0
    compaction_summaries: list[str] = field(default_factory=list)
    team_turns: list[str] = field(default_factory=list)

    @property
    def top_level_calls(self) -> list[ToolCall]:
        return [call for call in self.tool_calls if not call.script_call_id]

    @property
    def script_steps(self) -> list[ToolCall]:
        return [call for call in self.tool_calls if call.script_call_id]

    def failed_calls(self) -> list[ToolCall]:
        """Failed calls without double-counting a script wrapper and its failing step.

        When an inner step of a REPL program fails, the runtime records the
        failing step and the outer script call (whose error is "script error:
        ToolCallError: ..."). Counting both inflates one failure into two.
        """
        failed = [call for call in self.tool_calls if call.ok is False]
        failed_steps = [call for call in failed if call.script_call_id]
        if not failed_steps:
            return failed
        return [
            call
            for call in failed
            if call.script_call_id
            or not (
                call.name.upper() == "REPL"
                and ("ToolCallError" in call.error or "script error" in call.error)
            )
        ]

    @property
    def failed_tool_calls(self) -> int:
        return len(self.failed_calls())

    @property
    def tool_failure_classes(self) -> dict[str, int]:
        counts: dict[str, int] = {}
        for call in self.failed_calls():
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
    active_team_turns: dict[str, str] = {}
    team_spans: dict[str, dict] = {}

    for event in events:
        etype = str(event.get("type") or "")
        payload = event.get("payload") or {}
        if not obs.session_id:
            obs.session_id = str(event.get("flow_session_id") or "")

        if etype == "session.turn.started":
            turn = payload.get("turn") or {}
            origin = str(turn.get("origin") or payload.get("origin") or "")
            obs.origin = origin or obs.origin
            if origin:
                obs.turn_origins.append(origin)
                obs.turn_starts.append({"seq": int(event.get("seq") or 0), "origin": origin})
            obs.user_input = str(payload.get("input") or turn.get("input") or obs.user_input)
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
        elif etype == "session.record.consumed":
            record = payload.get("record") or {}
            name = record.get("name")
            if name:
                obs.records_consumed.append(str(name))
        elif etype.startswith("session.mailbox.message."):
            msg = payload.get("message") or {}
            to = msg.get("to") or {}
            obs.mailbox_events.append({
                "type": etype,
                "message_id": str(msg.get("message_id") or ""),
                "to_team": str(to.get("team_id") or event.get("team_id") or ""),
                "kind": str(msg.get("kind") or ""),
                "seq": int(event.get("seq") or 0),
            })
        elif etype == "session.context.compacted":
            obs.compactions += 1
            obs.compaction_summaries.append(str(payload.get("summary") or ""))
        elif etype == "session.team_turn.started":
            team_id = str(event.get("team_id") or "")
            turn_id = str(event.get("team_turn_id") or "")
            if team_id:
                obs.team_turns.append(team_id)
                if team_id in active_team_turns:
                    obs.team_turn_overlaps.append(
                        f"{team_id}: overlapping turns {active_team_turns[team_id]} and {turn_id or '?'}"
                    )
                active_team_turns[team_id] = turn_id or "?"
                span = {"team_id": team_id, "team_turn_id": turn_id, "start_seq": int(event.get("seq") or 0), "end_seq": None}
                obs.team_turn_spans.append(span)
                if turn_id:
                    team_spans[turn_id] = span
        elif etype == "session.team_turn.ended":
            team_id = str(event.get("team_id") or "")
            turn_id = str(event.get("team_turn_id") or "")
            span = team_spans.get(turn_id)
            if span is not None:
                span["end_seq"] = int(event.get("seq") or 0)
            if team_id and active_team_turns.get(team_id) is not None:
                del active_team_turns[team_id]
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
            script_step = payload.get("script_step")
            call = ToolCall(
                tool_call_id=call_id,
                name=str(payload.get("tool_name") or ""),
                arguments=dict(payload.get("arguments") or {}),
                round=int(payload.get("round") or 0),
                script_call_id=str(payload.get("script_call_id") or ""),
                script_step=int(script_step) if isinstance(script_step, int) else None,
            )
            calls[call_id] = call
            order.append(call_id)
        elif etype in ("session.tool_call.completed", "session.tool_call.failed"):
            call_id = str(payload.get("tool_call_id") or "")
            call = calls.get(call_id)
            if call is None:
                script_step = payload.get("script_step")
                call = ToolCall(
                    tool_call_id=call_id,
                    name=str(payload.get("tool_name") or ""),
                    arguments={},
                    script_call_id=str(payload.get("script_call_id") or ""),
                    script_step=int(script_step) if isinstance(script_step, int) else None,
                )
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
        "user_input": obs.user_input,
        "model_rounds": len(obs.model_responses),
        "tool_calls": len(obs.tool_calls),
        "top_level_tool_calls": len(obs.top_level_calls),
        "script_steps": len(obs.script_steps),
        "tool_failures": obs.failed_tool_calls,
        "tool_failure_classes": obs.tool_failure_classes,
        "usage": obs.usage,
        "records": obs.records,
        "records_consumed": obs.records_consumed,
        "turn_origins": obs.turn_origins,
        "team_turn_spans": obs.team_turn_spans,
        "team_turn_overlaps": obs.team_turn_overlaps,
        "mailbox_events": obs.mailbox_events,
        "compactions": obs.compactions,
        "compaction_summaries": obs.compaction_summaries,
        "team_turns": obs.team_turns,
        "tools": [
            {
                "name": call.name,
                "tool_call_id": call.tool_call_id,
                "round": call.round,
                "ok": call.ok,
                "error_class": call.error_class,
                "exit_code": call.exit_code,
                "script_step": call.script_step,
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
