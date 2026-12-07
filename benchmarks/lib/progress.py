"""Terminal progress spinner for long-running benchmark trials."""

from __future__ import annotations

import json
import sys
import threading
import time
from pathlib import Path
from typing import Optional, TextIO


_SPINNER = "⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏"


class TrialProgress:
    """Animate a single-line progress indicator while a trial runs.

    When stdout is not a TTY (piped/CI), prints a one-shot start line instead.
    """

    def __init__(
        self,
        *,
        label: str,
        index: int,
        total: int,
        trace_path: Optional[Path] = None,
        stream: TextIO = sys.stderr,
        interval_s: float = 0.12,
    ) -> None:
        self.label = label
        self.index = index
        self.total = total
        self.trace_path = trace_path
        self.stream = stream
        self.interval_s = interval_s
        self._stop = threading.Event()
        self._thread: Optional[threading.Thread] = None
        self._tty = bool(getattr(stream, "isatty", lambda: False)())
        self._last_width = 0
        self._t0 = 0.0

    def __enter__(self) -> "TrialProgress":
        self._t0 = time.perf_counter()
        prefix = f"[{self.index}/{self.total}] {self.label}"
        if not self._tty:
            print(f"{prefix} …", file=self.stream, flush=True)
            return self
        self._thread = threading.Thread(target=self._spin, name="trial-progress", daemon=True)
        self._thread.start()
        return self

    def __exit__(self, exc_type, exc, tb) -> None:  # noqa: ANN001
        self._stop.set()
        if self._thread is not None:
            self._thread.join(timeout=2.0)
            self._thread = None
        if self._tty:
            self._clear_line()
        return None

    def _spin(self) -> None:
        i = 0
        while not self._stop.wait(self.interval_s):
            elapsed = int(time.perf_counter() - self._t0)
            tools, last = _trace_tool_hint(self.trace_path)
            spin = _SPINNER[i % len(_SPINNER)]
            i += 1
            parts = [
                f"[{self.index}/{self.total}]",
                self.label,
                spin,
                f"{elapsed}s",
            ]
            if tools is not None:
                parts.append(f"tools={tools}")
            if last:
                parts.append(f"last={last}")
            self._write_line(" ".join(parts))

    def _write_line(self, text: str) -> None:
        # Keep within terminal width when known; pad/clear leftover chars.
        width = _terminal_width(self.stream)
        if width and len(text) >= width:
            text = text[: max(1, width - 1)]
        pad = max(0, self._last_width - len(text))
        self.stream.write("\r" + text + (" " * pad))
        self.stream.flush()
        self._last_width = len(text)

    def _clear_line(self) -> None:
        if self._last_width:
            self.stream.write("\r" + (" " * self._last_width) + "\r")
            self.stream.flush()
            self._last_width = 0


def _terminal_width(stream: TextIO) -> int:
    try:
        import shutil

        return int(shutil.get_terminal_size(fallback=(0, 0)).columns or 0)
    except OSError:
        return 0


def _trace_tool_hint(path: Optional[Path]) -> tuple[Optional[int], str]:
    """Best-effort live tool count + last tool name from a growing NDJSON trace."""
    if path is None or not path.is_file():
        return None, ""
    try:
        text = path.read_text(encoding="utf-8", errors="replace")
    except OSError:
        return None, ""
    count = 0
    last = ""
    for line in text.splitlines():
        line = line.strip()
        if not line:
            continue
        try:
            ev = json.loads(line)
        except json.JSONDecodeError:
            continue
        names = _event_tool_names(ev)
        if not names:
            continue
        count += len(names)
        last = names[-1]
    return (count if count else None), last


def _event_tool_names(ev: dict) -> list[str]:
    # Antigravity: count each completed tool step once.
    if ev.get("event") == "step_update":
        step = ev.get("step_update") or {}
        if (
            isinstance(step, dict)
            and step.get("step_type") == "tool"
            and step.get("state") == "DONE"
        ):
            info = step.get("tool_info") or {}
            name = str(
                step.get("tool_name")
                or (info.get("name") if isinstance(info, dict) else "")
                or ""
            )
            if name == "call_mcp_tool" and isinstance(info, dict):
                params = info.get("parameters") or {}
                if isinstance(params, dict) and params.get("ToolName"):
                    return [f"mcp:{params.get('ToolName')}"]
            return [name] if name else []
        return []

    etype = ev.get("type")
    # Claude: one assistant event may contain multiple tool_use blocks.
    if etype == "assistant":
        msg = ev.get("message") or {}
        content = msg.get("content") if isinstance(msg, dict) else None
        names: list[str] = []
        if isinstance(content, list):
            for block in content:
                if isinstance(block, dict) and block.get("type") == "tool_use":
                    n = str(block.get("name") or "")
                    if n:
                        names.append(n)
        return names

    # Cursor: only "started" to avoid double-counting completed.
    if etype == "tool_call" and ev.get("subtype") in {None, "started"}:
        tool_call = ev.get("tool_call")
        if isinstance(tool_call, dict):
            fn = tool_call.get("function")
            if isinstance(fn, dict) and fn.get("name"):
                return [str(fn["name"])]
            for key, val in tool_call.items():
                if isinstance(key, str) and key.endswith("ToolCall"):
                    stem = key[: -len("ToolCall")]
                    if stem.lower() == "mcp" and isinstance(val, dict):
                        args = val.get("args") or val.get("arguments") or {}
                        if isinstance(args, dict):
                            tool = (
                                args.get("toolName")
                                or args.get("tool_name")
                                or args.get("name")
                            )
                            if tool:
                                return [f"mcp:{tool}"]
                    return [stem] if stem else []
    return []

