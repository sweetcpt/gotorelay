# gotorelay-operations evidence

1. get_system_status 只验证 API 探活，不代表整机健康；get_system_overview、get_task_overview、get_resource_summary 查询实际摘要。
2. get_recent_events、get_audit_summary、get_delivery_failures 查询安全分类和别名。
3. list_upload_accounts、list_delivery_targets、list_delivery_rules、list_delivery_routes、preview_route、list_notification_rules、list_integrations、get_upload_priority 查询配置与只读预览。

See ../../workflows/contracts.json and tools-list.json for the verified contract. All operations are read-only; unknown is not success.
