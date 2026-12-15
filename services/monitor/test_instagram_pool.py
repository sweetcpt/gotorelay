import json
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path

from unittest import mock

from instagram_pool import (
    InstagramPool,
    PoolBlocked,
    check_cookie_login,
    classify_instagram_session,
    classify_outcome,
    monitor_owner,
    replace_account_cookie,
    rollback_account_cookie,
)


class PoolTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        cookie_dir = self.root / "cookies"
        cookie_dir.mkdir()
        for name, identity in (("a.cookies", "101"), ("a-old.cookies", "101"), ("b.cookies", "202")):
            (cookie_dir / name).write_text(
                f"# Netscape HTTP Cookie File\n.instagram.com\tTRUE\t/\tTRUE\t0\tds_user_id\t{identity}\n"
                ".instagram.com\tTRUE\t/\tTRUE\t0\tsessionid\tfixture\n",
                encoding="utf-8",
            )
        self.manifest = self.root / "pool.json"
        self.cfg = {
            "cookie_dir": str(cookie_dir), "state_file": str(self.root / "state"),
            "accounts": [{"id": "a", "cookie": "a.cookies", "snapshots": ["a-old.cookies"]},
                         {"id": "b", "cookie": "b.cookies"}],
            "bindings": {"profile-a": "a", "profile-b": "b"},
        }
        self.write_config()

    def write_config(self):
        self.manifest.write_text(json.dumps(self.cfg), encoding="utf-8")

    def pool(self):
        return InstagramPool(self.manifest, spacing=(0, 0), lock_wait=0.15)

    def test_same_login_cannot_be_counted_twice(self):
        self.cfg["accounts"][1]["cookie"] = "a-old.cookies"
        self.write_config()
        with self.assertRaises(ValueError):
            self.pool()

    def test_auth_is_per_account_and_risk_is_global(self):
        self.pool().run("profile-a", "x", lambda _: (None, "auth_expired"))
        with self.assertRaises(PoolBlocked):
            self.pool().run("profile-a", "retry", lambda _: self.fail("retry switched accounts"))
        self.assertEqual(self.pool().run("profile-b", "different", lambda p: (p.name, "ok")), "b.cookies")
        self.pool().run("profile-b", "risk", lambda _: (None, "rate_limited"))
        with self.assertRaises(PoolBlocked):
            self.pool().run("profile-b", "retry", lambda _: self.fail("risk pause was bypassed"))
        with self.assertRaises(PoolBlocked):
            self.pool().run("profile-a", "retry", lambda _: self.fail("risk pause was bypassed"))

    def test_local_expiry_is_account_specific_and_snapshot_change_requires_resume(self):
        cookie = self.root / "cookies" / "a.cookies"
        cookie.write_text(cookie.read_text().replace("\t0\tsessionid", "\t1\tsessionid"), encoding="utf-8")
        with self.assertRaisesRegex(PoolBlocked, "auth_expired"):
            self.pool().run("profile-a", "offline", lambda _: self.fail("expired Cookie was used"))
        self.assertEqual(self.pool().run("profile-b", "still-current", lambda p: (p.name, "ok")), "b.cookies")
        self.cfg["accounts"][0].update(cookie="a-old.cookies", snapshots=["a.cookies"])
        self.write_config()
        with self.assertRaisesRegex(PoolBlocked, "auth_expired"):
            self.pool().run("profile-a", "no-resume", lambda _: self.fail("snapshot bypassed recovery"))
        self.cfg["accounts"][0]["resume_generation"] = 1
        self.write_config()
        self.assertEqual(self.pool().run("profile-a", "resumed", lambda p: (p.name, "ok")), "a-old.cookies")

    def test_provider_classification_and_no_cookie_updates(self):
        for text, rc, expected in [
            ("HTTP 429", 1, "rate_limited"), ("checkpoint_required", 1, "challenge"),
            ("HTTP 403 login_required", 1, "access_denied"), ("login_required", 1, "auth_expired"),
            ("connection lost", 1, "failed"), ("GraphQL schema error", 1, "source_changed"),
        ]:
            self.assertEqual(classify_outcome(text, rc), expected)
        original = (self.root / "cookies" / "a.cookies").read_bytes()
        with mock.patch("instagram_pool.subprocess.run", return_value=subprocess.CompletedProcess([], 0, "metadata", "")) as run:
            self.assertEqual(self.pool().gallery("profile-a", "discover", ["gallery-dl", "--simulate"], 60), ("ok", "metadata"))
        self.assertIn("extractor.cookies-update=false", run.call_args.args[0])
        self.assertEqual((self.root / "cookies" / "a.cookies").read_bytes(), original)

    def test_instagram_login_classifier_matches_audited_upstream_cases(self):
        for status, data, expected in [
            (200, {"data": {"user": {"username": "hidden"}}}, "valid"),
            (200, {"data": {"user": None}}, "invalid"),
            (403, {"message": "challenge_required"}, "challenge_required"),
            (401, {"message": "blocked"}, "unknown"),
            (429, {}, "rate_limited"),
            (200, {}, "unknown"),
        ]:
            with self.subTest(status=status, expected=expected):
                self.assertEqual(classify_instagram_session(status, data), expected)

    def test_instagram_login_check_uses_the_pool_lock_and_does_not_change_pool_state(self):
        state_path = self.root / "state"
        state_path.write_text(json.dumps({
            "version": 1, "generation": 0, "accounts": {}, "discoveries": {},
        }), encoding="utf-8")
        before = state_path.read_bytes()
        calls = []

        class Response:
            status = 200
            def read(self, size):
                self.assert_size = size
                return b'{"data":{"user":{"username":"hidden"}}}'

        def open_request(request, timeout):
            calls.append((request, timeout))
            return Response()

        result = check_cookie_login(self.manifest, "a", "a.cookies", opener=open_request, lock_wait=0.15)
        self.assertEqual(result["status"], "valid")
        self.assertEqual(len(calls), 1)
        self.assertEqual(calls[0][0].full_url, "https://www.instagram.com/graphql/query/?query_hash=d6f4427fbe92d846298cf93df0b937d3&variables=%7B%7D")
        self.assertIn("sessionid=fixture", calls[0][0].get_header("Cookie"))
        self.assertEqual(state_path.read_bytes(), before)

    def test_instagram_login_check_respects_pool_pause_without_network_access(self):
        state_path = self.root / "state"
        state = {"version": 1, "generation": 0, "pause": "rate_limited", "accounts": {}, "discoveries": {}}
        state_path.write_text(json.dumps(state), encoding="utf-8")
        before = state_path.read_bytes()

        def unexpected_request(*_args, **_kwargs):
            self.fail("paused Instagram pool sent a login probe")

        result = check_cookie_login(self.manifest, "a", "a.cookies", opener=unexpected_request, lock_wait=0.15)
        self.assertEqual(result["status"], "pool_paused")
        self.assertEqual(state_path.read_bytes(), before)

    def test_sqlite_owner_cookie_probe_does_not_read_legacy_state_file(self):
        state_path = self.root / "state"
        state_path.write_text("{legacy-json-must-not-be-read", encoding="utf-8")
        calls = []

        def open_request(request, timeout):
            calls.append((request, timeout))
            class Response:
                status = 200
                def read(self, size):
                    return b'{"data":{"user":{"username":"fixture"}}}'
            return Response()

        result = check_cookie_login(self.manifest, "a", "a.cookies", opener=open_request, lock_wait=0.15, state_gate=False)
        self.assertEqual(result["status"], "valid")
        self.assertEqual(len(calls), 1)
        self.assertEqual(state_path.read_text(encoding="utf-8"), "{legacy-json-must-not-be-read")

    def test_instagram_login_check_honors_account_blocks_and_all_global_gates(self):
        state_path = self.root / "state"
        blocked_cases = [
            ("account_blocked", {"version": 1, "generation": 0, "accounts": {"a": {"generation": 0, "blocked": True}}}, 0, "pool_paused"),
            ("account_generation_resumed", {"version": 1, "generation": 0, "accounts": {"a": {"generation": 0, "blocked": True}}}, 1, "valid"),
            ("global_pause", {"version": 1, "generation": 0, "pause": "challenge", "accounts": {}, "discoveries": {}}, 0, "pool_paused"),
            ("in_flight", {"version": 1, "generation": 0, "in_flight": {"account": "a"}, "accounts": {}, "discoveries": {}}, 0, "pool_busy"),
            ("cooldown", {"version": 1, "generation": 0, "next_request": time.time() + 60, "accounts": {}, "discoveries": {}}, 0, "pool_busy"),
            ("corrupt_state", None, 0, "pool_paused"),
        ]

        for name, state, account_generation, expected in blocked_cases:
            with self.subTest(name=name):
                self.cfg["resume_generation"] = 0
                self.cfg["accounts"][0]["resume_generation"] = account_generation
                self.write_config()
                if state is None:
                    state_path.write_text("{broken", encoding="utf-8")
                else:
                    state_path.write_text(json.dumps(state), encoding="utf-8")
                calls = []

                def open_request(request, timeout):
                    calls.append((request, timeout))
                    class Response:
                        status = 200
                        def read(self, size):
                            return b'{"data":{"user":{"username":"fixture"}}}'
                    return Response()

                result = check_cookie_login(self.manifest, "a", "a.cookies", opener=open_request, lock_wait=0.15)
                self.assertEqual(result["status"], expected)
                self.assertEqual(len(calls), 1 if expected == "valid" else 0)

    def test_shared_pool_cookie_replace_and_rollback_preserve_identity_pause_and_generation(self):
        state_path = self.root / "state"
        state = {
            "version": 1, "generation": 2, "pause": "challenge", "accounts": {}, "discoveries": {},
        }
        state_path.write_text(json.dumps(state), encoding="utf-8")
        state_before = state_path.read_bytes()
        manifest_before = self.manifest.read_bytes()
        current = self.root / "cookies" / "a.cookies"
        original = current.read_bytes()
        replacement = original.replace(b"\tfixture", b"\tnew-session")

        backup = replace_account_cookie(self.manifest, "a", "a.cookies", replacement, lock_wait=0.15)["backup_file_name"]
        self.assertTrue(backup.startswith("a.cookies.bak."))
        self.assertIn("_cookie_update", backup)
        self.assertEqual(current.read_bytes(), replacement)
        self.assertEqual(state_path.read_bytes(), state_before)
        self.assertEqual(self.manifest.read_bytes(), manifest_before)

        rollback_account_cookie(self.manifest, "a", "a.cookies", backup, lock_wait=0.15)
        self.assertEqual(current.read_bytes(), original)
        self.assertEqual(state_path.read_bytes(), state_before)
        self.assertEqual(self.manifest.read_bytes(), manifest_before)

    def test_shared_pool_replacement_rejects_a_different_login_without_overwrite(self):
        current = self.root / "cookies" / "a.cookies"
        before = current.read_bytes()
        replacement = before.replace(b"\tds_user_id\t101", b"\tds_user_id\t999").replace(b"\tsessionid\tfixture", b"\tsessionid\tnew-session")
        with self.assertRaisesRegex(ValueError, "identity"):
            replace_account_cookie(self.manifest, "a", "a.cookies", replacement, lock_wait=0.15)
        self.assertEqual(current.read_bytes(), before)

    def test_cookie_admin_cli_replaces_from_stdin_and_returns_only_backup_metadata(self):
        current = self.root / "cookies" / "a.cookies"
        original = current.read_bytes()
        replacement = original.replace(b"\tfixture", b"\tnew-session")
        script = Path(__file__).with_name("instagram_pool.py")
        result = subprocess.run(
            [sys.executable, str(script), "--cookie-admin", "replace", str(self.manifest), "a", "a.cookies"],
            input=replacement, stdout=subprocess.PIPE, stderr=subprocess.PIPE, check=False,
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        response = json.loads(result.stdout)
        backup = response["backup_file_name"]
        self.assertTrue(backup.startswith("a.cookies.bak."))
        self.assertNotIn(b"new-session", result.stdout + result.stderr)
        rollback = subprocess.run(
            [sys.executable, str(script), "--cookie-admin", "rollback", str(self.manifest), "a", "a.cookies", backup],
            stdout=subprocess.PIPE, stderr=subprocess.PIPE, check=False,
        )
        self.assertEqual(rollback.returncode, 0, rollback.stderr)
        self.assertEqual(current.read_bytes(), original)

    def test_monitor_reads_real_yaml_and_discovers_all_streams(self):
        import legacy_monitor_fixture as monitor

        (self.root / "config.yaml").write_text(
            "instagram:\n  enabled: true\n  pool_manifest: " + json.dumps(str(self.manifest))
            + "\n  sleep_request: [1, 1]\n", encoding="utf-8",
        )
        with mock.patch.object(monitor, "DIR", self.root):
            config = monitor.load_config()["instagram"]
        session = InstagramPool(config["pool_manifest"], spacing=(0, 0))
        feeds = json.dumps([
            [2, {"type": "post", "post_shortcode": "POST"}],
            [2, {"type": "reel", "post_shortcode": "REEL", "post_url": "https://www.instagram.com/reel/REEL/"}],
        ])
        stories = json.dumps([
            [2, {"type": "story", "media_id": "123", "post_url": "https://www.instagram.com/stories/creator/123/"}],
        ])
        for include, raw, kinds in [("posts,reels", feeds, {"post", "reel"}), ("stories", stories, {"story"})]:
            with self.subTest(include=include), mock.patch(
                "instagram_pool.subprocess.run", return_value=subprocess.CompletedProcess([], 0, raw, "")
            ) as run:
                items = monitor.instagram_gallery_discover(
                    "gallery-dl", "https://www.instagram.com/creator/", None, session, config, include, 6,
                    source_account="profile-b",
                )
                self.assertEqual({item["kind"] for item in items}, kinds)
                self.assertIn(str(self.root / "cookies" / "b.cookies"), run.call_args.args[0])
                self.assertIn("--simulate", run.call_args.args[0])

    def test_discovery_claim_and_monitor_ownership_survive_competing_instances(self):
        self.pool().run("profile-a", "discover:profile-a:stories", lambda _: (None, "ok"), 60)
        with self.assertRaisesRegex(PoolBlocked, "discovery_already_claimed"):
            self.pool().run("profile-a", "discover:profile-a:stories", lambda _: self.fail("duplicate discovery"), 60)
        self.pool().run("profile-a", "discover:profile-a:feed_reels", lambda _: (None, "ok"), 60)
        seen = self.root / "seen.json"
        with monitor_owner(seen):
            with self.assertRaisesRegex(PoolBlocked, "busy"):
                with monitor_owner(seen):
                    self.fail("accepted a second discovery owner")
        with monitor_owner(seen):
            pass

    def test_discovery_gallery_keeps_metadata_inside_shared_pool_lease(self):
        import instagram_pool

        raw = '[2,{"type":"story","media_id":"story-1"}]'
        command = ["gallery-dl", "--simulate", "--resolve-json"]
        with mock.patch("instagram_pool.subprocess.run", return_value=subprocess.CompletedProcess(command, 0, raw, "")) as run:
            outcome, output = self.pool().gallery(
                "profile-a", "discover:profile-a:stories", command, 60, discovery_interval=3600,
            )
        self.assertEqual((outcome, output), ("ok", raw))
        args = run.call_args.args[0]
        self.assertIn("extractor.cookies-update=false", args)
        self.assertIn("--cookies", args)
        self.assertEqual(args[0], "gallery-dl")
        with self.assertRaisesRegex(PoolBlocked, "discovery_already_claimed"):
            self.pool().run("profile-a", "discover:profile-a:stories", lambda _: self.fail("duplicate poll"), 3600)

    def test_busy_and_crash_are_distinct(self):
        script = (
            "import os,sys; from instagram_pool import InstagramPool; "
            "InstagramPool(sys.argv[1],spacing=(0,0)).run('profile-a','fake',"
            "lambda _: (print('leased',flush=True),sys.stdin.readline(),os._exit(23)))"
        )
        child = subprocess.Popen([sys.executable, "-c", script, str(self.manifest)],
                                 cwd=Path(__file__).parent, stdin=subprocess.PIPE,
                                 stdout=subprocess.PIPE, text=True)
        try:
            self.assertEqual(child.stdout.readline().strip(), "leased")
            with self.assertRaisesRegex(PoolBlocked, "busy"):
                self.pool().run("profile-b", "parallel", lambda _: self.fail("lock was bypassed"))
            child.communicate("\n", timeout=5)
            self.assertEqual(child.returncode, 23)
        finally:
            if child.poll() is None:
                child.kill()
            child.communicate()
        with self.assertRaisesRegex(PoolBlocked, "interrupted"):
            self.pool().run("profile-b", "restart", lambda _: self.fail("orphan was ignored"))
        self.cfg["resume_generation"] = 1
        self.write_config()
        self.assertEqual(self.pool().run("profile-b", "recovered", lambda p: (p.name, "ok")), "b.cookies")


if __name__ == "__main__":
    unittest.main()
