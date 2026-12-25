---
name: gotorelay-recording
description: SHOWROOM / Streamlink 录制器、录制任务与独立渠道交付查询及探测操作（MCP v2）。
compatibility: Requires GotoRelay MCP v2 server (local Bearer or remote OAuth gateway).
metadata:
  author: GotoRelay
  version: "2.0.0"
  status: production-v2-full
---

# gotorelay-recording

以真实 tools/list 和 [工具契约](../../workflows/contracts.json) 为准。

1. `relay_recording(view="showroom_overview" | "showroom_rooms" | "recorder_rooms" | "showroom_history")`：查询 SHOWROOM 录制器配置与历史观测记录；录制状态不等于实时开播证据。
2. `relay_recording(view="showroom_deliveries")`：查询逐渠道阶段与分片计数，结合 `relay_tasks(view="list", kind="recording")` 与 `relay_tasks(view="receipts")` 关联账本。
3. `relay_recording(view="streamlink_overview" | "streamlink_targets" | "showroom_integration")` 与 `relay_config(view="p3_accounts" | "p3_routes" | "qqlink")`：查询 Streamlink、录制投稿配置与独立 QQ LINK 状态（QQ 链路不能当作统一回执）。

## 安全边界

本插件已启用 MCP v2 全量 11 工具（7 只读 + `relay_mutate` + `vps_config`/`vps_service`/`vps_exec_safe`）。不得披露真实凭据、Cookie 或签名 URL。区分观测时间、freshness、缺失与真实失败，没有证据不推断成功。若服务端降级为只读模式，则仅调用 `relay_recording` 与 `relay_tasks`。

## 写操作规范（`relay_mutate`）

按 [动作矩阵](../../workflows/operation-matrix.md) 执行 `probe_showroom`、`probe_streamlink`、`verify_account`、`add_recorder_room`、`update_streamlink_target`、`set_streamlink_settings`。高危动作须遵循服务端 `confirm: true` 门禁。证据仅覆盖实际探测，live 与 recording 不同；配置保存不代表外部录制器自动 reload（如需重启服务请按权限通过 `vps_service` 单独操作）。
