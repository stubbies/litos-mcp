"""Pluggable headless agent adapters (claude / cursor / agy)."""

from .base import AgentAdapter, Mode, TrialResult
from .agy import AgyAdapter
from .claude import ClaudeAdapter
from .cursor import CursorAdapter

ADAPTERS = {
    "claude": ClaudeAdapter,
    "cursor": CursorAdapter,
    "agy": AgyAdapter,
}

__all__ = [
    "AgentAdapter",
    "Mode",
    "TrialResult",
    "ClaudeAdapter",
    "CursorAdapter",
    "AgyAdapter",
    "ADAPTERS",
]
