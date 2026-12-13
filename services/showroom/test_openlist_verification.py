import http.server
import json
import pathlib
import socket
import tempfile
import threading
import unittest
import urllib.error
import urllib.parse
import urllib.request

from fullchain_showroom_p0_test import load_functions


class _MockOpenListHandler(http.server.BaseHTTPRequestHandler):
    scenario = "ok"
    payload_bytes = b"SHOWROOM-MEDIA-" * 200

    def log_message(self, format, *args):
        return

    def do_POST(self):
        length = int(self.headers.get("Content-Length") or "0")
        body = self.rfile.read(length) if length > 0 else b""
        if self.path == "/api/fs/list":
            if self.scenario.startswith("paged"):
                req = json.loads(body)
                self.pages.append((req["page"], req["refresh"]))
                rows = [{"name": str(i)} for i in range(100)]
                if req["page"] == 2 and self.scenario != "paged_repeat":
                    rows = [{"name": "room_20261103_010203.mp4",
                             "size": len(self.payload_bytes) + int(self.scenario == "paged_wrong_size")}]
                self._send_json(200, {"code": 200, "data": {"total": 101, "content": rows}})
                return
            if self.scenario == "list_eventually":
                cls = type(self)
                cls.list_hits = getattr(cls, "list_hits", 0) + 1
                if cls.list_hits == 1:
                    self._send_json(200, {"code": 200, "data": {"content": []}})
                    return
                self._send_json(200, {"code": 200, "data": {"content": [{"name": "room_20261103_010203.mp4", "size": len(self.payload_bytes)}]}})
                return
            if self.scenario == "list_api_401":
                self._send_json(200, {"code": 401, "message": "token expired"})
                return
            if self.scenario == "list_api_429":
                self._send_json(200, {"code": 429, "message": "rate limited"})
                return
            if self.scenario == "list_missing_entry":
                self._send_json(200, {"code": 200, "data": {"content": []}})
                return
            self._send_json(
                200,
                {
                    "code": 200,
                    "data": {
                        "content": [
                            {"name": "room_20261103_010203.mp4", "size": len(self.payload_bytes)}
                        ]
                    },
                },
            )
            return
        if self.path == "/api/fs/get":
            if self.scenario == "get_api_404":
                self._send_json(200, {"code": 404, "message": "object not found"})
                return
            if self.scenario == "get_size_mismatch":
                self._send_json(
                    200,
                    {
                        "code": 200,
                        "data": {
                            "name": "room_20261103_010203.mp4",
                            "path": "/teldrive/Showroom录播/room/room_20261103_010203.mp4",
                            "size": len(self.payload_bytes) + 10,
                            "sign": "sig-ok",
                        },
                    },
                )
                return
            if self.scenario == "get_path_mismatch":
                self._send_json(
                    200,
                    {
                        "code": 200,
                        "data": {
                            "name": "room_20261103_010203.mp4",
                            "path": "/teldrive/Showroom录播/other/room_20261103_010203.mp4",
                            "size": len(self.payload_bytes),
                            "sign": "sig-ok",
                        },
                    },
                )
                return
            self._send_json(
                200,
                {
                    "code": 200,
                    "data": {
                        "name": "room_20261103_010203.mp4",
                        "path": "/teldrive/Showroom录播/room/room_20261103_010203.mp4",
                        "size": len(self.payload_bytes),
                        "sign": "sig-ok",
                    },
                },
            )
            return
        self._send_json(404, {"code": 404, "message": "unknown"})

    def do_GET(self):
        if not self.path.startswith("/d/"):
            self._send_json(404, {"code": 404})
            return
        if self.scenario == "range_expired_sign":
            self._send_json(403, {"code": 403, "message": "sign expired"})
            return
        if self.scenario == "range_ignored_200_oversized":
            body = b"Z" * 4096
            self.send_response(200)
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        if self.scenario == "range_bad_content_range":
            sample = self.payload_bytes[:1024]
            self.send_response(206)
            self.send_header("Content-Range", "bytes 0-500/9999")
            self.send_header("Content-Length", str(len(sample)))
            self.end_headers()
            self.wfile.write(sample)
            return
        if self.scenario == "range_bytes_mismatch":
            sample = b"MISMATCH" * 128
            self.send_response(206)
            self.send_header("Content-Range", f"bytes 0-1023/{len(self.payload_bytes)}")
            self.send_header("Content-Length", str(len(sample)))
            self.end_headers()
            self.wfile.write(sample)
            return
        sample = self.payload_bytes[:1024]
        self.send_response(206)
        self.send_header("Content-Range", f"bytes 0-1023/{len(self.payload_bytes)}")
        self.send_header("Content-Length", str(len(sample)))
        self.end_headers()
        self.wfile.write(sample)

    def _send_json(self, status, obj):
        raw = json.dumps(obj).encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)


class OpenListVerificationTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = pathlib.Path(self.tmp.name)
        self.ns = load_functions()
        self.ns["urllib"] = urllib
        self.ns["socket"] = socket
        self.ns["OPENLIST_DEFAULT_MOUNT_PATH"] = "/teldrive"
        self.ns["OPENLIST_TOKEN_BASENAME"] = "openlist.token"
        self.ns["OPENLIST_INITIAL_SETTLE_SECONDS"] = 0
        self.ns["BASE_DIR"] = str(self.root)
        self.ns["DELIVERY_SUCCESS_PATH"] = str(self.root / "receipts.json")
        self.token_file = self.root / "openlist.token"
        self.token_file.write_text("mock-jwt-token", encoding="utf-8")
        self.media = self.root / "room_20261103_010203.mp4"
        self.media.write_bytes(_MockOpenListHandler.payload_bytes)
        self.server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), _MockOpenListHandler)
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()
        self.addCleanup(self.server.server_close)
        self.addCleanup(self.server.shutdown)
        port = self.server.server_address[1]
        self.cfg = {
            "openlist_api_base": f"http://127.0.0.1:{port}",
            "openlist_token_file": str(self.token_file),
            "openlist_mount_path": "/teldrive",
        }

    def test_verify_range_success_and_sample_match(self):
        _MockOpenListHandler.scenario = "ok"
        proof = self.ns["_openlist_verify_range"](
            self.cfg, "Showroom录播", "room", self.media.name, self.media.stat().st_size, local_file=str(self.media)
        )
        self.assertEqual(proof["verification_mode"], "openlist_range_sample")
        self.assertEqual(proof["size"], self.media.stat().st_size)
        self.assertEqual(proof["remote_path"], "/teldrive/Showroom录播/room/room_20261103_010203.mp4")

    def test_error_scenarios_reject_verification(self):
        scenarios = [
            ("list_api_401", "auth"),
            ("list_api_429", "http_retryable"),
            ("list_missing_entry", "not_found"),
            ("get_api_404", "not_found"),
            ("get_size_mismatch", "response"),
            ("get_path_mismatch", "response"),
            ("range_expired_sign", "auth"),
            ("range_ignored_200_oversized", "response"),
            ("range_bad_content_range", "response"),
            ("range_bytes_mismatch", "response"),
        ]
        for scenario, expected_kind in scenarios:
            with self.subTest(scenario=scenario):
                _MockOpenListHandler.scenario = scenario
                with self.assertRaises(self.ns["NetdiskError"]) as ctx:
                    self.ns["_openlist_verify_range"](
                        self.cfg,
                        "Showroom录播",
                        "room",
                        self.media.name,
                        self.media.stat().st_size,
                        local_file=str(self.media),
                    )
                self.assertEqual(ctx.exception.kind, expected_kind)

    def test_teldrive_lookup_includes_next_page_and_rejects_repeated_page(self):
        rows = [{"name": str(index)} for index in range(500)]
        def request(cfg, token, method, url):
            page = urllib.parse.parse_qs(urllib.parse.urlsplit(url).query)["page"]
            return 200, {"items": rows if page == ["1"] else [{"name": "target"}]}
        self.ns["_netdisk_req"] = request
        self.assertEqual(self.ns["_netdisk_list"]({}, "", "/room")[-1]["name"], "target")
        self.ns["_netdisk_req"] = lambda *args: (200, rows)
        with self.assertRaises(self.ns["NetdiskError"]):
            self.ns["_netdisk_list"]({}, "", "/room")

    def test_second_page_verified_and_bad_responses_retained(self):
        for scenario in ("paged_ok", "paged_wrong_size", "paged_repeat"):
            with self.subTest(scenario=scenario):
                _MockOpenListHandler.scenario = scenario
                _MockOpenListHandler.pages = []
                args = (self.cfg, "Showroom录播", "room", self.media.name, self.media.stat().st_size, str(self.media))
                if scenario == "paged_ok":
                    proof = self.ns["_openlist_verify_range"](*args)
                    self.assertEqual(proof["sample_verified_bytes"], 1024)
                else:
                    with self.assertRaises(self.ns["NetdiskError"]) as error:
                        self.ns["_openlist_verify_range"](*args)
                    self.assertEqual(error.exception.kind, "response")
                self.assertEqual(_MockOpenListHandler.pages, [(1, True), (2, False)])

    def test_verify_waits_for_late_ingest_then_succeeds(self):
        _MockOpenListHandler.scenario = "list_eventually"
        _MockOpenListHandler.list_hits = 0
        self.ns["OPENLIST_INITIAL_SETTLE_SECONDS"] = 5
        self.ns["OPENLIST_SETTLE_POLL_SECONDS"] = 0.01
        proof = self.ns["_openlist_verify_range"](
            self.cfg, "Showroom录播", "room", self.media.name, self.media.stat().st_size, local_file=str(self.media)
        )
        self.assertEqual(proof["remote_path"], "/teldrive/Showroom录播/room/room_20261103_010203.mp4")

    def test_legacy_receipt_without_remote_path_cannot_authorize_delete(self):
        self.ns["_record_verified_delivery"](
            str(self.media),
            "teldrive_openlist",
            file_id="legacy-id",
            size=self.media.stat().st_size,
        )
        confirmed = self.ns["_confirmed_delivery_channels"](str(self.media))
        self.assertNotIn("teldrive_openlist", confirmed)


if __name__ == "__main__":
    unittest.main()
