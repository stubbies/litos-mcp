"""Claude Code headless adapter."""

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
from ..telemetry import empty_metrics, parse_claude_trace
from .base import Mode, TrialResult

BENCHMARKS_ROOT = Path(__file__).resolve().parent.parent.parent
RULES_DIR = BENCHMARKS_ROOT / "rules"
GENERATED_DIR = BENCHMARKS_ROOT / ".generated"

READ_ONLY_KINDS = frozenset({"caller_audit", "flow_trace"})


class ClaudeAdapter:
    name = "claude"

    def __init__(self) -> None:
        self._mcp_config: Path = GENERATED_DIR / "empty-mcp.json"
        self._append_prompt: Optional[Path] = None
        self._mode: Mode = "stock"

    def detect(self) -> bool:
        return shutil.which("claude") is not None

    def prepare(self, mode: Mode, worktree: Path, *, litos_bin: Path) -> None:
        self._mode = mode
        GENERATED_DIR.mkdir(parents=True, exist_ok=True)
        empty = GENERATED_DIR / "empty-mcp.json"
        if not empty.is_file():
            empty.write_text('{"mcpServers":{}}\n', encoding="utf-8")

        if mode == "stock":
            for name in (".mcp.json", "CLAUDE.md"):
                p = worktree / name
                if p.is_file():
                    p.unlink()
            self._mcp_config = empty
            self._append_prompt = None
            return

        abs_bin = str(Path(litos_bin).resolve())
        mcp = {
            "mcpServers": {
                "litos-mcp": {
                    "type": "stdio",
                    "command": abs_bin,
                    "args": ["serve"],
                }
            }
        }
        mcp_path = worktree / ".mcp.json"
        mcp_path.write_text(json.dumps(mcp, indent=2) + "\n", encoding="utf-8")
        # Also pass absolute path via --mcp-config for --strict-mcp-config.
        generated = GENERATED_DIR / "claude-litos-mcp.json"
        generated.write_text(json.dumps(mcp, indent=2) + "\n", encoding="utf-8")
        claude_md = RULES_DIR / "CLAUDE.md"
        (worktree / "CLAUDE.md").write_text(
            claude_md.read_text(encoding="utf-8"), encoding="utf-8"
        )
        self._mcp_config = generated
        self._append_prompt = claude_md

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
        if not self.detect():
            return TrialResult(
                trace_path=trace_path,
                metrics=empty_metrics(error="claude CLI not found"),
            )

        argv = [
            "claude",
            "-p",
            prompt,
            "--output-format",
            "stream-json",
            "--verbose",
            "--dangerously-skip-permissions",
            "--strict-mcp-config",
            "--mcp-config",
            str(self._mcp_config),
        ]
        if model:
            argv.extend(["--model", model])
        if self._append_prompt and self._append_prompt.is_file():
            argv.extend(
                [
                    "--append-system-prompt",
                    self._append_prompt.read_text(encoding="utf-8"),
                ]
            )
        if task.kind in READ_ONLY_KINDS:
            argv.extend(
                [
                    "--disallowedTools",
                    "Edit,Write,NotebookEdit,MultiEdit",
                ]
            )

        env = os.environ.copy()
        env["CLAUDE_PROJECT_DIR"] = str(worktree)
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
                    env=env,
                )
            wall_ms = int((time.perf_counter() - t0) * 1000)
            metrics = parse_claude_trace(trace_path)
            if not metrics.wall_ms:
                metrics.wall_ms = wall_ms
            else:
                # Prefer measured wall; keep stream duration only if ours is unset.
                metrics.wall_ms = wall_ms
            if cp.returncode != 0 and not metrics.error:
                metrics.error = (
                    f"claude exit {cp.returncode}: {(cp.stderr or '')[-500:]}"
                )
            return TrialResult(trace_path=trace_path, metrics=metrics)
        except subprocess.TimeoutExpired:
            metrics = parse_claude_trace(trace_path)
            metrics.error = f"timeout after {timeout_s}s"
            metrics.wall_ms = int((time.perf_counter() - t0) * 1000)
            return TrialResult(trace_path=trace_path, metrics=metrics)

    def cleanup(self, worktree: Path) -> None:
        quarantine_harness_files(worktree)
