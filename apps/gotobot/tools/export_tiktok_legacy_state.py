"""Create a consistent SQLite backup snapshot and export TikTok legacy state (schema v2) without touching the source DB."""

from __future__ import annotations

import argparse
import ast
import hashlib
import json
import sqlite3
from datetime import datetime, timezone
from pathlib import Path

LEGACY_ACCOUNT_DEFAULTS = {}


def normalize_account_id(raw: str) -> str:
    val = (raw or "").strip()
    lower = val.lower()
    marker = "tiktok.com/@"
    if marker in lower:
        val = val[lower.index(marker) + len(marker) :]
        for sep in ("/", "?", "#"):
            if sep in val:
                val = val[: val.index(sep)]
    return val.strip().lstrip("@").lower()


def sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as f:
        for chunk in iter(lambda: f.read(65536), b""):
            h.update(chunk)
    return h.hexdigest()


def sqlite_reserved_paths(database: Path) -> set[Path]:
    database = database.resolve()
    return {database, *(Path(str(database) + suffix).resolve() for suffix in ("-wal", "-shm", "-journal"))}


def backup_sqlite_readonly(source_db: Path, snapshot_db: Path) -> str:
    source_db = source_db.resolve(strict=True)
    snapshot_db = snapshot_db.resolve()
    if snapshot_db in sqlite_reserved_paths(source_db):
        raise ValueError("snapshot path must differ from source database and its sidecars")
    snapshot_db.parent.mkdir(parents=True, exist_ok=True)
    # Never truncate or unlink a previous snapshot, including hard links.
    with snapshot_db.open("xb"):
        pass
    src = sqlite3.connect(source_db.as_uri() + "?mode=ro", uri=True)
    src.execute("PRAGMA query_only = ON")
    dst = sqlite3.connect(snapshot_db)
    try:
        src.backup(dst)
        dst.commit()
    finally:
        dst.close()
        src.close()

    chk_conn = sqlite3.connect(snapshot_db.as_uri() + "?mode=ro", uri=True)
    try:
        res = chk_conn.execute("PRAGMA integrity_check").fetchall()
        integrity = ",".join(r[0] for r in res)
    finally:
        chk_conn.close()
    if integrity.lower() != "ok":
        raise RuntimeError(f"SQLite integrity_check failed: {integrity}")
    return integrity


def read_account_config(source: Path) -> dict:
    """Read literal configuration without importing the live sync program."""
    tree = ast.parse(source.read_text(encoding="utf-8-sig"))
    values = {}
    for node in tree.body:
        if isinstance(node, ast.Assign):
            for target in node.targets:
                if isinstance(target, ast.Name) and target.id in ("ACCOUNTS", "START_DATE"):
                    values[target.id] = ast.literal_eval(node.value)
    accounts = {}
    for row in values["ACCOUNTS"]:
        account_id = normalize_account_id(row["profile_url"])
        if not account_id or account_id in accounts:
            raise ValueError("empty or duplicate configured account")
        accounts[account_id] = {
            "profile_url": row["profile_url"],
            "display_name": row["name"],
            "start_date": row.get("start_date") or values.get("START_DATE", "19900101"),
            "title_prefix": row.get("bili_title_prefix", ""),
            "tags": row.get("bili_tags", "").split(",") if row.get("bili_tags") else [],
            "season_id": row.get("bili_season_id", ""),
            "enabled": row.get("enabled", True),
        }
    return accounts


def raw_snapshot_tables(snapshot_db: Path) -> dict:
    """Exact raw SQLite values, including NULL, for the restricted migration archive."""
    conn = sqlite3.connect(snapshot_db.resolve(strict=True).as_uri() + "?mode=ro", uri=True)
    conn.execute("PRAGMA query_only = ON")
    conn.row_factory = sqlite3.Row
    try:
        return {
            table: [dict(row) for row in conn.execute(sql)]
            for table, sql in {
                "processed": "SELECT * FROM processed ORDER BY account_id, video_id",
                "config": "SELECT * FROM config ORDER BY account_id, key",
                "collection_tasks": "SELECT * FROM collection_tasks ORDER BY account_id, video_id, season_id",
            }.items()
        }
    finally:
        conn.close()


def verify_raw_snapshot(snapshot_db: Path, manifest: dict) -> None:
    # Compare serialized values, not Python equality (where 1 == 1.0).
    expected = json.dumps(raw_snapshot_tables(snapshot_db), sort_keys=True, ensure_ascii=False, allow_nan=False)
    actual = json.dumps(manifest["raw_tables"], sort_keys=True, ensure_ascii=False, allow_nan=False)
    if expected != actual or manifest["source_db_sha256"] != sha256_file(snapshot_db):
        raise RuntimeError("raw snapshot data or digest mismatch")


def export_manifest(snapshot_db: Path, integrity: str, bili_account_id: str = "", account_defaults: dict | None = None) -> dict:
    raw_tables = raw_snapshot_tables(snapshot_db)
    conn = sqlite3.connect(snapshot_db.resolve(strict=True).as_uri() + "?mode=ro", uri=True)
    conn.execute("PRAGMA query_only = ON")
    conn.row_factory = sqlite3.Row
    try:
        processed_rows = conn.execute(
            "SELECT account_id, video_id, date, status, created_at, aid, bvid FROM processed ORDER BY account_id, date, video_id"
        ).fetchall()
        config_rows = conn.execute("SELECT account_id, key, value FROM config ORDER BY account_id, key").fetchall()
        collection_rows = conn.execute(
            "SELECT account_id, video_id, season_id, aid, bvid, status, attempts, next_retry_at, error_summary, created_at "
            "FROM collection_tasks ORDER BY account_id, video_id, season_id"
        ).fetchall()
    finally:
        conn.close()

    accounts_map: dict[str, dict] = {}
    account_defaults = LEGACY_ACCOUNT_DEFAULTS if account_defaults is None else account_defaults

    def ensure_account(raw_url: str) -> dict:
        acc_id = normalize_account_id(raw_url)
        if acc_id not in accounts_map:
            if not acc_id:
                raise ValueError("empty legacy account identity")
            defaults = account_defaults.get(acc_id, {})
            accounts_map[acc_id] = {
                "account_id": acc_id,
                "profile_url": raw_url.strip() or f"https://www.tiktok.com/@{acc_id}",
                "display_name": defaults.get("display_name", acc_id),
                "start_date": defaults.get("start_date", "19900101"),
                "last_video_date": "",
                "enabled": defaults.get("enabled", True),
                "bilibili": {
                    "account_id": bili_account_id,
                    "title_prefix": defaults.get("title_prefix", ""),
                    "tags": defaults.get("tags", []),
                    "season_id": defaults.get("season_id", ""),
                },
                "config_rows": [],
                "processed_videos": [],
                "collection_tasks": [],
            }
        return accounts_map[acc_id]

    for acc_id, defaults in account_defaults.items():
        if "profile_url" in defaults:
            ensure_account(defaults["profile_url"])

    for row in config_rows:
        acc = ensure_account(row["account_id"])
        acc["config_rows"].append({"account_id": row["account_id"], "key": row["key"], "value": row["value"] or ""})
        if row["key"] == "last_video_date" and row["value"]:
            acc["last_video_date"] = row["value"]

    for row in processed_rows:
        acc = ensure_account(row["account_id"])
        acc["processed_videos"].append(
            {
                "raw_account_url": row["account_id"],
                "video_id": str(row["video_id"]),
                "date": str(row["date"] or ""),
                "status": str(row["status"] or ""),
                "created_at": str(row["created_at"] or ""),
                "aid": str(row["aid"] or "") if row["aid"] is not None else "",
                "bvid": str(row["bvid"] or "") if row["bvid"] is not None else "",
            }
        )

    for row in collection_rows:
        acc = ensure_account(row["account_id"])
        acc["collection_tasks"].append(
            {
                "account_id": row["account_id"],
                "video_id": str(row["video_id"]),
                "season_id": str(row["season_id"]),
                "aid": str(row["aid"] or "") if row["aid"] is not None else "",
                "bvid": str(row["bvid"] or "") if row["bvid"] is not None else "",
                "status": str(row["status"] or ""),
                "attempts": int(row["attempts"] or 0),
                "next_retry_at": int(row["next_retry_at"] or 0),
                "error_summary": str(row["error_summary"] or ""),
                "created_at": str(row["created_at"] or ""),
            }
        )

    manifest = {
        "schema_version": 2,
        "generated_at": datetime.now(timezone.utc).isoformat(),
        "source_db_sha256": sha256_file(snapshot_db),
        "integrity_check": integrity,
        "raw_tables": raw_tables,
        "accounts": list(accounts_map.values()),
    }
    verify_raw_snapshot(snapshot_db, manifest)
    return manifest


def main() -> None:
    parser = argparse.ArgumentParser(description="Export TikTok legacy SQLite DB to GotoRelay schema v2 manifest")
    parser.add_argument("--source-db", required=True, help="Path to source sync_videos.db (opened read-only)")
    parser.add_argument("--snapshot-db", required=True, help="Path to write consistent SQLite backup snapshot")
    parser.add_argument("--output-json", required=True, help="Path to write schema v2 JSON manifest")
    parser.add_argument("--bilibili-account", default="", help="Optional GotoRelay Bilibili account ID")
    parser.add_argument("--account-config", type=Path, help="Legacy monitor_and_upload.py; parse literal account settings without importing it")
    args = parser.parse_args()

    src = Path(args.source_db).resolve(strict=True)
    snap = Path(args.snapshot_db).resolve()
    out = Path(args.output_json).resolve()
    if snap in sqlite_reserved_paths(src) or out in sqlite_reserved_paths(src) or out in sqlite_reserved_paths(snap):
        parser.error("source, snapshot and manifest must not share database or sidecar paths")
    if snap.exists() or out.exists():
        parser.error("refusing to overwrite an existing snapshot or manifest")
    defaults = read_account_config(args.account_config) if args.account_config else None
    integrity = backup_sqlite_readonly(src, snap)
    manifest = export_manifest(snap, integrity, bili_account_id=args.bilibili_account, account_defaults=defaults)
    out.parent.mkdir(parents=True, exist_ok=True)
    with out.open("x", encoding="utf-8") as handle:
        json.dump(manifest, handle, ensure_ascii=False, indent=2, allow_nan=False)
    verify_raw_snapshot(snap, json.loads(out.read_text(encoding="utf-8")))
    print(f"Exported {len(manifest['accounts'])} accounts; snapshot sha256={manifest['source_db_sha256']}; integrity={integrity}")


if __name__ == "__main__":
    main()
