#!/usr/bin/env python3
"""Fixed extractor entrypoint INSIDE a Bubblewrap network/mount namespace.

Only the launcher calls this. No user argv, config, plugins, remote component
installation or host network access. The loopback relay connects solely to
the job's mounted Unix CONNECT socket; Go enforces the actual egress policy.
"""
import argparse
import importlib.metadata
import io
import os
from pathlib import Path
import re
import selectors
import socket
import socketserver
import stat
import subprocess
import sys
import tarfile
import tempfile
import threading

VERSIONS = {"gallery-dl": "1.32.3", "yt-dlp": "2026.10.26"}
MAX_FILES = 32
FORMAT = {".jpg", ".jpeg", ".png", ".mp4"}

def probe():
    if {name for _, name in socket.if_nameindex()} != {"lo"}:
        return 27
    if any(importlib.metadata.version(n) != v for n, v in VERSIONS.items()):
        return 27
    import gallery_dl, yt_dlp, requests  # verify SDK imports, not just metadata
    return 0

class Relay(socketserver.BaseRequestHandler):
    def handle(self):
        try:
            with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as remote:
                remote.settimeout(15)
                remote.connect("/proxy.sock")
                self.request.settimeout(30)
                with selectors.DefaultSelector() as sel:
                    sel.register(self.request, selectors.EVENT_READ, remote)
                    sel.register(remote, selectors.EVENT_READ, self.request)
                    while True:
                        events = sel.select(30)
                        if not events:
                            return
                        for key, _ in events:
                            data = key.fileobj.recv(16384)
                            if not data:
                                return
                            key.data.sendall(data)
        except OSError:
            return

class RelayServer(socketserver.ThreadingTCPServer):
    daemon_threads = True
    allow_reuse_address = False
    request_queue_size = 4

def build_command(platform, url, proxy, limit, low, high, cookie):
    # Every value is supplied by a typed server-side builder. No arbitrary
    # format, executable, cookie path, proxy, or option is accepted from MCP.
    prefix = [sys.executable, "-I", "-B", "-m"]
    if platform in ("x", "instagram"):
        args = prefix + ["gallery_dl", "--config-ignore", "--no-input",
                         "--proxy", proxy, "-D", "/work",
                         "--filename", "{media_id}_{num}.{extension}" if platform == "instagram" else "{tweet_id}_{num}.{extension}",
                         "-o", "retries=0", "-o", "extractor.cookies-update=false",
                         "-o", "extractor.*.postprocessors=[]"]
        if platform == "x":
            # The approved URL identifies one post; don't include repost/quote children.
            args += ["-o", "extractor.twitter.retweets=false", "-o", "extractor.twitter.quoted=false", "-o", "extractor.twitter.conversations=false", "-o", "extractor.twitter.expand=false", "-o", "extractor.twitter.articles=false", "-o", "extractor.twitter.cards=false",
                     "-o", "extractor.twitter.videos=true", "-o", "extractor.twitter.image-size=orig"]
        else:
            args += ["-o", "sleep-request=%g-%g" % (low, high),
                     "-o", "extractor.instagram.videos=merged",
                     "-o", "extractor.instagram.static-videos=false"]
    elif platform in ("youtube", "bilibili"):
        # Only progressive HTTPS MP4 is supported in the first safe release.
        # No DASH merge, HLS, playlists, JS runtime or remote code components.
        args = prefix + ["yt_dlp", "--ignore-config", "--no-config-locations", "--no-plugin-dirs",
                         "--no-js-runtimes", "--no-remote-components", "--no-playlist",
                         "--no-cache-dir", "--no-progress", "--no-mtime", "--no-part",
                         "--retries", "0", "--fragment-retries", "0", "--extractor-retries", "0",
                         "--socket-timeout", "20", "--fixup", "never",
                         "--max-filesize", str(limit), "--proxy", proxy,
                         "--format", "best[ext=mp4][protocol=https]",
                         "--output", "/work/%(id)s.%(ext)s"]
    else:
        raise ValueError("platform")
    if cookie:
        args += ["--cookies", "/tmp/selected.cookies"]
    return args + ["--", url]

def classify(output, code):
    text = output.lower()
    if re.search(r"\b429\b", text) or "rate limit" in text or "too many request" in text:
        return 21
    if any(x in text for x in ("challenge_required", "checkpoint_required", "challenge required", "checkpoint required")):
        return 22
    if "graphql" in text and any(x in text for x in ("error", "failed", "invalid", "schema", "unexpected")):
        return 23
    if re.search(r"\b403\b", text) or "forbidden" in text or re.search(r"\b401\b", text) or "unauthorized" in text:
        return 30
    if any(x in text for x in ( "login_required", "login required", "authentication required", "forbidden", "unauthorized", "not logged in", "sign in")):
        return 20
    if code or "[error]" in text or "error:" in text:
        return 26
    return 0

def safe_tar(root, out, limit):
    files = []
    total = 0
    for path in sorted(root.rglob("*")):
        info = path.lstat()
        if stat.S_ISDIR(info.st_mode):
            continue
        if not stat.S_ISREG(info.st_mode) or path.suffix.lower() not in FORMAT or info.st_nlink != 1:
            return 24
        total += info.st_size
        if info.st_size <= 0 or total > limit or len(files) >= MAX_FILES:
            return 25
        files.append((path, info.st_size))
    if not files:
        return 24
    with tarfile.open(fileobj=out, mode="w|", format=tarfile.USTAR_FORMAT) as archive:
        for i, (path, size) in enumerate(files, 1):
            name = "media-%03d%s" % (i, path.suffix.lower())
            member = tarfile.TarInfo(name)
            member.size = size
            member.mode = 0o600
            with path.open("rb") as stream:
                archive.addfile(member, stream)
    return 0

def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("platform", choices=["probe", "x", "instagram", "youtube", "bilibili"])
    parser.add_argument("--url", default="")
    parser.add_argument("--limit", type=int, default=64 * 1024 * 1024)
    parser.add_argument("--timeout", type=int, default=120)
    parser.add_argument("--sleep-min", type=float, default=30)
    parser.add_argument("--sleep-max", type=float, default=60)
    args = parser.parse_args()
    if not 1024 <= args.limit <= 64 * 1024 * 1024 or not 1 <= args.timeout <= 600:
        return 27
    if not 0 <= args.sleep_min <= args.sleep_max <= 3600:
        return 27
    if probe():
        return 27
    if args.platform == "probe":
        return 0
    # Resource bounds apply before the extractor (and any children) starts.
    import resource  # Linux-only runtime; pure helpers remain testable on Windows
    resource.setrlimit(resource.RLIMIT_CORE, (0, 0))
    resource.setrlimit(resource.RLIMIT_FSIZE, (args.limit, args.limit))
    resource.setrlimit(resource.RLIMIT_NOFILE, (128, 128))
    resource.setrlimit(resource.RLIMIT_AS, (512 * 1024 * 1024, 512 * 1024 * 1024))
    resource.setrlimit(resource.RLIMIT_CPU, (min(args.timeout, 120), min(args.timeout, 120) + 5))
    cookie = Path("/input/cookies").is_file()
    if cookie:
        Path("/tmp/selected.cookies").write_bytes(Path("/input/cookies").read_bytes())
        os.chmod("/tmp/selected.cookies", 0o600)
    with RelayServer(("127.0.0.1", 0), Relay) as relay:
        thread = threading.Thread(target=relay.serve_forever, daemon=True)
        thread.start()
        proxy = "http://127.0.0.1:%d" % relay.server_address[1]
        command = build_command(args.platform, args.url, proxy, args.limit, args.sleep_min, args.sleep_max, cookie)
        env = {"PATH": "/usr/bin:/bin", "HOME": "/tmp/home", "XDG_CONFIG_HOME": "/tmp/home",
               "XDG_CACHE_HOME": "/tmp/cache", "SSL_CERT_FILE": "/etc/ssl/certs/ca-certificates.crt",
               "HTTP_PROXY": proxy, "HTTPS_PROXY": proxy, "ALL_PROXY": proxy,
               "http_proxy": proxy, "https_proxy": proxy, "all_proxy": proxy, "NO_PROXY": "", "no_proxy": "",
               "LANG": "C.UTF-8"}
        try:
            with tempfile.TemporaryFile(dir="/tmp") as log:
                try:
                    result = subprocess.run(command, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=log,
                                            env=env, cwd="/work", timeout=args.timeout, check=False)
                except subprocess.TimeoutExpired:
                    return 28
                log.seek(max(0, log.tell() - 128 * 1024))
                code = classify(log.read().decode("utf-8", errors="replace"), result.returncode)
            if code:
                return code
            return safe_tar(Path("/work"), sys.stdout.buffer, args.limit)
        finally:
            relay.shutdown()

if __name__ == "__main__":
    try:
        sys.exit(main())
    except (OSError, ValueError, ImportError, importlib.metadata.PackageNotFoundError, tarfile.TarError):
        sys.exit(27)
