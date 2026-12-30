#!/usr/bin/env python3
"""Offline tests for release export, staging, checksums and rollback rehearsal."""

from __future__ import annotations

import os
import json
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))

import export_public
import preflight_public
import rehearse_deploy
import stage_release
import verify_release
from release_common import ReleaseError, sha256_file


RUNTIME_FILES = {
    "services/showroom/upstream/LICENSE": "Synthetic upstream license\n",
    "services/showroom/upstream/NOTICE.md": "Synthetic upstream notice\n",
    "deploy/upgrade_maintenance.py": "# synthetic maintenance helper\n",
    "deploy/release_idle.py": "# synthetic idle checker\n",
    "deploy/verify_release.py": "# synthetic verifier\n",
    "deploy/release_common.py": "# synthetic release support\n",
    "deploy/reviewed_production_baseline.json": "{}\n",
    "services/monitor/monitor.py": "print('monitor')\n",
    "services/monitor/instagram_pool.py": "POOL = True\n",
    "services/monitor/control.py": "CONTROL = True\n",
    "services/monitor/requirements.txt": "PyYAML==6.0.4\n",
    "services/monitor/requirements-scoped-media.txt": "gallery-dl==1.30.10\nyt-dlp==2026.11.18\n",
    "services/monitor/scoped_media.py": "SCOPED = True\n",
    "services/monitor/scoped_media_guest.py": "GUEST = True\n",
    "services/showroom/dashboard_state.py": "STATE = True\n",
    "services/showroom/upload_and_clean.py": "UPLOAD = True\n",
    "services/showroom/requirements.txt": "PyYAML==6.0.4\n",
    "services/showroom/upstream/runner.py": "RUNNER = True\n",
    "services/showroom/upstream/showroom_recorder/__init__.py": "RECORDER = True\n",
    "services/streamlink/recorder.py": "STREAMLINK = True\n",
    "docs/deployment.md": "# Deployment\n",
    "docs/data-directory.md": "# Data directory\n",
    "docs/data-migration.md": "# Data migration\n",
    "docs/release-security.md": "# Release security\n",
}


def run(args: list[str], cwd: Path, env: dict[str, str] | None = None) -> None:
    subprocess.run(args, cwd=cwd, env=env, check=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)


def write(path: Path, data: str) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(data, encoding="utf-8", newline="\n")


def init_source(root: Path) -> str:
    write(root / ".gitignore", "*.tmp\n")
    write(root / ".gitattributes", "integrations/chatgpt/tests/schemas/*.schema.json -text\n")
    write(root / ".gitleaks.toml", "[extend]\nuseDefault = true\n")
    for rel in ("AGENTS.md", "CHANGELOG.md", "CONTRIBUTING.md", "README.md", "README.zh-CN.md", "SECURITY.md"):
        write(root / rel, f"# {rel}\n")
    write(root / "LICENSE", "Synthetic test license\n")
    write(root / ".github/workflows/ci.yml", "name: synthetic\n")
    write(root / "deploy/README.md", "synthetic deploy tooling\n")
    write(root / "deploy/docker/smoke.sh", "#!/bin/bash\nset -euo pipefail\n")
    write(root / "configs/examples/go.yaml", "api_listen: 127.0.0.1:8765\n")
    write(root / "configs/examples/monitor.yaml", "sources: []\n")
    for rel in ("architecture.md", "configuration.md", "development.md", "instagram-safe-collection.md", "transfer-priority.md", "troubleshooting.md"):
        write(root / "docs" / rel, f"# {rel}\n")
    write(root / "integrations/chatgpt/plugin.json", "{}\n")
    write(root / "tools/run_python_tests.py", "# synthetic runner\n")
    for rel, text in RUNTIME_FILES.items():
        write(root / rel, text)

    write(root / "apps/gotobot/go.mod", "module gotobot\n\ngo 1.25\n")
    write(root / "apps/gotobot/cmd/gotobot/main.go", 'package main\nfunc main() {}\n')
    write(root / "apps/mcp/go.mod", "module gotorelay/mcp\n\ngo 1.25\n")
    write(root / "apps/mcp/cmd/gotorelay-mcp/main.go", 'package main\nfunc main() {}\n')

    run(["git", "init", "-q", "-b", "master"], root)
    run(["git", "config", "core.autocrlf", "false"], root)
    run(["git", "config", "user.name", "Synthetic Release Test"], root)
    run(["git", "config", "user.email", "synthetic@invalid.local"], root)
    run(["git", "add", "."], root)
    run(["git", "commit", "-q", "-m", "synthetic source"], root)
    return subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=root, text=True).strip()


def build_binaries(repo: Path, out: Path) -> tuple[Path, Path]:
    env = os.environ.copy()
    env.update({"GOOS": "linux", "GOARCH": "amd64", "CGO_ENABLED": "0"})
    bot = out / "gotobot"
    mcp = out / "gotorelay-mcp"
    run(["go", "build", "-mod=readonly", "-trimpath", "-o", str(bot), "./cmd/gotobot"], repo / "apps/gotobot", env)
    run(["go", "build", "-mod=readonly", "-trimpath", "-o", str(mcp), "./cmd/gotorelay-mcp"], repo / "apps/mcp", env)
    return bot, mcp


class ReleaseOfflineTest(unittest.TestCase):
    def test_reject_retired_daemon_even_with_valid_checksum(self):
        for old in ("monitor/monitor.py", "showroom/runner.py", "showroom/upload_and_clean.py",
                    "streamlink/recorder.py", "showroom/showroom_recorder/processor/video.py"):
            with self.subTest(old=old), patch.object(verify_release, "verify_checksums", return_value={old: "0"*64}):
                with self.assertRaisesRegex(ReleaseError, "retired Python service"):
                    verify_release.verify(Path(__file__).parent)


    def test_export_stage_verify_tamper_and_rollback(self) -> None:
        with tempfile.TemporaryDirectory(prefix="gotorelay-release-test-") as name:
            tmp = Path(name)
            internal = tmp / "internal"
            internal.mkdir()
            internal_commit = init_source(internal)
            run(["git", "config", "core.autocrlf", "true"], internal)

            public = tmp / "public"
            mapping = export_public.export(internal, public)
            self.assertFalse((public / "AGENTS.md").exists())
            self.assertEqual((public / "deploy/docker/smoke.sh").read_bytes(), b"#!/bin/bash\nset -euo pipefail\n")
            self.assertEqual(mapping["internal_source_commit"], internal_commit)
            self.assertNotEqual(mapping["public_export_commit"], internal_commit)
            result = preflight_public.preflight(public)
            self.assertEqual(result["commit"], mapping["public_export_commit"])
            self.assertEqual(len(subprocess.check_output(["git", "rev-list", "--all"], cwd=public, text=True).splitlines()), 1)

            bot, mcp = build_binaries(public, tmp)
            release = tmp / "release"
            stage_release.stage(bot, mcp, release, public, release_version="v0.0.0")
            for old in ("monitor/monitor.py", "showroom/runner.py", "showroom/upload_and_clean.py", "streamlink/recorder.py", "showroom/showroom_recorder"):
                self.assertFalse((release / old).exists(), old)
            provenance = json.loads((release / "PROVENANCE.json").read_text(encoding="utf-8"))
            self.assertEqual(provenance["release_version"], "v0.0.0")
            self.assertFalse(provenance["publishable"], "local build must not self-authorize publication")
            self.assertTrue(provenance["independent_source"])
            for name in ("upgrade_maintenance.py", "release_idle.py", "verify_release.py", "release_common.py", "reviewed_production_baseline.json"):
                self.assertTrue((release / "deploy" / name).is_file(), name)
            verified = verify_release.verify(release, mapping["public_export_commit"])
            self.assertEqual(verified["commit"], mapping["public_export_commit"])
            self.assertEqual(verified["release_version"], "v0.0.0")
            with self.assertRaisesRegex(ReleaseError, "required release binary is missing: go/gotorelay-data"):
                verify_release.verify(release, require_data=True)

            tampered = tmp / "tampered"
            shutil.copytree(release, tampered)
            with (tampered / "monitor/instagram_pool.py").open("a", encoding="utf-8") as handle:
                handle.write("# tampered\n")
            with self.assertRaisesRegex(ReleaseError, "checksum mismatch"):
                verify_release.verify(tampered)

            missing = tmp / "missing"
            shutil.copytree(release, missing)
            (missing / "monitor/control.py").unlink()
            with self.assertRaisesRegex(ReleaseError, "file set differs"):
                verify_release.verify(missing)

            extra = tmp / "extra"
            shutil.copytree(release, extra)
            write(extra / "nested/SHA256SUMS", "must be detected as an extra file\n")
            with self.assertRaisesRegex(ReleaseError, "file set differs"):
                verify_release.verify(extra)

            disposable = tmp / "disposable"
            disposable.mkdir()
            write(disposable / rehearse_deploy.MARKER, "test only\n")
            existing = disposable / "opt/gotorelay/gotobot"
            write(existing, "old-binary\n")
            old_sha = sha256_file(existing)

            rehearse_deploy.plan(release, disposable)
            with self.assertRaisesRegex(ReleaseError, "injected post-install failure"):
                rehearse_deploy.rehearse(release, disposable, fail_after_install=True)
            self.assertEqual(sha256_file(existing), old_sha)
            self.assertFalse((disposable / "opt/gotorelay/gotorelay-mcp").exists())

            # Failure before later files are touched must preserve those files.
            later = disposable / "opt/gotorelay/monitor/instagram_pool.py"
            write(later, "old monitor\n")
            write(disposable / "opt/gotorelay/MANIFEST.json.candidate", "preexisting\n")
            with self.assertRaisesRegex(ReleaseError, "unexpected pre-existing candidate"):
                rehearse_deploy.rehearse(release, disposable)
            self.assertEqual(later.read_text(encoding="utf-8"), "old monitor\n")
            (disposable / "opt/gotorelay/MANIFEST.json.candidate").unlink()
            rehearse_deploy.rehearse(release, disposable)
            self.assertEqual(sha256_file(existing), sha256_file(release / "go/gotobot"))
            self.assertEqual(
                sha256_file(disposable / "opt/gotorelay/gotorelay-mcp"),
                sha256_file(release / "go/gotorelay-mcp"),
            )

            run(["git", "tag", "unexpected-ref"], public)
            with self.assertRaisesRegex(ReleaseError, "only refs/heads/master"):
                preflight_public.preflight(public)

    def test_public_preflight_rejects_private_runtime_path(self) -> None:
        with tempfile.TemporaryDirectory(prefix="gotorelay-export-secret-") as name:
            source = Path(name) / "source"
            source.mkdir()
            init_source(source)
            repo = Path(name) / "public"
            export_public.export(source, repo)
            write(repo / "artifacts/private.txt", "must not publish\n")
            run(["git", "add", "artifacts/private.txt"], repo)
            run(["git", "commit", "-q", "--amend", "--no-edit"], repo)
            with self.assertRaisesRegex(ReleaseError, "private/runtime path"):
                preflight_public.preflight(repo)


if __name__ == "__main__":
    unittest.main()
