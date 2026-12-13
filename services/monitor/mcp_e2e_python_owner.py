"""Isolated Python-owner process. Uses real scheduler/forward with synthetic source data."""
import hashlib
import json
import os
import sys
import time
from pathlib import Path
import legacy_monitor_fixture as monitor
from control import MonitorControl, scan_discovered, scan_item

root, api, raw_sources = sys.argv[1:]
cfg = {
    "mcp_control": {"enabled": True, "directory": root, "owner": "idol-monitor",
                    "hmac_key": os.environ["GOTORELAY_TEST_CONTROL_KEY"], "request_ttl_seconds": 120},
    "people": [], "instagram": {}, "x": {}, "youtube": {},
}
tasks = []
for s in json.loads(raw_sources):
    platform, account, source_id = s["platform"], s["account_id"], s["source_id"]
    for stream, prefix, content, url in {
        "x": [("timeline", "x_", "123456789012", f"https://x.com/{account}/status/123456789012")],
        "instagram": [("stories", "ins_stories_", "123456789123", f"https://www.instagram.com/stories/{account}/123456789123/"),
                      ("feed_reels", "ins_feed_", "AbCdEf", "https://www.instagram.com/p/AbCdEf/")],
        "youtube": [("live", "youtube_", "abcdefghijk", "")],
    }[platform]:
        identity = {"site": platform, "account": account, "content_id": content}
        def deliver(identity=identity, url=url):
            scan_discovered(1)
            if url:
                accepted = monitor.tgbot_send_url(api, 99999, url, "fixture-legacy-token", identity)
            else:
                accepted = monitor.tgbot_send_text(api, 99999, "Synthetic live alert", "fixture-legacy-token", identity)
            scan_item("accepted" if accepted else "failed")
            return accepted
        tasks.append({"platform": platform, "stream": stream, "account_id": account,
                      "source_id": source_id, "key": prefix+account, "next": time.time()+3600,
                      "fn": deliver})
control = MonitorControl(cfg)
control.restore(tasks, cfg)
control.heartbeat(tasks, cfg)
deadline = time.monotonic()+100
while time.monotonic()<deadline:
    control.process_one(tasks,cfg,monitor.execute_schedule_task)
    time.sleep(0.025)
