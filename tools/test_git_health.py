"""Regression checks for the local Git lifecycle helpers."""

import sys
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import git_health as health


class LifecycleTests(unittest.TestCase):
    def test_push_policy(self):
        new, old = "a" * 40, "0" * 40
        ok = f"refs/heads/fix/test {new} refs/heads/fix/test {old}"
        health.check_push("public", [ok])
        for remote, line in [
            ("origin", ok), ("public", ok.replace("fix/test", "master")),
            ("public", ok.replace("refs/heads/", "refs/archive/")),
            ("public", ok.replace("fix/test", "other", 1)),
        ]:
            with self.assertRaises(RuntimeError):
                health.check_push(remote, [line])
        with patch.object(health, "run") as run:
            run.return_value.returncode = 1
            with self.assertRaises(RuntimeError):
                health.check_push("public", [ok.replace(old, "b"*40)])

    def test_private_paths_and_protected_branches(self):
        for branch, staged in [("", "ok"), ("master", "ok"), ("fix/task", ".env"),
                               ("fix/task", "a/wrangler.local.jsonc"), ("fix/task", "file.db")]:
            with patch.object(health, "git", side_effect=[branch, staged]):
                with self.assertRaises(RuntimeError):
                    health.check_commit()

    def test_paths_with_spaces_and_detached(self):
        data = "worktree /repo with spaces\0HEAD abc\0branch refs/heads/master\0\0worktree /other\0HEAD def\0detached\0\0"
        with patch.object(health, "git", return_value=data):
            first, second = health.worktrees()
        self.assertEqual(first["branch"], "master")
        self.assertEqual(first["path"].name, "repo with spaces")
        self.assertNotIn("branch", second)

    def test_post_commit_keeps_manual_handoff(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            with patch.object(health, "git", side_effect=["a/b", "abc", "a/b", "def"]):
                health.snapshot(root, "pending review")
                health.snapshot(root)
            note = health.handoff(root, "a/b").read_text(encoding="utf-8")
            self.assertIn("def", note)
            self.assertIn("pending review", note)
            self.assertNotEqual(health.handoff(root, "a/b"), health.handoff(root, "a-b"))

    def test_offline_does_not_claim_remote_is_current(self):
        with tempfile.TemporaryDirectory() as tmp:
            with patch.object(health, "git", side_effect=["a", "a", "master", "master a", ""]), \
                    patch.object(health, "worktrees", return_value=[]), \
                    patch.object(health, "online", side_effect=OSError):
                self.assertEqual(health.report(Path(tmp), True), 1)
            body = (Path(tmp) / "git-status.md").read_text(encoding="utf-8")
            self.assertIn("未核实", body)
            self.assertNotIn("无开放 PR", body)
