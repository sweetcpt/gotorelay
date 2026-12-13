"""Offline compatibility tests for example configs and installer safety."""

from __future__ import annotations

import importlib.util
import json
from pathlib import Path
import sys
import unittest

import yaml


ROOT = Path(__file__).resolve().parents[1]


class ConfigCompatibilityTests(unittest.TestCase):
    def test_go_example_config_is_valid_and_safe_by_default(self) -> None:
        cfg = yaml.safe_load((ROOT / "configs/examples/go.yaml").read_text(encoding="utf-8"))
        self.assertIsInstance(cfg, dict)
        self.assertEqual(cfg.get("api_listen"), "127.0.0.1:8765")
        self.assertEqual(cfg.get("ops_ui_listen"), "127.0.0.1:8766")
        self.assertEqual(cfg.get("queue_backend"), "local")
        self.assertFalse(cfg.get("mcp_enabled"))
        self.assertFalse(cfg.get("mcp_write_enabled"))
        self.assertFalse(cfg.get("python_monitor_control_enabled"))
        for secret_key in ("token", "api_hash", "api_token", "mcp_token", "mcp_read_key", "mcp_write_token", "mcp_approval_token"):
            self.assertEqual(cfg.get(secret_key), "", f"{secret_key} must remain empty in example config")

    def test_monitor_example_config_keeps_legacy_contract_and_disabled_optins(self) -> None:
        cfg = yaml.safe_load((ROOT / "configs/examples/monitor.yaml").read_text(encoding="utf-8"))
        self.assertIsInstance(cfg, dict)
        self.assertEqual(cfg["tgbot"]["url"], "http://127.0.0.1:8765")
        self.assertEqual(cfg["tgbot"]["token"], "")
        self.assertEqual(cfg["tgbot"]["chat_id"], 0)
        self.assertFalse(cfg["instagram"]["enabled"])
        self.assertFalse(cfg["mcp_control"]["enabled"])
        self.assertEqual(cfg["mcp_control"]["hmac_key_env"], "GOTORELAY_PYTHON_MONITOR_KEY")

    def test_showroom_example_config_loads_with_safe_disk_and_upload_defaults(self) -> None:
        raw = json.loads((ROOT / "configs/examples/showroom.json").read_text(encoding="utf-8"))
        loader_path = ROOT / "services/showroom/upstream/showroom_recorder/utils/load_config.py"
        spec = importlib.util.spec_from_file_location("showroom_load_config", loader_path)
        module = importlib.util.module_from_spec(spec)
        sys.modules[spec.name] = module
        try:
            spec.loader.exec_module(module)
        finally:
            sys.modules.pop(spec.name, None)
        cfg = module.Config.from_mapping(raw)
        self.assertEqual(cfg.min_free_bytes, 2 * 1024 * 1024 * 1024)
        self.assertFalse(raw["webdav"]["upload"])
        self.assertFalse(raw["webdav"]["delete_source_file"])
        self.assertEqual(raw["cleanup_uploaded_videos_after_hours"], 0)

    def test_fresh_install_script_verifies_checksums_and_keeps_services_stopped(self) -> None:
        script = (ROOT / "deploy/install.sh").read_text(encoding="utf-8")
        self.assertIn("set -euo pipefail", script)
        self.assertIn("sha256sum -c SHA256SUMS", script)
        self.assertIn("verify_release.py", script)
        self.assertIn("-m 0600", script)
        self.assertNotIn("systemctl start", script)
        self.assertNotIn("systemctl enable --now", script.split("After configuring")[0])


if __name__ == "__main__":
    unittest.main()
