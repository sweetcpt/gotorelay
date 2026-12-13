"""Offline tests for tools/security_scan.py using synthetic Git repos."""

from __future__ import annotations

from pathlib import Path
import subprocess
import tempfile
import unittest

import security_scan


def _git(repo: Path, *args: str) -> None:
    subprocess.run(
        ["git", *args],
        cwd=repo,
        check=True,
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
        text=True,
    )


def _init_clean_repo(repo: Path) -> None:
    (repo / ".gitleaks.toml").write_text(
        'title = "t"\n[[rules]]\nid = "telegram-bot-token-value"\nregex = "x"\n',
        encoding="utf-8",
    )
    wf = repo / ".github/workflows"
    wf.mkdir(parents=True)
    (wf / "ci.yml").write_text(
        "name: CI\non: [pull_request]\npermissions:\n  contents: read\njobs:\n  test:\n    runs-on: ubuntu-24.04\n    steps:\n"
        "      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1\n"
        "      - run: python -B tools/run_python_tests.py tools\n",
        encoding="utf-8",
    )
    (repo / "README.md").write_text("# Clean\n", encoding="utf-8")
    _git(repo, "init", "-q", "-b", "master")
    _git(repo, "config", "user.name", "Test")
    _git(repo, "config", "user.email", "test@invalid.local")
    _git(repo, "add", ".")
    _git(repo, "commit", "-q", "-m", "clean init")


class SecurityScanTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory(prefix="gotorelay-sec-test-")
        self.addCleanup(self.tmp.cleanup)
        self.repo = Path(self.tmp.name) / "repo"
        self.repo.mkdir()
        _init_clean_repo(self.repo)

    def test_clean_single_commit_repo_passes(self) -> None:
        code, results = security_scan.run_all(
            self.repo,
            require_public_export=False,
            run_gitleaks_check=False,
        )
        self.assertEqual(code, 0, results)

    def test_rejects_sensitive_tracked_file_and_redacts_token(self) -> None:
        token = "123456789:" + "A" * 26 + "abcdef1234"
        (self.repo / "cookies.json").write_text('{"sid":"x"}\n', encoding="utf-8")
        (self.repo / "leak.txt").write_text(f"token={token}\n", encoding="utf-8")
        _git(self.repo, "add", "cookies.json", "leak.txt")
        _git(self.repo, "commit", "-q", "-m", "add secret")

        issues = security_scan.scan_tracked_files(self.repo)
        self.assertTrue(any("cookies.json" in item for item in issues), issues)
        self.assertTrue(any("leak.txt" in item for item in issues), issues)
        redacted = security_scan.redact_text(f"Authorization: Bearer abc token={token}")
        self.assertNotIn(token, redacted)
        self.assertIn("[REDACTED_TG_TOKEN]", redacted)

    def test_rejects_pr_matrix_with_local_runner(self) -> None:
        wf = self.repo / ".github/workflows/ci.yml"
        wf.write_text(wf.read_text(encoding="utf-8").replace(
            "runs-on: ubuntu-24.04",
            "runs-on: ${{ matrix.os }}\n    strategy:\n      matrix:\n        os: [[self-hosted, linux]]",
        ), encoding="utf-8")
        self.assertIn("self-hosted", security_scan.check_workflows_hygiene(self.repo).detail)

    def test_rejects_workflow_swallowing_exit_or_unpinned_action(self) -> None:
        bad = self.repo / ".github/workflows/ci.yml"
        bad.write_text(
            "name: CI\non: [pull_request]\npermissions:\n  contents: read\njobs:\n  test:\n    runs-on: ubuntu-24.04\n    steps:\n"
            "      - uses: actions/checkout@v4\n"
            "      - run: go test ./... || true\n",
            encoding="utf-8",
        )
        res = security_scan.check_workflows_hygiene(self.repo)
        self.assertEqual(res.status, "FAIL")
        self.assertIn("40-char commit SHA", res.detail)
        self.assertIn("swallows test exit code", res.detail)

    def test_multi_commit_internal_history_fails_public_export_gate(self) -> None:
        (self.repo / "next.txt").write_text("second commit\n", encoding="utf-8")
        _git(self.repo, "add", "next.txt")
        _git(self.repo, "commit", "-q", "-m", "second")
        res = security_scan.check_internal_history_boundary(self.repo, require_public_export=True)
        self.assertEqual(res.status, "FAIL")
        self.assertIn("must not be pushed directly", res.detail)


if __name__ == "__main__":
    unittest.main()
