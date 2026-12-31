#!/usr/bin/env python3
"""Upgrade the existing VPS during an explicitly prepared maintenance window.

The operator must first safely stop idol-monitor and pause the showroom upload
timer, waiting for active uploads and Streamlink recordings to finish. The
script never stops an active recorder, overwrites state, or retries deliveries.
Without --apply it only checks prerequisites and the release files.
"""
from __future__ import annotations

import argparse
from contextlib import closing
import hashlib
import json
import math
import os
from pathlib import Path, PurePosixPath
import shutil
import sqlite3
import stat
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request
import uuid

sys.path.insert(0, str(Path(__file__).resolve().parent))
from release_idle import require_drained, require_cutover_safe, require_rollback_compatible, LedgerUnsafe
from verify_release import verify


FILES = {
    "go/gotobot": "opt/tg-bot-go/tgbot",
    "go/gotorelay-mcp": "opt/tg-bot-go/gotorelay-mcp",
    "monitor/instagram_pool.py": "opt/idol-monitor/instagram_pool.py",
    "monitor/control.py": "opt/idol-monitor/control.py",
    "monitor/scoped_media.py": "opt/idol-monitor/scoped_media.py",
    "monitor/scoped_media_guest.py": "opt/idol-monitor/scoped_media_guest.py",
}
RELEASE_METADATA = {
    name: f"opt/tg-bot-go/{name}"
    for name in ("MANIFEST.json", "PROVENANCE.json", "COMMIT")
}
LEDGER = "opt/tg-bot-go/state/task-ledger.json"
DEFAULT_DATA_DIR = "opt/tg-bot-go"
# Verified against GitHub Release v0.2.7 (Actions run 46560643698, commit f9df7d7f) and the current VPS component hashes.
BASELINE_SHA256 = "8a5ee260db2479fadc4e17959339c3a6a01d0e01644c4d43760e9ec11fb236d3"
TRUSTED_COMPONENT_SHA256 = {
    "opt/tg-bot-go/tgbot": BASELINE_SHA256,
    "opt/tg-bot-go/gotorelay-mcp": "e30e0533a406f2052c155f2d41200e5bdb39d5a7bb3aad58393f8ad418d84fd5",
    "opt/tg-bot-go/gotorelay-data": "5eed93c20f83dfbbb27c0657f4e31a0f851bcc02f209450c68f68e1bc94f1f9b",
    "opt/idol-monitor/instagram_pool.py": "d5a7c9385154e62538dd39f4f3db2a343ba2ddfd47ba30ab53a187c75c1f84bf",
    "opt/idol-monitor/control.py": "ddb3a2c7eb34854a60c514d581e57da51c89a83b3929557f127574e0042c3e55",
    "opt/idol-monitor/scoped_media.py": "2055d0b2cd6e518e18059ea5931e36d1e7a1a52ec8158719ffedbd0dacaf9916",
    "opt/idol-monitor/scoped_media_guest.py": "9fe668a8fcc2b22bb5ffbc80808563087b814c80115cd1b252d13665c7774e8c",
}
OPTIONAL_MCP_UNIT = "gotorelay-mcp.service"
PRODUCERS = ("idol-monitor.service", "showroom-upload.timer", "showroom-upload.service",
             "showroom-recorder.service", "streamlink-recorder.service", OPTIONAL_MCP_UNIT)
RESUME_ENABLED_UNITS = (OPTIONAL_MCP_UNIT,)
CONFIGS = ("opt/tg-bot-go/config.yaml", "opt/idol-monitor/config.yaml")
STATE_EVIDENCE_FILES = ("task-ledger.json",)
REVIEWED_BASELINE = json.loads((Path(__file__).resolve().parent / "reviewed_production_baseline.json").read_text(encoding="utf-8"))


def verify_cutover_baseline(root, services):
    baseline = REVIEWED_BASELINE
    for rel, sha in baseline["components"].items():
        path = destination(root, rel)
        if not path.is_file() or digest(path) != sha:
            raise UpgradeError("reviewed baseline mismatch: " + rel)
        if rel == FILES["go/gotobot"]:
            info = subprocess.run(["go", "version", "-m", str(path)], check=True,
                                  capture_output=True, text=True, timeout=15).stdout
            version = subprocess.run(["go", "version", str(path)], check=True,
                                     capture_output=True, text=True, timeout=15).stdout.strip()
            settings = {line.strip() for line in info.splitlines()[1:]}
            required = {
                "build\tGOOS=" + baseline["build"]["goos"],
                "build\tGOARCH=" + baseline["build"]["goarch"],
                "build\tCGO_ENABLED=" + baseline["build"]["cgo_enabled"],
                "build\tvcs.modified=" + baseline["build"]["vcs_modified"],
                "build\tvcs.revision=" + baseline["build"]["vcs_revision"],
                "build\tvcs.time=" + baseline["build"]["vcs_time"],
            }
            if baseline["build"]["go_version"] not in version or not required <= settings:
                raise UpgradeError("reviewed build provenance mismatch: " + rel)
    if services.running_hash() != baseline["components"][FILES["go/gotobot"]]:
        raise UpgradeError("running executable differs from reviewed baseline")


def sqlite_present(root, data_rel):
    return any(destination(root, data_rel + "/state/gotorelay.db" + suffix).exists()
               for suffix in ("", "-wal", "-shm"))


def sqlite_runtime_snapshot(database: Path) -> dict:
    """Read and validate the active SQLite ledger without changing it."""
    if database.is_symlink() or not database.is_file():
        raise UpgradeError("SQLite runtime database is unavailable or unsafe")
    uri = database.resolve(strict=True).as_uri() + "?mode=ro"
    try:
        with closing(sqlite3.connect(uri, uri=True, timeout=10)) as conn:
            conn.execute("PRAGMA query_only=ON")
            conn.execute("BEGIN")
            check = [row[0] for row in conn.execute("PRAGMA integrity_check")]
            if check != ["ok"]:
                raise UpgradeError("SQLite integrity_check failed")
            tables = {row[0] for row in conn.execute(
                "SELECT name FROM sqlite_master WHERE type='table'")}
            if conn.execute("PRAGMA foreign_key_check").fetchone():
                raise UpgradeError("SQLite foreign key check failed")
            required = {"tasks", "task_deliveries", "recording_sessions", "task_artifacts",
                        "legacy_sources", "legacy_records", "legacy_projections"}
            if not required.issubset(tables):
                raise UpgradeError("SQLite runtime schema is missing required tables")

            task_status = dict(conn.execute("SELECT status,count(*) FROM tasks GROUP BY status"))
            queue_states = dict(conn.execute("SELECT queue_state,count(*) FROM tasks GROUP BY queue_state"))
            delivery_status = dict(conn.execute("SELECT status,count(*) FROM task_deliveries GROUP BY status"))
            recording_states = dict(conn.execute("SELECT state,count(*) FROM recording_sessions GROUP BY state"))

            if set(task_status) - {"cleaned", "delivered", "failed", "partial_uncertain", "canceled"}:
                raise UpgradeError("SQLite has unsettled or unknown task statuses")
            if set(queue_states) - {"", "completed", "blocked"}:
                raise UpgradeError("SQLite has unsettled queue work")
            settled_delivery = {"failed", "succeeded", "uncertain", "skipped",
                                "unselected", "unconfigured", "abandoned"}
            if set(delivery_status) - settled_delivery - {"pending"}:
                raise UpgradeError("SQLite has unsettled delivery receipts")
            historical_pending = 0
            if "pending" in delivery_status:
                # Historical residue: a terminal failed task without an active lease
                # can leave a pending receipt behind (e.g. an old failed GET task).
                # Record it as a non-blocking hint; pending receipts on live work
                # (running/queued/blocked, leased, or non-failed) still block.
                # LEFT JOIN so a pending delivery with no owning task (t.id IS NULL)
                # is still treated as blocking instead of slipping through the join.
                blocking = conn.execute(
                    "SELECT 1 FROM task_deliveries d LEFT JOIN tasks t ON t.id=d.task_id "
                    "WHERE d.status='pending' AND (t.id IS NULL OR NOT (t.status='failed' "
                    "AND t.queue_lease_until=0 AND COALESCE(t.queue_state,'') "
                    "NOT IN ('running','queued','blocked'))) LIMIT 1").fetchone()
                if blocking:
                    raise UpgradeError("SQLite has unsettled delivery receipts")
                historical_pending = conn.execute(
                    "SELECT count(*) FROM task_deliveries d JOIN tasks t ON t.id=d.task_id "
                    "WHERE d.status='pending' AND t.status='failed' AND t.queue_lease_until=0 "
                    "AND COALESCE(t.queue_state,'') NOT IN ('running','queued','blocked')"
                ).fetchone()[0]
                if historical_pending:
                    print("NOTE: %d historical pending delivery row(s) belong to terminal "
                          "failed tasks with no active lease; treating as non-blocking "
                          "residue and leaving untouched." % historical_pending,
                          file=sys.stderr)
            if set(recording_states) - {"submitted", "interrupted"}:
                raise UpgradeError("SQLite has an active or unknown recording session")

            if conn.execute("""
                SELECT 1 FROM tasks t WHERE queue_lease_until != 0 OR
                (queue_state='blocked' AND status!='cleaned' AND (status!='partial_uncertain' OR NOT EXISTS
                (SELECT 1 FROM task_deliveries d WHERE d.task_id=t.id AND d.status='uncertain')))
                LIMIT 1""").fetchone():
                raise UpgradeError("SQLite has unproven blocked work or an outstanding lease")
            # Only a finished, fully receipted cleanup may retain a stale blocked label.
            # Keep the original queue and receipt evidence intact.
            if conn.execute("SELECT 1 FROM tasks WHERE queue_state='blocked' AND status='cleaned' LIMIT 1").fetchone():
                if conn.execute("""
                    SELECT 1 FROM tasks t WHERE queue_state='blocked' AND status='cleaned' AND (
                        COALESCE(queue_finished_at,0)<=0
                        OR NOT EXISTS (SELECT 1 FROM task_deliveries d WHERE d.task_id=t.id)
                        OR EXISTS (SELECT 1 FROM task_deliveries d WHERE d.task_id=t.id
                                   AND (d.status IS NOT 'succeeded' OR COALESCE(d.receipt_at,0)<=0))
                        OR NOT EXISTS (SELECT 1 FROM task_artifacts a WHERE a.task_id=t.id)
                        OR EXISTS (SELECT 1 FROM task_artifacts a WHERE a.task_id=t.id
                                   AND (a.artifact_state IS NOT 'deleted' OR a.managed_by_bot IS NOT 1
                                        OR a.cleanup_claimed_at IS NOT 0))
                    ) LIMIT 1""").fetchone():
                    raise UpgradeError("SQLite has unproven blocked work after cleanup")
            if conn.execute("SELECT 1 FROM task_artifacts WHERE cleanup_claimed_at>0 AND cleaned_at=0 LIMIT 1").fetchone():
                raise UpgradeError("SQLite has active cleanup")
            if conn.execute("SELECT 1 FROM task_deliveries d WHERE NOT EXISTS (SELECT 1 FROM tasks t WHERE t.id=d.task_id) LIMIT 1").fetchone():
                raise UpgradeError("SQLite has orphaned delivery evidence")
            artifact_cols = {row[1] for row in conn.execute("PRAGMA table_info(task_artifacts)")}
            if "task_id" in artifact_cols and conn.execute(
                    "SELECT 1 FROM task_artifacts a WHERE NOT EXISTS (SELECT 1 FROM tasks t WHERE t.id=a.task_id) LIMIT 1").fetchone():
                raise UpgradeError("SQLite has orphaned artifact reference")
            delivery_cols = {row[1] for row in conn.execute("PRAGMA table_info(task_deliveries)")}
            if {"target_type", "receipt_at", "external_id", "external_url", "remote_state"}.issubset(delivery_cols):
                if conn.execute("""
                    SELECT 1 FROM task_deliveries d
                    WHERE d.status='succeeded' AND (
                        d.receipt_at<=0
                        OR d.target_type NOT IN ('telegram','bilibili','acfun','openlist','qq')
                        OR (d.target_type IN ('bilibili','acfun','openlist') AND length(trim(d.external_id))=0)
                        OR (d.target_type='openlist' AND trim(d.remote_state)<>'verified' AND trim(d.remote_state)<>'verified:range_sample' AND substr(trim(d.remote_state),1,13)<>'verified:hash')
                        OR (d.target_type='bilibili' AND (d.remote_state NOT IN ('0','1','-1','-6','-7','-8','-9','-10','-13','-15','-30','-40') OR length(d.external_id)<>12 OR substr(d.external_id,1,2)<>'BV' OR substr(d.external_id,3) GLOB '*[^A-Za-z0-9]*' OR d.external_url<>'https://www.bilibili.com/video/'||d.external_id))
                        OR (d.target_type='acfun' AND (substr(d.external_id,1,2)<>'AC' OR length(d.external_id)<=2 OR substr(d.external_id,3) GLOB '*[^0-9]*'))
                    ) LIMIT 1""").fetchone():
                    raise UpgradeError("SQLite has unverified succeeded delivery receipt")
            if "collector_replay_runs" in tables and conn.execute(
                    "SELECT 1 FROM collector_replay_runs WHERE status NOT IN ('completed','failed','attention') LIMIT 1").fetchone():
                raise UpgradeError("SQLite has an active or unknown replay")
            if "collector_replay_messages" in tables and conn.execute(
                    """SELECT 1 FROM collector_replay_messages m
                    WHERE m.status='sending' AND NOT EXISTS (
                        SELECT 1 FROM collector_replay_runs r WHERE r.id=m.replay_id
                        AND r.status='attention' AND r.last_error='uncertain_delivery'
                        AND m.updated_at>0 AND r.updated_at>=m.updated_at
                    ) LIMIT 1""").fetchone():
                raise UpgradeError("SQLite has a replay send in progress")
            sources = {}
            for kind, sha, count, projected, n, actual in conn.execute("""
                SELECT s.source_kind,s.sha256,s.record_count,p.sha256,p.record_count,
                  (SELECT count(*) FROM legacy_records r WHERE r.source_kind=s.source_kind)
                FROM legacy_sources s LEFT JOIN legacy_projections p USING(source_kind)"""):
                if (sha != projected or count != n or count != actual or not isinstance(sha, str)
                        or len(sha) != 64 or any(c not in "0123456789abcdef" for c in sha)):
                    raise UpgradeError("SQLite migration evidence mismatch")
                sources[kind] = sha
            if conn.execute("""SELECT source_kind FROM legacy_records UNION SELECT source_kind
                    FROM legacy_projections EXCEPT SELECT source_kind FROM legacy_sources""").fetchone():
                raise UpgradeError("orphaned migration evidence")
            schema = list(conn.execute(
                "SELECT type,name,tbl_name,COALESCE(sql,'') FROM sqlite_master "
                "WHERE name NOT LIKE 'sqlite_%' ORDER BY type,name"))
            schema_bytes = json.dumps(schema, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
            schema_sha = hashlib.sha256(schema_bytes).hexdigest()
            dump_sha = hashlib.sha256()
            protected = hashlib.sha256(schema_bytes)
            # Cache refreshes can occur after startup. Audit all durable business
            # rows, including complete receipts, without loading a table into RAM.
            volatile = {"collector_replay_cache", "collector_replay_meta", "collector_state", "telegram_peers"}
            for name in sorted(tables - volatile - {"sqlite_sequence"}):
                table = '"' + name.replace('"', '""') + '"'
                protected.update(table.encode())
                for row in conn.execute("SELECT * FROM " + table + " ORDER BY rowid"):
                    protected.update(hashlib.sha256(repr(row).encode()).digest())
            for line in conn.iterdump():
                dump_sha.update(line.encode("utf-8"))
                dump_sha.update(b"\n")
            return {
                "database_sha256": dump_sha.hexdigest(),
                "business_sha256": protected.hexdigest(),
                "legacy_sources": sources,
                "schema_sha256": schema_sha,
                "tasks": task_status,
                "queue_states": queue_states,
                "deliveries": delivery_status,
                "historical_pending_deliveries": historical_pending,
                "recording_sessions": recording_states,
            }
    except sqlite3.Error as exc:
        raise UpgradeError("SQLite runtime database could not be read safely") from exc


def _backup_sqlite_database(source: Path, target: Path) -> str:
    if target.exists() or target.is_symlink() or source.is_symlink() or not source.is_file():
        raise UpgradeError("SQLite backup source is unavailable or unsafe")
    target.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    uri = source.resolve(strict=True).as_uri() + "?mode=ro"
    fd, tmp_name = tempfile.mkstemp(prefix=".gotorelay-db-", dir=target.parent)
    os.close(fd)
    tmp = Path(tmp_name)
    try:
        try:
            with closing(sqlite3.connect(uri, uri=True, timeout=10)) as src, closing(sqlite3.connect(tmp)) as dst:
                src.backup(dst)
                result = [row[0] for row in dst.execute("PRAGMA integrity_check")]
                if result != ["ok"]:
                    raise UpgradeError("SQLite backup integrity_check failed")
                if dst.execute("PRAGMA foreign_key_check").fetchone():
                    raise UpgradeError("SQLite backup foreign_key_check failed")
        except sqlite3.Error as exc:
            raise UpgradeError("SQLite runtime database backup failed") from exc
        source_info = source.stat()
        os.chmod(tmp, source_info.st_mode & 0o777)
        if hasattr(os, "chown"):
            os.chown(tmp, source_info.st_uid, source_info.st_gid)
        os.replace(tmp, target)
    finally:
        if tmp.exists():
            tmp.unlink()
    return digest(target)


def cooldown_source(root, data_rel):
    old = destination(root, "opt/showroom-recorder/config/bilibili_cooldown.json")
    new = destination(root, data_rel + "/state/bilibili_cooldown.json")
    source = None
    if old.exists():
        if not old.is_file() or (new.exists() and digest(old) != digest(new)):
            raise UpgradeError("conflicting Bilibili cooldown state; reconcile before cutover")
        source = old
    elif new.exists():
        source = new
    if source is None:
        return None
    try:
        state = json.loads(source.read_text(encoding="utf-8"))
    except (OSError, UnicodeError, json.JSONDecodeError) as exc:
        raise UpgradeError("Bilibili cooldown state is unreadable; cutover blocked") from exc
    if not isinstance(state, dict):
        raise UpgradeError("Bilibili cooldown state must be an object")
    until, level, last = state.get("until"), state.get("level"), state.get("last")
    if (isinstance(until, bool) or not isinstance(until, (int, float))
            or not math.isfinite(until) or until < 0
            or type(level) is not int or level < 0
            or isinstance(last, bool) or not isinstance(last, (int, float))
            or not math.isfinite(last) or last < 0
            or (level == 0 and (until != 0 or last != 0))
            or (level > 0 and (last <= 0 or until < last))):
        raise UpgradeError("Bilibili cooldown state has invalid until/level/last fields")
    return source


class UpgradeError(RuntimeError):
    pass


def digest(path: Path) -> str:
    with path.open("rb") as source:
        return hashlib.file_digest(source, "sha256").hexdigest()


def destination(root: Path, relative: str) -> Path:
    path = root / relative
    for part in (path, *path.parents):
        if part == root:
            break
        if part.is_symlink():
            raise UpgradeError("a deployment path is a symlink")
    if not path.resolve().is_relative_to(root):
        raise UpgradeError("a deployment path escapes the target root")
    return path


def data_relative(root: Path, data_dir: Path | None) -> str:
    """Return the data directory relative to the deployment root.

    Without --data-dir the historical /opt/tg-bot-go layout is used unchanged.
    """
    if data_dir is None:
        return DEFAULT_DATA_DIR
    resolved = data_dir.resolve()
    base = root.resolve()
    if not resolved.is_relative_to(base) or resolved == base:
        raise UpgradeError("data directory escapes the target root")
    return resolved.relative_to(base).as_posix()


def config_relatives(root: Path, data_rel: str) -> tuple[str, ...]:
    base = root / data_rel
    candidates = [
        base / "config" / "config.yaml",
        base / "config.yaml",
        base / "monitor" / "config.yaml",
        root / "opt" / "idol-monitor" / "config.yaml",
    ]
    found = []
    for candidate in candidates:
        if candidate.is_file():
            relative = candidate.relative_to(root).as_posix()
            if relative not in found:
                found.append(relative)
    if not found:
        raise UpgradeError("an existing configuration file is missing")
    return tuple(found)


def files_for_release(release: Path) -> dict[str, str]:
    files = dict(FILES)
    optional = release / "go/gotorelay-data"
    if optional.is_file():
        files["go/gotorelay-data"] = "opt/tg-bot-go/gotorelay-data"
    return files | RELEASE_METADATA


def _require_root_or_disposable(root: Path) -> None:
    if root != Path(root.anchor):
        marker = root / ".gotorelay-disposable"
        if marker.is_symlink() or not marker.is_file():
            raise UpgradeError("non-production root requires disposable marker")
    elif os.name != "posix" or os.geteuid() != 0:
        raise UpgradeError("production upgrade requires root")


def _load_accounts_for_rollback(root: Path, data_dir: Path | None = None) -> tuple[dict, str]:
    data_rel = data_relative(root, data_dir)
    path = destination(root, data_rel + "/state/ops-accounts.json")
    if not path.exists():
        return {"room_rules": {}}, ""
    if not path.is_file():
        raise UpgradeError("account rules path is not a regular file")
    data = path.read_bytes()
    return json.loads(data), hashlib.sha256(data).hexdigest()


def _pool_files(root, data_rel, sources):
    """Return the detached legacy file and any Go-configured pool state."""
    try:
        import yaml
    except ImportError:
        raise UpgradeError("install python3-yaml for the maintenance interpreter before draining services") from None
    base = destination(root, data_rel)
    configs = [p for p in (base / "config/config.yaml", base / "config.yaml") if p.is_file()]
    if len(configs) != 1:
        raise UpgradeError("expected one unambiguous Go config")
    try:
        config = yaml.safe_load(destination(root, configs[0].relative_to(root).as_posix()).read_text(encoding="utf-8"))
    except yaml.YAMLError:
        raise UpgradeError("invalid Go configuration") from None
    if not isinstance(config, dict):
        raise UpgradeError("invalid Go configuration")
    default = destination(root, data_rel + "/state/instagram-pool-state.json")
    files = {default.name: default} if default.exists() else {}
    manifest = config.get("instagram_pool_manifest")
    if manifest:
        def checked_path(value):
            if not isinstance(value, str) or not Path(value).is_absolute() or ".." in Path(value).parts:
                raise UpgradeError("invalid Instagram pool path")
            path = destination(root, Path(value).relative_to(Path(value).anchor).as_posix())
            if not path.is_file() or path.stat().st_size > 1 << 20:
                raise UpgradeError("missing or unsafe Instagram pool file")
            return path

        manifest_path = checked_path(manifest)
        if digest(manifest_path) != sources.get("instagram-pool-manifest"):
            raise UpgradeError("Instagram manifest differs from startup migration evidence")
        record = json.loads(manifest_path.read_text(encoding="utf-8"))
        state = checked_path(record.get("state_file") if isinstance(record, dict) else None)
        if state == manifest_path or digest(state) != sources.get("instagram-pool-state"):
            raise UpgradeError("configured Instagram state differs from startup migration evidence")
        if state != default:
            files["configured-instagram-pool-state.json"] = state
    if any(not path.is_file() for path in files.values()):
        raise UpgradeError("invalid Instagram state file")
    return files


def _load_ledger_and_accounts(root: Path, data_dir: Path | None = None, *, cutover=False, sqlite_runtime=False) -> tuple[object, str, dict, str]:
    data_rel = data_relative(root, data_dir)
    if sqlite_runtime:
        snapshot = sqlite_runtime_snapshot(destination(root, data_rel + "/state/gotorelay.db"))
        legacy = destination(root, data_rel + "/state/task-ledger.json")
        if legacy.exists() and (legacy.is_symlink() or not legacy.is_file()):
            raise UpgradeError("legacy ledger evidence is not a regular file")
        legacy_sha = digest(legacy) if legacy.exists() else ""
        for kind, filename in (("task-ledger", "task-ledger.json"), ("archive", "collector-archive.json"),
                               ("replay-cache", "collector-replay-cache.json"), ("replay-ledger", "collector-replay.json"),
                               ("ops-accounts", "ops-accounts.json"),
                               ("collector-state", "collector-state.json")):
            source = destination(root, data_rel + "/state/" + filename)
            if source.exists() and (source.is_symlink() or not source.is_file() or
                                    digest(source) != snapshot["legacy_sources"].get(kind)):
                raise UpgradeError("legacy JSON differs from migration evidence")
        pool_files = _pool_files(root, data_rel, snapshot["legacy_sources"])
        snapshot["pool_hashes"] = {name: digest(path) for name, path in pool_files.items()}
        pool_sha = json.dumps(snapshot["pool_hashes"], sort_keys=True)
        snapshot["legacy_ledger_sha256"] = legacy_sha
        combined = hashlib.sha256((snapshot["database_sha256"] + ":" + legacy_sha + ":" + pool_sha).encode()).hexdigest()
        return snapshot, combined, {}, snapshot["schema_sha256"]
    ledger_path = destination(root, data_rel + "/state/task-ledger.json")
    ledger_bytes = ledger_path.read_bytes()
    records = json.loads(ledger_bytes)
    (require_cutover_safe if cutover else require_drained)(records)
    accounts, accounts_digest = _load_accounts_for_rollback(root, data_dir)
    return records, hashlib.sha256(ledger_bytes).hexdigest(), accounts, accounts_digest


def _copy_preserved(src: Path, dst: Path) -> str:
    if src.is_symlink() or not src.is_file():
        raise UpgradeError(f"backup source is not a regular file: {src.name}")
    info = src.stat()
    src_sha = digest(src)
    dst.parent.mkdir(parents=True, exist_ok=True)
    _copy_atomic(src, dst, info.st_mode & 0o777, info.st_uid, info.st_gid)
    if digest(dst) != src_sha:
        raise UpgradeError(f"file changed during backup: {src.name}")
    return src_sha


def _backup_state_tree(root: Path, data_rel: str, backup: Path, *, cutover=False, sqlite_runtime=False) -> dict[str, dict]:
    state_dir = destination(root, data_rel + "/state")
    if not state_dir.is_dir():
        raise UpgradeError("runtime state directory is missing")
    state_dst = backup / "state"
    state_dst.mkdir(parents=True, mode=0o700, exist_ok=True)
    if os.name == "posix":
        os.chmod(state_dst, 0o700)
    recorded: dict[str, dict] = {}
    filenames = () if sqlite_runtime else STATE_EVIDENCE_FILES
    if cutover:
        filenames = tuple(sorted(p.relative_to(state_dir).as_posix() for p in state_dir.rglob("*")
                                 if p.is_file() or p.is_symlink()))
    for filename in filenames:
        src_file = destination(root, data_rel + "/state/" + filename)
        if not src_file.is_file() or src_file.is_symlink():
            raise UpgradeError(f"required state evidence is unavailable: {filename}")
        sha = _copy_preserved(src_file, state_dst / filename)
        info = src_file.stat()
        recorded[filename] = {"sha256": sha, "mode": info.st_mode & 0o777, "uid": info.st_uid, "gid": info.st_gid}
    if sqlite_runtime:
        filename = "gotorelay.db"
        src_file = destination(root, data_rel + "/state/" + filename)
        target = state_dst / filename
        sha = _backup_sqlite_database(src_file, target)
        info = src_file.stat()
        recorded[filename] = {"sha256": sha, "mode": info.st_mode & 0o777, "uid": info.st_uid, "gid": info.st_gid}
        legacy = destination(root, data_rel + "/state/task-ledger.json")
        if legacy.exists():
            sha = _copy_preserved(legacy, state_dst / "task-ledger.json")
            info = legacy.stat()
            recorded["task-ledger.json"] = {"sha256": sha, "mode": info.st_mode & 0o777, "uid": info.st_uid, "gid": info.st_gid}
        snapshot = sqlite_runtime_snapshot(target)
        snapshot["pool_hashes"] = {}
        for name, path in _pool_files(root, data_rel, snapshot["legacy_sources"]).items():
            sha = _copy_preserved(path, state_dst / name)
            snapshot["pool_hashes"][name] = sha
            info = path.stat()
            recorded[name] = {"sha256": sha, "mode": info.st_mode & 0o777,
                              "uid": info.st_uid, "gid": info.st_gid}
        (backup / "runtime-snapshot.json").write_text(
            json.dumps(snapshot, indent=2, sort_keys=True), encoding="utf-8")
    (backup / "state-manifest.json").write_text(json.dumps(recorded, indent=2, sort_keys=True), encoding="utf-8")
    return recorded


def ledger_snapshot(root: Path, data_dir: Path | None = None, *, cutover=False, sqlite_runtime=False) -> str:
    data_rel = data_relative(root, data_dir)
    if sqlite_runtime:
        return sqlite_runtime_snapshot(destination(root, data_rel + "/state/gotorelay.db"))["database_sha256"]
    path = destination(root, data_rel + "/state/task-ledger.json")
    data = path.read_bytes()
    (require_cutover_safe if cutover else require_drained)(json.loads(data))
    return hashlib.sha256(data).hexdigest()


class Systemd:
    expected_commit = None
    window_units = ()

    def __init__(self, proc_root: Path = Path("/proc"), cgroup_root: Path = Path("/sys/fs/cgroup")) -> None:
        self.proc_root = proc_root
        self.cgroup_root = cgroup_root

    def boot_id(self):
        return (self.proc_root / "sys/kernel/random/boot_id").read_text().strip()

    def running_hash(self) -> str:
        result = subprocess.run(["systemctl", "show", "tgbot.service", "-p", "MainPID", "--value"],
                                check=True, text=True, capture_output=True, timeout=15)
        pid = result.stdout.strip()
        if not (pid.isascii() and pid.isdigit()) or int(pid) <= 0:
            raise UpgradeError("cannot identify the running Go process")
        return digest(self.proc_root / pid / "exe")

    def enabled(self, name: str) -> bool:
        result = subprocess.run(["systemctl", "is-enabled", name], text=True, capture_output=True, timeout=15, check=False)
        return result.returncode == 0 and result.stdout.strip() == "enabled"

    def active(self, name: str) -> bool:
        result = subprocess.run(
            ["systemctl", "show", name, "--all", "-p", "LoadState", "-p", "ActiveState", "-p", "MainPID", "-p", "ControlGroup"],
            check=True, text=True, capture_output=True, timeout=15,
        )
        props: dict[str, str] = {}
        for line in result.stdout.splitlines():
            if not line:
                continue
            if "=" not in line:
                raise UpgradeError("cannot determine service state")
            key, value = line.split("=", 1)
            if not key or key in props:
                raise UpgradeError("cannot determine service state")
            props[key] = value
        if any(key not in props for key in ("LoadState", "ActiveState")):
            raise UpgradeError("cannot determine service state")
        load_state = props["LoadState"]
        if load_state == "not-found":
            if name != OPTIONAL_MCP_UNIT:
                raise UpgradeError("cannot determine service state")
        elif load_state != "loaded":
            raise UpgradeError("cannot determine service state")
        if props["ActiveState"] not in {"active", "activating", "reloading", "inactive", "failed"}:
            raise UpgradeError("cannot determine service state")
        # Timer units do not expose service process properties.
        if load_state == "loaded" and name.endswith(".service"):
            if "MainPID" not in props or "ControlGroup" not in props:
                raise UpgradeError("cannot determine service state")
        main_pid = props.get("MainPID", "0")
        if not (main_pid.isascii() and main_pid.isdigit()):
            raise UpgradeError("cannot determine service state")
        group = props.get("ControlGroup", "")
        cgroup = None
        if group:
            rel = group.lstrip("/")
            if not rel or "\\" in group or ".." in PurePosixPath(rel).parts:
                raise UpgradeError("cannot determine service state")
            cgroup = self.cgroup_root / rel / "cgroup.procs"
        has_children = cgroup is not None and cgroup.is_file() and bool(cgroup.read_text().strip())
        return props["ActiveState"] in {"active", "activating", "reloading"} or int(main_pid) != 0 or has_children

    def stop(self, name: str) -> None:
        subprocess.run(["systemctl", "stop", name], check=True, timeout=120)
        if self.active(name):
            raise UpgradeError("service did not stop")

    def start(self, name: str) -> None:
        subprocess.run(["systemctl", "start", name], check=True, timeout=120)
        if not self.active(name):
            raise UpgradeError("service did not start")

    def healthy(self) -> bool:
        for _ in range(30):
            try:
                with urllib.request.urlopen("http://127.0.0.1:8765/health", timeout=2) as response:
                    if response.status == 200:
                        return True
            except (OSError, urllib.error.URLError):
                pass
            time.sleep(1)
        return False


def _window_state(services, path, *, capture=False):
    # Never start a one-shot upload. Its timer owns the next invocation.
    eligible = tuple(u for u in PRODUCERS if u != "showroom-upload.service")
    if capture:
        if services.active("showroom-upload.service") or not services.active("tgbot.service"):
            raise UpgradeError("wait for idle upload and an active Go service")
        units = [u for u in eligible if services.active(u)]
        with path.open("x", encoding="utf-8") as out:
            os.chmod(path, 0o600)
            json.dump({"boot": services.boot_id(), "binary": services.running_hash(), "active": units}, out)
        return
    info = path.lstat()
    if not stat.S_ISREG(info.st_mode) or info.st_size > 4096 or (
            hasattr(os, "geteuid") and (info.st_uid != os.geteuid() or info.st_mode & 0o077)):
        raise UpgradeError("unsafe maintenance window record")
    record = json.loads(path.read_text(encoding="utf-8"))
    units = record.get("active") if isinstance(record, dict) else None
    if (not isinstance(units, list) or any(u not in eligible for u in units)
            or record.get("boot") != services.boot_id() or record.get("binary") != services.running_hash()):
        raise UpgradeError("stale or invalid maintenance window record")
    services.window_units = tuple(u for u in eligible if u in units)


def _restore_window(services):
    units = getattr(services, "window_units", ())
    for unit in (OPTIONAL_MCP_UNIT, "idol-monitor.service", "showroom-recorder.service",
                 "streamlink-recorder.service", "showroom-upload.timer"):
        if unit in units and not services.active(unit):
            services.start(unit)
    if any(not services.active(unit) for unit in units):
        raise UpgradeError("maintenance window state not restored")


def _check_restart(root, services, data_dir, expected, binary_sha):
    if services.running_hash() != binary_sha or any(services.active(unit) for unit in PRODUCERS):
        raise UpgradeError("unexpected running executable or active producer")
    observed = _load_ledger_and_accounts(root, data_dir, sqlite_runtime=True)[0]
    if any(observed[k] != expected[k] for k in ("business_sha256", "legacy_ledger_sha256", "pool_hashes")):
        raise UpgradeError("SQLite business data changed after restart; preserve latest database")


def _resume_services(services) -> None:
    enabled_fn = getattr(services, "enabled", None)
    if callable(enabled_fn):
        for unit in RESUME_ENABLED_UNITS:
            if enabled_fn(unit):
                services.start(unit)


def verify_previous_release(root, release, commit):
    """Compare installed code and metadata to an independently verified archive."""
    if not commit:
        raise UpgradeError("previous release requires its approved commit")
    verify(release, commit, require_data=True)
    for source, target in files_for_release(release).items():
        installed = destination(root, target)
        if not installed.is_file() or digest(installed) != digest(release / source):
            raise UpgradeError("installed file differs from previous release: " + source)
    return digest(release / "go/gotobot")


def _recover_before_switch(root, services, original_sha):
    if digest(destination(root, FILES["go/gotobot"])) != original_sha:
        raise UpgradeError("original executable changed; recovery blocked")
    if any(services.active(unit) for unit in PRODUCERS):
        raise UpgradeError("writer active; review required before service recovery")
    try:
        if not services.active("tgbot.service"):
            services.start("tgbot.service")
        if services.running_hash() != original_sha or not services.healthy():
            raise UpgradeError("original service health check failed")
        _restore_window(services)
    except (OSError, subprocess.SubprocessError, UpgradeError) as exc:
        raise UpgradeError("original service recovery failed; check maintenance window") from exc


def preflight(release: Path, root: Path, services, expected_sha: str, data_dir: Path | None = None, *, cutover=False, sqlite_runtime=False) -> dict:
    root = root.resolve(strict=True)
    _require_root_or_disposable(root)
    result = verify(release)
    if sqlite_runtime and isinstance(services, Systemd):
        if not services.expected_commit or result["commit"] != services.expected_commit:
            raise UpgradeError("SQLite maintenance requires the approved release commit")
        metadata = subprocess.run(["go", "version", "-m", str(release / "go/gotobot")],
                                  check=True, capture_output=True, text=True, timeout=15).stdout
        required = {"build\t" + v for v in ("GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0",
                                            "vcs.modified=false", "vcs.revision=" + result["commit"])}
        if not required <= {line.strip() for line in metadata.splitlines()}:
            raise UpgradeError("candidate build provenance mismatch")
    if any(services.active(name) for name in PRODUCERS):
        raise UpgradeError("producer, upload, timer, MCP adapter or Streamlink service is still active")
    if not services.active("tgbot.service"):
        raise UpgradeError("existing Go service is not active")
    if cutover and sqlite_runtime:
        raise UpgradeError("SQLite cutover and SQLite runtime modes are mutually exclusive")
    previous = getattr(services, "previous_release", None)
    if sqlite_runtime and previous:
        expected_sha = verify_previous_release(root, previous, services.previous_commit)
    elif cutover or sqlite_runtime:
        verify_cutover_baseline(root, services)
        expected_sha = REVIEWED_BASELINE["components"][FILES["go/gotobot"]]
    if digest(destination(root, FILES["go/gotobot"])) != expected_sha or services.running_hash() != expected_sha:
        raise UpgradeError("current Go binary differs from the reviewed baseline")
    if expected_sha == BASELINE_SHA256:
        for rel, trusted_sha in TRUSTED_COMPONENT_SHA256.items():
            live = destination(root, rel)
            if live.is_file() and digest(live) != trusted_sha:
                raise UpgradeError(f"existing component {rel} differs from its reviewed trusted baseline")
    data_rel = data_relative(root, data_dir)
    if sqlite_runtime:
        if not destination(root, data_rel + "/state/gotorelay.db").is_file():
            raise UpgradeError("SQLite runtime mode requires the existing database")
        legacy = destination(root, data_rel + "/state/task-ledger.json")
        if legacy.exists() and (legacy.is_symlink() or not legacy.is_file()):
            raise UpgradeError("legacy ledger evidence is not a regular file")
        _load_ledger_and_accounts(root, data_dir, sqlite_runtime=True)
    elif sqlite_present(root, data_rel):
        raise UpgradeError("SQLite state already exists; legacy maintenance cannot safely proceed")
    if data_dir is None:
        configs = CONFIGS
    else:
        configs = config_relatives(root, data_rel)
        gotobot_config = data_rel + "/config/config.yaml"
        root_level_config = data_rel + "/config.yaml"
        if not any(relative in {gotobot_config, root_level_config} for relative in configs):
            raise UpgradeError("the unified data directory is missing config/config.yaml")
    for relative in configs:
        if not destination(root, relative).is_file():
            raise UpgradeError("an existing configuration file is missing")
    if not sqlite_runtime:
        ledger_snapshot(root, data_dir, cutover=cutover)
    if cutover and not (release / "go/gotorelay-data").is_file():
        raise UpgradeError("SQLite cutover requires the verified migration binary")
    if cutover:
        cooldown_source(root, data_rel)
    for source, target in files_for_release(release).items():
        if not (release / source).is_file():
            raise UpgradeError("release runtime file is missing")
        destination(root, target)
    return result


def _copy_atomic(source: Path, target: Path, mode: int, uid: int, gid: int) -> None:
    if not target.parent.is_dir():
        raise UpgradeError("target directory is missing")
    fd, name = tempfile.mkstemp(prefix=".gotorelay-", dir=target.parent)
    tmp = Path(name)
    try:
        with os.fdopen(fd, "wb") as out, source.open("rb") as src:
            shutil.copyfileobj(src, out)
            out.flush()
            os.fsync(out.fileno())
        os.chmod(tmp, mode)
        if hasattr(os, "chown"):
            os.chown(tmp, uid, gid)
        os.replace(tmp, target)
    finally:
        if tmp.exists():
            tmp.unlink()


def deploy(release: Path, root: Path, services, expected_sha: str = BASELINE_SHA256, data_dir: Path | None = None, *, cutover=False, sqlite_runtime=False) -> Path:
    root = root.resolve(strict=True)
    preflight(release, root, services, expected_sha, data_dir, cutover=cutover, sqlite_runtime=sqlite_runtime)
    data_rel = data_relative(root, data_dir)
    files = files_for_release(release)
    backup = destination(root, data_rel + "/backups") / ("gotorelay-" + time.strftime("%Y%m%d-%H%M%S") + "-" + uuid.uuid4().hex[:8])
    backup.mkdir(parents=True, mode=0o700)
    prior = {}
    owner = destination(root, FILES["monitor/instagram_pool.py"]).stat()
    for source, target in files.items():
        path = destination(root, target)
        if path.exists() and not path.is_file():
            raise UpgradeError("existing target is not a regular file")
        if path.exists():
            info = path.stat()
        else:
            info = path.parent.stat() if source in RELEASE_METADATA else owner
        prior[target] = {"exists": path.exists(), "mode": info.st_mode & 0o777, "uid": info.st_uid, "gid": info.st_gid}
        prior[target]["candidate_sha256"] = digest(release / source)
        if path.exists():
            saved = backup / "files" / target
            saved.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(path, saved)
            prior[target]["sha256"] = digest(saved)
            if prior[target]["sha256"] != digest(path):
                raise UpgradeError("a file changed during backup")
    configs = CONFIGS if data_dir is None else config_relatives(root, data_rel)
    config_digests = {rel: digest(destination(root, rel)) for rel in configs
                      if destination(root, rel).is_file()}
    (backup / "config-digests.json").write_text(
        json.dumps(config_digests, indent=2, sort_keys=True), encoding="utf-8")
    (backup / "manifest.json").write_text(json.dumps(prior, indent=2), encoding="utf-8")
    _, before_stop, _, before_accounts = _load_ledger_and_accounts(root, data_dir, cutover=cutover, sqlite_runtime=sqlite_runtime)
    if sqlite_runtime:
        # Back up the live WAL snapshot first. A full disk, failed verification
        # or concurrent write must not take the current program offline.
        _backup_state_tree(root, data_rel, backup, sqlite_runtime=True)
        runtime_state, after_backup, _, _ = _load_ledger_and_accounts(root, data_dir, sqlite_runtime=True)
        saved = json.loads((backup / "runtime-snapshot.json").read_text(encoding="utf-8"))
        if after_backup != before_stop or saved != {
                k: v for k, v in runtime_state.items() if k != "legacy_ledger_sha256"}:
            raise UpgradeError("SQLite changed during backup; no code switched")
        (backup / "sqlite-runtime.json").write_text(json.dumps({
            "schema_sha256": runtime_state["schema_sha256"],
            "database_snapshot_sha256": runtime_state["database_sha256"],
            "legacy_ledger_sha256": runtime_state["legacy_ledger_sha256"],
            "code_only": True,
        }, indent=2), encoding="utf-8")
        if any(services.active(unit) for unit in PRODUCERS):
            raise UpgradeError("producer became active during backup")
        if services.running_hash() != prior[FILES["go/gotobot"]]["sha256"]:
            raise UpgradeError("running Go binary changed during backup")
    services.stop("tgbot.service")
    try:
        _, after_stop, _, after_accounts = _load_ledger_and_accounts(root, data_dir, cutover=cutover, sqlite_runtime=sqlite_runtime)
    except (OSError, ValueError, UpgradeError) as exc:
        if sqlite_runtime:
            _recover_before_switch(root, services, prior[FILES["go/gotobot"]]["sha256"])
            raise UpgradeError("post-stop check failed; original service restored") from exc
        raise UpgradeError("ledger or account state is not safely settled after stopping; no files were switched") from exc
    if after_stop != before_stop or after_accounts != before_accounts:
        if sqlite_runtime:
            _recover_before_switch(root, services, prior[FILES["go/gotobot"]]["sha256"])
            raise UpgradeError("state changed while stopping; original service restored")
        raise UpgradeError("ledger or account state changed while stopping; service remains stopped and no files were switched")
    if not sqlite_runtime:
        shutil.copy2(destination(root, data_rel + "/state/task-ledger.json"), backup / "ledger-snapshot.json")
        _backup_state_tree(root, data_rel, backup, cutover=cutover)
    if cutover:
        if any(services.active(name) for name in PRODUCERS + ("tgbot.service",)):
            raise UpgradeError("writer became active before migration")
        cooldown = cooldown_source(root, data_rel)
        if cooldown is not None:
            sha = _copy_preserved(cooldown, backup / "cooldown-original.json")
            target = destination(root, data_rel + "/state/bilibili_cooldown.json")
            if not target.exists():
                info = destination(root, data_rel + "/state/task-ledger.json").stat()
                _copy_atomic(cooldown, target, 0o600, info.st_uid, info.st_gid)
            if digest(target) != sha:
                raise UpgradeError("Bilibili cooldown changed during cutover")
        (backup / "sqlite-cutover.json").write_text(json.dumps({"baseline": REVIEWED_BASELINE,
            "rollback": "blocked: no tested SQLite to JSON reconciliation"}), encoding="utf-8")
        config = next(destination(root, rel) for rel in configs
                      if rel in {data_rel + "/config.yaml", data_rel + "/config/config.yaml"})
        subprocess.run([str(release / "go/gotorelay-data"), "migrate-sqlite",
                        "--data-dir", str(root / data_rel), "--config", str(config)],
                       check=True, capture_output=True, timeout=600)
        db = destination(root, data_rel + "/state/gotorelay.db")
        if not db.is_file() or any(services.active(name) for name in PRODUCERS + ("tgbot.service",)):
            raise UpgradeError("migration output missing or writer active; service remains stopped")
        info = destination(root, data_rel + "/state/task-ledger.json").stat()
        if hasattr(os, "chown"):
            os.chown(db, info.st_uid, info.st_gid)
        _backup_state_tree(root, data_rel, backup / "post-migration", cutover=True)
    switched = []
    try:
        for source, target in files.items():
            info = prior[target]
            if sqlite_runtime and (any(services.active(unit) for unit in PRODUCERS + ("tgbot.service",))
                                   or digest(release / source) != info["candidate_sha256"]):
                raise UpgradeError("writer active or release changed during maintenance")
            if source in RELEASE_METADATA:
                mode = 0o644
            else:
                mode = info["mode"] if info["exists"] else (0o755 if source.startswith("go/") else 0o644)
            _copy_atomic(release / source, destination(root, target), mode, info["uid"], info["gid"])
            switched.append(target)
            if digest(destination(root, target)) != info["candidate_sha256"]:
                raise UpgradeError("installed file checksum differs")
        services.start("tgbot.service")
        if not services.healthy():
            raise UpgradeError("new service did not pass health check")
        if sqlite_runtime:
            _check_restart(root, services, data_dir, runtime_state, prior[FILES["go/gotobot"]]["candidate_sha256"])
    except Exception as cause:
        if cutover:
            if services.active("tgbot.service"):
                services.stop("tgbot.service")
            raise UpgradeError("SQLite cutover failed; downgrade blocked; backup retained at " + str(backup)) from cause
        try:
            if any(services.active(name) for name in PRODUCERS):
                raise UpgradeError("a producer became active; automatic rollback blocked")
            cur_records, cur_ledger, cur_accounts, cur_acc_sha = _load_ledger_and_accounts(root, data_dir, sqlite_runtime=sqlite_runtime)
            if cur_ledger != before_stop or cur_acc_sha != before_accounts:
                raise UpgradeError("runtime state changed after startup; automatic rollback blocked")
            if not sqlite_runtime:
                require_rollback_compatible(cur_records, cur_accounts)
            services.stop("tgbot.service")
            _, stop_ledger, _, stop_acc_sha = _load_ledger_and_accounts(root, data_dir, sqlite_runtime=sqlite_runtime)
            if stop_ledger != before_stop or stop_acc_sha != before_accounts:
                raise UpgradeError("runtime state changed after startup; automatic rollback stopped for review")
            for target in switched:
                info = prior[target]
                if info["exists"] and digest(backup / "files" / target) != info["sha256"]:
                    raise UpgradeError("backup checksum differs; no rollback attempted")
            for target in reversed(switched):
                path = destination(root, target)
                info = prior[target]
                if info["exists"]:
                    _copy_atomic(backup / "files" / target, path, info["mode"], info["uid"], info["gid"])
                elif path.exists():
                    path.unlink()
            services.start("tgbot.service")
            if not services.healthy():
                raise UpgradeError("old service restarted but did not pass health check")
            if sqlite_runtime:
                _check_restart(root, services, data_dir, runtime_state, prior[FILES["go/gotobot"]]["sha256"])
                _restore_window(services)
            else:
                _resume_services(services)
        except Exception as rollback_error:
            raise UpgradeError("upgrade failed; rollback needs operator review; backup retained at " + str(backup)) from rollback_error
        raise UpgradeError("upgrade failed; old code restored; backup retained at " + str(backup)) from cause
    try:
        if sqlite_runtime:
            _restore_window(services)
        else:
            _resume_services(services)
    except Exception as exc:
        raise UpgradeError("Go upgrade succeeded but service restoration failed; review required; backup at " + str(backup)) from exc
    return backup


def _create_pre_rollback_backup(root: Path, data_dir: Path | None, prior: dict, source_backup: Path) -> Path:
    data_rel = data_relative(root, data_dir)
    pre_backup = destination(root, data_rel + "/backups") / (
        "gotorelay-pre-rollback-" + time.strftime("%Y%m%d-%H%M%S") + "-" + uuid.uuid4().hex[:8]
    )
    pre_backup.mkdir(parents=True, mode=0o700)
    pre_prior: dict[str, dict] = {}
    fallback_owner = destination(root, FILES["monitor/instagram_pool.py"]).stat() if destination(root, FILES["monitor/instagram_pool.py"]).exists() else destination(root, data_rel + "/state").stat()
    for target, info in prior.items():
        live = destination(root, target)
        stat_ref = live.stat() if live.exists() else fallback_owner
        entry = {
            "exists": live.exists(),
            "mode": stat_ref.st_mode & 0o777,
            "uid": stat_ref.st_uid,
            "gid": stat_ref.st_gid,
            "candidate_sha256": info["sha256"] if info["exists"] else info["candidate_sha256"],
        }
        if live.exists():
            entry["sha256"] = _copy_preserved(live, pre_backup / "files" / target)
        pre_prior[target] = entry
    configs = CONFIGS if data_dir is None else config_relatives(root, data_rel)
    config_digests = {rel: digest(destination(root, rel)) for rel in configs
                      if destination(root, rel).is_file()}
    (pre_backup / "config-digests.json").write_text(
        json.dumps(config_digests, indent=2, sort_keys=True), encoding="utf-8")
    (pre_backup / "manifest.json").write_text(json.dumps(pre_prior, indent=2), encoding="utf-8")
    if (source_backup / "sqlite-runtime.json").exists():
        current, _, _, _ = _load_ledger_and_accounts(root, data_dir, sqlite_runtime=True)
        _backup_state_tree(root, data_rel, pre_backup, sqlite_runtime=True)
        (pre_backup / "sqlite-runtime.json").write_text(json.dumps({"schema_sha256": current["schema_sha256"], "database_snapshot_sha256": current["database_sha256"], "legacy_ledger_sha256": current["legacy_ledger_sha256"], "code_only": True}, indent=2), encoding="utf-8")
    else:
        _copy_preserved(destination(root, data_rel + "/state/task-ledger.json"), pre_backup / "ledger-snapshot.json")
        _backup_state_tree(root, data_rel, pre_backup)
    (pre_backup / "rollback-source.json").write_text(
        json.dumps({"restoring_from": str(source_backup), "created_at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())}, indent=2),
        encoding="utf-8",
    )
    return pre_backup


def rollback(root: Path, services, backup: Path, data_dir: Path | None = None, *, sqlite_runtime=False) -> Path:
    """Back up latest state, verify downgrade safety, and restore backed-up code."""
    root = root.resolve(strict=True)
    _require_root_or_disposable(root)
    data_rel = data_relative(root, data_dir)
    runtime_manifest = backup / "sqlite-runtime.json"
    if sqlite_present(root, data_rel) and not sqlite_runtime:
        raise UpgradeError("SQLite to legacy JSON reconciliation is not implemented; rollback blocked")
    if runtime_manifest.exists() != sqlite_runtime:
        raise UpgradeError("rollback SQLite runtime mode must match the maintenance backup")
    backup_base = destination(root, data_rel + "/backups").resolve(strict=True)
    if backup.is_symlink():
        raise UpgradeError("backup path is a symlink")
    backup = backup.resolve(strict=True)
    if (backup / "sqlite-cutover.json").exists():
        raise UpgradeError("SQLite cutover rollback is not data-safe; rollback blocked")
    if backup.parent != backup_base or not backup.name.startswith("gotorelay-"):
        raise UpgradeError("backup is outside the expected directory")
    manifest = backup / "manifest.json"
    if manifest.is_symlink() or not manifest.is_file():
        raise UpgradeError("backup manifest is unavailable")
    prior = json.loads(manifest.read_text(encoding="utf-8"))
    required = set(FILES.values())
    metadata = set(RELEASE_METADATA.values())
    allowed = required | metadata | {"opt/tg-bot-go/gotorelay-data"}
    if not isinstance(prior, dict) or not required.issubset(set(prior)) or not set(prior).issubset(allowed):
        raise UpgradeError("backup manifest has unexpected targets")
    if metadata.intersection(prior) and not metadata.issubset(prior):
        raise UpgradeError("backup manifest has incomplete release metadata")
    if any(services.active(name) for name in PRODUCERS):
        raise UpgradeError("producer, upload, timer, MCP adapter or Streamlink service is still active")
    for target, info in prior.items():
        if not isinstance(info, dict) or type(info.get("exists")) is not bool:
            raise UpgradeError("invalid backup manifest")
        if any(type(info.get(key)) is not int or info[key] < 0 for key in ("mode", "uid", "gid")):
            raise UpgradeError("invalid backup ownership or mode")
        candidate = info.get("candidate_sha256", "")
        if len(candidate) != 64 or any(c not in "0123456789abcdef" for c in candidate):
            raise UpgradeError("invalid candidate checksum")
        saved = backup / "files" / target
        if info["exists"] and (not saved.is_file() or saved.is_symlink() or digest(saved) != info.get("sha256")):
            raise UpgradeError("backup checksum differs")
        live = destination(root, target)
        if live.exists():
            if not live.is_file() or digest(live) not in {candidate, info.get("sha256")}:
                raise UpgradeError("a live program file changed since this backup")
    records, before_stop, accounts, before_accounts = _load_ledger_and_accounts(root, data_dir, sqlite_runtime=sqlite_runtime)
    if sqlite_runtime:
        expected_runtime = json.loads(runtime_manifest.read_text(encoding="utf-8"))
        if records["schema_sha256"] != expected_runtime.get("schema_sha256"):
            raise UpgradeError("SQLite schema changed since deployment; code rollback blocked")
    else:
        require_rollback_compatible(records, accounts)
    original_sha = services.running_hash() if sqlite_runtime and services.active("tgbot.service") else None
    pre_backup = _create_pre_rollback_backup(root, data_dir, prior, backup)
    if sqlite_runtime:
        post_backup_records, after_backup, _, _ = _load_ledger_and_accounts(root, data_dir, sqlite_runtime=True)
        saved_rb = json.loads((pre_backup / "runtime-snapshot.json").read_text(encoding="utf-8"))
        if after_backup != before_stop or saved_rb != {
                k: v for k, v in post_backup_records.items() if k != "legacy_ledger_sha256"}:
            raise UpgradeError(f"SQLite changed during pre-rollback backup; no code switched; pre-rollback backup at {pre_backup}")
    if services.active("tgbot.service"):
        services.stop("tgbot.service")
    try:
        stop_records, after_stop, stop_accounts, after_accounts = _load_ledger_and_accounts(root, data_dir, sqlite_runtime=sqlite_runtime)
        if after_stop != before_stop or after_accounts != before_accounts:
            raise UpgradeError("ledger or account state changed while stopping; rollback blocked")
        if sqlite_runtime and stop_records["schema_sha256"] != expected_runtime.get("schema_sha256"):
            raise UpgradeError("SQLite schema changed while stopping; rollback blocked")
        if not sqlite_runtime:
            require_rollback_compatible(stop_records, stop_accounts)
    except (OSError, ValueError, UpgradeError, LedgerUnsafe) as exc:
        if original_sha:
            _recover_before_switch(root, services, original_sha)
        raise UpgradeError(
            f"runtime state is not safely settled; rollback blocked; pre-rollback backup at {pre_backup}"
        ) from exc
    try:
        for target, info in reversed(list(prior.items())):
            live = destination(root, target)
            if info["exists"]:
                _copy_atomic(backup / "files" / target, live, info["mode"], info["uid"], info["gid"])
                if digest(live) != info["sha256"]:
                    raise UpgradeError(f"restored checksum differs: {target}")
            elif live.exists():
                live.unlink()
        services.start("tgbot.service")
        if not services.healthy():
            raise UpgradeError("old service restarted but did not pass health check")
        if sqlite_runtime:
            _check_restart(root, services, data_dir, stop_records, prior[FILES["go/gotobot"]]["sha256"])
            _restore_window(services)
        else:
            _resume_services(services)
    except Exception as exc:
        raise UpgradeError(f"rollback failed; latest data preserved in {pre_backup}: {exc}") from exc
    return pre_backup


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("release", type=Path, nargs="?", help="verified, extracted GitHub Release directory")
    parser.add_argument("--capture-window", type=Path, help="record active units before manual drain")
    parser.add_argument("--window", type=Path, help="restore only units captured for this boot and binary")
    parser.add_argument("--previous-release", type=Path, help="verified archive of the currently installed release")
    parser.add_argument("--previous-commit", help="approved commit of the previous release")
    parser.add_argument("--expected-commit", help="approved full GitHub release SHA")
    parser.add_argument("--apply", action="store_true", help="perform the maintenance upgrade")
    parser.add_argument("--sqlite-cutover", action="store_true", help="explicit offline JSON to SQLite migration")
    parser.add_argument("--sqlite-runtime", action="store_true", help="code-only maintenance for an existing SQLite runtime; database and receipts are preserved")
    parser.add_argument("--rollback", type=Path, help="restore program files from a specific maintenance backup")
    parser.add_argument("--data-dir", type=Path, help="runtime data root (default: /opt/tg-bot-go); use /var/lib/gotorelay for the unified layout")
    args = parser.parse_args()
    try:
        root = Path("/")
        services = Systemd()
        services.expected_commit = args.expected_commit
        if bool(args.previous_release) != bool(args.previous_commit) or (args.previous_release and not args.sqlite_runtime):
            raise UpgradeError("previous release and commit must be supplied together for SQLite runtime")
        services.previous_release = args.previous_release
        services.previous_commit = args.previous_commit
        if args.capture_window:
            if args.window or args.apply or args.rollback or args.release or args.sqlite_cutover:
                raise UpgradeError("window capture must run separately")
            _window_state(services, args.capture_window, capture=True)
            return 0
        if args.window:
            if not args.sqlite_runtime:
                raise UpgradeError("window restoration requires SQLite runtime mode")
            _window_state(services, args.window)
        if args.rollback:
            if not args.apply or args.release:
                raise UpgradeError("rollback requires --apply and no release directory")
            pre_backup = rollback(root, services, args.rollback, args.data_dir, sqlite_runtime=args.sqlite_runtime)
            print("rollback complete; current state and receipts retained; pre-rollback backup:", pre_backup)
        elif not args.release:
            raise UpgradeError("release directory is required")
        elif args.apply:
            release = args.release.resolve(strict=True)
            print("upgrade complete; backup:", deploy(release, root, services, BASELINE_SHA256, args.data_dir, cutover=args.sqlite_cutover, sqlite_runtime=args.sqlite_runtime))
        else:
            release = args.release.resolve(strict=True)
            preflight(release, root, services, BASELINE_SHA256, args.data_dir, cutover=args.sqlite_cutover, sqlite_runtime=args.sqlite_runtime)
            print("preflight passed; no services or files changed")
    except (OSError, ValueError, subprocess.SubprocessError, UpgradeError, LedgerUnsafe) as exc:
        parser.exit(1, f"maintenance upgrade stopped: {exc}\n")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
