<div align="center">

# GotoRelay

**Self-hosted media collection, live recording, and verified delivery.**

Collect posts and live streams, preserve their history, and route media to multiple destinations through one reliable workflow.

[简体中文](README.zh-CN.md) · [Documentation](docs/configuration.md) · [Architecture](docs/architecture.md) · [Deployment](docs/deployment.md) · [Issues](https://github.com/sweetcpt/gotorelay/issues) · [Security](SECURITY.md)

[![CI](https://img.shields.io/github/actions/workflow/status/sweetcpt/gotorelay/ci.yml?branch=master&label=CI)](https://github.com/sweetcpt/gotorelay/actions/workflows/ci.yml)
[![Security checks](https://img.shields.io/github/actions/workflow/status/sweetcpt/gotorelay/security.yml?branch=master&label=Security)](https://github.com/sweetcpt/gotorelay/actions/workflows/security.yml)
![Go](https://img.shields.io/badge/Go-1.26.12-00ADD8?logo=go&logoColor=white)
![SQLite](https://img.shields.io/badge/Storage-SQLite-003B57?logo=sqlite&logoColor=white)
[![License: GPL-3.0](https://img.shields.io/badge/License-GPL--3.0-blue.svg)](LICENSE)
[![GitHub stars](https://img.shields.io/github/stars/sweetcpt/gotorelay?style=social)](https://github.com/sweetcpt/gotorelay/stargazers)

</div>

GotoRelay is a Go-based, self-hosted media automation system. It brings source monitoring, live recording, media processing, task scheduling, and multi-destination delivery together — with durable state and verifiable delivery outcomes.

## Key features

- **Native source collection** — monitor X, Instagram, TikTok, YouTube, and other configured LINK sources.
- **Live recording** — detect and record SHOWROOM and TikTok LIVE sessions, with optional Streamlink workflows.
- **Persistent task runtime** — use SQLite for the task ledger, queue state, collector archive, and replay cache.
- **Per-destination delivery receipts** — track the outcome of each target independently instead of treating a multi-target task as one success or failure.
- **Reconciliation before retry** — preserve evidence when a remote result is uncertain; do not blindly resend and risk duplicate publication.
- **Guarded media cleanup** — check delivery receipts, ownership, fingerprints, and retention rules before removing managed files.
- **Operational controls** — manage sources, routes, accounts, priorities, and task state through the WebUI and HTTP API.
- **Agent integration** — optionally expose typed MCP tools to local AI clients, read-only by default.

## Supported integrations

| Role | Integrations |
| --- | --- |
| Content collection | X · Instagram · TikTok · YouTube |
| Additional sources | Other configured LINK sources |
| Live monitoring and recording | SHOWROOM · TikTok LIVE · Streamlink (optional) |
| Media delivery and storage | Telegram · Bilibili · AcFun · OpenList |
| Optional group delivery | QQ LINK for cached posts from configured LINK sources |

External tools are only required by the integrations that use them: `yt-dlp`, `gallery-dl`, FFmpeg, FFprobe, and Streamlink.

## Workflow

<div align="center">

**Discover** → **Collect / Record** → **Persist** → **Schedule** → **Deliver** → **Verify & Reconcile**

<sub>Source identity and history are kept separate from delivery state. Each destination is tracked independently.</sub>

</div>

See [Architecture](docs/architecture.md) for component boundaries, runtime ownership, SQLite design, and recovery behavior.

## Quick start

**Requirements:** Go 1.26.12 or later. Python 3.11 is used by optional helpers and parts of the extended test suite; Node.js is required for browser-based WebUI checks.

The following example is for Linux, macOS, and WSL. Start from the repository root.

```sh
git clone https://github.com/sweetcpt/gotorelay.git
cd gotorelay

CONFIG_DIR="${XDG_CONFIG_HOME:-$HOME/.config}/gotorelay"
mkdir -p "$CONFIG_DIR"
cp configs/examples/go.yaml "$CONFIG_DIR/config.yaml"
```

Edit the private configuration and fill in the credentials, source definitions, and destinations required by the integrations you want to enable. The example file is a template, not a ready-to-run configuration. Keep credentials and runtime data outside the repository.

Install `yt-dlp`, `gallery-dl`, FFmpeg, FFprobe, or Streamlink only when an enabled workflow requires them. Then start GotoBot:

```sh
go -C apps/gotobot run -mod=readonly ./cmd/gotobot -config "${XDG_CONFIG_HOME:-$HOME/.config}/gotorelay/config.yaml"
```

The Producer API and Operations WebUI listen on loopback by default. Existing installations should follow the [data directory](docs/data-directory.md), [migration and recovery](docs/data-migration.md), and [deployment](docs/deployment.md) guides before changing paths or upgrading.

## Operations and agent access

| Interface | Default address | Purpose |
| --- | --- | --- |
| Producer HTTP API | `127.0.0.1:8765` | Accept tasks from configured producers |
| Operations WebUI | `127.0.0.1:8766` | Manage sources, routes, accounts, tasks, and delivery status |
| MCP API | `127.0.0.1:8767` | Optional local agent access; disabled by default |

The standalone adapter in [`apps/mcp/`](apps/mcp/) provides **42 typed read-only tools by default**. An additional operation mode is opt-in, separately authenticated, and constrained by server-side scopes and grants with independent owner approval. The MCP server only accepts a loopback listener.

See the [ChatGPT integration guide](integrations/chatgpt/README.md) for local adapter setup, tool contracts, and acceptance tests.

## Documentation

| Guide | Description |
| --- | --- |
| [Architecture](docs/architecture.md) | Components, runtime boundaries, storage, and recovery |
| [Configuration](docs/configuration.md) | Sources, credentials, destinations, and runtime options |
| [Deployment](docs/deployment.md) | Release staging, installation, upgrades, and rollback |
| [Data directory](docs/data-directory.md) | Runtime data layout and path resolution |
| [Migration and recovery](docs/data-migration.md) | Legacy data migration, validation, and recovery |
| [Instagram safe collection](docs/instagram-safe-collection.md) | Session ownership and safe collection workflows |
| [Transfer priorities](docs/transfer-priority.md) | Download and upload scheduling priorities |
| [Troubleshooting](docs/troubleshooting.md) | Common operational checks |
| [Development](docs/development.md) | Tests, acceptance checks, and local builds |
| [Release security](docs/release-security.md) | Release provenance and verification |

## Development

Run the core Go checks from the repository root:

```sh
go -C apps/gotobot test -mod=readonly ./...
go -C apps/gotobot vet -mod=readonly ./...
go -C apps/mcp test -mod=readonly ./...
```

The full validation workflow also includes Python component tests, SQLite acceptance tests, and browser checks. See the [development guide](docs/development.md) for prerequisites and commands. Tests use fixtures and temporary state; they do not publish to real accounts.

## Contributing and license

Issues and pull requests are welcome. Please read the [contributing guide](CONTRIBUTING.md) before submitting changes, and use the [security policy](SECURITY.md) for vulnerability reports.

GotoRelay is licensed under the [GNU General Public License v3.0](LICENSE). Third-party components retain their respective notices, including the optional publisher credential CLI's [attribution](apps/gotobot/tools/publisher_auth/NOTICE.md).
