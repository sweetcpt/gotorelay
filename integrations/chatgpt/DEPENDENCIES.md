# 依赖声明与未接入清单（第二批更新）

## 本插件实际依赖

| 依赖 | 类型 | 版本/来源 | 当前用途 | 门禁 |
| --- | --- | --- | --- | --- |
| GotoRelay MCP Server (`gotorelay-mcp`) | 必需，外部进程 | MCP-001 HEAD `7c1197b302d7d688deb00a82e849740cec218e42` | 真实提供两个第一批只读工具 | 已构建到 TEMP 并实测；未接生产 |
| Agent Plugins 1.0.0 schema | 规范，开发期 | `plugin.schema.json` SHA-256 `0a4aad95ce337878ad38802ebf0daa3fde76abe3f65400c86bcbb1ec0b3ab883`；`mcp.schema.json` SHA-256 `6539175bfcdf43085855183e86da40ea94b166547a72b47ae9a0a390516d3acb` | 官方 JSON Schema 校验 | 已用 jsonschema 4.26.0 通过 |
| Agent Skills 规范 + 官方 skills-ref | 规范，开发期 | agentskills/agentskills @ `83021e2b…`，validator blob `22cf6f8a…`，Apache-2.0；本机安装包 `skills-ref 0.1.1`（CLI `agentskills`） | Skill frontmatter 校验 | 已用官方 CLI 通过；不进入运行时依赖 |
| `@modelcontextprotocol/ext-apps` | 可选 UI，未引入 | v2.1.0，commit `ea3e9d0e…`，许可证 NOASSERTION | UI 设计参考 | 未作为依赖；逐文件许可核对前不得引入 |
| `jsonschema`（开发期 venv） | 校验工具 | 4.26.0，隔离 venv，系统 TEMP | 真正标准 JSON Schema 校验 | 不在插件包内，不污染运行时 |
| Python 3.13 标准库 | 开发期 | 本机 3.13.14 | 自制一致性检查 + stdio 探针 | 脚本不安装第三方包 |

明确**未引入运行时依赖**：Go SDK、oapi-codegen、kin-openapi、任何 Python/Node 运行时包、任何下载器或媒体工具。这些属于 MCP-001 或其他任务，本包不重复添加，也不把开发期 venv 打包进插件。

## 工具依赖状态（COMMON.md 第二批六工具）

| 工具 | 路由 | 状态 | 归属 |
| --- | --- | --- | --- |
| `get_system_status` | 当前 `GET /health`；批准 `GET /api/mcp/v1/health` | 第一批真实可用；新路由未实现 | MCP-001 |
| `get_task` | 当前 `GET /api/v1/tasks/{id}`；批准 `GET /api/mcp/v1/tasks/{id}` | 第一批真实可用；新路由未实现 | MCP-001 |
| `list_tasks` | `GET /api/mcp/v1/tasks` | 已批准合同，未实现，不标可用 | 001/002 后续 |
| `get_delivery_receipts` | `GET /api/mcp/v1/tasks/{id}/receipts` | 已批准合同，未实现，不标可用 | 后续 |
| `get_media_info` | `GET /api/mcp/v1/tasks/{id}/media` | 已批准合同，未实现，不标可用 | 后续 |
| `get_task_overview` | `GET /api/mcp/v1/overview` | 已批准合同，未实现，不标可用 | 后续 |
| 监控/录制/配置/运维查询 | 按 002/003 矩阵 | 合同持续核验，未接入；草案在 `drafts/skills/` | MCP-002/003 |
| 所有写入工具（入队、投稿、重试、取消、配置变更） | — | 未开放，等待可信批准与持久幂等门禁 | MCP-004 / 主控 |

六工具的字段/错误语义见 `workflows/contracts.json:committed_six_tool_contract` 与 COMMON.md 第二批决议；保持 41 项覆盖矩阵可追溯，不因工具少而隐去业务数据。

## 代理不得做的事

- 不得把未实现的候选工具写进 `agents/openai.yaml` 当作已连接工具。
- 不得猜测 `dependencies.tools.value` 的 server identity 语义或填假 transport/url。
- 不得通过其他 MCP server、直接 HTTP、shell、文件、Redis、SQL、Docker socket 或 systemd 补偿缺失工具。
- 不得在 manifest 中写入 Cookie、token、私钥、真实 chat_id 或生产 URL。
- 不得在未获批准时注册、发布、连接或部署本插件；不得合并 master 或跨分支 cherry-pick。
