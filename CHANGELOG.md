# Changelog

## v0.3.10 (2026-12-27)

- 修复 `hlsdlDirSize` 对硬链接/符号链接的重复或无效体积统计，仅统计常规文件并按 `os.SameFile` 去重，补充单测。
- 拆分 `OpenListUploader.ResolvePlaybackLinks` 的目录刷新重试与错误分类（新增 `PlaybackLinkError`，区分 `refresh` / `get` / `missing_file` / `missing_sign`），不再吞掉 `/api/fs/list` 刷新错误，补充边界单测。
- 在 `services/monitor/test_scoped_media.py` 补充 Instagram Stories `seen` 字段为 `None` 及缺失的边界测试，保留原有媒体断言。
- 新增 `TestBiliupCLIOfflineHelpFixtureContract`，在无 `biliup-rs` 二进制的环境下稳定校验 CLI 参数契约；隔离校验显示 `biliup 1.3.8` 在 Windows 无预编译 wheel 且触发源码编译失败，暂不升级生产与 `requirements.txt`（维持 `biliup==1.2.1`）。
- 补齐 WebUI `CookiePool` 健康度标签：`cookieLoginStatusLabel` 增加 `pool_paused` / `pool_busy`，`usage_states` 展示连续失败次数、告警等级与脱敏原因（不暴露任何原始 Cookie 值）。
- 优化 Telegram 多文件归档卡片文案，在目录入口显示 `（共 N 个文件）`，不影响 PR #48 的自发/出站过滤与鉴权逻辑。

## v0.3.7 (2026-12-27)

- 统一更新 Go 网络依赖（`x/crypto`、`x/net`、`x/sys`、`x/term`、`coder/websocket`）、OAuth Provider（`1.5.0`）、CI Actions（`setup-go`、`setup-node`）和兼容的 Python 依赖（`PyYAML 6.0.5`、`pytz 2026.6`、`urllib3 2.8.1`、`yt-dlp 2026.12.12`）。
- 同步 `scoped_media_guest.py` 的 `yt-dlp` 运行时版本校验，并保留以下经 CI 验证不兼容或风险过高的既有版本：`biliup 1.2.1`（旧版 SHOWROOM 上传器）、`gallery-dl 1.32.3`（1.32.22 破坏 Instagram 快拍提取测试）、`go-sdk 1.8.0`（1.9.1 改变错误状态下的结构化输出契约）、`miniflare 4.20260730.0` 与 `wrangler 4.168.0`（Miniflare 5 破坏现有构造器测试 API）。

## v0.3.6 (2026-12-27)

- 录制异常退出时检查保留文件的音视频流、记录文件大小与脱敏原因，并在下一次 SHOWROOM 轮询复核直播状态。中断文件仍需核对后才能交付。
- Instagram 快拍查询区分确认空列表与状态未确认，保留各来源的脱敏结果及原有限流策略。

## v0.3.5 (2026-12-26)

- Instagram 公开快拍查询保留空列表返回的账号信息，拒绝将其他账号的空列表判为本次查询成功，并继续检查备用来源。

## v0.3.4 (2026-12-26)

- 修复保留策略清理历史缓存原图后导致 `ReplayCacheStore.List` 整房失败并阻断 QQ LINK 轮询（`QQ cache read failed`）的问题；已清理原图的旧帖标记为 `MediaMissing` 并跳过投递，不伪造已送达状态，也不再拖垮整房与后续新内容。
- 优化 Instagram 公开 Story 接口每日限流（HTTP 429 无 `Retry-After` 但响应体表明当日配额耗尽）的冷却时长至 6 小时，避免每 15 分钟重复撞限，同时保留备用接口即时回退。

## v0.3.3 (2026-12-26)

- 修复 Go 录制与 SHOWROOM 房间目录共存时的启动失败，恢复看板投影，并兼容上传器的回执位置与 Unix 秒时间戳。
- Instagram Stories 在首个接口返回未确认的空结果或无效媒体时尝试备用接口，保留身份与有效期校验。
- 整合直播录制适配、Telegram 与 OpenList 交付卡片、下载进度及 SQLite 执行记录修复。
- 同步 ChatGPT 插件的 OAuth 能力声明、工具参数结构和服务发现，写操作仍受服务端配置和授权范围限制。

## v0.3.2 (2026-12-23)

- **HLS 直链（`.m3u8`）直投 Telegram**（[PR #37](https://github.com/sweetcpt/gotorelay/pull/37)）：
  - 新增 `hlsdl` 直链载荷解析与下载链路：粘贴 `.m3u8` 直链即可通过 `yt-dlp` 下载并经 `rclone`/本地链路交付到 Telegram，新增 `/hlsdl status | cancel [id] | dest [remote:path]` 管理命令。
  - 下载后统一 `remux` 为 `faststart` MP4 再上传，保证移动端边下边播；通知配文保留原有 hashtag 下划线不被转义。

- **社交配文统一、Instagram 快拍稳定性与 Telegram 体验增强**（[PR #38](https://github.com/sweetcpt/gotorelay/pull/38)）：
  - 以 `services/monitor` 配文模板为唯一基准，抽出共享包 `socialcaption`，统一「手动 + 轮询」两端四段式富文本排版（顶部主体+平台标 → JST 时间+原链接 → 正文 → 检索标签），Go 与 Python 两端输出完全一致；多图 album 合并为单条配文去重，上传文件名带账号名。
  - 修复 `download.instagram` 固定作用域存在两个 Cookie 会话时硬失败的问题（多 Cookie 时确定默认选择），公开可解析链接在无共享池时走免 Cookie 原生源；补齐 Instagram 视频快拍元信息与 `ins-downloader 0.7.0` 快拍回退解析。
  - Telegram 体验增强：单图/单视频/媒体组配文默认置顶（`show_caption_above_media`），纯文档/zip 保持原样不置顶；收到链接即对原消息贴 👀，任务终态更新为 👍 / 😢，反应失败静默降级、绝不阻断任务。

- **OpenList 公开归档链接与 `/get gd` 手动归档模式**（[PR #39](https://github.com/sweetcpt/gotorelay/pull/39)）：
  - 新增 `/get gd <url>`（Telegram + 归档）与 `/get gd-only <url>`（仅归档，完成后回传链接卡片）两个手动归档模式，归档到独立 `openlist-gdrive` 目标（`Archive` 目录），不占用 Showroom 既有路由。
  - 归档完成后生成公开归档链接卡片（基于可配置的 OpenList public base URL），并附 `copy_text` 按钮便于一键复制，便于跨端分享历史媒体。

## v0.3.1 (2026-12-23)

- **Instagram `ins-downloader 0.7.0` 接入与快拍稳定性修复**（[PR #36](https://github.com/sweetcpt/gotorelay/pull/36)）：
  - **接入 `ins-downloader 0.7.0`**：升级并集成新版 `ins-downloader` 协议与快拍元数据解析能力。
  - **整页快拍防串帖校验**：针对快拍整页链接增加严格防串帖校验，拦截下载器误返回普通帖子（Post/Reel）的结果，避免错抓误发。
  - **视频快拍回退修复**：修复视频快拍下载与元信息缺失时的回退逻辑，提升快拍视频成功率与稳定性。
  - **统一配文与时间补全**：统一 Instagram 帖子与快拍的元信息配文格式，补全缺失的发布时间字段。

## v0.3.0 (2026-12-23)

- **MCP v2 Phase 1 — 核心业务工具聚合、OAuth 1h/60d 长续签与插件 2.0.0**（[PR #25](https://github.com/sweetcpt/gotorelay/pull/25)）：
  - **56 → 7 核心业务工具收敛与个人直通模式**：原有 56 个细粒度业务工具聚合为 6 个默认只读工具（`relay_overview` / `relay_tasks` / `relay_monitor` / `relay_recording` / `relay_config` / `relay_logs`）+ 1 个 opt-in 写工具（`relay_mutate`）；新增 `mcp_owner_direct_mode`，日常写操作一步直通、高风险操作（`redeliver_target` / `cancel_task`）保留 `confirm: true` 门禁，非凭据业务字段放宽可读性，真实凭据/Cookie/Token/密码严格脱敏。
  - **OAuth Gateway 1h / 60d 自动续签与直连鉴权**：Cloudflare OAuth Gateway 正式确立 **Access Token 1 小时（`3600s`）+ Refresh Token 60 天（`5184000s`）** 自动续签策略，对齐 `@cloudflare/workers-oauth-provider@1.3.0` 刷新令牌轮换行为，补齐 401/403 `WWW-Authenticate` 重连提示与 ChatGPT / Gemini 客户端兼容；`apps/mcp` HTTP 鉴权同时支持 `X-MCP-Client-Token` 与 `Authorization: Bearer <token>`，新增 Codex / Claude Code / Gemini CLI 接入配置模板。
  - **ChatGPT 插件 2.0.0 与 4 项真实跨进程 E2E 强制验收门禁**：插件清单、`package_remote.py`、4 个 Agent Skills 及 `workflows/` 契约同步升级至 `2.0.0`；4 项真实跨进程 E2E（`real_business` / `real_action` / `real_diagnostic` / `real_python_owner`）纳入 `integrations/chatgpt/tests/acceptance.py` 强制门禁，缺失、跳过或失败均阻断放行。
- **MCP v2 Phase 2 — 独立受控 VPS 运维工具扩展（7 读 / 11 全量）**（[PR #26](https://github.com/sweetcpt/gotorelay/pull/26)）：
  - 新增 4 个受控 VPS 运维工具：默认只读 `vps_monitor`（健康、磁盘与服务监控）以及写权限受控工具 `vps_config`（白名单配置读写与敏感字段脱敏）、`vps_service`（受控服务状态查询与启停）、`vps_exec_safe`（受控安全命令白名单执行），全量开放时合计 11 工具（7 读 + 4 写）。
  - 同步扩展 `workflows/` 契约、Agent Skills、OAuth Gateway 7/11 权限白名单与单测；`acceptance.py` 在完整保留 Phase 1（`mcpapi` / `mcpaction` / `mcpquery/taskread` 与 4 项真实跨进程 E2E）基础上叠加 `./internal/server/vpsops` 验收。
- **CI 发布门禁解耦与按分支安全扫描**（[PR #29](https://github.com/sweetcpt/gotorelay/pull/29)）：
  - `release-candidate.yml` 复用同 SHA 已通过的常规 `push` CI 与 `Security checks` 结果（不再强制重复触发手动全量 CI），允许合理的路径过滤跳过项，并按当前分支历史限定 `gitleaks` 扫描范围；修复 SQLite 孤立待处理任务查询的 `LEFT JOIN` 边界条件。

## v0.2.23 (2026-12-23)

- **Telegram 视频投递与流式状态修复**：修复超过 10 MiB 的 MP4 被误送入图片预览缩放而报 `oversized replay preview does not support .mp4` 的问题，仅图片走预览缩放，视频保留正常视频发送链路。任务状态改为单条消息原地累计时间线（入队、开始下载、下载完成、开始转发、转发完成/失败及原因摘要），私聊入队回执直接展示带可复制任务编号的状态卡片，失败终态不依赖告警冷却且重试不会刷屏。任务编号统一为等宽代码样式，bot 标签统一为 `#tgbot`（如 `#tgbot #TikTok`），修复原画文件名重复平台前缀（如 `tiktok.com-tiktok.com-`）并过滤 `source` 占位配文行。

## Unreleased

- **Telegram 手动重下载**：手动发送已完成的相同链接会重新下载最新源并交付；排队、下载、等待上传、上传中的任务继续去重并返回实际状态，部分成功、不确定回执、取消及自动化采集任务保持原有幂等与清理保护，JSON 与 SQLite 账本行为一致。

- Telegram 新增 `/get public <链接>`：仅对明确标为公开的 Instagram 帖子/Reel 使用第三方原生下载器，普通 `/get` 保留原登录下载路径；缺项图集不交付，Indown 混合图集按原顺序交付，沿用暂停与恢复门禁。

- **CI 按改动补测**：常规保留 Go、Python、WebUI 与安全门禁，按影响选择 race、Docker、MCP 和发布演练；整理重复检查。发布仍要求同一个 master 提交的全量检查、独立安全扫描与产物校验。

- Telegram 通知与 QQ 接口校验完整 JSON 响应，拒绝超过 1 MiB 或包含额外内容的回执。QQ 媒体哈希计算可随任务取消，迁移及备份复用缓冲区。

- Instagram 原生采集的三次启动测试现可在 Windows 和 Linux 上使用同一个离线 CLI 测试程序。

- SQLite 在停机前完成在线备份。备份失败或期间有新写入时，保留旧进程运行并中止升级。
- JSON 迁移按单条记录限制读取，保留大账本的流式处理。传输优先级配置限制为 16 MiB。

- **SQLite 运维升级门禁**：现有 SQLite 运行实例可通过 `--sqlite-runtime` 执行代码升级；维护脚本在停机前后核验任务、队列、逐目标回执及录制状态，使用 SQLite backup API 保存数据库快照。仅回滚代码并保留最新数据库，不覆盖历史 uncertain 证据或重放投递。

- SHOWROOM 的 AcFun 封面按 4 MiB 分块。拒绝异常视频分块大小，上传期间文件长度发生变化时停止提交。

- SQLite 重启恢复保留已隔离任务的时间戳和媒体 ID。维护升级校验历史迁移、活动租约、清理、回放、运行程序及回执，按窗口记录恢复服务。
- 运行时与离线迁移读取 Instagram 会话池清单时均强制执行 1 MiB 上限。

- **磁盘告警路由与阈值**：低空间提醒阈值调整为 10 GiB；低空间、严重不足及探测失败告警只发送到已配置的管理通知目标，不再广播到任务的所有 Telegram 投递群。
- **Telegram Peer Cache**：使用已认证账号的 dialogs 或 updates 发现 User/Channel AccessHash，按账号隔离持久化到 SQLite。缓存超过 24 小时后重新解析；Bot 会话通过 updates 或可解析的用户名补充哈希。缺少哈希的纯数字频道文本通知可通过同一账号的 Bot API 发送，并校验消息回执。

- **多目录媒体清理边界**：Janitor 支持显式、最小化的多个清理根目录；分别覆盖临时文件与 Collector Media，不再把合法的 collector-media 文件误判为越界，也不扩大到共同父目录。
- **SQLite Ops 迁移兼容性**：保留跨平台规则的规范化存储键与原始来源账号 ID，避免 Instagram/X/YouTube 规则在 JSON→SQLite 投影时因命名空间键与记录 ID 不同而中断；SQLite 重载按平台和来源 ID 恢复原路由键。

- Showroom 原生录制沿用日本时间命名与旧投稿标题占位符；Bilibili 明确的预上传 601 限流进入持久冷却和安全延迟队列，不确定回执不重发。离线回归覆盖 JSON/SQLite 调度和重启恢复。

- **SQLite 运行时收口**：`ReplayCoordinator` 的任务状态、逐消息状态及扩展字段改由 `gotorelay.db` 持久化；旧 `collector-replay.json` 通过哈希与记录数校验迁移，原文件保留为审计来源。
- **账号与投递规则迁移**：Ops AccountStore 改为 SQLite 规范化表，覆盖账号元数据、Telegram/OpenList 目标、房间规则、通知规则、集成开关及失败历史；`ops-accounts.json` 仅作为一次性迁移源，凭据仍保存在独立受限目录。
- **Instagram Shared Pool 单一状态源**：迁移 Manifest/Cookie 登录指纹、pool/account generation、暂停、in-flight、请求冷却与 discovery claim 到 SQLite；Go 不再读写旧 JSON 状态桥，保留共享互斥锁；Cookie 探测与变更先检查 SQLite 风险门禁。
- **迁移安全**：重复或过期 generation、未完成外部操作、账号身份变化及 SQLite 已有运行时状态均 fail closed；迁移不删除旧 JSON、Cookie 或媒体文件。

## v0.2.3 (2026-11-27)

- **运行工作台与执行步骤证据（WebUI Workbench）**：新增运行工作台指标面板（运行中、已排队、待处理、失败、今日完成、Showroom 录制中）、子进程执行步骤可折叠追踪（`execution_steps`、`processrun/evidence`、`worker/execution`），支持任务列表/详情刷新中断时只读降级保留并锁定写按钮，以及并发重试防误触保护。
- **Cookie 与共享池治理（Agent A + 线上补丁融合）**：新增按平台/账号独立登录态自检（`check_login`）与共享 Instagram 会话池托管展示/持锁替换（`pool_managed`），替换凭据后自动失效旧健康缓存；保留视频可达性无下载探活（`--simulate --no-check-formats`）、`--js-runtimes` 传递、历史成功/终态失败样本自动复用及 AcFun 多槽位/匿名回退。
- **任务可靠性与 MCP 诊断（Agent B）**：隔离历史导入任务（`origin=legacy_import`）与实时任务统计及筛选（`origin` / `uncertain_only`），持久化队列派发重试退避（`dispatch_backoff` / `next_dispatch_at`），增强 MCP 只读任务投影与故障诊断证据，并同步 `action-tools-list.json` 与 `diagnostic-tools-list.json` 派生契约。
- **WebUI 与 B 站模板复用（Agent C + 跨模块连线）**：看板新增队列进度、批量重试工具栏、内联错误抽屉，支持 `biliup` 投稿模板导出/导入与房间级默认配置，修复房间规则 B 站投稿参数经 `RouteSnapshot`/`Task` 到 `worker` 的透传并保留 TikTok 默认参数兜底；修复 `openlist_test.go` 并发写 Map 竞态。
- **发布与回滚兼容加固**：`deploy/release_idle.py` 兼容 Go 数组账本、区分历史失败下载前置任务上的 `historical_pending`、并对 `v0.2.3` 语义字段与 `execution_steps` 执行 `ops-accounts.json` 降级门禁；`deploy/upgrade_maintenance.py` 锁定经审计的历史可信基线哈希、补齐 `gotorelay-mcp.service` 与 `showroom-recorder.service` 停启恢复及回滚前全量 `state/` SHA-256 备份（`gotorelay-pre-rollback-*`），严格禁止旧版静默丢失新版字段或覆盖最新账本与回执。

## v0.2.2（待发布）

- Cookie 检查复用该平台最近成功的视频；没有记录时可指定一次，成功后自动记住。yt-dlp 只读格式，不下载媒体。
- 清理监控用途的重复文案，保留原用途和文件。
- AcFun 下载可按用途使用多份 Cookie，未分配时保留独立文件或匿名下载。

## v0.1.2 (2026-11-25) — 中文更新日志

- 统一投递可靠性：Bilibili 投稿回执改为可验证状态，合集写入具备持久化重试、退避与并发保护；本地媒体清理必须满足逐目标回执与文件所有权门禁。
- TikTok 历史保护：新增只读 SQLite 快照导出 v2，保留原始记录与 NULL 字段；切换与回滚按迁移文档回填新投稿并冻结不确定记录，避免重复投稿。
- OpenList 通用投递：新增多目标配置、流式上传、驱动哈希优先的文件身份核验、只读逐文件对账与 `size_only` 弱回执清理门禁；驱动不提供哈希时保持冲突或不确定，不覆盖、不重复上传。
- WebUI：新增 OpenList 目标管理与启停、任意来源组合投递、远端路径/回执强度/失败原因展示及不确定任务安全对账操作。
- 发布安全：仅从审核过的允许清单生成独立单根导出历史，不推送内部敏感 Git 历史；CI 覆盖 Go/Python/Redis、安全扫描与不可变 Linux amd64 制品。
- 本版本为正式发布候选 v0.2.0-rc1 对应的 SemVer 发布版本；正式发布不等于 VPS 部署，真实上传、投递与媒体删除仍需后续授权。

## Unreleased

- Showroom 原生录制沿用日本时间命名与旧投稿标题占位符；Bilibili 明确的预上传 601 限流进入持久冷却和安全延迟队列，不确定回执不重发。离线回归覆盖 JSON/SQLite 调度和重启恢复。

- 增加 2 GiB 录制分段上传离线基准。2 核、2 GiB 隔离 Linux 来宾两次整机采样峰值最高 290,926,592 字节。共享 WSL 测得 710,410,240 字节，超过门限。生产服务组合仍需切换时实测。

- 退役 Monitor、Showroom、Streamlink 的 Python 守护入口，保留离线协议夹具。新发布包拒绝旧守护脚本，安装器只生成 GotoBot 单元，升级和回滚均不自动启动旧生产者。

- 移除 Y2A 投稿桥及旧 Python 上传器。需要扫码登录和凭据检查的安装可将 y2a_bridge_path 指向 apps/gotobot/tools/publisher_auth/credentials_cli.py，原私有凭据路径保持不变。

- 原生采集调度在来源锁内复核账号归属，拒绝未注册的 YouTube 任务。Instagram 的 Stories 和显式配置的 Feed/Reels 使用独立基线、SQLite 共享池和显式代次恢复。Python 凭据管理助手改为可选。

- 原生 Showroom 录制接管旧上传锁，Worker 每个目标开始前流式复核已冻结的录制指纹。文件被替换时隔离并保留已取得的目标回执。

- 原生 Streamlink 支持配置锁接管、旧日志校验、按来源限并发、录制版本与回执门禁。可选 FFmpeg 转封装，SQLite 同时记录 TS 和 MP4 指纹，默认保留文件。

- Go 内部代码按 store、scheduler、collector、media、delivery、security、server、config 八个域组织。同步更新验收入口、WebUI 嵌入资源和安全扫描路径。

### SQLite runtime

- API、WebUI 与 MCP 由 Go 控制面统一绑定和关闭，并读取同一 SQLite 任务与回执。MCP 共享池 generation 恢复使用精确授权和独立审批。

- 旧账本恢复合并、跨目录路径改写和 TalkVault SQLite 回放导入逐条流式处理。校验失败时保留原文件或回滚事务。

- 移除 Go Redis/Asynq 依赖及运行入口，CI 改用 SQLite 集成验收。旧队列快照仍可离线校验。
- 为运行时配置、凭据和状态读取设置上限，采集器媒体响应通过共享缓冲区流式写盘，超限时保留原有文件。
- Linux 离线验收覆盖 SQLite 重启、未知投递对账及 2 GiB 媒体中断上传，另记录了 cgroup 内存峰值。

- Go 主进程默认使用 SQLite 任务账本、逐目标回执和持久队列。启动前验证已迁移文件的行数与 SHA-256，运行时以实例锁隔离重复 owner。
- OpenList 逐文件回执保留原始顺序，AcFun 使用原生分片，Telegram 使用单线程分片上传。媒体清理会复核逐目标回执、文件指纹与跨任务引用。
- 原生 Showroom 可持久暂存录制，重启后复核原文件并提交一次任务。Instagram generation 恢复要求管理员明确确认，记录操作审计。

### Security & Reliability
- Restricted WebUI `/logout` to same-origin `POST` requests (rejecting `GET` with `405` and cross-origin `POST` with `403`) with regression tests.
- Added `ReadTimeout` (30s) and `WriteTimeout` (60s) to WebUI `uiServer`, and cleared per-connection write deadlines on the SSE `collectorStreamAPI` endpoint.
- Handled `json.Marshal`/`json.Unmarshal` errors explicitly in `qqlink.Client`, `mcpaction.Service.view`, and `ops.showroomPlatformFromRaw` instead of silently ignoring failures.
- Replaced bare `except:` blocks in Python services (`monitor.py`, `acfun_uploader.py`, `bili_sdk/utils/sync.py`), skipped tests gracefully when optional dependencies (`ffmpeg`/`go`) are absent, degraded `security_scan.py` `history-boundary` to `NOT_RUN` without `.git`, and fixed broken relative links in `AGENTS.md` and `docs/`.

- Unified runtime data directory: `GOTORELAY_DATA_DIR` (or `data_dir`) now carries config, credentials, state, media, logs, cache, tmp and backups for Go, Monitor, SHOWROOM and Streamlink while legacy layouts keep their historical paths until explicit migration.
- Added `gotorelay-data` for dry-run migration, conflict detection, resumable repeats, absolute-path rebasing, slim/full verified snapshots, cross-path restore and ledger-preserving rollback; full backups include ledger-referenced unfinished temp media and exclude unreferenced temp files.
- Added read-only asynq/Redis queue evidence to backups; restore never replays old queues and uses the merged task ledger as authority.
- Fresh installs, systemd and Docker now place programs under `/opt/gotorelay` (or an image) and data in `/var/lib/gotorelay` (or the `gotorelay-data` volume); `upgrade_maintenance.py` accepts `--data-dir`.
- Added lifecycle cleanup for cache/logs with ledger-based media protection, cross-component path tests, and a `data` acceptance suite covering migration, upgrade failure, restart recovery, cross-path restore and rollback.
- Security hardening: restore/rollback default to dry-run until `--apply`; migration, backup, restore and lifecycle share one per-root `root.lock`; migration/backup use cross-file stability fences; restore blocks newer business state unless `--allow-newer`, rejects path traversal/symlinked destinations, and life cycle protection covers whole referenced task directories and recently active temp directories.
- Align repository guidance with the shared `gotorelay-context` workflow, existing Superpowers skills, issue-based collaboration, and current-state handoff with separate historical evidence.
- Documentation-only revision; not a new release or deployment.

## v0.1.1 (2026-11-25)

- MCP v1/v1.1 development includes 56 tools and 24 business actions, with local OAuth gateway integration and isolated tests. Actual remote OAuth and production deployment are separate verification steps.
- Reuse the existing release artifact and maintenance tooling for coordinated upgrade and rollback. Release availability does not establish production installation.

## v0.1.0 (original planned entry)

- Adopt GotoRelay as the repository brand and GotoBot as the Go core name.

- Integrate Go download and delivery priorities, including independent destination priorities and Showroom scheduling.
- Coordinate Instagram discovery and downloads across authorized accounts using a shared session manifest, lock, and durable pause state.
- Retain local task deduplication and per-destination receipts for Telegram, Bilibili, AcFun, and storage workflows.
- Add bilingual onboarding, configuration examples, and CI for Go, Python, Redis, and security checks.
- Require Go 1.26.11 for its standard-library security fixes.
- Move the Go module to `apps/gotobot` and the Python components to `services/`. Stage deployment files from a verified commit while keeping existing host paths.
