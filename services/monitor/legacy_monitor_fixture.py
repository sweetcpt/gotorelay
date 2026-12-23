#!/usr/bin/env python3
"""X, Instagram and YouTube monitor driven by canonical People bindings.

Public identities come from people[].bindings. Login cookies remain in
server-side monitor configuration. Every accepted item carries stable
site/account/content_id metadata for tgbot delivery routing.
"""
import threading
import hashlib, html, json, logging, os, random, re, shutil, subprocess, sys, time
import urllib.request, urllib.parse
from datetime import datetime, timedelta, timezone
from pathlib import Path

from instagram_pool import InstagramPool, PoolBlocked, monitor_owner
from control import (MonitorControl, current_operation_id, manual_forward_headers,
                     scan_discovered, scan_item, scan_task_accepted)

try:
    import yaml
except ImportError:
    print("ERROR: pip install pyyaml", file=sys.stderr); sys.exit(1)

logging.basicConfig(
    level=logging.INFO, datefmt="%Y-%m-%d %H:%M:%S",
    format="%(asctime)s [monitor] %(message)s",
    handlers=[logging.StreamHandler(sys.stdout)],
)
log = logging.getLogger()
PROGRAM_DIR = Path(__file__).parent.resolve()


def _data_root():
    """Return the unified data root only when explicitly configured."""
    raw = os.environ.get("GOTORELAY_DATA_DIR", "").strip()
    return Path(raw).expanduser().resolve() if raw else None


DATA_ROOT = _data_root()
DIR = (DATA_ROOT / "monitor") if DATA_ROOT else PROGRAM_DIR

# ── 配置 ──────────────────────────────────────────
def monitor_config_path():
    """Prefer the unified data config, falling back to a legacy program-side file."""
    primary = DIR / "config.yaml"
    if DATA_ROOT is None or primary.is_file():
        return primary
    legacy = PROGRAM_DIR / "config.yaml"
    return legacy if legacy.is_file() else primary


def _rebase_path(value, base):
    if value in (None, ""):
        return value
    path = Path(str(value)).expanduser()
    return str(path if path.is_absolute() else base / path)


def _rebase_config_paths(cfg):
    """Resolve relative runtime paths against the data directory when enabled."""
    if DATA_ROOT is None or not isinstance(cfg, dict):
        return cfg
    if "seen_urls_file" in cfg:
        cfg["seen_urls_file"] = _rebase_path(cfg["seen_urls_file"], DIR)
    instagram = cfg.get("instagram")
    if isinstance(instagram, dict):
        for key in ("session_state_file", "baseline_file", "cookies_dir", "pool_manifest"):
            if key in instagram:
                instagram[key] = _rebase_path(instagram[key], DIR)
    youtube = cfg.get("youtube")
    if isinstance(youtube, dict) and "cookies_file" in youtube:
        youtube["cookies_file"] = _rebase_path(youtube["cookies_file"], DIR)
    control = cfg.get("mcp_control")
    if isinstance(control, dict) and "directory" in control:
        control["directory"] = _rebase_path(control["directory"], DIR)
    return cfg


def load_config():
    """Load the monitor YAML on every scheduling rebuild."""
    with open(monitor_config_path()) as f:
        cfg = yaml.safe_load(f) or {}
    return _rebase_config_paths(cfg)


def profile_handle(platform, raw):
    """Normalize a configured public profile locator, never invent an ID."""
    value = str(raw or "").strip()
    if platform not in ("x", "instagram"):
        return value.lstrip("@")
    if value.startswith(("https://", "http://")):
        parsed = urllib.parse.urlparse(value)
        hosts = {"x": ("x.com", "www.x.com", "twitter.com", "www.twitter.com"),
                 "instagram": ("instagram.com", "www.instagram.com")}
        parts = [segment for segment in parsed.path.split("/") if segment]
        if parsed.hostname not in hosts[platform] or len(parts) != 1 or parsed.query or parsed.fragment:
            return ""
        value = parts[0]
    value = value.lstrip("@")
    pattern = r"[A-Za-z0-9_]{1,15}" if platform == "x" else r"[A-Za-z0-9._]{1,30}"
    if not re.fullmatch(pattern, value):
        return ""
    return value


def unique_social_identities(platform, identities):
    """Do not schedule the same social handle twice via legacy shadow bindings."""
    if platform not in ("x", "instagram"):
        return identities
    groups = {}
    for identity in identities:
        key = identity["username"].casefold()
        groups.setdefault(key, []).append(identity)
    result = []
    for key, rows in groups.items():
        if len(rows) == 1:
            result.append(rows[0])
            continue
        owners = {(row["person_id"], row["account_id"].casefold()) for row in rows}
        if len(owners) != 1:
            log.error("%s 来源 @%s 存在跨人物或路由账号冲突，停止该来源的重复轮询", platform, key)
            continue
        canonical = [row for row in rows if row.get("source_id")]
        if len(canonical) == 1:
            chosen = canonical[0]
        else:
            chosen = sorted(rows, key=lambda row: row["binding_id"])[0]
        log.warning("%s 来源 @%s 有 %d 条等价绑定，本轮只启用一条", platform, key, len(rows))
        result.append(chosen)
    return result


def configured_identities(cfg, platform):
    """Return enabled monitored identities from canonical People bindings.

    The legacy ``targets`` list remains a fallback for older panel versions.
    Login cookies are intentionally not part of this model: they identify the
    downloader session, not the public account/person being monitored.
    """
    identities = []
    people = cfg.get("people") or []
    if people:
        for person in people:
            if not isinstance(person, dict) or not person.get("enabled", True):
                continue
            name = str(person.get("display_name") or person.get("id") or "未命名人物").strip()
            for binding in person.get("bindings") or []:
                if not isinstance(binding, dict) or not binding.get("enabled", True):
                    continue
                if str(binding.get("platform") or "").strip().lower() != platform:
                    continue
                account_id = str(binding.get("account_id") or "").strip()
                handle = profile_handle(platform, binding.get("handle") or account_id)
                if not account_id or not handle:
                    log.error("%s 绑定 %s 的公开主页地址无效，跳过", platform, binding.get("id", ""))
                    continue
                identities.append({
                    "person_id": str(person.get("id") or "").strip(),
                    "binding_id": str(binding.get("id") or "").strip(),
                    "source_id": str(binding.get("source_id") or "").strip(),
                    "name": name,
                    "display_name": str(binding.get("display_name") or handle).strip(),
                    "account_id": account_id,
                    "username": handle,
                })
        return unique_social_identities(platform, identities)

    # Backwards-compatible projection used before canonical People existed.
    legacy_keys = {
        "x": "x_username",
        "instagram": "ins_username",
        "youtube": "youtube_channel_id",
    }
    legacy_key = legacy_keys.get(platform)
    if not legacy_key:
        return []
    for target in cfg.get("targets") or []:
        if not isinstance(target, dict) or target.get("enabled", True) is False:
            continue
        username = profile_handle(platform, target.get(legacy_key))
        if not username:
            continue
        identities.append({
            "person_id": str(target.get("person_id") or "").strip(),
            "binding_id": "",
            "name": str(target.get("name") or username).strip(),
            "display_name": username,
            "account_id": username,
            "username": username,
        })
    return unique_social_identities(platform, identities)

# ── 去重 ──────────────────────────────────────────
_seen: set = set()
_seen_file = ""

def init_seen(path):
    """Load the deduplication journal and quarantine malformed JSON."""
    global _seen, _seen_file
    _seen_file = path
    # Always start from a clean set: keeping stale in-memory history when the
    # file is absent would silently suppress pushes for content that is no
    # longer recorded on disk.
    _seen = set()
    os.makedirs(os.path.dirname(path) or ".", exist_ok=True)
    if os.path.exists(path):
        try:
            with open(path) as f:
                history = json.load(f)
            if not isinstance(history, list) or any(not isinstance(url, str) for url in history):
                raise ValueError("seen 历史格式不是 URL 列表")
            _seen = set(history)
            log.info(f"已加载 {len(_seen)} 条历史")
        except (json.JSONDecodeError, ValueError, OSError, TypeError) as e:
            # Never resume from an empty journal: old accepted posts would be
            # treated as new and sent again. Preserve the evidence in place.
            raise RuntimeError("seen 历史不可读取；停止采集以防重复投递，请先恢复或核对状态") from e

def is_new(url):
    """Pure check; call mark_seen() only after the push actually succeeded,
    so a failed push gets retried on the next poll instead of being lost."""
    return url not in _seen

def mark_seen(url):
    """Persist an item only after tgbot accepted the push."""
    # Persist immediately: a crash between push and a delayed save would
    # otherwise re-push the same content after restart.
    _seen.add(url)
    save_seen()

def save_seen():
    """Atomically replace the deduplication journal."""
    # Atomic replace: a plain "w" open truncates the real file first, so a
    # crash mid-write left behind a half JSON document that killed the next
    # startup.
    tmp = f"{_seen_file}.tmp"
    with open(tmp, "w") as f:
        json.dump(sorted(_seen), f)
        f.flush()
        os.fsync(f.fileno())
    os.replace(tmp, _seen_file)

# ── Instagram 固定会话 / 跨进程风控门禁 ──────────
class InstagramStopError(RuntimeError):
    """A provider risk/auth failure that requires explicit human recovery."""

    def __init__(self, reason):
        self.reason = str(reason or "provider_risk")
        super().__init__(self.reason)


class InstagramSession:
    """Pin one Instagram cookie and coordinate it through a durable shared gate.

    The state file and its atomic mkdir lock are intentionally compatible with
    the Go downloader.  This prevents legacy discovery and TG media download
    from using the same login session concurrently.  A leftover lock is never
    auto-deleted after a crash: an operator must first confirm no process still
    owns it.
    """

    VERSION = 1

    def __init__(self, cfg):
        self.cfg = cfg
        self.session_id = str(cfg.get("session_id") or "").strip()
        state_file = str(cfg.get("session_state_file") or "").strip()
        if not self.session_id:
            raise ValueError("Instagram 必须配置非敏感 session_id，用于跨进程会话门禁")
        if not state_file:
            raise ValueError("Instagram 必须配置 session_state_file，用于跨进程限频与风控暂停")
        self.state_file = Path(state_file)
        self.lock = threading.Lock()
        self.cookie_file = self._select_cookie_file(cfg)
        self._ensure_parent()

    def _select_cookie_file(self, cfg):
        cookies_dir = Path(str(cfg.get("cookies_dir") or "").strip())
        if not cookies_dir.is_dir():
            raise ValueError("Instagram Cookie 目录不可用")
        files = sorted(p.resolve() for p in cookies_dir.iterdir() if p.is_file() and p.name.endswith(".cookies"))
        configured = str(cfg.get("cookie_file") or "").strip()
        if configured:
            candidate = Path(configured)
            if not candidate.is_absolute():
                candidate = cookies_dir / candidate
            candidate = candidate.resolve()
            if candidate.parent != cookies_dir.resolve() or candidate not in files:
                raise ValueError("Instagram cookie_file 必须指向 cookies_dir 内现有的 .cookies 文件")
            return str(candidate)
        if len(files) != 1:
            raise ValueError("Instagram 存在多个 Cookie 时必须显式配置 cookie_file；禁止自动轮换")
        return str(files[0])

    def _ensure_parent(self):
        self.state_file.parent.mkdir(parents=True, exist_ok=True)

    def _initial_state(self):
        return {
            "version": self.VERSION,
            "session_id": self.session_id,
            "status": "ready",
            "reason": "",
            "paused_at": "",
            "next_request_not_before": 0,
        }

    def _read_state(self):
        if not self.state_file.exists():
            return self._initial_state()
        try:
            state = json.loads(self.state_file.read_text(encoding="utf-8"))
        except (OSError, json.JSONDecodeError) as exc:
            raise RuntimeError("Instagram 会话状态不可读取；停止采集并保留现场") from exc
        if not isinstance(state, dict) or state.get("version") != self.VERSION:
            raise RuntimeError("Instagram 会话状态版本异常；停止采集并保留现场")
        if str(state.get("session_id") or "") != self.session_id:
            raise RuntimeError("Instagram session_id 与现有会话状态不匹配；禁止覆盖或自动切换账号")
        if state.get("status") not in ("ready", "paused"):
            raise RuntimeError("Instagram 会话状态值异常；停止采集并保留现场")
        return state

    def _write_state(self, state):
        tmp = self.state_file.with_name(self.state_file.name + ".tmp")
        with open(tmp, "w", encoding="utf-8") as f:
            json.dump(state, f, ensure_ascii=False, sort_keys=True)
            f.flush()
            os.fsync(f.fileno())
        os.replace(tmp, self.state_file)

    def acquire(self):
        if not self.lock.acquire(blocking=False):
            raise RuntimeError("Instagram 会话正在使用")
        try:
            if not self.state_file.exists():
                self._write_state(self._read_state())
            state = self._read_state()
            if state.get("status") == "paused":
                raise RuntimeError("Instagram 会话已暂停")
            wait_until = float(state.get("next_request_not_before", 0) or 0)
            delay = wait_until - time.time()
            if delay > 0:
                log.info("Instagram 全局会话门禁等待 %.1f 秒", delay)
                time.sleep(delay)
            return state
        except Exception:
            self.release()
            raise

    def complete(self, low_seconds, high_seconds):
        state = self._read_state()
        if state.get("status") == "ready":
            state["next_request_not_before"] = time.time() + random.uniform(low_seconds, high_seconds)
            self._write_state(state)

    def pause(self, reason):
        state = self._read_state()
        changed = state.get("status") != "paused" or state.get("reason") != reason
        state.update({
            "status": "paused",
            "reason": str(reason),
            "paused_at": datetime.now(timezone.utc).isoformat(),
            "next_request_not_before": 0,
        })
        self._write_state(state)
        return changed

    def release(self):
        self.lock.release()


class InstagramBaselineStore:
    """Keep first-run feed/reel observations separate from delivery history."""

    VERSION = 1

    def __init__(self, path):
        raw_path = str(path or "").strip()
        if not raw_path:
            raise ValueError("Instagram baseline_file 未配置")
        self.path = Path(raw_path)
        self.path.parent.mkdir(parents=True, exist_ok=True)
        if self.path.exists():
            try:
                self.data = json.loads(self.path.read_text(encoding="utf-8"))
            except (OSError, json.JSONDecodeError) as exc:
                raise RuntimeError("Instagram baseline 状态不可读取；停止以防历史内容批量重发") from exc
            if not isinstance(self.data, dict) or self.data.get("version") != self.VERSION or not isinstance(self.data.get("accounts"), dict):
                raise RuntimeError("Instagram baseline 状态格式异常；停止以防历史内容批量重发")
        else:
            self.data = {"version": self.VERSION, "accounts": {}}

    def _save(self):
        tmp = self.path.with_name(self.path.name + ".tmp")
        with open(tmp, "w", encoding="utf-8") as f:
            json.dump(self.data, f, ensure_ascii=False, sort_keys=True)
            f.flush()
            os.fsync(f.fileno())
        os.replace(tmp, self.path)

    def ensure_initial_feed_baseline(self, account_id, content_ids):
        key = str(account_id).casefold()
        if key in self.data["accounts"]:
            return False
        if not content_ids:
            return True
        self.data["accounts"][key] = {"feed_reels": sorted(set(content_ids))}
        self._save()
        return True

    def is_initial_feed_item(self, account_id, content_id):
        row = self.data["accounts"].get(str(account_id).casefold()) or {}
        return str(content_id) in set(row.get("feed_reels") or [])

# ── tgbot API ────────────────────────────────────
ACCEPTED_FORWARD_STATES = frozenset(
    ("queued", "pending", "downloading", "uploading", "done", "cleanup_pending", "cleaned")
)


def forward_accepted(response, expected_id=None):
    """Only durable accepted task states count; pending is NOT delivery."""
    if not isinstance(response, dict) or response.get("status") not in ACCEPTED_FORWARD_STATES:
        return False
    # A source-identifiable request must receive its exact durable task ID.
    # Otherwise a partial/misrouted response must not advance seen history.
    return not expected_id or response.get("id") == expected_id


class _ManualNoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def _manual_forward_url(url):
    # Exact loopback endpoint: no DNS, URL credentials, proxy or redirects
    # for the signed owner-only channel.
    import ipaddress
    try:
        parsed = urllib.parse.urlsplit(url)
        return (parsed.scheme == "http" and
                ipaddress.ip_address(parsed.hostname).is_loopback and
                parsed.port is not None and parsed.username is None and
                parsed.password is None and parsed.path == "/forward" and
                not parsed.query and not parsed.fragment)
    except (ValueError, TypeError):
        return False


def _forward_open(req, timeout, manual):
    if not manual:
        return urllib.request.urlopen(req, timeout=timeout)
    if not _manual_forward_url(req.full_url):
        raise ValueError("manual_forward_endpoint_denied")
    return urllib.request.build_opener(
        urllib.request.ProxyHandler({}), _ManualNoRedirect()
    ).open(req, timeout=timeout)


def tgbot_send_text(api_url, chat_id, text, token=None, source=None):
    """发送纯文字消息到频道，并携带稳定来源身份供 tgbot 路由。"""
    payload = {"text": text, "chat_id": chat_id,
               "target": {"kind": "channel", "id": chat_id}}
    if source:
        payload["source"] = source
    body = json.dumps(payload).encode()
    req = urllib.request.Request(api_url, data=body,
                                 headers={"Content-Type": "application/json"})
    operation_id = current_operation_id()
    if operation_id:
        if not _manual_forward_url(api_url):
            return False
        for header, value in manual_forward_headers(body).items():
            req.add_header(header, value)
    if token:
        req.add_header("X-Auth-Token", token)
    try:
        with _forward_open(req, timeout=30, manual=bool(operation_id)) as r:
            resp = json.loads(r.read(65537) if operation_id else r.read())
            expected = None
            if operation_id:
                parts = [str((source or {}).get(k) or "").strip() for k in ("site", "account", "content_id")]
                if not all(parts):
                    return False
                expected = "source-forward-" + hashlib.sha256(
                    "\x00".join([parts[0].lower(), parts[1].lower(), parts[2]]).encode()
                ).hexdigest()[:32]
            accepted = forward_accepted(resp, expected)
            if accepted and expected:
                scan_task_accepted(expected)
            return accepted
    except Exception as e:
        log.warning(f"  GotoBot text 失败: {e}"); return False

def tgbot_send_url(api_url, chat_id, url, token=None, source=None, caption=None, return_task_id=False):
    """发送 URL 让 tgbot 下载媒体，并携带稳定来源身份供多平台交付。"""
    payload = {"url": url, "chat_id": chat_id,
               "target": {"kind": "channel", "id": chat_id}}
    if source:
        payload["source"] = source
        # One stable GET task per social post. A timed-out POST must not
        # create another publication when retried or after a restart.
        parts = [str(source.get(k) or "").strip() for k in ("site", "account", "content_id")]
        if all(parts):
            digest = hashlib.sha256("\x00".join([parts[0].lower(), parts[1].lower(), parts[2]]).encode()).hexdigest()[:32]
            payload["id"] = "legacy-social-get-" + digest
    if caption:
        payload["text"] = caption
    body = json.dumps(payload).encode()
    req = urllib.request.Request(api_url, data=body,
                                 headers={"Content-Type": "application/json"})
    operation_id = current_operation_id()
    if operation_id:
        if not _manual_forward_url(api_url):
            return False
        for header, value in manual_forward_headers(body).items():
            req.add_header(header, value)
    if token:
        req.add_header("X-Auth-Token", token)
    try:
        with _forward_open(req, timeout=60, manual=bool(operation_id)) as r:
            resp = json.loads(r.read(65537) if operation_id else r.read())
            status = resp.get("status", "")
            if forward_accepted(resp, payload.get("id")):
                if operation_id and payload.get("id"):
                    scan_task_accepted(payload["id"])
                if status != "done" and status != "cleaned":
                    log.info("  GotoBot 已受理任务 %s (状态 %s，非交付回执)", resp.get("id") or payload.get("id"), status)
                return (resp.get("id") or payload.get("id")) if return_task_id else True
            log.warning(f"  GotoBot url 异常: {resp}")
            return False
    except Exception as e:
        log.warning(f"  GotoBot url 失败: {e}"); return False


def notify_stage(cfg, character, platform, stage, status="reported", task_id="", error=""):
    """Submit one structured stage event; notification trouble never affects task handling."""
    if current_operation_id():
        return False
    tg = cfg.get("tgbot") or {}
    base = str(tg.get("url") or "").strip()
    if not base:
        return False
    notify_url = base.rsplit("/forward", 1)[0] + "/notify" if "/forward" in base else base.rstrip("/") + "/notify"
    payload = {
        "character": str(character or "unknown"),
        "platform": str(platform or "source"),
        "stage": str(stage),
        "occurred_at": datetime.now(timezone.utc).isoformat(),
        "status": status,
    }
    if task_id:
        payload["task_id"] = str(task_id)
    if error:
        payload["error"] = " ".join(str(error).split())[:200]
    req = urllib.request.Request(
        notify_url,
        data=json.dumps(payload).encode(),
        headers={"Content-Type": "application/json"},
    )
    if tg.get("token"):
        req.add_header("X-Auth-Token", tg["token"])
    try:
        with urllib.request.urlopen(req, timeout=5):
            return True
    except Exception as exc:
        log.warning("阶段通知未入队 (%s/%s): %s", platform, stage, exc)
        return False

def tgbot_health(api_url):
    """Check that the local GotoBot API is reachable before monitoring starts."""
    try:
        url = api_url.replace("/forward", "/health")
        with urllib.request.urlopen(url, timeout=5) as r:
            return json.loads(r.read()).get("ok") is True
    except Exception: return False

# ── Twitter oEmbed ───────────────────────────────
def fetch_oembed(tweet_url):
    """Fetch bounded public tweet text through the X oEmbed endpoint."""
    """通过 Twitter oEmbed API 获取推文作者 + 文字内容"""
    try:
        api = "https://publish.twitter.com/oembed?url=" + urllib.parse.quote(tweet_url)
        req = urllib.request.Request(api)
        with urllib.request.urlopen(req, timeout=15) as r:
            data = json.loads(r.read())
        # 从 HTML 提取纯文本
        raw_html = data.get("html", "")
        # blockquote 里的 <p> 标签内容
        m = re.search(r'<p[^>]*>(.*?)</p>', raw_html, re.DOTALL)
        if m:
            text = m.group(1)
        else:
            text = ""
        # HTML entities + 去标签
        text = html.unescape(text)
        text = re.sub(r'<br\s*/?>', '\n', text)
        text = re.sub(r'<a[^>]*href="([^"]*)"[^>]*>[^<]*</a>', r'\1', text)
        text = re.sub(r'<[^>]+>', '', text)
        text = text.strip()

        author = data.get("author_name", "")
        return author, text
    except Exception as e:
        log.warning(f"  oEmbed 失败: {e}")
        return "", ""

# ── gallery-dl 下载提取 ─────────────────────────
def gallery_dl_download(gd, url, cookies, outdir, limit=8, config_file=None, extra_args=None):
    """Run gallery-dl without a shell and return newly downloaded media paths."""
    """下载媒体文件到临时目录, 返回 (文件列表, 是否cookies失效)"""
    os.makedirs(outdir, exist_ok=True)
    cmd = [gd, "-D", outdir, "--range", f"1-{limit}"]
    if cookies: cmd += ["--cookies", cookies]
    if config_file: cmd += ["--config", config_file]
    if extra_args: cmd += extra_args
    cmd.append(url)
    try:
        r = subprocess.run(cmd, capture_output=True, text=True, timeout=300)
    except subprocess.TimeoutExpired as exc:
        shutil.rmtree(outdir, ignore_errors=True)
        raise RuntimeError("gallery-dl 扫描超时，不是无更新") from exc
    except FileNotFoundError as exc:
        shutil.rmtree(outdir, ignore_errors=True)
        raise RuntimeError("gallery-dl 不存在，无法扫描") from exc

    stderr = r.stderr or ""
    lowered = stderr.lower()
    cookie_dead = any(k in lowered for k in
                      ("authrequired", "401 unauthorized", "403 forbidden",
                       "login required", "authentication required", "session expired"))
    if cookie_dead:
        log.warning("  gallery-dl 平台鉴权失败，不能认定为无新内容")
        shutil.rmtree(outdir, ignore_errors=True)
        return [], True

    files = []
    if os.path.exists(outdir):
        files = sorted(os.listdir(outdir))

    # A non-zero exit with nothing downloaded is a real failure (429, DNS,
    # extractor error). It used to be reported as "no updates", so rate limits
    # and outages stayed invisible and never triggered an account switch.
    if r.returncode != 0:
        shutil.rmtree(outdir, ignore_errors=True)
        if any(k in lowered for k in ("429", "ratelimit", "rate limit", "too many requests")):
            raise RuntimeError("gallery-dl 平台限流 (429)，不是正常无更新")
        if "500 internal server error" in lowered:
            raise RuntimeError("gallery-dl 上游 HTTP 500，需检查提取器版本和平台 API")
        raise RuntimeError(f"gallery-dl 扫描失败 (exit {r.returncode})，不是正常无更新")

    return files, False


def validate_gallery_dl_for_instagram(gd):
    """Fail closed when the configured gallery-dl lacks the required CLI surface."""
    try:
        version = subprocess.run([gd, "--version"], capture_output=True, text=True, timeout=15)
        help_result = subprocess.run([gd, "--help"], capture_output=True, text=True, timeout=15)
    except (OSError, subprocess.TimeoutExpired) as exc:
        raise RuntimeError("gallery-dl 无法执行，Instagram 采集停止") from exc
    if version.returncode != 0 or help_result.returncode != 0:
        raise RuntimeError("gallery-dl 版本/帮助检查失败，Instagram 采集停止")
    raw_version = (version.stdout or "").strip().splitlines()[0] if (version.stdout or "").strip() else ""
    if not re.search(r"\d+\.\d+(?:\.\d+)?", raw_version):
        raise RuntimeError("gallery-dl 版本字符串无法识别，Instagram 采集停止")
    help_text = help_result.stdout or ""
    for option in ("--post-range", "--simulate", "--resolve-json", "--cookies"):
        if option not in help_text:
            raise RuntimeError(f"当前 gallery-dl 缺少必要参数 {option}，Instagram 采集停止")
    return raw_version


def _gallery_messages(raw):
    """Decode both historical JSON-array and newer JSONL message output."""
    raw = str(raw or "").strip()
    if not raw:
        return []

    def normalize(value):
        if not isinstance(value, list) or not value:
            raise ValueError("gallery-dl JSON 不是消息数组")
        if isinstance(value[0], list):
            return value
        return [value]

    try:
        return normalize(json.loads(raw))
    except (json.JSONDecodeError, ValueError):
        messages = []
        for line in raw.splitlines():
            line = line.strip()
            if not line:
                continue
            try:
                messages.extend(normalize(json.loads(line)))
            except (json.JSONDecodeError, ValueError) as exc:
                raise RuntimeError("gallery-dl Instagram JSON 输出无法解析；禁止当作无更新") from exc
        return messages


def _metadata_value(meta, *keys):
    for key in keys:
        value = meta.get(key) if isinstance(meta, dict) else None
        if value is not None and str(value).strip():
            return str(value).strip()
    return ""


def _instagram_item_key(meta):
    kind = _metadata_value(meta, "type").lower()
    if kind == "story":
        return _metadata_value(meta, "media_id")
    # Shortcodes are stable canonical URL IDs and also collapse a Reel that is
    # returned by both the posts and reels child extractors.
    return _metadata_value(meta, "post_shortcode", "shortcode", "post_id", "media_id", "id")


def _instagram_original_url(username, content_id, kind, meta):
    candidate = _metadata_value(meta, "post_url", "url")
    if candidate:
        try:
            parsed = urllib.parse.urlparse(candidate)
            if parsed.scheme in ("http", "https") and parsed.hostname in ("instagram.com", "www.instagram.com"):
                return candidate.split("?", 1)[0].split("#", 1)[0]
        except ValueError:
            pass
    escaped = urllib.parse.quote(str(content_id), safe="")
    if kind == "story":
        return f"https://www.instagram.com/stories/{urllib.parse.quote(username, safe='')}/{escaped}/"
    if kind == "reel":
        return f"https://www.instagram.com/reel/{escaped}/"
    return f"https://www.instagram.com/p/{escaped}/"


def _instagram_published_at(meta):
    raw = _metadata_value(meta, "date", "post_date")
    if not raw:
        return ""
    if raw.isdigit():
        try:
            return datetime.fromtimestamp(int(raw), timezone.utc).isoformat()
        except (ValueError, OSError, OverflowError):
            return ""
    normalized = raw.replace("Z", "+00:00")
    try:
        parsed = datetime.fromisoformat(normalized)
        if parsed.tzinfo is None:
            parsed = parsed.replace(tzinfo=timezone.utc)
        return parsed.astimezone(timezone.utc).isoformat()
    except ValueError:
        return raw[:64]


def parse_instagram_gallery_output(raw, username):
    """Return one traceable logical item per Story/Post/Reel, with carousel count."""
    items = {}
    order = []
    current = {}
    for message in _gallery_messages(raw):
        if not isinstance(message, list) or len(message) < 2:
            raise RuntimeError("gallery-dl Instagram 消息格式异常；禁止当作无更新")
        try:
            code = int(message[0])
        except (TypeError, ValueError) as exc:
            raise RuntimeError("gallery-dl Instagram 消息代码异常") from exc
        if code == -1:
            raise RuntimeError("gallery-dl Instagram extractor 返回错误消息")
        if code not in (2, 3):
            continue
        if code == 2:
            meta = message[1] if isinstance(message[1], dict) else {}
            current = dict(meta)
            if _metadata_value(meta, "type").lower() == "story" and not _metadata_value(meta, "media_id"):
                continue
            media_url = ""
        else:
            if len(message) < 3:
                raise RuntimeError("gallery-dl Instagram URL 消息缺少 metadata")
            meta = dict(current)
            if isinstance(message[2], dict):
                meta.update(message[2])
            media_url = str(message[1] or "").strip()

        content_id = _instagram_item_key(meta)
        if not content_id:
            continue
        raw_kind = _metadata_value(meta, "type").lower()
        kind = "story" if raw_kind == "story" else ("reel" if raw_kind == "reel" else "post")
        item = items.get(content_id)
        if item is None:
            item = {
                "content_id": content_id,
                "kind": kind,
                "url": _instagram_original_url(username, content_id, kind, meta),
                "description": _metadata_value(meta, "description", "content"),
                "published_at": _instagram_published_at(meta),
                "media_urls": [],
            }
            items[content_id] = item
            order.append(content_id)
        elif kind == "reel":
            # A Reel can appear through both child extractors. Preserve one
            # logical item and prefer the Reel canonical URL/kind.
            item["kind"] = "reel"
            item["url"] = _instagram_original_url(username, content_id, "reel", meta)
        if not item["description"]:
            item["description"] = _metadata_value(meta, "description", "content")
        if not item["published_at"]:
            item["published_at"] = _instagram_published_at(meta)
        if media_url.startswith(("https://", "http://")) and media_url not in item["media_urls"]:
            item["media_urls"].append(media_url)

    result = []
    for content_id in order:
        item = items[content_id]
        item["media_count"] = len(item.pop("media_urls"))
        result.append(item)
    return result


def classify_instagram_stop(raw):
    """Return a bounded persistent-stop reason without logging provider text."""
    lowered = str(raw or "").lower()
    if any(token in lowered for token in ("429", "rate limit", "ratelimit", "too many requests")):
        return "rate_limited"
    if any(token in lowered for token in ("challenge_required", "challenge required", "checkpoint_required", "checkpoint required", "checkpointed")):
        return "challenge_or_checkpoint"
    if any(token in lowered for token in (
        "401", "403", "unauthorized", "forbidden", "login_required", "login required",
        "authentication required", "session expired",
    )):
        return "auth_required"
    if "graphql" in lowered and any(token in lowered for token in ("error", "failed", "invalid", "unexpected", "schema")):
        return "graphql_changed"
    return ""


def _story_published_at_ok(published_at, now=None):
    """Reject a Story item whose known publish time is far outside the active
    Story window (48h past / 2h future skew), mirroring the Go resolver's
    anti-crosspost guard. Unknown times are kept: a missing timestamp cannot
    prove an item is stale, and discovery already proved it is a Story item.
    """
    raw = str(published_at or "").strip()
    if not raw:
        return True
    try:
        stamp = datetime.fromisoformat(raw.replace("Z", "+00:00"))
    except ValueError:
        return True
    if stamp.tzinfo is None:
        return True
    now = now or datetime.now(timezone.utc)
    delta = stamp - now
    return -timedelta(hours=2) <= delta <= timedelta(hours=48)


def instagram_gallery_discover(gd, url, cookies, session, cfg, include, post_limit, source_account=""):
    """Discover metadata only. Actual media is downloaded once by GotoBot."""
    if post_limit <= 0:
        raise ValueError("Instagram 单轮 post_limit 必须为正整数")
    sleep_request = cfg.get("sleep_request", [30, 60])
    if not isinstance(sleep_request, (list, tuple)) or len(sleep_request) != 2:
        raise ValueError("Instagram sleep_request 必须是 [min,max]")
    low, high = (float(sleep_request[0]), float(sleep_request[1]))
    if low < 1 or high < low:
        raise ValueError("Instagram sleep_request 范围无效")
    timeout = int(cfg.get("command_timeout_seconds", 900) or 900)
    if timeout < 60:
        raise ValueError("Instagram command_timeout_seconds 不能低于 60")

    cmd = [
        gd, "--config-ignore", "--no-input", "--resolve-json", "--simulate",
        "--post-range", f"1-{int(post_limit)}",
        "-o", "extractor.cookies-update=false",
        "-o", f"extractor.instagram.include={include}",
        "-o", f"extractor.instagram.max-posts={int(post_limit)}",
        "-o", "extractor.instagram.user-cache=disk",
        "-o", "extractor.instagram.videos=merged",
        "-o", "extractor.instagram.static-videos=false",
        "-o", f"sleep-request={low:g}-{high:g}",
        "-o", "retries=0",
        "--", url,
    ]

    if isinstance(session, InstagramPool):
        account = source_account.strip().lower()
        if not account:
            raise RuntimeError("Instagram pool discovery requires a canonical source account")
        stream = "stories" if include == "stories" else "feed_reels"
        # Use the minimum configured interval as the cross-process claim window.
        minimum = instagram_poll_bounds(cfg, stream)[0] * 3600
        try:
            outcome, raw = session.gallery(account, f"discover:{account}:{stream}", cmd, timeout, minimum)
        except PoolBlocked as exc:
            if str(exc) == "discovery_already_claimed":
                return []
            raise
        except (OSError, ValueError, KeyError, TypeError):
            raise RuntimeError("Instagram pool configuration or state is not usable") from None
        if outcome in {"rate_limited", "challenge", "access_denied", "source_changed", "auth_expired"}:
            raise InstagramStopError(outcome)
        if outcome != "ok":
            raise RuntimeError(f"Instagram gallery-dl scan stopped: {outcome}")
        return parse_instagram_gallery_output(raw, urllib.parse.urlparse(url).path.strip("/").split("/")[-1])

    cmd[1:1] = ["--cookies", cookies]
    session.acquire()
    try:
        try:
            result = subprocess.run(cmd, capture_output=True, text=True, timeout=timeout)
        except subprocess.TimeoutExpired as exc:
            raise RuntimeError("gallery-dl Instagram 扫描超时；禁止当作无更新") from exc
        except FileNotFoundError as exc:
            raise RuntimeError("gallery-dl 不存在；Instagram 扫描停止") from exc
        combined = (result.stderr or "") + "\n" + (result.stdout or "")
        stop_reason = classify_instagram_stop(combined)
        if stop_reason:
            if session.pause(stop_reason):
                log.error("Instagram 会话因 %s 已持久暂停，等待人工恢复", stop_reason)
            raise InstagramStopError(stop_reason)
        if result.returncode != 0:
            raise RuntimeError(f"gallery-dl Instagram 扫描失败 (exit {result.returncode})；禁止当作无更新")
        return parse_instagram_gallery_output(result.stdout, urllib.parse.urlparse(url).path.strip("/").split("/")[-1])
    finally:
        try:
            session.complete(low, high)
        finally:
            session.release()

# ── YouTube live monitor ────────────────────────
def youtube_live_url(handle):
    """Build a stable channel live endpoint from a channel ID, handle or URL."""
    value = str(handle or "").strip()
    if not value:
        raise ValueError("YouTube channel identity is empty")
    if value.startswith(("http://", "https://")):
        return value.rstrip("/") + ("" if value.rstrip("/").endswith("/live") else "/live")
    if value.startswith("UC"):
        return f"https://www.youtube.com/channel/{value}/live"
    value = value.lstrip("@")
    return f"https://www.youtube.com/@{value}/live"


def fetch_youtube_live_info(identity, cfg):
    """Use yt-dlp JSON output to resolve the current channel live video."""
    youtube_cfg = cfg.get("youtube") or {}
    yt_dlp_path = str(
        youtube_cfg.get("yt_dlp_path")
        or cfg.get("yt_dlp_path")
        or "yt-dlp"
    ).strip()

    url = youtube_live_url(identity["username"])
    cmd = [
        yt_dlp_path,
        "--dump-single-json",
        "--skip-download",
        "--no-playlist",
        "--socket-timeout",
        "20",
        "--no-warnings",
    ]

    cookie_file = str(youtube_cfg.get("cookies_file") or "").strip()
    if cookie_file:
        cmd.extend(["--cookies", cookie_file])

    cmd.append(url)

    try:
        result = subprocess.run(
            cmd,
            capture_output=True,
            text=True,
            timeout=90,
            check=False,
        )
    except (subprocess.TimeoutExpired, FileNotFoundError) as exc:
        log.warning(f"[YouTube] 查询失败: {type(exc).__name__}")
        return False

    if result.returncode != 0:
        log.info("[YouTube] yt-dlp 查询失败 (exit=%d)", result.returncode)
        return False

    try:
        info = json.loads(result.stdout)
    except (TypeError, ValueError):
        log.warning("[YouTube] yt-dlp JSON 解析失败")
        return False

    if not isinstance(info, dict):
        return False

    live_status = str(info.get("live_status") or "")
    if not bool(info.get("is_live")) and live_status != "is_live":
        return None

    video_id = str(info.get("id") or "").strip()
    webpage_url = str(
        info.get("webpage_url")
        or info.get("original_url")
        or ""
    ).strip()

    if not video_id or not webpage_url:
        return False

    return {
        "id": video_id,
        "url": webpage_url,
        "title": str(info.get("title") or "").strip(),
        "channel": str(
            info.get("channel")
            or info.get("uploader")
            or identity["name"]
        ).strip(),
    }


def monitor_youtube_live(name, channel_handle, account_id, cfg, binding_id=""):
    """Forward one new live video from a bound YouTube channel."""
    log.info(f"[YouTube] {name} ({channel_handle})")

    identity = {
        "name": name,
        "username": channel_handle,
        "account_id": account_id,
        "binding_id": binding_id,
    }
    info = fetch_youtube_live_info(identity, cfg)
    if info is False:
        return False
    if not info:
        scan_discovered(0)
        log.info("[YouTube] 当前未检测到直播")
        return True

    scan_discovered(1)
    seen_key = f"youtube:{account_id}:{info['id']}"
    if not is_new(seen_key):
        scan_item("skipped")
        log.info("[YouTube] 直播已处理: %s", info["id"])
        return True

    # The account can be claimed while yt-dlp is still resolving /live. A
    # final config read prevents that stale task from starting an old send.
    current_cfg = current_youtube_schedule(identity)
    if current_cfg is False:
        return False
    if current_cfg is None:
        log.info("[YouTube] 账号已交由 Go 采集，跳过旧任务")
        return True
    cfg = current_cfg

    api_url = cfg["tgbot"]["url"]
    chat_id = cfg["tgbot"]["chat_id"]
    token = cfg["tgbot"].get("token")
    source = {
        "site": "youtube",
        "account": account_id,
        "content_id": info["id"],
    }

    caption = (
        f"[YouTube] {name}\n"
        f"{info['title'] or '直播'}\n"
        f"{datetime.now(timezone.utc).strftime('%Y-%m-%d')}"
    )

    text_accepted = tgbot_send_text(
        api_url,
        chat_id,
        caption,
        token,
        source,
    )
    time.sleep(0.5)

    media_accepted = tgbot_send_url(
        api_url,
        chat_id,
        info["url"],
        token,
        source,
    )
    if media_accepted and (text_accepted or not current_operation_id()):
        scan_item("accepted")
        mark_seen(seen_key)
        log.info("[YouTube] ✓ %s", info["url"])
        return True
    else:
        scan_item("failed")
        log.warning("[YouTube] 推送失败，下轮重试: %s", info["url"])
        return False


# ── X 推文监控 ──────────────────────────────────
def monitor_x(name, username, account_id, cfg):
    """Poll one X identity and forward only successfully accepted new posts."""
    gd = cfg["gallery_dl_path"]
    x_cfg = str(DIR / "gallery-dl-x.json")
    api_url = cfg["tgbot"]["url"]
    chat_id = cfg["tgbot"]["chat_id"]
    token = cfg["tgbot"].get("token")
    x_cookies = cfg.get("x_cookies")

    log.info(f"[X] {name} (@{username})")
    tmp_root = os.environ.get("GOTORELAY_TMP_DIR", "").strip()
    if tmp_root:
        outdir = str(Path(tmp_root).expanduser() / f"{int(time.time())}_{random.randint(1000, 9999)}")
    elif DATA_ROOT is not None:
        outdir = str(DATA_ROOT / "tmp" / f"{int(time.time())}_{random.randint(1000, 9999)}")
    else:
        outdir = f"/tmp/gdmon_x/{int(time.time())}_{random.randint(1000,9999)}"
    Path(outdir).mkdir(parents=True, exist_ok=True)
    notify_stage(cfg, name, "X", "开始抓取", status="started")

    # limit counts media files (a multi-image tweet uses several); raising it
    # also raises per-poll traffic, so keep it tunable instead of hardcoded.
    fetch_limit = int(cfg.get("x_fetch_limit", 8))
    try:
        files, dead = gallery_dl_download(
            gd, f"https://x.com/{username}",
            x_cookies, outdir, limit=fetch_limit, config_file=x_cfg,
            extra_args=["--filename", "{tweet_id}_{num}.{extension}"],
        )
    except Exception as exc:
        notify_stage(cfg, name, "X", "抓取失败", status="failed", error=exc)
        shutil.rmtree(outdir, ignore_errors=True)
        raise
    if dead:
        notify_stage(cfg, name, "X", "抓取失败", status="failed", error="X 登录凭据失效")
        shutil.rmtree(outdir, ignore_errors=True)
        return False
    if not files:
        scan_discovered(0)
        notify_stage(cfg, name, "X", "抓到 0 条新内容", status="completed")
        log.info("  无更新")
        shutil.rmtree(outdir, ignore_errors=True)
        return True

    # 提取 tweet_id 列表
    tweet_ids = set()
    for f in files:
        m = re.match(r"(\d{10,})_\d+\.", f)
        if m: tweet_ids.add(m.group(1))

    new = 0
    delivery_failed = False
    candidates = [tid for tid in sorted(tweet_ids) if is_new(f"https://x.com/{username}/status/{tid}")]
    scan_discovered(len(tweet_ids))
    scan_item("skipped", len(tweet_ids) - len(candidates))
    notify_stage(cfg, name, "X", f"抓到 {len(candidates)} 条新内容", status="completed")
    # finally, not a trailing call: an exception mid-loop (e.g. save_seen
    # failing on a full disk) used to leak the downloaded media, which made the
    # very condition that caused it worse.
    try:
        for tid in candidates:
            tweet_url = f"https://x.com/{username}/status/{tid}"

            # 获取推文内容
            _, text = fetch_oembed(tweet_url)
            caption = social_caption(name, x_published_at(tid), text, "X", tweet_url)

            source = {
                "site": "x",
                "account": account_id,
                "content_id": tid,
            }

            task_id = tgbot_send_url(
                api_url,
                chat_id,
                tweet_url,
                token,
                source,
                caption,
                return_task_id=True,
            )
            if task_id:
                scan_item("accepted")
                mark_seen(tweet_url)
                new += 1
                log.info("  ✓ %s (TaskID=%s)", tweet_url, task_id)
            else:
                scan_item("failed")
                log.warning(f"  推送失败, 下轮重试: {tweet_url}")
                delivery_failed = True
            time.sleep(random.uniform(1, 2.5))
    finally:
        shutil.rmtree(outdir, ignore_errors=True)
    log.info(f"[X] {name}: 新 {new}/{len(tweet_ids)}")
    return not delivery_failed

# ── Instagram Stories / Feed / Reels ─────────────
def x_published_at(tweet_id):
    try:
        value = int(tweet_id)
        if value < 1 << 22:
            return ""
        return datetime.fromtimestamp(((value >> 22) + 1288834974657) / 1000, timezone.utc).isoformat()
    except (ValueError, TypeError, OverflowError, OSError):
        return ""


def _clean_caption_tag(value):
    text = str(value or "").strip().lstrip("#").replace(" ", "").replace("\u3000", "")
    return "".join(ch for ch in text if ord(ch) >= 32 and ord(ch) != 127 and ch != "#").strip()


def _utf16_len(text):
    return len(str(text).encode("utf-16-le")) // 2


def _truncate_utf16(text, limit):
    if limit <= 0:
        return ""
    if _utf16_len(text) <= limit:
        return text
    out, used = [], 0
    for ch in text:
        width = len(ch.encode("utf-16-le")) // 2
        if used + width > limit - 1:
            break
        out.append(ch)
        used += width
    return "".join(out).rstrip(" \n") + "…"


def _caption_placeholder_body(body):
    text = str(body or "").strip()
    if not text:
        return True
    lower = text.lower()
    if lower in ("none", "null", "instagram"):
        return True
    if lower.startswith(("none_", "source_", "tmp_", "temp_")):
        return True
    return text.isdigit()


def render_social_caption(person, platform, subtype, url, body, published_at):
    """Build the unified HTML four-section caption shared with the Go bot.

    top: #person #platform · <a>link</a>; time: JST (omitted when unknown);
    body: <blockquote expandable>; bottom: #tgbot #subtype. Empty fields are
    omitted and the plain text is kept within Telegram's 1024 UTF-16 limit.
    """
    person = _clean_caption_tag(person)
    platform = _clean_caption_tag(platform)
    subtype = _clean_caption_tag(subtype)
    head_tags = []
    if person:
        head_tags.append("#" + person)
    if platform:
        head_tags.append("#" + platform)
    header_plain = " ".join(head_tags)
    header_html = header_plain
    url = str(url or "").strip()
    if url:
        link_html = '<a href="%s">原链接</a>' % html.escape(url, quote=True)
        header_plain = (header_plain + " · 原链接") if header_plain else "原链接"
        header_html = (header_html + " · " + link_html) if header_html else link_html
    time_line = ""
    if published_at:
        try:
            stamp = datetime.fromisoformat(str(published_at).replace("Z", "+00:00"))
            if stamp.tzinfo is None:
                raise ValueError("missing timezone")
            time_line = stamp.astimezone(timezone(timedelta(hours=9))).strftime("%Y-%m-%d %H:%M:%S JST")
        except (ValueError, TypeError):
            time_line = ""
    bottom_tags = []
    seen = {tag.lower() for tag in head_tags}
    if "#tgbot" not in seen:
        bottom_tags.append("#tgbot")
        seen.add("#tgbot")
    if subtype and ("#" + subtype).lower() not in seen:
        bottom_tags.append("#" + subtype)
    bottom = " ".join(bottom_tags)
    body_text = str(body or "").strip()
    if body_text == url or _caption_placeholder_body(body_text):
        body_text = ""

    def assemble(raw):
        sections = []
        head = header_html
        if time_line:
            head = (head + "\n" if head else "") + time_line
        if head:
            sections.append(head)
        if raw.strip():
            sections.append("<blockquote expandable>%s</blockquote>" % html.escape(raw))
        if bottom:
            sections.append(bottom)
        return "\n\n".join(sections)

    def plain_len(raw):
        head = header_plain
        if time_line:
            head = (head + "\n" if head else "") + time_line
        value = head
        if raw.strip():
            value += "\n\n" + raw
        if bottom:
            value += "\n\n" + bottom
        return _utf16_len(value)

    if body_text:
        avail = 1024 - plain_len("") - 2
        if avail > 0 and _utf16_len(body_text) > avail:
            body_text = _truncate_utf16(body_text, avail)
    if plain_len(body_text) > 1024:
        body_text = ""
    return assemble(body_text)


def _social_source_meta(source):
    value = str(source or "").strip()
    if value.upper() == "X":
        return "X", "x动态"
    return "INS", value or "ins帖子"


def social_caption(name, published_at, content, source, url=""):
    platform, subtype = _social_source_meta(source)
    return render_social_caption(name, platform, subtype, url, content, published_at)


def instagram_caption(name, item):
    subtype = "ins快拍" if item.get("kind") == "story" else "ins帖子"
    return render_social_caption(
        name, "INS", subtype, item.get("url"), item.get("description"), item.get("published_at")
    )


def instagram_seen(item):
    """Recognize historical /p/ vs /reel/ aliases without rewriting old seen."""
    if not is_new(item["url"]):
        return True
    content_id = urllib.parse.quote(str(item["content_id"]), safe="")
    aliases = (
        f"https://www.instagram.com/p/{content_id}/",
        f"https://www.instagram.com/reel/{content_id}/",
    )
    return any(not is_new(alias) for alias in aliases)


def notify_instagram_pause(cfg, reason):
    ic = cfg.get("instagram") or {}
    alert_chat_id = ic.get("alert_chat_id") or (cfg.get("tgbot") or {}).get("chat_id")
    message = f"Instagram 采集会话已暂停：{reason}。需要人工核对登录/风控后再恢复。"
    log.error(message)
    if current_operation_id():
        return
    if alert_chat_id in (None, ""):
        return
    try:
        tgbot_send_text(
            cfg["tgbot"]["url"], alert_chat_id, message,
            cfg.get("tgbot", {}).get("token"),
        )
    except Exception:
        log.error("Instagram 风控通知发送失败；暂停状态仍已持久保存")


def monitor_ins_stories(name, username, account_id, session, cfg):
    """Discover current Stories without pre-downloading their media."""
    gd = cfg["gallery_dl_path"]
    api_url = cfg["tgbot"]["url"]
    chat_id = cfg["tgbot"]["chat_id"]
    token = cfg["tgbot"].get("token")
    ic = cfg["instagram"]
    target = f"https://www.instagram.com/stories/{username}/"
    log.info("[INS快拍] %s | @%s", name, username)
    story_limit = int(ic.get("max_stories_per_scan", 50))
    try:
        items = instagram_gallery_discover(
            gd, target, getattr(session, "cookie_file", None), session, ic,
            include="stories", post_limit=story_limit, source_account=account_id,
        )
    except InstagramStopError as exc:
        notify_instagram_pause(cfg, exc.reason)
        raise RuntimeError(f"Instagram 会话已暂停: {exc.reason}") from exc

    stories = [item for item in items if item["kind"] == "story"]
    scan_discovered(len(stories))
    if len(stories) >= story_limit:
        log.warning(
            "[INS快拍] %s: 本轮达到 Story 上限 %d，可能仍有未枚举内容；不追加高频扫描，等待下个正常周期",
            name, story_limit,
        )
    new = 0
    delivery_failed = False
    for item in stories:
        if not _story_published_at_ok(item.get("published_at")):
            scan_item("skipped")
            continue
        if not is_new(item["url"]):
            scan_item("skipped")
            continue
        source = {"site": "instagram", "account": account_id, "content_id": item["content_id"]}
        if tgbot_send_url(api_url, chat_id, item["url"], token, source, instagram_caption(name, item)):
            scan_item("accepted")
            mark_seen(item["url"])
            new += 1
            log.info("  ✓ Story %s (媒体=%d)", item["content_id"], item.get("media_count", 0))
        else:
            scan_item("failed")
            delivery_failed = True
            log.warning("  Story 推送未被 GotoBot 持久受理，下轮重试: %s", item["content_id"])
    log.info("[INS快拍] %s: 新 %d/%d", name, new, len(stories))
    return not delivery_failed


def monitor_ins_feed(name, username, account_id, session, baseline, cfg):
    """Discover recent Feed Posts + Reels once, dedupe them, and baseline safely."""
    gd = cfg["gallery_dl_path"]
    api_url = cfg["tgbot"]["url"]
    chat_id = cfg["tgbot"]["chat_id"]
    token = cfg["tgbot"].get("token")
    ic = cfg["instagram"]
    target = f"https://www.instagram.com/{username}/"
    log.info("[INS动态/Reels] %s | @%s", name, username)
    try:
        items = instagram_gallery_discover(
            gd, target, getattr(session, "cookie_file", None), session, ic,
            include="posts,reels", post_limit=int(ic.get("max_feed_posts_per_scan", 6)), source_account=account_id,
        )
    except InstagramStopError as exc:
        notify_instagram_pause(cfg, exc.reason)
        raise RuntimeError(f"Instagram 会话已暂停: {exc.reason}") from exc

    feed_items = [item for item in items if item["kind"] in ("post", "reel")]
    scan_discovered(len(feed_items))
    ids = [item["content_id"] for item in feed_items]
    if baseline.ensure_initial_feed_baseline(account_id, ids):
        scan_item("skipped", len(ids))
        if ids:
            log.warning("[INS动态/Reels] %s: 首次安全 baseline %d 条，仅记录观察，不投递历史内容", name, len(ids))
        else:
            log.info("[INS动态/Reels] %s: 暂无内容，baseline 尚未建立", name)
        return True

    new = 0
    delivery_failed = False
    for item in feed_items:
        if baseline.is_initial_feed_item(account_id, item["content_id"]) or instagram_seen(item):
            scan_item("skipped")
            continue
        source = {"site": "instagram", "account": account_id, "content_id": item["content_id"]}
        if tgbot_send_url(api_url, chat_id, item["url"], token, source, instagram_caption(name, item)):
            scan_item("accepted")
            mark_seen(item["url"])
            new += 1
            log.info("  ✓ %s %s (媒体=%d)", item["kind"], item["content_id"], item.get("media_count", 0))
        else:
            scan_item("failed")
            delivery_failed = True
            log.warning("  %s 推送未被 GotoBot 持久受理，下轮重试: %s", item["kind"], item["content_id"])
    log.info("[INS动态/Reels] %s: 新 %d/%d", name, new, len(feed_items))
    return not delivery_failed

# ── 调度 ────────────────────────────────────────
def _failure_cooldown(cfg, platform):
    section = cfg.get(platform) or {}
    try:
        minutes = int(section.get("cooldown_minutes", 60))
    except (TypeError, ValueError):
        minutes = 60
    if minutes < 5:
        minutes = 60
    return min(999, minutes) * 60


def next_x_poll(cfg, failed=False):
    """Schedule the next X scan after the configured interval, 30 minutes by default."""
    section = cfg.get("x") or {}
    if failed:
        return time.time() + _failure_cooldown(cfg, "x")
    try:
        interval_minutes = int(section.get("poll_interval_minutes", 30))
    except (TypeError, ValueError):
        interval_minutes = 30
    if interval_minutes < 5:
        interval_minutes = 30
    interval_minutes = min(1440, interval_minutes)
    try:
        jitter_minutes = int(section.get("poll_jitter_minutes", 0) or 0)
    except (TypeError, ValueError):
        jitter_minutes = 0
    if jitter_minutes < 0 or jitter_minutes > interval_minutes // 2:
        jitter_minutes = 0
    interval_seconds = interval_minutes * 60
    jitter_seconds = jitter_minutes * 60
    delay = max(60, int(interval_seconds + random.uniform(-jitter_seconds, jitter_seconds)))
    return time.time() + delay

def instagram_poll_bounds(cfg, stream):
    key = "stories_interval_hours" if stream == "stories" else "feed_interval_hours"
    default = [6, 12] if stream == "stories" else [12, 24]
    value = cfg.get(key, default)
    if not isinstance(value, (list, tuple)) or len(value) != 2:
        raise ValueError(f"Instagram {key} 必须是 [min,max]")
    low, high = float(value[0]), float(value[1])
    if low <= 0 or high < low:
        raise ValueError(f"Instagram {key} 范围无效")
    return low, high


def next_instagram_poll(cfg, stream):
    """Return the next configurable jittered Instagram poll timestamp."""
    low, high = instagram_poll_bounds(cfg, stream)
    return time.time() + random.uniform(low * 3600, high * 3600)


def next_youtube_poll(cfg=None, failed=False):
    """Use the production 10-minute YouTube interval and failure cooldown."""
    cfg = cfg or {}
    if failed:
        return time.time() + _failure_cooldown(cfg, "youtube")
    section = cfg.get("youtube") or {}
    try:
        interval_minutes = int(section.get("poll_interval_minutes", 10))
    except (TypeError, ValueError):
        interval_minutes = 10
    if interval_minutes < 5:
        interval_minutes = 10
    interval_minutes = min(1440, interval_minutes)
    interval_seconds = interval_minutes * 60
    raw_jitter = section.get("poll_jitter_minutes")
    if raw_jitter is None:
        jitter_seconds = min(180, max(15, interval_seconds // 10))
    else:
        try:
            jitter_seconds = int(raw_jitter) * 60
        except (TypeError, ValueError):
            jitter_seconds = min(180, max(15, interval_seconds // 10))
    if jitter_seconds < 0 or jitter_seconds > interval_seconds // 2:
        jitter_seconds = min(180, max(15, interval_seconds // 10))
    delay = max(60, int(interval_seconds + random.uniform(-jitter_seconds, jitter_seconds)))
    return time.time() + delay

def legacy_x_identities(cfg):
    settings = cfg.get("x", {})
    if not isinstance(settings, dict):
        raise ValueError("invalid X platform configuration")
    enabled = cfg.get("x_enabled", settings.get("enabled", True))
    if not isinstance(enabled, bool):
        raise ValueError("invalid X enabled switch")
    raw_accounts = settings.get("native_owner_account_ids", [])
    if not isinstance(raw_accounts, list) or any(
        not isinstance(item, str) or not re.fullmatch(r"[A-Za-z0-9_.:-]{1,128}", item.strip())
        for item in raw_accounts
    ):
        raise ValueError("invalid native X account ownership")
    owned_accounts = {item.strip().lower() for item in raw_accounts}
    if len(owned_accounts) != len(raw_accounts):
        raise ValueError("duplicate native X account owner")

    if not enabled:
        return []
    identities = configured_identities(cfg, "x")
    if not cfg.get("people"):
        return identities
    return [item for item in identities if item["account_id"].lower() not in owned_accounts]


def legacy_youtube_identities(cfg):
    settings = cfg.get("youtube", {})
    if not isinstance(settings, dict):
        raise ValueError("invalid YouTube platform configuration")
    enabled = settings.get("enabled", True)
    if not isinstance(enabled, bool):
        raise ValueError("invalid YouTube enabled switch")
    raw_accounts = settings.get("native_owner_account_ids", [])
    if not isinstance(raw_accounts, list) or any(
        not isinstance(item, str) or not re.fullmatch(r"[A-Za-z0-9_.:-]{1,128}", item.strip())
        for item in raw_accounts
    ):
        raise ValueError("invalid native YouTube account ownership")
    owned_accounts = {item.strip().lower() for item in raw_accounts}
    if len(owned_accounts) != len(raw_accounts):
        raise ValueError("duplicate native YouTube account owner")
    if not enabled:
        return []
    return [
        item for item in configured_identities(cfg, "youtube")
        if item["account_id"].strip().lower() not in owned_accounts
    ]


def legacy_instagram_identities(cfg, stream="stories"):
    """Return Instagram identities still owned by Monitor for one stream."""
    settings = cfg.get("instagram", {})
    if not isinstance(settings, dict):
        raise ValueError("invalid Instagram platform configuration")
    if stream == "stories":
        owner_key = "native_owner_account_ids"
    elif stream == "feed_reels":
        owner_key = "native_owner_feed_reels_account_ids"
    else:
        raise ValueError("invalid Instagram stream")
    raw_accounts = settings.get(owner_key, [])
    if not isinstance(raw_accounts, list) or any(
        not isinstance(item, str) or not re.fullmatch(r"[A-Za-z0-9_.:-]{1,128}", item.strip())
        for item in raw_accounts
    ):
        raise ValueError("invalid native Instagram ownership")
    owned_accounts = {item.strip().lower() for item in raw_accounts}
    if len(owned_accounts) != len(raw_accounts):
        raise ValueError("duplicate native Instagram owner")
    if not settings.get("enabled", True):
        return []
    return [
        item for item in configured_identities(cfg, "instagram")
        if item["account_id"].strip().lower() not in owned_accounts
    ]


def run_scheduled_instagram_stream(identity, session, cfg, stream):
    """Recheck stream ownership because a queued schedule can be stale."""
    try:
        current = load_config()
        identities = legacy_instagram_identities(current, stream)
    except (AttributeError, OSError, TypeError, ValueError, yaml.YAMLError):
        log.error("无法确认 Instagram %s 采集归属，本轮暂停该流", stream)
        return False
    keys = ("binding_id", "account_id", "username")
    for permitted in identities:
        if all(permitted.get(key, "") == identity.get(key, "") for key in keys):
            if stream == "stories":
                return monitor_ins_stories(permitted["name"], permitted["username"], permitted["account_id"], session, current)
            return monitor_ins_feed(permitted["name"], permitted["username"], permitted["account_id"], session, InstagramBaselineStore(current["instagram"].get("baseline_file")), current)
    return True


def run_scheduled_x(identity):
    # The schedule may still be stale after an unrelated reload failure.
    try:
        current = load_config()
        identities = legacy_x_identities(current)
    except (AttributeError, OSError, TypeError, ValueError, yaml.YAMLError):
        log.error("无法确认 X 采集归属，本轮暂停 X 采集")
        return False
    for permitted in identities:
        if all(permitted[key] == identity[key] for key in ("binding_id", "account_id", "username")):
            return monitor_x(permitted["name"], permitted["username"], permitted["account_id"], current)
    return True


def run_scheduled_youtube(identity):
    # Schedules may be stale after config reload. Recheck ownership before
    # probing so an opted-in Go source cannot race the legacy live monitor.
    try:
        current = load_config()
        identities = legacy_youtube_identities(current)
    except (AttributeError, OSError, TypeError, ValueError, yaml.YAMLError):
        log.error("无法确认 YouTube 采集归属，本轮暂停 YouTube 采集")
        return False
    for permitted in identities:
        if all(permitted[key] == identity[key] for key in ("binding_id", "account_id", "username")):
            return monitor_youtube_live(permitted["name"], permitted["username"], permitted["account_id"], current, permitted.get("binding_id", ""))
    return True


def current_youtube_schedule(identity):
    try:
        current = load_config()
        identities = legacy_youtube_identities(current)
    except (AttributeError, OSError, TypeError, ValueError, yaml.YAMLError):
        log.error("无法确认 YouTube 采集归属，跳过本次通知")
        return False
    keys = ("account_id", "username") + (("binding_id",) if identity.get("binding_id") else ())
    for permitted in identities:
        if all(permitted[key] == identity[key] for key in keys):
            return current
    return None


def build_schedule(cfg):
    """Build tasks from current canonical bindings and platform gates."""
    ins_enabled = bool(cfg.get("instagram", {}).get("enabled", True))
    youtube_enabled = bool(cfg.get("youtube", {}).get("enabled", True))

    try:
        x_identities = legacy_x_identities(cfg)
    except ValueError:
        log.error("无法确认 X 采集归属，本轮暂停 X 采集")
        x_identities = []
    ins_identities = configured_identities(cfg, "instagram") if ins_enabled else []
    try:
        ins_story_identities = legacy_instagram_identities(cfg, "stories") if ins_enabled else []
    except ValueError:
        log.error("无法确认 Instagram Stories 采集归属，本轮暂停 Stories")
        ins_story_identities = []
    try:
        youtube_identities = legacy_youtube_identities(cfg) if youtube_enabled else []
    except ValueError:
        log.error("无法确认 YouTube 采集归属，本轮暂停 YouTube 采集")
        youtube_identities = []

    ins_session = None
    ins_baseline = None
    if ins_enabled and ins_identities:
        try:
            instagram_cfg = cfg["instagram"]
            manifest = instagram_cfg.get("pool_manifest")
            if manifest:
                if instagram_cfg.get("session_id") or instagram_cfg.get("session_state_file"):
                    raise ValueError("Instagram pool and legacy gate cannot be configured together")
                try:
                    ins_session = InstagramPool(manifest, spacing=tuple(map(float, instagram_cfg.get("sleep_request", [30, 60]))))
                except (OSError, ValueError, KeyError, TypeError):
                    raise ValueError("Instagram pool manifest or Cookie directory is not usable") from None
            else:
                ins_session = InstagramSession(instagram_cfg)
            ins_baseline = InstagramBaselineStore(cfg["instagram"].get("baseline_file"))
        except (ValueError, OSError, KeyError, TypeError, RuntimeError) as exc:
            log.error("Instagram 安全会话无法启动 (%s)，本轮停用", exc)
            ins_identities = []
    elif not ins_enabled:
        log.warning("Instagram: 已关闭 (instagram.enabled=false)")

    log.info(f"X 监控身份: {len(x_identities)} 个")
    for identity in x_identities:
        log.info(f"  {identity['name']} | X:@{identity['username']} | {identity['display_name']}")
    log.info(f"Instagram 监控身份: {len(ins_identities)} 个")
    for identity in ins_identities:
        log.info(f"  {identity['name']} | INS:@{identity['username']} | {identity['display_name']}")
    log.info(f"YouTube 监控身份: {len(youtube_identities)} 个")
    for identity in youtube_identities:
        log.info(
            "  %s | YouTube:%s | %s",
            identity["name"],
            identity["username"],
            identity["display_name"],
        )

    tasks = []
    try:
        ins_feed_identities = legacy_instagram_identities(cfg, "feed_reels") if ins_enabled else []
    except ValueError:
        log.error("无法确认 Instagram Feed/Reels 采集归属，本轮暂停 Feed/Reels")
        ins_feed_identities = []
    all_identities = (
        [("x", item) for item in x_identities]
        + [("instagram_stories", item) for item in ins_story_identities]
        + [("instagram_feed", item) for item in ins_feed_identities]
        + [("youtube", item) for item in youtube_identities]
    )
    for index, (platform, identity) in enumerate(all_identities):
        stagger = random.uniform(60, 300) * (index + 1)
        key_suffix = identity.get("binding_id") or identity["account_id"]
        if platform == "x":
            tasks.append({
                "key": f"x_{key_suffix}",
                "fn": lambda identity=identity: run_scheduled_x(identity),
                "next": time.time() + stagger + random.uniform(120, 600),
                "platform": "x", "stream": "timeline", "account_id": identity["account_id"],
                "source_id": identity.get("source_id", ""), "owner": "python-monitor",
            })
        elif platform == "youtube":
            tasks.append({
                "key": f"youtube_{key_suffix}",
                "fn": lambda identity=identity: run_scheduled_youtube(identity),
                "next": time.time() + stagger + random.uniform(30, 180),
                "platform": "youtube", "stream": "live", "account_id": identity["account_id"],
                "source_id": identity.get("source_id", ""), "owner": "python-monitor",
            })
        elif platform == "instagram_stories" and ins_session is not None:
            tasks.append({
                "key": f"ins_stories_{key_suffix}",
                "fn": lambda identity=identity, cfg=cfg, session=ins_session: run_scheduled_instagram_stream(identity, session, cfg, "stories"),
                "next": time.time() + stagger + random.uniform(60, 600),
                "platform": "instagram", "stream": "stories", "account_id": identity["account_id"],
                "source_id": identity.get("source_id", ""), "owner": "python-monitor",
            })
        elif platform == "instagram_feed" and ins_session is not None:
            tasks.append({
                "key": f"ins_feed_{key_suffix}",
                "fn": lambda identity=identity, cfg=cfg, session=ins_session: run_scheduled_instagram_stream(identity, session, cfg, "feed_reels"),
                "next": time.time() + stagger + random.uniform(1800, 3600),
                "platform": "instagram", "stream": "feed_reels", "account_id": identity["account_id"],
                "source_id": identity.get("source_id", ""), "owner": "python-monitor",
            })
    return tasks


def execute_schedule_task(task, cfg, manual=False):
    """Run an existing schedule task while recording real local cooldown state."""
    if task.get("running"):
        return {
            "state": "blocked", "error_code": "source_busy",
            "finished_at": time.time(), "next_allowed_at": float(task.get("next_allowed_at") or 0),
        }
    task["running"] = True
    task["last_started_at"] = time.time()
    failed = False
    error_code = ""
    raised = None
    try:
        failed = task["fn"]() is False
        if failed:
            error_code = "scan_failed"
    except PoolBlocked as exc:
        failed = True
        error_code = str(exc) if re.fullmatch(r"[a-z0-9_]{1,64}", str(exc)) else "provider_blocked"
    except Exception as exc:
        failed = True
        error_code = "scan_failed"
        raised = exc
    finally:
        task["running"] = False
        task["last_finished_at"] = time.time()
    if task["key"].startswith("x_"):
        next_run = next_x_poll(cfg, failed=failed)
    elif task["key"].startswith("youtube_"):
        next_run = next_youtube_poll(cfg, failed=failed)
    elif task["key"].startswith("ins_stories_"):
        next_run = next_instagram_poll(cfg["instagram"], "stories")
    elif task["key"].startswith("ins_feed_"):
        next_run = next_instagram_poll(cfg["instagram"], "feed")
    else:
        raise RuntimeError(f"未知调度任务类型: {task['key']}")
    if not manual:
        task["next"] = next_run
    if failed:
        if task["key"].startswith("x_"):
            task["next_allowed_at"] = next_x_poll(cfg, failed=True)
        elif task["key"].startswith("youtube_"):
            task["next_allowed_at"] = next_youtube_poll(cfg, failed=True)
        else:
            task["next_allowed_at"] = time.time() + _failure_cooldown(cfg, "instagram")
    else:
        task["next_allowed_at"] = 0
    task["last_state"] = "failed" if failed else "succeeded"
    task["last_reason"] = error_code
    outcome = {
        "state": "failed" if failed else "succeeded",
        "error_code": error_code,
        "finished_at": task["last_finished_at"],
        "next_allowed_at": float(task.get("next_allowed_at") or 0),
    }
    if raised is not None and not manual:
        raise raised
    return outcome
