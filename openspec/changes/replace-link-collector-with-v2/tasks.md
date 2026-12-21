# Tasks

- [x] Verify `talk-vault-v2-0.1.0-source.zip` SHA-256 and extract exact Connect RPC / protobuf field definitions
- [x] Audit existing `melink`, `joylink`, `bootstrap`, and `config` entries in `tgbotnew`
- [x] Create isolated branch `feat/link-v2-client` and worktree `dev/worktrees/link-v2` from `master` (`4cf4fc99`)
- [ ] Implement zero-dependency protobuf wire codec & LINK 2.x messages (`v2_proto.go`)
- [ ] Implement tenant registry, auth profile, and stage-tagged errors (`v2_tenants.go`, `v2_errors.go`)
- [ ] Implement tenant-isolated session store, state machine, and single-flight refresh (`v2_session.go`)
- [ ] Implement media variant selector and redacted in-memory signed URLs (`v2_media.go`)
- [ ] Implement Connect RPC unary client with budget/pacing/idempotent retry (`v2_client.go`)
- [ ] Implement `V2Collector` (opaque cursor, empty-page continuation, duplicate-cursor guard, checkpoint/resume, baseline-no-backfill, read-only switch preview) (`v2_collector.go`)
- [ ] Wire `protocol_version` and `session_state_file` into `config.go` and `bootstrap.go` with isolation checks
- [ ] Port offline unit tests & add Go targeted regressions (`v2_test.go`, `bootstrap/link_isolation_test.go`)
- [ ] Run `go test -count=1`, `-race`, `go vet`, and `git diff --check`
- [ ] Commit locally on `feat/link-v2-client` (do not merge `master`, push, deploy, or touch VPS)
