# GotoRelay

**自托管媒体采集、录制与跨平台分发系统。**

[English](README.md) · [架构](docs/architecture.md) · [配置](docs/configuration.md) · [部署](docs/deployment.md) · [数据目录](docs/data-directory.md) · [数据迁移](docs/data-migration.md)

Go 核心 GotoBot 管理内容来源、下载队列、逐目标回执与 WebUI。Go 原生采集 X、Instagram 和 YouTube，托管 Showroom 直播录制及交付协调。可选组件包括 Streamlink、LINK 来源和 QQ LINK 交付。

| 功能 | 说明 |
| --- | --- |
| 下载与投递 | 按来源设置下载优先级，按目标独立设置上传优先级 |
| 多平台 | Telegram、B 站、AcFun，以及按工作流配置的 OpenList 或 WebDAV；Telegram 手动重发已完成链接会重新下载最新源 |
| Instagram | 发现与下载共用会话状态，支持多个授权账号及暂停恢复 |
| 管理面板 | 查看任务、编辑来源绑定及交付规则，按目标核对回执 |

## 本地开发

在仓库根目录运行以下检查。使用 Go 1.26.11 或更新版本、Python 3.11，WebUI 检查需要 Node.js。

```sh
go -C apps/gotobot test -mod=readonly ./...
go -C apps/gotobot vet -mod=readonly ./...
out="$(mktemp -d)"
go -C apps/gotobot build -mod=readonly -trimpath -o "$out/gotobot" ./cmd/gotobot
go -C apps/gotobot build -mod=readonly -trimpath -o "$out/gotorelay-data" ./cmd/gotorelay-data
```

按[开发文档](docs/development.md)安装 Python 测试依赖、运行 SQLite 集成测试并构建。组件边界见[架构图](README.md#architecture)和[目录说明](README.md#repository-layout)。

Go 核心位于 [`apps/gotobot`](apps/gotobot/)，其中包含嵌入式 WebUI。凭据管理工具及旧协议测试夹具分别位于 [`services/monitor`](services/monitor/)、[`services/showroom`](services/showroom/) 和 [`services/streamlink`](services/streamlink/)。[`deploy`](deploy/) 提供本地发布包生成工具。

## 安装与运行

从[配置样例](configs/examples/)准备私有配置，按需安装 gallery-dl、yt-dlp、FFmpeg、FFprobe 和 Streamlink。Go API、WebUI 默认监听 `127.0.0.1:8765` 和 `127.0.0.1:8766`。新部署先阅读[配置说明](docs/configuration.md)，再根据[部署指南](docs/deployment.md)启动对应服务。启用采集和交付后，服务会访问配置的平台。需要程序与数据彻底分离时设置 `GOTORELAY_DATA_DIR`，参见[统一数据目录规范](docs/data-directory.md)与[迁移操作](docs/data-migration.md)。

[贡献指南](CONTRIBUTING.md) · [安全报告](SECURITY.md) · [变更记录](CHANGELOG.md)。GotoRelay 采用 [GNU GPL v3 许可证](LICENSE)。第三方代码保留其适用的授权声明，可选投稿凭据工具见[来源说明](apps/gotobot/tools/publisher_auth/NOTICE.md)。
