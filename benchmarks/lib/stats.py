"""Median aggregation across --runs."""

from __future__ import annotations

import statistics
from collections import defaultdict
from typing import Any, Iterable, Optional


def median_int(values: Iterable[int]) -> Optional[int]:
    vals = list(values)
    if not vals:
        return None
    return int(statistics.median(vals))


def aggregate_trials(trials: list[dict[str, Any]]) -> list[dict[str, Any]]:
    """Group by (task_id, agent, mode) and compute pass_rate + medians."""
    groups: dict[tuple[str, str, str], list[dict[str, Any]]] = defaultdict(list)
    for t in trials:
        key = (t["task_id"], t["agent"], t["mode"])
        groups[key].append(t)

    aggregates: list[dict[str, Any]] = []
    for (task_id, agent, mode), rows in sorted(groups.items()):
        n = len(rows)
        passed = sum(1 for r in rows if r.get("passed"))
        tool_calls = [int(r.get("tool_calls") or 0) for r in rows]
        peak = [int((r.get("tokens") or {}).get("peak_context") or 0) for r in rows]
        wall = [int(r.get("wall_ms") or 0) for r in rows]
        aggregates.append(
            {
                "task_id": task_id,
                "agent": agent,
                "mode": mode,
                "pass_rate": (passed / n) if n else 0.0,
                "median_tool_calls": median_int(tool_calls),
                "median_peak_context": median_int(peak),
                "median_wall_ms": median_int(wall),
                "pct_peak_context_saved_vs_stock": None,
                "wall_speedup_vs_stock": None,
            }
        )

    # Fill relative metrics when both stock and litos exist.
    by_key = {(a["task_id"], a["agent"], a["mode"]): a for a in aggregates}
    for agg in aggregates:
        if agg["mode"] != "litos":
            continue
        stock = by_key.get((agg["task_id"], agg["agent"], "stock"))
        if not stock:
            continue
        sp = stock.get("median_peak_context")
        lp = agg.get("median_peak_context")
        if sp and lp is not None and sp > 0:
            agg["pct_peak_context_saved_vs_stock"] = round(100.0 * (sp - lp) / sp, 1)
        sw = stock.get("median_wall_ms")
        lw = agg.get("median_wall_ms")
        if sw and lw and lw > 0:
            agg["wall_speedup_vs_stock"] = round(sw / lw, 2)
    return aggregates
