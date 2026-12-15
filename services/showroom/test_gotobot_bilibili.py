import hashlib
import json
import sys
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import MagicMock, patch

sys.path.insert(0, str(Path(__file__).resolve().parent / "upstream"))
_MISSING_DEP = None
try:
    from showroom_recorder.services import gotobot_bilibili as bridge
    from showroom_recorder.services.recording import Recorder
    from showroom_recorder.services.uploading import UploaderBili, UploaderQueue
except ImportError as exc:
    _MISSING_DEP = exc
    bridge = MagicMock()
    Recorder = MagicMock()
    UploaderBili = MagicMock()
    UploaderQueue = MagicMock()


class SimulatedProcessExit(BaseException):
    pass


@unittest.skipIf(_MISSING_DEP is not None, f"optional showroom dependency missing: {_MISSING_DEP}")
class DelegationTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        path = Path(self.tmp.name) / "clip.mp4"
        path.write_bytes(b"video")
        self.path = path
        self.uploader = SimpleNamespace(file_path=str(path), room_url_key="room",
                                        expected_source_fingerprint="a" * 64,
                                        gotobot_task_id="", persist_intent=MagicMock())
        self.task_id = "api-v1-20261125-080000.123-abcd"
        self.data = dict(task_id=self.task_id, producer_id=bridge.PRODUCER,
                         external_key=bridge.recording_key("room", path),
                         source_ownership="external", accepted=True,
                         terminal=True, status="done", required_deliveries_complete=True,
                         source_disposition="caller_may_delete",
                         failed_deliveries=0, uncertain_deliveries=0, pending_deliveries=0,
                         artifacts=[dict(owner="external", sha256="a" * 64)],
                         deliveries=[dict(platform="bilibili", required=True, account_id="main",
                                          status="done", external_id="BV1234567890",
                                          external_url="https://www.bilibili.com/video/BV1234567890",
                                          remote_state="-1",
                                          receipt_verified_at="2026-11-25T00:00:00Z")])

    def test_complete_receipt(self):
        self.assertEqual(bridge.verified_receipt(self.data)[0], "BV1234567890")

    def test_terminal_without_proof_is_rejected(self):
        self.data["deliveries"][0].pop("receipt_verified_at")
        with self.assertRaises(RuntimeError):
            bridge.verified_receipt(self.data)

    def test_uncertain_is_not_success(self):
        self.data["uncertain_deliveries"] = 1
        with self.assertRaises(RuntimeError):
            bridge.verified_receipt(self.data)

    def test_post_once_and_persist_before_poll(self):
        with patch.object(bridge, "auth_headers", return_value={"X-Auth-Token": "fixture"}), \
                patch.object(bridge.requests, "Session") as factory:
            session = factory.return_value.__enter__.return_value
            session.post.return_value = SimpleNamespace(status_code=202, json=lambda: self.data)
            def poll(*args, **kwargs):
                self.uploader.persist_intent.assert_called_once_with(self.uploader)
                return SimpleNamespace(status_code=200, json=lambda: self.data)
            session.get.side_effect = poll
            self.assertEqual(bridge.delegate(self.uploader)[0], "BV1234567890")
            session.post.assert_called_once()
            self.assertEqual(self.uploader.gotobot_task_id, self.task_id)
            self.uploader.persist_intent.reset_mock()
            session.get.side_effect = None
            session.get.return_value = SimpleNamespace(status_code=200, json=lambda: self.data)
            bridge.delegate(self.uploader)
            session.post.assert_called_once()

    def test_lost_submission_does_not_retry(self):
        with patch.object(bridge, "auth_headers", return_value={"X-Auth-Token": "fixture"}), \
                patch.object(bridge.requests, "Session") as factory:
            session = factory.return_value.__enter__.return_value
            session.post.side_effect = TimeoutError()
            with self.assertRaises(TimeoutError):
                bridge.delegate(self.uploader)
            session.post.assert_called_once()
            session.get.assert_not_called()

    def build_queue(self):
        return UploaderQueue(
            intent_log_path=Path(self.tmp.name) / "intents.jsonl",
            failure_log_path=Path(self.tmp.name) / "failures.jsonl",
            success_log_path=Path(self.tmp.name) / "successes.jsonl",
        )

    def test_code_601_starts_account_cooldown_and_stops_further_uploads(self):
        import json
        import time
        from showroom_recorder.services.uploading import BiliRateLimited

        queue = self.build_queue()
        first = self.enqueue_recording(queue, backend="legacy")
        second = self.enqueue_recording(queue, backend="legacy")

        def limited(self_):
            self_.rate_limited = True
            raise BiliRateLimited("code=601")

        with patch.object(UploaderBili, "upload", autospec=True, side_effect=limited) as upload:
            self.assertFalse(queue._upload_with_retries(first))
            self.assertEqual(upload.call_count, 1)  # no immediate in-process retries
            self.assertEqual(first.attempt_count, 1)
            state = json.loads(Path(queue._bili_cooldown_path).read_text(encoding="utf-8"))
            self.assertGreater(state["until"], time.time() + 25 * 60)
            self.assertFalse(queue._upload_with_retries(second))
            self.assertEqual(upload.call_count, 1)  # cooldown: no remote call for other files
        self.assertEqual(second.attempt_count, 0)
        self.assertEqual({e["status"] for e in queue.intent_log.read_entries()}, {"retry_wait"})
        self.assertTrue(all(e["next_retry_at"] >= state["until"] - 1 for e in queue.intent_log.read_entries()))

    def test_upos_code_601_raises_rate_limited(self):
        import asyncio
        from showroom_recorder.services.uploading import BiliRateLimited, _install_upos_chunk_size_fallback

        class FakeBili:
            async def upos(self, file, total_size, response, tasks=3):
                return response

        bili = FakeBili()
        _install_upos_chunk_size_fallback(bili)
        with self.assertRaises(BiliRateLimited):
            asyncio.run(bili.upos("x.mp4", 1, {"OK": 0, "code": 601, "message": "slow down"}))

    def enqueue_recording(self, queue, backend="gotobot"):
        with patch.object(UploaderBili, "_load_bili_room_rule", return_value={}):
            uploader = UploaderBili(str(self.path), "room", "Fixture", "20261125_080000", backend=backend,
                                    expected_targets=["bilibili", "telegram"])
            queue.put(uploader)
        self.data["artifacts"][0]["sha256"] = uploader.expected_source_fingerprint
        return queue.uploader_queue.get_nowait()[-1]

    @patch.object(bridge, "auth_headers", return_value={"X-Auth-Token": "fixture"})
    @patch.object(bridge.requests, "Session")
    @patch.object(UploaderBili, "_load_bili_room_rule", return_value={})
    @patch("showroom_recorder.services.uploading.BiliBili")
    def test_restart_recovers_durable_task_by_readback_only(self, legacy, _room_rule, factory, _auth):
        queue = self.build_queue()
        uploader = self.enqueue_recording(queue)
        queue.success_log.upsert_entry(dict(file_path="older.mp4", target="bilibili", status="success",
                                            outcome="verified", remote_receipt="BV0000000000"))
        session = factory.return_value.__enter__.return_value
        session.post.return_value = SimpleNamespace(status_code=202, json=lambda: self.data)
        session.get.side_effect = SimulatedProcessExit
        with self.assertRaises(SimulatedProcessExit):
            queue._upload_with_retries(uploader)
        self.assertEqual(queue.intent_log.read_entries()[0]["gotobot_task_id"], self.task_id)

        recovered = self.build_queue()
        recovered._restore_intents()
        resumed = recovered.uploader_queue.get_nowait()[-1]
        session.get.side_effect = None
        session.get.return_value = SimpleNamespace(status_code=200, json=lambda: self.data)
        self.assertTrue(recovered._upload_with_retries(resumed))
        session.post.assert_called_once()
        self.assertEqual(session.get.call_count, 2)
        self.assertTrue(all(call.args[0] == f"{bridge.ENDPOINT}/{self.task_id}" for call in session.get.call_args_list))
        legacy.assert_not_called()
        self.assertEqual(recovered.intent_log.read_entries(), [])
        entries = recovered.success_log.read_entries()
        self.assertEqual(len(entries), 2)
        receipt = next(entry for entry in entries if entry.get("gotobot_task_id") == self.task_id)
        self.assertEqual(receipt["remote_receipt"], "BV1234567890")
        self.assertEqual(receipt["expected_targets"], ["bilibili", "telegram"])
        self.assertTrue(self.path.is_file())

    @patch.object(bridge, "auth_headers", return_value={"X-Auth-Token": "fixture"})
    @patch.object(bridge.requests, "Session")
    @patch("showroom_recorder.services.uploading.BiliBili")
    def test_restart_freezes_lost_task_id_without_second_submission(self, legacy, factory, _auth):
        queue = self.build_queue()
        uploader = self.enqueue_recording(queue)
        session = factory.return_value.__enter__.return_value
        session.post.side_effect = TimeoutError
        self.assertFalse(queue._upload_with_retries(uploader))

        recovered = self.build_queue()
        recovered._restore_intents()
        self.assertTrue(recovered.uploader_queue.empty())
        self.assertEqual(recovered.intent_log.read_entries()[0]["outcome"], "uncertain")
        self.assertEqual(recovered.failure_log.read_entries()[0]["gotobot_task_id"], "")
        self.assertEqual(recovered.success_log.read_entries(), [])
        self.assertTrue(self.path.is_file())
        legacy.assert_not_called()
        session.post.assert_called_once()
        session.get.assert_not_called()

    @patch.object(bridge, "auth_headers", return_value={"X-Auth-Token": "fixture"})
    @patch.object(bridge.requests, "Session")
    @patch.object(UploaderBili, "_load_bili_room_rule", return_value={})
    def test_pending_readback_yields_worker_and_survives_retry_limit_and_restart(self, _rule, factory, _auth):
        queue = self.build_queue()
        uploader = self.enqueue_recording(queue)
        uploader.max_attempts = 1
        session = factory.return_value.__enter__.return_value
        session.post.return_value = SimpleNamespace(status_code=202, json=lambda: self.data)
        session.get.side_effect = [SimpleNamespace(status_code=200, json=lambda: dict(self.data, terminal=False)),
                                   AssertionError("pending readback did not yield the upload worker")]
        self.assertFalse(queue._upload_with_retries(uploader))
        self.assertEqual(session.get.call_count, 1)
        self.assertEqual(queue.failure_log.read_entries(), [])
        self.assertTrue(self.path.is_file())

        recovered = self.build_queue()
        recovered._restore_intents()
        self.assertTrue(recovered.uploader_queue.empty())
        saved = recovered.intent_log.read_entries()[0]
        self.assertEqual(saved["status"], "retry_wait")
        self.assertEqual(saved["gotobot_task_id"], self.task_id)
        with patch("showroom_recorder.services.uploading.time.time", return_value=saved["next_retry_at"] + 1):
            recovered._enqueue_due_retries()
            resumed = recovered.uploader_queue.get_nowait()[-1]
            session.get.side_effect = bridge.requests.exceptions.Timeout()
            self.assertFalse(recovered._upload_with_retries(resumed))
        self.assertEqual(session.get.call_count, 2)
        self.assertEqual(recovered.failure_log.read_entries(), [])

        saved = recovered.intent_log.read_entries()[0]
        session.get.side_effect = None
        session.get.return_value = SimpleNamespace(status_code=200, json=lambda: self.data)
        with patch("showroom_recorder.services.uploading.time.time", return_value=saved["next_retry_at"] + 1):
            recovered._enqueue_due_retries()
            self.assertTrue(recovered._upload_with_retries(recovered.uploader_queue.get_nowait()[-1]))
        session.post.assert_called_once()
        self.assertEqual(session.get.call_count, 3)
        self.assertEqual(recovered.intent_log.read_entries(), [])
        self.assertEqual(recovered.success_log.read_entries()[0]["remote_receipt"], "BV1234567890")

    @patch.object(UploaderBili, "_load_bili_room_rule", return_value={})
    def test_restart_holds_saved_task_if_source_changed(self, _rule):
        queue = self.build_queue()
        uploader = self.enqueue_recording(queue)
        uploader.gotobot_task_id = self.task_id
        uploader.status, uploader.outcome = "uploading", "in_progress"
        queue.intent_log.record(uploader)
        self.path.write_bytes(b"other recording")

        recovered = self.build_queue()
        recovered._restore_intents()
        self.assertTrue(recovered.uploader_queue.empty())
        [held] = recovered.intent_log.read_entries()
        self.assertEqual(held["outcome"], "uncertain")
        self.assertEqual(held["source_fingerprint"], uploader.expected_source_fingerprint)
        self.assertEqual(held["gotobot_task_id"], self.task_id)
        self.assertEqual(recovered.success_log.read_entries(), [])

    @patch.object(bridge, "auth_headers", return_value={"X-Auth-Token": "fixture"})
    @patch.object(bridge.requests, "Session")
    def test_receipt_for_different_recording_digest_is_rejected(self, factory, _auth):
        self.uploader.gotobot_task_id = self.task_id
        self.data["artifacts"][0]["sha256"] = "b" * 64
        session = factory.return_value.__enter__.return_value
        session.get.return_value = SimpleNamespace(status_code=200, json=lambda: self.data)
        with self.assertRaisesRegex(RuntimeError, "recording artifact"):
            bridge.delegate(self.uploader)
        session.post.assert_not_called()

    @patch.object(bridge, "auth_headers", return_value={"X-Auth-Token": "fixture"})
    @patch.object(UploaderBili, "_load_bili_room_rule", return_value={})
    def test_completed_recording_handoff_uses_loopback_http(self, _rule, _auth):
        calls = []
        self.data["artifacts"][0]["sha256"] = hashlib.sha256(self.path.read_bytes()).hexdigest()
        receipt = self.data

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *_):
                pass

            def reply(self, status):
                self.send_response(status)
                self.end_headers()
                self.wfile.write(json.dumps(receipt).encode())

            def do_POST(self):
                request = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
                calls.append(("POST", self.path, self.headers.get("Idempotency-Key"), request))
                self.reply(202)

            def do_GET(self):
                calls.append(("GET", self.path))
                self.reply(200)

        queue = self.build_queue()
        config = SimpleNamespace(biliup=SimpleNamespace(line="AUTO", backend="gotobot"),
                                 webdav=SimpleNamespace(upload=False))
        recorder = Recorder("room", {"room_name": "Fixture", "room_id": 1}, queue, config,
                            api_client=object())
        recorder.enable_uploader_bili()
        recorder.output = str(self.path)
        recorder.time_str = "20261125_080000"

        with ThreadingHTTPServer(("127.0.0.1", 0), Handler) as server:
            thread = threading.Thread(target=server.serve_forever, daemon=True)
            thread.start()
            try:
                with patch.object(bridge, "ENDPOINT", f"http://127.0.0.1:{server.server_port}/api/v1/tasks"):
                    recorder._download_finish()
                    self.assertTrue(queue._upload_with_retries(queue.uploader_queue.get_nowait()[-1]))
            finally:
                server.shutdown()
                thread.join()

        self.assertEqual(len(calls), 2)
        method, path, key, request = calls[0]
        self.assertEqual((method, path, key), ("POST", "/api/v1/tasks", self.data["external_key"]))
        self.assertEqual(request["route_mode"], "showroom_bilibili")
        self.assertEqual(request["source"]["content_id"], self.data["artifacts"][0]["sha256"])
        self.assertEqual(calls[1], ("GET", f"/api/v1/tasks/{self.task_id}"))
        self.assertEqual(queue.success_log.read_entries()[0]["remote_receipt"], "BV1234567890")
        self.assertTrue(self.path.is_file())


@unittest.skipIf(_MISSING_DEP is not None, f"optional showroom dependency missing: {_MISSING_DEP}")
class LegacyBilibiliSchedulingTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.video = self.root / "room_20261125_080000.mp4"
        self.video.write_bytes(b"video-bytes")
        self.orig_cwd = Path.cwd()
        import os
        os.chdir(self.root)
        self.addCleanup(os.chdir, self.orig_cwd)

    def _write_yaml(self, content):
        (self.root / "biliup_config.yaml").write_text(content, encoding="utf-8")

    def _new_queue(self):
        return UploaderQueue(
            intent_log_path=self.root / "intents.jsonl",
            failure_log_path=self.root / "failures.jsonl",
            success_log_path=self.root / "successes.jsonl",
        )

    def _enqueue_legacy(self, queue, video=None):
        video = video or self.video
        with patch.object(UploaderBili, "_load_bili_room_rule", return_value={}):
            uploader = UploaderBili(
                str(video), "room", "Fixture", "20261125_080000", backend="legacy"
            )
            queue.put(uploader)
        return uploader

    def test_biliup_sdk_pin_matches_the_verified_production_version(self):
        from importlib.metadata import version
        self.assertEqual(version("biliup"), "1.2.1")

    def test_missing_cooldown_file_means_no_prior_cooldown(self):
        queue = self._new_queue()
        self.assertEqual(queue._bili_cooldown_state(), {"until": 0.0, "level": 0, "last": 0.0})

    def test_corrupt_cooldown_state_fails_closed_across_restart(self):
        queue = self._new_queue()
        uploader = self._enqueue_legacy(queue)
        Path(queue._bili_cooldown_path).write_text("{broken", encoding="utf-8")

        recovered = self._new_queue()
        recovered._restore_intents()
        self.assertTrue(recovered._bili_cooldown_unavailable)
        self.assertTrue(recovered.uploader_queue.empty())
        with patch.object(UploaderBili, "upload", autospec=True) as upload:
            self.assertFalse(recovered._upload_with_retries(uploader))
            upload.assert_not_called()

        [saved] = recovered.intent_log.read_entries()
        self.assertEqual(saved["status"], "blocked")
        self.assertEqual(saved["outcome"], "blocked")
        self.assertTrue(self.video.is_file())

    def test_cooldown_write_failure_blocks_current_and_following_uploads(self):
        from showroom_recorder.services.uploading import BiliRateLimited

        queue = self._new_queue()
        first = self._enqueue_legacy(queue)
        second_video = self.root / "second_20261125_080001.mp4"
        second_video.write_bytes(b"second-video")
        second = self._enqueue_legacy(queue, second_video)

        def limited(uploader):
            uploader.rate_limited = True
            raise BiliRateLimited("code=601")

        with patch.object(UploaderBili, "upload", autospec=True, side_effect=limited) as upload, \
                patch.object(queue, "_write_bili_cooldown", side_effect=RuntimeError("disk write failed")):
            self.assertFalse(queue._upload_with_retries(first))
            self.assertFalse(queue._upload_with_retries(second))

        self.assertEqual(upload.call_count, 1)
        self.assertEqual(first.attempt_count, 1)
        self.assertEqual(second.attempt_count, 0)
        self.assertEqual(len(queue.intent_log.read_entries()), 2)
        self.assertEqual({entry["status"] for entry in queue.intent_log.read_entries()}, {"blocked"})
        self.assertTrue(self.video.is_file())

    def test_601_marker_recovers_cooldown_after_restart(self):
        from showroom_recorder.services.uploading import BiliRateLimited

        queue = self._new_queue()
        first = self._enqueue_legacy(queue)
        second_video = self.root / "second_20261125_080001.mp4"
        second_video.write_bytes(b"second-video")
        second = self._enqueue_legacy(queue, second_video)

        def limited(uploader):
            uploader.rate_limited = True
            raise BiliRateLimited("code=601")

        with patch.object(UploaderBili, "upload", autospec=True, side_effect=limited), \
                patch.object(queue, "_write_bili_cooldown", side_effect=RuntimeError("disk write failed")):
            self.assertFalse(queue._upload_with_retries(first))
        marker = next(e["bili_cooldown_marker"] for e in queue.intent_log.read_entries() if e["rate_limited"])
        self.assertFalse(Path(queue._bili_cooldown_path).exists())

        recovered = self._new_queue()
        recovered._restore_intents()
        self.assertFalse(recovered._bili_cooldown_unavailable)
        self.assertEqual(recovered._bili_cooldown_state(), marker)
        with patch.object(UploaderBili, "upload", autospec=True) as upload:
            self.assertFalse(recovered._upload_with_retries(second))
            upload.assert_not_called()
        self.assertEqual(second.status, "retry_wait")
        self.assertEqual(second.next_retry_at, marker["until"])

    def test_incomplete_601_marker_blocks_legacy_queue(self):
        queue = self._new_queue()
        uploader = self._enqueue_legacy(queue)
        entry = queue.intent_log.build_entry(uploader)
        entry["rate_limited"] = True
        queue.intent_log.upsert_entry(entry)
        recovered = self._new_queue()
        recovered._restore_intents()
        self.assertTrue(recovered._bili_cooldown_unavailable)
        self.assertTrue(recovered.uploader_queue.empty())
        with patch.object(UploaderBili, "upload", autospec=True) as upload:
            self.assertFalse(recovered._upload_with_retries(uploader))
            upload.assert_not_called()

    def test_quarantined_ledger_remains_unreadable(self):
        queue = self._new_queue()
        queue.intent_log.path.write_text("{broken", encoding="utf-8")
        for _ in range(2):
            with self.assertRaises(RuntimeError):
                queue.intent_log.read_entries()
        self.assertTrue(queue.intent_log.path.with_name(queue.intent_log.path.name + ".corrupt").exists())

    def test_gotobot_receipt_does_not_clear_legacy_cooldown(self):
        queue = self._new_queue()
        with patch.object(UploaderBili, "_load_bili_room_rule", return_value={}):
            uploader = UploaderBili(str(self.video), "room", "Fixture", "20261125_080000", backend="gotobot")
            queue.put(uploader)
        uploader.remote_receipt = "BV1234567890"
        state = {"until": 2000000000, "level": 3, "last": 1900000000}
        queue._write_bili_cooldown(state)
        with patch.object(UploaderBili, "upload", autospec=True, return_value=None):
            self.assertTrue(queue._upload_with_retries(uploader))
        self.assertEqual(queue._bili_cooldown_state(), state)

    def test_due_retry_checks_original_source_fingerprint_before_requeue(self):
        queue = self._new_queue()
        uploader = self._enqueue_legacy(queue)
        original_fingerprint = uploader.expected_source_fingerprint
        uploader.status = "retry_wait"
        uploader.outcome = "failed"
        uploader.next_retry_at = 1
        queue.intent_log.record(uploader)

        recovered = self._new_queue()
        recovered._restore_intents()
        self.assertEqual(len(recovered._scheduled_retries), 1)
        self.video.write_bytes(b"a different recording")
        with patch("showroom_recorder.services.uploading.time.time", return_value=2):
            recovered._enqueue_due_retries()

        self.assertTrue(recovered.uploader_queue.empty())
        [saved] = recovered.intent_log.read_entries()
        self.assertEqual(saved["status"], "blocked")
        self.assertEqual(saved["outcome"], "blocked")
        self.assertEqual(saved["source_fingerprint"], original_fingerprint)
        self.assertEqual(recovered.failure_log.read_entries()[0]["status"], "blocked")

    def test_missing_fingerprint_is_not_retried_after_restart(self):
        queue = self._new_queue()
        uploader = self._enqueue_legacy(queue)
        entry = queue.intent_log.build_entry(uploader)
        entry.pop("source_fingerprint", None)
        entry["status"] = "retry_wait"
        entry["outcome"] = "failed"
        entry["next_retry_at"] = 10
        queue.intent_log.upsert_entry(entry)

        recovered = self._new_queue()
        recovered._restore_intents()
        self.assertTrue(recovered.uploader_queue.empty())
        [saved] = recovered.intent_log.read_entries()
        self.assertEqual(saved["status"], "blocked")
        self.assertEqual(saved["outcome"], "blocked")

    def test_uncertain_intent_is_never_requeued_after_restart(self):
        queue = self._new_queue()
        uploader = self._enqueue_legacy(queue)
        uploader.status = "uncertain"
        uploader.outcome = "uncertain"
        queue.intent_log.record(uploader)

        recovered = self._new_queue()
        recovered._restore_intents()
        self.assertTrue(recovered.uploader_queue.empty())
        [saved] = recovered.intent_log.read_entries()
        self.assertEqual(saved["status"], "uncertain")
        self.assertEqual(saved["outcome"], "uncertain")

    def test_success_receipt_is_durable_before_cooldown_clear(self):
        queue = self._new_queue()
        uploader = self._enqueue_legacy(queue)
        uploader.remote_receipt = "BV1234567890"

        def assert_receipt_precedes_clear():
            [receipt] = queue.success_log.read_entries()
            self.assertEqual(receipt["remote_receipt"], "BV1234567890")
            self.assertEqual(receipt["outcome"], "verified")

        with patch.object(UploaderBili, "upload", autospec=True, return_value=None), \
                patch.object(queue, "_clear_bili_cooldown", side_effect=assert_receipt_precedes_clear):
            self.assertTrue(queue._upload_with_retries(uploader))

        self.assertEqual(queue.intent_log.read_entries(), [])

    def test_upos_missing_chunk_size_uses_sdk_default(self):
        import asyncio
        from showroom_recorder.services.uploading import (
            BILI_UPOS_DEFAULT_CHUNK_SIZE,
            _install_upos_chunk_size_fallback,
        )

        class FakeBili:
            async def upos(self, file, total_size, response, tasks=3):
                return response

        bili = FakeBili()
        _install_upos_chunk_size_fallback(bili)
        response = {
            "auth": "auth-fixture",
            "endpoint": "//upos.example",
            "biz_id": 1,
            "upos_uri": "upos://fixture.mp4",
        }

        result = asyncio.run(bili.upos("fixture.mp4", 1, response))

        self.assertEqual(result["chunk_size"], BILI_UPOS_DEFAULT_CHUNK_SIZE)
        self.assertNotIn("chunk_size", response)

    def test_upos_chunk_size_fallback_preserves_valid_response(self):
        import asyncio
        from showroom_recorder.services.uploading import _install_upos_chunk_size_fallback

        class FakeBili:
            async def upos(self, file, total_size, response, tasks=3):
                return response

        bili = FakeBili()
        _install_upos_chunk_size_fallback(bili)
        response = {
            "auth": "auth-fixture",
            "endpoint": "//upos.example",
            "biz_id": 1,
            "upos_uri": "upos://fixture.mp4",
            "chunk_size": 5 * 1024 * 1024,
        }
        result = asyncio.run(bili.upos("fixture.mp4", 1, response))

        self.assertEqual(result["chunk_size"], 5 * 1024 * 1024)

    def test_upos_chunk_size_fallback_does_not_mask_invalid_response(self):
        import asyncio
        from showroom_recorder.services.uploading import _install_upos_chunk_size_fallback

        class FakeBili:
            async def upos(self, file, total_size, response, tasks=3):
                return response

        bili = FakeBili()
        _install_upos_chunk_size_fallback(bili)
        response = {"endpoint": "//upos.example", "upos_uri": "upos://fixture.mp4", "code": -400}

        with self.assertLogs(level="ERROR") as logs:
            result = asyncio.run(bili.upos("fixture.mp4", 1, response))

        self.assertNotIn("chunk_size", result)
        self.assertIn("auth,biz_id", "\n".join(logs.output))
        self.assertIn("code=-400", "\n".join(logs.output))

    def test_source_fingerprint_reuses_hash_for_unchanged_file(self):
        import hashlib
        import os
        from showroom_recorder.services.uploading import UploadTask

        task = UploadTask()
        task.file_path = str(self.video)
        real_sha256 = hashlib.sha256
        with patch("showroom_recorder.services.uploading.hashlib.sha256", wraps=real_sha256) as sha256:
            first = task.source_fingerprint()
            second = task.source_fingerprint()
            self.assertEqual(first, second)
            self.assertEqual(sha256.call_count, 1)

            original = self.video.stat()
            self.video.write_bytes(b"new-video-bytes")
            os.utime(self.video, ns=(original.st_atime_ns, original.st_mtime_ns + 1_000_000_000))
            changed = task.source_fingerprint()

        self.assertNotEqual(first, changed)
        self.assertEqual(sha256.call_count, 2)

    def test_unsupported_backend_rejected_in_init_upload_and_config(self):
        from showroom_recorder.utils.load_config import BiliupConfig
        for bad_backend in ("", "unknown", "y2a", None, 123):
            with self.subTest(bad_backend=bad_backend):
                with self.assertRaises(ValueError):
                    BiliupConfig.from_mapping({"backend": bad_backend})
                with self.assertRaises(ValueError):
                    UploaderBili(str(self.video), "room", "Fixture", "20261125_080000", backend=bad_backend)
        uploader = UploaderBili(str(self.video), "room", "Fixture", "20261125_080000", backend="legacy")
        uploader.backend = "unsupported"
        with self.assertRaises(ValueError):
            uploader.upload()

    def test_legacy_sdk_resolves_relative_delay_on_actual_upload_clock(self):
        from dataclasses import asdict
        from biliup.plugins.bili_webup import Data as RealData
        custom_rules = self.root / "custom-bilibili.yaml"
        (self.root / "config.json").write_text(json.dumps({"biliup": {"rules_file": str(custom_rules)}}), encoding="utf-8")
        custom_rules.write_text(
            "streamers:\n"
            "  room:\n"
            "    tid: 20\n"
            "    copyright: 1\n"
            "    delay_seconds: 14400\n"
            "    line: tx\n"
            "    submit: web\n"
            "    dynamic: 动态上线\n"
            "    no_reprint: 1\n",
            encoding="utf-8",
        )
        t_save = 1700000000
        t_upload = t_save + 5 * 86400  # 5 days after rule save

        with patch("showroom_recorder.services.uploading.time.time", return_value=t_save):
            uploader = UploaderBili(str(self.video), "room", "Fixture", "20261125_080000", backend="legacy")

        captured = {}
        with patch("showroom_recorder.services.uploading.time.time", return_value=t_upload), \
                patch("biliup.plugins.bili_webup.time.time", return_value=t_upload), \
                patch("showroom_recorder.services.uploading.BiliBili") as bili_cls:
            bili = bili_cls.return_value.__enter__.return_value
            bili.upload_file.return_value = {"filename": "part0"}
            bili.submit.return_value = {"code": 0, "data": {"bvid": "BV1234567890"}}

            def capture_data(video_obj):
                captured["video"] = video_obj
                return bili_cls.return_value

            bili_cls.side_effect = None
            with patch("showroom_recorder.services.uploading.Data", wraps=RealData) as data_cls:
                uploader.upload()
                created_video = bili_cls.call_args.args[0]

        self.assertEqual(created_video.dtime, t_upload + 14400)
        self.assertEqual(created_video.tid, 20)
        self.assertEqual(created_video.copyright, 1)
        self.assertEqual(created_video.dynamic, "动态上线")
        self.assertEqual(asdict(created_video).get("no_reprint"), 1)
        bili.upload_file.assert_called_once()
        self.assertEqual(bili.upload_file.call_args.kwargs["lines"], "tx")
        bili.submit.assert_called_once_with(submit_api="web")

    def test_legacy_sdk_bounds_immediate_and_cleared_defaults(self):
        # 4h lower bound, 15d upper bound, and immediate (0)
        for delay in (0, 4 * 3600, 15 * 86400):
            with self.subTest(delay=delay):
                self._write_yaml(f"streamers:\n  room:\n    delay_seconds: {delay}\n")
                now_ts = 1700500000
                with patch("showroom_recorder.services.uploading.time.time", return_value=now_ts), \
                        patch("biliup.plugins.bili_webup.time.time", return_value=now_ts), \
                        patch("showroom_recorder.services.uploading.BiliBili") as bili_cls:
                    bili = bili_cls.return_value.__enter__.return_value
                    bili.upload_file.return_value = {"filename": "part0"}
                    bili.submit.return_value = {"code": 0, "data": {"bvid": "BV1234567890"}}
                    uploader = UploaderBili(str(self.video), "room", "Fixture", "20261125_080000", backend="legacy")
                    uploader.upload()
                    video = bili_cls.call_args.args[0]
                    if delay == 0:
                        self.assertIsNone(video.dtime)
                    else:
                        self.assertEqual(video.dtime, now_ts + delay)

        # Cleared YAML entry uses existing default semantics
        self._write_yaml("streamers:\n  room:\n    user: bili-main\n")
        (self.root / "acfun").mkdir()
        (self.root / "acfun" / "rules.json").write_text(json.dumps({"room": {
            "tid": 20, "copyright": 1, "line": "tx", "dynamic": "stale",
            "dtime": 14400, "no_reprint": 1,
        }}), encoding="utf-8")
        with patch("showroom_recorder.services.uploading.BiliBili") as bili_cls:
            bili = bili_cls.return_value.__enter__.return_value
            bili.upload_file.return_value = {"filename": "part0"}
            bili.submit.return_value = {"code": 0, "data": {"bvid": "BV1234567890"}}
            uploader = UploaderBili(str(self.video), "room", "Fixture", "20261125_080000", lines="AUTO", backend="legacy")
            uploader.upload()
            video = bili_cls.call_args.args[0]
            self.assertEqual(video.tid, 137)
            self.assertEqual(video.copyright, 2)
            self.assertIsNone(video.dtime)
            self.assertEqual(video.dynamic, "")
            self.assertFalse(hasattr(video, "no_reprint"))
            self.assertEqual(bili.upload_file.call_args.kwargs["lines"], "AUTO")
            bili.submit.assert_called_once_with(submit_api="web")

    def test_legacy_sdk_rejects_invalid_delay_and_stale_dtime(self):
        for bad_yaml in (
            "streamers:\n  room:\n    delay_seconds: -1\n",
            "streamers:\n  room:\n    delay_seconds: 60\n",
            "streamers:\n  room:\n    delay_seconds: 14399\n",
            "streamers:\n  room:\n    delay_seconds: 1296001\n",
            "streamers:\n  room:\n    delay_seconds: true\n",
            "streamers:\n  room:\n    delay_seconds: \"bad\"\n",
            "streamers:\n  room:\n    dtime: 14400\n",
            "streamers:\n  room:\n    submit: app\n",
            "streamers:\n  room:\n    line: cntx\n",
        ):
            with self.subTest(bad_yaml=bad_yaml):
                self._write_yaml(bad_yaml)
                with self.assertRaises(ValueError):
                    UploaderBili(str(self.video), "room", "Fixture", "20261125_080000", backend="legacy")

    def test_v023_relative_dtime_requires_explicit_marker_and_restores_queue_intent(self):
        self._write_yaml("streamers:\n  room:\n    dtime: 2000000000\n    dtime_source: showroom-v0.2.3-relative\n")
        with self.assertRaises(ValueError):
            UploaderBili(str(self.video), "room", "Fixture", "20261125_080000", delay_seconds=0)
        self._write_yaml("streamers:\n  room:\n    dtime: 14400\n    dtime_source: showroom-v0.2.3-relative\n")
        uploader = UploaderBili(str(self.video), "room", "Fixture", "20261125_080000")
        self.assertEqual(uploader.bili_delay_seconds, 14400)
        queued_delay = uploader.metadata()["delay_seconds"]
        self._write_yaml("streamers:\n  room:\n    delay_seconds: 28800\n")
        now_ts = 1700000000
        with patch("showroom_recorder.services.uploading.time.time", return_value=now_ts), \
                patch("biliup.plugins.bili_webup.time.time", return_value=now_ts), \
                patch("showroom_recorder.services.uploading.BiliBili") as bili_cls:
            bili_cls.return_value.__enter__.return_value.upload_file.return_value = {"filename": "part0"}
            bili_cls.return_value.__enter__.return_value.submit.return_value = {"code": 0, "data": {"bvid": "BV1234567890"}}
            restored = UploaderBili(str(self.video), "room", "Fixture", "20261125_080000", delay_seconds=queued_delay)
            restored.upload()
            self.assertEqual(bili_cls.call_args.args[0].dtime, now_ts + 14400)
        for value in ("2000000000", "bad"):
            self._write_yaml(f"streamers:\n  room:\n    dtime: {value}\n")
            with self.assertRaises(ValueError):
                UploaderBili(str(self.video), "room", "Fixture", "20261125_080000", delay_seconds=0)
        for malformed in ("true", "0.0"):
            self._write_yaml(f"streamers:\n  room:\n    dtime: {malformed}\n")
            with self.assertRaises(ValueError):
                UploaderBili(str(self.video), "room", "Fixture", "20261125_080000", delay_seconds=0)
        self._write_yaml("streamers:\n  room:\n    dtime: 14400\n    delay_seconds: 28800\n    dtime_source: showroom-v0.2.3-relative\n")
        with self.assertRaises(ValueError):
            UploaderBili(str(self.video), "room", "Fixture", "20261125_080000")
        for invalid_yaml in (
            "streamers:\n  room:\n    dtime: 14400\n    dtime_source: unknown\n",
            "streamers:\n  room:\n    dtime_source: showroom-v0.2.3-relative\n",
            "streamers:\n  room:\n    dtime: 0\n    delay_seconds: 14400\n",
            "streamers:\n  room:\n    dtime: null\n",
            "streamers:\n  room:\n    delay_seconds: null\n",
            "streamers:\n  room:\n    delay_seconds: true\n",
            "streamers:\n  room:\n    delay_seconds: 60\n",
        ):
            self._write_yaml(invalid_yaml)
            with self.assertRaises(ValueError):
                UploaderBili(str(self.video), "room", "Fixture", "20261125_080000", delay_seconds=0)

    def test_legacy_bili_yaml_rejects_duplicate_schedule_and_selected_room_keys(self):
        for bad_yaml in (
            "streamers:\n  room:\n    dtime: 2000000000\n    dtime: 14400\n    dtime_source: showroom-v0.2.3-relative\n",
            "streamers:\n  room:\n    delay_seconds: 14400\n    delay_seconds: 28800\n",
            "streamers:\n  room:\n    delay_seconds: 14400\n  room:\n    delay_seconds: 28800\n",
        ):
            with self.subTest():
                self._write_yaml(bad_yaml)
                with self.assertRaises(ValueError):
                    UploaderBili(str(self.video), "room", "Fixture", "20261125_080000", delay_seconds=0)

    def test_legacy_bili_yaml_still_honors_yaml_merge_anchors(self):
        self._write_yaml(
            "defaults: &defaults\n"
            "  delay_seconds: 28800\n"
            "  dynamic: from-anchor\n"
            "streamers:\n"
            "  room:\n"
            "    <<: *defaults\n"
            "    dynamic: explicit-override\n"
        )
        uploader = UploaderBili(str(self.video), "room", "Fixture", "20261125_080000", delay_seconds=14400)
        self.assertEqual(uploader.bili_delay_seconds, 14400)
        self.assertEqual(uploader.bili_dynamic, "explicit-override")

    def test_gotobot_backend_uses_its_frozen_route_without_reading_legacy_yaml(self):
        self._write_yaml("streamers:\n  room:\n    dtime: 14400\n")
        uploader = UploaderBili(str(self.video), "room", "Fixture", "20261125_080000", backend="gotobot")
        self.assertEqual(uploader.backend, "gotobot")

    def test_legacy_immediate_intent_stays_immediate_after_rule_changes(self):
        self._write_yaml("streamers:\n  room:\n    delay_seconds: 0\n")
        uploader = UploaderBili(str(self.video), "room", "Fixture", "20261125_080000")
        saved_delay = uploader.metadata().get("delay_seconds")
        self.assertEqual(saved_delay, 0)
        self._write_yaml("streamers:\n  room:\n    delay_seconds: 14400\n")
        restored = UploaderBili(str(self.video), "room", "Fixture", "20261125_080000", delay_seconds=saved_delay)
        self.assertEqual(restored.bili_delay_seconds, 0)

    def test_recording_and_retry_days_after_save_use_upload_clock_not_save_clock(self):
        self._write_yaml(
            "streamers:\n"
            "  room:\n"
            "    tid: 20\n"
            "    copyright: 2\n"
            "    delay_seconds: 14400\n"
            "    line: tx\n"
            "    submit: web\n"
        )
        t_save = 1700000000
        t_retry = t_save + 3 * 86400  # 3 days after recording/save

        queue = UploaderQueue(
            intent_log_path=self.root / "intents.jsonl",
            failure_log_path=self.root / "failures.jsonl",
            success_log_path=self.root / "successes.jsonl",
        )
        config = SimpleNamespace(
            biliup=SimpleNamespace(line="AUTO", backend="legacy"),
            webdav=SimpleNamespace(upload=False),
        )
        recorder = Recorder("room", {"room_name": "Fixture", "room_id": 1}, queue, config, api_client=object())
        recorder.enable_uploader_bili()
        recorder.output = str(self.video)
        recorder.time_str = "20261125_080000"

        with patch("showroom_recorder.services.uploading.time.time", return_value=t_save):
            recorder._download_finish()

        # Simulate persistence across restart before retrying days later.
        entry = queue.intent_log.read_entries()[0]
        self.assertEqual(entry.get("delay_seconds"), 14400)
        recovered = UploaderQueue(
            intent_log_path=self.root / "intents.jsonl",
            failure_log_path=self.root / "failures.jsonl",
            success_log_path=self.root / "successes.jsonl",
        )
        recovered._restore_intents()
        resumed = recovered.uploader_queue.get_nowait()[-1]

        with patch("showroom_recorder.services.uploading.time.time", return_value=t_retry), \
                patch("biliup.plugins.bili_webup.time.time", return_value=t_retry), \
                patch("showroom_recorder.services.uploading.BiliBili") as bili_cls:
            bili = bili_cls.return_value.__enter__.return_value
            bili.upload_file.return_value = {"filename": "part0"}
            bili.submit.return_value = {"code": 0, "data": {"bvid": "BV1234567890"}}
            self.assertTrue(recovered._upload_with_retries(resumed))
            video = bili_cls.call_args.args[0]

        self.assertEqual(video.dtime, t_retry + 14400)
        self.assertEqual(video.tid, 20)
        self.assertEqual(bili.upload_file.call_args.kwargs["lines"], "tx")


if __name__ == "__main__":
    unittest.main()
