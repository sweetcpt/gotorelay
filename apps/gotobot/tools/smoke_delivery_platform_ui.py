#!/usr/bin/env python3
"""Real browser UI smoke with in-memory API responses; no production writes."""

from __future__ import annotations

import argparse
import json
import os
import subprocess
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
import tempfile
import threading
from urllib.parse import parse_qs, unquote, urlsplit

from playwright.sync_api import sync_playwright


ROOT = Path(__file__).resolve().parents[1]
WEB = ROOT / "internal" / "server" / "ops" / "web"
EDGE = Path(r"C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe")


def source(platform: str, account: str, display: str, runtime=None, **extra):
    row = {
        "platform": platform,
        "platform_label": platform,
        "account_id": account,
        "display_name": display,
        "handle": account,
        "source_id": f"source-{platform}-{account}",
        "registry_state": "applied",
        "enabled": True,
        "bound": True,
        "person_id": "person-star",
        "person_display_name": "星野",
        "runtime": runtime or {
            "source_key": f"{platform}:{account}",
            "scope": "go_collector_polling",
            "native_configured": True,
            "managed": True,
            "startup_paused": False,
            "polling_enabled": True,
            "enabled_applied": True,
            "reason": "enabled",
        },
    }
    row.update(extra)
    return row


def fixture():
    sources = [
        source("showroom", "room-1", "星野 Showroom 房间"),
        source("x", "x-main", "星野 X"),
        source(
            "x",
            "x-new",
            "X 新来源",
            {
                "source_key": "x:x-new",
                "scope": "go_collector_polling",
                "native_configured": False,
                "managed": False,
                "startup_paused": False,
                "polling_enabled": False,
                "enabled_applied": False,
                "reason": "requires_configuration",
            },
            person_id="person-star",
            person_display_name="星野",
        ),
        source(
            "instagram",
            "ig-legacy",
            "Instagram 旧监控来源",
            {
                "source_key": "instagram:ig-legacy",
                "scope": "go_collector_polling",
                "native_configured": False,
                "managed": False,
                "startup_paused": False,
                "polling_enabled": False,
                "enabled_applied": False,
                "reason": "legacy_source_requires_migration",
            },
        ),
        source(
            "streamlink",
            "stream-1",
            "Streamlink 目标",
            {
                "source_key": "streamlink:stream-1",
                "scope": "go_collector_polling",
                "native_configured": False,
                "managed": False,
                "startup_paused": False,
                "polling_enabled": False,
                "enabled_applied": False,
                "reason": "source_not_registered",
            },
        ),
        source("melink", "room-43", "ME LINK 房间"),
        source("joylink", "room-46", "JOY LINK 房间"),
    ]
    rules = [
        {
            "room_key": "room-1",
            "source_platform": "showroom",
            "person_id": "person-star",
            "source_display_name": "星野 Showroom 房间",
            "telegram_enabled": True,
            "telegram_target_ids": ["tg-test"],
            "bilibili_enabled": False,
            "acfun_enabled": True,
            "acfun_account_id": "acfun-test",
            "title_template": "",
            "description": "",
            "tags": [],
            "version": 1,
        },
        {
            "room_key": "x-main",
            "source_platform": "x",
            "person_id": "person-star",
            "source_display_name": "星野 X",
            "telegram_enabled": True,
            "telegram_target_ids": ["tg-test"],
            "bilibili_enabled": False,
            "acfun_enabled": False,
            "title_template": "",
            "description": "",
            "tags": [],
            "version": 1,
        },
        {
            "room_key": "ig-legacy",
            "source_platform": "instagram",
            "person_id": "person-star",
            "source_display_name": "Instagram 旧监控来源",
            "telegram_enabled": True,
            "telegram_target_ids": ["tg-test"],
            "bilibili_enabled": False,
            "acfun_enabled": False,
            "title_template": "",
            "description": "",
            "tags": [],
            "version": 1,
        },
        {
            "room_key": "stream-1",
            "source_platform": "streamlink",
            "person_id": "person-star",
            "source_display_name": "Streamlink 目标",
            "telegram_enabled": True,
            "telegram_target_ids": ["tg-test"],
            "bilibili_enabled": False,
            "acfun_enabled": False,
            "title_template": "",
            "description": "",
            "tags": [],
            "version": 1,
        },
    ]
    return {
        "sources": sources,
        "rules": rules,
        "biliup_options": {"backend": "legacy", "title_limit": 80, "desc_limit": 2000, "tag_max_count": 12,
            "lines": [{"value": "", "label": "自动选择线路"}, {"value": "alia", "label": "alia"}, {"value": "tx", "label": "tx"}],
            "submits": [{"value": "", "label": "默认接口（biliup CLI）"}, {"value": "app", "label": "app"}, {"value": "web", "label": "web"}],
            "legacy_lines": [{"value": "", "label": "自动选择线路"}, {"value": "tx", "label": "tx"}],
            "legacy_submits": [{"value": "", "label": "默认接口（Web 投稿）"}, {"value": "web", "label": "web"}]},
        "cookie_entries": [
            {
                "id": "youtube:main", "target_id": "youtube", "slot_id": "main",
                "name": "main", "label": "YouTube Cookie", "platform": "youtube",
                "present": True, "format_valid": True, "can_delete": True, "can_replace": True, "can_check": True,
                "login_supported": True, "login_status": "unverified", "login_message": "尚未验证",
                "usage_scopes": ["download.youtube"], "compatible_scopes": ["download.youtube"],
            },
            {
                "id": "x:main", "target_id": "x", "slot_id": "main", "name": "main",
                "label": "X Cookie", "platform": "x", "present": True, "can_check": True, "can_replace": True,
                "login_supported": True, "login_status": "unverified", "login_message": "尚未验证",
                "format_valid": True, "check_target": "https://x.com/",
            },
            {
                "id": "instagram:primary", "target_id": "instagram", "slot_id": "primary",
                "name": "primary", "platform": "instagram", "label": "Instagram · primary",
                "kind": "pool", "file_name": "primary.cookies", "present": True,
                "format_valid": True, "size_bytes": 128, "updated_at": "2026-11-26T10:00:00Z",
                "can_check": False, "can_delete": False, "can_replace": True,
                "login_supported": True, "login_status": "unverified", "login_message": "尚未验证",
                "pool_managed": True, "pool_status": "paused", "pool_generation": 0,
                "pool_bindings": ["instagram:profile-a"],
                "usage_scopes": [], "compatible_scopes": ["download.instagram"], "usage_states": {},
                "check_target": "https://www.instagram.com/",
            },
        ],
        "include_pool_cookie": True,
        "cookie_scopes": [
            {"id": "download.youtube", "label": "YouTube 下载"},
            {"id": "download.instagram", "label": "Instagram", "group": "下载"},
            {"id": "legacy.instagram", "label": "Instagram", "group": "监控"},
        ],
        "calls": {"bind": [], "create": [], "update": [], "delete": [], "openlist_targets": [], "reconcile": [], "cookie_checks": [], "cookie_uploads": [], "retry": [], "format_preview": []},
        "deny_collector_overview": False,
        "people": [
            {
                "id": "person-star",
                "display_name": "星野",
                "enabled": True,
                "bindings": [],
            }
        ],
        "targets": [
            {
                "id": "tg-test",
                "display_name": "验收频道",
                "platform": "telegram",
                "enabled": True,
                "verification": "verified",
                "chat_id": -100123,
            }
        ],
        "openlist_targets": [
            {
                "id": "ol-test",
                "display_name": "验收网盘",
                "base_url": "https://cloud.example.test",
                "mount_path": "/tgdrive",
                "account_id": "ol-test",
                "verify_mode": "auto",
                "max_concurrency": 2,
                "enabled": True,
                "updated_at": "2026-11-25T09:00:00+08:00",
            }
        ],
        "accounts": [
            {
                "id": "acfun-test",
                "display_name": "AcFun 投稿账号",
                "platform": "acfun",
                "purpose": "upload",
                "enabled": True,
                "status": "ready",
            },
            {
                "id": "bili-test",
                "display_name": "B站测试投稿账号",
                "platform": "bilibili",
                "purpose": "upload",
                "enabled": True,
                "status": "ready",
            },
        ],
        "integrations": [
            {"platform": "telegram", "enabled": True},
            {"platform": "bilibili", "enabled": True},
            {"platform": "acfun", "enabled": True},
            {"platform": "openlist", "enabled": True},
        ],
        "collector_overview": {
            "configured_sources": ["x:x-main", "melink:room-43", "joylink:room-46"],
            "paused_sources": [],
            "states": [
                {
                    "source_key": "x:x-main",
                    "last_success_at": "2026-11-04T01:00:00+08:00",
                    "last_error": "",
                    "consecutive_failures": 0,
                    "next_allowed_at": "",
                },
                {
                    "source_key": "melink:room-43",
                    "last_success_at": "2026-11-04T00:50:00+08:00",
                    "last_error": "upstream_unavailable",
                    "consecutive_failures": 1,
                    "next_allowed_at": "",
                },
            ],
            "archive": [
                {
                    "id": "archive-x-1",
                    "external_key": "x:x-main:post-1",
                    "source": {
                        "platform": "x",
                        "account": "x-main",
                        "content_id": "post-1",
                    },
                    "task_id": "task-x-1",
                    "status": "task_pending",
                    "updated_at": "2026-11-04T01:01:00+08:00",
                    "pipeline": {
                        "discovery_state": "discovered",
                        "download_state": "recorded",
                        "media_count": 1,
                        "downloaded_media_count": 1,
                        "delivery_state": "pending",
                        "successful_deliveries": 0,
                        "failed_deliveries": 0,
                        "uncertain_deliveries": 0,
                        "pending_deliveries": 1,
                        "reason_code": "",
                    },
                }
            ],
            "by_platform": {"x": 1, "melink": 1, "joylink": 1},
            "by_archive_state": {"task_pending": 1},
        },
        "showroom_overview": {
            "status": "ready",
            "updated_at": "2026-11-04T01:02:00+08:00",
            "rooms": [
                {
                    "room_key": "room-1",
                    "display_name": "星野 Showroom 房间",
                    "state": "idle",
                    "last_download_at": "2026-11-04T00:40:00+08:00",
                }
            ],
        },
        "streamlink": {
            "enabled": True,
            "targets": [
                {
                    "id": "stream-1",
                    "display_name": "Streamlink 目标",
                    "enabled": True,
                }
            ],
            "status": {
                "targets": {
                    "stream-1": {
                        "state": "error",
                        "last_checked_at": "2026-11-04T01:03:00+08:00",
                        "last_finished_at": "",
                        "last_error": "upstream_unavailable",
                    }
                }
            },
        },
        "recording_tasks": [
            {
                "id": "recording-room-1",
                "status": "uploading",
                "updated_at": "2026-11-04T01:04:00+08:00",
                "p3": {
                    "room_key": "room-1",
                    "room_name": "星野 Showroom 房间",
                    "state": "uploading",
                    "deliveries": [
                        {
                            "platform": "acfun",
                            "account_id": "acfun-test",
                            "status": "pending",
                        }
                    ],
                },
            }
        ],
        "tasks": [
            {
                "id": "task-x-1",
                "status": "pending",
                "created_at": "2026-11-04T01:01:00+08:00",
                "updated_at": "2026-11-04T01:01:00+08:00",
                "task": {
                    "source": {
                        "site": "x",
                        "account": "x-main",
                        "content_id": "post-1",
                    }
                },
            },
            {
                "id": "task-openlist-1",
                "status": "failed",
                "created_at": "2026-11-25T09:10:00+08:00",
                "updated_at": "2026-11-25T09:12:00+08:00",
                "managed_by_tgbot": True,
                "media_retained": True,
                "media_presence": "present",
                "cleanup_policy": "after_retention",
                "cleanup_reason": "交付回执不确定，按安全规则保留媒体。",
                "error": "OpenList upload outcome is uncertain",
                "deliveries": [
                    {
                        "target_id": "openlist:ol-test",
                        "display_name": "验收网盘",
                        "platform": "openlist",
                        "status": "uncertain",
                        "attempts": 1,
                        "remote_paths": ["/tgdrive/post-1/clip.mp4"],
                        "remote_state": "verified:size_only",
                        "receipt_strength": "size_only",
                        "receipt_verified_at": "2026-11-25T09:11:00+08:00",
                        "error": "驱动未提供可靠哈希",
                    }
                ],
            },
            {
                "id": "task-bili-fail",
                "status": "failed",
                "retryable": True,
                "created_at": "2026-11-26T09:10:00+08:00",
                "updated_at": "2026-11-26T09:12:00+08:00",
                "managed_by_tgbot": True,
                "media_retained": True,
                "media_presence": "present",
                "cleanup_policy": "after_retention",
                "cleanup_reason": "存在失败交付，媒体保留以便重试或人工核对。",
                "error": "bilibili投稿返回 603（系统检测到异常行为）",
                "task": {
                    "source": {
                        "site": "showroom",
                        "account": "room-1",
                        "content_id": "live-20261126",
                    }
                },
                "deliveries": [
                    {
                        "target_id": "bilibili:bili-test",
                        "display_name": "B站测试投稿账号",
                        "platform": "bilibili",
                        "status": "failed",
                        "attempts": 1,
                        "bilibili_publication_state": "unverified",
                        "diagnostic_code": "603",
                        "diagnostic_hint": "触发账号级风控 603：请先在浏览器创作中心确认账号状态并降低投稿频率，切勿盲目连续重试。",
                        "error": "bilibili投稿返回 603（系统检测到异常行为）",
                    }
                ],
            },
            {
                "id": "task-active-1",
                "status": "uploading",
                "created_at": "2026-11-26T09:15:00+08:00",
                "updated_at": "2026-11-26T09:16:00+08:00",
                "deliveries": [
                    {"target_id": "tg-test", "display_name": "验收频道", "platform": "telegram", "status": "done"},
                    {"target_id": "bilibili:bili-test", "display_name": "B站测试投稿账号", "platform": "bilibili", "status": "uploading"},
                ],
            },
        ],
    }


class HtmlHandler(BaseHTTPRequestHandler):
    html = b""

    def do_GET(self):
        if urlsplit(self.path).path.startswith("/api/"):
            self.send_error(404, "API requests must be mocked")
            return
        if self.path == "/favicon.ico":
            self.send_response(204)
            self.end_headers()
            return
        self.send_response(200)
        self.send_header("Content-Type", "text/html; charset=utf-8")
        self.send_header("Content-Length", str(len(self.html)))
        self.end_headers()
        self.wfile.write(self.html)

    def log_message(self, _format, *_args):
        pass


def make_html():
    css = (WEB / "dashboard.css").read_text(encoding="utf-8")
    js = (WEB / "dashboard.js").read_text(encoding="utf-8")
    return (
        "<!doctype html><html lang='zh-CN'><head><meta charset='utf-8'>"
        "<meta name='viewport' content='width=device-width,initial-scale=1'>"
        "<meta name='color-scheme' content='light'><title>GotoRelay</title>"
        f"<style>{css}</style></head><body><div id='app'></div>"
        f"<script>const opsCsrf='smoke-csrf';{js}</script></body></html>"
    ).encode("utf-8")


def fulfill(route, body, status=200):
    route.fulfill(
        status=status,
        content_type="application/json; charset=utf-8",
        body=json.dumps(body, ensure_ascii=False),
    )


def mock_api(route, state):
    request = route.request
    parsed = urlsplit(request.url)
    path = parsed.path.removeprefix("/api/")
    method = request.method
    query = parse_qs(parsed.query)
    try:
        payload = request.post_data_json if request.post_data and "application/json" in (request.header_value("content-type") or "") else {}
    except Exception:
        payload = {}

    if method == "GET":
        if path == "cookies/capabilities":
            return fulfill(route, {"instagram_shared_pool": state.get("instagram_shared_pool", False)})
        if path == "cookies":
            entries = [e for e in state["cookie_entries"] if state.get("include_pool_cookie", True) or not e.get("pool_managed")]
            return fulfill(route, entries)
        if path == "cookies/scopes":
            return fulfill(route, state["cookie_scopes"])
        if path == "y2a/accounts":
            return fulfill(route, [])
        if path == "accounts/targets":
            return fulfill(route, state["targets"])
        if path == "accounts/openlist-targets":
            return fulfill(route, state["openlist_targets"])
        if path.startswith("accounts/openlist-targets/"):
            target_id = unquote(path.removeprefix("accounts/openlist-targets/").removesuffix("/enabled"))
            row = next((x for x in state["openlist_targets"] if x["id"] == target_id), None)
            if row is None:
                return fulfill(route, {"error": "target not found"}, status=404)
            return fulfill(route, row)
        if path == "delivery/biliup-options":
            return fulfill(route, state["biliup_options"])
        if path == "delivery/rules":
            return fulfill(route, state["rules"])
        if path == "accounts":
            return fulfill(route, state["accounts"])
        if path == "people":
            return fulfill(route, state["people"])
        if path == "source-options":
            platform = query.get("platform", [""])[0]
            values = state["sources"]
            return fulfill(route, [x for x in values if not platform or x["platform"] == platform])
        if path == "overview":
            return fulfill(route, {"capabilities": {"telegram_verification": False}})
        if path == "integrations":
            return fulfill(route, state["integrations"])
        if path == "integrations/qq-link":
            return fulfill(route, {
                "configured": True,
                "enabled": True,
                "runtime": {"state": "connected"},
                "targets": [
                    {
                        "id": f"group-{group}",
                        "group_number": group,
                        "bound": True,
                        "enabled": True,
                        "source_rooms": {"joylink": ["46"], "melink": ["43"]},
                        "baseline_ids": {"joylink:46": "1234567890"},
                    }
                    for group in ("100000001", "100000002")
                ],
            })
        if path == "collectors/overview":
            if state["deny_collector_overview"]:
                return fulfill(route, {"error": "forbidden"}, status=403)
            return fulfill(route, state["collector_overview"])
        if path == "showroom/overview":
            return fulfill(route, state["showroom_overview"])
        if path == "sources/streamlink":
            return fulfill(route, state["streamlink"])
        if path == "tasks":
            if query.get("kind") == ["recording"]:
                return fulfill(route, state["recording_tasks"])
            return fulfill(route, state["tasks"])
        if path.startswith("tasks/"):
            task_id = unquote(path.removeprefix("tasks/"))
            task = next((x for x in state["tasks"] if x["id"] == task_id), None)
            return fulfill(route, task) if task else fulfill(route, {"error": "task not found"}, status=404)

    if path == "cookies/x/check" and method == "POST":
        assert payload == {"url": ""}
        return fulfill(route, {"status": "target_required", "message": "请填写一条 X 帖子链接"})
    if path == "cookies/youtube/check" and method == "POST":
        assert query == {"slot": ["main"]}
        if payload == {"url": ""}:
            calls = state.setdefault("cookie_checks_yt", [])
            calls.append("auto")
            sample = "history" if len(calls) == 1 else "saved"
            return fulfill(route, {"status": "reachable", "message": "已连通，视频格式可读取", "sample_source": sample})
        assert payload == {"url": "https://www.youtube.com/watch?v=abc123def45"}
        return fulfill(route, {"status": "reachable", "message": "已连通，视频格式可读取", "sample_source": "manual"})
    if path.startswith("cookies/") and path.endswith("/login-check") and method == "POST":
        target = unquote(path.removeprefix("cookies/").removesuffix("/login-check"))
        slot = query.get("slot", [""])[0]
        state["calls"]["cookie_checks"].append({"target": target, "slot": slot})
        entry = next((x for x in state["cookie_entries"] if x["target_id"] == target and x.get("slot_id", "") == slot), None)
        if entry is None:
            return fulfill(route, {"error": "cookie not found"}, status=404)
        entry.update(login_status="valid", login_message="平台已确认当前 Cookie 登录有效", login_checked_at="2026-11-26T10:05:00Z")
        return fulfill(route, {"status": "valid", "message": entry["login_message"], "checked_at": entry["login_checked_at"]})
    if path.startswith("cookies/") and method == "POST":
        target = unquote(path.removeprefix("cookies/"))
        slot = query.get("slot", [""])[0]
        scope = query.get("scope", [""])[0]
        state["calls"]["cookie_uploads"].append({"target": target, "slot": slot, "scope": scope})
        entry = next((x for x in state["cookie_entries"] if x["target_id"] == target and x.get("slot_id", "") == slot), None)
        if entry is None:
            return fulfill(route, {"error": "cookie not found"}, status=404)
        entry.update(login_status="unverified", login_message="尚未验证", login_checked_at="")
        if scope:
            entry["usage_scopes"] = [scope]
        return fulfill(route, entry)
    if path == "delivery/format-preview" and method == "POST":
        state["calls"]["format_preview"].append(payload)
        title = (payload.get("title") or "自动上传视频").strip()[:80]
        return fulfill(route, {
            "title": title,
            "title_runes": len(title),
            "description": (payload.get("description") or "").strip(),
            "description_runes": len((payload.get("description") or "").strip()),
            "tags": (payload.get("tags") or [])[:12],
            "tag_count": len((payload.get("tags") or [])[:12]),
            "partition": payload.get("partition") or 171,
            "copyright": payload.get("copyright") or 1,
            "warnings": [],
            "cli_args_preview": ["--user-cookie", "<user-cookie>", "upload", "--title", title, "--tid", str(payload.get("partition") or 171), "--submit", payload.get("submit") or "web", "--line", payload.get("line") or "tx"],
        })
    if path.endswith("/retry") and method == "POST":
        task_id = unquote(path.removeprefix("tasks/").removesuffix("/retry"))
        if task_id != "task-x-1":
            state["calls"]["retry"].append(task_id)
        task = next((x for x in state["tasks"] if x["id"] == task_id), None)
        if task is None:
            return fulfill(route, {"error": "task not found"}, status=404)
        task["status"] = "pending"
        task["retryable"] = False
        return fulfill(route, task, status=202)
    if path == "accounts/openlist-targets" and method == "POST":
        state["calls"]["openlist_targets"].append(payload)
        saved = dict(payload, updated_at="2026-11-25T10:00:00+08:00")
        state["openlist_targets"].append(saved)
        return fulfill(route, saved, status=201)
    if path.startswith("accounts/openlist-targets/") and method in ("PUT", "DELETE"):
        target_id = unquote(path.removeprefix("accounts/openlist-targets/").removesuffix("/enabled"))
        index = next((i for i, row in enumerate(state["openlist_targets"]) if row["id"] == target_id), None)
        if index is None:
            return fulfill(route, {"error": "target not found"}, status=404)
        state["calls"]["openlist_targets"].append({"method": method, "id": target_id, "payload": payload})
        if method == "DELETE":
            state["openlist_targets"].pop(index)
            return fulfill(route, {"deleted": True})
        state["openlist_targets"][index] = dict(state["openlist_targets"][index], **payload)
        return fulfill(route, state["openlist_targets"][index])
    if path.endswith("/reconcile") and method == "POST":
        task_id = unquote(path.removeprefix("tasks/").removesuffix("/reconcile"))
        state["calls"]["reconcile"].append({"task_id": task_id, "payload": payload})
        task = next((x for x in state["tasks"] if x["id"] == task_id), None)
        if task is None:
            return fulfill(route, {"error": "task not found"}, status=404)
        for delivery in task.get("deliveries", []):
            if not payload.get("target_id") or delivery.get("target_id") == payload["target_id"]:
                delivery.update({"status": "done", "remote_state": "verified:hash", "receipt_strength": "hash", "error": ""})
        return fulfill(route, task)
    if path == "people/bind-source" and method == "POST":
        state["calls"]["bind"].append(payload)
        return fulfill(route, {"bound": True, "binding_saved": False, "person": state["people"][0]})
    if path == "delivery/rules" and method == "POST":
        state["calls"]["create"].append(payload)
        saved = dict(payload)
        saved["version"] = 1
        state["rules"].append(saved)
        return fulfill(route, saved, status=201)
    if path.startswith("delivery/rules/") and method in ("PUT", "DELETE"):
        pieces = [unquote(x) for x in path.split("/")[2:]]
        platform, account = pieces[0], pieces[1]
        index = next((i for i, row in enumerate(state["rules"])
                      if row.get("source_platform", "showroom") == platform
                      and row.get("room_key") == account), None)
        if index is None:
            return fulfill(route, {"error": "rule not found"}, status=404)
        if method == "PUT":
            state["calls"]["update"].append(payload)
            state["rules"][index] = dict(payload, version=state["rules"][index].get("version", 1) + 1)
            return fulfill(route, state["rules"][index])
        state["calls"]["delete"].append({"platform": platform, "account": account})
        state["rules"].pop(index)
        return fulfill(route, {"deleted": True})

    return fulfill(route, {"error": "unmocked route"}, status=404)


def handler_for(state, base):
    def handle(route, request):
        parsed = urlsplit(request.url)
        if f"{parsed.scheme}://{parsed.netloc}" != base:
            return route.abort()
        if parsed.path.startswith("/api/"):
            return mock_api(route, state)
        return route.continue_()

    return handle


def check_qq_link_layout(page, base):
    page.goto(base + "/integrations", wait_until="domcontentloaded")
    form = page.locator("form").filter(has=page.get_by_role("button", name="保存 QQ LINK 设置"))
    cards = form.locator("article").filter(has_text="群已绑定")
    cards.last.wait_for(state="visible")
    assert cards.count() == 2
    form_box = form.bounding_box()
    first, second = [card.bounding_box() for card in cards.all()]
    assert first["width"] >= form_box["width"] - 2, f"QQ group card collapsed: {first['width']}px"
    assert second["width"] >= form_box["width"] - 2, f"QQ group card collapsed: {second['width']}px"
    assert second["y"] >= first["y"] + first["height"], "QQ group cards overlap"
    for card in cards.all():
        fields = card.locator("textarea")
        assert fields.count() == 2
        for field in fields.all():
            assert field.bounding_box()["width"] >= form_box["width"] - 32
    overflow = page.evaluate("document.documentElement.scrollWidth - document.documentElement.clientWidth")
    assert overflow <= 2, f"QQ LINK horizontal overflow: {overflow}px"


def run_desktop_and_mobile(page, state, viewport, base, screenshots):
    errors = []
    page.on("pageerror", lambda error: errors.append(str(error)))
    page.set_viewport_size({"width": viewport, "height": 844})
    page.goto(base + "/delivery", wait_until="domcontentloaded")

    assert page.locator("#delivery-platform-nav").is_visible()
    assert page.locator("#delivery-platform-nav button[data-platform='all']").is_visible()
    assert page.locator(".delivery-platform-summary").count() >= 5
    assert page.locator(".delivery-rule-card").count() == 0, "all overview must summarize platforms instead of mixing every rule card"
    assert page.get_by_text("规则设置不会自动创建上传任务").count() == 0
    assert page.get_by_role("button", name="立即入队").count() == 0
    assert page.get_by_role("button", name="立即上传").count() == 0

    page.locator("#delivery-platform-nav button[data-platform='streamlink']").click()
    streamlink_card = page.locator(".delivery-rule-card[data-platform='streamlink']")
    assert "录制失败" in streamlink_card.inner_text()
    assert streamlink_card.get_by_role("link", name="查看来源").count() == 1

    x_tab = page.locator("#delivery-platform-nav button[data-platform='x']")
    x_tab.click()
    x_cards = page.locator(".delivery-rule-card[data-platform='x']")
    assert x_cards.count() == 2
    assert page.locator(".delivery-rule-card[data-platform='showroom']").count() == 0

    page.locator("#delivery-search").fill("x-main")
    assert x_cards.count() == 1
    assert x_cards.first.inner_text().find("x-main") >= 0
    with page.expect_response(lambda response: "/api/delivery/rules" in response.url):
        page.get_by_role("button", name="刷新交付", exact=True).click(timeout=2500)
    assert page.locator("#delivery-search").input_value() == "x-main"
    assert x_cards.count() == 1
    page.locator("#delivery-search").fill("")

    x_card = page.locator(".delivery-rule-card[data-platform='x'][data-account='x-main']")
    if state["deny_collector_overview"]:
        assert "实际检查状态不可用" in x_card.inner_text()
        assert "最近检查成功" not in x_card.inner_text(), "missing collector data must never look successful"
        assert "task-x-1" in x_card.inner_text(), "task receipt remains visible when collector state is unavailable"
    else:
        assert "最近检查成功" in x_card.inner_text()
        assert "task-x-1" in x_card.inner_text()
    assert x_card.get_by_role("link", name="查看任务").count() == 1
    page.locator("#delivery-search").blur()
    page.screenshot(path=str(screenshots / f"delivery-ui-x-{viewport}.png"), full_page=True)

    page.locator("#delivery-rule-filter").select_option("enabled_rule")
    assert page.locator(".delivery-rule-card[data-account='x-main']").count() == 1
    page.locator("#delivery-rule-filter").select_option("no_rule")
    assert page.locator(".delivery-rule-card[data-account='x-new']").count() == 1
    page.locator("#delivery-rule-filter").select_option("all")

    page.locator("#delivery-platform-nav button[data-platform='instagram']").click()
    ig_card = page.locator(".delivery-rule-card[data-platform='instagram']")
    assert ig_card.count() == 1
    ig_text=ig_card.first.inner_text()
    assert "Go 原生采集未接管" in ig_text, ig_text
    assert "运行正常" not in ig_text, ig_text

    page.locator("#delivery-platform-nav button[data-platform='showroom']").click()
    showroom_card = page.locator(".delivery-rule-card[data-platform='showroom']")
    assert showroom_card.count() == 1
    assert "空闲" in showroom_card.first.inner_text()
    assert "AcFun" in showroom_card.first.inner_text()
    assert showroom_card.get_by_role("link", name="查看任务").count() == 1
    page.locator("#delivery-add-rule").click()
    legacy_lines = [option.get_attribute("value") for option in page.locator("#delivery-bilibili-line option").all()]
    legacy_submits = [option.get_attribute("value") for option in page.locator("#delivery-bilibili-submit option").all()]
    assert "alia" not in legacy_lines and "app" not in legacy_submits and "b-cut-android" not in legacy_submits, (legacy_lines, legacy_submits, page.locator("#delivery-rule-form").text_content())
    assert "legacy" in (page.locator("#delivery-rule-form").text_content() or "")
    page.locator("#delivery-add-rule").click()
    page.locator("#delivery-platform-nav button[data-platform='all']").click()
    page.locator("#delivery-add-rule").click()
    page.locator("#delivery-source-platform").select_option("x")
    assert "alia" in [option.get_attribute("value") for option in page.locator("#delivery-bilibili-line option").all()]
    assert "app" in [option.get_attribute("value") for option in page.locator("#delivery-bilibili-submit option").all()]
    page.locator("#delivery-source-platform").select_option("showroom")
    assert "alia" not in [option.get_attribute("value") for option in page.locator("#delivery-bilibili-line option").all()]
    page.locator("#delivery-add-rule").click()
    state["biliup_options"] = {"backend": "gotobot", "title_limit": 80, "desc_limit": 2000, "tag_max_count": 12,
        "lines": [{"value": "", "label": "自动选择线路"}, {"value": "alia", "label": "alia（阿里云）"}],
        "submits": [{"value": "", "label": "默认接口（biliup CLI）"}, {"value": "app", "label": "app（客户端接口）"}, {"value": "web", "label": "web（Web 投稿接口）"}, {"value": "b-cut-android", "label": "b-cut-android（必剪接口）"}],
        "legacy_lines": [{"value": "", "label": "自动选择线路"}, {"value": "tx", "label": "tx"}], "legacy_submits": [{"value": "", "label": "默认接口（Web 投稿）"}, {"value": "web", "label": "web"}]}
    page.reload()
    page.locator("#delivery-platform-nav button[data-platform='showroom']").click()
    page.locator("#delivery-add-rule").click()
    assert "alia" in [option.get_attribute("value") for option in page.locator("#delivery-bilibili-line option").all()]
    assert "app" in [option.get_attribute("value") for option in page.locator("#delivery-bilibili-submit option").all()]
    assert "gotobot" in (page.locator("#delivery-rule-form").text_content() or "")
    page.locator("#delivery-add-rule").click()
    state["biliup_options"] = {"backend": "legacy", "title_limit": 80, "desc_limit": 2000, "tag_max_count": 12,
        "lines": [{"value": "", "label": "自动选择线路"}, {"value": "alia", "label": "alia"}, {"value": "tx", "label": "tx"}],
        "submits": [{"value": "", "label": "默认接口（biliup CLI）"}, {"value": "app", "label": "app"}, {"value": "web", "label": "web"}],
        "legacy_lines": [{"value": "", "label": "自动选择线路"}, {"value": "tx", "label": "tx"}],
        "legacy_submits": [{"value": "", "label": "默认接口（Web 投稿）"}, {"value": "web", "label": "web"}]}
    page.reload()
    state["biliup_options"]["backend"] = "unavailable"
    showroom_rule = next(rule for rule in state["rules"] if rule["room_key"] == "room-1")
    showroom_rule.update({"bilibili_line": "alia", "bilibili_submit": "app"})
    page.reload()
    page.locator("#delivery-platform-nav button[data-platform='showroom']").click()
    page.locator(".delivery-rule-card[data-account='room-1']").get_by_role("button", name="编辑").click()
    assert page.locator("#delivery-bilibili-line").input_value() == "alia"
    assert page.locator("#delivery-bilibili-submit").input_value() == "app"
    assert "不可读取" in (page.locator("#delivery-rule-form").text_content() or "")
    page.locator("#delivery-rule-form button", has_text="取消编辑").click()
    state["biliup_options"]["backend"] = "legacy"
    showroom_rule.pop("bilibili_line", None); showroom_rule.pop("bilibili_submit", None)
    page.reload()

    page.locator("#delivery-platform-nav button[data-platform='x']").click()
    page.locator("#delivery-add-rule").click()
    account_options=[x.strip() for x in page.locator("#delivery-source-account option").all_text_contents()]
    assert any("x-new" in x for x in account_options), "selected platform source account is missing from the editor"
    assert not any("Showroom" in x for x in account_options), "another platform's account leaked into the editor"
    page.locator("#delivery-add-rule").click()
    x_card = page.locator(".delivery-rule-card[data-platform='x'][data-account='x-main']")
    x_card.get_by_role("button", name="编辑").click()
    page.locator("#delivery-rule-form details").nth(1).locator("summary").click()
    page.locator("#delivery-description").fill("桌面 UI 编辑回归")
    page.locator("#delivery-rule-form button[type='submit']").click()
    page.wait_for_function("!document.querySelector('#delivery-rule-editor').open")
    assert next(r for r in state["rules"] if r["room_key"] == "x-main")["description"] == "桌面 UI 编辑回归"
    assert not state["calls"]["bind"], "editing a bound rule must not rewrite People bindings"

    page.locator("#delivery-add-rule").click()
    source_select = page.locator("#delivery-source-account")
    source_select.select_option("x-new")
    page.locator("#delivery-preset").select_option("telegram")
    page.locator("#delivery-rule-form button[type='submit']").click()
    page.wait_for_function("document.querySelectorAll('.delivery-rule-card[data-account=\"x-new\"]').length === 1")
    assert any(r["room_key"] == "x-new" for r in state["rules"])
    new_card = page.locator(".delivery-rule-card[data-platform='x'][data-account='x-new']")
    page.on("dialog", lambda dialog: dialog.accept())
    new_card.get_by_role("button", name="删除").click()
    page.wait_for_function("document.querySelector('.delivery-rule-card[data-account=\"x-new\"]')?.innerText.includes('未配置交付规则')")
    assert not any(r["room_key"] == "x-new" for r in state["rules"])
    assert state["calls"]["delete"]

    # OpenList target management and combination delivery.
    page.locator("#delivery-openlist-tab").click()
    assert page.locator(".entity-card[data-openlist-target='ol-test']").count() == 1
    assert "https://cloud.example.test" in page.locator(".entity-card[data-openlist-target='ol-test']").inner_text()
    page.get_by_text("添加 OpenList 目标").click()
    page.locator("#delivery-openlist-id").fill("ol-smoke")
    page.locator("#delivery-openlist-base-url").fill("https://smoke.example.test")
    page.locator("#delivery-openlist-form button[type='submit']").click()
    page.wait_for_function("document.querySelectorAll('#delivery-openlist-list .entity-card').length === 2")
    assert any(row.get("id") == "ol-smoke" for row in state["calls"]["openlist_targets"])

    page.get_by_role("button", name="多平台交付规则").click()
    page.locator("#delivery-platform-nav button[data-platform='x']").click()
    page.locator(".delivery-rule-card[data-account='x-main']").get_by_role("button", name="编辑").click()
    page.locator("#delivery-openlist-choices input[value='ol-test']").check()
    page.locator("#delivery-openlist-remote-dir").fill("2026/11")
    page.locator("#delivery-biliup-template-details summary").click()
    page.locator("#delivery-bilibili-account").select_option("bili-test")
    page.locator("#delivery-bilibili-partition").select_option("20")
    page.locator("#delivery-bilibili-copyright").select_option("2")
    page.locator("#delivery-bilibili-dtime").select_option("28800")
    page.locator("#delivery-bilibili-line").select_option("tx")
    page.locator("#delivery-bilibili-submit").select_option("web")
    page.locator("#delivery-rule-form details").nth(1).locator("summary").click()
    page.locator("#delivery-format-preview-btn").click()
    page.wait_for_function("document.querySelector('#delivery-format-preview-box') && !document.querySelector('#delivery-format-preview-box').hidden")
    assert "biliup --user-cookie <user-cookie>" in page.locator("#delivery-format-preview-box").inner_text()
    page.locator("#delivery-rule-form button[type='submit']").click()
    page.wait_for_function("!document.querySelector('#delivery-rule-editor').open")
    saved_rule = next(r for r in state["rules"] if r["room_key"] == "x-main")
    assert saved_rule["openlist_enabled"] is True
    assert saved_rule["openlist_target_ids"] == ["ol-test"]
    assert saved_rule["openlist_remote_dir"] == "2026/11"
    assert saved_rule["bilibili_partition"] == 20
    assert saved_rule["bilibili_copyright"] == 2
    assert saved_rule["bilibili_dtime"] == 28800
    assert saved_rule["bilibili_line"] == "tx"
    assert saved_rule["bilibili_submit"] == "web"
    x_card = page.locator(".delivery-rule-card[data-account='x-main']")
    x_card.get_by_text("20(宅舞)").wait_for()
    x_card_text = x_card.inner_text()
    assert "OpenList" in x_card_text
    assert "20(宅舞)" in x_card_text
    assert "8 小时" in x_card_text

    # Uncertain OpenList receipts stay visible with strength, path and reason,
    # and the read-only reconciliation action is the only settlement control.
    # Also check MeTube-inspired task progress, inline failure drawer, Y2A review summary, and bounded batch retry.
    page.goto(base + "/tasks", wait_until="domcontentloaded")
    assert page.locator("#tasks-summary-bar").is_visible()
    assert "进行中 2" in page.locator("#tasks-summary-bar").inner_text()
    assert page.locator(".task-row[data-task-id='task-active-1'] .task-progress-wrap").is_visible()

    fail_row = page.locator(".task-row[data-task-id='task-bili-fail']")
    fail_row.get_by_role("button", name="失败详情").click()
    assert fail_row.locator(".task-inline-error").is_visible()
    assert "603" in fail_row.locator(".task-inline-error").inner_text()
    fail_row.get_by_role("button", name="详情", exact=True).click()
    bili_detail = page.locator(".panel").filter(has_text="任务详情").first.inner_text()
    assert "投稿审核与核对摘要" in bili_detail
    assert "诊断建议 [603]" in bili_detail

    fail_row.locator("input[type='checkbox']").check()
    page.locator("#tasks-batch-retry-btn").click()
    page.wait_for_function("document.querySelector('#tasks-batch-retry-btn').innerText.includes('(0)')")
    assert state["calls"]["retry"] == ["task-bili-fail"], f"only retryable failed task must be retried, got {state['calls']['retry']}"

    page.locator("#tasks-refresh-btn").click()
    page.get_by_text("task-openlist-1").first.click()
    detail_text = page.locator(".panel").filter(has_text="任务详情").first.inner_text()
    assert "回执强度：仅大小匹配" in detail_text
    assert "/tgdrive/post-1/clip.mp4" in detail_text
    assert "驱动未提供可靠哈希" in detail_text
    reconcile = page.get_by_role("button", name="安全对账")
    assert reconcile.count() == 1
    reconcile.click()
    page.wait_for_function("document.body.innerText.includes('回执强度：驱动哈希已核验')")
    assert state["calls"]["reconcile"] and state["calls"]["reconcile"][-1]["payload"]["target_id"] == "openlist:ol-test"

    page.goto(base + "/sources", wait_until="domcontentloaded")
    assert page.locator(".flow-stepper").is_visible()
    if viewport < 600:
        src_overflow = page.evaluate("document.documentElement.scrollWidth - document.documentElement.clientWidth")
        assert src_overflow <= 2, f"sources mobile horizontal overflow: {src_overflow}px"

    page.goto(base + "/delivery", wait_until="domcontentloaded")

    page.locator("#delivery-platform-nav button[data-platform='all']").click()
    assert page.locator(".delivery-platform-summary").count() >= 5
    if viewport < 600:
        overflow = page.evaluate("document.documentElement.scrollWidth - document.documentElement.clientWidth")
        assert overflow <= 2, f"mobile horizontal overflow: {overflow}px"
    assert not errors, f"browser page errors: {errors}"


def check_workbench_actions(page, state, base):
    row = next(item for item in state["tasks"] if item["id"] == "task-x-1")
    row.update(status="failed", retryable=True)
    page.goto(base + "/delivery", wait_until="domcontentloaded")
    page.locator("#delivery-platform-nav button[data-platform='x']").click()
    card = page.locator(".delivery-rule-card[data-account='x-main']")
    with page.expect_response(lambda response: response.url.endswith("/api/tasks/task-x-1/retry")) as response:
        card.get_by_role("button", name="重试", exact=True).click()
    assert response.value.ok
    card.get_by_role("button", name="重试", exact=True).wait_for(state="hidden")
    state["tasks"].extend([
        {"id": "tiktok-history-numbered", "entry": "legacy-tiktok-sqlite", "status": "done",
         "deliveries": [{"status": "uncertain", "external_id": "BV1234567890"}]},
        {"id": "tiktok-history-no-number", "entry": "legacy-tiktok-sqlite", "status": "done",
         "deliveries": [{"status": "uncertain"}]},
    ])
    with page.expect_response(lambda response: "/api/tasks?source=tiktok&limit=500" in response.url):
        page.get_by_role("link", name="TikTok 投递", exact=True).click()
    page.get_by_role("button", name="刷新列表").wait_for()
    page.get_by_text("tiktok-history-numbered", exact=False).first.click()
    publication_link = page.get_by_role("link", name="打开 B 站投稿")
    publication_link.wait_for()
    assert publication_link.count() == 1
    page.get_by_text("tiktok-history-no-number", exact=False).first.click()
    page.get_by_text("旧库无投稿编号", exact=True).wait_for()
    page.goto(base + "/accounts", wait_until="domcontentloaded")
    cookie = page.locator(".entity-card").filter(has_text="YouTube Cookie")
    cookie.get_by_role("button", name="替换 Cookie").wait_for()
    assert not cookie.get_by_role("textbox", name="检查链接").is_visible()
    cookie.get_by_role("button", name="检查", exact=True).click()
    cookie.get_by_text("已连通，视频格式可读取 · 任务记录", exact=True).wait_for()
    video_link = cookie.get_by_role("textbox", name="检查链接")
    assert not video_link.is_visible()
    cookie.get_by_text("用途与详情", exact=True).click()
    video_link.wait_for()
    video_link.fill("https://www.youtube.com/watch?v=abc123def45")
    cookie.get_by_role("button", name="检查连通", exact=True).click()
    cookie.get_by_text("已连通，视频格式可读取 · 指定链接").wait_for()
    assert not cookie.get_by_role("textbox", name="检查链接").is_visible()
    cookie.get_by_role("button", name="检查", exact=True).click()
    cookie.get_by_text("已连通，视频格式可读取 · 已保存链接").wait_for()
    assert not cookie.get_by_role("textbox", name="检查链接").is_visible()
    x_cookie = page.locator(".entity-card").filter(has_text="X Cookie")
    x_cookie.get_by_role("button", name="检查", exact=True).click()
    x_cookie.get_by_text("请填写一条 X 帖子链接").wait_for()
    link_input = x_cookie.get_by_role("textbox", name="检查链接")
    assert link_input.is_visible() and link_input.input_value() == ""
    page.locator("#cookie-site-select").select_option("instagram")
    usage = page.locator("select[data-cookie-usage]")
    assert usage.locator('option[value="download.instagram"]').inner_text() == "下载 · Instagram"
    assert usage.locator('option[value="legacy.instagram"]').inner_text() == "监控 · Instagram"
    page.locator("#cookie-site-select").select_option("all")
    with page.expect_response(lambda response: response.url.endswith("/api/cookies")):
        page.get_by_role("button", name="刷新 Cookie").click()
    cookie.get_by_text("用途与详情", exact=True).click()
    assert cookie.get_by_role("textbox", name="检查链接").is_visible()
    assert cookie.get_by_text("已连通，视频格式可读取 · 已保存链接").is_visible()
    with page.expect_file_chooser() as chooser:
        cookie.get_by_role("button", name="替换 Cookie").click()
    with page.expect_response(lambda response: response.url.endswith("/api/cookies/youtube?slot=main")) as response:
        chooser.value.set_files({"name": "fixture.cookies", "mimeType": "text/plain", "buffer": b"mock file"})
    assert response.value.ok
    cookie.get_by_text("已连通，视频格式可读取").wait_for(state="hidden")
    state["instagram_shared_pool"] = True
    state["include_pool_cookie"] = False
    page.goto(base + "/accounts", wait_until="domcontentloaded")
    site = page.locator("#cookie-site-select")
    site.select_option("instagram")
    page.get_by_text("Instagram 由共享会话池管理，请通过共享池更新 Cookie。").wait_for()
    assert page.get_by_role("button", name="导入采集 Cookie 文件").is_disabled()
    site.select_option("youtube")
    assert page.get_by_role("button", name="导入采集 Cookie 文件").is_enabled()
    state["include_pool_cookie"] = True
    page.goto(base + "/delivery", wait_until="domcontentloaded")


def run_cookie_manager_desktop_and_mobile(page, state, viewport, base, screenshots):
    errors = []
    page.on("pageerror", lambda error: errors.append(str(error)))
    page.goto(base + "/accounts", wait_until="domcontentloaded")
    page.locator("#cookie-manager").wait_for(state="visible")
    card = page.locator("[data-cookie-id='instagram:primary']")
    assert page.locator("#cookie-manager").is_visible()
    assert card.is_visible()
    assert "共享池 · 全局暂停" in card.inner_text()
    assert "实际登录态" in card.inner_text()
    assert card.get_by_role("button", name="检查真实登录态").is_visible()
    assert "fixture-session" not in page.locator("#cookie-manager").inner_text()

    card.get_by_role("button", name="检查真实登录态").click()
    page.wait_for_function("document.querySelector('[data-cookie-id=\"instagram:primary\"]')?.dataset.loginStatus === 'valid'")
    assert state["calls"]["cookie_checks"] == [{"target": "instagram", "slot": "primary"}]
    assert "共享池 · 全局暂停" in card.inner_text(), "login probe must not change shared-pool pause state"
    page.reload(wait_until="domcontentloaded")
    card = page.locator("[data-cookie-id='instagram:primary']")
    assert card.get_attribute("data-login-status") == "valid", "saved login health should survive a page reload"

    page.locator("#cookie-site-select").select_option("instagram")
    page.locator("#cookie-account-name").fill("primary")
    assert page.locator("#cookie-usage-field").is_hidden(), "shared-pool usage bindings must remain manifest-owned"
    page.locator("#cookie-file-input").set_input_files({
        "name": "replacement.cookies",
        "mimeType": "text/plain",
        "buffer": b"# Netscape HTTP Cookie File\n.instagram.com\tTRUE\t/\tTRUE\t0\tsessionid\tfixture-replacement\n",
    })
    page.wait_for_function("document.querySelector('[data-cookie-id=\"instagram:primary\"]')?.dataset.loginStatus === 'unverified'")
    card = page.locator("[data-cookie-id='instagram:primary']")
    assert state["calls"]["cookie_uploads"] and state["calls"]["cookie_uploads"][-1] == {"target": "instagram", "slot": "primary", "scope": ""}
    assert "共享池 · 全局暂停" in card.inner_text(), "credential replacement must leave pool pause and generation unchanged"
    assert page.locator("#cookie-account-name").get_attribute("list") == "cookie-account-aliases"
    if viewport < 600:
        overflow = page.evaluate("document.documentElement.scrollWidth - document.documentElement.clientWidth")
        offenders = page.evaluate("""() => [...document.querySelectorAll('*')]
          .filter(element => { const rect=element.getBoundingClientRect(); return rect.right > document.documentElement.clientWidth + 2; })
          .slice(0, 12)
          .map(element => ({tag:element.tagName,id:element.id,className:String(element.className||''),right:Math.round(element.getBoundingClientRect().right),width:Math.round(element.getBoundingClientRect().width),text:(element.innerText||'').slice(0,60)}))""")
        assert overflow <= 2, f"Cookie manager mobile horizontal overflow: {overflow}px offenders={offenders}"
    page.screenshot(path=str(screenshots / f"cookie-manager-{viewport}.png"), full_page=True)
    page.goto(base + "/delivery", wait_until="domcontentloaded")
    page.locator("#delivery-platform-nav").wait_for(state="visible")
    assert not errors, f"Cookie manager browser page errors: {errors}"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--all", action="store_true", help="also run the existing Node browser smokes")
    args = parser.parse_args()
    executable = os.environ.get("TGBOT_BROWSER_EXECUTABLE")
    if not executable and os.name == "nt" and EDGE.is_file():
        executable = str(EDGE)
    HtmlHandler.html = make_html()
    server = ThreadingHTTPServer(("127.0.0.1", 0), HtmlHandler)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    base = f"http://127.0.0.1:{server.server_port}"
    try:
        with tempfile.TemporaryDirectory(prefix="gotorelay-ui-smoke-") as temp:
            screenshots = Path(temp)
            with sync_playwright() as playwright:
                options = {"executable_path": executable} if executable else {}
                browser = playwright.chromium.launch(headless=True, **options)
                try:
                    for width in (1280, 390):
                        state = fixture()
                        state["deny_collector_overview"] = width < 600
                        context = browser.new_context(
                            viewport={"width": width, "height": 844}, service_workers="block"
                        )
                        try:
                            page = context.new_page()
                            page.route("**/*", handler_for(state, base))
                            check_qq_link_layout(page, base)
                            run_desktop_and_mobile(page, state, width, base, screenshots)
                            run_cookie_manager_desktop_and_mobile(page, state, width, base, screenshots)
                            check_workbench_actions(page, state, base)
                            page.reload(wait_until="domcontentloaded")
                            page.locator("#delivery-platform-nav").wait_for(state="visible")
                            page.screenshot(path=str(screenshots / f"delivery-ui-{width}.png"), full_page=True)
                        finally:
                            context.close()
                finally:
                    browser.close()
                executable = executable or playwright.chromium.executable_path
            print(json.dumps({"status": "PASS", "viewports": [1280, 390]}, ensure_ascii=False), flush=True)
            if args.all:
                env = dict(os.environ, TGBOT_VISUAL_BASE=base,
                           TGBOT_SCREENSHOT_DIR=str(screenshots),
                           EDGE_EXE=executable, CHROME_PATH=executable)
                for name in ("smoke_collector_integrity_ui.cjs",
                             "smoke_delivery_source_binding_ui.cjs",
                             "smoke_telegram_target_ui.mjs"):
                    print(f"Running {name}", flush=True)
                    subprocess.run(["node", str(Path(__file__).with_name(name))],
                                   env=env, check=True, timeout=180)
    finally:
        server.shutdown()
        server.server_close()
        thread.join(timeout=5)


if __name__ == "__main__":
    main()
