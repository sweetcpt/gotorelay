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
        go_evidence_by_package: dict[str, list[str]] = {}
        for item in run_acceptance.BUSINESS_EVIDENCE:
            if item.kind == "go":
                go_evidence_by_package.setdefault(item.package, []).append(item.test)
        go_package_names = {
            "internal/collector": "collectors",
            "internal/server/acceptance": "acceptance",
        }
        for package, tests in go_evidence_by_package.items():
            package_name = go_package_names.get(package, "evidence")
            lines = [f"package {package_name}", "", 'import "testing"', ""]
            for test_name in tests:
                lines.append(f"func {test_name}(t *testing.T) {{}}")
            _write(
                root / "apps/gotobot" / package / "evidence_test.go",
                "\n".join(lines) + "\n",
            )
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
    unittest_evidence_by_class: dict[str, list[str]] = {}
    for item in run_acceptance.BUSINESS_EVIDENCE:
        if item.kind == "unittest":
            class_name, method_name = item.test.split(".")[-2:]
            unittest_evidence_by_class.setdefault(class_name, []).append(method_name)
    for class_name, methods in unittest_evidence_by_class.items():
        lines = ["import unittest", "", f"class {class_name}(unittest.TestCase):"]
        for method in methods:
            lines.extend([f"    def {method}(self):", "        self.assertEqual(1, 1)"])
        _write(root / "services/streamlink/test_delivery_integrity.py", "\n".join(lines) + "\n")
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


def _go_events(*events: dict[str, object]) -> str:
    return "\n".join(json.dumps(event) for event in events)


class TestReportParsingTests(unittest.TestCase):
    """Lightweight parser and policy tests; no repository integration run."""

    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory(prefix="gotorelay-report-test-")
        self.addCleanup(self.tmp.cleanup)
        self.base = Path(self.tmp.name)

    def test_go_json_pass_skip_failure_incomplete_and_discovery_are_distinct(self) -> None:
        pkg = "gotobot/internal/collector"
        pass_excerpt = _go_events(
            {"Action": "run", "Package": pkg, "Test": "TestPass"},
            {"Action": "pass", "Package": pkg, "Test": "TestPass"},
        )
        skip_excerpt = _go_events(
            {"Action": "run", "Package": pkg, "Test": "TestPass"},
            {"Action": "skip", "Package": pkg, "Test": "TestPass"},
        )
        pass_result = run_acceptance._parse_go_test_json(pass_excerpt)
        skip_result = run_acceptance._parse_go_test_json(skip_excerpt)
        self.assertEqual(
            {key: pass_result.counts()[key] for key in ("discovered", "started", "passed", "failed", "skipped", "no_final_result")},
            {"discovered": 1, "started": 1, "passed": 1, "failed": 0, "skipped": 0, "no_final_result": 0},
        )
        self.assertEqual(
            {key: skip_result.counts()[key] for key in ("discovered", "started", "passed", "failed", "skipped", "no_final_result")},
            {"discovered": 1, "started": 1, "passed": 0, "failed": 0, "skipped": 1, "no_final_result": 0},
        )
        self.assertNotEqual(pass_result.counts(), skip_result.counts())

        mixed = _go_events(
            {"Action": "start", "Package": pkg},
            {"Action": "run", "Package": pkg, "Test": "TestPass"},
            {"Action": "pass", "Package": pkg, "Test": "TestPass"},
            {"Action": "run", "Package": pkg, "Test": "TestSkip"},
            {"Action": "skip", "Package": pkg, "Test": "TestSkip"},
            {"Action": "run", "Package": pkg, "Test": "TestFail"},
            {"Action": "output", "Package": pkg, "Test": "TestFail", "Output": "--- FAIL: TestFail\n"},
            {"Action": "fail", "Package": pkg, "Test": "TestFail"},
            {"Action": "run", "Package": pkg, "Test": "TestIncomplete"},
            {"Action": "skip", "Package": "gotobot/internal/other"},
            {"Action": "fail", "Package": pkg},
        )
        result = run_acceptance._parse_go_test_json(mixed)
        self.assertEqual(result.discovered, 4)
        self.assertEqual(result.started, 4)
        self.assertEqual(result.passed, 1)
        self.assertEqual(result.failed, 1)
        self.assertEqual(result.skipped, 1)
        self.assertEqual(result.no_final_result, 1)
        self.assertEqual(result.counts(), {
            "discovered": 4, "started": 4, "passed": 1, "failed": 1, "skipped": 1, "no_final_result": 1,
        })
        self.assertIn("gotobot/internal/other", result.packages)
        self.assertIn("TestFail", "\n".join(result.summary_lines))

    def test_unittest_skip_counts_and_final_result_are_parsed(self) -> None:
        output = """
test_pass (test_sample.SampleTests.test_pass) ... ok
test_documented (test_sample.SampleTests.test_documented)
Docstring line. ... ok
test_skip (test_sample.SampleTests.test_skip) ... skipped 'optional dependency missing'
test_fail (test_sample.SampleTests.test_fail) ... FAIL

======================================================================
FAIL: test_fail (test_sample.SampleTests.test_fail)
----------------------------------------------------------------------
AssertionError

Ran 4 tests in 0.002s

FAILED (failures=1, skipped=1)
"""
        result = run_acceptance._parse_unittest_output(output)
        self.assertEqual(result.counts(), {
            "discovered": 4, "started": 4, "passed": 2, "failed": 1, "skipped": 1, "no_final_result": 0,
        })
        self.assertFalse(result.final_result_missing)
        self.assertEqual(result.outcomes["test_sample.SampleTests.test_pass"], "passed")
        self.assertEqual(result.outcomes["test_sample.SampleTests.test_skip"], "skipped")
        self.assertEqual(result.outcomes["test_sample.SampleTests.test_fail"], "failed")

        truncated = "test_only (test_sample.SampleTests.test_only) ... ok\n\nRan 1 test in 0.001s\n"
        truncated_result = run_acceptance._parse_unittest_output(truncated)
        self.assertTrue(truncated_result.final_result_missing)
        self.assertEqual(truncated_result.no_final_result, 1)
        self.assertEqual(truncated_result.passed, 0)

        subtest_fail = (
            "test_sub (test_sample.SubTests.test_sub) ... \n"
            "  test_sub (test_sample.SubTests.test_sub) (i=1) ... FAIL\n\n"
            "Ran 1 test in 0.001s\n\nFAILED (failures=1)\n"
        )
        subtest_result = run_acceptance._parse_unittest_output(subtest_fail)
        self.assertEqual(subtest_result.failed, 1)
        self.assertEqual(subtest_result.no_final_result, 0)
        self.assertEqual(subtest_result.outcomes["test_sample.SubTests.test_sub"], "failed")

    def test_unittest_diagnostics_and_docstrings_do_not_mask_results(self):
        output = (
            "test_log (sample.Case.test_log) ... warning from fixture\nok\n"
            "test_error_log (sample.Case.test_error_log) ... ERROR:root:expected failure log\n"
            "ERROR:root:second line\nok\n"
            "test_doc (sample.Case.test_doc)\nDescription (details) ... ok\n"
            "Ran 3 tests in 0.001s\nOK\n"
        )
        result = run_acceptance._parse_unittest_output(output)
        self.assertEqual(result.outcomes, {
            "sample.Case.test_log": "passed",
            "sample.Case.test_error_log": "passed",
            "sample.Case.test_doc": "passed",
        })
        self.assertEqual(result.counts(), {
            "discovered": 3, "started": 3, "passed": 3,
            "failed": 0, "skipped": 0, "no_final_result": 0,
        })

    def _fake_runner(self, repo_name: str = "report-policy-repo"):
        repo = self.base / repo_name
        repo.mkdir(parents=True, exist_ok=True)
        args = run_acceptance.build_parser().parse_args(["--suite", "go"])
        runner = run_acceptance.AcceptanceRunner(repo, self.base / (repo_name + "-report"), args)
        self.addCleanup(runner.cleanup)
        return runner

    def test_auxiliary_skip_is_allowed_but_required_go_evidence_skip_missing_and_incomplete_fail(self) -> None:
        runner = self._fake_runner()
        pkg = "gotobot/internal/collector"
        required_id = next(
            item.id for item in run_acceptance.BUSINESS_EVIDENCE
            if item.kind == "go" and item.package == "internal/collector"
        )
        required_spec = next(item for item in run_acceptance.BUSINESS_EVIDENCE if item.id == required_id)

        def run_stream(lines: list[dict[str, object]]) -> run_acceptance.StepRecord:
            completed = subprocess.CompletedProcess(
                args=["go", "test"], returncode=0, stdout=_go_events(*lines), stderr=""
            )
            with mock.patch.object(run_acceptance.subprocess, "run", return_value=completed):
                return runner._run_cmd(
                    "go", "synthetic", ["go", "test", "-json", "./..."],
                    go_json=True, required_evidence=[required_spec.id],
                )

        auxiliary_skip = run_stream([
            {"Action": "run", "Package": pkg, "Test": required_spec.test},
            {"Action": "pass", "Package": pkg, "Test": required_spec.test},
            {"Action": "run", "Package": "gotobot/internal/store", "Test": "TestAuxiliarySymlink"},
            {"Action": "skip", "Package": "gotobot/internal/store", "Test": "TestAuxiliarySymlink"},
        ])
        self.assertEqual(auxiliary_skip.status, "PASS", auxiliary_skip.detail)
        self.assertEqual(auxiliary_skip.test_counts["passed"], 1)
        self.assertEqual(auxiliary_skip.test_counts["skipped"], 1)

        required_skip = run_stream([
            {"Action": "run", "Package": pkg, "Test": "TestAuxiliaryPass"},
            {"Action": "pass", "Package": pkg, "Test": "TestAuxiliaryPass"},
            {"Action": "run", "Package": pkg, "Test": required_spec.test},
            {"Action": "skip", "Package": pkg, "Test": required_spec.test},
        ])
        self.assertEqual(required_skip.status, "FAIL", required_skip.detail)
        self.assertIn("skipped", required_skip.detail)
        self.assertTrue(any(check["outcome"] == "skipped" for check in required_skip.evidence_checks))

        required_missing = run_stream([
            {"Action": "run", "Package": pkg, "Test": "TestAuxiliaryPass"},
            {"Action": "pass", "Package": pkg, "Test": "TestAuxiliaryPass"},
        ])
        self.assertEqual(required_missing.status, "FAIL", required_missing.detail)
        self.assertIn("missing", required_missing.detail)

        required_incomplete = run_stream([
            {"Action": "run", "Package": pkg, "Test": required_spec.test},
        ])
        self.assertEqual(required_incomplete.status, "FAIL", required_incomplete.detail)
        self.assertIn("no_final_result", required_incomplete.detail)

        zero_hits = run_stream([])
        self.assertEqual(zero_hits.status, "FAIL", zero_hits.detail)
        self.assertIn("zero Go tests", zero_hits.detail)

    def test_unittest_policy_allows_auxiliary_skip_and_fails_required_skip_missing_and_no_final(self) -> None:
        runner = self._fake_runner("unittest-policy-repo")
        streamlink = next(
            item for item in run_acceptance.BUSINESS_EVIDENCE
            if item.kind == "unittest"
            and item.test.endswith("test_streamlink_real_go_api_multi_target_retry_restart_and_cleanup")
        )
        other_test = "test_sample.SampleTests.test_a"

        def run_output(output: str) -> run_acceptance.StepRecord:
            completed = subprocess.CompletedProcess(
                args=["python", "-m", "unittest"], returncode=0, stdout=output, stderr=""
            )
            with mock.patch.object(run_acceptance.subprocess, "run", return_value=completed):
                return runner._run_cmd(
                    "python", "synthetic", ["python", "-m", "unittest", "-v"],
                    expect_unittest=True, required_evidence=[streamlink.id],
                )

        auxiliary_pass = run_output(
            "test_a (test_sample.SampleTests.test_a) ... ok\n"
            "test_b (test_sample.SampleTests.test_b) ... skipped 'platform optional'\n"
            "test_streamlink_real_go_api_multi_target_retry_restart_and_cleanup "
            "(services.streamlink.test_delivery_integrity.DeliveryIntegrityTests."
            "test_streamlink_real_go_api_multi_target_retry_restart_and_cleanup) ... ok\n\n"
            "Ran 3 tests in 0.010s\n\nOK (skipped=1)\n"
        )
        self.assertEqual(auxiliary_pass.status, "PASS", auxiliary_pass.detail)
        self.assertEqual(auxiliary_pass.test_counts["passed"], 2)
        self.assertEqual(auxiliary_pass.test_counts["skipped"], 1)

        required_skip = run_output(
            "test_a (test_sample.SampleTests.test_a) ... ok\n"
            "test_streamlink_real_go_api_multi_target_retry_restart_and_cleanup "
            "(services.streamlink.test_delivery_integrity.DeliveryIntegrityTests."
            "test_streamlink_real_go_api_multi_target_retry_restart_and_cleanup) "
            "... skipped 'go toolchain is not available'\n\n"
            "Ran 2 tests in 0.010s\n\nOK (skipped=1)\n"
        )
        self.assertEqual(required_skip.status, "FAIL", required_skip.detail)
        self.assertIn("skipped", required_skip.detail)
        self.assertTrue(any(check["outcome"] == "skipped" for check in required_skip.evidence_checks))

        required_missing = run_output(
            f"{other_test.split('.')[-1]} (test_sample.SampleTests.test_a) ... ok\n\n"
            "Ran 1 test in 0.010s\n\nOK\n"
        )
        self.assertEqual(required_missing.status, "FAIL", required_missing.detail)
        self.assertIn("missing", required_missing.detail)

        no_final = run_output(
            "test_a (test_sample.SampleTests.test_a) ... ok\n\nRan 1 test in 0.010s\n"
        )
        self.assertEqual(no_final.status, "FAIL", no_final.detail)
        self.assertIn("final", no_final.detail.lower())

        all_skipped = run_output(
            "test_a (test_sample.SampleTests.test_a) ... skipped 'auxiliary'\n\n"
            "Ran 1 test in 0.010s\n\nOK (skipped=1)\n"
        )
        self.assertEqual(all_skipped.status, "FAIL", all_skipped.detail)
        self.assertIn("passed", all_skipped.detail.lower())

    def test_business_evidence_manifest_reuses_existing_named_tests_and_marks_boundaries(self) -> None:
        repo = Path(__file__).resolve().parents[1]
        self.assertGreaterEqual(len(run_acceptance.BUSINESS_EVIDENCE), 4)
        go_kinds = {item.kind for item in run_acceptance.BUSINESS_EVIDENCE}
        self.assertEqual(go_kinds, {"go", "unittest"})
        for item in run_acceptance.BUSINESS_EVIDENCE:
            self.assertTrue(item.boundary, item.id)
            lower = item.boundary.lower()
            self.assertTrue(
                any(marker in lower for marker in ("mock", "synthetic", "fixture", "loopback", "local")),
                f"{item.id} boundary must name its isolated simulation boundary: {item.boundary}",
            )
            self.assertNotIn("real platform success", lower)
            if item.kind == "go":
                package_dir = repo / "apps/gotobot" / item.package
                self.assertTrue(package_dir.is_dir(), package_dir)
                matches = [
                    path for path in package_dir.glob("*_test.go")
                    if f"func {item.test}(" in path.read_text(encoding="utf-8")
                ]
                self.assertTrue(matches, f"missing Go evidence test {item.package}::{item.test}")
            else:
                test_file = repo / "services/streamlink/test_delivery_integrity.py"
                self.assertIn(item.test.split(".")[-1], test_file.read_text(encoding="utf-8"))
        self.assertTrue(any("internal/collector" == item.package for item in run_acceptance.BUSINESS_EVIDENCE))
        self.assertTrue(any("internal/server/acceptance" == item.package for item in run_acceptance.BUSINESS_EVIDENCE))
        self.assertTrue(any("test_streamlink_real_go_api_multi_target_retry_restart_and_cleanup" in item.test
                            for item in run_acceptance.BUSINESS_EVIDENCE))

    def test_report_keeps_existing_consumer_keys_and_records_outcomes_and_boundaries(self) -> None:
        runner = self._fake_runner("compat-report-repo")
        runner.selected_suites = {"go"}
        pkg = "gotobot/internal/collector"
        spec = next(item for item in run_acceptance.BUSINESS_EVIDENCE
                    if item.kind == "go" and item.package == "internal/collector")
        completed = subprocess.CompletedProcess(
            args=["go", "test"], returncode=0,
            stdout=_go_events(
                {"Action": "run", "Package": pkg, "Test": spec.test},
                {"Action": "pass", "Package": pkg, "Test": spec.test},
            ),
            stderr="",
        )
        with mock.patch.object(run_acceptance.subprocess, "run", return_value=completed):
            step = runner._run_cmd(
                "go", "gotobot-test", ["go", "test", "-json", "./..."],
                go_json=True, required_evidence=[spec.id],
            )
        self.assertEqual(step.status, "PASS", step.detail)
        suite_status = {name: "NOT_RUN" for name in run_acceptance.ALL_SUITES}
        suite_status["go"] = "PASS"
        runner.write_reports(suite_status, True, 0, {"git_sha": "a" * 40, "git_branch": "fixture", "git_dirty": False})
        summary = json.loads((runner.report_dir / "summary.json").read_text(encoding="utf-8"))
        for key in ("schema_version", "generated_at", "git_sha", "git_branch", "git_dirty",
                    "overall_status", "exit_code", "suite_status", "executed_items",
                    "skipped_items", "steps"):
            self.assertIn(key, summary)
        self.assertEqual(summary["schema_version"], 2)
        self.assertEqual(summary["executed_items"][0]["status"], "PASS")
        self.assertEqual(summary["executed_items"][0]["test_counts"]["passed"], 1)
        self.assertEqual(summary["executed_items"][0]["test_counts"]["skipped"], 0)
        self.assertEqual(summary["business_evidence_summary"]["passed"], 1)
        evidence = next(item for item in summary["business_evidence"] if item["id"] == spec.id)
        self.assertEqual(evidence["status"], "PASS")
        self.assertEqual(evidence["outcome"], "passed")
        self.assertIn("mock" if "mock" in spec.boundary.lower() else "fixture" if "fixture" in spec.boundary.lower() else "synthetic" if "synthetic" in spec.boundary.lower() else "local" if "local" in spec.boundary.lower() else "loopback", evidence["boundary"].lower())
        md = (runner.report_dir / "summary.md").read_text(encoding="utf-8")
        for marker in ("## Executed Items", "## Skipped Items", "## Test Outcomes", "## Business Evidence"):
            self.assertIn(marker, md)
        self.assertIn("not real platform success receipts", md.lower())
        self.assertNotIn("real platform success receipts confirmed", md.lower())


if __name__ == "__main__":
    unittest.main()
