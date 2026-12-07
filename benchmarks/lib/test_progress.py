"""Tests for live trial progress helpers."""

from __future__ import annotations

import json
import tempfile
import unittest
from pathlib import Path

from .progress import TrialProgress, _event_tool_names, _trace_tool_hint


class ProgressParseTests(unittest.TestCase):
    def test_agy_mcp_tool_name(self) -> None:
        ev = {
            "event": "step_update",
            "step_update": {
                "step_type": "tool",
                "state": "DONE",
                "tool_name": "call_mcp_tool",
                "tool_info": {
                    "name": "call_mcp_tool",
                    "parameters": {"ToolName": "search_code_skeleton"},
                },
            },
        }
        self.assertEqual(_event_tool_names(ev), ["mcp:search_code_skeleton"])

    def test_agy_active_ignored(self) -> None:
        ev = {
            "event": "step_update",
            "step_update": {
                "step_type": "tool",
                "state": "ACTIVE",
                "tool_name": "read_file",
            },
        }
        self.assertEqual(_event_tool_names(ev), [])

    def test_trace_hint_counts(self) -> None:
        lines = [
            {
                "event": "step_update",
                "step_update": {
                    "step_type": "tool",
                    "state": "DONE",
                    "tool_name": "run_command",
                },
            },
            {
                "event": "step_update",
                "step_update": {
                    "step_type": "tool",
                    "state": "DONE",
                    "tool_name": "read_file",
                },
            },
        ]
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "t.jsonl"
            path.write_text(
                "".join(json.dumps(x) + "\n" for x in lines), encoding="utf-8"
            )
            count, last = _trace_tool_hint(path)
            self.assertEqual(count, 2)
            self.assertEqual(last, "read_file")

    def test_non_tty_start_line(self) -> None:
        import io

        buf = io.StringIO()
        with TrialProgress(label="demo", index=1, total=2, stream=buf):
            pass
        self.assertIn("[1/2] demo …", buf.getvalue())


if __name__ == "__main__":
    unittest.main()
