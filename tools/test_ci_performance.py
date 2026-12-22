"""Structural tests for CI caching, FFmpeg provisioning bounds, and Race isolation."""

from __future__ import annotations

import re
import unittest
from pathlib import Path

import yaml


REPO_ROOT = Path(__file__).resolve().parents[1]
CI_WORKFLOW = REPO_ROOT / ".github/workflows/ci.yml"
ACTION_PIN_RE = re.compile(r"^[^@]+@[0-9a-f]{40}$")
EXPECTED_GO_SUM_PATHS = (
    "apps/gotobot/go.sum",
    "apps/mcp/go.sum",
    "apps/mcp/poc/go.sum",
)


def _load_ci() -> dict:
    return yaml.safe_load(CI_WORKFLOW.read_text(encoding="utf-8"))


def _step_by_name(job: dict, name: str) -> dict:
    for step in job.get("steps", []):
        if step.get("name") == name:
            return step
    raise AssertionError(f"step {name!r} not found")


def _steps_using(job: dict, action_prefix: str) -> list[dict]:
    return [
        step
        for step in job.get("steps", [])
        if str(step.get("uses", "")).startswith(action_prefix)
    ]


class CIPerformanceWorkflowTests(unittest.TestCase):
    def test_gate_checks_actual_jobs_against_plan(self):
        import json
        import os
        from unittest.mock import patch
        jobs = _load_ci()["jobs"]
        gate = jobs["ci-gate"]
        self.assertEqual(set(gate["needs"]), set(jobs) - {"ci-gate"})
        self.assertEqual(gate["if"], "always()")
        script = gate["steps"][0]["run"]
        for job in ("go", "webui", "python", "docker", "race", "mcp-acceptance"):
            key = "mcp" if job == "mcp-acceptance" else job
            self.assertIn("outputs." + key, jobs[job]["if"])
            self.assertEqual(jobs[job]["needs"], "hygiene")
        for selected, outcome, valid in [
            ("true", "success", True), ("false", "skipped", True),
            ("true", "skipped", False), ("true", "failure", False),
            ("true", "cancelled", False), ("", "skipped", False),
        ]:
            plan = {key: "false" for key in ("go", "webui", "python", "race", "docker", "mcp", "release")}
            plan["python"] = selected
            needs = {key: {"result": "skipped"} for key in gate["needs"]}
            needs["hygiene"] = {"result": "success", "outputs": plan}
            needs["python"]["result"] = outcome
            with patch.dict(os.environ, {"CI_NEEDS": json.dumps(needs)}):
                if valid:
                    exec(script, {})
                else:
                    with self.assertRaises(SystemExit):
                        exec(script, {})
        for planning, release in [("failure", "false"), ("success", "true")]:
            plan.update(python="false", release=release)
            needs["python"]["result"] = "skipped"
            needs["hygiene"]["result"] = planning
            with patch.dict(os.environ, {"CI_NEEDS": json.dumps(needs)}):
                with self.assertRaises(SystemExit):
                    exec(script, {})

    def test_release_required_jobs_and_step_names_preserved(self) -> None:
        jobs = _load_ci()["jobs"]
        for job_name in ("go", "race", "python", "webui", "docker", "mcp-acceptance", "hygiene"):
            self.assertIn(job_name, jobs)
        self.assertIsNotNone(
            _step_by_name(jobs["go"], "Verify Linux amd64 release, SHA-256, and rollback rehearsal")
        )

    def test_all_cache_actions_are_sha_pinned(self) -> None:
        jobs = _load_ci()["jobs"]
        for job_name, job in jobs.items():
            for step in _steps_using(job, "actions/cache@"):
                self.assertRegex(
                    step["uses"],
                    ACTION_PIN_RE,
                    f"{job_name}: actions/cache must be pinned to 40-char SHA",
                )

    def test_non_race_go_jobs_enable_shared_setup_go_cache_without_check_latest(self) -> None:
        jobs = _load_ci()["jobs"]
        for job_name in ("go", "python", "mcp-acceptance"):
            setup_steps = _steps_using(jobs[job_name], "actions/setup-go@")
            self.assertEqual(len(setup_steps), 1, job_name)
            cfg = setup_steps[0].get("with", {})
            self.assertIs(cfg.get("cache"), True, job_name)
            self.assertIsNot(cfg.get("check-latest"), True, job_name)
            dep_paths = tuple(
                line.strip()
                for line in str(cfg.get("cache-dependency-path", "")).splitlines()
                if line.strip()
            )
            self.assertEqual(dep_paths, EXPECTED_GO_SUM_PATHS, job_name)

    def test_race_job_uses_isolated_cache_and_preserves_exit_code_and_timing(self) -> None:
        race_job = _load_ci()["jobs"]["race"]
        setup_steps = _steps_using(race_job, "actions/setup-go@")
        self.assertEqual(len(setup_steps), 1)
        self.assertEqual(setup_steps[0].get("id"), "setup-go")
        self.assertIs(setup_steps[0].get("with", {}).get("cache"), False)

        cache_step = _step_by_name(race_job, "Cache Go race modules and build outputs")
        self.assertRegex(cache_step["uses"], ACTION_PIN_RE)
        cache_cfg = cache_step.get("with", {})
        self.assertIn("go-race-", cache_cfg.get("key", ""))
        self.assertIn("steps.setup-go.outputs.go-version", cache_cfg.get("key", ""))
        self.assertIn("hashFiles('apps/gotobot/go.sum', 'apps/mcp/go.sum')", cache_cfg.get("key", ""))
        self.assertIn("steps.go-race-env.outputs.gomodcache", cache_cfg.get("path", ""))
        self.assertIn("steps.go-race-env.outputs.gocache", cache_cfg.get("path", ""))

        run_step = _step_by_name(race_job, "Run Go race detector across concurrent packages")
        script = run_step.get("run", "")
        self.assertIn("tools/run_acceptance.py --suite go-race", script)
        self.assertIn('exit "$status"', script)
        self.assertIn("race_suite_seconds=", script)
        self.assertIn("RACE_CACHE_HIT", run_step.get("env", {}))

    def test_linux_ffmpeg_uses_weekly_deb_only_cache_safe_perms_and_bounds(self) -> None:
        jobs = _load_ci()["jobs"]
        for job_name in ("go", "race", "mcp-acceptance"):
            job = jobs[job_name]
            week_step = _step_by_name(job, "Compute FFmpeg APT cache week")
            self.assertEqual(week_step.get("id"), "ffmpeg-cache-key", job_name)
            week_run = week_step.get("run", "")
            self.assertIn("date -u +%G-W%V", week_run, job_name)
            self.assertNotIn("github.sha", week_run, job_name)

            cache_step = _step_by_name(job, "Cache FFmpeg APT packages")
            self.assertEqual(cache_step.get("id"), "ffmpeg-apt-cache", job_name)
            cache_cfg = cache_step.get("with", {})
            key = cache_cfg.get("key", "")
            self.assertIn("steps.ffmpeg-cache-key.outputs.bucket", key, job_name)
            self.assertNotIn("github.sha", key, job_name)
            self.assertIn("ffmpeg-apt-ubuntu-24.04-${{ runner.arch }}-", cache_cfg.get("restore-keys", ""), job_name)
            paths = [
                line.strip()
                for line in str(cache_cfg.get("path", "")).splitlines()
                if line.strip()
            ]
            self.assertIn("${{ runner.temp }}/apt-ffmpeg-cache/*.deb", paths, job_name)
            self.assertIn("!${{ runner.temp }}/apt-ffmpeg-cache/partial", paths, job_name)
            self.assertIn("!${{ runner.temp }}/apt-ffmpeg-cache/lock", paths, job_name)

            install_step = _step_by_name(job, "Install FFmpeg for media validation")
            self.assertEqual(install_step.get("timeout-minutes"), 5, job_name)
            self.assertIn("FFMPEG_CACHE_HIT", install_step.get("env", {}), job_name)
            script = install_step.get("run", "")
            self.assertIn("DEBIAN_FRONTEND=noninteractive", script, job_name)
            self.assertIn("Acquire::Retries=3", script, job_name)
            self.assertIn("Acquire::http::Timeout=30", script, job_name)
            self.assertIn("Acquire::https::Timeout=30", script, job_name)
            self.assertIn("APT::Keep-Downloaded-Packages=true", script, job_name)
            self.assertIn('rm -rf "$apt_cache/partial" "$apt_cache/lock"', script, job_name)
            self.assertNotIn("chmod -R", script, job_name)
            self.assertIn("-name '*.deb' -exec chown", script, job_name)
            self.assertIn("ffmpeg_cache_hit=", script, job_name)
            self.assertIn("ffmpeg_deb_count=", script, job_name)
            self.assertIn("ffmpeg_deb_bytes=", script, job_name)
            self.assertIn("ffmpeg_install_seconds=", script, job_name)
            self.assertIn("ffmpeg -version", script, job_name)
            self.assertIn("ffprobe -version", script, job_name)

    def test_windows_ffmpeg_steps_have_timeout_guard(self) -> None:
        jobs = _load_ci()["jobs"]
        for job_name in ("go", "mcp-acceptance"):
            win_step = _step_by_name(jobs[job_name], "Install FFmpeg for media validation on Windows")
            self.assertEqual(win_step.get("timeout-minutes"), 5, job_name)


if __name__ == "__main__":
    unittest.main()
