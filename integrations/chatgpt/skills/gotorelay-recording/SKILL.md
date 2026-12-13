---
name: gotorelay-recording
description: 录制器、录制任务、Streamlink 和独立渠道交付查询。
compatibility: Requires locally configured GotoRelay MCP server. Remote Host installation is not verified.
metadata:
  author: GotoRelay
  version: "1.0.0"
  status: verified-local-read-only
---

# gotorelay-recording

以真实 tools/list 和 [工具契约](../../workflows/contracts.json) 为准。

1. get_showroom_overview、list_showroom_rooms、list_recorder_rooms、list_showroom_history 查询配置与观测记录；录制状态不是实时开播证据。
2. get_showroom_delivery_status 查询逐渠道阶段和分片计数；list_tasks(kind=recording)、get_task、get_delivery_receipts 关联账本。
3. get_streamlink_overview、get_streamlink_status、get_showroom_integration、list_recording_upload_accounts、get_recording_upload_config 查询实际配置/运行信息；get_qqlink_status 是独立 QQ 链路，不能当作统一回执。

## 安全边界

默认模式仅使用已注册、已授权的只读工具。默认模式不得调用写方法或实际采集、下载、上传；任何模式均不得启动录制、刷新 Cookie、调用 Shell 或任意 HTTP。不得披露凭据、内部 ID、路径、签名 URL。分页沿用原条件，遇到过期重新查询。区分观测时间、freshness、缺失与真实失败。没有证据不推断成功。

## 可选本地操作模式

只有真实 tools/list 包含 list_action_capabilities 且返回相应 grant 时，才能按 [动作矩阵](../../workflows/operation-matrix.md) 操作。先 preview_operation，prepare_operation 使用稳定幂等键，要求独立 owner 通过本机审批路径批准（或服务端明确允许窄 direct），再 execute_operation；不能自行批准、不能用用户聊天中的确认代替。

probe_showroom、probe_streamlink、verify_account、add_recorder_room、update_streamlink_target、set_streamlink_settings：证据仅覆盖实际探测，live 与 recording 不同；配置已保存不代表 reload。禁止强制停止或重启。

立即受理不代表完成，使用 get_operation、list_operations 及既有读工具回查。对超时/uncertain 查询同一 operation，禁止另建键重发。
