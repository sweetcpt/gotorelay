"""Policy tests: no unknown diff or CI change may accidentally run less."""
from __future__ import annotations

import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

from ci_scope import (
    ALL_SUITES,
    HEAVY,
    classify,
    format_output,
    git_paths,
    main,
    plan,
    plan_result,
    select,
)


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
        # OAuth Gateway JavaScript has no Go code; it must not force Go race.
        self.assertEqual(classify(["integrations/chatgpt/oauth-gateway/worker.js"]),
                         {"mcp", "release"})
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
        with patch("ci_scope.git_paths", return_value=None):
            selection = plan_result("2" * 40, "1" * 40, False)
        self.assertEqual(selection.profile, "Full")
        self.assertEqual(selection.selected, ALL_SUITES)
        self.assertIn("history", selection.full_reason or "")

    def test_explicit_full_never_consults_diff(self):
        with patch("ci_scope.git_paths", side_effect=AssertionError("unexpected git call")):
            self.assertEqual(plan("", "", True), ("Full", HEAVY))
            selection = plan_result("", "", True)
        self.assertEqual(selection.selected, ALL_SUITES)
        self.assertIn("forced", selection.full_reason or "")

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

    def test_ordinary_docs_and_openspec_select_only_mandatory_security(self):
        for path in ("README.md", "AGENTS.md", "CHANGELOG.md", "LICENSE",
                     "docs/development.md", "integrations/chatgpt/README.md"):
            with self.subTest(path=path):
                selection = select([path])
                self.assertEqual(selection.profile, "Routine")
                self.assertEqual(selection.categories, {"docs"})
                self.assertEqual(selection.selected, {"security"})
                self.assertTrue(selection.reasons["security"].startswith("selected:"))
                for suite in ALL_SUITES - {"security"}:
                    self.assertTrue(selection.reasons[suite].startswith("not selected:"))
        selection = select(["openspec/specs/unified-go-collectors-and-delivery/spec.md"])
        self.assertEqual(selection.categories, {"openspec"})
        self.assertEqual(selection.selected, {"security"})

    def test_webui_css_and_js_select_embedded_build_and_ui_only(self):
        for path in ("apps/gotobot/internal/server/ops/web/dashboard.css",
                     "apps/gotobot/internal/server/ops/web/dashboard.js",
                     "apps/gotobot/internal/server/ops/render_x_source.js"):
            with self.subTest(path=path):
                selection = select([path])
                self.assertEqual(selection.categories, {"webui"})
                self.assertEqual(selection.selected, {"go", "webui", "security"})
                self.assertFalse(selection.selected & HEAVY)
                self.assertEqual(selection.profile, "Routine")
                for suite in ("python", "race", "docker", "mcp", "release"):
                    self.assertTrue(selection.reasons[suite].startswith("not selected:"))
                self.assertIn("webui", selection.reasons["go"])
                self.assertIn("webui", selection.reasons["webui"])

    def test_oauth_gateway_js_skips_go_race(self):
        selection = select(["integrations/chatgpt/oauth-gateway/worker.js"])
        self.assertEqual(selection.selected, {"mcp", "release", "security"})
        self.assertNotIn("race", selection.selected)
        self.assertEqual(selection.profile, "Targeted")
        self.assertTrue(selection.reasons["race"].startswith("not selected:"))
        self.assertTrue(selection.reasons["mcp"].startswith("selected:"))

    def test_categories_are_distinct_and_concurrency_keeps_race(self):
        cases = {
            "apps/gotobot/internal/scheduler/worker/worker.go": "worker",
            "apps/gotobot/internal/scheduler/tasks/ledger.go": "ledger",
            "apps/gotobot/internal/scheduler/taskqueue/queue.go": "ledger",
            "apps/gotobot/internal/store/runtime_ledger.go": "ledger",
            "apps/gotobot/internal/delivery/telegram/handler.go": "delivery",
            "apps/gotobot/cmd/link-audit/main.go": "go",
            "services/showroom/test_api.py": "python",
            "apps/gotobot/tools/smoke_ui_skins.py": "python",
            "apps/mcp/internal/tools/server.go": "mcp",
            "integrations/chatgpt/oauth-gateway/worker.js": "mcp",
            "deploy/upgrade_maintenance.py": "deployment",
            "configs/runtime.yaml": "shared",
        }
        for path, category in cases.items():
            with self.subTest(path=path):
                self.assertEqual(select([path]).categories, {category})
        for path in ("apps/gotobot/internal/scheduler/worker/worker.go",
                     "apps/gotobot/internal/scheduler/tasks/ledger.go",
                     "apps/gotobot/internal/scheduler/taskqueue/queue.go",
                     "apps/gotobot/internal/store/runtime_ledger.go",
                     "apps/gotobot/internal/delivery/telegram/handler.go"):
            with self.subTest(race_path=path):
                selection = select([path])
                self.assertIn("race", selection.selected)
                self.assertIn("go", selection.selected)
                self.assertTrue(selection.reasons["race"].startswith("selected:"))

    def test_python_monitor_and_requirements_keep_declared_dependencies(self):
        self.assertEqual(select(["services/showroom/test_api.py"]).selected,
                         {"python", "security"})
        self.assertEqual(select(["services/monitor/monitor.py"]).selected,
                         {"python", "mcp", "release", "security"})
        self.assertEqual(select(["services/showroom/requirements.txt"]).selected,
                         {"python", "docker", "mcp", "release", "security"})

    def test_deployment_selects_build_python_docker_and_release(self):
        selection = select(["deploy/upgrade_maintenance.py"])
        self.assertEqual(selection.categories, {"deployment"})
        self.assertEqual(selection.selected,
                         {"go", "python", "docker", "release", "security"})
        self.assertEqual(selection.profile, "Targeted")

    def test_mixed_changes_union_risks(self):
        selection = select(["docs/development.md",
                            "apps/gotobot/internal/scheduler/worker/worker.go"])
        self.assertEqual(selection.categories, {"docs", "worker"})
        self.assertEqual(selection.selected,
                         {"go", "race", "mcp", "security"})
        self.assertIn("worker", selection.reasons["race"])
        self.assertTrue(selection.reasons["webui"].startswith("not selected:"))
        selection = select(["apps/gotobot/internal/server/ops/web/dashboard.css",
                            "services/showroom/test_api.py"])
        self.assertEqual(selection.categories, {"webui", "python"})
        self.assertEqual(selection.selected,
                         {"go", "webui", "python", "security"})
        self.assertNotIn("race", selection.selected)

    def test_shared_and_unknown_selection_is_full_with_reason(self):
        for path, categories in (
            ("configs/runtime.yaml", {"shared"}),
            ("tools/ci_scope.py", {"shared"}),
            (".github/workflows/ci.yml", {"shared"}),
            ("apps/gotobot/internal/config/config.go", {"shared"}),
            ("new-root-file", frozenset()),
            ("docs/../oops.md", frozenset()),
        ):
            with self.subTest(path=path):
                selection = select([path])
                self.assertEqual(selection.profile, "Full")
                self.assertEqual(selection.selected, ALL_SUITES)
                self.assertEqual(selection.categories, categories)
                self.assertTrue(selection.full_reason)
                for suite in ALL_SUITES:
                    self.assertTrue(selection.reasons[suite].startswith("full:"))

    def test_real_git_delete_keeps_deleted_path_risk(self):
        cwd = Path.cwd()
        with tempfile.TemporaryDirectory(prefix="ci-scope-delete-") as temp:
            try:
                os.chdir(temp)
                def git(*args):
                    return subprocess.check_output(["git", *args], text=True).strip()
                git("init", "-q")
                git("config", "user.name", "CI fixture")
                git("config", "user.email", "ci@example.invalid")
                Path("apps/gotobot/internal/delivery").mkdir(parents=True)
                Path("apps/gotobot/internal/delivery/old.go").write_text(
                    "package delivery\n", encoding="utf-8")
                git("add", ".")
                git("commit", "-qm", "before")
                base = git("rev-parse", "HEAD")
                Path("apps/gotobot/internal/delivery/old.go").unlink()
                git("add", "-A")
                git("commit", "-qm", "delete")
                paths = git_paths(base, git("rev-parse", "HEAD"))
                self.assertEqual(paths, ["apps/gotobot/internal/delivery/old.go"])
                heavy = classify(paths or [])
                self.assertEqual(heavy, {"race", "mcp"})
                self.assertEqual(select(paths or []).categories, {"delivery"})
            finally:
                os.chdir(cwd)

    def test_output_lists_selected_and_skipped_reasons(self):
        selection = select(["docs/development.md"])
        lines = format_output(selection)
        mapping = dict(line.split("=", 1) for line in lines)
        self.assertEqual(mapping["profile"], "Routine")
        self.assertEqual(mapping["categories"], "docs")
        self.assertEqual(mapping["selected"], "security")
        self.assertIn("race", mapping["skipped"].split(","))
        for suite in ALL_SUITES:
            self.assertIn(mapping[suite], {"true", "false"})
            self.assertTrue(mapping[f"{suite}_reason"])
        self.assertTrue(all("\n" not in line for line in lines))

    def test_main_writes_github_output_and_reason_fields(self):
        with tempfile.TemporaryDirectory(prefix="ci-scope-output-") as temp:
            output = Path(temp) / "github-output"
            env = {"GITHUB_OUTPUT": str(output)}
            with patch.object(sys, "argv", ["ci_scope.py", "--full"]), \
                    patch.dict(os.environ, env, clear=False):
                main()
            text = output.read_text(encoding="utf-8")
        mapping = dict(line.split("=", 1) for line in text.splitlines())
        self.assertEqual(mapping["profile"], "Full")
        self.assertEqual(mapping["selected"], ",".join(sorted(ALL_SUITES)))
        self.assertEqual(mapping["skipped"], "")
        for suite in ALL_SUITES:
            self.assertEqual(mapping[suite], "true")
            self.assertIn("forced full run", mapping[f"{suite}_reason"])


if __name__ == "__main__":
    unittest.main()
