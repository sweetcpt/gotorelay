"""Shared Instagram request gate for Monitor and the Go downloader adapter."""

import argparse
import http.cookiejar
import hashlib
import json
import math
import os
import random
import re
import sys
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request
from contextlib import contextmanager
from pathlib import Path


class PoolBlocked(RuntimeError):
    """A bounded reason safe to log without exposing provider output."""

GLOBAL_STOPS = {"rate_limited", "challenge", "access_denied", "source_changed"}
INSTAGRAM_LOGIN_URL = "https://www.instagram.com/graphql/query/?query_hash=d6f4427fbe92d846298cf93df0b937d3&variables=%7B%7D"
INSTAGRAM_USER_AGENT = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"


def _absolute(value):
    path = Path(value)
    if not path.is_absolute():
        raise ValueError("Instagram pool paths must be absolute")
    return path.resolve()


def _generation(value):
    if type(value) is not int or value < 0:
        raise ValueError("invalid Instagram pool recovery generation")
    return value


def _cookie(directory, name):
    if not isinstance(name, str) or not name.endswith(".cookies") or Path(name).name != name:
        raise ValueError("invalid Instagram Cookie filename")
    path = directory / name
    if path.is_symlink() or not path.is_file():
        raise ValueError("Instagram Cookie file unavailable")
    identities = set()
    expirations = []
    for row in path.read_text(encoding="utf-8-sig").splitlines():
        fields = row.removeprefix("#HttpOnly_").split("\t")
        if len(fields) != 7 or fields[0].lower().lstrip(".") != "instagram.com":
            continue
        if fields[5] == "ds_user_id" and re.fullmatch(r"[0-9]+", fields[6]):
            identities.add(fields[6])
        elif fields[5] == "sessionid" and fields[6] and fields[4].isdigit():
            expirations.append(int(fields[4]))
    if len(identities) != 1 or not expirations:
        raise ValueError("Instagram Cookie must contain a session and exactly one login ID")
    return path, identities.pop(), any(expires == 0 or expires > time.time() for expires in expirations)


def _load_manifest(path):
    conf = json.loads(path.read_text(encoding="utf-8"))
    directory = _absolute(conf["cookie_dir"])
    accounts = {}
    identities = set()
    for entry in conf["accounts"]:
        key = entry["id"]
        if not isinstance(key, str) or not re.fullmatch(r"[a-z0-9][a-z0-9_-]{0,63}", key) or key in accounts:
            raise ValueError("invalid or duplicate Instagram account ID")
        cookie, identity, unexpired = _cookie(directory, entry["cookie"])
        snapshots = entry.get("snapshots", [])
        if not isinstance(snapshots, list):
            raise ValueError("Instagram snapshots must be a list")
        if identity in identities or any(_cookie(directory, f)[1] != identity for f in snapshots):
            raise ValueError("Instagram Cookie account and snapshot identities disagree")
        identities.add(identity)
        accounts[key] = (cookie, _generation(entry.get("resume_generation", 0)), identity, unexpired)
    raw_bindings = conf.get("bindings", {})
    bindings = {key.strip().lower(): value for key, value in raw_bindings.items()}
    if (not accounts or len(bindings) != len(raw_bindings) or "" in bindings
            or any(key not in accounts for key in bindings.values())):
        raise ValueError("invalid Instagram pool accounts or bindings")
    state = _absolute(conf["state_file"])
    if state == path or state.is_relative_to(directory):
        raise ValueError("Instagram pool state must be outside the Cookie directory and manifest")
    return state, _generation(conf.get("resume_generation", 0)), accounts, bindings


@contextmanager
def _locked(path, wait):
    fd = os.open(path, os.O_CREAT | os.O_RDWR, 0o600)
    with os.fdopen(fd, "r+b", buffering=0) as handle:
        if os.name == "nt":
            import msvcrt

            def acquire():
                handle.seek(0)
                msvcrt.locking(handle.fileno(), msvcrt.LK_NBLCK, 1)
        else:
            import fcntl

            def acquire():
                fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)

        deadline = time.monotonic() + wait
        while True:
            try:
                acquire()
                break
            except OSError as exc:
                if time.monotonic() >= deadline:
                    raise PoolBlocked("busy") from exc
                time.sleep(max(0, min(0.1, deadline - time.monotonic())))
        # Closing the descriptor releases the kernel lock. Never unlink the file.
        yield


def monitor_owner(seen_file):
    path = Path(seen_file).resolve()
    path.parent.mkdir(parents=True, exist_ok=True)
    return _locked(path.with_name(path.name + ".monitor-lock"), 0)


def _write(path, state):
    tmp = path.with_name(path.name + ".tmp")
    fd = os.open(tmp, os.O_CREAT | os.O_WRONLY | os.O_TRUNC, 0o600)
    with os.fdopen(fd, "w", encoding="utf-8") as handle:
        json.dump(state, handle, sort_keys=True, allow_nan=False)
        handle.flush()
        os.fsync(handle.fileno())
    os.replace(tmp, path)
    if os.name != "nt":
        directory = os.open(path.parent, os.O_RDONLY | os.O_DIRECTORY)
        try:
            os.fsync(directory)
        finally:
            os.close(directory)


def _hash(value):
    return hashlib.sha256(value.encode("utf-8")).hexdigest()


def classify_instagram_session(status, data):
    """Classify the response using the MIT sdp-downloader session classifier."""
    if status == 429:
        return "rate_limited"
    if isinstance(data, dict):
        if data.get("message") in {"challenge_required", "checkpoint_required"}:
            return "challenge_required"
        if data.get("message") == "login_required":
            return "invalid"
        payload = data.get("data")
        if status == 200 and isinstance(payload, dict) and "user" in payload:
            user = payload["user"]
            if isinstance(user, dict) and user.get("username"):
                return "valid"
            if user is None:
                return "invalid"
    return "unknown"


class _NoInstagramRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, request, fp, code, message, headers, new_url):
        return None


def _instagram_auth_cookies(path):
    jar = http.cookiejar.MozillaCookieJar(str(path))
    try:
        jar.load(ignore_discard=True, ignore_expires=True)
    except (http.cookiejar.LoadError, OSError, ValueError):
        return None, "invalid_format"
    now = time.time()
    cookies = {}
    expired_session = False
    for cookie in jar:
        domain = cookie.domain.lstrip(".").lower()
        if domain != "instagram.com":
            continue
        if cookie.name == "sessionid" and cookie.expires and cookie.expires <= now:
            expired_session = True
            continue
        if cookie.expires and cookie.expires <= now:
            continue
        if not cookie.name or not cookie.value or any(char in cookie.value for char in "\r\n;"):
            return None, "invalid_format"
        cookies[cookie.name] = cookie.value
    if not cookies.get("sessionid"):
        return None, "invalid" if expired_session else "missing_fields"
    return cookies, ""


def _request_instagram_login(path, opener=None):
    cookies, error = _instagram_auth_cookies(path)
    if error:
        return 0, {"message": error}
    request = urllib.request.Request(INSTAGRAM_LOGIN_URL, method="GET")
    request.add_header("User-Agent", INSTAGRAM_USER_AGENT)
    request.add_header("Accept", "application/json, text/plain, */*")
    request.add_header("Cookie", "; ".join(f"{name}={value}" for name, value in cookies.items()))
    opener = opener or urllib.request.build_opener(_NoInstagramRedirect())
    try:
        if callable(opener) and not hasattr(opener, "open"):
            response = opener(request, timeout=15)
        else:
            response = opener.open(request, timeout=15)
        try:
            status = getattr(response, "status", None)
            if status is None:
                status = response.getcode()
            raw = response.read(65537)
        finally:
            close = getattr(response, "close", None)
            if close:
                close()
    except urllib.error.HTTPError as response:
        try:
            status = response.code
            raw = response.read(65537)
        finally:
            response.close()
    except Exception:  # noqa: BLE001 - network errors are unknown, never invalid
        return 0, None
    if len(raw) > 65536:
        return status, None
    try:
        data = json.loads(raw.decode("utf-8"))
    except (UnicodeError, ValueError):
        data = None
    return status, data


def _readonly_pool_state(state_path, generation, account_id, account_generation):
    try:
        state = json.loads(state_path.read_text(encoding="utf-8"))
    except FileNotFoundError:
        return "ready"
    except (OSError, ValueError, TypeError):
        return "pool_paused"
    if (not isinstance(state, dict) or state.get("version") != 1 or type(state.get("generation")) is not int
            or state["generation"] < 0 or state["generation"] > generation
            or not isinstance(state.get("accounts", {}), dict)
            or not isinstance(state.get("discoveries", {}), dict)):
        return "pool_paused"
    if state.get("in_flight"):
        return "pool_busy"
    if state.get("pause") and generation <= state["generation"]:
        return "pool_paused"
    saved = state.get("accounts", {}).get(account_id, {})
    if not isinstance(saved, dict):
        return "pool_paused"
    saved_generation = saved.get("generation", account_generation)
    try:
        saved_generation = _generation(saved_generation)
    except ValueError:
        return "pool_paused"
    if saved_generation > account_generation:
        return "pool_paused"
    blocked = saved.get("blocked", False)
    if type(blocked) is not bool:
        return "pool_paused"
    if blocked and account_generation <= saved_generation:
        return "pool_paused"
    try:
        wait = float(state.get("next_request", 0) or 0) - time.time()
    except (TypeError, ValueError, OverflowError):
        return "pool_paused"
    if not math.isfinite(wait) or wait > 3600:
        return "pool_paused"
    if wait > 0:
        return "pool_busy"
    return "ready"


def check_cookie_login(manifest, account_id, expected_filename, opener=None, lock_wait=15, state_gate=True):
    """Run one explicit Instagram probe under the same pool lock as collection.

    state_gate=False is reserved for the Go SQLite owner, which performs the
    authoritative pause/generation check before invoking this Cookie-only probe.
    """
    pool = InstagramPool(manifest, spacing=(0, 0), lock_wait=lock_wait)
    with _locked(pool.lock, pool.lock_wait):
        state_path, generation, accounts, _ = _load_manifest(pool.manifest)
        if state_path != pool.state:
            return {"status": "pool_paused"}
        selected = accounts.get(account_id)
        if selected is None or selected[0].name != expected_filename:
            return {"status": "unknown"}
        cookie, account_generation, _, unexpired = selected
        if state_gate:
            gate = _readonly_pool_state(state_path, generation, account_id, account_generation)
            if gate != "ready":
                return {"status": gate}
        if not unexpired:
            return {"status": "invalid"}
        status, data = _request_instagram_login(cookie, opener)
        return {"status": classify_instagram_session(status, data)}


def _instagram_cookie_identity(raw):
    try:
        text = raw.decode("utf-8-sig")
    except UnicodeError as exc:
        raise ValueError("Instagram Cookie encoding is invalid") from exc
    identities = set()
    expirations = []
    valid_rows = 0
    for original in text.splitlines():
        line = original.removeprefix("#HttpOnly_")
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        fields = line.split("\t")
        if (len(fields) != 7 or fields[1] not in {"TRUE", "FALSE"}
                or fields[3] not in {"TRUE", "FALSE"} or not fields[2].startswith("/")
                or not fields[5] or not fields[6]):
            raise ValueError("Instagram Cookie format is invalid")
        domain = fields[0].lower().lstrip(".")
        if domain != "instagram.com" and not domain.endswith(".instagram.com"):
            raise ValueError("Instagram Cookie contains another site")
        valid_rows += 1
        if domain == "instagram.com" and fields[5] == "ds_user_id" and re.fullmatch(r"[0-9]+", fields[6]):
            identities.add(fields[6])
        if domain == "instagram.com" and fields[5] == "sessionid":
            if not fields[4].isdigit():
                raise ValueError("Instagram Cookie expiry is invalid")
            expirations.append(int(fields[4]))
    if valid_rows == 0 or len(identities) != 1 or not expirations:
        raise ValueError("Instagram Cookie must contain a session and one login identity")
    if not any(expiry == 0 or expiry > time.time() for expiry in expirations):
        raise ValueError("Instagram Cookie session is expired")
    return identities.pop()


def _atomic_write_private(path, raw):
    path = Path(path)
    path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    fd, temporary = tempfile.mkstemp(prefix="." + path.name + ".", suffix=".tmp", dir=path.parent)
    try:
        if os.name != "nt":
            os.fchmod(fd, 0o600)
        with os.fdopen(fd, "wb") as handle:
            handle.write(raw)
            handle.flush()
            os.fsync(handle.fileno())
        os.replace(temporary, path)
        if os.name != "nt":
            directory = os.open(path.parent, os.O_RDONLY | os.O_DIRECTORY)
            try:
                os.fsync(directory)
            finally:
                os.close(directory)
    finally:
        try:
            os.unlink(temporary)
        except FileNotFoundError:
            pass


def replace_account_cookie(manifest, account_id, expected_filename, raw, lock_wait=15):
    """Replace one pool member under the shared lock without changing recovery state."""
    pool = InstagramPool(manifest, spacing=(0, 0), lock_wait=lock_wait)
    with _locked(pool.lock, pool.lock_wait):
        state_path, _, accounts, _ = _load_manifest(pool.manifest)
        if state_path != pool.state:
            raise ValueError("Instagram pool state path changed")
        selected = accounts.get(account_id)
        if selected is None or selected[0].name != expected_filename:
            raise ValueError("Instagram account mapping changed")
        path, _, current_identity, _ = selected
        info = path.lstat()
        if path.is_symlink() or not path.is_file() or info.st_size > 16 * 1024 * 1024:
            raise ValueError("Instagram Cookie file is unavailable")
        replacement_identity = _instagram_cookie_identity(raw)
        if replacement_identity != current_identity:
            raise ValueError("Instagram Cookie identity does not match the selected account")
        original = path.read_bytes()
        backup_name = f"{path.name}.bak.{time.time_ns()}_cookie_update"
        backup_path = path.with_name(backup_name)
        if backup_path.exists():
            raise ValueError("Instagram Cookie backup already exists")
        _atomic_write_private(backup_path, original)
        _atomic_write_private(path, raw)
        return {"backup_file_name": backup_name}


def rollback_account_cookie(manifest, account_id, expected_filename, backup_name, lock_wait=15):
    """Restore a pool member from its backup under the same pool lock."""
    pool = InstagramPool(manifest, spacing=(0, 0), lock_wait=lock_wait)
    with _locked(pool.lock, pool.lock_wait):
        state_path, _, accounts, _ = _load_manifest(pool.manifest)
        if state_path != pool.state:
            raise ValueError("Instagram pool state path changed")
        selected = accounts.get(account_id)
        if selected is None or selected[0].name != expected_filename:
            raise ValueError("Instagram account mapping changed")
        path, _, current_identity, _ = selected
        if (not isinstance(backup_name, str) or Path(backup_name).name != backup_name
                or not backup_name.startswith(path.name + ".bak.") or "_cookie_update" not in backup_name):
            raise ValueError("Instagram Cookie backup name is invalid")
        backup = path.with_name(backup_name)
        info = backup.lstat()
        if backup.is_symlink() or not backup.is_file() or info.st_size > 16 * 1024 * 1024:
            raise ValueError("Instagram Cookie backup is unavailable")
        raw = backup.read_bytes()
        if _instagram_cookie_identity(raw) != current_identity:
            raise ValueError("Instagram Cookie backup identity does not match the selected account")
        _atomic_write_private(path, raw)


def classify_outcome(stderr, returncode):
    # Only inspect diagnostic output. Numeric tokens alone can be media IDs.
    message = stderr.lower()
    if re.search(r"\b429\b|rate.?limit|too many requests", message):
        return "rate_limited"
    if re.search(r"challenge|required checkpoint|checkpoint|feedback_required|suspicious|account.{0,20}(locked|suspended|disabled)", message):
        return "challenge"
    if re.search(r"\b403\b|\bforbidden\b", message):
        return "access_denied"
    if re.search(r"session (has )?expired|login[ _]required", message):
        return "auth_expired"
    if re.search(r"\b401\b|unauthorized|authentication required", message):
        return "access_denied"
    if "graphql" in message and re.search(r"error|failed|invalid|unexpected|schema", message):
        return "source_changed"
    return "failed" if returncode else "ok"


class InstagramPool:
    def __init__(self, manifest, spacing=(30, 60), lock_wait=900):
        self.manifest = _absolute(manifest)
        self.state, _, _, _ = _load_manifest(self.manifest)
        low, high = spacing
        if not all(math.isfinite(n) for n in (low, high, lock_wait)) or not 0 <= low <= high <= 3600 or lock_wait <= 0:
            raise ValueError("invalid Instagram pool timing")
        self.spacing = spacing
        self.lock_wait = lock_wait
        self.state.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
        self.lock = self.state.with_name(self.state.name + ".pool-lock")

    def _read(self, generation):
        try:
            raw = self.state.read_text(encoding="utf-8")
        except FileNotFoundError:
            return {"version": 1, "generation": generation, "accounts": {}, "discoveries": {}}
        state = json.loads(raw)
        if (state["version"] != 1 or _generation(state["generation"]) > generation
                or not isinstance(state["accounts"], dict) or not isinstance(state["discoveries"], dict)):
            raise PoolBlocked("invalid_state")
        if generation > state["generation"]:
            state.update(generation=generation, pause="", in_flight=None)
        if state.get("in_flight"):
            state.update(pause="interrupted", in_flight=None)
            _write(self.state, state)
        if state.get("pause"):
            reason = state["pause"]
            raise PoolBlocked(reason if reason in GLOBAL_STOPS | {"interrupted"} else "invalid_state")
        return state

    def run(self, source, operation, invoke, discovery_interval=0):
        source = source.strip().lower()
        with _locked(self.lock, self.lock_wait):
            state_path, generation, accounts, bindings = _load_manifest(self.manifest)
            if state_path != self.state:
                raise PoolBlocked("state_path_changed")
            state = self._read(generation)
            # Assign before considering health. Retries never switch accounts.
            account = bindings.get(source) or max(accounts, key=lambda key: _hash(source + "\0" + key))
            cookie, resume, identity, unexpired = accounts[account]
            saved = state["accounts"].setdefault(account, {})
            fingerprint = _hash(identity)
            if saved.get("login", fingerprint) != fingerprint:
                raise PoolBlocked("account_identity_changed")
            previous_resume = _generation(saved.get("generation", resume))
            if previous_resume > resume:
                raise PoolBlocked("stale_account_generation")
            if previous_resume < resume:
                saved.update(generation=resume, blocked=False)
            if saved.get("blocked"):
                raise PoolBlocked("auth_expired")
            if not unexpired:
                saved.update(login=fingerprint, generation=resume, blocked=True, last_outcome="auth_expired",
                             last_failure=time.time())
                _write(self.state, state)
                raise PoolBlocked("auth_expired")
            op_digest = _hash(operation)
            now = time.time()
            if discovery_interval:
                last = float(state["discoveries"].get(op_digest, 0))
                if now < last + discovery_interval:
                    raise PoolBlocked("discovery_already_claimed")
            wait = float(state.get("next_request", 0)) - now
            if not math.isfinite(wait) or wait > 3600:
                raise PoolBlocked("invalid_cooldown")
            if wait > 0:
                time.sleep(wait)
            now = time.time()
            saved.update(login=fingerprint, generation=resume, last_used=now)
            if discovery_interval:
                # Discovery claims span submission time and survive Monitor restarts.
                state["discoveries"] = {k: v for k, v in state["discoveries"].items() if now - v < 7 * 86400}
                state["discoveries"][op_digest] = now
            state["in_flight"] = {"account": account, "operation": op_digest, "started": now}
            _write(self.state, state)
            # An unexpected exception leaves the durable in-flight marker intact.
            result, outcome = invoke(cookie)
            finished = time.time()
            saved.update(last_outcome=outcome, last_finished=finished)
            saved["last_success" if outcome == "ok" else "last_failure"] = finished
            if outcome == "auth_expired":
                saved["blocked"] = True
            elif outcome in GLOBAL_STOPS:
                state["pause"] = outcome
            state.update(in_flight=None, next_request=time.time() + random.uniform(*self.spacing))
            _write(self.state, state)
            return result

    def gallery(self, source, operation, command, timeout, discovery_interval=0):
        def invoke(cookie):
            try:
                result = subprocess.run(
                    [command[0], "--cookies", str(cookie), "-o", "extractor.cookies-update=false", *command[1:]],
                    capture_output=True, text=True, encoding="utf-8", errors="replace", timeout=timeout,
                )
            except subprocess.TimeoutExpired:
                return ("timeout", ""), "timeout"
            except OSError:
                return ("launch_failed", ""), "launch_failed"
            outcome = classify_outcome(result.stderr, result.returncode)
            return (outcome, result.stdout if outcome == "ok" else ""), outcome

        return self.run(source, operation, invoke, discovery_interval)


MAX_DISCOVERY_BYTES = 8 * 1024 * 1024


def _cookie_admin_main(argv):
    parser = argparse.ArgumentParser(add_help=True)
    parser.add_argument("operation", choices=("check", "check-cookie", "replace", "rollback"))
    parser.add_argument("manifest")
    parser.add_argument("account_id")
    parser.add_argument("expected_filename")
    parser.add_argument("backup_name", nargs="?")
    args = parser.parse_args(argv)
    try:
        if args.operation in {"check", "check-cookie"}:
            result = check_cookie_login(args.manifest, args.account_id, args.expected_filename, state_gate=args.operation == "check")
            print(json.dumps({"status": result["status"]}, separators=(",", ":")))
            return 0
        if args.operation == "replace":
            raw = sys.stdin.buffer.read(4 * 1024 * 1024 + 1)
            if len(raw) > 4 * 1024 * 1024:
                parser.exit(1, "Instagram Cookie is too large\n")
            result = replace_account_cookie(args.manifest, args.account_id, args.expected_filename, raw)
            print(json.dumps(result, separators=(",", ":")))
            return 0
        if not args.backup_name:
            parser.exit(2, "Instagram Cookie backup is required\n")
        rollback_account_cookie(args.manifest, args.account_id, args.expected_filename, args.backup_name)
        print("{}")
        return 0
    except PoolBlocked as exc:
        if args.operation in {"check", "check-cookie"}:
            status = "pool_busy" if str(exc) == "busy" else "pool_paused"
            print(json.dumps({"status": status}, separators=(",", ":")))
            return 0
        parser.exit(1, "Instagram shared-pool operation is unavailable\n")
    except (OSError, ValueError, KeyError, TypeError):
        if args.operation in {"check", "check-cookie"}:
            print('{"status":"unknown"}')
            return 0
        parser.exit(1, "Instagram shared-pool operation was rejected\n")


def main():
    if sys.argv[1:2] == ["--cookie-admin"]:
        return _cookie_admin_main(sys.argv[2:])
    parser = argparse.ArgumentParser()
    parser.add_argument("manifest")
    parser.add_argument("source")
    parser.add_argument("operation")
    parser.add_argument("sleep_min", type=float)
    parser.add_argument("sleep_max", type=float)
    parser.add_argument("timeout", type=float)
    parser.add_argument("--discovery-interval", type=float, default=0)
    parser.add_argument("command", nargs=argparse.REMAINDER)
    args = parser.parse_args()
    try:
        pool = InstagramPool(args.manifest, spacing=(args.sleep_min, args.sleep_max))
        outcome, output = pool.gallery(args.source, args.operation, args.command, args.timeout,
                                       args.discovery_interval)
    except PoolBlocked as exc:
        outcome = str(exc)
    except (OSError, ValueError, KeyError, TypeError):
        outcome = "configuration_or_state_error"
    if outcome != "ok":
        parser.exit(1, f"Instagram pool: {outcome}\n")
    if args.operation.startswith("discover:"):
        if len(output.encode("utf-8")) > MAX_DISCOVERY_BYTES:
            parser.exit(1, "Instagram pool: discovery_output_too_large\n")
        sys.stdout.write(output)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
