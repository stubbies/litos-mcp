"""RESULTS.md, FALLBACK.md, and README marker injection."""

from __future__ import annotations

import json
import re
from datetime import datetime, timezone
from pathlib import Path
from typing import Any, Optional

BENCHMARKS_ROOT = Path(__file__).resolve().parent.parent
MARKER_START = "<!-- BENCHMARK_TABLE_START -->"
MARKER_END = "<!-- BENCHMARK_TABLE_END -->"


def write_results_json(payload: dict[str, Any], path: Optional[Path] = None) -> Path:
    out = Path(path) if path else BENCHMARKS_ROOT / "results" / "results.json"
    out.parent.mkdir(parents=True, exist_ok=True)
    out.write_text(json.dumps(payload, indent=2) + "\n", encoding="utf-8")
    return out


def write_results_md(payload: dict[str, Any], path: Optional[Path] = None) -> Path:
    """Write RESULTS.md: methodology stub + versions + aggregate table + README preview."""
    out = Path(path) if path else BENCHMARKS_ROOT / "RESULTS.md"
    repo = payload.get("repo") or {}
    release = repo.get("release_tag") or "TBD"
    release_sha = repo.get("release_sha") or "TBD"
    lines = [
        "# Multi-harness A/B results",
        "",
        "Local overwrite from `python3 benchmarks/run_ab.py`. "
        "Do not invent metrics for the committed template.",
        "",
        f"Generated: `{payload.get('generated_at', 'TBD')}`",
        "",
        "## Methodology",
        "",
        "Headless **stock** vs **+ Litos MCP** on real "
        "[caddyserver/caddy](https://github.com/caddyserver/caddy) commits "
        "(Claude Code · Cursor CLI · Google Antigravity). "
        "Medians over `--runs`; see [benchmarks/README.md](README.md).",
        "",
        "Offline CI: `go test ./internal/eval/...`. "
        "Legacy Claude fixtures: `go test ./internal/bench/...` / `cmd/litos-bench`.",
        "",
        "## Reproduce",
        "",
        "```bash",
        "CGO_ENABLED=1 go build -tags treesitter -o bin/litos-mcp ./cmd/litos-mcp",
        "python3 benchmarks/run_ab.py --agents claude,cursor,agy --runs 3 \\",
        "  --litos-bin ./bin/litos-mcp --update-readme",
        "```",
        "",
        "## Repo / versions",
        "",
        f"- Repo: `{repo.get('url', 'TBD')}` (~{repo.get('approx_loc', 'TBD')} LOC)",
        f"- Release pin (caller/flow): `{release}` (`{release_sha}`)",
        f"- Litos: `{payload.get('litos_version', 'TBD')}` (`{payload.get('litos_bin', '')}`)",
        f"- Models: `{json.dumps(payload.get('models') or {})}`",
        f"- CLI versions: `{json.dumps(payload.get('cli_versions') or {})}`",
        f"- Runs per cell: `{payload.get('runs', 'TBD')}` (medians reported)",
        "",
        "## Aggregates",
        "",
        "| Task | Agent | Mode | Pass rate | Median tools | Median peak ctx | Median wall ms | % saved | Speedup |",
        "|---|---|---|---:|---:|---:|---:|---:|---:|",
    ]
    for agg in payload.get("aggregates") or []:
        lines.append(
            "| {task_id} | {agent} | {mode} | {pass_rate} | {median_tool_calls} | "
            "{median_peak_context} | {median_wall_ms} | {pct} | {spd} |".format(
                task_id=agg.get("task_id"),
                agent=agg.get("agent"),
                mode=agg.get("mode"),
                pass_rate=agg.get("pass_rate"),
                median_tool_calls=agg.get("median_tool_calls"),
                median_peak_context=agg.get("median_peak_context"),
                median_wall_ms=agg.get("median_wall_ms"),
                pct=agg.get("pct_peak_context_saved_vs_stock")
                if agg.get("pct_peak_context_saved_vs_stock") is not None
                else "—",
                spd=agg.get("wall_speedup_vs_stock")
                if agg.get("wall_speedup_vs_stock") is not None
                else "—",
            )
        )
    if not payload.get("aggregates"):
        lines.append("| TBD | TBD | TBD | TBD | TBD | TBD | TBD | TBD | TBD |")
    lines.extend(
        [
            "",
            "## README showcase (cross-agent)",
            "",
            build_readme_table(payload.get("aggregates") or []),
            "",
        ]
    )
    out.write_text("\n".join(lines) + "\n", encoding="utf-8")
    return out


def write_fallback_md(trials: list[dict[str, Any]], path: Optional[Path] = None) -> Path:
    out = Path(path) if path else BENCHMARKS_ROOT / "results" / "FALLBACK.md"
    out.parent.mkdir(parents=True, exist_ok=True)
    flagged = [
        t
        for t in trials
        if t.get("mode") == "litos" and t.get("fallback_to_grep")
    ]
    lines = [
        "# Treatment fallback diagnostics",
        "",
        "Treatment runs that used Grep/Glob/grep/glob (or similar) while Litos was available.",
        "",
    ]
    if not flagged:
        lines.append("_No fallback events recorded._")
    else:
        lines.append("| Task | Agent | Run | Grep-like calls | Trace |")
        lines.append("|---|---|---:|---:|---|")
        for t in flagged:
            lines.append(
                f"| {t.get('task_id')} | {t.get('agent')} | {t.get('run_index')} | "
                f"{t.get('grep_like_tool_calls')} | `{t.get('trace_file')}` |"
            )
    lines.append("")
    out.write_text("\n".join(lines) + "\n", encoding="utf-8")
    return out


def build_readme_table(aggregates: list[dict[str, Any]]) -> str:
    """Build the showcase table rows between README markers."""
    header = [
        "| Agent Harness | Mode | Tool Calls | Peak Context Tokens | Wall Time | Verified Pass Rate |",
        "|---|---|---:|---:|---:|---:|",
    ]
    # Prefer overall medians across tasks per (agent, mode) if present; else TBD.
    order = [
        ("claude", "stock", "Claude Code", "Stock"),
        ("claude", "litos", "Claude Code", "+ Litos MCP"),
        ("cursor", "stock", "Cursor CLI", "Stock"),
        ("cursor", "litos", "Cursor CLI", "+ Litos MCP"),
        ("agy", "stock", "Google Antigravity", "Stock"),
        ("agy", "litos", "Google Antigravity", "+ Litos MCP"),
    ]
    by_am: dict[tuple[str, str], list[dict[str, Any]]] = {}
    for a in aggregates:
        by_am.setdefault((a["agent"], a["mode"]), []).append(a)

    rows = list(header)
    for agent, mode, label, mode_label in order:
        group = by_am.get((agent, mode), [])
        if not group:
            rows.append(
                f"| {label} | {mode_label} | TBD | TBD | TBD | TBD |"
            )
            continue
        tools = _median([g.get("median_tool_calls") for g in group])
        peak = _median([g.get("median_peak_context") for g in group])
        wall = _median([g.get("median_wall_ms") for g in group])
        pass_rate = sum(g.get("pass_rate") or 0 for g in group) / len(group)
        saved = None
        speedup = None
        if mode == "litos":
            stock_group = by_am.get((agent, "stock"), [])
            if stock_group:
                sp = _median([g.get("median_peak_context") for g in stock_group])
                sw = _median([g.get("median_wall_ms") for g in stock_group])
                if sp and peak is not None and sp > 0:
                    saved = round(100.0 * (sp - peak) / sp, 1)
                if sw and wall and wall > 0:
                    speedup = round(sw / wall, 2)
        peak_cell = str(peak) if peak is not None else "TBD"
        if saved is not None:
            peak_cell = f"{peak} (_{saved}% saved_)"
        wall_cell = _fmt_ms(wall) if wall is not None else "TBD"
        if speedup is not None:
            wall_cell = f"{wall_cell} (_{speedup}×_)"
        rows.append(
            f"| {label} | {mode_label} | {tools if tools is not None else 'TBD'} | "
            f"{peak_cell} | {wall_cell} | {pass_rate:.0%} |"
        )
    return "\n".join(rows)


def inject_readme_table(
    readme_path: Path,
    aggregates: list[dict[str, Any]],
) -> None:
    text = readme_path.read_text(encoding="utf-8")
    table = build_readme_table(aggregates)
    block = f"{MARKER_START}\n{table}\n{MARKER_END}"
    pattern = re.compile(
        re.escape(MARKER_START) + r".*?" + re.escape(MARKER_END),
        re.S,
    )
    if not pattern.search(text):
        raise ValueError(f"{readme_path}: missing BENCHMARK_TABLE markers")
    readme_path.write_text(pattern.sub(block, text), encoding="utf-8")


def now_iso() -> str:
    return datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def _median(values: list[Any]) -> Optional[int]:
    nums = [int(v) for v in values if v is not None]
    if not nums:
        return None
    nums.sort()
    mid = len(nums) // 2
    if len(nums) % 2:
        return nums[mid]
    return (nums[mid - 1] + nums[mid]) // 2


def _fmt_ms(ms: Optional[int]) -> str:
    if ms is None:
        return "TBD"
    if ms < 1000:
        return f"{ms}ms"
    return f"{ms / 1000:.1f}s"
