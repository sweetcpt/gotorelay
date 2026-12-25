---
name: gotorelay-media
description: 任务、媒体与逐目标交付回执查询及受控任务操作（MCP v2）。
compatibility: Requires GotoRelay MCP v2 server (local Bearer or remote OAuth gateway).
metadata:
  author: GotoRelay
  version: "2.0.0"
  status: production-v2-full
---

# gotorelay-media

以真实 tools/list 和 [工具契约](../../workflows/contracts.json) 为准。

1. `relay_tasks(view="list")`：按状态、来源、目标、搜索词和时间范围筛选任务，按 `next_cursor` 分页。
2. `relay_tasks(view="detail" | "receipts" | "media" | "failures" | "diagnose", task_id=...)`：查询单任务详情、逐目标回执、媒体磁盘证据、投递失败清单与任务诊断。
3. 不把终态等同于交付成功；`uncertain` 需先对账，严禁盲目重发；保留状态不等于磁盘存在证据。

## 安全边界

本插件已启用 MCP v2 全量 11 工具（7 只读 + `relay_mutate` + `vps_config`/`vps_service`/`vps_exec_safe`）。不得披露真实凭据、Cookie、Token 或签名 URL。分页沿用原条件；区分观测时间、freshness、缺失与真实失败，没有证据不推断成功。若服务端降级为只读模式，则仅调用 `relay_tasks`。

## 写操作规范（`relay_mutate`）

按 [动作矩阵](../../workflows/operation-matrix.md) 操作：
- 日常写操作（`submit_media`、`retry_task`、`resolve_task`）：在 `mcp_owner_direct_mode` 下默认一步直通，提交前应核对精确媒体 URL 与目标别名；保留成功与 `uncertain` 回执。
- 高危写操作（`redeliver_target`、`cancel_task`）：服务端强制要求 `confirm: true`，未带 `confirm: true` 时返回计划预览与 `CONFIRMATION_REQUIRED`，必须经用户明确确认后才传 `confirm: true` 执行。
- 受理不代表交付完成，操作后通过 `relay_mutate(mode="get_operation")` 与 `relay_tasks` 回查实际回执。
