import json
import hashlib
import hmac
import tempfile
import time
import unittest
from pathlib import Path
from unittest.mock import patch

from control import MonitorControl, config_revision
import legacy_monitor_fixture as monitor


class MonitorControlTest(unittest.TestCase):
    def cfg(self, root):
        return {
            "mcp_control": {
                "enabled": True,
                "directory": str(Path(root).resolve()),
                "owner": "idol-monitor",
                "hmac_key": "x" * 32,
                "request_ttl_seconds": 120,
            },
            "people": [],
        }

    def request(self, control, cfg, operation_id="op-1", **updates):
        now = time.time()
        payload = {
            "version": 1,
            "operation_id": operation_id,
            "owner": "idol-monitor",
            "action": "run",
            "platform": "x",
            "stream": "timeline",
            "account_id": "acct",
            "source_id": "source-1",
            "config_revision": config_revision(cfg),
            "route_revision": "route-1",
            "issued_at": now,
            "expires_at": now + 60,
        }
        payload.update(updates)
        (control.root / "requests" / f"{operation_id}.json").write_bytes(control._encode(payload))

    def result(self, control, operation_id="op-1"):
        return control._decode((control.root / "results" / f"{operation_id}.json").read_bytes())

    def test_full_monitor_retirement_rehearsal_disables_every_scheduler(self):
        cfg = {
            "x_enabled": False,
            "x": {"enabled": False},
            "instagram": {"enabled": False},
            "youtube": {"enabled": False},
            "people": [{"id": "fixture-person", "enabled": True, "bindings": [
                {"id": "x-binding", "source_id": "x-source", "platform": "x", "account_id": "x-acct", "handle": "x-user"},
                {"id": "ig-binding", "source_id": "ig-source", "platform": "instagram", "account_id": "ig-acct", "handle": "ig-user"},
                {"id": "yt-binding", "source_id": "yt-source", "platform": "youtube", "account_id": "UCfixture", "handle": "@yt-user"},
            ]}],
        }

        self.assertEqual(monitor.build_schedule(cfg), [])
        self.assertEqual(monitor.legacy_x_identities(cfg), [])
        self.assertEqual(monitor.legacy_instagram_identities(cfg, "stories"), [])
        self.assertEqual(monitor.legacy_instagram_identities(cfg, "feed_reels"), [])
        self.assertEqual(monitor.legacy_youtube_identities(cfg), [])
        # The Monitor scheduler can retire while shared Python helpers remain importable.
        self.assertTrue(callable(monitor.next_youtube_poll))
        self.assertTrue(callable(monitor.instagram_gallery_discover))

    def test_executes_only_unique_typed_loaded_task(self):
        with tempfile.TemporaryDirectory() as tmp:
            cfg = self.cfg(tmp)
            control = MonitorControl(cfg)
            self.request(control, cfg)
            task = {"platform": "x", "stream": "timeline", "account_id": "acct", "source_id": "source-1"}
            calls = []
            def execute(selected, loaded, manual=False):
                calls.append((selected, loaded, manual))
                return {"state": "succeeded", "finished_at": time.time()}
            self.assertTrue(control.process_one([task], cfg, execute))
            self.assertEqual(len(calls), 1)
            self.assertTrue(calls[0][2])
            self.assertEqual(self.result(control)["state"], "succeeded")
            self.assertTrue((control.root / "claims" / "op-1.json").exists())

    def test_tamper_is_blocked_before_execute(self):
        with tempfile.TemporaryDirectory() as tmp:
            cfg = self.cfg(tmp)
            control = MonitorControl(cfg)
            self.request(control, cfg)
            path = control.root / "requests" / "op-1.json"
            envelope = json.loads(path.read_text())
            envelope["signature"] = "0" * 64
            path.write_text(json.dumps(envelope))
            called = []
            control.process_one([], cfg, lambda *_a, **_k: called.append(True))
            self.assertEqual(called, [])
            self.assertEqual(self.result(control)["error_code"], "invalid_signed_request")

    def test_owner_revision_and_cooldown_fail_closed(self):
        for update, expected in (
            ({"owner": "other"}, "owner_mismatch"),
            ({"config_revision": "a" * 64}, "config_revision_changed"),
        ):
            with self.subTest(expected=expected), tempfile.TemporaryDirectory() as tmp:
                cfg = self.cfg(tmp)
                control = MonitorControl(cfg)
                self.request(control, cfg, **update)
                control.process_one([], cfg, lambda *_a, **_k: self.fail("must not execute"))
                self.assertEqual(self.result(control)["error_code"], expected)
        with tempfile.TemporaryDirectory() as tmp:
            cfg = self.cfg(tmp)
            control = MonitorControl(cfg)
            self.request(control, cfg)
            task = {
                "platform": "x", "stream": "timeline", "account_id": "acct",
                "source_id": "source-1", "next_allowed_at": time.time() + 90,
            }
            control.process_one([task], cfg, lambda *_a, **_k: self.fail("must not execute"))
            result = self.result(control)
            self.assertEqual(result["error_code"], "source_cooldown")
            self.assertGreater(result["next_allowed_at"], time.time())

    def test_duplicate_operation_is_not_reexecuted(self):
        with tempfile.TemporaryDirectory() as tmp:
            cfg = self.cfg(tmp)
            control = MonitorControl(cfg)
            self.request(control, cfg)
            task = {"platform": "x", "stream": "timeline", "account_id": "acct", "source_id": "source-1"}
            calls = []
            def execute(*_a, **_k):
                calls.append(True)
                return {"state": "succeeded", "finished_at": time.time()}
            control.process_one([task], cfg, execute)
            self.request(control, cfg)
            control.process_one([task], cfg, execute)
            self.assertEqual(len(calls), 1)

    def test_status_is_signed_and_contains_no_secret(self):
        with tempfile.TemporaryDirectory() as tmp:
            cfg = self.cfg(tmp)
            control = MonitorControl(cfg)
            control.heartbeat([{
                "platform": "instagram", "stream": "stories", "account_id": "acct",
                "source_id": "source-1", "next": 123, "next_allowed_at": 0,
            }], cfg)
            raw = (control.root / "status.json").read_text()
            self.assertNotIn("x" * 32, raw)
            status = control._decode(raw.encode())
            self.assertEqual(status["owner"], "idol-monitor")
            self.assertEqual(status["sources"][0]["stream"], "stories")

    def test_signed_status_restores_cooldown_after_restart(self):
        with tempfile.TemporaryDirectory() as tmp:
            cfg = self.cfg(tmp)
            control = MonitorControl(cfg)
            future = time.time() + 120
            task = {
                "platform": "x", "stream": "timeline", "account_id": "acct",
                "source_id": "source-1", "next_allowed_at": future,
                "last_state": "failed", "last_reason": "scan_failed",
            }
            control.heartbeat([task], cfg)
            restarted = MonitorControl(cfg)
            restored = {
                "platform": "x", "stream": "timeline", "account_id": "acct",
                "source_id": "source-1",
            }
            restarted.restore([restored], cfg)
            self.assertAlmostEqual(restored["next_allowed_at"], future, places=3)
            self.assertEqual(restored["last_state"], "failed")

    def test_restart_marks_orphaned_claim_uncertain(self):
        with tempfile.TemporaryDirectory() as tmp:
            cfg = self.cfg(tmp)
            control = MonitorControl(cfg)
            self.request(control, cfg)
            request = control.root / "requests" / "op-1.json"
            claim = control.root / "claims" / "op-1.json"
            request.replace(claim)
            restarted = MonitorControl(cfg)
            restarted.restore([], cfg)
            result = self.result(restarted)
            self.assertEqual(result["state"], "uncertain")
            self.assertEqual(result["error_code"], "interrupted_execution")

    def test_manual_endpoint_and_redirect_denied(self):
        import http.server
        import threading
        import urllib.error
        import urllib.request
        hits = []
        class Redirect(http.server.BaseHTTPRequestHandler):
            def do_POST(self):
                hits.append(self.path)
                self.send_response(307)
                self.send_header("Location", "/unexpected")
                self.end_headers()
            def log_message(self, *args):
                pass
        with http.server.ThreadingHTTPServer(("127.0.0.1", 0), Redirect) as srv:
            worker = threading.Thread(target=srv.serve_forever, daemon=True)
            worker.start()
            try:
                origin = f"http://127.0.0.1:{srv.server_port}/forward"
                self.assertTrue(monitor._manual_forward_url(origin))
                for url in ("http://localhost:8765/forward","https://example.invalid/forward",
                            "http://127.0.0.1:8765/forward?sync=true","http://user@127.0.0.1:8765/forward"):
                    self.assertFalse(monitor._manual_forward_url(url))
                with self.assertRaises(urllib.error.HTTPError):
                    monitor._forward_open(urllib.request.Request(origin, data=b"fixture"), 2, True)
                self.assertEqual(hits, ["/forward"])
            finally:
                srv.shutdown()
                worker.join()

    def test_manual_forward_binds_operation_and_exact_body_and_suppresses_notifications(self):
        class Response:
            def __init__(self, payload):
                self.payload = payload
            def __enter__(self):
                return self
            def __exit__(self, *_args):
                return False
            def read(self, *args):
                return json.dumps(self.payload).encode()

        with tempfile.TemporaryDirectory() as tmp:
            cfg = self.cfg(tmp)
            cfg["tgbot"] = {"url": "http://127.0.0.1:8765/forward", "chat_id": 123, "token": "fixture"}
            control = MonitorControl(cfg)
            self.request(control, cfg)
            task = {"platform": "x", "stream": "timeline", "account_id": "acct", "source_id": "source-1"}
            seen = []

            def urlopen(req, timeout=None, manual=False):
                self.assertTrue(manual)
                seen.append(req)
                body = json.loads(req.data)
                source = body["source"]
                task_id = body.get("id") or "source-forward-" + hashlib.sha256(
                    "\x00".join([source["site"].lower(), source["account"].lower(), source["content_id"]]).encode()
                ).hexdigest()[:32]
                return Response({"id": task_id, "status": "pending"})

            def execute(_selected, loaded, manual=False):
                self.assertTrue(manual)
                self.assertTrue(monitor.tgbot_send_text(
                    loaded["tgbot"]["url"], 123, "hello", "fixture",
                    {"site": "x", "account": "acct", "content_id": "text-1"},
                ))
                self.assertTrue(monitor.tgbot_send_url(
                    loaded["tgbot"]["url"], 123, "https://x.com/acct/status/123456789012",
                    "fixture", {"site": "x", "account": "acct", "content_id": "123456789012"},
                ))
                self.assertFalse(monitor.notify_stage(loaded, "name", "X", "manual"))
                monitor.notify_instagram_pause(loaded, "rate_limited")
                return {"state": "succeeded", "finished_at": time.time()}

            with patch.object(monitor, "_forward_open", side_effect=urlopen):
                control.process_one([task], cfg, execute)

            self.assertEqual(len(seen), 2)
            result = self.result(control)
            self.assertEqual(len(result["scan"]["task_ids"]), 2)
            self.assertFalse(result["scan"]["counts_complete"])
            for req in seen:
                operation = req.get_header("X-mcp-python-operation")
                signature = req.get_header("X-mcp-python-signature")
                self.assertEqual(operation, "op-1")
                expected = hmac.new(
                    b"x" * 32, b"op-1\n" + req.data, hashlib.sha256
                ).hexdigest()
                self.assertEqual(signature, expected)

    def test_instagram_mixed_scan_reports_failed_acceptance_and_exact_child_ids(self):
        class Reply:
            def __init__(self, payload):
                self.payload = payload
            def __enter__(self):
                return self
            def __exit__(self, *_args):
                return False
            def read(self, *args):
                return json.dumps(self.payload).encode()

        for stream, kind, key in (("stories", "story", "ins_stories_"),
                                  ("feed_reels", "post", "ins_feed_")):
            with self.subTest(stream=stream), tempfile.TemporaryDirectory() as tmp:
                cfg = self.cfg(tmp)
                cfg.update(gallery_dl_path="gallery-dl", instagram={},
                           tgbot={"url": "http://127.0.0.1:8765/forward", "chat_id": 123})
                control = MonitorControl(cfg)
                self.request(control, cfg, platform="instagram", stream=stream)
                ids = ["123456789001", "123456789002", "123456789003"]
                items = [
                    {"kind": kind, "content_id": content, "url": "https://www.instagram.com/" +
                     (f"stories/acct/{content}/" if kind == "story" else f"p/{content}/"),
                     "description": "", "published_at": ""}
                    for content in ids
                ]
                accepted_id = "legacy-social-get-" + hashlib.sha256(
                    ("instagram\x00acct\x00" + ids[1]).encode()
                ).hexdigest()[:32]
                sent = []
                marked = []
                def forward(req, timeout=None, manual=False):
                    self.assertTrue(manual)
                    body = json.loads(req.data)
                    sent.append(body["source"]["content_id"])
                    if body["source"]["content_id"] == ids[1]:
                        return Reply({"id": accepted_id, "status": "pending"})
                    return Reply({"id": body["id"], "status": "failed"})
                baseline = monitor.InstagramBaselineStore(str(Path(tmp) / "baseline.json"))
                baseline.ensure_initial_feed_baseline("acct", [ids[0]])
                fn = (lambda: monitor.monitor_ins_stories("creator", "acct", "acct", None, cfg)
                      if stream == "stories" else
                      monitor.monitor_ins_feed("creator", "acct", "acct", None, baseline, cfg))
                task = {"platform": "instagram", "stream": stream, "account_id": "acct",
                        "source_id": "source-1", "key": key + "acct", "fn": fn}
                with patch.object(monitor, "instagram_gallery_discover", return_value=items), \
                     patch.object(monitor, "is_new", side_effect=lambda url: ids[0] not in url), \
                     patch.object(monitor, "_forward_open", side_effect=forward), \
                     patch.object(monitor, "mark_seen", side_effect=marked.append):
                    self.assertTrue(control.process_one([task], cfg, monitor.execute_schedule_task))
                result = self.result(control)
                self.assertEqual(result["state"], "failed")
                self.assertEqual(result["scan"], {
                    "discovered": 3, "accepted": 1, "skipped": 1, "failed": 1,
                    "counts_complete": True, "task_ids": [accepted_id], "task_ids_truncated": False,
                })
                self.assertEqual(sent, ids[1:])
                self.assertEqual(marked, [items[1]["url"]])
                self.assertGreater(result["next_allowed_at"], result["finished_at"])

    def test_scan_child_id_bound_and_unknown_discovery(self):
        from control import scan_task_accepted
        with tempfile.TemporaryDirectory() as tmp:
            cfg = self.cfg(tmp)
            control = MonitorControl(cfg)
            self.request(control, cfg)
            task = {"platform": "x", "stream": "timeline", "account_id": "acct", "source_id": "source-1"}
            def execute(_task, _cfg, manual=False):
                for i in range(257):
                    scan_task_accepted("legacy-social-get-" + f"{i:032x}")
                scan_task_accepted("not-a-durable-child")
                return {"state": "failed", "finished_at": time.time()}
            control.process_one([task], cfg, execute)
            scan = self.result(control)["scan"]
            self.assertNotIn("discovered", scan)
            self.assertFalse(scan["counts_complete"])
            self.assertTrue(scan["task_ids_truncated"])
            self.assertEqual(len(scan["task_ids"]), 256)


if __name__ == "__main__":
    unittest.main()
