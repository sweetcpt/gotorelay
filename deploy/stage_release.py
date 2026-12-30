#!/usr/bin/env python3
"""Stage a checksum-verified Linux/amd64 GotoRelay release from one clean commit."""

from __future__ import annotations

import argparse
import io
from pathlib import Path
import shutil
import subprocess
import tarfile
import tempfile

from release_common import (
    ReleaseError,
    commit_time,
    release_source_mapping,
    require_clean_repo,
    SEMVER_TAG_RE,
    sha256_file,
    validate_go_binary,
    write_checksums,
    write_json,
)


ROOT = Path(__file__).resolve().parents[1]

# Only committed runtime/config-dependency files listed here are eligible for
# the staged payload. Private configuration, state, ledgers, logs and media are
# intentionally absent.
SOURCES = {
    "LICENSE": "LICENSE",
    "services/showroom/upstream/LICENSE": "licenses/SHOWROOM-LICENSE",
    "services/showroom/upstream/NOTICE.md": "licenses/SHOWROOM-NOTICE.md",
    "deploy/upgrade_maintenance.py": "deploy/upgrade_maintenance.py",
    "deploy/release_idle.py": "deploy/release_idle.py",
    "deploy/verify_release.py": "deploy/verify_release.py",
    "deploy/release_common.py": "deploy/release_common.py",
    "deploy/reviewed_production_baseline.json": "deploy/reviewed_production_baseline.json",
    "services/monitor/instagram_pool.py": "monitor/instagram_pool.py",
    "services/monitor/control.py": "monitor/control.py",
    "services/monitor/requirements.txt": "monitor/requirements.txt",
    "services/monitor/requirements-scoped-media.txt": "monitor/requirements-scoped-media.txt",
    "services/monitor/scoped_media.py": "monitor/scoped_media.py",
    "services/monitor/scoped_media_guest.py": "monitor/scoped_media_guest.py",
    "docs/deployment.md": "docs/deployment.md",
    "docs/data-directory.md": "docs/data-directory.md",
    "docs/data-migration.md": "docs/data-migration.md",
    "docs/release-security.md": "docs/release-security.md",
}
BINARY_SPECS = {
    "go/gotobot": "gotobot/cmd/gotobot",
    "go/gotorelay-mcp": "gotorelay/mcp/cmd/gotorelay-mcp",
    "go/gotorelay-data": "gotobot/cmd/gotorelay-data",
}


def _archive_sources(repo: Path, revision: str) -> bytes:
    try:
        return subprocess.check_output(
            [
                "git", "-c", "core.autocrlf=false", "archive", "--format=tar", revision, "--",
                *SOURCES,
            ],
            cwd=repo,
            stderr=subprocess.STDOUT,
        )
    except subprocess.CalledProcessError as exc:
        detail = exc.output.decode("utf-8", "replace") if isinstance(exc.output, bytes) else str(exc.output)
        raise ReleaseError(f"cannot archive release allowlist: {detail.strip()}") from exc


def stage(gotobot_binary: Path, mcp_binary: Path, output: Path, repo: Path = ROOT, data_binary: Path | None = None, release_version: str = "") -> str:
    if not SEMVER_TAG_RE.fullmatch(release_version):
        raise ReleaseError("release version must be a SemVer tag such as v0.3.13")
    repo = repo.resolve(strict=True)
    revision = require_clean_repo(repo)
    binaries = {
        "go/gotobot": validate_go_binary(gotobot_binary, revision, BINARY_SPECS["go/gotobot"]),
        "go/gotorelay-mcp": validate_go_binary(mcp_binary, revision, BINARY_SPECS["go/gotorelay-mcp"]),
    }
    binary_inputs = [("go/gotobot", gotobot_binary), ("go/gotorelay-mcp", mcp_binary)]
    if data_binary is not None:
        binaries["go/gotorelay-data"] = validate_go_binary(data_binary, revision, BINARY_SPECS["go/gotorelay-data"])
        binary_inputs.append(("go/gotorelay-data", data_binary))
    archive = _archive_sources(repo, revision)
    if output.exists():
        raise FileExistsError(output)
    output.parent.mkdir(parents=True, exist_ok=True)

    source_mapping = release_source_mapping(repo, revision)
    release_id = f"gotorelay-{revision[:12]}"
    with tempfile.TemporaryDirectory(dir=output.parent) as scratch:
        release = Path(scratch) / "release"
        release.mkdir()

        for rel, binary in binary_inputs:
            destination = release / rel
            destination.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(binary, destination)
            destination.chmod(0o755)

        staged_sources: dict[str, str] = {}
        with tarfile.open(fileobj=io.BytesIO(archive), mode="r:") as sources:
            for item in sources:
                if item.isdir():
                    continue
                target = SOURCES.get(item.name)
                if target is None or not item.isfile() or item.issym() or item.islnk():
                    raise ReleaseError(f"unexpected release file: {item.name}")
                destination = release / target
                destination.parent.mkdir(parents=True, exist_ok=True)
                with sources.extractfile(item) as source, destination.open("wb") as staged:
                    if source is None:
                        raise ReleaseError(f"cannot read archived source: {item.name}")
                    shutil.copyfileobj(source, staged)
                staged_sources[target] = item.name

        missing = sorted(set(SOURCES.values()) - set(staged_sources))
        if missing:
            raise ReleaseError(f"required runtime sources missing from staged payload: {missing}")

        (release / "COMMIT").write_text(revision + "\n", encoding="ascii", newline="\n")
        runtime_files = [
            {"path": rel, "source": source, "sha256": sha256_file(release / rel)}
            for rel, source in sorted(staged_sources.items())
        ]
        manifest = {
            "schema_version": 1,
            "release_version": release_version,
            "release_id": release_id,
            "build_commit": revision,
            "commit_time": commit_time(repo, revision),
            "platform": {"os": "linux", "arch": "amd64", "cgo": False},
            "source": source_mapping,
            "binaries": binaries,
            "runtime_files": runtime_files,
            "configuration": {
                "policy": "preserve-existing-private-config",
                "migration": "none-implicit",
                "runtime_data": "excluded",
            },
        }
        write_json(release / "MANIFEST.json", manifest)
        provenance = {
            "schema_version": 1,
            "release_version": release_version,
            "release_id": release_id,
            "build_commit": revision,
            "internal_source_commit": source_mapping["internal_source_commit"],
            "public_export_commit": source_mapping["public_export_commit"],
            # A local build cannot authenticate its origin or approve release.
            # GitHub run, artifact and owner gates are checked independently.
            "publishable": False,
            "independent_source": bool(source_mapping["public_export"]),
            "manifest_sha256": sha256_file(release / "MANIFEST.json"),
            "binary_sha256": {name: info["sha256"] for name, info in sorted(binaries.items())},
        }
        write_json(release / "PROVENANCE.json", provenance)
        write_checksums(release)
        output.parent.mkdir(parents=True, exist_ok=True)
        release.replace(output)
    return revision


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--gotobot-binary", "--binary", dest="gotobot_binary", type=Path, required=True,
                        help="Linux/amd64 gotobot binary")
    parser.add_argument("--mcp-binary", type=Path, required=True, help="Linux/amd64 gotorelay-mcp binary")
    parser.add_argument("--data-binary", type=Path, help="optional Linux/amd64 gotorelay-data binary")
    parser.add_argument("--release-version", required=True, help="SemVer release tag, for example v0.3.13")
    parser.add_argument("--output", type=Path, required=True, help="new local output directory")
    parser.add_argument("--repo", type=Path, default=ROOT, help=argparse.SUPPRESS)
    args = parser.parse_args()
    try:
        print(stage(
            args.gotobot_binary.resolve(strict=True),
            args.mcp_binary.resolve(strict=True),
            args.output.resolve(),
            args.repo,
            args.data_binary.resolve(strict=True) if args.data_binary else None,
            args.release_version,
        ))
    except (ReleaseError, FileExistsError, OSError) as exc:
        parser.exit(1, f"stage_release: {exc}\n")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
