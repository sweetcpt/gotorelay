import json
import logging
import os
import tempfile
import hashlib
import inspect
import random
import threading
import time
from datetime import datetime, timezone
from contextlib import contextmanager
from dataclasses import dataclass
from itertools import count
from math import isfinite
from pathlib import Path
from queue import Empty, PriorityQueue

import ffmpeg
import requests
import yaml
from yaml.nodes import MappingNode
from biliup.plugins.bili_webup import BiliBili, Data
from requests.adapters import HTTPAdapter
from urllib3.util.retry import Retry
from webdav4.client import Client

from .gotobot_bilibili import ReceiptPending, delegate
from .media_lock import source_lock
from ..utils.transfer_priority import load_showroom_priority

ACFUN_TITLE_LIMIT = 50
ACFUN_DESCRIPTION_LIMIT = 1000
ACFUN_TAG_LIMIT = 6
ACFUN_CHANNEL_ID = 129
ACFUN_MAX_COOKIE_BYTES = 1 * 1024 * 1024
ACFUN_MAX_RESPONSE_BYTES = 2 * 1024 * 1024
ACFUN_TAGS = ["showroom"]
BILI_UPOS_DEFAULT_CHUNK_SIZE = 10 * 1024 * 1024
BILI_SOURCE_FINGERPRINT_CACHE = {}
BILI_SOURCE_FINGERPRINT_CACHE_LOCK = threading.Lock()
BILI_RETRY_BACKOFF_SECONDS = (5 * 60, 15 * 60, 30 * 60, 60 * 60, 2 * 60 * 60, 4 * 60 * 60, 6 * 60 * 60)
BILI_RECEIPT_BACKOFF_SECONDS = (10, 30, 60, 120, 300)
# Account-level cooldown after Bilibili code 601 ("upload too fast"). biliup
# reports this as a temporary account/API rate limit: stop all uploads and rest.
BILI_RATE_LIMIT_COOLDOWN_SECONDS = (30 * 60, 60 * 60, 2 * 60 * 60, 4 * 60 * 60, 6 * 60 * 60)
BILI_RATE_LIMIT_LEVEL_RESET_SECONDS = 24 * 60 * 60
BILI_RATE_LIMIT_CODE = 601
BILI_MIN_DELAY_SECONDS = 4 * 3600
BILI_MAX_DELAY_SECONDS = 15 * 86400
# The pinned Python SDK exposes these lines and the web submit API.
BILI_LEGACY_LINES = {"auto", "bda", "bda2", "bldsa", "tx", "txa"}
BILI_TEMPLATE_FIELDS = ("tid", "copyright", "dtime", "delay_seconds", "line", "submit", "dynamic", "no_reprint")
ACFUN_USER_AGENT = (
    "Mozilla/5.0 (Windows NT 10.0; Win64; x64) "
    "AppleWebKit/537.36 (KHTML, like Gecko) "
    "Chrome/135.0.0.0 Safari/537.36"
)


class BiliRateLimited(RuntimeError):
    """Bilibili answered UPOS preupload with code 601 (upload rate limit)."""


def _is_bili_rate_limited(exc):
    seen = set()
    while exc is not None and id(exc) not in seen:
        if isinstance(exc, BiliRateLimited):
            return True
        seen.add(id(exc))
        exc = exc.__cause__ or exc.__context__
    return False


def _install_upos_chunk_size_fallback(bili):
    """Use biliup's in-code 10 MiB default when a valid UPOS response omits it."""
    upos_method = getattr(type(bili), "upos", None)
    if not inspect.iscoroutinefunction(upos_method):
        return False
    if getattr(bili, "_showroom_upos_chunk_size_fallback", False):
        return True

    original_upos = bili.upos

    async def upos_with_default_chunk_size(file, total_size, response, tasks=3):
        required = ("auth", "endpoint", "biz_id", "upos_uri")
        if isinstance(response, dict) and "chunk_size" not in response:
            missing = [name for name in required if response.get(name) in (None, "")]
            if missing and response.get("code") == BILI_RATE_LIMIT_CODE:
                logging.error("Bilibili UPOS preupload rate limited (code=601)")
                raise BiliRateLimited("Bilibili UPOS preupload rate limited (code=601)")
            if not missing:
                response = dict(response)
                response["chunk_size"] = BILI_UPOS_DEFAULT_CHUNK_SIZE
                logging.warning(
                    "Bilibili UPOS response omitted chunk_size; using the SDK's 10 MiB default"
                )
            else:
                code = response.get("code")
                if not isinstance(code, int) or isinstance(code, bool):
                    code = "unavailable"
                logging.error(
                    "Bilibili UPOS response omitted chunk_size and required fields: %s; code=%s; keys=%s",
                    ",".join(missing), code, ",".join(sorted(str(key) for key in response.keys())),
                )
        return await original_upos(file, total_size, response, tasks=tasks)

    bili.upos = upos_with_default_chunk_size
    bili._showroom_upos_chunk_size_fallback = True
    return True


class _UniqueShowroomBiliLoader(yaml.SafeLoader):
    """Safe YAML loader that rejects repeated explicit mapping keys.

    Merge keys are left to SafeLoader's normal flattening rules, so anchors and
    explicit overrides retain their standard YAML behavior.
    """

    def construct_mapping(self, node, deep=False):
        if isinstance(node, MappingNode):
            seen = set()
            for key_node, _ in node.value:
                if key_node.tag == "tag:yaml.org,2002:merge":
                    continue
                key = self.construct_object(key_node, deep=deep)
                try:
                    duplicate = key in seen
                    seen.add(key)
                except TypeError:
                    raise ValueError("unhashable YAML mapping key") from None
                if duplicate:
                    raise ValueError("duplicate YAML mapping key")
        return super().construct_mapping(node, deep=deep)


class AcFunVerificationRequired(RuntimeError):
    def __init__(self, verification_url=""):
        self.verification_url = str(verification_url or "")
        super().__init__("AcFun SMS verification required before submission (result=400011)")


def _acfun_verification_url(payload):
    if not isinstance(payload, dict):
        return ""
    details = payload.get("errMsg") or payload.get("error") or {}
    if not isinstance(details, dict):
        details = {}
    code = details.get("result", payload.get("result"))
    error_url = details.get("error_url", payload.get("error_url", ""))
    if str(code) != "400011" or "verify-sms-unified" not in str(error_url).lower():
        return ""
    return str(error_url)


def _is_acfun_verification_challenge(payload):
    return bool(_acfun_verification_url(payload))


def bili_upload_tasks(raw_value):
    try:
        return max(1, min(32, int("3" if raw_value in (None, "") else raw_value)))
    except (TypeError, ValueError):
        return 3


def bili_remote_identifier(receipt):
    """Read a Bilibili video ID from either an API envelope or a direct result."""
    fields = ("bvid", "aid", "arc_aid")
    if isinstance(receipt, dict):
        payloads = (receipt.get("data"), receipt)
    else:
        payloads = (getattr(receipt, "data", None), receipt)
    for payload in payloads:
        if payload is None:
            continue
        if isinstance(payload, dict):
            values = (payload.get(field) for field in fields)
        else:
            values = (getattr(payload, field, None) for field in fields)
        for value in values:
            if value is None:
                continue
            value = str(value).strip()
            if value:
                return value
    return ""


def compact_text(text, max_len):
    text = " ".join(str(text or "").split())
    if not text or max_len <= 0:
        return ""
    if len(text) <= max_len:
        return text
    if max_len <= 3:
        return text[:max_len]
    return text[: max_len - 3] + "..."


def format_bytes(num_bytes):
    value = float(num_bytes)
    for unit in ("B", "KB", "MB", "GB", "TB"):
        if value < 1024 or unit == "TB":
            return f"{value:.1f}{unit}"
        value /= 1024
    return f"{num_bytes}B"


def _webdav_setting(config, key):
    if config is None:
        return ""
    if isinstance(config, dict):
        return str(config.get(key, "") or "")
    return str(getattr(config, key, "") or "")


class AcfunUploader:
    def __init__(self, cookie_file="ac_cookies.json"):
        self.cookie_file = cookie_file
        self.session = requests.Session()
        self.session.headers.update(
            {
                "User-Agent": ACFUN_USER_AGENT,
                "Accept": "application/json, text/plain, */*",
                "Accept-Language": "zh-CN,zh;q=0.9",
                "Origin": "https://member.acfun.cn",
                "Referer": "https://member.acfun.cn/",
            }
        )
        self.login_status_url = "https://member.acfun.cn/rest/pc-direct/user/personalInfo"
        self.token_url = "https://member.acfun.cn/video/api/getKSCloudToken"
        self.fragment_url = "https://upload.kuaishouzt.com/api/upload/fragment"
        self.complete_url = "https://upload.kuaishouzt.com/api/upload/complete"
        self.finish_url = "https://member.acfun.cn/video/api/uploadFinish"
        self.create_video_url = "https://member.acfun.cn/video/api/createVideo"
        self.create_douga_url = "https://member.acfun.cn/video/api/createDouga"
        self.qiniu_url = "https://member.acfun.cn/common/api/getQiniuToken"
        self.cover_url = "https://member.acfun.cn/common/api/getUrlAfterUpload"

    def _load_netscape_cookies(self, content):
        cookie_count = 0
        for line in content.splitlines():
            line = line.strip()
            if not line or line.startswith("#"):
                continue
            parts = line.split("\t")
            if len(parts) < 7:
                continue
            self.session.cookies.set(
                name=parts[5],
                value=parts[6],
                domain=parts[0],
                path=parts[2] or "/",
                secure=parts[3].upper() == "TRUE",
            )
            cookie_count += 1
        return cookie_count

    def load_cookies(self):
        cookie_path = Path(self.cookie_file)
        if not cookie_path.is_file():
            logging.error("AcFun cookie file not found: %s", cookie_path)
            return False

        with cookie_path.open("rb") as cookie_file:
            raw = cookie_file.read(ACFUN_MAX_COOKIE_BYTES + 1)
        if len(raw) > ACFUN_MAX_COOKIE_BYTES:
            logging.error("AcFun cookie file exceeds size limit: %s", cookie_path)
            return False
        content = raw.decode("utf-8").strip()
        if not content:
            logging.error("AcFun cookie file is empty: %s", cookie_path)
            return False

        try:
            if content.startswith("[") or content.startswith("{"):
                cookie_items = json.loads(content)
                for cookie in cookie_items:
                    self.session.cookies.set(
                        cookie["name"],
                        cookie["value"],
                        domain=cookie.get("domain", ""),
                        path=cookie.get("path", "/"),
                    )
            else:
                loaded_count = self._load_netscape_cookies(content)
                if loaded_count <= 0:
                    logging.error("AcFun cookie file contains no valid Netscape cookies: %s", cookie_path)
                    return False
        except Exception as exc:
            logging.error("failed to load AcFun cookies from %s: %s", cookie_path, exc)
            return False

        return self.test_login()

    def test_login(self):
        try:
            response = self.session.get(self.login_status_url, stream=True, allow_redirects=False, timeout=15)
            if response.status_code != 200:
                response.close()
                logging.error("AcFun login check returned HTTP %s", response.status_code)
                return False

            try:
                payload = self._parse_json_response(response)
            except ValueError:
                logging.error("AcFun account verification endpoint returned non-JSON response")
                return False
        except Exception as exc:
            logging.error("failed to verify AcFun login: %s", exc)
            return False
        return isinstance(payload, dict) and payload.get("result") == 0

    @staticmethod
    def _parse_json_response(response):
        raw = bytearray()
        try:
            response.raise_for_status()
            for chunk in response.iter_content(chunk_size=65536):
                if len(raw) + len(chunk) > ACFUN_MAX_RESPONSE_BYTES:
                    raise RuntimeError("AcFun API response exceeds size limit")
                raw.extend(chunk)
            return json.loads(raw)
        finally:
            response.close()

    @staticmethod
    def _build_retry_session():
        session = requests.Session()
        retry = Retry(
            total=3,
            backoff_factor=1,
            status_forcelist=[429, 500, 502, 503, 504],
        )
        adapter = HTTPAdapter(max_retries=retry)
        session.mount("http://", adapter)
        session.mount("https://", adapter)
        return session

    def get_token(self, filename, filesize):
        response = self.session.post(
            self.token_url,
            data={"fileName": filename, "size": filesize, "template": "1"},
            stream=True, allow_redirects=False, timeout=30,
        )
        payload = self._parse_json_response(response)
        task_id = payload.get("taskId")
        token = payload.get("token")
        upload_config = payload.get("uploadConfig", {})
        part_size = upload_config.get("partSize") if isinstance(upload_config, dict) else None
        if not task_id or not token or not part_size:
            raise RuntimeError(f"AcFun get token failed: {payload}")
        part_size = int(part_size)
        if not 0 < part_size <= 32 * 1024 * 1024:
            raise RuntimeError("AcFun returned an unsafe upload chunk size")
        return int(task_id), token, part_size

    def upload_chunk(self, block, fragment_id, upload_token):
        response = self._build_retry_session().post(
            self.fragment_url,
            params={"fragment_id": fragment_id, "upload_token": upload_token},
            data=block,
            headers={
                "Content-Type": "application/octet-stream",
                "User-Agent": ACFUN_USER_AGENT,
                "Accept": "*/*",
                "Connection": "keep-alive",
            },
            stream=True, allow_redirects=False, timeout=(30, 120),
        )
        payload = self._parse_json_response(response)
        if payload.get("result") != 1:
            raise RuntimeError(f"AcFun fragment upload failed: {payload}")

    def complete_upload(self, fragment_count, upload_token):
        response = self._build_retry_session().post(
            self.complete_url,
            params={"fragment_count": fragment_count, "upload_token": upload_token},
            headers={
                "Content-Length": "0",
                "User-Agent": ACFUN_USER_AGENT,
                "Accept": "*/*",
                "Connection": "keep-alive",
            },
            stream=True, allow_redirects=False, timeout=(30, 60),
        )
        payload = self._parse_json_response(response)
        if payload.get("result") != 1:
            raise RuntimeError(f"AcFun complete upload failed: {payload}")

    def upload_finish(self, task_id):
        response = self.session.post(self.finish_url, data={"taskId": task_id}, stream=True, allow_redirects=False, timeout=30)
        payload = self._parse_json_response(response)
        if payload.get("result") != 0:
            raise RuntimeError(f"AcFun upload finish failed: {payload}")

    def create_video(self, video_key, filename):
        response = self.session.post(
            self.create_video_url,
            data={
                "videoKey": video_key,
                "fileName": filename,
                "vodType": "ksCloud",
            },
            headers={
                "Origin": "https://member.acfun.cn",
                "Referer": "https://member.acfun.cn/upload-video",
            },
            stream=True, allow_redirects=False, timeout=30,
        )
        payload = self._parse_json_response(response)
        if payload.get("result") != 0 or not payload.get("videoId"):
            raise RuntimeError(f"AcFun create video failed: {payload}")
        self.upload_finish(video_key)
        return int(payload["videoId"])

    def upload_cover(self, image_path):
        logging.info("AcFun cover upload started: %s", image_path)
        suffix = Path(image_path).suffix.lower()
        if suffix not in {".jpg", ".jpeg", ".png", ".webp"}:
            suffix = ".jpg"
        file_name = f"{random.getrandbits(64):016x}{'.jpg' if suffix == '.jpeg' else suffix}"
        response = self.session.post(self.qiniu_url, data={"fileName": file_name}, stream=True, allow_redirects=False, timeout=30)
        payload = self._parse_json_response(response)
        token = payload.get("info", {}).get("token") if isinstance(payload, dict) else None
        if not token:
            raise RuntimeError(f"AcFun cover token failed: {payload}")

        fragments = 0
        with open(image_path, "rb") as file_obj:
            while block := file_obj.read(4 * 1024 * 1024):
                self.upload_chunk(block, fragments, token)
                fragments += 1
        if not fragments:
            raise ValueError("AcFun cover is empty")
        self.complete_upload(fragments, token)

        response = self.session.post(
            self.cover_url,
            data={"bizFlag": "web-douga-cover", "token": token},
            stream=True, allow_redirects=False, timeout=30,
        )
        payload = self._parse_json_response(response)
        cover_url = payload.get("url") if isinstance(payload, dict) else None
        if not cover_url:
            raise RuntimeError(f"AcFun cover url failed: {payload}")
        logging.info("AcFun cover upload finished")
        return cover_url

    def create_douga(self, file_path, title, channel_id, cover_path, desc="", tags=None, original_url=""):
        tags = list(tags or [])
        file_name = os.path.basename(file_path)
        file_size = os.path.getsize(file_path)
        task_id, upload_token, part_size = self.get_token(file_name, file_size)
        fragment_count = (file_size + part_size - 1) // part_size
        if not fragment_count:
            raise ValueError("AcFun video is empty")
        logging.info(
            "AcFun video upload started: %s (%s, %s chunk%s)",
            file_name,
            format_bytes(file_size),
            fragment_count,
            "" if fragment_count == 1 else "s",
        )
        next_progress_marker = 10

        with open(file_path, "rb") as file_obj:
            for fragment_id in range(fragment_count):
                chunk_data = file_obj.read(part_size)
                if len(chunk_data) != min(part_size, file_size - fragment_id * part_size):
                    raise RuntimeError("AcFun video length changed during upload")
                self.upload_chunk(chunk_data, fragment_id, upload_token)
                progress = int(((fragment_id + 1) / fragment_count) * 100)
                if progress >= next_progress_marker or fragment_id + 1 == fragment_count:
                    logging.info(
                        "AcFun video upload progress: %s%% (%s/%s)",
                        progress,
                        fragment_id + 1,
                        fragment_count,
                    )
                    while progress >= next_progress_marker:
                        next_progress_marker += 10

            if file_obj.read(1):
                raise RuntimeError("AcFun video length changed during upload")
        logging.info("AcFun video upload finishing on server")
        self.complete_upload(fragment_count, upload_token)
        video_id = self.create_video(task_id, file_name)
        cover_url = self.upload_cover(cover_path)
        logging.info("AcFun submit request started")
        payload = {
            "title": title,
            "description": desc,
            "tagNames": json.dumps(tags, ensure_ascii=False),
            "creationType": 1 if original_url else 3,
            "channelId": int(channel_id),
            "coverUrl": cover_url,
            "videoInfos": json.dumps([{"videoId": video_id, "title": title}], ensure_ascii=False),
            "isJoinUpCollege": "0",
            "isSyncKs": "0",
            "originalDeclare": "0" if original_url else "1",
        }
        if original_url:
            payload["originalLinkUrl"] = original_url

        response = self.session.post(
            self.create_douga_url,
            data=payload,
            headers={
                "Origin": "https://member.acfun.cn",
                "Referer": "https://member.acfun.cn/upload-video",
            },
            stream=True, allow_redirects=False, timeout=30,
        )
        result = self._parse_json_response(response)
        if result.get("result") == 0 and "dougaId" in result:
            logging.info("AcFun submit succeeded: ac%s", result["dougaId"])
            return True, {"ac_number": result["dougaId"], "title": title, "cover_url": cover_url}
        verification_url = _acfun_verification_url(result)
        if verification_url:
            raise AcFunVerificationRequired(verification_url)

        error_msg = result.get("error_msg") or result.get("msg") or result.get("err_msg") or result
        return False, error_msg

    def upload_video(self, video_file_path, cover_file_path, title, description, tags, channel_id, original_url=""):
        if not self.load_cookies():
            return False, "AcFun login failed, please check your cookie file"

        if not os.path.exists(video_file_path):
            return False, f"video file not found: {video_file_path}"
        if not os.path.exists(cover_file_path):
            return False, f"cover file not found: {cover_file_path}"

        safe_title = compact_text(title, ACFUN_TITLE_LIMIT)
        safe_desc = compact_text(description, ACFUN_DESCRIPTION_LIMIT)
        safe_tags = [compact_text(tag, 20) for tag in list(tags or []) if compact_text(tag, 20)][:ACFUN_TAG_LIMIT]
        return self.create_douga(
            file_path=video_file_path,
            title=safe_title,
            channel_id=channel_id,
            cover_path=cover_file_path,
            desc=safe_desc,
            tags=safe_tags,
            original_url=original_url,
        )


class UploadTask:
    def __init__(self, max_attempts=3, expected_targets=None):
        self.max_attempts = max(1, int(max_attempts))
        self.attempt_count = 0
        self.status = "pending"
        self.last_error = ""
        self.expected_targets = tuple(sorted(set(expected_targets or [])))
        self.remote_receipt = ""
        self.outcome = "pending"
        self.outcome_uncertain = False
        self.expected_source_fingerprint = ""
        self.retry_cycle = 0
        self.next_retry_at = 0.0
        self.rate_limited = False

    def metadata(self):
        return {}

    def source_fingerprint(self):
        path = getattr(self, "file_path", None) or getattr(self, "from_path", None)
        if not path:
            return ""
        try:
            path = os.path.realpath(path)
            before = os.stat(path)
            identity = (
                path,
                before.st_dev,
                before.st_ino,
                before.st_size,
                getattr(before, "st_mtime_ns", int(before.st_mtime * 1_000_000_000)),
                getattr(before, "st_ctime_ns", int(before.st_ctime * 1_000_000_000)),
            )
        except OSError:
            return ""
        with BILI_SOURCE_FINGERPRINT_CACHE_LOCK:
            cached = BILI_SOURCE_FINGERPRINT_CACHE.get(identity)
        if cached is not None:
            return cached

        try:
            digest = hashlib.sha256()
            with open(path, "rb") as file_obj:
                while chunk := file_obj.read(1024 * 1024):
                    digest.update(chunk)
        except OSError:
            return ""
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
            getattr(after, "st_mtime_ns", int(after.st_mtime * 1_000_000_000)),
            getattr(after, "st_ctime_ns", int(after.st_ctime * 1_000_000_000)),
        )
        if identity == after_identity:
            with BILI_SOURCE_FINGERPRINT_CACHE_LOCK:
                BILI_SOURCE_FINGERPRINT_CACHE[identity] = result
                while len(BILI_SOURCE_FINGERPRINT_CACHE) > 32:
                    BILI_SOURCE_FINGERPRINT_CACHE.pop(next(iter(BILI_SOURCE_FINGERPRINT_CACHE)))
        return result

    def describe(self):
        details = ", ".join(f"{key}={value}" for key, value in self.metadata().items() if value != "")
        return f"{self.__class__.__name__}({details})"

    def run(self, *, check_source_before=True):
        self.attempt_count += 1
        self.status = "running"
        if check_source_before:
            current_fingerprint = self.source_fingerprint()
            if self.expected_source_fingerprint and current_fingerprint != self.expected_source_fingerprint:
                self.status = "failed"
                self.outcome = "failed"
                self.last_error = "source fingerprint changed before upload"
                raise RuntimeError(self.last_error)
            if not self.expected_source_fingerprint:
                self.expected_source_fingerprint = current_fingerprint
        try:
            self.upload()
        except Exception as exc:
            self.outcome = "uncertain" if self.outcome_uncertain else "failed"
            self.status = self.outcome
            self.last_error = str(exc)
            raise

        if self.source_fingerprint() != self.expected_source_fingerprint:
            self.outcome_uncertain = True
            self.outcome = "uncertain"
            self.status = "uncertain"
            self.last_error = "source fingerprint changed during upload"
            raise RuntimeError(self.last_error)

        self.status = "success"
        self.outcome = "verified"
        self.last_error = ""


def _lookup_room_entry(mapping, room_url_key):
    if not isinstance(mapping, dict):
        return {}
    entry = mapping.get(room_url_key)
    if isinstance(entry, dict):
        return dict(entry)
    lowered = str(room_url_key or "").strip().lower()
    for key, value in mapping.items():
        if str(key or "").strip().lower() == lowered and isinstance(value, dict):
            return dict(value)
    return {}


def _parse_bili_int(value, field_name, default):
    if value is None:
        return default
    if isinstance(value, bool) or not isinstance(value, int):
        raise ValueError(f"invalid Bilibili {field_name}: {value!r}")
    return value


def _validate_bili_delay_seconds(value):
    if value is None:
        return 0
    if isinstance(value, bool) or not isinstance(value, int):
        raise ValueError("invalid Bilibili delay_seconds")
    if value != 0 and (value < BILI_MIN_DELAY_SECONDS or value > BILI_MAX_DELAY_SECONDS):
        raise ValueError(
            f"Bilibili delay_seconds must be 0 or between {BILI_MIN_DELAY_SECONDS} and {BILI_MAX_DELAY_SECONDS}"
        )
    return value


@dataclass
class _BiliDataNoReprint(Data):
    # biliup's submit_web serializes dataclass fields, not dynamic attributes.
    no_reprint: int = 1


class UploaderBili(UploadTask):
    def __init__(
        self,
        file_path,
        room_url_key,
        room_name,
        time_str,
        lines="AUTO",
        max_attempts=3,
        expected_targets=None,
        backend="legacy",
        delay_seconds=None,
        now_fn=None,
    ):
        super().__init__(max_attempts=max_attempts, expected_targets=expected_targets)
        if not isinstance(backend, str) or backend not in ("legacy", "gotobot"):
            raise ValueError("unknown Bilibili upload backend")
        self.backend = backend
        self._now_fn = now_fn
        self.gotobot_task_id = ""
        self.receipt_verified_at = ""
        self.remote_state = ""
        self.persist_intent = None
        self.file_path = file_path
        self.room_url_key = room_url_key
        self.room_name = room_name
        self.time_str = time_str
        self.lines = lines
        rule = self._load_bili_room_rule(room_url_key) if backend == "legacy" else {}
        self.bili_tags = list(rule.get("tags") or ["SHOWROOM"])[:ACFUN_TAG_LIMIT]
        tid = _parse_bili_int(rule.get("tid"), "tid", 137)
        if tid < 0:
            raise ValueError(f"invalid Bilibili tid: {tid}")
        self.bili_tid = tid or 137
        self.bili_desc = str(rule.get("desc") or "")
        self.bili_source = str(rule.get("source") or f"https://www.showroom-live.com/r/{room_url_key}")
        self.bili_title_tpl = str(rule.get("title_tpl") or "")
        copyright_val = _parse_bili_int(rule.get("copyright"), "copyright", 2)
        if copyright_val not in (0, 1, 2):
            raise ValueError(f"invalid Bilibili copyright: {copyright_val}")
        self.bili_copyright = copyright_val or 2

        raw_line = rule.get("line")
        if raw_line is not None and not isinstance(raw_line, str):
            raise ValueError(f"invalid Bilibili upload line: {raw_line!r}")
        rule_line = str(raw_line or "").strip().lower()
        if rule_line:
            if rule_line not in BILI_LEGACY_LINES:
                raise ValueError("legacy Bilibili backend does not support the configured upload line")
            self.lines = rule_line

        raw_submit = rule.get("submit")
        if raw_submit is not None and not isinstance(raw_submit, str):
            raise ValueError(f"invalid Bilibili submit mode: {raw_submit!r}")
        rule_submit = str(raw_submit or "").strip().lower()
        if rule_submit not in ("", "web"):
            raise ValueError("legacy Bilibili backend supports only web submission")
        self.bili_submit = rule_submit or "web"

        self.bili_dynamic = str(rule.get("dynamic") or "").strip()
        raw_no_reprint = rule.get("no_reprint")
        if raw_no_reprint is None:
            self.bili_no_reprint = False
        elif isinstance(raw_no_reprint, bool):
            self.bili_no_reprint = raw_no_reprint
        elif isinstance(raw_no_reprint, int) and raw_no_reprint in (0, 1):
            self.bili_no_reprint = bool(raw_no_reprint)
        else:
            raise ValueError(f"invalid Bilibili no_reprint: {raw_no_reprint!r}")

        legacy_dtime = rule.get("dtime")
        has_dtime = "dtime" in rule
        has_delay = "delay_seconds" in rule
        marker_present = "dtime_source" in rule
        marker = rule.get("dtime_source")
        if marker_present and marker != "showroom-v0.2.3-relative":
            raise ValueError("unknown legacy Bilibili dtime provenance marker")
        if marker_present and (not has_dtime or legacy_dtime in (None, 0)):
            raise ValueError("legacy Bilibili dtime provenance marker requires a nonzero dtime")
        if has_dtime and has_delay:
            raise ValueError("ambiguous Bilibili rule has both dtime and delay_seconds; resolve it locally before upload")
        if has_dtime and legacy_dtime is None:
            raise ValueError("invalid legacy Bilibili dtime")
        if has_delay and rule.get("delay_seconds") is None:
            raise ValueError("invalid Bilibili delay_seconds")
        if legacy_dtime is not None and (isinstance(legacy_dtime, bool) or not isinstance(legacy_dtime, int)):
            raise ValueError("invalid legacy Bilibili dtime")
        if legacy_dtime not in (None, 0):
            if marker != "showroom-v0.2.3-relative":
                raise ValueError("ambiguous legacy Bilibili dtime; verify its source and add dtime_source: showroom-v0.2.3-relative only for v0.2.3 relative seconds")
            raw_delay = legacy_dtime
        elif has_delay:
            raw_delay = rule.get("delay_seconds")
        else:
            raw_delay = legacy_dtime
        configured_delay = _validate_bili_delay_seconds(raw_delay)
        if delay_seconds is not None:
            configured_delay = _validate_bili_delay_seconds(delay_seconds)
        self.bili_delay_seconds = configured_delay

    def metadata(self):
        meta = {
            "target": "bilibili",
            "file_path": self.file_path,
            "room_url_key": self.room_url_key,
            "room_name": self.room_name,
            "time_str": self.time_str,
            "lines": self.lines,
            "backend": self.backend,
            "gotobot_task_id": self.gotobot_task_id,
            "receipt_verified_at": self.receipt_verified_at,
            "remote_state": self.remote_state,
        }
        if self.backend == "legacy":
            meta["delay_seconds"] = self.bili_delay_seconds
        return meta

    def display_time_str(self):
        return self.time_str.replace("_", " ")

    @staticmethod
    def _load_bili_room_rule(room_url_key):
        merged = {}
        acfun_path = Path.cwd() / "acfun" / "rules.json"
        if not acfun_path.is_file():
            logging.warning("bili rules missing: %s", acfun_path)
        else:
            try:
                data = json.loads(acfun_path.read_text(encoding="utf-8"))
                merged.update(_lookup_room_entry(data, room_url_key))
            except Exception as exc:
                logging.warning("failed to load bili rules: %s", exc)

        config_path = Path.cwd() / "config.json"
        rules_file = ""
        if config_path.is_file():
            try:
                config = json.loads(config_path.read_text(encoding="utf-8"))
                rules_file = (config.get("biliup") or {}).get("rules_file", "")
            except (AttributeError, OSError, ValueError):
                raise ValueError("failed to load Showroom Bilibili configuration") from None
            if not isinstance(rules_file, str):
                raise ValueError("Showroom Bilibili rules_file must be a path")
        yaml_path = Path(rules_file) if rules_file else Path.cwd() / "biliup_config.yaml"
        if rules_file or yaml_path.is_file():
            try:
                yaml_data = yaml.load(
                    yaml_path.read_text(encoding="utf-8"),
                    Loader=_UniqueShowroomBiliLoader,
                )
            except (OSError, ValueError, yaml.YAMLError):
                raise ValueError("failed to load Showroom Bilibili YAML rules") from None
            if yaml_data is not None:
                if not isinstance(yaml_data, dict):
                    raise ValueError("biliup_config.yaml root must be a mapping")
                streamers = yaml_data.get("streamers")
                if streamers is not None:
                    if not isinstance(streamers, dict):
                        raise ValueError("biliup_config.yaml streamers must be a mapping")
                    bili_entry = _lookup_room_entry(streamers, room_url_key)
                    if room_url_key in streamers or bili_entry:
                        for key in BILI_TEMPLATE_FIELDS:
                            merged.pop(key, None)
                        if bili_entry.get("title"):
                            merged["title_tpl"] = bili_entry["title"]
                        merged.update(bili_entry)
        return merged

    def _build_bili_title(self):
        time_disp = self.display_time_str()
        if self.bili_title_tpl:
            title = self.bili_title_tpl.replace("{title}", time_disp)
        else:
            title = f"【{self.room_name}】SHOWROOM {time_disp}"
        return compact_text(title, ACFUN_TITLE_LIMIT)

    def run(self):
        readback_only = self.backend == "gotobot" and bool(self.gotobot_task_id)
        # A pending poll does not need to hash the full local recording. A
        # final receipt still requires the original digest in Go and locally.
        return super().run(check_source_before=not readback_only)

    def upload(self):
        if self.backend == "gotobot":
            # Once delegated, a lost response is not permission to publish
            # through Python biliup or re-submit to GotoBot.
            self.outcome_uncertain = True
            try:
                self.remote_receipt, self.remote_state, self.receipt_verified_at = delegate(self)
            except ReceiptPending:
                raise
            except Exception:
                raise RuntimeError("GotoBot Bilibili delegation unverified; reconcile task before retry") from None
            self.outcome_uncertain = False
            return
        if self.backend != "legacy":
            raise ValueError("unknown Bilibili upload backend")
        delay_seconds = _validate_bili_delay_seconds(self.bili_delay_seconds)
        logging.info(
            "upload by biliup. room=%s title=%s tags=%s tid=%s",
            self.room_url_key,
            self._build_bili_title(),
            self.bili_tags,
            self.bili_tid,
        )
        video = _BiliDataNoReprint() if self.bili_no_reprint else Data()
        video.title = self._build_bili_title()
        video.desc = self.bili_desc or self.bili_source
        video.source = self.bili_source or f"https://www.showroom-live.com/r/{self.room_url_key}"
        video.tid = self.bili_tid
        video.set_tag(self.bili_tags)
        video.copyright = self.bili_copyright
        if self.bili_dynamic:
            video.dynamic = self.bili_dynamic
        submit_started = False
        try:
            with BiliBili(video) as bili:
                bili.login(persistence_path="", user_cookie="cookies.json")
                _install_upos_chunk_size_fallback(bili)
                try:
                    chunk_tasks = bili_upload_tasks(os.environ.get("SHOWROOM_BILI_UPLOAD_TASKS", "3"))
                except (TypeError, ValueError):
                    chunk_tasks = 3
                video_part = bili.upload_file(self.file_path, lines=self.lines, tasks=chunk_tasks)
                video.append(video_part)
                if delay_seconds > 0:
                    now_ts = int((self._now_fn or time.time)())
                    publish_at = now_ts + delay_seconds
                    video.delay_time(publish_at)
                    if video.dtime != publish_at:
                        raise ValueError("Bilibili SDK rejected the scheduled publication time")
                else:
                    video.dtime = None
                submit_started = True
                receipt = bili.submit(submit_api=self.bili_submit or "web")
                self.remote_receipt = bili_remote_identifier(receipt)
                if not self.remote_receipt:
                    self.outcome_uncertain = True
                    raise RuntimeError("Bilibili submit returned no remote identifier")
        except Exception as exc:
            # Failures before submit are safe to retry. Only a submit call with
            # no verifiable response has an ambiguous remote publication result.
            self.outcome_uncertain = submit_started
            self.rate_limited = (not submit_started) and _is_bili_rate_limited(exc)
            logging.error("bilibili upload error: %s", exc)
            raise RuntimeError("bilibili upload error") from exc


class UploaderAcfun(UploadTask):
    def __init__(
        self,
        file_path,
        room_url_key,
        room_name,
        time_str,
        cookie_file="ac_cookies.json",
        max_attempts=3,
        expected_targets=None,
    ):
        super().__init__(max_attempts=max_attempts, expected_targets=expected_targets)
        self.file_path = file_path
        self.room_url_key = room_url_key
        self.room_name = room_name
        self.time_str = time_str
        self.cookie_file = cookie_file
        rule = self._load_room_rule(room_url_key)
        # channel: config.json acfun_channel preferred, else package default
        self.channel_id = str(self._load_channel_id())
        self.tags = list(rule.get("tags") or ACFUN_TAGS)[:ACFUN_TAG_LIMIT]
        self.desc = str(rule.get("desc") or "")
        self.source = str(rule.get("source") or f"https://www.showroom-live.com/r/{room_url_key}")
        self.title_tpl = str(rule.get("title_tpl") or "")

    def metadata(self):
        return {
            "target": "acfun",
            "file_path": self.file_path,
            "room_url_key": self.room_url_key,
            "room_name": self.room_name,
            "time_str": self.time_str,
            "cookie_file": self.cookie_file,
            "channel_id": self.channel_id,
            "tags": self.tags,
        }

    def display_time_str(self):
        return self.time_str.replace("_", " ")

    def _build_cover_path(self):
        return str(Path(self.file_path).with_suffix(".acfun-cover.jpg"))

    def _generate_cover(self):
        cover_path = self._build_cover_path()
        for seek_seconds in (5, 0):
            kwargs = {"ss": seek_seconds} if seek_seconds else {}
            try:
                (
                    ffmpeg.input(self.file_path, **kwargs)
                    .output(cover_path, vframes=1, **{"q:v": 2})
                    .overwrite_output()
                    .run(capture_stdout=True, capture_stderr=True)
                )
                if os.path.exists(cover_path) and os.path.getsize(cover_path) > 0:
                    return cover_path
            except ffmpeg.Error as exc:
                logging.warning("failed to generate AcFun cover for %s: %s", self.file_path, exc)
        raise RuntimeError("failed to generate AcFun cover image")

    @staticmethod
    def _rules_path():
        # WorkingDirectory is /opt/showroom-recorder/config
        return Path.cwd() / "acfun" / "rules.json"

    @staticmethod
    def _config_path():
        return Path.cwd() / "config.json"

    @classmethod
    def _load_room_rule(cls, room_url_key):
        path = cls._rules_path()
        if not path.is_file():
            logging.warning("AcFun rules missing: %s", path)
            return {}
        try:
            data = json.loads(path.read_text(encoding="utf-8"))
        except Exception as exc:
            logging.warning("failed to load AcFun rules: %s", exc)
            return {}
        return data.get(room_url_key) or {}

    @classmethod
    def _load_channel_id(cls):
        path = cls._config_path()
        if path.is_file():
            try:
                cfg = json.loads(path.read_text(encoding="utf-8"))
                if cfg.get("acfun_channel"):
                    return int(cfg["acfun_channel"])
                nested = cfg.get("acfun") or {}
                if nested.get("channel_id"):
                    return int(nested["channel_id"])
            except Exception as exc:
                logging.warning("failed to read acfun_channel: %s", exc)
        return ACFUN_CHANNEL_ID

    def _build_title(self):
        # Align with biliup title template; {title} -> show time
        time_disp = self.display_time_str()
        if self.title_tpl:
            title = self.title_tpl.replace("{title}", time_disp)
        else:
            title = f"{self.room_name} SHOWROOM {time_disp}"
        return compact_text(title, ACFUN_TITLE_LIMIT)

    def upload(self):
        logging.info(
            "upload by acfun. room=%s title=%s tags=%s channel=%s",
            self.room_url_key,
            self._build_title(),
            self.tags,
            self.channel_id,
        )
        cover_path = self._generate_cover()
        try:
            uploader = AcfunUploader(cookie_file=self.cookie_file)
            success, result = uploader.upload_video(
                video_file_path=self.file_path,
                cover_file_path=cover_path,
                title=self._build_title(),
                description=self.desc or self.source,
                tags=self.tags,
                channel_id=int(self.channel_id),
                original_url=self.source or f"https://www.showroom-live.com/r/{self.room_url_key}",
            )
            if not success:
                raise RuntimeError(str(result))
            if isinstance(result, dict) and result.get("ac_number"):
                self.remote_receipt = "ac%s" % result["ac_number"]
        except AcFunVerificationRequired as exc:
            self.verification_url = exc.verification_url
            logging.error("AcFun submission requires SMS verification")
            raise
        except Exception as exc:
            logging.error("acfun upload error: %s", exc)
            raise RuntimeError(f"acfun upload error: {exc}") from exc
        finally:
            Path(cover_path).unlink(missing_ok=True)


class UploaderWebDav(UploadTask):
    def __init__(
        self,
        from_path,
        to_path,
        url,
        username="",
        password="",
        max_attempts=3,
        expected_targets=None,
    ):
        super().__init__(max_attempts=max_attempts, expected_targets=expected_targets)
        self.from_path = from_path
        self.to_path = to_path
        self.url = url
        self.username = username
        self.password = password

    def metadata(self):
        return {
            "target": "webdav",
            "from_path": self.from_path,
            "to_path": self.to_path,
            "credential_ref": "recorder_webdav_config",
        }

    def enable_delete_source_file(self):
        # Kept as a compatibility shim for older call sites. Source removal is
        # owned by the delivery coordinator's durable deletion authorization.
        return None

    def upload(self):
        logging.info("upload by webdav.")
        client = Client(base_url=self.url, auth=(self.username, self.password))
        try:
            client.upload_file(from_path=self.from_path, to_path=self.to_path)
        except Exception as exc:
            logging.error("webdav upload error: %s", exc)
            raise RuntimeError("webdav upload error") from exc



class UploadTaskLog:
    _path_locks_guard = threading.Lock()
    _path_locks = {}
    _process_lock_state = threading.local()

    def __init__(self, path="upload_failures.jsonl"):
        self.path = Path(path)
        lock_key = str(self.path.absolute())
        with self._path_locks_guard:
            self._lock = self._path_locks.setdefault(lock_key, threading.RLock())

    @contextmanager
    def _locked(self):
        lock_key = str(self.path.absolute())
        with self._lock:
            held = getattr(self._process_lock_state, "paths", set())
            if lock_key in held:
                yield
                return
            self.path.parent.mkdir(parents=True, exist_ok=True)
            lock_path = self.path.with_name(self.path.name + ".lock")
            lock_fd = os.open(str(lock_path), os.O_CREAT | os.O_RDWR, 0o600)
            locked_with = None
            try:
                if os.name == "nt":
                    import msvcrt
                    if os.fstat(lock_fd).st_size == 0:
                        os.write(lock_fd, b"\0")
                    os.lseek(lock_fd, 0, os.SEEK_SET)
                    msvcrt.locking(lock_fd, msvcrt.LK_LOCK, 1)
                    locked_with = (msvcrt, msvcrt.LK_UNLCK)
                else:
                    import fcntl
                    fcntl.flock(lock_fd, fcntl.LOCK_EX)
                    locked_with = (fcntl, fcntl.LOCK_UN)
                self._process_lock_state.paths = set(held) | {lock_key}
                yield
            finally:
                self._process_lock_state.paths = set(held)
                if locked_with:
                    module, operation = locked_with
                    try:
                        if os.name == "nt":
                            os.lseek(lock_fd, 0, os.SEEK_SET)
                            module.locking(lock_fd, operation, 1)
                        else:
                            module.flock(lock_fd, operation)
                    finally:
                        os.close(lock_fd)
                else:
                    os.close(lock_fd)

    @staticmethod
    def entry_key(entry):
        source_path = entry.get("file_path") or entry.get("from_path") or ""
        target = entry.get("target", "")
        return source_path, target

    def build_entry(self, uploader):
        source_fingerprint = str(getattr(uploader, "expected_source_fingerprint", "") or "")
        if not source_fingerprint:
            source_fingerprint = uploader.source_fingerprint()
        return {
            "timestamp": datetime.now(timezone.utc).isoformat(),
            "uploader": uploader.__class__.__name__,
            "status": uploader.status,
            "attempts": uploader.attempt_count,
            "max_attempts": uploader.max_attempts,
            "error": uploader.last_error,
            "outcome": getattr(uploader, "outcome", uploader.status),
            "remote_receipt": getattr(uploader, "remote_receipt", ""),
            "source_fingerprint": source_fingerprint,
            "expected_targets": list(uploader.expected_targets),
            "retry_cycle": int(getattr(uploader, "retry_cycle", 0) or 0),
            "next_retry_at": float(getattr(uploader, "next_retry_at", 0) or 0),
            "rate_limited": bool(getattr(uploader, "rate_limited", False)),
            "bili_cooldown_marker": getattr(uploader, "bili_cooldown_marker", None),
            **uploader.metadata(),
        }

    def record(self, uploader):
        self.upsert_entry(self.build_entry(uploader))

    def upsert_entry(self, entry):
        with self._locked():
            entries = self._read_entries_unlocked()
            new_key = self.entry_key(entry)
            updated = False
            for index, existing in enumerate(entries):
                if self.entry_key(existing) == new_key:
                    entries[index] = entry
                    updated = True
                    break
            if not updated:
                entries.append(entry)
            self._write_entries_unlocked(entries)

    def remove_entry(self, uploader):
        self.remove_by_key(self.entry_key(self.build_entry(uploader)))

    def remove_by_key(self, entry_key):
        with self._locked():
            entries = [entry for entry in self._read_entries_unlocked() if self.entry_key(entry) != entry_key]
            self._write_entries_unlocked(entries)

    def prune(self, predicate):
        with self._locked():
            entries = [entry for entry in self._read_entries_unlocked() if not predicate(entry)]
            self._write_entries_unlocked(entries)

    def read_entries(self):
        with self._locked():
            return self._read_entries_unlocked()

    def _read_entries_unlocked(self):
        if not self.path.exists():
            if self.path.with_name(self.path.name + ".corrupt").exists():
                raise RuntimeError("upload ledger is quarantined; explicit repair required")
            return []

        entries = []
        try:
            with self.path.open("r", encoding="utf-8") as file_obj:
                for line in file_obj:
                    line = line.strip()
                    if not line:
                        continue
                    entry = json.loads(line)
                    if not isinstance(entry, dict):
                        raise ValueError("upload ledger entry must be an object")
                    entries.append(entry)
        except (OSError, ValueError, json.JSONDecodeError) as exc:
            corrupt = self.path.with_name(self.path.name + ".corrupt")
            try:
                if not corrupt.exists():
                    self.path.replace(corrupt)
            except OSError:
                pass
            logging.error("upload ledger unreadable; preserving it and failing closed: %s", exc)
            raise RuntimeError("upload ledger is unreadable") from exc
        sanitized_entries = []
        changed = False
        for entry in entries:
            sanitized, entry_changed = self._sanitize_entry(entry)
            sanitized_entries.append(sanitized)
            changed = changed or entry_changed
        if changed:
            # Migrate legacy WebDAV rows in-place without discarding receipts.
            # Failure to scrub is an error so callers fail closed.
            self._write_entries_unlocked(sanitized_entries)
        return sanitized_entries

    @staticmethod
    def _sanitize_entry(entry):
        if entry.get("uploader") != "UploaderWebDav":
            return entry, False
        sanitized = dict(entry)
        changed = False
        for key in ("url", "username", "password", "delete_source_file"):
            if key in sanitized:
                del sanitized[key]
                changed = True
        if "credential_ref" not in sanitized:
            sanitized["credential_ref"] = "recorder_webdav_config"
            changed = True
        return sanitized, changed

    def write_entries(self, entries):
        with self._locked():
            self._write_entries_unlocked(entries)

    def _write_entries_unlocked(self, entries):
        fd, temp_name = tempfile.mkstemp(prefix=self.path.name + ".", dir=str(self.path.parent), text=True)
        try:
            with os.fdopen(fd, "w", encoding="utf-8") as file_obj:
                for entry in entries:
                    json.dump(entry, file_obj, ensure_ascii=False)
                    file_obj.write("\n")
                file_obj.flush()
                os.fsync(file_obj.fileno())
            os.replace(temp_name, self.path)
            if os.name != "nt":
                dir_fd = os.open(str(self.path.parent), os.O_RDONLY)
                try:
                    os.fsync(dir_fd)
                finally:
                    os.close(dir_fd)
        except Exception:
            try:
                os.unlink(temp_name)
            except OSError:
                pass
            raise

    def build_uploader(self, entry, webdav_config=None):
        uploader_type = entry.get("uploader")
        max_attempts = entry.get("max_attempts", 3)
        expected_targets = entry.get("expected_targets", [])

        if uploader_type == "UploaderBili":
            uploader = UploaderBili(
                file_path=entry["file_path"],
                room_url_key=entry["room_url_key"],
                room_name=entry.get("room_name", entry["room_url_key"]),
                time_str=entry.get("time_str", ""),
                lines=entry.get("lines", "AUTO"),
                max_attempts=max_attempts,
                expected_targets=expected_targets,
                backend=entry.get("backend", "legacy"),
                delay_seconds=entry.get("delay_seconds"),
            )
            uploader.gotobot_task_id = str(entry.get("gotobot_task_id") or "")
            uploader.expected_source_fingerprint = str(entry.get("source_fingerprint") or "")
            return self._restore_retry_state(uploader, entry)

        if uploader_type == "UploaderAcfun":
            uploader = UploaderAcfun(
                file_path=entry["file_path"],
                room_url_key=entry["room_url_key"],
                room_name=entry.get("room_name", entry["room_url_key"]),
                time_str=entry.get("time_str", ""),
                cookie_file=entry.get("cookie_file", "ac_cookies.json"),
                max_attempts=max_attempts,
                expected_targets=expected_targets,
            )
            return self._restore_retry_state(uploader, entry)

        if uploader_type == "UploaderWebDav":
            url = _webdav_setting(webdav_config, "url")
            username = _webdav_setting(webdav_config, "username")
            password = _webdav_setting(webdav_config, "password")
            if not url:
                return None
            uploader = UploaderWebDav(
                from_path=entry["from_path"],
                to_path=entry["to_path"],
                url=url,
                username=username,
                password=password,
                max_attempts=max_attempts,
                expected_targets=expected_targets,
            )
            return self._restore_retry_state(uploader, entry)

        return None

    @staticmethod
    def _restore_retry_state(uploader, entry):
        try:
            uploader.retry_cycle = max(0, int(entry.get("retry_cycle", 0) or 0))
            uploader.next_retry_at = max(0.0, float(entry.get("next_retry_at", 0) or 0))
        except (TypeError, ValueError):
            return None
        return uploader

    def retry_all(self, target=None, file_path=None, webdav_config=None):
        entries = self.read_entries()
        if target:
            entries = [entry for entry in entries if entry.get("target") == target]
        if file_path:
            entries = [entry for entry in entries if (entry.get("file_path") or entry.get("from_path")) == file_path]
        if not entries:
            return {"total": 0, "retried": 0, "succeeded": 0, "remaining": 0, "skipped": 0}

        queue = UploaderQueue(failure_log_path=self.path, webdav_config=webdav_config)
        remaining_entries = []
        retried = 0
        succeeded = 0
        skipped = 0
        retried_keys = {self.entry_key(entry) for entry in entries}

        for entry in entries:
            if (entry.get("status") in {"uncertain", "blocked"}
                    or entry.get("outcome") in {"uncertain", "blocked"}):
                skipped += 1
                remaining_entries.append(entry)
                logging.error("skipping %s upload intent; explicit reconciliation is required before retry",
                              entry.get("outcome") or entry.get("status"))
                continue
            if (entry.get("target") == "bilibili" and entry.get("backend", "legacy") == "legacy"
                    and queue._bili_cooldown_unavailable):
                skipped += 1
                remaining_entries.append(entry)
                logging.error("skipping Bilibili retry because cooldown state is unavailable")
                continue
            uploader = self.build_uploader(entry, webdav_config=webdav_config)
            if uploader is None:
                skipped += 1
                remaining_entries.append(entry)
                logging.warning("skipping unsupported failure entry: %s", entry.get("uploader"))
                continue

            expected_fingerprint = str(entry.get("source_fingerprint") or "")
            current_fingerprint = uploader.source_fingerprint()
            if not expected_fingerprint or not current_fingerprint or current_fingerprint != expected_fingerprint:
                delegated = (entry.get("uploader") == "UploaderBili"
                             and entry.get("backend") == "gotobot"
                             and bool(entry.get("gotobot_task_id")))
                blocked = dict(entry)
                blocked["status"] = "uncertain" if delegated else "blocked"
                blocked["outcome"] = blocked["status"]
                blocked["error"] = "source fingerprint is missing or changed before manual retry"
                blocked["timestamp"] = datetime.now(timezone.utc).isoformat()
                skipped += 1
                remaining_entries.append(blocked)
                logging.error("skipping retry because the source fingerprint is missing or changed")
                continue
            uploader.expected_source_fingerprint = expected_fingerprint

            retried += 1
            success = queue._upload_with_retries(uploader, record_failure=False)
            if success:
                succeeded += 1
                continue

            remaining_entries.append(self.build_entry(uploader))

        untouched_entries = [entry for entry in self.read_entries() if self.entry_key(entry) not in retried_keys]
        self.write_entries(untouched_entries + remaining_entries)
        return {
            "total": len(entries),
            "retried": retried,
            "succeeded": succeeded,
            "remaining": len(remaining_entries),
            "skipped": skipped,
        }


class UploadFailureLog(UploadTaskLog):
    pass


class UploadSuccessLog(UploadTaskLog):
    pass


class UploaderQueue:
    def __init__(
        self,
        failure_log_path="upload_failures.jsonl",
        success_log_path="upload_successes.jsonl",
        intent_log_path="upload_intents.jsonl",
        cleanup_after_hours=0,
        cleanup_dir="videos",
        webdav_config=None,
    ):
        self.uploader_queue = PriorityQueue()
        self._priority = load_showroom_priority()
        self._enqueue_order = count()
        self._stop_event = threading.Event()
        self._thread = None
        self.failure_log = UploadFailureLog(failure_log_path)
        self.success_log = UploadSuccessLog(success_log_path)
        self.intent_log = UploadTaskLog(intent_log_path)
        self.cleanup_after_hours = max(0, int(cleanup_after_hours))
        self.cleanup_dir = Path(cleanup_dir)
        self.webdav_config = webdav_config
        self.success_count = 0
        self.failure_count = 0
        self.deleted_count = 0
        self._restored_intents = set()
        self._scheduled_retries = {}
        self._retry_lock = threading.Lock()
        self.health = "healthy"
        self.last_error = ""
        self._bili_cooldown_path = os.path.join(
            os.path.dirname(os.path.abspath(str(intent_log_path))), "bilibili_cooldown.json")
        self._bili_cooldown_unavailable = False

    def start(self):
        if self._thread and self._thread.is_alive():
            return

        self._restore_intents()
        self._thread = threading.Thread(target=self.run, name="uploader-queue", daemon=True)
        self._thread.start()

    def stop(self, timeout=None):
        self._stop_event.set()
        if self._thread:
            self._thread.join(timeout=timeout)

    def put(self, uploader):
        uploader.expected_source_fingerprint = uploader.source_fingerprint()
        self.intent_log.record(uploader)
        self._put_ready(uploader)

    def _put_ready(self, uploader):
        target = uploader.metadata().get("target", "")
        account = getattr(uploader, "room_url_key", "") or ""
        self.uploader_queue.put((
            -self._priority.source(account), self._priority.target(target),
            next(self._enqueue_order), uploader,
        ))

    def _restore_intents(self):
        try:
            entries = self.intent_log.read_entries()
        except RuntimeError:
            self._bili_cooldown_unavailable = True
            self.health = "degraded"
            self.last_error = "upload intent ledger unavailable"
            logging.error("uploader intent ledger unavailable; queue remains fail-closed")
            return
        try:
            self._recover_bili_cooldown(entries)
        except RuntimeError as exc:
            self._bili_cooldown_unavailable = True
            self.health = "degraded"
            self.last_error = "Bilibili cooldown state is unavailable; uploads are fail-closed"
            logging.error("Bilibili cooldown state unavailable; Bilibili queue remains blocked: %s", exc)
        for entry in entries:
            key = self.intent_log.entry_key(entry)
            if key in self._restored_intents:
                continue
            outcome = entry.get("outcome")
            status = entry.get("status")
            if status == "blocked" or outcome == "blocked":
                self.health = "degraded"
                self.last_error = "a blocked upload intent requires explicit reconciliation"
                self._restored_intents.add(key)
                continue
            if (entry.get("target") == "bilibili" and entry.get("backend", "legacy") == "legacy"
                    and self._bili_cooldown_unavailable):
                self._restored_intents.add(key)
                continue
            known_delegation = (entry.get("uploader") == "UploaderBili"
                                and entry.get("backend") == "gotobot"
                                and bool(entry.get("gotobot_task_id")))
            if (entry.get("uploader") == "UploaderBili"
                    and status == "retry_wait"
                    and (outcome == "failed" or (known_delegation and outcome == "in_progress"))):
                try:
                    next_retry_at = float(entry.get("next_retry_at") or 0)
                except (TypeError, ValueError):
                    self.health = "degraded"
                    self.last_error = "Bilibili retry schedule is invalid"
                    logging.error("invalid Bilibili retry schedule retained for manual recovery")
                    self._restored_intents.add(key)
                    continue
                if next_retry_at <= 0:
                    self.health = "degraded"
                    self.last_error = "Bilibili retry schedule is missing"
                    logging.error("Bilibili retry schedule missing; intent retained for manual recovery")
                    self._restored_intents.add(key)
                    continue
                uploader = self.intent_log.build_uploader(entry, webdav_config=self.webdav_config)
                expected_fingerprint = str(entry.get("source_fingerprint") or "")
                current_fingerprint = uploader.source_fingerprint() if uploader is not None else ""
                if (uploader is None or not expected_fingerprint or not current_fingerprint
                        or current_fingerprint != expected_fingerprint):
                    blocked = dict(entry)
                    blocked["status"] = "uncertain" if known_delegation else "blocked"
                    blocked["outcome"] = blocked["status"]
                    blocked["error"] = "source fingerprint is missing or changed before scheduled retry"
                    try:
                        self.intent_log.upsert_entry(blocked)
                        self.failure_log.upsert_entry(blocked)
                    except (OSError, RuntimeError) as exc:
                        self.health = "degraded"
                        self.last_error = "scheduled retry source mismatch could not be frozen durably"
                        logging.error("scheduled retry remains blocked but its mismatch record could not be saved: %s", exc)
                    self.health = "degraded"
                    self.last_error = "scheduled Bilibili retry source fingerprint changed"
                    self._restored_intents.add(key)
                    continue
                with self._retry_lock:
                    self._scheduled_retries[key] = entry
                self._restored_intents.add(key)
                continue
            if outcome == "verified" and status == "success":
                try:
                    self.success_log.upsert_entry(entry)
                    self.intent_log.remove_by_key(key)
                    self.failure_log.remove_by_key(key)
                except (OSError, RuntimeError) as exc:
                    self.health = "degraded"
                    self.last_error = "verified upload receipt could not be reconciled"
                    logging.error("verified upload receipt reconciliation failed: %s", exc)
                self._restored_intents.add(key)
                continue
            interrupted = status in {"uploading", "uncertain"} or outcome in {"in_progress", "uncertain"}
            if interrupted and not known_delegation:
                entry["status"] = "uncertain"
                entry["outcome"] = "uncertain"
                entry["error"] = "process stopped during remote upload; reconcile before retry"
                try:
                    self.intent_log.upsert_entry(entry)
                    self.failure_log.upsert_entry(entry)
                except (OSError, RuntimeError) as exc:
                    self.health = "degraded"
                    self.last_error = "uncertain upload state could not be persisted"
                    logging.error("uncertain upload recovery could not be persisted: %s", exc)
                self._restored_intents.add(key)
                continue
            uploader = self.intent_log.build_uploader(entry, webdav_config=self.webdav_config)
            if uploader is None and entry.get("uploader") == "UploaderWebDav":
                self.health = "degraded"
                self.last_error = "WebDAV runtime configuration unavailable for pending upload"
                logging.error("pending WebDAV upload is retained until runtime configuration is available")
                self._restored_intents.add(key)
                continue
            if uploader is not None:
                expected_fingerprint = str(entry.get("source_fingerprint") or "")
                current_fingerprint = uploader.source_fingerprint()
                if (not expected_fingerprint or not current_fingerprint
                        or current_fingerprint != expected_fingerprint):
                    entry["status"] = "uncertain" if known_delegation else "blocked"
                    entry["outcome"] = entry["status"]
                    entry["error"] = "source fingerprint is missing or changed before retry"
                    try:
                        self.intent_log.upsert_entry(entry)
                        self.failure_log.upsert_entry(entry)
                    except (OSError, RuntimeError) as exc:
                        self.health = "degraded"
                        self.last_error = "source mismatch state could not be persisted"
                        logging.error("source mismatch state could not be persisted: %s", exc)
                    self._restored_intents.add(key)
                    continue
                uploader.expected_source_fingerprint = expected_fingerprint
                self._put_ready(uploader)
                self._restored_intents.add(key)

    @staticmethod
    def _source_path_from_entry(entry):
        return entry.get("file_path") or entry.get("from_path") or ""

    @staticmethod
    def _target_from_entry(entry):
        return entry.get("target", "")

    @staticmethod
    def _expected_targets_from_entries(entries):
        expected_targets = set()
        for entry in entries:
            expected_targets.update(entry.get("expected_targets", []))
        return expected_targets

    def summary(self):
        return {
            "succeeded": self.success_count,
            "failed": self.failure_count,
            "deleted": self.deleted_count,
            "scheduled_retries": len(self._scheduled_retries),
            "health": self.health,
            "last_error": self.last_error,
        }

    def _cleanup_uploaded_videos(self):
        # Historical age-based cleanup bypassed the delivery coordinator's
        # source identity, lock, channel receipt, and durable authorization
        # checks. Keep the API for compatibility, but never delete here.
        return 0

    def _schedule_bili_retry(self, uploader, *, receipt_pending=False):
        cycle = max(0, int(getattr(uploader, "retry_cycle", 0) or 0)) + 1
        backoff = BILI_RECEIPT_BACKOFF_SECONDS if receipt_pending else BILI_RETRY_BACKOFF_SECONDS
        delay = backoff[min(cycle - 1, len(backoff) - 1)]
        uploader.retry_cycle = cycle
        uploader.next_retry_at = time.time() + delay
        uploader.status = "retry_wait"
        uploader.outcome = "in_progress" if receipt_pending else "failed"
        try:
            entry = self.intent_log.build_entry(uploader)
            self.intent_log.upsert_entry(entry)
        except (OSError, RuntimeError) as exc:
            self.health = "degraded"
            self.last_error = "Bilibili retry intent could not be persisted"
            logging.error("Bilibili retry intent unavailable; source remains protected: %s", exc)
            return False
        key = self.intent_log.entry_key(entry)
        with self._retry_lock:
            self._scheduled_retries[key] = entry
        if receipt_pending:
            logging.info("GotoBot Bilibili receipt check scheduled after %s seconds", delay)
        else:
            logging.warning("Bilibili retry scheduled after %s seconds (cycle %s)", delay, cycle)
        return True

    def _bili_cooldown_state(self):
        try:
            with open(self._bili_cooldown_path, "r", encoding="utf-8") as handle:
                data = json.load(handle)
        except FileNotFoundError:
            return {"until": 0.0, "level": 0, "last": 0.0}
        except (OSError, ValueError) as exc:
            raise RuntimeError("Bilibili cooldown state cannot be read") from exc
        return self._validate_bili_cooldown(data)

    @staticmethod
    def _validate_bili_cooldown(data):
        if not isinstance(data, dict):
            raise RuntimeError("Bilibili cooldown state must be an object")
        until = data.get("until", 0)
        level = data.get("level", 0)
        last = data.get("last", 0)
        if (isinstance(until, bool) or not isinstance(until, (int, float))
                or not isfinite(float(until)) or until < 0):
            raise RuntimeError("Bilibili cooldown expiry is invalid")
        if type(level) is not int or level < 0:
            raise RuntimeError("Bilibili cooldown level is invalid")
        if (isinstance(last, bool) or not isinstance(last, (int, float))
                or not isfinite(float(last)) or last < 0):
            raise RuntimeError("Bilibili cooldown timestamp is invalid")
        return {"until": float(until), "level": level, "last": float(last)}

    def _recover_bili_cooldown(self, entries):
        """Recover an active account cooldown from durable 601 evidence."""
        state = self._bili_cooldown_state()
        recovered = state
        for entry in entries:
            if (entry.get("target") != "bilibili"
                    or entry.get("backend", "legacy") != "legacy"
                    or entry.get("rate_limited") is not True):
                continue
            marker = entry.get("bili_cooldown_marker")
            if not isinstance(marker, dict) or not {"until", "level", "last"}.issubset(marker):
                raise RuntimeError("Bilibili 601 evidence lacks a complete cooldown marker")
            candidate = self._validate_bili_cooldown(marker)
            if candidate["level"] < 1 or not 0 < candidate["last"] < candidate["until"]:
                raise RuntimeError("Bilibili 601 cooldown marker is invalid")
            if candidate["until"] > time.time() and candidate["until"] > recovered["until"]:
                recovered = candidate
        if recovered != state:
            self._write_bili_cooldown(recovered)
        return recovered

    def _write_bili_cooldown(self, state):
        directory = os.path.dirname(os.path.abspath(self._bili_cooldown_path)) or "."
        fd = None
        tmp = None
        try:
            fd, tmp = tempfile.mkstemp(prefix=".bilibili-cooldown-", suffix=".tmp", dir=directory)
            with os.fdopen(fd, "w", encoding="utf-8") as handle:
                fd = None
                json.dump(state, handle)
                handle.write("\n")
                handle.flush()
                os.fsync(handle.fileno())
            os.chmod(tmp, 0o600)
            os.replace(tmp, self._bili_cooldown_path)
            tmp = None
            if os.name != "nt":
                dir_fd = os.open(directory, os.O_RDONLY)
                try:
                    os.fsync(dir_fd)
                finally:
                    os.close(dir_fd)
        except OSError as exc:
            raise RuntimeError("Bilibili cooldown state could not be persisted") from exc
        finally:
            if fd is not None:
                os.close(fd)
            if tmp and os.path.exists(tmp):
                try:
                    os.unlink(tmp)
                except OSError:
                    pass

    def _bili_cooldown_until(self):
        try:
            until = self._recover_bili_cooldown(self.intent_log.read_entries())["until"]
        except RuntimeError:
            self._bili_cooldown_unavailable = True
            self.health = "degraded"
            self.last_error = "Bilibili cooldown state is unavailable; uploads are fail-closed"
            raise
        return until if until > time.time() else 0.0

    def _start_bili_cooldown(self, uploader):
        try:
            state = self._bili_cooldown_state()
        except RuntimeError:
            self._bili_cooldown_unavailable = True
            self.health = "degraded"
            self.last_error = "Bilibili cooldown state is unavailable; uploads are fail-closed"
            raise
        now = time.time()
        level = state["level"] if now - state["last"] < BILI_RATE_LIMIT_LEVEL_RESET_SECONDS else 0
        delay = BILI_RATE_LIMIT_COOLDOWN_SECONDS[min(level, len(BILI_RATE_LIMIT_COOLDOWN_SECONDS) - 1)]
        until = max(state["until"], now + delay)
        try:
            marker = {"until": until, "level": level + 1, "last": now}
            # Commit the evidence before writing the separate cooldown file.
            uploader.bili_cooldown_marker = marker
            self.intent_log.record(uploader)
            self._write_bili_cooldown(marker)
        except (OSError, RuntimeError) as exc:
            self._bili_cooldown_unavailable = True
            self.health = "degraded"
            self.last_error = "Bilibili cooldown could not be persisted; uploads are fail-closed"
            raise RuntimeError("Bilibili cooldown evidence could not be persisted") from exc
        self._bili_cooldown_unavailable = False
        self.health = "degraded"
        self.last_error = "Bilibili upload rate limited (code 601); cooling down"
        logging.error("Bilibili code 601: all Bilibili uploads paused for %s seconds (level %s)", delay, level + 1)
        return until

    def _clear_bili_cooldown(self):
        state = self._bili_cooldown_state()
        if state["level"] or state["until"]:
            self._write_bili_cooldown({"until": 0, "level": 0, "last": 0})
        self._bili_cooldown_unavailable = False

    def _defer_bili_until(self, uploader, until):
        """Park a Bilibili upload without any remote call until the cooldown ends."""
        uploader.next_retry_at = float(until)
        uploader.status = "retry_wait"
        uploader.outcome = "failed"
        try:
            entry = self.intent_log.build_entry(uploader)
            self.intent_log.upsert_entry(entry)
        except (OSError, RuntimeError) as exc:
            self.health = "degraded"
            self.last_error = "Bilibili cooldown intent could not be persisted"
            logging.error("Bilibili cooldown intent unavailable; source remains protected: %s", exc)
            return False
        with self._retry_lock:
            self._scheduled_retries[self.intent_log.entry_key(entry)] = entry
        return True

    def _block_bili_uploader(self, uploader, reason):
        """Persist a local safety block; never convert it into an automatic retry."""
        uploader.status = "blocked"
        uploader.outcome = "blocked"
        uploader.last_error = str(reason)
        self.health = "degraded"
        self.last_error = "Bilibili upload is blocked pending cooldown-state repair"
        try:
            self.intent_log.record(uploader)
            self.failure_log.record(uploader)
        except (OSError, RuntimeError) as exc:
            logging.error("Bilibili safety block could not be persisted: %s", exc)
        logging.error("Bilibili upload blocked; no remote request will be sent: %s", reason)
        return False

    def _enqueue_due_retries(self):
        now = time.time()
        with self._retry_lock:
            due = [
                (key, entry) for key, entry in self._scheduled_retries.items()
                if float(entry.get("next_retry_at") or 0) <= now
            ]
        for key, entry in due:
            if entry.get("target") == "bilibili" and entry.get("backend", "legacy") == "legacy":
                if self._bili_cooldown_unavailable:
                    continue
                try:
                    cooldown_until = self._bili_cooldown_state()["until"]
                except RuntimeError as exc:
                    self._bili_cooldown_unavailable = True
                    self.health = "degraded"
                    self.last_error = "Bilibili cooldown state is unavailable; uploads are fail-closed"
                    logging.error("Bilibili retry remains parked because cooldown state is unavailable: %s", exc)
                    continue
                if cooldown_until > now:
                    deferred = dict(entry)
                    deferred["next_retry_at"] = max(float(entry.get("next_retry_at") or 0), cooldown_until)
                    try:
                        self.intent_log.upsert_entry(deferred)
                    except (OSError, RuntimeError) as exc:
                        self.health = "degraded"
                        self.last_error = "Bilibili cooldown retry could not be persisted"
                        logging.error("Bilibili retry remains parked because its cooldown intent could not be saved: %s", exc)
                        continue
                    with self._retry_lock:
                        self._scheduled_retries[key] = deferred
                    continue
            uploader = self.intent_log.build_uploader(entry, webdav_config=self.webdav_config)
            if uploader is None:
                self.health = "degraded"
                self.last_error = "scheduled upload configuration unavailable"
                logging.error("scheduled upload intent is retained until its runtime configuration is available")
                continue
            expected_fingerprint = str(entry.get("source_fingerprint") or "")
            current_fingerprint = uploader.source_fingerprint()
            if not expected_fingerprint or not current_fingerprint or current_fingerprint != expected_fingerprint:
                delegated = (entry.get("uploader") == "UploaderBili"
                             and entry.get("backend") == "gotobot"
                             and bool(entry.get("gotobot_task_id")))
                blocked = dict(entry)
                blocked["status"] = "uncertain" if delegated else "blocked"
                blocked["outcome"] = blocked["status"]
                blocked["error"] = "source fingerprint is missing or changed before scheduled retry"
                blocked["timestamp"] = datetime.now(timezone.utc).isoformat()
                try:
                    self.intent_log.upsert_entry(blocked)
                    self.failure_log.upsert_entry(blocked)
                except (OSError, RuntimeError) as exc:
                    self.health = "degraded"
                    self.last_error = "changed-source retry could not be frozen durably"
                    logging.error("scheduled retry remains parked because source mismatch could not be recorded: %s", exc)
                    continue
                with self._retry_lock:
                    self._scheduled_retries.pop(key, None)
                self.health = "degraded"
                self.last_error = "scheduled upload source fingerprint changed"
                logging.error("scheduled upload blocked because its source fingerprint changed: %s", uploader.describe())
                continue
            uploader.expected_source_fingerprint = expected_fingerprint
            uploader.status = "pending"
            uploader.outcome = "pending"
            uploader.next_retry_at = 0.0
            try:
                # Replace the due retry intent durably before it enters memory.
                self.intent_log.record(uploader)
            except (OSError, RuntimeError) as exc:
                self.health = "degraded"
                self.last_error = "due retry could not be persisted"
                logging.error("due upload retry was not enqueued because its intent could not be saved: %s", exc)
                continue
            with self._retry_lock:
                self._scheduled_retries.pop(key, None)
            self._put_ready(uploader)

    def _upload_with_retries(self, uploader, record_failure=True):
        if isinstance(uploader, UploaderBili) and uploader.backend == "gotobot":
            uploader.persist_intent = self.intent_log.record
        if isinstance(uploader, UploaderBili) and uploader.backend == "legacy":
            if self._bili_cooldown_unavailable:
                self._block_bili_uploader(uploader, "Bilibili cooldown state is unavailable; manual repair required")
                return False
            try:
                cooldown_until = self._bili_cooldown_until()
            except RuntimeError:
                self._block_bili_uploader(uploader, "Bilibili cooldown state is unavailable; manual repair required")
                return False
            if cooldown_until:
                logging.info("Bilibili cooldown active until %s; deferring %s",
                             time.strftime("%Y-%m-%d %H:%M:%S", time.localtime(cooldown_until)),
                             uploader.describe())
                self._defer_bili_until(uploader, cooldown_until)
                return False
        while uploader.attempt_count < uploader.max_attempts:
            uploader.status = "uploading"
            uploader.outcome = "in_progress"
            try:
                self.intent_log.record(uploader)
            except (OSError, RuntimeError) as exc:
                self.health = "degraded"
                self.last_error = "upload intent could not be persisted"
                logging.error("upload intent unavailable; refusing remote call: %s", exc)
                return False
            try:
                source_path = getattr(uploader, "file_path", None) or getattr(uploader, "from_path", None)
                if source_path:
                    with source_lock(source_path, exclusive=False, blocking=True):
                        uploader.run()
                else:
                    uploader.run()
            except ReceiptPending:
                self._schedule_bili_retry(uploader, receipt_pending=True)
                return False
            except Exception as exc:
                if uploader.status == "uncertain":
                    self.failure_count += 1
                    self.health = "degraded"
                    self.last_error = "remote upload outcome is uncertain"
                    try:
                        self.intent_log.record(uploader)
                        if record_failure:
                            self.failure_log.record(uploader)
                    except (OSError, RuntimeError) as ledger_exc:
                        logging.error("uncertain upload receipt could not be persisted: %s", ledger_exc)
                    logging.error("upload outcome uncertain; refusing blind retry: %s", uploader.describe())
                    return False
                if getattr(uploader, "rate_limited", False) and uploader.outcome == "failed":
                    # Never retry immediately and never try the next file: rest the account.
                    self.failure_count += 1
                    try:
                        until = self._start_bili_cooldown(uploader)
                    except RuntimeError:
                        self._block_bili_uploader(
                            uploader, "Bilibili code 601 was received but cooldown persistence failed; manual repair required"
                        )
                        return False
                    if record_failure:
                        self.success_log.remove_entry(uploader)
                        self.failure_log.record(uploader)
                    self._defer_bili_until(uploader, until)
                    return False
                try:
                    self.intent_log.record(uploader)
                except (OSError, RuntimeError) as ledger_exc:
                    self.health = "degraded"
                    self.last_error = "failed attempt could not be persisted"
                    logging.error("failed attempt could not be persisted; refusing further retries: %s", ledger_exc)
                    return False
                verification_required = isinstance(exc, AcFunVerificationRequired)
                if verification_required:
                    uploader.verification_url = exc.verification_url
                if uploader.attempt_count < uploader.max_attempts and not verification_required:
                    logging.warning(
                        "upload failed, retrying %s (%s/%s): %s",
                        uploader.describe(),
                        uploader.attempt_count,
                        uploader.max_attempts,
                        exc,
                    )
                    continue

                if verification_required:
                    logging.error("AcFun upload stopped: SMS verification is required before submission")
                else:
                    logging.error(
                        "upload failed permanently after %s attempts: %s",
                        uploader.attempt_count,
                        uploader.describe(),
                    )
                self.failure_count += 1
                if record_failure:
                    self.success_log.remove_entry(uploader)
                    self.failure_log.record(uploader)
                    logging.error("failure details written to %s", self.failure_log.path)
                if record_failure and isinstance(uploader, UploaderBili) and uploader.outcome == "failed":
                    self._schedule_bili_retry(uploader)
                else:
                    self.intent_log.remove_by_key(self.intent_log.entry_key(self.intent_log.build_entry(uploader)))
                return False

            logging.info(
                "upload succeeded after %s attempt(s): %s",
                uploader.attempt_count,
                uploader.describe(),
            )
            self.success_count += 1
            try:
                # The intent becomes a durable receipt before the success index
                # is updated. Startup can reconcile this record without upload.
                self.intent_log.record(uploader)
                self.success_log.record(uploader)
                self.failure_log.remove_entry(uploader)
                self.intent_log.remove_by_key(self.intent_log.entry_key(self.intent_log.build_entry(uploader)))
            except (OSError, RuntimeError) as exc:
                self.health = "degraded"
                self.last_error = "verified receipt persistence is incomplete"
                logging.error("upload succeeded remotely but receipt reconciliation is pending: %s", exc)
                return False
            if isinstance(uploader, UploaderBili) and uploader.backend == "legacy":
                try:
                    self._clear_bili_cooldown()
                except RuntimeError as exc:
                    self._bili_cooldown_unavailable = True
                    self.health = "degraded"
                    self.last_error = "verified receipt saved but Bilibili cooldown could not be cleared"
                    logging.error("verified Bilibili receipt is durable; cooldown remains fail-closed: %s", exc)
            deleted_count = self._cleanup_uploaded_videos()
            if deleted_count:
                self.deleted_count += deleted_count
                logging.info("deleted %s old uploaded video(s).", deleted_count)
            return True

        return False

    def run(self):
        while not self._stop_event.is_set() or not self.uploader_queue.empty():
            self._enqueue_due_retries()
            try:
                _, _, _, uploader = self.uploader_queue.get(timeout=1)
            except Empty:
                continue

            try:
                self._upload_with_retries(uploader)
            except Exception as exc:
                self.health = "degraded"
                self.last_error = "uploader worker raised an unexpected error"
                logging.error("uploader worker error; queue thread remains alive: %s", exc)
                if uploader.status == "uploading":
                    uploader.status = "uncertain"
                    uploader.outcome = "uncertain"
                    try:
                        self.intent_log.record(uploader)
                        self.failure_log.record(uploader)
                    except (OSError, RuntimeError):
                        pass
            finally:
                self.uploader_queue.task_done()
