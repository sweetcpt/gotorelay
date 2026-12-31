"""Maintenance upgrade checks against a disposable fake host."""
import hashlib
import json
import subprocess
import sqlite3
from contextlib import closing
import tempfile
import unittest
from pathlib import Path
from unittest import mock

from deploy import upgrade_maintenance as upgrade


class FakeServices:
    def __init__(self, ledger):
        self.ledger = ledger
        self.states = {"tgbot.service": True, "idol-monitor.service": False,
                       "showroom-upload.timer": False, "showroom-upload.service": False,
                       "showroom-recorder.service": False, "gotorelay-mcp.service": False,
                       "streamlink-recorder.service": False}
        self.enabled_units = set()
        self.modify_on_stop = False
        self.modify_db_on_stop = False
        self.bad_health = False

    def enabled(self, name):
        return name in self.enabled_units

    def active(self, name):
        return self.states[name]

    def stop(self, name):
        self.states[name] = False
        if name == "tgbot.service" and self.modify_on_stop:
            self.ledger.write_text('{"new":{"status":"pending"}}')
        if name == "tgbot.service" and self.modify_db_on_stop:
            with closing(sqlite3.connect(self.ledger.parent / "gotorelay.db")) as conn:
                conn.execute("INSERT INTO tasks(id,status,queue_state) VALUES ('new','delivered','completed')")
                conn.commit()

    def start(self, name):
        self.states[name] = True

    def healthy(self):
        return not self.bad_health

    def running_hash(self):
        return hashlib.sha256((self.ledger.parent.parent / "tgbot").read_bytes()).hexdigest()


class MaintenanceTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        (self.root / ".gotorelay-disposable").touch()
        self.release = self.root / "release"
        for source, target in upgrade.files_for_release(self.release).items():
            p = self.release / source
            p.parent.mkdir(parents=True, exist_ok=True)
            p.write_bytes(("new:" + source).encode())
            old = self.root / target
            old.parent.mkdir(parents=True, exist_ok=True)
            if source in ("go/gotobot", "monitor/instagram_pool.py"):
                old.write_bytes(("old:" + source).encode())
        self.ledger = self.root / "opt/tg-bot-go/state/task-ledger.json"
        self.ledger.parent.mkdir(parents=True, exist_ok=True)
        self.ledger.write_text(json.dumps({"one": {"status": "done", "queue": {"state": "completed"},
                                                  "deliveries": [{"status": "uncertain"}]}}))
        for rel in ("opt/tg-bot-go/config.yaml", "opt/idol-monitor/config.yaml"):
            config = self.root / rel
            config.parent.mkdir(parents=True, exist_ok=True)
            config.write_text("enabled: false\n")
        self.services = FakeServices(self.ledger)
        self.old_binary = (self.root / upgrade.FILES["go/gotobot"]).read_bytes()
        self.expected = hashlib.sha256(self.old_binary).hexdigest()

    def run_upgrade(self):
        with mock.patch.object(upgrade, "verify", return_value={"commit": "a" * 40}):
            return upgrade.deploy(self.release, self.root, self.services, self.expected)

    def make_runtime_db(self):
        db = self.ledger.parent / "gotorelay.db"
        with closing(sqlite3.connect(db)) as conn:
            conn.executescript("""
                CREATE TABLE tasks(id TEXT PRIMARY KEY,status TEXT,queue_state TEXT,queue_lease_until INTEGER DEFAULT 0);
                CREATE TABLE task_artifacts(id INTEGER PRIMARY KEY, cleanup_claimed_at INTEGER, cleaned_at INTEGER);
                CREATE TABLE legacy_sources(source_kind TEXT PRIMARY KEY,sha256 TEXT,record_count INTEGER);
                CREATE TABLE legacy_projections(source_kind TEXT PRIMARY KEY,sha256 TEXT,record_count INTEGER);
                CREATE TABLE legacy_records(source_kind TEXT);
                CREATE TABLE collector_state(value TEXT);
                CREATE TABLE task_deliveries(id TEXT PRIMARY KEY,task_id TEXT,status TEXT,receipt TEXT);
                CREATE TABLE recording_sessions(id TEXT PRIMARY KEY,state TEXT);
                INSERT INTO tasks(id,status,queue_state) VALUES ('old','partial_uncertain','blocked');
                INSERT INTO task_deliveries VALUES ('r1','old','uncertain','raw receipt evidence');
            """)
            for table in ("legacy_sources", "legacy_projections"):
                conn.execute(f"INSERT INTO {table} VALUES ('task-ledger',?,1)", (upgrade.digest(self.ledger),))
            conn.execute("INSERT INTO legacy_records VALUES ('task-ledger')")
            conn.commit()
        return db

    def run_sqlite_upgrade(self):
        baseline = dict(upgrade.REVIEWED_BASELINE)
        baseline["components"] = dict(baseline["components"])
        baseline["components"][upgrade.FILES["go/gotobot"]] = self.expected
        with (mock.patch.object(upgrade, "verify", return_value={"commit": "a" * 40}),
              mock.patch.object(upgrade, "verify_cutover_baseline"),
              mock.patch.object(upgrade, "REVIEWED_BASELINE", baseline)):
            return upgrade.deploy(self.release, self.root, self.services, self.expected, sqlite_runtime=True)

    def test_sqlite_runtime_upgrade_and_rollback_preserve_uncertain_receipt(self):
        db = self.make_runtime_db()
        pool_state = db.with_name("instagram-pool-state.json")
        pool_state.write_text('{"accounts":{},"next_request":1}', encoding="utf-8")
        backup = self.run_sqlite_upgrade()
        self.assertEqual((backup / "state" / pool_state.name).read_bytes(), pool_state.read_bytes())
        self.assertTrue(self.services.active("tgbot.service"))
        self.assertTrue((backup / "state/gotorelay.db").is_file())
        self.assertEqual((backup / "state/task-ledger.json").read_bytes(), self.ledger.read_bytes())
        with closing(sqlite3.connect(db)) as conn:
            self.assertEqual(conn.execute("SELECT receipt FROM task_deliveries WHERE id='r1'").fetchone()[0], "raw receipt evidence")
        self.services.states["idol-monitor.service"] = False
        pool_state.write_bytes(b'{"next_request":2}')
        upgrade.rollback(self.root, self.services, backup, sqlite_runtime=True)
        self.assertEqual(pool_state.read_bytes(), b'{"next_request":2}')
        self.assertEqual((self.root / upgrade.FILES["go/gotobot"]).read_bytes(), self.old_binary)
        with closing(sqlite3.connect(db)) as conn:
            self.assertEqual(conn.execute("SELECT status,receipt FROM task_deliveries WHERE id='r1'").fetchone(), ("uncertain", "raw receipt evidence"))

    def test_sqlite_runtime_configured_pool_checks_startup_evidence(self):
        db = self.make_runtime_db()
        state = self.root / "external.json"
        state.write_bytes(b'{"accounts":{}}')
        manifest = self.root / "manifest.json"
        manifest.write_text(json.dumps({"state_file": str(Path(self.root.anchor) / state.name)}))
        (db.parent.parent / "config.yaml").write_text(
            json.dumps({"instagram_pool_manifest": str(Path(self.root.anchor) / manifest.name)}))
        with closing(sqlite3.connect(db)) as conn:
            for kind, path in (("instagram-pool-manifest", manifest), ("instagram-pool-state", state)):
                for table in ("legacy_sources", "legacy_projections"):
                    conn.execute(f"INSERT INTO {table} VALUES (?,?,0)", (kind, upgrade.digest(path)))
            conn.commit()
        original = state.read_bytes()
        state.write_bytes(b'{"paused":true}')
        with mock.patch.object(self.services, "stop") as stop:
            with self.assertRaisesRegex(upgrade.UpgradeError, "startup migration evidence"):
                self.run_sqlite_upgrade()
            stop.assert_not_called()
        state.write_bytes(original)
        backup = self.run_sqlite_upgrade()
        self.assertEqual((backup / "state/configured-instagram-pool-state.json").read_bytes(), original)

    def test_sqlite_runtime_pool_change_during_stop_recovers_original(self):
        pool = self.make_runtime_db().with_name("instagram-pool-state.json")
        pool.write_bytes(b"{}")
        stop = self.services.stop
        def change(name):
            stop(name)
            pool.write_bytes(b'{"paused":true}')
        self.services.stop = change
        with self.assertRaisesRegex(upgrade.UpgradeError, "original service restored"):
            self.run_sqlite_upgrade()
        self.assertEqual(self.services.running_hash(), self.expected)
        self.assertTrue(self.services.active("tgbot.service"))
        self.assertEqual(pool.read_bytes(), b'{"paused":true}')

    def test_sqlite_runtime_unreadable_state_after_stop_restores_window(self):
        self.make_runtime_db()
        self.services.window_units = ("gotorelay-mcp.service",)
        original = upgrade._load_ledger_and_accounts
        def read(*args, **kwargs):
            if not self.services.active("tgbot.service"):
                raise PermissionError("state temporarily unavailable")
            return original(*args, **kwargs)
        with mock.patch.object(upgrade, "_load_ledger_and_accounts", side_effect=read):
            with self.assertRaisesRegex(upgrade.UpgradeError, "post-stop check failed; original service restored"):
                self.run_sqlite_upgrade()
        self.assertTrue(self.services.active("tgbot.service"))
        self.assertTrue(self.services.active("gotorelay-mcp.service"))
        self.assertEqual(self.services.running_hash(), self.expected)

    def test_sqlite_runtime_previous_release_checks_installed_files(self):
        previous = self.root / "previous"
        for source, target in upgrade.files_for_release(self.release).items():
            installed = self.root / target
            if not installed.exists():
                installed.write_bytes(b"previous")
            path = previous / source
            path.parent.mkdir(exist_ok=True, parents=True)
            path.write_bytes(installed.read_bytes())
        with mock.patch.object(upgrade, "verify") as verify:
            self.assertEqual(upgrade.verify_previous_release(self.root, previous, "a"*40), self.expected)
            verify.assert_called_once_with(previous, "a"*40, require_data=True)
            (self.root / upgrade.FILES["go/gotobot"]).write_bytes(b"changed")
            with self.assertRaisesRegex(upgrade.UpgradeError, "differs"):
                upgrade.verify_previous_release(self.root, previous, "a"*40)

    def test_sqlite_runtime_blocks_pending_delivery_or_active_recording(self):
        db = self.make_runtime_db()
        with closing(sqlite3.connect(db)) as conn:
            conn.execute("INSERT INTO task_deliveries VALUES ('r2','old','pending','')")
            conn.commit()
        with self.assertRaisesRegex(upgrade.UpgradeError, "unsettled delivery"):
            upgrade.sqlite_runtime_snapshot(db)
        with closing(sqlite3.connect(db)) as conn:
            conn.execute("DELETE FROM task_deliveries WHERE id='r2'")
            conn.execute("INSERT INTO recording_sessions VALUES ('rec','capturing')")
            conn.commit()
        with self.assertRaisesRegex(upgrade.UpgradeError, "active or unknown recording"):
            upgrade.sqlite_runtime_snapshot(db)

    def test_runtime_historical_failed_pending_delivery_does_not_block(self):
        # A terminal failed GET task (no lease, not active) can leave a historical
        # pending delivery behind; it must be reported but not block the upgrade.
        db = self.make_runtime_db()
        with closing(sqlite3.connect(db)) as conn:
            conn.executescript("""
                INSERT INTO tasks(id,status,queue_state,queue_lease_until)
                    VALUES ('1797903288542760113','failed','completed',0);
                INSERT INTO task_deliveries VALUES ('rh','1797903288542760113','pending','');
            """)
            conn.commit()
        snapshot = upgrade.sqlite_runtime_snapshot(db)
        self.assertEqual(snapshot["historical_pending_deliveries"], 1)
        self.assertEqual(snapshot["deliveries"].get("pending"), 1)
        # The historical row itself is left untouched.
        with closing(sqlite3.connect(db)) as conn:
            self.assertEqual(conn.execute("SELECT status FROM task_deliveries WHERE id='rh'").fetchone()[0], "pending")

    def test_runtime_live_pending_delivery_on_active_or_nonterminal_task_still_blocks(self):
        db = self.make_runtime_db()
        # pending receipt on a live (non-failed-terminal) task must still block.
        with closing(sqlite3.connect(db)) as conn:
            conn.executescript("""
                INSERT INTO tasks(id,status,queue_state,queue_lease_until)
                    VALUES ('live','delivered','completed',0);
                INSERT INTO task_deliveries VALUES ('rl','live','pending','');
            """)
            conn.commit()
        with self.assertRaisesRegex(upgrade.UpgradeError, "unsettled delivery"):
            upgrade.sqlite_runtime_snapshot(db)
        # A genuinely active task holding a queue lease is rejected.
        with closing(sqlite3.connect(db)) as conn:
            conn.execute("UPDATE tasks SET status='failed', queue_lease_until=1 WHERE id='live'")
            conn.commit()
        with self.assertRaisesRegex(upgrade.UpgradeError, "unsettled delivery|lease|blocked work"):
            upgrade.sqlite_runtime_snapshot(db)
        # A running task is rejected as unsettled queue work.
        with closing(sqlite3.connect(db)) as conn:
            conn.execute("UPDATE tasks SET status='failed', queue_lease_until=0, queue_state='running' WHERE id='live'")
            conn.commit()
        with self.assertRaisesRegex(upgrade.UpgradeError, "unsettled queue work"):
            upgrade.sqlite_runtime_snapshot(db)

    def test_runtime_orphaned_pending_delivery_never_slips(self):
        # A pending receipt with no owning task must still block; a LEFT JOIN keeps
        # the orphan row visible to the blocking query instead of dropping it.
        db = self.make_runtime_db()
        with closing(sqlite3.connect(db)) as conn:
            conn.execute("INSERT INTO task_deliveries VALUES ('ro','missing-task','pending','')")
            conn.commit()
        with self.assertRaisesRegex(upgrade.UpgradeError, "unsettled delivery receipts"):
            upgrade.sqlite_runtime_snapshot(db)

    def test_runtime_unproven_blocked_claim_and_migration_drift(self):
        db = self.make_runtime_db()
        with closing(sqlite3.connect(db)) as conn:
            for sql, error in (
                ("UPDATE tasks SET status='failed'", "blocked work"),
                ("UPDATE tasks SET queue_lease_until=1", "lease"),
                ("UPDATE task_deliveries SET status='failed'", "blocked work"),
                ("INSERT INTO task_artifacts VALUES(1,1,0)", "active cleanup"),
                ("DELETE FROM legacy_records", "migration evidence"),
                ("DELETE FROM legacy_projections", "migration evidence"),
            ):
                with self.subTest(sql=sql):
                    conn.execute(sql)
                    conn.commit()
                    with self.assertRaisesRegex(upgrade.UpgradeError, error):
                        upgrade.sqlite_runtime_snapshot(db)
                    conn.executescript("""
                        UPDATE tasks SET status='partial_uncertain',queue_lease_until=0;
                        UPDATE task_deliveries SET status='uncertain';
                        DELETE FROM task_artifacts;
                        DELETE FROM legacy_records;
                        INSERT INTO legacy_records VALUES('task-ledger');
                        INSERT OR REPLACE INTO legacy_projections SELECT * FROM legacy_sources;
                    """)
        self.ledger.write_text("{}")
        with self.assertRaisesRegex(upgrade.UpgradeError, "legacy JSON"):
            self.run_sqlite_upgrade()
        self.assertTrue(self.services.active("tgbot.service"))

    def test_runtime_receipt_change_after_start_blocks_rollback(self):
        db = self.make_runtime_db()
        def healthy():
            with closing(sqlite3.connect(db)) as conn:
                conn.execute("UPDATE task_deliveries SET receipt='new evidence'")
                conn.commit()
            return True
        self.services.healthy = healthy
        with self.assertRaisesRegex(upgrade.UpgradeError, "operator review"):
            self.run_sqlite_upgrade()
        with closing(sqlite3.connect(db)) as conn:
            self.assertEqual(conn.execute("SELECT receipt FROM task_deliveries").fetchone()[0], "new evidence")

    def test_runtime_real_schema_wal_and_foreign_keys(self):
        db = self.ledger.parent / "gotorelay.db"
        schema = Path(__file__).resolve().parents[1] / "apps/gotobot/internal/store/schema.sql"
        with closing(sqlite3.connect(db)) as conn:
            conn.execute("PRAGMA journal_mode=WAL")
            conn.executescript(schema.read_text(encoding="utf-8"))
            conn.execute("INSERT INTO collector_state VALUES ('source','{}')")
            conn.commit()
            target = self.root / "snapshot.db"
            upgrade._backup_sqlite_database(db, target)
            self.assertEqual(upgrade.sqlite_runtime_snapshot(db), upgrade.sqlite_runtime_snapshot(target))
            conn.execute("PRAGMA foreign_keys=OFF")
            conn.execute("INSERT INTO task_artifacts(task_id,file_path) VALUES('missing','fixture')")
            conn.commit()
            with self.assertRaisesRegex(upgrade.UpgradeError, "foreign key"):
                upgrade.sqlite_runtime_snapshot(db)

    def test_window_restores_only_previously_active_units(self):
        self.make_runtime_db()
        path = self.root / "window"
        self.services.boot_id = lambda: "boot"
        self.services.states["idol-monitor.service"] = True
        self.services.states["showroom-upload.timer"] = True
        before = self.services.states.copy()
        upgrade._window_state(self.services, path, capture=True)
        self.services.states["idol-monitor.service"] = False
        self.services.states["showroom-upload.timer"] = False
        upgrade._window_state(self.services, path)
        self.run_sqlite_upgrade()
        self.assertEqual(self.services.states, before)
        with self.assertRaisesRegex(upgrade.UpgradeError, "stale"):
            upgrade._window_state(self.services, path)

    def test_runtime_active_replay_blocks_preflight(self):
        db = self.make_runtime_db()
        with closing(sqlite3.connect(db)) as conn:
            conn.executescript("CREATE TABLE collector_replay_runs(status TEXT); INSERT INTO collector_replay_runs VALUES ('running');")
        with self.assertRaisesRegex(upgrade.UpgradeError, "replay"):
            self.run_sqlite_upgrade()
        self.assertTrue(self.services.active("tgbot.service"))

    def test_runtime_cache_refresh_preserves_service_state(self):
        db = self.make_runtime_db()
        self.services.enabled_units.add(upgrade.OPTIONAL_MCP_UNIT)
        before = self.services.states.copy()
        def healthy():
            with closing(sqlite3.connect(db)) as conn:
                conn.execute("INSERT INTO collector_state VALUES ('refresh')")
                conn.commit()
            return True
        self.services.healthy = healthy
        self.run_sqlite_upgrade()
        self.assertEqual(self.services.states, before)

    def test_runtime_start_failure_restores_old_binary(self):
        self.make_runtime_db()
        start = self.services.start
        def restart(name):
            if self.services.running_hash() != self.expected:
                raise OSError("start failed")
            start(name)
        self.services.start = restart
        with self.assertRaisesRegex(upgrade.UpgradeError, "old code restored"):
            self.run_sqlite_upgrade()
        self.assertEqual(self.services.running_hash(), self.expected)
        self.assertTrue(self.services.active("tgbot.service"))

    def test_runtime_double_start_failure_requires_review(self):
        self.make_runtime_db()
        self.services.start = mock.Mock(side_effect=OSError("failed"))
        with self.assertRaisesRegex(upgrade.UpgradeError, "operator review"):
            self.run_sqlite_upgrade()
        self.assertFalse(self.services.active("tgbot.service"))

    def test_runtime_failed_backup_does_not_stop_go(self):
        self.make_runtime_db()
        with mock.patch.object(upgrade, "_backup_sqlite_database", side_effect=OSError("disk full")), \
                mock.patch.object(self.services, "stop", wraps=self.services.stop) as stop:
            with self.assertRaisesRegex(OSError, "disk full"):
                self.run_sqlite_upgrade()
            stop.assert_not_called()
        self.assertTrue(self.services.active("tgbot.service"))
        self.assertEqual(self.services.running_hash(), self.expected)

    def test_runtime_live_receipt_change_during_backup_keeps_old_process(self):
        db = self.make_runtime_db()
        original = upgrade._backup_sqlite_database

        def change_after_copy(source, target):
            result = original(source, target)
            with closing(sqlite3.connect(db)) as conn:
                conn.execute("UPDATE task_deliveries SET receipt='new evidence'")
                conn.commit()
            return result

        with mock.patch.object(upgrade, "_backup_sqlite_database", side_effect=change_after_copy):
            with self.assertRaisesRegex(upgrade.UpgradeError, "changed during backup"):
                self.run_sqlite_upgrade()
        self.assertTrue(self.services.active("tgbot.service"))
        self.assertEqual(self.services.running_hash(), self.expected)
        with closing(sqlite3.connect(db)) as conn:
            self.assertEqual(conn.execute("SELECT receipt FROM task_deliveries").fetchone()[0], "new evidence")

    def test_sqlite_change_while_stopping_blocks_code_switch(self):
        db = self.make_runtime_db()
        self.services.modify_db_on_stop = True
        with self.assertRaisesRegex(upgrade.UpgradeError, "changed while stopping"):
            self.run_sqlite_upgrade()
        self.assertEqual((self.root / upgrade.FILES["go/gotobot"]).read_bytes(), self.old_binary)
        self.assertTrue(self.services.active("tgbot.service"))
        with closing(sqlite3.connect(db)) as conn:
            self.assertEqual(conn.execute("SELECT count(*) FROM tasks WHERE id='new'").fetchone()[0], 1)

    def test_sqlite_cutover_keeps_legacy_and_blocks_downgrade(self):
        data = self.ledger.parent.parent
        records = [{"id": "cleanup", "status": "cleanup_pending", "queue": {"state": "completed"},
                    "deliveries": [{"status": "done", "external_id": "BVfixture"}],
                    "artifacts": [{"state": "retained"}]},
                   {"id": "unknown", "status": "failed", "queue": {"state": "completed"},
                    "deliveries": [{"status": "uncertain"}]},
                   {"id": "historical", "status": "failed", "queue": {"state": "completed"},
                    "task": {"kind": "get", "url": "https://example.test"},
                    "deliveries": [{"status": "pending"}]}]
        self.ledger.write_text(json.dumps(records))
        old_bytes = self.ledger.read_bytes()
        (self.ledger.parent / "collector-archive.json").write_text("{}")
        cooldown = self.root / "opt/showroom-recorder/config/bilibili_cooldown.json"
        cooldown.parent.mkdir(parents=True)
        cooldown_state = {"until": 4070908800.0, "level": 2, "last": 4070905200.0}
        cooldown.write_text(json.dumps(cooldown_state))
        (self.release / "go/gotorelay-data").write_bytes(b"migration fixture")
        def migrate(cmd, **kwargs):
            self.assertFalse(self.services.active("tgbot.service"))
            self.assertFalse(any(self.services.active(n) for n in upgrade.PRODUCERS))
            self.assertEqual(cmd[1], "migrate-sqlite")
            (self.ledger.parent / "gotorelay.db").write_bytes(b"fake migration output")
        with (mock.patch.object(upgrade, "verify"), mock.patch.object(upgrade, "verify_cutover_baseline"),
              mock.patch.dict(upgrade.REVIEWED_BASELINE["components"], {upgrade.FILES["go/gotobot"]: self.expected}),
              mock.patch.object(upgrade.subprocess, "run", side_effect=migrate)):
            backup = upgrade.deploy(self.release, self.root, self.services, self.expected, cutover=True)
        self.assertEqual(self.ledger.read_bytes(), old_bytes)
        self.assertEqual((backup / "state/task-ledger.json").read_bytes(), old_bytes)
        self.assertEqual((backup / "post-migration/state/gotorelay.db").read_bytes(), b"fake migration output")
        self.assertEqual((data / "state/bilibili_cooldown.json").read_bytes(), cooldown.read_bytes())
        self.assertEqual(json.loads((data / "state/bilibili_cooldown.json").read_text()), cooldown_state)
        self.assertTrue((backup / "state/collector-archive.json").is_file())
        with self.assertRaisesRegex(upgrade.UpgradeError, "reconciliation"):
            upgrade.rollback(self.root, self.services, backup)
        self.assertTrue(self.services.active("tgbot.service"))

    def test_cooldown_source_rejects_malformed_state_and_conflicting_files(self):
        old = self.root / "opt/showroom-recorder/config/bilibili_cooldown.json"
        new = self.root / "opt/tg-bot-go/state/bilibili_cooldown.json"
        old.parent.mkdir(parents=True)
        new.parent.mkdir(parents=True, exist_ok=True)
        old.write_text('{"level":6,"deadline":"2099-01-01T00:00:00Z"}')
        with self.assertRaisesRegex(upgrade.UpgradeError, "invalid until/level/last"):
            upgrade.cooldown_source(self.root, "opt/tg-bot-go")
        old.write_text(json.dumps({"until": 4070908800.0, "level": 2, "last": 4070905200.0}))
        new.write_text(json.dumps({"until": 4070908800.0, "level": 3, "last": 4070905200.0}))
        with self.assertRaisesRegex(upgrade.UpgradeError, "conflicting Bilibili cooldown"):
            upgrade.cooldown_source(self.root, "opt/tg-bot-go")

    def test_reviewed_baseline_checks_every_component_provenance_and_running_exe(self):
        baseline = upgrade.REVIEWED_BASELINE
        for rel, sha in baseline["components"].items():
            path = self.root / rel
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(b"fixture:" + rel.encode())
        self.services.running_hash = lambda: baseline["components"][upgrade.FILES["go/gotobot"]]
        version_output = "go version go1.26.12 linux/amd64"
        info_output = "path command-line-arguments\n" + "\n".join(
            "build\t" + item for item in (
                "GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0",
                "vcs.modified=" + baseline["build"]["vcs_modified"], "vcs.revision=" + baseline["build"]["vcs_revision"],
                "vcs.time=" + baseline["build"]["vcs_time"]))
        def go_run(cmd, **kwargs):
            return subprocess.CompletedProcess(cmd, 0,
                stdout=version_output if cmd[1] == "version" and "-m" not in cmd else info_output,
                stderr="")
        actual_hashes = dict(baseline["components"])
        digest_mock = lambda path: actual_hashes[path.relative_to(self.root).as_posix()]
        with mock.patch.object(upgrade.subprocess, "run", side_effect=go_run), mock.patch.object(upgrade, "digest", side_effect=digest_mock):
            upgrade.verify_cutover_baseline(self.root, self.services)
        self.services.running_hash = lambda: "0" * 64
        with mock.patch.object(upgrade.subprocess, "run", side_effect=go_run), mock.patch.object(upgrade, "digest", side_effect=digest_mock):
            with self.assertRaisesRegex(upgrade.UpgradeError, "running executable"):
                upgrade.verify_cutover_baseline(self.root, self.services)
        self.services.running_hash = lambda: baseline["components"][upgrade.FILES["go/gotobot"]]
        rel = upgrade.FILES["go/gotorelay-mcp"]
        (self.root / rel).write_bytes(b"host changed")
        actual_hashes[rel] = "0" * 64
        with mock.patch.object(upgrade.subprocess, "run", side_effect=go_run), mock.patch.object(upgrade, "digest", side_effect=digest_mock):
            with self.assertRaisesRegex(upgrade.UpgradeError, "reviewed baseline mismatch"):
                upgrade.verify_cutover_baseline(self.root, self.services)


    def test_active_producer_blocks_before_stopping_go(self):
        self.services.states["showroom-upload.service"] = True
        with self.assertRaises(upgrade.UpgradeError):
            self.run_upgrade()
        self.assertTrue(self.services.active("tgbot.service"))
        self.assertEqual((self.root / upgrade.FILES["go/gotobot"]).read_bytes(), self.old_binary)

    def test_active_showroom_recorder_blocks_before_stopping_go(self):
        self.services.states["showroom-recorder.service"] = True
        with self.assertRaises(upgrade.UpgradeError):
            self.run_upgrade()
        self.assertTrue(self.services.active("tgbot.service"))

    def test_ledger_change_during_stop_blocks_switch(self):
        self.services.modify_on_stop = True
        with self.assertRaises(upgrade.UpgradeError):
            self.run_upgrade()
        self.assertEqual((self.root / upgrade.FILES["go/gotobot"]).read_bytes(), self.old_binary)
        self.assertFalse(self.services.active("tgbot.service"))

    def test_success_keeps_backup_and_uncertain_receipt(self):
        backup = self.run_upgrade()
        self.assertEqual((backup / "files/opt/tg-bot-go/tgbot").read_bytes(), self.old_binary)
        self.assertIn("uncertain", self.ledger.read_text())
        self.assertTrue(self.services.active("tgbot.service"))
        self.assertFalse(self.services.active("idol-monitor.service"))
        self.assertFalse(self.services.active("showroom-upload.timer"))

    def test_missing_configuration_blocks_before_stop(self):
        (self.root / "opt/idol-monitor/config.yaml").unlink()
        with self.assertRaises(upgrade.UpgradeError):
            self.run_upgrade()
        self.assertTrue(self.services.active("tgbot.service"))

    def test_manual_rollback_restores_code_after_explicit_maintenance(self):
        backup = self.run_upgrade()
        self.services.states["idol-monitor.service"] = False
        self.services.states["showroom-upload.timer"] = False
        upgrade.rollback(self.root, self.services, backup)
        self.assertEqual((self.root / upgrade.FILES["go/gotobot"]).read_bytes(), self.old_binary)
        self.assertIn("uncertain", self.ledger.read_text())

    def test_manual_rollback_refuses_changed_live_file(self):
        backup = self.run_upgrade()
        self.services.states["idol-monitor.service"] = False
        self.services.states["showroom-upload.timer"] = False
        (self.root / upgrade.FILES["monitor/instagram_pool.py"]).write_bytes(b"changed externally")
        with self.assertRaises(upgrade.UpgradeError):
            upgrade.rollback(self.root, self.services, backup)
        self.assertTrue(self.services.active("tgbot.service"))

    def test_failed_health_restores_old_binary_and_leaves_receipt(self):
        self.services.bad_health = True
        with self.assertRaises(upgrade.UpgradeError):
            self.run_upgrade()
        self.assertEqual((self.root / upgrade.FILES["go/gotobot"]).read_bytes(), self.old_binary)
        self.assertIn("uncertain", self.ledger.read_text())

    def test_real_staged_release_verify_and_maintenance_rollback(self):
        from deploy import release_common

        commit = "a" * 40
        elf_header = b"\x7fELF\x02\x01\x01" + b"\x00" * 11 + b"\x3e\x00" + b"\x00" * 44
        (self.release / "go/gotobot").write_bytes(elf_header + b"new-gotobot")
        (self.release / "go/gotorelay-mcp").write_bytes(elf_header + b"new-mcp")
        for required in (
            "LICENSE",
            "licenses/SHOWROOM-LICENSE",
            "licenses/SHOWROOM-NOTICE.md",
            "deploy/upgrade_maintenance.py",
            "deploy/release_idle.py",
            "deploy/verify_release.py",
            "deploy/release_common.py",
            "deploy/reviewed_production_baseline.json",
            "monitor/requirements.txt",
            "monitor/requirements-scoped-media.txt",
            "docs/deployment.md",
            "docs/release-security.md",
        ):
            p = self.release / required
            p.parent.mkdir(parents=True, exist_ok=True)
            p.write_text("fixture\n", encoding="utf-8")
        (self.release / "COMMIT").write_text(commit + "\n", encoding="ascii")
        release_id = f"gotorelay-{commit[:12]}"
        binary_paths = {"go/gotobot", "go/gotorelay-mcp", "go/gotorelay-data"}
        metadata_paths = {"COMMIT", "MANIFEST.json", "PROVENANCE.json", "SHA256SUMS"}
        excluded_paths = binary_paths | metadata_paths
        runtime_files = [
            {"path": path.relative_to(self.release).as_posix(), "sha256": release_common.sha256_file(path)}
            for path in sorted(self.release.rglob("*"))
            if path.is_file()
            and path.relative_to(self.release).as_posix() not in excluded_paths
        ]
        manifest = {
            "schema_version": 1,
            "release_version": "v0.0.0",
            "build_commit": commit,
            "release_id": release_id,
            "platform": {"os": "linux", "arch": "amd64", "cgo": False},
            "runtime_files": runtime_files,
        }
        release_common.write_json(self.release / "MANIFEST.json", manifest)
        provenance = {
            "schema_version": 1,
            "release_version": "v0.0.0",
            "build_commit": commit,
            "release_id": release_id,
            "manifest_sha256": release_common.sha256_file(self.release / "MANIFEST.json"),
            "binary_sha256": {
                "go/gotobot": release_common.sha256_file(self.release / "go/gotobot"),
                "go/gotorelay-mcp": release_common.sha256_file(self.release / "go/gotorelay-mcp"),
            },
        }
        release_common.write_json(self.release / "PROVENANCE.json", provenance)
        release_common.write_checksums(self.release)

        old_commit = self.root / upgrade.RELEASE_METADATA["COMMIT"]
        old_commit.write_bytes(b"previous commit\n")
        backup = upgrade.deploy(self.release, self.root, self.services, self.expected)
        for source, target in upgrade.RELEASE_METADATA.items():
            self.assertEqual((self.root / target).read_bytes(), (self.release / source).read_bytes())
        self.assertEqual(
            (self.root / upgrade.FILES["go/gotobot"]).read_bytes(),
            (self.release / "go/gotobot").read_bytes(),
        )
        self.services.states["idol-monitor.service"] = False
        self.services.states["showroom-upload.timer"] = False
        upgrade.rollback(self.root, self.services, backup)
        self.assertEqual((self.root / upgrade.FILES["go/gotobot"]).read_bytes(), self.old_binary)
        self.assertEqual(old_commit.read_bytes(), b"previous commit\n")
        for source in ("MANIFEST.json", "PROVENANCE.json"):
            self.assertFalse((self.root / upgrade.RELEASE_METADATA[source]).exists())
        self.assertIn("uncertain", self.ledger.read_text())

    def test_rollback_creates_pre_rollback_backup_and_preserves_array_ledger_and_new_receipts(self):
        array_records = [
            {"id": "uncertain-1", "task": {"id": "uncertain-1"}, "status": "failed",
             "queue": {"state": "completed"}, "deliveries": [{"status": "uncertain"}]},
        ]
        self.ledger.write_text(json.dumps(array_records), encoding="utf-8")
        accounts_path = self.root / "opt/tg-bot-go/state/ops-accounts.json"
        accounts_path.write_text(json.dumps({"room_rules": {"room1": {"bilibili_enabled": False}}}), encoding="utf-8")
        health_path = self.root / "opt/tg-bot-go/state/cookie-health.json"
        health_path.write_text(json.dumps({"version": 1, "results": {"yt": {"status": "ok"}}}), encoding="utf-8")
        sensitive = self.root / "opt/tg-bot-go/state/session.json"
        sensitive.write_text('{"token":"not-a-credential"}', encoding="utf-8")

        backup = self.run_upgrade()
        first_manifest = json.loads((backup / "state-manifest.json").read_text(encoding="utf-8"))
        self.assertEqual(set(first_manifest), {"task-ledger.json"})
        self.assertFalse((backup / "state/session.json").exists())
        self.assertFalse((backup / "files/opt/tg-bot-go/config.yaml").exists())
        # Simulate post-upgrade receipts and state written before rollback window.
        updated_records = array_records + [
            {"id": "done-after-upgrade", "task": {"id": "done-after-upgrade"}, "status": "done",
             "queue": {"state": "completed"}, "deliveries": [{"status": "done", "external_id": "BV1new"}]},
        ]
        self.ledger.write_text(json.dumps(updated_records), encoding="utf-8")
        health_path.write_text(json.dumps({"version": 1, "results": {"yt": {"status": "ok"}, "x": {"status": "valid"}}}), encoding="utf-8")
        self.services.states["idol-monitor.service"] = False
        self.services.states["showroom-upload.timer"] = False

        pre_backup = upgrade.rollback(self.root, self.services, backup)
        self.assertTrue(pre_backup.name.startswith("gotorelay-pre-rollback-"))
        self.assertEqual((self.root / upgrade.FILES["go/gotobot"]).read_bytes(), self.old_binary)
        # Latest live ledger receipts and cookie-health must NOT be overwritten.
        live_ledger = json.loads(self.ledger.read_text(encoding="utf-8"))
        self.assertEqual([r["id"] for r in live_ledger], ["uncertain-1", "done-after-upgrade"])
        self.assertEqual(live_ledger[1]["deliveries"][0]["external_id"], "BV1new")
        self.assertIn("valid", health_path.read_text(encoding="utf-8"))
        # Pre-rollback backup keeps only the ledger evidence. Credentials and
        # other runtime state remain live and are never copied into the backup.
        state_manifest = json.loads((pre_backup / "state-manifest.json").read_text(encoding="utf-8"))
        self.assertEqual(state_manifest["task-ledger.json"]["sha256"], upgrade.digest(self.ledger))
        self.assertEqual(set(state_manifest), {"task-ledger.json"})
        self.assertFalse((pre_backup / "state/ops-accounts.json").exists())
        self.assertFalse((pre_backup / "state/cookie-health.json").exists())
        self.assertFalse((pre_backup / "state/session.json").exists())
        self.assertFalse((pre_backup / "files/opt/tg-bot-go/config.yaml").exists())
        self.assertIn("opt/tg-bot-go/config.yaml", json.loads((pre_backup / "config-digests.json").read_text(encoding="utf-8")))
        self.assertIn("not-a-credential", sensitive.read_text(encoding="utf-8"))
        self.assertEqual(
            (pre_backup / "files/opt/tg-bot-go/tgbot").read_bytes(),
            (self.release / "go/gotobot").read_bytes(),
        )

    def test_rollback_blocks_when_array_ledger_or_accounts_has_v023_fields(self):
        self.ledger.write_text(json.dumps([
            {"id": "t1", "status": "done", "queue": {"state": "completed"}},
        ]), encoding="utf-8")
        backup = self.run_upgrade()
        new_binary = (self.release / "go/gotobot").read_bytes()
        self.services.states["idol-monitor.service"] = False
        self.services.states["showroom-upload.timer"] = False

        # Case 1: ledger has new dispatch backoff metadata.
        self.ledger.write_text(json.dumps([
            {"id": "t1", "status": "done", "queue": {"state": "completed", "dispatch_attempts": 2}},
        ]), encoding="utf-8")
        with self.assertRaises(upgrade.LedgerUnsafe):
            upgrade.rollback(self.root, self.services, backup)
        self.assertTrue(self.services.active("tgbot.service"))
        self.assertEqual((self.root / upgrade.FILES["go/gotobot"]).read_bytes(), new_binary)

        # Case 2: ledger clean, ops-accounts.json has disabled rule carrying new bilibili_line.
        self.ledger.write_text(json.dumps([
            {"id": "t1", "status": "done", "queue": {"state": "completed"}},
        ]), encoding="utf-8")
        accounts_path = self.root / "opt/tg-bot-go/state/ops-accounts.json"
        accounts_path.write_text(json.dumps({
            "room_rules": {"r1": {"bilibili_enabled": False, "bilibili_line": "bda2"}},
        }), encoding="utf-8")
        with self.assertRaises(upgrade.LedgerUnsafe):
            upgrade.rollback(self.root, self.services, backup)
        self.assertTrue(self.services.active("tgbot.service"))
        self.assertEqual((self.root / upgrade.FILES["go/gotobot"]).read_bytes(), new_binary)

    def test_rollback_failure_modes_and_unified_data_dir(self):
        data_dir = self.root / "var/lib/gotorelay"
        (data_dir / "config").mkdir(parents=True, exist_ok=True)
        (data_dir / "state").mkdir(parents=True, exist_ok=True)
        (data_dir / "backups").mkdir(parents=True, exist_ok=True)
        (data_dir / "config/config.yaml").write_text("state_dir: state\n", encoding="utf-8")
        ledger_path = data_dir / "state/task-ledger.json"
        ledger_path.write_text(json.dumps([{"id": "u1", "status": "done", "queue": {"state": "completed"}}]), encoding="utf-8")
        accounts_path = data_dir / "state/ops-accounts.json"

        with mock.patch.object(upgrade, "verify", return_value={"commit": "a" * 40}):
            backup = upgrade.deploy(self.release, self.root, self.services, self.expected, data_dir=data_dir)
        self.assertEqual(backup.parent, data_dir / "backups")

        # Corrupt ops-accounts.json blocks before stopping Go.
        self.services.states["idol-monitor.service"] = False
        self.services.states["showroom-upload.timer"] = False
        accounts_path.write_text("{corrupt", encoding="utf-8")
        with self.assertRaises(ValueError):
            upgrade.rollback(self.root, self.services, backup, data_dir=data_dir)
        self.assertTrue(self.services.active("tgbot.service"))

        # Valid accounts mutated during tgbot stop blocks and preserves binaries & pre-rollback backup.
        accounts_path.write_text(json.dumps({"room_rules": {}}), encoding="utf-8")
        orig_stop = self.services.stop

        def mutate_accounts_on_stop(name):
            orig_stop(name)
            if name == "tgbot.service":
                accounts_path.write_text(json.dumps({"room_rules": {"r1": {"bilibili_line": "bda2"}}}), encoding="utf-8")

        with mock.patch.object(self.services, "stop", side_effect=mutate_accounts_on_stop):
            with self.assertRaises(upgrade.UpgradeError):
                upgrade.rollback(self.root, self.services, backup, data_dir=data_dir)
        self.assertEqual((self.root / upgrade.FILES["go/gotobot"]).read_bytes(), (self.release / "go/gotobot").read_bytes())

    def test_auto_rollback_blocks_when_accounts_modified_on_failed_startup(self):
        accounts_path = self.root / "opt/tg-bot-go/state/ops-accounts.json"
        accounts_path.write_text(json.dumps({"room_rules": {}}), encoding="utf-8")
        self.services.bad_health = True
        orig_start = self.services.start

        def mutate_accounts_on_start(name):
            orig_start(name)
            if name == "tgbot.service":
                accounts_path.write_text(json.dumps({"room_rules": {"r1": {"bilibili_submit": "web"}}}), encoding="utf-8")

        with mock.patch.object(self.services, "start", side_effect=mutate_accounts_on_start):
            with self.assertRaises(upgrade.UpgradeError):
                self.run_upgrade()
        # Because state changed during startup, auto-rollback stops instead of downgrading.
        self.assertEqual((self.root / upgrade.FILES["go/gotobot"]).read_bytes(), (self.release / "go/gotobot").read_bytes())
        self.assertIn("web", accounts_path.read_text(encoding="utf-8"))

    def test_rollback_failed_health_reports_retained_pre_rollback_backup_and_rejects_state_symlink(self):
        self.ledger.write_text(json.dumps([{"id": "u1", "status": "done", "queue": {"state": "completed"}}]), encoding="utf-8")
        backup = self.run_upgrade()
        self.services.states["idol-monitor.service"] = False
        self.services.states["showroom-upload.timer"] = False

        # Reject symlink inside state tree before stopping Go.
        with mock.patch.object(upgrade.Path, "is_symlink", autospec=True,
                               side_effect=lambda p: p.name == "task-ledger.json"):
            with self.assertRaises(upgrade.UpgradeError):
                upgrade.rollback(self.root, self.services, backup)
        self.assertTrue(self.services.active("tgbot.service"))

        # Failed health after restore preserves latest data & prints pre-rollback backup path.
        self.services.bad_health = True
        with self.assertRaises(upgrade.UpgradeError) as ctx:
            upgrade.rollback(self.root, self.services, backup)
        self.assertIn("gotorelay-pre-rollback-", str(ctx.exception))
        self.assertEqual(json.loads(self.ledger.read_text(encoding="utf-8"))[0]["id"], "u1")

    def test_mcp_service_blocks_until_stopped_and_enabled_companions_resume(self):
        self.services.enabled_units = {"showroom-recorder.service", "gotorelay-mcp.service"}
        self.services.states["gotorelay-mcp.service"] = True
        with self.assertRaises(upgrade.UpgradeError):
            self.run_upgrade()
        self.services.states["gotorelay-mcp.service"] = False
        backup = self.run_upgrade()
        self.assertFalse(self.services.active("showroom-recorder.service"))
        self.assertTrue(self.services.active("gotorelay-mcp.service"))
        self.assertFalse(self.services.active("streamlink-recorder.service"))

        self.services.states.update({
            "idol-monitor.service": False,
            "showroom-upload.timer": False,
            "showroom-recorder.service": False,
            "gotorelay-mcp.service": False,
        })
        upgrade.rollback(self.root, self.services, backup)
        self.assertFalse(self.services.active("showroom-recorder.service"))
        self.assertTrue(self.services.active("gotorelay-mcp.service"))

    def test_sqlite_runtime_backup_sqlite_error_cleans_temp_and_keeps_go_and_recorders(self):
        db = self.make_runtime_db()
        target = self.root / "backup-fail/gotorelay.db"
        with mock.patch.object(upgrade.sqlite3, "connect", side_effect=sqlite3.OperationalError("wal locked")):
            with self.assertRaisesRegex(upgrade.UpgradeError, "backup failed"):
                upgrade._backup_sqlite_database(db, target)
        self.assertFalse(target.exists())
        self.assertEqual(list(target.parent.glob(".gotorelay-db-*")), [])

        # Active recorder blocks sqlite_runtime upgrade and rollback without stopping Go or killing recorder.
        for recorder in ("showroom-recorder.service", "streamlink-recorder.service"):
            with self.subTest(recorder=recorder):
                self.services.states[recorder] = True
                with mock.patch.object(self.services, "stop", wraps=self.services.stop) as stop:
                    with self.assertRaisesRegex(upgrade.UpgradeError, "still active"):
                        self.run_sqlite_upgrade()
                    stop.assert_not_called()
                self.assertTrue(self.services.active("tgbot.service"))
                self.assertTrue(self.services.active(recorder))
                self.services.states[recorder] = False

    def test_sqlite_runtime_validates_per_target_replay_quarantine(self):
        db = self.ledger.parent / "gotorelay.db"
        schema = Path(__file__).resolve().parents[1] / "apps/gotobot/internal/store/schema.sql"
        with closing(sqlite3.connect(db)) as conn:
            conn.executescript(schema.read_text(encoding="utf-8"))
            conn.execute("INSERT INTO collector_replay_runs(id,source_key,room_id,target_id,target_json,status,last_error,updated_at) "
                         "VALUES('r','source','room','target','{}','attention','uncertain_delivery',100)")
            conn.execute("INSERT INTO collector_replay_messages(replay_id,external_key,status,updated_at,record_json) "
                         "VALUES('r','k','sending',90,'{}')")
            conn.commit()
            upgrade.sqlite_runtime_snapshot(db)
            for change in ("updated_at=80", "last_error='other'", "status='completed'"):
                conn.execute("UPDATE collector_replay_runs SET status='attention',last_error='uncertain_delivery',updated_at=100")
                conn.execute("UPDATE collector_replay_runs SET " + change)
                conn.commit()
                with self.assertRaisesRegex(upgrade.UpgradeError, "send in progress"):
                    upgrade.sqlite_runtime_snapshot(db)

    def test_sqlite_runtime_validates_per_target_receipt_and_orphaned_artifact(self):
        db = self.ledger.parent / "gotorelay.db"
        schema = Path(__file__).resolve().parents[1] / "apps/gotobot/internal/store/schema.sql"
        with closing(sqlite3.connect(db)) as conn:
            conn.execute("PRAGMA journal_mode=WAL")
            conn.executescript(schema.read_text(encoding="utf-8"))
            conn.execute(
                "INSERT INTO tasks(id,dedupe_key,request_fingerprint,site,account,content_id,status,payload_json,queue_state,created_at,updated_at) "
                "VALUES ('t1','dk1','fp1','x','a','c1','delivered','{}','completed',1,1)"
            )
            # Valid Bilibili receipt passes.
            conn.execute(
                "INSERT INTO task_deliveries(id,task_id,target_type,target_key,status,external_id,external_url,remote_state,receipt_at,updated_at) "
                "VALUES ('d1','t1','bilibili','bili:1','succeeded','BV1234567890','https://www.bilibili.com/video/BV1234567890','0',100,100)"
            )
            conn.commit()
        upgrade.sqlite_runtime_snapshot(db)

        # Historical cleanup can leave a stale queue label after completion.
        with closing(sqlite3.connect(db)) as conn:
            conn.execute("UPDATE tasks SET status='cleaned',queue_state='blocked',queue_finished_at=100")
            conn.execute("INSERT INTO task_artifacts(task_id,file_path,artifact_state,managed_by_bot) "
                         "VALUES('t1','fixture','deleted',1)")
            conn.commit()
            upgrade.sqlite_runtime_snapshot(db)
            for change, restore in (
                ("UPDATE tasks SET queue_finished_at=0", "UPDATE tasks SET queue_finished_at=100"),
                ("UPDATE tasks SET queue_lease_until=1", "UPDATE tasks SET queue_lease_until=0"),
                ("UPDATE task_artifacts SET artifact_state='ready'", "UPDATE task_artifacts SET artifact_state='deleted'"),
                ("UPDATE task_deliveries SET status='failed'", "UPDATE task_deliveries SET status='succeeded'"),
            ):
                conn.execute(change)
                conn.commit()
                with self.assertRaisesRegex(upgrade.UpgradeError, "blocked work"):
                    upgrade.sqlite_runtime_snapshot(db)
                conn.execute(restore)
                conn.commit()

        # Unverified Bilibili succeeded receipt (missing receipt_at / bad URL) is rejected.
        with closing(sqlite3.connect(db)) as conn:
            conn.execute("UPDATE task_deliveries SET external_url='https://bad.example' WHERE id='d1'")
            conn.commit()
        with self.assertRaisesRegex(upgrade.UpgradeError, "unverified succeeded delivery receipt"):
            upgrade.sqlite_runtime_snapshot(db)

        # Restore valid receipt, inject orphaned delivery on minimal table without FK enforcement.
        with closing(sqlite3.connect(db)) as conn:
            conn.execute("UPDATE task_deliveries SET external_url='https://www.bilibili.com/video/BV1234567890' WHERE id='d1'")
            conn.execute("PRAGMA foreign_keys=OFF")
            conn.execute("INSERT INTO task_artifacts(task_id,file_path) VALUES ('missing-task','/tmp/x.mp4')")
            conn.commit()
        with self.assertRaisesRegex(upgrade.UpgradeError, "foreign key|orphaned artifact"):
            upgrade.sqlite_runtime_snapshot(db)

    def test_sqlite_runtime_rollback_preserves_new_receipts_credentials_and_handles_rollback_failure(self):
        db = self.make_runtime_db()
        cred = self.root / "opt/tg-bot-go/state/session.json"
        cred.write_text('{"token":"initial"}', encoding="utf-8")
        backup = self.run_sqlite_upgrade()

        # Simulate post-upgrade new receipt and rotated credential.
        with closing(sqlite3.connect(db)) as conn:
            conn.execute("INSERT INTO tasks(id,status,queue_state) VALUES ('post-upgrade','delivered','completed')")
            conn.execute("INSERT INTO task_deliveries VALUES ('r2','post-upgrade','succeeded','new verified receipt')")
            conn.commit()
        cred.write_text('{"token":"rotated"}', encoding="utf-8")

        # Concurrent DB change during pre-rollback backup aborts before stopping Go.
        orig_backup = upgrade._backup_sqlite_database
        def mutate_during_rb_backup(source, target):
            res = orig_backup(source, target)
            with closing(sqlite3.connect(db)) as conn:
                conn.execute("UPDATE task_deliveries SET receipt='changed mid-backup' WHERE id='r2'")
                conn.commit()
            return res
        with mock.patch.object(upgrade, "_backup_sqlite_database", side_effect=mutate_during_rb_backup),                 mock.patch.object(self.services, "stop", wraps=self.services.stop) as stop:
            with self.assertRaisesRegex(upgrade.UpgradeError, "changed during pre-rollback backup"):
                upgrade.rollback(self.root, self.services, backup, sqlite_runtime=True)
            stop.assert_not_called()
        self.assertTrue(self.services.active("tgbot.service"))

        # Rollback restart failure still preserves latest DB, new receipts, and rotated credentials.
        self.services.bad_health = True
        with self.assertRaisesRegex(upgrade.UpgradeError, "rollback failed; latest data preserved in .*gotorelay-pre-rollback-"):
            upgrade.rollback(self.root, self.services, backup, sqlite_runtime=True)
        with closing(sqlite3.connect(db)) as conn:
            self.assertEqual(conn.execute("SELECT receipt FROM task_deliveries WHERE id='r2'").fetchone()[0], "changed mid-backup")
            self.assertEqual(conn.execute("SELECT status,receipt FROM task_deliveries WHERE id='r1'").fetchone(), ("uncertain", "raw receipt evidence"))
        self.assertEqual(cred.read_text(encoding="utf-8"), '{"token":"rotated"}')

    def test_trusted_component_baseline_rejects_mismatched_companion(self):
        with mock.patch.object(upgrade, "verify", return_value={"commit": "a" * 40}), \
                mock.patch.object(upgrade, "BASELINE_SHA256", self.expected), \
                mock.patch.dict(upgrade.TRUSTED_COMPONENT_SHA256, {
                    "opt/tg-bot-go/tgbot": self.expected,
                    "opt/idol-monitor/instagram_pool.py": "0" * 64,
                }, clear=True):
            with self.assertRaisesRegex(upgrade.UpgradeError, "instagram_pool.py differs from its reviewed trusted baseline"):
                upgrade.preflight(self.release, self.root, self.services, self.expected)


class RealSystemdTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        (self.root / ".gotorelay-disposable").touch()
        self.release = self.root / "release"
        for source, target in upgrade.files_for_release(self.release).items():
            p = self.release / source
            p.parent.mkdir(parents=True, exist_ok=True)
            p.write_bytes(("new:" + source).encode())
            old = self.root / target
            old.parent.mkdir(parents=True, exist_ok=True)
            if source in ("go/gotobot", "monitor/instagram_pool.py"):
                old.write_bytes(("old:" + source).encode())
        self.ledger = self.root / "opt/tg-bot-go/state/task-ledger.json"
        self.ledger.parent.mkdir(parents=True, exist_ok=True)
        self.ledger.write_text(json.dumps([
            {"id": "t1", "status": "done", "queue": {"state": "completed"}},
        ]), encoding="utf-8")
        for rel in ("opt/tg-bot-go/config.yaml", "opt/idol-monitor/config.yaml"):
            config = self.root / rel
            config.parent.mkdir(parents=True, exist_ok=True)
            config.write_text("enabled: false\n", encoding="utf-8")
        self.proc_root = self.root / "proc"
        self.cgroup_root = self.root / "sys/fs/cgroup"
        self.tgbot_exe = self.proc_root / "4242/exe"
        self.tgbot_exe.parent.mkdir(parents=True, exist_ok=True)
        self.old_binary = (self.root / upgrade.FILES["go/gotobot"]).read_bytes()
        self.tgbot_exe.write_bytes(self.old_binary)
        self.expected = hashlib.sha256(self.old_binary).hexdigest()
        self.systemd = upgrade.Systemd(proc_root=self.proc_root, cgroup_root=self.cgroup_root)

    @staticmethod
    def _show_output(load_state="loaded", active_state="inactive", main_pid="0", control_group=""):
        return (
            f"LoadState={load_state}\n"
            f"ActiveState={active_state}\n"
            f"MainPID={main_pid}\n"
            f"ControlGroup={control_group}\n"
        )

    def _make_show_mock(self, unit_props=None, side_effects=None, enabled_units=None):
        unit_props = unit_props or {}
        side_effects = side_effects or {}
        enabled_units = set(enabled_units or ())
        calls = []

        def fake_run(cmd, **kwargs):
            calls.append(cmd)
            if cmd[:2] == ["systemctl", "show"]:
                unit = cmd[2]
                if unit in side_effects:
                    effect = side_effects[unit]
                    if isinstance(effect, Exception):
                        raise effect
                    return effect
                if cmd[3:] == ["-p", "MainPID", "--value"]:
                    return subprocess.CompletedProcess(cmd, 0, stdout="4242\n", stderr="")
                props = unit_props.get(unit, self._show_output())
                return subprocess.CompletedProcess(cmd, 0, stdout=props, stderr="")
            if cmd[:2] == ["systemctl", "is-enabled"]:
                unit = cmd[2]
                if unit in enabled_units:
                    return subprocess.CompletedProcess(cmd, 0, stdout="enabled\n", stderr="")
                return subprocess.CompletedProcess(cmd, 1, stdout="disabled\n", stderr="")
            if cmd[:2] == ["systemctl", "stop"]:
                unit = cmd[2]
                unit_props[unit] = self._show_output("loaded", "inactive", "0", "")
                return subprocess.CompletedProcess(cmd, 0, stdout="", stderr="")
            if cmd[:2] == ["systemctl", "start"]:
                unit = cmd[2]
                unit_props[unit] = self._show_output("loaded", "active", "4242", f"/system.slice/{unit}")
                return subprocess.CompletedProcess(cmd, 0, stdout="", stderr="")
            raise AssertionError(f"unexpected command: {cmd}")

        return fake_run, calls

    def test_systemd_active_queries_load_state_and_handles_missing_inactive_active_and_children(self):
        procs_file = self.cgroup_root / "system.slice/gotorelay-mcp.service/cgroup.procs"
        procs_file.parent.mkdir(parents=True, exist_ok=True)
        procs_file.write_text("", encoding="utf-8")

        unit_props = {
            "gotorelay-mcp.service": self._show_output("not-found", "inactive", "0", ""),
            "idol-monitor.service": self._show_output("loaded", "inactive", "0", ""),
            "showroom-upload.timer": "LoadState=loaded\nActiveState=failed\n",
            "tgbot.service": self._show_output("loaded", "active", "4242", "/system.slice/tgbot.service"),
            "showroom-recorder.service": self._show_output("not-found", "inactive", "0", ""),
        }
        fake_run, calls = self._make_show_mock(unit_props)
        with mock.patch.object(upgrade.subprocess, "run", side_effect=fake_run):
            self.assertFalse(self.systemd.active("gotorelay-mcp.service"))
            self.assertFalse(self.systemd.active("idol-monitor.service"))
            self.assertFalse(self.systemd.active("showroom-upload.timer"))
            unit_props["showroom-upload.timer"] = "LoadState=loaded\nActiveState=active\n"
            self.assertTrue(self.systemd.active("showroom-upload.timer"))
            self.assertTrue(self.systemd.active("tgbot.service"))
            with self.assertRaises(upgrade.UpgradeError):
                self.systemd.active("showroom-recorder.service")

            # Missing optional MCP unit must still enforce MainPID and cgroup checks.
            unit_props["gotorelay-mcp.service"] = self._show_output("not-found", "inactive", "9001", "")
            self.assertTrue(self.systemd.active("gotorelay-mcp.service"))

            unit_props["gotorelay-mcp.service"] = self._show_output(
                "not-found", "inactive", "0", "/system.slice/gotorelay-mcp.service"
            )
            self.assertFalse(self.systemd.active("gotorelay-mcp.service"))
            procs_file.write_text("9002\n", encoding="utf-8")
            self.assertTrue(self.systemd.active("gotorelay-mcp.service"))

        self.assertIn("-p", calls[0])
        self.assertIn("LoadState", calls[0])

    def test_systemd_active_fails_closed_on_timeout_permissions_and_malformed_output(self):
        bad_outputs = [
            "",
            "ActiveState=inactive\n",
            "LoadState=loaded\nActiveState=inactive\nMainPID=0\n",
            "LoadState=loaded\nGARBAGE\nActiveState=inactive\nMainPID=0\nControlGroup=\n",
            "LoadState=masked\nActiveState=inactive\nMainPID=0\nControlGroup=\n",
            "LoadState=error\nActiveState=inactive\nMainPID=0\nControlGroup=\n",
            "LoadState=loaded\nActiveState=unknown\nMainPID=0\nControlGroup=\n",
            "LoadState=loaded\nActiveState=inactive\nMainPID=abc\nControlGroup=\n",
            "LoadState=loaded\nActiveState=inactive\nMainPID=-1\nControlGroup=\n",
            "LoadState=loaded\nActiveState=inactive\nMainPID=0\nControlGroup=/../escape\n",
        ]
        for stdout in bad_outputs:
            fake_run, _ = self._make_show_mock({"gotorelay-mcp.service": stdout})
            with self.subTest(stdout=stdout), \
                    mock.patch.object(upgrade.subprocess, "run", side_effect=fake_run), \
                    self.assertRaises(upgrade.UpgradeError):
                self.systemd.active("gotorelay-mcp.service")

        for exc in (
            subprocess.TimeoutExpired(["systemctl", "show", "gotorelay-mcp.service"], 15),
            subprocess.CalledProcessError(1, ["systemctl", "show", "gotorelay-mcp.service"], stderr="Access denied"),
            PermissionError("access denied"),
        ):
            fake_run, _ = self._make_show_mock(side_effects={"gotorelay-mcp.service": exc})
            with self.subTest(exc=exc), \
                    mock.patch.object(upgrade.subprocess, "run", side_effect=fake_run), \
                    self.assertRaises(type(exc)):
                self.systemd.active("gotorelay-mcp.service")

    def test_preflight_and_rollback_with_real_systemd_and_missing_optional_mcp(self):
        unit_props = {
            "tgbot.service": self._show_output("loaded", "active", "4242", "/system.slice/tgbot.service"),
            "idol-monitor.service": self._show_output("loaded", "inactive", "0", ""),
            "showroom-upload.timer": "LoadState=loaded\nActiveState=inactive\n",
            "showroom-upload.service": self._show_output("loaded", "inactive", "0", ""),
            "showroom-recorder.service": self._show_output("loaded", "inactive", "0", ""),
            "streamlink-recorder.service": self._show_output("loaded", "inactive", "0", ""),
            "gotorelay-mcp.service": "LoadState=not-found\nActiveState=inactive\n",
        }
        fake_run, _ = self._make_show_mock(unit_props)
        with mock.patch.object(upgrade, "verify", return_value={"commit": "a" * 40}), \
                mock.patch.object(upgrade.subprocess, "run", side_effect=fake_run), \
                mock.patch.object(self.systemd, "healthy", return_value=True):
            upgrade.preflight(self.release, self.root, self.systemd, self.expected)
            backup = upgrade.deploy(self.release, self.root, self.systemd, self.expected)
            self.assertEqual(
                (self.root / upgrade.FILES["go/gotobot"]).read_bytes(),
                (self.release / "go/gotobot").read_bytes(),
            )
            # Simulate maintenance window before manual rollback (tgbot updated its running exe).
            self.tgbot_exe.write_bytes((self.release / "go/gotobot").read_bytes())
            for unit in upgrade.PRODUCERS:
                if unit != "gotorelay-mcp.service":
                    unit_props[unit] = self._show_output("loaded", "inactive", "0", "")
            upgrade.rollback(self.root, self.systemd, backup)
            self.assertEqual((self.root / upgrade.FILES["go/gotobot"]).read_bytes(), self.old_binary)

        # Reset resumed producers for maintenance window checks on gotorelay-mcp.service.
        for unit in upgrade.PRODUCERS:
            if unit != "gotorelay-mcp.service":
                unit_props[unit] = self._show_output("loaded", "inactive", "0", "")

        # Leftover MCP cgroup child, permission failure, timeout, and malformed output block preflight and rollback before stopping tgbot.
        procs_file = self.cgroup_root / "system.slice/gotorelay-mcp.service/cgroup.procs"
        procs_file.parent.mkdir(parents=True, exist_ok=True)
        procs_file.write_text("5555\n", encoding="utf-8")
        unit_props["gotorelay-mcp.service"] = self._show_output(
            "not-found", "inactive", "0", "/system.slice/gotorelay-mcp.service"
        )
        unit_props["tgbot.service"] = self._show_output("loaded", "active", "4242", "/system.slice/tgbot.service")
        self.tgbot_exe.write_bytes(self.old_binary)
        fake_run, _ = self._make_show_mock(unit_props)
        with mock.patch.object(upgrade, "verify", return_value={"commit": "a" * 40}), \
                mock.patch.object(upgrade.subprocess, "run", side_effect=fake_run):
            with self.assertRaises(upgrade.UpgradeError):
                upgrade.preflight(self.release, self.root, self.systemd, self.expected)
            with self.assertRaises(upgrade.UpgradeError):
                upgrade.rollback(self.root, self.systemd, backup)
            self.assertEqual(unit_props["tgbot.service"].splitlines()[1], "ActiveState=active")

        procs_file.unlink()
        for effect, expected_exc in (
            (subprocess.CalledProcessError(1, ["systemctl"], stderr="Access denied"), subprocess.CalledProcessError),
            (subprocess.TimeoutExpired(["systemctl"], 15), subprocess.TimeoutExpired),
            (subprocess.CompletedProcess(["systemctl"], 0, stdout="ActiveState=inactive\n", stderr=""), upgrade.UpgradeError),
        ):
            fake_run, _ = self._make_show_mock(unit_props, side_effects={"gotorelay-mcp.service": effect})
            with self.subTest(effect=effect), \
                    mock.patch.object(upgrade, "verify", return_value={"commit": "a" * 40}), \
                    mock.patch.object(upgrade.subprocess, "run", side_effect=fake_run):
                with self.assertRaises(expected_exc):
                    upgrade.preflight(self.release, self.root, self.systemd, self.expected)
                with self.assertRaises(expected_exc):
                    upgrade.rollback(self.root, self.systemd, backup)
                self.assertEqual(unit_props["tgbot.service"].splitlines()[1], "ActiveState=active")


if __name__ == "__main__":
    unittest.main()
