<div align="center">
  <h1>GotoRelay</h1>
  <p><strong>Self-hosted media automation — from discovery and recording to verified delivery.</strong></p>
  <p>Collect posts and live streams, preserve their history, and route media to your own destinations through one durable, observable workflow.</p>
  <p>
    <a href="README.zh-CN.md">简体中文</a> ·
    <a href="docs/architecture.md">Architecture</a> ·
    <a href="docs/configuration.md">Configuration</a> ·
    <a href="docs/deployment.md">Deployment</a> ·
    <a href="CHANGELOG.md">Changelog</a>
  </p>
  <p>
    <img alt="Go 1.26.12" src="https://img.shields.io/badge/Go-1.26.12-00ADD8?logo=go&logoColor=white">
    <img alt="SQLite" src="https://img.shields.io/badge/Storage-SQLite-003B57?logo=sqlite&logoColor=white">
    <img alt="GPL 3.0" src="https://img.shields.io/badge/License-GPL--3.0-blue.svg">
  </p>
</div>

## What it does

GotoRelay turns independent collectors, downloaders, recorders, and uploaders into a single self-hosted media pipeline:

1. **Discover** configured accounts, posts, and live rooms.
2. **Collect and record** media while preserving stable source identity and history.
3. **Plan and dispatch** work through a persistent SQLite task ledger.
4. **Deliver and verify** each destination independently, then reconcile incomplete outcomes.

| Stage | Configurable integrations |
| --- | --- |
| Content discovery | X, Instagram, TikTok, YouTube, ME LINK, JOY LINK |
| Live monitoring and recording | SHOWROOM, TikTok LIVE, optional Streamlink |
| Delivery and storage | Telegram, Bilibili, AcFun, OpenList, optional QQ LINK |

External tools such as `gallery-dl`, `yt-dlp`, FFmpeg, FFprobe, and Streamlink are used where required by an enabled integration. You only need to install the tools for the workflows you actually use.

## How it works

```mermaid
flowchart LR
  subgraph Sources
    SOCIAL["X · Instagram · TikTok · YouTube"]
    LINK["ME LINK · JOY LINK"]
    LIVE["SHOWROOM · TikTok LIVE · Streamlink"]
  end

  SOCIAL --> COLLECT["Go-managed collectors and recorders"]
  LINK --> COLLECT
  LIVE --> COLLECT

  COLLECT --> ARCHIVE[("SQLite archive and replay cache")]
  COLLECT --> PLAN["Task planner"]
  PLAN --> LEDGER[("SQLite task ledger")]
  LEDGER --> DISPATCH["Bounded dispatcher"]
  DISPATCH --> WORKER["Download · validate · process"]
  WORKER --> TARGETS["Telegram · Bilibili · AcFun · OpenList · QQ LINK"]
  TARGETS --> RECEIPTS["Per-destination receipts"]
  RECEIPTS --> RECON["Reconciliation"]
  RECEIPTS --> JANITOR["Retention and safe cleanup"]

  OPS["Shared operations and source control"] --> COLLECT
  OPS --> LEDGER
  CONTROL["HTTP API and WebUI"] -.-> OPS
  MCP["Optional MCP adapter"] --> MCPAPI["Loopback MCP endpoint"]
  MCPAPI -.-> OPS
```

## Built for reliable, long-running workflows

- **Stable deduplication** — source identity is based on `platform / account / content_id`, not a temporary download URL.
- **Durable task state** — SQLite stores task, queue, archive, and replay state so the runtime can recover after a restart.
- **Independent delivery results** — every destination has its own state and receipt; one successful target does not hide another target's failure.
- **No blind retries** — an uncertain remote outcome is preserved for reconciliation instead of being automatically sent again.
- **Guarded cleanup** — managed media is removed only after the required receipts, ownership, fingerprint, and retention checks pass.
- **Controlled resource use** — bounded dispatch, transfer priorities, upload limits, and disk checks help keep a long-running instance predictable.

## Operations and agent integration

| Interface | Default address | Purpose |
| --- | --- | --- |
| Producer HTTP API | `127.0.0.1:8765` | Accept tasks from configured producers |
| Operations WebUI | `127.0.0.1:8766` | Manage source bindings, routes, accounts, tasks, and delivery status |
| MCP API | `127.0.0.1:8767` | Optional local agent access; disabled by default |

The standalone adapter in [`apps/mcp/`](apps/mcp/) exposes **42 typed read-only tools by default**. A separate six-tool operation mode can be enabled explicitly; write actions are constrained by server-side scopes and grants and require independent owner approval. The MCP endpoint is loopback-only.

See the [ChatGPT integration](integrations/chatgpt/README.md) for its local adapter and workflow contracts.

## Quick start

**Requirements:** Go 1.26.12 or later. Python 3.11 and Node.js are needed for parts of the extended test and WebUI checks. Install `gallery-dl`, `yt-dlp`, FFmpeg, FFprobe, or Streamlink only when an enabled source or recorder requires them.

1. Clone the repository:

```sh
git clone https://github.com/sweetcpt/gotorelay.git
cd gotorelay
```

2. Create a private configuration outside the checkout:

```sh
mkdir -p /path/to/private
cp configs/examples/go.yaml /path/to/private/config.yaml
```

3. Fill in the credentials, source definitions, and destination rules required by your enabled integrations. Keep tokens, cookies, and runtime state out of Git.
4. Start GotoBot from the repository root:

```sh
go -C apps/gotobot run -mod=readonly ./cmd/gotobot -config /path/to/private/config.yaml
```

Starting a configured instance activates its enabled integrations. The API and WebUI listen on loopback by default. For a unified runtime layout, set `GOTORELAY_DATA_DIR`; existing installations retain their historical paths until an explicit migration.

Before deploying an existing instance, read the [configuration guide](docs/configuration.md), [data directory contract](docs/data-directory.md), [migration and recovery guide](docs/data-migration.md), and [deployment guide](docs/deployment.md).

## Build and test

Run the core Go checks from the repository root:

```sh
go -C apps/gotobot test -mod=readonly ./...
go -C apps/gotobot vet -mod=readonly ./...

out="$(mktemp -d)"
go -C apps/gotobot build -mod=readonly -trimpath -o "$out/gotobot" ./cmd/gotobot
go -C apps/gotobot build -mod=readonly -trimpath -o "$out/gotorelay-data" ./cmd/gotorelay-data
go -C apps/mcp test -mod=readonly ./...
go -C apps/mcp build -mod=readonly -trimpath -o "$out/gotorelay-mcp" ./cmd/gotorelay-mcp
```

The [development guide](docs/development.md) covers Python dependencies, SQLite acceptance tests, browser checks, and cross-platform builds. Tests use fixtures and temporary state; they do not require publishing to real accounts.

## Repository layout

| Path | Responsibility |
| --- | --- |
| [`apps/gotobot/`](apps/gotobot/) | Go runtime, collectors, scheduler, SQLite store, delivery workers, HTTP API, and embedded WebUI |
| [`apps/mcp/`](apps/mcp/) | Standalone MCP adapter |
| [`services/monitor/`](services/monitor/) | Optional Python helpers for credentials, scoped media, and shared session workflows |
| [`services/showroom/`](services/showroom/) · [`services/streamlink/`](services/streamlink/) | Legacy integration and compatibility fixtures |
| [`configs/examples/`](configs/examples/) | Credential-free configuration templates |
| [`deploy/`](deploy/) | Release staging, checksums, verification, and deployment tooling |
| [`integrations/chatgpt/`](integrations/chatgpt/) | Local ChatGPT adapter configuration, Skills, and acceptance tests |
| [`docs/`](docs/) | Architecture, configuration, development, deployment, and operations guides |

## Contributing and license

- [Contributing guide](CONTRIBUTING.md)
- [Security policy](SECURITY.md)
- [Changelog](CHANGELOG.md)

GotoRelay is licensed under the [GNU General Public License v3.0](LICENSE). Third-party components retain their respective notices, including the optional publisher credential CLI's [attribution](apps/gotobot/tools/publisher_auth/NOTICE.md).
