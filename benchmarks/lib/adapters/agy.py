"""Google Antigravity (`agy`) headless adapter."""

from __future__ import annotations

import json
import os
import shutil
import subprocess
import time
from pathlib import Path
from typing import Any, Optional

from ..safety import ConfigGuard, quarantine_harness_files
from ..tasks import Task
from ..telemetry import empty_metrics, parse_agy_trace
from .base import Mode, TrialResult

BENCHMARKS_ROOT = Path(__file__).resolve().parent.parent.parent
RULES_DIR = BENCHMARKS_ROOT / "rules"


class AgyAdapter:
    name = "agy"

    def __init__(self, guard: Optional[ConfigGuard] = None) -> None:
        self.guard = guard or ConfigGuard()
        self._mode: Mode = "stock"

    def detect(self) -> bool:
        return shutil.which("agy") is not None

    def prepare(self, mode: Mode, worktree: Path, *, litos_bin: Path) -> None:
        self._mode = mode
        if not self.guard.active:
            self.guard.snapshot()

        # Prefer workspace MCP config; strip global litos for baseline fairness.
        agents_dir = worktree / ".agents"
        if mode == "stock":
            quarantine_harness_files(worktree)
            self._strip_global_litos()
            return

        agents_dir.mkdir(parents=True, exist_ok=True)
        abs_bin = str(Path(litos_bin).resolve())
        mcp = {
            "mcpServers": {
                "litos-mcp": {
                    "command": abs_bin,
                    "args": ["serve"],
                    "disabled": False,
                }
            }
        }
        (agents_dir / "mcp_config.json").write_text(
            json.dumps(mcp, indent=2) + "\n", encoding="utf-8"
        )
        for name in ("GEMINI.md", "AGENTS.md"):
            src = RULES_DIR / name
            (worktree / name).write_text(
                src.read_text(encoding="utf-8"), encoding="utf-8"
            )
        self._strip_global_litos()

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
        del task  # agy has no read-only tool allowlist flag in public CLI
        if not self.detect():
            return TrialResult(
                trace_path=trace_path,
                metrics=empty_metrics(error="agy CLI not found"),
            )

        # -p must be last per Antigravity CLI docs.
        argv = [
            "agy",
            "--output-format",
            "stream-json",
            "--dangerously-skip-permissions",
            "--disable-slash-commands",
        ]
        if model:
            argv.extend(["--model", model])
        argv.extend(["-p", prompt])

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
            metrics = parse_agy_trace(trace_path)
            metrics.wall_ms = wall_ms
            if cp.returncode != 0 and not metrics.error:
                metrics.error = f"agy exit {cp.returncode}: {(cp.stderr or '')[-500:]}"
            return TrialResult(trace_path=trace_path, metrics=metrics)
        except subprocess.TimeoutExpired:
            metrics = parse_agy_trace(trace_path)
            metrics.error = f"timeout after {timeout_s}s"
            metrics.wall_ms = int((time.perf_counter() - t0) * 1000)
            return TrialResult(trace_path=trace_path, metrics=metrics)

    def cleanup(self, worktree: Path) -> None:
        quarantine_harness_files(worktree)
        # Suite-level restore happens via ConfigGuard; keep global clean between trials.
        if self.guard.active:
            self.guard.restore()
            self.guard.snapshot()

    def _strip_global_litos(self) -> None:
        path = self.guard.path
        if not path.is_file():
            return
        try:
            data: Any = json.loads(path.read_text(encoding="utf-8"))
        except json.JSONDecodeError:
            return
        servers = data.get("mcpServers")
        if not isinstance(servers, dict):
            return
        changed = False
        for key in list(servers.keys()):
            if "litos" in key.lower():
                del servers[key]
                changed = True
        if changed:
            path.write_text(json.dumps(data, indent=2) + "\n", encoding="utf-8")
