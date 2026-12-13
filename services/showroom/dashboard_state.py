"""Small, privacy-preserving, atomically-written dashboard state summary."""

import json
import os
import re
import tempfile
from copy import deepcopy
from datetime import datetime, timezone
from pathlib import Path


class DashboardStateWriter:
    def __init__(self, path, room_keys, now=None):
        self.path = Path(path)
        self._room_key_map = {}
        safe_to_original = {}
        for value in room_keys:
            original = str(value)
            safe = self._safe_room_key(original)
            previous = safe_to_original.get(safe)
            if previous is not None and previous != original:
                raise ValueError(f"room key collision: {previous!r} and {original!r}")
            safe_to_original[safe] = original
            self._room_key_map[original] = safe
        self.room_keys = list(safe_to_original)
        # Default must be a callable: a bare datetime freezes every timestamp
        # at construction time and the daily counters never reset.
        self.now = now if now is not None else (lambda: datetime.now(timezone.utc))
        self._state = None

    @staticmethod
    def _safe_room_key(value):
        value = str(value)
        value = re.sub(r"[^A-Za-z0-9_.-]", "_", value).strip("._")
        return (value or "room")[:80]

    def _get_now(self):
        value = self.now() if callable(self.now) else self.now
        if value.tzinfo is None:
            value = value.replace(tzinfo=timezone.utc)
        return value

    def _new_state(self, now):
        return {
            "schema_version": 1,
            "updated_at": now.isoformat(),
            "date": now.date().isoformat(),
            "timezone": now.tzname() or "UTC",
            "coverage": {"total": len(self.room_keys), "active": 0, "recording": 0, "mode": "partial"},
            "downloads": 0,
            "failures": 0,
            "rooms": {key: self._new_room() for key in self.room_keys},
            "recent_records": [],
        }

    @staticmethod
    def _new_room():
        return {"status": "idle", "last_heartbeat": None, "downloads": [], "events": []}

    def _load(self, now):
        if self._state is None or self._state.get("date") != now.date().isoformat():
            state = self._new_state(now)
        else:
            state = deepcopy(self._state)
        state["updated_at"] = now.isoformat()
        return state

    def _resolve_room_key(self, room_key):
        return self._room_key_map.get(str(room_key))

    def _record(self, state, room_key, status, now):
        room = state["rooms"].setdefault(room_key, self._new_room())
        # Keep room history shape stable even when loading an older state.
        room.setdefault("downloads", [])
        room.setdefault("events", [])
        room["status"] = "idle" if status == "heartbeat" else status
        if status in ("recording", "idle", "heartbeat"):
            room["last_heartbeat"] = now.isoformat()
        event_kind = {
            "heartbeat": "heartbeat",
            "recording": "recording_started",
            "downloaded": "downloaded",
            "failed": "failed",
            "idle": "idle",
        }.get(status, "idle")
        room["events"].append({"at": now.isoformat(), "kind": event_kind})
        room["events"] = room["events"][-30:]
        state["recent_records"].append({"room": room_key, "status": status, "at": now.isoformat()})
        state["recent_records"] = state["recent_records"][-20:]
        active = sum(1 for room in state["rooms"].values() if room.get("last_heartbeat"))
        recording = sum(1 for room in state["rooms"].values() if room.get("status") == "recording")
        state["coverage"].update({"active": active, "recording": recording,
                                   "mode": "complete" if active >= len(self.room_keys) and self.room_keys else "partial"})

    def _atomic_write(self, state):
        self.path.parent.mkdir(parents=True, exist_ok=True)
        fd, tmp_name = tempfile.mkstemp(prefix=".dashboard-", suffix=".tmp", dir=str(self.path.parent))
        try:
            with os.fdopen(fd, "w", encoding="utf-8", newline="\n") as handle:
                json.dump(state, handle, ensure_ascii=False, separators=(",", ":"))
                handle.flush()
                os.fsync(handle.fileno())
            os.replace(tmp_name, self.path)
            return True
        except Exception:
            return False
        finally:
            try:
                if os.path.exists(tmp_name):
                    os.unlink(tmp_name)
            except OSError:
                pass

    def _update(self, room_key, status):
        safe_room_key = self._resolve_room_key(room_key)
        if safe_room_key is None:
            return False
        now = self._get_now()
        state = self._load(now)
        self._record(state, safe_room_key, status, now)
        try:
            written = self._atomic_write(state)
        except Exception:
            return False
        if written:
            self._state = state
        return written

    def heartbeat(self, room_key):
        return self._update(room_key, "heartbeat")

    def mark_recording(self, room_key):
        return self._update(room_key, "recording")

    def mark_idle(self, room_key):
        return self._update(room_key, "idle")

    def mark_downloaded(self, room_key):
        safe_room_key = self._resolve_room_key(room_key)
        if safe_room_key is None:
            return False
        now = self._get_now()
        state = self._load(now)
        self._record(state, safe_room_key, "downloaded", now)
        state["downloads"] += 1
        room = state["rooms"][safe_room_key]
        room["downloads"].append({"finished_at": now.isoformat(), "result": "success"})
        room["downloads"] = room["downloads"][-20:]
        try:
            written = self._atomic_write(state)
        except Exception:
            return False
        if written:
            self._state = state
        return written

    def mark_failed(self, room_key, _error=None):
        safe_room_key = self._resolve_room_key(room_key)
        if safe_room_key is None:
            return False
        now = self._get_now()
        state = self._load(now)
        self._record(state, safe_room_key, "failed", now)
        state["failures"] += 1
        try:
            written = self._atomic_write(state)
        except Exception:
            return False
        if written:
            self._state = state
        return written
