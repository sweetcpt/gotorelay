---
name: gotorelay-monitor
description: 人物、来源、采集、归档、回放与凭据槽位元数据查询。
compatibility: Requires locally configured GotoRelay MCP server. Remote Host installation is not verified.
metadata:
  author: GotoRelay
  version: "1.0.0"
  status: verified-local-read-only
---

# gotorelay-monitor

以真实 tools/list 和 [工具契约](../../workflows/contracts.json) 为准。

1. list_people、get_person、list_sources、list_monitored_accounts 查询身份、绑定和 runtime_alias，不猜真实账号 ID。
2. get_monitor_config、get_collector_runtime、get_collector_status 查询配置与运行证据；list_collector_archive、list_replay_jobs、list_replay_cache 查询实际进度，用 task_id 关联 get_task。
3. get_cookie_health、list_cookie_scopes 查询允许范围内的元数据；存在或格式有效不代表登录成功。Instagram 独立 Stories/Feed/Reels、Python owner 缺少上游快照时为 unknown。

## 安全边界

默认模式仅使用已注册、已授权的只读工具。默认模式不得调用写方法或实际采集、下载、上传；任何模式均不得启动录制、刷新 Cookie、调用 Shell 或任意 HTTP。不得披露凭据、内部 ID、路径、签名 URL。分页沿用原条件，遇到过期重新查询。区分观测时间、freshness、缺失与真实失败。没有证据不推断成功。

## 可选本地操作模式

只有真实 tools/list 包含 list_action_capabilities 且返回相应 grant 时，才能按 [动作矩阵](../../workflows/operation-matrix.md) 操作。先 preview_operation，prepare_operation 使用稳定幂等键，要求独立 owner 通过本机审批路径批准（或服务端明确允许窄 direct），再 execute_operation；不能自行批准、不能用用户聊天中的确认代替。

run_collector、create_person、rename_person、bind_source、create_source、set_source_enabled、set_monitor_config：只使用实际 Go owner 或签名心跳证明归属的 Python owner 与已有来源别名；Python IG 必须明确 related=stories 或 feed_reels；冷却、暂停、去重不可绕过。保存不代表运行时生效。

Python 即时扫描用 get_operation 的 outcome.business_started_at、business_finished_at 和 scan 复核：discovered 是本次有界发现数，accepted 是持久受理数（不是已交付），skipped 包括去重/基线，failed 是未获必要受理的内容数。counts_complete=false 或缺少 discovered 表示不能声称完整计数；task_ids 仅列出已确认受理的子任务，超过 256 条时 task_ids_truncated=true，不得声称已枚举全部。逐个 get_task 查询实际回执、uncertain、保留和清理状态；扫描成功不代表真实外发成功。

立即受理不代表完成，使用 get_operation、list_operations 及既有读工具回查。对超时/uncertain 查询同一 operation，禁止另建键重发。
