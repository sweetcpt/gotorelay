# 数据目录迁移与恢复操作

本文覆盖从旧布局迁移到统一数据目录、备份、跨路径恢复与版本回滚。所有命令默认不删除旧数据；生产变更仍需单独维护窗口与授权。

## 0. 准备

```sh
# 从源码构建数据工具（或使用发布包内的 go/gotorelay-data）
go -C apps/gotobot build -mod=readonly -trimpath -o /usr/local/bin/gotorelay-data ./cmd/gotorelay-data
```

PowerShell：

```powershell
go -C apps/gotobot build -mod=readonly -trimpath -o "$env:TEMP\gotorelay-data.exe" ./cmd/gotorelay-data
```

先停止会写数据的生产者（Monitor、Showroom 上传 timer、Streamlink）并等待 Go 活动任务结算。不要在活动下载/上传/录制过程中迁移或做“一致快照”备份。

## 1. 识别旧布局

```sh
gotorelay-data detect --root /opt/tg-bot-go
```

输出包含 `legacy.found`、`legacy.score`、识别标志与各候选路径。也可省略 `--root`，工具会检查当前目录与可执行文件目录。

## 2. 初始化统一目录（新装或新卷）

```sh
gotorelay-data init --data-dir /var/lib/gotorelay
```

该命令只创建目录，不移动、不复制、不删除文件。

## 3. 迁移 dry-run

```sh
gotorelay-data migrate \
  --from /opt/tg-bot-go \
  --to /var/lib/gotorelay \
  --service gotobot
```

默认是 dry-run。输出 JSON 计划，包括：

- `entries[].source_path` / `destination` / `category` / `size` / `sha256`
- `conflicts`：目标已存在且内容不同
- `skipped`：符号链接、锁文件、`__pycache__`、备份目录等

重点检查 `config.yaml → config/config.yaml`、`state/ → state/`、`temp/ → tmp/`、`downloads/ → media/downloads/`、`collector-media/ → media/collector/`、`state/ops-credentials → credentials/ops`。

其他服务分别迁移到同一数据根：

```sh
gotorelay-data migrate --from /opt/idol-monitor --to /var/lib/gotorelay --service monitor
gotorelay-data migrate --from /opt/showroom-recorder/config --to /var/lib/gotorelay --service showroom
gotorelay-data migrate --from /opt/streamlink-recorder --to /var/lib/gotorelay --service streamlink
```

先 dry-run 核对；确认后再加 `--apply`。

## 4. 执行迁移

```sh
gotorelay-data migrate --from /opt/tg-bot-go --to /var/lib/gotorelay --service gotobot --apply
```

行为：

- 获取数据根共享的 `.gotorelay-locks/root.lock`；迁移、备份、恢复、生命周期清理使用同一互斥门，陈旧锁不自动删除；
- 写入前对源文件做稳定性探测，默认期间变化即阻塞；`--allow-active-source` 仅供已确认停止生产者的维护窗口使用；
- 逐文件复制并计算 SHA-256，源文件在复制期间变化则中止；
- 目标相同内容直接跳过，可安全重复执行；
- 默认冲突策略 `fail`：任何不同内容的目标都会在写入前阻塞；
- `--on-conflict=keep` 保留目标、继续其他文件；`--on-conflict=overwrite` 显式覆盖；
- 任务账本不做整文件覆盖，而是按 `id` 合并：目标已有记录永远优先，快照中缺失的记录才追加；
- 配置/state/凭据中的绝对路径会从旧根重写为新根（含 Windows JSON 转义形式）；
- 每一步写入 `<data>/.gotorelay-migrate/manifest.json`，中断后重跑会跳过已完成文件；
- 结束前重新检查源文件大小/mtime，并逐文件校验目标哈希；任何阶段变化都会返回 `source-changed`，需重新规划。

## 5. 切换与验证

1. 确认迁移输出 `state=complete`、`verified=true`，无 `conflicts`/`errors`。
2. 启动前设置 `GOTORELAY_DATA_DIR=/var/lib/gotorelay`，并让 `GOTORELAY_GOTOBOT_CONFIG` 指向 `<data>/config/config.yaml`（未设置时按数据根自动推导）。
3. 检查 `<data>/state/task-ledger.json` 记录数、未决 `pending`/`uncertain` 交付与媒体引用。
4. 启动 Go，验证 `/health`、WebUI 登录页、账本/回执无变化；再启动 Monitor、Showroom、Streamlink。
5. 保留旧目录只读一段时间。确认自然新业务、投递回执与清理门禁正常后，再按存储策略人工归档或删除旧目录。**工具不会自动删除源数据。**

## 6. 备份模式

### 精简备份

包含 config、credentials、state、各服务配置与回执状态；不含媒体、日志、缓存、tmp。

```sh
gotorelay-data backup --data-dir /var/lib/gotorelay --mode slim --out /var/backups/gotorelay-slim
```

### 完整备份

额外包含 media、logs、cache，以及**任务账本引用的未完成投递媒体（tmp）**；未引用 tmp 永远排除。

```sh
gotorelay-data backup --data-dir /var/lib/gotorelay --mode full \
  --out /var/backups/gotorelay-full --require-quiescent
```

`--require-quiescent` 使用更长的数据树稳定性探测。默认也会做跨文件稳定性探测：采集与复制阶段之间路径、大小或 mtime 变化会删除未完成的备份目录并失败。`--allow-active` 只跳过预探测，最终指纹仍强制。备份输出目录必须不存在；不会覆盖旧备份。备份同样获取数据根共享的 `.gotorelay-locks/root.lock`，因此无法与迁移、恢复或清理并发。备份逐文件稳定读取、前后校验大小/mtime，写入后生成 `manifest.json`。

### 校验

```sh
gotorelay-data verify --backup /var/backups/gotorelay-full
```

校验 manifest、每个文件大小与 SHA-256；若存在 asynq 队列快照，也校验其 JSON 与 DUMP Base64 完整性。

### Redis / asynq

- 旧 Asynq 实例切换前，使用切换前版本的 `gotorelay-data backup --require-redis` 导出并私有保存队列证据，对照旧账本逐项核对在途和未知投递。
- 新版工具保留现存快照的离线校验，使用 `--require-redis` 时会提示改用切换前版本。
- 恢复/回滚**不会自动重放** Redis 快照；启动时 Go 依据合并后的账本恢复调度。这样旧队列无法制造旧任务的新成功回执。
- 需要人工核对队列时，使用快照中的 key/DUMP 证据离线分析，不直接 `RESTORE` 到生产。

## 7. 恢复与跨路径恢复

**恢复默认 dry-run，实际写盘必须显式 `--apply`。**

```sh
# 默认：只输出计划，不写目标
gotorelay-data restore --backup /var/backups/gotorelay-full \
  --data-dir /mnt/new-volume/gotorelay --replace

# 显式写盘，跨路径恢复（默认重写绝对路径引用）
gotorelay-data restore --backup /var/backups/gotorelay-full \
  --data-dir /mnt/new-volume/gotorelay --replace --apply

# 只补齐缺失文件，保留目标已有内容（冲突会阻塞）
gotorelay-data restore --backup /var/backups/gotorelay-slim \
  --data-dir /var/lib/gotorelay --dry-run
```

规则：

- 写盘前获取目标数据根的 `.gotorelay-locks/root.lock`（与迁移、备份、清理共享），并默认做目标稳定性探测；活动服务写入时阻塞，`--allow-active` 仅在人工确认停止后使用；
- 账本始终按记录合并，绝不用旧快照覆盖新任务或新回执；
- `--replace` 只覆盖非账本文件；未指定时冲突文件默认阻塞，`--allow-conflicts` 可显式保留目标；
- 目标文件比备份 `created_at` 更新时视为新业务状态，默认阻塞；人工核对后使用 `--allow-newer` 才能覆盖；
- 备份 manifest 的 `source_root` 与目标不同时，config/state/credentials 中的旧绝对路径会重写到新根；
- 恢复前后校验备份完整性；恢复完成后逐文件校验，账本校验所有快照记录仍存在；
- manifest 的 destination/source 路径必须位于目标/备份根内，路径穿越与符号链接组件会被拒绝。

## 8. 版本回滚

```sh
gotorelay-data rollback --backup /var/backups/gotorelay-full \
  --data-dir /var/lib/gotorelay --apply [--allow-newer]
```

`rollback` = 对非账本文件使用替换语义 + 账本按记录合并；同样默认 dry-run，实际写入必须 `--apply`。目标文件更新时需人工核对后额外 `--allow-newer`。程序二进制回滚仍使用现有维护工具：

```sh
python3 deploy/upgrade_maintenance.py --rollback /opt/tg-bot-go/backups/<backup> --apply
# 统一布局：
python3 deploy/upgrade_maintenance.py --rollback /var/lib/gotorelay/backups/<backup> --apply --data-dir /var/lib/gotorelay
```

回滚前必须停止服务、确认账本已静止，并保留切换后新增的账本/回执。旧备份不得覆盖新的 `uncertain` 记录或已轮换凭据。

## 9. 升级与目录替换

- 程序升级只替换二进制/Python 文件；数据目录不在发布包内（发布清单显式排除 config/state/ledger/media）。
- 新装 `deploy/install.sh`：程序 `/opt/gotorelay`，数据 `/var/lib/gotorelay`。
- 旧 VPS：`deploy/upgrade_maintenance.py` 默认仍使用 `/opt/tg-bot-go`；迁移后追加 `--data-dir /var/lib/gotorelay`，账本快照、备份目录与配置校验会切到新数据根。
- Docker：命名卷 `gotorelay-data:/data`，升级镜像不触碰卷。
- 升级失败时，旧二进制/配置从维护备份恢复；数据目录保持不变。若需要回滚数据，使用 `rollback` 且保留新账本。

## 10. 生命周期清理

```sh
gotorelay-data lifecycle --data-dir /var/lib/gotorelay              # dry-run
gotorelay-data lifecycle --data-dir /var/lib/gotorelay --apply
```

默认：cache 7 天、logs 14 天；tmp 需显式 `--include-tmp`（24 天）。账本引用的文件、其整个任务目录、目录内存在近期活动的文件、未到保留期的文件始终保护；`state/`、`credentials/`、`media/` 不参与清理。`--allow-active` 只跳过 tmp 预探测，不会跳过账本/目录保护。

## 11. 本地验收

```sh
go -C apps/gotobot test -mod=readonly ./internal/store/datadir ./internal/config -count=1
python -B tools/run_acceptance.py --suite data --report-dir "$TEMP/acceptance-reports/data"
```

`tools/data_directory_e2e.py` 覆盖真实目录迁移、重复迁移、冲突阻塞、程序替换、迁移中断续跑、精简/完整备份、跨路径恢复、账本合并回滚、重启一致性与 Redis 不可用安全路径。