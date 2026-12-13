#!/usr/bin/env python3
"""One-shot account credential administration for GotoBot."""
import argparse
import base64
import json
import logging
import os
from pathlib import Path
import re
import sys
import tempfile
import time


ACCOUNT_ID = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,95}$")
PLATFORMS = ("bilibili", "acfun")


def cookie_path(root, platform, account):
    if platform not in PLATFORMS or not ACCOUNT_ID.fullmatch(account):
        raise ValueError("invalid platform or account id")
    root_path = Path(root).resolve()
    parent = root_path / platform
    parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    if parent.is_symlink() or parent.resolve() != (root_path / platform):
        raise ValueError("unsafe cookie directory")
    candidate = parent / (account + ".json")
    if candidate.is_symlink():
        raise ValueError("cookie symlink is not permitted")
    return candidate


def atomic_cookie_write(path, raw):
    """Keep the original credential file intact if serialization fails."""
    if path.is_symlink():
        raise ValueError("cookie symlink is not permitted")
    path.parent.mkdir(parents=True, mode=0o700, exist_ok=True)
    fd, name = tempfile.mkstemp(prefix=".cookie-", suffix=".tmp", dir=str(path.parent))
    try:
        if os.name == "posix":
            os.fchmod(fd, 0o600)
        with os.fdopen(fd, "w", encoding="utf-8") as output:
            json.dump(raw, output, ensure_ascii=False, indent=2)
            output.flush()
            os.fsync(output.fileno())
        if path.is_symlink():
            raise ValueError("cookie symlink is not permitted")
        from modules.credential_storage import backup_existing_cookie
        backup_existing_cookie(path)
        os.replace(name, path)
        if os.name == "posix":
            path.chmod(0o600)
    finally:
        if os.path.exists(name):
            os.unlink(name)


def status_local(path, platform):
    if not path.exists():
        return {"present": False, "format_ok": False}
    if path.is_symlink() or not path.is_file():
        raise ValueError("not a regular cookie file")
    if platform == "bilibili":
        from modules.bilibili_auth import load_credential_from_file
        load_credential_from_file(str(path))
    else:
        with path.open("r", encoding="utf-8") as handle:
            data = json.load(handle)
        if not isinstance(data, list) or not data:
            raise ValueError("invalid AcFun cookies")
        for item in data:
            if not isinstance(item, dict) or not item.get("name") or not item.get("value"):
                raise ValueError("invalid AcFun cookies")
            domain = str(item.get("domain") or "").lower().lstrip(".")
            if not domain or not (domain == "acfun.cn" or domain.endswith(".acfun.cn")):
                raise ValueError("invalid AcFun cookie domain")
    return {"present": True, "format_ok": True}


def acfun_session(path):
    import requests
    status_local(path, "acfun")
    session = requests.Session()
    session.headers.update({"Origin": "https://member.acfun.cn", "Referer": "https://member.acfun.cn/"})
    for item in json.loads(path.read_text(encoding="utf-8")):
        expiry = int(item.get("expirationDate", item.get("expires")) or 0)
        session.cookies.set(item["name"], item["value"], domain=item["domain"],
                            path=item.get("path", "/"), secure=bool(item.get("secure")),
                            expires=expiry if expiry > 0 else None)
    return session


def check_remote(path, platform):
    """Return only a boolean: remote API errors must never expose cookies."""
    if not status_local(path, platform)["format_ok"]:
        return {"status": "invalid"}
    if platform == "bilibili":
        from modules.bilibili_auth import load_credential_from_file, validate_credential_remote
        valid, _message = validate_credential_remote(load_credential_from_file(str(path)))
    else:
        with acfun_session(path) as session:
            response = session.get("https://member.acfun.cn/video/api/getMyChannels",
                                   timeout=15, allow_redirects=False)
            valid = response.status_code == 200 and response.json().get("result") == 0
    return {"status": "valid" if valid else "invalid"}


def import_cookie(args):
    """Credential bytes are accepted on stdin only, never CLI arguments."""
    path = cookie_path(args.cookie_root, args.platform, args.account)
    obj = json.load(sys.stdin)
    if not isinstance(obj, (list, dict)) or not obj:
        raise ValueError("cookie JSON must be a nonempty list or object")
    if args.platform == "acfun":
        if not isinstance(obj, list):
            raise ValueError("AcFun cookie JSON must be a list")
        for item in obj:
            if not isinstance(item, dict) or not item.get("name") or not item.get("value"):
                raise ValueError("invalid AcFun cookie entry")
            domain = str(item.get("domain") or "").lower().lstrip(".")
            if not domain or not (domain == "acfun.cn" or domain.endswith(".acfun.cn")):
                raise ValueError("invalid AcFun cookie domain")
    if args.platform == "bilibili":
        from modules.bilibili_auth import _parse_cookies_text, validate_credential, build_credential
        if isinstance(obj, list):
            for item in obj:
                if not isinstance(item, dict) or not item.get("name") or not item.get("value"):
                    raise ValueError("invalid Bilibili cookie entry")
                domain = str(item.get("domain") or "").lower().lstrip(".")
                if domain and not (domain == "bilibili.com" or domain.endswith(".bilibili.com")):
                    raise ValueError("invalid Bilibili cookie domain")
        cookies = _parse_cookies_text(json.dumps(obj))
        valid, _ = validate_credential(build_credential(cookies))
        if not valid:
            raise ValueError("missing Bilibili required cookie fields")
    atomic_cookie_write(path, obj)
    return {"saved": True, "account": args.account, "platform": args.platform}


def login(args):
    """One-shot QR session so no additional daemon or exposed HTTP endpoint."""
    target = cookie_path(args.cookie_root, args.platform, args.account)
    if args.platform == "bilibili":
        from modules.bilibili_auth import BilibiliQrLoginSession
        session = BilibiliQrLoginSession()
    else:
        from modules.acfun_auth import AcfunQrLoginSession
        session = AcfunQrLoginSession()
    # Save QR *outside* the repo and separate from account cookie storage.
    qr_path = Path(args.qr_file).resolve()
    if qr_path.exists():
        raise ValueError("QR output file already exists")
    qr_path.parent.mkdir(parents=True, exist_ok=True)
    payload = session.generate()
    raw = payload.get("image_base64", "")
    if raw.startswith("data:"):
        raw = raw.split(",", 1)[-1]
    blob = base64.b64decode(raw)
    with qr_path.open("xb") as handle:
        if os.name == "posix":
            os.chmod(qr_path, 0o600)
        handle.write(blob)
    print(json.dumps({"event": "qr_ready", "qr_file": str(qr_path)}), flush=True)
    deadline = time.monotonic() + min(max(args.timeout, 30), 180)
    while time.monotonic() < deadline:
        state = session.check_status(cookie_file=str(target))
        label = str(state.get("status", "")).lower()
        if label == "done":
            if not state.get("cookies_saved"):
                raise RuntimeError("QR login finished without a saved cookie")
            if os.name == "posix":
                target.chmod(0o600)
            return {"event": "login_complete", "platform": args.platform, "account": args.account}
        if label in ("failed", "timeout", "expired"):
            raise RuntimeError("QR login was not completed")
        time.sleep(2)
    raise TimeoutError("QR login timed out")


def main():
    # The authentication libraries can log complete API responses, including tokens.
    # The Go supervisor consumes the bridge's structured JSON output instead.
    logging.disable(logging.CRITICAL)
    parser = argparse.ArgumentParser(description="Publisher credentials")
    subs = parser.add_subparsers(dest="command", required=True)
    for command in ("status", "check", "import", "login", "list"):
        p = subs.add_parser(command)
        p.add_argument("--platform", required=True, choices=PLATFORMS)
        p.add_argument("--cookie-root", required=True)
        if command != "list":
            p.add_argument("--account", required=True)
        if command == "login":
            p.add_argument("--qr-file", required=True)
            p.add_argument("--timeout", type=int, default=120)
    args = parser.parse_args()
    try:
        if args.command == "list":
            directory = Path(args.cookie_root).resolve() / args.platform
            names = []
            if directory.is_dir() and not directory.is_symlink():
                names = sorted(p.stem for p in directory.glob("*.json")
                               if p.is_file() and not p.is_symlink() and ACCOUNT_ID.fullmatch(p.stem))
            result = {"accounts": names}
        elif args.command == "status":
            result = status_local(cookie_path(args.cookie_root, args.platform, args.account), args.platform)
        elif args.command == "check":
            result = check_remote(cookie_path(args.cookie_root, args.platform, args.account), args.platform)
        elif args.command == "import":
            result = import_cookie(args)
        elif args.command == "login":
            result = login(args)
        else:
            raise ValueError("unknown command")
        print(json.dumps(result, ensure_ascii=False), flush=True)
        return 0
    except Exception:
        # Failure may be after remote commit. Do not log tokens, paths or
        # exception details on a channel captured by the Go supervisor.
        print(json.dumps({"ok": False, "status": "uncertain_or_error"}), flush=True)
        return 2


if __name__ == "__main__":
    sys.exit(main())
