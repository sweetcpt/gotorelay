#!/usr/bin/env python3
"""Shared helpers for GotoRelay release/export tooling."""

from __future__ import annotations

import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import re
import struct
import subprocess
from typing import Any


class ReleaseError(RuntimeError):
    pass


HEX_COMMIT_RE = re.compile(r"^[0-9a-f]{40,64}$")
SHA256_RE = re.compile(r"^[0-9a-f]{64}$")
SEMVER_TAG_RE = re.compile(r"^v(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)$")


def run_git(repo: Path, *args: str, text: bool = True) -> str | bytes:
    try:
        return subprocess.check_output(
            ["git", *args], cwd=repo, text=text, stderr=subprocess.STDOUT
        )
    except subprocess.CalledProcessError as exc:
        output = exc.output.decode("utf-8", "replace") if isinstance(exc.output, bytes) else exc.output
        raise ReleaseError(f"git {' '.join(args)} failed: {(output or '').strip()}") from exc


def require_clean_repo(repo: Path) -> str:
    repo = repo.resolve(strict=True)
    revision = str(run_git(repo, "rev-parse", "HEAD")).strip()
    if not HEX_COMMIT_RE.fullmatch(revision):
        raise ReleaseError(f"unexpected git commit id: {revision!r}")
    status = str(run_git(repo, "status", "--porcelain=v1", "--untracked-files=all")).strip()
    if status:
        paths = [line[3:] if len(line) > 3 else line for line in status.splitlines()[:8]]
        more = " ..." if len(status.splitlines()) > 8 else ""
        raise ReleaseError("release source must be a clean checkout; changed paths: " + ", ".join(paths) + more)
    return revision


def commit_time(repo: Path, revision: str) -> str:
    return str(run_git(repo, "show", "-s", "--format=%cI", revision)).strip()


def sha256_file(path: Path) -> str:
    with path.open("rb") as source:
        return hashlib.file_digest(source, "sha256").hexdigest()


def sha256_bytes(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def write_json(path: Path, value: Any) -> None:
    path.write_text(json.dumps(value, indent=2, sort_keys=True) + "\n", encoding="utf-8", newline="\n")


def load_json(path: Path) -> Any:
    try:
        return json.loads(path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        raise ReleaseError(f"invalid JSON {path}: {exc}") from exc


def safe_release_path(raw: str) -> PurePosixPath:
    if not raw or "\\" in raw or "\x00" in raw:
        raise ReleaseError(f"invalid release path: {raw!r}")
    path = PurePosixPath(raw)
    if path.is_absolute() or any(part in {"", ".", ".."} for part in path.parts):
        raise ReleaseError(f"unsafe release path: {raw!r}")
    return path


def parse_go_build_info(binary: Path) -> dict[str, Any]:
    try:
        output = subprocess.check_output(["go", "version", "-m", str(binary)], text=True, stderr=subprocess.STDOUT)
    except (OSError, subprocess.CalledProcessError) as exc:
        detail = getattr(exc, "output", "") or str(exc)
        raise ReleaseError(f"cannot inspect Go binary {binary}: {str(detail).strip()}") from exc
    info: dict[str, Any] = {"settings": {}}
    for line in output.splitlines()[1:]:
        line = line.strip()
        if not line:
            continue
        fields = line.split("\t")
        if len(fields) >= 2 and fields[0] == "go":
            info["go_version"] = fields[1]
        elif len(fields) >= 2 and fields[0] == "path":
            info["path"] = fields[1]
        elif len(fields) >= 3 and fields[0] == "mod":
            info["module"] = {"path": fields[1], "version": fields[2]}
        elif len(fields) >= 2 and fields[0] == "build" and "=" in fields[1]:
            key, value = fields[1].split("=", 1)
            info["settings"][key] = value
    return info


def validate_go_binary(binary: Path, revision: str, command_path: str) -> dict[str, Any]:
    info = parse_go_build_info(binary)
    settings = info.get("settings", {})
    expected = {
        "vcs.revision": revision,
        "vcs.modified": "false",
        "GOOS": "linux",
        "GOARCH": "amd64",
    }
    failures = [f"{key}={settings.get(key)!r}" for key, value in expected.items() if settings.get(key) != value]
    if info.get("path") != command_path:
        failures.append(f"path={info.get('path')!r}")
    if failures:
        raise ReleaseError(
            f"{binary} is not a clean Linux/amd64 build of {command_path} at {revision}: " + ", ".join(failures)
        )
    return {
        "command_path": command_path,
        "go_version": info.get("go_version", "unknown"),
        "module": info.get("module", {}),
        "goos": "linux",
        "goarch": "amd64",
        "vcs_revision": revision,
        "vcs_modified": False,
        "sha256": sha256_file(binary),
    }


def validate_elf_linux_amd64(path: Path) -> None:
    try:
        header = path.read_bytes()[:64]
    except OSError as exc:
        raise ReleaseError(f"cannot read binary {path}: {exc}") from exc
    if len(header) < 20 or header[:4] != b"\x7fELF":
        raise ReleaseError(f"not an ELF binary: {path}")
    if header[4] != 2 or header[5] != 1:
        raise ReleaseError(f"expected 64-bit little-endian ELF: {path}")
    if struct.unpack_from("<H", header, 18)[0] != 62:
        raise ReleaseError(f"expected x86_64 ELF: {path}")


def write_checksums(root: Path) -> None:
    checksum_path = root / "SHA256SUMS"
    with checksum_path.open("w", encoding="ascii", newline="\n") as manifest:
        for path in sorted(root.rglob("*")):
            if path.is_symlink():
                raise ReleaseError(f"release may not contain symlinks: {path.relative_to(root)}")
            if path.is_file() and path != checksum_path:
                rel = path.relative_to(root).as_posix()
                safe_release_path(rel)
                manifest.write(f"{sha256_file(path)}  {rel}\n")


def read_checksums(root: Path) -> dict[str, str]:
    checksum_path = root / "SHA256SUMS"
    if not checksum_path.is_file() or checksum_path.is_symlink():
        raise ReleaseError("release is missing regular SHA256SUMS")
    result: dict[str, str] = {}
    for number, line in enumerate(checksum_path.read_text(encoding="ascii").splitlines(), 1):
        match = re.fullmatch(r"([0-9a-f]{64})  ([^\r\n]+)", line)
        if not match:
            raise ReleaseError(f"invalid SHA256SUMS line {number}")
        digest, raw = match.groups()
        path = safe_release_path(raw).as_posix()
        if path == "SHA256SUMS" or path in result:
            raise ReleaseError(f"duplicate/recursive checksum entry: {path}")
        result[path] = digest
    if not result:
        raise ReleaseError("SHA256SUMS is empty")
    return result


def verify_checksums(root: Path) -> dict[str, str]:
    expected = read_checksums(root)
    checksum_path = root / "SHA256SUMS"
    actual_files: set[str] = set()
    for path in root.rglob("*"):
        if path.is_symlink():
            raise ReleaseError(f"release may not contain symlinks: {path.relative_to(root)}")
        if path.is_file() and path != checksum_path:
            actual_files.add(path.relative_to(root).as_posix())
    if actual_files != set(expected):
        missing = sorted(set(expected) - actual_files)
        extra = sorted(actual_files - set(expected))
        raise ReleaseError(f"release file set differs from SHA256SUMS; missing={missing} extra={extra}")
    for raw, digest in expected.items():
        path = root.joinpath(*PurePosixPath(raw).parts)
        if sha256_file(path) != digest:
            raise ReleaseError(f"checksum mismatch: {raw}")
    return expected


def committed_file(repo: Path, revision: str, rel: str) -> bytes | None:
    safe_release_path(rel)
    try:
        return subprocess.check_output(
            ["git", "show", f"{revision}:{rel}"], cwd=repo, stderr=subprocess.DEVNULL
        )
    except subprocess.CalledProcessError:
        return None


def release_source_mapping(repo: Path, revision: str) -> dict[str, Any]:
    raw = committed_file(repo, revision, "RELEASE_SOURCE.json")
    if raw is None:
        return {
            "public_export": False,
            "internal_source_commit": revision,
            "public_export_commit": None,
        }
    try:
        value = json.loads(raw.decode("utf-8"))
    except (UnicodeDecodeError, json.JSONDecodeError) as exc:
        raise ReleaseError(f"invalid committed RELEASE_SOURCE.json: {exc}") from exc
    internal = value.get("internal_source_commit")
    if value.get("schema_version") != 1 or not isinstance(internal, str) or not HEX_COMMIT_RE.fullmatch(internal):
        raise ReleaseError("RELEASE_SOURCE.json has invalid schema/internal_source_commit")
    return {
        "public_export": True,
        "internal_source_commit": internal,
        "public_export_commit": revision,
    }
