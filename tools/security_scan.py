#!/usr/bin/env python3
"""Repository security hygiene, sensitive-file, history-guard, and workflow scanner."""

from __future__ import annotations

import argparse
from dataclasses import dataclass, asdict
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tomllib
from typing import Iterable


ROOT = Path(__file__).resolve().parents[1]

BANNED_PATH_SEGMENTS = {
    ".codex-live-work",
    "_archive",
    "_backup",
    "artifacts",
    "runtime-state",
    "recordings",
    "videos",
}

BANNED_SUFFIXES = {
    ".db",
    ".sqlite",
    ".sqlite3",
    ".pem",
    ".p12",
    ".pfx",
    ".key",
    ".session",
    ".cookies",
    ".tar",
    ".gz",
    ".zip",
}

BANNED_FILENAMES = {
    ".env",
    "cookies.json",
    "cookie.json",
    "task-ledger.json",
    "transfer-priorities.json",
    "instagram-pool.json",
    "seen.json",
    "seen_urls.json",
    "openlist.token",
    "token.json",
    "session.json",
}

CONFIG_ALLOW_PREFIXES = (
    "configs/examples/",
)

CONFIG_FILENAMES = {"config.yaml", "config.yml", "config.json"}

# Narrowly scoped synthetic fixtures matching .gitleaks.toml and documented test fixtures.
TOKEN_FIXTURE_ALLOWLIST: dict[str, set[str]] = {
    ".gitleaks.toml": {"fixture-key-0123456789abcdef-0123456789abcdef", "diagnostic-op-fixture-0001"},
    "apps/gotobot/internal/server/ops/mcp_python_control_test.go": {"fixture-key-0123456789abcdef-0123456789abcdef"},
    "apps/mcp/internal/tools/real_diagnostic_e2e_test.go": {"diagnostic-op-fixture-0001"},
}

TELEGRAM_BOT_TOKEN_RE = re.compile(r"(?:^|[^0-9])([0-9]{6,14}:[A-Za-z0-9_-]{30,64})")
PRIVATE_KEY_HEADER_RE = re.compile(r"-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----")
SECRET_ASSIGNMENT_RE = re.compile(
    r"""(?ix)
    \b(
        api_hash|api_token|mcp_token|mcp_read_key|mcp_write_token|mcp_approval_token|
        python_monitor_control_hmac_key|ops_password_hash|ops_password_sha256
    )\s*:\s*["']?([A-Za-z0-9+/_.:$=-]{16,})["']?
    """
)
HARDCODED_SENSITIVE_PATH_RE = re.compile(
    r"""(?i)(?:/home/[^/\s"']+/[^\s"']*?(?:cookie|token|secret)|[A-Z]:\\Users\\[^\\\s"']+\\[^\s"']*?(?:cookie|token|secret|\.session|\.db))"""
)

WORKFLOW_SHA_USES_RE = re.compile(r"^\s*-?\s*uses:\s*([^\s#]+)")
ACTION_PINNED_RE = re.compile(r"^[^@]+@[0-9a-f]{40}$")
TEST_EXIT_SWALLOW_RE = re.compile(r"(?:go\s+test|unittest|run_python_tests|run_acceptance|smoke_|\bnpm\s+test).*?(?:\|\|\s*true\b|;\s*true\b)")


def redact_text(text: str) -> str:
    """Redact credential-like patterns before writing logs or reports."""
    if not text:
        return text
    redacted = TELEGRAM_BOT_TOKEN_RE.sub(
        lambda m: m.group(0).replace(m.group(1), "[REDACTED_TG_TOKEN]"),
        text,
    )
    redacted = PRIVATE_KEY_HEADER_RE.sub("[REDACTED_PRIVATE_KEY_HEADER]", redacted)
    redacted = re.sub(
        r"(?i)\b(authorization|x-auth-token|x-mcp-token|x-csrf-token|cookie|set-cookie|gh_token|token|password|secret)\b(\s*[:=]\s*(?:Bearer\s+)?)(?!\[REDACTED)([^\s,;\"']+)",
        r"\1\2[REDACTED]",
        redacted,
    )
    return redacted


@dataclass
class CheckResult:
    name: str
    status: str  # PASS, FAIL, NOT_RUN
    detail: str


FALLBACK_IGNORED_DIRS = {
    ".git",
    "__pycache__",
    ".pytest_cache",
    ".mypy_cache",
    ".ruff_cache",
    "node_modules",
    ".venv",
    "venv",
}


def _git_tracked(repo: Path) -> list[str]:
    if (repo / ".git").exists():
        out = subprocess.check_output(["git", "ls-files", "-z"], cwd=repo)
        return [entry for entry in out.decode("utf-8", "replace").split("\x00") if entry]
    files: list[str] = []
    for root, dirs, filenames in os.walk(repo):
        dirs[:] = sorted(d for d in dirs if d not in FALLBACK_IGNORED_DIRS)
        root_path = Path(root)
        for name in sorted(filenames):
            full = root_path / name
            if full.is_file() and not full.is_symlink():
                files.append(full.relative_to(repo).as_posix())
    return files


def _is_text_candidate(path: Path) -> bool:
    if path.suffix.lower() in {".png", ".jpg", ".jpeg", ".gif", ".webp", ".ico", ".woff", ".woff2", ".mp4", ".bin", ".exe"}:
        return False
    return path.is_file() and not path.is_symlink()


def scan_tracked_files(repo: Path, *, require_public_export: bool = False) -> list[str]:
    issues: list[str] = []
    for rel in _git_tracked(repo):
        p = Path(rel)
        lower_parts = {part.lower() for part in p.parts}
        if lower_parts & BANNED_PATH_SEGMENTS:
            issues.append(f"forbidden tracked directory/segment: {rel}")
            continue
        name_lower = p.name.lower()
        if p.suffix.lower() in BANNED_SUFFIXES:
            if not (rel.startswith("integrations/chatgpt/tests/") and p.suffix.lower() == ".zip"):
                issues.append(f"forbidden sensitive/archive suffix in tracked file: {rel}")
                continue
        if name_lower in BANNED_FILENAMES or name_lower.startswith("instagram-pool-state.json"):
            issues.append(f"forbidden runtime/credential filename tracked: {rel}")
            continue
        if name_lower in CONFIG_FILENAMES:
            allowed = (
                rel.startswith(CONFIG_ALLOW_PREFIXES)
                or "/testdata/" in rel
                or "/tests/" in rel
                or rel.endswith("wrangler.example.jsonc")
            )
            if not allowed:
                issues.append(f"private configuration file must not be tracked: {rel}")
                continue
        if "cookie" in name_lower and p.suffix.lower() in {".txt", ".json"}:
            issues.append(f"cookie-like file must not be tracked: {rel}")
            continue

        full = repo / rel
        if not _is_text_candidate(full):
            continue
        try:
            content = full.read_text(encoding="utf-8")
        except UnicodeDecodeError:
            continue

        allowed_values = TOKEN_FIXTURE_ALLOWLIST.get(rel, set())
        for match in TELEGRAM_BOT_TOKEN_RE.finditer(content):
            val = match.group(1)
            if val not in allowed_values:
                issues.append(f"telegram bot token pattern detected in {rel}")
                break
        if PRIVATE_KEY_HEADER_RE.search(content) and not rel.endswith("_test.go") and not rel.endswith("_test.py") and "test_" not in name_lower:
            issues.append(f"private key header detected in {rel}")
        for match in SECRET_ASSIGNMENT_RE.finditer(content):
            key, val = match.group(1), match.group(2)
            if val in allowed_values:
                continue
            is_test = rel.endswith("_test.go") or rel.endswith("_test.py") or "test_" in name_lower or "/tests/" in rel
            if is_test and (val.startswith(("fixture", "test", "synthetic", "example", "$argon2id$")) or len(set(val)) <= 3):
                continue
            issues.append(f"non-empty secret assignment ({key}) detected in {rel}")
            break
        internal_doc = (
            rel == "HANDOVER.md"
            or rel.startswith(("docs/audits/", "docs/HANDOFF"))
            or (rel.startswith("docs/") and "_ACCEPTANCE_" in rel)
            or rel == "docs/tiktok-migration-rollback.md"
        )
        if (require_public_export or not internal_doc) and rel != "tools/security_scan.py":
            if HARDCODED_SENSITIVE_PATH_RE.search(content):
                issues.append(f"hardcoded user home sensitive path in {rel}")
    return issues


def validate_gitleaks_config(repo: Path) -> CheckResult:
    cfg_path = repo / ".gitleaks.toml"
    if not cfg_path.is_file():
        return CheckResult("gitleaks-config", "FAIL", ".gitleaks.toml is missing")
    try:
        data = tomllib.loads(cfg_path.read_text(encoding="utf-8"))
    except (OSError, tomllib.TOMLDecodeError) as exc:
        return CheckResult("gitleaks-config", "FAIL", f"invalid .gitleaks.toml: {exc}")
    rules = data.get("rules", [])
    if not any(isinstance(r, dict) and r.get("id") == "telegram-bot-token-value" for r in rules):
        return CheckResult("gitleaks-config", "FAIL", ".gitleaks.toml missing telegram-bot-token-value rule")
    return CheckResult("gitleaks-config", "PASS", f"valid TOML with {len(rules)} custom rule blocks")


def check_internal_history_boundary(repo: Path, require_public_export: bool) -> CheckResult:
    if not (repo / ".git").exists():
        return CheckResult("history-boundary", "FAIL" if require_public_export else "NOT_RUN", "no .git directory in checkout")
    try:
        commits = subprocess.check_output(["git", "rev-list", "--count", "HEAD"], cwd=repo, text=True).strip()
        count = int(commits)
    except (subprocess.CalledProcessError, ValueError) as exc:
        return CheckResult("history-boundary", "FAIL", f"cannot inspect git history: {exc}")
    is_public = (repo / "RELEASE_SOURCE.json").is_file() and count == 1
    if require_public_export and not is_public:
        return CheckResult(
            "history-boundary",
            "FAIL",
            f"checkout has {count} commits (public_marker={(repo / 'RELEASE_SOURCE.json').is_file()}); internal history must not be pushed directly",
        )
    if count > 1:
        return CheckResult(
            "history-boundary",
            "PASS",
            f"internal multi-commit checkout ({count} commits): guarded against direct public push; must export via deploy/export_public.py",
        )
    return CheckResult("history-boundary", "PASS", "single-root-commit export checkout verified")


def check_workflows_hygiene(repo: Path) -> CheckResult:
    wf_dir = repo / ".github" / "workflows"
    workflows = sorted(wf_dir.glob("*.yml")) + sorted(wf_dir.glob("*.yaml"))
    if not workflows:
        return CheckResult("workflow-hygiene", "FAIL", "no workflows found under .github/workflows")
    issues: list[str] = []
    for wf in workflows:
        rel = wf.relative_to(repo).as_posix()
        lines = wf.read_text(encoding="utf-8").splitlines()
        has_permissions = any(line.startswith("permissions:") or line.lstrip().startswith("permissions:") for line in lines)
        if not has_permissions:
            issues.append(f"{rel}: missing explicit permissions declaration")
        pr_event = any(re.search(r"\bpull_request(?:_target)?\b", line.split("#", 1)[0]) for line in lines)
        for idx, line in enumerate(lines, 1):
            stripped = line.strip()
            if pr_event and re.search(r"\bself-hosted\b", line.split("#", 1)[0], re.I):
                issues.append(f"{rel}:{idx}: PR workflows must not target self-hosted runners")
            if stripped.startswith("#"):
                continue
            if re.match(r"^continue-on-error\s*:\s*true\b", stripped):
                issues.append(f"{rel}:{idx}: continue-on-error: true is forbidden")
            if TEST_EXIT_SWALLOW_RE.search(stripped):
                issues.append(f"{rel}:{idx}: swallows test exit code: {stripped}")
            m = WORKFLOW_SHA_USES_RE.match(line)
            if m:
                ref = m.group(1)
                if not ref.startswith("./") and not ACTION_PINNED_RE.fullmatch(ref):
                    issues.append(f"{rel}:{idx}: action not pinned to 40-char commit SHA: {ref}")
    if issues:
        return CheckResult("workflow-hygiene", "FAIL", "; ".join(issues))
    return CheckResult("workflow-hygiene", "PASS", f"checked {len(workflows)} workflow files")


def _run_tool(cmd: list[str], cwd: Path, timeout: int = 300) -> tuple[int, str]:
    proc = subprocess.run(
        cmd,
        cwd=cwd,
        capture_output=True,
        text=True,
        encoding="utf-8",
        errors="replace",
        timeout=timeout,
        check=False,
    )
    output = redact_text((proc.stdout or "") + ("\n" + proc.stderr if proc.stderr else ""))
    return proc.returncode, output.strip()


def run_actionlint(repo: Path, require: bool) -> CheckResult:
    wf_files = sorted(str(p.relative_to(repo).as_posix()) for p in (repo / ".github" / "workflows").glob("*.y*ml"))
    exe = shutil.which("actionlint")
    if exe:
        cmd = [exe, *wf_files]
    elif shutil.which("go"):
        cmd = ["go", "run", "github.com/rhysd/actionlint/cmd/actionlint@v1.7.7", *wf_files]
    else:
        return CheckResult("actionlint", "FAIL" if require else "NOT_RUN", "neither actionlint nor go is available")
    code, out = _run_tool(cmd, repo, timeout=180)
    if code != 0:
        return CheckResult("actionlint", "FAIL", out or f"actionlint exited {code}")
    return CheckResult("actionlint", "PASS", f"validated {len(wf_files)} workflow(s)")


def run_gitleaks(repo: Path, require: bool) -> CheckResult:
    exe = shutil.which("gitleaks")
    base_args = ["git", "--config", ".gitleaks.toml", "--redact=100", "--no-banner", "--log-opts=-n 50", "."]
    if exe:
        cmd = [exe, *base_args]
    elif shutil.which("go"):
        cmd = ["go", "run", "github.com/zricethezav/gitleaks/v8@v8.30.1", *base_args]
    else:
        return CheckResult("gitleaks", "FAIL" if require else "NOT_RUN", "neither gitleaks nor go is available")
    code, out = _run_tool(cmd, repo, timeout=240)
    if code != 0:
        return CheckResult("gitleaks", "FAIL", out or f"gitleaks exited {code}")
    return CheckResult("gitleaks", "PASS", "gitleaks scan clean (redacted)")


def run_audits(repo: Path) -> list[CheckResult]:
    results: list[CheckResult] = []
    if shutil.which("go"):
        for mod_rel in ("apps/gotobot", "apps/mcp", "apps/mcp/poc"):
            code, out = _run_tool(
                ["go", "run", "golang.org/x/vuln/cmd/govulncheck@v1.1.4", "./..."],
                repo / mod_rel,
                timeout=300,
            )
            results.append(
                CheckResult(
                    f"govulncheck:{mod_rel}",
                    "PASS" if code == 0 else "FAIL",
                    out.splitlines()[-1] if out else f"exit={code}",
                )
            )
    else:
        results.append(CheckResult("govulncheck", "FAIL", "go is required for govulncheck"))

    reqs = [
        "services/monitor/requirements.txt",
        "services/monitor/requirements-scoped-media.txt",
        "services/showroom/requirements.txt",
        "apps/gotobot/tools/publisher_auth/requirements.txt",
    ]
    pip_audit_probe = subprocess.run(
        [sys.executable, "-m", "pip_audit", "--version"],
        capture_output=True,
        text=True,
        check=False,
    )
    if pip_audit_probe.returncode == 0:
        cmd = [sys.executable, "-m", "pip_audit"]
        for req in reqs:
            cmd.extend(["-r", req])
        code, out = _run_tool(cmd, repo, timeout=300)
        results.append(CheckResult("pip-audit", "PASS" if code == 0 else "FAIL", out or f"exit={code}"))
    else:
        results.append(CheckResult("pip-audit", "FAIL", "pip-audit module is not installed"))

    oauth_dir = repo / "integrations" / "chatgpt" / "oauth-gateway"
    npm_exe = shutil.which("npm.cmd") or shutil.which("npm")
    if npm_exe and (oauth_dir / "package-lock.json").is_file():
        code, out = _run_tool([npm_exe, "audit", "--omit=dev", "--registry=https://registry.npmjs.org"], oauth_dir, timeout=180)
        results.append(CheckResult("npm-audit:oauth-gateway", "PASS" if code == 0 else "FAIL", out or f"exit={code}"))
    else:
        results.append(CheckResult("npm-audit:oauth-gateway", "FAIL", "npm or package-lock.json unavailable"))
    return results


def run_all(
    repo: Path,
    *,
    require_public_export: bool = False,
    require_actionlint: bool = False,
    require_gitleaks: bool = False,
    run_gitleaks_check: bool = True,
    audit: bool = False,
) -> tuple[int, list[CheckResult]]:
    repo = repo.resolve(strict=True)
    results: list[CheckResult] = []

    tracked_issues = scan_tracked_files(repo, require_public_export=require_public_export)
    if tracked_issues:
        results.append(CheckResult("tracked-sensitive-files", "FAIL", "; ".join(tracked_issues[:10])))
    else:
        results.append(CheckResult("tracked-sensitive-files", "PASS", "no banned sensitive paths or unallowlisted secrets in tracked files"))

    results.append(validate_gitleaks_config(repo))
    results.append(check_internal_history_boundary(repo, require_public_export))
    results.append(check_workflows_hygiene(repo))
    results.append(run_actionlint(repo, require_actionlint))
    if run_gitleaks_check or require_gitleaks:
        results.append(run_gitleaks(repo, require_gitleaks))
    if audit:
        results.extend(run_audits(repo))

    failed = any(r.status == "FAIL" for r in results)
    return (1 if failed else 0), results


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repo", type=Path, default=ROOT)
    parser.add_argument("--require-public-export", action="store_true")
    parser.add_argument("--require-actionlint", action="store_true")
    parser.add_argument("--require-gitleaks", action="store_true")
    parser.add_argument("--skip-gitleaks", action="store_true")
    parser.add_argument("--audit", action="store_true")
    parser.add_argument("--json-out", type=Path)
    args = parser.parse_args(argv)

    code, results = run_all(
        args.repo,
        require_public_export=args.require_public_export,
        require_actionlint=args.require_actionlint,
        require_gitleaks=args.require_gitleaks,
        run_gitleaks_check=not args.skip_gitleaks,
        audit=args.audit,
    )
    for r in results:
        print(f"[{r.status}] {r.name}: {redact_text(r.detail)}")
    if args.json_out:
        args.json_out.parent.mkdir(parents=True, exist_ok=True)
        args.json_out.write_text(
            json.dumps([asdict(r) for r in results], indent=2, ensure_ascii=False) + "\n",
            encoding="utf-8",
        )
    return code


if __name__ == "__main__":
    raise SystemExit(main())
