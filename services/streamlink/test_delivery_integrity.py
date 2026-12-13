"""Recorder delivery tests use temporary files and loopback fixtures."""
import datetime as dt
import importlib.util
import io
import json
import os
import pathlib
import queue
import shutil
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from types import SimpleNamespace
from unittest import mock

spec = importlib.util.spec_from_file_location("recorder_live_integrity", pathlib.Path(__file__).with_name("legacy_recording_fixture.py"))
recorder = importlib.util.module_from_spec(spec)
sys.modules[spec.name] = recorder
spec.loader.exec_module(recorder)


def receipt(task_id, **overrides):
    value = {"task_id": task_id, "status": "done", "terminal": True,
             "required_deliveries_complete": True, "source_disposition": "caller_may_delete",
             "failed_deliveries": 0, "uncertain_deliveries": 0, "pending_deliveries": 0}
    value.update(overrides)
    return value


class FakeTransport:
    def __init__(self, task_id):
        self.request = mock.Mock(return_value=(202, {"id": task_id, "status": "queued"}))
        self.get_task = mock.Mock(return_value=receipt(task_id))
        self.create_task = mock.Mock(return_value=receipt(task_id))

    def __call__(self, config, method, path, payload=None, idempotency_key=""):
        if method == "POST" and path == "/forward":
            return self.request(method, path, payload)
        if method == "POST" and path == "/api/v1/tasks":
            return 202, self.create_task(payload, idempotency_key)
        if method == "GET" and path.startswith("/api/v1/tasks/"):
            return 200, self.get_task(recorder.urllib.parse.unquote(path.split("/")[-1]))
        raise AssertionError("unexpected mock API operation")


class DeliveryIntegrityTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = pathlib.Path(self.temp.name)
        self.config_path = self.root / "config.json"
        self.state_path = self.root / "state.json"
        self.raw = {
            "state_file": str(self.state_path), "output_dir": str(self.root / "recordings"),
            "profile_dir": str(self.root / "profiles"), "max_concurrent": 2,
            "targets": {"demo": {"display_name": "Demo", "url": "https://example.test/live",
                                  "record_once": True, "updated_at": "revision-1", "remux_to_mp4": False}},
        }

    def manager(self, **changes):
        self.raw.update(changes)
        self.config_path.write_text(json.dumps(self.raw), encoding="utf-8")
        manager = recorder.RecorderManager(self.config_path)
        manager.load_config(force=True)
        return manager

    def queued(self, manager):
        media = self.root / "recordings" / "demo_20261103_123000.ts"
        media.write_bytes(b"recording bytes")
        target = manager.config["targets"]["demo"]
        manager._queue_pending_delivery(target, media, media.stem, "revision-1")
        return media, manager.pending_deliveries["demo"]

    def due(self, manager):
        for item in manager.pending_deliveries.values():
            item["next_action_at"] = ""
        manager.write_status()

    def client(self, task_id):
        return FakeTransport(task_id)

    def test_streamlink_real_go_api_multi_target_retry_restart_and_cleanup(self):
        """Recorder, Go API/ledger/worker and local upload fixtures form one loopback pipeline."""
        if not shutil.which("go"):
            self.skipTest("go toolchain is not available")
        repo = pathlib.Path(__file__).resolve().parents[2]
        module_root = repo / "apps" / "gotobot"
        go_root = self.root / "go-e2e"
        recording_dir = go_root / "recordings"
        recording_dir.mkdir(parents=True)
        stop_path = go_root / "stop-server"
        output_lines = queue.Queue()
        env = os.environ.copy()
        env["GOTORELAY_STREAMLINK_E2E_SERVER"] = "1"
        env["GOTORELAY_STREAMLINK_E2E_ROOT"] = str(go_root)
        binary = go_root / ("acceptance.test.exe" if os.name == "nt" else "acceptance.test")
        compiled = subprocess.run(
            ["go", "test", "-mod=readonly", "-c", "-o", str(binary), "./internal/server/acceptance"],
            cwd=module_root, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, timeout=300,
        )
        self.assertEqual(compiled.returncode, 0, compiled.stdout)
        process = subprocess.Popen(
            [str(binary), "-test.run=^TestStreamlinkMultiTargetHTTPProcessServer$", "-test.count=1", "-test.v"],
            cwd=module_root / "internal" / "server" / "acceptance", env=env, stdin=subprocess.DEVNULL,
            stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, bufsize=1,
        )

        def read_output():
            for line in process.stdout:
                output_lines.put(line.rstrip())

        reader = threading.Thread(target=read_output, daemon=True)
        reader.start()

        def stop_server():
            if process.poll() is None:
                try:
                    stop_path.write_text("stop", encoding="utf-8")
                    process.wait(timeout=15)
                except (OSError, subprocess.TimeoutExpired):
                    process.terminate()
                    try:
                        process.wait(timeout=5)
                    except subprocess.TimeoutExpired:
                        process.kill()
                        process.wait(timeout=5)
            reader.join(timeout=5)
            if process.stdout is not None:
                process.stdout.close()

        self.addCleanup(stop_server)
        endpoint = ""
        diagnostics = []
        deadline = time.monotonic() + 90
        while time.monotonic() < deadline:
            try:
                line = output_lines.get(timeout=0.2)
            except queue.Empty:
                if process.poll() is not None and not reader.is_alive():
                    break
                continue
            diagnostics.append(line)
            if line.startswith("STREAMLINK_E2E_ENDPOINT="):
                endpoint = line.split("=", 1)[1]
                break
        self.assertTrue(endpoint, "real Go delivery API did not start: " + "\n".join(diagnostics))

        token_path = self.root / "go-api-token.txt"
        token_path.write_text("streamlink-fixture-token", encoding="utf-8")
        self.raw.update(
            delivery_mode="async_v1",
            producer_id="streamlink-recorder",
            output_dir=str(recording_dir),
            tgbot_api_base_url=endpoint,
            tgbot_token_file=str(token_path),
            delivery_poll_seconds=5,
            delivery_max_retry_requests=3,
        )
        self.raw["targets"]["demo"]["delete_after_delivery"] = True
        manager = self.manager()
        media = recording_dir / "demo_20261126_123000.mp4"
        media.write_bytes(b"streamlink-to-go-multitarget-acceptance-media")
        content_id = "recording-sha-contract-1"
        target = manager.config["targets"]["demo"]
        manager._queue_pending_delivery(target, media, content_id, "fixture-revision-1")
        pending = manager.pending_deliveries["demo"]
        manager._retry_pending_deliveries()
        pending = manager.pending_deliveries["demo"]
        task_id = pending["task_id"]
        self.assertTrue(task_id)

        # A repeated producer request returns the same durable Go task and does
        # not enqueue a second set of target uploads.
        status, duplicate = recorder.tgbot_api_request(
            manager.config, "POST", "/api/v1/tasks", pending["request_payload"], pending["idempotency_key"]
        )
        self.assertEqual(status, 200)
        self.assertEqual(duplicate["task_id"], task_id)
        self.assertTrue(duplicate.get("existing"))
        self.assertTrue(media.is_file())

        def read_task():
            status, value = recorder.tgbot_api_request(manager.config, "GET", f"/api/v1/tasks/{task_id}")
            self.assertEqual(status, 200)
            return value

        deadline = time.monotonic() + 15
        partial = None
        while time.monotonic() < deadline:
            value = read_task()
            deliveries = {row["platform"]: row for row in value.get("deliveries", [])}
            if (value.get("terminal") is True and value.get("source_disposition") == "retain"
                    and value.get("failed_deliveries") == 1 and value.get("uncertain_deliveries") == 0
                    and deliveries.get("bilibili", {}).get("status") == "failed"
                    and deliveries.get("openlist", {}).get("status") == "done"
                    and deliveries.get("telegram", {}).get("status") == "done"):
                partial = value
                break
            time.sleep(0.05)
        self.assertIsNotNone(partial, f"expected verified partial success; got {read_task()}")
        self.assertFalse(partial["required_deliveries_complete"])
        self.assertEqual(partial["source_disposition"], "retain")
        self.assertTrue(media.is_file(), "a failed required destination must retain the recording")

        # Streamlink asks Go to retry only the confirmed failed destination.
        self.due(manager)
        manager._retry_pending_deliveries()
        self.assertEqual(manager.pending_deliveries["demo"]["retry_requests"], 1)
        started_path = go_root / "bilibili-submit-started"
        deadline = time.monotonic() + 15
        while not started_path.is_file() and time.monotonic() < deadline:
            time.sleep(0.02)
        self.assertTrue(started_path.is_file(), f"Bilibili retry did not reach the local archive fixture; pending={manager.pending_deliveries.get('demo')}; task={read_task()}")

        # Restart the Streamlink coordinator while the target readback is held.
        restarted = self.manager()
        self.due(restarted)
        restarted._retry_pending_deliveries()
        self.assertTrue(media.is_file(), "restart/pending receipts must not clear source media")
        self.assertEqual((go_root / "create-request-count").read_text(encoding="utf-8"), "2")

        (go_root / "allow-bilibili-readback").write_text("release", encoding="utf-8")
        deadline = time.monotonic() + 15
        complete = None
        while time.monotonic() < deadline:
            complete = read_task()
            if (complete.get("status") == "done" and complete.get("required_deliveries_complete") is True
                    and complete.get("source_disposition") == "caller_may_delete"):
                break
            time.sleep(0.05)
        self.assertIsNotNone(complete)
        self.assertEqual(complete["failed_deliveries"], 0)
        self.assertEqual(complete["uncertain_deliveries"], 0)
        deliveries = {row["platform"]: row for row in complete.get("deliveries", [])}
        self.assertEqual(deliveries["bilibili"]["status"], "done")
        self.assertTrue(deliveries["bilibili"].get("receipt_verified_at"))
        self.assertEqual(deliveries["openlist"]["status"], "done")
        self.assertIn(deliveries["openlist"].get("receipt_strength"), {"hash", "range_sample"})
        self.assertEqual(deliveries["telegram"]["status"], "done")
        self.assertEqual(deliveries["bilibili"]["attempts"], 2)
        self.assertEqual(deliveries["openlist"]["attempts"], 1)
        self.assertEqual(deliveries["telegram"]["attempts"], 1)

        # The restarted coordinator reads the known task receipt and only then
        # removes the source. It never repeats the task POST or a verified target.
        self.due(restarted)
        restarted._retry_pending_deliveries()
        self.assertFalse(media.exists())
        self.assertEqual((go_root / "create-request-count").read_text(encoding="utf-8"), "2")
        self.assertEqual(restarted.status["delivery_receipts"][pending["idempotency_key"]]["cleanup_state"], "deleted")

    def test_legacy_request_is_frozen_and_persisted_before_post(self):
        self.raw["targets"]["demo"]["delete_after_delivery"] = False
        manager = self.manager()
        media, pending = self.queued(manager)
        self.assertEqual(manager.config["delivery_mode"], "legacy_sync")
        task_id = pending["task_id"]
        client = self.client(task_id)
        def post(method, path, payload):
            stored = json.loads(self.state_path.read_text())["pending_deliveries"]["demo"]
            self.assertEqual(stored["request_payload"], payload)
            self.assertEqual(stored["task_state"], "submitting")
            self.assertEqual((method, path), ("POST", "/forward"))
            return 202, {"id": task_id}
        client.request.side_effect = post
        with mock.patch.object(recorder, "tgbot_api_request", side_effect=client):
            manager._retry_pending_deliveries()
        self.assertTrue(media.exists())
        self.assertEqual(manager.status["targets"]["demo"]["state"], "delivered")
        self.assertEqual(client.request.call_count, 1)

    def test_lost_acceptance_response_queries_same_task_after_restart(self):
        self.raw["targets"]["demo"]["delete_after_delivery"] = True
        manager = self.manager()
        media, pending = self.queued(manager)
        task_id = pending["task_id"]
        first = self.client(task_id)
        first.request.side_effect = OSError("response lost after acceptance")
        with mock.patch.object(recorder, "tgbot_api_request", side_effect=first):
            manager._retry_pending_deliveries()
        restarted = self.manager()
        self.due(restarted)
        second = self.client(task_id)
        with mock.patch.object(recorder, "tgbot_api_request", side_effect=second):
            restarted._retry_pending_deliveries()
        second.request.assert_not_called()
        second.get_task.assert_called_once_with(task_id)
        self.assertFalse(media.exists())
        self.assertEqual(restarted.completed_revision["demo"], "revision-1")

    def test_ambiguous_timeout_then_404_never_resubmits(self):
        manager = self.manager()
        media, pending = self.queued(manager)
        client = self.client(pending["task_id"])
        client.request.side_effect = OSError("unknown acceptance")
        with mock.patch.object(recorder, "tgbot_api_request", side_effect=client):
            manager._retry_pending_deliveries()
        restarted = self.manager()
        self.due(restarted)
        client = self.client(pending["task_id"])
        client.get_task.side_effect = recorder.TGBotAPIError(404, "task_not_found", "missing")
        with mock.patch.object(recorder, "tgbot_api_request", side_effect=client):
            restarted._retry_pending_deliveries()
        client.request.assert_not_called()
        self.assertEqual(restarted.pending_deliveries["demo"]["task_state"], "retained_manual")
        self.assertTrue(media.exists())

    def test_frozen_payload_survives_clock_and_config_change_before_submit(self):
        self.raw["targets"]["demo"]["delete_after_delivery"] = False
        manager = self.manager()
        media, pending = self.queued(manager)
        original = json.loads(json.dumps(pending["request_payload"]))
        self.raw["targets"]["demo"]["display_name"] = "Changed display"
        restarted = self.manager()
        client = self.client(pending["task_id"])
        future = dt.datetime(2030, 1, 1, tzinfo=dt.timezone.utc)
        with mock.patch.object(recorder, "utc_now", return_value=future), mock.patch.object(recorder, "tgbot_api_request", side_effect=client):
            restarted._retry_pending_deliveries()
        self.assertEqual(client.request.call_args.args[2], original)
        self.assertTrue(media.exists())

    def test_accepted_task_404_is_retained_without_resubmission(self):
        manager = self.manager()
        media, pending = self.queued(manager)
        pending.update(accepted=True, submit_attempts=1)
        manager.write_status()
        client = self.client(pending["task_id"])
        client.get_task.side_effect = recorder.TGBotAPIError(404, "task_not_found", "missing")
        with mock.patch.object(recorder, "tgbot_api_request", side_effect=client):
            manager._retry_pending_deliveries()
            manager._retry_pending_deliveries()
        client.request.assert_not_called()
        self.assertEqual(pending["task_state"], "retained_manual")
        self.assertTrue(pending["task_id"])
        self.assertTrue(media.exists())

    def test_completion_receipt_is_durable_before_pending_is_removed(self):
        self.raw["targets"]["demo"]["delete_after_delivery"] = True
        manager = self.manager()
        media, pending = self.queued(manager)
        task_id = pending["task_id"]
        writes = []
        original = manager.write_status
        def record_write():
            original()
            writes.append(json.loads(self.state_path.read_text()))
        with mock.patch.object(manager, "write_status", side_effect=record_write), mock.patch.object(recorder, "tgbot_api_request", side_effect=self.client(task_id)):
            manager._retry_pending_deliveries()
        self.assertTrue(any(row.get("delivery_receipts") and row["pending_deliveries"].get("demo", {}).get("task_state") in {"delivered", "cleanup_pending"} for row in writes))
        restarted = self.manager()
        with mock.patch.object(recorder, "tgbot_api_request") as client:
            restarted._retry_pending_deliveries()
        client.assert_not_called()
        self.assertTrue(any(row["task_id"] == task_id for row in restarted.status["delivery_receipts"].values()))
        self.assertFalse(media.exists())

    def test_delivered_tombstone_blocks_a_later_duplicate_queue(self):
        self.raw["targets"]["demo"]["delete_after_delivery"] = False
        manager = self.manager()
        media, pending = self.queued(manager)
        with mock.patch.object(recorder, "tgbot_api_request", side_effect=self.client(pending["task_id"])):
            manager._retry_pending_deliveries()
        manager._queue_pending_delivery(manager.config["targets"]["demo"], media, media.stem, "revision-1")
        with mock.patch.object(recorder, "tgbot_api_request") as client:
            manager._retry_pending_deliveries()
        client.assert_not_called()
        self.assertTrue(media.exists())
        saved = manager.status["delivery_receipts"][pending["idempotency_key"]]
        self.assertEqual(saved["cleanup_state"], "retained_manual")
        self.assertEqual(saved["retained_reason"], "delete_after_delivery_disabled")

    def test_missing_delete_flag_defaults_to_retaining_source(self):
        self.assertNotIn("delete_after_delivery", self.raw["targets"]["demo"])
        manager = self.manager()
        media, pending = self.queued(manager)
        self.assertFalse(manager.config["targets"]["demo"]["delete_after_delivery"])
        self.assertFalse(pending["delete_after_delivery"])
        with mock.patch.object(recorder, "tgbot_api_request", side_effect=self.client(pending["task_id"])):
            manager._retry_pending_deliveries()

        self.assertTrue(media.exists())
        self.assertNotIn("demo", manager.pending_deliveries)
        saved = manager.status["delivery_receipts"][pending["idempotency_key"]]
        self.assertEqual(saved["cleanup_state"], "retained_manual")
        self.assertEqual(saved["retained_reason"], "delete_after_delivery_disabled")
        self.assertEqual(manager.status["targets"]["demo"]["state"], "delivered")

    def test_delete_after_delivery_removes_media_only_after_complete_receipt(self):
        self.raw["targets"]["demo"]["delete_after_delivery"] = True
        manager = self.manager(delivery_mode="async_v1")
        media, pending = self.queued(manager)
        task_id = "accepted-cleanup-task"
        client = self.client(task_id)
        with mock.patch.object(recorder, "tgbot_api_request", side_effect=client):
            manager._retry_pending_deliveries()
            self.due(manager)
            manager._retry_pending_deliveries()

        self.assertFalse(media.exists())
        self.assertNotIn("demo", manager.pending_deliveries)
        saved = manager.status["delivery_receipts"][pending["idempotency_key"]]
        self.assertEqual(saved["cleanup_state"], "deleted")
        self.assertTrue(saved.get("cleanup_at"))
        self.assertEqual(manager.status["targets"]["demo"]["cleanup_state"], "deleted")

    def test_cleanup_failure_is_persisted_and_retried_without_resubmitting(self):
        self.raw["targets"]["demo"]["delete_after_delivery"] = True
        manager = self.manager(delivery_mode="async_v1")
        media, pending = self.queued(manager)
        task_id = "accepted-cleanup-retry-task"
        client = self.client(task_id)
        original_unlink = pathlib.Path.unlink
        failed_once = {"value": False}

        def unlink_once(path, *args, **kwargs):
            if path == media and not failed_once["value"]:
                failed_once["value"] = True
                raise PermissionError("synthetic permission failure")
            return original_unlink(path, *args, **kwargs)

        with mock.patch.object(recorder, "tgbot_api_request", side_effect=client):
            manager._retry_pending_deliveries()
            self.due(manager)
        with mock.patch.object(pathlib.Path, "unlink", new=unlink_once), mock.patch.object(
            recorder, "tgbot_api_request", side_effect=client
        ):
            manager._retry_pending_deliveries()

        self.assertTrue(media.exists())
        retry = manager.pending_deliveries["demo"]
        self.assertEqual(retry["task_state"], "cleanup_pending")
        self.assertGreaterEqual(retry.get("cleanup_attempts", 0), 1)
        self.assertTrue(retry.get("next_action_at"))
        self.assertEqual(retry["last_error"], "permission_denied")
        self.assertEqual(client.get_task.call_count, 1)

        restarted = self.manager()
        future = recorder.utc_now() + dt.timedelta(hours=1)
        with mock.patch.object(recorder, "utc_now", return_value=future), mock.patch.object(
            pathlib.Path, "unlink", new=unlink_once
        ), mock.patch.object(recorder, "tgbot_api_request") as request:
            restarted._retry_pending_deliveries()
        request.assert_not_called()

        self.assertFalse(media.exists())
        self.assertNotIn("demo", restarted.pending_deliveries)
        self.assertEqual(client.get_task.call_count, 1, "cleanup retry must not repoll or repost a delivered task")
        saved = restarted.status["delivery_receipts"][pending["idempotency_key"]]
        self.assertEqual(saved["cleanup_state"], "deleted")

    def test_cleanup_waits_while_another_local_delivery_references_the_file(self):
        self.raw["targets"]["demo"]["delete_after_delivery"] = True
        manager = self.manager(delivery_mode="async_v1")
        media, pending = self.queued(manager)
        task_id = "accepted-shared-cleanup-task"
        client = self.client(task_id)
        with mock.patch.object(recorder, "tgbot_api_request", side_effect=client):
            manager._retry_pending_deliveries()
            self.due(manager)
            manager.pending_deliveries["other"] = dict(
                pending, target_id="other", idempotency_key="other-key", task_id="other-task"
            )
            manager._retry_pending_deliveries()

        self.assertTrue(media.exists())
        self.assertEqual(manager.pending_deliveries["demo"]["task_state"], "cleanup_pending")
        self.assertEqual(manager.pending_deliveries["demo"]["last_error"], "source_referenced_by_other_delivery")

    def test_changed_source_identity_cannot_be_deleted_after_success_receipt(self):
        self.raw["targets"]["demo"]["delete_after_delivery"] = True
        manager = self.manager(delivery_mode="async_v1")
        media, pending = self.queued(manager)
        client = self.client("accepted-changed-source-task")
        with mock.patch.object(recorder, "tgbot_api_request", side_effect=client):
            manager._retry_pending_deliveries()
            self.due(manager)
            media.write_bytes(b"replacement media")
            manager._retry_pending_deliveries()

        self.assertTrue(media.exists())
        self.assertEqual(manager.pending_deliveries["demo"]["task_state"], "retained_manual")
        saved = manager.status["delivery_receipts"].get(pending["idempotency_key"])
        self.assertFalse(saved and saved.get("cleanup_state") == "deleted")

    def test_uncertain_and_incomplete_receipts_never_allow_cleanup(self):
        for override in ({"source_disposition": "retain", "uncertain_deliveries": 1},
                         {"source_disposition": "retry_later", "status": "uploading", "terminal": False},
                         {"required_deliveries_complete": False},
                         {"pending_deliveries": None}):
            with self.subTest(override=override):
                manager = self.manager()
                media, pending = self.queued(manager)
                task_id = pending["task_id"]
                client = self.client(task_id)
                client.get_task.return_value = receipt(task_id, **override)
                with mock.patch.object(recorder, "tgbot_api_request", side_effect=client):
                    manager._retry_pending_deliveries()
                self.assertTrue(media.exists())
                self.assertIn("demo", manager.pending_deliveries)
                self.assertNotEqual(manager.status["targets"]["demo"]["state"], "delivered")

    def test_corrupt_state_blocks_start_without_overwriting_it(self):
        self.state_path.write_text("broken journal", encoding="utf-8")
        with self.assertRaises(recorder.RecorderStateError):
            self.manager()
        self.assertEqual(self.state_path.read_text(), "broken journal")

    def test_old_pending_without_snapshot_requires_manual_reconciliation(self):
        manager = self.manager()
        media, pending = self.queued(manager)
        pending.pop("request_payload")
        pending.pop("source_identity")
        manager.write_status()
        restarted = self.manager()
        with mock.patch.object(recorder, "tgbot_api_request") as client:
            restarted._retry_pending_deliveries()
        client.assert_not_called()
        self.assertEqual(restarted.pending_deliveries["demo"]["task_state"], "retained_manual")
        self.assertTrue(media.exists())

    def test_low_disk_blocks_new_recordings_without_stopping_active_one(self):
        self.raw["targets"]["active"] = {"url": "https://example.test/active", "updated_at": "revision-live"}
        manager = self.manager()
        process = mock.Mock()
        process.poll.return_value = None
        manager.active["active"] = recorder.ActiveRecording(manager.config["targets"]["active"], process,
            self.root / "recordings" / "active.part.ts", recorder.iso_now(), "revision-live", io.BytesIO())
        with mock.patch.object(recorder.shutil, "disk_usage", return_value=SimpleNamespace(free=0)), mock.patch.object(manager, "_start") as start, mock.patch.object(manager, "_terminate") as terminate:
            manager.tick()
        start.assert_not_called()
        terminate.assert_not_called()
        self.assertIn("active", manager.active)
        self.assertTrue(manager.status["disk_pressure"]["blocked"])

    def test_source_replacement_blocks_network(self):
        manager = self.manager()
        media, pending = self.queued(manager)
        media.write_bytes(b"different recording")
        with mock.patch.object(recorder, "tgbot_api_request") as client:
            manager._retry_pending_deliveries()
        client.assert_not_called()
        self.assertIn("source_identity", pending["last_error"])
        self.assertTrue(media.exists())

    def test_async_is_explicit_and_keeps_same_external_key(self):
        manager = self.manager(delivery_mode="async_v1")
        media, pending = self.queued(manager)
        client = self.client("api-v1-accepted")
        frozen = json.loads(json.dumps(pending["request_payload"]))
        with mock.patch.object(recorder, "tgbot_api_request", side_effect=client):
            manager._retry_pending_deliveries()
        client.request.assert_not_called()
        client.create_task.assert_called_once_with(frozen, frozen["external_key"])
        self.assertTrue(media.exists())

    def test_write_failure_happens_before_any_post(self):
        manager = self.manager()
        self.queued(manager)
        client = self.client("unused")
        with mock.patch.object(recorder, "tgbot_api_request", side_effect=client), mock.patch.object(manager, "write_status", side_effect=OSError("disk full")):
            with self.assertRaises(OSError):
                manager._retry_pending_deliveries()
        client.request.assert_not_called()
        client.create_task.assert_not_called()

    def test_pending_mode_and_endpoint_survive_configuration_change(self):
        manager = self.manager()
        _media, pending = self.queued(manager)
        manager.config["delivery_mode"] = "async_v1"
        manager.config["tgbot_api_base_url"] = "https://changed.example.test"
        client = self.client(pending["task_id"])
        seen = []
        def transport(config, *args):
            seen.append((config["delivery_mode"], config["tgbot_api_base_url"]))
            return client(config, *args)
        with mock.patch.object(recorder, "tgbot_api_request", side_effect=transport):
            manager._retry_pending_deliveries()
        self.assertEqual(set(seen), {("legacy_sync", "http://127.0.0.1:8765")})
        client.create_task.assert_not_called()

    def test_wrong_receipt_task_id_is_retained(self):
        manager = self.manager()
        media, pending = self.queued(manager)
        client = self.client(pending["task_id"])
        client.get_task.return_value = receipt("unrelated-task")
        with mock.patch.object(recorder, "tgbot_api_request", side_effect=client):
            manager._retry_pending_deliveries()
        self.assertEqual(pending["last_error"], "receipt_identity_mismatch")
        self.assertTrue(media.exists())

    def test_explicit_zero_retry_limit_is_respected(self):
        manager = self.manager(delivery_max_retry_requests=0)
        self.assertEqual(manager.config["delivery_max_retry_requests"], 0)

    def test_existing_url_and_profile_validation_is_preserved(self):
        for values in ({"url": "https://name:secret@example.test/live"},
                       {"auth_profile": "../escape"},
                       {"niconico_timeshift_offset": "../../3h"}):
            target = {"id": "demo", "url": "https://example.test/live", **values}
            with self.subTest(values=values), self.assertRaises(ValueError):
                recorder.sanitize_target(target)

    def test_existing_niconico_command_keeps_timeshift_arguments(self):
        manager = self.manager()
        target = recorder.sanitize_target({"id": "nico", "url": "https://live.nicovideo.jp/watch/lv1",
                                           "niconico_timeshift_offset": "1h30m"})
        argv = recorder.build_streamlink_command(manager.config, target, self.root / "recordings" / "test.part.ts")
        self.assertIn("--no-config", argv)
        self.assertEqual(argv[argv.index("--niconico-timeshift-offset") + 1], "1h30m")

    def test_async_lost_response_never_reposts_after_restart_or_long_delay(self):
        sentinel = "PRIVATE_REMOTE_BODY_SENTINEL"
        manager = self.manager(delivery_mode="async_v1")
        media, pending = self.queued(manager)
        client = self.client("api-v1-unknown")
        client.create_task.side_effect = OSError(sentinel)
        with mock.patch.object(recorder, "tgbot_api_request", side_effect=client):
            manager._retry_pending_deliveries()
            manager._retry_pending_deliveries()
        self.assertEqual(client.create_task.call_count, 1)
        self.assertEqual(pending["task_state"], "retained_manual")
        first_submit = pending["first_submit_at"]
        self.assertTrue(first_submit)
        self.assertNotIn(sentinel, self.state_path.read_text())
        future = recorder.utc_now() + dt.timedelta(days=90)
        with mock.patch.object(recorder, "utc_now", return_value=future):
            restarted = self.manager()
            self.due(restarted)
            with mock.patch.object(recorder, "tgbot_api_request") as request:
                restarted._retry_pending_deliveries()
        request.assert_not_called()
        restored = restarted.pending_deliveries["demo"]
        self.assertEqual(restored["first_submit_at"], first_submit)
        self.assertEqual(restored["submit_attempts"], 1)
        self.assertFalse(restored["task_id"])
        self.assertTrue(media.exists())

    def test_async_interrupted_submission_marker_is_not_replayed(self):
        manager = self.manager(delivery_mode="async_v1")
        media, pending = self.queued(manager)
        pending.update(task_state="submitting", submit_attempts=1, first_submit_at=recorder.iso_now())
        manager.write_status()
        restarted = self.manager()
        with mock.patch.object(recorder, "tgbot_api_request") as request:
            restarted._retry_pending_deliveries()
        request.assert_not_called()
        self.assertEqual(restarted.pending_deliveries["demo"]["last_error"], "async_submission_interrupted")
        self.assertTrue(media.exists())

    def test_async_acceptance_without_valid_id_is_retained(self):
        manager = self.manager(delivery_mode="async_v1")
        media, pending = self.queued(manager)
        client = self.client("unused")
        client.create_task.return_value = {"status": "done", "task_id": "", "error": "PRIVATE_REMOTE_BODY_SENTINEL"}
        with mock.patch.object(recorder, "tgbot_api_request", side_effect=client):
            manager._retry_pending_deliveries()
            manager._retry_pending_deliveries()
        self.assertEqual(client.create_task.call_count, 1)
        self.assertEqual(pending["last_error"], "async_acceptance_id_missing")
        self.assertNotIn("PRIVATE_REMOTE_BODY_SENTINEL", self.state_path.read_text())
        self.assertTrue(media.exists())

    def test_async_first_submit_marker_is_durable_before_http(self):
        manager = self.manager(delivery_mode="async_v1")
        _media, pending = self.queued(manager)
        client = self.client("api-v1-safe")
        def create(payload, key):
            stored = json.loads(self.state_path.read_text())["pending_deliveries"]["demo"]
            self.assertTrue(stored["first_submit_at"])
            self.assertEqual(stored["submit_attempts"], 1)
            self.assertEqual(stored["task_state"], "submitting")
            self.assertEqual(stored["request_payload"], payload)
            return receipt("api-v1-safe")
        client.create_task.side_effect = create
        with mock.patch.object(recorder, "tgbot_api_request", side_effect=client):
            manager._retry_pending_deliveries()
        self.assertEqual(pending["task_id"], "api-v1-safe")

    def test_remote_diagnostics_and_urls_are_not_persisted(self):
        sentinel = "PRIVATE_REMOTE_BODY_SENTINEL"
        manager = self.manager()
        media, pending = self.queued(manager)
        client = self.client(pending["task_id"])
        client.get_task.return_value = receipt(pending["task_id"], status="failed", source_disposition="retain",
            required_deliveries_complete=False, failed_deliveries=1, error=sentinel, message=sentinel,
            warning=sentinel, url="https://example.test/" + sentinel,
            deliveries=[{"error": sentinel, "external_url": "https://example.test/" + sentinel}])
        with mock.patch.object(recorder, "tgbot_api_request", side_effect=client):
            manager._retry_pending_deliveries()
        self.assertNotIn(sentinel, self.state_path.read_text())
        self.assertEqual(pending["last_error"], "delivery_failed")
        self.assertNotIn("deliveries", pending["receipt"])
        self.assertNotIn("error", pending["receipt"])
        self.assertTrue(media.exists())

    def test_success_tombstone_contains_only_protocol_receipt_fields(self):
        sentinel = "PRIVATE_REMOTE_BODY_SENTINEL"
        manager = self.manager()
        _media, pending = self.queued(manager)
        client = self.client(pending["task_id"])
        client.get_task.return_value = receipt(pending["task_id"], message=sentinel, external_url=sentinel,
                                             artifacts=[{"path": sentinel}], error=sentinel)
        with mock.patch.object(recorder, "tgbot_api_request", side_effect=client):
            manager._retry_pending_deliveries()
        self.assertNotIn(sentinel, self.state_path.read_text())
        tombstone = manager.status["delivery_receipts"][pending["idempotency_key"]]
        self.assertEqual(tombstone["receipt"]["task_id"], pending["task_id"])
        self.assertNotIn("artifacts", tombstone["receipt"])

    def test_remote_api_error_code_is_not_kept_as_internal_reason(self):
        sentinel = "PRIVATE_REMOTE_BODY_SENTINEL"
        manager = self.manager()
        _media, pending = self.queued(manager)
        with mock.patch.object(recorder, "tgbot_api_request", side_effect=recorder.TGBotAPIError(503, sentinel, sentinel)):
            manager._retry_pending_deliveries()
        self.assertEqual(pending["last_error"], "http_503")
        self.assertNotIn(sentinel, self.state_path.read_text())

    def test_http_error_body_is_not_exposed_in_exception(self):
        sentinel = "PRIVATE_REMOTE_BODY_SENTINEL"
        manager = self.manager()
        error = recorder.urllib.error.HTTPError("https://example.test/" + sentinel, 500, sentinel, {},
                                               io.BytesIO(json.dumps({"error": {"code": sentinel, "message": sentinel}}).encode()))
        with mock.patch.object(recorder, "resolve_api_token", return_value=""), mock.patch.object(recorder.urllib.request, "urlopen", side_effect=error):
            with self.assertRaises(recorder.TGBotAPIError) as caught:
                recorder.tgbot_api_request(manager.config, "GET", "/api/v1/tasks/example")
        self.assertEqual(caught.exception.code, "http_500")
        self.assertNotIn(sentinel, str(caught.exception))

    def test_resaving_older_receipts_scrubs_remote_text(self):
        sentinel = "PRIVATE_REMOTE_BODY_SENTINEL"
        manager = self.manager()
        _media, pending = self.queued(manager)
        contaminated = receipt(pending["task_id"], error=sentinel, url=sentinel)
        pending.update(receipt=contaminated, last_error=sentinel)
        manager.status["targets"]["demo"] = {"last_error": sentinel}
        manager.status["delivery_receipts"] = {"old": {"receipt": dict(contaminated)}}
        manager.write_status()
        self.assertNotIn(sentinel, self.state_path.read_text())
        self.assertEqual(pending["last_error"], "previous_delivery_error")

    def test_malformed_receipt_status_is_safely_retained(self):
        sentinel = "PRIVATE_REMOTE_BODY_SENTINEL"
        manager = self.manager()
        media, pending = self.queued(manager)
        client = self.client(pending["task_id"])
        client.get_task.return_value = receipt(pending["task_id"], status={"error": sentinel})
        with mock.patch.object(recorder, "tgbot_api_request", side_effect=client):
            manager._retry_pending_deliveries()
        self.assertEqual(pending["last_error"], "receipt_schema_invalid")
        self.assertNotIn(sentinel, self.state_path.read_text())
        self.assertTrue(media.exists())

    def test_valid_cleanup_pending_receipt_keeps_polling(self):
        manager = self.manager()
        media, pending = self.queued(manager)
        client = self.client(pending["task_id"])
        client.get_task.return_value = receipt(pending["task_id"], status="cleanup_pending", terminal=False,
                                             source_disposition="retry_later")
        with mock.patch.object(recorder, "tgbot_api_request", side_effect=client):
            manager._retry_pending_deliveries()
        self.assertEqual(pending["task_state"], "polling")
        self.assertTrue(media.exists())


if __name__ == "__main__":
    unittest.main()
