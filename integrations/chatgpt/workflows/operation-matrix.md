# MCP v2 写操作能力矩阵（Phase 1：7 工具架构）

MCP v2 Phase 1 将原有 56 个细粒度业务工具收敛为 **7 个高内聚业务工具**：
- **6 个默认只读工具**：`relay_overview`、`relay_tasks`、`relay_monitor`、`relay_recording`、`relay_config`、`relay_logs`。
- **1 个 opt-in 业务写工具**：`relay_mutate`。

## 1. 统一业务写工具：`relay_mutate`（26 个业务动作）

在服务端开启 `mcp_owner_direct_mode: true` 后：
- **日常写动作（24 个）**：默认 `mode="direct"` 一步直通执行，返回统一结构与 `operation_id`；仍支持 `mode="preview"` 预览与 `mode="get_operation"` / `mode="list_operations"` 回查。
- **高危动作（2 个：`redeliver_target`、`cancel_task`）**：服务端强制要求 `confirm: true`。未携带时返回 `CONFIRMATION_REQUIRED` 与完整计划预览，经用户确认后再传 `confirm: true` 执行。

| 分类 | 动作列表 | 门禁 |
|---|---|---|
| 任务与媒体 (`write:tasks`) | `submit_media`、`retry_task`、`resolve_task` | 直通 |
| 高危任务 (`write:tasks*`) | `redeliver_target`、`cancel_task` | `confirm: true` |
| 人物与采集 (`write:monitor`) | `run_collector`、`create_person`、`rename_person`、`bind_source`、`create_source`、`set_source_enabled`、`set_monitor_config` | 直通 |
| 录制与探测 (`write:recording`/`probe`) | `add_recorder_room`、`update_streamlink_target`、`set_streamlink_settings`、`probe_showroom`、`probe_streamlink`、`verify_account` | 直通 |
| 路由与配置 (`write:config`) | `set_upload_priority`、`create_route`、`update_route`、`set_delivery_rule`、`set_notification_rule`、`set_target_enabled`、`set_account_enabled`、`set_integration_enabled` | 直通 |

机器契约：`workflows/action-contract.json`、`workflows/contracts.json`、`workflows/tools-list.json`。
