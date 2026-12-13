#!/usr/bin/env python3
"""Preflight an independent public-export repository before building/publishing."""

from __future__ import annotations

import argparse
from pathlib import Path
import shutil
import subprocess

from release_common import ReleaseError, load_json, require_clean_repo, run_git


BANNED_PARTS = {".codex-live-work", "_archive", "_backup", "artifacts"}
BANNED_SUFFIXES = {".db", ".sqlite", ".sqlite3", ".pem", ".p12", ".pfx", ".key"}


def _tracked(repo: Path) -> list[str]:
    output = str(run_git(repo, "ls-files", "-z"))
    return [item for item in output.split("\x00") if item]


def preflight(repo: Path, gitleaks: str | None = None, require_gitleaks: bool = False) -> dict:
    repo = repo.resolve(strict=True)
    revision = require_clean_repo(repo)
    commits = str(run_git(repo, "rev-list", "--all")).splitlines()
    if commits != [revision]:
        raise ReleaseError(f"public export must contain exactly one root commit; found {len(commits)} commits")
    refs = str(run_git(repo, "for-each-ref", "--format=%(refname)")).splitlines()
    if refs != ["refs/heads/master"]:
        raise ReleaseError(f"public export must expose only refs/heads/master; found {refs}")
    parents = str(run_git(repo, "rev-list", "--parents", "-n", "1", "HEAD")).split()
    if len(parents) != 1:
        raise ReleaseError("public export HEAD is not a root commit")

    tracked = _tracked(repo)
    if not tracked:
        raise ReleaseError("public export contains no tracked files")
    if "LICENSE" not in tracked or ".gitleaks.toml" not in tracked or "RELEASE_SOURCE.json" not in tracked:
        raise ReleaseError("public export must include LICENSE, .gitleaks.toml and RELEASE_SOURCE.json")
    mapping = load_json(repo / "RELEASE_SOURCE.json")
    if mapping.get("schema_version") != 1 or not mapping.get("internal_source_commit"):
        raise ReleaseError("RELEASE_SOURCE.json is incomplete")

    for rel in tracked:
        path = Path(rel)
        lowered = {part.lower() for part in path.parts}
        if lowered & {part.lower() for part in BANNED_PARTS} or path.suffix.lower() in BANNED_SUFFIXES:
            raise ReleaseError(f"private/runtime path is not publishable: {rel}")
        full = repo / rel
        if full.is_symlink() or not full.is_file():
            raise ReleaseError(f"public export tracked path must be a regular file: {rel}")

    executable = gitleaks or shutil.which("gitleaks")
    if executable:
        try:
            subprocess.check_call([
                executable, "git", "--config", ".gitleaks.toml", "--redact=100", "--no-banner",
                "--log-opts=HEAD", ".",
            ], cwd=repo)
        except subprocess.CalledProcessError as exc:
            raise ReleaseError(f"gitleaks rejected public export (exit {exc.returncode})") from exc
    elif require_gitleaks:
        raise ReleaseError("gitleaks is required for publish preflight but was not found")
    return {"commit": revision, "files": len(tracked), "gitleaks": bool(executable)}


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("repo", type=Path)
    parser.add_argument("--gitleaks-exe")
    parser.add_argument("--require-gitleaks", action="store_true")
    args = parser.parse_args()
    try:
        result = preflight(args.repo, args.gitleaks_exe, args.require_gitleaks)
    except (ReleaseError, OSError) as exc:
        parser.exit(1, f"preflight_public: {exc}\n")
    print(f"public preflight PASS commit={result['commit']} files={result['files']} gitleaks={result['gitleaks']}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
