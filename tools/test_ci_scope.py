"""Policy tests: no unknown diff or CI change may accidentally run less."""
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

from ci_scope import HEAVY, classify, git_paths, plan


class CIScopeTests(unittest.TestCase):
    def test_docs_and_known_python_changes_keep_routine_checks(self):
        self.assertEqual(classify(["README.md", "docs/development.md",
                                   "services/showroom/test_api.py"]), set())

    def test_go_worker_runs_race_and_mcp(self):
        self.assertEqual(classify(["apps/gotobot/internal/scheduler/worker/worker.go"]),
                         {"race", "mcp"})

    def test_media_only_change_runs_mcp_fixture(self):
        self.assertEqual(classify(["apps/gotobot/internal/media/inspect.go"]), {"race", "mcp"})

    def test_cookie_pool_only_change_runs_mcp_fixture(self):
        self.assertEqual(classify(["apps/gotobot/internal/security/cookiepool/pool.go"]),
                         {"race", "mcp"})

    def test_unrelated_cli_keeps_race_only(self):
        self.assertEqual(classify(["apps/gotobot/cmd/link-audit/main.go"]), {"race"})

    def test_mcp_and_deploy_changes_select_their_gates(self):
        self.assertEqual(classify(["integrations/chatgpt/oauth-gateway/worker.js"]),
                         {"race", "mcp", "release"})
        self.assertEqual(classify(["deploy/upgrade_maintenance.py"]), {"docker", "release"})
        self.assertEqual(classify(["deploy/docker/Dockerfile", "apps/mcp/go.mod"]), HEAVY)

    def test_shared_or_unknown_inputs_run_everything(self):
        for path in (".github/workflows/ci.yml", "tools/ci_scope.py", "tools/run_acceptance.py",
                     "new-root-file", "apps/gotobot/go.sum", "configs/runtime.yaml",
                     "docs/../oops.md", "docs/a\nrelease.md"):
            with self.subTest(path=path):
                self.assertEqual(classify([path]), HEAVY)

    def test_missing_base_or_history_fails_closed(self):
        self.assertEqual(plan("0" * 40, "1" * 40, False), ("Full", HEAVY))
        with patch("ci_scope.subprocess.run", side_effect=subprocess.CalledProcessError(1, "git")):
            self.assertEqual(plan("2" * 40, "1" * 40, False), ("Full", HEAVY))

    def test_explicit_full_never_consults_diff(self):
        with patch("ci_scope.git_paths", side_effect=AssertionError("unexpected git call")):
            self.assertEqual(plan("", "", True), ("Full", HEAVY))

    def test_real_git_rename_includes_removed_and_added_paths(self):
        cwd = Path.cwd()
        with tempfile.TemporaryDirectory(prefix="ci-scope-") as temp:
            try:
                os.chdir(temp)
                def git(*args):
                    return subprocess.check_output(["git", *args], text=True).strip()
                git("init", "-q")
                git("config", "user.name", "CI fixture")
                git("config", "user.email", "ci@example.invalid")
                Path("apps/mcp").mkdir(parents=True)
                Path("apps/mcp/old.go").write_text("package mcp\n", encoding="utf-8")
                git("add", ".")
                git("commit", "-qm", "before")
                base = git("rev-parse", "HEAD")
                Path("docs").mkdir()
                git("mv", "apps/mcp/old.go", "docs/new file.md")
                git("commit", "-qm", "rename")
                paths = git_paths(base, git("rev-parse", "HEAD"))
                self.assertCountEqual(paths or [], ["apps/mcp/old.go", "docs/new file.md"])
                self.assertEqual(classify(paths or []), {"race", "mcp", "release"})
            finally:
                os.chdir(cwd)
