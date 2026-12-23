# GotoRelay MCP Adapter (v2.0.0)

基于官方 Go MCP SDK 构建的 GotoRelay MCP v2 适配器。上游仅连接本机 loopback 专用 `/api/mcp/v1/*` 机器 API，不回退旧管理 API 或 WebUI 会话。

## 11 工具聚合架构

原有 56 个细粒度工具已收敛为 **11 个高内聚工具**（默认只读模式注册 7 项；启用写权限后注册全部 11 项）：

| 类别 | 工具名 | 说明 |
|---|---|---|
| 业务只读（6） | `relay_overview` | 系统总览、API 探活、磁盘/清理资源、任务计数、组件版本与发布状态 |
| | `relay_tasks` | 任务列表、单任务详情、逐目标回执、媒体磁盘证据、投递失败清单、任务诊断 |
| | `relay_monitor` | 人物、来源、监控账号目录、采集状态/配置/运行时/归档、回放、Cookie 元数据、来源诊断 |
| | `relay_recording` | SHOWROOM/Streamlink 录制器总览、房间、历史、交付状态与集成配置 |
| | `relay_config` | 上传优先级、账号、目标、规则、路由、路由预览、通知、集成、QQ LINK、P3 录制上传配置 |
| | `relay_logs` | 结构化诊断日志、日志源、错误汇总、最近事件、管理审计摘要与操作诊断 |
| VPS 只读（1） | `vps_monitor` | 磁盘（`df -h`）、受限深度 `du -h --max-depth=2 /opt /var`、内存/负载与运行时统计 |
| 统一业务写（1） | `relay_mutate` | 覆盖全部 26 个业务写动作；开启 `mcp_owner_direct_mode` 后日常动作一步直通，`redeliver_target` / `cancel_task` 强制要求 `confirm: true` |
| VPS 运维写（3） | `vps_config` | 5 组白名单 `config.yaml` 参数查询/修改/回滚，写前校验、保留注释、自动 `.bak` 备份，严禁读写凭据字段 |
| | `vps_service` | 白名单 systemd 服务的 `status`、`logs`（自动脱敏）与 `restart` |
| | `vps_exec_safe` | 需显式开启 `mcp_vps_exec_safe_enabled`，无 Shell 直调白名单只读诊断命令（`sqlite3` 强制 `-readonly`） |

## 鉴权与接入

- **本地 / 远端 HTTP 模式**：`apps/mcp/internal/httpserve/guard.go` 同时支持 `X-MCP-Client-Token` 与标准 `Authorization: Bearer <token>` 常量时间校验。
- **Cloudflare OAuth Gateway**：`integrations/chatgpt/oauth-gateway/wrangler.example.jsonc` 与 `worker.js` 正式默认配置为 **Access Token 1 小时（`ACCESS_TOKEN_TTL=3600`）+ Refresh Token 60 天（`REFRESH_TOKEN_TTL=5184000`）自动续签**，401/403 自动返回 `WWW-Authenticate` 重连提示。
- **客户端接入模板**：参见 `integrations/chatgpt/config/LOCAL-REMOTE-HTTP.md`（Codex / Claude Code / Gemini CLI）与 `integrations/chatgpt/config/LOCAL-STDIO.md`。

## 验证与验收

- 本地轻量快检：`go -C apps/mcp vet -mod=readonly ./...`、`go -C apps/mcp test -mod=readonly ./internal/httpserve ./internal/tools -run "TestAll11|TestProtocol|TestStreamable|TestStateless|TestConsolidated" -count=1`、`python -B integrations/chatgpt/tests/validate_plugin.py`。
- 完整跨进程集成与 CI 验收：`python -B integrations/chatgpt/tests/acceptance.py`（交由 GitHub 托管 Runner 执行）。
