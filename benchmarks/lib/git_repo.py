"""Clone/cache/checkout helpers for the Caddy benchmark worktree."""

from __future__ import annotations

import os
import shutil
import subprocess
import time
from dataclasses import dataclass
from pathlib import Path
from typing import Iterable, Optional, Sequence


DEFAULT_REPO_CACHE = Path("/tmp/litos-bench-repos")
DEFAULT_REPO_NAME = "caddy"
DEFAULT_REPO_URL = "https://github.com/caddyserver/caddy.git"

# Paths adapters may inject; keep across clean when requested.
DEFAULT_CLEAN_EXCLUDE = (
    ".lcn_cache.db*",
    ".cursor",
    ".agents",
    "GEMINI.md",
    "AGENTS.md",
    ".mcp.json",
    "CLAUDE.md",
    ".litos-bench-mcp.json",
)


@dataclass
class IndexInitResult:
    index_init_ms: int
    db_bytes: int
    db_path: Path


def run_git(
    args: Sequence[str],
    *,
    cwd: Optional[Path] = None,
    check: bool = True,
    capture: bool = True,
) -> subprocess.CompletedProcess[str]:
    cmd = ["git", *args]
    return subprocess.run(
        cmd,
        cwd=str(cwd) if cwd else None,
        check=check,
        text=True,
        capture_output=capture,
    )


def ensure_repo(
    url: str = DEFAULT_REPO_URL,
    *,
    cache_dir: Path = DEFAULT_REPO_CACHE,
    name: str = DEFAULT_REPO_NAME,
    fetch: bool = True,
) -> Path:
    """Clone once into cache_dir/name; optionally fetch tags/origin."""
    cache_dir = Path(cache_dir)
    cache_dir.mkdir(parents=True, exist_ok=True)
    repo = cache_dir / name
    if not (repo / ".git").exists():
        # Prefer partial clone when supported.
        probe = subprocess.run(
            ["git", "clone", "--filter=blob:none", "--help"],
            capture_output=True,
            text=True,
        )
        clone_args = ["clone"]
        if probe.returncode == 0:
            clone_args.append("--filter=blob:none")
        clone_args.extend([url, str(repo)])
        run_git(clone_args, capture=False)
    if fetch:
        run_git(["fetch", "--tags", "origin"], cwd=repo, check=False)
    return repo


def checkout_commit(
    repo: Path,
    commit: str,
    *,
    clean: bool = True,
    clean_exclude: Iterable[str] = DEFAULT_CLEAN_EXCLUDE,
) -> None:
    """Hard reset the working tree to ``commit``."""
    run_git(["checkout", "-f", commit], cwd=repo)
    if clean:
        clean_worktree(repo, exclude=clean_exclude)


def clean_worktree(
    repo: Path,
    *,
    exclude: Iterable[str] = DEFAULT_CLEAN_EXCLUDE,
) -> None:
    args = ["clean", "-fd"]
    for pattern in exclude:
        args.extend(["-e", pattern])
    run_git(args, cwd=repo, check=False)


def rev_parse(repo: Path, rev: str) -> str:
    cp = run_git(["rev-parse", rev], cwd=repo)
    return cp.stdout.strip()


def parent_commit(repo: Path, commit: str) -> str:
    return rev_parse(repo, f"{commit}^")


def commit_subject(repo: Path, commit: str) -> str:
    cp = run_git(["log", "-1", "--format=%s", commit], cwd=repo)
    return cp.stdout.strip()


def commit_body(repo: Path, commit: str) -> str:
    cp = run_git(["log", "-1", "--format=%b", commit], cwd=repo)
    return cp.stdout.strip()


def name_status(repo: Path, commit: str) -> list[tuple[str, str]]:
    """Return (status, path) pairs for files changed in ``commit`` vs parent."""
    cp = run_git(
        ["diff-tree", "--no-commit-id", "--name-status", "-r", commit],
        cwd=repo,
    )
    rows: list[tuple[str, str]] = []
    for line in cp.stdout.splitlines():
        line = line.strip()
        if not line:
            continue
        parts = line.split("\t")
        if len(parts) == 2:
            rows.append((parts[0], parts[1]))
        elif len(parts) >= 3 and parts[0].startswith("R"):
            # rename: take destination
            rows.append((parts[0], parts[-1]))
    return rows


def checkout_paths(repo: Path, commit: str, paths: Sequence[str]) -> None:
    if not paths:
        return
    run_git(["checkout", commit, "--", *paths], cwd=repo)


def approx_loc(repo: Path, *, extensions: Sequence[str] = (".go",)) -> int:
    """Rough LOC count for tracked source files (newline count)."""
    cp = run_git(["ls-files"], cwd=repo)
    total = 0
    for rel in cp.stdout.splitlines():
        if not any(rel.endswith(ext) for ext in extensions):
            continue
        path = repo / rel
        if not path.is_file():
            continue
        try:
            with path.open("rb") as f:
                total += sum(1 for _ in f)
        except OSError:
            continue
    return total


def init_litos_index(
    litos_bin: Path,
    repo: Path,
    *,
    timeout_s: int = 600,
) -> IndexInitResult:
    """Force a fresh treesitter index via ``litos-mcp clean --reindex``.

    Always deletes any stale ``.lcn_cache.db`` from older binaries before rebuild
    so extractor changes (const/var, unnamed receivers, schema bumps) take effect.
    """
    bin_path = Path(litos_bin).resolve()
    t0 = time.perf_counter()
    subprocess.run(
        [str(bin_path), "clean", "--reindex", "--root", str(repo)],
        check=True,
        cwd=str(repo),
        timeout=timeout_s,
        capture_output=True,
        text=True,
    )
    elapsed_ms = int((time.perf_counter() - t0) * 1000)
    db = repo / ".lcn_cache.db"
    db_bytes = db.stat().st_size if db.is_file() else 0
    return IndexInitResult(index_init_ms=elapsed_ms, db_bytes=db_bytes, db_path=db)


def create_worktree(repo: Path, path: Path, commit: str) -> Path:
    """Create a detached worktree at ``path`` on ``commit``."""
    path = Path(path)
    if path.exists():
        shutil.rmtree(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    run_git(["worktree", "add", "--detach", str(path), commit], cwd=repo)
    return path


def remove_worktree(repo: Path, path: Path) -> None:
    path = Path(path)
    run_git(["worktree", "remove", "--force", str(path)], cwd=repo, check=False)
    if path.exists():
        shutil.rmtree(path, ignore_errors=True)
