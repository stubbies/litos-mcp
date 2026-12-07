"""Cursor CLI (`agent` / `cursor-agent`) headless adapter."""

from __future__ import annotations

import json
import os
import shutil
import subprocess
import time
from pathlib import Path
from typing import Optional

from ..safety import quarantine_harness_files
from ..tasks import Task
from ..telemetry import empty_metrics, parse_cursor_trace
from .base import Mode, TrialResult

BENCHMARKS_ROOT = Path(__file__).resolve().parent.parent.parent
RULES_DIR = BENCHMARKS_ROOT / "rules"

READ_ONLY_KINDS = frozenset({"caller_audit", "flow_trace"})

# Pin an explicit Cursor model so stock/litos A/B never silently use "Auto".
DEFAULT_CURSOR_MODEL = "composer-2.5"


class CursorAdapter:
    name = "cursor"

    def __init__(self) -> None:
        self._bin: Optional[str] = None
        self._help_flags: dict[str, bool] = {}
        self._probed = False

    def detect(self) -> bool:
        for candidate in ("agent", "cursor-agent"):
            path = shutil.which(candidate)
            if path:
                self._bin = path
                self._probe_help()
                return True
        self._bin = None
        return False

    def prepare(self, mode: Mode, worktree: Path, *, litos_bin: Path) -> None:
        cursor_dir = worktree / ".cursor"
        if mode == "stock":
            quarantine_harness_files(worktree)
            return

        rules_dir = cursor_dir / "rules"
        rules_dir.mkdir(parents=True, exist_ok=True)
        src = RULES_DIR / "litos-code-discovery.mdc"
        (rules_dir / "litos-code-discovery.mdc").write_text(
            src.read_text(encoding="utf-8"), encoding="utf-8"
        )
        abs_bin = str(Path(litos_bin).resolve())
        mcp = {
            "mcpServers": {
                "litos-mcp": {
                    "command": abs_bin,
                    "args": ["serve"],
                }
            }
        }
        (cursor_dir / "mcp.json").write_text(
            json.dumps(mcp, indent=2) + "\n", encoding="utf-8"
        )

    def run(
        self,
        prompt: str,
        task: Task,
        *,
        worktree: Path,
        model: str,
        trace_path: Path,
        timeout_s: int = 1800,
    ) -> TrialResult:
        if not self.detect() or not self._bin:
            return TrialResult(
                trace_path=trace_path,
                metrics=empty_metrics(error="cursor agent CLI not found"),
            )

        argv = [
            self._bin,
            "-p",
            prompt,
            "--output-format",
            "stream-json",
        ]
        if self._help_flags.get("force", True):
            argv.append("--force")
        if self._help_flags.get("approve_mcps", True):
            argv.append("--approve-mcps")
        if self._help_flags.get("trust", True):
            argv.append("--trust")
        if self._help_flags.get("workspace", True):
            argv.extend(["--workspace", str(worktree)])
        pinned = (model or "").strip() or DEFAULT_CURSOR_MODEL
        argv.extend(["--model", pinned])
        if task.kind in READ_ONLY_KINDS and self._help_flags.get("mode", True):
            argv.extend(["--mode", "ask"])

        trace_path.parent.mkdir(parents=True, exist_ok=True)
        t0 = time.perf_counter()
        try:
            with trace_path.open("w", encoding="utf-8") as out:
                cp = subprocess.run(
                    argv,
                    cwd=str(worktree),
                    stdout=out,
                    stderr=subprocess.PIPE,
                    text=True,
                    timeout=timeout_s,
                    env=os.environ.copy(),
                )
            wall_ms = int((time.perf_counter() - t0) * 1000)
            metrics = parse_cursor_trace(trace_path)
            metrics.wall_ms = wall_ms
            if cp.returncode != 0 and not metrics.error:
                metrics.error = (
                    f"cursor exit {cp.returncode}: {(cp.stderr or '')[-500:]}"
                )
            return TrialResult(trace_path=trace_path, metrics=metrics)
        except subprocess.TimeoutExpired:
            metrics = parse_cursor_trace(trace_path)
            metrics.error = f"timeout after {timeout_s}s"
            metrics.wall_ms = int((time.perf_counter() - t0) * 1000)
            return TrialResult(trace_path=trace_path, metrics=metrics)

    def cleanup(self, worktree: Path) -> None:
        quarantine_harness_files(worktree)

    def flag_compat(self) -> dict[str, object]:
        if not self._probed:
            self.detect()
        out: dict[str, object] = dict(self._help_flags)
        if self._bin:
            out["bin"] = self._bin
        return out

    def _probe_help(self) -> None:
        if not self._bin or self._probed:
            return
        try:
            cp = subprocess.run(
                [self._bin, "--help"],
                capture_output=True,
                text=True,
                timeout=15,
            )
            help_text = (cp.stdout or "") + (cp.stderr or "")
        except (OSError, subprocess.TimeoutExpired):
            help_text = ""
        self._help_flags = {
            "force": "--force" in help_text,
            "approve_mcps": "--approve-mcps" in help_text,
            "trust": "--trust" in help_text,
            "workspace": "--workspace" in help_text,
            "mode": "--mode" in help_text,
        }
        self._probed = True
