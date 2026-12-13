# 本地 stdio

在 apps/mcp 构建 gotorelay-mcp，加入 PATH。注入 GOTORELAY_MCP_API_ORIGIN（仅 loopback 专用机器 API）及 GOTORELAY_MCP_TOKEN（独立 X-MCP-Token，不复用旧凭据）。服务端私有 GOTORELAY_MCP_READ_KEY 不传入 adapter。HTTP 模式另外配置 GOTORELAY_MCP_HTTP_CLIENT_TOKEN。默认关闭服务端 MCP，不开放公网。使用 tests/acceptance.py 验证隔离 fixture；本地通过不代表真实 Host 安装通过。

## 本地主动执行（默认关闭）
仅由可信 owner 在隔离开发/正式审查通过的本地配置中显式设置 mcp_write_enabled: true、mcp_write_identity、mcp_write_scopes（必须含 read:operations）和 mcp_action_grants。每条 grant 指定 action、精确 objects、精确 related 对象（含计划全部目标），direct 默认 false，仅 rename_person 和三个无外发 probe 可按窄策略开启。别名由当前 read key/owner/node 生成，以只读查询取得；禁止通配。配置示例的凭据和授权表全部留空。

服务端另设 GOTORELAY_MCP_WRITE_TOKEN、GOTORELAY_MCP_APPROVAL_TOKEN，独立生成，不与 read token/read key/旧 API/面板凭据复用。Adapter 只注入 GOTORELAY_MCP_ADAPTER_WRITE_ENABLED=true 和 GOTORELAY_MCP_WRITE_TOKEN，保留原 read token；**绝不把 owner approval token 或私有签名 key 传给 adapter/Host/模型。** 普通安装保持 42 read-only，opt-in 后发现权限并提供额外六个工具。服务端每次调用独立鉴权。

1. list_action_capabilities 查询真实授权；preview_operation 纯预览；prepare_operation 持久化精确计划、固定 idempotency_key 与待批准操作。
2. 独立 owner 在自己的可信本机交互终端运行 `python integrations/chatgpt/owner_approval.py <operation_id>`（可选 --origin 指定 loopback 端口）。以隐藏输入给独立 owner token；阅读服务端返回的完整计划/digest/目标/风险，亲自输入 APPROVE 加完整 digest 或 REJECT 加完整 digest。此 CLI 不执行任务。不能让 agent 代输、不能把 token 发进对话，模型说已确认不构成审批。
3. execute_operation 提交原 operation_id 和 plan_digest；立即调度不是完成。超时查同一 get_operation / list_operations，再通过原 get_task、get_delivery_receipts、监控或配置读工具复核。重复调用同 ID/参数不会再执行；不要新建幂等键重发 uncertain。
4. 新增的操作持久层、默认关闭配置和动作矩阵见 workflows/operation-matrix.md。启用前独立审核，禁止直接用于生产或远程 Host。
