<div align="center">

# GotoRelay

**自托管媒体采集、直播录制与可核验的跨平台分发系统。**

将内容监控、直播录制、媒体处理、任务调度和多目标投递整合为一套可靠的工作流，并保留完整状态与投递证据。

[English](README.md) · [文档](docs/configuration.md) · [架构](docs/architecture.md) · [部署](docs/deployment.md) · [问题反馈](https://github.com/sweetcpt/gotorelay/issues) · [安全政策](SECURITY.md)

[![CI](https://img.shields.io/github/actions/workflow/status/sweetcpt/gotorelay/ci.yml?branch=master&label=CI)](https://github.com/sweetcpt/gotorelay/actions/workflows/ci.yml)
[![Security checks](https://img.shields.io/github/actions/workflow/status/sweetcpt/gotorelay/security.yml?branch=master&label=Security)](https://github.com/sweetcpt/gotorelay/actions/workflows/security.yml)
![Go](https://img.shields.io/badge/Go-1.26.12-00ADD8?logo=go&logoColor=white)
![SQLite](https://img.shields.io/badge/Storage-SQLite-003B57?logo=sqlite&logoColor=white)
[![License: GPL-3.0](https://img.shields.io/badge/License-GPL--3.0-blue.svg)](LICENSE)
[![GitHub stars](https://img.shields.io/github/stars/sweetcpt/gotorelay?style=social)](https://github.com/sweetcpt/gotorelay/stargazers)

</div>

GotoRelay 是一套基于 Go 的自托管媒体自动化系统，将来源监控、直播录制、媒体处理、任务调度和多目标分发整合在一起，并提供持久化状态与可核验的投递结果。

## 主要功能

- **原生内容采集**：监控 X、Instagram、TikTok、YouTube、ME LINK 和 JOY LINK 账号。
- **直播录制**：检测并录制 SHOWROOM、TikTok LIVE，可选使用 Streamlink 工作流。
- **持久化任务运行时**：使用 SQLite 保存任务账本、队列状态、采集归档和回放缓存。
- **逐目标投递回执**：独立跟踪每个投递目标的结果，不把多目标任务简单合并为一个成功或失败状态。
- **先对账，再重试**：远端结果不确定时保留证据，不盲目重新发送，避免重复发布。
- **受控媒体清理**：删除托管文件前检查投递回执、文件所有权、指纹和保留策略。
- **运维控制**：通过 WebUI 和 HTTP API 管理来源、路由、账号、优先级和任务状态。
- **Agent 集成**：可选向本地 AI 客户端提供 MCP 工具，默认只读。

## 支持的集成

| 用途 | 平台与组件 |
| --- | --- |
| 内容采集 | X · Instagram · TikTok · YouTube |
| LINK 来源 | ME LINK · JOY LINK |
| 直播监控与录制 | SHOWROOM · TikTok LIVE · Streamlink（可选） |
| 媒体分发与存储 | Telegram · Bilibili · AcFun · OpenList |
| 可选群组投递 | 将缓存的 ME LINK / JOY LINK 内容投递到绑定的 QQ 群（QQ LINK） |

只有启用的工作流需要对应外部工具：`yt-dlp`、`gallery-dl`、FFmpeg、FFprobe 和 Streamlink。

## 工作流程

<div align="center">

**发现内容** → **采集 / 录制** → **持久化** → **调度** → **投递** → **核验与对账**

<sub>来源身份与投递状态相互独立；每个目标都会单独跟踪。</sub>

</div>

组件边界、运行时所有权、SQLite 设计和恢复机制见[架构文档](docs/architecture.md)。

## 快速开始

**环境要求：** Go 1.26.12 或更新版本。Python 3.11 用于可选辅助工具和部分扩展测试；WebUI 浏览器检查需要 Node.js。

以下示例适用于 Linux、macOS 和 WSL，请在仓库根目录执行。

```sh
git clone https://github.com/sweetcpt/gotorelay.git
cd gotorelay

CONFIG_DIR="${XDG_CONFIG_HOME:-$HOME/.config}/gotorelay"
mkdir -p "$CONFIG_DIR"
cp configs/examples/go.yaml "$CONFIG_DIR/config.yaml"
```

编辑私有配置，根据要启用的集成填写凭据、来源定义和投递目标。示例文件只是配置模板，不能直接用于启动。请将凭据和运行时数据保存在仓库之外。

仅在启用的工作流需要时安装 `yt-dlp`、`gallery-dl`、FFmpeg、FFprobe 或 Streamlink。然后启动 GotoBot：

```sh
go -C apps/gotobot run -mod=readonly ./cmd/gotobot -config "${XDG_CONFIG_HOME:-$HOME/.config}/gotorelay/config.yaml"
```

Producer API 和运维 WebUI 默认只监听本机回环地址。既有实例在修改路径或升级前，应先阅读[数据目录规范](docs/data-directory.md)、[数据迁移与恢复](docs/data-migration.md)和[部署指南](docs/deployment.md)。

## 运维与 Agent 接入

| 接口 | 默认地址 | 用途 |
| --- | --- | --- |
| Producer HTTP API | `127.0.0.1:8765` | 接收已配置生产者提交的任务 |
| 运维 WebUI | `127.0.0.1:8766` | 管理来源、路由、账号、任务和投递状态 |
| MCP API | `127.0.0.1:8767` | 可选的本地 Agent 接口，默认关闭 |

独立适配器位于 [`apps/mcp/`](apps/mcp/)，默认提供 **42 个带类型定义的只读工具**。额外的操作模式必须显式启用，使用独立鉴权，并受到服务端 scope、grant 和 Owner 审批约束。MCP 服务端只允许监听 loopback。

本地适配器配置、工具契约和验收测试见 [ChatGPT 集成指南](integrations/chatgpt/README.md)。

## 文档

| 文档 | 内容 |
| --- | --- |
| [架构](docs/architecture.md) | 组件、运行时边界、存储与恢复机制 |
| [配置](docs/configuration.md) | 来源、凭据、投递目标和运行时选项 |
| [部署](docs/deployment.md) | 发布暂存、安装、升级和回滚 |
| [数据目录](docs/data-directory.md) | 运行时数据布局与路径解析 |
| [数据迁移与恢复](docs/data-migration.md) | 旧数据迁移、校验和恢复 |
| [Instagram 安全采集](docs/instagram-safe-collection.md) | 会话所有权与安全采集工作流 |
| [传输优先级](docs/transfer-priority.md) | 下载与上传调度优先级 |
| [故障排查](docs/troubleshooting.md) | 常见运维检查 |
| [开发](docs/development.md) | 测试、验收检查和本地构建 |
| [发布安全](docs/release-security.md) | 发布来源证明与校验 |

## 开发

在仓库根目录运行核心 Go 检查：

```sh
go -C apps/gotobot test -mod=readonly ./...
go -C apps/gotobot vet -mod=readonly ./...
go -C apps/mcp test -mod=readonly ./...
```

完整验收还包括 Python 组件测试、SQLite 集成测试和浏览器检查。依赖及具体命令见[开发文档](docs/development.md)。测试使用 fixture 和临时状态，不会向真实账号发布内容。

## 贡献与许可

欢迎提交 Issue 和 Pull Request。提交变更前请阅读[贡献指南](CONTRIBUTING.md)；漏洞报告请使用[安全政策](SECURITY.md)。

GotoRelay 使用 [GNU GPL v3.0](LICENSE) 许可证。第三方组件保留各自适用的授权声明；可选投稿凭据工具的来源说明见[归属声明](apps/gotobot/tools/publisher_auth/NOTICE.md)。
