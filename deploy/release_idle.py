#!/usr/bin/env python3
"""Read-only ledger snapshot check; does not quiesce producers or workers.

This check alone is never permission to stop services: callers must first
establish a separate, race-free admission and worker drain protocol.
"""
from __future__ import annotations

import argparse
from datetime import datetime, timezone
import json
from pathlib import Path


class LedgerUnsafe(ValueError):
    pass


def ledger_records(records: object) -> list[dict]:
    """Accept the Go array and legacy keyed snapshots without losing identities."""
    if isinstance(records, list):
        items = [(None, record) for record in records]
    elif isinstance(records, dict):
        items = list(records.items())
    else:
        raise LedgerUnsafe("ledger must be an array or mapping")
    seen = set()
    result = []
    for key, record in items:
        if not isinstance(record, dict):
            raise LedgerUnsafe("malformed task")
        identity = record.get("id", key)
        if (not isinstance(identity, str) or not identity.strip()
                or (key is not None and key != identity) or identity in seen):
            raise LedgerUnsafe("missing, conflicting or duplicate task identity")
        task = record.get("task", {})
        if not isinstance(task, dict) or task.get("id", "") not in ("", identity):
            raise LedgerUnsafe("conflicting nested task identity")
        seen.add(identity)
        result.append(record)
    return result


_UNTOUCHED_DELIVERY_STATES = {"pending", "waiting", "unselected", "unconfigured"}


def _is_historical_failed_get(record: dict, queue: dict, deliveries: list[dict],
                              artifact_paths: list[str], artifacts: list[dict]) -> bool:
    """Mirror Go Record.FailedBeforeDelivery() plus a completed queue."""
    if record.get("status") != "failed" or queue.get("state") != "completed":
        return False
    task = record.get("task", {})
    url = task.get("url")
    if task.get("kind") != "get" or not isinstance(url, str) or not url.strip():
        return False
    if artifact_paths or artifacts or not deliveries:
        return False
    for delivery in deliveries:
        if delivery.get("status") not in _UNTOUCHED_DELIVERY_STATES:
            return False
        if delivery.get("attempts", 0) != 0:
            return False
        if delivery.get("external_id", "").strip() or delivery.get("external_url", "").strip():
            return False
    return True


def check_records(records: object, *, sqlite_cutover: bool = False) -> dict[str, int]:
    entries = ledger_records(records)
    uncertain = 0
    pending_or_waiting = 0
    historical_pending = 0
    blocked = 0
    for record in entries:
        allowed = {"done", "cleaned", "failed", "canceled"}
        if sqlite_cutover:
            allowed.add("cleanup_pending")
        if not isinstance(record, dict) or record.get("status") not in allowed:
            raise LedgerUnsafe("unsettled or malformed task")
        queue = record.get("queue", {})
        if not isinstance(queue, dict) or queue.get("state", "") not in {"", "completed", "blocked"}:
            raise LedgerUnsafe("unsettled or malformed queue")
        blocked += queue.get("state") == "blocked"
        if sqlite_cutover:
            lease = queue.get("lease_until")
            if lease:
                try:
                    expiry = datetime.fromisoformat(lease.replace("Z", "+00:00"))
                    if expiry.tzinfo is None or expiry > datetime.now(timezone.utc):
                        raise LedgerUnsafe("active queue lease")
                except (TypeError, AttributeError, ValueError) as exc:
                    raise LedgerUnsafe("invalid or active queue lease") from exc
        if record.get("status") == "cleanup_pending" and queue.get("state") != "completed":
            raise LedgerUnsafe("cleanup task still owns a queue")
        task = record.get("task", {})
        if "kind" in task and not isinstance(task["kind"], str):
            raise LedgerUnsafe("malformed task kind")
        if "url" in task and not isinstance(task["url"], str):
            raise LedgerUnsafe("malformed task url")
        deliveries = record.get("deliveries", [])
        if not isinstance(deliveries, list):
            raise LedgerUnsafe("malformed deliveries")
        for delivery in deliveries:
            if not isinstance(delivery, dict) or delivery.get("status") not in {
                "pending", "done", "failed", "unselected", "unconfigured", "waiting", "success", "uncertain", "skipped"
            }:
                raise LedgerUnsafe("active or malformed delivery")
            attempts = delivery.get("attempts", 0)
            if type(attempts) is not int or attempts < 0:
                raise LedgerUnsafe("malformed delivery attempts")
            if not isinstance(delivery.get("external_id", ""), str) or not isinstance(delivery.get("external_url", ""), str):
                raise LedgerUnsafe("malformed delivery receipt")
        artifact_paths = record.get("artifact_paths", [])
        if not isinstance(artifact_paths, list) or any(not isinstance(path, str) for path in artifact_paths):
            raise LedgerUnsafe("malformed artifact_paths")
        artifacts = record.get("artifacts", [])
        if not isinstance(artifacts, list):
            raise LedgerUnsafe("malformed artifacts")
        for artifact in artifacts:
            if not isinstance(artifact, dict) or artifact.get("state") not in {
                "ready", "quarantined", "retained", "deleted"
            }:
                raise LedgerUnsafe("active or malformed artifact")
        historical_failed_get = _is_historical_failed_get(record, queue, deliveries, artifact_paths, artifacts)
        for delivery in deliveries:
            uncertain += delivery["status"] == "uncertain"
            if delivery["status"] == "pending" and historical_failed_get:
                historical_pending += 1
            else:
                pending_or_waiting += delivery["status"] in {"pending", "waiting"}
    return {
        "records": len(entries),
        "uncertain": uncertain,
        "pending_or_waiting": pending_or_waiting,
        "historical_pending": historical_pending,
        "blocked": blocked,
    }


def require_cutover_safe(records: object) -> dict[str, int]:
    """Only quiescent historical work; never authorize a producer stop alone."""
    return check_records(records, sqlite_cutover=True)


def require_drained(records: object) -> dict[str, int]:
    result = check_records(records)
    if result["pending_or_waiting"] or result["blocked"]:
        raise LedgerUnsafe("pending, waiting or blocked work remains")
    return result


# v0.2.3 adds semantic fields that the reviewed v0.2.2 reader drops on
# serialization. Do not start that reader with non-default values: even a
# completed task can be retried later and a disabled rule can be re-enabled.
# Existing fields (e.g. partition and p3.route.copyright) are not included.
_POST_FIELDS = {
    "bilibili_dtime", "bilibili_line", "bilibili_submit",
    "bilibili_dynamic", "bilibili_no_reprint",
}
_ZERO_VALUES = (None, "", False, 0, "0001-01-01T00:00:00Z", "0001-01-01T00:00:00+00:00")


def _reject_fields(value: object, fields: set[str]) -> None:
    if not isinstance(value, dict):
        raise LedgerUnsafe("malformed rollback metadata")
    if any(key in value and value[key] not in _ZERO_VALUES for key in fields):
        raise LedgerUnsafe("new-version metadata prevents automatic downgrade")


def _check_delivery_fields(value: object) -> None:
    if value is None:
        return
    if not isinstance(value, list):
        raise LedgerUnsafe("malformed rollback delivery snapshot")
    for delivery in value:
        _reject_fields(delivery, _POST_FIELDS | {"copyright"})


def require_rollback_compatible(records: object, accounts: object) -> None:
    """Fail closed rather than lose fields or replay with different settings."""
    require_drained(records)
    for record in ledger_records(records):
        steps = record.get("execution_steps")
        if steps not in (None, []):
            raise LedgerUnsafe("new-version metadata prevents automatic downgrade")
        _reject_fields(record, {"execution_steps_dropped"})
        _reject_fields(record.get("queue", {}), {"dispatch_attempts", "next_dispatch_at"})
        _check_delivery_fields(record.get("deliveries", []))
        _check_delivery_fields(record.get("task", {}).get("deliveries", []))
        p3 = record.get("p3")
        if p3 is not None:
            if not isinstance(p3, dict):
                raise LedgerUnsafe("malformed rollback recording snapshot")
            _reject_fields(p3.get("route", {}), _POST_FIELDS)
            _check_delivery_fields(p3.get("deliveries", []))
    if not isinstance(accounts, dict) or not isinstance(accounts.get("room_rules"), dict):
        raise LedgerUnsafe("malformed rollback account rules")
    for rule in accounts["room_rules"].values():
        _reject_fields(rule, _POST_FIELDS | {"bilibili_partition", "bilibili_copyright"})


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("ledger", type=Path)
    parser.add_argument("--accounts", type=Path, help="optional ops-accounts.json for downgrade field check")
    args = parser.parse_args()
    try:
        with args.ledger.open(encoding="utf-8") as source:
            records = json.load(source)
        result = check_records(records)
        if args.accounts is not None:
            with args.accounts.open(encoding="utf-8") as accounts_source:
                accounts = json.load(accounts_source)
            require_rollback_compatible(records, accounts)
    except (OSError, ValueError) as exc:
        parser.exit(1, f"ledger snapshot rejected: {type(exc).__name__}\n")
    print(f"snapshot only: records={result['records']} uncertain={result['uncertain']} "
          f"pending_or_waiting={result['pending_or_waiting']} historical_pending={result['historical_pending']} "
          f"blocked={result['blocked']}; not a service-stop authorization")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
