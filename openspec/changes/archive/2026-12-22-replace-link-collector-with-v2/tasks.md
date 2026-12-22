# Tasks

- [x] Verify `talk-vault-v2-0.1.0-source.zip` SHA-256 and extract exact Connect RPC / protobuf field definitions
- [x] Audit existing `melink`, `joylink`, `bootstrap`, and `config` entries in `tgbotnew`
- [x] Create isolated branch `feat/link-v2-client` and worktree `dev/worktrees/link-v2` from `master` (`4cf4fc99`)
- [x] Implement zero-dependency protobuf wire codec & LINK 2.x messages (`v2_proto.go`)
- [x] Implement tenant registry, auth profile, and stage-tagged errors (`v2_tenants.go`, `v2_errors.go`)
- [x] Implement tenant-isolated session store, state machine, and single-flight refresh (`v2_session.go`)
- [x] Implement media variant selector and redacted in-memory signed URLs (`v2_media.go`)
- [x] Implement Connect RPC unary client with budget/pacing/idempotent retry (`v2_client.go`)
- [x] Implement `V2Collector` (opaque cursor, empty-page continuation, duplicate-cursor guard, checkpoint/resume, baseline-no-backfill, read-only switch preview) (`v2_collector.go`)
- [x] Wire `protocol_version` and `session_state_file` into `config.go` and `bootstrap.go` with isolation checks
- [x] Finish Go targeted regressions: offline `v2_test.go` plus `TestBuildLINKV2AndIsolationViaBootstrap` in `bootstrap/link_isolation_test.go` (verifying explicit `v2` builds `*melink.V2SourceCollector`, separate `session_state_file` isolation, and legacy `v1` default path).
- [x] Run `go test -count=1`, `-race`, `go vet`, and `git diff --check` for the current LINK implementation (local Agent report: passed for melink, bootstrap, config). Rerun when the missing regression is added.
- [x] Commit locally on `feat/link-v2-client`: `8776e653` and `706bb509` are already in local `master`. This does not attest to remote CI, VPS deployment, or real tenant acceptance.

## Closeout status

2026-12-22 06:59 (UTC+08): local closeout complete (13/13 tasks checked). Offline tests passed for `bootstrap`, `melink`, and `config`, plus `git diff --check`. Publishing, VPS deployment, online cutover, and real tenant acceptance are NOT marked complete.
