"""Offline tests of the production-derived coordinator without executing boot code."""
import ast
import copy
import contextlib
import glob
import hashlib
import json
import logging
import math
import os
import pathlib
import re
import shutil
import subprocess
import tempfile
import threading
import time
import types
import unittest
from unittest import mock

from upstream.showroom_recorder.utils.transfer_priority import load_showroom_priority

SOURCE = pathlib.Path(os.environ.get("TGBOT_SHOWROOM_TEST_SOURCE", pathlib.Path(__file__).with_name("legacy_upload_fixture.py")))
SELECTED = {
    "_write_pipeline_projection", "_pipeline_recorded_at", "_pipeline_error_code",
    "_netdisk_list", "_netdisk_items",
    "_openlist_find_entry", "_openlist_verify_file", "_pending_upload_order",
    "_netdisk_read_progress_store", "_netdisk_progress_path", "_netdisk_note_failure",
    "NetdiskError", "load_sent_registry", "_required_delete_channels",
    "_authorize_source_deletion", "_delete_authorization_valid", "safe_to_delete", "_delete_if_unchanged", "_telegram_tasks_released",
    "_tg_empty_state", "_tg_load_state", "_tg_save_state", "_tg_source_fingerprint",
    "_tg_progress_context", "_tg_key_digest", "_tg_update_item", "_tg_record_failure",
    "_tg_task_id_from_response", "_tg_task_url", "_tg_status_kind", "_tg_item_release_verified", "_tg_is_retryable",
    "_tg_retry_task", "_tg_wait_for_task", "_tg_submit_or_resume",
    "_tg_legacy_record_done", "_tg_legacy_done_part_indices", "_tg_part_identity", "_tg_remove_prepared_part", "_tg_validated_segment_duration", "send_large_video_in_parts",
    "_safe_netdisk_operation", "_openlist_check_api_code", "_openlist_token", "_openlist_req", "_openlist_header_ci", "_openlist_verify_range", "_netdisk_status_error", "_netdisk_json",
    "_file_digest", "tg_idempotency_key", "build_source", "_room_key_from_file",
    "_load_config", "_route_for", "_expected_targets", "_read_delivery_success_store",
    "_save_delivery_success_store", "_confirmed_delivery_channels", "_netdisk_source_fingerprint",
    "_local_md5", "_verified_upload_candidates", "_sync_bilibili_receipt", "_sync_acfun_receipt", "_record_verified_delivery",
    "_netdisk_effective_backend", "_upload_netdisk_via_gotobot", "_remove_verified_delivery",
    "_clear_gotobot_openlist_success_state",
    "_send_single_file_to_tg_bot_api", "_attempt_cloud_fallbacks",
    "_telegram_has_delivery_history", "_telegram_channel_due", "send_to_tg_bot_api",
    "_cut_one_part", "main", "probe_video", "discard_invalid_video",
    "remember_sent", "forget_sent", "_write_sent_registry", "_successful_targets",
    "_failed_targets", "_settled_targets", "_has_runnable_delivery", "_bilibili_receipt_valid",
    "_bilibili_allows_telegram_fallback",
}

def load_functions():
    tree = ast.parse(SOURCE.read_text(encoding="utf-8-sig"))
    selected = [n for n in tree.body if isinstance(n, (ast.FunctionDef, ast.ClassDef)) and n.name in SELECTED]
    missing = SELECTED - {n.name for n in selected}
    if missing:
        raise AssertionError("missing tested production functions: " + repr(sorted(missing)))
    ns = {
        "NETDISK_PROGRESS_BASENAME": "netdisk-progress.json",
        "NETDISK_MAX_FAILURES": 5,
        "__file__": str(SOURCE), "os": os, "json": json, "time": time, "pathlib": pathlib,
        "logging": logging, "hashlib": hashlib, "re": re, "subprocess": subprocess, "shutil": shutil,
        "glob": glob, "threading": threading,
        "load_showroom_priority": load_showroom_priority,
        "_gotobot_openlist_recording_key": lambda _room, _path: "showroom-openlist-v1:fixture",
        "_tg_json": json, "_tg_hashlib": hashlib, "_tg_os": os, "_tg_pathlib": pathlib,
        "_tg_logging": logging, "_tg_math": math, "_tg_time": time, "_tg_tempfile": tempfile, "_tg_re": re,
        "_tg_quote": __import__("urllib.parse", fromlist=["quote"]).quote,
        "TG_PART_MAX_BYTES": 20, "_TG_V1_ENDPOINT": "http://127.0.0.1:8765/api/v1/tasks",
        "_TG_V1_PRODUCER": "showroom-recorder", "_TG_V1_REQUEST_TIMEOUT": 60,
        "_TG_V1_MAX_WAIT_SECONDS": 60, "_TG_V1_MAX_RETRIES": 3, "_TG_V1_FAILURE_LIMIT": 5,
        "_TG_V1_POLL_SECONDS": 5, "_TG_V1_LEGACY_PART_BYTES": 512 * 1024 * 1024,
        "_TG_V1_FALLBACK_PART_BYTES": 128 * 1024 * 1024,
        "_tg_requests": types.SimpleNamespace(post=mock.Mock(), get=mock.Mock()),
        "_LEGACY_CONFIG_WARNING_EMITTED": False,
    }
    exec(compile(ast.Module(body=selected, type_ignores=[]), str(SOURCE), "exec"), ns)
    return ns

class CoordinatorP0Tests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = pathlib.Path(self.temp.name)
        self.media = self.root / "room_20261103_010203.mp4"
        self.media.write_bytes(b"x" * 40)
        self.state = self.root / "progress.json"
        self.ns = load_functions()
        self.ns["_tg_progress_path"] = lambda: self.state
        self.ns["SENT_REGISTRY"] = str(self.root / "sent.json")
        self.ns["BASE_DIR"] = str(self.root)
        self.ns["DELIVERY_SUCCESS_PATH"] = str(self.root / "receipts.json")
        self.ns["CONFIG_PATH"] = str(self.root / "config.json")
        self.ns["SUCCESS_LOG"] = str(self.root / "success.jsonl")
        self.ns["FAILURE_LOG"] = str(self.root / "failure.jsonl")
        self.ns["DELIVERY_SUCCESS_PATH"] = str(self.root / "receipts.json")
        self.clock = [1000.0]
        self.ns["_tg_time"] = types.SimpleNamespace(time=lambda: self.clock[0], sleep=self.advance_clock)
        self.ns["get_tgbot_api_headers"] = lambda: {"X-Auth-Token": "SENTINEL_HEADER_SECRET"}

    def test_netdisk_backend_migration_preserves_legacy_and_go_intents(self):
        choose = self.ns["_netdisk_effective_backend"]
        self.assertEqual(choose(None, {}), "legacy")
        self.assertEqual(choose("gotobot", {"backend": "legacy", "parts": {"1": {"status": "done"}}}), "legacy")
        self.assertEqual(choose("legacy", {"backend": "gotobot", "gotobot_openlist": {"task_id": "known"}}), "gotobot")
        self.assertEqual(choose("gotobot", {"backend": "legacy", "parts": {}}), "gotobot")
        with self.assertRaises(ValueError):
            choose("unknown", {})

    def test_gotobot_openlist_receipt_uses_go_strength_and_source_identity(self):
        self.initialize_deletion({"netdisk"})
        base = {
            "size": self.media.stat().st_size,
            "source_sha256": self.ns["_file_digest"](str(self.media), "sha256"),
            "file_id": "/archive/room/" + self.media.name,
            "remote_path": "/archive/room/" + self.media.name,
            "backend": "gotobot", "producer_id": "showroom-openlist",
            "target_id": "openlist:archive", "task_id": "api-v1-20261125-120000.000-a1",
            "receipt_verified_at": "2026-11-25T12:01:00Z",
        }
        for strength, state, expected in (
            ("hash", "verified:hash:sha256", True),
            ("range_sample", "verified:range_sample", True),
            ("size_only", "verified:size_only", False),
        ):
            with self.subTest(strength=strength):
                store = self.ns["_read_delivery_success_store"]()[0]
                store["sources"].pop(self.fingerprint, None)
                self.ns["_save_delivery_success_store"](store)
                self.ns["_record_verified_delivery"](
                    str(self.media), "teldrive_openlist", **base,
                    receipt_strength=strength, remote_state=state,
                )
                confirmed = self.ns["_confirmed_delivery_channels"](str(self.media))
                self.assertEqual("teldrive_openlist" in confirmed, expected)

    def test_gotobot_intent_is_saved_before_submit_and_restart_freezes_unknown_id(self):
        class SimulatedCrash(BaseException):
            pass

        class DelegationUncertain(RuntimeError):
            pass

        snapshots = []
        self.ns["_netdisk_save_state"] = lambda state: snapshots.append(copy.deepcopy(state))
        self.ns["_netdisk_source_fingerprint"] = lambda _path: "fixture-fingerprint"
        self.ns["_file_digest"] = lambda _path, _algorithm: "a" * 64
        self.ns["_room_key_from_file"] = lambda _path: "room"
        self.ns["_record_netdisk"] = mock.Mock()
        self.ns["_record_verified_delivery"] = mock.Mock()
        self.ns["DelegationPending"] = type("DelegationPending", (RuntimeError,), {})
        self.ns["DelegationUncertain"] = DelegationUncertain
        state = {"source_fingerprint": "fixture-fingerprint", "backend": "gotobot", "next_retry_at": 0}
        cfg = {"target_id": "openlist:archive"}

        def crash_after_intent(**kwargs):
            kwargs["persist_intent"]("showroom-openlist-v1:fixture")
            self.assertTrue(snapshots[-1]["gotobot_openlist"]["submission_started"])
            self.assertEqual(snapshots[-1]["gotobot_openlist"].get("task_id"), None)
            raise SimulatedCrash()

        self.ns["_gotobot_openlist_submit_or_read"] = crash_after_intent
        with self.assertRaises(SimulatedCrash):
            self.ns["_upload_netdisk_via_gotobot"](
                str(self.media), cfg, state, "fixture-fingerprint", "a" * 64, 40)
        self.assertTrue(snapshots[-1]["gotobot_openlist"]["submission_started"])

        def resumed_without_id(**kwargs):
            self.assertTrue(kwargs["submission_started"])
            self.assertEqual(kwargs["task_id"], "")
            raise DelegationUncertain("unknown submission; reconcile")

        self.ns["_gotobot_openlist_submit_or_read"] = resumed_without_id
        self.assertFalse(self.ns["_upload_netdisk_via_gotobot"](
            str(self.media), cfg, state, "fixture-fingerprint", "a" * 64, 40))
        self.assertTrue(state["blocked"])
        self.assertTrue(state["gotobot_openlist"]["blocked"])
        self.assertIsNone(state["gotobot_openlist"].get("task_id"))
        self.ns["_record_verified_delivery"].assert_not_called()

    def test_gotobot_openlist_legacy_cached_receipt_recovers_by_saved_task_id(self):
        self.ns["_netdisk_source_fingerprint"] = lambda _path: "fixture-fingerprint"
        self.ns["_file_digest"] = lambda _path, _algorithm: "a" * 64
        self.ns["_room_key_from_file"] = lambda _path: "room"
        self.ns["_gotobot_openlist_recording_key"] = lambda _room, _path: "showroom-openlist-v1:key"
        self.ns["_netdisk_save_state"] = mock.Mock()
        self.ns["_record_netdisk"] = mock.Mock()
        self.ns["_record_verified_delivery"] = mock.Mock()
        self.ns["DelegationPending"] = type("DelegationPending", (RuntimeError,), {})
        self.ns["DelegationUncertain"] = type("DelegationUncertain", (RuntimeError,), {})
        receipt = {
            "remote_path": "/archive/room/" + self.media.name, "remote_state": "verified:hash",
            "receipt_strength": "hash", "receipt_verified_at": "2026-11-25T12:01:00Z",
        }
        readback = mock.Mock(return_value=receipt)
        self.ns["_gotobot_openlist_submit_or_read"] = readback
        saved_task = "api-v1-20261125-120000.000-a1"
        state = {
            "source_fingerprint": "fixture-fingerprint", "backend": "gotobot",
            "finalize_status": "done", "next_retry_at": 0,
            "gotobot_openlist": {
                "target_id": "openlist:archive", "task_id": saved_task,
                "source_sha256": "a" * 64, "submission_started": True,
                # Pre-identity caches were written before this recovery guard existed.
                "receipt": receipt,
            },
        }

        result = self.ns["_upload_netdisk_via_gotobot"](
            str(self.media), {"target_id": "openlist:archive"}, state,
            "fixture-fingerprint", "a" * 64, self.media.stat().st_size,
        )

        self.assertTrue(result)
        readback.assert_called_once()
        self.assertEqual(readback.call_args.kwargs["task_id"], saved_task)
        self.assertTrue(readback.call_args.kwargs["submission_started"])
        identity = state["gotobot_openlist"]["receipt_identity"]
        self.assertEqual(identity["task_id"], saved_task)
        self.assertEqual(identity["source_sha256"], "a" * 64)

    def test_failed_gotobot_refresh_revokes_previous_openlist_cleanup_proof(self):
        self.initialize_deletion({"netdisk"})
        self.ns["_record_verified_delivery"](
            str(self.media), "teldrive_openlist",
            file_id="/archive/room/" + self.media.name,
            remote_path="/archive/room/" + self.media.name,
            source_sha256=self.ns["_file_digest"](str(self.media), "sha256"),
            size=self.media.stat().st_size, backend="gotobot",
            task_id="api-v1-20261125-120000.000-a1",
            producer_id="showroom-openlist", target_id="openlist:archive",
            receipt_strength="hash", remote_state="verified:hash",
            receipt_verified_at="2026-11-25T12:01:00Z",
        )
        self.assertIn("teldrive_openlist", self.ns["_confirmed_delivery_channels"](str(self.media)))
        self.ns["_remove_verified_delivery"](str(self.media), "teldrive_openlist")
        self.assertNotIn("teldrive_openlist", self.ns["_confirmed_delivery_channels"](str(self.media)))
        store, corrupt = self.ns["_read_delivery_success_store"]()
        self.assertFalse(corrupt)
        self.assertNotIn("delete_authorization", store["sources"][self.fingerprint])

    def test_finalized_gotobot_cache_without_task_id_fails_closed_without_post(self):
        self.ns["_netdisk_source_fingerprint"] = lambda _path: "fixture-fingerprint"
        self.ns["_file_digest"] = lambda _path, _algorithm: "a" * 64
        self.ns["_room_key_from_file"] = lambda _path: "room"
        self.ns["_netdisk_save_state"] = mock.Mock()
        self.ns["_record_netdisk"] = mock.Mock()
        self.ns["_gotobot_openlist_submit_or_read"] = mock.Mock(return_value={
            "remote_path": "/archive/room/" + self.media.name,
            "remote_state": "verified:hash", "receipt_strength": "hash",
            "receipt_verified_at": "2026-11-25T12:01:00Z",
        })
        self.ns["DelegationPending"] = type("DelegationPending", (RuntimeError,), {})
        self.ns["DelegationUncertain"] = type("DelegationUncertain", (RuntimeError,), {})
        state = {
            "source_fingerprint": "fixture-fingerprint", "backend": "gotobot",
            "finalize_status": "done", "file_id": "/archive/room/" + self.media.name,
            "gotobot_openlist": {
                "target_id": "openlist:archive", "source_sha256": "a" * 64,
                "receipt": {"remote_path": "/archive/room/" + self.media.name},
            },
        }

        result = self.ns["_upload_netdisk_via_gotobot"](
            str(self.media), {"target_id": "openlist:archive"}, state,
            "fixture-fingerprint", "a" * 64, self.media.stat().st_size,
        )

        self.assertFalse(result)
        self.ns["_gotobot_openlist_submit_or_read"].assert_not_called()
        self.assertTrue(state["blocked"])
        self.assertEqual(state["finalize_status"], "pending")
        self.assertNotIn("file_id", state)

    def advance_clock(self, seconds):
        self.clock[0] += seconds

    def receipt(self, task_id="known", **changes):
        value = {
            "task_id": task_id, "status": "done", "terminal": True,
            "required_deliveries_complete": True, "source_disposition": "caller_may_delete",
            "failed_deliveries": 0, "uncertain_deliveries": 0, "pending_deliveries": 0,
            "queue": {"state": "completed"},
            "deliveries": [{"platform": "telegram", "required": True, "status": "done"}],
        }
        value.update(changes)
        return value

    def response(self, value, code=200):
        return types.SimpleNamespace(status_code=code, json=lambda: copy.deepcopy(value), headers={})

    def initialize_deletion(self, targets):
        self.expected = set(targets)
        self.config = {
            "bilibili_upload": True, "tg_upload": True,
            "acfun_upload": "acfun" in targets, "acfun": {"rooms": ["room"]}, "biliup": {},
            "netdisk_upload": "netdisk" in targets, "google_drive_upload": "google_drive" in targets,
            "upload_routes": {"default": sorted(targets)},
        }
        pathlib.Path(self.ns["CONFIG_PATH"]).write_text(json.dumps(self.config), encoding="utf-8")
        pathlib.Path(self.ns["DELIVERY_SUCCESS_PATH"]).unlink(missing_ok=True)
        self.fingerprint = self.ns["_netdisk_source_fingerprint"](str(self.media))

    def add_receipt(self, channel, strict=True):
        metadata = {
            "size": self.media.stat().st_size,
            "source_sha256": self.ns["_file_digest"](str(self.media), "sha256"),
            "remote_receipt": "verified-test-remote-id", "file_id": "verified-file-id",
            "md5": self.ns["_local_md5"](str(self.media)),
            "remote_path": "Showroom录播/room/" + self.media.name,
        }
        if channel == "telegram" and strict:
            metadata["receipt_contract_version"] = 1
        self.ns["_record_verified_delivery"](str(self.media), channel, **metadata)

    def manifest(self):
        return self.ns["_read_delivery_success_store"]()[0]

    def test_bilibili_alone_never_releases_required_telegram(self):
        self.initialize_deletion({"bilibili", "tg"})
        self.add_receipt("bilibili")
        self.assertFalse(self.ns["safe_to_delete"](str(self.media))[0])
        self.assertNotIn("delete_authorization", self.manifest()["sources"][self.fingerprint])

    def test_disabled_telegram_is_removed_from_expected_and_delete_receipts(self):
        self.initialize_deletion({"bilibili", "tg", "netdisk"})
        self.config["tg_upload"] = False
        pathlib.Path(self.ns["CONFIG_PATH"]).write_text(json.dumps(self.config), encoding="utf-8")
        self.assertEqual(
            self.ns["_expected_targets"](str(self.media)), {"bilibili", "netdisk"}
        )
        self.assertEqual(
            self.ns["_required_delete_channels"]({"bilibili", "netdisk"}),
            {"bilibili", "teldrive_openlist"},
        )
        self.add_receipt("bilibili")
        self.add_receipt("teldrive_openlist")
        self.assertTrue(self.ns["safe_to_delete"](str(self.media))[0])
        self.assertNotIn("telegram", self.manifest()["sources"][self.fingerprint]["delete_authorization"]["required_channels"])

    def test_disabled_telegram_never_submits_new_video(self):
        self.setup_main_io()
        self.initialize_deletion({"bilibili", "tg", "netdisk"})
        self.config["tg_upload"] = False
        pathlib.Path(self.ns["CONFIG_PATH"]).write_text(json.dumps(self.config), encoding="utf-8")
        self.add_bilibili_log()
        self.add_receipt("bilibili")
        self.add_receipt("teldrive_openlist")
        self.ns["probe_video"] = mock.Mock(return_value=(True, ""))
        self.ns["_attempt_cloud_fallbacks"] = mock.Mock(return_value=True)
        self.ns["send_to_tg_bot_api"] = mock.Mock(side_effect=AssertionError("preview upload must be disabled"))
        self.ns["main"]()
        self.ns["send_to_tg_bot_api"].assert_not_called()
        self.assertTrue(self.media.exists())  # Unknown fuser result remains a deletion veto.

    def test_disabled_telegram_retains_source_while_old_task_may_hold_it(self):
        self.initialize_deletion({"bilibili", "tg", "netdisk"})
        self.config["tg_upload"] = False
        pathlib.Path(self.ns["CONFIG_PATH"]).write_text(json.dumps(self.config), encoding="utf-8")
        self.add_receipt("bilibili")
        self.add_receipt("teldrive_openlist")
        state = self.ns["_tg_empty_state"]()
        fingerprint = self.ns["_tg_source_fingerprint"](str(self.media))
        state["sources"][fingerprint] = {"basename": self.media.name, "items": {
            "old-part": {"task_id": "known-old-task", "status": "uploading"}
        }, "segments": {}}
        self.ns["_tg_save_state"](state)
        self.assertFalse(self.ns["safe_to_delete"](str(self.media))[0])
        self.assertNotIn("delete_authorization", self.manifest()["sources"][self.fingerprint])

    def test_every_selected_cloud_and_other_target_needs_receipt(self):
        for target, receipt in (("netdisk", "teldrive_openlist"), ("google_drive", "google_drive"), ("acfun", "acfun")):
            with self.subTest(target=target):
                self.initialize_deletion({"bilibili", "tg", target})
                self.add_receipt("bilibili")
                self.add_receipt("telegram")
                self.assertFalse(self.ns["safe_to_delete"](str(self.media))[0])
                if target == "acfun":
                    entry = {
                        "target": "acfun",
                        "file_path": str(self.media),
                        "status": "success",
                        "outcome": "verified",
                        "source_fingerprint": self.ns["_file_digest"](str(self.media), "sha256"),
                        "remote_receipt": "ac123456",
                    }
                    pathlib.Path(self.ns["SUCCESS_LOG"]).write_text(json.dumps(entry) + "\n", encoding="utf-8")
                else:
                    self.add_receipt(receipt)
                self.assertTrue(self.ns["safe_to_delete"](str(self.media))[0])

    def test_acfun_room_route_matching_is_case_insensitive(self):
        self.initialize_deletion({"bilibili", "acfun", "tg"})
        self.config["upload_routes"] = {"ROOM": ["bilibili", "acfun", "tg"]}
        self.config["acfun"]["rooms"] = ["ROOM"]
        pathlib.Path(self.ns["CONFIG_PATH"]).write_text(json.dumps(self.config), encoding="utf-8")

        self.assertEqual(
            self.ns["_expected_targets"](str(self.media)),
            {"bilibili", "acfun", "tg"},
        )

    def test_acfun_receipt_from_different_source_hash_never_authorizes_delete(self):
        self.initialize_deletion({"bilibili", "acfun", "tg"})
        self.add_receipt("bilibili")
        self.add_receipt("telegram")
        entry = {
            "target": "acfun",
            "file_path": str(self.media),
            "status": "success",
            "outcome": "verified",
            "source_fingerprint": "different-source-hash",
            "remote_receipt": "ac123456",
        }
        pathlib.Path(self.ns["SUCCESS_LOG"]).write_text(json.dumps(entry) + "\n", encoding="utf-8")

        self.assertFalse(self.ns["safe_to_delete"](str(self.media))[0])
        self.assertNotIn("acfun", self.ns["_confirmed_delivery_channels"](str(self.media)))
        self.assertTrue(self.media.exists())

    def test_unknown_target_blocks_deletion(self):
        self.assertIsNone(self.ns["_required_delete_channels"]({"bilibili", "tg", "unknown"}))

    def test_v4_authorization_cannot_be_reused_after_route_change(self):
        self.initialize_deletion({"bilibili", "tg"})
        self.add_receipt("bilibili")
        self.add_receipt("telegram")
        self.assertTrue(self.ns["safe_to_delete"](str(self.media))[0])
        self.assertTrue(self.ns["_delete_authorization_valid"](str(self.media), self.fingerprint))
        manifest = self.manifest()
        manifest["sources"][self.fingerprint]["delete_authorization"]["policy_version"] = 3
        self.ns["_save_delivery_success_store"](manifest)
        self.assertFalse(self.ns["_delete_authorization_valid"](str(self.media), self.fingerprint))
        self.assertTrue(self.ns["safe_to_delete"](str(self.media))[0])
        self.config["google_drive_upload"] = True
        pathlib.Path(self.ns["CONFIG_PATH"]).write_text(json.dumps(self.config), encoding="utf-8")
        self.assertFalse(self.ns["_delete_authorization_valid"](str(self.media), self.fingerprint))

    def test_fuser_unknown_exit_blocks_delete(self):
        self.ns["acquire_source_lock"] = lambda *_, **__: object()
        released = mock.Mock()
        self.ns["release_source_lock"] = released
        for code in (0, 2, -1, None, 1):
            with self.subTest(code=code):
                self.media.write_bytes(b"keep")
                self.initialize_deletion({"bilibili", "tg"})
                self.add_receipt("bilibili")
                self.add_receipt("telegram")
                self.assertTrue(self.ns["safe_to_delete"](str(self.media))[0])
                self.ns["subprocess"] = types.SimpleNamespace(
                    run=mock.Mock(return_value=types.SimpleNamespace(returncode=code)),
                    TimeoutExpired=subprocess.TimeoutExpired,
                )
                self.assertEqual(self.ns["_delete_if_unchanged"](str(self.media), self.fingerprint), code == 1)
                self.assertEqual(self.media.exists(), code != 1)
        self.assertEqual(released.call_count, 5)

    def test_bad_sent_registry_never_becomes_empty(self):
        path = pathlib.Path(self.ns["SENT_REGISTRY"])
        for value in ("SENTINEL_CORRUPT", "{}", '["ok", 1]', "null"):
            with self.subTest(value=value):
                path.write_text(value)
                with self.assertRaises(RuntimeError):
                    self.ns["load_sent_registry"]()
                self.assertEqual(path.read_text(), value)

    def test_bad_progress_never_becomes_empty(self):
        for value in ("SENTINEL_CORRUPT", '{"version":1,"sources":{}}', '{"version":2,"sources":[]}',
                      '{"version":2,"sources":{"a":{"items":{"x":null}}}}'):
            with self.subTest(value=value):
                self.state.write_text(value)
                with self.assertRaises(RuntimeError):
                    self.ns["_tg_load_state"]()
                self.assertEqual(self.state.read_text(), value)

    def test_source_identity_change_does_not_create_new_history(self):
        self.ns["_tg_update_item"](str(self.media), "stable-key", status="submitting")
        before = self.state.read_text()
        self.media.write_bytes(b"z" * 40)
        with self.assertRaises(RuntimeError):
            self.ns["_tg_progress_context"](str(self.media))
        self.assertEqual(self.state.read_text(), before)

    def reload_after_prune_window(self):
        new = load_functions()
        new["_tg_progress_path"] = lambda: self.state
        new["_tg_time"] = types.SimpleNamespace(time=lambda: self.clock[0] + 90 * 86400, sleep=self.advance_clock)
        new["get_tgbot_api_headers"] = self.ns["get_tgbot_api_headers"]
        for name in ("SENT_REGISTRY", "BASE_DIR", "CONFIG_PATH", "SUCCESS_LOG", "FAILURE_LOG", "DELIVERY_SUCCESS_PATH"):
            new[name] = self.ns[name]
        return new

    def test_lost_submit_receipt_blocks_after_ledger_prune_window(self):
        posted = []
        def post(_url, *, json, headers, timeout):
            saved = self.ns["_tg_load_state"]()
            item = next(iter(saved["sources"].values()))["items"]["stable-key"]
            self.assertEqual(item["payload"], json)
            self.assertEqual(item["submit_attempted_at"], self.clock[0])
            self.assertTrue(item["requires_reconciliation"])
            posted.append(copy.deepcopy(json))
            raise RuntimeError("https://remote.invalid/?token=SENTINEL_RESPONSE_SECRET")
        self.ns["_tg_requests"].post = post
        with self.assertLogs(level="ERROR") as captured:
            self.assertFalse(self.ns["_tg_submit_or_resume"](str(self.media), str(self.media), "stable-key", "original", {"username": "original"}))
        restarted = self.reload_after_prune_window()
        self.assertFalse(restarted["_tg_submit_or_resume"](str(self.media), str(self.media), "stable-key", "changed", {"username": "changed"}))
        restarted["_tg_requests"].post.assert_not_called()
        self.assertEqual(len(posted), 1)
        self.assertNotIn("SENTINEL", self.state.read_text())
        self.assertNotIn("SENTINEL", "\n".join(captured.output))
        item = next(iter(restarted["_tg_load_state"]()["sources"].values()))["items"]["stable-key"]
        self.assertEqual(item["submit_attempted_at"], self.clock[0])
        self.assertEqual(item["status"], "blocked")

    def test_crash_after_durable_submit_intent_never_reposts(self):
        self.ns["_tg_requests"].post.side_effect = SystemExit("simulated process crash")
        with self.assertRaises(SystemExit):
            self.ns["_tg_submit_or_resume"](str(self.media), str(self.media), "stable-key", "original", {"username": "original"})
        restarted = self.reload_after_prune_window()
        self.assertFalse(restarted["_tg_submit_or_resume"](str(self.media), str(self.media), "stable-key", "original", {"username": "original"}))
        restarted["_tg_requests"].post.assert_not_called()
        item = next(iter(restarted["_tg_load_state"]()["sources"].values()))["items"]["stable-key"]
        self.assertEqual(item["reason"], "submit-outcome-unknown")
        self.assertEqual(item["submit_attempted_at"], self.clock[0])

    def test_received_id_with_failed_local_save_never_reposts(self):
        self.ns["_tg_requests"].post.return_value = types.SimpleNamespace(status_code=202, json=lambda: {"task_id": "accepted"}, headers={})
        self.ns["_tg_update_item"] = mock.Mock(side_effect=OSError("simulated ledger disk failure"))
        with self.assertRaises(OSError):
            self.ns["_tg_submit_or_resume"](str(self.media), str(self.media), "stable-key", "original", {"username": "original"})
        restarted = self.reload_after_prune_window()
        self.assertFalse(restarted["_tg_submit_or_resume"](str(self.media), str(self.media), "stable-key", "original", {"username": "original"}))
        restarted["_tg_requests"].post.assert_not_called()

    def test_known_task_id_polls_after_restart_without_post(self):
        self.ns["_tg_update_item"](str(self.media), "stable-key", status="pending", task_id="accepted", submit_attempted_at=self.clock[0])
        restarted = self.reload_after_prune_window()
        restarted["_tg_requests"].get.return_value = self.response(self.receipt("accepted"))
        self.assertTrue(restarted["_tg_submit_or_resume"](str(self.media), str(self.media), "stable-key", "original", {"username": "original"}))
        restarted["_tg_requests"].post.assert_not_called()
        self.assertEqual(restarted["_tg_requests"].get.call_count, 1)

    def test_old_failed_submit_without_timestamp_is_not_reposted(self):
        self.ns["_tg_update_item"](str(self.media), "stable-key", status="failed", failure_count=1)
        restarted = self.reload_after_prune_window()
        self.assertFalse(restarted["_tg_submit_or_resume"](str(self.media), str(self.media), "stable-key", "original", {"username": "original"}))
        restarted["_tg_requests"].post.assert_not_called()
        item = next(iter(restarted["_tg_load_state"]()["sources"].values()))["items"]["stable-key"]
        self.assertTrue(item["requires_reconciliation"])
        self.assertEqual(item["reason"], "submit-outcome-unknown")

    def test_failed_receipt_never_changes_part_plan_or_key(self):
        state, _, source = self.ns["_tg_progress_context"](str(self.media))
        source["part_bytes"] = 256
        self.ns["_tg_save_state"](state)
        key = self.ns["tg_idempotency_key"](str(self.media)) + "-v2-256-000000000000"
        self.ns["_tg_record_failure"](str(self.media), key, "status-request-Timeout", "known")
        source = next(iter(self.ns["_tg_load_state"]()["sources"].values()))
        self.assertEqual(source["part_bytes"], 256)
        self.assertNotIn("fallback_part_bytes", source)
        self.assertEqual(list(source["items"]), [key])
        self.assertEqual(source["items"][key]["task_id"], "known")

    def test_uncertain_receipt_cannot_trigger_retry(self):
        self.ns["_tg_requests"].get.return_value = self.response(self.receipt(
            "known", retryable=True, uncertain_deliveries=1, required_deliveries_complete=False,
            source_disposition="retain",
            deliveries=[{"platform": "telegram", "required": True, "status": "uncertain"}],
        ))
        self.assertFalse(self.ns["_tg_wait_for_task"](str(self.media), "stable-key", "known"))
        self.ns["_tg_requests"].post.assert_not_called()
        item = next(iter(self.ns["_tg_load_state"]()["sources"].values()))["items"]["stable-key"]
        self.assertEqual(item["task_id"], "known")
        self.assertEqual(item["status"], "blocked")

    def test_known_task_404_is_retained_without_resubmit(self):
        self.ns["_tg_requests"].get.return_value = types.SimpleNamespace(status_code=404)
        self.assertFalse(self.ns["_tg_wait_for_task"](str(self.media), "stable-key", "known"))
        self.ns["_tg_requests"].post.assert_not_called()
        item = next(iter(self.ns["_tg_load_state"]()["sources"].values()))["items"]["stable-key"]
        self.assertEqual(item["task_id"], "known")
        self.assertEqual(item["reason"], "status-http-404")
        self.assertTrue(item["blocked"])

    def test_false_success_without_telegram_receipt_is_uncertain(self):
        for value in ({}, {"status": "done"}, {"status": "done", "deliveries": []},
                      {"status": "done", "deliveries": [{"platform": "bilibili", "status": "done"}]},
                      {"status": "done", "deliveries": [{"platform": "telegram", "status": "skipped"}]}):
            with self.subTest(value=value):
                self.assertEqual(self.ns["_tg_status_kind"](value, "known"), "uncertain")

    def test_complete_receipt_requires_every_contract_field(self):
        base = self.receipt()
        self.assertEqual(self.ns["_tg_status_kind"](base, "known"), "done")
        for name in base:
            with self.subTest(missing=name):
                value = copy.deepcopy(base)
                del value[name]
                self.assertEqual(self.ns["_tg_status_kind"](value, "known"), "uncertain")
        for name in ("failed_deliveries", "uncertain_deliveries", "pending_deliveries"):
            for value in (None, False, "0", 0.0, -1, 1):
                with self.subTest(field=name, value=value):
                    self.assertEqual(self.ns["_tg_status_kind"](self.receipt(**{name: value}), "known"), "uncertain")
        for changes in ({"task_id": "different"}, {"terminal": 1}, {"required_deliveries_complete": 1},
                        {"queue": {"state": "running"}}, {"required_deliveries_complete": False},
                        {"status": "uploading"}, {"source_disposition": "retain"},
                        {"deliveries": [{"platform": [], "status": "done"}]}):
            with self.subTest(changes=changes):
                self.assertEqual(self.ns["_tg_status_kind"](self.receipt(**changes), "known"), "uncertain")

    def test_deliveries_done_waits_for_queue_to_release_source(self):
        running = self.receipt(queue={"state": "running"}, source_disposition="retry_later")
        calls = []
        def get(*_args, **_kwargs):
            calls.append(1)
            if len(calls) == 1:
                return self.response(running)
            item = next(iter(self.ns["_tg_load_state"]()["sources"].values()))["items"]["stable-key"]
            self.assertEqual(item["status"], "pending")
            self.assertEqual(item["source_disposition"], "retry_later")
            self.assertNotIn("receipt_contract_version", item)
            return self.response(self.receipt())
        self.ns["_tg_requests"].get = get
        self.assertTrue(self.ns["_tg_wait_for_task"](str(self.media), "stable-key", "known"))
        self.ns["_tg_requests"].post.assert_not_called()
        self.assertEqual(len(calls), 2)
        item = next(iter(self.ns["_tg_load_state"]()["sources"].values()))["items"]["stable-key"]
        self.assertTrue(self.ns["_tg_item_release_verified"](item))

    def test_genuine_pending_task_can_wait_before_deliveries_exist(self):
        value = self.receipt(status="pending", terminal=False, deliveries=[],
                             queue={"state": "pending"}, source_disposition="retry_later")
        self.assertEqual(self.ns["_tg_status_kind"](value, "known"), "pending")

    def test_bad_receipt_id_or_metadata_blocks_without_retry_or_body_leak(self):
        for change in ({"task_id": "different"}, {"terminal": None},
                       {"status": "SENTINEL_RESPONSE_SECRET"},
                       {"source_disposition": "SENTINEL_RESPONSE_SECRET"}):
            with self.subTest(change=change):
                self.state.unlink(missing_ok=True)
                self.ns["_tg_requests"].get.return_value = self.response(self.receipt(**change))
                with self.assertLogs(level="ERROR") as captured:
                    self.assertFalse(self.ns["_tg_wait_for_task"](str(self.media), "stable-key", "known"))
                self.ns["_tg_requests"].post.assert_not_called()
                item = next(iter(self.ns["_tg_load_state"]()["sources"].values()))["items"]["stable-key"]
                self.assertEqual(item["reason"], "task-uncertain")
                self.assertTrue(item["requires_reconciliation"])
                self.assertNotIn("SENTINEL", self.state.read_text())
                self.assertNotIn("SENTINEL", "\n".join(captured.output))

    def test_create_response_cannot_inject_status_or_disposition_into_state(self):
        self.ns["_tg_requests"].post.return_value = self.response({
            "task_id": "known", "status": "SENTINEL_RESPONSE_SECRET",
            "source_disposition": "SENTINEL_RESPONSE_SECRET",
        }, 202)
        def get(*_args, **_kwargs):
            self.assertNotIn("SENTINEL", self.state.read_text())
            return self.response(self.receipt())
        self.ns["_tg_requests"].get = get
        self.assertTrue(self.ns["_tg_submit_or_resume"](str(self.media), str(self.media), "stable-key", "fixture", {"username": "fixture"}))
        self.assertNotIn("SENTINEL", self.state.read_text())

    def test_verified_failed_receipt_retains_safe_retry_of_same_task(self):
        failed = self.receipt(status="failed", required_deliveries_complete=False, failed_deliveries=1,
                              source_disposition="retain", retryable=True, queue={"state": "blocked"},
                              deliveries=[{"platform": "telegram", "required": True, "status": "failed"}])
        self.ns["_tg_requests"].get.side_effect = [self.response(failed), self.response(self.receipt())]
        self.ns["_tg_requests"].post.return_value = self.response({}, 202)
        self.assertTrue(self.ns["_tg_wait_for_task"](str(self.media), "stable-key", "known"))
        self.assertEqual(self.ns["_tg_requests"].post.call_count, 1)
        self.assertTrue(self.ns["_tg_requests"].post.call_args.args[0].endswith("/known/retry"))

    def test_old_cached_done_requires_rechecking_known_id(self):
        self.ns["_tg_update_item"](str(self.media), "stable-key", status="done", task_id="known")
        self.ns["_TG_V1_MAX_WAIT_SECONDS"] = 0
        self.ns["_tg_requests"].get.return_value = self.response(self.receipt(
            queue={"state": "running"}, source_disposition="retry_later"))
        self.assertFalse(self.ns["_tg_submit_or_resume"](str(self.media), str(self.media), "stable-key", "fixture", {"username": "fixture"}))
        self.ns["_tg_requests"].get.assert_called_once()
        self.ns["_tg_requests"].post.assert_not_called()

    def test_old_cached_done_without_id_is_not_accepted_or_reposted(self):
        self.ns["_tg_update_item"](str(self.media), "stable-key", status="done")
        self.assertFalse(self.ns["_tg_submit_or_resume"](str(self.media), str(self.media), "stable-key", "fixture", {"username": "fixture"}))
        self.ns["_tg_requests"].post.assert_not_called()
        self.ns["_tg_requests"].get.assert_not_called()

    def prepare_parts(self):
        self.ns["get_video_caption"] = lambda _: "fixture caption"
        self.ns["probe_video_duration"] = lambda _: 100.0
        self.ns["_tg_legacy_done_part_indices"] = lambda _: set()
        self.ns["_effective_part_bytes"] = lambda _, limit: limit
        cuts = []
        def cut(_source, output, offset, duration, limit):
            cuts.append((output, offset))
            pathlib.Path(output).write_bytes(b"part" * 5)
            return duration
        self.ns["_cut_one_part"] = cut
        return cuts

    def test_prepared_part_is_not_recut_while_task_is_in_flight(self):
        cuts = self.prepare_parts()
        def send(output, source_file, _index, _remaining):
            state, _, source = self.ns["_tg_progress_context"](source_file)
            segment = next(iter(source["segments"].values()))
            self.assertEqual(segment["status"], "prepared" if not source["items"] else "failed")
            self.assertEqual(segment["media_identity"], self.ns["_tg_part_identity"](output))
            key = next(iter(source["segments"]))
            source["items"][key] = {"task_id": "in-flight", "status": "uploading"}
            self.ns["_tg_save_state"](state)
            return False
        self.assertFalse(self.ns["send_large_video_in_parts"](str(self.media), 20, send))
        self.assertFalse(self.ns["send_large_video_in_parts"](str(self.media), 20, send))
        self.assertEqual(len(cuts), 1)
        self.assertTrue(pathlib.Path(cuts[0][0]).exists())
        self.assertTrue(self.media.exists())

    def test_complete_delivery_preserves_serial_part_flow(self):
        cuts = self.prepare_parts()
        sent = []
        def send(output, source_file, index, remaining):
            sent.append(index)
            self.assertTrue(pathlib.Path(output).exists())
            return True
        self.assertTrue(self.ns["send_large_video_in_parts"](str(self.media), 20, send))
        self.assertEqual(sent, [0, 1])
        self.assertEqual(len(cuts), 2)
        source = next(iter(self.ns["_tg_load_state"]()["sources"].values()))
        self.assertEqual({item["status"] for item in source["segments"].values()}, {"done"})
        self.assertIn("completed_at", source)
        self.assertTrue(self.media.exists())

    def test_active_queue_retains_part_then_restart_only_polls_known_task(self):
        cuts = self.prepare_parts()
        self.ns["_tg_requests"].post.return_value = self.response({"task_id": "first"}, 202)
        self.ns["_tg_requests"].get.return_value = self.response(self.receipt(
            "first", queue={"state": "running"}, source_disposition="retry_later"))
        self.assertFalse(self.ns["send_large_video_in_parts"](str(self.media), 20))
        self.assertEqual(len(cuts), 1)
        part = pathlib.Path(cuts[0][0])
        self.assertTrue(part.exists())
        self.assertTrue(self.media.exists())
        self.assertEqual(self.ns["_tg_requests"].post.call_count, 1)
        source = next(iter(self.ns["_tg_load_state"]()["sources"].values()))
        self.assertNotIn("completed_at", source)
        self.assertEqual(next(iter(source["items"].values()))["reason"], "task-timeout")
        self.ns = self.reload_after_prune_window()
        restart_cuts = self.prepare_parts()
        self.ns["_tg_requests"].post.return_value = self.response({"task_id": "second"}, 202)
        polled = []
        def get(url, **_kwargs):
            task_id = url.rsplit("/", 1)[-1]
            polled.append(task_id)
            if task_id == "first":
                self.assertTrue(part.exists())
            return self.response(self.receipt(task_id))
        self.ns["_tg_requests"].get = get
        self.assertTrue(self.ns["send_large_video_in_parts"](str(self.media), 20))
        self.assertEqual(polled, ["first", "second"])
        self.assertEqual(len(restart_cuts), 1)  # Only the never-created second part.
        self.assertEqual(self.ns["_tg_requests"].post.call_count, 1)
        self.assertNotEqual(self.ns["_tg_requests"].post.call_args.kwargs["json"]["media_paths"], [str(part)])
        self.assertFalse(part.exists())
        self.assertTrue(self.media.exists())
        source = next(iter(self.ns["_tg_load_state"]()["sources"].values()))
        self.assertTrue(all(self.ns["_tg_item_release_verified"](item) for item in source["items"].values()))

    def test_old_done_segment_cannot_delete_part_without_full_release_receipt(self):
        cuts = self.prepare_parts()
        self.assertFalse(self.ns["send_large_video_in_parts"](str(self.media), 20, lambda *_: False))
        state, _, source = self.ns["_tg_progress_context"](str(self.media))
        key = next(iter(source["segments"]))
        source["segments"][key]["status"] = "done"
        source["items"][key] = {"status": "done", "task_id": "known"}
        self.ns["_tg_save_state"](state)
        self.ns["_TG_V1_MAX_WAIT_SECONDS"] = 0
        self.ns["_tg_requests"].get.return_value = self.response(self.receipt(
            queue={"state": "running"}, source_disposition="retry_later"))
        self.assertFalse(self.ns["send_large_video_in_parts"](str(self.media), 20))
        self.assertEqual(len(cuts), 1)
        self.assertTrue(pathlib.Path(cuts[0][0]).exists())
        self.ns["_tg_requests"].post.assert_not_called()

    def setup_cloud_io(self):
        self.ns["source_lock"] = mock.Mock(side_effect=lambda *_args, **_kwargs: contextlib.nullcontext())
        self.ns["upload_to_netdisk"] = mock.Mock(side_effect=lambda _: self.add_receipt("teldrive_openlist"))
        self.ns["upload_to_google_drive"] = mock.Mock(side_effect=lambda _: self.add_receipt("google_drive"))

    def test_each_selected_cloud_target_finishes_without_repeating_existing_receipt(self):
        self.initialize_deletion({"bilibili", "tg", "netdisk", "google_drive"})
        for channel in ("bilibili", "telegram", "teldrive_openlist"):
            self.add_receipt(channel)
        self.setup_cloud_io()
        self.assertTrue(self.ns["_attempt_cloud_fallbacks"](str(self.media), self.expected))
        self.ns["upload_to_netdisk"].assert_not_called()
        self.ns["upload_to_google_drive"].assert_called_once_with(str(self.media))
        self.assertTrue(self.ns["safe_to_delete"](str(self.media))[0])
        self.assertTrue(self.ns["_attempt_cloud_fallbacks"](str(self.media), self.expected))
        self.ns["upload_to_google_drive"].assert_called_once()

    def test_cloud_failure_keeps_other_selected_target_runnable_and_source_retained(self):
        self.initialize_deletion({"bilibili", "tg", "netdisk", "google_drive"})
        self.add_receipt("bilibili")
        self.add_receipt("telegram")
        self.setup_cloud_io()
        self.ns["upload_to_netdisk"].side_effect = lambda _: False
        self.assertFalse(self.ns["_attempt_cloud_fallbacks"](str(self.media), self.expected))
        self.ns["upload_to_netdisk"].assert_called_once()
        self.ns["upload_to_google_drive"].assert_called_once()
        self.assertFalse(self.ns["safe_to_delete"](str(self.media))[0])
        self.assertTrue(self.media.exists())

    def test_cloud_unselected_destination_is_never_started(self):
        self.initialize_deletion({"bilibili", "tg", "netdisk"})
        self.setup_cloud_io()
        self.assertTrue(self.ns["_attempt_cloud_fallbacks"](str(self.media), self.expected))
        self.ns["upload_to_netdisk"].assert_called_once()
        self.ns["upload_to_google_drive"].assert_not_called()

    def test_old_in_flight_part_without_resume_evidence_is_not_recut(self):
        cuts = self.prepare_parts()
        state, _, source = self.ns["_tg_progress_context"](str(self.media))
        source["part_bytes"] = 20
        key = self.ns["tg_idempotency_key"](str(self.media)) + "-v2-20-000000000000"
        source["items"][key] = {"task_id": "old", "status": "uploading"}
        self.ns["_tg_save_state"](state)
        send = mock.Mock()
        self.assertFalse(self.ns["send_large_video_in_parts"](str(self.media), 20, send))
        self.assertEqual(cuts, [])
        send.assert_not_called()
        self.assertTrue(self.media.exists())

    def test_legacy_terminal_without_delivery_proof_is_not_done(self):
        for value in ({"status": "done"}, {"status": "done", "deliveries": []},
                      {"status": "done", "deliveries": [{"platform": "bilibili", "status": "done"}]}):
            self.assertFalse(self.ns["_tg_legacy_record_done"](value))

    def test_legacy_ledger_unreadable_or_inflight_blocks_new_parts(self):
        ledger = self.root / "legacy-ledger.json"
        self.ns["_tg_pathlib"] = types.SimpleNamespace(Path=lambda path: ledger if str(path) == "/opt/tg-bot-go/state/task-ledger.json" else pathlib.Path(path))
        for contents in ("{broken", json.dumps([{"id": "old-inflight", "status": "uploading", "task": {
            "id": "old-inflight",
            "external_key": self.ns["tg_idempotency_key"](str(self.media)) + "-part-000",
            "status": "uploading", "deliveries": [{"platform": "telegram", "status": "uploading"}],
        }}])):
            ledger.write_text(contents, encoding="utf-8")
            with self.assertRaises(RuntimeError):
                self.ns["_tg_legacy_done_part_indices"](str(self.media))

    def test_legacy_receipt_gap_does_not_replay_completed_later_part(self):
        reader = self.ns["_tg_legacy_done_part_indices"]
        cuts = self.prepare_parts()
        self.ns["_tg_legacy_done_part_indices"] = reader
        self.use_real_legacy_ledger([self.receipt(
            "legacy-later", external_key=self.ns["tg_idempotency_key"](str(self.media)) + "-part-001")])
        self.assertEqual(reader(str(self.media)), {1})
        send = mock.Mock()
        self.assertFalse(self.ns["send_large_video_in_parts"](str(self.media), 20, send))
        self.assertEqual(cuts, [])
        send.assert_not_called()

    def test_remote_body_sentinels_never_enter_errors(self):
        sentinel = "SENTINEL_COOKIE_TOKEN_PRIVATE_KEY"
        error = self.ns["_netdisk_status_error"](503, sentinel.encode(), "upload part", part_no=2)
        self.assertNotIn(sentinel, str(error))
        self.assertEqual((error.kind, error.status, error.part_no), ("http_5xx", 503, 2))
        for operation in ("openlist_list", "https://remote.invalid/?" + sentinel):
            with self.subTest(operation=operation):
                with self.assertRaises(self.ns["NetdiskError"]) as caught:
                    self.ns["_openlist_check_api_code"]({"code": 500, "message": sentinel}, operation)
                self.assertNotIn(sentinel, str(caught.exception))
                self.assertNotIn(sentinel, repr(vars(caught.exception)))
                with self.assertRaises(self.ns["NetdiskError"]) as caught:
                    self.ns["_netdisk_json"](sentinel, operation)
                self.assertNotIn(sentinel, str(caught.exception))
                self.assertIsNone(caught.exception.__cause__)
        with self.assertRaises(self.ns["NetdiskError"]) as caught:
            self.ns["_openlist_check_api_code"]({"code": sentinel}, "openlist")
        self.assertTrue(caught.exception.__suppress_context__)

    def setup_main_io(self):
        videos = self.root / "videos"
        videos.mkdir(exist_ok=True)
        target = videos / self.media.name
        if self.media != target:
            self.media.rename(target)
            self.media = target
        old_cwd = os.getcwd()
        self.addCleanup(os.chdir, old_cwd)
        self.ns["acquire_lock"] = mock.Mock(return_value=object())
        self.ns["release_lock"] = mock.Mock()
        self.ns["threading"] = types.SimpleNamespace(Event=threading.Event, Thread=mock.Mock(return_value=mock.Mock()))
        self.ns["_upload_heartbeat_loop"] = mock.Mock()
        self.ns["_write_upload_heartbeat"] = mock.Mock()
        self.ns["_write_pipeline_projection"] = mock.Mock()
        self.ns["_unblock_expired_openlist_signature_failures"] = mock.Mock(return_value=0)
        self.ns["is_file_stable"] = mock.Mock(return_value=True)
        self.ns["source_lock"] = mock.Mock(side_effect=lambda *_args, **_kwargs: contextlib.nullcontext())
        self.ns["acquire_source_lock"] = mock.Mock(return_value=object())
        self.ns["release_source_lock"] = mock.Mock()
        self.ns["subprocess"] = types.SimpleNamespace(
            run=mock.Mock(return_value=types.SimpleNamespace(returncode=2)),
            TimeoutExpired=subprocess.TimeoutExpired,
        )

    def add_bilibili_log(self):
        entry = {
            "file_path": str(self.media), "status": "success", "target": "bilibili", "outcome": "verified",
            "source_fingerprint": self.ns["_file_digest"](str(self.media), "sha256"),
            "remote_receipt": "verified-test-bilibili-id",
        }
        pathlib.Path(self.ns["SUCCESS_LOG"]).write_text(json.dumps(entry) + "\n", encoding="utf-8")

    def setup_completed_api(self):
        ids = []
        def post(*_args, **_kwargs):
            task_id = "part-task-%d" % (len(ids) + 1)
            ids.append(task_id)
            return self.response({"task_id": task_id}, 202)
        self.ns["_tg_requests"].post = mock.Mock(side_effect=post)
        self.ns["_tg_requests"].get = mock.Mock(side_effect=lambda url, **_kwargs: self.response(self.receipt(url.rsplit("/", 1)[-1])))
        return ids

    def use_real_legacy_ledger(self, values):
        ledger = self.root / "legacy-ledger.json"
        records = []
        for index, value in enumerate(values):
            record = copy.deepcopy(value)
            record_id = record.setdefault("id", record.get("task_id") or "legacy-fixture-%d" % index)
            task = record.setdefault("task", {})
            task.setdefault("id", record_id)
            if "external_key" in record:
                task["external_key"] = record.pop("external_key")
            record.setdefault("status", task.get("status") or "done")
            records.append(record)
        ledger.write_text(json.dumps(records), encoding="utf-8")
        self.ns["_tg_pathlib"] = types.SimpleNamespace(Path=lambda path: ledger if str(path) == "/opt/tg-bot-go/state/task-ledger.json" else pathlib.Path(path))

    def test_weak_telegram_manifest_plus_valid_bilibili_cannot_authorize_v4(self):
        self.initialize_deletion({"bilibili", "tg"})
        self.add_receipt("bilibili")
        self.add_receipt("telegram", strict=False)
        self.assertEqual(self.ns["_confirmed_delivery_channels"](str(self.media)), {"bilibili"})
        self.assertFalse(self.ns["safe_to_delete"](str(self.media))[0])
        self.assertFalse(self.ns["_authorize_source_deletion"](str(self.media), "test"))
        self.assertNotIn("delete_authorization", self.manifest()["sources"][self.fingerprint])
        self.add_receipt("telegram", strict=True)
        self.assertTrue(self.ns["safe_to_delete"](str(self.media))[0])
        self.assertEqual(self.manifest()["sources"][self.fingerprint]["delete_authorization"]["policy_version"], 4)
        manifest = self.manifest()
        manifest["sources"][self.fingerprint]["channels"]["telegram"]["receipt_contract_version"] = True
        self.ns["_save_delivery_success_store"](manifest)
        self.assertFalse(self.ns["_delete_authorization_valid"](str(self.media), self.fingerprint))

    def test_weak_manifest_without_sent_registry_blocks_fresh_submit(self):
        self.initialize_deletion({"bilibili", "tg"})
        self.add_receipt("telegram", strict=False)
        self.assertEqual(self.ns["load_sent_registry"](), set())
        self.assertFalse(self.ns["_telegram_channel_due"](str(self.media)))
        self.assertFalse(self.ns["_tg_submit_or_resume"](str(self.media), str(self.media), "stable-key", "fixture", {"username": "fixture"}))
        self.ns["_tg_requests"].post.assert_not_called()
        self.ns["_tg_requests"].get.assert_not_called()
        source = next(iter(self.ns["_tg_load_state"]()["sources"].values()))
        self.assertEqual(source["items"]["stable-key"]["reason"], "historical-receipt-unverified")
        self.assertTrue(self.media.exists())

    def test_main_weak_manifest_missing_sent_retains_source_without_send(self):
        self.setup_main_io()
        self.initialize_deletion({"bilibili", "tg"})
        self.add_bilibili_log()
        self.add_receipt("bilibili")
        self.add_receipt("telegram", strict=False)
        self.ns["probe_video"] = mock.Mock(return_value=(True, ""))
        with self.assertLogs(level="WARNING"):
            self.ns["main"]()
        self.ns["_tg_requests"].post.assert_not_called()
        self.ns["_tg_requests"].get.assert_not_called()
        self.assertTrue(self.media.exists())
        source = self.manifest()["sources"][self.fingerprint]
        self.assertNotIn("receipt_contract_version", source["channels"]["telegram"])
        self.assertNotIn("delete_authorization", source)

    def test_netdisk_retry_rejoins_queue_after_waiting_recordings(self):
        other = self.root / "room_20261103_010204.mp4"
        other.write_bytes(b"waiting")
        os.utime(self.media, (100, 100))
        os.utime(other, (200, 200))
        state = {"attempts": 90}
        self.ns["_netdisk_save_state"] = mock.Mock()
        self.ns["_record_netdisk"] = mock.Mock()
        self.ns["_netdisk_note_failure"](str(self.media), state, self.ns["NetdiskError"]("not_found", "missing"),
                                          {"backoff_seconds": [900]})
        key = self.ns["_netdisk_source_fingerprint"](self.media)
        pathlib.Path(self.ns["_netdisk_progress_path"]()).write_text(
            json.dumps({"version": 1, "sources": {key: state}}), encoding="utf-8")
        order = self.ns["_pending_upload_order"]
        files = [str(self.media), str(other)]
        self.assertEqual(order(files, load_showroom_priority({})), files[::-1])
        later = state["next_retry_at"] + 60
        os.utime(other, (later, later))
        self.assertEqual(order(files, load_showroom_priority({})), files)

    def test_main_skips_video_probe_when_all_channels_are_in_backoff(self):
        self.setup_main_io()
        self.ns["_expected_targets"] = mock.Mock(return_value={"bilibili"})
        self.ns["_successful_targets"] = mock.Mock(return_value=set())
        self.ns["_bilibili_allows_telegram_fallback"] = mock.Mock(return_value=False)
        self.ns["_settled_targets"] = mock.Mock(return_value=set())
        self.ns["_has_runnable_delivery"] = mock.Mock(return_value=False)
        self.ns["probe_video"] = mock.Mock(return_value=(True, ""))

        with self.assertLogs(level="INFO") as captured:
            self.ns["main"]()

        self.ns["is_file_stable"].assert_not_called()
        self.ns["probe_video"].assert_not_called()
        self.assertTrue(any("没有可执行的待处理上传任务" in line for line in captured.output))
        self.assertFalse(any("没有录制完成的视频" in line for line in captured.output))

    def test_projection_needs_both_cloud_receipts(self):
        self.ns.update(PIPELINE_PROGRESS_BASENAME="projection.json",
                       NETDISK_DEFAULT_CHUNK_BYTES=1024, _TG_V1_FALLBACK_PART_BYTES=1024)
        self.ns["_successful_targets"] = mock.Mock(return_value={"bilibili"})
        self.ns["_failed_targets"] = mock.Mock(return_value=set())
        self.ns["_expected_targets"] = mock.Mock(return_value={"bilibili", "google_drive", "netdisk"})
        self.ns["_source_delivery_state"] = mock.Mock(return_value=({}, "", False))
        confirmed = {"bilibili", "google_drive"}
        self.ns["_confirmed_delivery_channels"] = mock.Mock(return_value=confirmed)
        for complete in (False, True):
            self.ns["_write_pipeline_projection"]([str(self.media)])
            item = json.loads((self.root / "projection.json").read_text())["items"][0]
            self.assertEqual(item["all_channels_complete"], complete)
            self.assertEqual(item["current_stage"] == "complete", complete)
            confirmed.add("teldrive_openlist")

    def test_waiting_bilibili_skips_stability_and_projects_once(self):
        self.setup_main_io()
        self.ns["_expected_targets"] = mock.Mock(return_value={"bilibili", "netdisk"})
        self.ns["_successful_targets"] = mock.Mock(return_value=set())
        self.ns["_bilibili_allows_telegram_fallback"] = mock.Mock(return_value=False)
        self.ns["_has_runnable_delivery"] = mock.Mock(return_value=True)
        self.ns["main"]()
        self.ns["is_file_stable"].assert_not_called()
        self.ns["_write_pipeline_projection"].assert_called_once()

    def test_main_skips_unconfirmed_telegram_with_finished_other_channels(self):
        self.setup_main_io()
        os.utime(self.media, (1000, 1000))
        self.initialize_deletion({"bilibili", "tg", "netdisk"})
        self.add_bilibili_log()
        self.add_receipt("bilibili")
        self.add_receipt("telegram", strict=False)
        self.add_receipt("teldrive_openlist")
        second = self.media.with_name("room_20261103_010204.mp4")
        second.write_bytes(b"second recording")
        os.utime(second, (2000, 2000))
        with open(self.ns["SUCCESS_LOG"], "a", encoding="utf-8") as log:
            log.write(json.dumps({
                "file_path": str(second), "status": "success", "target": "bilibili",
                "outcome": "verified", "remote_receipt": "second-receipt",
                "source_fingerprint": self.ns["_file_digest"](str(second), "sha256"),
            }) + "\n")
        self.ns["probe_video"] = mock.Mock(return_value=(True, ""))
        self.ns["_backup_channel_due"] = mock.Mock(return_value=True)
        self.ns["_attempt_cloud_fallbacks"] = mock.Mock(return_value=False)
        self.ns["send_to_tg_bot_api"] = mock.Mock(return_value=False)

        self.ns["main"]()

        self.ns["send_to_tg_bot_api"].assert_called_once_with(os.path.join("videos", second.name))
        self.assertTrue(self.media.exists())
        self.assertNotIn("delete_authorization", self.manifest()["sources"][self.fingerprint])

    def test_main_writes_strict_manifest_only_after_full_v1_delivery(self):
        self.setup_main_io()
        self.initialize_deletion({"bilibili", "tg"})
        self.add_bilibili_log()
        self.add_receipt("bilibili")
        self.ns["probe_video"] = mock.Mock(return_value=(True, ""))
        cuts = self.prepare_parts()
        ids = self.setup_completed_api()
        self.ns["main"]()
        self.assertEqual(len(ids), 2)
        self.assertEqual(len(cuts), 2)
        source = self.manifest()["sources"][self.fingerprint]
        self.assertEqual(source["channels"]["telegram"]["receipt_contract_version"], 1)
        self.assertEqual(source["delete_authorization"]["policy_version"], 4)
        self.assertIn(self.media.name, self.ns["load_sent_registry"]())
        self.assertTrue(self.media.exists())  # fuser=2 remains a deletion veto.

    def test_main_prioritizes_ready_room_and_openlist_before_telegram(self):
        self.setup_main_io()
        self.initialize_deletion({"bilibili", "tg", "netdisk"})
        preferred = self.media.with_name("preferred_20261103_010204.mp4")
        preferred.write_bytes(b"priority recording")
        self.add_bilibili_log()
        with open(self.ns["SUCCESS_LOG"], "a", encoding="utf-8") as log:
            log.write(json.dumps({
                "file_path": str(preferred), "status": "success", "target": "bilibili",
                "outcome": "verified", "remote_receipt": "preferred-receipt",
                "source_fingerprint": self.ns["_file_digest"](str(preferred), "sha256"),
            }) + "\n")
        os.utime(self.media, (1000, 1000))
        os.utime(preferred, (2000, 2000))
        policy_path = self.root / "priorities.json"
        policy_path.write_text(json.dumps({
            "download": [{"site": "showroom", "account": "preferred", "priority": 5}],
            "upload": ["bilibili", "openlist", "telegram"],
        }), encoding="utf-8")
        self.config["transfer_priority_file"] = str(policy_path)
        pathlib.Path(self.ns["CONFIG_PATH"]).write_text(json.dumps(self.config), encoding="utf-8")
        self.ns["probe_video"] = mock.Mock(return_value=(True, ""))
        self.ns["_backup_channel_due"] = mock.Mock(return_value=True)
        calls = []
        self.ns["_attempt_cloud_fallbacks"] = mock.Mock(
            side_effect=lambda path, targets: calls.append((path, targets)) or True
        )
        self.ns["send_to_tg_bot_api"] = mock.Mock(
            side_effect=lambda path: calls.append((path, {"tg"})) or False
        )

        self.ns["main"]()

        target = os.path.join("videos", preferred.name)
        self.assertEqual(calls, [(target, {"netdisk"}), (target, {"tg"})])
        self.assertTrue(preferred.exists())

    def test_main_weak_legacy_done_never_upgrades_source_manifest(self):
        self.setup_main_io()
        self.initialize_deletion({"bilibili", "tg"})
        self.add_bilibili_log()
        self.add_receipt("bilibili")
        self.ns["probe_video"] = mock.Mock(return_value=(True, ""))
        reader = self.ns["_tg_legacy_done_part_indices"]
        cuts = self.prepare_parts()
        self.ns["_tg_legacy_done_part_indices"] = reader
        base = self.ns["tg_idempotency_key"](str(self.media))
        self.use_real_legacy_ledger([{"task": {
            "external_key": base + "-part-%03d" % index, "status": "done",
            "deliveries": [{"platform": "telegram", "status": "done"}],
        }} for index in (0, 1)])
        self.ns["main"]()
        self.assertEqual(cuts, [])
        self.ns["_tg_requests"].post.assert_not_called()
        source = self.manifest()["sources"][self.fingerprint]
        self.assertNotIn("telegram", source["channels"])
        self.assertNotIn("delete_authorization", source)
        self.assertTrue(self.media.exists())

    def test_old_legacy_progress_with_pruned_ledger_blocks_replay(self):
        cuts = self.prepare_parts()
        state, _, source = self.ns["_tg_progress_context"](str(self.media))
        source["part_bytes"] = 20
        source["segments"]["legacy-000"] = {"mode": "legacy", "status": "done", "index": 0, "actual_duration": 50.0}
        self.ns["_tg_save_state"](state)
        self.assertFalse(self.ns["send_large_video_in_parts"](str(self.media), 20))
        self.assertEqual(cuts, [])
        self.ns["_tg_requests"].post.assert_not_called()
        self.assertTrue(self.media.exists())

    def test_main_probe_timeout_and_missing_binary_retain_and_continue(self):
        self.setup_main_io()
        self.initialize_deletion({"bilibili", "tg"})
        self.ns["_successful_targets"] = mock.Mock(return_value={"bilibili"})
        second = self.media.with_name("room_20261103_010204.mp4")
        second.write_bytes(b"second recording")
        self.ns["subprocess"].run.side_effect = [
            subprocess.TimeoutExpired("ffprobe", 30, stderr="SENTINEL_REMOTE_SECRET"),
            FileNotFoundError("SENTINEL_REMOTE_SECRET"),
        ]
        with self.assertLogs(level="WARNING") as captured:
            self.ns["main"]()
        self.assertEqual(self.ns["subprocess"].run.call_count, 2)
        self.assertTrue(self.media.exists())
        self.assertTrue(second.exists())
        entries = [json.loads(line) for line in pathlib.Path(self.ns["FAILURE_LOG"]).read_text().splitlines()]
        self.assertEqual({entry["error"] for entry in entries}, {"probe_timeout", "probe_unavailable"})
        self.assertTrue(all(entry["source_retained"] and entry["status"] == "probe_unverified" for entry in entries))
        self.assertNotIn("SENTINEL", "\n".join(captured.output))
        self.assertNotIn("丢弃", "\n".join(captured.output))
        self.ns["_tg_requests"].post.assert_not_called()

    def test_probe_failure_log_write_failure_still_retains_and_continues(self):
        self.setup_main_io()
        self.initialize_deletion({"bilibili", "tg"})
        self.ns["_successful_targets"] = mock.Mock(return_value={"bilibili"})
        second = self.media.with_name("room_20261103_010204.mp4")
        second.write_bytes(b"another recording")
        pathlib.Path(self.ns["FAILURE_LOG"]).mkdir()  # A real write failure, not a mocked gate.
        self.ns["subprocess"].run.side_effect = FileNotFoundError("ffprobe unavailable")
        self.ns["main"]()
        self.assertEqual(self.ns["subprocess"].run.call_count, 2)
        self.assertTrue(self.media.exists())
        self.assertTrue(second.exists())
        self.ns["_tg_requests"].post.assert_not_called()

    def test_probe_reason_or_logging_failure_never_deletes_source(self):
        self.ns["logging"] = types.SimpleNamespace(warning=mock.Mock(side_effect=OSError("logging unavailable")))
        original = self.media.read_bytes()
        self.assertFalse(self.ns["discard_invalid_video"](str(self.media), "ffprobe 失败: SENTINEL_RESPONSE_SECRET"))
        self.assertEqual(self.media.read_bytes(), original)
        entry = json.loads(pathlib.Path(self.ns["FAILURE_LOG"]).read_text())
        self.assertEqual(entry["error"], "probe_failed")
        self.assertNotIn("SENTINEL", json.dumps(entry))

    def test_unknown_same_name_part_blocks_before_cut_or_send(self):
        cuts = self.prepare_parts()
        directory = self.media.parent / (".parts-" + self.media.stem + "-v2")
        directory.mkdir()
        occupied = directory / (self.media.stem + ".part-001.mp4")
        occupied.write_bytes(b"unknown existing media")
        self.assertFalse(self.ns["send_large_video_in_parts"](str(self.media), 20))
        self.assertEqual(occupied.read_bytes(), b"unknown existing media")
        self.assertEqual(cuts, [])
        self.ns["_tg_requests"].post.assert_not_called()

    def test_done_segment_without_prepared_identity_cannot_remove_existing_part(self):
        cuts = self.prepare_parts()
        self.assertFalse(self.ns["send_large_video_in_parts"](str(self.media), 20, lambda *_: False))
        state, _, source = self.ns["_tg_progress_context"](str(self.media))
        key = next(iter(source["segments"]))
        saved = source["segments"][key]
        saved["status"] = "done"
        saved.pop("media_identity")
        source["items"][key] = {"status": "done", "task_id": "known", "receipt_contract_version": 1, "source_disposition": "caller_may_delete"}
        self.ns["_tg_save_state"](state)
        part = pathlib.Path(cuts[0][0])
        original = part.read_bytes()
        self.assertFalse(self.ns["send_large_video_in_parts"](str(self.media), 20))
        self.assertEqual(part.read_bytes(), original)
        self.ns["_tg_requests"].post.assert_not_called()

    def test_replaced_done_part_with_same_bytes_and_mtime_is_not_removed(self):
        cuts = self.prepare_parts()
        self.assertFalse(self.ns["send_large_video_in_parts"](str(self.media), 20, lambda *_: False))
        state, _, source = self.ns["_tg_progress_context"](str(self.media))
        key = next(iter(source["segments"]))
        saved = source["segments"][key]
        saved["status"] = "done"
        source["items"][key] = {"status": "done", "task_id": "known", "receipt_contract_version": 1, "source_disposition": "caller_may_delete"}
        self.ns["_tg_save_state"](state)
        part = pathlib.Path(cuts[0][0])
        replacement = part.with_suffix(".replacement")
        replacement.write_bytes(part.read_bytes())
        os.utime(replacement, ns=(part.stat().st_atime_ns, part.stat().st_mtime_ns))
        os.replace(replacement, part)
        self.assertFalse(self.ns["send_large_video_in_parts"](str(self.media), 20))
        self.assertTrue(part.exists())
        self.ns["_tg_requests"].post.assert_not_called()

    def test_completed_flow_keeps_unknown_files_in_current_and_legacy_directories(self):
        cuts = self.prepare_parts()
        self.setup_completed_api()
        current = self.media.parent / (".parts-" + self.media.stem + "-v2")
        legacy = self.media.parent / (".parts-" + self.media.stem)
        current.mkdir()
        legacy.mkdir()
        unknown = current / "unknown.mp4"
        old = legacy / "legacy-inflight.mp4"
        unknown.write_bytes(b"unknown current content")
        old.write_bytes(b"old in-flight content")
        self.assertTrue(self.ns["send_large_video_in_parts"](str(self.media), 20))
        self.assertEqual(unknown.read_bytes(), b"unknown current content")
        self.assertEqual(old.read_bytes(), b"old in-flight content")
        self.assertTrue(all(not pathlib.Path(path).exists() for path, _ in cuts))

    def test_legacy_recut_rejects_occupied_temporary_name(self):
        reader = self.ns["_tg_legacy_done_part_indices"]
        cuts = self.prepare_parts()
        self.ns["_tg_legacy_done_part_indices"] = reader
        proof = self.receipt("legacy-known", external_key=self.ns["tg_idempotency_key"](str(self.media)) + "-part-000")
        self.use_real_legacy_ledger([proof])
        directory = self.media.parent / (".parts-" + self.media.stem + "-v2")
        directory.mkdir()
        occupied = directory / "legacy-part-000.mp4"
        occupied.write_bytes(b"unknown legacy part")
        self.assertFalse(self.ns["send_large_video_in_parts"](str(self.media), 20))
        self.assertEqual(cuts, [])
        self.assertEqual(occupied.read_bytes(), b"unknown legacy part")
        self.ns["_tg_requests"].post.assert_not_called()

    def test_cut_refuses_existing_path_and_only_replaces_its_own_oversized_output(self):
        output = self.root / "candidate.mp4"
        output.write_bytes(b"unowned")
        runner = mock.Mock()
        self.ns["subprocess"] = types.SimpleNamespace(run=runner, TimeoutExpired=subprocess.TimeoutExpired)
        with self.assertRaises(RuntimeError):
            self.ns["_cut_one_part"](str(self.media), str(output), 0.0, 100.0, 20)
        self.assertEqual(output.read_bytes(), b"unowned")
        runner.assert_not_called()
        output.unlink()  # Test-owned fixture only.
        sizes = iter((40, 20))
        def run(command, **_kwargs):
            self.assertIn("-n", command)
            self.assertNotIn("-y", command)
            self.assertFalse(output.exists())
            output.write_bytes(b"x" * next(sizes))
            return types.SimpleNamespace(returncode=0, stderr="")
        runner.side_effect = run
        duration = self.ns["_cut_one_part"](str(self.media), str(output), 0.0, 100.0, 20)
        self.assertEqual(runner.call_count, 2)
        self.assertGreater(duration, 0.0)
        self.assertEqual(output.stat().st_size, 20)
        self.assertEqual(self.media.stat().st_size, 40)

    def test_prepared_identity_cannot_authorize_cleanup_at_a_different_path(self):
        part = self.root / "prepared.mp4"
        part.write_bytes(b"prepared bytes")
        proof = {"media_path": str(self.root / "different.mp4"),
                 "media_identity": self.ns["_tg_part_identity"](str(part))}
        self.assertFalse(self.ns["_tg_remove_prepared_part"](str(part), proof))
        self.assertEqual(part.read_bytes(), b"prepared bytes")

    def test_cached_done_invalid_timing_is_blocked_without_post_or_cleanup(self):
        cases = (
            {"actual_duration": float("nan")},
            {"actual_duration": float("inf")},
            {"actual_duration": 10000.0, "end_offset": 10000.0},
            {"actual_duration": True},
            {"start_offset": 1.0},
            {"end_offset": 49.0},
            {"end_offset": None},
        )
        for changes in cases:
            with self.subTest(changes=changes):
                fixture = CoordinatorP0Tests()
                fixture.setUp()
                try:
                    cuts = fixture.prepare_parts()
                    self.assertFalse(fixture.ns["send_large_video_in_parts"](str(fixture.media), 20, lambda *_: False))
                    state, _, source = fixture.ns["_tg_progress_context"](str(fixture.media))
                    key = next(iter(source["segments"]))
                    source["segments"][key].update(status="done", **changes)
                    source["items"][key] = {"status": "done", "task_id": "known",
                        "receipt_contract_version": 1, "source_disposition": "caller_may_delete"}
                    fixture.ns["_tg_save_state"](state)
                    part = pathlib.Path(cuts[0][0])
                    original = part.read_bytes()
                    self.assertFalse(fixture.ns["send_large_video_in_parts"](str(fixture.media), 20))
                    self.assertFalse(fixture.ns["send_large_video_in_parts"](str(fixture.media), 20))
                    self.assertEqual(part.read_bytes(), original)
                    saved = fixture.ns["_tg_progress_context"](str(fixture.media))[2]
                    self.assertTrue(saved["upload_blocked"])
                    self.assertEqual(saved["items"][key]["reason"], "part-timing-invalid")
                    self.assertNotIn("completed_at", saved)
                    fixture.ns["_tg_requests"].post.assert_not_called()
                    fixture.ns["_tg_requests"].get.assert_not_called()
                finally:
                    fixture.doCleanups()

    def test_legacy_done_invalid_timing_blocks_before_recut_or_post(self):
        cuts = self.prepare_parts()
        self.ns["_tg_legacy_done_part_indices"] = lambda _: {0}
        state, _, source = self.ns["_tg_progress_context"](str(self.media))
        source["part_bytes"] = 20
        source["segments"]["legacy-000"] = {
            "mode": "legacy", "status": "done", "receipt_contract_version": 1,
            "index": 0, "start_offset": 0.0, "actual_duration": float("inf"), "end_offset": float("inf"),
        }
        self.ns["_tg_save_state"](state)
        self.assertFalse(self.ns["send_large_video_in_parts"](str(self.media), 20))
        self.assertTrue(self.ns["_tg_progress_context"](str(self.media))[2]["upload_blocked"])
        self.assertEqual(cuts, [])
        self.ns["_tg_requests"].post.assert_not_called()
        self.assertTrue(self.media.exists())

    def test_prepared_timing_mismatch_never_submits_or_recuts(self):
        cuts = self.prepare_parts()
        self.assertFalse(self.ns["send_large_video_in_parts"](str(self.media), 20, lambda *_: False))
        state, _, source = self.ns["_tg_progress_context"](str(self.media))
        key = next(iter(source["segments"]))
        source["segments"][key]["end_offset"] = 45.0
        self.ns["_tg_save_state"](state)
        self.assertFalse(self.ns["send_large_video_in_parts"](str(self.media), 20))
        self.assertEqual(len(cuts), 1)
        self.assertTrue(pathlib.Path(cuts[0][0]).exists())
        self.ns["_tg_requests"].post.assert_not_called()

    def test_legacy_ledger_null_and_invalid_records_are_never_empty_history(self):
        reader = self.ns["_tg_legacy_done_part_indices"]
        cuts = self.prepare_parts()
        self.ns["_tg_legacy_done_part_indices"] = reader
        ledger = self.root / "legacy-ledger.json"
        self.ns["_tg_pathlib"] = types.SimpleNamespace(Path=lambda path: ledger if str(path) == "/opt/tg-bot-go/state/task-ledger.json" else pathlib.Path(path))
        invalid = (
            None, {}, {"records": []}, [None], [{}],
            [{"id": "known", "status": "done", "task": {}}],
            [{"id": "known", "status": "done", "task": {"id": "other"}}],
            [{"id": "known", "status": [], "task": {"id": "known"}}],
            [{"id": "known", "status": "done", "task": {"id": "known", "external_key": 123}}],
            [{"id": "known", "status": "done", "task": {"id": "known", "source": "unknown"}}],
            [{"id": "known", "status": "done", "task": {"id": "known"}}] * 2,
        )
        for value in invalid:
            with self.subTest(kind=type(value).__name__):
                ledger.write_text(json.dumps(value), encoding="utf-8")
                original = ledger.read_bytes()
                with self.assertRaises(RuntimeError):
                    reader(str(self.media))
                self.assertFalse(self.ns["send_large_video_in_parts"](str(self.media), 20))
                self.assertEqual(ledger.read_bytes(), original)
        self.assertEqual(cuts, [])
        self.ns["_tg_requests"].post.assert_not_called()
        self.assertTrue(self.media.exists())

    def test_legacy_empty_and_valid_unrelated_records_allow_new_source(self):
        reader = self.ns["_tg_legacy_done_part_indices"]
        cuts = self.prepare_parts()
        self.ns["_tg_legacy_done_part_indices"] = reader
        self.use_real_legacy_ledger([])
        self.assertEqual(reader(str(self.media)), set())
        self.use_real_legacy_ledger([{"id": "unrelated", "status": "done",
            "source": "forward", "task": {"id": "unrelated", "external_key": "unrelated-key",
                "source": {"site": "x", "account": "fixture", "content_id": "fixture"}}}])
        self.assertEqual(reader(str(self.media)), set())
        self.setup_completed_api()
        self.assertTrue(self.ns["send_large_video_in_parts"](str(self.media), 20))
        self.assertEqual(len(cuts), 2)

    def test_main_cannot_upgrade_invalid_done_timing_to_source_receipt(self):
        self.setup_main_io()
        self.initialize_deletion({"bilibili", "tg"})
        self.add_bilibili_log()
        self.add_receipt("bilibili")
        self.ns["probe_video"] = mock.Mock(return_value=(True, ""))
        cuts = self.prepare_parts()
        self.assertFalse(self.ns["send_large_video_in_parts"](str(self.media), 20, lambda *_: False))
        state, _, source = self.ns["_tg_progress_context"](str(self.media))
        key = next(iter(source["segments"]))
        source["segments"][key].update(status="done", actual_duration=10000.0, end_offset=10000.0)
        source["items"][key] = {"status": "done", "task_id": "known",
            "receipt_contract_version": 1, "source_disposition": "caller_may_delete"}
        self.ns["_tg_save_state"](state)
        self.ns["main"]()
        receipt = self.manifest()["sources"][self.fingerprint]
        self.assertNotIn("telegram", receipt["channels"])
        self.assertNotIn("delete_authorization", receipt)
        self.assertNotIn(self.media.name, self.ns["load_sent_registry"]())
        self.assertTrue(self.media.exists())
        self.assertTrue(pathlib.Path(cuts[0][0]).exists())
        self.ns["_tg_requests"].post.assert_not_called()
        self.ns["_tg_requests"].get.assert_not_called()

    def test_split_flow_cannot_report_success_without_any_completed_segment(self):
        cuts = self.prepare_parts()
        self.ns["probe_video_duration"] = lambda _: 0.25
        self.assertFalse(self.ns["send_large_video_in_parts"](str(self.media), 20))
        self.assertEqual(cuts, [])
        self.ns["_tg_requests"].post.assert_not_called()
        source = self.ns["_tg_progress_context"](str(self.media))[2]
        self.assertNotIn("completed_at", source)
        self.assertTrue(self.media.exists())

    def test_file_digest_caches_unchanged_identity_and_invalidates_modified_file(self):
        real_new = hashlib.new
        new_calls = []
        self.ns["hashlib"] = types.SimpleNamespace(
            new=lambda algorithm: (new_calls.append(algorithm), real_new(algorithm))[1]
        )

        first = self.ns["_file_digest"](str(self.media))
        second = self.ns["_file_digest"](str(self.media))
        self.assertEqual(first, second)
        self.assertEqual(len(new_calls), 1, "unchanged media should only be hashed once per process")

        original = self.media.stat()
        self.media.write_bytes(b"y" * original.st_size)
        os.utime(self.media, ns=(original.st_atime_ns, original.st_mtime_ns + 1_000_000_000))
        third = self.ns["_file_digest"](str(self.media))
        self.assertNotEqual(first, third)
        self.assertEqual(len(new_calls), 2, "changed media must invalidate the cached digest")

    def test_receipt_sync_skips_full_hash_when_success_log_has_no_candidate(self):
        pathlib.Path(self.ns["SUCCESS_LOG"]).write_text(
            json.dumps({
                "target": "bilibili", "status": "success", "outcome": "verified",
                "file_path": "videos/other_20261103_010203.mp4",
                "remote_receipt": "BV1234567890", "source_fingerprint": "a" * 64,
            }) + "\n" + json.dumps({
                "target": "acfun", "status": "failed", "outcome": "failed",
                "file_path": "videos/room_20261103_010203.mp4",
                "remote_receipt": "", "source_fingerprint": "b" * 64,
            }) + "\n",
            encoding="utf-8",
        )
        self.ns["_file_digest"] = mock.Mock(side_effect=AssertionError("unexpected full media hash"))

        self.assertEqual(self.ns["_sync_bilibili_receipt"](str(self.media)), "")
        self.assertEqual(self.ns["_sync_acfun_receipt"](str(self.media)), "")

        self.ns["_file_digest"].assert_not_called()

    def test_bilibili_receipt_sync_hashes_and_imports_matching_verified_candidate(self):
        pathlib.Path(self.ns["SUCCESS_LOG"]).write_text(
            json.dumps({
                "target": "bilibili", "status": "success", "outcome": "verified",
                "file_path": "videos/" + self.media.name,
                "remote_receipt": "BV1234567890", "source_fingerprint": "a" * 64,
            }) + "\n",
            encoding="utf-8",
        )
        self.ns["_file_digest"] = mock.Mock(return_value="a" * 64)
        self.ns["_bilibili_receipt_valid"] = lambda _entry: True
        self.ns["_record_verified_delivery"] = mock.Mock()

        receipt = self.ns["_sync_bilibili_receipt"](str(self.media))

        self.assertEqual(receipt, "BV1234567890")
        self.ns["_file_digest"].assert_called_once_with(str(self.media), "sha256")
        self.ns["_record_verified_delivery"].assert_called_once()

if __name__ == "__main__":
    unittest.main()

