# Proposal

## Why

2026-12-15 生产事件中，单条回放消息（`joylink:46:2093226`、`melink:43:2094255`）因结果不确定停留在 `sending` 后触发 `ErrReplayBlocked`，导致整个采集源被写入指数退避并锁死下游 TG/QQ 转发约 2 天，直到人工同时修改 `collector-replay.json` 与 SQLite `collector_state` 才恢复。本变更通过将“单条不确定隔离”与“采集轮询 / 其他目标投递”解耦，消除单点队头阻塞，同时严守“禁止盲目重发”与“禁止无回执删源”底线。

## What Changes

- **采集退避与回放阻塞解耦**：下游缓存回放阻塞（`ErrReplayBlocked`）不再触发上游采集源的 `ConsecutiveFail` 累加与 `NextAllowedAt` 指数退避，采集与缓存落盘持续进行。
- **多目标回放独立投递**：同一来源存在多个回放目标时，单个目标失败或阻塞不再中断排在其后的其他目标。
- **单条不确定消息隔离（Poison Queue 模式）**：为回放消息引入单条隔离状态 `uncertain`。当发送返回不确定结果或进程重启发现残留 `sending` 时，仅隔离该条消息并发送一次性管理告警，不锁死整条回放队列，后续新消息继续正常转发；被隔离条目绝不自动重发，也不触发源媒体清理。
- **极简人工收口入口**：在管理 API 中增加单条隔离消息的显式人工处置接口（确认已发出标为 `completed`，或确认未发出重置为 `pending` 补发），消除手工编辑含 `\x00` 主键 JSON 文件的运维风险。

## Capabilities

### New Capabilities
- （无；本变更收口至现有采集与交付能力契约）

### Modified Capabilities
- `unified-go-collectors-and-delivery`: 新增缓存回放单条不确定隔离、多目标独立投递、采集退避解耦以及管理端单条隔离收口的行为契约。

## Impact

- 采集与回放核心：`apps/gotobot/internal/collector/runner.go`、`apps/gotobot/internal/collector/archive.go`、`apps/gotobot/internal/collector/replay.go`
- 管理端 API 与视图：`apps/gotobot/internal/server/ops/collector_dashboard.go`（及对应路由注册）
- 单元测试与回归：`apps/gotobot/internal/collector/runner_test.go`、`apps/gotobot/internal/collector/replay_test.go`、`apps/gotobot/internal/collector/replay_recovery_test.go`、`apps/gotobot/internal/server/ops/collector_dashboard_test.go`
- 外部接口：新增受管理员写权限保护的回放隔离消息处置接口；不变更 SQLite 表结构，不迁移 `collector-replay.json`。
