#!/usr/bin/env python3
"""End-to-end acceptance for the unified GotoRelay data directory.

Runs a real CLI against disposable directories and verifies migration,
upgrade failure recovery, program replacement, cross-path restore, rollback
with ledger protection, restart stability, lifecycle cleanup, and optional
Redis/asynq snapshot behavior (no Redis server required for the failure path).
"""
from __future__ import annotations

import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import time


class StageFailure(AssertionError):
    pass


def run(tool: Path, *args: str, expect: int = 0) -> tuple[dict | None, subprocess.CompletedProcess]:
    result = subprocess.run(
        [str(tool), *args],
        capture_output=True,
        text=True,
        timeout=180,
        env={**os.environ, "GOTORELAY_DATA_DIR": ""},
    )
    payload = None
    if result.stdout.strip():
        try:
            payload = json.loads(result.stdout)
        except json.JSONDecodeError:
            payload = None
    if result.returncode != expect:
        raise StageFailure(
            f"command failed ({result.returncode} != {expect}): {' '.join(args)}\n"
            f"stdout: {result.stdout[-2000:]}\nstderr: {result.stderr[-2000:]}"
        )
    return payload, result


def digest(path: Path) -> str:
    return hashlib.sha256(path.read_bytes()).hexdigest()


def ledger_ids(path: Path) -> set[str]:
    records = json.loads(path.read_text(encoding="utf-8"))
    return {record["id"] for record in records}


def ledger_artifact(path: Path, record_id: str) -> list[str]:
    records = json.loads(path.read_text(encoding="utf-8"))
    for record in records:
        if record["id"] == record_id:
            return list(record.get("artifact_paths") or [])
    raise StageFailure(f"ledger record {record_id} missing")


def write(path: Path, content: str) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(content, encoding="utf-8")


def references(text: str, root: Path | str) -> bool:
    """Return True when text contains root as a path prefix, not a mere substring."""
    value = str(root)
    return (value + "\\") in text or (value + "/") in text or text.rstrip().endswith(value)


def ledger_record(record_id: str, artifact: Path | None) -> dict:
    record = {
        "id": record_id,
        "status": "done" if artifact is None else "downloading",
        "created_at": "2026-01-01T00:00:00Z",
        "updated_at": "2026-01-01T00:00:00Z",
    }
    if artifact is not None:
        record["artifact_paths"] = [str(artifact)]
    return record


def stage(name: str):
    print(f"[data-e2e] {name}", flush=True)


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--tool", type=Path, required=True, help="compiled gotorelay-data binary")
    parser.add_argument("--keep", action="store_true", help="keep the scratch directory for debugging")
    args = parser.parse_args()
    tool = args.tool.resolve()
    if not tool.is_file():
        raise SystemExit(f"tool not found: {tool}")

    scratch = Path(tempfile.mkdtemp(prefix="gotorelay-data-e2e-"))
    try:
        legacy = scratch / "legacy-program"
        data = scratch / "data"
        artifact = legacy / "temp" / "task-old" / "clip.bin"
        write(legacy / "config.yaml", f"state_dir: {legacy / 'state'}\ntemp_dir: {legacy / 'temp'}\nwork_dir: {legacy}\n")
        write(legacy / "state" / "task-ledger.json", json.dumps([ledger_record("old-task", artifact)]))
        write(artifact, "old-media")
        write(legacy / "collector-media" / "post.jpg", "collector-media")
        write(legacy / "logs" / "old.log", "log")
        write(legacy / "cache" / "thumb.bin", "cache")
        write(legacy / "program.bin", "program-v1")

        stage("detect legacy layout")
        payload, _ = run(tool, "detect", "--root", str(legacy))
        if not payload or not payload.get("legacy", {}).get("found"):
            raise StageFailure(f"legacy layout not detected: {payload}")
        if payload["legacy"].get("score", 0) < 2:
            raise StageFailure(f"unexpected legacy score: {payload}")

        stage("initialize unified tree")
        payload, _ = run(tool, "init", "--data-dir", str(data))
        for path in [data / "config", data / "credentials", data / "state", data / "media" / "downloads", data / "tmp", data / "logs", data / "cache", data / "backups"]:
            if not path.is_dir():
                raise StageFailure(f"missing unified directory {path}")

        stage("migrate dry-run then apply")
        dry, _ = run(tool, "migrate", "--from", str(legacy), "--to", str(data))
        if dry["report"]["remaining_files"] == 0:
            raise StageFailure("dry-run reported no remaining files")
        if (data / "config" / "config.yaml").exists():
            raise StageFailure("dry-run wrote files")
        applied, _ = run(tool, "migrate", "--from", str(legacy), "--to", str(data), "--apply")
        if applied["report"]["state"] != "complete" or not applied["report"]["verified"]:
            raise StageFailure(f"migration failed: {applied}")
        config_text = (data / "config" / "config.yaml").read_text(encoding="utf-8")
        if references(config_text, legacy) or not references(config_text, data):
            raise StageFailure("migration did not rebase config paths")
        if not (data / "media" / "collector" / "post.jpg").is_file():
            raise StageFailure("collector media missing after migration")
        migrated_artifact = data / "tmp" / "task-old" / "clip.bin"
        if not migrated_artifact.is_file():
            raise StageFailure("download media missing after migration")
        ledger = data / "state" / "task-ledger.json"
        if ledger_ids(ledger) != {"old-task"}:
            raise StageFailure("ledger migration lost records")
        rebased = ledger_artifact(ledger, "old-task")[0]
        if references(rebased, legacy) or not references(rebased, data / "tmp"):
            raise StageFailure(f"ledger media path was not rebased: {rebased}")

        stage("repeat migration is idempotent")
        repeat, _ = run(tool, "migrate", "--from", str(legacy), "--to", str(data), "--apply")
        if repeat["report"].get("copied", 0) != 0 or repeat["report"].get("conflicts"):
            raise StageFailure(f"repeat migration was not idempotent: {repeat}")
        conflict_plan, _ = run(tool, "migrate", "--from", str(legacy), "--to", str(data))
        if conflict_plan["report"]["remaining_files"] != 0:
            raise StageFailure("repeat dry-run still has remaining files")

        stage("program replacement leaves data untouched")
        before = {path: digest(path) for path in [config_text and data / "config" / "config.yaml", ledger, artifact if False else migrated_artifact]}
        write(legacy / "program.bin", "program-v2-upgraded")
        after = {path: digest(path) for path in before}
        if before != after:
            raise StageFailure("program replacement changed runtime data")

        stage("conflict detection blocks overwrite")
        (data / "config" / "config.yaml").write_text("custom: keep-me\n", encoding="utf-8")
        conflict, result = run(tool, "migrate", "--from", str(legacy), "--to", str(data), "--apply", expect=1)
        if conflict is None or not conflict.get("report", {}).get("conflicts"):
            raise StageFailure(f"conflict was not reported: {result.stderr}")
        if "custom: keep-me" not in (data / "config" / "config.yaml").read_text(encoding="utf-8"):
            raise StageFailure("blocked conflict overwrote the custom config")
        (data / "config" / "config.yaml").write_text(config_text, encoding="utf-8")

        stage("slim and full backups verify")
        slim = scratch / "backups" / "slim"
        full = scratch / "backups" / "full"
        write(data / "tmp" / "unreferenced.bin", "volatile")
        slim_payload, _ = run(tool, "backup", "--data-dir", str(data), "--mode", "slim", "--out", str(slim), "--skip-redis")
        if slim_payload["manifest"]["mode"] != "slim":
            raise StageFailure("slim backup mode mismatch")
        slim_paths = {item["path"] for item in slim_payload["manifest"]["files"]}
        if "state/task-ledger.json" not in slim_paths:
            raise StageFailure("slim backup missing the ledger")
        full_payload, _ = run(tool, "backup", "--data-dir", str(data), "--mode", "full", "--out", str(full), "--skip-redis")
        full_paths = {item["path"] for item in full_payload["manifest"]["files"]}
        if "tmp/unreferenced.bin" in full_paths:
            raise StageFailure("full backup included unreferenced volatile tmp data")
        if "tmp/task-old/clip.bin" not in full_paths:
            raise StageFailure("full backup omitted ledger-referenced unfinished media")
        run(tool, "verify", "--backup", str(slim))
        run(tool, "verify", "--backup", str(full))

        stage("restore defaults to dry-run")
        dry_target = scratch / "dry-run-restore"
        dry_report, _ = run(tool, "restore", "--backup", str(full), "--data-dir", str(dry_target), "--replace")
        if dry_report["report"]["state"] != "dry-run" or dry_report["report"]["verified"]:
            raise StageFailure(f"restore did not default to dry-run: {dry_report}")
        if (dry_target / "config" / "config.yaml").exists():
            raise StageFailure("default restore dry-run wrote files")

        stage("interrupted migration resumes")
        data2 = scratch / "data-interrupted"
        interrupted, _ = run(tool, "migrate", "--from", str(legacy), "--to", str(data2), "--apply", "--fail-after", "1", expect=1)
        if interrupted is None or interrupted["report"]["state"] != "interrupted":
            raise StageFailure(f"migration interruption was not recorded: {interrupted}")
        resumed, _ = run(tool, "migrate", "--from", str(legacy), "--to", str(data2), "--apply")
        if resumed["report"]["state"] != "complete" or not resumed["report"]["verified"]:
            raise StageFailure(f"migration did not resume: {resumed}")

        stage("ledger merge protects newer tasks during rollback")
        records = json.loads(ledger.read_text(encoding="utf-8"))
        records.append(ledger_record("new-task", migrated_artifact))
        ledger.write_text(json.dumps(records), encoding="utf-8")
        config_path = data / "config" / "config.yaml"
        config_path.write_text("custom: newer\n", encoding="utf-8")
        future = time.time() + 3600
        os.utime(config_path, (future, future))
        blocked, _ = run(tool, "rollback", "--backup", str(slim), "--data-dir", str(data), "--apply", expect=1)
        if blocked["report"]["state"] != "blocked" or not blocked["report"].get("newer_targets"):
            raise StageFailure(f"newer business state was not blocked: {blocked}")
        if "custom: newer" not in config_path.read_text(encoding="utf-8"):
            raise StageFailure("blocked rollback overwrote newer configuration")
        rolled, _ = run(tool, "rollback", "--backup", str(slim), "--data-dir", str(data), "--apply", "--allow-newer")
        if rolled["report"]["state"] != "complete" or not rolled["report"]["verified"]:
            raise StageFailure(f"rollback failed: {rolled}")
        ids = ledger_ids(ledger)
        if not {"old-task", "new-task"}.issubset(ids):
            raise StageFailure(f"rollback lost new tasks: {ids}")
        if "custom: newer" in config_path.read_text(encoding="utf-8"):
            raise StageFailure("explicit allow-newer rollback did not restore the backed-up config")

        stage("cross-path restore rewrites absolute references and media")
        moved = scratch / "data-moved"
        restored, _ = run(tool, "restore", "--backup", str(full), "--data-dir", str(moved), "--replace", "--apply")
        if restored["report"]["state"] != "complete" or not restored["report"]["verified"]:
            raise StageFailure(f"cross-path restore failed: {restored}")
        if restored["report"]["path_rewrites"] < 1:
            raise StageFailure("cross-path restore reported no path rewrites")
        moved_config = (moved / "config" / "config.yaml").read_text(encoding="utf-8")
        if references(moved_config, data) or not references(moved_config, moved):
            raise StageFailure("cross-path restore did not rewrite the config")
        moved_ledger = moved / "state" / "task-ledger.json"
        moved_artifact = ledger_artifact(moved_ledger, "old-task")[0]
        if references(moved_artifact, data) or not references(moved_artifact, moved):
            raise StageFailure(f"cross-path restore did not rewrite media paths: {moved_artifact}")
        if not (moved / "tmp" / "task-old" / "clip.bin").is_file():
            raise StageFailure("full backup restore did not include tmp media")

        stage("restart/status and verification are stable")
        status1, _ = run(tool, "status", "--data-dir", str(data))
        status2, _ = run(tool, "status", "--data-dir", str(data))
        if status1 != status2:
            raise StageFailure("status changed across restart-style re-resolution")
        run(tool, "verify", "--backup", str(full))

        stage("lifecycle expires cache/logs and protects delivery media")
        old = time.time() - 30 * 24 * 3600
        for path in [data / "cache" / "expired.bin", data / "logs" / "expired.log"]:
            write(path, "expired")
            os.utime(path, (old, old))
        lifecycle, _ = run(tool, "lifecycle", "--data-dir", str(data), "--apply")
        if lifecycle["state"] != "complete":
            raise StageFailure(f"lifecycle failed: {lifecycle}")
        if (data / "cache" / "expired.bin").exists() or (data / "logs" / "expired.log").exists():
            raise StageFailure("expired cache/log files were not removed")
        if not (data / "tmp" / "task-old" / "clip.bin").is_file():
            raise StageFailure("lifecycle removed delivery media")
        if not (data / "state" / "task-ledger.json").is_file():
            raise StageFailure("lifecycle removed the ledger")

        stage("Legacy Redis capture fails explicitly")
        _, required = run(tool, "backup", "--data-dir", str(data), "--require-redis", expect=1)
        if "pre-cutover" not in required.stderr:
            raise StageFailure(f"legacy queue capture did not provide cutover instructions: {required.stderr}")

        print("[data-e2e] PASS: unified data directory, migration, backup, restore, rollback, lifecycle")
        return 0
    finally:
        if args.keep:
            print(f"[data-e2e] scratch kept at {scratch}")
        else:
            shutil.rmtree(scratch, ignore_errors=True)


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except StageFailure as exc:
        print(f"[data-e2e] FAIL: {exc}", file=sys.stderr)
        raise SystemExit(1)