import json
import sqlite3
import tempfile
import unittest
from contextlib import closing
from pathlib import Path

from export_tiktok_legacy_state import (
    backup_sqlite_readonly,
    export_manifest,
    raw_snapshot_tables,
    read_account_config,
    sha256_file,
    verify_raw_snapshot,
)


class ExportSafetyTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.source = self.root / "source.db"
        with closing(sqlite3.connect(self.source)) as db:
            db.executescript("""
                CREATE TABLE processed(account_id TEXT, video_id TEXT, date TEXT,
                    status TEXT, created_at TEXT, aid TEXT, bvid TEXT);
                CREATE TABLE config(account_id TEXT, key TEXT, value TEXT);
                CREATE TABLE collection_tasks(account_id TEXT, video_id TEXT, season_id TEXT,
                    aid TEXT, bvid TEXT, status TEXT, attempts INTEGER,
                    next_retry_at INTEGER, error_summary TEXT, created_at TEXT);
                INSERT INTO processed VALUES('https://www.tiktok.com/@creator',
                    '123','20261120','ok','2026-11-20 12:00:00',NULL,'');
                INSERT INTO config VALUES('https://www.tiktok.com/@creator','last_video_date','20261120');
                INSERT INTO collection_tasks VALUES('https://www.tiktok.com/@creator',
                    '123','7',NULL,'','ADDED',2,0,NULL,'2026-11-20 12:00:01');
            """)
            db.commit()
        self.original_hash = sha256_file(self.source)

    def test_source_and_existing_snapshot_never_overwritten(self):
        with self.assertRaises(ValueError):
            backup_sqlite_readonly(self.source, self.source)
        with self.assertRaises(ValueError):
            backup_sqlite_readonly(self.source, Path(str(self.source) + "-wal"))
        self.assertEqual(sha256_file(self.source), self.original_hash)
        existing = self.root / "existing.db"
        existing.write_bytes(b"keep")
        with self.assertRaises(FileExistsError):
            backup_sqlite_readonly(self.source, existing)
        self.assertEqual(existing.read_bytes(), b"keep")
        self.assertEqual(sha256_file(self.source), self.original_hash)

    def test_raw_snapshot_roundtrip_and_tamper_detection(self):
        snap = self.root / "snapshot.db"
        integrity = backup_sqlite_readonly(self.source, snap)
        manifest = export_manifest(snap, integrity)
        roundtrip = json.loads(json.dumps(manifest, ensure_ascii=False))
        verify_raw_snapshot(snap, roundtrip)
        self.assertEqual(raw_snapshot_tables(self.source), roundtrip["raw_tables"])
        self.assertIsNone(roundtrip["raw_tables"]["processed"][0]["aid"])
        self.assertEqual(roundtrip["raw_tables"]["processed"][0]["bvid"], "")
        self.assertEqual(sha256_file(self.source), self.original_hash)
        roundtrip["raw_tables"]["collection_tasks"][0]["attempts"] = 3
        with self.assertRaises(RuntimeError):
            verify_raw_snapshot(snap, roundtrip)

    def test_account_config_parsed_without_executing_source(self):
        source = self.root / "monitor.py"
        source.write_text(
            "ACCOUNTS = [{'profile_url':'https://www.tiktok.com/@creator',"
            "'name':'Creator','enabled':False,'bili_tags':'a,b'}]\n"
            "START_DATE = '20240101'\n"
            "raise RuntimeError('must never execute')\n",
            encoding="utf-8",
        )
        config = read_account_config(source)["creator"]
        self.assertFalse(config["enabled"])
        self.assertEqual(config["start_date"], "20240101")
        self.assertEqual(config["tags"], ["a", "b"])


if __name__ == "__main__":
    unittest.main()
