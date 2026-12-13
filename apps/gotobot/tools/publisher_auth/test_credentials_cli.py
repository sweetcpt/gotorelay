import json
import io
import logging
import os
import stat
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch
from types import SimpleNamespace

import credentials_cli as bridge


class BridgeTests(unittest.TestCase):
    def test_main_suppresses_library_logs_and_exception_details(self):
        previous_disable = logging.root.manager.disable
        logger = logging.getLogger("y2a-sensitive-test")
        captured = io.StringIO()
        handler = logging.StreamHandler(captured)
        logger.addHandler(handler)
        marker = "Y2A-FAKE-COOKIE-SECRET"
        try:
            with tempfile.TemporaryDirectory() as root:
                request_file = Path(root, "request.json")
                request_file.write_text("{}", encoding="utf-8")
                output = io.StringIO()
                def fake_check(*args):
                    logger.error("Cookie value: %s", marker)
                    raise RuntimeError(marker)

                with patch("sys.argv", ["credentials_cli.py", "check", "--platform", "acfun", "--account", "test", "--cookie-root", root]), \
                        patch("sys.stdout", output), patch.object(bridge, "check_remote", side_effect=fake_check):
                    result = bridge.main()
                self.assertEqual(result, 2)
                self.assertNotIn(marker, output.getvalue())
                self.assertEqual(logging.root.manager.disable, logging.CRITICAL)
                self.assertEqual(captured.getvalue(), "")
        finally:
            logger.removeHandler(handler)
            logging.disable(previous_disable)

    @unittest.skipUnless(os.name == "posix", "POSIX file modes are unavailable on Windows")
    def test_cookie_storage_uses_private_permissions(self):
        with tempfile.TemporaryDirectory() as root:
            cookie = bridge.cookie_path(root, "bilibili", "main")
            bridge.atomic_cookie_write(cookie, [{"name": "SESSDATA", "value": "fake"}])
            self.assertEqual(stat.S_IMODE(cookie.parent.stat().st_mode), 0o700)
            self.assertEqual(stat.S_IMODE(cookie.stat().st_mode), 0o600)

    def test_bilibili_cookie_import_and_status_without_network(self):
        with tempfile.TemporaryDirectory() as root:
            payload = [
                {"name": "SESSDATA", "value": "unit-test-only"},
                {"name": "bili_jct", "value": "unit-test-only"},
                {"name": "DedeUserID", "value": "12345"},
            ]
            args = SimpleNamespace(platform="bilibili", account="main", cookie_root=root)
            with patch("sys.stdin", io.StringIO(json.dumps(payload))):
                result = bridge.import_cookie(args)
            self.assertTrue(result["saved"])
            self.assertEqual(bridge.status_local(
                bridge.cookie_path(root, "bilibili", "main"), "bilibili"
            ), {"present": True, "format_ok": True})

    def test_acfun_bridge_import_rejects_object_and_mixed_domains(self):
        with tempfile.TemporaryDirectory() as root:
            args = SimpleNamespace(platform="acfun", account="main", cookie_root=root)
            for payload in (
                {"sid": "unit-test-only"},
                [{"name": "sid", "value": "unit-test-only", "domain": ".acfun.cn"},
                 {"name": "other", "value": "unit-test-only", "domain": ".evil.example"}],
            ):
                with patch("sys.stdin", io.StringIO(json.dumps(payload))):
                    with self.assertRaises(ValueError):
                        bridge.import_cookie(args)
            self.assertFalse(bridge.cookie_path(root, "acfun", "main").exists())

    def test_acfun_json_import_preserves_netscape_security_and_domain_rules(self):
        from requests import Request
        from requests.cookies import get_cookie_header
        with tempfile.TemporaryDirectory() as root:
            path = Path(root, "acfun.json")
            path.write_text(json.dumps([{
                "name": "sid", "value": "unit-test-only", "domain": ".member.acfun.cn",
                "path": "/member", "secure": True, "expirationDate": 4102444800,
            }]), encoding="utf-8")
            session = bridge.acfun_session(path)
            self.addCleanup(session.close)
            cookie = next(iter(session.cookies))
            self.assertTrue(cookie.secure)
            self.assertEqual(cookie.expires, 4102444800)
            self.assertIsNotNone(get_cookie_header(session.cookies, Request("GET", "https://member.acfun.cn/member").prepare()))
            self.assertIsNone(get_cookie_header(session.cookies, Request("GET", "https://evil.example/").prepare()))

    def test_acfun_status_rejects_foreign_cookie_domains(self):
        with tempfile.TemporaryDirectory() as root:
            path = bridge.cookie_path(root, "acfun", "main")
            path.write_text(json.dumps([{
                "name": "sid", "value": "unit-test-only", "domain": ".member.acfun.cn", "path": "/", "secure": True,
            }]), encoding="utf-8")
            self.assertEqual(bridge.status_local(path, "acfun"), {"present": True, "format_ok": True})
            path.write_text(json.dumps([{
                "name": "sid", "value": "unit-test-only", "domain": ".evil.example", "path": "/",
            }]), encoding="utf-8")
            with self.assertRaisesRegex(ValueError, "domain"):
                bridge.status_local(path, "acfun")

    def test_qr_cookie_replacement_keeps_private_recovery_copies(self):
        from modules.acfun_auth import save_session_cookies_to_json
        from modules.bilibili_auth import save_credential_to_file
        import requests

        class CredentialStub:
            def get_cookies(self):
                return {"SESSDATA": "new-session", "bili_jct": "new-csrf", "DedeUserID": "12345"}

        with tempfile.TemporaryDirectory() as root:
            bili = Path(root, "bili.json")
            bili.write_text("old-bilibili-cookie", encoding="utf-8")
            self.assertTrue(save_credential_to_file(CredentialStub(), str(bili)))
            bili_backups = list(Path(root).glob("bili.json.bak.*_qr_login*"))
            self.assertEqual(len(bili_backups), 1)
            self.assertEqual(bili_backups[0].read_text(encoding="utf-8"), "old-bilibili-cookie")

            acfun = Path(root, "acfun.json")
            acfun.write_text("old-acfun-cookie", encoding="utf-8")
            session = requests.Session()
            session.cookies.set("sid", "new-acfun-session", domain=".member.acfun.cn", path="/", secure=True)
            self.assertEqual(save_session_cookies_to_json(session, str(acfun)), 1)
            acfun_backups = list(Path(root).glob("acfun.json.bak.*_qr_login*"))
            self.assertEqual(len(acfun_backups), 1)
            self.assertEqual(acfun_backups[0].read_text(encoding="utf-8"), "old-acfun-cookie")

    def test_acfun_qr_scan_code_10_remains_waiting(self):
        from modules.acfun_auth import AcfunQrLoginSession

        session = AcfunQrLoginSession()
        session.qr_login_token = "unit-test-token"
        session.qr_login_signature = "unit-test-signature"
        response = SimpleNamespace(
            raise_for_status=lambda: None,
            json=lambda: {"result": 10},
        )
        with patch.object(session.session, "get", return_value=response):
            result = session._check_scan()

        self.assertEqual(result["status"], "wait_scan")
        self.assertEqual(session.phase, "scan")

    def test_y2a_logs_stay_outside_source_tree(self):
        from modules.utils import get_app_subdir
        with tempfile.TemporaryDirectory() as root:
            with patch.dict(os.environ, {"TGBOT_Y2A_RUNTIME_ROOT": root}):
                self.assertEqual(Path(get_app_subdir("logs")).parent, Path(root))

    def test_cookie_storage_is_account_scoped_and_atomic(self):
        with tempfile.TemporaryDirectory() as root:
            first = bridge.cookie_path(root, "bilibili", "main")
            second = bridge.cookie_path(root, "acfun", "main")
            self.assertNotEqual(first, second)
            bridge.atomic_cookie_write(first, [{"name": "SESSDATA", "value": "fake"}])
            self.assertTrue(first.is_file())
            self.assertEqual(json.loads(first.read_text())[0]["value"], "fake")
            bridge.atomic_cookie_write(first, [{"name": "SESSDATA", "value": "replacement"}])
            backups = list(first.parent.glob("main.json.bak.*_qr_login*"))
            self.assertEqual(len(backups), 1)
            self.assertEqual(json.loads(backups[0].read_text())[0]["value"], "fake")
            with self.assertRaises(ValueError):
                bridge.cookie_path(root, "bilibili", "../escape")

    def test_credential_symlink_is_rejected(self):
        with tempfile.TemporaryDirectory() as root:
            path = bridge.cookie_path(root, "bilibili", "main")
            target = Path(root, "target")
            target.write_text("not a cookie")
            try:
                path.symlink_to(target)
            except (OSError, NotImplementedError):
                self.skipTest("symlinks unavailable")
            with self.assertRaises(ValueError):
                bridge.atomic_cookie_write(path, {})

    def test_credentials_cli_cannot_publish(self):
        with patch("sys.argv", ["credentials_cli.py", "publish"]), patch("sys.stderr", io.StringIO()):
            with self.assertRaises(SystemExit) as rejected:
                bridge.main()
        self.assertEqual(rejected.exception.code, 2)
        self.assertFalse(hasattr(bridge, "publish"))


if __name__ == "__main__":
    unittest.main()
