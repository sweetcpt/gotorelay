---
name: gotorelay-monitor
description: 人物、来源、采集、归档、回放与 Cookie 健康查询及采集操作（MCP v2）。
compatibility: Requires GotoRelay MCP v2 server (local Bearer or remote OAuth gateway).
metadata:
  author: GotoRelay
  version: "2.0.0"
  status: verified-local-read-only
---

# gotorelay-monitor

以真实 tools/list 和 [工具契约](../../workflows/contracts.json) 为准。

1. `relay_monitor(view="people" | "person" | "sources" | "catalog")`：查询人物、绑定关系、来源与监控账号目录。
2. `relay_monitor(view="status" | "config" | "runtime" | "archive" | "replays" | "replay_cache" | "diagnose")`：查询采集状态、配置、运行时、归档、回放缓存与来源诊断，用 `task_id` 关联 `relay_tasks(view="detail")`。
3. `relay_monitor(view="cookies" | "cookie_scopes")`：查询允许范围内的 Cookie 健康元数据（严禁暴露原始 Cookie 值）；存在或格式有效不代表登录成功。

## 安全边界

默认只读模式仅调用 `relay_monitor` 与 `relay_tasks`。不得披露真实 Cookie、Token 或密码。区分观测时间、freshness、缺失与真实失败，没有证据不推断成功。

## 可选写操作模式

当 `relay_mutate` 已注册时，按 [动作矩阵](../../workflows/operation-matrix.md) 执行 `run_collector`、`create_person`、`rename_person`、`bind_source`、`create_source`、`set_source_enabled`、`set_monitor_config`。只使用已证明归属的 Go/Python owner 与已有来源别名；Python IG 必须明确 `related=stories` 或 `feed_reels`；冷却、风控暂停与去重不可绕过。

执行 `run_collector` 后通过 `relay_mutate(mode="get_operation")` 复核 `discovered`/`accepted`/`skipped`/`failed` 及 `task_ids`，再逐个用 `relay_tasks(view="detail")` 核查实际回执与清理状态；扫描成功不代表外发成功。
