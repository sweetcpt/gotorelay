# GotoRelay Agent 工作规范

所有代理遵循此文件，默认简体中文。每次接手和收尾都主动管理 Git，无需用户逐项提醒。

## 0. 先恢复任务，再开始开发

1. 从仓库根目录运行 `git status --short --branch`、`git log -5 --oneline`、`git worktree list`。本机已安装时运行 `git relay-health --online`，否则运行 `uv run --no-project python -B tools/git_health.py --online`。安装说明见 [开发文档](docs/development.md#git-管理)。不要把缓存的远端状态当成实时证据。
2. 查看主工作区的 `artifacts/git-status.md` 和 `artifacts/handoffs/`。按分支、工作区、提交和 PR 核对重叠修改。优先续接本人任务，确认没有其他写入者后再接手。保护其他代理的未提交代码。旧分支没有工具时从主工作区读取本规范并使用已安装的 Git 命令。
3. 用 `git rev-parse --path-format=absolute --git-common-dir` 定位共享 Git 目录。本机如有 `relay-private/operations.md`，在操作前读取当地补充约定。不要打印、复制到仓库或向外提交私人配置。技能按实际任务按需加载，优先主工作区的项目技能。
4. 按第 4 节使用独立分支和工作区。每个可验证的小改动及时逐文件审查并提交。中断或收尾前更新交接，记录任务、负责人、当前阶段、验证、阻塞及下一步，命令见开发文档。禁止把未提交改动或 stash 当成唯一交接记录。
5. 按本轮授权连续完成第 2 节的交付步骤。PR 写清变更、风险、验证和未验证项。合并前重新 fetch，使用 `git merge-base --is-ancestor public/master HEAD` 核实基线。合并后回读主线，只对空闲且无冲突的本地 master 快进同步。发布另需授权。
6. 收尾重跑健康检查，核对未提交、未推送、PR 与检查结果及归档条件。按治理工具回收本任务的临时工作区，保留恢复所需分支。其他任务的旧分支和 stash 只做清单，禁止按时间自动删除。报告已达到的阶段和剩余风险。

## 1\. 项目定位与核心组件

多来源内容采集、直播录制与多目标投递平台：Go 核心 **GotoBot** 负责身份/路由、采集、下载、队列、账本、投递与嵌入式 WebUI；Python 组件负责部分社交监控与独立录制。

链路：`发现/录制 → 稳定来源身份 → 交付规则 → TaskID/持久账本 → 队列/Worker → 下载与逐目标交付 → 平台回执 → 清理门禁`

|路径|职责|
|-|-|
|`apps/gotobot/cmd/gotobot/`、`internal/config/`|Go 入口、YAML 加载、默认值与启动校验。|
|`apps/gotobot/internal/collector/`|采集、Archive、游标、baseline、恢复与 owner 门禁。|
|`apps/gotobot/internal/server/ops/`、`internal/server/ops/web/`|People/Binding、Source Registry、交付规则、WebUI 与任务 API。|
|`apps/gotobot/internal/scheduler/tasks/`、`internal/scheduler/taskqueue/`、`internal/scheduler/worker/`|JSON 持久账本、outbox、调度、执行与逐目标回执（local 默认 / Asynq）。|
|`apps/gotobot/internal/media/download/`、`internal/delivery/`、`internal/delivery/telegram/`|媒体下载校验、B 站/A 站投稿与 Telegram MTProto 发送。|
|`apps/gotobot/internal/delivery/qqlink/`|QQ 网关、群路由、分片上传、独立群账本与频控。|
|`apps/gotobot/internal/security/cookiepool/`、`internal/security/credentials/`、`internal/media/processrun/`|Cookie scope、凭据解析与子进程控制。|
|`services/monitor/monitor.py`|X/Instagram/YouTube 监控；与 Go 共用同一本地 Instagram 会话池或分来源独占。|
|`services/showroom/`、`services/streamlink/recorder.py`|独立录制、交付请求、回执核验与源文件清理协调。|
|`apps/gotobot/y2a\_bridge/`、`acfun/`、`yt-dlp-missav-plugin/`|可选投稿桥与独立工具（有源码不代表生产启用）。|

## 2\. 长期规则、安全边界与业务不变量

* **来源与对象**：来源以 `site/account/content\_id` 标识；ME LINK/JOY LINK 为来源，QQ LINK 为 QQ 群链路；人物、来源账号、投稿账号、目标频道/群各自独立，复用 People/Binding。
* **回执与清理**：受理、入队、下载、`done` 与健康检查都不等于逐目标成功回执；未知外发标为 `uncertain` 先对账，禁止重放旧任务制造假成功。未满足全部目标回执与文件所有权门禁不得删媒体；首轮 baseline 与新内容分开，旧 seen 不能标为 `legacy\_completed`；保存规则仅影响后续任务。
* **单 owner 与风控**：同一账号禁止 Go 与 Monitor 并行发现；Go Instagram bootstrap 仅 Stories，共享会话池保留真实风控暂停，禁止换 Cookie/账号/IP 或重启绕过。Streamlink 通用 Cookie 默认空。保留现有账本/上传器/录制器，不重造重型框架。
* **单机原则**：本项目是单台 VPS 个人 Bot。修旧问题优先做减法，故障优先启动自愈。禁止分布式 fencing token、generation/manifest 代次闸门、重启不自动释放的持久化锁及人工解锁 CLI。
* **WebUI**：沿用现有设计系统与紧凑层级，保持默认暖橙主题和其他已支持皮肤的兼容性。涉及视觉或交互变更时，按影响范围复验两套主题的宽窄屏布局和相关交互；选来源账号不暗中改全局绑定；未确认状态不标为成功交付。
* **知识库保密 vs 业务存储/备份**：Cookie、密钥、session、state、ledger、录制媒体、备份文件及私有账号/邮箱/挂载路径严禁进入 Git、Issue、日志、聊天或云端知识库（`.gitignore` 不保证覆盖所有私有配置，暂存逐文件审查）；测试临时产物放 `$env:TEMP` 并清理。已授权的业务归档或压缩备份仅在私有运行环境按存储策略执行，不得混入未脱敏配置、凭据或数据库。
* **生产、发布与回滚门禁**：

  * **常态只读**：未获本轮明确授权，禁止合并 `master`、推送源码、发布、重启/修改生产、删除业务数据或真实外发。
  * **紧急止血优先**：当生产环境处于高危临界状态（如磁盘使用率 > 95%、服务濒临崩溃）且用户明确要求“立刻处理/删除/解除限制”时，**止血优先于改代码**——优先在核实回执与归属后直接清理可释放缓存释放空间，再评估代码热更新；并将传输、备份、重启、健康核验合并为一个原子动作执行，禁止每传几 MB 碎片化汇报。
  * **变更与回滚**：生产变更前核实主机（Linux `x86\_64`）、活动录制/任务、限权备份与可用回滚；回滚须保留最新账本、回执与已轮换凭据，禁止以旧快照覆盖新业务。正式发布使用审核过的独立导出历史与 SemVer `vX.Y.Z` CI 制品，并分别核对凭据撤销与第三方许可权利。

### 每轮修复交付清单

每次新增修复或补丁后，都要从最新修复提交重新核对以下步骤。按本轮授权连续推进到最后一个已授权步骤，不等用户逐项催办。沿用第 2 节授权边界，本清单不授予合并、推送或生产变更权限。

1. **验证与提交**：本地只做第 5 节快检，逐文件审查并仅提交本任务改动。交接时报告分支、SHA、快检结果和待云端验证项。
2. **主线与 GitHub（PR 前置验收）**：获授权后推送任务分支并向 `public/master` 发起 PR。**合并前**须确保分支基于最新 `public/master`（如主线已前移则先同步主线），在 PR 上跑完所有必需 CI 与 Security checks；全部通过且获合入授权后再合并。回读远端 master 的实际 SHA，再同步空闲的本地主线。
3. **CI / CD 分离与发版核验**：PR 已基于最新 `public/master` 跑绿全部必需检查的，合并后**无需重复手动触发全量慢测试**；`.github/workflows/release-candidate.yml` 直接采信同一 `master` SHA 上已完成的 `push` 或 `workflow_dispatch` CI（要求 `ci-gate` 为 `success`、未跳过必需 job 为 `success`、同 SHA `Security checks` 绿灯）并构建带精确 SHA 的 `linux-amd64` 制品与 `.sha256` 校验和。未触发、排队、失败或取消都不能放行，新增提交禁止沿用旧提交绿灯。
4. **VPS 部署**：按第 2、3 节核实生产目标、活动录制与任务、备份及回滚点，核对制品来源和校验和后再切换。若主线已前移，先确认部署范围和目标 SHA，禁止混用不同提交的检查结果与制品。
5. **线上验收**：核对运行版本或进程二进制哈希，复查服务健康并重走原故障路径。MCP 录播修复应对照同一时段的源文件、接口分页总数、渠道状态及逐目标回执，不能只凭服务在线或 HTTP 200 判定修复生效。
6. **交接**：报告本轮完成的阶段及对应证据。未执行阶段可合并说明。正式发布逐项报告修复 SHA、本地和远端主线、两套检查、VPS 运行版本及业务验收结果。受阻或未授权时写明停在哪一步、原因和下一步；不得把本地通过写成已上线。

## 3. 运维补充

遵循共享 Git 目录下的本机补充约定。连接器失败时，按已有授权和本机配置使用备用连接。未核实生产目标及授权时仅做本地检查。

### SQLite 日常升级与首次迁移

1. **先确认正在使用的数据库。** 按运行进程、服务启动参数和生效配置核对数据目录及写入者。已使用 SQLite 的实例用 `deploy/upgrade_maintenance.py --sqlite-runtime` 原库升级。只有首次切换且另获迁移授权时才用 `--sqlite-cutover`。旧 JSON 哈希变化不能作为重新迁移的理由。
2. **旧文件有变化时先查用途。** 对照 Go 启动校验、Instagram 清单的 `state_file`、Monitor 和定时任务。仍被启动校验引用的文件须符合迁移凭证。确认已脱离启动校验的旧池状态可按当前内容限权留档，核对副本与原件一致。归属不明、仍有写入、迁移凭证损坏或校验失败时，在停主服务前中止。禁止改写迁移哈希、移走文件或覆盖风控状态来通过检查。
3. **先验证能回退，再切换。** 分别记录已审核的维护工具提交、目标发布标签和 SHA。核对现网进程及磁盘文件与已验证的上一版清单、候选归档摘要与发布清单。记录维护前活动服务，排空写入后预检。停主服务前完成 SQLite 一致性备份、旧程序及发布元数据备份，核验完整性、权限、备份清单和回滚兼容性。停服后复查期间有无变化。
4. **失败要核对服务是否恢复。** 区分停服前、停服后未切换、切换后三个阶段。确认原程序可安全启动时恢复原服务，按维护前状态恢复相关服务，上传定时器最后恢复。回滚只恢复兼容的程序和发布元数据，保留最新数据库、回执与凭据。无法安全恢复时立即报告停机范围与原因。
5. **上线后核对实际结果。** 回读运行哈希、服务状态、数据库及逐目标回执。SHOWROOM 标题按下一条自然录播的日本日期和当天场次核对，例如 `1231-1`。区分模板渲染结果和平台实际标题，禁止重投旧稿验收。

### 运行检查

* **磁盘告警与任务卡死三联查 SOP**：遇到“任务卡住 / 磁盘空间不足”时，**必须在一个回合内并行查清以下 3 项**，禁止挤牙膏式分步排查：

  1. **准入阈值（`internal/scheduler/worker/diskguard.go`）**：当前剩余空间 vs 暂停下载阈值。
  2. **清理门禁（`internal/scheduler/tasks/contract.go` / `cmd/gotobot/main.go`）**：已投递（`done`）任务的媒体文件为何未释放？检查 `cleanup\_after` 保留时长（默认 2 小时）和扫描周期。
  3. **空间大户定位**：使用 `df -h` 和单层 `du -h --max-depth=2 /opt /var` 快速定位，**严禁对包含海量小文件的目录执行无深度限制的递归遍历**（防止打满 VPS I/O 导致雪崩）。
* **VPS 部署前置门禁**：CI 计划选中的任务、`ci-gate` 和 Security checks 必需任务均须成功。仅允许按该次 CI 计划跳过未选中的任务，核实后才切换生产二进制。部署窗口先核对账本无 `running`/`queued`/`blocked` 活动任务，历史 `pending`/`uncertain` 保持原样不重放、不删除。备份目录若为 `root:root 700`，用 `sudo cp -p` / `sudo chmod` 建限权回滚点；替换用同文件系统 `mv -f` 原子切换，重启用 `sudo systemctl`，**绝不覆盖账本、回执、凭据或配置**。
* **本机 PowerShell 脚本防踩坑**：含 bash `$var` 的多行脚本一律用单引号 here-string `@'...'@`（双引号 `@"..."@` 会被 PowerShell 提前展开，破坏 bash 变量）；目标形如 `"$var:path"` 必须写作 `"${var}:path"`，否则 `$var:` 被解析为变量作用域导致语法错误。

## 4\. Git、Worktree 与并行开发

* 开工先查 `git status --short --branch`、`git log -5 --oneline`、`git worktree list`。
* 唯一正式主线为 `public/master`。核实最新远端提交后，从该提交创建独立任务分支和独立 worktree。每个 Agent 只在自己的工作区写入，不在 `master` 上开发，不直推主线或旧 `origin`。
* 发现其他任务的改动时，保留原工作区及分支，另建 worktree。禁止在他人的工作区切分支、暂存、stash 或提交。共享文件由主审协调一人修改。
* **独立导出历史移植铁律**：`master` 为独立导出历史，与旧内部历史无共同祖先，严禁对旧分支直接 `git merge`。从旧分支或旧 worktree 移植修复时，必须用 `git diff --no-ext-diff` 逐文件对照 `master` 合并，\*\*禁止直接整文件覆盖（`Copy-Item`）\*\*以免覆盖 `master` 新增测试或最新逻辑。
* 保护他人未提交/未跟踪成果；禁止 `git add -A`、未授权 `reset`/`clean`、强推或历史重写。`yt-dlp-missav-plugin/` 为独立嵌套仓库；`artifacts/`、`\_archive/`、`\_backup/` 不得覆盖正式代码。

### Worktree 生命周期

* **目录约定**：正式源码留在 `tgbotnew/`；手动 worktree 放 `tgbotnew/dev/worktrees/<task>`；构建与验收证据放 `tgbotnew/artifacts/`；历史归档放 `tgbotnew/\_archive/`（均已忽略，禁止在桌面新建 `tgbotnew-\*` 同级目录）。Codex/Claude Code 自管 worktree 留在客户端官方目录，不手工搬动。
* **安全回收**：回收只通过 `uv run --no-project python -B tools/worktree_governance.py`：先 `status` / `plan`（默认 dry-run），确认后再 `apply --manifest <plan> --yes`；删除 worktree 前必须保留分支 ref，需要时用 `restore --manifest <plan>` 重建。工具禁止 `--force`：不删除未提交/未跟踪/敏感忽略文件，不解除他人锁，不移动主工作区。`apply` 在删除前重新读取真实 HEAD、分支、`git worktree lock` 与 `index.lock`（经 `git rev-parse --git-path` 定位），任何变化立即阻止；进程枚举失败则整批拒绝。判定 `block` 的条目保持原状；`hold` 的未集成分支默认保留，仅所有者确认后才可用 `--include-unmerged`。重复 `apply` 保留原始移除记录，不覆盖恢复历史。
* **缓存与归还**：只清理可重建缓存（Go build cache、`\_\_pycache\_\_`、pip/uv cache、`node\_modules`），不按目录名推断所有权；恢复包、账本、回执、媒体、Cookie 与私有配置永不进入自动清理。会话结束前归还本任务创建的临时 worktree、进程和缓存；长期保留的工作区必须有对应分支或 HANDOFF 入口。

## 5. 本地快检与 GitHub CI

* 本地只跑秒级检查，如 `git diff --check`、格式检查和少量相关单测。全量测试、Race、浏览器、跨进程集成、Docker、发布构建及回滚演练全部使用 GitHub 托管 Runner，不启动本机或 WSL Runner。
* 验收优先模拟真实业务，再看可靠性和速度。按 OpenSpec 和原故障路径核对实际断言。必需场景缺失、跳过、取消或未执行都不能算通过。
* **PR 即测试门禁，主线只做发版构建**：合并前在最新 `public/master` 上跑绿 PR 的全部必需 CI 与 Security checks；合入后直接走 `release-candidate.yml`（采信同 SHA `push` / `workflow_dispatch` CI 绿灯与 `Security checks` 绿灯）构建并核对目标 `master` SHA 的 Linux amd64 制品及 `.sha256` 校验和，无需每次重复手动触发全量 CI。构建说明见 [开发文档](docs/development.md)。

## 6. CI 排障

* 按提交 SHA 和 job 核对结论。失败先查脱敏验收报告或失败步骤日志，区分排队、环境安装和测试耗时。仅确认临时基础设施故障后重跑失败任务。


## 7. MCP-first 工具使用策略（所有 Agent 默认强制）

**默认优先使用已连接的 GotoRelay MCP，不得在未检查 MCP 能力前改用 SSH、VPS shell、手工 HTTP 或数据库直连。** 本节适用于本仓库及其生产运维任务；其他仓库/服务也应优先使用其专用 MCP/Connector。

1. **先查工具能力，不先开终端**：开始 GotoRelay 相关任务时，先从当前会话可用工具清单确认 GotoRelay MCP 工具及其参数；不得假定工具名或参数。按任务选择最窄只读视图，优先 relay_overview、relay_tasks、relay_monitor、relay_recording、relay_config、relay_logs、vps_monitor、vps_service。
2. **MCP 是默认数据面**：健康、版本/发布状态、任务、回执、录制房间、监控来源、配置、日志、磁盘和 systemd 状态一律先查 MCP。GitHub 代码、PR、CI、Release 使用 GitHub MCP。避免为同一事实重复调用多个接口；先用聚合视图，只有缺少字段时才用更窄的详情查询。
3. **SSH/VPS 命令是例外，不是默认**：仅当 MCP 明确缺少所需字段/动作、MCP 返回不可用或异常、或需要读取/修改仓库代码与文件时，才考虑备用通道。只读诊断优先 vps_exec_safe；只有白名单无法完成且任务授权允许时才用 SSH。使用备用通道前，先说明 MCP 缺失的具体能力；不得为了熟悉的操作习惯绕过 MCP。
4. **先核对 MCP 错误类型**：工具调用参数错误、MCP/API 传输或鉴权错误、上游业务错误、外部平台限流/风控、任务投递失败必须分开归类。不要把业务日志中的 delivery_failed、source_failure 或 http_429 直接称为 MCP 服务故障；不要因 uncertain_delivery 自动重试或重投。查询工具返回的安全错误若缺少原始细节，使用 task/source/correlation 维度的只读诊断补证，不猜测原因。
5. **控制 Token 与返回量**：优先聚合统计、错误摘要和必要字段；限制时间范围与条数；先定位异常再读取单条详情。不要无目标地拉取全量日志、全量任务、完整配置或重复读取同一数据。
6. **版本与发布证据**：报告版本时同时核对运行提交 SHA、组件版本、release/tag、制品 SHA-256 和经过验证的发布清单。缺少任一字段必须标为 unknown/unverified，不得用主程序 build info 推断所有子组件版本，也不得把当前 master 当作已发布版本。版本识别缺口属于代码/发布元数据问题，应定位到对应组件和 release pipeline，增加自动化测试。
7. **生产安全边界不变**：MCP 优先不等于扩大授权。生产写操作、重启、真实投递、重投、清理、合并、发版仍须遵守第 2 节授权门禁。用户明确要求先别验证实际投稿/等自然发生时，不得主动制造业务流量或重放任务。
8. **工具不可用时的报告**：记录工具名、视图、错误码、时间范围和已尝试的最小替代路径；不要反复尝试已确认无效的参数。修复 MCP 本身前，先证明问题来自 MCP 代码/配置，而不是调用参数或上游业务。

执行顺序固定为：**专用 MCP → 对应平台 Connector（如 GitHub MCP）→ 安全白名单诊断 → SSH/CLI 兜底**。只有前一层不能完成当前具体目标时才进入下一层。