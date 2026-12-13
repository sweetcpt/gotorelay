"""Audit, reclaim and restore Git worktrees for this repository.

Design rules (see AGENTS.md):

* Worktree removal never deletes a branch. Commits stay reachable through the
  branch ref, so reclaiming a clean worktree is reversible with ``restore``.
* Uncommitted or untracked work is never discarded. Such worktrees are always
  reported as blocked; the tool has no force switch.
* A worktree that is locked, has an index lock, is referenced by a running
  process, or was written recently is treated as active and never reclaimed.
* Ignored content is only tolerated when every top-level entry is a known
  rebuildable cache directory. Anything else (artifacts, handoffs, cookies,
  databases, state, credentials) blocks the worktree from reclamation.
* ``plan`` is a dry run. ``apply`` needs the manifest produced by ``plan`` and
  re-verifies every entry before touching it.

Usage::

    python -B tools/worktree_governance.py status
    python -B tools/worktree_governance.py plan --json
    python -B tools/worktree_governance.py apply --manifest <plan.json> --yes
    python -B tools/worktree_governance.py restore --manifest <plan.json>
    python -B tools/worktree_governance.py verify
"""

from __future__ import annotations

import argparse
import datetime as _dt
import fnmatch
import json
import os
import pathlib
import subprocess
import sys
import time

SCHEMA_VERSION = 1
DEFAULT_IDLE_MINUTES = 180
DEFAULT_ARCHIVE_DIRNAME = "_archive"

# Ignored top-level entries that only contain rebuildable output.
REBUILDABLE_IGNORED = frozenset(
    {
        ".cache",
        ".go-build-cache",
        ".go-cache",
        ".mypy_cache",
        ".next",
        ".pytest_cache",
        ".ruff_cache",
        ".testdeps",
        ".turbo",
        ".venv",
        "__pycache__",
        "build",
        "coverage",
        "dist",
        "node_modules",
        "obj",
        "target",
        "venv",
    }
)

SENSITIVE_PATTERNS = (
    "*cookie*",
    "*credential*",
    "*secret*",
    "*token*",
    "*.db",
    "*.key",
    "*.p12",
    "*.pem",
    "*.sqlite*",
    ".env*",
    "id_rsa*",
    "state",
    "ledger*",
)


class GitError(RuntimeError):
    def __init__(self, args, code, stderr):
        self.args = args
        self.code = code
        self.stderr = stderr
        super().__init__(f"git {' '.join(args)} failed ({code}): {stderr.strip()}")


class ProcessScanError(RuntimeError):
    """Raised when running processes cannot be enumerated reliably."""


def git(repo, *args, check=True, text=True):
    proc = subprocess.run(
        ["git", *args],
        cwd=str(repo),
        capture_output=True,
        text=text,
        encoding="utf-8" if text else None,
        errors="replace" if text else None,
    )
    if check and proc.returncode != 0:
        raise GitError(args, proc.returncode, proc.stderr or "")
    return proc


def repo_root(start=None):
    proc = git(start or pathlib.Path.cwd(), "rev-parse", "--show-toplevel")
    return pathlib.Path(proc.stdout.strip()).resolve()


def _parse_porcelain(text):
    entries = []
    current = {}
    for raw in text.splitlines():
        if not raw.strip():
            if current:
                entries.append(current)
                current = {}
            continue
        key, _, value = raw.partition(" ")
        current[key] = value
    if current:
        entries.append(current)
    return entries


def list_worktrees(root):
    out = git(root, "worktree", "list", "--porcelain").stdout
    return _parse_porcelain(out)


def _split_status(root):
    """Return (tracked_changes, untracked, ignored_files).

    A single ``--ignored=matching -uall`` pass avoids Git's directory
    collapsing, which would otherwise report ``services/`` for a tree that only
    contains ``services/monitor/__pycache__/``.
    """
    proc = git(
        root,
        "status",
        "--porcelain=v1",
        "-z",
        "--ignored=matching",
        "--untracked-files=all",
    )
    tracked, untracked, ignored = [], [], []
    records = proc.stdout.split("\0")
    index = 0
    while index < len(records):
        record = records[index]
        index += 1
        if not record:
            continue
        code, path = record[:2], record[3:]
        if code == "??":
            untracked.append(path)
        elif code == "!!":
            ignored.append(path)
        else:
            tracked.append(f"{code} {path}")
            if code[:1] in ("R", "C"):
                index += 1  # skip the original path of a rename/copy record
    return tracked, untracked, ignored


def _merge_state(root, head, base):
    if not head:
        return {"merged": False, "ahead": 0, "behind": 0}
    merged = git(root, "merge-base", "--is-ancestor", head, base, check=False)
    ahead = git(root, "rev-list", "--count", f"{base}..{head}", check=False)
    behind = git(root, "rev-list", "--count", f"{head}..{base}", check=False)
    return {
        "merged": merged.returncode == 0,
        "ahead": int(ahead.stdout.strip() or 0),
        "behind": int(behind.stdout.strip() or 0),
    }


def _dir_size(path, limit_seconds=20.0):
    total = 0
    files = 0
    started = time.monotonic()
    for dirpath, dirnames, filenames in os.walk(path, onerror=lambda _e: None):
        dirnames[:] = [d for d in dirnames if d != ".git"]
        for name in filenames:
            try:
                total += os.path.getsize(os.path.join(dirpath, name))
                files += 1
            except OSError:
                pass
        if time.monotonic() - started > limit_seconds:
            break
    return {"bytes": total, "files": files, "truncated": time.monotonic() - started > limit_seconds}


def _process_command_lines():
    """Enumerate running process command lines.

    Raises ``ProcessScanError`` instead of returning an empty list when the
    platform cannot be inspected; callers must treat that as "unknown" and
    refuse reclamation rather than assuming no process is using a worktree.
    """
    if os.name == "nt":
        script = (
            "Get-CimInstance Win32_Process | Where-Object { $_.CommandLine } | "
            "ForEach-Object { $_.CommandLine }"
        )
        try:
            proc = subprocess.run(
                ["powershell", "-NoProfile", "-NonInteractive", "-Command", script],
                capture_output=True,
                text=True,
                encoding="utf-8",
                errors="replace",
                timeout=30,
            )
        except (OSError, subprocess.SubprocessError) as exc:
            raise ProcessScanError(f"cannot run process query: {exc}") from exc
        if proc.returncode != 0:
            raise ProcessScanError(
                f"process query exited {proc.returncode}: {(proc.stderr or '').strip()}"
            )
        return [line.strip() for line in proc.stdout.splitlines() if line.strip()]

    if pathlib.Path("/proc").is_dir():
        out = []
        for pid in os.listdir("/proc"):
            if not pid.isdigit():
                continue
            try:
                raw = pathlib.Path(f"/proc/{pid}/cmdline").read_bytes()
            except OSError:
                continue
            if raw:
                out.append(raw.replace(b"\0", b" ").decode("utf-8", "replace"))
        return out

    try:
        proc = subprocess.run(
            ["ps", "-eo", "args="],
            capture_output=True,
            text=True,
            encoding="utf-8",
            errors="replace",
            timeout=30,
        )
    except (OSError, subprocess.SubprocessError) as exc:
        raise ProcessScanError(f"cannot run ps: {exc}") from exc
    if proc.returncode != 0:
        raise ProcessScanError(f"ps exited {proc.returncode}: {(proc.stderr or '').strip()}")
    return [line.strip() for line in proc.stdout.splitlines() if line.strip()]


def _norm(path):
    return os.path.normcase(os.path.normpath(str(path)))


def _components(entry):
    return [p.lower() for p in entry.replace("\\", "/").rstrip("/").split("/") if p]


def _ignored_allowed(entry):
    """True when the ignored entry is a known rebuildable build artifact."""
    return any(part in REBUILDABLE_IGNORED for part in _components(entry))


def _is_sensitive(entry):
    return any(
        fnmatch.fnmatchcase(part, pat) for part in _components(entry) for pat in SENSITIVE_PATTERNS
    )


def actual_index_lock(path):
    """Resolve the real index lock path of a worktree.

    In a linked worktree ``<path>/.git`` is a file pointing at the per-worktree
    git directory, so joining ``.git/index.lock`` never finds anything. Ask Git
    instead.
    """
    proc = git(path, "rev-parse", "--git-path", "index.lock", check=False)
    if proc.returncode != 0:
        return None
    value = proc.stdout.strip()
    if not value:
        return None
    candidate = pathlib.Path(value)
    if not candidate.is_absolute():
        candidate = pathlib.Path(path) / candidate
    return candidate


def actual_worktrees(root):
    """Map normalised worktree path to the live porcelain record."""
    return {_norm(entry["worktree"]): entry for entry in list_worktrees(root)}


def classify(entry, root, base, idle_minutes=DEFAULT_IDLE_MINUTES, processes=None,
             process_scan_ok=None, process_scan_error=None):
    path = pathlib.Path(entry["worktree"])
    head = entry.get("HEAD", "")
    branch_ref = entry.get("branch", "")
    branch = branch_ref[len("refs/heads/"):] if branch_ref.startswith("refs/heads/") else None
    detached = "detached" in entry

    record = {
        "path": str(path),
        "branch": branch,
        "head": head,
        "detached": detached,
        "exists": path.is_dir(),
        "is_main": _norm(path) == _norm(root),
        "process_scan_ok": process_scan_ok,
    }

    reasons = []
    if record["is_main"]:
        record.update(
            {
                "decision": "protected",
                "reasons": ["main worktree; never removed by this tool"],
                "tracked": [],
                "untracked": [],
                "ignored": [],
                "merged": True,
                "ahead": 0,
                "behind": 0,
                "idle_minutes": None,
                "size": {"bytes": 0, "files": 0},
            }
        )
        return record
    if not path.is_dir():
        record.update(
            {
                "decision": "prune",
                "reasons": ["worktree directory is missing; git worktree prune can drop the record"],
                "tracked": [],
                "untracked": [],
                "ignored": [],
                "merged": False,
                "ahead": 0,
                "behind": 0,
                "idle_minutes": None,
                "size": {"bytes": 0, "files": 0},
            }
        )
        return record

    # Re-read the live state from Git. The caller may be holding a manifest
    # entry captured minutes ago; lock, HEAD and branch must match now.
    live = actual_worktrees(root).get(_norm(path))
    if live is not None:
        record["locked"] = "locked" in live
        record["lock_reason"] = live.get("locked", "") or None
        if live.get("HEAD") and head and live["HEAD"] != head:
            reasons.append(f"HEAD changed since plan: {head[:12]} -> {live['HEAD'][:12]}")
        if live.get("branch") and branch_ref and live["branch"] != branch_ref:
            reasons.append(f"branch changed since plan: {branch_ref} -> {live['branch']}")
    else:
        record["locked"] = bool(entry.get("locked"))
        record["lock_reason"] = entry.get("locked", "") or None
        reasons.append("worktree no longer listed by git worktree list")

    tracked, untracked, ignored = _split_status(path)
    record["tracked"] = tracked
    record["untracked"] = untracked
    record["ignored_count"] = len(ignored)
    record["ignored"] = ignored[:20]
    record.update(_merge_state(root, head, base))

    newest = 0.0
    for dirpath, dirnames, filenames in os.walk(path, onerror=lambda _e: None):
        dirnames[:] = [d for d in dirnames if d != ".git"]
        for name in filenames:
            try:
                newest = max(newest, os.path.getmtime(os.path.join(dirpath, name)))
            except OSError:
                pass
    idle = None if newest == 0 else (time.time() - newest) / 60.0
    record["idle_minutes"] = None if idle is None else round(idle, 1)

    if record["locked"]:
        reasons.append("locked by git worktree lock")
    index_lock = actual_index_lock(path)
    if index_lock is not None and index_lock.exists():
        reasons.append(f"index.lock present: {index_lock}")
    if idle is not None and idle < idle_minutes:
        reasons.append(f"written {idle:.0f} min ago (< {idle_minutes} min idle window)")
    if processes:
        needle = _norm(path)
        hits = [cmd for cmd in processes if needle in _norm(cmd)]
        if hits:
            reasons.append(f"{len(hits)} running process(es) reference this path")
    if process_scan_ok is False:
        reasons.append("running process check failed: " + (process_scan_error or "unknown error"))
    elif process_scan_ok is None:
        # Explicit --skip-process-scan: informational only, not a blocker.
        reasons.append("process scan skipped (--skip-process-scan); cannot prove no process is active")

    if tracked:
        reasons.append(f"{len(tracked)} tracked change(s)")
    if untracked:
        reasons.append(f"{len(untracked)} untracked file(s)")

    bad_ignored = [i for i in ignored if not _ignored_allowed(i)]
    sensitive = [i for i in bad_ignored if _is_sensitive(i)]
    if bad_ignored:
        reasons.append("ignored content outside rebuildable caches: " + ", ".join(bad_ignored[:5]))
    if sensitive:
        reasons.append("sensitive ignored content: " + ", ".join(sensitive[:5]))

    blocking = bool(tracked or untracked or bad_ignored or sensitive)
    active = any(
        r.startswith((
            "locked", "index.lock", "written ", "running process",
            "HEAD changed", "branch changed", "worktree no longer listed",
        ))
        for r in reasons
    )
    if blocking or active:
        decision = "block"
    elif not record["merged"]:
        decision = "hold"
    else:
        decision = "reclaim"

    if decision == "hold":
        reasons.append(
            f"branch is not merged into {base} (ahead {record['ahead']}); "
            "reclaim keeps the branch, but needs --include-unmerged"
        )
    record["decision"] = decision
    record["reasons"] = reasons
    return record


def collect(root, base="master", idle_minutes=DEFAULT_IDLE_MINUTES, sizes=True, scan_processes=True):
    if scan_processes:
        processes = _process_command_lines()
        process_scan_ok, process_scan_error = True, None
    else:
        processes, process_scan_ok, process_scan_error = [], None, "process scan disabled (--skip-process-scan)"
    records = []
    for entry in list_worktrees(root):
        rec = classify(entry, root, base, idle_minutes=idle_minutes, processes=processes,
                       process_scan_ok=process_scan_ok, process_scan_error=process_scan_error)
        if sizes and rec.get("exists"):
            rec["size"] = _dir_size(rec["path"])
        elif "size" not in rec:
            rec["size"] = {"bytes": 0, "files": 0}
        records.append(rec)
    return records


def _ts():
    return _dt.datetime.now().strftime("%Y%m%d-%H%M%S")


def archive_root(root, override=None):
    if override:
        return pathlib.Path(override).resolve()
    env = os.environ.get("GOTORELAY_ARCHIVE_ROOT")
    if env:
        return pathlib.Path(env).resolve()
    return root / DEFAULT_ARCHIVE_DIRNAME


def write_plan(root, records, out_dir, include_unmerged):
    out_dir.mkdir(parents=True, exist_ok=True)
    plan_path = out_dir / f"worktree-plan-{_ts()}.json"
    payload = {
        "schema": SCHEMA_VERSION,
        "created_at": _dt.datetime.now().isoformat(timespec="seconds"),
        "repo_root": str(root),
        "base": "master",
        "include_unmerged": include_unmerged,
        "entries": records,
    }
    tmp = plan_path.with_suffix(".json.tmp")
    tmp.write_text(json.dumps(payload, indent=2), encoding="utf-8")
    os.replace(tmp, plan_path)
    return plan_path


def printable(records, base="master"):
    lines = []
    head = f"{'DECISION':8} {'BRANCH':34} {'AHEAD':>5} {'BEHIND':>6} {'DIRTY':>5} {'UNTR':>4} {'MB':>7}  PATH"
    lines.append(head)
    for rec in sorted(records, key=lambda r: (r["decision"], r["path"])):
        lines.append(
            f"{rec['decision']:8} {(rec['branch'] or '(detached)'):34.34} "
            f"{rec['ahead']:5d} {rec['behind']:6d} {len(rec['tracked']):5d} "
            f"{len(rec['untracked']):4d} {rec['size']['bytes']/1048576:7.1f}  {rec['path']}"
        )
    counts = {}
    for rec in records:
        counts[rec["decision"]] = counts.get(rec["decision"], 0) + 1
    lines.append("")
    lines.append("totals: " + ", ".join(f"{k}={v}" for k, v in sorted(counts.items())))
    selected = [r for r in records if r["decision"] == "reclaim"]
    lines.append(f"reclaimable size: {sum(r['size']['bytes'] for r in selected)/1048576:.1f} MB")
    return "\n".join(lines)


def cmd_status(args):
    root = repo_root()
    records = collect(root, idle_minutes=args.idle_minutes, sizes=not args.no_sizes,
                      scan_processes=not args.skip_process_scan)
    if args.json:
        print(json.dumps(records, indent=2))
    else:
        print(printable(records))
    return 0


def cmd_plan(args):
    root = repo_root()
    records = collect(root, idle_minutes=args.idle_minutes, sizes=not args.no_sizes,
                      scan_processes=not args.skip_process_scan)
    out_dir = archive_root(root, args.archive_root) / "worktree-manifests"
    plan_path = write_plan(root, records, out_dir, args.include_unmerged)
    if args.json:
        print(json.dumps({"plan": str(plan_path), "entries": records}, indent=2))
    else:
        print(printable(records))
        print(f"\nplan written to {plan_path}")
    return 0


def cmd_apply(args):
    root = repo_root()
    manifest = json.loads(pathlib.Path(args.manifest).read_text(encoding="utf-8"))
    if manifest.get("schema") != SCHEMA_VERSION:
        raise SystemExit(f"unsupported manifest schema: {manifest.get('schema')}")
    if pathlib.Path(manifest["repo_root"]).resolve() != root:
        raise SystemExit("manifest belongs to a different repository")

    idle_minutes = DEFAULT_IDLE_MINUTES if args.idle_minutes is None else args.idle_minutes
    include_unmerged = args.include_unmerged or manifest.get("include_unmerged", False)
    try:
        processes = _process_command_lines() if not args.skip_process_scan else []
        scan_ok = None if args.skip_process_scan else True
        scan_error = None
    except ProcessScanError as exc:
        # A failed process scan means we cannot prove the worktree is unused.
        # Refuse every removal instead of guessing that no process is active.
        print(f"refusing to apply: process scan failed: {exc}", file=sys.stderr)
        return 2
    results = []
    for rec in manifest.get("entries", []):
        if rec["decision"] not in ("reclaim", "hold"):
            results.append({**rec, "result": "skipped", "result_reason": "not selected by plan"})
            continue
        if rec["decision"] == "hold" and not include_unmerged:
            results.append({**rec, "result": "skipped", "result_reason": "unmerged; pass --include-unmerged"})
            continue

        if pathlib.Path(rec["path"]).resolve() == root or rec.get("is_main"):
            results.append({**rec, "result": "blocked", "result_reason": "main worktree is protected"})
            continue

        if not pathlib.Path(rec["path"]).exists():
            tip = git(root, "rev-parse", "--verify", rec["branch"] or rec["head"], check=False).stdout.strip()
            if tip == rec["head"]:
                results.append(
                    {**rec, "result": "already-removed", "result_reason": f"branch ref kept at {tip}"}
                )
            else:
                results.append(
                    {**rec, "result": "blocked", "result_reason": "path missing and branch ref moved"}
                )
            continue

        # === 关键修复：在实际执行前，重新核对索引锁、分支、HEAD 与进程 ===
        # 使用现行 Git 状态重新分类；如果现在被阻塞，则拒绝删除。
        # 这样可以防止“回收后变脏/活跃的 worktree 仍被回收”这种竞态。
        recheck_entry = {"worktree": rec["path"], "HEAD": rec["head"]}
        if rec.get("branch"):
            recheck_entry["branch"] = f"refs/heads/{rec['branch']}"
        if rec.get("detached"):
            recheck_entry["detached"] = ""
        rechecked = classify(
            recheck_entry,
            root,
            "master",
            idle_minutes=idle_minutes,
            processes=processes,
            process_scan_ok=scan_ok,
            process_scan_error=scan_error,
        )
        # 若现状依然为 reclaim，则继续；任意被阻塞或已变脏均原路返回。
        if rechecked["decision"] == "reclaim" or (
            rechecked["decision"] == "hold" and include_unmerged
            and not any(r.startswith(("locked", "index.lock", "written ", "running process",
                                      "HEAD changed", "branch changed", "worktree no longer listed"))
                        for r in rechecked["reasons"])
        ):
            il = actual_index_lock(pathlib.Path(rec["path"]))
            if il is not None and il.exists():
                results.append({**rec, "result": "blocked", "result_reason": f"index.lock present: {il}"})
                continue
        else:
            reason = "; ".join(rechecked["reasons"]) or "re-check failed"
            results.append({**rec, "result": "blocked", "result_reason": reason})
            continue

        branch_before = git(root, "rev-parse", "--verify", rec["branch"] or rec["head"], check=False).stdout.strip()
        if not args.yes:
            results.append({**rec, "result": "planned", "result_reason": "rerun with --yes to remove"})
            continue

        proc = git(root, "worktree", "remove", rec["path"], check=False)
        if proc.returncode != 0:
            results.append({**rec, "result": "failed", "result_reason": (proc.stderr or "").strip()})
            continue
        branch_after = git(root, "rev-parse", "--verify", rec["branch"] or rec["head"], check=False).stdout.strip()
        if branch_after != branch_before:
            results.append(
                {**rec, "result": "verify-failed", "result_reason": "branch ref changed during removal"}
            )
            continue
        results.append({**rec, "result": "removed", "result_reason": f"branch ref kept at {branch_before}"})

    # 重复 apply 不得覆盖历史恢复记录：保留旧 results 中 removed /
    # already-removed / verify-failed 等不可逆记录。
    previous = {
        r["path"]: r for r in manifest.get("results", [])
        if r.get("result") in ("removed", "already-removed", "verify-failed")
    }
    merged = []
    for r in results:
        if r["result"] == "already-removed" and r["path"] in previous:
            old = previous[r["path"]]
            keep = dict(old)
            keep["last_apply_result"] = "already-removed"
            merged.append(keep)
        else:
            merged.append(r)
    manifest["results"] = merged
    manifest["applied_at"] = _dt.datetime.now().isoformat(timespec="seconds")
    out = pathlib.Path(args.manifest)
    tmp = out.with_suffix(".json.tmp")
    tmp.write_text(json.dumps(manifest, indent=2), encoding="utf-8")
    os.replace(tmp, out)

    removed = [r for r in results if r["result"] == "removed"]
    print(f"removed {len(removed)} worktree(s); manifest updated: {out}")
    for r in results:
        print(f"  {r['result']:12} {r.get('branch') or r['head'][:12]:<34} {r['path']}")
    return 0 if all(r["result"] in ("removed", "skipped", "planned", "already-removed") for r in results) else 1


def cmd_restore(args):
    root = repo_root()
    manifest = json.loads(pathlib.Path(args.manifest).read_text(encoding="utf-8"))
    if pathlib.Path(manifest["repo_root"]).resolve() != root:
        raise SystemExit("manifest belongs to a different repository")
    removed = [r for r in manifest.get("results", []) if r["result"] == "removed"]
    if not removed:
        print("nothing to restore in this manifest")
        return 0
    failures = 0
    for rec in removed:
        path = pathlib.Path(rec["path"])
        if path.exists() and any(path.iterdir()):
            print(f"skip (path not empty): {path}")
            failures += 1
            continue
        if rec.get("branch"):
            proc = git(root, "worktree", "add", str(path), rec["branch"], check=False)
        else:
            proc = git(root, "worktree", "add", "--detach", str(path), rec["head"], check=False)
        if proc.returncode != 0:
            print(f"failed: {path}: {(proc.stderr or '').strip()}")
            failures += 1
            continue
        head = git(root, "-C", str(path), "rev-parse", "HEAD", check=False).stdout.strip()
        state = "ok" if head == rec["head"] else f"HEAD {head[:12]} != {rec['head'][:12]}"
        print(f"restored {rec.get('branch') or rec['head'][:12]} -> {path} ({state})")
        if head != rec["head"]:
            failures += 1
    return 0 if failures == 0 else 1


def cmd_verify(args):
    root = repo_root()
    records = collect(root, idle_minutes=args.idle_minutes, sizes=False,
                      scan_processes=not args.skip_process_scan)
    problems = []
    seen = set()
    for rec in records:
        if not rec.get("exists"):
            problems.append(f"missing worktree directory: {rec['path']}")
            continue
        if rec["path"] in seen:
            problems.append(f"duplicate worktree path: {rec['path']}")
        seen.add(rec["path"])
        if rec["head"] and not rec["merged"] and rec["decision"] == "reclaim":
            problems.append(f"unmerged worktree marked reclaim: {rec['path']}")
    for problem in problems:
        print(f"problem: {problem}")
    if not problems:
        print(f"ok: {len(records)} worktree record(s) consistent")
    return 1 if problems else 0


def build_parser():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = parser.add_subparsers(dest="command", required=True)

    def common(p):
        p.add_argument("--idle-minutes", type=int, default=DEFAULT_IDLE_MINUTES,
                       help="worktrees written more recently are treated as active (default 180)")
        p.add_argument("--skip-process-scan", action="store_true",
                       help="skip the running-process check (not recommended)")
        p.add_argument("--json", action="store_true")

    status = sub.add_parser("status", help="report every worktree and its classification")
    common(status)
    status.add_argument("--no-sizes", action="store_true")
    status.set_defaults(func=cmd_status)

    plan = sub.add_parser("plan", help="dry run; write a reclaim manifest")
    common(plan)
    plan.add_argument("--archive-root", default=None)
    plan.add_argument("--include-unmerged", action="store_true",
                      help="also select clean worktrees whose branch is not merged")
    plan.add_argument("--no-sizes", action="store_true")
    plan.set_defaults(func=cmd_plan)

    apply_ = sub.add_parser("apply", help="remove the worktrees selected by a manifest")
    apply_.add_argument("--manifest", required=True)
    apply_.add_argument("--yes", action="store_true", help="perform removal; otherwise only re-verify")
    apply_.add_argument("--include-unmerged", action="store_true")
    apply_.add_argument("--idle-minutes", type=int, default=None)
    apply_.add_argument("--skip-process-scan", action="store_true")
    apply_.set_defaults(func=cmd_apply)

    restore = sub.add_parser("restore", help="recreate worktrees recorded in a manifest")
    restore.add_argument("--manifest", required=True)
    restore.set_defaults(func=cmd_restore)

    verify = sub.add_parser("verify", help="check worktree bookkeeping for inconsistencies")
    verify.add_argument("--idle-minutes", type=int, default=DEFAULT_IDLE_MINUTES)
    verify.add_argument("--skip-process-scan", action="store_true")
    verify.set_defaults(func=cmd_verify)
    return parser


def main(argv=None):
    parser = build_parser()
    args = parser.parse_args(argv)
    try:
        return args.func(args)
    except GitError as exc:
        print(f"git error: {exc}", file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main())
