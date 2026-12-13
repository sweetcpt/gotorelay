"""The pool adapter stays usable when Python Monitor scheduling is disabled."""

import json
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path

import legacy_monitor_fixture as monitor
from instagram_pool import InstagramPool


class DisabledMonitorPoolE2ETests(unittest.TestCase):
    def test_disabled_monitor_schedule_does_not_disable_shared_pool_adapter(self):
        with tempfile.TemporaryDirectory(prefix="ig-pool-e2e-") as temporary:
            root = Path(temporary)
            cookie_dir = root / "cookies"
            cookie_dir.mkdir()
            cookie_path = cookie_dir / "synthetic.cookies"
            expiry = int(time.time()) + 3600
            cookie_path.write_text(
                "# Netscape synthetic fixture\n"
                f".instagram.com\tTRUE\t/\tTRUE\t{expiry}\tds_user_id\t123456789\n"
                f".instagram.com\tTRUE\t/\tTRUE\t{expiry}\tsessionid\tsynthetic-session-value\n",
                encoding="utf-8",
            )
            state_path = root / "state" / "pool-state.json"
            manifest_path = root / "pool-manifest.json"
            manifest_path.write_text(json.dumps({
                "cookie_dir": str(cookie_dir),
                "state_file": str(state_path),
                "resume_generation": 0,
                "accounts": [{"id": "login-a", "cookie": "synthetic.cookies", "resume_generation": 0}],
                "bindings": {"creator-source": "login-a"},
            }), encoding="utf-8")

            self.assertEqual(monitor.build_schedule({"instagram": {"enabled": False}, "people": []}), [])

            pool = InstagramPool(manifest_path, spacing=(0, 0), lock_wait=2)
            def invoke(cookie):
                self.assertEqual(Path(cookie), cookie_path)
                completed = subprocess.run(
                    [sys.executable, "-c", "import json; print(json.dumps([{'id': 'fixture-story'}]))"],
                    capture_output=True,
                    text=True,
                    timeout=10,
                    check=False,
                )
                return (completed.returncode, completed.stdout), "ok" if completed.returncode == 0 else "failed"

            result = pool.run(
                "creator-source",
                "discover:123456789:stories",
                invoke,
                discovery_interval=60,
            )
            self.assertEqual(result, (0, '[{"id": "fixture-story"}]\n'))
            state = json.loads(state_path.read_text(encoding="utf-8"))
            self.assertIsNone(state["in_flight"])
            self.assertEqual(len(state["discoveries"]), 1)
            self.assertNotIn("synthetic-session-value", state_path.read_text(encoding="utf-8"))


if __name__ == "__main__":
    unittest.main()
