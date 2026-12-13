"""Regression tests for the CI unittest entrypoint, with synthetic modules only."""
import pathlib
import subprocess
import sys
import tempfile
import unittest


RUNNER = pathlib.Path(__file__).with_name("run_python_tests.py")


class DiscoveryTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = pathlib.Path(self.temp.name)

    def write(self, filename, contents):
        path = self.root / filename
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(contents, encoding="utf-8")

    def write_test_module(self, filename, assertion="self.assertEqual(1, 1)"):
        self.write(
            filename,
            "import unittest\n"
            "class SyntheticTest(unittest.TestCase):\n"
            "    def test_behavior(self):\n"
            f"        {assertion}\n",
        )

    def run_suite(self):
        return subprocess.run(
            [sys.executable, "-B", str(RUNNER), str(self.root)],
            capture_output=True, text=True, timeout=20, check=False,
        )

    def test_both_names_discovered_once_without_importing_other_scripts(self):
        for name in ("test_prefix.py", "suffix_test.py", "test_overlap_test.py"):
            self.write_test_module(name)
        self.write("production.py", "raise AssertionError('production imported')")
        self.write("upstream/__init__.py", "raise AssertionError('vendor imported')")
        self.write("upstream/test_vendor.py", "raise AssertionError('vendor test imported')")
        result = self.run_suite()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("Ran 3 tests", result.stderr)
        self.assertIn("test_prefix.SyntheticTest", result.stderr)
        self.assertIn("suffix_test.SyntheticTest", result.stderr)
        self.assertIn("test_overlap_test.SyntheticTest", result.stderr)

    def test_monitor_kernel_cli_is_run_separately(self):
        self.root = self.root / "services" / "monitor"
        self.root.mkdir(parents=True)
        self.write_test_module("test_monitor.py")
        self.write("scoped_media_kernel_test.py", "raise AssertionError('kernel CLI imported')")
        result = self.run_suite()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("Ran 1 test", result.stderr)

    def test_new_suffix_test_failure_makes_runner_fail(self):
        self.write_test_module("test_existing.py")
        self.write_test_module("new_regression_test.py", "self.assertEqual(1, 2)")
        result = self.run_suite()
        self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("new_regression_test.SyntheticTest", result.stderr)
        self.assertIn("AssertionError", result.stderr)

    def test_import_error_fails(self):
        self.write("test_broken.py", "raise RuntimeError('synthetic import failure')")
        result = self.run_suite()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("synthetic import failure", result.stderr)

    def test_empty_directory_fails(self):
        result = self.run_suite()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("No test", result.stderr)

    def test_module_with_no_tests_fails(self):
        self.write_test_module("test_existing.py")
        self.write("empty_test.py", "# accidentally empty")
        result = self.run_suite()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("empty_test", result.stderr)
        self.assertIn("No test", result.stderr)

    def test_temporary_artifacts_are_removed_after_success_and_failure(self):
        for fail in (False, True):
            with self.subTest(fail=fail):
                self.write(
                    "test_artifacts.py",
                    "import pathlib, subprocess, sys, tempfile, unittest\n"
                    "class ArtifactTest(unittest.TestCase):\n"
                    "    def test_create_artifacts(self):\n"
                    "        f = tempfile.NamedTemporaryFile(delete=False)\n"
                    "        f.close()\n"
                    "        print(f.name, flush=True)\n"
                    "        child = subprocess.check_output([sys.executable, '-B', '-c', "
                    "'import tempfile; f=tempfile.NamedTemporaryFile(delete=False); "
                    "f.close(); print(f.name)'], text=True)\n"
                    "        print(child.strip(), flush=True)\n"
                    f"        self.assertFalse({fail!r})\n",
                )
                result = self.run_suite()
                paths = [pathlib.Path(line) for line in result.stdout.splitlines() if line.strip()]
                self.assertEqual(len(paths), 2, result.stdout + result.stderr)
                for artifact in paths:
                    self.addCleanup(artifact.unlink, missing_ok=True)
                self.assertEqual(result.returncode, int(fail), result.stderr)
                self.assertEqual(paths[0].parent, paths[1].parent)
                for artifact in paths:
                    self.assertFalse(artifact.exists(), f"test artifact leaked: {artifact.name}")


if __name__ == "__main__":
    unittest.main()
