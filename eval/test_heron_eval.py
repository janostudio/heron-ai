"""Unit tests for the heron eval loader, event normalization and checks.

Run with: python3 -m unittest discover -s eval
Imports stay on the standard library so these run without inspect_ai.
"""
from __future__ import annotations

import json
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

from heron_cases import CaseError, load_cases
from heron_checks import evaluate, summarize
from heron_events import observe


def _write_session(root: Path, events: list[dict]) -> Path:
    session = root / "session"
    session.mkdir(parents=True)
    layers = {"flow": [], "team": [], "agent": []}
    for event in events:
        layer = event.get("_layer", "agent")
        layers[layer].append(event)
    for layer, items in layers.items():
        (session / f"{layer}.jsonl").write_text(
            "\n".join(json.dumps(item) for item in items) + "\n", encoding="utf-8"
        )
    return session


def _case_sample(**overrides) -> dict:
    sample = {
        "id": "demo-case",
        "input": "do the thing",
        "metadata": {
            "heron": {"scaffold": "agent"},
            "workspace_template": "demo-case/fixtures/repo",
            "checks": [{"turn_status": "completed"}, {"no_failed_tool_calls": True}],
        },
    }
    for key, value in overrides.items():
        if key in sample:
            sample[key] = value
        else:
            sample["metadata"][key] = value
    return sample


class LoadCasesTests(unittest.TestCase):
    def _write_cases(self, root: Path, samples: list[dict]) -> None:
        case_dir = root / "demo-case"
        (case_dir / "fixtures" / "repo").mkdir(parents=True)
        (case_dir / "dataset.jsonl").write_text(
            "\n".join(json.dumps(item) for item in samples) + "\n", encoding="utf-8"
        )

    def test_accepts_the_repository_case(self) -> None:
        cases = load_cases(Path(__file__).resolve().parent / "cases")
        self.assertEqual([case["id"] for case in cases], ["l1-convergence-rename"])

    def test_rejects_unknown_check(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._write_cases(root, [_case_sample(checks=[{"no_such_check": True}])])
            with self.assertRaises(CaseError) as ctx:
                load_cases(root)
            self.assertIn("unknown check", str(ctx.exception))

    def test_rejects_unknown_metadata_key(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._write_cases(root, [_case_sample(extra="x")])
            with self.assertRaises(CaseError) as ctx:
                load_cases(root)
            self.assertIn("unknown metadata keys", str(ctx.exception))

    def test_rejects_unsafe_id(self) -> None:
        for bad in ("../escape", "a/b", ".hidden", "a..b"):
            with tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                self._write_cases(root, [_case_sample(id=bad)])
                with self.assertRaises(CaseError) as ctx:
                    load_cases(root)
                self.assertIn("may only use", str(ctx.exception))

    def test_rejects_missing_workspace_template(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            case_dir = root / "demo-case"
            case_dir.mkdir(parents=True)
            sample = _case_sample(workspace_template="demo-case/missing")
            (case_dir / "dataset.jsonl").write_text(json.dumps(sample) + "\n", encoding="utf-8")
            with self.assertRaises(CaseError) as ctx:
                load_cases(root)
            self.assertIn("does not exist", str(ctx.exception))


class ObserveTests(unittest.TestCase):
    def test_folds_turn_and_tool_facts(self) -> None:
        events = [
            {
                "_layer": "flow",
                "seq": 1,
                "type": "session.turn.started",
                "flow_session_id": "fs_demo",
                "payload": {"turn": {"origin": "user"}},
            },
            {
                "seq": 3,
                "type": "session.agent.model_response",
                "flow_session_id": "fs_demo",
                "payload": {
                    "round": 0,
                    "finish_reason": "tool_calls",
                    "text": "",
                    "tool_calls": [{"id": "call_1", "name": "Bash", "arguments": {"command": "ls"}}],
                    "usage": {"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
                    "duration_ms": 3,
                },
            },
            {
                "seq": 4,
                "type": "session.tool_call.started",
                "flow_session_id": "fs_demo",
                "payload": {"tool_call_id": "call_1", "tool_name": "Bash", "arguments": {"command": "ls"}, "round": 0},
            },
            {
                "seq": 5,
                "type": "session.tool_call.completed",
                "flow_session_id": "fs_demo",
                "payload": {"tool_call_id": "call_1", "tool_name": "Bash", "exit_code": 0, "content": "ok"},
            },
            {
                "_layer": "flow",
                "seq": 6,
                "type": "session.turn.ended",
                "flow_session_id": "fs_demo",
                "payload": {
                    "stop_reason": "end_turn",
                    "awaiting": "user",
                    "origin": "user",
                    "error": "",
                    "reply": "done",
                    "session": {"status": "idle"},
                },
            },
        ]
        with tempfile.TemporaryDirectory() as tmp:
            session = _write_session(Path(tmp), events)
            obs = observe(session)
        self.assertEqual(obs.session_id, "fs_demo")
        self.assertEqual(obs.stop_reason, "end_turn")
        self.assertEqual(obs.reply, "done")
        self.assertEqual(obs.usage["total_tokens"], 15)
        self.assertEqual(len(obs.model_responses), 1)
        self.assertEqual(len(obs.tool_calls), 1)
        self.assertTrue(obs.tool_calls[0].ok)
        self.assertEqual(obs.tool_calls[0].exit_code, 0)
        self.assertEqual(obs.failed_tool_calls, 0)

    def test_failed_tool_call_carries_error_class(self) -> None:
        events = [
            {
                "seq": 1,
                "type": "session.tool_call.started",
                "flow_session_id": "fs_demo",
                "payload": {"tool_call_id": "c1", "tool_name": "REPL", "arguments": {}},
            },
            {
                "seq": 2,
                "type": "session.tool_call.failed",
                "flow_session_id": "fs_demo",
                "payload": {
                    "tool_call_id": "c1",
                    "tool_name": "REPL",
                    "error": "boom",
                    "error_class": "invalid_input",
                },
            },
        ]
        with tempfile.TemporaryDirectory() as tmp:
            obs = observe(_write_session(Path(tmp), events))
        self.assertEqual(obs.failed_tool_calls, 1)
        self.assertEqual(obs.tool_failure_classes, {"invalid_input": 1})


class ChecksTests(unittest.TestCase):
    def _obs(self):
        events = [
            {
                "seq": 1,
                "type": "session.tool_call.started",
                "flow_session_id": "fs_demo",
                "payload": {"tool_call_id": "c1", "tool_name": "Bash", "arguments": {}},
            },
            {
                "seq": 2,
                "type": "session.tool_call.completed",
                "flow_session_id": "fs_demo",
                "payload": {"tool_call_id": "c1", "tool_name": "Bash", "exit_code": 0},
            },
            {
                "seq": 3,
                "type": "session.turn.ended",
                "flow_session_id": "fs_demo",
                "payload": {"stop_reason": "end_turn", "error": "", "session": {"status": "idle"}},
            },
        ]
        with tempfile.TemporaryDirectory() as tmp:
            return observe(_write_session(Path(tmp), events))

    def test_turn_status_completed_maps_to_end_turn(self) -> None:
        result = evaluate([{"turn_status": "completed"}], self._obs(), ".")[0]
        self.assertTrue(result["passed"])

    def test_tool_call_streak_measures_consecutive_calls(self) -> None:
        obs = self._obs()
        passed = evaluate([{"tool_call_streak": {"tool": "Bash", "max": 1}}], obs, ".")[0]
        failed = evaluate([{"tool_call_streak": {"tool": "Bash", "max": 0}}], obs, ".")[0]
        self.assertTrue(passed["passed"])
        self.assertFalse(failed["passed"])

    def test_verify_command_checks_exit_code(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            ok = evaluate([{"verify_command": {"command": "exit 0", "expect_exit": 0}}], self._obs(), tmp)[0]
            bad = evaluate([{"verify_command": {"command": "exit 1", "expect_exit": 0}}], self._obs(), tmp)[0]
        self.assertTrue(ok["passed"])
        self.assertFalse(bad["passed"])

    def test_summarize_counts_applicable_checks(self) -> None:
        results = [
            {"check": "a", "passed": True, "applicable": True},
            {"check": "b", "passed": False, "applicable": True},
            {"check": "c", "passed": None, "applicable": False},
        ]
        quality, all_passed = summarize(results)
        self.assertEqual(quality, 0.5)
        self.assertFalse(all_passed)


if __name__ == "__main__":
    unittest.main()
