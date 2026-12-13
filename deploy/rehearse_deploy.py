#!/usr/bin/env python3
"""Dry-run or rehearse code-only install/rollback inside a disposable root."""

from __future__ import annotations

import argparse
from pathlib import Path
import shutil
import tempfile

from release_common import ReleaseError, sha256_file
from verify_release import verify


MARKER = ".gotorelay-disposable"
INSTALL_MAP = {
    "MANIFEST.json": "opt/gotorelay/MANIFEST.json",
    "PROVENANCE.json": "opt/gotorelay/PROVENANCE.json",
    "COMMIT": "opt/gotorelay/COMMIT",
    "go/gotobot": "opt/gotorelay/gotobot",
    "go/gotorelay-mcp": "opt/gotorelay/gotorelay-mcp",
    "monitor/instagram_pool.py": "opt/gotorelay/monitor/instagram_pool.py",
    "monitor/control.py": "opt/gotorelay/monitor/control.py",
    "monitor/requirements.txt": "opt/gotorelay/monitor/requirements.txt",
    "monitor/requirements-scoped-media.txt": "opt/gotorelay/monitor/requirements-scoped-media.txt",
    "monitor/scoped_media.py": "opt/gotorelay/monitor/scoped_media.py",
    "monitor/scoped_media_guest.py": "opt/gotorelay/monitor/scoped_media_guest.py",
}


def _assert_disposable(root: Path) -> Path:
    root = root.resolve(strict=True)
    if root == Path(root.anchor) or not (root / MARKER).is_file() or (root / MARKER).is_symlink():
        raise ReleaseError(f"execute mode requires a disposable root containing {MARKER}")
    return root


def safe_destination(root: Path, relative: str) -> Path:
    dst = root / relative
    for part in (dst, *dst.parents):
        if part == root:
            break
        if part.is_symlink():
            raise ReleaseError("disposable destination contains a symlink")
    if not dst.resolve().is_relative_to(root.resolve()):
        raise ReleaseError("disposable destination escaped root")
    return dst


def plan(release: Path, root: Path) -> list[dict]:
    verified = verify(release)
    operations = []
    install_map = INSTALL_MAP.copy()
    if (release / "go/gotorelay-data").is_file():
        install_map["go/gotorelay-data"] = "opt/gotorelay/gotorelay-data"
    for source, target in install_map.items():
        src = release / source
        dst = safe_destination(root, target)
        operations.append({
            "source": source,
            "target": target,
            "candidate_sha256": sha256_file(src),
            "current_sha256": sha256_file(dst) if dst.is_file() else None,
        })
    print(f"DRY-RUN release={verified['release_id']} commit={verified['commit']} root={root}")
    for op in operations:
        print(f"  {op['source']} -> {op['target']} current={op['current_sha256'] or 'missing'} candidate={op['candidate_sha256']}")
    print("  runtime data/config/ledgers/media: preserved")
    print("  service stop/start: outside this disposable rehearsal")
    return operations


def rehearse(release: Path, root: Path, fail_after_install: bool = False) -> str:
    root = _assert_disposable(root)
    operations = plan(release, root)
    backup_root = safe_destination(root, "var/backups/gotorelay-rehearsal")
    backup_root.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(dir=backup_root) as backup_name:
        backup = Path(backup_name)
        prior: dict[str, bool] = {}
        try:
            for op in operations:
                target = safe_destination(root, op["target"])
                prior[op["target"]] = target.is_file()
                if target.is_file():
                    saved = backup / op["target"]
                    saved.parent.mkdir(parents=True, exist_ok=True)
                    shutil.copy2(target, saved)
                target.parent.mkdir(parents=True, exist_ok=True)
                replacement = target.with_name(target.name + ".candidate")
                if replacement.exists() or replacement.is_symlink():
                    raise ReleaseError("unexpected pre-existing candidate file")
                shutil.copy2(release / op["source"], replacement)
                replacement.replace(target)
                if sha256_file(target) != op["candidate_sha256"]:
                    raise ReleaseError(f"installed checksum mismatch: {op['target']}")
            if fail_after_install:
                raise ReleaseError("injected post-install failure")
            print("REHEARSAL PASS: candidate installed in disposable root")
            return "installed"
        except Exception:
            for op in reversed(operations):
                target = safe_destination(root, op["target"])
                saved = backup / op["target"]
                if op["target"] not in prior:
                    continue
                if prior[op["target"]]:
                    target.parent.mkdir(parents=True, exist_ok=True)
                    shutil.copy2(saved, target)
                elif target.exists():
                    target.unlink()
            print("ROLLBACK PASS: disposable root restored after failure")
            raise


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--release", type=Path, required=True)
    parser.add_argument("--root", type=Path, required=True)
    parser.add_argument("--execute-disposable", action="store_true")
    parser.add_argument("--inject-failure", action="store_true", help=argparse.SUPPRESS)
    args = parser.parse_args()
    try:
        if args.execute_disposable:
            rehearse(args.release.resolve(strict=True), args.root, args.inject_failure)
        else:
            plan(args.release.resolve(strict=True), args.root.resolve(strict=True))
    except (ReleaseError, OSError) as exc:
        parser.exit(1, f"rehearse_deploy: {exc}\n")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
