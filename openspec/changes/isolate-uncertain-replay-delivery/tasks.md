# Tasks

## 1. 解耦采集退避与多目标队头阻塞

- [x] 1.1 修改 `apps/gotobot/internal/collector/replay.go` 中 `DeliverCachedReplay`，遍历同源所有 Target 并在单目标报错时记录错误后 `continue`，最终通过 `errors.Join` 返回聚合错误；验收：单测验证 Target A 失败/阻塞时 Target B 仍正常收到新消息。
- [x] 1.2 修改 `apps/gotobot/internal/collector/runner.go` 与 `apps/gotobot/internal/collector/archive.go`，区分“抓源/下载失败”与“下游回放阻塞/投递失败”；收到下游回放错误时派发告警事件，继续处理同批次剩余帖子，且不递增 `ConsecutiveFail`、不设置 `NextAllowedAt`；验收：单测连续执行 3 轮 `Runner.RunOnce` 触发回放错误后，`collector_state.ConsecutiveFail == 0`、`NextAllowedAt.IsZero() == true`，且同批 `[P1, P2]` 中 P2 正常处理落盘。

## 2. 单条 `uncertain` 隔离放行与重启收敛

- [x] 2.1 在 `apps/gotobot/internal/collector/replay.go` 新增 `ReplayMessageUncertain = "uncertain"` 状态及 `ErrorCode` / `AlertedAt` 字段；`DeliverReplay` 返回 `delivery.IsUncertain(err)` 时仅将该条置为 `uncertain` 并触发一次性 `OnUncertain` 回调，不 `break` 退出循环、不将整条 Run 锁死为 `attention`。
- [x] 2.2 更新 `ReplayCoordinator.load()`、`Start()`、`runIncremental()` 与 `shouldSkipOrStop()`：启动加载时将残留 `sending` 自动收敛为 `uncertain`；遍历时跳过 `uncertain`（不自动重发、不删源媒体）并放行后续消息。
- [x] 2.3 在 `apps/gotobot/cmd/gotobot/main.go` 接线 `ReplayConfig.OnUncertain` 到现有管理端通知链路，输出含 `source_key`、`target_id`、`external_key` 的去重中文告警。
- [x] 2.4 更新并补充 `apps/gotobot/internal/collector/replay_test.go` 与 `replay_recovery_test.go`：覆盖“单条 `IsUncertain` 不阻塞后续消息”“重启残留 `sending` 自动转 `uncertain` 且不重发”“告警仅触发一次”“源媒体未被清理”四个故障注入用例。

## 3. 管理端单条隔离可观测性与人工收口入口

- [x] 3.1 在 `ReplayCoordinator` 实现 `ResolveUncertain(targetID, sourceKey, roomID, externalKey, decision string)`，支持 `mark_completed`（不外发直接完成）与 `retry_pending`（重置为待发），对非 `uncertain` 条目返回明确错误。
- [x] 3.2 在 `apps/gotobot/internal/server/ops/collector_dashboard.go` 扩展 `CollectorReplayView`（增加 `uncertain_count` 与 `uncertain_keys`），并注册受 `requireAdminWrite` 保护的 `POST /api/collectors/replay/resolve` 接口。
- [x] 3.3 补充 `apps/gotobot/internal/server/ops/collector_dashboard_test.go`：验证未鉴权/缺 `confirm` 被拒、`mark_completed` 不触发外发且计数清零、`retry_pending` 允许后续重放发出一次。

## 4. 回归验证与收口

- [x] 4.1 运行定向与全量 Go 测试（`go test ./internal/collector/... ./internal/server/ops/...`），确认无数据竞争（`-race`）且所有新增与既有回归全绿。
- [x] 4.2 核对核心红线：确认任何自动路径均不重发 `uncertain` 条目、不放宽源媒体删除门禁，并同步更新 `CHANGELOG.md`（实际开工交付时执行）。
