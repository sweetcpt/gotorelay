---
name: gotorelay-media
description: 任务、媒体与交付证据查询。
compatibility: Requires locally configured GotoRelay MCP server. Remote Host installation is not verified.
metadata:
  author: GotoRelay
  version: "1.0.0"
  status: verified-local-read-only
---

# gotorelay-media

以真实 tools/list 和 [工具契约](../../workflows/contracts.json) 为准。

1. 用 list_tasks 按状态、来源、目标、安全搜索词和时间范围筛选，按 next_cursor 分页。
2. 用 get_task 查询任务详情与真实磁盘证据；get_delivery_receipts 和 get_media_info 分别读取目标回执与媒体元数据。
3. 不把终态等同于交付成功；uncertain 需对账，不重发。保留状态不是磁盘存在证据。

## 安全边界

默认模式仅使用已注册、已授权的只读工具。默认模式不得调用写方法或实际采集、下载、上传；任何模式均不得启动录制、刷新 Cookie、调用 Shell 或任意 HTTP。不得披露凭据、内部 ID、路径、签名 URL。分页沿用原条件，遇到过期重新查询。区分观测时间、freshness、缺失与真实失败。没有证据不推断成功。

## 可选本地操作模式

只有真实 tools/list 包含 list_action_capabilities 且返回相应 grant 时，才能按 [动作矩阵](../../workflows/operation-matrix.md) 操作。先 preview_operation，prepare_operation 使用稳定幂等键，要求独立 owner 通过本机审批路径批准（或服务端明确允许窄 direct），再 execute_operation；不能自行批准、不能用用户聊天中的确认代替。

submit_media、retry_task、cancel_task：先检查 list_action_capabilities 的 media_platforms；仅使用精确媒体 URL、现有目标与任务。Linux opt-in 的 X/IG/YT/Bilibili 执行器缺失或不支持格式时停止，不替换链接、降级或切换账号；提交可能自动上传，必须预览目标和副作用。保留成功/uncertain 回执，不重发。

立即受理不代表完成，使用 get_operation、list_operations 及既有读工具回查。对超时/uncertain 查询同一 operation，禁止另建键重发。
