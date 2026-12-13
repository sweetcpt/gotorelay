# 复用证据（2026-11-24 调查观测，采用前需重新核对）

评级：A=直接依赖候选（仍须版本/许可门禁）　B=适配部分实现　C=仅参考设计　D=不采用。
本任务**没有复制任何 GPL 源码**，也没有安装、运行或连接任何外部项目。

## 1. tonhowtf/omniget — C，仅设计参考

- URL：`https://github.com/tonhowtf/omniget`，tag `v1.0.1`，默认分支 commit `251da14ee54f23f8f99baba3f57f02055d150e12`（2026-11-20T21:13:14Z）。
- 许可证：GPL-3.0。义务：若复制或派生需遵守 GPL-3.0；本任务只研究设计与职责分层，**不复制、不链接、不打包**。
- 指定文件与观察：
  - `src-tauri/omniget-cli/src/bin/omniget-mcp.rs`：`main` 对 endpoint 做 loopback/scheme/path/凭据校验；`run` 有界读行、批处理上限、协议版本协商、禁 redirect、禁 proxy；`read_response` 限制响应大小；`Failure::OutcomeUnknown` 表达"结果未知不要重复变更"；`local_reply`/`offline_single` 在应用不可用时给出安全错误和只读健康回答；`annotate_health` 只增补安全元数据。
  - `scripts/mcp/README.md`（blob `e425613a7e081d59dff070dab30154088dd3ff2d`）：job ownership/scope、幂等键、`OUTCOME_UNKNOWN`、输出校验（ffprobe 层级、不静默转码）、脱敏日志、远程 gateway 为实验性且默认关闭、本地网络 grant 为精确 IP/端口。
  - `claude-plugin/omniget/README.md`（blob `025be25ad4428a5dcb8ec0b28de8a9d99417915d`）：`fetch`/`transcribe`/`connect`/`global-downloader` 等按用户意图组织的 Skill，命令与自动触发并行，键通过终端输入不进对话。
- 我方对应：
  - `skills/gotorelay-*/SKILL.md` 采用"按用户目标组织、触发/不触发、调用顺序、异常规则、输出标准"的结构思想。
  - `workflows/*.md`、`workflows/contracts.json` 采用"未知结果不当成功、不盲目重发、只输出安全摘要"的表述纪律。
  - `COMPATIBILITY.md` 记录"远程 gateway 实验性、能力不可跨 Host 承诺"的谨慎边界。
- 仅参考原因：GPL-3.0 与桌面 Rust 架构、设备权限模型不适用于 GotoRelay 的 Go/HTTP 控制面；其下载执行链路绝不能引入。

## 2. agentskills/agentskills — A（开发期规范与校验参考）

- URL：`https://github.com/agentskills/agentskills`，commit `83021e2be457a9b6679148719c1f6074f0ad975e`（2026-11-04T19:47:24Z）。
- 文件：`skills-ref/src/skills_ref/validator.py`，blob `22cf6f8ae5f905d780cb097c0938711cc37016a9`；函数 `validate`、`validate_metadata`（name/description 校验）。仓库无已发布 Release。
- 许可证：Apache-2.0。义务：保留版权/许可声明；本任务未复制其代码，未安装该包。
- 官方规范 `https://agentskills.io/specification`（2026-11-24 核对）：`name` 1–64 小写字母/数字/连字符且等于目录名；`description` 1–1024 非空；可选 `license`/`compatibility`/`metadata`/`allowed-tools`（实验）；`SKILL.md` 建议 <500 行，细节放 `references/`。
- 我方对应：四个 `skills/*/SKILL.md` 的 frontmatter 与 `references/`；`tests/validate_plugin.py` 用标准库做等价离线结构校验。
- 采用原因：这是 Skill 目录与元数据的事实规范；**未**把 `allowed-tools` 当授权，也未以 `validate` 通过宣称 Host 已加载成功。

## 3. modelcontextprotocol/ext-apps — A（可选 UI，本轮仅设计）

- URL：`https://github.com/modelcontextprotocol/ext-apps`，tag `v2.1.0`，commit `ea3e9d0e624a20bc1c51310292f09d9b8ed17161`（2026-11-10T19:42:59Z）。
- 许可证：GitHub SPDX 为 NOASSERTION，**不能直接当作已授权依赖**；采用前须按锁定 tag 逐文件核对许可。
- 文件：`examples/basic-server-react/server.ts`，blob `38b4bbfb07e30b19e0a9932758788a446e40a687` — `createServer`、`registerAppTool`、`registerAppResource`、`RESOURCE_MIME_TYPE`、`_meta.ui.resourceUri`。
- 文件：`examples/basic-server-react/src/mcp-app.tsx`，blob `2b5fbef9a153aedfb14fb01b4976ab0c09fd4ebc` — `useApp`、`app.ontoolresult`、`app.ontoolinput`、`app.ontoolcancelled`、`app.onteardown`、`app.callServerTool`、有界 `AbortSignal.timeout`。
- 我方对应：`ui/DESIGN.md` 与 `ui/task-card.example.html`；只记录 API 形状，未复制其源码，未加入包依赖。
- 仅参考原因：许可未明；本轮不需要完整 UI；用官方 SDK 而非自写 iframe JSON-RPC 的原则已采纳。

## 4. OpenAI 官方文档 — 规范性依据（非代码依赖）

- Plugin 架构与打包：`https://developers.openai.com/plugins/concepts/plugins`、`/plugins/build/plugins`（2026-11-24 核对）。根 `plugin.json` + `$schema=https://agent-plugins.org/schemas/1.0.0/plugin.schema.json`；`skills/` 固定发现；`mcp.json` 须声明 transport `type`；OpenAI 专属内容在 `extensions.com.openai`；`.codex-plugin/plugin.json` 仅为兼容回退且与根扩展**不合并**；不再使用旧 `ai-plugin.json`。
- Skill 依赖：`https://developers.openai.com/plugins/build/skills`（2026-11-24 核对）。`agents/openai.yaml` 的 `dependencies.tools` 示例字段：`type`、`value`、`description`、`transport`、`url`；依赖不等于工作流说明。
- UI：`https://developers.openai.com/plugins/build/chatgpt-ui`（2026-11-24 核对）。`_meta.ui.resourceUri` 为标准字段（旧别名 `openai/outputTemplate`）；资源 MIME `text/html;profile=mcp-app`；`_meta.ui.csp` 含 `connectDomains`/`resourceDomains`/`frameDomains`。
- 我方对应：`plugin.json`、`mcp.json`、四个 `agents/openai.yaml`、`ui/DESIGN.md`、`COMPATIBILITY.md`。
- 未填：真实 `url`、`transport`、`.app.json` 映射、OAuth 配置——本轮无 endpoint，禁止假地址。

## 5. 其他候选 — C/D，未采用

| 项目 | 观测 | 决策 |
| --- | --- | --- |
| `openai/openai-apps-sdk-examples` | MIT，仅元数据，2026-04-15 push | C：不依赖旧 Apps SDK 示例；新设计优先 MCP Apps |
| `openai/openai-developers-for-cursor` | Apache-2.0，仅元数据 | C：跨客户端打包思想参考，未复制 |
| `anthropics/skills`、`github/awesome-copilot`、`vercel-labs/agent-skills` | 仅元数据，逐目录许可未核 | C/D：不作依赖、不复制文件 |

## 6. 项目内部证据（真实源码，非调查推测）

- `apps/gotobot/internal/server/api/server.go:675-678`：`handleHealth` 只返回 `{"ok":true}` → 支撑"探活不等于整机健康"。
- `apps/gotobot/internal/server/api/tasks_v1.go:305-358`：`handleV1Task` 对单段 ID 做校验，仅 `GET` 返回详情，`/cancel`、`/retry` 需 POST → 支撑 `get_task` 输入约束与"无列表端点"。
- `apps/gotobot/internal/server/api/tasks_v1.go:79-104`：`taskResponse` DTO → 支撑 `get_task` 白名单与黑名单划分。
- `AGENTS.md`：回执门禁、`uncertain` 对账、owner 真实状态、Cookie/凭据不得外泄 → 支撑四个 Skill 的异常与安全规则。

所有引用均为 2026-11-24 观测；合并前由主控按锁定 tag/commit 复核许可与兼容性。

## 7. 第二批官方 validator 与真实 stdio 证据（2026-11-24）

### 官方 schema（真正标准校验，非自制等价检查）

- 来源：`https://agent-plugins.org/schemas/1.0.0/plugin.schema.json`，SHA-256 `0a4aad95ce337878ad38802ebf0daa3fde76abe3f65400c86bcbb1ec0b3ab883`。
- 来源：`https://agent-plugins.org/schemas/1.0.0/mcp.schema.json`，SHA-256 `6539175bfcdf43085855183e86da40ea94b166547a72b47ae9a0a390516d3acb`。
- 下载方式：Python `urllib.request.urlopen` 到系统 TEMP `mcp005-schemas/`，脚本内计算 SHA-256（下载与校验命令记录在 HANDOFF.md）。
- 校验器：`jsonschema` 4.26.0 的 `Draft202012Validator`（隔离 venv，系统 TEMP `mcp005-venv`）。
- 我方脚本：`tests/validate_official.py`（调用标准库外的 jsonschema，明确标注需要外部依赖）。
- 结果：`plugin.json` 0 error、`mcp.json` 0 error。

### 官方 Agent Skills validator

- 包：`skills-ref 0.1.1`（PyPI，Apache-2.0 项目 agentskills/agentskills 的参考实现），CLI `agentskills validate`。
- API：`skills_ref.validate(skill_dir) -> list[str]`；CLI 退出码 0=valid。
- 我方用途：只校验 `skills/` 下两个可发现 Skill；`drafts/skills/` 草案不作为可安装技能提交给 validator。

### OpenAI `agents/openai.yaml` 字段核对（https://developers.openai.com/plugins/build/skills）

- 页面仅给出示例字段 `type` / `value` / `description` / `transport` / `url`，没有说明 `value` 是 server identity 还是 tool name，也没有为该文件公布正式 JSON Schema。
- 结论：`value` 语义无法确认；本包 `dependencies: []`，不猜 server identity、不填假 transport/url。不得把此处理解为"已验证的声明"。

### 官方 skill 发现路径（https://developers.openai.com/plugins/build/plugins）

- 原文："Portable packages discover skills from the root `skills/` directory, so the manifest doesn't need a `skills` field."
- 因此把 pending 草案放到 `drafts/skills/` 不属于自动发现路径；`metadata.status` 自定义标记不保证阻止加载，不能依赖它做门禁。

### MCP-001 真实二进制 stdio 证据

- 二进制：在 MCP-001 只读 worktree（HEAD `7c1197b3`，构建前后 `git status` 干净）用 `go build -mod=readonly -o $TEMP/gotorelay-mcp-005.exe ./cmd/gotorelay-mcp` 构建，Go 1.26.4 / `GOTOOLCHAIN=local`。
- 协议交互：`tests/stdio_contract_probe.py` 起 loopback 合成 HTTP fixture，环境变量注入 `GOTORELAY_API_ORIGIN` / `GOTORELAY_API_TOKEN=synthetic-token`，对真实二进制发 `initialize` / `notifications/initialized` / `tools/list` / `tools/call`。
- 观测：请求 `2026-07-28`，实际协商 `2025-11-25`；`tools/list` 仅两工具且均有 input/output schema 与只读注解；成功/错误结构化形状如 `workflows/contracts.json:observed_real_stdio`。fixture 中 `LEAK`/`SECRET` 未进入 structuredContent；404→`NOT_FOUND`；`../etc/passwd`→`INVALID_ARGUMENT`；未知工具 `http_request` 被 JSON-RPC 层拒绝。
- 边界：这是本地 mock 协议验证，不是 ChatGPT/Codex/Claude Code Host 安装；六工具（`GET /api/mcp/v1/*`）未在 001 HEAD 实现，不标可用。
