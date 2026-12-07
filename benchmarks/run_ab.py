#!/usr/bin/env python3
"""Multi-harness headless A/B benchmark entrypoint.

Runs task × agent × {stock,litos} × --runs, grades each trial, writes
results.json / RESULTS.md / FALLBACK.md, and optionally updates README markers.
"""

from __future__ import annotations

import argparse
import os
import subprocess
import sys
from pathlib import Path
from typing import Any, Optional

ROOT = Path(__file__).resolve().parent
if str(ROOT) not in sys.path:
    sys.path.insert(0, str(ROOT))

from lib import git_repo, grade, report, stats, tasks  # noqa: E402
from lib.adapters import ADAPTERS  # noqa: E402
from lib.adapters.agy import AgyAdapter  # noqa: E402
from lib.adapters.base import Mode  # noqa: E402
from lib.adapters.cursor import CursorAdapter  # noqa: E402
from lib.progress import TrialProgress  # noqa: E402
from lib.safety import ConfigGuard, quarantine_harness_files  # noqa: E402
from lib.telemetry import empty_metrics, metrics_to_dict  # noqa: E402

MODES: tuple[Mode, ...] = ("stock", "litos")


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="litos-mcp multi-harness A/B suite")
    parser.add_argument(
        "--agents",
        default="claude,cursor,agy",
        help="Comma-separated agent ids (claude,cursor,agy)",
    )
    parser.add_argument("--runs", type=int, default=3, help="Trials per cell (median)")
    parser.add_argument("--litos-bin", default="./bin/litos-mcp", help="Path to litos-mcp")
    parser.add_argument("--repo-cache", default=str(git_repo.DEFAULT_REPO_CACHE))
    parser.add_argument("--tasks", default=str(ROOT / "tasks.json"))
    parser.add_argument("--timeout", type=int, default=1800, help="Per-trial timeout (s)")
    parser.add_argument(
        "--modes",
        default="stock,litos",
        help="Comma-separated modes (stock,litos)",
    )
    parser.add_argument("--update-readme", action="store_true")
    parser.add_argument(
        "--dry-run",
        action="store_true",
        help="Validate tasks, detect CLIs, ensure repo cache; do not invoke agents",
    )
    parser.add_argument(
        "--require-agents",
        action="store_true",
        help="Fail if any requested agent CLI is missing (default: skip missing)",
    )
    args = parser.parse_args(argv)

    suite = tasks.load_suite(Path(args.tasks))
    problems = tasks.validate_suite(suite, allow_placeholders=False)
    if problems:
        print("tasks.json validation failed:", file=sys.stderr)
        for p in problems:
            print(f"  - {p}", file=sys.stderr)
        if not args.dry_run:
            return 1
        print("(continuing dry-run despite placeholders/problems)", file=sys.stderr)

    agent_ids = [a.strip() for a in args.agents.split(",") if a.strip()]
    missing = [a for a in agent_ids if a not in ADAPTERS]
    if missing:
        print(f"unknown agents: {missing}", file=sys.stderr)
        return 2

    modes: list[Mode] = []
    for raw in args.modes.split(","):
        m = raw.strip()
        if m not in MODES:
            print(f"unknown mode: {m}", file=sys.stderr)
            return 2
        modes.append(m)  # type: ignore[arg-type]

    litos_bin = Path(args.litos_bin)
    project_root = ROOT.parent
    if not args.dry_run and "litos" in modes:
        try:
            litos_bin = _rebuild_litos_bin(litos_bin, project_root)
            print(f"litos binary rebuilt: {litos_bin}")
        except Exception as exc:  # noqa: BLE001
            print(f"litos rebuild failed: {exc}", file=sys.stderr)
            if not litos_bin.is_file():
                return 2
    if not args.dry_run and not litos_bin.is_file():
        print(f"litos binary not found: {litos_bin}", file=sys.stderr)
        return 2

    guard = ConfigGuard()
    adapters: dict[str, Any] = {}
    detected: dict[str, bool] = {}
    cli_versions: dict[str, str] = {}
    flag_compat: dict[str, Any] = {}

    for aid in agent_ids:
        if aid == "agy":
            adapters[aid] = AgyAdapter(guard=guard)
        else:
            adapters[aid] = ADAPTERS[aid]()
        detected[aid] = adapters[aid].detect()
        print(f"agent {aid}: {'found' if detected[aid] else 'MISSING'}")
        if detected[aid]:
            cli_versions[aid] = _cli_version(
                "claude" if aid == "claude" else ("agy" if aid == "agy" else None),
                adapters[aid],
            )
            if isinstance(adapters[aid], CursorAdapter):
                flag_compat["cursor"] = adapters[aid].flag_compat()

    if args.require_agents and not all(detected[a] for a in agent_ids):
        print("one or more agents missing and --require-agents set", file=sys.stderr)
        return 2

    active_agents = [a for a in agent_ids if detected[a]]
    if not args.dry_run and not active_agents:
        print("no agent CLIs detected", file=sys.stderr)
        return 2

    repo_meta = suite.repo
    repo = git_repo.ensure_repo(
        repo_meta.get("url") or git_repo.DEFAULT_REPO_URL,
        cache_dir=Path(args.repo_cache),
        name=repo_meta.get("name") or git_repo.DEFAULT_REPO_NAME,
        fetch=True,
    )
    print(f"repo cache: {repo}")

    if args.dry_run:
        payload = {
            "generated_at": report.now_iso(),
            "suite_version": 1,
            "repo": suite.repo,
            "litos_bin": str(litos_bin.resolve()) if litos_bin.exists() else str(litos_bin),
            "litos_version": _litos_version(litos_bin) if litos_bin.is_file() else "dry-run",
            "cli_versions": cli_versions,
            "cli_flag_compat": flag_compat,
            "models": suite.models,
            "runs": args.runs,
            "trials": [],
            "aggregates": [],
            "detected_agents": detected,
        }
        report.write_results_json(payload)
        report.write_results_md(payload)
        print("dry-run ok")
        return 0

    # Live matrix: sequential by default (agy global config mutex).
    try:
        if any(aid == "agy" for aid in active_agents):
            guard.snapshot()

        trials: list[dict[str, Any]] = []
        total_trials = (
            len(suite.tasks) * len(active_agents) * len(modes) * max(1, args.runs)
        )
        trial_n = 0
        print(
            f"running {total_trials} trial(s): "
            f"{len(suite.tasks)} task(s) × {len(active_agents)} agent(s) × "
            f"{len(modes)} mode(s) × {args.runs} run(s)",
            flush=True,
        )
        for task in suite.tasks:
            for aid in active_agents:
                adapter = adapters[aid]
                model = (suite.models or {}).get(aid) or ""
                for mode in modes:
                    for run_index in range(1, args.runs + 1):
                        trial_n += 1
                        label = f"{task.id} {aid}/{mode} run{run_index}"
                        trace_path = (
                            ROOT / f"traces/{task.id}__{aid}__{mode}__run{run_index}.jsonl"
                        )
                        with TrialProgress(
                            label=label,
                            index=trial_n,
                            total=total_trials,
                            trace_path=trace_path,
                        ):
                            trial = _run_one_trial(
                                repo=repo,
                                task=task,
                                adapter=adapter,
                                agent_id=aid,
                                mode=mode,
                                run_index=run_index,
                                model=model,
                                litos_bin=litos_bin,
                                timeout_s=args.timeout,
                            )
                        trials.append(trial)
                        status = "PASS" if trial.get("passed") else "FAIL"
                        err = trial.get("error") or ""
                        print(
                            f"[{status}] {task.id} {aid}/{mode} run{run_index} "
                            f"tools={trial.get('tool_calls')} "
                            f"peak={((trial.get('tokens') or {}).get('peak_context'))} "
                            f"wall_ms={trial.get('wall_ms')}"
                            + (f" err={err[:160]}" if err else ""),
                            flush=True,
                        )

        aggregates = stats.aggregate_trials(trials)
        if not suite.repo.get("approx_loc"):
            try:
                suite.repo["approx_loc"] = git_repo.approx_loc(repo)
            except OSError:
                pass

        payload = {
            "generated_at": report.now_iso(),
            "suite_version": 1,
            "repo": suite.repo,
            "litos_bin": str(litos_bin.resolve()),
            "litos_version": _litos_version(litos_bin),
            "cli_versions": cli_versions,
            "cli_flag_compat": flag_compat,
            "models": suite.models,
            "runs": args.runs,
            "trials": trials,
            "aggregates": aggregates,
            "detected_agents": detected,
        }
        report.write_results_json(payload)
        report.write_results_md(payload)
        report.write_fallback_md(trials)
        if args.update_readme:
            report.inject_readme_table(
                ROOT.parent / "README.md",
                aggregates,
            )
            print("README.md benchmark table updated")
        print(f"wrote {len(trials)} trials, {len(aggregates)} aggregates")
        return 0
    finally:
        if guard.active:
            guard.restore()


def _run_one_trial(
    *,
    repo: Path,
    task: tasks.Task,
    adapter: Any,
    agent_id: str,
    mode: Mode,
    run_index: int,
    model: str,
    litos_bin: Path,
    timeout_s: int,
) -> dict[str, Any]:
    trace_rel = f"traces/{task.id}__{agent_id}__{mode}__run{run_index}.jsonl"
    trace_path = ROOT / trace_rel
    index_init_ms = 0
    index_db_bytes = 0
    error: Optional[str] = None
    passed = False
    grade_detail = ""
    metrics_dict: dict[str, Any] = metrics_to_dict(empty_metrics())

    try:
        quarantine_harness_files(repo)
        git_repo.checkout_commit(repo, task.base_commit, clean=True)

        if mode == "litos":
            init = git_repo.init_litos_index(litos_bin, repo)
            index_init_ms = init.index_init_ms
            index_db_bytes = init.db_bytes

        adapter.prepare(mode, repo, litos_bin=litos_bin)
        result = adapter.run(
            task.prompt,
            task,
            worktree=repo,
            model=model,
            trace_path=trace_path,
            timeout_s=timeout_s,
        )
        metrics = result.metrics
        metrics_dict = metrics_to_dict(metrics)
        error = metrics.error

        # Quarantine harness files before grading / git assertions.
        adapter.cleanup(repo)
        quarantine_harness_files(repo)

        answer = metrics.answer_text or ""
        gr = grade.grade_task(
            repo,
            task,
            answer_text=answer,
            transcript_path=trace_path,
        )
        passed = gr.passed
        grade_detail = gr.detail
        if not passed and not error:
            error = grade_detail
    except Exception as exc:  # noqa: BLE001 — record and continue matrix
        error = f"{type(exc).__name__}: {exc}"
        try:
            adapter.cleanup(repo)
        except Exception:
            quarantine_harness_files(repo)
        passed = False
        grade_detail = error

    # Treatment fallback: any grep-like use while Litos was available.
    fallback = bool(metrics_dict.get("fallback_to_grep"))
    if mode == "litos" and int(metrics_dict.get("grep_like_tool_calls") or 0) > 0:
        fallback = True

    tokens = metrics_dict.get("tokens") or {}
    return {
        "task_id": task.id,
        "kind": task.kind,
        "base_commit": task.base_commit,
        "fix_commit": task.fix_commit,
        "agent": agent_id,
        "mode": mode,
        "run_index": run_index,
        "passed": passed,
        "wall_ms": int(metrics_dict.get("wall_ms") or 0),
        "index_init_ms": index_init_ms,
        "index_db_bytes": index_db_bytes,
        "tool_calls": int(metrics_dict.get("tool_calls") or 0),
        "litos_tool_calls": int(metrics_dict.get("litos_tool_calls") or 0),
        "grep_like_tool_calls": int(metrics_dict.get("grep_like_tool_calls") or 0),
        "fallback_to_grep": fallback,
        "tool_names": list(metrics_dict.get("tool_names") or []),
        "tokens": tokens,
        "num_turns": int(metrics_dict.get("num_turns") or 0),
        "trace_file": trace_rel,
        "error": error,
        "grade_detail": grade_detail,
    }


def _litos_version(litos_bin: Path) -> str:
    try:
        cp = subprocess.run(
            [str(litos_bin), "version"],
            capture_output=True,
            text=True,
            timeout=30,
        )
        text = (cp.stdout or cp.stderr or "").strip()
        return text.splitlines()[0][:300] if text else "unknown"
    except (OSError, subprocess.TimeoutExpired):
        return "unknown"


def _cli_version(name: Optional[str], adapter: Any) -> str:
    if isinstance(adapter, CursorAdapter):
        bin_path = adapter.flag_compat().get("bin") or "agent"
        return _probe_version(str(bin_path))
    if name:
        return _probe_version(name)
    return "unknown"


def _probe_version(cmd: str) -> str:
    for args in ([cmd, "--version"], [cmd, "-v"], [cmd, "version"]):
        try:
            cp = subprocess.run(args, capture_output=True, text=True, timeout=15)
            text = (cp.stdout or cp.stderr or "").strip()
            if text:
                return text.splitlines()[0][:200]
        except (OSError, subprocess.TimeoutExpired):
            continue
    return "unknown"


def _rebuild_litos_bin(litos_bin: Path, project_root: Path) -> Path:
    """Rebuild treesitter-enabled litos-mcp into ``litos_bin`` (or default path)."""
    out = litos_bin
    if not out.is_absolute():
        out = (Path.cwd() / out).resolve()
    out.parent.mkdir(parents=True, exist_ok=True)
    env = os.environ.copy()
    env["CGO_ENABLED"] = "1"
    cp = subprocess.run(
        [
            "go",
            "build",
            "-tags",
            "treesitter",
            "-o",
            str(out),
            "./cmd/litos-mcp",
        ],
        cwd=str(project_root),
        env=env,
        capture_output=True,
        text=True,
        timeout=600,
        check=False,
    )
    if cp.returncode != 0:
        raise RuntimeError((cp.stderr or cp.stdout or "go build failed").strip()[:500])
    return out


if __name__ == "__main__":
    raise SystemExit(main())
