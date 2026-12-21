# Instagram 安全增量采集配置

Go 原生发现和下载共用一个账号池。每个来源只允许一个发现进程，首次采集建立 baseline，后续内容由 Go 任务账本去重并投递。

旧 Python `Rotator` 按 Cookie 文件排序，在内存中记录轮换进度。2026-11-08 的 `9c949721` 允许鉴权失败后切到下一份并提前复查。11-09 的 `3c2a2ae3`、`27d5125c` 改的是调度间隔，仍保留旧轮换。正式主线直到 `f9e3df94` 才改为固定单会话，使认证异常及平台风控触发时停止继续请求。本次的多账号模式保留该停止规则，正常任务则可稳定分给不同已授权账号。

## 多账号共享池

在两个服务均可读取的私有目录中创建 `instagram-pool.json`，将 state 放在 Cookie 目录之外。以下路径和账号名称均为示例。

```json
{
  "cookie_dir": "/srv/gotorelay-private/instagram-cookies",
  "state_file": "/srv/gotorelay-private/state/instagram-pool-state.json",
  "accounts": [
    {"id": "login-a", "cookie": "a.cookies", "snapshots": ["a-previous.cookies"]},
    {"id": "login-b", "cookie": "b.cookies"}
  ],
  "bindings": {"creator-source-id": "login-a", "another-source-id": "login-b", "manual-download": "login-a"}
}
```

每个 ID 对应一个登录账号。`cookie` 是当前快照，`snapshots` 是该账号的可选备用文件。池按 Netscape 文件中的登录账号标识验证归属与重复，不记录 Cookie 值。来源键使用 People binding 的 canonical `account_id`。有显式绑定则按绑定分配，其余来源按来源键稳定分配；未附来源的手动下载用 `manual-download`。添加账号可能改变没有显式绑定的来源分配。有私密内容访问约束的来源应显式绑定。账号状态不会改变同一次任务的选择。

Monitor 合入现有 YAML 的 `instagram` 段，并保留已有 baseline 及轮询配置。

```yaml
instagram:
  enabled: true
  pool_manifest: /srv/gotorelay-private/instagram-pool.json
  baseline_file: /srv/gotorelay-private/state/instagram-baseline.json
  sleep_request: [30, 60]
```

Go 配置同一个 manifest，并指定从同一提交发布的适配器和 Python 解释器。

```yaml
instagram_pool_manifest: /srv/gotorelay-private/instagram-pool.json
instagram_pool_script: /opt/idol-monitor/instagram_pool.py
instagram_pool_python: python3
instagram_request_sleep_min: 30s
instagram_request_sleep_max: 60s
```

Go 在进程内串行访问共享池，SQLite 保存暂停、请求冷却和发现窗口。Python 凭据管理与 Go 使用相同的本地 `.pool-lock`。Go 遇忙立即返回，Python 最多等待 2 秒。文件描述符关闭或进程退出即释放锁，文件存在不表示占用。启动自动清除旧版中断和占用标记。

401 只暂停所用账号。429、挑战、拒绝访问和来源变化暂停整个池。网络失败继续使用原账号和正常重试策略。Telegram 显式选择的公开帖子或 Reel 下载不使用账号池或 Cookie。

发布时在无活动 Instagram 作业窗口备份两份服务配置、旧会话状态、seen、baseline 和 Go 任务账本。用同一个提交更新 Monitor 与 Go，先离线检查 manifest、两份配置和权限，确认旧暂停原因已处理后启用，再检查自然任务和逐目标回执。不要重放历史任务做验收。回滚时同时恢复上一个 Go 和 Monitor 版本及其配对配置，保留当前池状态以便审计。不要回滚或覆盖已产生新任务的账本、seen 或 baseline。更改 manifest 路径、Cookie 归属、账号分配或 state 路径时，以暂停两端的维护窗口完成切换。

## 旧版单 Cookie 配置

## idol-monitor/config.yaml

以下字段加入现有 `instagram:` 块。Cookie 内容仍只放在现有 Cookie 文件中；`session_id` 只是本地非敏感别名。

示例中的 `/opt/...` 是部署路径示意；旧版固定会话仅供单进程独占使用。启动会检查 gallery-dl 的版本/帮助是否有效，以及是否提供 `--post-range`、`--simulate`、`--resolve-json`、`--cookies`，不以历史版本号代替能力检查。

```yaml
instagram:
  enabled: true
  cookies_dir: /opt/idol-monitor/cookies/instagram
  cookie_file: main.cookies

  session_id: instagram-main
  session_state_file: /opt/tg-bot-go/state/instagram-session.json
  baseline_file: /opt/idol-monitor/state/instagram-baseline.json

  stories_interval_hours: [6, 12]
  feed_interval_hours: [12, 24]
  max_stories_per_scan: 50
  max_feed_posts_per_scan: 6
  sleep_request: [30, 60]
  command_timeout_seconds: 900

  # 可选。风控暂停时通知该目标；未设置时使用现有 tgbot.chat_id。
  # alert_chat_id: -1001234567890
```

当 `cookies_dir` 中有多个 `.cookies` 文件时，必须显式设置 `cookie_file`。运行时不会自动切换 Cookie、账号、IP 或代理。

## GotoBot config.yaml

Go downloader 必须指向同一份 state 文件和同一个 `session_id`：

```yaml
instagram_session_state_file: /opt/tg-bot-go/state/instagram-session.json
instagram_session_id: instagram-main
instagram_request_sleep_min: 30s
instagram_request_sleep_max: 60s
```

Cookie usage 中 `download.instagram` 必须只绑定一个物理 Instagram Cookie。未来启用 native Instagram collector 时，每个 `collector:instagram:<account_id>` scope 也只能绑定一个物理 Cookie。

## 风控暂停

认证失败和平台风控状态会持久保存。先离线核对原因，禁止通过切换账号、重启或更新凭据绕过暂停。

## 调度与单轮边界

- Stories：每账号默认 6–12 小时随机一次；
- Feed + Reels：每账号默认 12–24 小时随机一次；
- 同一进程任务串行执行，共享池与 Python 管理工具通过系统文件锁互斥。
- discovery 使用 `--post-range` 及 `extractor.instagram.max-posts` 限帖子数，不使用 `--range` 限媒体文件数，避免因媒体数量上限截断 Carousel；
- discovery 使用 `--simulate --resolve-json`，不会预下载媒体；GotoBot 对原帖 URL 执行媒体下载；
- `sleep-request=30-60` 是谨慎初始值，只表示 gallery-dl 数据提取请求之间的等待范围，不代表“安全阈值”；
- `retries=0`，风险/认证失败不会通过无限重试扩大请求量。
- Stories 单轮默认最多枚举 50 条；达到上限只报警，不立即追加第二轮扫描，避免为追求补全而制造高频请求。

首次启用 Feed/Reels 时，每个 canonical `account_id` 只建立当前近期内容 baseline，不发送这些已存在帖子。之后出现的新内容才进入现有稳定 `source.site/account/content_id` 路由和 GotoBot 幂等账本。

Go 的原生 Instagram collector 在 bootstrap 中仅采集 Stories。切换 owner 前核对生效配置和历史去重状态，同一账号只启用一个发现端。Feed/Reels 由 Python Monitor 发现，Go 下载其提交的帖子。
