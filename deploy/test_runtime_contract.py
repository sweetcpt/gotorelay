"""Static contract checks for the runtime data volume across deployment modes."""
from __future__ import annotations

from pathlib import Path
import unittest

import yaml


ROOT = Path(__file__).resolve().parents[1]


class RuntimeDirectoryContractTests(unittest.TestCase):
    def test_fresh_install_uses_separate_data_root(self):
        install = (ROOT / "deploy" / "install.sh").read_text(encoding="utf-8")
        self.assertIn("data=/var/lib/gotorelay", install)
        self.assertIn("Environment=GOTORELAY_DATA_DIR=$data", install)
        self.assertIn('ExecStart=$root/gotobot -config $data/config/config.yaml', install)
        self.assertNotIn('cat > /etc/systemd/system/gotorelay-monitor.service', install)
        self.assertNotIn('monitor/monitor.py', install)
        self.assertEqual(install.count('ExecStart='), 1)
        self.assertIn('"$data/config" "$data/credentials" "$data/state"', install)
        self.assertIn('"$data/media" "$data/media/downloads" "$data/media/collector"', install)
        self.assertIn('install -o gotobot -g gotobot -m 0600 "$examples/go.yaml" "$data/config/config.yaml"', install)

    def test_systemd_template_aligns_with_unified_data_dir_and_override(self):
        unit = (ROOT / "deploy" / "systemd" / "gotobot.service").read_text(encoding="utf-8")
        self.assertIn("EnvironmentFile=-/etc/default/gotorelay", unit)
        self.assertIn("WorkingDirectory=/opt/gotorelay", unit)
        self.assertIn("Environment=GOTORELAY_DATA_DIR=/var/lib/gotorelay", unit)
        self.assertIn("ExecStart=/opt/gotorelay/gotobot -config /var/lib/gotorelay/config/config.yaml", unit)

    def test_dockerfile_keeps_runtime_data_in_a_volume(self):
        dockerfile = (ROOT / "deploy" / "docker" / "Dockerfile").read_text(encoding="utf-8")
        self.assertIn("GOTORELAY_DATA_DIR=/data", dockerfile)
        self.assertIn('VOLUME ["/data"]', dockerfile)
        self.assertIn("./cmd/gotorelay-data", dockerfile)
        self.assertIn('CMD ["-config", "/data/config/config.yaml"]', dockerfile)
        self.assertIn("USER gotobot:gotobot", dockerfile)
        self.assertIn("HEALTHCHECK", dockerfile)
        self.assertIn("/health", dockerfile)

    def test_docker_context_defaults_to_excluding_local_files(self):
        rules = (ROOT / "deploy/docker/Dockerfile.dockerignore").read_text(encoding="utf-8").splitlines()
        self.assertEqual(rules[0], "**")
        self.assertNotIn("!apps/gotobot/**", rules)
        self.assertIn("!apps/gotobot/internal/**/*.go", rules)
        self.assertIn("!apps/gotobot/internal/server/ops/web/dashboard.js", rules)

    def test_compose_mounts_named_volume_and_loopback_ports(self):
        compose = yaml.safe_load((ROOT / "deploy" / "docker" / "docker-compose.yml").read_text(encoding="utf-8"))
        service = compose["services"]["gotobot"]
        self.assertEqual(service["environment"]["GOTORELAY_DATA_DIR"], "/data")
        self.assertIn("gotorelay-data:/data", service["volumes"])
        self.assertEqual(service["ports"], ["127.0.0.1:8765:8765", "127.0.0.1:8766:8766"])
        self.assertIn("gotorelay-data", compose["volumes"])


if __name__ == "__main__":
    unittest.main()
