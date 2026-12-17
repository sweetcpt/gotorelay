# Architecture

[The project diagram](../README.md#architecture) shows how sources, services, and destinations connect.

| Boundary | Entry and ownership |
| --- | --- |
| Go control plane | [cmd/gotobot](../apps/gotobot/cmd/gotobot/) loads YAML and coordinates workers. [The server package](../apps/gotobot/internal/server/) binds and drains the producer API (8765), WebUI (8766), and optional MCP (8767). All three use the SQLite task ledger. The UI is embedded from [internal/server/ops/web](../apps/gotobot/internal/server/ops/web/). |
| Source discovery | [Native collectors](../apps/gotobot/internal/collector/) check account ownership and canonical People bindings before discovery. |
| Instagram | [The Monitor pool](../services/monitor/instagram_pool.py) serializes discovery and Go downloads. Both processes must use the same on-host manifest and state file. |
| Delivery | [The ledger](../apps/gotobot/internal/scheduler/tasks/) tracks stable tasks and per-destination states. [The queue](../apps/gotobot/internal/scheduler/taskqueue/) dispatches eligible work from SQLite in the main program. Legacy Asynq installations export queue evidence using the pre-cutover binary before offline migration. The new Go binaries do not load the Redis and Asynq modules. The new data tool can verify legacy queue evidence offline. |
| SHOWROOM | [Live detection](../apps/gotobot/internal/collector/showroom/) starts a supervised Streamlink process. The SQLite worker verifies each target and the janitor checks ownership and retention. |
| Streamlink | [The native scheduler](../apps/gotobot/cmd/gotobot/streamlink_runtime.go) runs the managed recorder when `streamlink_recording_owner: go` is enabled. |
| Migration preflight | [The offline command](../apps/gotobot/cmd/migration-preflight/) derives account/stream inventory from authorized Go and Monitor config copies, People bindings, state copies, Archive and task ledger. It reports anonymized per-account blockers and a separate Monitor-retirement gate; it never switches owners or imports state. |

Discovery and delivery are separate transactions. A stable source identity such as `site/account/content_id` supports deduplication. Queue acceptance returns a task ID. A destination receipt establishes delivery. An uncertain send requires reconciliation before a retry, and cleanup waits for the required receipts and ownership checks.

The Go recording API stores a frozen multi-target route and exposes claim, heartbeat and completion operations for recording deliveries; it does not itself contact OpenList, Bilibili or Telegram. SHOWROOM's Go OpenList handoff and Go Bilibili handoff are separate, deliberately single-target routes. Native Streamlink submits a single SQLite task with a frozen destination set. Its recording journal tracks both the original TS and optional MP4. Only the selected delivery file is sent.

WebUI assets stay with the Go module because Go embeds them into the binary. Component tests live beside the source they validate. The legacy Monitor seen-journal converter lives in `apps/gotobot/cmd/collector-migrate`; it proposes seeds for X/Instagram/YouTube history copies and does not import them. The batch readiness checker lives in `apps/gotobot/cmd/migration-preflight`; its file mode reads the native raw formats from private copy directories and uses the existing TikTok SQLite exporter instead of requiring a manually normalized account manifest. See the [migration operations guide](data-migration.md) before preparing private copies. See the [deployment guide](deployment.md) for how source paths map to host paths.

## SQLite runtime validation

The Linux amd64 executable was built with CGO disabled and started in a WSL network namespace with loopback only. The initialized database held 100,000 delivered tasks with completed queue state and 100,000 collector archive entries. Task timestamps spanned the previous 28 hours, inside the configured retention window.

The process served its loopback health endpoint for 36 seconds, spanning a 30-second collection reconciliation cycle. Linux VmHWM peaked at 60,460 KiB. Both tables retained all 100,000 rows after shutdown, and the state directory contained no JSON task ledger. This fixture measured startup and periodic reconciliation on an initialized schema.


The localhost acceptance suite exercised the SQLite collector, queue and worker on Linux. The first discovery pass produced no delivery, verified and uncertain OpenList receipts followed separate paths, and the uncertain state survived database reopen. Explicit reconciliation cleared that state. The cleanup test removed verified managed media and retained media with an uncertain target.

The opt-in Telegram fixture generated a 2,156,599,212-byte recording, split it into four files with FFmpeg and streamed 2,156,599,468 bytes through gotd's part uploader. Simulating a lost publishing receipt produced one uncertain outcome after one publish attempt. The source SHA-256 stayed unchanged. An unrestricted run sampled test and child RSS at 119,592 KiB. A separate run in a cgroup v2 with a 650,000,000-byte limit and swap disabled sampled RSS at 109,876 KiB. The kernel reported 649,998,336 bytes at peak, including charged file cache, with memory-limit reclaim and zero OOM events. The fixture finished and preserved the source SHA-256. A full-host peak under the target service mix remains unverified.

### Offline whole-machine benchmark (2.5)

Build from the repository root and run in a disposable Linux amd64 VM with FFmpeg, ffprobe, Bash, coreutils, grep, awk, util-linux, permission to create a network namespace and at least 5 GiB free under /var/tmp. Use a fresh private output directory and a trusted build.

```sh
out=$(mktemp -d)
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go -C apps/gotobot test -mod=readonly -c -o "$out/telegram.test" ./internal/delivery/telegram
bash tools/benchmark_segmented_upload.sh "$out/telegram.test"
```

The sampler reads Linux MemTotal minus MemAvailable every approximately 20 ms including the baseline, without subtracting idle usage. Exit 3 indicates a peak above 650,000,000 bytes. VmHWM covers the test process alone. Shorter spikes can escape sampling. The test drives the gotd uploader with an offline transport that loses the final response. It checks uncertain classification and source integrity without contacting Telegram.

| Environment | Baseline bytes | Peak bytes | Samples | Test seconds | Exit |
| --- | ---: | ---: | ---: | ---: | ---: |
| Shared WSL | 561827840 | 710410240 | 368 | 8.18 | 3 |
| KVM boot 1 | 126148608 | 287764480 | 537 | 12.73 | 0 |
| KVM boot 2 | 122740736 | 290926592 | 443 | 9.87 | 0 |

Both isolated boots used QEMU 10.0.13 with KVM, 2 vCPUs, 2048 MiB RAM, no NIC or swap, Debian 6.12.117 cloud kernel and an 8 GiB virtio ext4 disk. A minimal BusyBox init mounted the disk and launched the script in a chroot. Only this workload and its supporting tools ran inside the guest. The two guest runs meet the offline scenario threshold. The shared WSL result demonstrates why other services must be included when assessing deployment headroom.

## SQLite cutover and rollback

Run the offline migration on a private copy of the stopped runtime and keep its restricted backup. Check source fingerprints and projection counts, confirm old task and recorder owners are stopped, and reconcile external outcomes before enabling the applicable replacement owners. Verify each uncertain outcome using its target's receipt or an explicit reconciliation.

If startup fails before the new owner accepts work, keep the database and migration evidence and restore the previous binary and its matching configuration. After SQLite has accepted tasks or written receipts, stop the new owner, preserve the current database with its WAL (or a verified SQLite snapshot), and compare new task identities, receipts and recording sessions with the old owner's state. A previous binary may resume only after its state represents those changes without republishing unresolved work. If that representation has not been verified, keep dispatch paused and repair forward with a SQLite-compatible build. Production owner changes and host-level memory measurements require a separate authorized cutover.

## Native Streamlink handover

Keep the default external owner until the prior process and its children have exited. Reconcile pending deliveries and verify the private state file before switching. Configure an absolute `streamlink_config_file`, the existing profile directory, `temp_dir`, `streamlink_path`, `ffmpeg_path` and `streamlink_recording_owner: go`. The Go process locks the resolved configuration stem with the legacy .lock suffix. It checks both the configured state file and dashboard status override. Corrupt journals, active jobs or pending handoffs prevent takeover. Keep the prior journal intact for review.

The dashboard reloads enabled targets, polling interval and concurrency from the existing JSON configuration. Native recordings use private directories under `temp_dir`. The default retains files. Opting into deletion at capture still requires verified receipts, fingerprints, ownership, reference checks and retention expiry. Investigate interrupted sessions before resuming a source. To reverse a cutover, stop the native owner, preserve the SQLite database and WAL, reconcile every newer task and completed revision before enabling another owner. Never replay uncertain deliveries.

## Showroom recording and delivery

Use a native Showroom source with a status endpoint, room identity, target URL and a matching delivery rule. Enable `showroom_recording_owner: go` only after retiring external capture and reconciling its private backlog. Remove the legacy Showroom configuration reference. Set `GOTORELAY_SHOWROOM_DIR` to the old uploader's actual directory if it differs from the unified data directory's showroom subdirectory. Without either directory setting the Linux legacy default is /opt/showroom-recorder/config. The Go process holds .upload_lock for its lifetime. This excludes the old uploader, but cannot stop an independently configured recorder. Keep its service disabled during the native ownership window.

The native route uses the SQLite dispatcher and per-target worker. The worker compares each delivery input against the capture SHA-256 and size before every target. A mismatch quarantines the artifacts and preserves completed receipts. Only the janitor can remove managed files after retention and receipt checks.

Offline checks from apps/gotobot include `go test ./cmd/gotobot -run 'ShowroomNativePipeline|NativeStreamlink|Recording' -count=1`. The Showroom test uses a loopback status endpoint, a capture fixture and two local delivery probes with real routing, SQLite, queue, worker and janitor. Linux media tests exercise actual process-group cancellation. The FFmpeg test generates and remuxes local video. These tests do not contact a live room, publish media or measure production memory.

## Native discovery handover

The binary uses `collector_sources` and the existing People/Binding YAML. Keep the YAML available after retiring the Monitor daemon. Match the source registry identity to the configured account and profile. Transfer X and YouTube Live ownership through the platform's `native_owner_account_ids`. YouTube RSS and Live have distinct cursors. Live requires an explicit target URL and `monitor_live`. ME LINK and JOY LINK share the protocol implementation and use separate identities. Manual LINK history remains available for replay-only schedules.

Instagram defaults to Stories. Add `feed_reels` to `instagram_streams` only for explicitly assigned accounts. The shared YAML must prove Stories ownership via `native_owner_account_ids` and Feed/Reels ownership via `native_owner_feed_reels_account_ids` for each selected stream. Drain prior discovery jobs before changing owner. The native schedule uses a single account lock and independent stream baselines. A rate limit or challenge pauses the shared pool across restarts. Review outstanding children and external effects before explicitly advancing the generation. A manifest edit alone cannot resume collection. The optional Python pool helper supports credential administration only. Without it, those admin operations fail closed.

The cross-platform test `TestNativeInstagramDiscoveryAcrossRestart` builds an offline Go fixture with the local toolchain and runs the production bootstrap and SQLite pool against a local CLI fixture over three database opens. It checks default Stories, explicit Feed/Reels onboarding and no duplicate discovery on restart. The fixture uses no live credentials. The collector and ops suites separately cover X, YouTube RSS/Live, LINK cursors, owner conflicts, pause persistence and explicit generation recovery.
