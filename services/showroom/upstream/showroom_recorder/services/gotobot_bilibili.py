"""Delegate one recording to GotoBot; never publish through a second backend."""
import datetime
import hashlib
import re
from pathlib import Path

import requests

from .tgbot_config import tgbot_config_path

ENDPOINT = "http://127.0.0.1:8765/api/v1/tasks"
PRODUCER = "showroom-bilibili"
TASK_ID = re.compile(r"api-v1-[0-9]{8}-[0-9]{6}\.[0-9]{3}-[a-zA-Z0-9_-]+")
ACCEPTED_STATES = {"0", "1", "-1", "-6", "-7", "-8", "-9", "-10", "-13", "-15", "-30", "-40"}


class ReceiptPending(RuntimeError):
    """Retry readback of a durably identified task without another submission."""


def recording_key(room, path):
    identity = room.strip().lower() + "\0" + Path(path).name.lower()
    return "showroom-bili-v1:" + hashlib.sha256(identity.encode("utf-8")).hexdigest()


def auth_headers():
    # Reuse the existing local GotoBot API credential, never persist it in logs.
    config = tgbot_config_path().read_text(encoding="utf-8")
    match = re.search(r'^\s*api_token\s*:\s*["\']?([^"\'\s#]+)', config, re.M)
    if not match:
        raise RuntimeError("GotoBot API authentication is not configured")
    return {"X-Auth-Token": match.group(1)}


def checked_identity(data, key, task_id):
    if (not isinstance(data, dict)
            or data.get("producer_id") != PRODUCER
            or data.get("external_key") != key
            or data.get("source_ownership") != "external"
            or data.get("task_id") != task_id):
        raise RuntimeError("GotoBot recording task identity mismatch")


def verified_receipt(data):
    if not data.get("terminal"):
        return None
    deliveries = data.get("deliveries")
    if (data.get("status") not in ("done", "cleaned")
            or data.get("required_deliveries_complete") is not True
            or data.get("source_disposition") != "caller_may_delete"
            or any(data.get(k) != 0 for k in
                   ("failed_deliveries", "uncertain_deliveries", "pending_deliveries"))
            or not isinstance(deliveries, list) or len(deliveries) != 1):
        raise RuntimeError("GotoBot recording delivery not verified; retain and reconcile")
    delivery = deliveries[0]
    bv = delivery.get("external_id", "")
    checked_at = delivery.get("receipt_verified_at", "")
    try:
        timestamp = datetime.datetime.fromisoformat(checked_at.replace("Z", "+00:00"))
        valid_time = timestamp.year >= 2000 and timestamp.tzinfo is not None
    except (ValueError, TypeError, AttributeError):
        valid_time = False
    if (delivery.get("platform") != "bilibili"
            or delivery.get("required") is not True
            or not delivery.get("account_id")
            or delivery.get("status") not in ("done", "success")
            or not re.fullmatch(r"BV[0-9A-Za-z]{10}", bv)
            or delivery.get("external_url") != "https://www.bilibili.com/video/" + bv
            or delivery.get("remote_state") not in ACCEPTED_STATES
            or not valid_time):
        raise RuntimeError("GotoBot returned an incomplete Bilibili receipt")
    return bv, delivery["remote_state"], checked_at


def delegate(uploader):
    source = str(Path(uploader.file_path).resolve(strict=True))
    fingerprint = uploader.expected_source_fingerprint
    if not re.fullmatch(r"[0-9a-f]{64}", fingerprint):
        raise RuntimeError("Missing recording source fingerprint")
    key = recording_key(uploader.room_url_key, source)
    headers = auth_headers()
    headers["Idempotency-Key"] = key
    with requests.Session() as session:
        session.trust_env = False
        task_id = uploader.gotobot_task_id
        if not task_id:
            if uploader.persist_intent is None:
                raise RuntimeError("GotoBot delegation requires a durable local intent")
            response = session.post(
                ENDPOINT, headers=headers, timeout=15, allow_redirects=False,
                json={"producer_id": PRODUCER, "external_key": key,
                      "route_mode": "showroom_bilibili", "payload_class": "media",
                      "source_ownership": "external", "media_paths": [source],
                      "source": {"site": "showroom", "account": uploader.room_url_key,
                                 "content_id": fingerprint}},
            )
            if response.status_code not in (200, 202):
                raise RuntimeError("GotoBot delegation was not accepted; reconcile before retry")
            data = response.json()
            task_id = data.get("task_id", "")
            if data.get("accepted") is not True or not TASK_ID.fullmatch(task_id):
                raise RuntimeError("GotoBot returned no task ID")
            checked_identity(data, key, task_id)
            uploader.gotobot_task_id = task_id
            uploader.persist_intent(uploader)
        if not TASK_ID.fullmatch(task_id):
            raise RuntimeError("Invalid saved GotoBot task ID")
        try:
            response = session.get(ENDPOINT + "/" + task_id, headers=headers,
                                   timeout=15, allow_redirects=False)
        except (requests.exceptions.ConnectionError, requests.exceptions.Timeout):
            raise ReceiptPending("GotoBot receipt readback temporarily unavailable") from None
        if response.status_code == 429 or 500 <= response.status_code < 600:
            raise ReceiptPending("GotoBot receipt readback temporarily unavailable")
        if response.status_code != 200:
            raise RuntimeError("GotoBot task readback unavailable; retain and reconcile")
        data = response.json()
        checked_identity(data, key, task_id)
        receipt = verified_receipt(data)
        if receipt is None:
            raise ReceiptPending("GotoBot task is awaiting a terminal receipt")
        artifacts = data.get("artifacts")
        if (not isinstance(artifacts, list) or len(artifacts) != 1
                or not isinstance(artifacts[0], dict)
                or artifacts[0].get("owner") != "external"
                or artifacts[0].get("sha256") != fingerprint):
            raise RuntimeError("GotoBot recording artifact does not match the source")
        return receipt
