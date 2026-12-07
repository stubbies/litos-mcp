"""Unit tests for peak vs cumulative token labeling."""

from __future__ import annotations

import json
import tempfile
import unittest
from pathlib import Path

from telemetry import TokenUsage, _apply_session_token_totals, parse_cursor_trace


class TokenLabelTests(unittest.TestCase):
    def test_session_totals_split_peak_and_cumulative(self) -> None:
        tokens = TokenUsage(input=100, cache_read=40, cache_write=10)
        _apply_session_token_totals(tokens)
        self.assertEqual(tokens.cumulative_tokens, 140)  # input + cache_read
        self.assertEqual(tokens.peak_turn_context, 150)  # input + cache_write + cache_read
        self.assertEqual(tokens.peak_context, 150)  # back-compat alias

    def test_parse_cursor_result_usage_labels(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            path = Path(td) / "trace.jsonl"
            path.write_text(
                json.dumps(
                    {
                        "type": "result",
                        "usage": {
                            "inputTokens": 54435,
                            "outputTokens": 1507,
                            "cacheReadTokens": 33024,
                            "cacheWriteTokens": 0,
                        },
                        "result": "ok",
                    }
                )
                + "\n",
                encoding="utf-8",
            )
            metrics = parse_cursor_trace(path)
            self.assertEqual(metrics.tokens.cumulative_tokens, 54435 + 33024)
            self.assertEqual(metrics.tokens.peak_turn_context, 54435 + 33024)
            self.assertEqual(metrics.tokens.peak_context, metrics.tokens.peak_turn_context)
            # Ensure fields are not accidentally identical when cache_write present.
            tokens = TokenUsage(input=10, cache_read=5, cache_write=3)
            _apply_session_token_totals(tokens)
            self.assertNotEqual(tokens.cumulative_tokens, tokens.peak_turn_context)


if __name__ == "__main__":
    unittest.main()
