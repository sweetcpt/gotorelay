# Deploy GotoRelay

Apply production changes from a verified commit and a build with a recorded SHA256. Keep runtime data, credentials, and Git metadata outside the release payload. The host's systemd units define the actual executable, working directory, configuration file, and service user.

## Unified data directory

Fresh installs place programs in `/opt/gotorelay` and runtime data in `/var/lib/gotorelay` with `GOTORELAY_DATA_DIR`. Existing `/opt/tg-bot-go` deployments are auto-detected and keep their historical paths until an explicit migration. Program upgrades replace binaries, selected Python files and release metadata while preserving the data root. See [the data directory contract](data-directory.md), [migration and recovery](data-migration.md), and the Docker volume example at [`deploy/docker/docker-compose.yml`](../deploy/docker/docker-compose.yml).

## Fresh-host installer preview

[`deploy/install.sh`](../deploy/install.sh) is a preview for a fresh Debian Linux amd64 host. From a source checkout and a staged release, run `sudo bash deploy/install.sh /path/to/staged-release`. It verifies the staged checksums, manifest/provenance and architecture, then prepares GotoBot, the MCP adapter, private configuration templates, a Python environment for optional helpers and a single GotoBot systemd unit. It stops before starting GotoBot so the operator can configure credentials and sources. Scoped X/Instagram media additionally needs bubblewrap plus the pinned optional packages in `monitor/requirements-scoped-media.txt`; FFmpeg/FFprobe remain required by enabled validation paths. SHOWROOM and Streamlink need separate setup. The script requires a clean install location and Python venv with pip access. If dependency installation fails, it preserves the partial files for inspection.

The installer is not an upgrade script. Validate it on a disposable Debian host before using it. Existing deployments use the coordinated upgrade procedure below; the local disposable-root rehearsal is described later in this document.

## Stage a release locally

From a clean checkout, build for Linux and stage only the committed runtime files. This command creates a local directory and never connects to a server.

```sh
out="$(mktemp -d)"
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go -C apps/gotobot build -mod=readonly -trimpath -o "$out/gotobot" ./cmd/gotobot
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go -C apps/gotobot build -mod=readonly -trimpath -o "$out/gotorelay-data" ./cmd/gotorelay-data
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go -C apps/mcp build -mod=readonly -trimpath -o "$out/gotorelay-mcp" ./cmd/gotorelay-mcp
python deploy/stage_release.py --gotobot-binary "$out/gotobot" --mcp-binary "$out/gotorelay-mcp" --data-binary "$out/gotorelay-data" --release-version vX.Y.Z --output "$out/release"
python deploy/verify_release.py "$out/release" --expected-commit "$(git rev-parse HEAD)"
```

| Component | Release payload |
| --- | --- |
| Go | Stage `go/gotobot` at the unit's current executable path. WebUI assets are embedded. |
| Data tool | Stage `go/gotorelay-data` for migration, verified backups, cross-path restore/rollback and lifecycle cleanup. It never touches data unless an explicit `--apply`/write command is used. |
| MCP adapter | Stage `go/gotorelay-mcp` as an immutable companion binary. Configure its local transport/auth separately; do not expose a loopback token service directly to the public network. |
| Optional helpers | Keep the shared People YAML and the credential and scoped-media helpers under the configured private paths. No Monitor service is installed. |
| SHOWROOM | Configure the native collector and recording owner after checking the old recorder and upload queue. See [handover](architecture.md#showroom-recording-and-delivery). |
| Streamlink | Use [native recording](architecture.md#native-streamlink-handover) after reconciling all pending legacy recordings. |

Repository directories `apps/` and `services/` are build inputs. Keep each unit's existing working directory, interpreter, and runtime data paths. Transfer only the files selected for the approved deployment, and preserve ownership and modes on the destination. `MANIFEST.json`, `PROVENANCE.json`, and `SHA256SUMS` bind the source/export commits and payload hashes. See [release security](release-security.md) for the independent-history export and publication gate.

## Offline deployment rehearsal

Preview a candidate against a local filesystem tree without changing it:

```sh
python deploy/rehearse_deploy.py --release "$out/release" --root /tmp/gotorelay-host-fixture
```

Actual rehearsal writes are only enabled for a disposable root containing `.gotorelay-disposable`:

```sh
touch /tmp/gotorelay-host-fixture/.gotorelay-disposable
python deploy/rehearse_deploy.py --release "$out/release" --root /tmp/gotorelay-host-fixture --execute-disposable
```

The offline test suite also injects a post-install failure and verifies that prior code is restored and newly introduced code is removed. This rehearsal deliberately does not run systemd or touch configuration/runtime state.

## Upgrade from the original TG Bot service

Use the existing `tgbot.service` for the first approved upgrade. Install `go/gotobot` at the executable pathname that the current unit expects. Keep the unit's service user, `/opt/tg-bot-go`, and its private configuration. New-install example paths under `/var/lib` are for fresh instances. Keep the current work directory, database and ledger, Redis instance and queue names, and Instagram manifest, state, and lock paths. This release accepts existing records and keeps the same API and producer identifiers, including the Monitor YAML section `tgbot`, the Streamlink key `tgbot_config_file`, the ledger field `managed_by_tgbot`, ownership value `tgbot`, and the Redis job type `tgbot:record:process`.

The maintenance tool installs `MANIFEST.json`, `PROVENANCE.json` and `COMMIT` beside the Go executable and includes them in code rollback. MCP verifies the four upgraded Monitor scripts in `/opt/idol-monitor` against that release manifest. The legacy Python environment and its dependency files remain managed separately.

After an approved migration to a unified volume, pass `--data-dir /var/lib/gotorelay` to `deploy/upgrade_maintenance.py`; its ledger precondition, configuration backup and maintenance backup directory then follow the new data root while program targets stay unchanged. Use `gotorelay-data backup` before the window and `gotorelay-data rollback` after reconciliation when data must be reverted; both merge the task ledger so an old snapshot cannot erase newer tasks or receipts.

Rename the service separately after the first upgrade is verified. Use the [future unit example](../deploy/systemd/gotobot.service) as a reference. Copy any effective drop-ins, user/group, environment, directory permissions, and start options from the existing unit. If changing the executable pathname, stage `gotobot` beside the existing binary and update the new unit's `ExecStart`. Audit reverse dependencies, timers, and restart scripts ahead of the cutover. Pause producers and let in-flight work settle, stop and disable the old unit, verify its process has exited, and then start the new unit. Verify health, queue and ledger continuity, and a single active core before re-enabling producers and enabling the new unit for boot. Keep the old unit and binary available for rollback.

## Release procedure

1. Record live unit names, process IDs, artifact hashes, ports, queue status, recorder activity, and upload timer ownership. Check disk and available memory before copying.
2. Build and test the candidate using [the development guide](development.md). Compare schemas with private configs in place. Validate changes without starting a second instance. Stage only the files listed in the release manifest.
3. Wait for a safe window. Account for queued and in-flight deliveries. Leave an actively writing recorder untouched. Back up the active binaries, Python files, unit files, and private configuration into a restricted directory. Make a consistent backup of persistent queues and journals as required for the change.
4. For a shared Instagram upgrade, pause new Monitor discoveries and wait for active work to finish. Stop the Monitor, then stop Go after its active work has settled. Install both candidates and their compatible private configuration. Verify both users can access the same private manifest and state, and that only Monitor owns discovery. Start Go, verify API readiness, then start the Monitor. If updating SHOWROOM code, pause the upload timer and confirm both the coordinator and any affected recorder have reached a safe stopping point. Keep the existing cookie files and persistent data. Activate the upload timer only once.
5. Verify live executable and script hashes, unit state, API health, and the WebUI login page. Check bounded logs and resource use. Confirm natural new items by task ID and per-target receipt. Keep uncertain sends in reconciliation and protect recordings until cleanup gates pass.
6. Record version, deployment time, hashes, health and delivery evidence, paths changed, and the backup location.

## Rollback

Restore the paired binaries, scripts, and compatible configuration, then restart affected services in the coordinated window. Merge current credentials into the restored configuration if a token has rotated. Preserve live queues, journals, Instagram pause state, and media. Restore persistent data only under a separate recovery procedure after reconciling work since the backup.

If the unit name changed, stop and disable `gotobot.service`, verify the process has exited, and restore the previous enablement and start state for `tgbot.service`. Check the existing API and WebUI before resuming producers. Reconcile pending and uncertain receipts by TaskID and let the existing ledger resume processing.

## Existing GotoRelay VPS maintenance upgrade

For the current `/opt/tg-bot-go/`, `/opt/idol-monitor/`, and SHOWROOM layout, use the extracted directory from a manually triggered GitHub Release. A normal source push does not deploy production. Verify the official archive SHA-256 against the GitHub asset digest and checksum file. Set APPROVED_SHA to the full independently reviewed release commit with passing CI and Security jobs. Use the reviewed maintenance tool outside the extracted tree. For an existing SQLite host, verify the previous archive against its published digest and tag, then extract it separately. Set PREVIOUS_SHA to that tag’s full commit. Verify PyYAML in the maintenance interpreter with `sudo python3 -B -c "import yaml"` before draining services (Debian package `python3-yaml`). The tool reads the Go configuration to check any manifest-bound Instagram state against startup evidence. Detached legacy pool state is backed up as found. Before draining services, save their active states in a new root-only file in /run. Use a fresh filename per window. Capture does not stop any service.

```sh
sudo python3 deploy/upgrade_maintenance.py --capture-window /run/gotorelay-window.json
```

After draining the services described below, run the read-only preflight:

```sh
sudo python3 deploy/upgrade_maintenance.py /path/to/release --sqlite-runtime --previous-release /path/to/previous-release --previous-commit "$PREVIOUS_SHA" --expected-commit "$APPROVED_SHA" --window /run/gotorelay-window.json
```

Schedule a maintenance window. Stop `idol-monitor.service` after its current scan finishes. Pause `showroom-upload.timer`, then wait for `showroom-upload.service` to finish. Leave an active recorder alone until its recording is safely complete. Confirm `streamlink-recorder.service` is inactive. The script refuses to switch while any of these units are active. It checks that the Go process and on-disk executable both match the reviewed baseline, and rejects pending, running or waiting work. Stop the MCP adapter too. A blocked row requires partial_uncertain, an uncertain delivery on the same task and no outstanding lease. Active cleanup claims or replay sends block the window. Existing uncertain receipts are preserved and never retried.

The maintenance tool supports two distinct runtime paths. The legacy path checks a JSON ledger. For an already migrated installation, use `--sqlite-runtime`: it requires the reviewed production binaries, a readable SQLite database with a passing `integrity_check`, no active recording sessions, and no unsettled queue or delivery work. Blocked historical rows, including `partial_uncertain` deliveries, remain untouched and are preserved as evidence. This path upgrades code only; it never migrates the database or retries deliveries.

```sh
sudo python3 deploy/upgrade_maintenance.py /path/to/release --sqlite-runtime --previous-release /path/to/previous-release --previous-commit "$PREVIOUS_SHA" --expected-commit "$APPROVED_SHA" --window /run/gotorelay-window.json --apply
```

For a JSON-ledger installation, the script copies the ledger into a restricted directory under `/opt/tg-bot-go/backups/`. For an existing SQLite runtime, before stopping Go, it uses SQLite's online backup API to create a consistent database backup and records the task, queue, receipt, recording, schema, and content snapshots. In both modes it records hashes of private configuration and account files without copying their contents, stops Go, confirms runtime state did not change, switches program files atomically, and checks `/health`. SQLite runtime rollback restores code only: it verifies schema compatibility and keeps the newest database and receipts in place. A failed backup or a changed snapshot aborts before stopping Go. If the database changes during shutdown or has unsettled work, the tool stops before switching files. Keep producers quiesced until verification. The window file binds restoration to the boot and original executable. After a verified switch or automatic code rollback the tool resumes captured services and the timer last. It never starts the one-shot uploader. Without a window file, producers remain offline for manual restoration.

Check the new process digest and review task, artifact, delivery and recording evidence. Startup may refresh collector state, replay cache metadata, replay cache and Telegram peers. These tables still participate in the shutdown fingerprint. Other business rows must match on startup, including timestamps and artifact IDs. A mismatch requires review. Check legacy source hashes against staged and projected counts. Independently check any custom source paths outside the standard state directory. Preserve the current database, WAL, files and receipt evidence on failure. The printed backup path is the recovery point.

If health validation fails, the script stops Go, verifies the ledger has not changed, restores the old program files, and starts the old version. If tasks or receipts changed, it retains the backup and stops for operator review. To restore a named backup during another maintenance window, capture a fresh window using the currently running binary, stop producers as above and run:

```sh
sudo python3 deploy/upgrade_maintenance.py --rollback /opt/tg-bot-go/backups/gotorelay-<timestamp-id> --sqlite-runtime --window /run/gotorelay-window.json --apply
```

This procedure has isolated fake-host tests. Do not proceed if a recorder or upload is active, the SQLite snapshot has unsettled external work, the live binary hash changed, or the current baseline cannot be confirmed. The first upgrade still relies on the operator to stop the old Monitor, which has no built-in global pause handshake.
