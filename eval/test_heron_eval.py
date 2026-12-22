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
from heron_cli import load_config, resolve_model, resolve_run_defaults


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
            ["l1-compaction-constraint", "l1-convergence-rename"],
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
