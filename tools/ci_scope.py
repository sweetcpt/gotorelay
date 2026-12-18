"""Choose which expensive CI suites a diff requires. Unknown inputs run all."""
from __future__ import annotations

import argparse
import os
from pathlib import Path
import re
import subprocess

HEAVY = frozenset({"race", "docker", "mcp", "release"})
SHA = re.compile(r"(?:[0-9a-f]{40}|[0-9a-f]{64})\Z")
DOC_FILES = frozenset(
    {"README.md", "README.zh-CN.md", "CHANGELOG.md", "CONTRIBUTING.md", "SECURITY.md"}
)


def classify(paths: list[str]) -> set[str]:
    selected: set[str] = set()
    for path in paths:
        if (
            not path or path.startswith("/") or "\\" in path
            or any(ord(c) < 32 or ord(c) == 127 for c in path)
            or any(part in {"", ".", ".."} for part in path.split("/"))
        ):
            return set(HEAVY)
        if path in DOC_FILES or (path.startswith(("docs/", "openspec/")) and path.endswith(".md")):
            continue
        if path.startswith("deploy/"):
            selected.update(("docker", "release"))
        elif path.startswith("configs/"):
            selected.update(HEAVY)
        elif path.startswith(("apps/mcp/", "integrations/chatgpt/")):
            selected.update(("race", "mcp", "release"))
        elif path.startswith("apps/gotobot/"):
            selected.add("race")
            if path.endswith(("/go.mod", "/go.sum")) or path.startswith(
                ("apps/gotobot/cmd/gotobot/", "apps/gotobot/internal/config/")
            ):
                selected.update(HEAVY)
            elif path.startswith((
                "apps/gotobot/cmd/mcp-e2e/",
                "apps/gotobot/internal/server/",
                "apps/gotobot/internal/scheduler/",
                "apps/gotobot/internal/store/",
                "apps/gotobot/internal/collector/",
                "apps/gotobot/internal/delivery/",
                # The offline cross-process MCP fixture imports both domains.
                "apps/gotobot/internal/media/",
                "apps/gotobot/internal/security/",
            )):
                selected.add("mcp")
        elif path.startswith("services/"):
            if path.startswith("services/monitor/") or "/requirements" in path:
                selected.update(("mcp", "release"))
            if "/requirements" in path:
                selected.add("docker")
        else:
            # Includes workflow/CI/test harness, package provenance and new root paths.
            return set(HEAVY)
    return selected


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


def plan(base: str, head: str, force_full: bool) -> tuple[str, set[str]]:
    if force_full:
        return "Full", set(HEAVY)
    paths = git_paths(base, head)
    if paths is None:
        return "Full", set(HEAVY)
    selected = classify(paths)
    return ("Full" if selected == HEAVY else "Targeted" if selected else "Routine", selected)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base", default=os.getenv("CI_BASE_SHA", ""))
    parser.add_argument("--head", default=os.getenv("GITHUB_SHA", ""))
    parser.add_argument("--full", action="store_true", default=os.getenv("CI_FORCE_FULL") == "true")
    args = parser.parse_args()
    profile, selected = plan(args.base, args.head, args.full)
    output = os.getenv("GITHUB_OUTPUT")
    lines = [f"profile={profile}"] + [
        f"{suite}={'true' if suite in selected else 'false'}" for suite in sorted(HEAVY)
    ]
    if output:
        with Path(output).open("a", encoding="utf-8") as stream:
            stream.write("\n".join(lines) + "\n")
    print("\n".join(lines))


if __name__ == "__main__":
    main()
