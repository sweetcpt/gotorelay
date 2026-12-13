import json
import os
import queue
import shutil
import subprocess
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from unittest.mock import Mock
import sys

sys.path.insert(0, str(Path(__file__).resolve().parent / "upstream"))

from showroom_recorder.services import gotobot_openlist as bridge


class Handler(BaseHTTPRequestHandler):
    post_count = 0
    get_count = 0
    get_payloads = []
    post_payload = {}

    def do_POST(self):
        type(self).post_count += 1
        type(self).post_payload = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        self.send_json(202, {
            "accepted": True, "task_id": "api-v1-20261125-120000.000-a1",
            "producer_id": bridge.PRODUCER,
            "external_key": type(self).post_payload["external_key"],
            "source_ownership": "external",
            "deliveries": [{"target_id": "openlist:archive", "platform": "openlist", "required": True}],
        })

    def do_GET(self):
        type(self).get_count += 1
        payload = type(self).get_payloads.pop(0)
        self.send_json(200, payload)

    def send_json(self, status, payload):
        data = json.dumps(payload).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def log_message(self, *_args):
        pass


class OpenListBridgeTests(unittest.TestCase):
    def setUp(self):
        Handler.post_count = Handler.get_count = 0
        Handler.get_payloads = []
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.media = self.root / "room_20261125_120000.mp4"
        self.media.write_bytes(b"showroom recording fixture")
        self.sha = __import__("hashlib").sha256(self.media.read_bytes()).hexdigest()
        self.token_file = self.root / "config.yaml"
        self.token_file.write_text("api_token: test-token\n", encoding="utf-8")
        self.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()
        self.addCleanup(self.server.server_close)
        self.addCleanup(self.thread.join)
        self.addCleanup(self.server.shutdown)
        self.old_endpoint = bridge.ENDPOINT
        bridge.ENDPOINT = "http://127.0.0.1:%d/api/v1/tasks" % self.server.server_port
        self.addCleanup(setattr, bridge, "ENDPOINT", self.old_endpoint)
        self.intent = []

    def persist(self, key, task_id=None):
        if task_id is None:
            self.assertEqual(Handler.post_count, 0, "initial intent must be durable before the POST")
        self.intent.append((key, task_id))

    def call(self, *, task_id="", submission_started=False):
        return bridge.submit_or_read(
            path=str(self.media), room="room", source_sha256=self.sha,
            target_id="openlist:archive", task_id=task_id,
            submission_started=submission_started, persist_intent=self.persist,
            config_path=str(self.token_file),
        )

    def task_response(self, *, terminal=False, receipt_strength="hash", remote_state=None,
                      source_sha=None, target="openlist:archive"):
        return {
            "producer_id": bridge.PRODUCER,
            "external_key": bridge.recording_key("room", str(self.media)),
            "source_ownership": "external",
            "task_id": "api-v1-20261125-120000.000-a1",
            "terminal": terminal,
            "status": "done" if terminal else "uploading",
            "required_deliveries_complete": terminal,
            "source_disposition": "caller_may_delete" if terminal else "retain",
            "failed_deliveries": 0, "uncertain_deliveries": 0, "pending_deliveries": 0 if terminal else 1,
            "artifacts": [{"sha256": source_sha or self.sha}],
            "deliveries": [{
                "target_id": target, "platform": "openlist", "required": True,
                "status": "done" if terminal else "uploading",
                "external_id": "/archive/room/" + self.media.name,
                "remote_paths": ["/archive/room/" + self.media.name],
                "remote_state": remote_state or {
                    "hash": "verified:hash", "range_sample": "verified:range_sample",
                    "size_only": "verified:size_only",
                }.get(receipt_strength, "verified:unknown"),
                "receipt_strength": receipt_strength,
                "receipt_verified_at": "2026-11-25T12:01:00Z",
            }],
        }

    def test_first_submit_persists_intent_before_post_and_recovery_only_gets(self):
        self.assertIsNone(self.call())
        self.assertEqual(Handler.post_count, 1)
        key, task_id = self.intent[-1]
        self.assertEqual(task_id, "api-v1-20261125-120000.000-a1")
        self.assertEqual(Handler.post_payload["route_mode"], "showroom_openlist")
        self.assertEqual(Handler.post_payload["delivery_target_id"], "openlist:archive")
        self.assertEqual(Handler.post_payload["media_paths"], [str(self.media.resolve())])

        Handler.get_payloads = [self.task_response(), self.task_response(terminal=True)]
        with self.assertRaises(bridge.DelegationPending):
            self.call(task_id=task_id, submission_started=True)
        receipt = self.call(task_id=task_id, submission_started=True)
        self.assertEqual(receipt["remote_path"], "/archive/room/" + self.media.name)
        self.assertEqual(Handler.get_count, 2)
        self.assertEqual(Handler.post_count, 1)
        self.assertEqual(self.intent[-1][0], key)

    def test_missing_task_id_after_interrupted_submit_is_frozen_without_repost(self):
        saved = {}

        class SimulatedCrash(BaseException):
            pass

        def crash_after_persist(key, task_id=None):
            saved.update(submission_started=True, external_key=key, task_id=task_id or "")
            raise SimulatedCrash()

        with self.assertRaises(SimulatedCrash):
            bridge.submit_or_read(path=str(self.media), room="room", source_sha256=self.sha,
                                  target_id="openlist:archive", persist_intent=crash_after_persist,
                                  config_path=str(self.token_file))
        self.assertTrue(saved["submission_started"])
        self.assertEqual(Handler.post_count, 0)
        with self.assertRaises(bridge.DelegationUncertain):
            self.call(submission_started=saved["submission_started"])
        self.assertEqual(Handler.post_count, 0)

    def test_terminal_receipt_requires_strong_identity_and_exact_target(self):
        self.assertIsNone(self.call())
        task_id = self.intent[-1][1]
        Handler.get_payloads = [self.task_response(terminal=True, receipt_strength="size_only")]
        with self.assertRaises(bridge.DelegationUncertain):
            self.call(task_id=task_id, submission_started=True)
        Handler.get_payloads = [self.task_response(terminal=True, target="openlist:other")]
        with self.assertRaises(bridge.DelegationUncertain):
            self.call(task_id=task_id, submission_started=True)
        Handler.get_payloads = [self.task_response(terminal=True, source_sha="0" * 64)]
        with self.assertRaises(bridge.DelegationUncertain):
            self.call(task_id=task_id, submission_started=True)
        Handler.get_payloads = [self.task_response(
            terminal=True, receipt_strength="range_sample", remote_state="verified:hash")]
        with self.assertRaises(bridge.DelegationUncertain):
            self.call(task_id=task_id, submission_started=True)
        self.assertEqual(Handler.post_count, 1)

    def test_terminal_range_sample_receipt_requires_matching_evidence_state(self):
        self.assertIsNone(self.call())
        task_id = self.intent[-1][1]
        Handler.get_payloads = [self.task_response(terminal=True, receipt_strength="range_sample")]
        receipt = self.call(task_id=task_id, submission_started=True)
        self.assertEqual(receipt["receipt_strength"], "range_sample")
        self.assertEqual(receipt["remote_state"], "verified:range_sample")

    def test_ambiguous_post_error_does_not_retry(self):
        session = Mock()
        session.trust_env = True
        session.post.side_effect = bridge.requests.ConnectionError("fixture")
        with self.assertRaises(bridge.DelegationUncertain):
            bridge.submit_or_read(path=str(self.media), room="room", source_sha256=self.sha,
                                  target_id="openlist:archive", persist_intent=self.persist,
                                  config_path=str(self.token_file), session=session)
        self.assertEqual(len(self.intent), 1)
        with self.assertRaises(bridge.DelegationUncertain):
            bridge.submit_or_read(path=str(self.media), room="room", source_sha256=self.sha,
                                  target_id="openlist:archive", submission_started=True,
                                  persist_intent=self.persist, config_path=str(self.token_file),
                                  session=session)
        self.assertEqual(session.post.call_count, 1)

    def test_real_go_api_post_persisted_id_restart_and_recovery_get(self):
        """Exercise the Python bridge against the real Go handler over loopback."""
        if not shutil.which("go"):
            self.skipTest("go toolchain is not available")
        module_root = Path(__file__).resolve().parents[2] / "apps" / "gotobot"
        state_path = self.root / "delegation-state.json"
        stop_path = self.root / "stop-go-api"
        output_lines = queue.Queue()
        readers = {}

        def start_go_api():
            env = os.environ.copy()
            env["GOTOBOT_OPENLIST_CONTRACT_SERVER"] = "1"
            env["GOTOBOT_OPENLIST_CONTRACT_ROOT"] = str(self.root)
            env["GOTOBOT_OPENLIST_CONTRACT_STOP"] = str(stop_path)
            stop_path.unlink(missing_ok=True)
            process = subprocess.Popen(
                ["go", "test", "-mod=readonly", "./internal/server/api", "-run",
                 "^TestShowroomOpenListContractProcessServer$", "-count=1", "-v"],
                cwd=str(module_root), env=env, stdin=subprocess.DEVNULL,
                stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True,
                bufsize=1,
            )
            self.addCleanup(stop_go_api, process)

            def read_output():
                for line in process.stdout:
                    output_lines.put(line.rstrip())

            reader = threading.Thread(target=read_output, daemon=True)
            reader.start()
            readers[process] = reader
            self.addCleanup(reader.join, 5)
            endpoint = None
            diagnostics = []
            deadline = __import__("time").monotonic() + 90
            while __import__("time").monotonic() < deadline:
                if process.poll() is not None:
                    break
                try:
                    line = output_lines.get(timeout=0.2)
                except queue.Empty:
                    continue
                diagnostics.append(line)
                if line.startswith("OPENLIST_CONTRACT_ENDPOINT="):
                    endpoint = line.split("=", 1)[1]
                    break
            if endpoint is None:
                self.fail("real Go API did not start; output: " + "\n".join(diagnostics))
            bridge.ENDPOINT = endpoint
            return process

        def stop_go_api(process):
            if process.poll() is None:
                try:
                    stop_path.write_text("stop", encoding="utf-8")
                    process.wait(timeout=10)
                except (OSError, subprocess.TimeoutExpired):
                    process.terminate()
                    try:
                        process.wait(timeout=5)
                    except subprocess.TimeoutExpired:
                        process.kill()
                        process.wait(timeout=5)
            reader = readers.get(process)
            if reader is not None:
                reader.join(timeout=5)
            if process.stdout is not None:
                process.stdout.close()

        def persist(key, task_id=None):
            state = json.loads(state_path.read_text(encoding="utf-8")) if state_path.exists() else {}
            state.update(external_key=key, submission_started=True)
            if task_id:
                state["task_id"] = task_id
            state_path.write_text(json.dumps(state), encoding="utf-8")

        class CapturingSession(bridge.requests.Session):
            last_response = None
            last_exception = None
            last_method = ""
            methods = []

            def send(self, request, **kwargs):
                self.last_method = request.method
                self.methods.append(request.method)
                try:
                    self.last_response = super().send(request, **kwargs)
                    return self.last_response
                except Exception as exc:
                    self.last_exception = repr(exc)
                    raise

        session = CapturingSession()
        self.addCleanup(session.close)

        def contract_call(*, task_id="", submission_started=False):
            return bridge.submit_or_read(
                path=str(self.media), room="room", source_sha256=self.sha,
                target_id="openlist:archive", task_id=task_id,
                submission_started=submission_started, persist_intent=persist,
                config_path=str(self.token_file), session=session,
            )

        self.server.shutdown()
        self.server.server_close()
        self.thread.join(timeout=5)
        # Use the checked-in bridge module, not the mock HTTP fixture used by
        # the unit tests above. The Go helper starts only the real API handler.
        process = start_go_api()
        try:
            self.assertIsNone(contract_call())
        except bridge.DelegationUncertain as exc:
            response = session.last_response
            detail = session.last_exception or ("no HTTP response" if response is None else f"HTTP {response.status_code}: {response.text}")
            self.fail(f"{exc}; real Go API returned {detail}")
        self.assertEqual(session.last_method, "POST")
        saved = json.loads(state_path.read_text(encoding="utf-8"))
        self.assertTrue(saved["submission_started"])
        self.assertRegex(saved["task_id"], bridge.TASK_ID)
        self.assertEqual(self.media.read_bytes(), b"showroom recording fixture")

        stop_go_api(process)
        restarted = start_go_api()
        task_id = json.loads(state_path.read_text(encoding="utf-8"))["task_id"]
        with self.assertRaises(bridge.DelegationPending):
            contract_call(task_id=task_id, submission_started=True)
        self.assertEqual(session.last_method, "GET")
        self.assertEqual(session.last_response.status_code, 200)
        recovered = session.last_response.json()
        self.assertEqual(recovered["task_id"], task_id)
        self.assertEqual(recovered["external_key"], saved["external_key"])
        self.assertEqual(recovered["producer_id"], bridge.PRODUCER)
        self.assertEqual(recovered["deliveries"][0]["target_id"], "openlist:archive")
        self.assertEqual(recovered["status"], "pending")
        self.assertIsNone(restarted.poll(), "Go test server should remain alive after recovery GET")
        self.assertEqual(json.loads(state_path.read_text(encoding="utf-8"))["task_id"], task_id)
        self.assertEqual(self.media.read_bytes(), b"showroom recording fixture")

        # A complete local done/cache snapshot must still re-read the original
        # Go task after restart. The real handler currently reports pending.
        from fullchain_showroom_p0_test import load_functions

        coordinator = load_functions()
        coordinator["_netdisk_source_fingerprint"] = lambda _path: "fixture-fingerprint"
        coordinator["_file_digest"] = lambda _path, _algorithm: self.sha
        coordinator["_room_key_from_file"] = lambda _path: "room"
        coordinator["_gotobot_openlist_recording_key"] = bridge.recording_key
        coordinator["DELIVERY_SUCCESS_PATH"] = str(self.root / "delivery-success.json")
        coordinator["BASE_DIR"] = str(self.root)
        coordinator["_netdisk_save_state"] = Mock()
        coordinator["_record_netdisk"] = Mock()
        coordinator["DelegationPending"] = bridge.DelegationPending
        coordinator["DelegationUncertain"] = bridge.DelegationUncertain
        coordinator["_gotobot_openlist_submit_or_read"] = lambda **kwargs: bridge.submit_or_read(
            **kwargs, config_path=str(self.token_file), session=session)
        key = bridge.recording_key("room", str(self.media))
        identity = {
            "producer_id": bridge.PRODUCER, "external_key": key,
            "task_id": task_id, "source_ownership": "external",
            "target_id": "openlist:archive", "source_sha256": self.sha,
        }
        cached_receipt = {
            "remote_path": "/archive/room/" + self.media.name,
            "remote_state": "verified:hash", "receipt_strength": "hash",
            "receipt_verified_at": "2026-11-25T12:01:00Z",
        }
        completed_local_state = {
            "source_fingerprint": "fixture-fingerprint", "backend": "gotobot",
            "finalize_status": "done", "next_retry_at": 0,
            "gotobot_openlist": {
                "target_id": "openlist:archive", "external_key": key,
                "task_id": task_id, "source_sha256": self.sha,
                "submission_started": True, "receipt": cached_receipt,
                "receipt_identity": identity,
            },
        }
        coordinator["_record_verified_delivery"](
            str(self.media), "teldrive_openlist",
            file_id=cached_receipt["remote_path"], remote_path=cached_receipt["remote_path"],
            source_sha256=self.sha, size=self.media.stat().st_size,
            backend="gotobot", task_id=task_id, producer_id=bridge.PRODUCER,
            target_id="openlist:archive", receipt_strength="hash",
            remote_state="verified:hash", receipt_verified_at=cached_receipt["receipt_verified_at"],
        )
        self.assertIn("teldrive_openlist", coordinator["_confirmed_delivery_channels"](str(self.media)))
        before_methods = len(session.methods)
        result = coordinator["_upload_netdisk_via_gotobot"](
            str(self.media), {"target_id": "openlist:archive"},
            completed_local_state, "fixture-fingerprint", self.sha,
            self.media.stat().st_size,
        )
        self.assertFalse(result, "pending Go ledger state must override a cached local done receipt")
        self.assertEqual(session.methods[before_methods:], ["GET"])
        self.assertEqual(session.last_response.status_code, 200)
        self.assertEqual(completed_local_state["finalize_status"], "pending")
        self.assertNotIn("receipt", completed_local_state["gotobot_openlist"])
        self.assertNotIn("teldrive_openlist", coordinator["_confirmed_delivery_channels"](str(self.media)))


if __name__ == "__main__":
    unittest.main()
