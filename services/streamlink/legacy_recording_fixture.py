#!/usr/bin/env python3
"""Streamlink multi-source recorder and GotoRelay delivery producer.

The service owns recording files, never stores raw credentials in the panel
config, and forwards completed media to GotoBot with a stable Streamlink source
identity. Delivery destinations are resolved by GotoBot's persisted rules.
"""

from __future__ import annotations

import argparse
import contextlib
import datetime as dt
import errno
import hashlib
import json
import logging
import os
import pathlib
import re
import shutil
import signal
import stat
import subprocess
import sys
import time
import urllib.error
import urllib.request
import urllib.parse
from dataclasses import dataclass
from typing import Any

try:
    import fcntl as _fcntl
except ImportError:  # pragma: no cover - exercised on Windows hosts
    _fcntl = None
    import msvcrt

SCHEMA_VERSION = 2
DELIVERY_LEGACY = "legacy_sync"


def _env_path(name: str) -> str:
    value = os.environ.get(name, "").strip()
    return str(pathlib.Path(value).expanduser()) if value else ""


def default_config_path() -> str:
    """Unified data layout first; the historical path remains the fallback."""
    explicit = _env_path("GOTORELAY_STREAMLINK_CONFIG")
    if explicit:
        return explicit
    data_root = _env_path("GOTORELAY_DATA_DIR")
    if data_root:
        return str(pathlib.Path(data_root) / "streamlink" / "config.json")
    return "/opt/streamlink-recorder/config.json"


def default_tgbot_config_path() -> str:
    explicit = _env_path("GOTORELAY_GOTOBOT_CONFIG")
    if explicit:
        return explicit
    data_root = _env_path("GOTORELAY_DATA_DIR")
    if data_root:
        return str(pathlib.Path(data_root) / "config" / "config.yaml")
    return "/opt/tg-bot-go/config.yaml"
DELIVERY_ASYNC_V1 = "async_v1"
TERMINAL_PENDING_STATES = {"delivered", "retained_manual", "quarantined", "idempotency_conflict", "request_rejected", "media_missing"}
SAFE_ID = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,95}$")
API_TOKEN_RE = re.compile(r"^\s*api_token\s*:\s*[\"']?([^\"'\s#]+)", re.MULTILINE)
NICONICO_OFFSET = re.compile(r"^(?:[0-9]{1,8}|(?:[0-9]{1,4}:)?[0-5]?[0-9]:[0-5][0-9]|(?:(?:[0-9]+)h)?(?:(?:[0-9]+)m)?(?:(?:[0-9]+)s)?)$")
LOG = logging.getLogger("streamlink-recorder")


def utc_now() -> dt.datetime:
    """Return an aware UTC timestamp for filenames and persisted state."""
    return dt.datetime.now(dt.timezone.utc)


def iso_now() -> str:
    """Return a compact RFC 3339 UTC timestamp ending in ``Z``."""
    return utc_now().isoformat().replace("+00:00", "Z")


def safe_error(exc: BaseException) -> str:
    """Reduce an exception to a bounded, credential-safe status string."""
    text = type(exc).__name__
    if isinstance(exc, subprocess.CalledProcessError):
        text += f" exit={exc.returncode}"
    return text[:160]


def atomic_json(path: pathlib.Path, value: Any, mode: int = 0o600) -> None:
    """Write JSON durably and atomically without exposing partial state."""
    path.parent.mkdir(parents=True, exist_ok=True)
    temp = path.with_name(f".{path.name}.{os.getpid()}.tmp")
    with temp.open("w", encoding="utf-8") as handle:
        json.dump(value, handle, ensure_ascii=False, indent=2, sort_keys=True)
        handle.flush()
        os.fsync(handle.fileno())
    os.chmod(temp, mode)
    os.replace(temp, path)
    if os.name == "posix":
        directory_fd = os.open(path.parent, os.O_RDONLY | os.O_DIRECTORY)
        try:
            os.fsync(directory_fd)
        finally:
            os.close(directory_fd)


def load_json(path: pathlib.Path) -> dict[str, Any]:
    """Load a JSON object and reject non-object roots early."""
    with path.open("r", encoding="utf-8") as handle:
        value = json.load(handle)
    if not isinstance(value, dict):
        raise ValueError("root config must be an object")
    return value


def safe_profile_path(profile_dir: pathlib.Path, profile: str) -> pathlib.Path | None:
    """Resolve an opaque auth-profile name inside the protected profile root."""
    profile = profile.strip()
    if not profile:
        return None
    if not SAFE_ID.fullmatch(profile):
        raise ValueError("invalid auth profile name")
    base = profile_dir.resolve()
    candidate = (base / f"{profile}.conf").resolve()
    if candidate.parent != base:
        raise ValueError("auth profile escaped profile directory")
    return candidate


def sanitize_target(raw: dict[str, Any]) -> dict[str, Any]:
    """Validate one dashboard target and apply bounded runtime defaults."""
    target_id = str(raw.get("id", "")).strip()
    if not SAFE_ID.fullmatch(target_id):
        raise ValueError("invalid target id")
    url = str(raw.get("url", "")).strip()
    if not re.match(r"^(?:https?|hls|hlsvariant|dash)://", url, re.I):
        raise ValueError("invalid stream URL")
    parsed_url = urllib.parse.urlsplit(url)
    if not parsed_url.hostname:
        raise ValueError("invalid stream URL")
    if parsed_url.username is not None or parsed_url.password is not None:
        raise ValueError("stream URL must not embed credentials; use auth_profile")
    quality = str(raw.get("quality") or "best").strip()
    if not quality or any(c in quality for c in "\r\n\x00"):
        raise ValueError("invalid quality")
    timeshift_offset = str(raw.get("niconico_timeshift_offset") or "").strip()
    if timeshift_offset and (not NICONICO_OFFSET.fullmatch(timeshift_offset) or (":" not in timeshift_offset and not timeshift_offset.isdigit() and not any(unit in timeshift_offset for unit in "hms"))):
        raise ValueError("invalid NicoNico timeshift offset")
    auth_profile = str(raw.get("auth_profile") or "").strip()
    if auth_profile and not SAFE_ID.fullmatch(auth_profile):
        raise ValueError("invalid auth profile name")
    return {
        "id": target_id,
        "display_name": str(raw.get("display_name") or target_id).strip()[:160],
        "url": url,
        "quality": quality[:128],
        "enabled": bool(raw.get("enabled", True)),
        "record_once": bool(raw.get("record_once", False)),
        "remux_to_mp4": bool(raw.get("remux_to_mp4", True)),
        # Destructive by nature: deleting the source is opt-in, so a target that
        # never mentions the field keeps its recordings. Keep this aligned with
        # the pending-delivery snapshot default below.
        "delete_after_delivery": bool(raw.get("delete_after_delivery", False)),
        "retry_streams_seconds": min(3600, max(1, int(raw.get("retry_streams_seconds") or 15))),
        "retry_open_attempts": min(100, max(1, int(raw.get("retry_open_attempts") or raw.get("retry_open_seconds") or 5))),
        "niconico_timeshift_offset": timeshift_offset,
        "auth_profile": auth_profile,
        "updated_at": str(raw.get("updated_at") or ""),
    }


def normalize_config(raw: dict[str, Any], config_path: pathlib.Path) -> dict[str, Any]:
    """Normalize persisted config while keeping runtime paths server-side."""
    base = config_path.parent
    targets_raw = raw.get("targets") or {}
    if not isinstance(targets_raw, dict):
        raise ValueError("targets must be an object")
    targets: dict[str, dict[str, Any]] = {}
    for key, value in targets_raw.items():
        if not isinstance(value, dict):
            raise ValueError(f"target {key!r} must be an object")
        value = dict(value)
        value.setdefault("id", key)
        target = sanitize_target(value)
        targets[target["id"]] = target
    config = {
        "schema_version": int(raw.get("schema_version") or SCHEMA_VERSION),
        "enabled": bool(raw.get("enabled", True)),
        "poll_interval_seconds": min(3600, max(5, int(raw.get("poll_interval_seconds") or 15))),
        "max_concurrent": min(32, max(1, int(raw.get("max_concurrent") or 3))),
        "min_free_bytes": max(0, int(raw.get("min_free_bytes", 2 * 1024 ** 3))),
        "streamlink_path": str(raw.get("streamlink_path") or "streamlink").strip(),
        "ffmpeg_path": str(raw.get("ffmpeg_path") or "ffmpeg").strip(),
        "output_dir": pathlib.Path(raw.get("output_dir") or base / "recordings"),
        "state_file": pathlib.Path(raw.get("state_file") or base / "state.json"),
        "profile_dir": pathlib.Path(raw.get("profile_dir") or base / "profiles"),
        "delivery_mode": str(raw.get("delivery_mode") or DELIVERY_LEGACY).strip().lower(),
        "tgbot_config_file": pathlib.Path(raw.get("tgbot_config_file") or default_tgbot_config_path()),
        "forward_url": str(raw.get("forward_url") or "http://127.0.0.1:8765/forward?sync=true").strip(),
        "tgbot_api_base_url": str(raw.get("tgbot_api_base_url") or "http://127.0.0.1:8765").strip().rstrip("/"),
        "tgbot_token_env": str(raw.get("tgbot_token_env") or "TGBOT_API_TOKEN").strip(),
        "tgbot_token_file": pathlib.Path(raw["tgbot_token_file"]) if raw.get("tgbot_token_file") else None,
        "producer_id": str(raw.get("producer_id") or "streamlink-recorder").strip(),
        "api_timeout_seconds": min(300, max(5, int(raw.get("api_timeout_seconds") or 30))),
        "delivery_poll_seconds": min(3600, max(5, int(raw.get("delivery_poll_seconds") or 30))),
        "delivery_retry_base_seconds": min(3600, max(5, int(raw.get("delivery_retry_base_seconds") or 15))),
        "delivery_retry_max_seconds": min(86400, max(30, int(raw.get("delivery_retry_max_seconds") or 900))),
        "delivery_max_retry_requests": min(100, max(0, int(raw.get("delivery_max_retry_requests", 5)))),
        "quarantine_dir": pathlib.Path(raw.get("quarantine_dir") or pathlib.Path(raw.get("output_dir") or base / "recordings") / "quarantine"),
        "targets": targets,
    }
    if config["delivery_mode"] not in {DELIVERY_LEGACY, DELIVERY_ASYNC_V1}:
        raise ValueError("delivery_mode must be legacy_sync or async_v1")
    if not SAFE_ID.fullmatch(config["producer_id"]):
        raise ValueError("invalid producer_id")
    if not re.match(r"^https?://", config["tgbot_api_base_url"], re.I):
        raise ValueError("invalid tgbot_api_base_url")
    return config



def build_streamlink_command(config: dict[str, Any], target: dict[str, Any], output_path: pathlib.Path) -> list[str]:
    """Build an argv list without a shell; credentials come only from profiles."""
    command = [str(config["streamlink_path"])]
    profile = safe_profile_path(pathlib.Path(config["profile_dir"]), target["auth_profile"])
    if profile is None:
        command.append("--no-config")
    else:
        if not profile.is_file():
            raise FileNotFoundError(f"auth profile {target['auth_profile']!r} is not installed")
        command.extend(["--config", str(profile)])
    command.extend(
        [
            "--loglevel",
            "info",
            "--retry-streams",
            str(target["retry_streams_seconds"]),
            "--retry-max",
            "0",
            "--retry-open",
            str(target["retry_open_attempts"]),
        ]
    )
    if target.get("niconico_timeshift_offset") and "nicovideo.jp" in target["url"].lower():
        command.extend(["--niconico-timeshift-offset", target["niconico_timeshift_offset"]])
    command.extend(
        [
            target["url"],
            target["quality"],
            "--output",
            str(output_path),
        ]
    )
    return command


def read_api_token(path: pathlib.Path) -> str:
    """Read only the tgbot API token field needed for local forwarding."""
    try:
        text = path.read_text(encoding="utf-8")
    except OSError:
        return ""
    match = API_TOKEN_RE.search(text)
    return match.group(1) if match else ""


def build_forward_payload(target: dict[str, Any], media_path: pathlib.Path, content_id: str) -> dict[str, Any]:
    """Create stable source metadata so tgbot can resolve delivery rules."""
    timestamp = utc_now().astimezone().strftime("%Y-%m-%d %H:%M:%S")
    return {
        "id": stable_forward_id(target["id"], content_id),
        "text": f"【{target['display_name']}】直播录像 {timestamp}",
        "media_paths": [str(media_path.resolve())],
        "source": {"site": "streamlink", "account": target["id"], "content_id": content_id},
    }


def forward_media(config: dict[str, Any], target: dict[str, Any], media_path: pathlib.Path, content_id: str) -> bool:
    """Synchronously submit a completed file to tgbot and report final success."""
    payload = json.dumps(build_forward_payload(target, media_path, content_id), ensure_ascii=False).encode("utf-8")
    headers = {"Content-Type": "application/json"}
    token = read_api_token(pathlib.Path(config["tgbot_config_file"]))
    if token:
        headers["X-Auth-Token"] = token
    request = urllib.request.Request(config["forward_url"], data=payload, headers=headers, method="POST")
    try:
        with urllib.request.urlopen(request, timeout=7200) as response:
            result = json.loads(response.read().decode("utf-8"))
    except (OSError, urllib.error.URLError, ValueError) as exc:
        LOG.error("delivery failed for target=%s error=%s", target["id"], safe_error(exc))
        return False
    return result.get("status") == "done"



class TGBotAPIError(RuntimeError):
    """Bounded HTTP/API failure without retaining response secrets."""

    def __init__(self, status: int, code: str, message: str):
        super().__init__(message)
        self.status = status
        self.code = code[:96]


class RecorderStateError(RuntimeError):
    """An existing journal cannot be trusted; preserve it and stop delivery."""


def source_identity(path: pathlib.Path) -> dict[str, Any]:
    stat = path.stat()
    return {"realpath": str(path.resolve()), "size": stat.st_size, "mtime_ns": stat.st_mtime_ns,
            "ctime_ns": stat.st_ctime_ns, "device": stat.st_dev, "inode": stat.st_ino}


def stable_forward_id(account: str, content_id: str) -> str:
    """Match Go's complete-source compatibility ID without folding content IDs."""
    material = "streamlink\x00" + account.strip().lower() + "\x00" + content_id.strip()
    return "source-forward-" + hashlib.sha256(material.encode("utf-8")).hexdigest()[:32]


def complete_receipt(receipt: dict[str, Any], task_id: str) -> bool:
    return (receipt.get("task_id") == task_id and receipt.get("terminal") is True
            and receipt.get("status") in {"done", "cleaned"}
            and receipt.get("required_deliveries_complete") is True
            and receipt.get("source_disposition") == "caller_may_delete"
            and all(type(receipt.get(key)) is int and receipt[key] == 0 for key in
                    ("failed_deliveries", "uncertain_deliveries", "pending_deliveries")))


def receipt_snapshot(value: dict[str, Any]) -> dict[str, Any]:
    """Keep only bounded protocol fields; remote diagnostic text is untrusted."""
    task_id = value.get("task_id")
    if not isinstance(task_id, str) or not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._:-]{0,255}", task_id):
        task_id = ""
    status = value.get("status")
    if not isinstance(status, str) or status not in {"pending", "queued", "running", "processing", "downloading", "uploading", "waiting", "done", "cleanup_pending", "cleaned", "failed", "cancelled", "canceled", "uncertain"}:
        status = "unknown"
    disposition = value.get("source_disposition")
    if not isinstance(disposition, str) or disposition not in {"retain", "retry_later", "caller_may_delete", "quarantine"}:
        disposition = "unknown"
    result = {"task_id": task_id, "status": status, "source_disposition": disposition}
    for field in ("terminal", "required_deliveries_complete", "retryable_deliveries_remaining", "retryable"):
        result[field] = value.get(field) if type(value.get(field)) is bool else None
    for field in ("failed_deliveries", "uncertain_deliveries", "pending_deliveries"):
        count = value.get(field)
        result[field] = count if type(count) is int and 0 <= count <= 2 ** 31 - 1 else None
    return result


def receipt_reason(receipt: dict[str, Any]) -> str:
    if receipt.get("uncertain_deliveries"):
        return "delivery_uncertain"
    if receipt.get("failed_deliveries"):
        return "delivery_failed"
    if receipt.get("source_disposition") == "quarantine":
        return "media_quarantined"
    if receipt.get("terminal") is True and receipt.get("required_deliveries_complete") is not True:
        return "required_deliveries_incomplete"
    return ""


def persisted_reason(value: Any) -> str:
    """Do not carry older remote error bodies forward when re-saving state."""
    if not value:
        return ""
    allowed = {"legacy_request_snapshot_missing", "completed_source_conflict", "source_identity_missing_or_changed",
               "source_identity_or_request_missing_or_changed", "delivery_receipt_incomplete", "task_receipt_missing_after_attempt",
               "receipt_identity_mismatch", "receipt_schema_invalid", "delivery_uncertain", "delivery_failed", "media_quarantined",
               "required_deliveries_incomplete", "async_submission_unconfirmed", "async_acceptance_id_missing",
               "async_submission_interrupted", "pending_media_missing", "source_disabled", "manual_review_required",
               "tgbot_requested_quarantine", "disk_reserve_exhausted", "disk_status_unavailable", "previous_delivery_error",
               "permission_denied", "source_busy", "disk_full", "source_missing_before_cleanup",
               "source_outside_output_directory", "source_not_regular_file", "source_has_other_hard_links",
               "source_referenced_by_other_delivery", "source_referenced_by_active_recording",
               "source_missing_during_cleanup", "source_missing_during_cleanup_recovery",
               "media_path_reappeared_after_cleanup", "source_is_symlink",
               "OSError", "TimeoutError", "URLError", "ValueError", "HTTPError", "JSONDecodeError",
               "configuration changed or target disabled", "service shutdown"}
    if isinstance(value, str) and (value in allowed or re.fullmatch(r"(?:http_[1-5][0-9]{2}|streamlink_exit_-?[0-9]+|CalledProcessError exit=-?[0-9]+)", value)):
        return value
    return "previous_delivery_error"


def resolve_api_token(config: dict[str, Any]) -> str:
    """Resolve the async API token without reading another service's config."""
    env_name = str(config.get("tgbot_token_env") or "").strip()
    if env_name:
        token = os.environ.get(env_name, "").strip()
        if token:
            return token
    token_file = config.get("tgbot_token_file")
    if token_file:
        try:
            return pathlib.Path(token_file).read_text(encoding="utf-8").strip()
        except OSError:
            return ""
    if config.get("delivery_mode") == DELIVERY_LEGACY:
        return read_api_token(pathlib.Path(config["tgbot_config_file"]))
    return ""


def _decode_api_body(raw: bytes) -> dict[str, Any]:
    if not raw:
        return {}
    value = json.loads(raw.decode("utf-8"))
    if not isinstance(value, dict):
        raise ValueError("API response root is not an object")
    return value


def tgbot_api_request(
    config: dict[str, Any],
    method: str,
    path: str,
    payload: dict[str, Any] | None = None,
    idempotency_key: str = "",
) -> tuple[int, dict[str, Any]]:
    """Call the versioned tgbot API using only Python's standard library."""
    base = str(config["tgbot_api_base_url"]).rstrip("/")
    url = base + "/" + path.lstrip("/")
    data = None
    headers = {"Accept": "application/json"}
    if payload is not None:
        data = json.dumps(payload, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
        headers["Content-Type"] = "application/json"
    token = resolve_api_token(config)
    if token:
        headers["X-Auth-Token"] = token
    if idempotency_key:
        headers["Idempotency-Key"] = idempotency_key
    request = urllib.request.Request(url, data=data, headers=headers, method=method)
    timeout = int(config.get("api_timeout_seconds") or 30)
    try:
        with urllib.request.urlopen(request, timeout=timeout) as response:
            body = _decode_api_body(response.read())
            return int(response.status), body
    except urllib.error.HTTPError as exc:
        status = int(exc.code)
        exc.close()
        raise TGBotAPIError(status, f"http_{status}", f"tgbot API returned HTTP {status}") from None


def build_async_task_payload(config: dict[str, Any], target: dict[str, Any], media_path: pathlib.Path, content_id: str, idempotency_key: str) -> dict[str, Any]:
    """Build one external-owned media task for the v1 control-plane API."""
    timestamp = utc_now().astimezone().strftime("%Y-%m-%d %H:%M:%S")
    return {
        "producer_id": config["producer_id"],
        "external_key": idempotency_key,
        "payload_class": "media",
        "source_ownership": "external",
        "media_paths": [str(media_path.resolve())],
        "text": f"【{target['display_name']}】直播录像 {timestamp}",
        "source": {"site": "streamlink", "account": target["id"], "content_id": content_id},
    }


def stable_idempotency_key(target_id: str, content_id: str) -> str:
    return f"streamlink:{target_id}:{content_id}"[:255]


def parse_iso(value: str) -> dt.datetime | None:
    try:
        parsed = dt.datetime.fromisoformat(value.replace("Z", "+00:00"))
    except (TypeError, ValueError):
        return None
    if parsed.tzinfo is None:
        parsed = parsed.replace(tzinfo=dt.timezone.utc)
    return parsed.astimezone(dt.timezone.utc)


def retry_delay_seconds(config: dict[str, Any], attempts: int, key: str) -> int:
    base = int(config.get("delivery_retry_base_seconds") or 15)
    maximum = int(config.get("delivery_retry_max_seconds") or 900)
    exponent = min(max(0, attempts - 1), 10)
    delay = min(maximum, base * (2**exponent))
    jitter_max = max(1, min(30, delay // 10))
    jitter = sum(key.encode("utf-8")) % (jitter_max + 1)
    return min(maximum, delay + jitter)


def cleanup_error_reason(exc: OSError) -> str:
    if isinstance(exc, PermissionError) or exc.errno in {errno.EACCES, errno.EPERM}:
        return "permission_denied"
    if exc.errno == errno.EBUSY:
        return "source_busy"
    if exc.errno == errno.ENOSPC:
        return "disk_full"
    return safe_error(exc)

def remux_to_mp4(config: dict[str, Any], source: pathlib.Path) -> pathlib.Path:
    """Losslessly remux TS to MP4, replacing the source only after success."""
    destination = source.with_suffix(".mp4")
    temp = destination.with_suffix(".part.mp4")
    command = [str(config["ffmpeg_path"]), "-hide_banner", "-loglevel", "error", "-y", "-i", str(source), "-map", "0", "-c", "copy", "-movflags", "+faststart", str(temp)]
    subprocess.run(command, check=True, timeout=1800)
    os.replace(temp, destination)
    source.unlink(missing_ok=True)
    return destination


@dataclass
class ActiveRecording:
    """In-memory ownership record for one child Streamlink process."""
    target: dict[str, Any]
    process: subprocess.Popen[bytes]
    output_part: pathlib.Path
    started_at: str
    revision: str
    log_handle: Any


def signal_process_group(process: subprocess.Popen[bytes], sig: int) -> None:
    """Signal Streamlink and every child it spawned, including ffmpeg."""
    if os.name == "posix":
        try:
            # start_new_session=True makes the child PID the process-group ID.
            os.killpg(process.pid, sig)
        except ProcessLookupError:
            return
    else:
        if sig == signal.SIGTERM:
            process.terminate()
        else:
            process.kill()


def process_group_exists(process: subprocess.Popen[bytes]) -> bool:
    """Return whether the POSIX process group still has a live member."""
    if os.name != "posix":
        return process.poll() is None
    try:
        os.killpg(process.pid, 0)
        return True
    except ProcessLookupError:
        return False
    except PermissionError:
        return True


class RecorderManager:
    """Reconcile persisted targets with child processes and delivery state.

    The manager uses the config file as desired state, the state file as a
    restart-safe journal, and the output directory as the only media root that
    may be forwarded to tgbot.
    """
    def __init__(self, config_path: pathlib.Path):
        """Initialize empty runtime state; no process starts before ``run``."""
        self.config_path = config_path
        self.stop_requested = False
        self.active: dict[str, ActiveRecording] = {}
        self.status: dict[str, Any] = {"version": SCHEMA_VERSION, "updated_at": iso_now(), "targets": {}}
        self.completed_revision: dict[str, str] = {}
        self.pending_deliveries: dict[str, dict[str, Any]] = {}
        self._config_mtime_ns = -1
        self._status_loaded_for: pathlib.Path | None = None
        self.config: dict[str, Any] = {}

    def request_stop(self, *_: Any) -> None:
        """Signal the main loop to stop and preserve partial recordings safely."""
        self.stop_requested = True

    def load_config(self, force: bool = False) -> bool:
        """Reload desired state after an atomic panel update and reconcile jobs."""
        stat = self.config_path.stat()
        if not force and stat.st_mtime_ns == self._config_mtime_ns:
            return False
        previous_config = self.config
        self.config = normalize_config(load_json(self.config_path), self.config_path)
        try:
            pathlib.Path(self.config["output_dir"]).mkdir(parents=True, exist_ok=True)
            pathlib.Path(self.config["profile_dir"]).mkdir(parents=True, exist_ok=True)
            pathlib.Path(self.config["quarantine_dir"]).mkdir(parents=True, exist_ok=True)
            self._load_existing_status()
        except Exception:
            self.config = previous_config
            raise
        self._config_mtime_ns = stat.st_mtime_ns
        self._reconcile_active()
        return True

    def _state_path(self) -> pathlib.Path:
        return pathlib.Path(self.config["state_file"])

    def _load_existing_status(self) -> None:
        """Restore existing evidence without turning corrupt state into new work."""
        state_path = self._state_path().resolve()
        if self._status_loaded_for == state_path:
            return
        try:
            loaded = load_json(state_path)
        except FileNotFoundError:
            loaded = {"version": SCHEMA_VERSION, "targets": {}}
        except (OSError, ValueError) as exc:
            raise RecorderStateError("recorder journal is unreadable; new work is blocked") from exc
        if (loaded.get("version", 1) not in {1, SCHEMA_VERSION}
                or not isinstance(loaded.get("targets"), dict)
                or not isinstance(loaded.get("pending_deliveries", {}), dict)
                or not isinstance(loaded.get("delivery_receipts", {}), dict)):
            raise RecorderStateError("invalid recorder journal structure")
        completed = {}
        for target_id, item in loaded["targets"].items():
            if not isinstance(item, dict):
                raise RecorderStateError("invalid target status")
            revision = str(item.get("completed_revision") or "")
            if revision:
                completed[str(target_id)] = revision
        restored = {}
        output_dir = pathlib.Path(self.config["output_dir"]).resolve()
        for target_id, item in loaded.get("pending_deliveries", {}).items():
            if not SAFE_ID.fullmatch(str(target_id)) or not isinstance(item, dict):
                raise RecorderStateError("invalid pending delivery identity")
            media_path = pathlib.Path(str(item.get("media_path") or "")).resolve()
            if media_path.parent != output_dir:
                raise RecorderStateError("pending media is outside output directory")
            row = dict(item)
            content_id = str(row.get("content_id") or media_path.stem)
            row.update(target_id=str(target_id), media_path=str(media_path), content_id=content_id,
                       idempotency_key=str(row.get("idempotency_key") or stable_idempotency_key(target_id, content_id)))
            row.setdefault("revision", "")
            row.setdefault("record_once", False)
            row.setdefault("delete_after_delivery", False)
            row.setdefault("task_id", "")
            row.setdefault("task_state", "pending_submit")
            row.setdefault("next_action_at", "")
            row.setdefault("source_disposition", "retry_later")
            row.setdefault("last_error", "")
            for field in ("submit_attempts", "retry_requests", "transient_failures", "not_found_count"):
                if not isinstance(row.get(field, 0), int) or row.get(field, 0) < 0:
                    raise RecorderStateError("invalid pending delivery counters")
                row.setdefault(field, 0)
            if (not isinstance(row.get("request_payload"), dict)
                    or not isinstance(row.get("source_identity"), dict)
                    or not isinstance(row.get("api_base_url"), str)
                    or row.get("delivery_mode") not in {DELIVERY_LEGACY, DELIVERY_ASYNC_V1}):
                row.update(task_state="retained_manual", source_disposition="retain",
                           last_error="legacy_request_snapshot_missing", next_action_at="")
            elif (row["delivery_mode"] == DELIVERY_ASYNC_V1 and row["submit_attempts"] > 0
                  and not row.get("task_id")):
                row.update(task_state="retained_manual", source_disposition="retain",
                           last_error="async_submission_interrupted", next_action_at="")
            restored[str(target_id)] = row
        self.status = loaded
        self.completed_revision = completed
        self.pending_deliveries = restored
        self.write_status()
        self._status_loaded_for = state_path

    def write_status(self) -> None:
        """Persist the runtime journal atomically for dashboard and restart use."""
        for pending in self.pending_deliveries.values():
            pending["last_error"] = persisted_reason(pending.get("last_error"))
            if isinstance(pending.get("receipt"), dict):
                pending["receipt"] = receipt_snapshot(pending["receipt"])
        for entry in self.status.get("delivery_receipts", {}).values():
            if isinstance(entry, dict) and isinstance(entry.get("receipt"), dict):
                entry["receipt"] = receipt_snapshot(entry["receipt"])
        for entry in self.status.get("targets", {}).values():
            if isinstance(entry, dict) and "last_error" in entry:
                entry["last_error"] = persisted_reason(entry["last_error"])
        self.status["version"] = SCHEMA_VERSION
        self.status["updated_at"] = iso_now()
        self.status["pending_deliveries"] = self.pending_deliveries
        atomic_json(self._state_path(), self.status)

    def _set_status(self, target_id: str, **values: Any) -> None:
        target_status = self.status.setdefault("targets", {}).setdefault(target_id, {"target_id": target_id})
        target_status.update(values)
        target_status["last_checked_at"] = iso_now()
        self.write_status()

    def _reconcile_active(self) -> None:
        """Stop child processes removed, disabled or changed by panel config."""
        targets = self.config.get("targets", {})
        globally_enabled = bool(self.config.get("enabled", True))
        for target_id, active in list(self.active.items()):
            current = targets.get(target_id)
            if not globally_enabled or not current or not current["enabled"] or current.get("updated_at") != active.revision:
                self._terminate(active, "configuration changed or target disabled")

    def _terminate(self, active: ActiveRecording, reason: str) -> None:
        """Terminate the full Streamlink process group and preserve partial media."""
        process = active.process

        if process_group_exists(process):
            signal_process_group(process, signal.SIGTERM)

        try:
            process.wait(timeout=20)
        except subprocess.TimeoutExpired:
            pass

        # Streamlink may have exited while ffmpeg remains. Check the process group,
        # not only Popen.poll().
        if process_group_exists(process):
            signal_process_group(process, signal.SIGKILL)

        with contextlib.suppress(subprocess.TimeoutExpired):
            process.wait(timeout=10)

        with contextlib.suppress(Exception):
            active.log_handle.close()
        self.active.pop(active.target["id"], None)
        output_name = ""
        part = active.output_part
        if part.exists():
            if part.stat().st_size > 0:
                preserved = part.with_name(part.name.replace(".part.ts", ".interrupted.ts"))
                os.replace(part, preserved)
                output_name = preserved.name
            else:
                part.unlink(missing_ok=True)
        self._set_status(active.target["id"], state="stopped", pid=0, output_name=output_name, last_error=reason)

    def _start(self, target: dict[str, Any]) -> None:
        """Start one isolated Streamlink process and claim its output file."""
        output_dir = pathlib.Path(self.config["output_dir"])
        stamp = utc_now().strftime("%Y%m%d_%H%M%S_%f")
        content_id = f"{target['id']}_{stamp}"
        output_part = output_dir / f"{content_id}.part.ts"
        log_path = output_dir / f".{target['id']}.streamlink.log"
        log_handle = log_path.open("ab", buffering=0)
        os.chmod(log_path, 0o600)
        try:
            command = build_streamlink_command(self.config, target, output_part)
            process = subprocess.Popen(command, stdin=subprocess.DEVNULL, stdout=log_handle, stderr=subprocess.STDOUT, start_new_session=True)
        except Exception:
            log_handle.close()
            raise
        revision = str(target.get("updated_at") or "")
        self.active[target["id"]] = ActiveRecording(target, process, output_part, iso_now(), revision, log_handle)
        self._set_status(target["id"], state="waiting_or_recording", pid=process.pid, started_at=iso_now(), output_name=output_part.name, last_error="")
        LOG.info("started Streamlink target=%s pid=%s", target["id"], process.pid)

    def _queue_pending_delivery(self, target: dict[str, Any], media: pathlib.Path, content_id: str, revision: str) -> None:
        """Persist a completed recording before the first delivery attempt."""
        key = stable_idempotency_key(target["id"], content_id)
        mode = self.config["delivery_mode"]
        identity = source_identity(media)
        if mode == DELIVERY_LEGACY:
            payload = build_forward_payload(target, media, content_id)
            endpoint = urllib.parse.urlsplit(self.config["forward_url"])
            if endpoint.scheme not in {"http", "https"} or not endpoint.netloc or not endpoint.path.endswith("/forward"):
                raise ValueError("invalid legacy forward URL")
            base_url = urllib.parse.urlunsplit((endpoint.scheme, endpoint.netloc, endpoint.path[:-8], "", ""))
        else:
            payload = build_async_task_payload(self.config, target, media, content_id, key)
            base_url = self.config["tgbot_api_base_url"]
        self.pending_deliveries[target["id"]] = {
            "target_id": target["id"],
            "media_path": str(media.resolve()),
            "content_id": content_id,
            "revision": revision,
            "record_once": bool(target.get("record_once", False)),
            "delete_after_delivery": bool(target.get("delete_after_delivery", False)),
            "idempotency_key": key,
            "task_id": str(payload.get("id") or ""),
            "request_payload": payload,
            "source_identity": identity,
            "delivery_mode": mode,
            "api_base_url": base_url,
            "task_state": "pending_submit",
            "source_disposition": "retry_later",
            "submit_attempts": 0,
            "retry_requests": 0,
            "not_found_count": 0,
            "transient_failures": 0,
            "next_action_at": "",
            "last_http_status": 0,
            "last_error": "",
            "created_at": iso_now(),
            "updated_at": iso_now(),
        }
        known = self.status.get("delivery_receipts", {}).get(key)
        if isinstance(known, dict):
            if known.get("source_identity") == identity and isinstance(known.get("receipt"), dict):
                self.pending_deliveries[target["id"]].update(task_id=known["task_id"], task_state="delivered", receipt=known["receipt"])
            else:
                self.pending_deliveries[target["id"]].update(task_state="retained_manual", last_error="completed_source_conflict")
        # Persist the entire request and its file identity before any HTTP call.
        self.write_status()

    def _pending_config(self, pending: dict[str, Any]) -> dict[str, Any]:
        config = dict(self.config)
        config["delivery_mode"] = pending["delivery_mode"]
        config["tgbot_api_base_url"] = pending["api_base_url"]
        return config

    def _hold_delivery(self, target_id: str, pending: dict[str, Any], reason: str) -> None:
        pending.update(task_state="retained_manual", source_disposition="retain", next_action_at="", last_error=reason)
        self._set_status(target_id, state="delivery_retained", pid=0, last_error=reason)

    def _source_unchanged(self, target_id: str, pending: dict[str, Any], media: pathlib.Path) -> bool:
        try:
            unchanged = pending.get("source_identity") == source_identity(media)
        except OSError:
            unchanged = False
        if not unchanged:
            self._hold_delivery(target_id, pending, "source_identity_missing_or_changed")
        return unchanged

    def _action_due(self, pending: dict[str, Any]) -> bool:
        next_action = parse_iso(str(pending.get("next_action_at") or ""))
        return next_action is None or next_action <= utc_now()

    def _schedule_pending(self, pending: dict[str, Any], seconds: int, state: str, error: str = "") -> None:
        pending["task_state"] = state
        pending["last_error"] = error[:160]
        pending["next_action_at"] = (utc_now() + dt.timedelta(seconds=max(1, seconds))).isoformat().replace("+00:00", "Z")
        pending["updated_at"] = iso_now()
        self.write_status()

    def _cleanup_blocker(self, target_id: str, media: pathlib.Path) -> str:
        """Keep deletion inside the recorder root and away from known consumers."""
        try:
            output_root = pathlib.Path(self.config["output_dir"]).resolve()
            if media.is_symlink():
                return "source_is_symlink"
            resolved = media.resolve(strict=True)
            info = media.lstat()
        except FileNotFoundError:
            return "source_missing_before_cleanup"
        except OSError as exc:
            return cleanup_error_reason(exc)
        if resolved.parent != output_root:
            return "source_outside_output_directory"
        if not stat.S_ISREG(info.st_mode):
            return "source_not_regular_file"
        if info.st_nlink > 1:
            return "source_has_other_hard_links"
        for other_id, other in self.pending_deliveries.items():
            if other_id == target_id:
                continue
            try:
                other_path = pathlib.Path(str(other.get("media_path") or "")).resolve()
            except OSError:
                continue
            if other_path == resolved:
                return "source_referenced_by_other_delivery"
        for active in self.active.values():
            try:
                if active.output_part.resolve() == resolved:
                    return "source_referenced_by_active_recording"
            except OSError:
                continue
        return ""

    def _schedule_cleanup_retry(self, target_id: str, pending: dict[str, Any], reason: str) -> None:
        attempt = int(pending.get("cleanup_attempts") or 0) + 1
        delay = retry_delay_seconds(self.config, attempt, str(pending.get("idempotency_key") or target_id))
        next_action = (utc_now() + dt.timedelta(seconds=delay)).isoformat().replace("+00:00", "Z")
        code = persisted_reason(reason)[:160]
        pending.update(task_state="cleanup_pending", cleanup_attempts=attempt,
                       next_action_at=next_action, last_error=code, updated_at=iso_now())
        receipt = self.status.setdefault("delivery_receipts", {}).get(str(pending.get("idempotency_key") or ""))
        if isinstance(receipt, dict):
            receipt.update(cleanup_state="cleanup_pending", cleanup_attempts=attempt,
                           next_cleanup_at=next_action, last_error=code)
        self._set_status(target_id, state="cleanup_pending", pid=0,
                         output_name=pathlib.Path(str(pending.get("media_path") or "")).name,
                         source_disposition="caller_may_delete", cleanup_state="cleanup_pending",
                         cleanup_attempts=attempt, next_cleanup_at=next_action, last_error=code)
        LOG.warning("Streamlink source cleanup deferred target=%s reason=%s retry_in=%s", target_id, code, delay)

    def _record_unconfirmed_cleanup(self, target_id: str, pending: dict[str, Any], reason: str) -> None:
        receipt = self.status.setdefault("delivery_receipts", {}).get(str(pending.get("idempotency_key") or ""))
        if isinstance(receipt, dict):
            receipt.update(cleanup_state="missing_unconfirmed", cleanup_observed_absent_at=iso_now(),
                           last_error=reason[:160])
        self.pending_deliveries.pop(target_id, None)
        self._set_status(target_id, state="cleanup_unconfirmed", pid=0,
                         output_name=pathlib.Path(str(pending.get("media_path") or "")).name,
                         source_disposition="unknown", cleanup_state="missing_unconfirmed",
                         last_error=reason[:160], retained_reason="file_absence_not_confirmed_by_recorder")

    def _finish_delivery(self, target_id: str, pending: dict[str, Any], media: pathlib.Path) -> None:
        receipt = pending.get("receipt")
        if not isinstance(receipt, dict) or not complete_receipt(receipt, str(pending.get("task_id") or "")):
            self._hold_delivery(target_id, pending, "delivery_receipt_incomplete")
            return
        if not self._source_unchanged(target_id, pending, media):
            return
        key = str(pending["idempotency_key"])
        receipts = self.status.setdefault("delivery_receipts", {})
        entry = receipts.setdefault(key, {})
        entry.update(task_id=pending["task_id"], receipt=receipt,
                     media_path=str(media), source_identity=pending["source_identity"])
        entry.setdefault("completed_at", iso_now())
        completed_revision = ""
        if pending.get("record_once"):
            completed_revision = str(pending.get("revision") or "")
            self.completed_revision[target_id] = completed_revision

        if not pending.get("delete_after_delivery"):
            entry.update(cleanup_state="retained_manual", retained_reason="delete_after_delivery_disabled")
            pending.update(task_state="delivered", next_action_at="", cleanup_state="retained_manual")
            self.pending_deliveries.pop(target_id, None)
            try:
                self._set_status(target_id, state="delivered", pid=0, last_finished_at=iso_now(),
                                 output_name=media.name, last_error="", completed_revision=completed_revision,
                                 source_disposition="retained_manual", cleanup_state="retained_manual",
                                 retained_reason="delete_after_delivery_disabled")
            except OSError:
                self.pending_deliveries[target_id] = pending
                raise
            LOG.info("delivery completed; source retained by configuration target=%s", target_id)
            return

        blocker = self._cleanup_blocker(target_id, media)
        if blocker.startswith("source_referenced_by_"):
            self._schedule_cleanup_retry(target_id, pending, blocker)
            return
        if blocker:
            self._hold_delivery(target_id, pending, blocker)
            return

        # Persist the cleanup intent before removing the path. A restart can
        # distinguish an interrupted cleanup from a missing source that was
        # never approved for deletion.
        started_at = iso_now()
        entry.update(cleanup_state="deleting", cleanup_started_at=started_at,
                     cleanup_attempts=int(pending.get("cleanup_attempts") or 0))
        pending.update(task_state="cleanup_pending", next_action_at="", cleanup_state="deleting",
                       updated_at=started_at)
        self._set_status(target_id, state="cleanup_pending", pid=0, output_name=media.name,
                         source_disposition="caller_may_delete", cleanup_state="deleting",
                         cleanup_attempts=int(pending.get("cleanup_attempts") or 0),
                         completed_revision=completed_revision, last_error="")
        try:
            media.unlink()
        except FileNotFoundError:
            self._record_unconfirmed_cleanup(target_id, pending, "source_missing_during_cleanup")
            return
        except OSError as exc:
            self._schedule_cleanup_retry(target_id, pending, cleanup_error_reason(exc))
            return

        cleanup_at = iso_now()
        entry.update(cleanup_state="deleted", cleanup_at=cleanup_at, last_error="")
        pending.update(task_state="delivered", next_action_at="", cleanup_state="deleted",
                       updated_at=cleanup_at, last_error="")
        # Keep the completed receipt plus the pending tombstone durable before
        # the tombstone is removed, so a restart never resubmits the upload.
        self.write_status()
        self.pending_deliveries.pop(target_id, None)
        try:
            self._set_status(target_id, state="delivered", pid=0, last_finished_at=cleanup_at,
                             output_name=media.name, last_error="", completed_revision=completed_revision,
                             source_disposition="deleted", cleanup_state="deleted", cleanup_at=cleanup_at,
                             cleanup_attempts=int(pending.get("cleanup_attempts") or 0), retained_reason="")
        except OSError:
            self.pending_deliveries[target_id] = pending
            raise
        LOG.info("delivery completed and approved source removed target=%s", target_id)

    def _quarantine_delivery(self, target_id: str, pending: dict[str, Any], media: pathlib.Path, reason: str) -> None:
        # Moving an external-owned file can break another queued consumer even
        # when no process currently holds it open. Quarantine it logically.
        pending.update(task_state="quarantined", source_disposition="quarantine",
                       last_error=reason[:160], next_action_at="", updated_at=iso_now())
        self._set_status(target_id, state="quarantined", pid=0, output_name=media.name,
                         last_error=reason[:160], retained_reason="coordinator_required")

    def _handle_api_failure(self, target_id: str, pending: dict[str, Any], exc: BaseException, action: str) -> None:
        status = exc.status if isinstance(exc, TGBotAPIError) else 0
        code = f"http_{status}" if 100 <= status <= 599 else safe_error(exc)
        pending["last_http_status"] = status
        pending["updated_at"] = iso_now()
        if status in {401, 403}:
            delay = max(900, int(self.config.get("delivery_retry_max_seconds") or 900))
            self._schedule_pending(pending, delay, "auth_failed", code)
            self._set_status(target_id, state="delivery_auth_failed", pid=0, last_error=code)
            return
        if status == 409:
            pending["task_state"] = "idempotency_conflict"
            pending["last_error"] = code
            pending["next_action_at"] = ""
            self._set_status(target_id, state="delivery_conflict", pid=0, last_error=code)
            return
        if 400 <= status < 500 and status != 429:
            pending["task_state"] = "request_rejected"
            pending["last_error"] = code
            pending["next_action_at"] = ""
            self._set_status(target_id, state="delivery_rejected", pid=0, last_error=code)
            return
        pending["transient_failures"] = int(pending.get("transient_failures") or 0) + 1
        attempts = pending["transient_failures"]
        delay = retry_delay_seconds(self.config, attempts, pending["idempotency_key"])
        self._schedule_pending(pending, delay, f"{action}_retry", code)
        self._set_status(target_id, state="delivery_retry_wait", pid=0, last_error=code)

    def _submit_legacy_delivery(self, target: dict[str, Any], pending: dict[str, Any], media: pathlib.Path) -> None:
        pending["submit_attempts"] += 1
        pending["task_state"] = "submitting"
        pending["updated_at"] = iso_now()
        self.write_status()
        try:
            status, result = tgbot_api_request(self._pending_config(pending), "POST", "/forward",
                                              json.loads(json.dumps(pending["request_payload"])))
        except (OSError, ValueError, TGBotAPIError) as exc:
            self._handle_api_failure(target["id"], pending, exc, "submit")
            return
        task_id = receipt_snapshot({"task_id": result.get("id") or result.get("task_id")})["task_id"]
        if status not in {200, 202} or not task_id:
            self._handle_api_failure(target["id"], pending, ValueError("invalid_task_response"), "submit")
            return
        # Legacy source matching can find an older random-ID task. Keep that
        # receipt ID; never invent a replacement after an uncertain response.
        pending.update(task_id=task_id, task_state="submitted", last_http_status=status)
        self.write_status()
        self._poll_async_delivery(target, pending, media)

    def _submit_async_delivery(self, target: dict[str, Any], pending: dict[str, Any], media: pathlib.Path) -> None:
        if int(pending.get("submit_attempts") or 0) > 0 and not pending.get("task_id"):
            self._hold_delivery(target["id"], pending, "async_submission_interrupted")
            return
        pending["submit_attempts"] = int(pending.get("submit_attempts") or 0) + 1
        pending["task_state"] = "submitting"
        pending["first_submit_at"] = pending.get("first_submit_at") or iso_now()
        pending["updated_at"] = iso_now()
        self.write_status()
        payload = json.loads(json.dumps(pending["request_payload"]))
        try:
            status, result = tgbot_api_request(
                self._pending_config(pending),
                "POST",
                "/api/v1/tasks",
                payload,
                str(pending["idempotency_key"]),
            )
        except (OSError, urllib.error.URLError, ValueError, json.JSONDecodeError, TGBotAPIError) as exc:
            pending["last_http_status"] = int(exc.status) if isinstance(exc, TGBotAPIError) else 0
            self._hold_delivery(target["id"], pending, "async_submission_unconfirmed")
            return
        task_id = receipt_snapshot(result)["task_id"]
        if status not in {200, 202} or not task_id:
            self._hold_delivery(target["id"], pending, "async_acceptance_id_missing")
            return
        pending["task_id"] = task_id
        pending["task_state"] = "submitted"
        pending["source_disposition"] = receipt_snapshot(result)["source_disposition"]
        pending["last_http_status"] = status
        pending["last_error"] = ""
        pending["not_found_count"] = 0
        pending["transient_failures"] = 0
        self._schedule_pending(pending, int(self.config["delivery_poll_seconds"]), "submitted")
        self._set_status(target["id"], state="delivery_submitted", pid=0, output_name=media.name, last_error="")

    def _request_task_retry(self, target: dict[str, Any], pending: dict[str, Any]) -> None:
        task_id = urllib.parse.quote(str(pending["task_id"]), safe="")
        pending["retry_requests"] = int(pending.get("retry_requests") or 0) + 1
        self.write_status()
        try:
            status, _ = tgbot_api_request(self._pending_config(pending), "POST", f"/api/v1/tasks/{task_id}/retry", {})
        except (OSError, urllib.error.URLError, ValueError, json.JSONDecodeError, TGBotAPIError) as exc:
            self._handle_api_failure(target["id"], pending, exc, "retry")
            return
        if status not in {200, 202}:
            self._handle_api_failure(target["id"], pending, ValueError("invalid_retry_response"), "retry")
            return
        pending["last_http_status"] = status
        pending["last_error"] = ""
        pending["transient_failures"] = 0
        self._schedule_pending(pending, int(self.config["delivery_poll_seconds"]), "retry_requested")
        self._set_status(target["id"], state="delivery_retry_requested", pid=0, last_error="")

    def _poll_async_delivery(self, target: dict[str, Any], pending: dict[str, Any], media: pathlib.Path) -> None:
        task_id = urllib.parse.quote(str(pending["task_id"]), safe="")
        try:
            status, result = tgbot_api_request(self._pending_config(pending), "GET", f"/api/v1/tasks/{task_id}")
        except TGBotAPIError as exc:
            if exc.status == 404:
                self._hold_delivery(target["id"], pending, "task_receipt_missing_after_attempt")
                return
            self._handle_api_failure(target["id"], pending, exc, "poll")
            return
        except (OSError, urllib.error.URLError, ValueError, json.JSONDecodeError) as exc:
            self._handle_api_failure(target["id"], pending, exc, "poll")
            return
        if status != 200 or result.get("task_id") != pending["task_id"]:
            self._hold_delivery(target["id"], pending, "receipt_identity_mismatch")
            return
        result = receipt_snapshot(result)
        pending["last_http_status"] = status
        pending["not_found_count"] = 0
        pending["transient_failures"] = 0
        pending["source_disposition"] = str(result.get("source_disposition") or "retry_later")
        pending["task_state"] = str(result.get("status") or "unknown")
        pending["last_error"] = receipt_reason(result)
        pending["updated_at"] = iso_now()
        pending["receipt"] = dict(result)
        self.write_status()
        if result["status"] == "unknown" or result["source_disposition"] == "unknown":
            self._hold_delivery(target["id"], pending, "receipt_schema_invalid")
            return
        disposition = pending["source_disposition"]
        if disposition == "caller_may_delete":
            self._finish_delivery(target["id"], pending, media)
            return
        if disposition == "quarantine":
            self._quarantine_delivery(target["id"], pending, media, pending["last_error"] or "tgbot_requested_quarantine")
            return
        if disposition == "retain":
            retryable = (result.get("retryable_deliveries_remaining") is True and result.get("retryable") is True
                         and result.get("uncertain_deliveries", 0) == 0)
            if retryable and int(pending.get("retry_requests") or 0) < int(self.config["delivery_max_retry_requests"]):
                self._request_task_retry(target, pending)
                return
            pending["task_state"] = "retained_manual"
            pending["next_action_at"] = ""
            self._set_status(target["id"], state="delivery_retained", pid=0, output_name=media.name, last_error=pending["last_error"] or "manual_review_required")
            return
        self._schedule_pending(pending, int(self.config["delivery_poll_seconds"]), "polling", pending["last_error"])
        self._set_status(target["id"], state="delivery_pending", pid=0, output_name=media.name, last_error=pending["last_error"])

    def _retry_pending_deliveries(self) -> None:
        """Reconcile durable deliveries without re-recording the source."""
        for target_id, pending in list(self.pending_deliveries.items()):
            target = self.config.get("targets", {}).get(target_id)
            media = pathlib.Path(pending["media_path"])
            key = str(pending.get("idempotency_key") or "")
            receipt_entry = self.status.setdefault("delivery_receipts", {}).get(key)
            delivery_complete = (
                pending.get("task_state") in {"delivered", "cleanup_pending"}
                and isinstance(pending.get("receipt"), dict)
                and complete_receipt(pending["receipt"], str(pending.get("task_id") or ""))
            )

            # A durable cleanup receipt is reconciled even if recording or a
            # target has since been disabled. It must never cause an upload to
            # be submitted again.
            if delivery_complete:
                if isinstance(receipt_entry, dict) and receipt_entry.get("cleanup_state") == "deleted":
                    if media.exists():
                        pending.update(task_state="retained_manual", next_action_at="",
                                       last_error="media_path_reappeared_after_cleanup")
                        self._set_status(target_id, state="cleanup_conflict", pid=0,
                                         cleanup_state="path_reappeared", last_error=pending["last_error"])
                        continue
                    self.pending_deliveries.pop(target_id, None)
                    self._set_status(target_id, state="delivered", pid=0,
                                     output_name=media.name, last_error="",
                                     source_disposition="deleted", cleanup_state="deleted",
                                     cleanup_at=receipt_entry.get("cleanup_at", ""),
                                     cleanup_attempts=int(receipt_entry.get("cleanup_attempts") or 0),
                                     retained_reason="")
                    continue
                if not media.is_file():
                    if (pending.get("task_state") == "cleanup_pending"
                            or (isinstance(receipt_entry, dict) and receipt_entry.get("cleanup_state") in {"deleting", "cleanup_pending"})):
                        self._record_unconfirmed_cleanup(target_id, pending, "source_missing_during_cleanup_recovery")
                    else:
                        pending.update(task_state="media_missing", last_error="pending_media_missing", next_action_at="")
                        self._set_status(target_id, state="delivery_missing", pid=0, last_error="pending_media_missing")
                    continue
                if pending.get("task_state") == "cleanup_pending" and not self._action_due(pending):
                    continue
                self._finish_delivery(target_id, pending, media)
                continue

            if not self.config.get("enabled", True) or not target or not target.get("enabled", True):
                self._set_status(target_id, state="delivery_paused", pid=0, last_error="source_disabled")
                continue
            if not media.is_file():
                pending["task_state"] = "media_missing"
                pending["last_error"] = "pending_media_missing"
                pending["next_action_at"] = ""
                pending["updated_at"] = iso_now()
                self._set_status(target_id, state="delivery_missing", pid=0, last_error="pending_media_missing")
                continue
            if str(pending.get("task_state") or "") in TERMINAL_PENDING_STATES:
                continue
            if not self._action_due(pending):
                continue
            if not isinstance(pending.get("request_payload"), dict) or not self._source_unchanged(target_id, pending, media):
                self._hold_delivery(target_id, pending, "source_identity_or_request_missing_or_changed")
                continue
            if pending["delivery_mode"] == DELIVERY_LEGACY:
                if pending["submit_attempts"] == 0:
                    self._submit_legacy_delivery(target, pending, media)
                else:
                    self._poll_async_delivery(target, pending, media)
                continue
            if not pending.get("task_id"):
                self._submit_async_delivery(target, pending, media)
            else:
                self._poll_async_delivery(target, pending, media)

    def _finish(self, active: ActiveRecording, return_code: int) -> None:
        """Finalize, optionally remux and deliver a completed child process."""
        target = active.target
        target_id = target["id"]
        with contextlib.suppress(Exception):
            active.log_handle.close()
        self.active.pop(target_id, None)
        part = active.output_part
        if not part.exists() or part.stat().st_size <= 0:
            part.unlink(missing_ok=True)
            self._set_status(target_id, state="waiting", pid=0, last_finished_at=iso_now(), last_error=f"streamlink_exit_{return_code}")
            return
        if return_code != 0:
            failed = part.with_name(part.name.replace(".part.ts", ".failed.ts"))
            os.replace(part, failed)
            self._set_status(target_id, state="recording_failed", pid=0, last_finished_at=iso_now(), output_name=failed.name, last_error=f"streamlink_exit_{return_code}")
            LOG.warning("recording failed; preserved file without delivery target=%s exit=%s", target_id, return_code)
            return
        media = part.with_name(part.name.replace(".part.ts", ".ts"))
        os.replace(part, media)
        if target["remux_to_mp4"]:
            try:
                media = remux_to_mp4(self.config, media)
            except Exception as exc:
                LOG.warning("remux failed target=%s error=%s; delivering TS", target_id, safe_error(exc))
        content_id = media.stem

        # Persist intent before attempting delivery. The pending record is removed only
        # after tgbot reports success.
        self._queue_pending_delivery(
            target,
            media,
            content_id,
            active.revision,
        )

        self._set_status(
            target_id,
            state="delivering",
            pid=0,
            last_finished_at=iso_now(),
            output_name=media.name,
            last_error="",
        )

        # Both endpoints accept durable work; final success comes from the
        # persisted receipt rather than the lifetime of a producer connection.
        self._retry_pending_deliveries()

    def tick(self) -> None:
        """Perform one reconciliation, completion, retry and scheduling cycle."""
        self.load_config()
        self._retry_pending_deliveries()
        for target_id, active in list(self.active.items()):
            return_code = active.process.poll()
            if return_code is not None:
                self._finish(active, return_code)
        if not self.config.get("enabled", True):
            return
        try:
            free_bytes = shutil.disk_usage(self.config["output_dir"]).free
            disk_error = "" if free_bytes >= self.config["min_free_bytes"] else "disk_reserve_exhausted"
        except OSError:
            free_bytes = None
            disk_error = "disk_status_unavailable"
        self.status["disk_pressure"] = {"blocked": bool(disk_error), "free_bytes": free_bytes,
                                        "reserve_bytes": self.config["min_free_bytes"], "error": disk_error}
        if disk_error:
            for target in self.config["targets"].values():
                if target["enabled"] and target["id"] not in self.active and target["id"] not in self.pending_deliveries:
                    self._set_status(target["id"], state="disk_pressure", pid=0, last_error=disk_error)
            self.write_status()
            return
        capacity = int(self.config["max_concurrent"]) - len(self.active)
        if capacity <= 0:
            return
        for target in self.config["targets"].values():
            if capacity <= 0:
                break
            if not target["enabled"] or target["id"] in self.active:
                continue
            if target["id"] in self.pending_deliveries:
                pending = self.pending_deliveries[target["id"]]
                retained = pending.get("task_state") in TERMINAL_PENDING_STATES
                state = "cleanup_pending" if pending.get("task_state") == "cleanup_pending" else (
                    "delivery_retained" if retained else "waiting_delivery")
                self._set_status(target["id"], state=state,
                                 pid=0, last_error=pending.get("last_error", ""))
                continue
            revision = str(target.get("updated_at") or "")
            if target["record_once"] and self.completed_revision.get(target["id"]) == revision:
                self._set_status(target["id"], state="completed_once", pid=0, last_error="", completed_revision=revision)
                continue
            try:
                self._start(target)
                capacity -= 1
            except Exception as exc:
                LOG.error("could not start target=%s error=%s", target["id"], safe_error(exc))
                self._set_status(target["id"], state="start_failed", pid=0, last_error=safe_error(exc))

    def shutdown(self) -> None:
        """Stop all owned children while keeping partial files recoverable."""
        for active in list(self.active.values()):
            self._terminate(active, "service shutdown")
