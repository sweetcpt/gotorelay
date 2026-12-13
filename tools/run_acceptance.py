#!/usr/bin/env python3
"""Unified local and GitHub Actions acceptance runner for GotoRelay."""

from __future__ import annotations

import argparse
from dataclasses import dataclass, asdict
from datetime import datetime, timezone
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import stat
import subprocess
import sys
import tarfile
import tempfile
import time
import traceback
from typing import Callable

sys.path.insert(0, str(Path(__file__).resolve().parent))
from security_scan import redact_text


ROOT = Path(__file__).resolve().parents[1]
ALL_SUITES = (
    "go",
    "data",
    "docker",
    "go-race",
    "python",
    "sqlite",
    "pipeline",
    "webui",
    "mcp",
    "release",
    "security",
)
RACE_PACKAGES = ("./...",)
PYTHON_COMPONENTS = (
    "tools",
    "services/monitor",
    "services/showroom",
    "services/streamlink",
    "apps/gotobot/tools",
    "apps/gotobot/tools/publisher_auth",
    "deploy",
)
UNITTEST_RAN_RE = re.compile(r"Ran (\d+) tests? in ")


@dataclass
class StepRecord:
    suite: str
    name: str
    status: str  # PASS, FAIL, NOT_RUN
    exit_code: int | None
    duration_seconds: float
    command: str
    detail: str = ""
    tests_executed: int | None = None
    failure_log: str | None = None


@dataclass
class SkippedItem:
    suite: str
    item: str
    reason: str


def _npm_exe() -> str:
    return shutil.which("npm.cmd") or shutil.which("npm") or "npm"


def _npx_exe() -> str:
    return shutil.which("npx.cmd") or shutil.which("npx") or "npx"


def _format_cmd(cmd: list[str]) -> str:
    return " ".join(str(x) for x in cmd)


def _truncate_output(text: str, max_chars: int = 40000) -> str:
    if len(text) <= max_chars:
        return text
    head = text[:12000]
    tail = text[-24000:]
    return f"{head}\n\n... [truncated {len(text) - len(head) - len(tail)} chars] ...\n\n{tail}"


def _parse_go_test_json(stdout: str) -> tuple[int, int, list[str]]:
    ran = 0
    failed = 0
    packages: list[str] = []
    seen_pkgs: set[str] = set()
    summary_lines: list[str] = []
    for raw in stdout.splitlines():
        line = raw.strip()
        if not line.startswith("{"):
            if line:
                summary_lines.append(line)
            continue
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            summary_lines.append(line)
            continue
        action = event.get("Action")
        pkg = event.get("Package", "")
        test = event.get("Test", "")
        if action == "run" and test:
            ran += 1
        elif action == "fail" and test:
            failed += 1
        if action in {"pass", "fail", "skip"} and not test and pkg and pkg not in seen_pkgs:
            seen_pkgs.add(pkg)
            packages.append(pkg)
        if action == "output" and event.get("Output"):
            out = event["Output"].rstrip("\r\n")
            if out and (failed > 0 or action == "fail" or "FAIL" in out):
                summary_lines.append(out)
    return ran, failed, summary_lines


def _sha256_file(path: Path) -> str:
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def _verify_sha256_manifest(release_dir: Path) -> int:
    manifest = release_dir / "SHA256SUMS"
    if not manifest.is_file():
        raise RuntimeError(f"missing SHA256SUMS in {release_dir}")
    entries = 0
    for line in manifest.read_text(encoding="ascii").splitlines():
        digest, rel = line.split("  ", 1)
        target = release_dir.joinpath(*rel.split("/"))
        actual = hashlib.sha256(target.read_bytes()).hexdigest()
        if actual != digest:
            raise RuntimeError(f"SHA256 mismatch for {rel}: got {actual}, want {digest}")
        entries += 1
    if entries == 0:
        raise RuntimeError("empty SHA256SUMS")
    return entries


def _resolve_executable(exe: str) -> str:
    """Resolve Scoop .shim wrappers on Windows so we own the child PID directly."""
    path = Path(exe)
    shim = path.with_suffix(".shim")
    if os.name == "nt" and shim.is_file():
        for line in shim.read_text(encoding="utf-8", errors="replace").splitlines():
            if line.strip().lower().startswith("path"):
                _, _, rhs = line.partition("=")
                candidate = rhs.strip().strip('"').strip("'")
                if candidate and Path(candidate).is_file():
                    return candidate
    return exe


class AcceptanceRunner:
    def __init__(self, repo: Path, report_dir: Path, args: argparse.Namespace) -> None:
        self.repo = repo.resolve(strict=True)
        self.report_dir = report_dir.resolve()
        self.args = args
        self.steps: list[StepRecord] = []
        self.skipped_items: list[SkippedItem] = []
        self.scratch = Path(tempfile.mkdtemp(prefix="gotorelay-accept-")).resolve()
        self.base_env = os.environ.copy()
        self.base_env.update({
            "TMP": str(self.scratch),
            "TEMP": str(self.scratch),
            "TMPDIR": str(self.scratch),
            "PYTHONUTF8": "1",
            "TGBOT_TEST_PYTHON": sys.executable,
        })
        self.failures_dir = self.report_dir / "failures"

    def _git_metadata(self) -> dict[str, object]:
        sha = "unknown"
        branch = "unknown"
        dirty: bool | None = None
        try:
            sha = subprocess.check_output(
                ["git", "rev-parse", "HEAD"], cwd=self.repo, text=True, stderr=subprocess.DEVNULL
            ).strip()
            branch = subprocess.check_output(
                ["git", "rev-parse", "--abbrev-ref", "HEAD"], cwd=self.repo, text=True, stderr=subprocess.DEVNULL
            ).strip()
            dirty = bool(
                subprocess.check_output(
                    ["git", "status", "--porcelain=v1", "--untracked-files=all"],
                    cwd=self.repo,
                    text=True,
                    stderr=subprocess.DEVNULL,
                ).strip()
            )
        except (OSError, subprocess.CalledProcessError):
            pass
        return {"git_sha": sha, "git_branch": branch, "git_dirty": dirty}

    def cleanup(self) -> None:
        def _clear_readonly(func, path, _exc_info):
            try:
                os.chmod(path, stat.S_IWRITE)
                func(path)
            except OSError:
                pass

        shutil.rmtree(self.scratch, onerror=_clear_readonly)

    def _run_cmd(
        self,
        suite: str,
        name: str,
        cmd: list[str],
        *,
        cwd: Path | None = None,
        env: dict[str, str] | None = None,
        timeout: int = 600,
        go_json: bool = False,
        expect_unittest: bool = False,
        expect_text: str | None = None,
    ) -> StepRecord:
        started = time.monotonic()
        effective_timeout = int(timeout * self.args.timeout_scale)
        run_env = self.base_env if env is None else env
        print(f"[{suite}:{name}] + {_format_cmd(cmd)}", flush=True)
        try:
            proc = subprocess.run(
                [str(x) for x in cmd],
                cwd=cwd or self.repo,
                env=run_env,
                capture_output=True,
                text=True,
                encoding="utf-8",
                errors="replace",
                timeout=effective_timeout,
                check=False,
            )
            elapsed = time.monotonic() - started
            combined = (proc.stdout or "") + ("\n" + proc.stderr if proc.stderr else "")
            tests_executed: int | None = None
            status = "PASS" if proc.returncode == 0 else "FAIL"
            detail = f"exit={proc.returncode}"

            if go_json:
                ran, failed, summary_lines = _parse_go_test_json(proc.stdout or "")
                tests_executed = ran
                if proc.returncode == 0 and ran == 0:
                    status = "FAIL"
                    detail = "zero Go tests were discovered/executed"
                elif proc.returncode != 0 or failed > 0:
                    status = "FAIL"
                    detail = f"exit={proc.returncode} ran={ran} failed={failed}"
                else:
                    detail = f"ran={ran} tests"
                if proc.stderr:
                    summary_lines.append(proc.stderr.strip())
                combined = "\n".join(summary_lines) if summary_lines else combined
            elif expect_unittest:
                counts = [int(m.group(1)) for m in UNITTEST_RAN_RE.finditer(combined)]
                tests_executed = sum(counts)
                if proc.returncode == 0 and tests_executed == 0:
                    status = "FAIL"
                    detail = "zero unittest cases were discovered/executed"
                elif proc.returncode == 0:
                    detail = f"ran={tests_executed} tests"
            elif expect_text and proc.returncode == 0 and expect_text not in combined:
                status = "FAIL"
                detail = f"expected output marker {expect_text!r} not observed"

            failure_log = None
            if status == "FAIL":
                failure_log = self._archive_failure(suite, name, cmd, combined)
                print(f"[{suite}:{name}] FAIL ({detail}) in {elapsed:.2f}s -> {failure_log}", flush=True)
            else:
                print(f"[{suite}:{name}] PASS ({detail}) in {elapsed:.2f}s", flush=True)

            rec = StepRecord(
                suite=suite,
                name=name,
                status=status,
                exit_code=proc.returncode,
                duration_seconds=round(elapsed, 3),
                command=_format_cmd(cmd),
                detail=detail,
                tests_executed=tests_executed,
                failure_log=failure_log,
            )
        except subprocess.TimeoutExpired as exc:
            elapsed = time.monotonic() - started
            output = ((exc.stdout or "") if isinstance(exc.stdout, str) else "") + "\n" + ((exc.stderr or "") if isinstance(exc.stderr, str) else "")
            failure_log = self._archive_failure(suite, name, cmd, f"TIMEOUT after {effective_timeout}s\n{output}")
            rec = StepRecord(
                suite=suite,
                name=name,
                status="FAIL",
                exit_code=124,
                duration_seconds=round(elapsed, 3),
                command=_format_cmd(cmd),
                detail=f"timeout after {effective_timeout}s",
                failure_log=failure_log,
            )
            print(f"[{suite}:{name}] FAIL (timeout) -> {failure_log}", flush=True)
        self.steps.append(rec)
        return rec

    def _archive_failure(self, suite: str, name: str, cmd: list[str], raw_output: str) -> str:
        self.failures_dir.mkdir(parents=True, exist_ok=True)
        safe = re.sub(r"[^A-Za-z0-9_.-]+", "_", f"{suite}-{name}")
        path = self.failures_dir / f"{safe}.log"
        sanitized = redact_text(_truncate_output(raw_output))
        path.write_text(
            f"command: {_format_cmd(cmd)}\n\n{sanitized}\n",
            encoding="utf-8",
            errors="replace",
        )
        return str(path)

    def _record_failure(self, suite: str, name: str, detail: str, cmd: str = "", exit_code: int = 1) -> StepRecord:
        failure_log = self._archive_failure(suite, name, [cmd or name], detail)
        rec = StepRecord(
            suite=suite,
            name=name,
            status="FAIL",
            exit_code=exit_code,
            duration_seconds=0.0,
            command=cmd or name,
            detail=redact_text(detail),
            failure_log=failure_log,
        )
        self.steps.append(rec)
        print(f"[{suite}:{name}] FAIL ({rec.detail})", flush=True)
        return rec

    def suite_go(self) -> bool:
        steps = [
            self._run_cmd("go", "gotobot-mod-verify", ["go", "-C", "apps/gotobot", "mod", "verify"]),
            self._run_cmd("go", "mcp-mod-verify", ["go", "-C", "apps/mcp", "mod", "verify"]),
            self._run_cmd("go", "gotobot-test", ["go", "-C", "apps/gotobot", "test", "-mod=readonly", "-json", "./...", "-count=1"], timeout=900, go_json=True),
            self._run_cmd("go", "gotobot-vet", ["go", "-C", "apps/gotobot", "vet", "-mod=readonly", "./..."]),
            self._run_cmd("go", "mcp-test", ["go", "-C", "apps/mcp", "test", "-mod=readonly", "-json", "./...", "-count=1"], go_json=True),
            self._run_cmd("go", "mcp-vet", ["go", "-C", "apps/mcp", "vet", "-mod=readonly", "./..."]),
            self._run_cmd("go", "mcp-poc-test", ["go", "-C", "apps/mcp/poc", "test", "-mod=readonly", "-json", "./...", "-count=1"], go_json=True),
        ]
        return all(s.status == "PASS" for s in steps)

    def suite_data(self) -> bool:
        suffix = ".exe" if os.name == "nt" else ""
        with tempfile.TemporaryDirectory(prefix="gotorelay-data-suite-") as scratch:
            tool = Path(scratch) / f"gotorelay-data{suffix}"
            build = self._run_cmd(
                "data",
                "gotorelay-data-build",
                ["go", "-C", "apps/gotobot", "build", "-mod=readonly", "-o", str(tool), "./cmd/gotorelay-data"],
                timeout=300,
            )
            if build.status != "PASS":
                return False
            e2e = self._run_cmd(
                "data",
                "unified-directory-e2e",
                [sys.executable, "-B", "tools/data_directory_e2e.py", "--tool", str(tool)],
                timeout=300,
            )
            return e2e.status == "PASS"

    def suite_docker(self) -> bool:
        if not shutil.which("docker"):
            self._record_failure("docker", "docker-runtime", "Docker CLI is required")
            return False
        smoke = self._run_cmd(
            "docker", "container-lifecycle",
            ["bash", "deploy/docker/smoke.sh"],
            timeout=1000, expect_text="DOCKER ACCEPTANCE PASS",
        )
        return smoke.status == "PASS"

    def suite_go_race(self) -> bool:
        cc = subprocess.run(["go", "env", "CC"], capture_output=True, text=True, check=False).stdout.strip()
        if not cc or (not Path(cc).exists() and shutil.which(cc) is None):
            self._record_failure("go-race", "cgo-compiler", f"C compiler {cc!r} not found; cannot run -race")
            return False
        race_env = dict(self.base_env, CGO_ENABLED="1")
        s1 = self._run_cmd(
            "go-race",
            "gotobot-race",
            ["go", "-C", "apps/gotobot", "test", "-race", "-mod=readonly", "-json", *RACE_PACKAGES, "-count=1"],
            env=race_env,
            timeout=900,
            go_json=True,
        )
        s2 = self._run_cmd(
            "go-race",
            "mcp-race",
            ["go", "-C", "apps/mcp", "test", "-race", "-mod=readonly", "-json", "./...", "-count=1"],
            env=race_env,
            timeout=300,
            go_json=True,
        )
        return s1.status == "PASS" and s2.status == "PASS"

    def suite_python(self) -> bool:
        ok = True
        if self.args.require_pip_check:
            s = self._run_cmd("python", "pip-check", [sys.executable, "-m", "pip", "check"])
            ok = ok and s.status == "PASS"
        else:
            self.skipped_items.append(SkippedItem("python", "pip-check", "pip_check_not_requested"))
        for comp in PYTHON_COMPONENTS:
            s = self._run_cmd(
                "python",
                comp.replace("/", "-"),
                [sys.executable, "-B", "tools/run_python_tests.py", comp],
                expect_unittest=True,
            )
            ok = ok and s.status == "PASS"
        showroom_env = dict(self.base_env, PYTHONPATH=os.pathsep.join([".", "upstream"]))
        if os.name == "posix" or self.args.require_showroom_imports:
            s_imp = self._run_cmd(
                "python",
                "showroom-imports",
                [sys.executable, "-B", "-c", "import legacy_upload_fixture"],
                cwd=self.repo / "services/showroom",
                env=showroom_env,
            )
        else:
            s_imp = self._run_cmd(
                "python",
                "showroom-imports-windows-compile",
                [sys.executable, "-B", "-c", "import ast, pathlib; ast.parse(pathlib.Path('legacy_upload_fixture.py').read_text(encoding='utf-8'))"],
                cwd=self.repo / "services/showroom",
                env=showroom_env,
            )
            self.skipped_items.append(
                SkippedItem("python", "showroom-upload_and_clean-runtime-import", "windows_fcntl_requires_linux_compile_verified_instead")
            )
        ok = ok and s_imp.status == "PASS"
        bwrap_exe = self.args.bwrap_exe or (shutil.which("bwrap") if os.name != "nt" else None)
        if self.args.require_bwrap or bwrap_exe:
            if not bwrap_exe:
                self._record_failure("python", "scoped-media-bwrap", "bubblewrap (bwrap) required but not found")
                return False
            bwrap_python = self.args.bwrap_python or sys.executable
            s_bw = self._run_cmd(
                "python",
                "scoped-media-kernel",
                [bwrap_python, "-B", "services/monitor/scoped_media_kernel_test.py", "--bwrap", bwrap_exe],
            )
            ok = ok and s_bw.status == "PASS"
        else:
            self.skipped_items.append(
                SkippedItem("python", "scoped-media-kernel", "bwrap_not_available_or_not_requested")
            )
        return ok

    def suite_sqlite(self) -> bool:
        step = self._run_cmd(
            "sqlite",
            "sqlite-runtime-integration",
            ["go", "-C", "apps/gotobot", "test", "-mod=readonly", "-json",
             "./internal/scheduler/taskqueue", "./internal/store", "./internal/server/acceptance", "-count=1"],
            timeout=300,
            go_json=True,
        )
        return step.status == "PASS"

    def suite_pipeline(self) -> bool:
        s_go = self._run_cmd(
            "pipeline",
            "go-end-to-end",
            ["go", "-C", "apps/gotobot", "test", "-mod=readonly", "-json", "./internal/server/acceptance", "-count=1"],
            go_json=True,
        )
        ok = s_go.status == "PASS"
        python_chains = [
            (
                "services/showroom",
                "showroom-fullchain",
                [
                    "fullchain_showroom_p0_test.py",
                    "fullchain_recording_admission_test.py",
                    "test_gotobot_openlist.py",
                    "test_gotobot_bilibili.py",
                ],
            ),
            ("services/streamlink", "streamlink-integrity", ["test_delivery_integrity.py"]),
            ("services/monitor", "monitor-control-pool", ["test_monitor_control.py", "test_instagram_pool.py"]),
        ]
        for rel_dir, name, modules in python_chains:
            s = self._run_cmd(
                "pipeline",
                name,
                [sys.executable, "-B", "-m", "unittest", "-v", *modules],
                cwd=self.repo / rel_dir,
                expect_unittest=True,
            )
            ok = ok and s.status == "PASS"
        return ok

    def suite_webui(self) -> bool:
        ui_env = dict(self.base_env)
        pw_mod = self.args.playwright_dir or ui_env.get("PLAYWRIGHT_MODULE")
        if not pw_mod and self.args.install_playwright_js:
            pw_root = self.scratch / "pw-js"
            pw_root.mkdir(parents=True, exist_ok=True)
            s_inst = self._run_cmd(
                "webui",
                "install-playwright-js",
                [_npm_exe(), "install", "--prefix", str(pw_root), "--no-save", "--package-lock=false", "--ignore-scripts", "playwright@1.60.0"],
            )
            if s_inst.status != "PASS":
                return False
            pw_mod = str(pw_root / "node_modules/playwright")
        if pw_mod:
            ui_env["PLAYWRIGHT_MODULE"] = str(pw_mod)
        elif self.args.require_playwright:
            self._record_failure("webui", "playwright-module", "PLAYWRIGHT_MODULE is not set and --install-playwright-js not passed")
            return False
        s_ui = self._run_cmd(
            "webui",
            "playwright-smoke-all",
            [sys.executable, "-B", "apps/gotobot/tools/smoke_delivery_platform_ui.py", "--all"],
            env=ui_env,
            expect_text='"status": "PASS"',
        )
        s_wb = self._run_cmd(
            "webui",
            "execution-workbench-smoke",
            [sys.executable, "-B", "apps/gotobot/tools/smoke_execution_workbench.py"],
            env=ui_env,
            expect_text="PASS: execution workbench",
        )
        s_parity = self._run_cmd(
            "webui",
            "frontend-parity-smoke",
            [sys.executable, "-B", "apps/gotobot/tools/smoke_frontend_parity.py"],
            env=ui_env,
            expect_text="PASS: 84 route/viewport checks",
        )
        s_skins = self._run_cmd(
            "webui",
            "ui-skins-smoke",
            [sys.executable, "-B", "apps/gotobot/tools/smoke_ui_skins.py"],
            env=ui_env,
            expect_text='"status": "PASS"',
        )
        return s_ui.status == "PASS" and s_wb.status == "PASS" and s_parity.status == "PASS" and s_skins.status == "PASS"

    def suite_mcp(self) -> bool:
        s_acc = self._run_cmd(
            "mcp",
            "chatgpt-acceptance",
            [sys.executable, "-B", "integrations/chatgpt/tests/acceptance.py"],
            timeout=900,
            expect_text="ACCEPTANCE PASS",
        )
        ok = s_acc.status == "PASS"
        oauth_dir = self.repo / "integrations/chatgpt/oauth-gateway"
        validator_py = self.base_env.get("MCP_VALIDATOR_PYTHON", sys.executable)
        s_pkg = self._run_cmd(
            "mcp",
            "oauth-package-remote",
            [validator_py, "-B", "test_package_remote.py"],
            cwd=oauth_dir,
            expect_unittest=True,
        )
        ok = ok and s_pkg.status == "PASS"
        if self.args.with_oauth_gateway_npm or (oauth_dir / "node_modules").is_dir():
            npm = _npm_exe()
            work_oauth_dir = oauth_dir
            if self.args.with_oauth_gateway_npm and not (oauth_dir / "node_modules").is_dir():
                work_oauth_dir = self.scratch / "oauth-gateway"
                shutil.copytree(oauth_dir, work_oauth_dir, ignore=shutil.ignore_patterns("node_modules", "dist"))
                # worker.js imports ../workflows/*.json; copy sibling workflows/ into scratch
                workflows_src = oauth_dir.parent / "workflows"
                if workflows_src.is_dir():
                    shutil.copytree(workflows_src, work_oauth_dir.parent / "workflows")
                s_ci = self._run_cmd("mcp", "oauth-npm-ci", [npm, "ci"], cwd=work_oauth_dir)
                ok = ok and s_ci.status == "PASS"
                if s_ci.status != "PASS":
                    return False  # cannot build/test without node_modules
            s_build = self._run_cmd("mcp", "oauth-build", [npm, "run", "build"], cwd=work_oauth_dir)
            s_test = self._run_cmd("mcp", "oauth-test", [npm, "test"], cwd=work_oauth_dir)
            ok = ok and s_build.status == "PASS" and s_test.status == "PASS"
            if self.args.audit:
                s_aud = self._run_cmd("mcp", "oauth-npm-audit", [npm, "audit", "--omit=dev", "--registry=https://registry.npmjs.org"], cwd=work_oauth_dir)
                ok = ok and s_aud.status == "PASS"
        else:
            self.skipped_items.append(
                SkippedItem("mcp", "oauth-gateway-npm", "oauth_gateway_npm_not_requested")
            )
        return ok

    def suite_release(self) -> bool:
        git_dirty = bool(
            subprocess.check_output(["git", "status", "--porcelain=v1", "--untracked-files=all"], cwd=self.repo, text=True).strip()
        )
        head = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=self.repo, text=True).strip()
        build_repo = self.repo
        if not git_dirty and (self.repo / ".git").is_file():
            # Go's VCS stamper skips git-worktree .git pointer files and walks up
            # to any parent checkout's .git directory. Clone clean HEAD into scratch
            # so Go stamps the worktree's exact commit cleanly.
            build_repo = self.scratch / "release-repo"
            subprocess.check_call(
                ["git", "clone", "--quiet", "--no-checkout", str(self.repo), str(build_repo)],
            )
            subprocess.check_call(["git", "-C", str(build_repo), "checkout", "--quiet", head])

        ok = True
        build_env = dict(self.base_env, GOOS="linux", GOARCH="amd64", CGO_ENABLED="0")
        rel_dir = self.scratch / "release-check"
        rel_dir.mkdir(parents=True, exist_ok=True)
        gotobot_bin = rel_dir / "gotobot"
        mcp_bin = rel_dir / "gotorelay-mcp"
        data_bin = rel_dir / "gotorelay-data"

        s1 = self._run_cmd(
            "release",
            "build-gotobot-linux-amd64",
            ["go", "-C", "apps/gotobot", "build", "-mod=readonly", "-trimpath", "-o", str(gotobot_bin), "./cmd/gotobot"],
            cwd=build_repo,
            env=build_env,
        )
        s2 = self._run_cmd(
            "release",
            "build-mcp-linux-amd64",
            ["go", "-C", "apps/mcp", "build", "-mod=readonly", "-trimpath", "-o", str(mcp_bin), "./cmd/gotorelay-mcp"],
            cwd=build_repo,
            env=build_env,
        )
        s_data = self._run_cmd(
            "release",
            "build-data-linux-amd64",
            ["go", "-C", "apps/gotobot", "build", "-mod=readonly", "-trimpath", "-o", str(data_bin), "./cmd/gotorelay-data"],
            cwd=build_repo,
            env=build_env,
        )
        ok = s1.status == "PASS" and s2.status == "PASS" and s_data.status == "PASS"

        # Always run offline release & maintenance test suites (which also cover dirty-tree staging/export/rollback).
        s_deploy = self._run_cmd(
            "release",
            "deploy-unittest-suite",
            [sys.executable, "-B", "tools/run_python_tests.py", "deploy"],
            expect_unittest=True,
        )
        ok = ok and s_deploy.status == "PASS"

        if git_dirty:
            if self.args.require_clean_export:
                self._record_failure("release", "clean-repo-export-gate", "working tree is dirty; cannot stage/export clean release payload")
                return False
            self.skipped_items.append(
                SkippedItem("release", "stage-real-repo-and-export", "dirty_worktree_covered_by_deploy_unittests")
            )
            print("[release:stage-real-repo] skipped real-HEAD staging because worktree has uncommitted changes (covered by deploy-unittest-suite); commit changes and re-run for clean-HEAD staging", flush=True)
            return ok

        if not ok:
            return False

        staged_dir = rel_dir / "staged"
        s_stage = self._run_cmd(
            "release",
            "stage-release",
            [
                sys.executable, "-B", "deploy/stage_release.py",
                "--gotobot-binary", str(gotobot_bin),
                "--mcp-binary", str(mcp_bin),
                "--data-binary", str(data_bin),
                "--output", str(staged_dir),
                "--repo", str(build_repo),
            ],
        )
        s_verify = self._run_cmd(
            "release",
            "verify-release",
            [sys.executable, "-B", "deploy/verify_release.py", str(staged_dir), "--expected-commit", head, "--require-data"],
            expect_text="verified release",
        )
        ok = s_stage.status == "PASS" and s_verify.status == "PASS"
        if not ok:
            return False

        def binary_modes(entry: tarfile.TarInfo) -> tarfile.TarInfo:
            if entry.isfile() and entry.name.startswith("release/go/"):
                entry.mode = 0o755
            return entry

        try:
            count = _verify_sha256_manifest(staged_dir)
            archive_path = rel_dir / "gotorelay-check-linux-amd64.tar.gz"
            with tarfile.open(archive_path, "w:gz") as tf:
                tf.add(staged_dir, arcname="release", filter=binary_modes)
            archive_sha = _sha256_file(archive_path)
            extracted_parent = rel_dir / "extracted"
            extracted_parent.mkdir()
            with tarfile.open(archive_path, "r:gz") as tf:
                tf.extractall(extracted_parent)
            if _sha256_file(archive_path) != archive_sha:
                raise RuntimeError("archive SHA-256 changed")
            self.steps.append(
                StepRecord("release", "archive-sha256-roundtrip", "PASS", 0, 0.0, "python tarfile+sha256", f"verified {count} files and archive sha256={archive_sha[:12]}...")
            )
        except Exception as exc:
            self._record_failure("release", "archive-sha256-roundtrip", str(exc))
            return False

        s_ver_ext = self._run_cmd(
            "release",
            "verify-extracted-archive",
            [sys.executable, "-B", "deploy/verify_release.py", str(extracted_parent / "release"), "--expected-commit", head, "--require-data"],
            expect_text="verified release",
        )
        ok = ok and s_ver_ext.status == "PASS"

        # Disposable host upgrade & rollback rehearsal preserving config, ledger (uncertain), and media.
        disposable = rel_dir / "disposable-host"
        disposable.mkdir()
        (disposable / ".gotorelay-disposable").write_text("acceptance\n", encoding="utf-8")
        old_bin = disposable / "opt/gotorelay/gotobot"
        old_bin.parent.mkdir(parents=True, exist_ok=True)
        old_bin.write_bytes(b"prior-gotobot-binary")
        old_hash = hashlib.sha256(old_bin.read_bytes()).hexdigest()
        prior_data = old_bin.with_name("gotorelay-data")
        prior_data.write_bytes(b"prior-gotorelay-data-binary")
        cfg_file = disposable / "opt/gotorelay/config.yaml"
        cfg_file.write_text("api_listen: 127.0.0.1:8765\n", encoding="utf-8")
        ledger_file = disposable / "opt/gotorelay/state/task-ledger.json"
        ledger_file.parent.mkdir(parents=True, exist_ok=True)
        ledger_payload = '{"u1":{"status":"failed","deliveries":[{"status":"uncertain"}]}}\n'
        ledger_file.write_text(ledger_payload, encoding="utf-8")
        media_file = disposable / "var/lib/gotobot/retained.mp4"
        media_file.parent.mkdir(parents=True, exist_ok=True)
        media_file.write_bytes(b"retained-media")

        s_plan = self._run_cmd(
            "release",
            "rehearse-dry-run",
            [sys.executable, "-B", "deploy/rehearse_deploy.py", "--release", str(staged_dir), "--root", str(disposable)],
            expect_text="DRY-RUN",
        )
        s_rb = self._run_cmd(
            "release",
            "rehearse-injected-failure-rollback",
            [
                sys.executable, "-B", "-c",
                "import subprocess, sys; r = subprocess.run([sys.executable, '-B', 'deploy/rehearse_deploy.py', '--release', sys.argv[1], '--root', sys.argv[2], '--execute-disposable', '--inject-failure'], capture_output=True, text=True); print(r.stdout + r.stderr); sys.exit(0 if (r.returncode != 0 and 'ROLLBACK PASS' in r.stdout) else 1)",
                str(staged_dir), str(disposable),
            ],
            expect_text="ROLLBACK PASS",
        )
        if hashlib.sha256(old_bin.read_bytes()).hexdigest() != old_hash:
            self._record_failure("release", "rollback-state-check", "binary was not restored to prior hash")
            return False
        if prior_data.read_bytes() != b"prior-gotorelay-data-binary":
            self._record_failure("release", "rollback-data-binary", "data utility was not restored")
            return False
        if cfg_file.read_text(encoding="utf-8") != "api_listen: 127.0.0.1:8765\n" or ledger_file.read_text(encoding="utf-8") != ledger_payload or media_file.read_bytes() != b"retained-media":
            self._record_failure("release", "rollback-state-check", "config, ledger, or retained media was altered during rollback")
            return False
        s_inst = self._run_cmd(
            "release",
            "rehearse-upgrade-apply",
            [sys.executable, "-B", "deploy/rehearse_deploy.py", "--release", str(staged_dir), "--root", str(disposable), "--execute-disposable"],
            expect_text="REHEARSAL PASS",
        )
        ok = ok and s_plan.status == "PASS" and s_rb.status == "PASS" and s_inst.status == "PASS"
        if not prior_data.is_file() or _sha256_file(prior_data) != _sha256_file(staged_dir / "go/gotorelay-data"):
            self._record_failure("release", "upgrade-data-binary", "data utility was not installed")
            ok = False

        # Public export + preflight rehearsal on clean HEAD.
        exported_dir = rel_dir / "public-export"
        s_exp = self._run_cmd(
            "release",
            "export-public",
            [sys.executable, "-B", "deploy/export_public.py", "--source", str(self.repo), "--output", str(exported_dir)],
            expect_text="export=",
        )
        s_pre = self._run_cmd(
            "release",
            "preflight-public",
            [sys.executable, "-B", "deploy/preflight_public.py", str(exported_dir)],
            expect_text="public preflight PASS",
        )
        ok = ok and s_exp.status == "PASS" and s_pre.status == "PASS"
        if ok and self.args.release_output:
            destination = self.args.release_output.resolve()
            if destination.is_relative_to(self.repo):
                self._record_failure("release", "retain-artifact", "archive destination must be outside the worktree")
                return False
            destination.parent.mkdir(parents=True, exist_ok=True)
            with destination.open("xb") as artifact:
                try:
                    with archive_path.open("rb") as source:
                        shutil.copyfileobj(source, artifact)
                except OSError:
                    artifact.close()
                    destination.unlink()
                    raise
            if _sha256_file(destination) != archive_sha:
                destination.unlink()
                self._record_failure("release", "retain-artifact", "retained archive checksum mismatch")
                return False
            self.steps.append(StepRecord("release", "retain-artifact", "PASS", 0, 0, "copy verified archive",
                                         f"{destination.name} sha256={archive_sha}"))
        return ok

    def suite_security(self) -> bool:
        cmd = [sys.executable, "-B", "tools/security_scan.py"]
        if self.args.require_actionlint:
            cmd.append("--require-actionlint")
        if self.args.require_gitleaks:
            cmd.append("--require-gitleaks")
        if self.args.skip_gitleaks:
            cmd.append("--skip-gitleaks")
        if self.args.audit:
            cmd.append("--audit")
        if self.args.require_public_export:
            cmd.append("--require-public-export")
        s = self._run_cmd("security", "security-scan", cmd, timeout=900)
        return s.status == "PASS"

    def run(self, suites: list[str]) -> int:
        git_meta = self._git_metadata()
        dispatch: dict[str, Callable[[], bool]] = {
            "go": self.suite_go,
            "data": self.suite_data,
            "docker": self.suite_docker,
            "go-race": self.suite_go_race,
            "python": self.suite_python,
            "sqlite": self.suite_sqlite,
            "pipeline": self.suite_pipeline,
            "webui": self.suite_webui,
            "mcp": self.suite_mcp,
            "release": self.suite_release,
            "security": self.suite_security,
        }
        suite_status: dict[str, str] = {s: "NOT_RUN" for s in ALL_SUITES}
        for s in ALL_SUITES:
            if s not in suites:
                self.skipped_items.append(SkippedItem(s, s, "not_selected"))

        overall_ok = False
        exit_code = 1
        active_suite: str | None = None
        try:
            all_passed = True
            for index, suite in enumerate(suites):
                active_suite = suite
                passed = dispatch[suite]()
                suite_status[suite] = "PASS" if passed else "FAIL"
                if not passed:
                    all_passed = False
                active_suite = None
            if all_passed and self.steps and all(step.status == "PASS" for step in self.steps):
                overall_ok = True
                exit_code = 0
            else:
                overall_ok = False
                exit_code = 1
        except BaseException as exc:
            overall_ok = False
            if isinstance(exc, KeyboardInterrupt):
                exit_code = 130
            elif isinstance(exc, SystemExit):
                exit_code = exc.code if isinstance(exc.code, int) and exc.code != 0 else 1
            else:
                exit_code = 1
            failed_suite = active_suite or "runner"
            if active_suite:
                suite_status[active_suite] = "FAIL"
                active_idx = suites.index(active_suite)
                for remaining in suites[active_idx + 1:]:
                    self.skipped_items.append(
                        SkippedItem(remaining, remaining, f"aborted_due_to_exception:{type(exc).__name__}")
                    )
            tb = traceback.format_exc()
            self._record_failure(
                failed_suite,
                "runner-exception",
                f"unhandled {type(exc).__name__}: {exc}\n{tb}",
                cmd="AcceptanceRunner.run",
                exit_code=exit_code,
            )
        finally:
            if self._git_metadata() != git_meta:
                self._record_failure("runner", "source-baseline", "Git HEAD, branch or dirty status changed during acceptance")
            verified_ok = (
                overall_ok
                and exit_code == 0
                and bool(self.steps)
                and all(step.status == "PASS" for step in self.steps)
            )
            if not verified_ok and exit_code == 0:
                exit_code = 1
            self.write_reports(suite_status, verified_ok, exit_code, git_meta)
            self.cleanup()
        return exit_code

    def write_reports(self, suite_status: dict[str, str], overall_ok: bool, exit_code: int, git_meta: dict[str, object]) -> None:
        self.report_dir.mkdir(parents=True, exist_ok=True)
        executed = [asdict(s) for s in self.steps]
        skipped = [asdict(item) for item in self.skipped_items]
        summary = {
            "schema_version": 2,
            "generated_at": datetime.now(timezone.utc).isoformat(),
            **git_meta,
            "overall_status": "PASS" if overall_ok else "FAIL",
            "exit_code": exit_code,
            "suite_status": suite_status,
            "executed_items": executed,
            "skipped_items": skipped,
            "steps": executed,
        }
        (self.report_dir / "summary.json").write_text(
            json.dumps(summary, indent=2, ensure_ascii=False) + "\n",
            encoding="utf-8",
        )
        lines = [
            f"# GotoRelay Acceptance Report ({summary['overall_status']})",
            "",
            f"- Generated: `{summary['generated_at']}`",
            f"- Git SHA: `{git_meta['git_sha']}` (branch `{git_meta['git_branch']}`, dirty=`{git_meta['git_dirty']}`)",
            f"- Exit Code: `{exit_code}`",
            "",
            "| Suite | Status |",
            "| --- | --- |",
        ]
        for s_name in ALL_SUITES:
            lines.append(f"| `{s_name}` | `{suite_status[s_name]}` |")
        lines.extend([
            "",
            "## Executed Items",
            "",
            "| Suite | Step | Status | Exit Code | Duration (s) | Tests | Detail |",
            "| --- | --- | --- | ---: | ---: | ---: | --- |",
        ])
        for step in self.steps:
            tests_col = str(step.tests_executed) if step.tests_executed is not None else "-"
            code_col = str(step.exit_code) if step.exit_code is not None else "-"
            lines.append(
                f"| `{step.suite}` | `{step.name}` | `{step.status}` | {code_col} | {step.duration_seconds:.2f} | {tests_col} | {redact_text(step.detail)} |"
            )
        lines.extend([
            "",
            "## Skipped Items",
            "",
            "| Suite | Item | Reason |",
            "| --- | --- | --- |",
        ])
        if self.skipped_items:
            for item in self.skipped_items:
                lines.append(f"| `{item.suite}` | `{item.item}` | `{item.reason}` |")
        else:
            lines.append("| `-` | `-` | `none` |")
        (self.report_dir / "summary.md").write_text("\n".join(lines) + "\n", encoding="utf-8")
        print(f"Sanitized report written to {self.report_dir}", flush=True)


def parse_suites(raw_suites: list[str], excluded: list[str]) -> list[str]:
    selected: list[str] = []
    for item in raw_suites or ["all"]:
        for part in item.split(","):
            name = part.strip()
            if not name:
                continue
            if name == "all":
                for s in ALL_SUITES:
                    if s not in selected:
                        selected.append(s)
            elif name in ALL_SUITES:
                if name not in selected:
                    selected.append(name)
            else:
                raise argparse.ArgumentTypeError(f"unknown suite {name!r}; choose from {', '.join(ALL_SUITES)}, all")
    exclude_set = {p.strip() for item in excluded for p in item.split(",") if p.strip()}
    unknown_exc = exclude_set - set(ALL_SUITES)
    if unknown_exc:
        raise argparse.ArgumentTypeError(f"unknown excluded suite(s): {', '.join(sorted(unknown_exc))}")
    return [s for s in selected if s not in exclude_set]


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repo", type=Path, default=ROOT)
    parser.add_argument("--suite", action="append", default=[], help=f"suites to run ({', '.join(ALL_SUITES)}, all)")
    parser.add_argument("--exclude", action="append", default=[], help="suites to exclude")
    parser.add_argument("--list", action="store_true", help="list available suites and exit")
    parser.add_argument("--report-dir", type=Path, help="external directory for sanitized report and failure logs")
    parser.add_argument("--timeout-scale", type=float, default=1.0)
    parser.add_argument("--require-pip-check", action="store_true")
    parser.add_argument("--require-showroom-imports", action="store_true")
    parser.add_argument("--require-bwrap", action="store_true")
    parser.add_argument("--bwrap-exe", help="path to bubblewrap executable")
    parser.add_argument("--bwrap-python", help="python executable inside scoped-media venv")
    parser.add_argument("--require-playwright", action="store_true")
    parser.add_argument("--playwright-dir", type=Path, help="path to JS playwright module directory")
    parser.add_argument("--install-playwright-js", action="store_true")
    parser.add_argument("--with-oauth-gateway-npm", action="store_true")
    parser.add_argument("--require-actionlint", action="store_true")
    parser.add_argument("--require-gitleaks", action="store_true")
    parser.add_argument("--skip-gitleaks", action="store_true")
    parser.add_argument("--audit", action="store_true")
    parser.add_argument("--require-public-export", action="store_true")
    parser.add_argument("--require-clean-export", action="store_true")
    parser.add_argument("--release-output", type=Path, help="new path for the verified release archive")
    return parser


def main(argv: list[str] | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)

    if args.list:
        for s in ALL_SUITES:
            print(s)
        return 0

    try:
        suites = parse_suites(args.suite, args.exclude)
    except argparse.ArgumentTypeError as exc:
        parser.error(str(exc))
    if not suites:
        parser.error("no suites selected")

    default_report = Path(tempfile.gettempdir()) / "gotorelay-acceptance-reports" / f"run-{int(time.time())}-{os.getpid()}"
    report_dir = args.report_dir or default_report
    runner = AcceptanceRunner(args.repo, report_dir, args)
    return runner.run(suites)


if __name__ == "__main__":
    raise SystemExit(main())
