# Design

## Context

当前 `ReplayCoordinator`（`apps/gotobot/internal/collector/replay.go`）将单条回放进度持久化在 `collector-replay.json`，而采集器退避状态持久化在 SQLite `collector_state` 表（`apps/gotobot/internal/store/schema.sql:167`）。2026-12-15 事故的完整放大链为：
1. `replay.go:271-291`：单条返回 `delivery.IsUncertain(err)` 后保留 `sending`，整条 Target 置为 `attention` 并中断循环；
2. `replay.go:649-656`：重启 `load()` 未收敛残留 `sending`；
3. `replay.go:328-360`：`DeliverCachedReplay` 遇到首个异常 Target 即 `return ErrReplayBlocked`，跳过排序在后的其他 Target；
4. `archive.go:764-771` → `runner.go:124-138,198-216`：`ErrReplayBlocked` 冒泡至采集 `Runner`，中断同批次后续帖子、递增 `ConsecutiveFail` 并写入 `NextAllowedAt` 退避，最终锁死整个源与下游转发。

本设计采用最小高性价比切片，在不引入 SQLite 迁移与复杂 MTProto 历史对账的前提下，从根因切断队头阻塞。

## Goals / Non-Goals

**Goals:**
- 下游回放阻塞/失败与上游采集源退避彻底解耦。
- 同源多目标回放逐一独立执行，单目标异常不波及其他目标。
- 单条 `uncertain` / 残留 `sending` 消息通过 Poison Queue 模式隔离放行并去重告警，主链路持续工作。
- 提供受管理员写权限保护的单条处置 API，彻底替代手工编辑含 `\x00` 键名的 JSON。
- 100% 保持“不自动重发不确定消息、不无回执删源媒体”底线。

**Non-Goals:**
- 本次不将 `collector-replay.json` 迁移进 SQLite（解耦 `NextAllowedAt` 后双写同步痛点已消除）。
- 本次不实现基于 MTProto 频道历史拉取的自动只读对账（高复杂度、易受文本指纹/编辑删除误判）。
- 本次不改动非回放链路（`task_deliveries`）的现有状态机与清理门禁。

## Decisions

### 1. `ReplayMessageStatus` 新增 `uncertain` 隔离态
- **方案**：在 `apps/gotobot/internal/collector/replay.go` 新增 `ReplayMessageUncertain ReplayMessageStatus = "uncertain"`，并在 `ReplayMessage` 增加 `AlertedAt time.Time`（或 `ErrorCode string`）字段用于一次性告警去重与可观测性。
- **状态转换**：
  - `DeliverReplay` 返回 `delivery.IsUncertain(err)` → 调用 `markUncertain(id, key, "uncertain_delivery")`，**不 `break` 退出循环**，继续投递本批次后续缓存消息；Target Run 状态保持 `running` / 最终 `completed`（不再整体置为 `attention` 锁死）。
  - `load()` 启动加载时，扫描所有 `record.Messages` 中残留的 `ReplayMessageSending`，统一转为 `ReplayMessageUncertain`（`ErrorCode = "interrupted_sending"`），避免重启后永久卡死。
  - `shouldSkipOrStop` 遇到 `ReplayMessageCompleted` 或 `ReplayMessageUncertain` 均返回 `skip = true, err = nil`。
- **替代方案**：维持整条 Target 置 `attention` 仅放行采集（方案 1）。放弃原因：主 TG 频道仍会因单条消息停摆，对日常使用冲击过大。

### 2. `DeliverCachedReplay` 多目标独立执行
- **方案**：`replay.go:328-360` 遍历 `records` 时不再遇到首个错误即 `return`，而是收集每个 Target 的错误并用 `errors.Join` 返回；确保单个 Target 异常（如 `failed` 或单目标发送报错）不会阻断其他 Target。
- **与 `archive.go` / `runner.go` 协同**：
  - `archive.go:764-771` 缓存已写入 `collector_replay_cache` 后，若 `DeliverCachedReplay` 仅产生 `ErrReplayBlocked` 或单目标回放错误，需使用可判定的错误类型向上透传（同时保留归档告警/日志），避免抹掉已落盘的缓存状态。
  - `runner.go:124-138` 识别到下游回放类错误（如 `errors.Is(err, ErrReplayBlocked)` 或新增的 `ErrReplayDeliveryFailed`）时，仅派发告警事件，**继续处理本批剩余 `result.Posts`**，且**不调用 `recordFailure`（不递增 `ConsecutiveFail`、不设置 `NextAllowedAt`）**。

### 3. 一次性告警回调与视图暴露
- **方案**：在 `ReplayConfig` 增加可选回调 `OnUncertain func(ctx context.Context, record ReplayRecord, externalKey, reason string)`，仅在消息首次转为 `uncertain`（`AlertedAt.IsZero()`）时触发一次，经现有管理端通知链路发出含 `source_key`、`target_id`、`external_key` 的中文提示。
- **视图扩展**：`CollectorReplayView`（`apps/gotobot/internal/server/ops/collector_dashboard.go`）新增 `UncertainCount int` 与 `UncertainKeys []string`（仅含安全 `external_key`，不含消息正文或本地路径），便于运维面板与人工处置接口定位。

### 4. 管理端单条隔离处置接口
- **方案**：在 `ReplayCoordinator` 新增 `ResolveUncertain(targetID, sourceKey, roomID, externalKey, decision string) (ReplayRecord, error)`，支持两种显式决策：
  - `mark_completed`：`uncertain` → `completed`（递增 `Completed`，绝不外发）；
  - `retry_pending`：`uncertain` → `pending`（等待下一轮增量或显式 `Start` 补发）。
- **API**：在 `collector_dashboard.go` 新增 `POST /api/collectors/replay/resolve`（复用 `d.requireAdminWrite(w, r)` 与 `confirm: true` 校验），入参使用 `source_key`、`room_id`、`target_id`、`external_key`、`decision`、`confirm`，内部通过 `replayID(...)` 寻址，外部完全不接触 `\x00`。

## Risks / Trade-offs

- **[单条隔离后可能出现局部乱序或暂缺]** → 频道内后续消息先到达，被隔离的 1 条在人工确认未收到并点 `retry_pending` 补发后会出现在最新位置。缓解：一次性告警明确标出 `external_key` 与时间戳，相比“整源停摆 2 天”属于可接受权衡。
- **[持续抓源但某目标长期异常时本地缓存增长]** → 解耦退避后采集器会持续落盘新帖到 `collector_replay_cache`。缓解：现有 10 GiB 磁盘告警门禁继续生效，且告警事件持续提醒目标异常。
- **[既有单测断言旧的“遇 `sending` 即停”行为]** → `replay_test.go:343` 等用例显式断言 `ErrReplayBlocked`。缓解：更新对应单测使其对齐新契约，同时保留“显式 `failed` 态不自动重跑历史全量”的保护语义。
