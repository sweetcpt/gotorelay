"""Local Git inventory and opt-in guards. Never stage, push or remove work."""
import argparse
import datetime as dt
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile


def run(*args, cwd=None, data=None):
    return subprocess.run(args, cwd=cwd, input=data, capture_output=True,
                          encoding="utf-8", errors="replace", timeout=45)


def git(*args, cwd=None):
    result = run("git", "--no-optional-locks", *args, cwd=cwd)
    if result.returncode:
        raise RuntimeError("Git query failed: " + args[0])
    return result.stdout.rstrip("\n")


def worktrees():
    rows = []
    for line in git("worktree", "list", "--porcelain", "-z").split("\0"):
        key, _, val = line.partition(" ")
        if key == "worktree":
            rows.append({"path": Path(val)})
        elif key in ("branch", "HEAD", "locked", "prunable"):
            rows[-1][key] = val.removeprefix("refs/heads/")
    return rows


def atomic(path, content):
    path.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.NamedTemporaryFile(mode="w", encoding="utf-8", dir=path.parent,
                                     delete=False) as f:
        f.write(content + "\n")
    try:
        os.replace(f.name, path)
    finally:
        Path(f.name).unlink(missing_ok=True)


def handoff(root, branch):
    return root / "handoffs" / (hashlib.sha256(branch.encode()).hexdigest()[:16] + ".md")


def snapshot(root, note=None):
    branch = git("branch", "--show-current")
    if not branch:
        raise RuntimeError("Detached HEAD: retain the commit and confirm ownership first")
    head = git("rev-parse", "HEAD")
    path = handoff(root, branch)
    old = path.read_text(encoding="utf-8").partition("\n")[2] if path.exists() else ""
    body = note or old or "待补充负责人、任务、验证、阻塞与下一步。"
    atomic(path, f"# {branch} · {head[:12]} · {dt.datetime.now():%F %T}\n{body.rstrip()}")


def online():
    ref = run("git", "ls-remote", "--heads", "public")
    if ref.returncode or "refs/heads/master" not in ref.stdout:
        raise RuntimeError("cannot verify public/master")
    heads = {name.removeprefix("refs/heads/"): sha for sha, name in
             (line.split() for line in ref.stdout.splitlines())}
    result = run("gh", "pr", "list", "--repo", "sweetcpt/gotorelay", "--limit", "100",
                 "--state", "open", "--json", "number,headRefName,headRefOid,statusCheckRollup")
    return heads, json.loads(result.stdout) if not result.returncode else None


def report(root, live):
    rows = worktrees()
    base = git("rev-parse", "refs/remotes/public/master")
    local = git("rev-parse", "refs/heads/master")
    out = ["# Git 巡检 · " + dt.datetime.now().isoformat(timespec="seconds"),
           "", f"本地 master {local[:12]} · public/master 缓存 {base[:12]}"]
    heads, prs = {}, None
    incomplete = False
    if live:
        try:
            heads, prs = online()
        except (OSError, RuntimeError, ValueError, subprocess.TimeoutExpired):
            incomplete = True
        incomplete |= prs is None
    if heads:
        out.append("远端 master " + heads["master"][:12] +
                   (" · 需要同步" if heads["master"] != local or base != local else " · 一致"))
    else:
        out.append("远端未核实。以下合并判断基于缓存。")
    out += ["", "## 工作区", "", "| 分支 | HEAD | 已跟踪改动 | 未跟踪条目 | 状态 |",
            "|---|---|---|---|---|"]
    for item in rows:
        name = item.get("branch", "⚠ detached")
        sha = item.get("HEAD", "")[:12]
        status = run("git", "--no-optional-locks", "-C", str(item["path"]),
                     "status", "--porcelain=v1", "-z", "--no-renames")
        if status.returncode:
            out.append(f"| {name} | {sha} | ? | ? | 检查失败 |")
            incomplete = True
            continue
        files = [x for x in status.stdout.split("\0") if x]
        untracked = sum(x.startswith("??") for x in files)
        flags = [k for k in ("locked", "prunable") if k in item]
        if files:
            flags.append("保留改动")
        out.append(f"| {name} | {sha} | {len(files)-untracked} | {untracked} | {', '.join(flags) or '干净'} |")
    out += ["", "## 分支 · 合并按提交祖先判断，移植或压缩合并须人工核对", ""]
    merged = set(git("branch", "--merged", base, "--format=%(refname:short)").splitlines())
    for line in git("for-each-ref", "--format=%(refname:short) %(objectname)", "refs/heads").splitlines():
        branch, sha = line.split()
        if branch == "master":
            continue
        if branch in merged:
            state = "已合入缓存主线，回收前查恢复清单"
        else:
            state = "未合入"
            if heads:
                state += ("，同名远端一致" if heads.get(branch) == sha else
                          "，同名远端有差异" if branch in heads else "，无同名远端")
        note = handoff(root, branch)
        link = f"[交接](handoffs/{note.name})" if note.exists() else "无交接"
        out.append(f"- {branch} · {sha[:12]} · {state} · {link}")
    out += ["", "## Stash · 保留原记录", ""]
    out += ["- " + x for x in git("stash", "list", "--format=%gd %h %as").splitlines()] or ["无"]
    out += ["", "## GitHub PR · 最多 100 条，合并前仍要按 SHA 复核必需任务", ""]
    if prs is None:
        out.append("未核实")
    else:
        for pr in prs:
            checks = pr["statusCheckRollup"]
            counts = {}
            for check in checks:
                state = check.get("conclusion") or check.get("state") or "PENDING"
                counts[state] = counts.get(state, 0) + 1
            summary = " ".join(f"{k}={v}" for k, v in sorted(counts.items()))
            out.append(f"- #{pr['number']} {pr['headRefName']} {pr['headRefOid'][:12]} · {summary or '无检查'}")
        if not prs:
            out.append("无开放 PR")
    atomic(root / "git-status.md", "\n".join(out))
    print(f"artifacts/git-status.md · worktrees={len(rows)} · incomplete={incomplete}")
    return int(incomplete)


def check_commit():
    branch = git("branch", "--show-current")
    if branch in ("", "master"):
        raise RuntimeError("Use a named task branch; master and detached commits are blocked")
    files = git("diff", "--cached", "--name-only", "--diff-filter=ACMRT", "-z").split("\0")
    for name in files:
        p = Path(name.lower())
        if (p.name in {"cookies.json", "token.json", "wrangler.local.jsonc", "task-ledger.json"}
                or (p.name.startswith(".env") and p.name != ".env.example")
                or p.suffix in {".key", ".pem", ".pfx", ".session", ".sqlite", ".db", ".mp4", ".mkv"}
                or set(p.parts) & {"artifacts", "_archive", "_backup", ".local"}):
            raise RuntimeError("Private/runtime file staged; inspect the index")
    git("diff", "--cached", "--check")
    subprocess.run(["gitleaks", "git", "--staged", "--redact=100", "--no-banner",
                    "--config", str(Path(__file__).with_name(".gitleaks.toml"))],
                   check=True, timeout=60)


def check_push(remote, updates):
    if remote != "public":
        raise RuntimeError("Only public is a delivery remote")
    for line in updates:
        src, new, dst, old = line.split()
        if dst == "refs/heads/master" or not dst.startswith(("refs/heads/", "refs/tags/")):
            raise RuntimeError("Protected ref; use a pull request for master")
        if set(new) == {"0"}:
            continue
        if src == "HEAD":
            src = git("symbolic-ref", "HEAD")
        if dst.startswith("refs/heads/") and src != dst:
            raise RuntimeError("Push a named task branch to its matching remote branch")
        if set(old) != {"0"}:
            if not dst.startswith("refs/heads/") or run("git", "merge-base", "--is-ancestor", old, new).returncode:
                raise RuntimeError("Refusing a non-fast-forward or tag replacement")


def install(common):
    dest = common / "relay-hooks"
    current = run("git", "config", "--get", "core.hooksPath").stdout.strip()
    if current and Path(current).resolve() != dest:
        raise RuntimeError("Existing hooksPath; integrate existing hooks manually")
    if not current and any(p.is_file() and not p.name.endswith(".sample") for p in (common / "hooks").glob("*")):
        raise RuntimeError("Existing hooks; refusing to shadow them")
    if not all(shutil.which(cmd) for cmd in ("uv", "gitleaks")):
        raise RuntimeError("Install uv and gitleaks before enabling guards")
    dest.mkdir(exist_ok=True)
    source = Path(__file__).resolve()
    shutil.copyfile(source, dest / source.name)
    shutil.copyfile(source.parent.parent / ".gitleaks.toml", dest / ".gitleaks.toml")
    runner = 'uv run --offline --no-config --no-project python -B "$(git rev-parse --path-format=absolute --git-common-dir)/relay-hooks/git_health.py"'
    for hook, action in {"pre-commit": "--check-commit", "pre-push": '--check-push "$1"',
                         "post-commit": "--snapshot"}.items():
        path = dest / hook
        path.write_bytes(("#!/bin/sh\nexec " + runner + " " + action + "\n").encode())
        path.chmod(0o755)
    git("config", "--local", "alias.relay-health", "!" + runner)
    git("config", "--local", "core.hooksPath", dest.as_posix())


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    group = parser.add_mutually_exclusive_group()
    for flag in ("install", "check-commit", "snapshot", "online"):
        group.add_argument("--" + flag, action="store_true")
    group.add_argument("--check-push")
    group.add_argument("--note", help="short sanitized handoff for the current branch")
    args = parser.parse_args()
    common = Path(git("rev-parse", "--path-format=absolute", "--git-common-dir"))
    if args.install:
        install(common)
    elif args.check_commit:
        check_commit()
    elif args.check_push is not None:
        check_push(args.check_push, sys.stdin)
    else:
        root = worktrees()[0]["path"] / "artifacts"
        if args.snapshot or args.note:
            snapshot(root, args.note)
        else:
            return report(root, args.online)


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (OSError, RuntimeError, subprocess.SubprocessError, ValueError) as exc:
        sys.exit(str(exc) if isinstance(exc, RuntimeError) else type(exc).__name__)
