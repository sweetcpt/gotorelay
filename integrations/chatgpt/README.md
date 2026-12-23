# GotoRelay Agent Plugin (MCP v2 — Phase 2: Core + VPS Ops)

在 Phase 1 核心业务工具（6 读 + 1 写）基础上，Phase 2 独立扩展 **4 个受控 VPS 运维工具**：
- 默认只读（7 工具）：Phase 1 6 个业务查询工具 + `vps_monitor`（系统/磁盘/服务健康只读监控）
- 启用写权限后（11 工具）：`relay_mutate` + `vps_config`（白名单配置读写与敏感字段脱敏）、`vps_service`（受控服务状态/启停）、`vps_exec_safe`（受控只读/安全命令白名单执行）

- 本地 stdio / HTTP Bearer 直连配置：见 `config/LOCAL-STDIO.md`
- 读契约与工作流：`workflows/contracts.json`、`workflows/diagnostic-contract.json`、`workflows/diagnostic-runbook.md`
- 写动作矩阵与确认门禁：`workflows/operation-matrix.md`、`workflows/action-contract.json`
- 远程 OAuth 入口：见 [OAuth gateway](oauth-gateway/README.md)（7 读 / 11 全量权限白名单，Access Token 1 小时 / Refresh Token 60 天自动续签，`@cloudflare/workers-oauth-provider@1.3.0` 上一枚刷新令牌 1 步宽限窗口）
- 验收与门禁：`tests/acceptance.py` 在完整保留 Phase 1 验收（`mcpapi`/`mcpaction`/`mcpquery/taskread` 与四项真实跨进程 E2E 门禁）基础上叠加 `./internal/server/vpsops` 验收。

## 升级与回滚说明（Phase 1 → Phase 2）

- **兼容性变化**：在 Phase 1 6/7 工具基础上增量开放 `vps_monitor`（默认只读）与 `vps_config`/`vps_service`/`vps_exec_safe`（写权限）；未影响既有业务工具签名与任务账本。
- **独立回滚**：Phase 2 可独立回滚至 Phase 1（关闭 VPS 路由与工具注册并恢复 6/7 OAuth 白名单），无需回退 Phase 1 核心业务工具与 OAuth 续签配置。
