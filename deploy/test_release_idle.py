"""Safety checks for the read-only task ledger and rollback compatibility deployment gates."""

import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

from deploy.release_idle import LedgerUnsafe, check_records, require_drained, require_cutover_safe, require_rollback_compatible


class LedgerGateTest(unittest.TestCase):
    def test_cutover_preserves_production_shaped_unresolved_records(self):
        records = [
            {"id": "cleanup", "status": "cleanup_pending", "queue": {"state": "completed"},
             "deliveries": [{"status": "done", "external_id": "BVfixture", "external_url": "https://example.test/video"}],
             "artifacts": [{"state": "retained"}]},
            {"id": "historical", "status": "failed", "queue": {"state": "completed"},
             "task": {"kind": "get", "url": "https://example.test/video"},
             "deliveries": [{"status": "pending", "attempts": 0}]},
            {"id": "unknown", "status": "failed", "queue": {"state": "blocked"},
             "deliveries": [{"status": "uncertain"}], "artifacts": [{"state": "ready"}]},
        ]
        original = json.dumps(records)
        counts = require_cutover_safe(records)
        self.assertEqual(counts["uncertain"], 1)
        self.assertEqual(counts["historical_pending"], 1)
        self.assertEqual(json.dumps(records), original)
        for queue in ({"state": "running"}, {"state": "enqueued"},
                      {"state": "completed", "lease_until": "9999-01-01T00:00:00Z"}):
            with self.assertRaises(LedgerUnsafe):
                require_cutover_safe([{**records[0], "queue": queue}])
        with self.assertRaises(LedgerUnsafe):
            require_cutover_safe([{**records[0], "artifacts": [{"state": "deleting"}]}])

    def test_settled_and_uncertain_are_not_mutated(self):
        records = {"one": {"status": "done", "queue": {"state": "completed"},
                           "deliveries": [{"status": "uncertain"}]}}
        self.assertEqual(
            check_records(records),
            {"records": 1, "uncertain": 1, "pending_or_waiting": 0, "historical_pending": 0, "blocked": 0},
        )
        self.assertEqual(records["one"]["deliveries"][0]["status"], "uncertain")

    def test_historical_failed_get_pending_does_not_block_while_real_pending_still_blocks(self):
        failed_get = [
            {"id": "hist-1", "status": "failed", "queue": {"state": "completed"},
             "task": {"id": "hist-1", "kind": "get", "url": "https://example.test/video/1"},
             "deliveries": [{"status": "pending", "attempts": 0}]},
        ]
        self.assertEqual(require_drained(failed_get)["historical_pending"], 1)
        self.assertEqual(require_drained(failed_get)["pending_or_waiting"], 0)
        legacy_failed_get = {"hist-1": failed_get[0]}
        self.assertEqual(require_drained(legacy_failed_get), require_drained(failed_get))
        for blocking in (
            [{"id": "live-1", "status": "done", "queue": {"state": "completed"},
              "deliveries": [{"status": "pending"}]}],
            [{"id": "wait-1", "status": "failed", "queue": {"state": "completed"},
              "task": {"id": "wait-1", "kind": "get", "url": "https://example.test/video/wait"},
              "deliveries": [{"status": "waiting"}]}],
            [{"id": "blk-1", "status": "failed", "queue": {"state": "blocked"},
              "task": {"id": "blk-1", "kind": "get", "url": "https://example.test/video/blk"},
              "deliveries": [{"status": "pending"}]}],
        ):
            with self.subTest(blocking=blocking), self.assertRaises(LedgerUnsafe):
                require_drained(blocking)

    def test_historical_pending_requires_full_failed_before_delivery_contract(self):
        base = {
            "id": "hist-get",
            "status": "failed",
            "queue": {"state": "completed"},
            "task": {"id": "hist-get", "kind": "get", "url": "https://example.test/story/1"},
            "deliveries": [
                {"status": "pending", "attempts": 0},
                {"status": "unselected", "attempts": 0},
                {"status": "unconfigured", "attempts": 0},
            ],
        }
        settled = require_drained([base])
        self.assertEqual(settled["historical_pending"], 1)
        self.assertEqual(settled["pending_or_waiting"], 0)

        # Failed GET with both pending and waiting still blocks because waiting is preserved.
        pending_and_waiting = {
            **base,
            "deliveries": [{"status": "pending"}, {"status": "waiting"}],
        }
        counts = check_records([pending_and_waiting])
        self.assertEqual(counts["historical_pending"], 1)
        self.assertEqual(counts["pending_or_waiting"], 1)
        with self.assertRaises(LedgerUnsafe):
            require_drained([pending_and_waiting])

        non_exempt_cases = [
            # Comment 4714393014: failed forward/recording with one failed target and another pending target.
            {**base, "task": {"id": "hist-get", "kind": "forward", "media_paths": ["/tmp/a.mp4"]},
             "deliveries": [{"status": "failed", "attempts": 1}, {"status": "pending"}]},
            {**base, "task": {"id": "hist-get", "kind": "recording"},
             "deliveries": [{"status": "failed"}, {"status": "pending"}]},
            {**base, "task": {"id": "hist-get", "kind": "forward", "url": "https://example.test/story/1"},
             "deliveries": [{"status": "pending"}]},
            {**base, "task": {"id": "hist-get", "kind": "tag", "url": "https://example.test/tag"},
             "deliveries": [{"status": "pending"}]},
            # Missing task, kind, or origin URL.
            {"id": "hist-get", "status": "failed", "queue": {"state": "completed"},
             "deliveries": [{"status": "pending"}]},
            {**base, "task": {"id": "hist-get", "url": "https://example.test/story/1"}},
            {**base, "task": {"id": "hist-get", "kind": "get"}},
            {**base, "task": {"id": "hist-get", "kind": "get", "url": ""}},
            {**base, "task": {"id": "hist-get", "kind": "get", "url": "   "}},
            # Missing/non-completed queue.
            {**base, "queue": {}},
            {**base, "queue": {"state": ""}},
            # Present artifacts or artifact_paths (even deleted).
            {**base, "artifact_paths": ["/tmp/media.mp4"]},
            {**base, "artifacts": [{"state": "retained"}]},
            {**base, "artifacts": [{"state": "deleted"}]},
            # Touched sibling targets or prior target attempt/receipt.
            {**base, "deliveries": [{"status": "failed"}, {"status": "pending"}]},
            {**base, "deliveries": [{"status": "done"}, {"status": "pending"}]},
            {**base, "deliveries": [{"status": "success"}, {"status": "pending"}]},
            {**base, "deliveries": [{"status": "uncertain"}, {"status": "pending"}]},
            {**base, "deliveries": [{"status": "skipped"}, {"status": "pending"}]},
            {**base, "deliveries": [{"status": "pending", "attempts": 1}]},
            {**base, "deliveries": [{"status": "pending", "external_id": "BV1xx"}]},
            {**base, "deliveries": [{"status": "pending", "external_url": "https://t.me/c/1/2"}]},
        ]
        for case in non_exempt_cases:
            with self.subTest(case=case):
                self.assertEqual(check_records([case])["historical_pending"], 0)
                self.assertGreaterEqual(check_records([case])["pending_or_waiting"], 1)
                with self.assertRaises(LedgerUnsafe):
                    require_drained([case])
                with self.assertRaises(LedgerUnsafe):
                    require_drained({case["id"]: case})

    def test_malformed_evidence_fails_closed(self):
        base = {
            "id": "bad-1",
            "status": "failed",
            "queue": {"state": "completed"},
            "task": {"id": "bad-1", "kind": "get", "url": "https://example.test/1"},
            "deliveries": [{"status": "pending"}],
        }
        malformed_cases = [
            {**base, "artifact_paths": None},
            {**base, "artifact_paths": "/tmp/a.mp4"},
            {**base, "artifact_paths": [123]},
            {**base, "task": {"id": "bad-1", "kind": 123, "url": "https://example.test/1"}},
            {**base, "task": {"id": "bad-1", "kind": "get", "url": None}},
            {**base, "task": {"id": "bad-1", "kind": "get", "url": ["https://example.test/1"]}},
            {**base, "deliveries": [{"status": "pending", "attempts": "0"}]},
            {**base, "deliveries": [{"status": "pending", "attempts": True}]},
            {**base, "deliveries": [{"status": "pending", "attempts": False}]},
            {**base, "deliveries": [{"status": "pending", "attempts": -1}]},
            {**base, "deliveries": [{"status": "pending", "external_id": 123}]},
            {**base, "deliveries": [{"status": "pending", "external_url": None}]},
        ]
        for case in malformed_cases:
            with self.subTest(case=case), self.assertRaises(LedgerUnsafe):
                check_records([case])
            with self.subTest(legacy_case=case), self.assertRaises(LedgerUnsafe):
                require_drained({case["id"]: case})

    def test_unresolved_are_explicitly_counted(self):
        records = {"one": {"status": "failed", "queue": {"state": "blocked"},
                           "deliveries": [{"status": "pending"}, {"status": "waiting"}]}}
        self.assertEqual(check_records(records)["pending_or_waiting"], 2)
        self.assertEqual(check_records(records)["blocked"], 1)

    def test_active_and_unknown_states_block(self):
        for record in (
            {"status": "downloading"}, {"status": "uploading"},
            {"status": "pending"}, {"status": "cleanup_pending"},
            {"status": "done", "queue": {"state": "running"}},
            {"status": "done", "queue": {"state": "scheduled"}},
            {"status": "done", "deliveries": [{"status": "uploading"}]},
            {"status": "done", "artifacts": [{"state": "deleting"}]},
            {"status": "new-unknown-state"},
        ):
            with self.subTest(record=record), self.assertRaises(LedgerUnsafe):
                check_records({"one": record})

    def test_malformed_data_blocks(self):
        for value in (None, [None], {"one": None}, {"one": {"status": "done", "queue": None}},
                      {"one": {"status": "done", "deliveries": [None]}}):
            with self.subTest(value=value), self.assertRaises(LedgerUnsafe):
                check_records(value)

    def test_go_array_and_legacy_mapping_are_equivalent(self):
        record = {"id": "one", "task": {"id": "one"}, "status": "done",
                  "queue": {"state": "completed"}, "deliveries": [{"status": "uncertain"}]}
        self.assertEqual(require_drained([record]), require_drained({"one": record}))
        self.assertEqual(require_drained([])["records"], 0)
        self.assertEqual(require_drained({})["records"], 0)

    def test_corrupt_array_identity_and_unsettled_states_block(self):
        for records in (
            [{"status": "done"}],
            [{"id": "one", "status": "done"}, {"id": "one", "status": "done"}],
            [{"id": "one", "status": "done", "task": {"id": "other"}}],
            [{"id": "one", "status": "pending"}],
            [{"id": "one", "status": "failed", "deliveries": [{"status": "waiting"}]}],
            [{"id": "one", "status": "failed", "queue": {"state": "blocked"}}],
        ):
            with self.subTest(records=records), self.assertRaises(LedgerUnsafe):
                require_drained(records)

    def test_rollback_rejects_new_semantic_fields_in_each_snapshot(self):
        for extra in (
            {"queue": {"state": "completed", "dispatch_attempts": 1}},
            {"queue": {"state": "completed", "next_dispatch_at": "2026-11-26T12:00:00Z"}},
            {"deliveries": [{"status": "done", "copyright": 1}]},
            {"task": {"deliveries": [{"bilibili_dtime": 7200}]}},
            {"p3": {"route": {"bilibili_dynamic": "fixture"}}},
            {"p3": {"deliveries": [{"bilibili_no_reprint": True}]}},
            {"execution_steps": [{"phase": "download", "tool": "yt-dlp"}]},
            {"execution_steps_dropped": 2},
        ):
            record = {"id": "one", "status": "done", **extra}
            with self.subTest(extra=extra), self.assertRaises(LedgerUnsafe):
                require_rollback_compatible([record], {"room_rules": {}})

    def test_rollback_checks_account_rules_even_if_disabled(self):
        for field, value in (("bilibili_partition", 20), ("bilibili_copyright", 1),
                             ("bilibili_submit", "web"), ("bilibili_no_reprint", True)):
            with self.subTest(field=field), self.assertRaises(LedgerUnsafe):
                require_rollback_compatible([], {"room_rules": {"one": {
                    "bilibili_enabled": False, field: value}}})
        with self.assertRaises(LedgerUnsafe):
            require_rollback_compatible([], {"room_rules": None})

    def test_canceled_queue_without_dispatch_backoff_allows_rollback(self):
        record = {
            "id": "cancelled-enqueue",
            "status": "canceled",
            "queue": {"state": "completed", "next_dispatch_at": "0001-01-01T00:00:00Z"},
            "deliveries": [{"status": "skipped"}],
        }
        require_rollback_compatible([record], {"room_rules": {}})
        record["queue"]["dispatch_attempts"] = 1
        with self.assertRaises(LedgerUnsafe):
            require_rollback_compatible([record], {"room_rules": {}})

    def test_zero_defaults_and_preexisting_route_fields_are_compatible(self):
        records = [{"id": "one", "status": "done",
                    "queue": {"state": "completed", "dispatch_attempts": 0,
                              "next_dispatch_at": "0001-01-01T00:00:00Z"},
                    "deliveries": [{"status": "uncertain", "partition": 20}],
                    "p3": {"route": {"copyright": 2, "partition": 20}}}]
        require_rollback_compatible(records, {"room_rules": {"one": {
            "bilibili_copyright": 0, "bilibili_no_reprint": False, "bilibili_line": ""}}})
        records_offset = [{"id": "two", "status": "done",
                           "queue": {"state": "completed", "next_dispatch_at": "0001-01-01T00:00:00+00:00"}}]
        require_rollback_compatible(records_offset, {"room_rules": {}})

    def test_cli_accounts_gate_passes_and_blocks(self):
        script = Path(__file__).resolve().parent / "release_idle.py"
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            ledger = root / "task-ledger.json"
            accounts = root / "ops-accounts.json"
            ledger.write_text(json.dumps([{"id": "one", "status": "done", "queue": {"state": "completed"}}]), encoding="utf-8")
            accounts.write_text(json.dumps({"room_rules": {"r1": {"bilibili_line": ""}}}), encoding="utf-8")
            ok = subprocess.run([sys.executable, "-B", str(script), str(ledger), "--accounts", str(accounts)],
                                capture_output=True, text=True, check=False)
            self.assertEqual(ok.returncode, 0, ok.stdout + ok.stderr)

            accounts.write_text(json.dumps({"room_rules": {"r1": {"bilibili_line": "bda2"}}}), encoding="utf-8")
            blocked = subprocess.run([sys.executable, "-B", str(script), str(ledger), "--accounts", str(accounts)],
                                     capture_output=True, text=True, check=False)
            self.assertNotEqual(blocked.returncode, 0)
            self.assertIn("LedgerUnsafe", blocked.stderr)


if __name__ == "__main__":
    unittest.main()
