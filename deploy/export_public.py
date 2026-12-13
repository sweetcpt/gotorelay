#!/usr/bin/env python3
"""Export an allowlisted, one-commit public release tree with independent history."""

from __future__ import annotations

import argparse
from pathlib import Path
import shutil
import subprocess
import tempfile

from release_common import ReleaseError, commit_time, require_clean_repo, run_git, write_json


ROOT = Path(__file__).resolve().parents[1]

# Public source export intentionally excludes private historical audits, runtime
# data, local workspaces and generated artifacts. Every path must exist at the
# source commit; new runtime files are picked up by their owning directories.
PUBLIC_PATHS = (
    ".github",
    ".gitignore",
    ".gitattributes",
    ".gitleaks.toml",
    # Local agent instructions can include private paths and operator notes.
    "CHANGELOG.md",
    "CONTRIBUTING.md",
    "LICENSE",
    "README.md",
    "README.zh-CN.md",
    "SECURITY.md",
    "apps/gotobot",
    "apps/mcp",
    "configs/examples",
    "deploy",
    "docs/architecture.md",
    "docs/configuration.md",
    "docs/data-directory.md",
    "docs/data-migration.md",
    "docs/deployment.md",
    "docs/development.md",
    "docs/instagram-safe-collection.md",
    "docs/release-security.md",
    "docs/transfer-priority.md",
    "docs/troubleshooting.md",
    "integrations/chatgpt",
    "services/monitor",
    "services/showroom",
    "services/streamlink",
    "tools",
)


def _git(repo: Path, *args: str) -> str:
    try:
        return subprocess.check_output(["git", *args], cwd=repo, text=True, stderr=subprocess.STDOUT).strip()
    except subprocess.CalledProcessError as exc:
        raise ReleaseError(f"git {' '.join(args)} failed: {(exc.output or '').strip()}") from exc


def export(source: Path, destination: Path) -> dict:
    source = source.resolve(strict=True)
    internal_commit = require_clean_repo(source)
    if destination.exists():
        raise FileExistsError(destination)
    destination.parent.mkdir(parents=True, exist_ok=True)

    with tempfile.TemporaryDirectory(dir=destination.parent) as scratch:
        temp = Path(scratch) / "export"
        temp.mkdir()
        try:
            archive_path = Path(scratch) / "tree.tar"
            with archive_path.open("wb") as archive_out:
                subprocess.check_call(
                    ["git", "-c", "core.autocrlf=false", "-c", "core.eol=lf",
                     "archive", "--format=tar", internal_commit, "--", *PUBLIC_PATHS],
                    cwd=source,
                    stdout=archive_out,
                )
            subprocess.check_call(["tar", "-xf", str(Path(scratch) / "tree.tar"), "-C", str(temp)])
        except (OSError, subprocess.CalledProcessError) as exc:
            raise ReleaseError(f"cannot export allowlisted source tree: {exc}") from exc

        write_json(temp / "RELEASE_SOURCE.json", {
            "schema_version": 1,
            "internal_source_commit": internal_commit,
            "internal_source_commit_time": commit_time(source, internal_commit),
            "history_policy": "independent-single-root-commit",
        })
        subprocess.check_call(["git", "init", "-q", "-b", "master"], cwd=temp)
        subprocess.check_call(["git", "config", "core.autocrlf", "false"], cwd=temp)
        subprocess.check_call(["git", "config", "user.name", "GotoRelay Release Export"], cwd=temp)
        subprocess.check_call(["git", "config", "user.email", "release-export@invalid.local"], cwd=temp)
        subprocess.check_call(["git", "add", "--", *[p.name for p in temp.iterdir() if p.name != ".git"]], cwd=temp)
        status = _git(temp, "status", "--porcelain=v1")
        if not status:
            raise ReleaseError("public export unexpectedly contains no files")
        subprocess.check_call(["git", "commit", "-q", "-m", f"Export GotoRelay from {internal_commit[:12]}"], cwd=temp)
        export_commit = _git(temp, "rev-parse", "HEAD")
        parents = _git(temp, "rev-list", "--parents", "-n", "1", "HEAD").split()
        if len(parents) != 1:
            raise ReleaseError("public export commit must be an independent root commit")
        if _git(temp, "status", "--porcelain=v1"):
            raise ReleaseError("public export repo is dirty after commit")
        shutil.move(str(temp), destination)
    return {"internal_source_commit": internal_commit, "public_export_commit": export_commit}


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--source", type=Path, default=ROOT)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    try:
        result = export(args.source, args.output.resolve())
    except (ReleaseError, FileExistsError, OSError, subprocess.CalledProcessError) as exc:
        parser.exit(1, f"export_public: {exc}\n")
    print(f"internal={result['internal_source_commit']} export={result['public_export_commit']}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
