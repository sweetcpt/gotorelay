"""Verify cross-component GOTORELAY_DATA_DIR resolution without starting services."""
from __future__ import annotations

import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


ROOT = Path(__file__).resolve().parents[1]


def run_python(code: str, cwd: Path, data_root: Path | None) -> str:
    env = os.environ.copy()
    env.pop("GOTORELAY_GOTOBOT_CONFIG", None)
    env.pop("GOTORELAY_SHOWROOM_DIR", None)
    env.pop("GOTORELAY_STREAMLINK_CONFIG", None)
    if data_root is None:
        env.pop("GOTORELAY_DATA_DIR", None)
    else:
        env["GOTORELAY_DATA_DIR"] = str(data_root)
    result = subprocess.run(
        [sys.executable, "-B", "-c", code],
        cwd=cwd,
        env=env,
        text=True,
        capture_output=True,
        timeout=60,
    )
    if result.returncode != 0:
        raise AssertionError(f"python probe failed: {result.stderr[-1500:]}")
    return result.stdout.strip()


class DataDirectoryEnvironmentTests(unittest.TestCase):
    def test_monitor_uses_unified_data_paths(self):
        with tempfile.TemporaryDirectory(prefix="gr-data-env-") as scratch:
            root = Path(scratch)
            output = run_python(
                "import json, legacy_monitor_fixture as monitor\n"
                "print(json.dumps({\n"
                "  'dir': str(monitor.DIR),\n"
                "  'config': str(monitor.monitor_config_path()),\n"
                "  'paths': monitor._rebase_config_paths({'seen_urls_file': 'seen.json',"
                "'instagram': {'baseline_file': 'baseline.json'}}),\n"
                "}))\n",
                ROOT / "services" / "monitor",
                root,
            )
            payload = json.loads(output)
            self.assertEqual(Path(payload["dir"]), root / "monitor")
            self.assertEqual(Path(payload["config"]), root / "monitor" / "config.yaml")
            self.assertEqual(Path(payload["paths"]["seen_urls_file"]), root / "monitor" / "seen.json")
            self.assertEqual(
                Path(payload["paths"]["instagram"]["baseline_file"]),
                root / "monitor" / "baseline.json",
            )

    def test_streamlink_uses_unified_paths(self):
        with tempfile.TemporaryDirectory(prefix="gr-data-env-") as scratch:
            root = Path(scratch)
            output = run_python(
                "import legacy_recording_fixture as recorder\n"
                "print(recorder.default_config_path())\n"
                "print(recorder.default_tgbot_config_path())\n",
                ROOT / "services" / "streamlink",
                root,
            )
            config, tgbot = output.splitlines()
            self.assertEqual(Path(config), root / "streamlink" / "config.json")
            self.assertEqual(Path(tgbot), root / "config" / "config.yaml")

    def test_showroom_tgbot_config_helper_uses_unified_paths(self):
        with tempfile.TemporaryDirectory(prefix="gr-data-env-") as scratch:
            root = Path(scratch)
            output = run_python(
                "import importlib.util, pathlib\n"
                "path = pathlib.Path('upstream/showroom_recorder/services/tgbot_config.py')\n"
                "spec = importlib.util.spec_from_file_location('tgbot_config_probe', path)\n"
                "module = importlib.util.module_from_spec(spec)\n"
                "spec.loader.exec_module(module)\n"
                "print(module.tgbot_config_path())\n",
                ROOT / "services" / "showroom",
                root,
            )
            self.assertEqual(Path(output), root / "config" / "config.yaml")

    def test_legacy_paths_remain_without_environment(self):
        monitor = run_python("import legacy_monitor_fixture as monitor; print(monitor.DIR)", ROOT / "services" / "monitor", None)
        self.assertEqual(Path(monitor), ROOT / "services" / "monitor")
        streamlink = run_python(
            "import legacy_recording_fixture as recorder; print(recorder.default_config_path())",
            ROOT / "services" / "streamlink",
            None,
        )
        self.assertEqual(Path(streamlink), Path("/opt/streamlink-recorder/config.json"))


if __name__ == "__main__":
    unittest.main()