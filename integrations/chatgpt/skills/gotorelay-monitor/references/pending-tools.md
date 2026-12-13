# gotorelay-monitor evidence

1. list_people、get_person、list_sources、list_monitored_accounts 查询身份、绑定和 runtime_alias，不猜真实账号 ID。
2. get_monitor_config、get_collector_runtime、get_collector_status 查询配置与运行证据；list_collector_archive、list_replay_jobs、list_replay_cache 查询实际进度，用 task_id 关联 get_task。
3. get_cookie_health、list_cookie_scopes 查询允许范围内的元数据；存在或格式有效不代表登录成功。Instagram 独立 Stories/Feed/Reels、Python owner 缺少上游快照时为 unknown。

See ../../workflows/contracts.json and tools-list.json for the verified contract. All operations are read-only; unknown is not success.
