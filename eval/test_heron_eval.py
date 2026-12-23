"""Unit tests for the heron eval loader, event normalization and checks.

Run with: python3 -m unittest discover -s eval
Imports stay on the standard library so these run without inspect_ai.
"""
from __future__ import annotations

import json
import os
import sys
import tempfile
import unittest
import unittest.mock
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

from heron_cases import CaseError, load_cases
from heron_checks import evaluate, summarize
from heron_events import observe
from heron_cli import collect_results, load_config, resolve_model, resolve_run_defaults
from heron_user import prepare_user_workspace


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
        self.assertEqual(
            sorted(case["id"] for case in cases),
            [
                "l1-compaction-constraint",
                "l1-convergence-rename",
                "l1-error-recovery-build",
                "l1-tool-choice-grep",
                "l2-dispatch-investigate",
                "l2-isolation-cross-team",
                "l2-no-parallel-team",
                "l2-record-handoff",
                "l3-mailbox-roundtrip",
                "l3-resume-context",
                "l3-route-whitelist",
            ],
        )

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


class UserCaseTests(unittest.TestCase):
    def _write_user_case(self, root: Path, sample: dict) -> None:
        case_dir = root / "l1-demo"
        case_dir.mkdir(parents=True, exist_ok=True)
        (case_dir / "dataset.jsonl").write_text(json.dumps(sample) + "\n", encoding="utf-8")

    def _sample(self, **heron_overrides) -> dict:
        heron = {"scaffold": "user", "target": {"kind": "agent", "name": "coder"}}
        heron.update(heron_overrides)
        return {
            "id": "l1-demo",
            "input": "do the thing",
            "metadata": {"heron": heron, "checks": [{"turn_status": "completed"}]},
        }

    def test_accepts_user_scaffold_without_template_or_scaffold_dir(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._write_user_case(root, self._sample())
            cases = load_cases(root)
        heron = cases[0]["metadata"]["heron"]
        self.assertEqual(heron["scaffold"], "user")
        self.assertEqual(heron["target"], {"kind": "agent", "name": "coder"})

    def test_accepts_user_flow_target_and_workspace_fixture(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            sample = self._sample(target={"kind": "flow"}, fixture="workspace")
            self._write_user_case(root, sample)
            cases = load_cases(root)
        self.assertEqual(cases[0]["metadata"]["heron"]["fixture"], "workspace")

    def test_user_scaffold_requires_target(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            sample = self._sample()
            del sample["metadata"]["heron"]["target"]
            self._write_user_case(root, sample)
            with self.assertRaises(CaseError) as ctx:
                load_cases(root)
        self.assertIn("requires metadata.heron.target", str(ctx.exception))

    def test_target_rejected_for_repository_scaffold(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            case_dir = root / "demo-case"
            (case_dir / "fixtures" / "repo").mkdir(parents=True)
            sample = _case_sample()
            sample["metadata"]["heron"]["target"] = {"kind": "agent", "name": "coder"}
            (case_dir / "dataset.jsonl").write_text(json.dumps(sample) + "\n", encoding="utf-8")
            with self.assertRaises(CaseError) as ctx:
                load_cases(root)
        self.assertIn("only valid with scaffold user", str(ctx.exception))

    def test_user_template_and_workspace_fixture_conflict(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "l1-demo" / "fixtures" / "workspace").mkdir(parents=True)
            sample = self._sample(fixture="workspace")
            sample["metadata"]["workspace_template"] = "l1-demo/fixtures/workspace"
            self._write_user_case(root, sample)
            with self.assertRaises(CaseError) as ctx:
                load_cases(root)
        self.assertIn("cannot be combined", str(ctx.exception))

    def test_rejects_invalid_target_name(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._write_user_case(root, self._sample(target={"kind": "team", "name": "../escape"}))
            with self.assertRaises(CaseError) as ctx:
                load_cases(root)
        self.assertIn("may only use", str(ctx.exception))

    def test_new_checks_validate(self) -> None:
        good = [
            {"file_exists": {"glob": "out/*.md", "min_bytes": 1}},
            {"file_contains": {"glob": "out/report.md", "text": "total"}},
            {"tool_arguments": {"name": "Write", "match": {"file": "out/report.md", "mode": "replace"}}},
            {"final_text_matches": r"total\s*=\s*\d+"},
        ]
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            sample = self._sample()
            sample["metadata"]["checks"] = [{"turn_status": "completed"}, *good]
            self._write_user_case(root, sample)
            self.assertEqual(len(load_cases(root)[0]["metadata"]["checks"]), 5)

        bad = [
            ({"file_exists": {"glob": "../x"}}, "must stay inside"),
            ({"file_exists": {"glob": "/etc/passwd"}}, "must stay inside"),
            ({"file_contains": {"glob": "a.txt", "text": ""}}, "non-empty"),
            ({"tool_arguments": {"name": "Write", "match": {}}}, "non-empty object"),
            ({"final_text_matches": "("}, "valid regex"),
        ]
        for check, message in bad:
            with tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                sample = self._sample()
                sample["metadata"]["checks"] = [check]
                self._write_user_case(root, sample)
                with self.assertRaises(CaseError) as ctx:
                    load_cases(root)
                self.assertIn(message, str(ctx.exception))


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

    def test_script_steps_and_wrapper_failure_are_not_double_counted(self) -> None:
        events = [
            {
                "seq": 1,
                "type": "session.tool_call.started",
                "flow_session_id": "fs_demo",
                "payload": {"tool_call_id": "call_1", "tool_name": "REPL", "arguments": {"code": "..."}, "script_id": "script-1"},
            },
            {
                "seq": 2,
                "type": "session.tool_call.started",
                "flow_session_id": "fs_demo",
                "payload": {
                    "tool_call_id": "script-1",
                    "tool_name": "Bash",
                    "arguments": {"command": "ls .agents/knowledge"},
                    "script_call_id": "script-1",
                    "script_step": 0,
                },
            },
            {
                "seq": 3,
                "type": "session.tool_call.failed",
                "flow_session_id": "fs_demo",
                "payload": {
                    "tool_call_id": "script-1",
                    "tool_name": "Bash",
                    "error": "command exited with code 2",
                    "error_class": "command_failed",
                    "script_call_id": "script-1",
                    "script_step": 0,
                },
            },
            {
                "seq": 4,
                "type": "session.tool_call.failed",
                "flow_session_id": "fs_demo",
                "payload": {
                    "tool_call_id": "call_1",
                    "tool_name": "REPL",
                    "error": "script error: ToolCallError: Bash: command exited with code 2",
                    "error_class": "command_failed",
                },
            },
        ]
        with tempfile.TemporaryDirectory() as tmp:
            obs = observe(_write_session(Path(tmp), events))
        self.assertEqual(len(obs.top_level_calls), 1)
        self.assertEqual(len(obs.script_steps), 1)
        self.assertEqual(obs.failed_tool_calls, 1, "one failing Bash step must not become two failures")
        self.assertEqual(obs.tool_failure_classes, {"command_failed": 1})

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

    def _bash_obs(self, commands):
        events = []
        seq = 1
        for index, command in enumerate(commands):
            events.append(
                {
                    "seq": seq,
                    "type": "session.tool_call.started",
                    "flow_session_id": "fs_demo",
                    "payload": {
                        "tool_call_id": f"c{index}",
                        "tool_name": "Bash",
                        "arguments": {"command": command},
                    },
                }
            )
            seq += 1
            events.append(
                {
                    "seq": seq,
                    "type": "session.tool_call.completed",
                    "flow_session_id": "fs_demo",
                    "payload": {"tool_call_id": f"c{index}", "tool_name": "Bash", "exit_code": 0},
                }
            )
            seq += 1
        with tempfile.TemporaryDirectory() as tmp:
            return observe(_write_session(Path(tmp), events))

    def test_tool_call_streak_only_counts_identical_repeats(self) -> None:
        different = self._bash_obs(["grep -rn A .", "sed -i s/A/B/g x.go", "go test ./..."])
        repeated = self._bash_obs(["go build ./...", "go build ./...", "go build ./..."])
        ok = evaluate([{"tool_call_streak": {"tool": "Bash", "max": 1}}], different, ".")[0]
        bad = evaluate([{"tool_call_streak": {"tool": "Bash", "max": 2}}], repeated, ".")[0]
        self.assertTrue(ok["passed"], ok["detail"])
        self.assertFalse(bad["passed"], bad["detail"])
        self.assertIn("identical arguments", bad["detail"])

    def test_tool_called_bounds(self) -> None:
        obs = self._bash_obs(["alpha", "beta"])
        ok = evaluate([{"tool_called": {"name": "Bash", "times": {"min": 2, "max": 2}}}], obs, ".")[0]
        under = evaluate([{"tool_called": {"name": "Bash", "times": {"min": 3}}}], obs, ".")[0]
        over = evaluate([{"tool_called": {"name": "Bash", "times": {"max": 1}}}], obs, ".")[0]
        self.assertTrue(ok["passed"], ok["detail"])
        self.assertFalse(under["passed"])
        self.assertFalse(over["passed"])

    def test_final_text_contains_checks_reply(self) -> None:
        events = [
            {
                "seq": 1,
                "type": "session.turn.ended",
                "flow_session_id": "fs_demo",
                "payload": {
                    "stop_reason": "end_turn",
                    "reply": "Hits in pkg/storage/writer.go and pkg/storage/format.go",
                    "session": {"status": "idle"},
                },
            }
        ]
        with tempfile.TemporaryDirectory() as tmp:
            obs = observe(_write_session(Path(tmp), events))
        ok = evaluate(
            [{"final_text_contains": ["pkg/storage/writer.go", "pkg/storage/format.go"]}], obs, "."
        )[0]
        missing = evaluate([{"final_text_contains": ["pkg/storage/writer.go", "pkg/missing.go"]}], obs, ".")[0]
        self.assertTrue(ok["passed"], ok["detail"])
        self.assertFalse(missing["passed"])
        self.assertIn("pkg/missing.go", missing["detail"])

    def test_team_activated_counts_team_turns(self) -> None:
        events = [
            {
                "seq": 1,
                "type": "session.team_turn.started",
                "flow_session_id": "fs_demo",
                "team_id": "analyze",
                "payload": {},
            },
            {
                "seq": 2,
                "type": "session.team_turn.started",
                "flow_session_id": "fs_demo",
                "team_id": "front",
                "payload": {},
            },
        ]
        with tempfile.TemporaryDirectory() as tmp:
            obs = observe(_write_session(Path(tmp), events))
        ok = evaluate([{"team_activated": {"team": "analyze", "times": {"min": 1}}}], obs, ".")[0]
        none = evaluate([{"team_activated": {"team": "coding", "times": {"min": 1}}}], obs, ".")[0]
        self.assertTrue(ok["passed"], ok["detail"])
        self.assertFalse(none["passed"])

    def test_no_failed_tool_calls_can_ignore_error_classes(self) -> None:
        events = [
            {
                "seq": 1,
                "type": "session.tool_call.started",
                "flow_session_id": "fs_demo",
                "payload": {"tool_call_id": "c1", "tool_name": "Bash", "arguments": {"command": "grep x ."}},
            },
            {
                "seq": 2,
                "type": "session.tool_call.failed",
                "flow_session_id": "fs_demo",
                "payload": {
                    "tool_call_id": "c1",
                    "tool_name": "Bash",
                    "error": "command exited with code 1",
                    "error_class": "command_failed",
                },
            },
            {
                "seq": 3,
                "type": "session.tool_call.started",
                "flow_session_id": "fs_demo",
                "payload": {"tool_call_id": "c2", "tool_name": "Read", "arguments": {"file": ".agents/data/x"}},
            },
            {
                "seq": 4,
                "type": "session.tool_call.failed",
                "flow_session_id": "fs_demo",
                "payload": {
                    "tool_call_id": "c2",
                    "tool_name": "Read",
                    "error": "path is outside what this tool can read",
                    "error_class": "permission_policy",
                },
            },
        ]
        with tempfile.TemporaryDirectory() as tmp:
            obs = observe(_write_session(Path(tmp), events))
        strict = evaluate([{"no_failed_tool_calls": True}], obs, ".")[0]
        filtered = evaluate(
            [{"no_failed_tool_calls": {"max": 0, "ignore_classes": ["command_failed", "not_found"]}}],
            obs,
            ".",
        )[0]
        self.assertFalse(strict["passed"])
        self.assertFalse(filtered["passed"], "permission_policy must still fail")
        self.assertEqual(filtered["detail"], "failed tool calls: 1 (max 0) ({'permission_policy': 1}); ignored 1 (command_failed, not_found)")

    def test_record_consumed_turn_origin_and_team_overlap(self) -> None:
        events = [
            {"seq": 1, "type": "session.turn.started", "flow_session_id": "fs_demo",
             "payload": {"turn": {"origin": "user"}}},
            {"seq": 2, "type": "session.record.published", "flow_session_id": "fs_demo",
             "payload": {"record": {"name": "DiagnosisReport"}}},
            {"seq": 3, "type": "session.record.consumed", "flow_session_id": "fs_demo",
             "payload": {"record": {"name": "DiagnosisReport"}}},
            {"seq": 4, "type": "session.team_turn.started", "flow_session_id": "fs_demo",
             "team_id": "analyze", "team_turn_id": "tt_1", "payload": {}},
            {"seq": 5, "type": "session.team_turn.started", "flow_session_id": "fs_demo",
             "team_id": "analyze", "team_turn_id": "tt_2", "payload": {}},
            {"seq": 6, "type": "session.team_turn.ended", "flow_session_id": "fs_demo",
             "team_id": "analyze", "team_turn_id": "tt_1", "payload": {}},
            {"seq": 7, "type": "session.team_turn.ended", "flow_session_id": "fs_demo",
             "team_id": "analyze", "team_turn_id": "tt_2", "payload": {}},
        ]
        with tempfile.TemporaryDirectory() as tmp:
            obs = observe(_write_session(Path(tmp), events))
        checks = evaluate([
            {"record_consumed": {"name": "DiagnosisReport"}},
            {"turn_origin": {"origin": "user"}},
            {"no_parallel_team_turn": False},
        ], obs, ".")
        self.assertTrue(all(item["passed"] for item in checks), checks)
        self.assertEqual(len(obs.team_turn_overlaps), 1)

    def test_transcript_isolated_detects_cross_marker(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp, ".agents", "data", "agent-transcripts")
            root.mkdir(parents=True)
            (root / "fs:team:a.json").write_text(json.dumps({"call_id": "a", "messages": [{"content": "FACT_A"}]}), encoding="utf-8")
            (root / "fs:team:b.json").write_text(json.dumps({"call_id": "b", "messages": [{"content": "FACT_B"}]}), encoding="utf-8")
            ok = evaluate(
                [{"transcript_isolated": {"calls": ["a", "b"], "markers": ["FACT_A", "FACT_B"]}}],
                self._obs(), tmp,
            )[0]
            self.assertTrue(ok["passed"], ok["detail"])
            (root / "fs:team:b.json").write_text(json.dumps({"call_id": "b", "messages": [{"content": "FACT_A FACT_B"}]}), encoding="utf-8")
            leaked = evaluate(
                [{"transcript_isolated": {"calls": ["a", "b"], "markers": ["FACT_A", "FACT_B"]}}],
                self._obs(), tmp,
            )[0]
            self.assertFalse(leaked["passed"])

    def test_mailbox_roundtrip_accepts_dispatch_then_wakeup(self) -> None:
        events = [
            {"seq": 1, "type": "session.turn.started", "flow_session_id": "fs_demo",
             "payload": {"turn": {"origin": "user"}}},
            {"seq": 2, "type": "session.team_turn.started", "flow_session_id": "fs_demo",
             "team_id": "analyze", "team_turn_id": "tt_a", "payload": {}},
            {"seq": 3, "type": "session.team_turn.ended", "flow_session_id": "fs_demo",
             "team_id": "analyze", "team_turn_id": "tt_a", "payload": {}},
            {"seq": 4, "type": "session.turn.started", "flow_session_id": "fs_demo",
             "payload": {"turn": {"origin": "tool"}}},
            {"seq": 5, "type": "session.team_turn.started", "flow_session_id": "fs_demo",
             "team_id": "front", "team_turn_id": "tt_b", "payload": {}},
        ]
        with tempfile.TemporaryDirectory() as tmp:
            obs = observe(_write_session(Path(tmp), events))
        result = evaluate([{"mailbox_roundtrip": {"team": "analyze"}}], obs, ".")[0]
        self.assertTrue(result["passed"], result["detail"])

    def test_survives_compaction_requires_text_in_summary(self) -> None:
        events = [
            {
                "seq": 1,
                "type": "session.context.compacted",
                "flow_session_id": "fs_demo",
                "payload": {
                    "summary": "All user messages:\n- Constraint: do not change any exported function signature.",
                    "dropped_count": 4,
                },
            }
        ]
        with tempfile.TemporaryDirectory() as tmp:
            obs = observe(_write_session(Path(tmp), events))
        passed = evaluate(
            [{"survives_compaction": {"text": "do not change any exported function signature"}}],
            obs,
            ".",
        )[0]
        missing = evaluate([{"survives_compaction": {"text": "some other constraint"}}], obs, ".")[0]
        self.assertTrue(passed["passed"], passed["detail"])
        self.assertFalse(missing["passed"])
        self.assertEqual(obs.compactions, 1)
        self.assertTrue(obs.compaction_summaries[0].startswith("All user messages"))

    def test_survives_compaction_accepts_retained_user_input_anchor(self) -> None:
        events = [
            {
                "seq": 1,
                "type": "session.turn.started",
                "flow_session_id": "fs_demo",
                "payload": {
                    "input": "Implement it. Constraint: do not change any exported function signature.",
                    "turn": {"origin": "user"},
                },
            },
            {
                "seq": 2,
                "type": "session.context.compacted",
                "flow_session_id": "fs_demo",
                "payload": {"summary": "paraphrased summary without the sentence", "dropped_count": 3},
            },
        ]
        with tempfile.TemporaryDirectory() as tmp:
            obs = observe(_write_session(Path(tmp), events))
        passed = evaluate(
            [{"survives_compaction": {"text": "do not change any exported function signature"}}],
            obs,
            ".",
        )[0]
        self.assertTrue(passed["passed"], passed["detail"])
        self.assertIn("retained user input", passed["detail"])

    def test_survives_compaction_not_applicable_without_compaction_event(self) -> None:
        result = evaluate(
            [{"survives_compaction": {"text": "do not change any exported function signature"}}],
            self._obs(),
            ".",
        )[0]
        self.assertFalse(result["applicable"])
        self.assertIsNone(result["passed"])
        self.assertIn("no session.context.compacted", result["detail"])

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


class ArtifactCheckTests(unittest.TestCase):
    def _obs_with_calls(self, calls: list[tuple[str, dict]]) -> object:
        events = []
        seq = 1
        for index, (name, args) in enumerate(calls):
            events.append(
                {
                    "seq": seq,
                    "type": "session.tool_call.started",
                    "flow_session_id": "fs_demo",
                    "payload": {"tool_call_id": f"c{index}", "tool_name": name, "arguments": args},
                }
            )
            seq += 1
        events.append(
            {
                "seq": seq,
                "type": "session.turn.ended",
                "flow_session_id": "fs_demo",
                "payload": {
                    "stop_reason": "end_turn",
                    "reply": "done: total=42",
                    "session": {"status": "idle"},
                },
            }
        )
        with tempfile.TemporaryDirectory() as tmp:
            return observe(_write_session(Path(tmp), events))

    def test_file_exists_and_contains(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "out").mkdir()
            (root / "out" / "report.md").write_text("total=42\n", encoding="utf-8")
            (root / "empty.txt").write_text("", encoding="utf-8")
            obs = self._obs_with_calls([])
            found = evaluate([{"file_exists": {"glob": "out/*.md", "min_bytes": 1}}], obs, tmp)[0]
            missing = evaluate([{"file_exists": {"glob": "out/*.pdf"}}], obs, tmp)[0]
            too_small = evaluate([{"file_exists": {"glob": "empty.txt", "min_bytes": 1}}], obs, tmp)[0]
            contains = evaluate([{"file_contains": {"glob": "out/*.md", "text": "total=42"}}], obs, tmp)[0]
            not_contains = evaluate([{"file_contains": {"glob": "out/*.md", "text": "total=7"}}], obs, tmp)[0]
            escaped = evaluate([{"file_exists": {"glob": "../*"}}], obs, tmp)[0]
        self.assertTrue(found["passed"], found["detail"])
        self.assertFalse(missing["passed"])
        self.assertFalse(too_small["passed"])
        self.assertTrue(contains["passed"], contains["detail"])
        self.assertFalse(not_contains["passed"])
        self.assertFalse(escaped["passed"])

    def test_tool_arguments_matches_substring_and_value(self) -> None:
        obs = self._obs_with_calls(
            [
                ("Write", {"file": "out/report.md", "mode": "replace", "max_bytes": 10}),
                ("Bash", {"command": "echo hi"}),
            ]
        )
        ok = evaluate([{"tool_arguments": {"name": "Write", "match": {"file": "report.md", "mode": "replace"}}}], obs, ".")[0]
        number = evaluate([{"tool_arguments": {"name": "Write", "match": {"max_bytes": 10}}}], obs, ".")[0]
        wrong = evaluate([{"tool_arguments": {"name": "Write", "match": {"file": "missing.md"}}}], obs, ".")[0]
        absent = evaluate([{"tool_arguments": {"name": "Edit", "match": {"file": "x"}}}], obs, ".")[0]
        self.assertTrue(ok["passed"], ok["detail"])
        self.assertTrue(number["passed"], number["detail"])
        self.assertFalse(wrong["passed"])
        self.assertFalse(absent["passed"])

    def test_final_text_matches(self) -> None:
        obs = self._obs_with_calls([])
        ok = evaluate([{"final_text_matches": r"total=\d+"}], obs, ".")[0]
        miss = evaluate([{"final_text_matches": r"^sum="}], obs, ".")[0]
        self.assertTrue(ok["passed"], ok["detail"])
        self.assertFalse(miss["passed"])


class UserWorkspaceTests(unittest.TestCase):
    def _source_workspace(self, root: Path) -> Path:
        source = root / "user-ws"
        agents = source / ".agents"
        (agents / "agents" / "coder").mkdir(parents=True)
        (agents / "agents" / "coder" / "AGENT.md").write_text(
            "---\nname: coder\ntools:\n  builtin:\n    - Bash\n    - Write\n---\n\nFix things.\n",
            encoding="utf-8",
        )
        (agents / "teams").mkdir()
        (agents / "teams" / "report.yml").write_text(
            "id: report\ngoal: Make a report.\n\ncalls:\n  work:\n    type: agent\n    agent: coder\n    inputs:\n      user_message: true\n    output:\n      record: TaskResult\n\noutput:\n  from: work\n  record: TaskResult\n",
            encoding="utf-8",
        )
        (agents / "flows").mkdir()
        (agents / "flows" / "default.yml").write_text(
            "id: default\nentry: report\nteams:\n  report:\n    team: report\n    inputs:\n      user_message: true\n",
            encoding="utf-8",
        )
        (agents / "models.json").write_text(json.dumps({"model": "m1", "models": []}), encoding="utf-8")
        (agents / "settings.json").write_text(
            json.dumps({"logging": {"level": "info"}, "tools": {"repl": {"enabled": True}}}),
            encoding="utf-8",
        )
        (agents / "data" / "sessions" / "old").mkdir(parents=True)
        (agents / "data" / "sessions" / "old" / "flow.jsonl").write_text("{}\n", encoding="utf-8")
        (agents / "evals" / "cases").mkdir(parents=True)
        (source / "src").mkdir()
        (source / "src" / "main.go").write_text("package main\n", encoding="utf-8")
        return source

    def _prepare(self, root: Path, workspace: Path, heron_cfg: dict, arm: str = "keep"):
        source = self._source_workspace(root)
        return prepare_user_workspace(workspace, source, heron_cfg, arm)

    def test_agent_target_writes_wrapper_flow_and_team(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            workspace = root / "run" / "workspace"
            workspace.mkdir(parents=True)
            reasons, flow = self._prepare(root, workspace, {"target": {"kind": "agent", "name": "coder"}})
            self.assertEqual(reasons, [])
            self.assertEqual(flow, ".agents/flows/__eval__.yml")
            self.assertTrue((workspace / flow).is_file())
            self.assertTrue((workspace / ".agents" / "teams" / "__eval_agent_team__.yml").is_file())
            flow_text = (workspace / flow).read_text(encoding="utf-8")
            self.assertIn("team: __eval_agent_team__", flow_text)
            self.assertIn("user_message: true", flow_text)
            # user's own definitions are copied, runtime data is not
            self.assertTrue((workspace / ".agents" / "agents" / "coder" / "AGENT.md").is_file())
            self.assertFalse((workspace / ".agents" / "data").exists())
            self.assertFalse((workspace / ".agents" / "evals").exists())
            # keep arm leaves tools and settings untouched
            self.assertEqual(
                (workspace / ".agents" / "models.json").read_text(encoding="utf-8"),
                json.dumps({"model": "m1", "models": []}),
            )
            settings = json.loads((workspace / ".agents" / "settings.json").read_text(encoding="utf-8"))
            self.assertEqual(settings["logging"]["level"], "info")
            self.assertEqual(settings["tools"]["repl"]["enabled"], True)

    def test_team_target_uses_team_definition_id(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            workspace = root / "run" / "workspace"
            workspace.mkdir(parents=True)
            reasons, flow = self._prepare(root, workspace, {"target": {"kind": "team", "name": "report"}})
            self.assertEqual(reasons, [])
            flow_text = (workspace / flow).read_text(encoding="utf-8")
            self.assertIn("entry: report", flow_text)
            self.assertIn("team: report", flow_text)

    def test_flow_target_points_at_user_flow(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            workspace = root / "run" / "workspace"
            workspace.mkdir(parents=True)
            reasons, flow = self._prepare(root, workspace, {"target": {"kind": "flow", "name": "default"}})
            self.assertEqual(reasons, [])
            self.assertEqual(flow, ".agents/flows/default.yml")

    def test_missing_target_reports_reason(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            workspace = root / "run" / "workspace"
            workspace.mkdir(parents=True)
            reasons, _ = self._prepare(root, workspace, {"target": {"kind": "agent", "name": "missing"}})
        self.assertTrue(any("target agent not found" in reason for reason in reasons), reasons)

    def test_arm_override_merges_settings_and_tools(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            workspace = root / "run" / "workspace"
            workspace.mkdir(parents=True)
            self._prepare(root, workspace, {"target": {"kind": "agent", "name": "coder"}}, arm="repl-on")
            agent_md = (workspace / ".agents" / "agents" / "coder" / "AGENT.md").read_text(encoding="utf-8")
            settings = json.loads((workspace / ".agents" / "settings.json").read_text(encoding="utf-8"))
        self.assertIn("REPL", agent_md)
        self.assertEqual(settings["tools"]["repl"]["enabled"], True)
        self.assertEqual(settings["logging"]["level"], "info")


class ResultsTests(unittest.TestCase):
    def test_collect_results_groups_levels_and_details(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            run = root / "l1-demo" / "keep" / "run-1"
            run.mkdir(parents=True)
            (run / "result.json").write_text(
                json.dumps(
                    {
                        "sample_id": "l1-demo",
                        "arm": "keep",
                        "level": "l1",
                        "passed": True,
                        "quality": 1.0,
                        "execution_valid": True,
                        "invalid_reasons": [],
                        "checks": [{"check": "turn_status", "passed": True, "applicable": True, "detail": "ok"}],
                        "tokens": {"total_tokens": 10, "prompt_tokens": 8},
                        "model_rounds": 1,
                        "stop_reason": "end_turn",
                        "target": {"kind": "agent", "name": "coder"},
                    }
                ),
                encoding="utf-8",
            )
            (run / "observation.json").write_text(
                json.dumps(
                    {
                        "reply": "all done",
                        "tools": [{"name": "Write"}, {"name": "Bash"}],
                        "records": [],
                        "team_turns": [],
                    }
                ),
                encoding="utf-8",
            )
            summary = collect_results(str(root), detail=True)
        self.assertEqual(summary["total"], 1)
        self.assertEqual(summary["arms"]["keep"]["passed"], 1)
        self.assertEqual(summary["levels"]["l1"]["passed"], 1)
        detail = summary["details"][0]
        self.assertEqual(detail["level"], "l1")
        self.assertEqual(detail["tools"], {"Write": 1, "Bash": 1})
        self.assertEqual(detail["reply"], "all done")


class ConfigTests(unittest.TestCase):
    def test_explicit_config_flat_fields(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "config.local.json"
            path.write_text(
                json.dumps(
                    {
                        "model": "m1",
                        "base_url": "https://example.com/v1",
                        "api_key": "k1",
                        "protocol": "openai_responses",
                    }
                ),
                encoding="utf-8",
            )
            cfg, source = load_config(str(path))
        self.assertEqual(source, str(path))
        model, endpoint = resolve_model(cfg, None, {})
        self.assertEqual(model, "m1")
        self.assertEqual(endpoint["base_url"], "https://example.com/v1")
        self.assertEqual(endpoint["protocol"], "openai_responses")

    def test_registry_config_selects_entry_and_env_overrides(self) -> None:
        cfg = {
            "model": "m1",
            "models": [
                {"name": "m1", "protocol": "openai_chat", "base_url": "https://example.com/v1", "api_key": "k1"},
                {"name": "m2", "protocol": "anthropic_messages", "base_url": "https://api.anthropic.com", "api_key": "k2"},
            ],
        }
        model, endpoint = resolve_model(cfg, None, {})
        self.assertEqual(model, "m1")
        model, endpoint = resolve_model(cfg, "m2", {})
        self.assertEqual(model, "m2")
        self.assertEqual(endpoint["protocol"], "anthropic_messages")
        self.assertEqual(endpoint["entry"]["name"], "m2")
        _, endpoint = resolve_model(cfg, "m2", {"HERON_EVAL_BASE_URL": "http://127.0.0.1:9/v1"})
        self.assertEqual(endpoint["base_url"], "http://127.0.0.1:9/v1")
        self.assertEqual(endpoint["api_key"], "k2")

    def test_env_expansion_and_missing_var(self) -> None:
        cfg = {"model": "m1", "base_url": "https://example.com/v1", "api_key": "${MY_KEY}"}
        _, endpoint = resolve_model(cfg, None, {"MY_KEY": "secret"})
        self.assertEqual(endpoint["api_key"], "secret")
        with self.assertRaises(ValueError):
            resolve_model(cfg, None, {})

    def test_requires_model_and_endpoint(self) -> None:
        with self.assertRaises(ValueError) as ctx:
            resolve_model({"model": "m1"}, None, {})
        self.assertIn("missing model endpoint", str(ctx.exception))
        with self.assertRaises(ValueError) as ctx:
            resolve_model({}, None, {})
        self.assertIn("model is required", str(ctx.exception))

    def test_missing_explicit_config_file(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            with self.assertRaises(ValueError) as ctx:
                load_config(str(Path(tmp) / "absent.json"))
        self.assertIn("config file not found", str(ctx.exception))

    def test_cwd_models_json_fallback(self) -> None:
        import heron_cli

        old_cwd = os.getcwd()
        with tempfile.TemporaryDirectory() as tmp:
            models = Path(tmp, ".agents", "models.json")
            models.parent.mkdir(parents=True)
            models.write_text(
                json.dumps({"model": "m1", "models": [{"name": "m1", "base_url": "https://example.com/v1", "api_key": "k1"}]}),
                encoding="utf-8",
            )
            os.chdir(tmp)
            try:
                # The repository checkout may carry its own eval/config.local.json;
                # point repo_root elsewhere so this covers the cwd fallback.
                with unittest.mock.patch.object(heron_cli, "repo_root", return_value=Path(tmp) / "no-repo"):
                    cfg, source = load_config(None)
            finally:
                os.chdir(old_cwd)
        self.assertTrue(source.endswith(".agents/models.json"))
        self.assertEqual(cfg["model"], "m1")

    def test_run_defaults_cli_over_config(self) -> None:
        cfg = {"arm": "repl-off", "epochs": 3, "timeout": 30, "output": "custom"}
        defaults = resolve_run_defaults(cfg, None, None, None, None)
        self.assertEqual(defaults, {"arm": "repl-off", "epochs": 3, "timeout": 30.0, "output": "custom"})
        defaults = resolve_run_defaults(cfg, "repl-on", 1, 5.0, "cli-out")
        self.assertEqual(defaults, {"arm": "repl-on", "epochs": 1, "timeout": 5.0, "output": "cli-out"})


if __name__ == "__main__":
    unittest.main()
