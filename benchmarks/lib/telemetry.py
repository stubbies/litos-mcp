"""NDJSON / stream-json parsers → unified TrialMetrics."""

from __future__ import annotations

import json
import re
from dataclasses import asdict, dataclass, field
from pathlib import Path
from typing import Any, Optional


GREP_LIKE_TOOLS = frozenset(
    {"Grep", "Glob", "grep", "glob", "Ripgrep", "ripgrep", "rg", "grep_search"}
)

LITOS_TOOL_MARKERS = (
    "litos",
    "map_directory",
    "search_code_skeleton",
    "outline_file",
    "read_symbol",
    "find_callers",
    "check_file",
    "read_file_lines",
    "diff_impact",
    "reindex_index",
)

_CAMEL_TOOL_RE = re.compile(r"([A-Z]?[a-z0-9]+|[A-Z]+(?![a-z]))")


@dataclass
class TokenUsage:
    input: int = 0
    output: int = 0
    cache_write: int = 0
    cache_read: int = 0
    thinking: int = 0
    # peak_turn_context: max single-turn context (input+cache_write+cache_read),
    # or the session total when the CLI only emits final result.usage.
    peak_turn_context: int = 0
    # cumulative_tokens: sum of billed input + cache_read across turns (or session
    # totals when per-turn usage is unavailable).
    cumulative_tokens: int = 0
    # Deprecated alias of peak_turn_context (kept for RESULTS.md / aggregates).
    peak_context: int = 0
    total_cost_usd: Optional[float] = None


@dataclass
class TrialMetrics:
    wall_ms: int = 0
    tool_calls: int = 0
    litos_tool_calls: int = 0
    grep_like_tool_calls: int = 0
    fallback_to_grep: bool = False
    tool_names: list[str] = field(default_factory=list)
    tokens: TokenUsage = field(default_factory=TokenUsage)
    num_turns: int = 0
    error: Optional[str] = None
    answer_text: str = ""


def is_litos_tool(name: str) -> bool:
    lower = (name or "").lower()
    return any(m in lower for m in LITOS_TOOL_MARKERS)


def is_grep_like(name: str) -> bool:
    bare = (name or "").split("__")[-1]
    return bare in GREP_LIKE_TOOLS or name in GREP_LIKE_TOOLS


def parse_ndjson_lines(path: Path) -> list[dict[str, Any]]:
    events: list[dict[str, Any]] = []
    if not path.is_file():
        return events
    for line in path.read_text(encoding="utf-8", errors="replace").splitlines():
        line = line.strip()
        if not line:
            continue
        try:
            obj = json.loads(line)
        except json.JSONDecodeError:
            continue
        if isinstance(obj, dict):
            events.append(obj)
    return events


def empty_metrics(*, error: Optional[str] = None) -> TrialMetrics:
    return TrialMetrics(error=error)


def metrics_to_dict(m: TrialMetrics) -> dict[str, Any]:
    d = asdict(m)
    d.pop("answer_text", None)
    return d


def record_tool(m: TrialMetrics, name: str) -> None:
    if not name:
        return
    m.tool_calls += 1
    m.tool_names.append(name)
    if is_grep_like(name):
        m.grep_like_tool_calls += 1
    if is_litos_tool(name):
        m.litos_tool_calls += 1


def finalize_fallback(m: TrialMetrics) -> None:
    m.fallback_to_grep = m.grep_like_tool_calls > 0 and m.litos_tool_calls > 0


def parse_trace(agent: str, path: Path) -> TrialMetrics:
    if agent == "claude":
        return parse_claude_trace(path)
    if agent == "cursor":
        return parse_cursor_trace(path)
    if agent == "agy":
        return parse_agy_trace(path)
    return empty_metrics(error=f"unknown agent {agent}")


def extract_answer_text(agent: str, path: Path) -> str:
    events = parse_ndjson_lines(path)
    if agent == "claude":
        for ev in reversed(events):
            if ev.get("type") == "result" and isinstance(ev.get("result"), str):
                return ev["result"]
        return _assistant_text_fallback(events)
    if agent == "cursor":
        for ev in reversed(events):
            if ev.get("type") == "result" and isinstance(ev.get("result"), str):
                return ev["result"]
        return _assistant_text_fallback(events)
    if agent == "agy":
        for ev in reversed(events):
            if ev.get("event") == "result":
                result = ev.get("result")
                if isinstance(result, dict) and isinstance(result.get("response"), str):
                    return result["response"]
        return ""
    return ""


def parse_claude_trace(path: Path) -> TrialMetrics:
    """Align with internal/bench/telemetry.go Claude stream-json semantics.

    Claude ``result.usage`` is the session total reported by the CLI (same
    values ``run_ab.py`` prints as ``peak=``). Peak context uses
    ``input + cache_creation + cache_read`` from that total — matching the
    multi-harness methodology and live benchmark output.
    """
    m = TrialMetrics()
    events = parse_ndjson_lines(path)
    seen_assistant: set[str] = set()
    for ev in events:
        etype = ev.get("type")
        if etype == "assistant":
            msg = ev.get("message") or {}
            if not isinstance(msg, dict):
                continue
            msg_id = msg.get("id") or ""
            if msg_id:
                if msg_id in seen_assistant:
                    continue
                seen_assistant.add(msg_id)
            content = msg.get("content") or []
            if isinstance(content, list):
                for block in content:
                    if not isinstance(block, dict):
                        continue
                    if block.get("type") != "tool_use":
                        continue
                    record_tool(m, str(block.get("name") or ""))
        elif etype == "result":
            if isinstance(ev.get("duration_ms"), (int, float)):
                m.wall_ms = int(ev["duration_ms"])
            if isinstance(ev.get("num_turns"), int):
                m.num_turns = ev["num_turns"]
            if isinstance(ev.get("result"), str):
                m.answer_text = ev["result"]
            if ev.get("is_error"):
                m.error = m.error or f"result subtype={ev.get('subtype')}"
            usage = ev.get("usage") or {}
            if isinstance(usage, dict):
                m.tokens.input = int(usage.get("input_tokens") or 0)
                m.tokens.output = int(usage.get("output_tokens") or 0)
                m.tokens.cache_write = int(usage.get("cache_creation_input_tokens") or 0)
                m.tokens.cache_read = int(usage.get("cache_read_input_tokens") or 0)
                _apply_session_token_totals(m.tokens)
            cost = ev.get("total_cost_usd")
            if isinstance(cost, (int, float)):
                m.tokens.total_cost_usd = float(cost)
    finalize_fallback(m)
    return m


def parse_cursor_trace(path: Path) -> TrialMetrics:
    """Cursor agent / cursor-agent stream-json (tool_call + result.usage)."""
    m = TrialMetrics()
    events = parse_ndjson_lines(path)
    seen_calls: set[str] = set()
    for ev in events:
        etype = ev.get("type")
        if etype == "tool_call" and ev.get("subtype") == "started":
            call_id = str(ev.get("call_id") or "")
            if call_id and call_id in seen_calls:
                continue
            if call_id:
                seen_calls.add(call_id)
            name = _cursor_tool_name(ev.get("tool_call"))
            record_tool(m, name)
        elif etype == "result":
            if isinstance(ev.get("duration_ms"), (int, float)):
                m.wall_ms = int(ev["duration_ms"])
            if isinstance(ev.get("result"), str):
                m.answer_text = ev["result"]
            if ev.get("is_error"):
                m.error = m.error or f"result subtype={ev.get('subtype')}"
            usage = ev.get("usage") or {}
            if isinstance(usage, dict):
                m.tokens.input = int(
                    usage.get("inputTokens") or usage.get("input_tokens") or 0
                )
                m.tokens.output = int(
                    usage.get("outputTokens") or usage.get("output_tokens") or 0
                )
                m.tokens.cache_write = int(
                    usage.get("cacheWriteTokens")
                    or usage.get("cache_write_tokens")
                    or 0
                )
                m.tokens.cache_read = int(
                    usage.get("cacheReadTokens") or usage.get("cache_read_tokens") or 0
                )
                m.tokens.thinking = int(
                    usage.get("reasoningTokens")
                    or usage.get("thinking_tokens")
                    or 0
                )
                # Cursor CLI currently emits session totals only on result.usage.
                # Label both fields explicitly so they are never silently conflated
                # with a true per-turn peak if/when turn usage appears later.
                _apply_session_token_totals(m.tokens)
            # Cursor does not report num_turns; approximate from assistant events.
    if m.num_turns == 0:
        m.num_turns = sum(1 for ev in events if ev.get("type") == "assistant")
    finalize_fallback(m)
    return m


def _apply_session_token_totals(tokens: TokenUsage) -> None:
    """Fill cumulative + peak estimates from session-level usage counters."""
    cumulative = int(tokens.input or 0) + int(tokens.cache_read or 0)
    # Best available peak proxy when only session totals exist: full context
    # footprint of the final reported usage (input + cache write + cache read).
    peak = (
        int(tokens.input or 0)
        + int(tokens.cache_write or 0)
        + int(tokens.cache_read or 0)
    )
    tokens.cumulative_tokens = cumulative
    tokens.peak_turn_context = peak
    tokens.peak_context = peak  # back-compat alias for aggregates/README


def parse_agy_trace(path: Path) -> TrialMetrics:
    """Google Antigravity agy stream-json (event=step_update / result)."""
    m = TrialMetrics()
    events = parse_ndjson_lines(path)
    seen_tool_steps: set[int] = set()
    for ev in events:
        if ev.get("event") == "step_update":
            step = ev.get("step_update") or {}
            if not isinstance(step, dict):
                continue
            if step.get("step_type") == "tool" and step.get("state") == "DONE":
                idx = step.get("step_index")
                if isinstance(idx, int):
                    if idx in seen_tool_steps:
                        continue
                    seen_tool_steps.add(idx)
                name = str(
                    step.get("tool_name")
                    or (step.get("tool_info") or {}).get("name")
                    or ""
                )
                record_tool(m, name)
        elif ev.get("event") == "result":
            result = ev.get("result") or {}
            if not isinstance(result, dict):
                continue
            if isinstance(result.get("response"), str):
                m.answer_text = result["response"]
            if isinstance(result.get("duration_seconds"), (int, float)):
                m.wall_ms = int(float(result["duration_seconds"]) * 1000)
            if isinstance(result.get("num_turns"), int):
                m.num_turns = result["num_turns"]
            status = str(result.get("status") or "")
            if status and status.upper() not in {"SUCCESS", "OK", ""}:
                err = result.get("error") or status
                m.error = m.error or str(err)
            usage = result.get("usage") or {}
            if isinstance(usage, dict):
                m.tokens.input = int(usage.get("input_tokens") or 0)
                m.tokens.output = int(usage.get("output_tokens") or 0)
                m.tokens.cache_read = int(usage.get("cache_read_tokens") or 0)
                m.tokens.thinking = int(usage.get("thinking_tokens") or 0)
                _apply_session_token_totals(m.tokens)
    finalize_fallback(m)
    return m


def _cursor_tool_name(tool_call: Any) -> str:
    if not isinstance(tool_call, dict):
        return ""
    fn = tool_call.get("function")
    if isinstance(fn, dict) and fn.get("name"):
        return str(fn["name"])
    for key, val in tool_call.items():
        if not isinstance(key, str):
            continue
        if not key.endswith("ToolCall"):
            continue
        stem = key[: -len("ToolCall")]
        if stem.lower() == "mcp":
            args = {}
            if isinstance(val, dict):
                args = val.get("args") or val.get("arguments") or {}
            if not isinstance(args, dict):
                args = {}
            tool = (
                args.get("toolName")
                or args.get("tool_name")
                or args.get("name")
                or args.get("tool")
            )
            server = (
                args.get("providerName")
                or args.get("serverName")
                or args.get("server")
                or args.get("mcpServer")
                or "mcp"
            )
            if tool:
                return f"mcp__{server}__{tool}"
            return "mcp"
        return _pascalize_tool_stem(stem)
    # Fallback: first stringy name field.
    name = tool_call.get("name")
    return str(name) if name else ""


def _pascalize_tool_stem(stem: str) -> str:
    if not stem:
        return ""
    # read → Read, grepSearch → GrepSearch, shell → Shell
    parts = _CAMEL_TOOL_RE.findall(stem)
    if not parts:
        return stem[:1].upper() + stem[1:]
    return "".join(p[:1].upper() + p[1:] for p in parts)


def _assistant_text_fallback(events: list[dict[str, Any]]) -> str:
    chunks: list[str] = []
    for ev in events:
        if ev.get("type") != "assistant":
            continue
        msg = ev.get("message") or {}
        content = msg.get("content") if isinstance(msg, dict) else None
        if not isinstance(content, list):
            continue
        for block in content:
            if isinstance(block, dict) and block.get("type") == "text":
                text = block.get("text")
                if isinstance(text, str) and text:
                    chunks.append(text)
    return "\n".join(chunks)
