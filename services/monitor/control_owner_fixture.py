"""Offline owner fixture for Go/Python control protocol integration tests."""

import json
import os
import sys
import time
from pathlib import Path

from control import MonitorControl


def main():
    if len(sys.argv) != 2:
        return 2
    root = Path(sys.argv[1]).resolve()
    key = os.environ.get("GOTORELAY_TEST_CONTROL_KEY", "")
    cfg = {
        "mcp_control": {
            "enabled": True,
            "directory": str(root),
            "owner": "idol-monitor",
            "hmac_key": key,
            "request_ttl_seconds": 120,
            "heartbeat_ttl_seconds": 90,
        },
        "people": [],
    }
    control = MonitorControl(cfg)
    task = {
        "key": "x_fixture",
        "platform": "x",
        "stream": "timeline",
        "account_id": "acct",
        "source_id": "source-1",
        "next": time.time() + 3600,
    }
    control.heartbeat([task], cfg)
    deadline = time.monotonic() + 60

    def execute(selected, loaded, manual=False):
        if selected is not task or loaded is not cfg or not manual:
            raise RuntimeError("fixture_execution_mismatch")
        return {"state": "succeeded", "finished_at": time.time(), "next_allowed_at": 0}

    while time.monotonic() < deadline:
        if control.process_one([task], cfg, execute):
            return 0
        time.sleep(0.02)
    return 3


if __name__ == "__main__":
    raise SystemExit(main())
