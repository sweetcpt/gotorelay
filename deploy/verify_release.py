#!/usr/bin/env python3
"""Verify a staged GotoRelay release without contacting a host."""

from __future__ import annotations

import argparse
from pathlib import Path

from release_common import (
    HEX_COMMIT_RE,
    ReleaseError,
    load_json,
    sha256_file,
    validate_elf_linux_amd64,
    verify_checksums,
)


REQUIRED = {
    "LICENSE",
    "licenses/SHOWROOM-LICENSE",
    "licenses/SHOWROOM-NOTICE.md",
    "deploy/upgrade_maintenance.py",
    "deploy/release_idle.py",
    "deploy/verify_release.py",
    "deploy/release_common.py",
    "deploy/reviewed_production_baseline.json",
    "COMMIT",
    "MANIFEST.json",
    "PROVENANCE.json",
    "go/gotobot",
    "go/gotorelay-mcp",
    "monitor/instagram_pool.py",
    "monitor/control.py",
    "monitor/requirements.txt",
    "monitor/requirements-scoped-media.txt",
    "monitor/scoped_media.py",
    "monitor/scoped_media_guest.py",
    "docs/deployment.md",
    "docs/release-security.md",
}


def verify(root: Path, expected_commit: str | None = None, *, require_data: bool = False) -> dict:
    root = root.resolve(strict=True)
    checksums = verify_checksums(root)
    retired = {"monitor/monitor.py", "showroom/runner.py", "showroom/upload_and_clean.py", "streamlink/recorder.py"}
    if retired.intersection(checksums) or any(key.startswith("showroom/showroom_recorder/") for key in checksums):
        raise ReleaseError("retired Python service in release")
    missing = sorted(REQUIRED - set(checksums))
    if missing:
        raise ReleaseError(f"required release files are missing from checksum manifest: {missing}")

    commit = (root / "COMMIT").read_text(encoding="ascii").strip()
    if not HEX_COMMIT_RE.fullmatch(commit):
        raise ReleaseError(f"invalid COMMIT value: {commit!r}")
    if expected_commit and commit != expected_commit:
        raise ReleaseError(f"release commit {commit} != expected {expected_commit}")

    manifest = load_json(root / "MANIFEST.json")
    provenance = load_json(root / "PROVENANCE.json")
    if manifest.get("schema_version") != 1 or manifest.get("build_commit") != commit:
        raise ReleaseError("MANIFEST.json does not match COMMIT/schema")
    if provenance.get("schema_version") != 1 or provenance.get("build_commit") != commit:
        raise ReleaseError("PROVENANCE.json does not match COMMIT/schema")
    if provenance.get("manifest_sha256") != sha256_file(root / "MANIFEST.json"):
        raise ReleaseError("PROVENANCE.json manifest_sha256 mismatch")
    if manifest.get("platform") != {"arch": "amd64", "cgo": False, "os": "linux"}:
        raise ReleaseError("MANIFEST.json platform must be linux/amd64 with CGO disabled")

    binary_hashes = provenance.get("binary_sha256")
    if not isinstance(binary_hashes, dict):
        raise ReleaseError("PROVENANCE.json binary_sha256 missing")
    binaries = ["go/gotobot", "go/gotorelay-mcp"]
    data_binary = "go/gotorelay-data"
    if require_data or data_binary in checksums or data_binary in binary_hashes:
        if data_binary not in checksums:
            raise ReleaseError(f"required release binary is missing: {data_binary}")
        binaries.append(data_binary)
    for rel in binaries:
        validate_elf_linux_amd64(root / rel)
        if binary_hashes.get(rel) != checksums.get(rel):
            raise ReleaseError(f"provenance binary checksum mismatch: {rel}")
    return {"commit": commit, "release_id": manifest.get("release_id"), "files": len(checksums)}


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("release", type=Path)
    parser.add_argument("--expected-commit")
    parser.add_argument("--require-data", action="store_true")
    args = parser.parse_args()
    try:
        result = verify(args.release, args.expected_commit, require_data=args.require_data)
    except (ReleaseError, OSError) as exc:
        parser.exit(1, f"verify_release: {exc}\n")
    print(f"verified release {result['release_id']} commit={result['commit']} files={result['files']}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
