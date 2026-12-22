"""Choose which CI suites a diff requires. Unknown inputs run all."""
from __future__ import annotations

import argparse
from dataclasses import dataclass
import os
from pathlib import Path
import re
import subprocess

HEAVY = frozenset({"race", "docker", "mcp", "release"})
ALL_SUITES = HEAVY | frozenset({"go", "python", "webui", "security"})
CATEGORIES = frozenset({
    "docs", "openspec", "webui", "mcp", "python", "go",
    "worker", "ledger", "delivery", "deployment", "shared",
})
SHA = re.compile(r"(?:[0-9a-f]{40}|[0-9a-f]{64})\Z")
DOC_FILES = frozenset({
    "README.md", "README.zh-CN.md", "CHANGELOG.md", "CONTRIBUTING.md",
    "SECURITY.md", "AGENTS.md", "CLAUDE.md", "LICENSE",
})
# Markdown in these trees is part of the MCP plugin contract and is validated
# by the MCP acceptance suite, so it is not treated as ordinary documentation.
MCP_CONTRACT_DOC_TREES = (
    "integrations/chatgpt/skills/",
    "integrations/chatgpt/workflows/",
    "integrations/chatgpt/ui/",
)
GOTOBOT_COUPLED = (
    "apps/gotobot/internal/server/",
    "apps/gotobot/internal/scheduler/",
    "apps/gotobot/internal/store/",
    "apps/gotobot/internal/collector/",
    "apps/gotobot/internal/delivery/",
    "apps/gotobot/internal/media/",
    "apps/gotobot/internal/security/",
)


@dataclass(frozen=True)
class Selection:
    profile: str
    selected: frozenset[str]
    reasons: dict[str, str]
    categories: frozenset[str]
    full_reason: str | None = None

    @property
    def skipped(self) -> frozenset[str]:
        return ALL_SUITES - self.selected


def _full(reason: str, categories: frozenset[str] = frozenset()) -> Selection:
    note = f"full: {reason}"
    return Selection(
        profile="Full",
        selected=ALL_SUITES,
        reasons={suite: note for suite in ALL_SUITES},
        categories=categories,
        full_reason=reason,
    )


def _safe_path(path: str) -> bool:
    return (
        bool(path) and not path.startswith("/") and "\\" not in path
        and not any(ord(c) < 32 or ord(c) == 127 for c in path)
        and not any(part in {"", ".", ".."} for part in path.split("/"))
    )


def _classify_path(path: str) -> tuple[str, frozenset[str]] | None:
    if path.startswith("openspec/"):
        return ("openspec", frozenset()) if path.endswith(".md") else None
    if path in DOC_FILES or (
        path.endswith(".md") and not path.startswith(MCP_CONTRACT_DOC_TREES)
    ):
        return "docs", frozenset()
    # CI/test harness, shared configuration and Go module-wide dependencies.
    if path.startswith((".github/", "tools/", "configs/")):
        return "shared", ALL_SUITES
    if path.startswith("apps/gotobot/") and (
        path in {"apps/gotobot/go.mod", "apps/gotobot/go.sum"}
        or path.startswith(("apps/gotobot/cmd/gotobot/", "apps/gotobot/internal/config/"))
    ):
        return "shared", ALL_SUITES
    if path.startswith("apps/mcp/") and path.endswith(("/go.mod", "/go.sum")):
        return "shared", ALL_SUITES
    if path.startswith("apps/gotobot/tools/"):
        if path.startswith("apps/gotobot/tools/smoke_") or path == "apps/gotobot/tools/_test_renderx.js":
            return "webui", frozenset({"go", "webui"})
        if path.endswith(".go"):
            return "go", frozenset({"go", "race"})
        return "python", frozenset({"python"})
    if path.startswith("apps/gotobot/internal/server/ops/web/") or (
        path.startswith("apps/gotobot/internal/server/ops/")
        and (
            path.endswith((".css", ".js", "_ui_test.go"))
            or path == "apps/gotobot/internal/server/ops/dashboard_ui.go"
        )
    ):
        # WebUI assets are embedded in the Go binary and covered by browser UI tests.
        return "webui", frozenset({"go", "webui"})
    if path.startswith((
        "apps/gotobot/internal/server/acceptance/",
        "apps/gotobot/internal/server/api/",
    )):
        # Python contract tests launch these real Go HTTP servers in subprocesses.
        return "go", frozenset({"go", "race", "mcp", "python"})
    if path.startswith("apps/gotobot/cmd/mcp-e2e/"):
        return "mcp", frozenset({"go", "race", "mcp"})
    if path.startswith("apps/gotobot/internal/scheduler/worker/"):
        return "worker", frozenset({"go", "race", "mcp", "python"})
    if path.startswith((
        "apps/gotobot/internal/scheduler/tasks/",
        "apps/gotobot/internal/scheduler/taskqueue/",
        "apps/gotobot/internal/scheduler/queue/",
        "apps/gotobot/internal/store/",
    )):
        return "ledger", frozenset({"go", "race", "mcp", "python"})
    if path.startswith("apps/gotobot/internal/delivery/"):
        return "delivery", frozenset({"go", "race", "mcp", "python"})
    if path.startswith(GOTOBOT_COUPLED):
        return "go", frozenset({"go", "race", "mcp"})
    if path.startswith("apps/gotobot/"):
        return "go", frozenset({"go", "race"})
    if path.startswith("apps/mcp/"):
        return "mcp", frozenset({"go", "race", "mcp", "release"})
    if path.startswith("integrations/chatgpt/"):
        return "mcp", frozenset({"mcp", "release"})
    if path.startswith("services/"):
        if "/requirements" in path:
            return "python", frozenset({"python", "docker", "mcp", "release"})
        if path.startswith("services/monitor/"):
            return "python", frozenset({"python", "mcp", "release"})
        if path.startswith(("services/showroom/", "services/streamlink/")):
            return "python", frozenset({"python"})
        return None
    if path.startswith("deploy/"):
        return "deployment", frozenset({"go", "python", "docker", "release"})
    return None


def _shown(path: str) -> str:
    return path if len(path) <= 90 else path[:87] + "..."


def select(paths: list[str]) -> Selection:
    for path in paths:
        if not _safe_path(path):
            return _full(f"malformed path {path!r}")
    categories: set[str] = set()
    suite_sources: dict[str, dict[str, str]] = {}
    for path in paths:
        resolved = _classify_path(path)
        if resolved is None:
            return _full(f"unknown path: {path}", frozenset(categories))
        category, suites = resolved
        if category == "shared":
            return _full(
                f"shared dependency: {path}",
                frozenset(categories | {"shared"}),
            )
        categories.add(category)
        for suite in suites:
            suite_sources.setdefault(suite, {}).setdefault(category, path)
    selected = {"security"} | set(suite_sources)
    release_requires_go = "release" in selected and "go" not in suite_sources
    if "release" in selected:
        # The release rehearsal step is embedded in the Go Linux job.
        selected.add("go")
    reasons: dict[str, str] = {}
    if categories:
        context = f"changed categories ({', '.join(sorted(categories))}) do not require it"
    else:
        context = "no changed files require it"
    for suite in ALL_SUITES:
        if suite == "security":
            reasons[suite] = "selected: mandatory security checks always run"
        elif suite in selected:
            if suite == "go" and release_requires_go:
                reasons[suite] = (
                    "selected: required by release suite "
                    "(release step runs inside the Go Linux job)"
                )
            else:
                sources = "; ".join(
                    f"{category} {_shown(path)}"
                    for category, path in sorted(suite_sources.get(suite, {}).items())
                )
                reasons[suite] = f"selected: {sources}" if sources else "selected"
        else:
            reasons[suite] = f"not selected: {context}"
    heavy = selected & HEAVY
    if selected == ALL_SUITES:
        profile = "Full"
    elif heavy:
        profile = "Targeted"
    else:
        profile = "Routine"
    return Selection(
        profile=profile,
        selected=frozenset(selected),
        reasons=reasons,
        categories=frozenset(categories),
    )


def classify(paths: list[str]) -> set[str]:
    return set(select(paths).selected & HEAVY)


def git_paths(base: str, head: str) -> list[str] | None:
    if any(not SHA.fullmatch(sha) or set(sha) == {"0"} for sha in (base, head)):
        return None
    try:
        # An unrelated/rewritten history is not a safe basis for skipping checks.
        subprocess.run(["git", "merge-base", "--is-ancestor", base, head],
                       check=True, capture_output=True, timeout=30)
        raw = subprocess.check_output(
            ["git", "diff", "--name-only", "--no-renames", "-z", base, head, "--"],
            timeout=30,
        )
        return [part.decode("utf-8") for part in raw.split(b"\0") if part]
    except (OSError, subprocess.SubprocessError, UnicodeError):
        return None


def plan_result(base: str, head: str, force_full: bool) -> Selection:
    if force_full:
        return _full("forced full run")
    paths = git_paths(base, head)
    if paths is None:
        return _full("missing or unverifiable base/head history")
    return select(paths)


def plan(base: str, head: str, force_full: bool) -> tuple[str, set[str]]:
    selection = plan_result(base, head, force_full)
    return selection.profile, set(selection.selected & HEAVY)


def _output_value(value: str) -> str:
    return " ".join(value.split())


def format_output(selection: Selection) -> list[str]:
    lines = [
        f"profile={selection.profile}",
        f"categories={','.join(sorted(selection.categories))}",
        f"selected={','.join(sorted(selection.selected))}",
        f"skipped={','.join(sorted(selection.skipped))}",
    ]
    for suite in sorted(ALL_SUITES):
        lines.append(f"{suite}={'true' if suite in selection.selected else 'false'}")
        lines.append(f"{suite}_reason={_output_value(selection.reasons[suite])}")
    return lines


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base", default=os.getenv("CI_BASE_SHA", ""))
    parser.add_argument("--head", default=os.getenv("GITHUB_SHA", ""))
    parser.add_argument("--full", action="store_true", default=os.getenv("CI_FORCE_FULL") == "true")
    args = parser.parse_args()
    selection = plan_result(args.base, args.head, args.full)
    lines = format_output(selection)
    summary = os.getenv("GITHUB_STEP_SUMMARY")
    if summary:
        import html
        with Path(summary).open("a", encoding="utf-8") as stream:
            stream.write(f"## CI plan · {selection.profile}\n\n")
            for suite, reason in sorted(selection.reasons.items()):
                label = "Selected" if suite in selection.selected else "Skipped"
                if suite == "security":
                    label, reason = "Separate workflow", "Check Security checks independently"
                stream.write(f"- **{suite}** · {label} · <code>{html.escape(_output_value(reason))}</code>\n")
    output = os.getenv("GITHUB_OUTPUT")
    if output:
        with Path(output).open("a", encoding="utf-8") as stream:
            stream.write("\n".join(lines) + "\n")
    print("\n".join(lines))


if __name__ == "__main__":
    main()
