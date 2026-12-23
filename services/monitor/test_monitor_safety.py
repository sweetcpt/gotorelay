"""Offline regressions for legacy monitor safety gates; no external sends."""
import hashlib
import json
import tempfile
import unittest
from datetime import datetime, timezone
from pathlib import Path
from unittest import mock

import legacy_monitor_fixture as monitor


class MonitorSafetyTests(unittest.TestCase):
    def test_instagram_story_handoff_keeps_feed_reels_owned_by_monitor(self):
        cfg = {"people": [{"id": "fixture", "bindings": [
            {"id": "ig", "source_id": "ig-source", "platform": "instagram", "account_id": "ig-account", "handle": "creator"},
        ]}]}
        cfg["instagram"] = {"enabled": True, "native_owner_account_ids": ["ig-account"]}
        identities = monitor.legacy_instagram_identities(cfg)
        self.assertEqual(identities, [])
        with mock.patch.object(monitor, "InstagramSession", return_value=object()), \
             mock.patch.object(monitor, "InstagramBaselineStore", return_value=object()):
            jobs = monitor.build_schedule(cfg)
        self.assertEqual([job["key"] for job in jobs], ["ins_feed_ig"])
        self.assertEqual(jobs[0]["stream"], "feed_reels")
        self.assertEqual(
            [item["account_id"] for item in monitor.legacy_instagram_identities(cfg, "feed_reels")],
            ["ig-account"],
        )

    def test_instagram_feed_reels_owner_is_separate_and_stale_job_rechecks(self):
        cfg = {"instagram": {"enabled": True}, "people": [{"id": "fixture", "bindings": [
            {"id": "ig", "source_id": "ig-source", "platform": "instagram", "account_id": "ig-account", "handle": "creator"},
        ]}]}
        with mock.patch.object(monitor, "InstagramSession", return_value=object()), \
             mock.patch.object(monitor, "InstagramBaselineStore", return_value=object()):
            jobs = monitor.build_schedule(cfg)
        feed_job = next(task for task in jobs if task["key"] == "ins_feed_ig")
        claimed = {**cfg, "instagram": {"native_owner_feed_reels_account_ids": ["ig-account"]}}
        self.assertEqual(monitor.legacy_instagram_identities(claimed, "feed_reels"), [])
        self.assertEqual([item["account_id"] for item in monitor.legacy_instagram_identities(claimed, "stories")], ["ig-account"])
        with mock.patch.object(monitor, "load_config", return_value=claimed), \
             mock.patch.object(monitor, "monitor_ins_feed") as poll:
            self.assertTrue(feed_job["fn"]())
            poll.assert_not_called()

    def test_stale_instagram_story_job_rechecks_owner_before_discovery(self):
        cfg = {"instagram": {"enabled": True}, "people": [{"id": "fixture", "bindings": [
            {"id": "ig", "source_id": "ig-source", "platform": "instagram", "account_id": "ig-account", "handle": "creator"},
        ]}]}
        with mock.patch.object(monitor, "InstagramSession", return_value=object()), \
             mock.patch.object(monitor, "InstagramBaselineStore", return_value=object()):
            jobs = monitor.build_schedule(cfg)
        job = next(task for task in jobs if task["key"] == "ins_stories_ig")
        claimed = {**cfg, "instagram": {"native_owner_account_ids": ["ig-account"]}}
        with mock.patch.object(monitor, "load_config", return_value=claimed), \
             mock.patch.object(monitor, "monitor_ins_stories") as poll:
            self.assertTrue(job["fn"]())
            poll.assert_not_called()
        with mock.patch.object(monitor, "load_config", side_effect=OSError), \
             mock.patch.object(monitor, "monitor_ins_stories") as poll:
            self.assertFalse(job["fn"]())
            poll.assert_not_called()

    def test_x_account_handoff_only_removes_the_claimed_identity(self):
        cfg = {
            "x_enabled": True,
            "x": {"enabled": False, "native_owner_account_ids": ["PILOT"]},
            "instagram": {"enabled": False},
            "people": [{"id": "fixture", "bindings": [
                {"id": "pilot", "source_id": "fixture-pilot", "platform": "x", "account_id": "pilot", "handle": "alice"},
                {"id": "other", "platform": "x", "account_id": "other", "handle": "bob"},
                {"id": "video", "platform": "youtube", "account_id": "channel", "handle": "channel"},
            ]}],
        }
        self.assertEqual([job["key"] for job in monitor.build_schedule(cfg)], ["x_other", "youtube_video"])
        cfg["x"]["native_owner_account_ids"] = []
        self.assertEqual(
            [job["key"] for job in monitor.build_schedule(cfg)],
            ["x_pilot", "x_other", "youtube_video"],
        )
        cfg["x"]["native_owner_account_ids"] = ["other", "OTHER"]
        self.assertEqual([job["key"] for job in monitor.build_schedule(cfg)], ["youtube_video"])

    def test_stale_x_job_checks_current_owner_before_discovery(self):
        cfg = {
            "instagram": {"enabled": False},
            "people": [{"id": "fixture", "bindings": [
                {"id": "pilot", "source_id": "fixture-pilot", "platform": "x", "account_id": "pilot", "handle": "alice"},
            ]}],
        }
        job, = monitor.build_schedule(cfg)
        with mock.patch.object(monitor, "load_config", return_value=cfg),              mock.patch.object(monitor, "monitor_x", return_value=True) as poll:
            self.assertTrue(job["fn"]())
            poll.assert_called_once()
        claimed = {**cfg, "x": {"native_owner_account_ids": ["pilot"]}}
        with mock.patch.object(monitor, "load_config", return_value=claimed),              mock.patch.object(monitor, "monitor_x") as poll:
            self.assertTrue(job["fn"]())
            poll.assert_not_called()
        with mock.patch.object(monitor, "load_config", side_effect=OSError),              mock.patch.object(monitor, "monitor_x") as poll:
            self.assertFalse(job["fn"]())
            poll.assert_not_called()

    def test_youtube_handoff_is_opt_in_and_filters_only_the_claimed_account(self):
        cfg = {"people": [{"id": "fixture", "bindings": [
            {"id": "pilot", "source_id": "source-pilot", "platform": "youtube", "account_id": "UC-pilot", "handle": "@pilot"},
            {"id": "other", "platform": "youtube", "account_id": "UC-other", "handle": "@other"},
        ]}]}
        self.assertEqual([row["account_id"] for row in monitor.legacy_youtube_identities(cfg)], ["UC-pilot", "UC-other"])
        claimed = {**cfg, "youtube": {"native_owner_account_ids": ["UC-pilot"]}}
        self.assertEqual([row["account_id"] for row in monitor.legacy_youtube_identities(claimed)], ["UC-other"])
        for invalid in (["UC-pilot", "uc-pilot"], ["bad account id"], [1]):
            with self.subTest(invalid=invalid), self.assertRaises(ValueError):
                monitor.legacy_youtube_identities({**cfg, "youtube": {"native_owner_account_ids": invalid}})

    def test_stale_youtube_job_rechecks_owner_and_config_failure_before_probe(self):
        cfg = {"people": [{"id": "fixture", "bindings": [
            {"id": "pilot", "source_id": "source-pilot", "platform": "youtube", "account_id": "UC-pilot", "handle": "@pilot"},
        ]}]}
        job, = monitor.build_schedule(cfg)
        claimed = {**cfg, "youtube": {"native_owner_account_ids": ["UC-pilot"]}}
        with mock.patch.object(monitor, "load_config", return_value=claimed), \
             mock.patch.object(monitor, "monitor_youtube_live") as poll:
            self.assertTrue(job["fn"]())
            poll.assert_not_called()
        with mock.patch.object(monitor, "load_config", side_effect=OSError), \
             mock.patch.object(monitor, "monitor_youtube_live") as poll:
            self.assertFalse(job["fn"]())
            poll.assert_not_called()

    def test_youtube_claim_during_probe_prevents_legacy_notification(self):
        cfg = {"youtube": {}, "tgbot": {"url": "http://localhost/forward", "chat_id": 1}}
        claimed = {"youtube": {"native_owner_account_ids": ["acct"]}, "tgbot": cfg["tgbot"]}
        with mock.patch.object(monitor, "fetch_youtube_live_info", return_value={"id": "live12345678", "url": "https://youtube.com/watch?v=live12345678", "title": "Live"}), \
             mock.patch.object(monitor, "is_new", return_value=True), \
             mock.patch.object(monitor, "load_config", return_value=claimed), \
             mock.patch.object(monitor, "tgbot_send_text") as send_text, \
             mock.patch.object(monitor, "tgbot_send_url") as send_url:
            self.assertTrue(monitor.monitor_youtube_live("Person", "@creator", "acct", cfg))
            send_text.assert_not_called()
            send_url.assert_not_called()

    def test_x_poll_defaults_to_exactly_30_minutes(self):
        with mock.patch.object(monitor.time, "time", return_value=1000), \
             mock.patch.object(monitor.random, "uniform", return_value=0):
            self.assertEqual(monitor.next_x_poll({}), 2800)

    def test_x_poll_uses_configured_interval_without_default_jitter(self):
        with mock.patch.object(monitor.time, "time", return_value=1000), \
             mock.patch.object(monitor.random, "uniform", return_value=0):
            self.assertEqual(monitor.next_x_poll({"x": {"poll_interval_minutes": 30}}), 2800)

    def test_x_poll_failure_uses_production_cooldown(self):
        with mock.patch.object(monitor.time, "time", return_value=1000), \
             mock.patch.object(monitor.random, "uniform", return_value=0):
            self.assertEqual(monitor.next_x_poll({}, failed=True), 4600)
            self.assertEqual(
                monitor.next_x_poll({"x": {"cooldown_minutes": 90}}, failed=True),
                6400,
            )

    def test_youtube_poll_uses_production_interval_and_jitter(self):
        with mock.patch.object(monitor.time, "time", return_value=1000), \
             mock.patch.object(monitor.random, "uniform", return_value=0):
            self.assertEqual(monitor.next_youtube_poll(), 1600)
            self.assertEqual(
                monitor.next_youtube_poll({"youtube": {"poll_interval_minutes": 20, "poll_jitter_minutes": 0}}),
                2200,
            )

    def test_youtube_failure_uses_production_cooldown(self):
        with mock.patch.object(monitor.time, "time", return_value=1000), \
             mock.patch.object(monitor.random, "uniform", return_value=0):
            self.assertEqual(monitor.next_youtube_poll(failed=True), 4600)

    def test_youtube_no_live_is_success_but_probe_failure_is_cooldown(self):
        cfg = {"tgbot": {"url": "http://localhost/forward", "chat_id": 1}}
        with mock.patch.object(monitor, "fetch_youtube_live_info", return_value=None), \
             mock.patch.object(monitor, "tgbot_send_text") as send_text, \
             mock.patch.object(monitor, "tgbot_send_url") as send_url:
            self.assertTrue(monitor.monitor_youtube_live("Person", "channel", "acct", cfg))
            send_text.assert_not_called()
            send_url.assert_not_called()
        with mock.patch.object(monitor, "fetch_youtube_live_info", return_value=False), \
             mock.patch.object(monitor, "tgbot_send_text") as send_text, \
             mock.patch.object(monitor, "tgbot_send_url") as send_url:
            self.assertFalse(monitor.monitor_youtube_live("Person", "channel", "acct", cfg))
            send_text.assert_not_called()
            send_url.assert_not_called()

    def test_youtube_probe_failure_is_not_normal_no_live_and_redacts_stderr(self):
        cfg = {"youtube": {}, "tgbot": {"url": "http://localhost/forward", "chat_id": 1}}
        result = type("Result", (), {"returncode": 1, "stderr": "cookie-secret-sentinel", "stdout": ""})()
        with mock.patch.object(monitor.subprocess, "run", return_value=result), \
             self.assertLogs(monitor.log, level="INFO") as captured:
            self.assertIs(False, monitor.fetch_youtube_live_info({"username": "channel"}, cfg))
        self.assertNotIn("cookie-secret-sentinel", "\n".join(captured.output))

    def test_forward_pending_is_durable_acceptance_not_delivery(self):
        self.assertTrue(monitor.forward_accepted({"id": "stable", "status": "pending"}, "stable"))
        self.assertTrue(monitor.forward_accepted({"id": "stable", "status": "done"}, "stable"))
        self.assertFalse(monitor.forward_accepted({"id": "other", "status": "pending"}, "stable"))
        self.assertFalse(monitor.forward_accepted({"status": "pending"}, "stable"))
        self.assertFalse(monitor.forward_accepted({"id": "stable", "status": "failed"}, "stable"))
        self.assertFalse(monitor.forward_accepted({"id": "stable", "status": "uncertain"}, "stable"))

    def test_tgbot_pending_response_is_not_sent_again(self):
        class Reply:
            def __enter__(self): return self
            def __exit__(self, *_): return False
            def read(self):
                digest = hashlib.sha256(b"x\x00a\x00123").hexdigest()[:32]
                return json.dumps({"id": "legacy-social-get-" + digest, "status": "pending"}).encode()
        with mock.patch.object(monitor.urllib.request, "urlopen", return_value=Reply()):
            self.assertTrue(monitor.tgbot_send_url(
                "http://localhost/forward", "-100123", "https://x.com/a/status/123",
                source={"site":"x", "account":"a", "content_id":"123"}, caption="正文"))

    def test_tgbot_forward_returns_the_durable_task_id_when_requested(self):
        task_id = "legacy-social-get-0123456789abcdef"
        class Reply:
            def __enter__(self): return self
            def __exit__(self, *_): return False
            def read(self): return json.dumps({"id": task_id, "status": "pending"}).encode()
        with mock.patch.object(monitor.urllib.request, "urlopen", return_value=Reply()):
            self.assertEqual(monitor.tgbot_send_url(
                "http://localhost/forward", "-100123", "https://x.com/a/status/123",
                return_task_id=True), task_id)

    def test_notify_stage_posts_structured_event_to_authenticated_endpoint(self):
        cfg = {"tgbot": {"url": "http://localhost/forward", "token": "test"}}
        with mock.patch.object(monitor.urllib.request, "urlopen") as open_url:
            self.assertTrue(monitor.notify_stage(cfg, "示例成员13", "X", "开始抓取", status="started"))
        request = open_url.call_args.args[0]
        self.assertEqual(request.full_url, "http://localhost/notify")
        self.assertEqual(request.get_header("X-auth-token"), "test")
        payload = json.loads(request.data)
        self.assertEqual(payload["character"], "示例成员13")
        self.assertEqual(payload["platform"], "X")
        self.assertEqual(payload["stage"], "开始抓取")
        self.assertTrue(payload["occurred_at"].endswith("+00:00"))

    def test_x_scan_reports_start_and_zero_after_dedup(self):
        cfg = {"gallery_dl_path": "gallery-dl", "tgbot": {"url": "http://localhost/forward", "chat_id": 1}}
        with mock.patch.object(monitor, "gallery_dl_download", return_value=([], False)), \
             mock.patch.object(monitor, "notify_stage") as notify:
            monitor.monitor_x("Person", "person", "acct", cfg)
        self.assertEqual([call.args[3] for call in notify.call_args_list], ["开始抓取", "抓到 0 条新内容"])

    def test_x_scan_reports_failure_and_rethrows_scan_error(self):
        cfg = {"gallery_dl_path": "gallery-dl", "tgbot": {"url": "http://localhost/forward", "chat_id": 1}}
        with mock.patch.object(monitor, "gallery_dl_download", side_effect=RuntimeError("scan timeout")), \
             mock.patch.object(monitor, "notify_stage") as notify:
            with self.assertRaisesRegex(RuntimeError, "scan timeout"):
                monitor.monitor_x("Person", "person", "acct", cfg)
        self.assertEqual([call.args[3] for call in notify.call_args_list], ["开始抓取", "抓取失败"])

    def test_x_missing_durable_acceptance_is_failed_and_not_marked_seen(self):
        cfg = {"gallery_dl_path": "gallery-dl", "tgbot": {"url": "http://localhost/forward", "chat_id": 1}}
        with mock.patch.object(monitor, "gallery_dl_download", return_value=(["123456789012_1.jpg"], False)), \
             mock.patch.object(monitor, "is_new", return_value=True), \
             mock.patch.object(monitor, "fetch_oembed", return_value=("", "caption")), \
             mock.patch.object(monitor, "tgbot_send_url", return_value=None), \
             mock.patch.object(monitor, "mark_seen") as mark_seen, \
             mock.patch.object(monitor, "notify_stage"), \
             mock.patch.object(monitor.time, "sleep"):
            self.assertFalse(monitor.monitor_x("Person", "person", "acct", cfg))
        mark_seen.assert_not_called()

    def test_corrupt_seen_fails_closed_without_renaming_or_sending(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "seen.json"
            path.write_text('{"not":"an array"}', encoding="utf-8")
            with self.assertRaisesRegex(RuntimeError, "停止采集"):
                monitor.init_seen(str(path))
            self.assertEqual(json.loads(path.read_text(encoding="utf-8")), {"not": "an array"})

    def test_empty_cookie_directory_disables_instagram_schedule(self):
        with tempfile.TemporaryDirectory() as tmp:
            cfg = {"people": [{"id": "p1", "bindings": [{"id": "b1", "platform": "instagram", "account_id": "example"}]}],
                   "instagram": {"enabled": True, "cookies_dir": tmp, "session_id": "main",
                                 "session_state_file": str(Path(tmp) / "session.json"),
                                 "baseline_file": str(Path(tmp) / "baseline.json")}, "x_enabled": False}
            self.assertEqual(monitor.build_schedule(cfg), [])
            with self.assertRaisesRegex(ValueError, "多个 Cookie|必须显式配置|Cookie"):
                monitor.InstagramSession(cfg["instagram"])

    def test_instagram_multiple_cookies_require_explicit_fixed_cookie(self):
        with tempfile.TemporaryDirectory() as tmp:
            (Path(tmp) / "a.cookies").write_text("dummy", encoding="utf-8")
            (Path(tmp) / "b.cookies").write_text("dummy", encoding="utf-8")
            cfg = {"cookies_dir": tmp, "session_id": "main",
                   "session_state_file": str(Path(tmp) / "state.json")}
            with self.assertRaisesRegex(ValueError, "显式配置 cookie_file"):
                monitor.InstagramSession(cfg)
            cfg["cookie_file"] = "a.cookies"
            session = monitor.InstagramSession(cfg)
            self.assertEqual(Path(session.cookie_file).name, "a.cookies")

    def test_x_profile_url_normalized_without_double_prefix(self):
        cfg = {"people": [{"id": "p", "bindings": [
            {"id": "legacy", "platform": "x", "account_id": "stable", "handle": "https://x.com/sample_user"},
            {"id": "canonical", "platform": "x", "account_id": "stable", "handle": "sample_user", "source_id": "source1"},
        ]}]}
        rows = monitor.configured_identities(cfg, "x")
        self.assertEqual(len(rows), 1)
        self.assertEqual(rows[0]["username"], "sample_user")
        self.assertEqual(rows[0]["binding_id"], "canonical")

    def test_cross_person_handle_collision_fails_closed(self):
        cfg = {"people": [
            {"id": "p1", "bindings": [{"id": "b1", "platform": "instagram", "account_id": "key1", "handle": "same"}]},
            {"id": "p2", "bindings": [{"id": "b2", "platform": "instagram", "account_id": "key2", "handle": "https://www.instagram.com/same/"}]},
        ]}
        self.assertEqual(monitor.configured_identities(cfg, "instagram"), [])

    def test_invalid_public_locator_is_not_interpreted_as_a_handle(self):
        self.assertEqual(monitor.profile_handle("x", "https://x.com/sample/status/123"), "")
        self.assertEqual(monitor.profile_handle("x", "https://invalid.example/sample"), "")

    def test_social_caption_and_media_share_one_stable_get_task(self):
        payloads = []

        class Reply:
            def __enter__(self):
                return self

            def __exit__(self, *_):
                return False

            def read(self):
                return b'{"status":"queued"}'

        def fake_request(req, timeout):
            payload = json.loads(req.data)
            payloads.append(payload)
            return mock.Mock(__enter__=lambda _: mock.Mock(read=lambda: json.dumps(
                {"id": payload["id"], "status": "queued"}).encode()),
                __exit__=lambda *_: False)

        source = {"site": "x", "account": "account", "content_id": "1234567890123"}
        with mock.patch.object(monitor.urllib.request, "urlopen", side_effect=fake_request):
            for _ in range(2):
                self.assertTrue(monitor.tgbot_send_url("http://localhost/forward", "-100123", "https://x.com/a/status/1234567890123", source=source, caption="正文"))
        self.assertEqual(payloads[0], payloads[1])
        self.assertEqual(payloads[0]["text"], "正文")
        self.assertTrue(payloads[0]["id"].startswith("legacy-social-get-"))

    def test_gallery_failure_is_not_reported_as_no_new_posts(self):
        with tempfile.TemporaryDirectory() as tmp:
            result = mock.Mock(returncode=64, stderr="Unsupported URL", stdout="")
            with mock.patch.object(monitor.subprocess, "run", return_value=result):
                with self.assertRaisesRegex(RuntimeError, "不是正常无更新"):
                    monitor.gallery_dl_download("gallery-dl", "https://x.com/a", None, tmp)

    def test_gallery_http_500_and_rate_limit_are_classified(self):
        for message, expected in (("[instagram][error] HttpError: 500 Internal Server Error", "HTTP 500"),
                                  ("[instagram][error] 429 Too Many Requests", "429")):
            with self.subTest(expected=expected), tempfile.TemporaryDirectory() as tmp:
                result = mock.Mock(returncode=4, stderr=message, stdout="")
                with mock.patch.object(monitor.subprocess, "run", return_value=result):
                    with self.assertRaisesRegex(RuntimeError, expected):
                        monitor.gallery_dl_download("gallery-dl", "https://www.instagram.com/stories/test/", None, tmp)

    def test_instagram_risk_pause_persists_across_restart(self):
        with tempfile.TemporaryDirectory() as tmp:
            cookie_dir = Path(tmp) / "cookies"
            cookie_dir.mkdir()
            (cookie_dir / "a.cookies").write_text("dummy", encoding="utf-8")
            state = Path(tmp) / "state.json"
            cfg = {"cookies_dir": str(cookie_dir), "session_id": "main",
                   "session_state_file": str(state)}
            session = monitor.InstagramSession(cfg)
            session.pause("rate_limited")
            with self.assertRaisesRegex(RuntimeError, "已暂停"):
                monitor.InstagramSession(cfg).acquire()

    def test_instagram_challenge_persists(self):
        with tempfile.TemporaryDirectory() as tmp:
            cookie_dir = Path(tmp) / "cookies"
            cookie_dir.mkdir()
            (cookie_dir / "a.cookies").write_text("dummy", encoding="utf-8")
            state = Path(tmp) / "state.json"
            cfg = {"cookies_dir": str(cookie_dir), "session_id": "main",
                   "session_state_file": str(state)}
            session = monitor.InstagramSession(cfg)
            session.acquire()
            session.pause("challenge_or_checkpoint")
            session.release()
            with self.assertRaisesRegex(RuntimeError, "已暂停"):
                monitor.InstagramSession(cfg).acquire()

    def test_instagram_stop_classification_is_bounded_and_terminal(self):
        cases = {
            "HTTP 429 Too Many Requests": "rate_limited",
            "challenge_required (403)": "challenge_or_checkpoint",
            "checkpoint_required": "challenge_or_checkpoint",
            "login_required": "auth_required",
            "GraphQL query failed: unexpected schema": "graphql_changed",
        }
        for raw, expected in cases.items():
            with self.subTest(raw=raw):
                self.assertEqual(monitor.classify_instagram_stop(raw), expected)

    def test_social_caption_template(self):
        item = {"kind": "story", "description": "内容", "published_at": "2026-11-20T08:47:47+00:00"}
        self.assertEqual(monitor.instagram_caption("示例成员13", item),
                         "#示例成员13 #INS\n2026-11-20 17:47:47 JST\n\n"
                         "<blockquote expandable>内容</blockquote>\n\n#tgbot #ins快拍")
        self.assertEqual(monitor.social_caption("示例成员13", "", "内容", "X"),
                         "#示例成员13 #X\n\n<blockquote expandable>内容</blockquote>\n\n#tgbot #x动态")
        tweet_id = str((int(datetime(2026, 11, 20, 8, 47, 47, tzinfo=timezone.utc).timestamp() * 1000) - 1288834974657) << 22)
        self.assertEqual(monitor.social_caption("示例成员13", monitor.x_published_at(tweet_id), "内容", "X"),
                         "#示例成员13 #X\n2026-11-20 17:47:47 JST\n\n"
                         "<blockquote expandable>内容</blockquote>\n\n#tgbot #x动态")
        self.assertEqual(monitor.x_published_at("20"), "")

    def test_story_active_window_guard(self):
        now = datetime(2026, 12, 23, 1, 0, 0, tzinfo=timezone.utc)
        self.assertTrue(monitor._story_published_at_ok(""))
        self.assertTrue(monitor._story_published_at_ok("2026-12-23T00:00:00+00:00", now=now))
        self.assertFalse(monitor._story_published_at_ok("2026-12-01T00:00:00+00:00", now=now))

    def test_instagram_gallery_parser_keeps_full_carousel_and_dedupes_reel(self):
        raw = json.dumps([
            [2, {"type":"post", "post_shortcode":"ABC", "description":"caption", "date":1700000000}],
            [3, "https://cdn.example/1.jpg", {"post_shortcode":"ABC", "media_id":"m1", "extension":"jpg"}],
            [3, "https://cdn.example/2.jpg", {"post_shortcode":"ABC", "media_id":"m2", "extension":"jpg"}],
            [2, {"type":"reel", "post_shortcode":"REEL1", "post_url":"https://www.instagram.com/reel/REEL1/"}],
            [3, "https://cdn.example/r.mp4", {"type":"reel", "post_shortcode":"REEL1", "media_id":"rm", "extension":"mp4"}],
            [2, {"type":"post", "post_shortcode":"REEL1", "post_url":"https://www.instagram.com/p/REEL1/"}],
        ])
        items = monitor.parse_instagram_gallery_output(raw, "creator")
        self.assertEqual(len(items), 2)
        post = next(item for item in items if item["content_id"] == "ABC")
        reel = next(item for item in items if item["content_id"] == "REEL1")
        self.assertEqual(post["media_count"], 2)
        self.assertEqual(reel["kind"], "reel")
        self.assertEqual(reel["url"], "https://www.instagram.com/reel/REEL1/")

    def test_instagram_discovery_uses_post_range_not_media_range_and_no_retry(self):
        with tempfile.TemporaryDirectory() as tmp:
            cookie_dir = Path(tmp) / "cookies"
            cookie_dir.mkdir()
            (cookie_dir / "a.cookies").write_text("dummy", encoding="utf-8")
            session = monitor.InstagramSession({
                "cookies_dir": str(cookie_dir), "session_id": "main",
                "session_state_file": str(Path(tmp) / "state.json")})
            result = mock.Mock(returncode=0, stderr="", stdout="")
            with mock.patch.object(monitor.subprocess, "run", return_value=result) as run:
                items = monitor.instagram_gallery_discover(
                    "gallery-dl", "https://www.instagram.com/creator/", session.cookie_file,
                    session, {"sleep_request":[1,1], "command_timeout_seconds":60}, "posts,reels", 6)
            self.assertEqual(items, [])
            args = run.call_args.args[0]
            self.assertIn("--post-range", args)
            self.assertNotIn("--range", args)
            self.assertIn("1-6", args)
            self.assertIn("extractor.instagram.max-posts=6", args)
            self.assertIn("extractor.instagram.user-cache=disk", args)
            self.assertIn("retries=0", args)

    def test_instagram_first_feed_scan_is_baseline_and_second_new_item_submits(self):
        with tempfile.TemporaryDirectory() as tmp:
            baseline = monitor.InstagramBaselineStore(str(Path(tmp) / "baseline.json"))
            session = mock.Mock(cookie_file=str(Path(tmp) / "a.cookies"))
            cfg = {"gallery_dl_path":"gallery-dl", "instagram":{},
                   "tgbot":{"url":"http://localhost/forward", "chat_id":"-1001"}}
            old = {"content_id":"OLD", "kind":"post", "url":"https://www.instagram.com/p/OLD/",
                   "description":"", "published_at":"", "media_count":1}
            new = {"content_id":"NEW", "kind":"reel", "url":"https://www.instagram.com/reel/NEW/",
                   "description":"new", "published_at":"2026-11-09T00:00:00+00:00", "media_count":1}
            with mock.patch.object(monitor, "instagram_gallery_discover", return_value=[old]), \
                 mock.patch.object(monitor, "tgbot_send_url") as send:
                monitor.monitor_ins_feed("creator", "creator", "account", session, baseline, cfg)
                send.assert_not_called()
            with mock.patch.object(monitor, "instagram_gallery_discover", return_value=[old, new]), \
                 mock.patch.object(monitor, "tgbot_send_url", return_value=True) as send, \
                 mock.patch.object(monitor, "mark_seen"):
                monitor.monitor_ins_feed("creator", "creator", "account", session, baseline, cfg)
                self.assertEqual(send.call_count, 1)
                self.assertEqual(send.call_args.args[2], "https://www.instagram.com/reel/NEW/")


if __name__ == "__main__":
    unittest.main()
