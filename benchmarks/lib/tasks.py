"""Load and validate benchmarks/tasks.json."""

from __future__ import annotations

import json
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any, Optional


BENCHMARKS_ROOT = Path(__file__).resolve().parent.parent


@dataclass
class Verification:
    test_paths_from_fix: list[str] = field(default_factory=list)
    go_test: list[str] = field(default_factory=list)
    expect_files_changed_min: Optional[int] = None
    ground_truth: Optional[str] = None


@dataclass
class Task:
    id: str
    kind: str
    base_commit: str
    prompt: str
    fix_commit: Optional[str] = None
    verification: Verification = field(default_factory=Verification)
    raw: dict[str, Any] = field(default_factory=dict, repr=False)


@dataclass
class Suite:
    repo: dict[str, Any]
    models: dict[str, str]
    tasks: list[Task]
    path: Path


PLACEHOLDER_MARKERS = ("PLACEHOLDER", "TBD_AFTER_MINE", "<C>", "<C^>", "<pinned")


def load_suite(path: Optional[Path] = None) -> Suite:
    tasks_path = Path(path) if path else BENCHMARKS_ROOT / "tasks.json"
    data = json.loads(tasks_path.read_text(encoding="utf-8"))
    if "repo" not in data or "tasks" not in data:
        raise ValueError(f"{tasks_path}: missing repo/tasks")
    tasks: list[Task] = []
    for row in data["tasks"]:
        tasks.append(_parse_task(row))
    return Suite(
        repo=data["repo"],
        models=data.get("models") or {},
        tasks=tasks,
        path=tasks_path,
    )


def _parse_task(row: dict[str, Any]) -> Task:
    ver_raw = row.get("verification") or {}
    ver = Verification(
        test_paths_from_fix=list(ver_raw.get("test_paths_from_fix") or []),
        go_test=list(ver_raw.get("go_test") or []),
        expect_files_changed_min=ver_raw.get("expect_files_changed_min"),
        ground_truth=ver_raw.get("ground_truth"),
    )
    return Task(
        id=row["id"],
        kind=row["kind"],
        base_commit=row["base_commit"],
        fix_commit=row.get("fix_commit"),
        prompt=row.get("prompt") or "",
        verification=ver,
        raw=row,
    )


def validate_suite(suite: Suite, *, allow_placeholders: bool = False) -> list[str]:
    """Return a list of validation problems (empty = ok)."""
    problems: list[str] = []
    kinds = {"bugfix", "refactor", "caller_audit", "flow_trace"}
    seen: set[str] = set()
    for task in suite.tasks:
        if task.id in seen:
            problems.append(f"duplicate task id: {task.id}")
        seen.add(task.id)
        if task.kind not in kinds:
            problems.append(f"{task.id}: unknown kind {task.kind!r}")
        if not allow_placeholders and _is_placeholder(task.base_commit):
            problems.append(f"{task.id}: placeholder base_commit")
        if task.kind in ("bugfix", "refactor"):
            if not task.fix_commit or (
                not allow_placeholders and _is_placeholder(task.fix_commit)
            ):
                problems.append(f"{task.id}: missing/placeholder fix_commit")
            if not task.verification.go_test:
                problems.append(f"{task.id}: verification.go_test required")
        if task.kind in ("caller_audit", "flow_trace"):
            gt = task.verification.ground_truth
            if not gt:
                problems.append(f"{task.id}: verification.ground_truth required")
            else:
                gt_path = suite.path.parent / gt
                if not gt_path.is_file():
                    problems.append(f"{task.id}: ground_truth missing: {gt}")
        if not task.prompt.strip() or (
            not allow_placeholders and "PLACEHOLDER" in task.prompt
        ):
            problems.append(f"{task.id}: prompt missing or placeholder")
    return problems


def _is_placeholder(value: str) -> bool:
    return any(m in value for m in PLACEHOLDER_MARKERS)


def write_suite(suite: Suite, path: Optional[Path] = None) -> Path:
    out = Path(path) if path else suite.path
    payload = {
        "repo": suite.repo,
        "models": suite.models,
        "tasks": [t.raw for t in suite.tasks],
    }
    out.write_text(json.dumps(payload, indent=2) + "\n", encoding="utf-8")
    return out
