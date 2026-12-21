# Configure GotoBot

Use [the templates](../configs/examples/) to create runtime configuration outside the public source tree. Store the private copies with restricted permissions, such as mode `0600` for a single service user. Keep all paths absolute in deployed configurations.

## Runtime data directory

Set `GOTORELAY_DATA_DIR` to keep configuration, credentials, state, media, logs, cache, tmp and backups under one root; `data_dir` in the YAML is the equivalent fallback and `-data-dir` overrides both. Empty path keys are derived under that root, while explicit non-empty keys keep their custom locations. Without the variable, existing deployments keep their historical paths. See [the data directory contract](data-directory.md) and [migration operations](data-migration.md).

| Component | Configuration |
| --- | --- |
| Go | Copy [go.yaml](../configs/examples/go.yaml) to private `config.yaml` and pass it with `-config`. Supply the Telegram Bot token, API ID and API hash, plus a distinct HTTP API token for producers. Choose local queues or Asynq with Redis. See [the config schema](../apps/gotobot/internal/config/config.go). |
| Monitor | Install [monitor.yaml](../configs/examples/monitor.yaml) as `config.yaml` alongside `monitor.py`, or as `<data>/monitor/config.yaml`. Configure People bindings, the Go API token, and a persistent seen journal. The template leaves Instagram disabled and has no tracked sources. |
| SHOWROOM | Use [showroom.json](../configs/examples/showroom.json) as the starting point for the recorder's working-directory `config.json`. Set rooms and destination policies deliberately. Review the coordinator's paths and upload settings at the deployment destination before enabling its timer. |
| Streamlink | Use `<data>/streamlink/config.json` (or `GOTORELAY_STREAMLINK_CONFIG`); profiles and recordings stay under the same data root by default. |
| Redis/asynq | `queue_backend: asynq` remains an external service. The task ledger is authoritative; `gotorelay-data backup` only exports read-only asynq key evidence and never replays it on restore. |

## Bilibili 投稿凭据

Go 使用 `--user-cookie` 显式选择账号文件，不依赖 biliup 进程的默认目录。优先使用账号凭据引用；否则读取
`<biliup_account_dir>/<account-id>.json`。未配置 `biliup_account_dir` 时，存在
`y2a_cookie_root` 就复用 `<y2a_cookie_root>/bilibili/<account-id>.json`；
否则使用 `<state_dir>/biliup-accounts/<account-id>.json`。原文件保留不改写。

新版 biliup 接受 Netscape Cookie 文件或 JSON Cookie 列表；Go 还兼容旧版
包含 `token_info.access_token` 的登录 JSON。旧 SHOWROOM 的
`biliup_config.yaml` 是上传规则配置，不存登录凭据。上游 CLI 默认的
`cookies.json` 位置仅在未传入 `--user-cookie` 时生效。

## Instagram

Use the same private manifest and state path in Go and Monitor. In Go set `instagram_pool_manifest`, `instagram_pool_script`, and `instagram_pool_python`. In Monitor set `instagram.pool_manifest`. Assign discovery to a single owner per source. Keep the manifest, state, and login cookies on the same host, permission them for the two services, and preserve the state when you deploy. The [Instagram guide](instagram-safe-collection.md) covers account aliases, cookie snapshots, risk pauses and startup cleanup, and legacy configuration.

## Transfer priority

Set `transfer_priority_file` in Go and configure Showroom's priority file where needed. You can set download priorities by platform, account, and person. Delivery targets have their own priorities. See the [schema and examples](transfer-priority.md).
