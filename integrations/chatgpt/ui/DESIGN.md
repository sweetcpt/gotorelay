# UI design prototype (not a registered resource)

# 可选 MCP Apps UI：最小设计（本轮不实现完整 UI）

状态：设计稿与静态骨架。未构建 bundle、未接入 MCP server、未注册、未上线。**headless 工作流是主路径，没有 UI 也必须可用。**

## 目标与边界

首个也是唯一一个候选 UI：任务列表 / 单任务进度卡。只展示 `get_task` 已返回的安全字段，提供手动刷新。当前冻结工具没有 `list_tasks`，所以**列表视图等待 MCP-002 合同**；本轮只设计单任务卡。

不做：整套 GotoRelay WebUI 复制、HLS 播放、任意外链 iframe、通用 HTTP 代理、自动无限轮询、前端持有生产凭据。

## 官方 SDK 接线（依据 ext-apps v2.1.0 示例）

```ts
import { registerAppResource, registerAppTool, RESOURCE_MIME_TYPE } from "@modelcontextprotocol/ext-apps/server";

const resourceUri = "ui://gotorelay/task-card.html";

registerAppTool(server, "get_task", {
  title: "GotoRelay 任务状态",
  description: "按 task_id 查询任务安全状态摘要",
  inputSchema: ...,
  _meta: {
    ui: { resourceUri },
    csp: {
      connectDomains: [],
      resourceDomains: [],
      frameDomains: []
    }
  }
}, handler);

registerAppResource(server, resourceUri, resourceUri,
  { mimeType: RESOURCE_MIME_TYPE },  // = text/html;profile=mcp-app
  async () => ({ contents: [{ uri: resourceUri, mimeType: RESOURCE_MIME_TYPE, text: html }] }));
```

- 标准链接字段是 `_meta.ui.resourceUri`；旧别名 `openai/outputTemplate` 只在 Host-specific 需要时按 feature detection 使用。
- CSP 用 `_meta.ui.csp` 精确声明 `connectDomains` / `resourceDomains` / `frameDomains`。本设计三者都为空：UI 不直接向任何外部域名发请求，全部数据经 Host 的 `tools/call`。
- UI 侧用 `useApp` + `app.ontoolresult` / `app.ontoolinput` / `app.ontoolcancelled` / `app.onteardown`，主动刷新用 `app.callServerTool({ name: "get_task", arguments: { task_id } })`。所有调用使用有界超时（示例 5s）和取消信号。
- 静态 bundle 在构建机生成；服务端只 embed 静态文件，生产环境不需要 Node 运行时。

## 卡片字段映射（只使用白名单）

| 显示项 | 来源字段 | 规则 |
| --- | --- | --- |
| 任务 ID | `task_id` | 作为文本渲染，HTML escaping |
| 状态 | `status` | 未知枚举显示"未知" |
| 终态 / 必需交付 | `terminal` / `required_deliveries_complete` | 布尔值直译，不合并成"成功" |
| 失败/未知/待回执 | 三个计数 | 分列显示；`uncertain` 标注"需对账" |
| 更新时间 | `updated_at` | 显示为观测时间 |
| 进度百分比 | 无字段 | **不显示、不估算** |

`external_url`、`account_id`、`external_key`、错误全文、原始 `deliveries` 一律不进入 UI。

## 交互规则

1. 刷新必须显式点击；每次刷新一次 `get_task`，不自动轮询，不并发轰炸。
2. 工具返回错误时显示安全错误码和"稍后重试"，不显示原始 upstream body。
3. 所有字符串用 `textContent` 或等价 escaping 写入 DOM，禁止 `innerHTML` 拼接工具数据。
4. 键盘可达、窄屏单列；不内嵌第三方 iframe。
5. 无 UI 的 Host 直接读 `content` / `structuredContent`，语义与本卡一致。

## 历史规划（工具已接通；UI 未注册）

COMMON.md 批准的六工具合同包含 `list_tasks`、`get_delivery_receipts`、`get_media_info`、
`get_task_overview`，未来可据此实现任务列表视图与同一任务卡的回执/媒体区。
历史 001 HEAD `7c1197b3` 的 `tools/list` 实际只返回两个工具，上述四个在历史 HEAD 中未实现，现已通过本地真实集成测试，
本轮不绘制列表/回执交互、不放可点击假按钮、不编造分页/进度/回执数据。
`ext-apps` 许可为 NOASSERTION，逐文件核对前不引入为依赖。

## 未决事项（交主控）

- 是否等 COMMON.md 六工具在新 SDK 的 `tools/list` 实际出现后再实现列表/回执 UI。
- `@modelcontextprotocol/ext-apps` 许可由 NOASSERTION 状态需按锁定 tag 逐文件核对后才可作为依赖。
- 真实 Host 的 UI 支持矩阵尚未实测；不能宣称 ChatGPT / Codex / Claude Code 均可渲染。


Current runtime: 42 read-only tools including get_delivery_receipts. UI resources and Host rendering remain unregistered and unverified.
