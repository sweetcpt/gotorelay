# MCP-001 A/C 方案对比证据（PoC，非交付运行路径）

本文件记录 A（官方 SDK 手写）与 C（精选 OpenAPI 生成）的对比。第二批已按 COMMON.md
2026-11-24 决议更新为冻结的六路由机器 API 合同。所有测试使用本机 loopback mock +
合成 token，未连接生产、未注册插件、未部署。

## 冻结的 mock 合同（第二批）

- `spec/gotobot-curated.yaml`：手写 OpenAPI 3.0.3，按 GPT 主控 COMMON.md 2026-11-24
  「冻结第一批集成接口」定义，字段沿用 MCP-002 `taskread` 投影契约。
- 六个批准操作（均 GET，`X-MCP-Token` 保护）：
  `getSystemStatus`(/health)、`listTasks`(/tasks)、`getTask`(/tasks/{id})、
  `getDeliveryReceipts`(/tasks/{id}/receipts)、`getMediaInfo`(/tasks/{id}/media)、
  `getTaskOverview`(/overview)，各带 `x-mcp: true` 与 `x-mcp-tool-name`。
- 统一 envelope `{api_version:mcp-v1, data, observed_at, freshness}`；错误 envelope
  `{api_version, error{code,message,retriable}}`；`Cache-Control: no-store`。
- 响应 schema 只建模白名单字段；原始 error/path/account id/URL/SHA256 一律不在 spec 中。
- 旧两路由草案（/health、/api/v1/tasks/{id}）已归档为
  `spec/gotobot-curated.v1-archived.yaml`，明确废弃，禁止使用。

## 方案 A：官方 Go SDK 手写（已采用，主运行路径）

- 依赖：`github.com/modelcontextprotocol/go-sdk v1.8.0`（唯一直接运行时依赖）。
  实测 go.sum h1: `KIvahhYqwtbeniWVPs3TcXEA7b8jEtwfBpOTAI+Urx4=`。
- 工具注册：`mcp.AddTool[In,Out]` 泛型（server.go:603），自动推断 input/output
  schema 并填充 `structuredContent`（server.go:454-468 实测）。
- 六工具 + 统一错误合同：handler 在错误时返回 `*mcp.CallToolResult{IsError:true}` 且带
  `ToolOutput{ok:false,error{code,message,retriable}}` 结构化内容。
- typed DTO 包 `internal/mcpapi`：envelope 严格校验（api_version/freshness/UTC observed_at）、
  逐字段解码、无 map[string]any / RawMessage 透传。
- 结果：全部测试通过（config/httpserve/gotobotclient/tools，含协议、六工具调用与权限负向、
  stdio/HTTP 端到端、Body 关闭、ID/枚举/必填校验、429/503 语义）；build/vet 通过。
- 协议握手实测：InMemory `2026-07-28`；Streamable HTTP 与手写 stdio `initialize` 均
  `2025-11-25`（SDK v1.8.0 对两种传输的实际差异，SEP-2575 per-request `_meta` 协商 +
  legacy initialize 回退）。不据此声明任何真实 Host 已兼容。

## 方案 C：精选 OpenAPI 生成（PoC 验证，未作为主路径）

### C1 - oapi-codegen v2.9.0 typed client（PoC 通过）

- 依赖：`github.com/oapi-codegen/oapi-codegen/v2 v2.9.0`（Apache-2.0）；
  生成代码依赖 `oapi-codegen/runtime v1.9.1`。kin-openapi v0.153.0（MIT）用于本地 spec 校验。
- 生成命令：`go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.9.0
  -config oapi-config.yaml ../spec/gotobot-curated.yaml`。
- 产物：`poc/generated/gotobot_client.gen.go`，含六个类型化方法
  (`GetSystemStatus/ListTasks/GetTask/GetDeliveryReceipts/GetMediaInfo/GetTaskOverview`)，
  结构体字段均为白名单；敏感字段检查为空。
- 测试：`poc/poc_test.go` 用 kin-openapi 校验 spec（禁止外部引用）、断言 6 个批准
  operation 与 `X-MCP-Token` security scheme，并用生成的 typed client 对 mock 逐个调用，全部通过。
- 结论：C1 可行且干净，作为 API 数量增长后的 typed client 基线。

### C2 - openapi-go-mcp v1.3.0 生成器（审查后不采用为依赖）

- 依赖与许可：Apache-2.0；go.mod 同时要求
  `github.com/modelcontextprotocol/go-sdk v1.8.0` **与**
  `github.com/mark3labs/mcp-go v1.5.0`（两套 MCP SDK），kin-openapi v0.152.0、jsonschema/v6。
- 源码证据：`pkg/generator/filter.go` 的 `parseXMCPExtension` / `includeOperation`
  实现 x-mcp 优先级与 `-exclude-by-default`（默认排除）；
  `pkg/generator/scaffold.go:40-41,261-263` 把 gosdk 与 mark3labs 都列为 scaffold 目标，
  runtime 有 `pkg/runtime/gosdk` 与 `pkg/runtime/mark3labs` 两套适配器。
- 决策：C2 = B（参考设计，不加入运行时/构建依赖）。双 SDK、3-Star 库的审计成本超过收益；
  其 x-mcp 默认排除与白名单思路已在 A 的 spec 与工具注册（只注册批准的六工具）中体现。

### 对照组（只参考，不新增进程/依赖）

- AWS Labs openapi-mcp、APISIX openapi-to-mcp：Python/网关方案，不新增常驻进程。
- github/github-mcp-server（B）：`ReadOnly` / `ScanReadOnlyHint` 白名单与注解思路已在
  A 的 `tools/list` 快照测试与真实 annotations 中体现，未复制其 Server。

## 最终决策（主控 COMMON.md 已批准 A+C1 回退）

采用 **方案 A 作为主运行路径**（官方 SDK 手写六项只读工具），
**方案 C1（oapi-codegen typed client + 精选 spec）作为 API 增长时的演进基线**，PoC 已验证可行。
不把 openapi-go-mcp、第三方 mcp-go、任何 Python/网关组件加入运行时依赖。
