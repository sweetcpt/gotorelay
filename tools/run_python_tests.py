"""Run a component's offline unittest modules."""
import argparse
import fnmatch
import os
import pathlib
import sys
import tempfile
import unittest


def run_tests(root, parser):
    # Component tests live at the component root. Do not recursively import
    # vendored packages or production entrypoints as unittest.discover can.
    files = sorted(
        path for path in root.iterdir()
        if path.is_file() and (
            fnmatch.fnmatchcase(path.name, "test_*.py")
            or fnmatch.fnmatchcase(path.name, "*_test.py")
        )
    )
    # This Linux kernel gate is a CLI, run separately by CI with bubblewrap.
    if root.name == "monitor" and root.parent.name == "services":
        files = [path for path in files if path.name != "scoped_media_kernel_test.py"]
    if not files:
        parser.error(f"No test modules in {root}")
    os.chdir(root)
    if root.name == "deploy":
        sys.path.insert(0, str(root.parent))
    sys.path.insert(0, str(root))
    repository_root = str(pathlib.Path(__file__).resolve().parents[1])
    if repository_root not in sys.path:
        # Component modules may import their top-level package (for example,
        # deploy.release_idle) while tests are discovered from that package's
        # directory. Keep the component root first for legacy direct imports.
        sys.path.insert(1, repository_root)
    loader = unittest.TestLoader()
    suite = unittest.TestSuite()
    empty = []
    for path in files:
        if not path.stem.isidentifier():
            parser.error(f"Invalid test module name: {path.name}")
        module_suite = loader.loadTestsFromName(path.stem)
        if not module_suite.countTestCases():
            empty.append(path.name)
        suite.addTests(module_suite)
    if empty:
        parser.error(f"No tests in: {', '.join(empty)}")
    result = unittest.TextTestRunner(verbosity=2).run(suite)
    return 0 if result.wasSuccessful() else 1


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory", type=pathlib.Path)
    root = parser.parse_args().directory.resolve()
    if not root.is_dir():
        parser.error(f"Not a test directory: {root}")
    # Each invocation owns its temporary files, including child-process
    # fixtures. Reclaim only this directory, even when a test fails.
    with tempfile.TemporaryDirectory(prefix="gotorelay-unittest-") as sandbox:
        previous_tempdir = tempfile.tempdir
        keys = ("TMP", "TEMP", "TMPDIR")
        previous_env = {key: os.environ.get(key) for key in keys}
        tempfile.tempdir = sandbox
        os.environ.update({key: sandbox for key in keys})
        try:
            return run_tests(root, parser)
        finally:
            tempfile.tempdir = previous_tempdir
            for key, value in previous_env.items():
                if value is None:
                    os.environ.pop(key, None)
                else:
                    os.environ[key] = value


if __name__ == "__main__":
    raise SystemExit(main())
