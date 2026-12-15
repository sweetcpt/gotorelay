#!/usr/bin/env python3
import os
import subprocess
import glob
import logging
import json
import pathlib
import re
import fcntl
import requests
import base64
import hashlib
import hmac
import urllib.error
import urllib.parse
import urllib.request
import uuid
import time
import shutil
import socket
import tempfile
import sys
import threading

_UPSTREAM_PACKAGE = os.path.join(os.path.dirname(os.path.abspath(__file__)), "upstream")
if os.path.isdir(_UPSTREAM_PACKAGE) and _UPSTREAM_PACKAGE not in sys.path:
    sys.path.insert(0, _UPSTREAM_PACKAGE)
from showroom_recorder.services.gotobot_openlist import (
    DelegationPending,
    DelegationUncertain,
    recording_key as _gotobot_openlist_recording_key,
    submit_or_read as _gotobot_openlist_submit_or_read,
)
from showroom_recorder.services.media_lock import acquire_source_lock, release_source_lock, source_lock
from showroom_recorder.utils.transfer_priority import load_showroom_priority

logging.basicConfig(
    level=logging.INFO,
    format='%(asctime)s [%(levelname)s] %(message)s',
    datefmt='%Y-%m-%d %H:%M:%S'
)

def _env_path(name):
    value = os.environ.get(name, "").strip()
    return os.path.abspath(os.path.expanduser(value)) if value else ""


_DATA_ROOT = _env_path("GOTORELAY_DATA_DIR")
BASE_DIR = _env_path("GOTORELAY_SHOWROOM_DIR") or (
    os.path.join(_DATA_ROOT, "showroom") if _DATA_ROOT else "/opt/showroom-recorder/config"
)
LOCK_FILE_PATH = os.path.join(BASE_DIR, ".upload_lock")
UPLOAD_HEARTBEAT_PATH = os.path.join(BASE_DIR, ".showroom-upload-heartbeat.json")

TGBOT_CONFIG_PATH = _env_path("GOTORELAY_GOTOBOT_CONFIG") or (
    os.path.join(_DATA_ROOT, "config", "config.yaml") if _DATA_ROOT else "/opt/tg-bot-go/config.yaml"
)

# Keep every part below the production tgbot limit (1950 MiB).  A part is
# created, sent synchronously, and removed before the next part is cut.
TG_PART_MAX_BYTES = 256 * 1024 * 1024
PART_DISK_RESERVE_BYTES = 512 * 1024 * 1024
MIN_PART_BYTES = 256 * 1024 * 1024

def get_tgbot_api_headers():
    """Return auth headers for local tgbot HTTP API without logging the secret."""
    try:
        with open(TGBOT_CONFIG_PATH, "r", encoding="utf-8") as f:
            cfg = f.read()
        m = re.search(r'^\s*api_token\s*:\s*["\']?([^"\'\s#]+)', cfg, re.M)
        if m:
            return {"X-Auth-Token": m.group(1)}
        logging.warning("GotoBot config has no api_token; calling GotoBot without auth header")
    except Exception as e:
        logging.warning(f"读取 GotoBot api_token 失败: {e}")
    return {}


def acquire_lock():
    lock_file = open(LOCK_FILE_PATH, "w")
    try:
        fcntl.flock(lock_file, fcntl.LOCK_EX | fcntl.LOCK_NB)
        return lock_file
    except (IOError, OSError):
        lock_file.close()
        return None

def release_lock(lock_file):
    if lock_file:
        try:
            fcntl.flock(lock_file, fcntl.LOCK_UN)
            lock_file.close()
        except Exception:
            pass
        # Keep the pathname and inode permanently.  Removing it after
        # unlocking permits another cron process to lock the old inode while
        # a third process creates and locks a replacement inode.

def is_file_stable(video_file, wait_seconds=10, checks=6):
    try:
        result = subprocess.run(['fuser', '-s', video_file], capture_output=True, timeout=5)
        if result.returncode == 0:
            return False
    except (subprocess.TimeoutExpired, FileNotFoundError):
        pass
    prev_size = -1
    for _ in range(checks):
        try:
            curr_size = os.path.getsize(video_file)
        except OSError:
            return False
        if curr_size <= 0:
            return False
        if curr_size == prev_size and curr_size > 0:
            return True
        prev_size = curr_size
        time.sleep(wait_seconds)
    return False


def probe_video(video_file, timeout_seconds=30):
    """Return whether a stable file has readable MP4 metadata."""
    try:
        if os.path.getsize(video_file) <= 0:
            return False, "文件为空"
    except OSError as exc:
        return False, f"文件不可读: {exc}"

    try:
        result = subprocess.run(
            [
                "ffprobe",
                "-v", "error",
                "-show_entries", "format=duration",
                "-of", "default=noprint_wrappers=1:nokey=1",
                video_file,
            ],
            capture_output=True,
            text=True,
            timeout=timeout_seconds,
        )
    except FileNotFoundError:
        return False, "ffprobe 未安装或不在 PATH"
    except subprocess.TimeoutExpired:
        return False, f"ffprobe 超时（>{timeout_seconds}s）"
    except OSError as exc:
        return False, f"ffprobe 启动失败: {exc}"

    if result.returncode != 0:
        detail = (result.stderr or "").strip().splitlines()
        return False, f"ffprobe 失败: {detail[-1] if detail else '未知错误'}"

    try:
        duration = float((result.stdout or "").strip())
    except (TypeError, ValueError):
        return False, "ffprobe 未返回有效时长"
    if duration <= 0:
        return False, "视频时长无效"
    return True, ""


def probe_video_duration(video_file, timeout_seconds=30):
    """Return a positive video duration in seconds or raise a clear error."""
    result = subprocess.run(
        [
            "ffprobe",
            "-v", "error",
            "-show_entries", "format=duration",
            "-of", "default=noprint_wrappers=1:nokey=1",
            video_file,
        ],
        capture_output=True,
        text=True,
        timeout=timeout_seconds,
    )
    if result.returncode != 0:
        detail = (result.stderr or "").strip().splitlines()
        raise RuntimeError(f"ffprobe 失败: {detail[-1] if detail else '未知错误'}")
    try:
        duration = float((result.stdout or "").strip())
    except (TypeError, ValueError) as exc:
        raise RuntimeError("ffprobe 未返回有效时长") from exc
    if duration <= 0:
        raise RuntimeError("视频时长无效")
    return duration


def _effective_part_bytes(video_file, max_part_bytes):
    """Leave disk headroom for ffmpeg metadata/temp-file overhead."""
    directory = os.path.dirname(os.path.abspath(video_file)) or "."
    free_bytes = shutil.disk_usage(directory).free
    usable_bytes = free_bytes - PART_DISK_RESERVE_BYTES
    if usable_bytes < MIN_PART_BYTES:
        raise RuntimeError(
            f"磁盘余量不足以安全切片: 可用 {free_bytes / (1024 * 1024):.1f} MB，"
            f"需至少保留 {PART_DISK_RESERVE_BYTES / (1024 * 1024):.1f} MB"
        )
    return min(max_part_bytes, usable_bytes)



def discard_invalid_video(video_file, reason):
    """Keep unverified media in place; a probe error is never a delete permit."""
    reason_text = str(reason)
    reason_code = "probe_unverified"
    for prefix, code in (
            ("文件为空", "empty_file"), ("文件不可读", "source_unreadable"),
            ("ffprobe 未安装", "probe_unavailable"), ("ffprobe 超时", "probe_timeout"),
            ("ffprobe 启动失败", "probe_start_failed"), ("ffprobe 失败", "probe_failed"),
            ("ffprobe 未返回有效时长", "probe_duration_missing"), ("视频时长无效", "probe_duration_invalid")):
        if reason_text.startswith(prefix):
            reason_code = code
            break
    try:
        file_size = os.path.getsize(video_file)
    except OSError:
        file_size = None
    entry = {
        "timestamp": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        "uploader": "tgbot", "status": "probe_unverified", "attempts": 0,
        "error": reason_code, "file_path": video_file, "file_size": file_size,
        "source_retained": True,
    }
    try:
        with open(FAILURE_LOG, "a", encoding="utf-8") as handle:
            handle.write(json.dumps(entry, ensure_ascii=False) + "\n")
            handle.flush()
            os.fsync(handle.fileno())
    except Exception:
        # A full or failing log device cannot turn uncertain media into trash
        # or prevent the coordinator from checking the remaining recordings.
        pass
    try:
        logging.warning("Media probe unverified; source retained in place: %s reason=%s", os.path.basename(video_file), reason_code)
    except Exception:
        pass
    return False

CONFIG_PATH = os.path.join(BASE_DIR, "config.json")
SUCCESS_LOG = os.path.join(BASE_DIR, "upload_successes.jsonl")
FAILURE_LOG = os.path.join(BASE_DIR, "upload_failures.jsonl")
# Retained for ordering optional uploaders; required TG/netdisk gates below do
# not bypass this safety boundary after a timeout.
MAX_HOLD_SECONDS = 2 * 3600

# Teldrive stores the original bytes in Telegram and reconstructs the file
# from those parts. Keep this path independent from the FFmpeg Showroom parts.
NETDISK_DEFAULT_CHUNK_BYTES = 256 * 1024 * 1024
NETDISK_FALLBACK_CHUNK_BYTES = 128 * 1024 * 1024
NETDISK_CHANNEL_ID = 3727172871
NETDISK_CHANNEL_NAME = "tg_openlist"
NETDISK_PROGRESS_BASENAME = ".showroom-netdisk-progress-v1.json"
NETDISK_MAX_FAILURES = 5
NETDISK_DEFAULT_BACKOFF_SECONDS = (5 * 60, 15 * 60, 30 * 60, 60 * 60, 120 * 60)
# A freshly finalized upload can take a while to surface in the OpenList mount
# (backend ingest lag). Poll briefly before treating the file as genuinely
# missing, so a transient lag no longer fails verification and forces a long
# retry backoff.
OPENLIST_INITIAL_SETTLE_SECONDS = 120
OPENLIST_SETTLE_POLL_SECONDS = 15
OPTIONAL_CLOUD_GRACE_SECONDS = 24 * 60 * 60
DRIVE_PROGRESS_BASENAME = ".showroom-gdrive-progress-v1.json"
DELIVERY_SUCCESS_BASENAME = ".showroom-delivery-success-v1.json"
DRIVE_DEFAULT_BACKOFF_SECONDS = (5 * 60, 15 * 60, 30 * 60, 60 * 60, 120 * 60)
OPENLIST_TOKEN_BASENAME = "openlist.token"
OPENLIST_DEFAULT_MOUNT_PATH = "/tgdrive"
PIPELINE_PROGRESS_BASENAME = ".showroom-delivery-pipeline-v1.json"
_LEGACY_CONFIG_WARNING_EMITTED = False


SENT_REGISTRY = os.path.join(BASE_DIR, "tg_sent.json")
DRIVE_PROGRESS_PATH = os.path.join(BASE_DIR, DRIVE_PROGRESS_BASENAME)
DELIVERY_SUCCESS_PATH = os.path.join(BASE_DIR, DELIVERY_SUCCESS_BASENAME)



def load_sent_registry():
    """A corrupt receipt registry cannot authorize replay or deletion."""
    try:
        with open(SENT_REGISTRY, "r", encoding="utf-8") as handle:
            value = json.load(handle)
    except FileNotFoundError:
        return set()
    except (OSError, ValueError, TypeError) as exc:
        logging.error("Telegram sent registry unavailable; source files retained (%s)", type(exc).__name__)
        raise RuntimeError("telegram_sent_registry_unavailable") from None
    if not isinstance(value, list) or not all(isinstance(item, str) and item for item in value):
        raise RuntimeError("telegram_sent_registry_invalid")
    return set(value)


def _write_sent_registry(names):
    tmp = SENT_REGISTRY + ".tmp"
    with open(tmp, "w", encoding="utf-8") as f:
        json.dump(sorted(names), f)
        f.flush()
        os.fsync(f.fileno())
    os.replace(tmp, SENT_REGISTRY)


def remember_sent(basename):
    names = load_sent_registry()
    names.add(basename)
    _write_sent_registry(names)


def forget_sent(basename):
    names = load_sent_registry()
    if basename in names:
        names.discard(basename)
        _write_sent_registry(names)


def _room_key_from_file(video_file):
    """videos/ROOM_DEMO_18_20260726_224905.mp4 -> ROOM_DEMO_18"""
    basename = os.path.basename(video_file)
    return re.sub(r'_\d{8}_\d{6}\.mp4$', '', basename)


def _load_config():
    """Return the current config, or None when it cannot safely be used."""
    global _LEGACY_CONFIG_WARNING_EMITTED
    try:
        with open(CONFIG_PATH, "r", encoding="utf-8") as f:
            config = json.load(f)
        required = ("bilibili_upload", "acfun_upload", "tg_upload", "biliup", "acfun")
        if not isinstance(config, dict) or any(key not in config for key in required):
            raise ValueError("缺少上传协调所需的配置项")
        # Routing and optional cloud settings were added after the deployed
        # config format. Preserve legacy configs while defaulting optional
        # cloud destinations to disabled.
        missing_optional = [key for key in ("upload_routes", "netdisk_upload", "google_drive_upload")
                            if key not in config]
        if missing_optional and not _LEGACY_CONFIG_WARNING_EMITTED:
            logging.warning(
                "旧配置缺少可选路由字段 %s；使用兼容默认值，未显式启用的云盘渠道不会上传",
                ", ".join(missing_optional),
            )
            _LEGACY_CONFIG_WARNING_EMITTED = True
        config.setdefault("upload_routes", {})
        config.setdefault("netdisk_upload", False)
        config.setdefault("google_drive_upload", False)
        if not isinstance(config["upload_routes"], dict):
            raise ValueError("upload_routes 不是对象")
        if not all(isinstance(config[key], bool) for key in (
                "bilibili_upload", "acfun_upload", "tg_upload", "netdisk_upload", "google_drive_upload")):
            raise ValueError("上传开关不是布尔值")
        if not isinstance(config["biliup"], dict) or not isinstance(config["acfun"], dict):
            raise ValueError("上传目标配置不是对象")
        return config
    except Exception as exc:
        logging.warning(f"读取 config.json 失败，暂停上传协调: {exc}")
        return None


def _route_for(video_file, config):
    """Per-room ordered upload route from config; unspecified rooms use "default"."""
    routes = config.get("upload_routes") or {}
    if not isinstance(routes, dict):
        logging.warning("upload_routes 不是对象，暂停上传协调")
        return None
    room = _room_key_from_file(video_file)
    route = routes.get(room)
    if route is None:
        room_lower = room.lower()
        route = next(
            (value for key, value in routes.items() if str(key).lower() == room_lower),
            None,
        )
    route = route or routes.get("default") or ["bilibili", "tg", "netdisk"]
    if not isinstance(route, (list, tuple)) or not all(isinstance(target, str) for target in route):
        logging.warning("upload_routes 路由格式无效，暂停上传协调")
        return None
    return list(route)


def _expected_targets(video_file):
    """Return mandatory channels plus enabled optional targets for a source.

    Bilibili is mandatory. Telegram is included only when the room route and
    Telegram switch enable it. Bilibili and AcFun run in the recorder queue;
    this cron owns Telegram, cloud retries, and source-deletion authorization.
    """
    config = _load_config()
    if config is None:
        return None

    room = _room_key_from_file(video_file)
    # Bilibili remains mandatory. Telegram is an independently switchable
    # preview target and is only required when selected below.
    expected = {"bilibili"}
    route = _route_for(video_file, config)
    if route is None:
        return None
    acfun_rooms = {
        str(value).strip().lower()
        for value in (config.get("acfun") or {}).get("rooms", [])
    }
    for target in route:
        if target == "acfun":
            if config.get("acfun_upload") and room.lower() in acfun_rooms:
                expected.add("acfun")
        elif target == "tg":
            if config.get("tg_upload", True):
                expected.add("tg")
        elif target == "netdisk":
            if config.get("netdisk_upload"):
                expected.add("netdisk")
    if config.get("google_drive_upload"):
        expected.add("google_drive")
    return expected



def _settled_targets(video_file):
    """Targets that already reached a terminal state for this file."""
    settled = set()
    if os.path.basename(video_file) in load_sent_registry():
        settled.add("tg")
    for path in (SUCCESS_LOG, FAILURE_LOG):
        try:
            with open(path, "r", encoding="utf-8") as f:
                for line in f:
                    line = line.strip()
                    if not line:
                        continue
                    try:
                        entry = json.loads(line)
                    except ValueError:
                        continue
                    source = entry.get("file_path") or entry.get("from_path") or ""
                    if os.path.basename(source) != os.path.basename(video_file):
                        continue
                    target = entry.get("target", "")
                    if path == SUCCESS_LOG:
                        settled.add(target)
                    elif target in {"bilibili", "acfun"}:
                        settled.add(target)
                    elif entry.get("status") in {"permanent_failure", "abandoned"}:
                        settled.add(entry.get("target", ""))
        except FileNotFoundError:
            continue
        except Exception as exc:
            logging.warning(f"读取 {path} 失败: {exc}")
    return settled


def _bilibili_receipt_valid(entry):
    receipt = str(entry.get("remote_receipt", "")).strip()
    if entry.get("backend", "legacy") == "legacy":
        # Historical SDK receipts retain their existing meaning, not a new
        # claim of verification through the CLI.
        return bool(receipt)
    return (entry.get("backend") == "gotobot"
            and bool(re.fullmatch(r"BV[0-9A-Za-z]{10}", receipt))
            and bool(entry.get("gotobot_task_id"))
            and bool(entry.get("receipt_verified_at"))
            and entry.get("remote_state") in
            {"0", "1", "-1", "-6", "-7", "-8", "-9", "-10", "-13", "-15", "-30", "-40"})


def _successful_targets(video_file):
    """Return only source-bound successes with a durable remote receipt."""
    settled = set()
    basename = os.path.basename(video_file)
    try:
        os.stat(video_file)
    except OSError:
        return settled
    source_sha256 = None  # hashed lazily, only for matching Bilibili rows
    try:
        with open(SUCCESS_LOG, "r", encoding="utf-8") as f:
            for line in f:
                try:
                    entry = json.loads(line)
                except ValueError:
                    continue
                source = entry.get("file_path") or entry.get("from_path") or ""
                if os.path.basename(source) != basename or entry.get("status") != "success":
                    continue
                target = str(entry.get("target", "")).strip()
                if target == "bilibili":
                    if (entry.get("outcome") == "verified"
                            and _bilibili_receipt_valid(entry)
                            and entry.get("source_fingerprint")):
                        if source_sha256 is None:
                            try:
                                source_sha256 = _file_digest(video_file, "sha256")
                            except OSError:
                                return set()
                        if entry.get("source_fingerprint") == source_sha256:
                            settled.add(target)
                elif target:
                    settled.add(target)
    except FileNotFoundError:
        pass
    return settled


def _failed_targets(video_file):
    """Return source-bound failed or uncertain targets for failover decisions."""
    failed = set()
    basename = os.path.basename(video_file)
    try:
        os.stat(video_file)
        source_path = os.path.normcase(os.path.abspath(video_file))
    except OSError:
        return failed
    source_sha256 = None  # hashed lazily, only for path-matching Bilibili rows
    try:
        with open(FAILURE_LOG, "r", encoding="utf-8") as f:
            for line in f:
                try:
                    entry = json.loads(line)
                except ValueError:
                    continue
                source = entry.get("file_path") or entry.get("from_path") or ""
                target = str(entry.get("target", "")).strip()
                if target == "bilibili":
                    try:
                        logged_path = os.path.normcase(os.path.abspath(source))
                    except (TypeError, ValueError):
                        continue
                    if logged_path != source_path or not entry.get("source_fingerprint"):
                        continue
                    if source_sha256 is None:
                        try:
                            source_sha256 = _file_digest(video_file, "sha256")
                        except OSError:
                            return set()
                    if entry.get("source_fingerprint") != source_sha256:
                        continue
                if (
                    os.path.basename(source) == basename
                    and target
                    and entry.get("status") in {
                        "failed", "uncertain", "permanent_failure", "retry_scheduled", "abandoned", "blocked",
                    }
                ):
                    failed.add(target)
    except OSError:
        return set()  # Unreadable history cannot authorize fallback.
    return failed


def _uploader_intent_status(video_file, target):
    """Return the latest matching source-bound state from the recorder queue."""
    intent_path = os.path.join(BASE_DIR, "upload_intents.jsonl")
    try:
        os.stat(video_file)
        source_path = os.path.normcase(os.path.abspath(video_file))
        with open(intent_path, "r", encoding="utf-8") as f:
            entries = [json.loads(line) for line in f if line.strip()]
    except FileNotFoundError:
        return ""
    except (OSError, ValueError, json.JSONDecodeError):
        return "unknown"
    matching = []
    source_sha256 = None
    for entry in entries:
        if not isinstance(entry, dict) or entry.get("target") != target:
            continue
        entry_path = entry.get("file_path") or entry.get("from_path") or ""
        try:
            if os.path.normcase(os.path.abspath(entry_path)) != source_path:
                continue
        except (TypeError, ValueError):
            continue
        if not entry.get("source_fingerprint"):
            continue
        if source_sha256 is None:
            try:
                source_sha256 = _file_digest(video_file, "sha256")
            except OSError:
                return "unknown"
        if entry.get("source_fingerprint") != source_sha256:
            continue
        matching.append(entry)
    if not matching:
        return ""
    entry = matching[-1]
    status = entry.get("status")
    outcome = entry.get("outcome")
    if status == "retry_wait" and outcome == "failed":
        return "retrying"
    if status == "uploading" or outcome == "in_progress":
        return "uploading"
    if status == "uncertain" or outcome == "uncertain":
        return "unknown"
    if status == "blocked" or outcome == "blocked":
        return "blocked"
    if status in {"pending", "queued"}:
        return "pending"
    return ""


def _bilibili_allows_telegram_fallback(video_file, expected):
    """Permit Telegram fallback after a Bilibili failure, without waiving Bili."""
    if not expected or "bilibili" not in expected:
        return True
    if "bilibili" in _successful_targets(video_file):
        return True
    return "bilibili" in _failed_targets(video_file) and "tg" in expected


def _pipeline_error_code(value):
    """Map internal errors to a bounded UI-safe code."""
    text = str(value or "").lower()
    if "credential" in text:
        return "credential_missing"
    if "timeout" in text or "timed out" in text:
        return "timeout"
    if "http 401" in text or "unauthorized" in text:
        return "unauthorized"
    if "http 5" in text or "server" in text:
        return "remote_server"
    if "disk" in text or "space" in text:
        return "disk_full"
    if "blocked" in text:
        return "blocked"
    return "delivery_failed" if text else ""


def _source_delivery_state(video_file):
    """Return the durable coordinator record bound to the current source."""
    try:
        fingerprint = _netdisk_source_fingerprint(video_file)
    except OSError:
        return {}, "", True
    store, corrupt = _read_delivery_success_store()
    if corrupt:
        return {}, fingerprint, True
    source = store.get("sources", {}).get(fingerprint, {})
    return (source if isinstance(source, dict) else {}), fingerprint, False


def _verified_upload_candidates(video_file, target):
    """Find verified receipt rows for this basename before hashing media bytes."""
    candidates = []
    with open(SUCCESS_LOG, "r", encoding="utf-8") as handle:
        for line in handle:
            try:
                entry = json.loads(line)
            except ValueError:
                continue
            source = entry.get("file_path") or entry.get("from_path") or ""
            if (entry.get("target") != target
                    or os.path.basename(source) != os.path.basename(video_file)
                    or entry.get("status") != "success"
                    or entry.get("outcome") != "verified"
                    or not str(entry.get("remote_receipt", "")).strip()):
                continue
            candidates.append(entry)
    return candidates


def _sync_bilibili_receipt(video_file):
    """Import a Bilibili result only when its source hash and remote ID match."""
    try:
        candidates = _verified_upload_candidates(video_file, "bilibili")
        if not candidates:
            return ""
        source_sha256 = _file_digest(video_file, "sha256")
        for entry in candidates:
            receipt = str(entry.get("remote_receipt", "")).strip()
            if (entry.get("source_fingerprint") != source_sha256
                    or not _bilibili_receipt_valid(entry)):
                continue
            _record_verified_delivery(
                video_file, "bilibili", remote_receipt=receipt,
                source_sha256=source_sha256,
                backend=entry.get("backend", "legacy"),
                gotobot_task_id=entry.get("gotobot_task_id", ""),
                receipt_verified_at=entry.get("receipt_verified_at", ""),
                remote_state=entry.get("remote_state", ""),
            )
            return receipt
    except FileNotFoundError:
        return ""
    except (OSError, RuntimeError, ValueError) as exc:
        logging.error("Bilibili 回执同步失败，保留源文件: %s", exc)
    return ""


def _sync_acfun_receipt(video_file):
    """Import an AcFun result only when its source hash and remote ID match."""
    try:
        candidates = _verified_upload_candidates(video_file, "acfun")
        if not candidates:
            return ""
        source_sha256 = _file_digest(video_file, "sha256")
        for entry in candidates:
            if entry.get("source_fingerprint") != source_sha256:
                continue
            receipt = str(entry.get("remote_receipt", "")).strip()
            _record_verified_delivery(
                video_file, "acfun", remote_receipt=receipt,
                source_sha256=source_sha256,
            )
            return receipt
    except FileNotFoundError:
        return ""
    except (OSError, RuntimeError, ValueError) as exc:
        logging.error("AcFun 回执同步失败，保留源文件: %s", exc)
    return ""


def _pipeline_recorded_at(basename):
    match = re.search(r"_(\d{8})_(\d{6})\.mp4$", basename)
    if not match:
        return ""
    return "%s-%s-%sT%s:%s:%sZ" % (
        match.group(1)[:4], match.group(1)[4:6], match.group(1)[6:8],
        match.group(2)[:2], match.group(2)[2:4], match.group(2)[4:6],
    )


def _write_pipeline_projection(video_files):
    """Publish a safe three-channel projection for the dashboard."""
    items = []
    tg_state = _tg_load_state()
    netdisk_store, _ = _netdisk_read_progress_store()
    for video_file in sorted(video_files, key=lambda path: (os.path.getmtime(path), path)):
        try:
            basename = os.path.basename(video_file)
            _sync_bilibili_receipt(video_file)
            _sync_acfun_receipt(video_file)
            successful = _successful_targets(video_file)
            failed = _failed_targets(video_file)
            bilibili_status = "success" if "bilibili" in successful else _uploader_intent_status(video_file, "bilibili")
            if not bilibili_status:
                bilibili_status = "blocked" if "bilibili" in failed else "pending"
            confirmed = _confirmed_delivery_channels(video_file)
            expected = _expected_targets(video_file) or set()
            selected = _required_delete_channels(expected)
            clouds = (selected or set()) & {"teldrive_openlist", "google_drive"}
            required_complete = bool(selected) and (selected - clouds).issubset(confirmed)
            optional_cloud_expected = bool(clouds)
            cloud_complete = bool(clouds) and clouds.issubset(confirmed)
            all_channels_complete = bool(selected) and selected.issubset(confirmed)
            source_delivery, _fingerprint, source_corrupt = _source_delivery_state(video_file)
            cloud_waived = bool(not source_corrupt and source_delivery.get("optional_cloud_waived"))

            tg_source = {}
            try:
                tg_source = tg_state.get("sources", {}).get(_tg_source_fingerprint(video_file), {})
            except OSError:
                pass
            segments = tg_source.get("segments", {}) if isinstance(tg_source, dict) else {}
            done_parts = sum(1 for value in segments.values() if isinstance(value, dict) and value.get("status") == "done")
            part_bytes = int(tg_source.get("part_bytes") or _TG_V1_FALLBACK_PART_BYTES) if isinstance(tg_source, dict) else _TG_V1_FALLBACK_PART_BYTES
            total_parts = max(1, (os.path.getsize(video_file) + part_bytes - 1) // part_bytes)
            if "tg" not in expected:
                tg_status = "disabled"
            elif isinstance(tg_source, dict) and tg_source.get("upload_blocked"):
                tg_status = "blocked"
            elif "telegram" in confirmed:
                tg_status = "success"
            elif done_parts >= total_parts and tg_source.get("completed_at"):
                tg_status = "unknown"
            elif done_parts:
                tg_status = "uploading"
            else:
                tg_status = "not_started"

            netdisk_source = {}
            try:
                netdisk_source = netdisk_store.get("sources", {}).get(_netdisk_source_fingerprint(video_file), {})
            except OSError:
                pass
            parts = netdisk_source.get("parts", {}) if isinstance(netdisk_source, dict) else {}
            netdisk_done = sum(1 for value in parts.values() if isinstance(value, dict) and value.get("status") == "done")
            netdisk_chunk = int(netdisk_source.get("chunk_size") or NETDISK_DEFAULT_CHUNK_BYTES) if isinstance(netdisk_source, dict) else NETDISK_DEFAULT_CHUNK_BYTES
            netdisk_total = max(1, (os.path.getsize(video_file) + netdisk_chunk - 1) // netdisk_chunk)
            if isinstance(netdisk_source, dict) and netdisk_source.get("blocked"):
                netdisk_status = "blocked"
            elif "teldrive_openlist" in confirmed:
                netdisk_status = "success"
            elif netdisk_done:
                netdisk_status = "uploading"
            else:
                netdisk_status = "not_started"

            if not selected:
                current_stage = "blocked"
                blocked_channel = ""
            elif "bilibili" in expected and bilibili_status == "blocked":
                current_stage = "blocked"
                blocked_channel = "bilibili"
            elif "bilibili" in expected and bilibili_status != "success":
                current_stage = "bilibili"
                blocked_channel = ""
            elif "tg" in expected and tg_status == "blocked":
                current_stage = "blocked"
                blocked_channel = "telegram"
            elif "tg" in expected and tg_status != "success":
                current_stage = "telegram"
                blocked_channel = ""
            elif not required_complete:
                current_stage = "blocked"
                blocked_channel = ""
            elif cloud_waived and not all_channels_complete:
                current_stage = "optional_cloud_waived"
                blocked_channel = ""
            elif not all_channels_complete:
                current_stage = "required_complete"
                blocked_channel = ""
            else:
                current_stage = "complete"
                blocked_channel = ""

            if cloud_complete:
                cloud_status = "success"
            elif not optional_cloud_expected:
                cloud_status = "not_started"
            elif netdisk_status == "blocked":
                cloud_status = "blocked"
            elif netdisk_done:
                cloud_status = "uploading"
            else:
                cloud_status = "pending"

            items.append({
                "file_name": basename,
                "recorded_at": _pipeline_recorded_at(basename),
                "current_stage": current_stage,
                "blocked_channel": blocked_channel,
                "required_channels_complete": required_complete,
                "all_channels_complete": all_channels_complete,
                "optional_cloud_waived": cloud_waived,
                "bilibili": {"status": bilibili_status, "error_code": _pipeline_error_code("bilibili" if bilibili_status == "blocked" else "")},
                "telegram": {"status": tg_status, "completed_parts": done_parts, "total_parts": total_parts, "error_code": _pipeline_error_code(tg_source.get("reason") if isinstance(tg_source, dict) else "")},
                "cloud": {"status": cloud_status, "completed_parts": netdisk_done, "total_parts": netdisk_total, "finalized": cloud_complete},
                "openlist": {"status": netdisk_status, "completed_parts": netdisk_done, "total_parts": netdisk_total, "finalized": netdisk_status == "success", "error_code": _pipeline_error_code(netdisk_source.get("last_error") if isinstance(netdisk_source, dict) else "")},
            })
        except OSError:
            continue
    payload = {"version": 1, "updated_at": int(time.time()), "items": items}
    path = os.path.join(BASE_DIR, PIPELINE_PROGRESS_BASENAME)
    temp_path = path + ".tmp"
    try:
        with open(temp_path, "w", encoding="utf-8") as handle:
            json.dump(payload, handle, ensure_ascii=False, sort_keys=True, indent=2)
            handle.write("\n")
            handle.flush()
            os.fsync(handle.fileno())
        os.chmod(temp_path, 0o600)
        os.replace(temp_path, path)
    except OSError as exc:
        logging.warning("写入Showroom三渠道状态失败: %s", exc)
        try:
            os.remove(temp_path)
        except OSError:
            pass


def netdisk_config():
    """Netdisk (teldrive) settings from config.json."""
    config = _load_config()
    return (config.get("netdisk") or {}) if config else {}


class NetdiskError(RuntimeError):
    """An upload error with enough context for safe retry decisions."""

    def __init__(self, kind, message, status=None, part_no=None, retryable=True):
        super().__init__(message)
        self.kind = kind
        self.status = status
        self.part_no = part_no
        self.retryable = retryable


def netdisk_runtime_config(cfg):
    """Return bounded Teldrive settings with the storage channel pinned."""
    cfg = cfg if isinstance(cfg, dict) else {}
    try:
        requested_chunk = int(cfg.get("chunk_size", NETDISK_DEFAULT_CHUNK_BYTES))
    except (TypeError, ValueError):
        requested_chunk = NETDISK_DEFAULT_CHUNK_BYTES
    if requested_chunk <= 0:
        requested_chunk = NETDISK_DEFAULT_CHUNK_BYTES
    chunk_size = min(requested_chunk, NETDISK_DEFAULT_CHUNK_BYTES)
    if chunk_size < NETDISK_FALLBACK_CHUNK_BYTES:
        chunk_size = NETDISK_FALLBACK_CHUNK_BYTES

    configured_channel = cfg.get("channel_id")
    if configured_channel not in (None, "", NETDISK_CHANNEL_ID, str(NETDISK_CHANNEL_ID)):
        logging.warning(
            "忽略网盘配置中的其他 channel_id=%s，固定使用 %s (%s)",
            configured_channel,
            NETDISK_CHANNEL_ID,
            NETDISK_CHANNEL_NAME,
        )
    try:
        max_failures = int(cfg.get("max_failures", NETDISK_MAX_FAILURES))
    except (TypeError, ValueError):
        max_failures = NETDISK_MAX_FAILURES
    if max_failures <= 0:
        max_failures = NETDISK_MAX_FAILURES
    configured_backoff = cfg.get("retry_backoff_seconds")
    if isinstance(configured_backoff, (list, tuple)) and len(configured_backoff) >= 1:
        try:
            parsed_backoff = tuple(int(value) for value in configured_backoff)
        except (TypeError, ValueError):
            parsed_backoff = NETDISK_DEFAULT_BACKOFF_SECONDS
        if not parsed_backoff or any(value <= 0 for value in parsed_backoff):
            parsed_backoff = NETDISK_DEFAULT_BACKOFF_SECONDS
    else:
        parsed_backoff = NETDISK_DEFAULT_BACKOFF_SECONDS
    return {
        "api_base": cfg.get("api_base", "http://127.0.0.1:8080"),
        "base_folder": cfg.get("base_folder", "录播"),
        "chunk_size": chunk_size,
        "fallback_chunk_size": NETDISK_FALLBACK_CHUNK_BYTES,
        "channel_id": NETDISK_CHANNEL_ID,
        "channel_name": NETDISK_CHANNEL_NAME,
        "max_failures": max_failures,
        "backoff_seconds": parsed_backoff,
    }


def _netdisk_progress_path():
    return os.path.join(BASE_DIR, NETDISK_PROGRESS_BASENAME)


def _netdisk_read_progress_store():
    """Read the versioned progress map without discarding a corrupt file."""
    path = _netdisk_progress_path()
    try:
        with open(path, "r", encoding="utf-8") as f:
            raw = json.load(f)
    except FileNotFoundError:
        return {"version": 1, "sources": {}}, False
    except Exception as exc:
        logging.error("读取网盘进度文件失败，将保留损坏文件并重建: %s: %s", path, exc)
        return {"version": 1, "sources": {}}, True

    if isinstance(raw, dict) and raw.get("version") == 1 and isinstance(raw.get("sources"), dict):
        return {"version": 1, "sources": raw["sources"]}, False
    # A single-source v1 object is accepted so an interrupted first migration
    # does not make the file unusable.
    if isinstance(raw, dict) and raw.get("source_fingerprint"):
        return {"version": 1, "sources": {raw["source_fingerprint"]: raw}}, False
    logging.error("网盘进度文件格式无效，将保留原文件并重建: %s", path)
    return {"version": 1, "sources": {}}, True


def _netdisk_load_state(source_fingerprint):
    store, _ = _netdisk_read_progress_store()
    state = store.get("sources", {}).get(source_fingerprint)
    return state if isinstance(state, dict) else {}


def _netdisk_backup_corrupt_progress(path):
    if not os.path.exists(path):
        return
    base = path + ".corrupt"
    candidate = base
    for index in range(100):
        if not os.path.exists(candidate):
            try:
                shutil.copy2(path, candidate)
                logging.warning("已保留损坏网盘进度文件: %s", candidate)
            except OSError as exc:
                logging.error("保留损坏网盘进度文件失败: %s", exc)
            return
        candidate = "%s.%d" % (base, index + 1)


def _netdisk_save_state(state):
    """Atomically persist one source entry and fsync the replacement."""
    if not isinstance(state, dict) or not state.get("source_fingerprint"):
        raise NetdiskError("state", "网盘进度缺少 source_fingerprint", retryable=False)
    path = _netdisk_progress_path()
    directory = os.path.dirname(path) or "."
    try:
        os.makedirs(directory, exist_ok=True)
        store, corrupt = _netdisk_read_progress_store()
        if corrupt:
            _netdisk_backup_corrupt_progress(path)
            store = {"version": 1, "sources": {}}
        store.setdefault("sources", {})[state["source_fingerprint"]] = state
        fd, temp_path = tempfile.mkstemp(
            prefix=".%s." % NETDISK_PROGRESS_BASENAME,
            suffix=".tmp",
            dir=directory,
        )
        try:
            with os.fdopen(fd, "w", encoding="utf-8") as f:
                json.dump(store, f, ensure_ascii=False, sort_keys=True, indent=2)
                f.write("\n")
                f.flush()
                os.fsync(f.fileno())
            try:
                os.chmod(temp_path, 0o600)
            except OSError:
                pass
            os.replace(temp_path, path)
        finally:
            try:
                if os.path.exists(temp_path):
                    os.remove(temp_path)
            except OSError:
                pass
    except NetdiskError:
        raise
    except OSError as exc:
        raise NetdiskError("state", "写入网盘进度失败: %s" % exc, retryable=False) from exc


def _unblock_expired_openlist_signature_failures():
    """Retry only blocked recordings whose source still exists and whose sole failure was an expired OpenList login token."""
    store, corrupt = _netdisk_read_progress_store()
    if corrupt:
        return 0

    changed = 0
    videos_dir = os.path.join(BASE_DIR, "videos")
    for state in store.get("sources", {}).values():
        if not isinstance(state, dict):
            continue
        if (
            state.get("blocked") is not True
            or state.get("last_error_kind") != "response"
            or state.get("last_error") != "OpenList 未返回文件签名"
        ):
            continue
        name = state.get("source_name")
        if not isinstance(name, str) or not name or os.path.basename(name) != name:
            continue
        if not os.path.isfile(os.path.join(videos_dir, name)):
            continue

        original = dict(state)
        state["blocked"] = False
        state["attempts"] = 0
        state["next_retry_at"] = 0
        state["last_error"] = ""
        state["last_error_kind"] = ""
        state["updated_at"] = int(time.time())
        try:
            _netdisk_save_state(state)
        except NetdiskError as exc:
            state.clear()
            state.update(original)
            logging.error("无法解锁过期 OpenList 签名失败状态，保留原状态: %s", exc)
            continue
        changed += 1
    return changed


def _netdisk_source_fingerprint(video_file):
    """Fingerprint source identity plus small boundary samples, not full bytes."""
    stat = os.stat(video_file)
    sample_size = min(stat.st_size, 1024 * 1024)
    with open(video_file, "rb") as f:
        first = f.read(sample_size)
        if stat.st_size > sample_size:
            f.seek(max(stat.st_size - sample_size, 0))
        last = f.read(sample_size)
    digest = hashlib.sha256()
    identity = {
        "name": os.path.basename(video_file),
        "size": stat.st_size,
        "mtime_ns": getattr(stat, "st_mtime_ns", int(stat.st_mtime * 1000000000)),
    }
    digest.update(json.dumps(identity, ensure_ascii=False, sort_keys=True).encode("utf-8"))
    digest.update(b"\0first\0")
    digest.update(first)
    digest.update(b"\0last\0")
    digest.update(last)
    return digest.hexdigest()


def _file_digest(video_file, algorithm="sha256"):
    path = os.path.realpath(video_file)
    before = os.stat(path)
    identity = (
        path,
        before.st_dev,
        before.st_ino,
        before.st_size,
        getattr(before, "st_mtime_ns", int(before.st_mtime * 1000000000)),
        getattr(before, "st_ctime_ns", int(before.st_ctime * 1000000000)),
        algorithm,
    )
    cache = getattr(_file_digest, "_identity_cache", None)
    if cache is None:
        cache = {}
        _file_digest._identity_cache = cache
    cached = cache.get(identity)
    if cached is not None:
        return cached

    digest = hashlib.new(algorithm)
    with open(path, "rb") as source:
        for block in iter(lambda: source.read(4 * 1024 * 1024), b""):
            digest.update(block)
    result = digest.hexdigest()
    try:
        after = os.stat(path)
    except OSError:
        return result
    after_identity = (
        path,
        after.st_dev,
        after.st_ino,
        after.st_size,
        getattr(after, "st_mtime_ns", int(after.st_mtime * 1000000000)),
        getattr(after, "st_ctime_ns", int(after.st_ctime * 1000000000)),
        algorithm,
    )
    if identity == after_identity:
        cache[identity] = result
        while len(cache) > 32:
            cache.pop(next(iter(cache)))
    return result


def _read_delivery_success_store():
    try:
        with open(DELIVERY_SUCCESS_PATH, "r", encoding="utf-8") as f:
            raw = json.load(f)
    except FileNotFoundError:
        return {"version": 1, "sources": {}}, False
    except Exception as exc:
        logging.error("读取交付成功状态失败，禁止据此删除源文件: %s", exc)
        return {"version": 1, "sources": {}}, True
    if isinstance(raw, dict) and raw.get("version") == 1 and isinstance(raw.get("sources"), dict):
        return raw, False
    logging.error("交付成功状态格式错误，禁止据此删除源文件")
    return {"version": 1, "sources": {}}, True


def _save_delivery_success_store(store):
    temporary = DELIVERY_SUCCESS_PATH + ".tmp"
    with open(temporary, "w", encoding="utf-8") as f:
        json.dump(store, f, ensure_ascii=False, sort_keys=True)
        f.flush()
        os.fsync(f.fileno())
    try:
        os.chmod(temporary, 0o600)
    except OSError:
        pass
    os.replace(temporary, DELIVERY_SUCCESS_PATH)
    if os.name != "nt":
        dir_fd = os.open(BASE_DIR, os.O_RDONLY)
        try:
            os.fsync(dir_fd)
        finally:
            os.close(dir_fd)


def _remove_verified_delivery(video_file, channel):
    """Revoke one cached source receipt before a failed task read can be retried."""
    fingerprint = _netdisk_source_fingerprint(video_file)
    store, corrupt = _read_delivery_success_store()
    if corrupt:
        raise RuntimeError("交付成功状态损坏，无法安全撤销旧回执")
    source = store.get("sources", {}).get(fingerprint)
    if not isinstance(source, dict):
        return
    channels = source.get("channels")
    if isinstance(channels, dict):
        channels.pop(channel, None)
    source.pop("delete_authorization", None)
    _save_delivery_success_store(store)


def _clear_gotobot_openlist_success_state(video_file, state, entry):
    """Make prior local completion unusable until the Go task is verified again."""
    entry.pop("receipt", None)
    entry.pop("receipt_identity", None)
    state["gotobot_openlist"] = entry
    state["finalize_status"] = "pending"
    state.pop("file_id", None)
    state.pop("remote_path", None)
    try:
        _remove_verified_delivery(video_file, "teldrive_openlist")
    except (OSError, RuntimeError, ValueError):
        logging.error("stale OpenList receipt could not be revoked; source retained")


def _record_verified_delivery(video_file, channel, **metadata):
    """Persist proof for the exact source before allowing the coordinator to delete it."""
    before = os.stat(video_file)
    fingerprint = _netdisk_source_fingerprint(video_file)
    source_sha256 = _file_digest(video_file, "sha256")
    after = os.stat(video_file)
    if (fingerprint != _netdisk_source_fingerprint(video_file)
            or before.st_size != after.st_size
            or before.st_mtime_ns != after.st_mtime_ns):
        raise RuntimeError("源文件在写入交付证明时发生变化")
    store, corrupt = _read_delivery_success_store()
    if corrupt:
        raise RuntimeError("交付成功状态损坏，拒绝覆盖")
    source = store["sources"].setdefault(fingerprint, {
        "source_name": os.path.basename(video_file),
        "source_size": after.st_size,
        "source_sha256": source_sha256,
        "channels": {},
    })
    if (source.get("source_name") != os.path.basename(video_file)
            or source.get("source_size") != after.st_size
            or source.get("source_sha256") != source_sha256):
        raise RuntimeError("交付成功状态与当前源文件不匹配")
    source.setdefault("channels", {})[channel] = {
        "verified_at": int(time.time()),
        **metadata,
    }
    _save_delivery_success_store(store)


def _confirmed_delivery_channels(video_file):
    try:
        before = os.stat(video_file)
        fingerprint = _netdisk_source_fingerprint(video_file)
        source_sha256 = _file_digest(video_file, "sha256")
        stat = os.stat(video_file)
        if (fingerprint != _netdisk_source_fingerprint(video_file)
                or before.st_size != stat.st_size
                or before.st_mtime_ns != stat.st_mtime_ns):
            return set()
    except OSError:
        return set()
    store, corrupt = _read_delivery_success_store()
    if corrupt:
        return set()
    receipt = store.get("sources", {}).get(fingerprint)
    if not isinstance(receipt, dict):
        return set()
    if (receipt.get("source_name") != os.path.basename(video_file)
            or receipt.get("source_size") != stat.st_size
            or receipt.get("source_sha256") != source_sha256):
        return set()
    channels = receipt.get("channels")
    if not isinstance(channels, dict):
        return set()
    confirmed = set()
    for name, proof in channels.items():
        if not isinstance(proof, dict) or not proof.get("verified_at"):
            continue
        if (name == "bilibili"
                and proof.get("source_sha256") == source_sha256
                and _bilibili_receipt_valid(proof)):
            confirmed.add(name)
        elif (name == "acfun"
                and proof.get("source_sha256") == source_sha256
                and str(proof.get("remote_receipt", "")).strip()):
            confirmed.add(name)
        elif (name == "telegram" and proof.get("size") == stat.st_size
                and type(proof.get("receipt_contract_version")) is int
                and proof["receipt_contract_version"] == 1):
            confirmed.add(name)
        elif (name == "teldrive_openlist"
                and proof.get("size") == stat.st_size
                and proof.get("file_id")
                and str(proof.get("remote_path", "")).strip()):
            if proof.get("backend") == "gotobot":
                remote_path = str(proof.get("remote_path") or "").strip()
                strength = proof.get("receipt_strength")
                remote_state = str(proof.get("remote_state") or "")
                strength_matches_state = (
                    (strength == "hash" and (remote_state == "verified" or remote_state.startswith("verified:hash")))
                    or (strength == "range_sample" and remote_state == "verified:range_sample")
                )
                if (proof.get("producer_id") == "showroom-openlist"
                        and bool(re.fullmatch(r"api-v1-[0-9]{8}-[0-9]{6}\.[0-9]{3}-[A-Za-z0-9_-]+", str(proof.get("task_id", ""))))
                        and str(proof.get("target_id", "")).strip()
                        and proof.get("source_sha256") == source_sha256
                        and proof.get("receipt_strength") in ("hash", "range_sample")
                        and strength_matches_state
                        and str(proof.get("receipt_verified_at", "")).strip()
                        and proof.get("file_id") == remote_path
                        and pathlib.PurePosixPath(remote_path).name == os.path.basename(video_file)):
                    confirmed.add(name)
            else:
                # Preserve the historical Teldrive/OpenList receipt contract.
                confirmed.add(name)
        elif name == "google_drive":
            expected_suffix = "Showroom录播/%s/%s" % (_room_key_from_file(video_file), os.path.basename(video_file))
            if (proof.get("size") == stat.st_size
                    and proof.get("md5") == _local_md5(video_file)
                    and str(proof.get("remote_path", "")).endswith(expected_suffix)):
                confirmed.add(name)
    return confirmed


def _required_delete_channels(expected):
    """Map selected targets to their exact source-bound receipt channels."""
    mapping = {
        "bilibili": "bilibili", "tg": "telegram", "acfun": "acfun",
        "netdisk": "teldrive_openlist", "google_drive": "google_drive",
    }
    if not isinstance(expected, (set, list, tuple)) or not expected:
        return None
    try:
        targets = set(expected)
    except TypeError:
        return None
    if not targets.issubset(mapping):
        return None
    return {mapping[target] for target in targets}



def _authorize_source_deletion(video_file, reason_code):
    """Persist a v4 authorization only after every selected target is verified."""
    try:
        fingerprint = _netdisk_source_fingerprint(video_file)
        source_sha256 = _file_digest(video_file, "sha256")
        expected = _expected_targets(video_file)
        required = _required_delete_channels(expected)
        if not required or not required.issubset(_confirmed_delivery_channels(video_file)):
            return False
        store, corrupt = _read_delivery_success_store()
        if corrupt:
            return False
        source = store.get("sources", {}).get(fingerprint)
        if not isinstance(source, dict):
            return False
        source["delete_authorization"] = {
            "policy_version": 4,
            "source_fingerprint": fingerprint,
            "source_sha256": source_sha256,
            "authorized_at": int(time.time()),
            "required_channels": sorted(required),
            "expected_targets": sorted(expected),
            "reason": "all_selected_targets_verified",
        }
        _save_delivery_success_store(store)
        return True
    except (OSError, RuntimeError, ValueError, TypeError) as exc:
        logging.error("Source delete authorization could not be saved; retained (%s)", type(exc).__name__)
        return False


def _delete_authorization_valid(video_file, fingerprint):
    store, corrupt = _read_delivery_success_store()
    if corrupt:
        return False
    source = store.get("sources", {}).get(fingerprint)
    if not isinstance(source, dict):
        return False
    authorization = source.get("delete_authorization")
    if not isinstance(authorization, dict):
        return False
    try:
        current_sha256 = _file_digest(video_file, "sha256")
        expected = _expected_targets(video_file)
        required = _required_delete_channels(expected)
    except (OSError, RuntimeError, ValueError, TypeError):
        return False
    if not required:
        return False
    if "tg" not in expected and not _telegram_tasks_released(video_file):
        return False
    if (authorization.get("policy_version") != 4
            or authorization.get("source_fingerprint") != fingerprint
            or authorization.get("source_sha256") != current_sha256
            or authorization.get("required_channels") != sorted(required)
            or authorization.get("expected_targets") != sorted(expected)):
        return False
    return required.issubset(_confirmed_delivery_channels(video_file))

def netdisk_upload_id(video_file):
    """Return a stable UUID for this exact source recording."""
    fingerprint = _netdisk_source_fingerprint(video_file)
    return str(uuid.uuid5(uuid.NAMESPACE_URL, "showroom-netdisk-v1:" + fingerprint))


def _netdisk_new_state(video_file, cfg, fingerprint, room, name, file_size, stat):
    runtime = netdisk_runtime_config(cfg)
    return {
        "version": 1,
        "source_fingerprint": fingerprint,
        "source_name": name,
        "source_size": file_size,
        "source_mtime_ns": getattr(stat, "st_mtime_ns", int(stat.st_mtime * 1000000000)),
        "upload_id": str(uuid.uuid5(uuid.NAMESPACE_URL, "showroom-netdisk-v1:" + fingerprint)),
        "base_folder": runtime["base_folder"],
        "room": room,
        "folder_id": None,
        "channel_id": runtime["channel_id"],
        "channel_name": runtime["channel_name"],
        "chunk_size": runtime["chunk_size"],
        "fallback_used": False,
        "parts": {},
        "attempts": 0,
        "next_retry_at": 0,
        "last_error": "",
        "last_error_kind": "",
        "blocked": False,
        "finalize_status": "pending",
        "file_id": None,
        "updated_at": int(time.time()),
        "backend": "legacy",
        "gotobot_openlist": {},
    }


def _netdisk_prepare_state(video_file, cfg, room, name, file_size):
    stat = os.stat(video_file)
    fingerprint = _netdisk_source_fingerprint(video_file)
    state = _netdisk_load_state(fingerprint)
    expected_upload_id = str(uuid.uuid5(uuid.NAMESPACE_URL, "showroom-netdisk-v1:" + fingerprint))
    if (
        not state
        or state.get("version") != 1
        or state.get("upload_id") != expected_upload_id
        or state.get("source_size") != file_size
    ):
        state = _netdisk_new_state(video_file, cfg, fingerprint, room, name, file_size, stat)
    else:
        state["source_name"] = name
        state["source_size"] = file_size
        state["source_mtime_ns"] = getattr(stat, "st_mtime_ns", int(stat.st_mtime * 1000000000))
        state["base_folder"] = netdisk_runtime_config(cfg)["base_folder"]
        state["room"] = room
        state["channel_id"] = NETDISK_CHANNEL_ID
        state["channel_name"] = NETDISK_CHANNEL_NAME
        parts = state.get("parts") if isinstance(state.get("parts"), dict) else {}
        state["parts"] = parts
        if not any(isinstance(item, dict) and item.get("status") == "done" for item in parts.values()):
            if state.get("fallback_used"):
                state["chunk_size"] = netdisk_runtime_config(cfg)["fallback_chunk_size"]
            else:
                state["chunk_size"] = netdisk_runtime_config(cfg)["chunk_size"]
    state["updated_at"] = int(time.time())
    return state


def _netdisk_effective_backend(configured_backend, state):
    """Keep old partial uploads on legacy; never switch an accepted Go intent back."""
    configured = str(configured_backend or "legacy").strip().lower()
    if configured not in ("legacy", "gotobot"):
        raise ValueError("invalid netdisk backend")
    backend = str(state.get("backend") or "legacy")
    if backend not in ("legacy", "gotobot"):
        raise ValueError("invalid saved netdisk backend")
    if backend == "gotobot":
        return "gotobot"
    legacy_progress = (
        any(isinstance(item, dict) and item.get("status") == "done"
            for item in (state.get("parts") or {}).values())
        or int(state.get("attempts") or 0) > 0
        or state.get("finalize_status") == "done"
    )
    return "legacy" if legacy_progress else configured


def _record_netdisk(video_file, status, error, uploader="teldrive"):
    """Write a netdisk terminal state so delete coordination can settle it."""
    entry = {
        "timestamp": time.strftime("%Y-%m-%dT%H:%M:%S", time.gmtime()),
        "uploader": uploader,
        "target": "netdisk",
        "status": status,
        "file_path": video_file,
        "file_size": os.path.getsize(video_file) if os.path.exists(video_file) else 0,
        "error": error,
    }
    log_path = SUCCESS_LOG if status == "success" else FAILURE_LOG
    try:
        with open(log_path, "a", encoding="utf-8") as f:
            f.write(json.dumps(entry, ensure_ascii=False) + chr(10))
            f.flush()
            os.fsync(f.fileno())
    except OSError as exc:
        logging.error(f"记录网盘上传结果失败: {exc}")


NETDISK_CONFIG_TOML = '/opt/teldrive/config.toml'


def _netdisk_jwt_secret():
    try:
        with open(NETDISK_CONFIG_TOML, 'r', encoding='utf-8') as f:
            content = f.read()
        m = re.search(r'^\s*secret\s*=\s*(\S+)', content, re.M)
        if m:
            return re.sub(r'[^0-9a-fA-F]', '', m.group(1))
    except OSError as exc:
        logging.warning('read %s failed: %s', NETDISK_CONFIG_TOML, exc)
    return None


def _netdisk_token(cfg):
    secret = _netdisk_jwt_secret()
    if not secret:
        return None
    now = int(time.time())
    header = {'alg': 'HS256', 'typ': 'JWT'}
    payload = {
        'sub': str(cfg.get('user_id', '')),
        'exp': now + 15552000,
        'iat': now,
        'name': cfg.get('user_display_name', ''),
        'userName': cfg.get('user_name', ''),
        'isPremium': False,
        'hash': cfg.get('session_hash', ''),
    }
    if not payload['sub'] or not payload['hash'] or not payload['userName']:
        return None

    def _b64(obj):
        return base64.urlsafe_b64encode(json.dumps(obj, separators=(',', ':')).encode()).rstrip(b'=').decode()

    header_b64 = _b64(header)
    payload_b64 = _b64(payload)
    sig = base64.urlsafe_b64encode(hmac.new(secret.encode(), (header_b64 + '.' + payload_b64).encode(), hashlib.sha256).digest()).rstrip(b'=').decode()
    return header_b64 + '.' + payload_b64 + '.' + sig


def _netdisk_req(cfg, token, method, path, data=None, headers=None, timeout=1800):
    url = cfg.get('api_base', 'http://127.0.0.1:8080').rstrip('/') + path
    h = {'Authorization': 'Bearer ' + token} if token else {}
    if headers:
        h.update(headers)
    req = urllib.request.Request(url, data=data, method=method, headers=h)
    try:
        resp = urllib.request.urlopen(req, timeout=timeout)
        return resp.status, resp.read()
    except urllib.error.HTTPError as e:
        return e.code, e.read()
    except (TimeoutError, socket.timeout) as exc:
        raise NetdiskError("timeout", "网盘请求超时: %s" % exc) from exc
    except urllib.error.URLError as exc:
        reason = getattr(exc, "reason", exc)
        reason_text = str(reason)
        kind = "timeout" if "timed out" in reason_text.lower() or "timeout" in reason_text.lower() else "transport"
        raise NetdiskError("%s" % kind, "网盘网络请求失败: %s" % reason_text) from exc
    except OSError as exc:
        raise NetdiskError("transport", "网盘网络请求失败: %s" % exc) from exc


def _openlist_token(cfg):
    path = str(cfg.get("openlist_token_file") or os.path.join(BASE_DIR, OPENLIST_TOKEN_BASENAME))
    try:
        with open(path, "r", encoding="utf-8") as handle:
            token = handle.read().strip()
    except FileNotFoundError:
        return None
    except OSError as exc:
        logging.warning("读取 OpenList token 文件失败: %s", exc)
        return None
    return token or None


def _openlist_req(cfg, token, method, path, data=None, headers=None, timeout=1800, authenticate=True, max_bytes=None):
    base = str(cfg.get("openlist_api_base") or "http://127.0.0.1:5244").rstrip("/")
    url = path if path.startswith(("http://", "https://")) else base + path
    request_headers = {}
    if authenticate and token:
        # OpenList expects the raw JWT in Authorization. It does not accept
        # the Teldrive-style `Bearer <token>` prefix here.
        request_headers["Authorization"] = token
    if headers:
        request_headers.update(headers)
    req = urllib.request.Request(url, data=data, method=method, headers=request_headers)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            if max_bytes is not None:
                body = resp.read(max_bytes + 1)
                if len(body) > max_bytes:
                    raise NetdiskError("response", "OpenList 响应超出大小限制", retryable=True)
            else:
                body = resp.read()
            return resp.status, body, dict(resp.headers)
    except urllib.error.HTTPError as exc:
        body = exc.read(65536) if max_bytes is not None else exc.read()
        return exc.code, body, dict(exc.headers)
    except (TimeoutError, socket.timeout) as exc:
        raise NetdiskError("timeout", "OpenList 请求超时: %s" % exc) from exc
    except urllib.error.URLError as exc:
        reason = getattr(exc, "reason", exc)
        reason_text = str(reason)
        kind = "timeout" if "timed out" in reason_text.lower() or "timeout" in reason_text.lower() else "transport"
        raise NetdiskError("%s" % kind, "OpenList 网络请求失败: %s" % reason_text) from exc
    except OSError as exc:
        raise NetdiskError("transport", "OpenList 网络请求失败: %s" % exc) from exc


def _openlist_header_ci(headers, key):
    if not isinstance(headers, dict):
        return ""
    target = key.lower()
    for k, v in headers.items():
        if str(k).lower() == target:
            return str(v)
    return ""


def _openlist_verify_range(cfg, base_name, room, name, file_size, local_file=None):
    """Verify OpenList metadata, signed URL, bounded Range response, and sample bytes.

    Note: bounded byte-range sampling verifies remote readability and prefix byte
    match without downloading gigabytes; it is not a full-file hash check.
    """
    token = _openlist_token(cfg)
    if not token:
        raise NetdiskError("auth", "OpenList 凭据缺失", retryable=True)
    mount_path = str(cfg.get("openlist_mount_path") or OPENLIST_DEFAULT_MOUNT_PATH).strip()
    if not mount_path.startswith("/"):
        mount_path = "/" + mount_path
    mount_path = mount_path.rstrip("/")
    file_path = "%s/%s/%s/%s" % (mount_path, base_name.strip("/"), room.strip("/"), name)
    parent_path = file_path.rsplit("/", 1)[0]
    settle_deadline = time.monotonic() + OPENLIST_INITIAL_SETTLE_SECONDS
    while not _openlist_find_entry(cfg, token, parent_path, name, file_size):
        remaining = settle_deadline - time.monotonic()
        if remaining <= 0:
            raise NetdiskError("not_found", "OpenList 目录中未找到目标文件", retryable=True)
        time.sleep(min(OPENLIST_SETTLE_POLL_SECONDS, remaining))

    return _openlist_verify_file(cfg, token, file_path, name, file_size, local_file)


def _openlist_find_entry(cfg, token, parent_path, name, file_size):
    """Refresh once per scan, then page through the same directory snapshot."""
    page_size = 100
    previous = None
    for page in range(1, 101):
        refresh_payload = json.dumps({
            "path": parent_path, "password": "", "page": page,
            "per_page": page_size, "refresh": page == 1,
        }).encode()
        status, body, _ = _openlist_req(
            cfg,
            token,
            "POST",
            "/api/fs/list",
            data=refresh_payload,
            headers={"Content-Type": "application/json"},
            timeout=120,
            max_bytes=4 * 1024 * 1024,
        )
        if status != 200:
            raise _netdisk_status_error(status, body, "OpenList 目录刷新")
        refresh_result = _netdisk_json(body, "OpenList 目录刷新")
        _openlist_check_api_code(refresh_result, "OpenList 目录刷新")
        list_data = refresh_result.get("data") if isinstance(refresh_result, dict) else None
        list_content = list_data.get("content") if isinstance(list_data, dict) else None
        if not isinstance(list_content, list) or not list_content:
            return False
        matched_entry = next(
            (item for item in list_content if isinstance(item, dict) and item.get("name") == name),
            None,
        )
        if matched_entry is not None:
            entry_size = matched_entry.get("size")
            if entry_size is not None and int(entry_size) != int(file_size):
                raise NetdiskError("response", "OpenList 目录文件大小不匹配", retryable=True)
            return True
        if previous == list_content:
            raise NetdiskError("response", "OpenList 目录分页重复", retryable=True)
        total = list_data.get("total")
        if isinstance(total, int) and page * page_size >= total:
            return False
        if total is None and len(list_content) < page_size:
            return False
        previous = list_content
    raise NetdiskError("response", "OpenList 目录分页超出扫描上限", retryable=True)


def _openlist_verify_file(cfg, token, file_path, name, file_size, local_file):

    get_payload = json.dumps({"path": file_path, "password": ""}).encode()
    status, body, _ = _openlist_req(
        cfg,
        token,
        "POST",
        "/api/fs/get",
        data=get_payload,
        headers={"Content-Type": "application/json"},
        timeout=120,
        max_bytes=1024 * 1024,
    )
    if status != 200:
        raise _netdisk_status_error(status, body, "OpenList 文件列表")
    payload = _netdisk_json(body, "OpenList 文件列表")
    _openlist_check_api_code(payload, "OpenList 文件签名")
    data = payload.get("data") if isinstance(payload, dict) else None
    if not isinstance(data, dict):
        raise NetdiskError("response", "OpenList 返回缺少文件信息", retryable=True)
    remote_name = data.get("name")
    if remote_name is not None and str(remote_name) != name:
        raise NetdiskError("response", "OpenList 远端文件名不匹配", retryable=True)
    remote_path = data.get("path")
    if remote_path is not None and str(remote_path) not in (file_path, "/" + file_path.lstrip("/")):
        raise NetdiskError("response", "OpenList 远端路径不匹配", retryable=True)
    remote_size = data.get("size")
    if remote_size is not None and int(remote_size) != int(file_size):
        raise NetdiskError("response", "OpenList 远端文件大小不匹配", retryable=True)
    sign = data.get("sign")
    if not sign:
        raise NetdiskError("response", "OpenList 未返回文件签名", retryable=True)

    range_end = min(1023, file_size - 1)
    if range_end < 0:
        raise NetdiskError("response", "OpenList 文件大小无效", retryable=False)
    sample_len = range_end + 1
    signed_url = str(cfg.get("openlist_api_base") or "http://127.0.0.1:5244").rstrip("/")
    signed_url += urllib.parse.quote("/d" + file_path, safe="/")
    signed_url += "?sign=" + urllib.parse.quote(str(sign), safe="")
    status, range_body, range_headers = _openlist_req(
        cfg,
        None,
        "GET",
        signed_url,
        headers={"Range": "bytes=0-%d" % range_end},
        timeout=180,
        authenticate=False,
        max_bytes=sample_len,
    )
    if status != 206:
        raise _netdisk_status_error(status, range_body, "OpenList Range 读取")
    content_range = _openlist_header_ci(range_headers, "Content-Range")
    expected_range = "bytes 0-%d/%d" % (range_end, file_size)
    if content_range != expected_range or len(range_body) != sample_len:
        raise NetdiskError("response", "OpenList Range 校验不匹配", retryable=True)
    if local_file:
        with open(local_file, "rb") as handle:
            local_sample = handle.read(sample_len)
        if local_sample != range_body:
            raise NetdiskError("response", "OpenList 抽样字节与本地文件不匹配", retryable=True)
    return {
        "remote_path": file_path,
        "size": int(file_size),
        "sample_verified_bytes": sample_len,
        "verification_mode": "openlist_range_sample",
    }


def _safe_netdisk_operation(operation):
    head = str(operation).split(" ", 1)[0]
    return head if re.fullmatch(r"[A-Za-z][A-Za-z0-9_-]{0,39}", head) else "netdisk"


def _openlist_check_api_code(payload, operation):
    """Treat OpenList's JSON code as authoritative even when HTTP status is 200."""
    operation = _safe_netdisk_operation(operation)
    if not isinstance(payload, dict) or "code" not in payload:
        raise NetdiskError("response", "%s 返回缺少 OpenList code" % operation, retryable=True)
    try:
        code = int(payload.get("code"))
    except (TypeError, ValueError):
        raise NetdiskError("response", "%s 返回无效 OpenList code" % operation, retryable=True) from None
    if code == 200:
        return

    message = str(payload.get("message") or "")[:300]
    lower_message = message.lower()
    if code in (401, 403):
        kind = "auth"
    elif code == 404 or "object not found" in lower_message:
        kind = "not_found"
    elif code in (408, 429):
        kind = "http_retryable"
    elif code >= 500:
        kind = "http_5xx"
    else:
        kind = "http"
    raise NetdiskError(
        kind,
        "%s OpenList code=%d kind=%s" % (operation, code, kind),
        status=code,
        retryable=True,
    )



def _netdisk_status_error(status, body, operation, part_no=None):
    operation = _safe_netdisk_operation(operation)
    try:
        status = int(status)
    except (TypeError, ValueError):
        status = 0
    if status in (401, 403):
        kind = "auth"
    elif status == 404:
        kind = "not_found"
    elif status >= 500:
        kind = "http_5xx"
    elif status in (408, 429):
        kind = "http_retryable"
    else:
        kind = "http"
    return NetdiskError(kind, "%s HTTP code=%s kind=%s" % (operation, status, kind),
                       status=status, part_no=part_no)



def _netdisk_json(body, operation):
    try:
        if isinstance(body, (dict, list)):
            return body
        if isinstance(body, bytes):
            body = body.decode("utf-8")
        return json.loads(body)
    except (TypeError, ValueError, UnicodeDecodeError):
        raise NetdiskError("response", "%s invalid_json kind=response" % _safe_netdisk_operation(operation),
                          retryable=True) from None


def _netdisk_items(payload, operation):
    if isinstance(payload, list):
        return payload
    if isinstance(payload, dict):
        for key in ("items", "data", "parts", "uploads"):
            value = payload.get(key)
            if isinstance(value, list):
                return value
            if isinstance(value, dict):
                try:
                    return _netdisk_items(value, operation)
                except NetdiskError:
                    pass
        if any(key in payload for key in ("partNo", "part_no", "partId", "part_id")):
            return [payload]
    raise NetdiskError("response", "%s 返回缺少列表" % operation, retryable=True)


def _netdisk_list(cfg, token, folder_path):
    quoted = urllib.parse.quote(folder_path)
    entries = []
    limit = 500
    for page in range(1, 101):
        url = f"/api/files?limit={limit}&page={page}&path={quoted}"
        st, body = _netdisk_req(cfg, token, 'GET', url)
        if st != 200:
            raise _netdisk_status_error(st, body, "list %s" % folder_path)
        payload = _netdisk_json(body, "list %s" % folder_path)
        batch = _netdisk_items(payload, "list %s" % folder_path)
        if entries and batch == entries[-limit:]:
            raise NetdiskError("response", "Teldrive 目录分页重复", retryable=True)
        entries.extend(batch)
        if len(batch) < limit:
            return entries
    raise NetdiskError("response", "Teldrive 目录分页超出扫描上限", retryable=True)


def _netdisk_find_file(cfg, token, base_name, room, folder_id, name, file_size):
    """Return an exact visible file, or None when it is genuinely absent."""
    runtime = netdisk_runtime_config(cfg)
    for item in _netdisk_list(cfg, token, '/' + base_name + '/' + room):
        if not isinstance(item, dict):
            continue
        item_channel = item.get("channelId", item.get("channel_id"))
        if item_channel not in (None, "") and str(item_channel) != str(runtime["channel_id"]):
            continue
        try:
            item_size = int(item.get('size', -1))
        except (TypeError, ValueError):
            continue
        if (
            item.get('type') == 'file'
            and str(item.get('parentId')) == str(folder_id)
            and item.get('name') == name
            and item_size == file_size
        ):
            return item
    return None


def _netdisk_has_file(cfg, token, base_name, room, folder_id, name, file_size):
    """Return True only for a visible, complete destination object."""
    return _netdisk_find_file(cfg, token, base_name, room, folder_id, name, file_size) is not None


def _netdisk_folder_id(cfg, token, base_name, room):
    st, body = _netdisk_req(
        cfg,
        token,
        'POST',
        '/api/files/mkdir',
        json.dumps({'path': '/' + base_name + '/' + room}).encode(),
        {'Content-Type': 'application/json'},
    )
    # Teldrive/OpenList commonly returns 204 for a successful MKCOL/mkdir
    # with no response body. Treat it like the JSON-bearing success codes.
    if st not in (200, 201, 204, 409):
        raise _netdisk_status_error(st, body, "mkdir %s/%s" % (base_name, room))
    try:
        items = _netdisk_list(cfg, token, '/' + base_name)
    except NetdiskError as exc:
        if exc.kind == "not_found":
            raise NetdiskError(
                "directory_missing",
                "网盘目录不存在: /%s" % base_name,
                status=exc.status,
            ) from exc
        raise
    for item in items:
        if isinstance(item, dict) and item.get('name') == room and item.get('type') == 'folder':
            return item.get('id')
    return None


class _SlicedFile:
    def __init__(self, fh, length):
        self._fh = fh
        self._remaining = length

    def read(self, size=-1):
        if self._remaining <= 0:
            return b''
        if size is None or size < 0 or size > self._remaining:
            size = self._remaining
        chunk = self._fh.read(size)
        self._remaining -= len(chunk)
        return chunk

    def __len__(self):
        return self._remaining


def _netdisk_upload_rows(cfg, token, upload_id):
    st, body = _netdisk_req(cfg, token, 'GET', '/api/uploads/' + upload_id)
    if st == 404:
        return []
    if st != 200:
        raise _netdisk_status_error(st, body, "query upload %s" % upload_id)
    payload = _netdisk_json(body, "query upload %s" % upload_id)
    raw_rows = _netdisk_items(payload, "query upload %s" % upload_id)
    rows = []
    for raw in raw_rows:
        if not isinstance(raw, dict):
            raise NetdiskError("response", "上传状态包含非对象分片", retryable=True)
        part_no = raw.get("partNo", raw.get("part_no"))
        part_id = raw.get("partId", raw.get("part_id", raw.get("id")))
        part_size = raw.get("size")
        try:
            part_no = int(part_no)
            part_size = int(part_size)
        except (TypeError, ValueError) as exc:
            raise NetdiskError("response", "上传状态分片字段无效", retryable=True) from exc
        if part_no <= 0 or part_id in (None, "") or part_size < 0:
            raise NetdiskError("response", "上传状态分片字段无效", retryable=True)
        rows.append({"part_no": part_no, "part_id": part_id, "size": part_size})
    return rows


def _netdisk_expected_part_size(file_size, chunk_size, part_no):
    offset = (part_no - 1) * chunk_size
    if offset >= file_size:
        return 0
    return min(chunk_size, file_size - offset)


def _netdisk_reconcile_server_parts(state, rows, file_size, chunk_size):
    parts = state.setdefault("parts", {})
    total_parts = (file_size + chunk_size - 1) // chunk_size
    server_by_no = {}
    for row in rows:
        part_no = row["part_no"]
        expected = _netdisk_expected_part_size(file_size, chunk_size, part_no)
        if part_no > total_parts or expected <= 0 or row["size"] != expected:
            raise NetdiskError(
                "response",
                "服务端分片大小不匹配: part %s expected %s got %s"
                % (part_no, expected, row["size"]),
                part_no=part_no,
                retryable=False,
            )
        if part_no in server_by_no and server_by_no[part_no] != row["part_id"]:
            raise NetdiskError("response", "服务端同一 part 存在不同消息 ID", part_no=part_no, retryable=False)
        server_by_no[part_no] = row

    # The service is the source of truth. Local done markers not returned by
    # GET are demoted and will be uploaded again with the same upload_id.
    for key, saved in list(parts.items()):
        if not isinstance(saved, dict) or saved.get("status") != "done":
            continue
        try:
            part_no = int(key)
        except (TypeError, ValueError):
            saved["status"] = "pending"
            continue
        if part_no not in server_by_no:
            saved["status"] = "pending"
            saved.pop("part_id", None)

    for part_no, row in server_by_no.items():
        parts[str(part_no)] = {
            "status": "done",
            "part_no": part_no,
            "part_id": row["part_id"],
            "size": row["size"],
            "confirmed_at": int(time.time()),
        }
    return server_by_no


def _netdisk_ack_row(body, part_no, expected_size):
    payload = _netdisk_json(body, "上传 part %s" % part_no)
    if isinstance(payload, dict) and isinstance(payload.get("data"), dict):
        payload = payload["data"]
    if not isinstance(payload, dict):
        raise NetdiskError("response", "上传 part %s 返回格式无效" % part_no, part_no=part_no)
    part_id = payload.get("partId", payload.get("part_id", payload.get("id")))
    try:
        part_size = int(payload.get("size"))
    except (TypeError, ValueError) as exc:
        raise NetdiskError("response", "上传 part %s 未返回有效大小" % part_no, part_no=part_no) from exc
    if part_id in (None, "") or part_size != expected_size:
        raise NetdiskError(
            "response",
            "上传 part %s acknowledgement mismatch" % part_no,
            part_no=part_no,
        )
    return {"part_no": part_no, "part_id": part_id, "size": part_size}


def _netdisk_mark_part_done(state, row):
    state.setdefault("parts", {})[str(row["part_no"])] = {
        "status": "done",
        "part_no": row["part_no"],
        "part_id": row["part_id"],
        "size": row["size"],
        "confirmed_at": int(time.time()),
    }


def _netdisk_reconcile_uncertain_part(cfg, token, state, video_file, file_size, chunk_size, part_no, original_error):
    rows = _netdisk_upload_rows(cfg, token, state["upload_id"])
    _netdisk_reconcile_server_parts(state, rows, file_size, chunk_size)
    _netdisk_save_state(state)
    saved = state.get("parts", {}).get(str(part_no), {})
    if saved.get("status") == "done" and saved.get("size") == _netdisk_expected_part_size(file_size, chunk_size, part_no):
        logging.info("netdisk part %d 已由服务端确认，跳过不确定请求的重复上传", part_no)
        return True
    raise original_error


def _netdisk_upload_parts(cfg, token, upload_id, name, video_file, chunk_size, state):
    file_size = os.path.getsize(video_file)
    if chunk_size <= 0:
        raise NetdiskError("config", "网盘分片大小无效", retryable=False)
    state["upload_id"] = upload_id
    state["chunk_size"] = chunk_size
    state["channel_id"] = NETDISK_CHANNEL_ID
    state["channel_name"] = NETDISK_CHANNEL_NAME
    rows = _netdisk_upload_rows(cfg, token, upload_id)
    _netdisk_reconcile_server_parts(state, rows, file_size, chunk_size)
    _netdisk_save_state(state)

    total_parts = (file_size + chunk_size - 1) // chunk_size
    for part_no in range(1, total_parts + 1):
        expected_size = _netdisk_expected_part_size(file_size, chunk_size, part_no)
        saved = state.get("parts", {}).get(str(part_no), {})
        if saved.get("status") == "done" and saved.get("size") == expected_size:
            continue
        url = (
            "/api/uploads/%s?partName=%s&fileName=%s&partNo=%d&hashing=true&channelId=%s"
            % (
                upload_id,
                urllib.parse.quote(name),
                urllib.parse.quote(name),
                part_no,
                NETDISK_CHANNEL_ID,
            )
        )
        headers = {
            "Content-Type": "application/octet-stream",
            "Content-Length": str(expected_size),
            "Idempotency-Key": "%s:part:%d" % (upload_id, part_no),
        }
        try:
            with open(video_file, "rb") as fh:
                fh.seek((part_no - 1) * chunk_size)
                body = _SlicedFile(fh, expected_size)
                st, resp = _netdisk_req(cfg, token, "POST", url, data=body, headers=headers)
            if st not in (200, 201):
                error = _netdisk_status_error(st, resp, "upload part %d" % part_no, part_no=part_no)
                if st >= 500 or st in (408, 429):
                    if _netdisk_reconcile_uncertain_part(
                        cfg, token, state, video_file, file_size, chunk_size, part_no, error
                    ):
                        continue
                raise error
            try:
                row = _netdisk_ack_row(resp, part_no, expected_size)
            except NetdiskError as error:
                if _netdisk_reconcile_uncertain_part(
                    cfg, token, state, video_file, file_size, chunk_size, part_no, error
                ):
                    continue
                raise
        except NetdiskError as error:
            if error.part_no is None:
                error.part_no = part_no
            if error.kind in ("timeout", "transport"):
                if _netdisk_reconcile_uncertain_part(
                    cfg, token, state, video_file, file_size, chunk_size, part_no, error
                ):
                    continue
            raise
        except urllib.error.URLError as exc:
            reason = str(getattr(exc, "reason", exc))
            kind = "timeout" if "timed out" in reason.lower() or "timeout" in reason.lower() else "transport"
            error = NetdiskError(kind, "网盘网络请求失败: %s" % reason, part_no=part_no)
            if _netdisk_reconcile_uncertain_part(
                cfg, token, state, video_file, file_size, chunk_size, part_no, error
            ):
                continue
            raise error from exc
        _netdisk_mark_part_done(state, row)
        _netdisk_save_state(state)
        logging.info(
            "netdisk part %d/%d: %.1f MB => msg %s channel=%s",
            part_no,
            total_parts,
            row["size"] / (1024 * 1024),
            row["part_id"],
            NETDISK_CHANNEL_NAME,
        )

    total = 0
    for part_no in range(1, total_parts + 1):
        saved = state.get("parts", {}).get(str(part_no), {})
        expected_size = _netdisk_expected_part_size(file_size, chunk_size, part_no)
        if saved.get("status") != "done" or saved.get("size") != expected_size:
            raise NetdiskError("response", "上传分片未全部确认", part_no=part_no)
        total += expected_size
    return total


def _netdisk_response_id(body):
    payload = _netdisk_json(body, "创建文件")
    if isinstance(payload, dict) and isinstance(payload.get("data"), dict):
        payload = payload["data"]
    return payload.get("id", payload.get("fileId")) if isinstance(payload, dict) else None


def _netdisk_finalize_file(cfg, token, payload, base_name, room, folder_id, name, file_size):
    try:
        st, resp = _netdisk_req(
            cfg,
            token,
            "POST",
            "/api/files",
            json.dumps(payload).encode(),
            {"Content-Type": "application/json"},
        )
    except NetdiskError as exc:
        if exc.kind not in ("timeout", "transport"):
            raise
        existing = _netdisk_find_file(cfg, token, base_name, room, folder_id, name, file_size)
        if existing:
            return existing.get("id")
        raise NetdiskError(
            "finalize_ambiguous",
            "创建文件响应丢失且未找到完全匹配的文件，停止以避免重复记录",
            retryable=False,
        ) from exc

    if st in (200, 201):
        try:
            return _netdisk_response_id(resp)
        except NetdiskError:
            existing = _netdisk_find_file(cfg, token, base_name, room, folder_id, name, file_size)
            if existing:
                return existing.get("id")
            raise NetdiskError(
                "finalize_ambiguous",
                "创建文件响应损坏且未找到完全匹配的文件，停止以避免重复记录",
                retryable=False,
            )

    if st == 409 or st >= 500:
        existing = _netdisk_find_file(cfg, token, base_name, room, folder_id, name, file_size)
        if existing:
            return existing.get("id")
        raise NetdiskError(
            "finalize_ambiguous",
            "创建文件返回 HTTP %s 且未找到完全匹配的文件，停止以避免重复记录" % st,
            status=st,
            retryable=False,
        )
    raise _netdisk_status_error(st, resp, "create file")


def upload_to_netdisk(video_file):
    cfg = netdisk_config()
    runtime = netdisk_runtime_config(cfg)
    base_name = runtime['base_folder']
    room = _room_key_from_file(video_file)
    name = os.path.basename(video_file)
    try:
        file_size = os.path.getsize(video_file)
    except OSError as exc:
        logging.error('netdisk upload failed (stat): %s: %s', video_file, exc)
        return False
    try:
        fingerprint = _netdisk_source_fingerprint(video_file)
        source_sha256 = _file_digest(video_file, "sha256")
        state = _netdisk_prepare_state(video_file, cfg, room, name, file_size)
    except (OSError, NetdiskError) as exc:
        logging.error('netdisk upload failed (state): %s: %s', video_file, exc)
        return False
    chunk_size = int(state.get('chunk_size') or runtime['chunk_size'])
    now = time.time()
    if state.get('blocked'):
        logging.error('netdisk upload blocked after failure cap; retain source: %s (%s)', video_file, state.get('last_error', ''))
        return False
    if float(state.get('next_retry_at') or 0) > now:
        logging.info('netdisk backoff active until %s: %s', time.strftime('%Y-%m-%d %H:%M:%S', time.localtime(state['next_retry_at'])), video_file)
        return False
    try:
        backend = _netdisk_effective_backend(cfg.get("backend"), state)
    except (ValueError, TypeError):
        logging.error("netdisk backend is invalid; source retained")
        return False
    if backend == "gotobot" and state.get("backend") != "gotobot":
        state["backend"] = backend
        _netdisk_save_state(state)
    if backend == "gotobot":
        return _upload_netdisk_via_gotobot(video_file, cfg, state, fingerprint, source_sha256, file_size)
    token = _netdisk_token(cfg)
    if not token:
        error = NetdiskError('auth', '无法生成 Teldrive 鉴权令牌')
        _netdisk_note_failure(video_file, state, error, runtime)
        return False
    try:
        size_mb = os.path.getsize(video_file) / (1024 * 1024)
    except OSError:
        size_mb = 0
    logging.info(
        'upload netdisk %s/%s/ => %s (%.1f MB), chunk=%.1f MB, channel=%s(%s), upload_id=%s',
        base_name,
        room,
        name,
        size_mb,
        chunk_size / (1024 * 1024),
        runtime['channel_name'],
        runtime['channel_id'],
        state['upload_id'],
    )
    try:
        folder_id = _netdisk_folder_id(cfg, token, base_name, room)
        if not folder_id:
            raise NetdiskError('directory_missing', 'cannot find/create netdisk room folder')
        state['folder_id'] = folder_id
        _netdisk_save_state(state)
        existing = _netdisk_find_file(cfg, token, base_name, room, folder_id, name, file_size)
        if existing:
            proof_meta = _openlist_verify_range(cfg, base_name, room, name, file_size, local_file=video_file)
            if fingerprint != _netdisk_source_fingerprint(video_file) or source_sha256 != _file_digest(video_file, "sha256"):
                raise NetdiskError("source_changed", "源文件在网盘验收期间发生变化")
            state['finalize_status'] = 'done'
            state['file_id'] = existing.get('id')
            state['attempts'] = 0
            state['next_retry_at'] = 0
            state['blocked'] = False
            state['last_error'] = ''
            _netdisk_save_state(state)
            _record_netdisk(video_file, 'success', '')
            _record_verified_delivery(
                video_file,
                "teldrive_openlist",
                file_id=existing.get("id"),
                source_sha256=source_sha256,
                **(proof_meta if isinstance(proof_meta, dict) else {"size": file_size}),
            )
            logging.info('netdisk upload already complete: %s', name)
            return True
        try:
            total = _netdisk_upload_parts(
                cfg, token, state['upload_id'], name, video_file, chunk_size, state
            )
        except NetdiskError as first_error:
            completed_parts = any(
                isinstance(item, dict) and item.get('status') == 'done'
                for item in (state.get('parts') or {}).values()
            )
            can_fallback = (
                not completed_parts
                and not state.get('fallback_used')
                and chunk_size == runtime['chunk_size']
                and first_error.part_no == 1
                and first_error.kind in ('http_5xx', 'http_retryable', 'timeout', 'transport')
            )
            if not can_fallback:
                raise
            state['chunk_size'] = runtime['fallback_chunk_size']
            state['fallback_used'] = True
            state['last_error'] = str(first_error)[:1000]
            state['last_error_kind'] = first_error.kind
            _netdisk_save_state(state)
            logging.warning(
                'netdisk 首个分片出现 %s，沿用 upload_id 自动降为 %.1f MB 重试: %s',
                first_error.kind,
                state['chunk_size'] / (1024 * 1024),
                video_file,
            )
            total = _netdisk_upload_parts(
                cfg, token, state['upload_id'], name, video_file, state['chunk_size'], state
            )
        if total != file_size:
            raise NetdiskError('response', 'uploaded size mismatch: expected %d, got %d' % (file_size, total))
        payload = {
            'name': name,
            'type': 'file',
            'parentId': folder_id,
            'size': total,
            'uploadId': state['upload_id'],
        }
        file_id = _netdisk_finalize_file(cfg, token, payload, base_name, room, folder_id, name, file_size)
        existing = _netdisk_find_file(cfg, token, base_name, room, folder_id, name, file_size)
        if not existing:
            raise NetdiskError(
                'finalize_ambiguous',
                '创建文件响应已返回但未找到完全匹配的文件，停止以避免重复记录',
                retryable=False,
            )
        proof_meta = _openlist_verify_range(cfg, base_name, room, name, file_size, local_file=video_file)
        if fingerprint != _netdisk_source_fingerprint(video_file) or source_sha256 != _file_digest(video_file, "sha256"):
            raise NetdiskError("source_changed", "源文件在网盘验收期间发生变化")
        state['finalize_status'] = 'done'
        state['file_id'] = existing.get('id') or file_id
        state['attempts'] = 0
        state['next_retry_at'] = 0
        state['blocked'] = False
        state['last_error'] = ''
        state['last_error_kind'] = ''
        _netdisk_save_state(state)
    except NetdiskError as exc:
        _netdisk_note_failure(video_file, state, exc, runtime)
        logging.error('netdisk upload failed (%s): %s: %s', exc.kind, video_file, exc)
        return False
    except Exception as exc:
        wrapped = NetdiskError('unexpected', str(exc))
        _netdisk_note_failure(video_file, state, wrapped, runtime)
        logging.error('netdisk upload failed (unexpected): %s: %s', video_file, exc)
        return False
    _record_netdisk(video_file, 'success', '')
    _record_verified_delivery(
        video_file,
        "teldrive_openlist",
        file_id=state.get("file_id"),
        source_sha256=source_sha256,
        **(proof_meta if isinstance(proof_meta, dict) else {"size": file_size}),
    )
    logging.info('netdisk upload done: %s => %s/%s/', name, base_name, room)
    return True


def _upload_netdisk_via_gotobot(video_file, cfg, state, fingerprint, source_sha256, file_size):
    """Submit one durable intent, then read the same Go task once per pass."""
    entry = state.get("gotobot_openlist")
    if not isinstance(entry, dict):
        entry = {}
    target_id = str(cfg.get("target_id") or "").strip()
    if not target_id:
        logging.error("GotoBot OpenList target_id is missing; source retained")
        return False
    saved_target = str(entry.get("target_id") or "")
    if saved_target and saved_target != target_id:
        entry["blocked"] = True
        entry["last_error"] = "configured OpenList target changed after delegation"
        _clear_gotobot_openlist_success_state(video_file, state, entry)
        state["blocked"] = True
        _netdisk_save_state(state)
        logging.error("GotoBot OpenList target changed after intent; source retained")
        return False

    def persist_intent(key, task_id=None):
        entry["target_id"] = target_id
        entry["external_key"] = key
        entry["source_sha256"] = source_sha256
        entry["submission_started"] = True
        if task_id:
            entry["task_id"] = task_id
        entry["updated_at"] = int(time.time())
        state["gotobot_openlist"] = entry
        state["next_retry_at"] = 0
        _netdisk_save_state(state)

    if state.get("finalize_status") == "done" and not entry.get("task_id"):
        entry["blocked"] = True
        entry["last_error"] = "completed local state has no Go task ID; manual reconciliation required"
        state["blocked"] = True
        _clear_gotobot_openlist_success_state(video_file, state, entry)
        state["next_retry_at"] = 0
        _netdisk_save_state(state)
        logging.error("completed GotoBot OpenList state has no task ID; source retained")
        return False

    if entry.get("blocked"):
        _clear_gotobot_openlist_success_state(video_file, state, entry)
        _netdisk_save_state(state)
        logging.error("GotoBot OpenList intent is frozen for reconciliation; source retained")
        return False
    if entry.get("task_id") and entry.get("source_sha256") != source_sha256:
        entry["blocked"] = True
        entry["last_error"] = "source SHA256 changed after delegation"
        _clear_gotobot_openlist_success_state(video_file, state, entry)
        state["blocked"] = True
        _netdisk_save_state(state)
        logging.error("GotoBot OpenList source changed after delegation; source retained")
        return False
    expected_receipt_identity = {
        "producer_id": "showroom-openlist",
        "external_key": _gotobot_openlist_recording_key(_room_key_from_file(video_file), video_file),
        "task_id": str(entry.get("task_id") or ""),
        "source_ownership": "external",
        "target_id": target_id,
        "source_sha256": source_sha256,
    }
    try:
        receipt = _gotobot_openlist_submit_or_read(
            path=video_file, room=_room_key_from_file(video_file),
            source_sha256=source_sha256, target_id=target_id,
            task_id=str(entry.get("task_id") or ""),
            submission_started=bool(entry.get("submission_started")),
            persist_intent=persist_intent,
        )
    except DelegationPending as exc:
        _clear_gotobot_openlist_success_state(video_file, state, entry)
        state["next_retry_at"] = int(time.time()) + 30
        state["last_error"] = str(exc)
        _netdisk_save_state(state)
        return False
    except DelegationUncertain as exc:
        entry["blocked"] = True
        entry.pop("receipt", None)
        entry.pop("receipt_identity", None)
        entry["last_error"] = str(exc)[:300]
        entry["updated_at"] = int(time.time())
        state["blocked"] = True
        _clear_gotobot_openlist_success_state(video_file, state, entry)
        state["next_retry_at"] = 0
        _netdisk_save_state(state)
        logging.error("GotoBot OpenList intent frozen for reconciliation; source retained")
        return False
    except (OSError, RuntimeError, ValueError) as exc:
        # Authentication/config failures occur before POST; preserve state
        # without manufacturing a success or authorizing a replay.
        _clear_gotobot_openlist_success_state(video_file, state, entry)
        state["last_error"] = str(exc)[:300]
        state["next_retry_at"] = int(time.time()) + 300
        _netdisk_save_state(state)
        logging.error("GotoBot OpenList request unavailable; source retained")
        return False
    if receipt is None:
        _clear_gotobot_openlist_success_state(video_file, state, entry)
        state["next_retry_at"] = int(time.time()) + 30
        state["last_error"] = "GotoBot OpenList task accepted; receipt is pending"
        _netdisk_save_state(state)
        return False
    try:
        if (fingerprint != _netdisk_source_fingerprint(video_file)
                or source_sha256 != _file_digest(video_file, "sha256")):
            raise RuntimeError("source changed while checking GotoBot OpenList receipt")
        if entry.get("source_sha256") != source_sha256 or not entry.get("task_id"):
            raise RuntimeError("durable GotoBot OpenList identity is incomplete")
        entry["receipt"] = receipt
        entry["receipt_identity"] = expected_receipt_identity
        entry["blocked"] = False
        entry["updated_at"] = int(time.time())
        state["gotobot_openlist"] = entry
        state["finalize_status"] = "done"
        state["file_id"] = receipt["remote_path"]
        state["remote_path"] = receipt["remote_path"]
        state["attempts"] = 0
        state["next_retry_at"] = 0
        state["last_error"] = ""
        state["last_error_kind"] = ""
        state["blocked"] = False
        _netdisk_save_state(state)
        _record_netdisk(video_file, "success", "", uploader="gotobot")
        _record_verified_delivery(
            video_file, "teldrive_openlist", file_id=receipt["remote_path"],
            remote_path=receipt["remote_path"], source_sha256=source_sha256,
            size=file_size, backend="gotobot", task_id=entry["task_id"],
            producer_id="showroom-openlist", target_id=entry["target_id"],
            receipt_strength=receipt["receipt_strength"],
            remote_state=receipt["remote_state"],
            receipt_verified_at=receipt["receipt_verified_at"],
        )
    except (OSError, RuntimeError, ValueError, KeyError) as exc:
        entry["blocked"] = True
        entry["last_error"] = "verified receipt could not be durably recorded"
        state["gotobot_openlist"] = entry
        state["blocked"] = True
        state["next_retry_at"] = 0
        _netdisk_save_state(state)
        logging.error("GotoBot OpenList receipt could not unlock cleanup; source retained")
        return False
    logging.info("GotoBot OpenList receipt verified: %s", os.path.basename(video_file))
    return True


def _netdisk_note_failure(video_file, state, error, runtime):
    attempts = int(state.get('attempts') or 0) + 1
    backoff = runtime.get('backoff_seconds') or NETDISK_DEFAULT_BACKOFF_SECONDS
    max_failures = int(runtime.get('max_failures') or NETDISK_MAX_FAILURES)
    state['attempts'] = attempts
    state['last_error'] = str(error)[:1000]
    state['last_error_kind'] = getattr(error, 'kind', 'unexpected')
    # Retryable outages remain scheduled after the historical five-attempt cap.
    # Only uncertain/non-retryable states stay blocked for manual inspection.
    state['blocked'] = bool(not getattr(error, 'retryable', True))
    if state['blocked']:
        state['next_retry_at'] = 0
        status = 'blocked'
    else:
        delay = backoff[min(attempts - 1, len(backoff) - 1)]
        state['next_retry_at'] = int(time.time() + delay)
        # A failed upload rejoins its priority class when its cooldown ends.
        state['queue_ready_at'] = state['next_retry_at']
        status = 'retrying'
    state['updated_at'] = int(time.time())
    try:
        _netdisk_save_state(state)
    except NetdiskError as save_error:
        logging.error('网盘失败状态持久化失败: %s', save_error)
    _record_netdisk(video_file, status, '%s: %s' % (getattr(error, 'kind', 'unexpected'), error))
    if state['blocked']:
        logging.error('网盘连续失败达到上限或出现不确定终态，阻塞并保留源文件: %s', video_file)
    else:
        logging.warning(
            '网盘失败将退避重试 #%d，下一次不早于 %s: %s',
            attempts,
            time.strftime('%Y-%m-%d %H:%M:%S', time.localtime(state['next_retry_at'])),
            video_file,
        )


def _drive_progress_store():
    try:
        with open(DRIVE_PROGRESS_PATH, "r", encoding="utf-8") as f:
            raw = json.load(f)
    except FileNotFoundError:
        return {"version": 1, "sources": {}}, False
    except Exception as exc:
        logging.error("Google Drive 上传状态损坏，保留源文件并停止自动覆盖: %s", exc)
        return {"version": 1, "sources": {}}, True
    if isinstance(raw, dict) and raw.get("version") == 1 and isinstance(raw.get("sources"), dict):
        return raw, False
    return {"version": 1, "sources": {}}, True


def _save_drive_progress(store):
    temporary = DRIVE_PROGRESS_PATH + ".tmp"
    with open(temporary, "w", encoding="utf-8") as f:
        json.dump(store, f, ensure_ascii=False, sort_keys=True)
        f.flush()
        os.fsync(f.fileno())
    try:
        os.chmod(temporary, 0o600)
    except OSError:
        pass
    os.replace(temporary, DRIVE_PROGRESS_PATH)


def _local_md5(video_file):
    return _file_digest(video_file, "md5")


def _rclone_json(remote_path, *, timeout=120):
    result = subprocess.run(
        ["rclone", "lsjson", "--hash", remote_path],
        check=True,
        capture_output=True,
        text=True,
        timeout=timeout,
    )
    payload = json.loads(result.stdout)
    if not isinstance(payload, list):
        raise RuntimeError("rclone 返回的目录列表格式无效")
    return payload


def _matching_drive_file(entries, name, size, md5):
    matches = [entry for entry in entries if isinstance(entry, dict) and entry.get("Name") == name]
    if len(matches) > 1:
        raise RuntimeError("Google Drive 目标目录存在同名文件，停止以避免误覆盖")
    if not matches:
        return None
    entry = matches[0]
    hashes = entry.get("Hashes") if isinstance(entry.get("Hashes"), dict) else {}
    remote_md5 = next((value for key, value in hashes.items() if key.lower() == "md5"), None)
    if entry.get("Size") != size or not remote_md5 or remote_md5.lower() != md5.lower():
        raise RuntimeError("Google Drive 已有同名文件但大小或 MD5 不匹配，停止以避免覆盖")
    return entry


def _record_drive_success(video_file, remote_path, size, md5):
    _record_verified_delivery(
        video_file,
        "google_drive",
        remote_path=remote_path,
        size=int(size),
        md5=str(md5).lower(),
    )


def upload_to_google_drive(video_file):
    config = _load_config()
    if config is None or not config.get("google_drive_upload"):
        return False
    remote = str(config.get("google_drive_remote") or "").strip()
    if not re.fullmatch(r"[A-Za-z0-9_-]+:", remote):
        logging.error("Google Drive remote 未配置或格式无效，保留源文件")
        return False
    try:
        fingerprint = _netdisk_source_fingerprint(video_file)
        source_sha256 = _file_digest(video_file, "sha256")
        size = os.path.getsize(video_file)
        md5 = _local_md5(video_file)
    except OSError as exc:
        logging.error("Google Drive 源文件读取失败: %s", exc)
        return False

    store, corrupt = _drive_progress_store()
    if corrupt:
        return False
    state = store["sources"].get(fingerprint, {})
    if not isinstance(state, dict) or state.get("source_name") != os.path.basename(video_file) or state.get("size") != size:
        state = {"source_name": os.path.basename(video_file), "size": size, "attempts": 0, "next_retry_at": 0, "blocked": False}
        store["sources"][fingerprint] = state
    if state.get("blocked"):
        logging.error("Google Drive 同名冲突等需要人工处理，保留源文件: %s", video_file)
        return False
    if int(state.get("next_retry_at") or 0) > time.time():
        logging.info("Google Drive 仍在退避，尝试其他投递渠道: %s", video_file)
        return False

    room = _room_key_from_file(video_file)
    name = os.path.basename(video_file)
    parent = "Showroom录播/%s" % room
    remote_parent = remote + parent
    remote_path = remote_parent + "/" + name
    try:
        subprocess.run(["rclone", "mkdir", remote_parent], check=True, capture_output=True, text=True, timeout=120)
        existing = _matching_drive_file(_rclone_json(remote_parent), name, size, md5)
        if not existing:
            subprocess.run(
                ["rclone", "copyto", "--immutable", "--checksum", video_file, remote_path],
                check=True,
                capture_output=True,
                text=True,
                timeout=6 * 60 * 60,
            )
        verified = _matching_drive_file(_rclone_json(remote_parent), name, size, md5)
        if not verified:
            raise RuntimeError("上传后未能在 Google Drive 找到唯一匹配文件")
        if fingerprint != _netdisk_source_fingerprint(video_file) or source_sha256 != _file_digest(video_file, "sha256"):
            raise RuntimeError("源文件在 Google Drive 上传期间发生变化")
        _record_drive_success(video_file, remote_path, size, md5)
        state.update({"attempts": 0, "next_retry_at": 0, "blocked": False, "last_error": "", "verified_at": int(time.time())})
        _save_drive_progress(store)
        logging.info("Google Drive 上传并校验成功: %s", name)
        return True
    except subprocess.CalledProcessError as exc:
        detail = (exc.stderr or "").strip()[:300]
        error = "rclone exit %s: %s" % (exc.returncode, detail)
        retryable = True
    except subprocess.TimeoutExpired:
        error = "rclone 请求超时"
        retryable = True
    except (OSError, ValueError, RuntimeError) as exc:
        error = str(exc)[:500]
        retryable = "同名文件" not in error

    attempts = int(state.get("attempts") or 0) + 1
    delay = DRIVE_DEFAULT_BACKOFF_SECONDS[min(attempts - 1, len(DRIVE_DEFAULT_BACKOFF_SECONDS) - 1)]
    state.update({
        "attempts": attempts,
        "last_error": error,
        "blocked": not retryable,
        "next_retry_at": 0 if not retryable else int(time.time() + delay),
        "updated_at": int(time.time()),
    })
    try:
        _save_drive_progress(store)
    except OSError as exc:
        logging.error("无法保存 Google Drive 退避状态，保留源文件: %s", exc)
    logging.error("Google Drive 投递失败（%s）: %s", "需处理冲突" if not retryable else "将退避重试", error)
    return False



def _attempt_cloud_fallbacks(video_file, expected):
    """Complete each already-selected cloud target, reusing exact receipts."""
    selected = {
        channel for target, channel in (("netdisk", "teldrive_openlist"), ("google_drive", "google_drive"))
        if target in expected
    }
    if not selected:
        return False
    priority = load_showroom_priority(_load_config() or {})
    targets = (
        ("netdisk", "teldrive_openlist", "openlist", upload_to_netdisk),
        ("google_drive", "google_drive", "google_drive", upload_to_google_drive),
    )
    for target, channel, _, upload in sorted(targets, key=lambda entry: priority.target(entry[2])):
        if target not in expected or channel in _confirmed_delivery_channels(video_file):
            continue
        try:
            with source_lock(video_file, exclusive=False, blocking=True):
                upload(video_file)
        except (BlockingIOError, OSError) as exc:
            logging.warning("Cloud source lock unavailable; selected target retained (%s)", type(exc).__name__)
    return selected.issubset(_confirmed_delivery_channels(video_file))


def _telegram_has_delivery_history(video_file):
    """Historical evidence blocks replay even when it cannot release a source."""
    store, corrupt = _read_delivery_success_store()
    if corrupt:
        return True
    try:
        fingerprint = _netdisk_source_fingerprint(video_file)
    except OSError:
        return True
    basename = os.path.basename(video_file)
    for key, source in store.get("sources", {}).items():
        if not isinstance(source, dict):
            return True
        if key != fingerprint and source.get("source_name") != basename:
            continue
        channels = source.get("channels")
        if not isinstance(channels, dict) or "telegram" in channels:
            return True
    return False


def _telegram_tasks_released(video_file):
    """Keep legacy Telegram tasks from losing a source after preview is disabled."""
    try:
        _state, _fingerprint, source = _tg_progress_context(video_file)
    except (OSError, RuntimeError, ValueError, TypeError):
        return False
    if source.get("upload_blocked"):
        return False
    items = source.get("items", {})
    if not isinstance(items, dict):
        return False
    active = {"pending", "uploading", "uncertain"}
    for item in items.values():
        if not isinstance(item, dict):
            return False
        if item.get("status") in active:
            return False
        if item.get("task_id") and not _tg_item_release_verified(item):
            return False
    return True


def _telegram_channel_due(video_file):
    if os.path.basename(video_file) in load_sent_registry():
        return False
    if _telegram_has_delivery_history(video_file):
        logging.warning("Telegram delivery history prevents replay; reconcile its receipt before release: %s", os.path.basename(video_file))
        return False
    try:
        _state, _fingerprint, source = _tg_progress_context(video_file)
    except (OSError, ValueError):
        return True
    if source.get("upload_blocked"):
        return False
    items = source.get("items") if isinstance(source.get("items"), dict) else {}
    pending = [item for item in items.values() if isinstance(item, dict) and item.get("status") != "done"]
    if not pending:
        return True
    now = time.time()
    return any(
        not item.get("blocked")
        and float(item.get("next_retry_at") or 0) <= now
        for item in pending
    )


def _backup_channel_due(video_file, target):
    fingerprint = _netdisk_source_fingerprint(video_file)
    now = time.time()
    if target == "netdisk":
        state = _netdisk_load_state(fingerprint)
        return not state.get("blocked") and float(state.get("next_retry_at") or 0) <= now
    if target == "google_drive":
        store, corrupt = _drive_progress_store()
        if corrupt:
            return False
        state = store.get("sources", {}).get(fingerprint, {})
        return (isinstance(state, dict) and not state.get("blocked")
                and float(state.get("next_retry_at") or 0) <= now)
    return False


def _has_runnable_delivery(video_file, expected):
    confirmed = _confirmed_delivery_channels(video_file)
    required = _required_delete_channels(expected)
    if required and required.issubset(confirmed):
        return True
    if "tg" in expected and "telegram" not in confirmed and _telegram_channel_due(video_file):
        return True
    return any(
        target in expected and channel not in confirmed and _backup_channel_due(video_file, target)
        for target, channel in (("netdisk", "teldrive_openlist"), ("google_drive", "google_drive"))
    )


def _delete_if_unchanged(video_file, expected_fingerprint=None):
    """Delete only when the source identity is unchanged and not actively read."""
    lock_handle = None
    try:
        lock_handle = acquire_source_lock(video_file, exclusive=True, blocking=False)
        if lock_handle is None:
            return False
        before = _netdisk_source_fingerprint(video_file)
        if expected_fingerprint is not None and before != expected_fingerprint:
            return False
        if not _delete_authorization_valid(video_file, before):
            return False
        result = subprocess.run(["fuser", "-s", video_file], capture_output=True, timeout=5)
        if result.returncode != 1:
            return False
        after = _netdisk_source_fingerprint(video_file)
        if before != after or not _delete_authorization_valid(video_file, after):
            return False
        os.remove(video_file)
        return True
    except (OSError, subprocess.TimeoutExpired):
        return False
    finally:
        release_source_lock(lock_handle)


def safe_to_delete(video_file):
    """Every configured target needs a source-bound receipt before deletion."""
    expected = _expected_targets(video_file)
    required = _required_delete_channels(expected)
    if not required:
        return False, "Upload target configuration is unavailable or unknown; source retained"
    _sync_bilibili_receipt(video_file)
    _sync_acfun_receipt(video_file)
    confirmed = _confirmed_delivery_channels(video_file)
    missing = required - confirmed
    if missing:
        return False, "Required delivery receipts missing: " + ", ".join(sorted(missing))
    if "tg" not in expected and not _telegram_tasks_released(video_file):
        return False, "Previously submitted Telegram tasks have not released the source"
    if not _authorize_source_deletion(video_file, "all_selected_targets_verified"):
        return False, "Delete authorization could not be durably saved; source retained"
    return True, "Every selected target has a source-bound verified receipt"

def get_video_caption(video_file):
    basename = os.path.basename(video_file)
    match = re.search(r'_(\d{8})_(\d{6})\.mp4', basename)
    if match:
        datetime_str = f"{match.group(1)[:4]}-{match.group(1)[4:6]}-{match.group(1)[6:8]} {match.group(2)[:2]}:{match.group(2)[2:4]}:{match.group(2)[4:6]}"
    else:
        datetime_str = "SHOWROOM直播"
    return f"SHOWROOM {datetime_str}"

def build_source(video_file):
    """Source metadata for the tgbot panel and its routing rules.

    A forward task carries no URL, so tgbot cannot infer a site on its own and
    the panel showed every recording as "未知来源". Sending it explicitly is
    exact, unlike guessing from the file path.
    """
    basename = os.path.basename(video_file)
    match = re.search(r'_(\d{8}_\d{6})\.mp4$', basename)
    return {
        "site": "showroom",
        "account": _room_key_from_file(video_file),
        "content_id": match.group(1) if match else basename,
    }


def tg_idempotency_key(video_file):
    """Stable tgbot key for retries of the same completed recording."""
    source = build_source(video_file)
    try:
        file_size = os.path.getsize(video_file)
    except OSError:
        file_size = 0
    material = json.dumps({
        "source": source,
        "basename": os.path.basename(video_file),
        "file_size": file_size,
    }, ensure_ascii=False, sort_keys=True, separators=(",", ":"))
    return "showroom-" + hashlib.sha256(material.encode("utf-8")).hexdigest()


def _cut_one_part(source_file, output_file, offset_seconds, duration_seconds, max_part_bytes):
    """Create one stream-copy part, shortening the request if the byte limit is exceeded."""
    requested_duration = duration_seconds
    last_size = 0
    owned = None
    for attempt in range(8):
        if owned is not None and not _tg_remove_prepared_part(output_file, owned):
            raise RuntimeError("telegram_part_changed_before_recut")
        if os.path.lexists(output_file):
            raise RuntimeError("telegram_part_path_occupied")

        command = [
            "ffmpeg",
            "-hide_banner",
            "-loglevel", "error",
            "-ss", f"{offset_seconds:.3f}",
            "-i", source_file,
            "-t", f"{requested_duration:.3f}",
            "-c", "copy",
            "-map", "0",
            "-movflags", "+faststart",
            "-avoid_negative_ts", "make_zero",
            "-n", output_file,
        ]
        try:
            result = subprocess.run(
                command,
                capture_output=True,
                text=True,
                timeout=7200,
            )
        except FileNotFoundError as exc:
            raise RuntimeError("ffmpeg 未安装或不在 PATH") from exc
        except subprocess.TimeoutExpired as exc:
            raise RuntimeError("ffmpeg 切片超时（>7200s）") from exc

        if result.returncode != 0:
            detail = (result.stderr or "").strip().splitlines()
            raise RuntimeError(f"ffmpeg 切片失败: {detail[-1] if detail else '未知错误'}")
        try:
            last_size = os.path.getsize(output_file)
        except OSError as exc:
            raise RuntimeError(f"切片输出不存在: {output_file}") from exc
        owned = {"media_path": os.path.abspath(output_file), "media_identity": _tg_part_identity(output_file)}
        if 0 < last_size <= max_part_bytes:
            return requested_duration

        if last_size <= 0:
            raise RuntimeError(f"切片输出为空: {output_file}")
        ratio = max_part_bytes / last_size * 0.90
        next_duration = requested_duration * min(0.90, ratio)
        if next_duration < 1.0 or next_duration >= requested_duration:
            break
        logging.warning(
            "切片超过上限，缩短第 %s 次尝试时长: %.1f MB > %.1f MB",
            attempt + 1,
            last_size / (1024 * 1024),
            max_part_bytes / (1024 * 1024),
        )
        requested_duration = next_duration

    raise RuntimeError(
        f"无法把切片压到上限: {last_size / (1024 * 1024):.1f} MB > "
        f"{max_part_bytes / (1024 * 1024):.1f} MB"
    )


import hashlib as _tg_hashlib
import json as _tg_json
import logging as _tg_logging
import math as _tg_math
import os as _tg_os
import pathlib as _tg_pathlib
import re as _tg_re
import tempfile as _tg_tempfile
import time as _tg_time
from urllib.parse import quote as _tg_quote

import requests as _tg_requests

_TG_V1_ENDPOINT = "http://127.0.0.1:8765/api/v1/tasks"
_TG_V1_REQUEST_TIMEOUT = 60
_TG_V1_POLL_SECONDS = 5
_TG_V1_MAX_WAIT_SECONDS = int(globals().get("MAX_HOLD_SECONDS", 2 * 3600))
_TG_V1_MAX_RETRIES = 3
_TG_V1_FAILURE_LIMIT = 5
_TG_V1_INITIAL_PART_BYTES = 256 * 1024 * 1024
_TG_V1_FALLBACK_PART_BYTES = 128 * 1024 * 1024
_TG_V1_PRODUCER = "showroom-recorder"
_TG_V1_PROGRESS_BASENAME = ".showroom-tg-progress-v2.json"
_TG_V1_LEGACY_PART_BYTES = 512 * 1024 * 1024


def _tg_progress_path():
    return _tg_pathlib.Path(__file__).resolve().parent / _TG_V1_PROGRESS_BASENAME


def _tg_empty_state():
    return {"version": 2, "sources": {}}



def _tg_load_state():
    path = _tg_progress_path()
    try:
        with path.open("r", encoding="utf-8") as handle:
            value = _tg_json.load(handle)
    except FileNotFoundError:
        return _tg_empty_state()
    except (OSError, ValueError, TypeError) as exc:
        _tg_logging.error("Telegram progress unavailable; replay blocked (%s)", type(exc).__name__)
        raise RuntimeError("telegram_progress_unavailable") from None
    if not isinstance(value, dict) or value.get("version") != 2 or not isinstance(value.get("sources"), dict):
        raise RuntimeError("telegram_progress_invalid")
    for entry in value["sources"].values():
        if (not isinstance(entry, dict)
                or not isinstance(entry.get("items", {}), dict)
                or not isinstance(entry.get("segments", {}), dict)
                or any(not isinstance(item, dict) for item in entry.get("items", {}).values())
                or any(not isinstance(item, dict) for item in entry.get("segments", {}).values())):
            raise RuntimeError("telegram_progress_invalid")
    return value


def _tg_save_state(state):
    path = _tg_progress_path()
    path.parent.mkdir(parents=True, exist_ok=True)
    handle = _tg_tempfile.NamedTemporaryFile(
        mode="w",
        encoding="utf-8",
        dir=str(path.parent),
        prefix=".showroom-tg-progress-",
        suffix=".tmp",
        delete=False,
    )
    temp_path = _tg_pathlib.Path(handle.name)
    try:
        _tg_json.dump(state, handle, ensure_ascii=False, sort_keys=True, indent=2)
        handle.flush()
        _tg_os.fsync(handle.fileno())
        handle.close()
        _tg_os.chmod(temp_path, 0o600)
        _tg_os.replace(temp_path, path)
        try:
            _tg_os.chmod(path, 0o600)
        except OSError:
            pass
    finally:
        try:
            handle.close()
        except Exception:
            pass
        try:
            temp_path.unlink()
        except FileNotFoundError:
            pass


def _tg_source_fingerprint(source_file):
    path = _tg_pathlib.Path(source_file)
    stat = path.stat()
    digest = _tg_hashlib.sha256()
    digest.update(path.name.encode("utf-8", "replace"))
    digest.update(f":{stat.st_size}:{stat.st_mtime_ns}".encode("ascii"))
    sample_size = 1024 * 1024
    with path.open("rb") as handle:
        digest.update(handle.read(sample_size))
        if stat.st_size > sample_size:
            handle.seek(max(0, stat.st_size - sample_size))
            digest.update(handle.read(sample_size))
    return digest.hexdigest()


def _tg_progress_context(source_file):
    state = _tg_load_state()
    path = _tg_pathlib.Path(source_file)
    stat = path.stat()
    fingerprint = _tg_source_fingerprint(source_file)
    sources = state.setdefault("sources", {})
    if fingerprint not in sources:
        for old in sources.values():
            if (old.get("basename") == path.name
                    and (old.get("items") or old.get("segments"))):
                raise RuntimeError("telegram_source_identity_changed")
    source = sources.setdefault(
        fingerprint,
        {
            "basename": path.name,
            "size": stat.st_size,
            "mtime_ns": stat.st_mtime_ns,
            "items": {},
            "segments": {},
        },
    )
    source.setdefault("items", {})
    source.setdefault("segments", {})
    return state, fingerprint, source


def _tg_key_digest(external_key):
    return _tg_hashlib.sha256(
        external_key.encode("utf-8", "replace")
    ).hexdigest()[:12]


def _tg_update_item(source_file, external_key, **values):
    state, _fingerprint, source = _tg_progress_context(source_file)
    item = source["items"].setdefault(external_key, {})
    item.update(values)
    _tg_save_state(state)
    return item



def _tg_record_failure(source_file, external_key, reason, task_id=None):
    state, _fingerprint, source = _tg_progress_context(source_file)
    item = source["items"].setdefault(external_key, {})
    # Persist bounded codes, never request URLs, headers or response bodies.
    reason_code = str(reason)
    if not _tg_re.fullmatch(r"[A-Za-z0-9_-]{1,96}", reason_code):
        reason_code = "delivery_error"
    failure_count = int(item.get("failure_count", 0) or 0) + 1
    retry_count = int(item.get("retry_count", 0) or 0)
    blocked = (failure_count >= _TG_V1_FAILURE_LIMIT or reason_code.startswith("create-") or reason_code in {
        "create-http-409", "status-http-404", "task-uncertain",
        "part-resume-evidence-missing", "part-identity-changed", "submit-outcome-unknown",
        "historical-receipt-unverified", "legacy-progress-unverified", "part-path-occupied",
        "part-timing-invalid",
    })
    delay = min(1800, 300 * (2 ** min(failure_count - 1, 3)))
    item.update({
        "status": "blocked" if blocked else "failed",
        "reason": reason_code,
        "failure_count": failure_count,
        "retry_count": retry_count,
        "blocked": blocked,
        "next_retry_at": 0 if blocked else _tg_time.time() + delay,
    })
    if task_id:
        item["task_id"] = task_id
    # A lost receipt may mean the old task is still publishing. Keep its part
    # plan and key; changing part size would create a new, duplicate operation.
    if blocked:
        source["upload_blocked"] = True
        source["blocked_at"] = _tg_time.time()
        source["blocked_external_key"] = external_key
        item["requires_reconciliation"] = True
        item.setdefault("reconciliation_required_at", _tg_time.time())
    _tg_save_state(state)
    _tg_logging.error(
        "Telegram delivery %s key=%s reason=%s; original media retained",
        "blocked" if blocked else "waiting", _tg_key_digest(external_key), reason_code,
    )


def _tg_task_id_from_response(response, data):
    if isinstance(data, dict) and data.get("task_id"):
        return str(data["task_id"])
    location = ""
    try:
        location = response.headers.get("Location", "")
    except Exception:
        pass
    if location:
        return location.rstrip("/").rsplit("/", 1)[-1]
    return ""


def _tg_task_url(task_id):
    return _TG_V1_ENDPOINT.rstrip("/") + "/" + _tg_quote(str(task_id), safe="")



def _tg_item_release_verified(item):
    """Only receipts validated under the full v1 contract survive a restart."""
    return bool(
        isinstance(item, dict) and type(item.get("receipt_contract_version")) is int
        and item["receipt_contract_version"] == 1
        and item.get("status") == "done" and isinstance(item.get("task_id"), str)
        and item["task_id"] and item.get("source_disposition") == "caller_may_delete"
    )


def _tg_status_kind(data, task_id):
    """A delivery being done does not release a file held by the queue."""
    if (not isinstance(data, dict) or not isinstance(task_id, str) or not task_id
            or data.get("task_id") != task_id):
        return "uncertain"
    status = data.get("status")
    disposition = data.get("source_disposition")
    if (not isinstance(status, str) or status not in {
            "pending", "downloading", "uploading", "done", "failed",
            "cleanup_pending", "cleaned", "canceled"}
            or type(data.get("terminal")) is not bool
            or type(data.get("required_deliveries_complete")) is not bool
            or not isinstance(disposition, str) or disposition not in {
                "retain", "retry_later", "caller_may_delete", "quarantine"}):
        return "uncertain"
    counts = [data.get(name) for name in (
        "failed_deliveries", "uncertain_deliveries", "pending_deliveries")]
    # Missing fields, false booleans, floats and numeric strings are not zero.
    if any(type(value) is not int or value < 0 for value in counts):
        return "uncertain"
    failed, uncertain, pending = counts
    queue = data.get("queue")
    if not isinstance(queue, dict):
        return "uncertain"
    queue_state = queue.get("state", "")
    if not isinstance(queue_state, str) or queue_state not in {
            "", "pending", "dispatching", "enqueued", "running", "scheduled", "completed", "blocked"}:
        return "uncertain"
    queue_active = queue_state in {"pending", "dispatching", "enqueued", "running", "scheduled"}
    deliveries = data.get("deliveries", [])
    if not isinstance(deliveries, list) or any(not isinstance(item, dict) for item in deliveries):
        return "uncertain"
    statuses = [item.get("status") for item in deliveries]
    allowed = {"pending", "waiting", "uploading", "done", "success", "failed",
               "uncertain", "unselected", "unconfigured", "skipped"}
    if any(not isinstance(value, str) or value not in allowed for value in statuses):
        return "uncertain"
    active = {"pending", "waiting", "uploading"}
    if (uncertain or "uncertain" in statuses or disposition == "quarantine"
            or (failed == 0 and "failed" in statuses)
            or (pending == 0 and any(value in active for value in statuses))
            or (data["terminal"] and (pending or status not in {"done", "cleaned", "failed", "canceled"}))
            or (data["required_deliveries_complete"] and any(
                item.get("required") is True and item.get("status") not in {"done", "success"}
                for item in deliveries))):
        return "uncertain"
    telegram = [item for item in deliveries if isinstance(item.get("platform"), str)
                and item["platform"] in {"telegram", "tg"}]
    if (data["terminal"] and status in {"done", "cleaned"}
            and data["required_deliveries_complete"] and counts == [0, 0, 0]
            and disposition == "caller_may_delete" and not queue_active and telegram
            and all(item.get("status") in {"done", "success"} for item in telegram)
            and all(value in {"done", "success", "unselected"} for value in statuses)):
        return "done"
    if disposition == "caller_may_delete":
        return "uncertain"  # Contradictory release advice never permits deletion.
    if disposition == "retry_later":
        if not data["terminal"] or queue_active or pending:
            return "pending"
        return "uncertain"
    if (data["terminal"] and not queue_active and disposition == "retain"
            and (status == "failed" or failed)):
        return "failed"
    return "uncertain"


def _tg_is_retryable(data):
    return bool(
        isinstance(data, dict)
        and (data.get("retryable") or data.get("retryable_deliveries_remaining"))
    )


def _tg_retry_task(source_file, external_key, task_id):
    try:
        response = _tg_requests.post(
            _tg_task_url(task_id) + "/retry",
            headers=dict(get_tgbot_api_headers() or {}),
            timeout=_TG_V1_REQUEST_TIMEOUT,
        )
    except Exception as exc:
        _tg_record_failure(
            source_file, external_key, "retry-request-" + type(exc).__name__, task_id
        )
        return False
    if response.status_code not in (200, 202):
        _tg_record_failure(
            source_file,
            external_key,
            f"retry-http-{response.status_code}",
            task_id,
        )
        return False
    return True


def _tg_wait_for_task(source_file, external_key, task_id):
    state, _fingerprint, source = _tg_progress_context(source_file)
    item = source["items"].setdefault(external_key, {})
    retry_count = int(item.get("retry_count", 0) or 0)
    deadline = _tg_time.time() + _TG_V1_MAX_WAIT_SECONDS
    while True:
        try:
            response = _tg_requests.get(
                _tg_task_url(task_id),
                headers=dict(get_tgbot_api_headers() or {}),
                timeout=_TG_V1_REQUEST_TIMEOUT,
            )
        except Exception as exc:
            _tg_record_failure(
                source_file, external_key, "status-request-" + type(exc).__name__, task_id
            )
            return False
        if response.status_code != 200:
            _tg_record_failure(
                source_file,
                external_key,
                f"status-http-{response.status_code}",
                task_id,
            )
            return False
        try:
            data = response.json()
        except Exception as exc:
            _tg_record_failure(
                source_file, external_key, "status-json-" + type(exc).__name__, task_id
            )
            return False
        kind = _tg_status_kind(data, task_id)
        if kind == "done":
            _tg_update_item(
                source_file,
                external_key,
                task_id=task_id,
                status="done",
                failure_count=0,
                blocked=False,
                source_disposition="caller_may_delete",
                receipt_contract_version=1,
                requires_reconciliation=False,
                updated_at=_tg_time.time(),
                next_retry_at=0,
            )
            _tg_logging.info(
                "Telegram v1 分片完成 key=%s", _tg_key_digest(external_key)
            )
            return True
        if kind == "uncertain":
            _tg_record_failure(source_file, external_key, "task-uncertain", task_id)
            return False
        if kind == "failed":
            if _tg_is_retryable(data) and retry_count < _TG_V1_MAX_RETRIES:
                if _tg_retry_task(source_file, external_key, task_id):
                    retry_count += 1
                    _tg_update_item(
                        source_file,
                        external_key,
                        task_id=task_id,
                        status="retrying",
                        retry_count=retry_count,
                        next_retry_at=0,
                        updated_at=_tg_time.time(),
                    )
                    _tg_time.sleep(min(30, 5 * retry_count))
                    continue
            _tg_record_failure(
                source_file, external_key, "task-failed", task_id
            )
            return False
        if _tg_time.time() >= deadline:
            _tg_record_failure(
                source_file, external_key, "task-timeout", task_id
            )
            return False
        _tg_update_item(
            source_file,
            external_key,
            task_id=task_id,
            status="pending",
            source_disposition="retry_later",
            updated_at=_tg_time.time(),
        )
        _tg_time.sleep(_TG_V1_POLL_SECONDS)



def _tg_submit_or_resume(video_file, source_file, external_key, caption, target):
    state, _fingerprint, source = _tg_progress_context(source_file)
    item = source["items"].setdefault(external_key, {})
    if source.get("upload_blocked") or item.get("status") == "blocked":
        _tg_logging.error("Telegram task blocked key=%s; source retained", _tg_key_digest(external_key))
        return False
    now = _tg_time.time()
    if _tg_item_release_verified(item):
        return True
    if float(item.get("next_retry_at", 0) or 0) > now:
        return False
    task_id = str(item.get("task_id", "") or "")
    if task_id:
        return _tg_wait_for_task(source_file, external_key, task_id)
    if item:
        # The server's idempotency records can be pruned. Any previous attempt
        # without a durable task ID needs reconciliation, even months later;
        # reusing its external key cannot prove that another POST is safe.
        _tg_record_failure(source_file, external_key, "submit-outcome-unknown")
        return False
    if (_tg_os.path.basename(source_file) in load_sent_registry()
            or _telegram_has_delivery_history(source_file)):
        _tg_record_failure(source_file, external_key, "historical-receipt-unverified")
        return False
    payload = item.get("payload")
    if payload is None:
        payload = {
            "producer_id": _TG_V1_PRODUCER,
            "payload_class": "media",
            "source_ownership": "external",
            "route_mode": "explicit_target",
            "text": caption,
            "media_paths": [_tg_os.path.abspath(video_file)],
            "target": target,
            "source": build_source(source_file),
            "external_key": external_key,
        }
        item["payload"] = payload
    if (not isinstance(payload, dict)
            or payload.get("external_key") != external_key
            or payload.get("media_paths") != [_tg_os.path.abspath(video_file)]):
        raise RuntimeError("telegram_frozen_payload_invalid")
    item.update(status="submitting", submitted_at=now, submit_attempted_at=now,
                requires_reconciliation=True, updated_at=now)
    _tg_save_state(state)  # Persist the exact request before the first POST.
    headers = dict(get_tgbot_api_headers() or {})
    headers["Idempotency-Key"] = external_key
    try:
        response = _tg_requests.post(_TG_V1_ENDPOINT, json=payload, headers=headers, timeout=_TG_V1_REQUEST_TIMEOUT)
    except Exception as exc:
        _tg_record_failure(source_file, external_key, "create-request-" + type(exc).__name__)
        return False
    if response.status_code not in (200, 202):
        _tg_record_failure(source_file, external_key, f"create-http-{response.status_code}")
        return False
    try:
        data = response.json()
    except Exception as exc:
        _tg_record_failure(source_file, external_key, "create-json-" + type(exc).__name__)
        return False
    task_id = _tg_task_id_from_response(response, data)
    if not task_id:
        _tg_record_failure(source_file, external_key, "create-no-task-id")
        return False
    _tg_update_item(source_file, external_key, task_id=task_id,
                    status="pending", submitted_at=now,
                    requires_reconciliation=False, updated_at=now)
    return _tg_wait_for_task(source_file, external_key, task_id)



def _tg_legacy_record_done(record):
    # A legacy ledger's bare status/delivery fields are evidence against replay,
    # not permission to release a part or upgrade the whole source's manifest.
    if not isinstance(record, dict):
        return False
    return _tg_status_kind(record, record.get("task_id")) == "done"


def _tg_legacy_done_part_indices(source_file):
    ledger_path = _tg_pathlib.Path(
        "/opt/tg-bot-go/state/task-ledger.json"
    )
    try:
        with ledger_path.open("r", encoding="utf-8") as handle:
            root = _tg_json.load(handle)
    except (OSError, ValueError, TypeError) as exc:
        _tg_logging.error("Legacy Telegram ledger unavailable; replay blocked (%s)", type(exc).__name__)
        raise RuntimeError("legacy_telegram_ledger_unavailable") from None
    # The Go ledger is []Record, not a v1 response or an arbitrary nested
    # document. A malformed copy is evidence we cannot reconcile, not proof
    # that no earlier task exists.
    if not isinstance(root, list):
        raise RuntimeError("legacy_telegram_ledger_invalid")
    base = tg_idempotency_key(source_file)
    pattern = _tg_re.compile(
        _tg_re.escape(base) + r"-part-(\d{3})$"
    )
    completed = set()
    record_ids = set()
    statuses = {"pending", "downloading", "uploading", "done", "failed",
                "cleanup_pending", "cleaned", "canceled"}
    for record in root:
        if not isinstance(record, dict):
            raise RuntimeError("legacy_telegram_ledger_invalid")
        record_id = record.get("id")
        task = record.get("task")
        if (not isinstance(record_id, str) or not record_id.strip()
                or record_id in record_ids
                or not isinstance(record.get("status"), str) or record["status"] not in statuses
                or not isinstance(task, dict)
                or not isinstance(task.get("id"), str) or task["id"] != record_id):
            raise RuntimeError("legacy_telegram_ledger_invalid")
        record_ids.add(record_id)
        if (("source" in record and not isinstance(record["source"], str))
                or ("target" in record and not isinstance(record["target"], dict))
                or ("queue" in record and not isinstance(record["queue"], dict))
                or ("deliveries" in record and (
                    not isinstance(record["deliveries"], list)
                    or any(not isinstance(value, dict) for value in record["deliveries"])))
                or ("status" in task and (
                    not isinstance(task["status"], str)
                    or (task["status"] and task["status"] not in statuses)))):
            raise RuntimeError("legacy_telegram_ledger_invalid")
        source = task.get("source", {})
        if (not isinstance(source, dict)
                or any(name in source and not isinstance(source[name], str)
                       for name in ("site", "account", "content_id"))):
            raise RuntimeError("legacy_telegram_ledger_invalid")
        external_key = task.get("external_key", "")
        if not isinstance(external_key, str):
            raise RuntimeError("legacy_telegram_ledger_invalid")
        match = pattern.fullmatch(external_key)
        if match:
            if not _tg_legacy_record_done(record):
                raise RuntimeError("legacy_telegram_delivery_unsettled")
            completed.add(int(match.group(1)))
    return completed


def _send_single_file_to_tg_bot_api(video_file, source_file=None, part_index=None, total_parts=None, external_key=None):
    source_file = source_file or video_file
    caption = get_video_caption(source_file)
    file_size_mb = _tg_os.path.getsize(video_file) / (1024 * 1024)
    part_label = ""
    if part_index is not None:
        part_label = f"（分片 {part_index + 1:03d}）"
        caption = f"{caption} [分片 {part_index + 1:03d}]"
    base_idempotency_key = tg_idempotency_key(source_file)
    if external_key is None:
        external_key = base_idempotency_key
        if part_index is not None:
            external_key = f"{external_key}-part-{part_index:03d}"
    target = {
            "username": "ikonoijoy_showroom"
        }
    _tg_logging.info(
        "发送到本地 GotoBot v1 MTProto 接口%s: %s (%.1f MB)",
        part_label, video_file, file_size_mb,
    )
    return _tg_submit_or_resume(
        video_file, source_file, external_key, caption, target
    )



def _tg_part_identity(path):
    """Bind a prepared part to its durable bytes before the API can read it."""
    if _tg_os.path.islink(path) or not _tg_os.path.isfile(path):
        raise RuntimeError("telegram_part_not_regular_file")
    before = _tg_os.lstat(path)
    digest = _file_digest(path, "sha256")
    after = _tg_os.lstat(path)
    if (_tg_os.path.islink(path)
            or (before.st_dev, before.st_ino, before.st_size, before.st_mtime_ns)
            != (after.st_dev, after.st_ino, after.st_size, after.st_mtime_ns)):
        raise RuntimeError("telegram_part_changed_during_hash")
    return {"device": after.st_dev, "inode": after.st_ino, "size": after.st_size,
            "mtime_ns": after.st_mtime_ns, "sha256": digest}


def _tg_remove_prepared_part(path, prepared):
    """Delete only the exact prepared file; unknown or replaced paths remain."""
    if not _tg_os.path.lexists(path):
        return True
    if (not isinstance(prepared, dict) or prepared.get("media_path") != _tg_os.path.abspath(path)
            or not isinstance(prepared.get("media_identity"), dict)):
        return False
    try:
        if _tg_part_identity(path) != prepared["media_identity"]:
            return False
        _tg_os.remove(path)
        return True
    except FileNotFoundError:
        return True
    except (OSError, RuntimeError):
        return False


def _tg_validated_segment_duration(saved, offset, duration):
    """A cached completion must cover exactly its frozen source interval."""
    if not isinstance(saved, dict):
        raise RuntimeError("telegram_part_timing_invalid")
    values = [saved.get(name) for name in ("start_offset", "actual_duration", "end_offset")]
    if any(type(value) not in (int, float) or not _tg_math.isfinite(value) for value in values):
        raise RuntimeError("telegram_part_timing_invalid")
    start, actual, end = values
    if (actual <= 0 or actual > duration - offset + 0.5
            or start < 0 or end > duration + 0.5
            or abs(start - offset) > 0.001
            or abs(end - (start + actual)) > 0.001):
        raise RuntimeError("telegram_part_timing_invalid")
    return float(actual)


def send_large_video_in_parts(video_file, max_part_bytes=TG_PART_MAX_BYTES, send_part=None):
    """Send a large recording serially with v1 task idempotency and resume state."""
    split_dir = None
    completed = False
    try:
        file_size = _tg_os.path.getsize(video_file)
        duration = probe_video_duration(video_file)
        if type(duration) not in (int, float) or not _tg_math.isfinite(duration) or duration <= 0:
            raise RuntimeError("无法读取视频时长")
        state, fingerprint, source_state = _tg_progress_context(video_file)
        if source_state.get("upload_blocked"):
            _tg_logging.error("Telegram v1 源文件已阻塞，保留源文件: %s", video_file)
            return False
        base_key = tg_idempotency_key(video_file)
        legacy_done = _tg_legacy_done_part_indices(video_file)
        if legacy_done and legacy_done != set(range(max(legacy_done) + 1)):
            raise RuntimeError("legacy_telegram_receipt_gap")
        for key, saved in source_state.get("segments", {}).items():
            if (str(key).startswith("legacy-") or saved.get("mode") == "legacy") and (
                    type(saved.get("receipt_contract_version")) is not int
                    or saved["receipt_contract_version"] != 1
                    or saved.get("index") not in legacy_done):
                _tg_record_failure(video_file, base_key, "legacy-progress-unverified")
                return False
        legacy_total = max(
            2, (file_size + _TG_V1_LEGACY_PART_BYTES - 1) // _TG_V1_LEGACY_PART_BYTES
        )
        legacy_prefix = 0
        while legacy_prefix in legacy_done:
            legacy_prefix += 1
        legacy_prefix = min(legacy_prefix, legacy_total)
        started = bool(source_state.get("items") or source_state.get("segments"))
        if started:
            effective_part_bytes = int(source_state.get("part_bytes") or 0)
            if effective_part_bytes <= 0:
                raise RuntimeError("telegram_part_plan_missing")
        else:
            effective_part_bytes = _effective_part_bytes(video_file, int(max_part_bytes))
        source_state["part_bytes"] = int(effective_part_bytes)
        source_state["legacy_done_prefix"] = legacy_prefix
        _tg_save_state(state)
        split_dir = _tg_os.path.join(
            _tg_os.path.dirname(video_file),
            ".parts-" + _tg_os.path.splitext(_tg_os.path.basename(video_file))[0] + "-v2",
        )
        legacy_split_dir = _tg_os.path.join(
            _tg_os.path.dirname(video_file),
            ".parts-" + _tg_os.path.splitext(_tg_os.path.basename(video_file))[0],
        )
        _tg_os.makedirs(split_dir, exist_ok=True)
    except Exception as exc:
        _tg_logging.error("Telegram part preparation failed; source retained (%s)", type(exc).__name__)
        return False

    _tg_logging.info(
        "大文件 %.1f MB，旧已完成前缀 %s 片；新分片上限 %.1f MB，串行续传",
        file_size / (1024 * 1024),
        legacy_prefix,
        effective_part_bytes / (1024 * 1024),
    )
    segments = source_state.setdefault("segments", {})
    offset = 0.0
    legacy_index = 0
    remaining_legacy = legacy_total
    try:
        while legacy_index < legacy_prefix and offset < duration:
            segment_id = "legacy-%03d" % legacy_index
            planned_duration = max(
                (duration - offset) / max(remaining_legacy, 1), 1.0
            )
            saved = segments.get(segment_id)
            if isinstance(saved, dict) and saved.get("status") == "done":
                try:
                    actual_duration = _tg_validated_segment_duration(saved, offset, duration)
                except RuntimeError:
                    _tg_record_failure(video_file, segment_id, "part-timing-invalid")
                    return False
            else:
                output_file = _tg_os.path.join(
                    split_dir, "legacy-part-%03d.mp4" % legacy_index
                )
                if _tg_os.path.lexists(output_file):
                    _tg_record_failure(video_file, base_key, "part-path-occupied")
                    return False
                actual_duration = _cut_one_part(
                    video_file, output_file, offset, planned_duration, _TG_V1_LEGACY_PART_BYTES)
                segments[segment_id] = {
                    "status": "done", "mode": "legacy", "receipt_contract_version": 1,
                    "index": legacy_index, "start_offset": offset,
                    "actual_duration": actual_duration, "end_offset": offset + actual_duration,
                    "media_path": _tg_os.path.abspath(output_file),
                    "media_identity": _tg_part_identity(output_file),
                }
                _tg_save_state(state)
                if not _tg_remove_prepared_part(output_file, segments[segment_id]):
                    _tg_record_failure(video_file, base_key, "part-identity-changed")
                    return False
            offset += actual_duration
            remaining_legacy = max(remaining_legacy - 1, 1)
            if actual_duration < planned_duration * 0.99:
                remaining_legacy += 1
            legacy_index += 1

        remaining_v2 = max(
            1,
            int(
                _tg_math.ceil(
                    max(duration - offset, 0.0)
                    / max(duration, 0.001)
                    * file_size
                    / max(effective_part_bytes, 1)
                )
            ),
        )
        v2_index = 0
        while offset < duration - 0.5:
            planned_duration = max(
                (duration - offset) / max(remaining_v2, 1), 1.0
            )
            segment_id = "%s-v2-%d-%012d" % (
                base_key,
                effective_part_bytes,
                int(offset * 1000),
            )
            saved = segments.get(segment_id)
            output_file = _tg_os.path.join(
                split_dir,
                "%s.part-%03d.mp4"
                % (_tg_os.path.splitext(_tg_os.path.basename(video_file))[0], v2_index + 1),
            )
            if isinstance(saved, dict):
                try:
                    actual_duration = _tg_validated_segment_duration(saved, offset, duration)
                except RuntimeError:
                    item = source_state.get("items", {}).get(segment_id, {})
                    _tg_record_failure(video_file, segment_id, "part-timing-invalid", item.get("task_id"))
                    return False
            if isinstance(saved, dict) and saved.get("status") == "done":
                item = source_state.get("items", {}).get(segment_id, {})
                if not _tg_item_release_verified(item):
                    task_id = item.get("task_id")
                    if not isinstance(task_id, str) or not task_id:
                        _tg_record_failure(video_file, segment_id, "submit-outcome-unknown")
                        return False
                    if not _tg_wait_for_task(video_file, segment_id, task_id):
                        return False
                    state, fingerprint, source_state = _tg_progress_context(video_file)
                    segments = source_state.setdefault("segments", {})
                if not _tg_remove_prepared_part(output_file, saved):
                    _tg_record_failure(video_file, segment_id, "part-identity-changed", item.get("task_id"))
                    return False
            else:
                item = source_state.get("items", {}).get(segment_id, {})
                prepared = isinstance(saved, dict) and saved.get("actual_duration") and saved.get("media_identity")
                if prepared:
                    if (saved.get("media_path") != _tg_os.path.abspath(output_file)
                            or _tg_part_identity(output_file) != saved["media_identity"]):
                        _tg_record_failure(video_file, segment_id, "part-identity-changed", item.get("task_id"))
                        return False
                elif item:
                    # A prior task may still hold this path. Never delete or
                    # recut its input merely because its receipt was lost.
                    _tg_record_failure(video_file, segment_id, "part-resume-evidence-missing", item.get("task_id"))
                    return False
                else:
                    if _effective_part_bytes(video_file, effective_part_bytes) < effective_part_bytes:
                        raise RuntimeError("disk_headroom_below_frozen_part_plan")
                    if _tg_os.path.lexists(output_file):
                        _tg_record_failure(video_file, segment_id, "part-path-occupied")
                        return False
                    actual_duration = _cut_one_part(video_file, output_file, offset, planned_duration, effective_part_bytes)
                    segments[segment_id] = {
                        "status": "prepared", "mode": "v2", "index": v2_index,
                        "start_offset": offset, "planned_duration": planned_duration,
                        "actual_duration": actual_duration, "end_offset": offset + actual_duration,
                        "part_bytes": effective_part_bytes,
                        "media_path": _tg_os.path.abspath(output_file),
                        "media_identity": _tg_part_identity(output_file),
                    }
                    _tg_save_state(state)
                if not _tg_math.isfinite(actual_duration) or actual_duration <= 0 or actual_duration > duration - offset + 0.5:
                    raise RuntimeError("telegram_part_duration_invalid")
                if send_part is None:
                    sent = _send_single_file_to_tg_bot_api(
                        output_file,
                        source_file=video_file,
                        part_index=v2_index,
                        total_parts=remaining_v2,
                        external_key=segment_id,
                    )
                else:
                    sent = send_part(
                        output_file, video_file, v2_index, remaining_v2
                    )
                state, fingerprint, source_state = _tg_progress_context(video_file)
                segments = source_state.setdefault("segments", {})
                if not sent:
                    segments.setdefault(segment_id, {}).update(status="failed")
                    _tg_save_state(state)
                    _tg_logging.error(
                        "v2 第 %s 片发送失败，保留源文件和进度等待退避重试",
                        v2_index + 1,
                    )
                    return False
                # Preserve the prepared path and identity across completion/restart.
                segments[segment_id].update(status="done", actual_duration=actual_duration,
                                            end_offset=offset + actual_duration)
                _tg_save_state(state)
                if not _tg_remove_prepared_part(output_file, segments[segment_id]):
                    item = source_state.get("items", {}).get(segment_id, {})
                    _tg_record_failure(video_file, segment_id, "part-identity-changed", item.get("task_id"))
                    return False
            offset += actual_duration
            remaining_v2 = max(remaining_v2 - 1, 1)
            if actual_duration < planned_duration * 0.99:
                remaining_v2 += 1
            v2_index += 1

        if legacy_prefix + v2_index == 0:
            raise RuntimeError("telegram_no_completed_segments")
        if offset + 0.5 < duration:
            _tg_logging.error(
                "切片未覆盖完整视频: offset=%.3fs duration=%.3fs",
                offset,
                duration,
            )
            return False
        source_state["completed_at"] = _tg_time.time()
        _tg_save_state(state)
        completed = True
        _tg_logging.info(
            "大文件 v1 逐片发送完成，共新片 %s 片: %s",
            v2_index,
            video_file,
        )
        return True
    except Exception as exc:
        _tg_logging.error(
            "Telegram part operation failed; source retained (%s)", type(exc).__name__
        )
        return False
    # Only exact temporary parts with strict receipts are removed above.
    # Unknown files and directories from older or concurrent runs are retained.



def send_to_tg_bot_api(video_file):
    file_size = _tg_os.path.getsize(video_file)
    try:
        effective_max_bytes = _effective_part_bytes(video_file, TG_PART_MAX_BYTES)
    except RuntimeError:
        return send_large_video_in_parts(video_file)
    if file_size > effective_max_bytes:
        return send_large_video_in_parts(video_file)
    return _send_single_file_to_tg_bot_api(video_file)


def _write_upload_heartbeat(status):
    path = os.path.join(BASE_DIR, os.path.basename(UPLOAD_HEARTBEAT_PATH))
    temporary = path + ".tmp"
    payload = {"version": 1, "updated_at": int(time.time()), "status": status}
    with open(temporary, "w", encoding="utf-8") as handle:
        json.dump(payload, handle, sort_keys=True)
        handle.write("\n")
        handle.flush()
        os.fsync(handle.fileno())
    try:
        os.chmod(temporary, 0o600)
    except OSError:
        pass
    os.replace(temporary, path)
    if os.name != "nt":
        dir_fd = os.open(BASE_DIR, os.O_RDONLY)
        try:
            os.fsync(dir_fd)
        finally:
            os.close(dir_fd)


def _upload_heartbeat_loop(stop_event):
    while not stop_event.wait(60):
        try:
            _write_upload_heartbeat("running")
        except OSError:
            logging.error("上传业务心跳写入失败")


def _pending_upload_order(files, priority):
    store, _ = _netdisk_read_progress_store()
    sources = store["sources"]

    def order_key(path):
        mtime = os.path.getmtime(path)
        state = sources.get(_netdisk_source_fingerprint(path)) or {}
        ready = state.get("queue_ready_at") if isinstance(state, dict) else None
        if isinstance(ready, (int, float)) and state.get("attempts"):
            mtime = max(mtime, ready)
        return -priority.source(_room_key_from_file(path)), mtime, path

    return sorted(files, key=order_key)


def main():
    lock_file = acquire_lock()
    if lock_file is None:
        logging.info("另一个上传进程正在运行，本次退出。")
        return
    heartbeat_stop = threading.Event()
    heartbeat_thread = threading.Thread(
        target=_upload_heartbeat_loop,
        args=(heartbeat_stop,),
        name="upload-business-heartbeat",
        daemon=True,
    )
    heartbeat_thread.start()
    run_status = "success"
    try:
        os.chdir(BASE_DIR)
        _write_upload_heartbeat("running")
        unblocked = _unblock_expired_openlist_signature_failures()
        if unblocked:
            logging.warning("已解除 %d 条过期 OpenList 登录令牌导致的精确阻塞状态", unblocked)
        mp4_files = glob.glob("videos/*.mp4")
        if not mp4_files:
            logging.info("暂无录制完成的视频需要上传。")
            return
        priority = load_showroom_priority(_load_config() or {})
        mp4_files = _pending_upload_order(mp4_files, priority)
        sent = load_sent_registry()

        # Older Telegram receipts predate the source-bound delivery manifest.
        # Reuse them only as a reason to skip a duplicate send; a cloud receipt
        # is still required before deleting those legacy files.
        held = [f for f in mp4_files if os.path.basename(f) in sent]
        for f in held:
            expected = _expected_targets(f)
            if expected is None:
                logging.warning(f"配置不可用，暂不处理已发送文件: {f}")
            elif expected & {"netdisk", "google_drive"}:
                _attempt_cloud_fallbacks(f, expected)
            try:
                held_fingerprint = _netdisk_source_fingerprint(f)
            except OSError:
                logging.warning("无法读取源文件身份，保留已发送文件: %s", f)
                continue
            can_delete, reason = safe_to_delete(f)
            if can_delete:
                logging.info(f"清理已发送文件: {f}（{reason}）")
                if _delete_if_unchanged(f, held_fingerprint):
                    forget_sent(os.path.basename(f))
                else:
                    logging.warning(f"删除前源文件身份或占用状态发生变化，保留: {f}")
            else:
                logging.info(f"继续保留已发送文件: {f}（{reason}）")

        pending = []
        for f in mp4_files:
            if os.path.basename(f) in sent:
                continue
            pending.append(f)
        if not pending:
            logging.info("没有待发送的新视频。")
            return
        logging.info("发现 %d 个待发送视频，按优先级和就绪时间选择一个。", len(pending))

        target_file = None
        for f in pending:
            candidate_expected = _expected_targets(f)
            if candidate_expected is None:
                continue
            # Import external receipts lazily before evaluating this candidate.
            if "bilibili" in candidate_expected:
                _sync_bilibili_receipt(f)
            if "acfun" in candidate_expected:
                _sync_acfun_receipt(f)
            if not _has_runnable_delivery(f, candidate_expected):
                logging.info("所有可用渠道仍在退避或需人工处理，跳过队首继续检查: %s", f)
                continue
            candidate_success = _successful_targets(f)
            if ("bilibili" in candidate_expected
                    and "bilibili" not in candidate_success
                    and not _bilibili_allows_telegram_fallback(f, candidate_expected)):
                continue
            if (candidate_expected & {"acfun"}) - _settled_targets(f):
                continue
            if is_file_stable(f):
                try:
                    valid, reason = probe_video(f)
                except Exception:
                    valid, reason = False, "probe_unexpected"
                if valid:
                    target_file = f
                    break
                discard_invalid_video(f, reason)
                continue
            logging.info(f"跳过正在写入: {f}")
        if target_file is None:
            logging.info(
                "没有可执行的待处理上传任务（候选 %d 个）；请查看上面的录制占用、冷却/退避或人工对账原因。",
                len(pending),
            )
            return
        logging.info(f"正在处理: {target_file}")

        expected = _expected_targets(target_file)
        if expected is None:
            logging.warning(f"配置不可用，保留待发送文件: {target_file}")
            return
        successful_targets = _successful_targets(target_file)
        failed_targets = _failed_targets(target_file)
        if "bilibili" in expected and "bilibili" not in successful_targets:
            if "bilibili" in failed_targets and "tg" in expected:
                logging.warning("B站本次失败，允许TG保底并继续保留B站重试资格: %s", target_file)
            else:
                logging.info("按严格顺序等待B站成功后才上传TG: %s", target_file)
                return
        pre_tg_pending = (expected & {"acfun"}) - _settled_targets(target_file)
        if pre_tg_pending:
            logging.info(f"按路由顺序等待 {sorted(pre_tg_pending)} 完成后才上传 TG: {target_file}")
            return

        confirmed_channels = _confirmed_delivery_channels(target_file)
        # Bilibili is not a Telegram receipt. Keep legacy sent-registry entries
        # from triggering duplicates, but only a source-bound TG receipt skips
        # the mandatory TG submission.
        delivered = "telegram" in confirmed_channels
        tg_fingerprint = _netdisk_source_fingerprint(target_file) if os.path.exists(target_file) else None
        tg_sha256 = _file_digest(target_file, "sha256") if os.path.exists(target_file) else None
        early_clouds = {
            target for target, platform in (("netdisk", "openlist"), ("google_drive", "google_drive"))
            if target in expected and priority.target(platform) < priority.target("telegram")
        } if "tg" in expected else set()
        if early_clouds:
            delivered = _attempt_cloud_fallbacks(target_file, early_clouds) or delivered
        telegram_sent = False
        if ("telegram" not in confirmed_channels and "tg" in expected
                and os.path.basename(target_file) not in load_sent_registry()
                and _telegram_channel_due(target_file)):
            try:
                with source_lock(target_file, exclusive=False, blocking=True):
                    telegram_sent = send_to_tg_bot_api(target_file)
            except (BlockingIOError, OSError) as exc:
                logging.warning("无法取得 Telegram 上传源文件锁，留待下轮: %s", exc)
        if telegram_sent:
            # Record before deciding on deletion so a crash in between can
            # never cause a duplicate Telegram post.
            remember_sent(os.path.basename(target_file))
            if (os.path.exists(target_file)
                    and tg_fingerprint == _netdisk_source_fingerprint(target_file)
                    and tg_sha256 == _file_digest(target_file, "sha256")):
                _record_verified_delivery(target_file, "telegram", size=os.path.getsize(target_file), receipt_contract_version=1)
                delivered = True
            else:
                logging.error("Telegram 完成后源文件发生变化，不能据此删除: %s", target_file)
            if not os.path.exists(target_file):
                logging.info(f"TG 发送成功，本地文件已不存在，跳过删除: {target_file}")
                forget_sent(os.path.basename(target_file))
        later_targets = expected - early_clouds
        if later_targets & {"netdisk", "google_drive"}:
            delivered = _attempt_cloud_fallbacks(target_file, later_targets) or delivered
        if os.path.exists(target_file):
            can_delete, reason = safe_to_delete(target_file)
            if can_delete:
                logging.info("删除门禁允许清理源文件: %s (%s)", target_file, reason)
                if _delete_if_unchanged(target_file, tg_fingerprint):
                    forget_sent(os.path.basename(target_file))
                else:
                    logging.warning("删除前源文件身份或占用状态发生变化，保留: %s", target_file)
            else:
                logging.info("尚无可验证的成功渠道，保留源文件: %s (%s)", target_file, reason)
        if "tg" in expected and not delivered:
            logging.error(f"TG 发送失败，保留文件: {target_file}")
        logging.info("本次上传周期执行完毕。")
    except Exception:
        run_status = "failed"
        raise
    finally:
        heartbeat_stop.set()
        heartbeat_thread.join(timeout=2)
        try:
            _write_upload_heartbeat(run_status)
        except OSError:
            logging.error("上传业务最终心跳写入失败")
        try:
            _write_pipeline_projection(glob.glob("videos/*.mp4"))
        except Exception as exc:
            logging.warning("刷新Showroom三渠道状态失败: %s", exc)
        release_lock(lock_file)
