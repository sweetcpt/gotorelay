#!/usr/bin/env python3
"""Trusted host launcher for scoped media. Linux only. No arbitrary CLI."""
import argparse
import importlib.util
import os
from pathlib import Path
import re
import shutil
import stat
import subprocess
import sys
import tarfile
import tempfile

MAX_COOKIE = 4 * 1024 * 1024
OUTCOMES = {0: "ok", 20: "auth_expired", 21: "rate_limited", 22: "challenge", 23: "source_changed",
            24: "no_media", 25: "media_limit", 26: "failed", 27: "isolation_unavailable", 28: "timeout", 30: "access_denied"}
SAFE_NAME = re.compile(r"media-[0-9]{3}\.(?:jpg|jpeg|png|mp4)\Z")
COOKIE_DOMAINS = {"x": ("x.com", "twitter.com", "twimg.com"), "instagram": ("instagram.com",),
                  "youtube": ("youtube.com", "google.com"), "bilibili": ("bilibili.com",)}

def fixed_pool():
    path = Path(__file__).resolve().with_name("instagram_pool.py")
    spec = importlib.util.spec_from_file_location("gotorelay_instagram_pool", path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module

def sanitize_cookie(source, platform, target):
    info = source.lstat()
    if not stat.S_ISREG(info.st_mode) or info.st_size > MAX_COOKIE:
        raise ValueError("cookie input")
    data = source.read_bytes()
    if len(data) > MAX_COOKIE:
        raise ValueError("cookie input")
    rows = []
    for line in data.splitlines():
        if line.startswith(b"#HttpOnly_"):
            fields = line[len(b"#HttpOnly_"):].split(b"\t")
        elif line.startswith(b"#") or not line:
            continue
        else:
            fields = line.split(b"\t")
        if len(fields) != 7:
            raise ValueError("cookie format")
        host = fields[0].decode("ascii").lstrip(".").lower()
        if any(host == d or host.endswith("." + d) for d in COOKIE_DOMAINS[platform]):
            rows.append(line)
    if not rows:
        raise ValueError("no scoped cookies")
    target.write_bytes(b"# Netscape HTTP Cookie File\n" + b"\n".join(rows) + b"\n")
    target.chmod(0o600)

def sandbox_command(args, cookie):
    if sys.platform != "linux":
        raise ValueError("kernel isolation is Linux only")
    python = Path(sys.executable)
    root = Path(sys.prefix).resolve()
    # Only a dedicated venv or system Python. Never mount /home, /opt, /, or
    # an arbitrary runtime tree. A private venv must have its own pyvenv.cfg.
    cmd = [args.bwrap, "--unshare-user", "--unshare-net", "--unshare-pid",
           "--unshare-ipc", "--unshare-uts", "--disable-userns", "--cap-drop", "ALL",
           "--die-with-parent", "--new-session", "--clearenv",
           "--ro-bind", "/usr", "/usr", "--symlink", "usr/lib", "/lib",
           "--symlink", "usr/lib64", "/lib64", "--symlink", "usr/bin", "/bin",
           "--proc", "/proc", "--dev", "/dev", "--dir", "/input",
           "--size", str(16 * 1024 * 1024), "--tmpfs", "/tmp",
           "--size", str(args.limit + 8 * 1024 * 1024), "--tmpfs", "/work",
           "--ro-bind", "/etc/ssl/certs", "/etc/ssl/certs",
           "--setenv", "PATH", "/usr/bin:/bin", "--setenv", "HOME", "/tmp/home",
           "--setenv", "LANG", "C.UTF-8", "--chdir", "/work"]
    if root != Path("/usr") and not root.is_relative_to("/usr"):
        if not (root / "pyvenv.cfg").is_file() or root == root.parent or len(root.parts) < 3:
            raise ValueError("not a dedicated venv")
        cmd += ["--ro-bind", str(root), str(root)]
    guest = Path(__file__).resolve().with_name("scoped_media_guest.py")
    cmd += ["--ro-bind", str(guest), "/input/guest.py"]
    if args.platform != "probe":
        proxy = Path(args.proxy_socket)
        if not stat.S_ISSOCK(proxy.lstat().st_mode):
            raise ValueError("proxy socket")
        cmd += ["--ro-bind", str(proxy), "/proxy.sock"]
    if cookie:
        cmd += ["--ro-bind", str(cookie), "/input/cookies"]
    cmd += ["--", str(python), "-I", "-B", "/input/guest.py", args.platform,
            "--url", args.url, "--limit", str(args.limit), "--timeout", str(args.timeout),
            "--sleep-min", str(args.sleep_min), "--sleep-max", str(args.sleep_max)]
    return cmd

def unpack(archive, output, limit):
    output.mkdir(mode=0o700)
    total = 0
    names = set()
    with tarfile.open(fileobj=archive, mode="r|") as tar:
        for member in tar:
            if (not member.isfile() or member.pax_headers or not SAFE_NAME.fullmatch(member.name)
                    or member.name in names or len(names) >= 32 or member.size <= 0):
                raise ValueError("invalid output member")
            total += member.size
            if total > limit:
                raise ValueError("media size")
            names.add(member.name)
            with tar.extractfile(member) as source, (output / member.name).open("xb") as dest:
                remaining = member.size
                while remaining:
                    chunk = source.read(min(65536, remaining))
                    if not chunk:
                        raise ValueError("truncated media")
                    dest.write(chunk)
                    remaining -= len(chunk)
                dest.flush()
                os.fsync(dest.fileno())
    if not names:
        raise ValueError("empty output")

def run_sandbox(args, cookie_path):
    with tempfile.TemporaryDirectory(prefix="gr-scoped-cookie-") as tmp:
        cookie = None
        if cookie_path:
            cookie = Path(tmp) / "selected.cookies"
            sanitize_cookie(Path(cookie_path), args.platform, cookie)
        command = sandbox_command(args, cookie)
        # The entire extractor's stderr is discarded. The guest communicates
        # only a fixed exit classification. A bounded tar is exported from the
        # private tmpfs after successful extraction; host files are never mounted writable.
        env = {"PATH": "/usr/bin:/bin", "LANG": "C.UTF-8", "HOME": str(tmp)}
        with tempfile.TemporaryFile() as spool:
            with subprocess.Popen(command, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                                  stderr=subprocess.DEVNULL, env=env) as child:
                total = 0
                try:
                    while True:
                        chunk = child.stdout.read(65536)
                        if not chunk:
                            break
                        total += len(chunk)
                        if total > args.limit + 2 * 1024 * 1024:
                            child.kill()
                            child.wait()
                            return 25
                        spool.write(chunk)
                    code = child.wait(timeout=5)
                finally:
                    if child.poll() is None:
                        child.kill()
                        child.wait()
            if code != 0:
                return code if code in OUTCOMES else 27
            if args.platform == "probe":
                return 0
            spool.seek(0)
            unpack(spool, Path(args.output), args.limit)
            return 0

def main():
    p = argparse.ArgumentParser()
    p.add_argument("platform", choices=["probe", "x", "instagram", "youtube", "bilibili"])
    p.add_argument("--bwrap", required=True)
    p.add_argument("--proxy-socket", default="")
    p.add_argument("--url", default="")
    p.add_argument("--output", default="")
    p.add_argument("--limit", type=int, default=64 * 1024 * 1024)
    p.add_argument("--timeout", type=int, default=120)
    p.add_argument("--cookie", default="")
    p.add_argument("--pool", default="")
    p.add_argument("--source", default="manual-download")
    p.add_argument("--operation", default="probe")
    p.add_argument("--sleep-min", type=float, default=30)
    p.add_argument("--sleep-max", type=float, default=60)
    args = p.parse_args()
    if (sys.platform != "linux" or not Path(args.bwrap).is_absolute() or
            not 1024 <= args.limit <= 64 * 1024 * 1024 or not 1 <= args.timeout <= 600):
        return 27
    if args.pool:
        if args.platform != "instagram" or args.cookie:
            return 27
        mod = fixed_pool()
        pool = mod.InstagramPool(args.pool, spacing=(args.sleep_min, args.sleep_max), lock_wait=15)
        def invoke(cookie):
            code = run_sandbox(args, cookie)
            # Reuse the existing pool's exact outcome semantics. An unknown
            # error is not a reason to switch accounts or resume the pool.
            outcome = {0: "ok", 20: "auth_expired", 21: "rate_limited", 22: "challenge",
                       23: "source_changed", 28: "timeout", 30:"access_denied"}.get(code, "failed")
            return code, outcome
        try:
            return pool.run(args.source, args.operation, invoke)
        except mod.PoolBlocked:
            return 29
    return run_sandbox(args, args.cookie)

if __name__ == "__main__":
    try:
        sys.exit(main())
    except (OSError, ValueError, KeyError, TypeError, tarfile.TarError, subprocess.SubprocessError):
        sys.exit(27)
