# GotoRelay Agent Plugin (MCP v2 — Phase 1)

默认提供 **6 个收敛后的本地只读业务工具**（`relay_overview`、`relay_tasks`、`relay_monitor`、`relay_recording`、`relay_config`、`relay_logs`）与四个可发现 Skills；显式启用 `GOTORELAY_MCP_ENABLE_ACTION_TOOLS=true` 且具备写权限后，开放第 7 个统一业务写工具 `relay_mutate`（覆盖原有 24 项受控业务动作）。Phase 1 保持**零 VPS 运维接口暴露**，默认 manifest 不注入写入或 owner 凭据。

- 本地 stdio / HTTP Bearer 直连配置：见 `config/LOCAL-STDIO.md`
- 读契约与工作流：`workflows/contracts.json`、`workflows/diagnostic-contract.json`、`workflows/diagnostic-runbook.md`
- 写动作矩阵与确认门禁：`workflows/operation-matrix.md`、`workflows/action-contract.json`（个人直通模式 `mcp_owner_direct_mode` 下日常写操作一步直通，仅 `redeliver_target` 与 `cancel_task` 保留 `confirm: true` 门禁）
- 远程 OAuth 入口：见 [OAuth gateway](oauth-gateway/README.md)（正式配置锁定 Access Token 1 小时 / Refresh Token 60 天自动续签，兼容 `@cloudflare/workers-oauth-provider@1.3.0` 上一枚刷新令牌 1 步重试宽限窗口、401/403 `WWW-Authenticate` 过期重连及 ChatGPT/Gemini 客户端）
- 验收与门禁：`tests/acceptance.py` 与 `tests/validate_plugin.py` 在隔离数据与离线外部边界下验收 stdio / HTTP 传输，并强制门禁四项真实跨进程 E2E（`TestRealBusinessE2E`、`TestRealDiagnosticE2E`、`TestRealActionE2E`、`TestRealPythonOwnerE2E`）。

## 升级与回滚说明（v1 → v2 Phase 1）

- **兼容性变化**：v1 的 56 个细粒度工具名（如 `get_task`、`prepare_operation`、`execute_operation`）已收敛为 v2 的 6 读 + 1 写工具；旧版客户端/网关需同步升级至插件 `2.0.0` 与新版 OAuth Gateway。
- **独立回滚**：Phase 1 未触及数据库 Schema 与 VPS 运维接口，如遇异常可直接回滚 `apps/mcp` 与 OAuth Gateway Worker 版本，不影响 GotoBot 主进程与现有任务账本。
