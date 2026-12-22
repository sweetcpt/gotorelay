"""Regression tests for tools/run_acceptance.py using synthetic repos."""

from __future__ import annotations

import json
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

import run_acceptance


def _write(path: Path, text: str) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text, encoding="utf-8", newline="\n")


def _make_synthetic_repo(root: Path, *, go_fail: bool = False, go_empty: bool = False, py_fail: bool = False) -> Path:
    _write(root / "apps/gotobot/go.mod", "module gotobot\n\ngo 1.25\n")
    _write(root / "apps/gotobot/go.sum", "")
    _write(root / "apps/mcp/go.mod", "module gotorelay/mcp\n\ngo 1.25\n")
    _write(root / "apps/mcp/go.sum", "")
    _write(root / "apps/mcp/poc/go.mod", "module gotorelay/mcp/poc\n\ngo 1.25\n")
    _write(root / "apps/mcp/poc/go.sum", "")

    if not go_empty:
        body = 't.Fatal("injected synthetic failure")' if go_fail else ""
        _write(root / "apps/gotobot/pkg/sample_test.go", f'package pkg\nimport "testing"\nfunc TestSample(t *testing.T) {{ {body} }}\n')
        _write(root / "apps/mcp/pkg/mcp_test.go", 'package pkg\nimport "testing"\nfunc TestMCP(t *testing.T) {}\n')
        _write(root / "apps/mcp/poc/poc_test.go", 'package poc\nimport "testing"\nfunc TestPOC(t *testing.T) {}\n')
    else:
        _write(root / "apps/gotobot/pkg/empty.go", "package pkg\n")
        _write(root / "apps/mcp/pkg/empty.go", "package pkg\n")
        _write(root / "apps/mcp/poc/empty.go", "package poc\n")

    runner_src = (Path(__file__).resolve().with_name("run_python_tests.py")).read_text(encoding="utf-8")
    _write(root / "tools/run_python_tests.py", runner_src)
    for comp in run_acceptance.PYTHON_COMPONENTS:
        if comp == "tools":
            assert_stmt = "self.assertEqual(1, 2)" if py_fail else "self.assertEqual(1, 1)"
        else:
            assert_stmt = "self.assertEqual(1, 1)"
        _write(
            root / comp / "test_synthetic.py",
            f"import unittest\nclass S(unittest.TestCase):\n    def test_ok(self):\n        {assert_stmt}\n",
        )
    _write(root / "services/showroom/legacy_upload_fixture.py", "OK = True\n")
    _write(
        root / "services/monitor/scoped_media_kernel_test.py",
        "import argparse\nparser = argparse.ArgumentParser()\n"
        "parser.add_argument('--bwrap', required=True)\nparser.parse_args()\n",
    )
    return root


class AcceptanceRunnerTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory(prefix="gotorelay-acc-test-")
        self.addCleanup(self.tmp.cleanup)
        self.base = Path(self.tmp.name)

    def _invoke(self, repo: Path, report_dir: Path, *suites: str) -> subprocess.CompletedProcess[str]:
        cmd = [sys.executable, "-B", str(Path(__file__).resolve().with_name("run_acceptance.py")), "--repo", str(repo), "--report-dir", str(report_dir)]
        for s in suites:
            cmd.extend(["--suite", s])
        return subprocess.run(cmd, capture_output=True, text=True, timeout=180, check=False)

    @unittest.skipUnless(shutil.which("go"), "go toolchain is not available")
    def test_go_and_python_pass_and_report_marks_unrun_suites_not_run(self) -> None:
        repo = _make_synthetic_repo(self.base / "pass-repo")
        report_dir = self.base / "report-pass"
        res = self._invoke(repo, report_dir, "go", "python")
        self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
        summary = json.loads((report_dir / "summary.json").read_text(encoding="utf-8"))
        self.assertEqual(summary["overall_status"], "PASS")
        self.assertEqual(summary["exit_code"], 0)
        self.assertIn("git_sha", summary)
        self.assertEqual(summary["suite_status"]["go"], "PASS")
        self.assertEqual(summary["suite_status"]["python"], "PASS")
        self.assertEqual(summary["suite_status"]["sqlite"], "NOT_RUN")
        self.assertTrue(all(item["exit_code"] == 0 for item in summary["executed_items"]))
        self.assertTrue(
            any(item["suite"] == "sqlite" and item["reason"] == "not_selected" for item in summary["skipped_items"]),
            summary["skipped_items"],
        )
        md_text = (report_dir / "summary.md").read_text(encoding="utf-8")
        self.assertIn("Git SHA:", md_text)
        self.assertIn("Exit Code: `0`", md_text)
        self.assertIn("## Executed Items", md_text)
        self.assertIn("## Skipped Items", md_text)

    def test_injected_go_failure_fails_and_archives_sanitized_failure_log(self) -> None:
        repo = _make_synthetic_repo(self.base / "fail-go-repo", go_fail=True)
        report_dir = self.base / "report-fail-go"
        res = self._invoke(repo, report_dir, "go")
        self.assertNotEqual(res.returncode, 0)
        summary = json.loads((report_dir / "summary.json").read_text(encoding="utf-8"))
        self.assertEqual(summary["overall_status"], "FAIL")
        self.assertEqual(summary["suite_status"]["go"], "FAIL")
        failed = [s for s in summary["steps"] if s["status"] == "FAIL"]
        self.assertTrue(failed and Path(failed[0]["failure_log"]).is_file(), summary)

    @unittest.skipUnless(shutil.which("go"), "go toolchain is not available")
    def test_zero_discovered_go_tests_fails_closed(self) -> None:
        repo = _make_synthetic_repo(self.base / "empty-go-repo", go_empty=True)
        report_dir = self.base / "report-empty-go"
        res = self._invoke(repo, report_dir, "go")
        self.assertNotEqual(res.returncode, 0)
        summary = json.loads((report_dir / "summary.json").read_text(encoding="utf-8"))
        self.assertEqual(summary["overall_status"], "FAIL")
        self.assertTrue(any("zero Go tests" in s["detail"] for s in summary["steps"]), summary)

    def test_injected_python_failure_fails_and_cleans_scratch(self) -> None:
        repo = _make_synthetic_repo(self.base / "fail-py-repo", py_fail=True)
        sentinel = self.base / "sentinel.txt"
        sentinel.write_text("keep", encoding="utf-8")
        report_dir = self.base / "report-fail-py"
        res = self._invoke(repo, report_dir, "python")
        self.assertNotEqual(res.returncode, 0)
        self.assertEqual(sentinel.read_text(encoding="utf-8"), "keep")
        summary = json.loads((report_dir / "summary.json").read_text(encoding="utf-8"))
        self.assertEqual(summary["suite_status"]["python"], "FAIL")

    def test_redaction_strips_tokens_in_failure_logs(self) -> None:
        repo = _make_synthetic_repo(self.base / "redact-repo")
        secret = "999888777:" + "A" * 26 + "abcdef9876"
        _write(
            repo / "tools/test_synthetic.py",
            f"import unittest\nclass S(unittest.TestCase):\n    def test_secret(self):\n        raise AssertionError('leak token={secret}')\n",
        )
        report_dir = self.base / "report-redact"
        res = self._invoke(repo, report_dir, "python")
        self.assertNotEqual(res.returncode, 0)
        summary = json.loads((report_dir / "summary.json").read_text(encoding="utf-8"))
        fail_log = Path(next(s["failure_log"] for s in summary["steps"] if s["status"] == "FAIL")).read_text(encoding="utf-8")
        self.assertNotIn(secret, fail_log)
        self.assertIn("[REDACTED_TG_TOKEN]", fail_log)

    def test_ci_workflows_reuse_unified_acceptance_and_security_runners(self) -> None:
        repo_root = Path(__file__).resolve().parents[1]
        ci_text = (repo_root / ".github/workflows/ci.yml").read_text(encoding="utf-8")
        sec_text = (repo_root / ".github/workflows/security.yml").read_text(encoding="utf-8")
        for suite in ("go", "data", "release", "sqlite", "go-race", "python", "webui", "mcp", "docker"):
            self.assertIn(f"--suite {suite}", ci_text)
        self.assertNotIn("continue-on-error: true", ci_text)
        self.assertNotIn("--suite pipeline", ci_text)  # covered by Go/Python discovery below
        self.assertNotIn("--suite security", ci_text)  # Security checks owns this scan
        self.assertIn("tools/ci_scope.py", ci_text)
        self.assertIn("tools/security_scan.py", sec_text)
        self.assertIn("working-directory: apps/mcp", sec_text)
        self.assertIn("working-directory: apps/mcp/poc", sec_text)
        self.assertEqual(run_acceptance.RACE_PACKAGES, ("./...",))

    def test_ci_workflow_caching_and_ffmpeg_bounds(self) -> None:
        repo_root = Path(__file__).resolve().parents[1]
        ci_text = (repo_root / ".github/workflows/ci.yml").read_text(encoding="utf-8")
        # Release workflow depends on these job/step names and full race coverage.
        for job_key in ("  go:", "  race:", "  python:", "  webui:", "  docker:", "  mcp-acceptance:", "  hygiene:"):
            self.assertIn(job_key, ci_text)
        self.assertIn("Verify Linux amd64 release, SHA-256, and rollback rehearsal", ci_text)
        self.assertNotIn("check-latest: true", ci_text)
        self.assertEqual(ci_text.count("cache: true"), 3)
        self.assertEqual(ci_text.count("cache: false"), 1)
        self.assertIn("key: go-race-${{ runner.os }}-${{ runner.arch }}-go${{ steps.setup-go.outputs.go-version }}-", ci_text)
        self.assertIn("race_suite_seconds=", ci_text)
        self.assertEqual(ci_text.count("key: ffmpeg-apt-ubuntu-24.04-${{ runner.arch }}-v1"), 3)
        self.assertEqual(ci_text.count("timeout-minutes: 5"), 5)
        self.assertEqual(ci_text.count("Acquire::Retries=3"), 3)
        self.assertEqual(ci_text.count("Acquire::http::Timeout=30"), 3)
        self.assertEqual(ci_text.count("Acquire::https::Timeout=30"), 3)
        self.assertEqual(ci_text.count("ffmpeg_install_seconds="), 3)

    def test_pipeline_cases_are_covered_by_normal_component_runs(self) -> None:
        repo = Path(__file__).resolve().parents[1]
        args = run_acceptance.build_parser().parse_args(["--suite", "pipeline"])
        runner = run_acceptance.AcceptanceRunner(repo, self.base / "pipeline-coverage", args)
        self.addCleanup(runner.cleanup)
        with mock.patch.object(runner, "_run_cmd") as calls:
            calls.return_value.status = "PASS"
            self.assertTrue(runner.suite_pipeline())
            plan = list(calls.call_args_list)
            calls.reset_mock()
            self.assertTrue(runner.suite_go())
            go_plan = list(calls.call_args_list)
        for call in plan:
            command = call.args[2]
            if command[0] == "go":
                self.assertEqual(command[:4], ["go", "-C", "apps/gotobot", "test"])
                self.assertTrue(any(c.args[2][:4] == command[:4] and "./..." in c.args[2]
                                    for c in go_plan))
                continue
            component = call.kwargs["cwd"].relative_to(repo).as_posix()
            self.assertIn(component, run_acceptance.PYTHON_COMPONENTS)
            self.assertIn("unittest", command)
            for filename in command[command.index("-v") + 1:]:
                self.assertTrue(filename.startswith("test_") or filename.endswith("_test.py"))
                self.assertTrue((repo / component / filename).is_file())
            self.assertTrue(call.kwargs["expect_unittest"])

    def test_release_checks_build_data_binary(self) -> None:
        repo = self.base / "release-source"
        repo.mkdir()
        subprocess.run(["git", "init", "-q", str(repo)], check=True)
        subprocess.run(["git", "-C", str(repo), "-c", "user.name=Fixture",
                        "-c", "user.email=fixture@example.invalid", "commit",
                        "--allow-empty", "-qm", "fixture"], check=True)
        report = self.base / "release-report"
        args = run_acceptance.build_parser().parse_args(["--suite", "release"])
        runner = run_acceptance.AcceptanceRunner(repo, report, args)
        self.addCleanup(runner.cleanup)
        with mock.patch.object(runner, "_run_cmd", return_value=mock.Mock(status="FAIL")) as run:
            self.assertFalse(runner.suite_release())
        builds = [call.args[2] for call in run.call_args_list if "build" in call.args[2]]
        self.assertTrue(any(cmd[-1] == "./cmd/gotorelay-data" for cmd in builds), builds)

    def test_acceptance_fails_when_source_changes_during_suite(self) -> None:
        repo = self.base / "changing-source"
        repo.mkdir()
        report = self.base / "changing-report"
        args = run_acceptance.build_parser().parse_args(["--suite", "go"])
        runner = run_acceptance.AcceptanceRunner(repo, report, args)
        self.addCleanup(runner.cleanup)
        initial = {"git_sha": "a" * 40, "git_branch": "fixture", "git_dirty": False}
        final = initial | {"git_sha": "b" * 40}

        def suite():
            runner.steps.append(run_acceptance.StepRecord("go", "fixture", "PASS", 0, 0, "fixture", "ok"))
            return True

        with mock.patch.object(runner, "_git_metadata", side_effect=[initial, final, final]):
            with mock.patch.object(runner, "suite_go", side_effect=suite):
                self.assertNotEqual(runner.run(["go"]), 0)
        summary = json.loads((report / "summary.json").read_text(encoding="utf-8"))
        self.assertEqual(summary["git_sha"], initial["git_sha"])
        self.assertEqual(summary["overall_status"], "FAIL")

    def test_abnormal_suite_exception_never_writes_pass_report_and_cleans_scratch(self) -> None:
        repo = _make_synthetic_repo(self.base / "crash-repo")
        for exc_factory, expected_code in (
            (lambda: RuntimeError("injected runner crash secret=topsecret"), 1),
            (lambda: KeyboardInterrupt(), 130),
            (lambda: SystemExit(3), 3),
        ):
            with self.subTest(expected_code=expected_code):
                report_dir = self.base / f"report-crash-{expected_code}"
                ns = run_acceptance.build_parser().parse_args([
                    "--repo", str(repo),
                    "--report-dir", str(report_dir),
                    "--suite", "go",
                    "--suite", "python",
                ])
                runner = run_acceptance.AcceptanceRunner(repo, report_dir, ns)
                scratch = runner.scratch
                with mock.patch.object(runner, "suite_go", side_effect=exc_factory()):
                    code = runner.run(["go", "python"])
                self.assertEqual(code, expected_code)
                self.assertFalse(scratch.exists(), "scratch dir leaked on abnormal exit")
                summary = json.loads((report_dir / "summary.json").read_text(encoding="utf-8"))
                self.assertEqual(summary["overall_status"], "FAIL")
                self.assertEqual(summary["exit_code"], expected_code)
                self.assertEqual(summary["suite_status"]["go"], "FAIL")
                self.assertEqual(summary["suite_status"]["python"], "NOT_RUN")
                self.assertTrue(
                    any(item["suite"] == "python" and "aborted_due_to_exception" in item["reason"] for item in summary["skipped_items"]),
                    summary["skipped_items"],
                )
                md = (report_dir / "summary.md").read_text(encoding="utf-8")
                self.assertIn("Acceptance Report (FAIL)", md)
                self.assertNotIn("Acceptance Report (PASS)", md)
                self.assertNotIn("topsecret", md)


if __name__ == "__main__":
    unittest.main()
