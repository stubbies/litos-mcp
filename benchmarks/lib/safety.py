"""ConfigGuard: snapshot/restore Antigravity (~/.gemini) MCP config safely."""

from __future__ import annotations

import atexit
import os
import signal
import threading
from pathlib import Path
from typing import Callable, Optional


def default_gemini_mcp_config_path() -> Path:
    return Path.home() / ".gemini" / "config" / "mcp_config.json"


class ConfigGuard:
    """Byte-snapshot a config file and restore it on every exit path.

    Used so Antigravity baseline/treatment mutations to
    ``~/.gemini/config/mcp_config.json`` never leak past the suite.
    """

    def __init__(self, path: Optional[Path] = None) -> None:
        self.path = Path(path) if path is not None else default_gemini_mcp_config_path()
        self._snapshot: Optional[bytes] = None
        self._existed: bool = False
        self._active: bool = False
        self._lock = threading.Lock()
        self._prev_handlers: dict[int, object] = {}
        self._atexit_registered = False

    @property
    def active(self) -> bool:
        return self._active

    def snapshot(self) -> None:
        """Capture the current file bytes (or mark as missing)."""
        with self._lock:
            if self.path.is_file():
                self._existed = True
                self._snapshot = self.path.read_bytes()
            else:
                self._existed = False
                self._snapshot = None
            self._active = True
            self._install_signal_handlers()
            if not self._atexit_registered:
                atexit.register(self.restore)
                self._atexit_registered = True

    def restore(self) -> None:
        """Restore the snapshotted bytes (or remove the file if it was absent)."""
        with self._lock:
            if not self._active:
                return
            try:
                if self._existed:
                    self.path.parent.mkdir(parents=True, exist_ok=True)
                    assert self._snapshot is not None
                    tmp = self.path.with_suffix(self.path.suffix + ".litos-bench.tmp")
                    tmp.write_bytes(self._snapshot)
                    os.replace(tmp, self.path)
                else:
                    if self.path.is_file():
                        self.path.unlink()
            finally:
                self._active = False
                self._restore_signal_handlers()

    def __enter__(self) -> "ConfigGuard":
        self.snapshot()
        return self

    def __exit__(self, exc_type, exc, tb) -> None:
        self.restore()

    def _install_signal_handlers(self) -> None:
        for sig in (signal.SIGINT, signal.SIGTERM):
            try:
                prev = signal.getsignal(sig)
                self._prev_handlers[sig] = prev

                def _handler(
                    signum: int,
                    frame,
                    *,
                    _prev=prev,
                    _sig=sig,
                ) -> None:
                    try:
                        self.restore()
                    finally:
                        if callable(_prev):
                            _prev(signum, frame)
                        elif _prev == signal.SIG_DFL:
                            signal.signal(_sig, signal.SIG_DFL)
                            os.kill(os.getpid(), _sig)

                signal.signal(sig, _handler)
            except (ValueError, OSError):
                # Not the main thread, or signal not supported.
                pass

    def _restore_signal_handlers(self) -> None:
        for sig, prev in list(self._prev_handlers.items()):
            try:
                signal.signal(sig, prev)  # type: ignore[arg-type]
            except (ValueError, OSError):
                pass
        self._prev_handlers.clear()


# Harness files that must never affect grading / git assertions.
HARNESS_PATHS = (
    ".cursor",
    ".agents",
    "GEMINI.md",
    "AGENTS.md",
    ".mcp.json",
    ".litos-bench-mcp.json",
    "CLAUDE.md",
)


def quarantine_harness_files(worktree: Path) -> list[Path]:
    """Remove injected harness files from a worktree. Returns removed paths."""
    removed: list[Path] = []
    root = Path(worktree)
    for name in HARNESS_PATHS:
        target = root / name
        if not target.exists():
            continue
        try:
            if target.is_dir():
                _rmtree(target)
            else:
                target.unlink()
            removed.append(target)
        except OSError:
            # Best-effort: never abort grading because a harness path is locked.
            continue
    return removed


def _rmtree(path: Path) -> None:
    for child in sorted(path.rglob("*"), reverse=True):
        try:
            if child.is_file() or child.is_symlink():
                child.unlink(missing_ok=True)
            elif child.is_dir():
                child.rmdir()
        except OSError:
            continue
    try:
        path.rmdir()
    except OSError:
        pass
