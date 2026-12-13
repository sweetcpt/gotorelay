# GotoRelay MCP adapter

42 项只读查询，官方 Go SDK。上游仅接受 loopback 的专用 /api/mcp/v1/* 机器 API；不回退旧 API 或 WebUI 会话。六个核心工具与 36 个领域工具，见 domain-contract.json 和 ../../integrations/chatgpt/workflows/contracts.json。所有工具具有输入/输出 schema 与只读注解，错误有固定错误码。无通用 HTTP、Shell 或文件读写能力。

默认 stdio；HTTP 模式另外需要客户端 token。服务端默认关闭，需要专用 token、独立私有签名 key 和 scope allowlist。参见 configs/examples/go.yaml 与 integrations/chatgpt/config/LOCAL-STDIO.md。运行 python integrations/chatgpt/tests/acceptance.py（从仓库根目录），验证隔离真实 store、两种传输、回归、vet、build、schema 和四个 Skills；不启动生产进程。poc/ 仅历史实验，不用于当前运行。

默认查询模式之外，独立 opt-in 操作模式注册六项工具（能力、预览、准备、执行、操作查询、审计），实际动作按服务器 scope/grant/owner 过滤。不得暴露 owner 审批凭据。写入契约见 spec/gotobot-actions.yaml；完整说明见 ../../integrations/chatgpt/workflows/operation-matrix.md 和 config/LOCAL-STDIO.md。

## 任务控制与查询权限

GotoBot 按服务端 `mcp_scopes` 白名单授权，默认空。外部 OAuth 登录不会增加机器 API 权限。`get_cookie_health` 和 `list_cookie_scopes` 均须显式配置 `read:monitor:sensitive`，普通 `read:monitor` 不包含此权限。仅返回脱敏元数据。

`get_delivery_failures` 要求 `read:config`。同时有 `read:tasks` 时附加当前账本中每个 failed 或 uncertain 目标的证据，没有这两类目标的失败任务记一条。total 统计证据条数，同一事件可能同时有账号与账本证据。核销只关闭账本告警，历史诊断与账号通知记录保留。

`python_monitor_status` 来自 Python 控制通道的签名心跳。未配置时诊断源标记为 not_configured。已配置但不可用时标记为 heartbeat_unavailable，检查 owner、签名、时钟和心跳有效期。健康心跳是 info，不产生错误桶。不要为查询自动启用写权限。

在独立写模式下，除 `read:operations` 外还需以下 `mcp_write_scopes`，并为对应 action 配置精确 objects（任务 ID）和 related（允许的目标别名）。三个工具都必须传 task_id 和稳定的 idempotency_key，不能启用 direct。

| 工具 | 写权限 | 操作 |
| --- | --- | --- |
| retry_task | write:tasks | 仅重试保留源文件的失败目标，其他目标保持冻结 |
| redeliver_target | write:tasks:redeliver | target_alias 必填。缺失或不安全的源返回 SOURCE_MISSING |
| resolve_task | write:tasks:resolve | decision 为 sent 或 not_sent 时指定 uncertain 目标的 target_alias。acknowledge 不传别名，仅核销已无源且没有不确定目标的失败告警 |

工具只准备审批请求。通用 preview_operation 使用 object、related、name 分别表示 task_id、target_alias、decision。本机 owner 核对目标、变更及 plan_digest 后独立批准，再用 execute_operation 执行。超时用 get_operation 查询同一操作，禁止换键重发。sent 记录人工结论，不生成平台回执或放行媒体清理。not_sent 仅转为失败，补投要重新审批。
