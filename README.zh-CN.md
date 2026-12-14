<div align="center">
  <h1>GotoRelay</h1>
  <p><strong>从内容发现、直播录制，到可核验的跨平台分发。</strong></p>
  <p>一套自托管媒体自动化系统，把采集、下载、录制、任务调度和多目标投递组织成可追踪、可恢复的工作流。</p>
  <p>
    <a href="README.md">English</a> ·
    <a href="docs/architecture.md">架构</a> ·
    <a href="docs/configuration.md">配置</a> ·
    <a href="docs/deployment.md">部署</a> ·
    <a href="CHANGELOG.md">更新记录</a>
  </p>
  <p>
    <img alt="Go 1.26.12" src="https://img.shields.io/badge/Go-1.26.12-00ADD8?logo=go&logoColor=white">
    <img alt="SQLite" src="https://img.shields.io/badge/Storage-SQLite-003B57?logo=sqlite&logoColor=white">
    <img alt="GPL 3.0" src="https://img.shields.io/badge/License-GPL--3.0-blue.svg">
  </p>
</div>

## 它能做什么

GotoRelay 将分散的采集器、下载器、录制器和上传器整合为一条自托管媒体处理流水线：

1. **发现内容**：监控配置好的账号、帖子和直播间。
2. **采集与录制**：获取媒体，并保留稳定的来源身份和历史记录。
3. **调度任务**：通过持久化 SQLite 任务账本安排下载与投递。
4. **分发与核验**：独立跟踪每个目标的结果，对未确认的结果进行对账。

| 环节 | 可配置的平台与组件 |
| --- | --- |
| 内容采集 | X、Instagram、TikTok、YouTube、ME LINK、JOY LINK |
| 直播监控与录制 | SHOWROOM、TikTok LIVE、可选 Streamlink |
| 分发与存储 | Telegram、Bilibili、AcFun、OpenList、可选 QQ LINK |

根据启用的来源和录制方式，可能需要安装 `gallery-dl`、`yt-dlp`、FFmpeg、FFprobe 或 Streamlink。只需安装实际使用的组件。

## 工作流程

```mermaid
flowchart LR
  subgraph Sources["内容来源"]
    SOCIAL["X · Instagram · TikTok · YouTube"]
    LINK["ME LINK · JOY LINK"]
    LIVE["SHOWROOM · TikTok LIVE · Streamlink"]
  end

  SOCIAL --> COLLECT["Go 管理的采集器与录制器"]
  LINK --> COLLECT
  LIVE --> COLLECT

  COLLECT --> ARCHIVE[("SQLite 归档与回放缓存")]
  COLLECT --> PLAN["任务规划"]
  PLAN --> LEDGER[("SQLite 任务账本")]
  LEDGER --> DISPATCH["有界调度器"]
  DISPATCH --> WORKER["下载 · 校验 · 处理"]
  WORKER --> TARGETS["Telegram · Bilibili · AcFun · OpenList · QQ LINK"]
  TARGETS --> RECEIPTS["逐目标投递回执"]
  RECEIPTS --> RECON["结果对账"]
  RECEIPTS --> JANITOR["保留策略与安全清理"]

  OPS["共享运维与来源控制"] --> COLLECT
  OPS --> LEDGER
  CONTROL["HTTP API 与 WebUI"] -.-> OPS
  MCP["可选 MCP Adapter"] --> MCPAPI["仅本机 MCP API"]
  MCPAPI -.-> OPS
```

## 为长期运行设计的可靠性机制

- **稳定去重**：使用 `platform / account / content_id` 标识来源内容，不依赖临时下载 URL。
- **持久化状态**：SQLite 保存任务、队列、归档和回放状态，进程重启后可以恢复。
- **逐目标跟踪**：每个投递目标都有独立状态和回执，一个目标成功不会掩盖另一个目标失败。
- **不盲目重试**：远端结果不确定时保留证据并进入对账流程，不自动重复发送。
- **安全清理**：只有满足必要回执、文件所有权、指纹和保留期限检查后，才允许回收托管媒体。
- **资源控制**：有界调度、传输优先级、上传限制和磁盘检查，让长期运行更可控。

## 管理界面与 Agent 集成

| 接口 | 默认地址 | 用途 |
| --- | --- | --- |
| Producer HTTP API | `127.0.0.1:8765` | 接收已配置生产者提交的任务 |
| 运维 WebUI | `127.0.0.1:8766` | 管理来源绑定、路由、账号、任务和投递状态 |
| MCP API | `127.0.0.1:8767` | 可选的本机 Agent 接口，默认关闭 |

独立适配器位于 [`apps/mcp/`](apps/mcp/)，默认提供 **42 个带类型定义的只读工具**。另外六个操作工具必须显式启用，并受到服务端 scope、grant 和独立 Owner 审批约束。MCP 服务端只允许监听 loopback。

ChatGPT 本地适配器和工作流契约见 [ChatGPT 集成说明](integrations/chatgpt/README.md)。

## 快速开始

**环境要求：** Go 1.26.12 或更新版本。部分扩展测试和 WebUI 检查需要 Python 3.11、Node.js。只有启用对应来源或录制功能时，才需要安装 `gallery-dl`、`yt-dlp`、FFmpeg、FFprobe 或 Streamlink。

1. 克隆仓库：

```sh
git clone https://github.com/sweetcpt/gotorelay.git
cd gotorelay
```

2. 在仓库之外创建私有配置目录：

```sh
mkdir -p /path/to/private
cp configs/examples/go.yaml /path/to/private/config.yaml
```

3. 根据启用的集成填写所需凭据、来源定义和投递规则。不要把 Token、Cookie 或运行时数据提交到 Git。
4. 在仓库根目录启动 GotoBot：

```sh
go -C apps/gotobot run -mod=readonly ./cmd/gotobot -config /path/to/private/config.yaml
```

启动后，程序会激活配置中启用的集成。API 和 WebUI 默认只监听本机回环地址。设置 `GOTORELAY_DATA_DIR` 可以将配置、状态、缓存、媒体和备份统一放在一个数据根目录；既有部署在显式迁移前仍保留原路径。

部署现有实例前，请先阅读[配置说明](docs/configuration.md)、[数据目录规范](docs/data-directory.md)、[数据迁移与恢复](docs/data-migration.md)和[部署指南](docs/deployment.md)。

## 构建与测试

在仓库根目录执行核心 Go 检查：

```sh
go -C apps/gotobot test -mod=readonly ./...
go -C apps/gotobot vet -mod=readonly ./...

out="$(mktemp -d)"
go -C apps/gotobot build -mod=readonly -trimpath -o "$out/gotobot" ./cmd/gotobot
go -C apps/gotobot build -mod=readonly -trimpath -o "$out/gotorelay-data" ./cmd/gotorelay-data
go -C apps/mcp test -mod=readonly ./...
go -C apps/mcp build -mod=readonly -trimpath -o "$out/gotorelay-mcp" ./cmd/gotorelay-mcp
```

[开发文档](docs/development.md)包含 Python 测试依赖、SQLite 集成验收、浏览器检查和跨平台构建说明。测试使用 fixture 与临时状态，不需要向真实账号发布内容。

## 仓库结构

| 路径 | 职责 |
| --- | --- |
| [`apps/gotobot/`](apps/gotobot/) | Go 运行时、采集器、调度器、SQLite 存储、投递 Worker、HTTP API 和内嵌 WebUI |
| [`apps/mcp/`](apps/mcp/) | 独立 MCP Adapter |
| [`services/monitor/`](services/monitor/) | 可选 Python 辅助工具：凭据、受限媒体处理和共享会话工作流 |
| [`services/showroom/`](services/showroom/) · [`services/streamlink/`](services/streamlink/) | 旧集成与兼容性测试夹具 |
| [`configs/examples/`](configs/examples/) | 不含凭据的配置模板 |
| [`deploy/`](deploy/) | 发布包暂存、校验和部署工具 |
| [`integrations/chatgpt/`](integrations/chatgpt/) | ChatGPT 本地适配器配置、Skills 和验收测试 |
| [`docs/`](docs/) | 架构、配置、开发、部署和运维文档 |

## 贡献与许可

- [贡献指南](CONTRIBUTING.md)
- [安全政策](SECURITY.md)
- [更新记录](CHANGELOG.md)

GotoRelay 使用 [GNU GPL v3.0](LICENSE) 许可证。第三方组件保留各自适用的授权声明；可选投稿凭据工具的来源说明见[归属声明](apps/gotobot/tools/publisher_auth/NOTICE.md)。
