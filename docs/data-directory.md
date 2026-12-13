# 统一数据目录规范

GotoRelay 将程序与运行数据彻底分离。程序目录只存放不可变二进制、Python 代码与发布校验文件；`GOTORELAY_DATA_DIR`（或配置中的 `data_dir`）是唯一运行数据根。

## 1. 目录契约

```text
$GOTORELAY_DATA_DIR/
  config/                 # 私有配置（config.yaml, showroom/config.json, ...）
  credentials/            # Cookie、ops 凭据、streamlink profiles、Instagram 会话
  state/                  # task-ledger.json、ops/collector/qq-link 状态、session
  media/
    downloads/            # 常规下载工作目录
    collector/            # Go 采集媒体归档
  logs/                   # 可轮转/过期的日志文件
  cache/                  # 可重建缓存
  tmp/                    # 下载与处理的临时媒体（账本引用中的未完成投递媒体受保护）
  backups/                # 精简/完整备份与迁移清单
  monitor/config.yaml     # Monitor 私有配置
  showroom/               # Showroom config.json、videos/、state/、回执 JSONL
  streamlink/             # Streamlink config.json、state.json、recordings/、profiles/
```

| 目录 | 权限 | 生命周期 |
| --- | --- | --- |
| `config/`、`credentials/`、`state/`、`backups/`、各服务私有目录 | `0700` / 文件 `0600` | 保留；由备份与迁移管理 |
| `media/` | `0755` | 仅由交付回执与清理门禁删除 |
| `logs/` | `0755` | 默认保留 14 天，可由 `gotorelay-data lifecycle` 清理 |
| `cache/` | `0755` | 默认保留 7 天 |
| `tmp/` | `0700` | 现有 janitor 管理；被账本引用的未完成投递媒体不会被备份/清理误删 |

**保护规则**：`state/`、`credentials/` 与 `media/` 永不参与生命周期清理；完整备份只包含 `tmp/` 中被任务账本引用的文件，未引用临时文件始终排除。

## 2. 解析优先级

1. 命令行 `-data-dir`（Go 主程序与 `gotorelay-data` 支持）。
2. 环境变量 `GOTORELAY_DATA_DIR`。
3. GotoBot YAML 中的 `data_dir`。
4. 自动识别的旧布局根（见第 4 节）。
5. 平台默认值：
   - Windows：`%LOCALAPPDATA%\GotoRelay`
   - Linux：`$XDG_DATA_HOME/gotorelay`，root 用户为 `/var/lib/gotorelay`
   - macOS：`~/Library/Application Support/GotoRelay`

配置文件解析：

- 显式 `-config` 最高优先；
- 否则 `<data>/config/config.yaml`，兼容 `<data>/config.yaml`；
- 旧部署仍使用程序目录旁的 `config.yaml`。

YAML 中显式设置的非空路径始终保留，不会被统一目录覆盖；空路径才按数据根派生。

## 3. 跨组件环境变量

| 组件 | 变量 | 作用 |
| --- | --- | --- |
| Go / 数据工具 | `GOTORELAY_DATA_DIR` | 统一数据根 |
| Go / Python 交付 | `GOTORELAY_GOTOBOT_CONFIG` | 显式 GotoBot 配置路径；未设置时按数据根推导 |
| Monitor | `GOTORELAY_DATA_DIR` | 读取 `<data>/monitor/config.yaml`，相对路径按该目录解析 |
| Monitor | `GOTORELAY_TMP_DIR` | X/gallery-dl 临时目录覆盖 |
| Showroom | `GOTORELAY_DATA_DIR` 或 `GOTORELAY_SHOWROOM_DIR` | Showroom 工作目录（默认 `<data>/showroom`） |
| Streamlink | `GOTORELAY_DATA_DIR` 或 `GOTORELAY_STREAMLINK_CONFIG` | 录制器配置（默认 `<data>/streamlink/config.json`） |

未设置 `GOTORELAY_DATA_DIR` 时，所有组件保持原有生产路径（`/opt/tg-bot-go`、`/opt/showroom-recorder/config`、`/opt/streamlink-recorder/config.json`、Monitor 脚本目录），因此可无损升级旧部署。

## 4. 旧布局自动识别

`gotorelay-data detect` 与 GotoBot 启动时会检查程序目录/工作目录中的标志：

- `state/task-ledger.json`、`state/`、`temp/`、`downloads/`、`collector-media/`
- `config.yaml`、`logs/`、`recordings/`
- `monitor/config.yaml`、`showroom/config.json`、`streamlink/config.json`

识别为旧布局时，Go 进程直接使用原根和原有路径，不会创建新目录、移动数据或改变账本位置。迁移到统一布局必须显式执行第 5 节的迁移工具。

## 5. 新装、systemd、Docker

- 新装脚本 [`deploy/install.sh`](../deploy/install.sh)：程序 `/opt/gotorelay`，数据 `/var/lib/gotorelay`，两个 systemd 单元均设置 `GOTORELAY_DATA_DIR`。
- 旧升级单元模板 [`deploy/systemd/gotobot.service`](../deploy/systemd/gotobot.service) 默认保持 `/opt/tg-bot-go`；可通过 `/etc/default/gotorelay` 设置 `GOTORELAY_DATA_DIR=/var/lib/gotorelay` 切换到统一卷。
- Docker：使用 [`deploy/docker/docker-compose.yml`](../deploy/docker/docker-compose.yml)，命名卷 `gotorelay-data` 挂载到 `/data`。容器与镜像可随时替换，数据卷不随容器删除。
- 使用 Compose 的端口映射时，在容器配置中设 `api_listen: 0.0.0.0:8765` 和 `ops_ui_listen: 0.0.0.0:8766`。Compose 默认仅在宿主机回环地址发布这两个端口。
- 数据目录应位于独立卷或独立挂载点；不要把 `/data` 放进程序镜像/发布包。

## 6. 生命周期与备份

```sh
# 只清理过期 cache/log（默认 dry-run）
gotorelay-data lifecycle --data-dir /var/lib/gotorelay
gotorelay-data lifecycle --data-dir /var/lib/gotorelay --apply

# 精简备份（config/credentials/state/服务配置与回执）
gotorelay-data backup --data-dir /var/lib/gotorelay --mode slim --out /var/backups/gotorelay-slim

# 完整备份（另含 media/logs/cache 与账本引用的 tmp 媒体）
gotorelay-data backup --data-dir /var/lib/gotorelay --mode full --out /var/backups/gotorelay-full --require-quiescent

gotorelay-data verify --backup /var/backups/gotorelay-full

# 恢复默认只生成计划；实际写入必须显式 --apply
gotorelay-data restore --backup /var/backups/gotorelay-full --data-dir /var/lib/gotorelay --dry-run
gotorelay-data restore --backup /var/backups/gotorelay-full --data-dir /var/lib/gotorelay --replace --apply
```

启用 `--include-tmp` 前，确认 Go 实际使用的数据账本位于该数据根的 `state/task-ledger.json`。账本缺失或不可读取时，工具拒绝清理临时文件。

备份默认做跨文件稳定性探测：数据树在采集与复制阶段发生变化会删除未完成的备份目录并失败；`--require-quiescent` 使用更长探测窗口。`--allow-active` 只跳过预探测，最终跨文件指纹仍然强制。输出目录必须不存在，防止覆盖旧备份。迁移、备份、恢复和生命周期清理共享同一数据根的 `.gotorelay-locks/root.lock`，不会跨操作并发读写。

恢复/回滚默认 dry-run；`--apply` 才写文件。已有目标冲突需 `--replace`；目标文件比备份更新时默认阻塞，需先人工核对并显式 `--allow-newer`。`--allow-active` 仅用于操作者确认已停止生产者后跳过目标稳定性预探测。

生命周期清理中，`tmp/` 只有显式 `--include-tmp` 才参与；账本引用的文件及其整个任务目录、目录内存在近期活动的文件、未到保留期的文件都不会删除。`media/` 永不清理。

asynq/Redis 队列是可重建的调度状态：备份会尝试导出只读队列键快照（`redis/asynq-keys.json`）；恢复时以合并后的 `task-ledger.json` 为权威，**不自动重放旧队列**，避免把旧任务制造为新成功。

## 7. 相关文档

- 迁移与恢复操作：[data-migration.md](data-migration.md)
- 配置键：[configuration.md](configuration.md)
- 部署与升级：[deployment.md](deployment.md)
