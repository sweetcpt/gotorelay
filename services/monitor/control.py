"""Bounded same-process control channel for idol-monitor.

Go writes HMAC-authenticated request envelopes into the requests directory.
The running monitor atomically claims them and executes only a typed schedule
task already loaded in this process. No command, function name, argv or
credential is accepted from a request.
"""

import base64
import hashlib
import hmac
import json
import os
import re
import tempfile
import time
from contextvars import ContextVar
from pathlib import Path


_SAFE_ID = re.compile(r"^[A-Za-z0-9_.:-]{1,160}$")
_STREAMS = {
    "x": {"timeline"},
    "instagram": {"stories", "feed_reels"},
    "youtube": {"live"},
}
_CURRENT_OPERATION = ContextVar("mcp_python_operation", default=None)
_SCAN_EVIDENCE = ContextVar("mcp_python_scan_evidence", default=None)
_MAX_CONTROL_FILE = 65536
_MAX_CHILD_TASKS = 256
_CHILD_ID = re.compile(r"^(?:legacy-social-get-|source-forward-)[0-9a-f]{32}$")


def scan_discovered(count):
    evidence = _SCAN_EVIDENCE.get()
    if evidence is not None:
        evidence["discovered"] = count


def scan_item(state, count=1):
    evidence = _SCAN_EVIDENCE.get()
    if evidence is not None:
        evidence[state] += count


def scan_task_accepted(task_id):
    """Only called for the exact durable ID acknowledged by GotoBot."""
    evidence = _SCAN_EVIDENCE.get()
    if evidence is None or not isinstance(task_id, str) or not _CHILD_ID.fullmatch(task_id):
        return
    if task_id in evidence["task_ids"]:
        return
    if len(evidence["task_ids"]) >= _MAX_CHILD_TASKS:
        evidence["task_ids_truncated"] = True
    else:
        evidence["task_ids"].append(task_id)


def current_operation_id():
    current = _CURRENT_OPERATION.get()
    return current[0] if current else ""


def manual_forward_headers(body):
    current = _CURRENT_OPERATION.get()
    if not current:
        return {}
    operation_id, key = current
    signature = hmac.new(
        key, operation_id.encode("utf-8") + b"\n" + body, hashlib.sha256
    ).hexdigest()
    return {
        "X-MCP-Python-Operation": operation_id,
        "X-MCP-Python-Signature": signature,
    }


def _read_bounded(path):
    if path.is_symlink():
        raise ValueError("symlink_not_allowed")
    try:
        stat = path.stat()
    except OSError as exc:
        raise ValueError("file_unavailable") from exc
    if not path.is_file() or stat.st_size <= 0 or stat.st_size > _MAX_CONTROL_FILE:
        raise ValueError("invalid_file")
    with open(path, "rb") as handle:
        data = handle.read(_MAX_CONTROL_FILE + 1)
    if len(data) > _MAX_CONTROL_FILE:
        raise ValueError("file_too_large")
    return data


def config_revision(cfg):
    raw = json.dumps(cfg, ensure_ascii=False, sort_keys=True, separators=(",", ":"), allow_nan=False)
    return hashlib.sha256(raw.encode("utf-8")).hexdigest()


def _atomic_write(path, data):
    path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    fd, raw_tmp = tempfile.mkstemp(prefix=".mcp-control-", dir=path.parent)
    tmp = Path(raw_tmp)
    try:
        os.chmod(tmp, 0o600)
        with os.fdopen(fd, "wb") as handle:
            handle.write(data)
            handle.flush()
            os.fsync(handle.fileno())
        for attempt in range(20):
            try:
                os.replace(tmp, path)
                return
            except PermissionError:
                if attempt == 19:
                    raise
                time.sleep(0.005)
    finally:
        try:
            tmp.unlink()
        except FileNotFoundError:
            pass


class MonitorControl:
    VERSION = 1

    def __init__(self, cfg):
        section = cfg.get("mcp_control") or {}
        self.enabled = bool(section.get("enabled", False))
        self.owner = str(section.get("owner") or "idol-monitor").strip()
        self.root = Path(str(section.get("directory") or "")).expanduser()
        env_name = str(section.get("hmac_key_env") or "").strip()
        secret = os.environ.get(env_name, "") if env_name else str(section.get("hmac_key") or "")
        self.key = secret.encode("utf-8")
        self.request_ttl = int(section.get("request_ttl_seconds", 120) or 120)
        self.heartbeat_ttl = int(section.get("heartbeat_ttl_seconds", 90) or 90)
        if not self.enabled:
            return
        if not self.root.is_absolute():
            raise ValueError("mcp_control.directory must be an absolute local path")
        if not _SAFE_ID.fullmatch(self.owner):
            raise ValueError("mcp_control.owner is invalid")
        if len(self.key) < 32:
            raise ValueError("mcp_control HMAC key must be at least 32 bytes")
        if self.request_ttl < 5 or self.request_ttl > 600:
            raise ValueError("mcp_control.request_ttl_seconds out of range")
        self.root.mkdir(mode=0o700, parents=True, exist_ok=True)
        if self.root.is_symlink() or not self.root.is_dir():
            raise ValueError("mcp_control.directory must be a real directory")
        for name in ("requests", "claims", "results", "cancelled"):
            child = self.root / name
            child.mkdir(mode=0o700, exist_ok=True)
            if child.is_symlink() or not child.is_dir():
                raise ValueError("mcp_control subdirectory must be a real directory")

    def _encode(self, payload):
        body = json.dumps(payload, sort_keys=True, separators=(",", ":"), allow_nan=False).encode("utf-8")
        encoded = base64.urlsafe_b64encode(body).decode("ascii").rstrip("=")
        signature = hmac.new(self.key, body, hashlib.sha256).hexdigest()
        return json.dumps({"payload": encoded, "signature": signature}, sort_keys=True).encode("utf-8")

    def _decode(self, data):
        try:
            envelope = json.loads(data)
            encoded = envelope["payload"]
            signature = envelope["signature"]
            padding = "=" * (-len(encoded) % 4)
            body = base64.urlsafe_b64decode(encoded + padding)
        except (KeyError, TypeError, ValueError, json.JSONDecodeError):
            raise ValueError("invalid_envelope") from None
        expected = hmac.new(self.key, body, hashlib.sha256).hexdigest()
        if not hmac.compare_digest(str(signature), expected):
            raise ValueError("invalid_signature")
        try:
            value = json.loads(body)
        except json.JSONDecodeError:
            raise ValueError("invalid_payload") from None
        if not isinstance(value, dict):
            raise ValueError("invalid_payload")
        return value

    def _result_path(self, operation_id):
        return self.root / "results" / f"{operation_id}.json"

    def _write_result(self, operation_id, payload):
        payload = dict(payload)
        payload.update(version=self.VERSION, operation_id=operation_id, owner=self.owner)
        _atomic_write(self._result_path(operation_id), self._encode(payload))

    def heartbeat(self, tasks, cfg):
        if not self.enabled:
            return
        sources = []
        for task in tasks:
            sources.append({
                "platform": task.get("platform", ""),
                "stream": task.get("stream", ""),
                "account_id": task.get("account_id", ""),
                "source_id": task.get("source_id", ""),
                "running": bool(task.get("running")),
                "last_state": task.get("last_state", "unknown"),
                "last_started_at": task.get("last_started_at", 0),
                "last_finished_at": task.get("last_finished_at", 0),
                "next_scheduled_at": task.get("next", 0),
                "next_allowed_at": task.get("next_allowed_at", 0),
                "reason": task.get("last_reason", ""),
            })
        payload = {
            "version": self.VERSION,
            "owner": self.owner,
            "heartbeat_at": time.time(),
            "config_revision": config_revision(cfg),
            "sources": sources,
        }
        _atomic_write(self.root / "status.json", self._encode(payload))

    def restore(self, tasks, cfg):
        """Restore only signed local cooldown/status evidence after restart."""
        if not self.enabled:
            return
        self._reconcile_claims()
        path = self.root / "status.json"
        if not path.exists():
            return
        try:
            status = self._decode(_read_bounded(path))
        except (OSError, ValueError):
            return
        if (status.get("version") != self.VERSION or status.get("owner") != self.owner
                or status.get("config_revision") != config_revision(cfg)):
            return
        previous = {}
        for item in status.get("sources") or []:
            if not isinstance(item, dict):
                continue
            key = (
                item.get("platform"), item.get("stream"),
                item.get("account_id"), item.get("source_id", ""),
            )
            previous[key] = item
        now = time.time()
        for task in tasks:
            key = (
                task.get("platform"), task.get("stream"),
                task.get("account_id"), task.get("source_id", ""),
            )
            item = previous.get(key)
            if not item:
                continue
            try:
                next_allowed = float(item.get("next_allowed_at") or 0)
            except (TypeError, ValueError):
                continue
            if now < next_allowed <= now + 86400:
                task["next_allowed_at"] = next_allowed
            task["last_state"] = str(item.get("last_state") or "unknown")
            task["last_reason"] = str(item.get("reason") or "")
            task["last_started_at"] = float(item.get("last_started_at") or 0)
            task["last_finished_at"] = float(item.get("last_finished_at") or 0)

    def _reconcile_claims(self):
        for claim in sorted((self.root / "claims").glob("*.json")):
            operation_id = claim.stem
            if not _SAFE_ID.fullmatch(operation_id) or self._result_path(operation_id).exists():
                continue
            try:
                request = self._decode(_read_bounded(claim))
            except (OSError, ValueError):
                continue
            if (request.get("version") != self.VERSION
                    or request.get("operation_id") != operation_id
                    or request.get("owner") != self.owner):
                continue
            self._write_result(operation_id, {
                "state": "uncertain",
                "error_code": "interrupted_execution",
                "finished_at": time.time(),
            })

    def _validate_request(self, request, cfg):
        now = time.time()
        required = ("version", "operation_id", "owner", "action", "platform", "stream",
                    "account_id", "config_revision", "route_revision", "issued_at", "expires_at")
        if any(key not in request for key in required):
            return "invalid_request"
        if request["version"] != self.VERSION or request["action"] != "run":
            return "invalid_request"
        for key in ("operation_id", "owner", "platform", "stream", "account_id", "config_revision", "route_revision"):
            if not isinstance(request[key], str) or not _SAFE_ID.fullmatch(request[key]):
                return "invalid_request"
        if request["owner"] != self.owner:
            return "owner_mismatch"
        if request["platform"] not in _STREAMS or request["stream"] not in _STREAMS[request["platform"]]:
            return "unsupported_stream"
        try:
            issued = float(request["issued_at"])
            expires = float(request["expires_at"])
        except (TypeError, ValueError):
            return "invalid_request"
        if expires <= issued or expires - issued > self.request_ttl or now > expires or issued > now + 30:
            return "expired_request"
        if request["config_revision"] != config_revision(cfg):
            return "config_revision_changed"
        return ""

    def process_one(self, tasks, cfg, execute):
        if not self.enabled:
            return False
        requests = sorted((self.root / "requests").glob("*.json"))
        if not requests:
            self.heartbeat(tasks, cfg)
            return False
        path = requests[0]
        operation_id = path.stem
        if not _SAFE_ID.fullmatch(operation_id) or path.is_symlink():
            try:
                os.replace(path, self.root / "cancelled" / path.name)
            except OSError:
                pass
            self.heartbeat(tasks, cfg)
            return False
        claim = self.root / "claims" / path.name
        cancelled = self.root / "cancelled" / path.name
        if claim.exists():
            try:
                os.replace(path, cancelled)
            except OSError:
                pass
            self.heartbeat(tasks, cfg)
            return True
        try:
            os.replace(path, claim)
        except FileNotFoundError:
            return False
        if self._result_path(operation_id).exists():
            return True
        try:
            request = self._decode(_read_bounded(claim))
            if request.get("operation_id") != operation_id:
                raise ValueError("operation_id_mismatch")
            reason = self._validate_request(request, cfg)
            if reason:
                self._write_result(operation_id, {"state": "blocked", "error_code": reason, "finished_at": time.time()})
                return True
            matches = [
                task for task in tasks
                if task.get("platform") == request["platform"]
                and task.get("stream") == request["stream"]
                and task.get("account_id") == request["account_id"]
            ]
            source_id = str(request.get("source_id") or "")
            if source_id:
                matches = [task for task in matches if task.get("source_id") == source_id]
            if len(matches) != 1:
                self._write_result(operation_id, {
                    "state": "blocked",
                    "error_code": "source_not_unique" if len(matches) > 1 else "source_not_loaded",
                    "finished_at": time.time(),
                })
                return True
            task = matches[0]
            if task.get("running"):
                self._write_result(operation_id, {
                    "state": "blocked", "error_code": "source_busy",
                    "next_allowed_at": float(task.get("next_allowed_at") or 0),
                    "finished_at": time.time(),
                })
                return True
            next_allowed = float(task.get("next_allowed_at") or 0)
            if next_allowed > time.time():
                self._write_result(operation_id, {
                    "state": "blocked", "error_code": "source_cooldown",
                    "next_allowed_at": next_allowed, "finished_at": time.time(),
                })
                return True
            started = time.time()
            token = _CURRENT_OPERATION.set((operation_id, self.key))
            evidence = {"accepted": 0, "skipped": 0, "failed": 0,
                        "task_ids": [], "task_ids_truncated": False}
            scan_token = _SCAN_EVIDENCE.set(evidence)
            try:
                outcome = execute(task, cfg, manual=True)
            finally:
                _SCAN_EVIDENCE.reset(scan_token)
                _CURRENT_OPERATION.reset(token)
            result = {
                "state": outcome["state"],
                "error_code": outcome.get("error_code", ""),
                "started_at": started,
                "finished_at": outcome["finished_at"],
                "next_allowed_at": outcome.get("next_allowed_at", 0),
                "handled": 1,
            }
            if "discovered" in evidence or evidence["task_ids"]:
                evidence["counts_complete"] = (
                    "discovered" in evidence
                    and evidence["discovered"] == evidence["accepted"] + evidence["skipped"] + evidence["failed"]
                )
                result["scan"] = evidence
            self._write_result(operation_id, result)
            return True
        except (OSError, ValueError):
            self._write_result(operation_id, {
                "state": "blocked", "error_code": "invalid_signed_request",
                "finished_at": time.time(),
            })
            return True
        finally:
            self.heartbeat(tasks, cfg)
