"""Regression tests for tools/worktree_governance.py.

Each test builds a throwaway repository with real Git worktrees, so the safety
gates are exercised against Git's own behaviour rather than mocks.
"""

import contextlib
import json
import os
import pathlib
import subprocess
import tempfile
import unittest

import worktree_governance as wg

GIT_ENV = {
    "GIT_AUTHOR_NAME": "test",
    "GIT_AUTHOR_EMAIL": "test@example.invalid",
    "GIT_COMMITTER_NAME": "test",
    "GIT_COMMITTER_EMAIL": "test@example.invalid",
    "GIT_CONFIG_NOSYSTEM": "1",
}


def run(cwd, *args):
    env = dict(os.environ)
    env.update(GIT_ENV)
    proc = subprocess.run(
        ["git", *args],
        cwd=str(cwd),
        capture_output=True,
        text=True,
        encoding="utf-8",
        errors="replace",
        env=env,
    )
    if proc.returncode != 0:
        raise AssertionError(f"git {args} failed: {proc.stderr}")
    return proc.stdout


@contextlib.contextmanager
def chdir(path):
    old = os.getcwd()
    os.chdir(path)
    try:
        yield
    finally:
        os.chdir(old)


def write(path, text="x\n"):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text, encoding="utf-8")


class GovernanceTestCase(unittest.TestCase):
    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory(prefix="wt-gov-")
        self.tmp = pathlib.Path(self._tmp.name)
        self.repo = self.tmp / "repo"
        self.repo.mkdir()
        run(self.repo, "init", "-b", "master")
        run(self.repo, "config", "core.autocrlf", "false")
        write(self.repo / "README.md", "base\n")
        write(self.repo / ".gitignore", "node_modules/\ncookies.txt\nartifacts/\n__pycache__/\n")
        run(self.repo, "add", "-A")
        run(self.repo, "commit", "-m", "base")
        self.base = run(self.repo, "rev-parse", "HEAD").strip()

    def tearDown(self):
        self._tmp.cleanup()

    def add_worktree(self, name, branch=None, new_branch=True):
        path = self.tmp / "worktrees" / name
        branch = branch or f"codex/{name}"
        if new_branch:
            run(self.repo, "worktree", "add", "-b", branch, str(path), "master")
        else:
            run(self.repo, "worktree", "add", str(path), branch)
        return path, branch

    def records(self, **kwargs):
        kwargs.setdefault("sizes", False)
        kwargs.setdefault("scan_processes", False)
        kwargs.setdefault("idle_minutes", 0)
        return {rec["branch"]: rec for rec in wg.collect(self.repo, **kwargs)}

    # -- classification -------------------------------------------------

    def test_clean_merged_worktree_is_reclaimable(self):
        self.add_worktree("clean")
        rec = self.records()["codex/clean"]
        self.assertEqual(rec["decision"], "reclaim", rec["reasons"])
        self.assertTrue(rec["merged"])

    def test_tracked_change_blocks_reclaim(self):
        path, _ = self.add_worktree("dirty")
        write(path / "README.md", "changed\n")
        rec = self.records()["codex/dirty"]
        self.assertEqual(rec["decision"], "block")
        self.assertEqual(len(rec["tracked"]), 1)

    def test_untracked_file_blocks_reclaim(self):
        path, _ = self.add_worktree("untracked")
        write(path / "notes.md")
        rec = self.records()["codex/untracked"]
        self.assertEqual(rec["decision"], "block")
        self.assertIn("notes.md", rec["untracked"])

    def test_sensitive_ignored_file_blocks_reclaim(self):
        path, _ = self.add_worktree("secret")
        write(path / "cookies.txt", "session=private\n")
        rec = self.records()["codex/secret"]
        self.assertEqual(rec["decision"], "block")
        self.assertTrue(any("sensitive" in reason for reason in rec["reasons"]))

    def test_non_cache_ignored_directory_blocks_reclaim(self):
        path, _ = self.add_worktree("evidence")
        write(path / "artifacts" / "acceptance.json", "{}\n")
        rec = self.records()["codex/evidence"]
        self.assertEqual(rec["decision"], "block")
        self.assertTrue(any("outside rebuildable caches" in reason for reason in rec["reasons"]))

    def test_rebuildable_ignored_directory_is_allowed(self):
        path, _ = self.add_worktree("modules")
        write(path / "node_modules" / "pkg" / "index.js", "\n")
        rec = self.records()["codex/modules"]
        self.assertEqual(rec["decision"], "reclaim", rec["reasons"])

    def test_nested_cache_directory_is_allowed(self):
        path, _ = self.add_worktree("nested-cache")
        write(path / "services" / "monitor" / "__pycache__" / "monitor.pyc", "\n")
        rec = self.records()["codex/nested-cache"]
        self.assertEqual(rec["decision"], "reclaim", rec["reasons"])

    def test_locked_worktree_blocks_reclaim(self):
        path, _ = self.add_worktree("locked")
        run(self.repo, "worktree", "lock", str(path))
        rec = self.records()["codex/locked"]
        self.assertEqual(rec["decision"], "block")
        self.assertIn("locked", " ".join(rec["reasons"]))

    def test_recent_writes_are_treated_as_active(self):
        self.add_worktree("recent")
        rec = self.records(idle_minutes=180)["codex/recent"]
        self.assertEqual(rec["decision"], "block")
        self.assertIn("idle window", " ".join(rec["reasons"]))

    def test_unmerged_worktree_is_held_not_reclaimed(self):
        path, _ = self.add_worktree("unmerged")
        write(path / "feature.md")
        run(path, "add", "feature.md")
        run(path, "commit", "-m", "feature")
        rec = self.records()["codex/unmerged"]
        self.assertEqual(rec["decision"], "hold")
        self.assertEqual(rec["ahead"], 1)

    # -- apply / restore ------------------------------------------------

    def test_apply_removes_clean_worktree_and_keeps_branch(self):
        path, branch = self.add_worktree("clean")
        manifest_path = self._plan_path()
        with chdir(self.repo):
            code = wg.main(["apply", "--manifest", str(manifest_path), "--yes",
                            "--idle-minutes", "0", "--skip-process-scan"])
        self.assertEqual(code, 0)
        self.assertFalse(path.exists())
        self.assertEqual(run(self.repo, "rev-parse", branch).strip(), self.base)

    def test_apply_blocks_worktree_that_became_dirty_after_plan(self):
        path, _ = self.add_worktree("clean")
        manifest_path = self._plan_path()
        write(path / "late-edit.md")
        with chdir(self.repo):
            code = wg.main(["apply", "--manifest", str(manifest_path), "--yes",
                            "--idle-minutes", "0", "--skip-process-scan"])
        self.assertEqual(code, 1)
        self.assertTrue(path.exists(), "dirty worktree must survive apply")
        self.assertTrue((path / "late-edit.md").exists())

    def test_apply_is_idempotent(self):
        self.add_worktree("clean")
        manifest_path = self._plan_path()
        with chdir(self.repo):
            first = wg.main(["apply", "--manifest", str(manifest_path), "--yes",
                             "--idle-minutes", "0", "--skip-process-scan"])
            second = wg.main(["apply", "--manifest", str(manifest_path), "--yes",
                              "--idle-minutes", "0", "--skip-process-scan"])
        self.assertEqual(first, 0)
        self.assertEqual(second, 0)
        manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
        self.assertTrue(all(r["result"] in ("removed", "already-removed", "skipped")
                            for r in manifest["results"]))
        # A repeated apply must keep the original removal record.
        removed = [r for r in manifest["results"] if r["result"] == "removed"]
        self.assertTrue(removed, "original removal history must be preserved")
        self.assertTrue(any(r.get("last_apply_result") == "already-removed"
                            for r in removed), "repeat apply must be recorded without overwriting result")

    def test_restore_recreates_worktree_at_recorded_head(self):
        path, branch = self.add_worktree("clean")
        manifest_path = self._plan_path()
        with chdir(self.repo):
            self.assertEqual(wg.main(["apply", "--manifest", str(manifest_path), "--yes",
                                      "--idle-minutes", "0", "--skip-process-scan"]), 0)
            self.assertEqual(wg.main(["restore", "--manifest", str(manifest_path)]), 0)
        self.assertTrue(path.exists())
        self.assertEqual(run(path, "rev-parse", "HEAD").strip(), self.base)

    def test_unmerged_requires_explicit_flag(self):
        path, _ = self.add_worktree("unmerged")
        write(path / "feature.md")
        run(path, "add", "feature.md")
        run(path, "commit", "-m", "feature")
        manifest_path = self._plan_path(include_unmerged=True)
        with chdir(self.repo):
            code = wg.main(["apply", "--manifest", str(manifest_path), "--yes",
                            "--idle-minutes", "0", "--skip-process-scan"])
        self.assertEqual(code, 0)
        self.assertFalse(path.exists())

    # -- security fixes (post-ff1595bb) ---------------------------------

    def test_real_index_lock_blocks_reclaim(self):
        """A real index.lock lives in the linked git dir, not <path>/.git/."""
        path, _ = self.add_worktree("idxlock")
        gitdir = pathlib.Path(run(path, "rev-parse", "--git-dir").strip())
        if not gitdir.is_absolute():
            gitdir = path / gitdir
        lock = gitdir / "index.lock"

        # Plan first while clean, then introduce the lock (race simulation).
        manifest_path = self._plan_path()
        lock.write_text("", encoding="utf-8")
        self.assertTrue(wg.actual_index_lock(path).exists())
        rec = self.records()["codex/idxlock"]
        self.assertEqual(rec["decision"], "block")
        self.assertIn("index.lock", " ".join(rec["reasons"]))
        with chdir(self.repo):
            code = wg.main(["apply", "--manifest", str(manifest_path), "--yes",
                            "--idle-minutes", "0", "--skip-process-scan"])
        self.assertEqual(code, 1)
        self.assertTrue(path.exists(), "index.lock must prevent removal")

    def test_head_mismatch_blocks_reclaim(self):
        """classify must detect HEAD moved since the manifest was captured."""
        path, branch = self.add_worktree("headmove")
        # advance the branch after planning
        write(path / "new.txt")
        run(path, "add", "new.txt")
        run(path, "commit", "-m", "advance")
        new_head = run(path, "rev-parse", "HEAD").strip()
        self.assertNotEqual(new_head, self.base)
        rec = wg.classify(
            {"worktree": str(path), "HEAD": self.base, "branch": f"refs/heads/{branch}"},
            self.repo, "master", idle_minutes=0, processes=[], process_scan_ok=True,
        )
        self.assertEqual(rec["decision"], "block")
        self.assertTrue(any(r.startswith("HEAD changed") for r in rec["reasons"]))

    def test_branch_mismatch_blocks_reclaim(self):
        """A branch switch inside the worktree must block reclamation."""
        path, _ = self.add_worktree("switch")
        run(self.repo, "branch", "codex/other", self.base)
        run(path, "checkout", "-B", "codex/switched", "master")
        rec = wg.classify(
            {"worktree": str(path), "HEAD": self.base, "branch": "refs/heads/codex/switch"},
            self.repo, "master", idle_minutes=0, processes=[], process_scan_ok=True,
        )
        self.assertEqual(rec["decision"], "block")
        self.assertTrue(any(r.startswith("branch changed") for r in rec["reasons"]))

    def test_process_scan_failure_refuses_all_removals(self):
        """When process enumeration fails, apply must remove nothing."""
        path, _ = self.add_worktree("procfail")
        manifest_path = self._plan_path()
        original = wg._process_command_lines

        def fail_scan():
            raise wg.ProcessScanError("simulated CIM failure")

        wg._process_command_lines = fail_scan
        try:
            with chdir(self.repo):
                code = wg.main(["apply", "--manifest", str(manifest_path), "--yes",
                                "--idle-minutes", "0"])
        finally:
            wg._process_command_lines = original
        self.assertEqual(code, 2)
        self.assertTrue(path.exists(), "failed process scan must block removal")
        manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
        self.assertNotIn("results", manifest, "apply must not write results on scan failure")

    def test_process_scan_disabled_is_not_a_failed_scan(self):
        """--skip-process-scan is an explicit override, not a detection failure."""
        path, _ = self.add_worktree("skipscan")
        rec = wg.classify(
            {"worktree": str(path), "HEAD": self.base, "branch": "refs/heads/codex/skipscan"},
            self.repo, "master", idle_minutes=0, processes=[], process_scan_ok=None,
        )
        self.assertEqual(rec["decision"], "reclaim", rec["reasons"])
        self.assertFalse(any("check failed" in r for r in rec["reasons"]))

    def test_repeat_apply_preserves_original_removal_record(self):
        """Re-running apply keeps the first removal record for restore."""
        path, _ = self.add_worktree("keeprec")
        manifest_path = self._plan_path()
        with chdir(self.repo):
            wg.main(["apply", "--manifest", str(manifest_path), "--yes",
                     "--idle-minutes", "0", "--skip-process-scan"])
            first = json.loads(manifest_path.read_text(encoding="utf-8"))
            first_removed = [r for r in first["results"] if r["result"] == "removed"][0]
            wg.main(["apply", "--manifest", str(manifest_path), "--yes",
                     "--idle-minutes", "0", "--skip-process-scan"])
            second = json.loads(manifest_path.read_text(encoding="utf-8"))
        second_removed = [r for r in second["results"] if r["path"] == first_removed["path"]]
        self.assertEqual(len(second_removed), 1)
        self.assertEqual(second_removed[0]["result"], "removed")
        self.assertEqual(second_removed[0]["result_reason"], first_removed["result_reason"])
        self.assertEqual(second_removed[0].get("last_apply_result"), "already-removed")

    # -- helper ---------------------------------------------------------

    def _plan_path(self, include_unmerged=False):
        extra = ["--include-unmerged"] if include_unmerged else []
        with chdir(self.repo):
            code = wg.main(["plan", "--archive-root", str(self.tmp / "archive"),
                            "--idle-minutes", "0", "--skip-process-scan", "--no-sizes", *extra])
        self.assertEqual(code, 0)
        directory = self.tmp / "archive" / "worktree-manifests"
        return directory / sorted(os.listdir(directory))[-1]


if __name__ == "__main__":
    unittest.main()
