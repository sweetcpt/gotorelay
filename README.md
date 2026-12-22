# GotoRelay

**Self-hosted media collection, recording, and distribution platform.**

[简体中文](README.zh-CN.md) · [Architecture](docs/architecture.md) · [Configuration](docs/configuration.md) · [Deployment](docs/deployment.md) · [Data directory](docs/data-directory.md) · [Data migration](docs/data-migration.md)

GotoBot manages native social discovery, recording, downloads, SQLite queues, delivery, receipts and the WebUI. Enable each source and destination through your own configuration.

| Feature | What it covers |
| --- | --- |
| Source monitoring | X, Instagram, YouTube, and configured LINK sources |
| Live recording | SHOWROOM and optional Streamlink recording |
| Telegram delivery | Route collected posts and recordings to configured chats and channels; manual resends of completed links re-download from source |
| Publishing and storage | Bilibili, AcFun, and configured OpenList or WebDAV workflows |
| Transfer priorities | Order downloads by source and uploads by destination |
| Instagram sessions | Coordinate multiple authorized accounts across discovery and downloads |
| WebUI | Manage source bindings, routing, and delivery status |

## Architecture

```mermaid
flowchart LR
    M["X, Instagram and YouTube"] -->|native discovery| G["GotoBot · Go core"]
    S["SHOWROOM and Streamlink"] -->|verified recordings| G
    L["Native Go collectors"] --> G
    W["WebUI"] --> G
    M <-->|discovery session| I["Shared Instagram session state"]
    G <-->|download session| I
    G --> Q["Task ledger and queue"]
    Q --> T["Telegram and configured destinations"]
    Q -->|retention and ownership checks| J["Janitor"]
    T --> R["Per-destination receipts"]
```

## Build and test locally

Use Go 1.26.11 or later, Python 3.11, and Node.js for WebUI checks. Run these commands from the repository root. The tests use fixtures and temporary state.

```sh
go -C apps/gotobot test -mod=readonly ./...
go -C apps/gotobot vet -mod=readonly ./...
out="$(mktemp -d)"
go -C apps/gotobot build -mod=readonly -trimpath -o "$out/gotobot" ./cmd/gotobot
go -C apps/gotobot build -mod=readonly -trimpath -o "$out/gotorelay-data" ./cmd/gotorelay-data
```

See [development](docs/development.md) for Python test dependencies, SQLite integration tests and cross-platform builds.

## Configure and run

1. Start with the [configuration examples](configs/examples/) and save your settings in private files.
2. Install gallery-dl, yt-dlp, Streamlink, FFmpeg and FFprobe as required by the enabled sources.
3. Assign one discovery owner per source. Read the [Instagram configuration](docs/configuration.md#instagram) before enabling the shared pool.
4. Launch the Go binary with `-config /path/to/private/config.yaml`. The API and WebUI default to loopback ports 8765 and 8766. Starting a configured instance activates its enabled integrations. For a portable layout set `GOTORELAY_DATA_DIR`; see the [data directory contract](docs/data-directory.md).
5. Follow the [deployment guide](docs/deployment.md) for single-owner migration, upgrades and rollback.

## Repository layout

| Path | Purpose |
| --- | --- |
| [apps/gotobot/](apps/gotobot/) | Go module, API, workers, and embedded WebUI |
| [services/monitor/](services/monitor/) | Optional credential tools, scoped media helpers and legacy protocol tests |
| [services/showroom/](services/showroom/) | Legacy recording and delivery contract fixtures |
| [services/streamlink/](services/streamlink/) | Legacy recorder compatibility tests |
| [configs/examples/](configs/examples/) | Configuration templates without credentials |
| [deploy/](deploy/) | Local staging tool and release checksums |
| [docs/](docs/) | Architecture, configuration, development, and operations |

## Contributing and licensing

See [Contributing](CONTRIBUTING.md), [Security](SECURITY.md), and the [changelog](CHANGELOG.md). GotoRelay uses the [GNU GPL v3](LICENSE). Third-party code retains its applicable notices, including the optional publisher credential CLI's [attribution](apps/gotobot/tools/publisher_auth/NOTICE.md).
