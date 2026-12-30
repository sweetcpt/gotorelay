# Release security and provenance

GotoRelay has two different Git histories: the internal development repository and an independent public release repository. The internal history is never a publication source because older internal history may contain credentials or private runtime evidence. Publishing uses an allowlisted snapshot with a new root commit.

## Local source export

Run the export only from a clean, reviewed internal commit:

```sh
python deploy/export_public.py --output /tmp/gotorelay-public
python deploy/preflight_public.py /tmp/gotorelay-public
```

`export_public.py` copies only the explicit `PUBLIC_PATHS` allowlist and creates a fresh repository with one root commit. It writes `RELEASE_SOURCE.json` containing the internal source commit. It does not copy internal refs, tags, stashes, remotes, `_archive`, `_backup`, `artifacts`, worktrees, runtime state, ledgers, logs, media, private configuration or credentials.

Before any real publication, run the pinned gitleaks check against the exported repository and require it to pass. CI uses gitleaks `v8.30.1`. Also review the exact exported tree, `LICENSE`, third-party dependency licenses, and the current credential-rotation gate. A successful local export does not prove that an old leaked credential was revoked.

## Release candidate provenance

The independent release repository maintains its own history. Update it from the reviewed allowlisted snapshot without importing internal commits or refs. After the approved change is merged to its master, manually dispatch the release-candidate workflow on that branch. The workflow checks that the checkout equals GitHub's triggering commit, scans its reachable history and builds both binaries from that same commit; it does not create another export commit inside CI. The stage command rejects dirty worktrees, binaries whose Go build metadata does not match the current commit, non-Linux/non-amd64 binaries, and missing allowlisted runtime files.

```sh
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go -C apps/gotobot build -mod=readonly -trimpath -o /tmp/gotobot ./cmd/gotobot
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go -C apps/mcp build -mod=readonly -trimpath -o /tmp/gotorelay-mcp ./cmd/gotorelay-mcp
python deploy/stage_release.py --gotobot-binary /tmp/gotobot --mcp-binary /tmp/gotorelay-mcp --release-version vX.Y.Z --output /tmp/gotorelay-release
python deploy/verify_release.py /tmp/gotorelay-release --expected-commit "$(git rev-parse HEAD)"
```

The release contains `COMMIT`, `MANIFEST.json`, `PROVENANCE.json`, and `SHA256SUMS`. `PROVENANCE.json` records the internal source commit, public export commit, manifest hash, and both binary hashes. Its `independent_source` field records the source marker; `publishable` stays false because a build cannot authenticate or authorize itself. Publication eligibility must be established separately from GitHub run metadata, approved checksums and owner authorization. Every payload file is in `SHA256SUMS`; extra files, missing files, symlinks and modified bytes fail verification. Private configuration and runtime data are excluded.

## Deployment boundary

The repository provides a local deployment rehearsal, not an unattended production deployer:

```sh
python deploy/rehearse_deploy.py --release /tmp/gotorelay-release --root /tmp/host-root
```

Execution is accepted only inside a root containing `.gotorelay-disposable`. The rehearsal backs up and atomically replaces code files, verifies installed hashes, and can inject a post-install failure to prove code-only rollback. It never runs `systemctl`, edits a real host, migrates state, or overwrites configuration, ledgers, receipts, media, cookies, or Redis data.

Production deployment still requires a fresh read-only host preflight: confirm actual unit names, users, paths, ports, current hashes, disk, queue and recorder/upload activity, single-owner state, persistent data paths, config/schema compatibility and the safe window. Download the immutable CI artifact, verify its checksums and provenance, make a restricted backup, coordinate service stop/start, then verify health plus read-only MCP version/diagnostic queries and real task receipts. Preserve current receipts and uncertain outcomes on rollback.

The current workflow only builds and uploads a short-lived candidate. It does not create a formal GitHub Release, provide an independently authenticated artifact signature, SSH to a host, or restart production. Before use, independently verify the repository, successful workflow run, run commit, artifact ID and digest through GitHub, compare the archive SHA-256 with the separately approved value, and verify the extracted manifest and binary hashes. Checksums bundled alongside an archive alone are not independent provenance. Private repository attestation and deployment approval features depend on the account plan; do not assume they are available. A separately reviewed release and deployment procedure is required before production.
