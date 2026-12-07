#!/usr/bin/env python3
"""Mine and validate real Caddy commits for the multi-harness A/B suite.

Deterministic procedure against the cached Caddy clone:

1. Scan git log for bugfix candidates (fix/bug/…, 1–3 prod Go files, ≥1 test,
   no go.mod/sum/vendor).
2. Validate: at C^ apply test-only paths from C → go test fails; with full C → passes.
3. Scan for cross-package refactor candidates (exported API across ≥2 packages).
4. Pin a release tag for read-only caller_audit / flow_trace; extract ground truth
   via litos-mcp find-callers / outline when --litos-bin is provided (else static
   checklist derived from known reverseproxy health/LB symbols at that SHA).

Writes benchmarks/tasks.json and benchmarks/ground_truth/*.json.
"""

from __future__ import annotations

import argparse
import json
import os
import re
import subprocess
import sys
import tempfile
from dataclasses import dataclass
from pathlib import Path
from typing import Any, Optional

ROOT = Path(__file__).resolve().parent
if str(ROOT) not in sys.path:
    sys.path.insert(0, str(ROOT))

from lib import git_repo  # noqa: E402

BUG_SUBJECT_RE = re.compile(r"(?i)\b(fix|bug|regression|panic|race)\b")
REFACTOR_SUBJECT_RE = re.compile(
    r"(?i)\b(refactor|rename|extract|move|split|consolidate|dedup)\b"
)
TRIVIAL_REFACTOR_RE = re.compile(
    r"(?i)\b(use|replace)\s+(strings\.|reflect\.|slices\.|maps\.|fmt\.|errors\.|HasPrefix|TrimPrefix|CutPrefix)\b"
)
SUBSTANTIVE_REFACTOR_RE = re.compile(
    r"(?i)\b(renamed?|extract(ed|ion)?|split|consolidat\w*|dedup\w*|"
    r"into core|into internal|shared (cache|api|helper|package)|"
    r"move(d|s)? (of |the |this |common |shared )?)\b"
)
EXPORTED_RE = re.compile(
    r"^func\s+(?:\([^)]+\)\s+)?([A-Z]\w*)\s*\(|^type\s+([A-Z]\w*)\b",
    re.M,
)


@dataclass
class BugFixCandidate:
    commit: str
    parent: str
    subject: str
    prod_files: list[str]
    test_files: list[str]
    go_test: list[str]
    prompt: str


@dataclass
class RefactorCandidate:
    commit: str
    parent: str
    subject: str
    prod_files: list[str]
    packages: list[str]
    go_test: list[str]
    prompt: str


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Mine Caddy commits for benchmarks")
    parser.add_argument("--repo-cache", default=str(git_repo.DEFAULT_REPO_CACHE))
    parser.add_argument("--repo-url", default=git_repo.DEFAULT_REPO_URL)
    parser.add_argument("--max-scan", type=int, default=4000, help="Commits to scan")
    parser.add_argument(
        "--litos-bin",
        default="",
        help="Optional litos-mcp binary for ground-truth extraction",
    )
    parser.add_argument(
        "--out",
        default=str(ROOT / "tasks.json"),
        help="Output tasks.json path",
    )
    parser.add_argument(
        "--release-tag",
        default="",
        help="Release tag for read-only tasks (default: latest v2.*)",
    )
    parser.add_argument(
        "--skip-validate",
        action="store_true",
        help="Skip go test fail/pass validation (debug only)",
    )
    args = parser.parse_args(argv)

    repo = git_repo.ensure_repo(
        args.repo_url,
        cache_dir=Path(args.repo_cache),
        name="caddy",
        fetch=True,
    )
    print(f"repo: {repo}", flush=True)

    release_tag = args.release_tag or _latest_v2_tag(repo)
    # Peel annotated tags to the underlying commit object.
    release_sha = git_repo.rev_parse(repo, f"{release_tag}^{{commit}}")
    print(f"release pin: {release_tag} → {release_sha}", flush=True)

    bug = _select_bugfix(repo, max_scan=args.max_scan, skip_validate=args.skip_validate)
    refactor = _select_refactor(
        repo, max_scan=args.max_scan, skip_validate=args.skip_validate
    )
    if not bug:
        print("ERROR: no validated bugfix candidate", file=sys.stderr)
        return 1
    if not refactor:
        print("ERROR: no validated refactor candidate", file=sys.stderr)
        return 1

    print(
        f"bugfix: {bug.commit} ({bug.subject})\n"
        f"  https://github.com/caddyserver/caddy/commit/{bug.commit}",
        flush=True,
    )
    print(
        f"refactor: {refactor.commit} ({refactor.subject})\n"
        f"  https://github.com/caddyserver/caddy/commit/{refactor.commit}",
        flush=True,
    )

    litos_bin = Path(args.litos_bin) if args.litos_bin else None
    caller_gt, flow_gt = _build_ground_truth(
        repo, release_sha, litos_bin=litos_bin
    )
    gt_dir = ROOT / "ground_truth"
    gt_dir.mkdir(parents=True, exist_ok=True)
    caller_path = gt_dir / "caller_audit_1.json"
    flow_path = gt_dir / "flow_trace_1.json"
    caller_path.write_text(json.dumps(caller_gt, indent=2) + "\n", encoding="utf-8")
    flow_path.write_text(json.dumps(flow_gt, indent=2) + "\n", encoding="utf-8")
    print(f"wrote {caller_path}", flush=True)
    print(f"wrote {flow_path}", flush=True)

    # Approx LOC at release pin.
    git_repo.checkout_commit(repo, release_sha, clean=True)
    loc = git_repo.approx_loc(repo)
    print(f"approx_loc @ {release_tag}: {loc}", flush=True)

    tasks_payload = {
        "repo": {
            "name": "caddy",
            "url": args.repo_url,
            "approx_loc": loc,
            "release_tag": release_tag,
            "release_sha": release_sha,
        },
        "models": {
            "claude": "",
            "cursor": "",
            "agy": "",
        },
        "tasks": [
            {
                "id": "caddy-bugfix-1",
                "kind": "bugfix",
                "base_commit": bug.parent,
                "fix_commit": bug.commit,
                "prompt": bug.prompt,
                "verification": {
                    "test_paths_from_fix": bug.test_files,
                    "go_test": bug.go_test,
                },
                "provenance": {
                    "subject": bug.subject,
                    "url": f"https://github.com/caddyserver/caddy/commit/{bug.commit}",
                    "prod_files": bug.prod_files,
                },
            },
            {
                "id": "caddy-refactor-1",
                "kind": "refactor",
                "base_commit": refactor.parent,
                "fix_commit": refactor.commit,
                "prompt": refactor.prompt,
                "verification": {
                    "go_test": refactor.go_test,
                    "expect_files_changed_min": 2,
                },
                "provenance": {
                    "subject": refactor.subject,
                    "url": f"https://github.com/caddyserver/caddy/commit/{refactor.commit}",
                    "prod_files": refactor.prod_files,
                    "packages": refactor.packages,
                },
            },
            {
                "id": "caddy-caller-audit-1",
                "kind": "caller_audit",
                "base_commit": release_sha,
                "prompt": caller_gt["prompt"],
                "verification": {
                    "ground_truth": "ground_truth/caller_audit_1.json",
                },
                "provenance": {
                    "release_tag": release_tag,
                    "callee": caller_gt.get("callee"),
                },
            },
            {
                "id": "caddy-flow-trace-1",
                "kind": "flow_trace",
                "base_commit": release_sha,
                "prompt": flow_gt["prompt"],
                "verification": {
                    "ground_truth": "ground_truth/flow_trace_1.json",
                },
                "provenance": {
                    "release_tag": release_tag,
                    "subsystem": flow_gt.get("subsystem"),
                },
            },
        ],
    }

    out = Path(args.out)
    out.write_text(json.dumps(tasks_payload, indent=2) + "\n", encoding="utf-8")
    print(f"wrote {out}", flush=True)
    return 0


def _latest_v2_tag(repo: Path) -> str:
    cp = git_repo.run_git(["tag", "-l", "v2.*"], cwd=repo)
    tags = [t.strip() for t in cp.stdout.splitlines() if t.strip()]
    if not tags:
        raise RuntimeError("no v2.* tags found")
    # Sort by version-ish: prefer git's version sort.
    cp2 = subprocess.run(
        ["git", "tag", "-l", "v2.*", "--sort=-v:refname"],
        cwd=str(repo),
        check=True,
        text=True,
        capture_output=True,
    )
    sorted_tags = [t.strip() for t in cp2.stdout.splitlines() if t.strip()]
    # Prefer stable (no -beta/-rc) when available.
    for t in sorted_tags:
        if re.fullmatch(r"v2\.\d+\.\d+", t):
            return t
    return sorted_tags[0]


def _select_bugfix(
    repo: Path, *, max_scan: int, skip_validate: bool
) -> Optional[BugFixCandidate]:
    for commit, subject in _iter_commits(repo, max_scan=max_scan):
        if not BUG_SUBJECT_RE.search(subject):
            continue
        rows = git_repo.name_status(repo, commit)
        paths = [p for _, p in rows]
        if any(
            p.endswith("go.mod")
            or p.endswith("go.sum")
            or p.startswith("vendor/")
            for p in paths
        ):
            continue
        prod = [
            p
            for p in paths
            if p.endswith(".go") and not p.endswith("_test.go")
        ]
        tests = [p for p in paths if p.endswith("_test.go")]
        if not (1 <= len(prod) <= 3):
            continue
        if not tests:
            continue
        parent = git_repo.parent_commit(repo, commit)
        go_test = _infer_go_test(repo, commit, tests, prod)
        if not go_test:
            continue
        if not skip_validate:
            ok, reason = _validate_bugfix(repo, commit, parent, tests, go_test)
            if not ok:
                print(f"  skip {commit[:10]}: {reason}", flush=True)
                continue
        prompt = _bugfix_prompt(repo, commit, subject)
        return BugFixCandidate(
            commit=commit,
            parent=parent,
            subject=subject,
            prod_files=prod,
            test_files=tests,
            go_test=go_test,
            prompt=prompt,
        )
    return None


def _select_refactor(
    repo: Path, *, max_scan: int, skip_validate: bool
) -> Optional[RefactorCandidate]:
    for commit, subject in _iter_commits(repo, max_scan=max_scan):
        rows = git_repo.name_status(repo, commit)
        paths = [p for _, p in rows]
        if any(
            p.endswith("go.mod")
            or p.endswith("go.sum")
            or p.startswith("vendor/")
            for p in paths
        ):
            continue
        prod = [
            p
            for p in paths
            if p.endswith(".go") and not p.endswith("_test.go")
        ]
        if len(prod) < 2:
            continue
        packages = sorted({str(Path(p).parent) for p in prod})
        if len(packages) < 2:
            # Allow same top-level with different modules/caddyhttp/... packages
            # by requiring distinct directory packages (already). Continue if <2.
            continue
        body = git_repo.commit_body(repo, commit)
        blob = subject + "\n" + body
        if TRIVIAL_REFACTOR_RE.search(blob):
            continue
        looks_refactor = bool(REFACTOR_SUBJECT_RE.search(blob))
        if not looks_refactor:
            continue
        substantive = bool(SUBSTANTIVE_REFACTOR_RE.search(blob))
        exports_touched = _commit_touches_exported(repo, commit, prod)
        # Require a real cross-package structural change, not "use slices.Equal" churn.
        if not (substantive or exports_touched):
            continue
        if len(prod) > 12:
            continue
        parent = git_repo.parent_commit(repo, commit)
        # Target packages for go test: unique package dirs under modules/ or caddy*.
        pkgs = _go_packages_for_files(prod)
        if not pkgs:
            continue
        go_test = ["go", "test", *pkgs, "-count", "1"]
        if not skip_validate:
            ok, reason = _validate_refactor(repo, commit, parent, go_test)
            if not ok:
                print(f"  skip refactor {commit[:10]}: {reason}", flush=True)
                continue
        prompt = _refactor_prompt(repo, commit, subject, packages)
        return RefactorCandidate(
            commit=commit,
            parent=parent,
            subject=subject,
            prod_files=prod,
            packages=packages,
            go_test=go_test,
            prompt=prompt,
        )
    return None


def _iter_commits(repo: Path, *, max_scan: int):
    # Always walk the primary remote branch tip — never the detached release pin.
    tip = "origin/master"
    tip_cp = git_repo.run_git(["rev-parse", "--verify", tip], cwd=repo, check=False)
    if tip_cp.returncode != 0:
        tip_cp = git_repo.run_git(["rev-parse", "--verify", "origin/main"], cwd=repo, check=False)
        tip = "origin/main" if tip_cp.returncode == 0 else "HEAD"
    cp = git_repo.run_git(
        [
            "log",
            tip,
            "--no-merges",
            f"-n{max_scan}",
            "--format=%H%x00%s",
        ],
        cwd=repo,
    )
    for line in cp.stdout.splitlines():
        if "\x00" not in line:
            continue
        sha, subject = line.split("\x00", 1)
        yield sha.strip(), subject.strip()


def _infer_go_test(
    repo: Path, commit: str, test_files: list[str], prod_files: list[str]
) -> Optional[list[str]]:
    """Build a focused `go test` argv from changed tests."""
    test_file = test_files[0]
    pkg = "./" + str(Path(test_file).parent)
    if pkg == "./":
        pkg = "."

    try:
        at_commit = git_repo.run_git(["show", f"{commit}:{test_file}"], cwd=repo).stdout
    except subprocess.CalledProcessError:
        return None
    names = re.findall(r"^func\s+(Test\w+)\(", at_commit, re.M)
    if not names:
        return ["go", "test", pkg, "-count", "1"]

    # Prefer Test* functions newly added in this commit (best SWE-bench signal).
    parent = f"{commit}^"
    old_names: set[str] = set()
    try:
        at_parent = git_repo.run_git(
            ["show", f"{parent}:{test_file}"], cwd=repo, check=False
        )
        if at_parent.returncode == 0:
            old_names = set(re.findall(r"^func\s+(Test\w+)\(", at_parent.stdout, re.M))
    except subprocess.CalledProcessError:
        old_names = set()
    added = [n for n in names if n not in old_names]
    if added:
        chosen = added[-1]  # often the regression test is the last addition
        return ["go", "test", pkg, "-run", f"^{chosen}$", "-count", "1"]

    # Else prefer a name related to the production file stem.
    prod_base = Path(prod_files[0]).stem.lower() if prod_files else ""
    chosen = names[0]
    for n in names:
        if prod_base and prod_base.replace("_", "") in n.lower():
            chosen = n
            break
    return ["go", "test", pkg, "-run", f"^{chosen}$", "-count", "1"]


def _validate_bugfix(
    repo: Path,
    commit: str,
    parent: str,
    test_files: list[str],
    go_test: list[str],
) -> tuple[bool, str]:
    # Isolate in a temp worktree to avoid clobbering concurrent state.
    with tempfile.TemporaryDirectory(prefix="litos-mine-bug-") as tmp:
        wt = Path(tmp) / "wt"
        try:
            git_repo.create_worktree(repo, wt, parent)
        except subprocess.CalledProcessError as e:
            return False, f"worktree: {e}"
        try:
            git_repo.checkout_paths(wt, commit, test_files)
            fail = _run_go(wt, go_test, timeout_s=180)
            if fail.returncode == 0:
                return False, "test unexpectedly passed at parent+tests"
            # Apply full commit tree for those packages — checkout all files from C.
            git_repo.run_git(["checkout", "-f", commit], cwd=wt)
            # Re-apply is noop; ensure clean.
            pass_cp = _run_go(wt, go_test, timeout_s=300)
            if pass_cp.returncode != 0:
                return False, f"test fails at fix commit: {pass_cp.stderr[-400:]}"
            return True, "ok"
        finally:
            git_repo.remove_worktree(repo, wt)


def _validate_refactor(
    repo: Path, commit: str, parent: str, go_test: list[str]
) -> tuple[bool, str]:
    with tempfile.TemporaryDirectory(prefix="litos-mine-ref-") as tmp:
        wt = Path(tmp) / "wt"
        try:
            git_repo.create_worktree(repo, wt, commit)
        except subprocess.CalledProcessError as e:
            return False, f"worktree: {e}"
        try:
            ok = _run_go(wt, go_test, timeout_s=300)
            if ok.returncode != 0:
                return False, f"tests fail at refactor commit: {ok.stderr[-400:]}"
            # At parent, same package tests should still compile/run OR we accept
            # that agent must make them green — require parent checkout at least builds
            # the packages (may fail). Soft check: commit is green.
            _ = parent
            return True, "ok"
        finally:
            git_repo.remove_worktree(repo, wt)


def _run_go(
    cwd: Path, argv: list[str], *, timeout_s: int
) -> subprocess.CompletedProcess[str]:
    env = os.environ.copy()
    env.setdefault("GOFLAGS", "")
    return subprocess.run(
        argv,
        cwd=str(cwd),
        capture_output=True,
        text=True,
        timeout=timeout_s,
        env=env,
    )


def _commit_touches_exported(repo: Path, commit: str, prod_files: list[str]) -> bool:
    for path in prod_files:
        try:
            diff = git_repo.run_git(
                ["show", "--format=", "--unified=0", commit, "--", path],
                cwd=repo,
            ).stdout
        except subprocess.CalledProcessError:
            continue
        # Look at added lines for exported decls.
        added = "\n".join(
            line[1:] for line in diff.splitlines() if line.startswith("+") and not line.startswith("+++")
        )
        if EXPORTED_RE.search(added):
            return True
    return False


def _go_packages_for_files(files: list[str]) -> list[str]:
    pkgs = sorted({"./" + str(Path(f).parent) for f in files})
    return [p if p != "./." else "." for p in pkgs]


def _bugfix_prompt(repo: Path, commit: str, subject: str) -> str:
    del repo, commit
    # Clean conventional-commit prefix / PR number; prefer subject over noisy bodies.
    symptom = subject
    symptom = re.sub(r"(?i)^(fix|bug|bugfix)(\([^)]*\))?:\s*", "", symptom).strip()
    symptom = re.sub(r"\s*\(#\d+\)\s*$", "", symptom).strip()
    # Drop leftover "vX.Y.Z:" version tags sometimes embedded in subjects.
    symptom = re.sub(r"(?i)^v?\d+\.\d+\.\d+:\s*", "", symptom).strip()
    return (
        "A regression or bug was reported in this Caddy codebase. "
        f"Symptom: {symptom.rstrip('.')}. "
        "Locate the root cause and fix the production code so the existing tests pass. "
        "Do not rewrite unrelated packages. Do not mention or assume specific file names "
        "from this prompt — discover them yourself."
    )


def _refactor_prompt(
    repo: Path, commit: str, subject: str, packages: list[str]
) -> str:
    del repo, packages
    return (
        "Perform a cross-package refactor in this Caddy repository that updates a shared "
        "API or helper used by multiple packages, keeping behavior equivalent. "
        f"Guidance from the historical change intent (do not treat as a file checklist): {subject}. "
        "Update all necessary call sites so `go test` for the affected packages passes. "
        "Avoid drive-by refactors outside the needed blast radius."
    )


def _build_ground_truth(
    repo: Path,
    release_sha: str,
    *,
    litos_bin: Optional[Path],
) -> tuple[dict[str, Any], dict[str, Any]]:
    """Build caller_audit + flow_trace checklists at the release SHA."""
    git_repo.checkout_commit(repo, release_sha, clean=True)

    # Exported availability probe used by LB selection policies (stable across v2).
    callee = "Available"
    callee_file = "modules/caddyhttp/reverseproxy/hosts.go"
    if not (repo / callee_file).is_file():
        for candidate in (
            "modules/caddyhttp/reverseproxy/hosts.go",
            "modules/caddyhttp/reverseproxy/health.go",
            "modules/caddyhttp/reverseproxy/healthchecks.go",
        ):
            if (repo / candidate).is_file():
                callee_file = candidate
                break

    required_callers: list[dict[str, Any]] = []
    if litos_bin and Path(litos_bin).is_file():
        required_callers = _litos_callers(
            Path(litos_bin), repo, callee, prefer_dir="modules/caddyhttp/reverseproxy"
        )
    if not required_callers:
        required_callers = _static_callers_from_grep(repo, callee, callee_file)

    caller_prompt = (
        "In this Caddy tree (read-only), find production (non-test) callers of the "
        f"`{callee}` method on reverse-proxy upstreams/hosts (availability used by "
        "load-balancer selection). For each caller, report the file path and the "
        "enclosing function or method. Do not modify files."
    )
    caller_gt = {
        "id": "caller_audit_1",
        "callee": callee,
        "callee_file": callee_file,
        "prompt": caller_prompt,
        "exclude": ["*_test.go"],
        "required": required_callers,
        "min_required_matches": max(1, min(3, len(required_callers))),
    }

    flow_required = _flow_trace_checklist(repo)
    flow_prompt = (
        "Trace the subsystem flow (read-only) for active health failure handling in "
        "Caddy's reverse proxy: starting from an active health check failure, how "
        "upstream availability state is updated, and how that state influences load "
        "balancer host selection. List the key structs, methods, and files involved. "
        "Do not modify files."
    )
    flow_gt = {
        "id": "flow_trace_1",
        "subsystem": "modules/caddyhttp/reverseproxy",
        "prompt": flow_prompt,
        "required": flow_required,
    }
    return caller_gt, flow_gt


def _litos_callers(
    litos_bin: Path,
    repo: Path,
    name: str,
    *,
    prefer_dir: str,
) -> list[dict[str, Any]]:
    print(f"indexing with {litos_bin} …", flush=True)
    try:
        subprocess.run(
            [str(litos_bin), "init", "--root", str(repo)],
            check=True,
            cwd=str(repo),
            capture_output=True,
            text=True,
            timeout=600,
        )
    except (subprocess.CalledProcessError, subprocess.TimeoutExpired) as e:
        print(f"  litos init failed: {e}", file=sys.stderr)
        return []

    cp = subprocess.run(
        [
            str(litos_bin),
            "find-callers",
            name,
            "--root",
            str(repo),
            "--dir",
            prefer_dir,
            "--json",
            "--limit",
            "30",
        ],
        cwd=str(repo),
        capture_output=True,
        text=True,
        timeout=120,
    )
    if cp.returncode != 0:
        print(f"  find-callers failed: {cp.stderr[-500:]}", file=sys.stderr)
        return []
    try:
        hits = json.loads(cp.stdout)
    except json.JSONDecodeError:
        return []
    required: list[dict[str, Any]] = []
    seen: set[tuple[str, str]] = set()
    for hit in hits:
        path = hit.get("file_path") or hit.get("file") or ""
        if not path or path.endswith("_test.go"):
            continue
        enclosing = (
            hit.get("enclosing_symbol")
            or hit.get("enclosing_name")
            or ""
        )
        scope = hit.get("enclosing_scope") or ""
        # enclosing_symbol_id often like file#function#Scope.Name
        enc_id = hit.get("enclosing_symbol_id") or ""
        if not enclosing and enc_id:
            enclosing = enc_id.split("#")[-1].split("@")[0]
            if "." in enclosing:
                scope, enclosing = enclosing.rsplit(".", 1)
        if not enclosing:
            continue
        key = (path, enclosing, scope)
        if key in seen:
            continue
        seen.add(key)
        item: dict[str, Any] = {"file": path, "enclosing_symbol": enclosing}
        if scope:
            item["enclosing_scope"] = scope
        required.append(item)
        if len(required) >= 5:
            break
    return required


def _static_callers_from_grep(
    repo: Path, callee: str, callee_file: str
) -> list[dict[str, Any]]:
    """Best-effort production callers via git grep when litos is unavailable."""
    cp = subprocess.run(
        ["git", "grep", "-n", f"{callee}(", "--", "*.go"],
        cwd=str(repo),
        capture_output=True,
        text=True,
    )
    required: list[dict[str, Any]] = []
    for line in cp.stdout.splitlines():
        # path:line:content
        parts = line.split(":", 2)
        if len(parts) < 3:
            continue
        path, _lineno, content = parts
        if path.endswith("_test.go"):
            continue
        if path == callee_file and re.search(rf"func\s+.*\b{re.escape(callee)}\b", content):
            continue
        if f"{callee}(" not in content:
            continue
        # Find enclosing func by reading file upward — approximate via outline-less heuristic.
        enclosing = _enclosing_func(repo / path, int(_lineno))
        item: dict[str, Any] = {"file": path}
        if enclosing:
            item["enclosing_symbol"] = enclosing
        if item not in required:
            required.append(item)
        if len(required) >= 5:
            break
    if not required:
        # Ensure at least the defining file/symbol is listed for graders as a soft target.
        required.append({"file": callee_file, "enclosing_symbol": callee})
    return required


def _enclosing_func(path: Path, line_no: int) -> str:
    if not path.is_file():
        return ""
    lines = path.read_text(encoding="utf-8", errors="replace").splitlines()
    func_re = re.compile(r"^func\s+(?:\(([^)]+)\)\s+)?(\w+)\s*\(")
    current = ""
    for i, line in enumerate(lines, start=1):
        if i > line_no:
            break
        m = func_re.match(line)
        if m:
            recv, name = m.group(1), m.group(2)
            if recv:
                # (u *Upstream) Foo → Foo
                current = name
            else:
                current = name
    return current


def _flow_trace_checklist(repo: Path) -> list[dict[str, Any]]:
    """Checklist of structs/methods/files for active health → availability → LB."""
    # Prefer a small set of high-signal required mentions for grading.
    symbol_specs: list[tuple[str, str, str]] = [
        # (file, field_key, value)
        ("modules/caddyhttp/reverseproxy/healthchecks.go", "method", "doActiveHealthCheck"),
        ("modules/caddyhttp/reverseproxy/healthchecks.go", "struct", "ActiveHealthChecks"),
        ("modules/caddyhttp/reverseproxy/hosts.go", "struct", "Upstream"),
        ("modules/caddyhttp/reverseproxy/hosts.go", "method", "Available"),
        ("modules/caddyhttp/reverseproxy/hosts.go", "method", "healthy"),
        ("modules/caddyhttp/reverseproxy/reverseproxy.go", "struct", "LoadBalancing"),
        ("modules/caddyhttp/reverseproxy/selectionpolicies.go", "file_only", ""),
    ]

    compact: list[dict[str, Any]] = []
    for rel, key, val in symbol_specs:
        path = repo / rel
        if not path.is_file():
            # Older trees sometimes use healthchecks.go instead of health.go.
            if rel.endswith("health.go"):
                alt = "modules/caddyhttp/reverseproxy/healthchecks.go"
                if (repo / alt).is_file():
                    rel, path = alt, repo / alt
                else:
                    continue
            else:
                continue
        text = path.read_text(encoding="utf-8", errors="replace")
        if key == "file_only":
            compact.append({"file": rel})
            continue
        if val and not re.search(rf"\b{re.escape(val)}\b", text):
            continue
        item: dict[str, Any] = {"file": rel}
        if key and val:
            item[key] = val
        compact.append(item)
        if len(compact) >= 8:
            break

    if not compact:
        compact = [{"file": "modules/caddyhttp/reverseproxy"}]
    return compact


if __name__ == "__main__":
    raise SystemExit(main())
