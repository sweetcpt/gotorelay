"""Safe SHOWROOM-to-GotoBot OpenList delegation using the durable task ledger."""
from __future__ import annotations

import datetime
import hashlib
import re
from pathlib import Path

import requests

from .tgbot_config import tgbot_config_path

ENDPOINT = "http://127.0.0.1:8765/api/v1/tasks"
PRODUCER = "showroom-openlist"
TASK_ID = re.compile(r"api-v1-[0-9]{8}-[0-9]{6}\.[0-9]{3}-[a-zA-Z0-9_-]+")
RECEIPT_STRENGTHS = {"hash", "range_sample"}


class DelegationPending(RuntimeError):
    """A read-only poll found no final verified receipt yet."""


class DelegationUncertain(RuntimeError):
    """Submission or target identity is uncertain and must not be replayed."""


def recording_key(room: str, path: str) -> str:
    identity = room.strip().lower() + "\0" + Path(path).name.lower()
    return "showroom-openlist-v1:" + hashlib.sha256(identity.encode("utf-8")).hexdigest()


def auth_headers(config_path=None):
    if config_path is None:
        config_path = tgbot_config_path()
    try:
        config = Path(config_path).read_text(encoding="utf-8")
    except OSError:
        raise RuntimeError("GotoBot API authentication is unavailable") from None
    match = re.search(r'^\s*api_token\s*:\s*["\']?([^"\'\s#]+)', config, re.M)
    if not match:
        raise RuntimeError("GotoBot API authentication is not configured")
    return {"X-Auth-Token": match.group(1)}


def _checked_identity(data, key, task_id, target_id):
    if (not isinstance(data, dict) or data.get("producer_id") != PRODUCER
            or data.get("external_key") != key or data.get("source_ownership") != "external"
            or data.get("task_id") != task_id):
        raise DelegationUncertain("GotoBot OpenList task identity mismatch")
    deliveries = data.get("deliveries")
    if (not isinstance(deliveries, list) or len(deliveries) != 1
            or not isinstance(deliveries[0], dict)
            or deliveries[0].get("target_id") != target_id
            or deliveries[0].get("platform") != "openlist"
            or deliveries[0].get("required") is not True):
        raise DelegationUncertain("GotoBot OpenList target identity mismatch")
    return deliveries[0]


def _verified_receipt(data, delivery, source_sha256, filename):
    if not data.get("terminal"):
        return None
    if (data.get("status") not in ("done", "cleaned")
            or data.get("required_deliveries_complete") is not True
            or data.get("source_disposition") != "caller_may_delete"
            or any(data.get(name) != 0 for name in
                   ("failed_deliveries", "uncertain_deliveries", "pending_deliveries"))):
        raise DelegationUncertain("GotoBot OpenList task is terminal without a safe receipt")
    paths = delivery.get("remote_paths")
    strength = delivery.get("receipt_strength")
    remote_state = str(delivery.get("remote_state") or "")
    reliable_state = (
        strength == "hash" and (remote_state == "verified" or remote_state.startswith("verified:hash"))
    ) or (strength == "range_sample" and remote_state == "verified:range_sample")
    if (delivery.get("status") not in ("done", "success")
            or strength not in RECEIPT_STRENGTHS or not reliable_state
            or not isinstance(paths, list) or len(paths) != 1
            or not isinstance(paths[0], str) or not paths[0].strip()
            or Path(paths[0]).name != filename
            or delivery.get("external_id") != paths[0]):
        raise DelegationUncertain("GotoBot OpenList returned an incomplete file receipt")
    try:
        timestamp = datetime.datetime.fromisoformat(
            str(delivery.get("receipt_verified_at", "")).replace("Z", "+00:00"))
        if timestamp.year < 2000 or timestamp.tzinfo is None:
            raise ValueError
    except (ValueError, TypeError, AttributeError):
        raise DelegationUncertain("GotoBot OpenList receipt has no valid verification time") from None
    artifacts = data.get("artifacts")
    if not isinstance(artifacts, list) or not any(
            isinstance(item, dict) and str(item.get("sha256") or "").lower() == source_sha256
            for item in artifacts):
        raise DelegationUncertain("GotoBot task artifact SHA256 does not match the source")
    return {
        "remote_path": paths[0],
        "remote_state": str(delivery.get("remote_state") or ""),
        "receipt_verified_at": delivery["receipt_verified_at"],
        "receipt_strength": delivery["receipt_strength"],
    }


def submit_or_read(*, path, room, source_sha256, target_id, task_id="",
                   submission_started=False, persist_intent=None,
                   config_path=None, session=None):
    """Submit once, then perform one read-only GET per call until verified."""
    source = str(Path(path).resolve(strict=True))
    key = recording_key(room, source)
    headers = auth_headers(config_path)
    headers["Idempotency-Key"] = key
    client = session or requests.Session()
    client.trust_env = False
    owned_session = session is None
    try:
        if not task_id:
            if submission_started:
                raise DelegationUncertain("GotoBot submission was interrupted without a saved task ID; reconcile manually")
            if persist_intent is None:
                raise RuntimeError("GotoBot OpenList delegation requires a durable intent")
            persist_intent(key)
            try:
                response = client.post(
                    ENDPOINT, headers=headers, timeout=15, allow_redirects=False,
                    json={"producer_id": PRODUCER, "external_key": key,
                          "route_mode": "showroom_openlist", "delivery_target_id": target_id,
                          "payload_class": "media", "source_ownership": "external",
                          "media_paths": [source],
                          "source": {"site": "showroom", "account": room,
                                     "content_id": source_sha256}},
                )
            except requests.RequestException:
                raise DelegationUncertain("GotoBot submission outcome is uncertain; source retained") from None
            if response.status_code not in (200, 202):
                raise DelegationUncertain("GotoBot did not confirm OpenList task acceptance; source retained")
            try:
                data = response.json()
            except ValueError:
                raise DelegationUncertain("GotoBot returned an unreadable acceptance; source retained") from None
            if not isinstance(data, dict):
                raise DelegationUncertain("GotoBot returned an unreadable acceptance; source retained")
            task_id = data.get("task_id", "")
            if data.get("accepted") is not True or not TASK_ID.fullmatch(str(task_id)):
                raise DelegationUncertain("GotoBot returned no durable task ID")
            _checked_identity(data, key, task_id, target_id)
            # The caller must fsync this ID before any later work or polling.
            if persist_intent is not None:
                persist_intent(key, task_id)
            return None

        if not TASK_ID.fullmatch(str(task_id)):
            raise DelegationUncertain("Invalid saved GotoBot task ID")
        try:
            response = client.get(ENDPOINT + "/" + task_id, headers=headers,
                                  timeout=15, allow_redirects=False)
        except requests.RequestException:
            raise DelegationPending("GotoBot task readback temporarily unavailable") from None
        if response.status_code != 200:
            raise DelegationPending("GotoBot task readback temporarily unavailable")
        try:
            data = response.json()
        except ValueError:
            raise DelegationPending("GotoBot task readback temporarily unavailable") from None
        delivery = _checked_identity(data, key, task_id, target_id)
        receipt = _verified_receipt(data, delivery, source_sha256, Path(source).name)
        if receipt is None:
            raise DelegationPending("GotoBot OpenList delivery is still pending")
        return receipt
    finally:
        if owned_session:
            client.close()
