"""AgentAdapter protocol shared by Claude / Cursor / Antigravity harnesses."""

from __future__ import annotations

from dataclasses import dataclass
from pathlib import Path
from typing import Literal, Optional, Protocol, runtime_checkable

from ..tasks import Task
from ..telemetry import TrialMetrics

Mode = Literal["stock", "litos"]


@dataclass
class TrialResult:
    trace_path: Path
    metrics: TrialMetrics


@runtime_checkable
class AgentAdapter(Protocol):
    name: str

    def detect(self) -> bool:
        """Return True if the CLI is available on PATH."""

    def prepare(self, mode: Mode, worktree: Path, *, litos_bin: Path) -> None:
        """Inject or strip MCP / rules for stock vs treatment."""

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
        """Execute headless agent; write NDJSON to ``trace_path``."""

    def cleanup(self, worktree: Path) -> None:
        """Remove injected harness files from the worktree."""
