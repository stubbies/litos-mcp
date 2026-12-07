"""Task verification: test-patch / go test / ground-truth checks (scaffold)."""

from __future__ import annotations

import json
import re
import subprocess
from dataclasses import dataclass
from pathlib import Path
from typing import Any, Optional

from . import git_repo
from .safety import quarantine_harness_files
from .tasks import Task


@dataclass
class GradeResult:
    passed: bool
    detail: str = ""
    files_changed: int = 0


def grade_task(
    repo: Path,
    task: Task,
    *,
    answer_text: str = "",
    transcript_path: Optional[Path] = None,
) -> GradeResult:
    quarantine_harness_files(repo)
    if task.kind in ("bugfix", "refactor"):
        return _grade_edit_task(repo, task)
    if task.kind in ("caller_audit", "flow_trace"):
        return _grade_ground_truth(repo, task, answer_text, transcript_path)
    return GradeResult(passed=False, detail=f"unknown kind {task.kind}")


def _grade_edit_task(repo: Path, task: Task) -> GradeResult:
    ver = task.verification
    if task.fix_commit and ver.test_paths_from_fix:
        git_repo.checkout_paths(repo, task.fix_commit, ver.test_paths_from_fix)

    changed = _count_production_changes(repo)
    if ver.expect_files_changed_min is not None:
        if changed < ver.expect_files_changed_min:
            return GradeResult(
                passed=False,
                detail=f"files_changed={changed} < min {ver.expect_files_changed_min}",
                files_changed=changed,
            )

    if not ver.go_test:
        return GradeResult(passed=False, detail="no go_test command", files_changed=changed)

    cp = subprocess.run(
        ver.go_test,
        cwd=str(repo),
        capture_output=True,
        text=True,
    )
    if cp.returncode != 0:
        tail = (cp.stdout + "\n" + cp.stderr)[-2000:]
        return GradeResult(
            passed=False,
            detail=f"go test failed ({cp.returncode}): {tail}",
            files_changed=changed,
        )
    return GradeResult(passed=True, detail="go test passed", files_changed=changed)


def _count_production_changes(repo: Path) -> int:
    cp = git_repo.run_git(["status", "--porcelain"], cwd=repo)
    n = 0
    for line in cp.stdout.splitlines():
        path = line[3:].strip()
        if not path:
            continue
        if path.startswith(".cursor") or path.startswith(".agents"):
            continue
        if path in {
            "GEMINI.md",
            "AGENTS.md",
            ".mcp.json",
            "CLAUDE.md",
            ".litos-bench-mcp.json",
        }:
            continue
        if path.endswith("_test.go"):
            continue
        if path.endswith(".go"):
            n += 1
    return n


def _grade_ground_truth(
    repo: Path,
    task: Task,
    answer_text: str,
    transcript_path: Optional[Path],
) -> GradeResult:
    rel = task.verification.ground_truth
    if not rel:
        return GradeResult(passed=False, detail="no ground_truth")
    gt_path = Path(__file__).resolve().parent.parent / rel
    if not gt_path.is_file():
        return GradeResult(passed=False, detail=f"missing {gt_path}")
    gt = json.loads(gt_path.read_text(encoding="utf-8"))
    haystack = answer_text or ""
    if transcript_path and transcript_path.is_file():
        haystack = haystack + "\n" + transcript_path.read_text(
            encoding="utf-8", errors="replace"
        )
    required = list(gt.get("required") or [])
    matched = []
    missing = []
    for item in required:
        if _match_required(item, haystack):
            matched.append(item)
        else:
            missing.append(item)
    min_matches = gt.get("min_required_matches")
    if isinstance(min_matches, int) and min_matches > 0:
        if len(matched) < min_matches:
            return GradeResult(
                passed=False,
                detail=(
                    f"matched {len(matched)}/{len(required)} "
                    f"(need ≥{min_matches}); missing sample: {missing[:5]}"
                ),
            )
        return GradeResult(
            passed=True,
            detail=f"matched {len(matched)}/{len(required)} (≥{min_matches})",
        )
    if missing:
        return GradeResult(
            passed=False,
            detail=f"missing {len(missing)} required items: {missing[:5]}",
        )
    return GradeResult(passed=True, detail="ground truth matched")


def _match_required(item: Any, haystack: str) -> bool:
    """Match required checklist entry against agent answer/transcript."""
    if isinstance(item, str):
        return item in haystack
    if not isinstance(item, dict):
        return False
    needles: list[str] = []
    for key in (
        "file",
        "enclosing_symbol",
        "enclosing_scope",
        "symbol",
        "name",
        "method",
        "struct",
    ):
        val = item.get(key)
        if isinstance(val, str) and val:
            needles.append(val)
    if not needles:
        return False
    # All provided fields must appear (case-sensitive for paths/symbols).
    return all(n in haystack for n in needles)


def extract_test_run_flag(go_test_argv: list[str]) -> Optional[str]:
    """Return the -run pattern from a go test argv if present."""
    for i, arg in enumerate(go_test_argv):
        if arg == "-run" and i + 1 < len(go_test_argv):
            return go_test_argv[i + 1]
        if arg.startswith("-run="):
            return arg.split("=", 1)[1]
    return None


_TEST_FUNC_RE = re.compile(r"^func\s+(Test\w+)\(", re.M)


def discover_test_names(test_file: Path) -> list[str]:
    if not test_file.is_file():
        return []
    return _TEST_FUNC_RE.findall(test_file.read_text(encoding="utf-8", errors="replace"))
