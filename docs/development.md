# Develop and test locally

From the repository root, set up one Python 3.11 environment for offline tests. Use `.venv\\Scripts\\Activate.ps1` to activate it in PowerShell.

```sh
python -m venv .venv
. .venv/bin/activate
python -m pip install -r services/monitor/requirements.txt -r services/showroom/requirements.txt
python -m pip check
```

Run the Go test suite with the Python adapter enabled, then run the component tests.
For quick targeted checks before running `./...`, run `go -C apps/gotobot test -mod=readonly ./internal/server/ops ./internal/scheduler/tasks ./internal/delivery/qqlink -count=1` (or `-run TestDashboard`).
In PowerShell, set the adapter with `$env:TGBOT_TEST_PYTHON = (Get-Command python).Source`.

```sh
export TGBOT_TEST_PYTHON="$(python -c 'import sys; print(sys.executable)')"
go -C apps/gotobot test -mod=readonly ./... -count=1
go -C apps/gotobot vet -mod=readonly ./...
python -B tools/run_python_tests.py tools
python -B tools/run_python_tests.py services/monitor
python -B tools/run_python_tests.py services/showroom
python -B tools/run_python_tests.py services/streamlink
(cd services/showroom && PYTHONPATH=.:upstream python -B -c 'import legacy_upload_fixture')
```

The SHOWROOM coordinator requires Linux file locking at runtime. Its Windows unit tests supply an isolated lock fixture.

The SQLite integration suite uses temporary databases and local HTTP fixtures.

```sh
uv run --no-project python -B tools/run_acceptance.py --suite sqlite
```

Build Linux and Windows artifacts into a private directory:

```sh
out="$(mktemp -d)"
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go -C apps/gotobot build -mod=readonly -trimpath -o "$out/gotobot-linux-amd64" ./cmd/gotobot
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go -C apps/gotobot build -mod=readonly -trimpath -o "$out/gotobot-windows-amd64.exe" ./cmd/gotobot
sha256sum "$out/"*
```

## One main checkout

Keep one checkout on the default branch (`master`). The published repository
contains source, configuration examples, documentation, tests, and workflows.
Use `dev/worktrees/<task>` for manual parallel checkouts; leave client-managed
worktrees where their client created them. Put local build output and test
evidence in `artifacts/`, and local history in `_archive/`. These are not
part of the published source tree. Keep backups, private runtime data, and
credentials out of commits. The main checkout must not be used as an archive.

Before integrating a change, fetch the expected GitHub remote and fast-forward
the clean main branch to its latest commit. If the histories diverged, review
the difference rather than force-pushing or merging unrelated histories.
Stage explicit paths and review the staged diff before committing. Use
`git worktree list` to distinguish checkouts from old exports. Do not delete
an old checkout merely because it looks clean: first verify its changes are
integrated and follow the repository's worktree cleanup procedure.

## WebUI browser checks

The same real Dashboard JavaScript and CSS are served by a disposable local
mock server for desktop (1280px) and mobile (390px). Run from the repository root
using Python 3.11, Node.js 24, and matching Playwright versions:

```sh
python -m pip install playwright==1.60.0
python -m playwright install chromium
# On a fresh Ubuntu runner use: python -m playwright install --with-deps chromium
ui_deps="$(mktemp -d)"
npm install --prefix "$ui_deps" --no-save --package-lock=false --ignore-scripts playwright@1.60.0
PLAYWRIGHT_MODULE="$ui_deps/node_modules/playwright" python -B apps/gotobot/tools/smoke_delivery_platform_ui.py --all
# Remove the dedicated ui_deps directory after testing.
```

PowerShell equivalent (the browser command uses installed Edge on Windows if
available, otherwise Playwright Chromium; `TGBOT_BROWSER_EXECUTABLE` explicitly
selects a locally installed browser):

```powershell
$uiDeps = Join-Path $env:TEMP ("gotorelay-playwright-" + [guid]::NewGuid())
python -m pip install playwright==1.60.0
python -m playwright install chromium
npm.cmd install --prefix "$uiDeps" --no-save --package-lock=false --ignore-scripts playwright@1.60.0
$env:PLAYWRIGHT_MODULE = Join-Path $uiDeps "node_modules/playwright"
python -B apps/gotobot/tools/smoke_delivery_platform_ui.py --all
# Remove the dedicated uiDeps directory and environment override after testing.
```

Without `--all`, only the Python delivery-platform smoke runs (no Node
dependency). The full entrypoint also runs collector status, delivery/source
binding, and Telegram target browser checks; any failed child exits nonzero.
Screenshot fixtures are temporary and cleaned up automatically. It does not
start GotoBot, load a real config, use real credentials, or prove external
delivery. Do not point the individual scripts at a running instance.

## Writing tests and choosing validation

Follow the short policy in [AGENTS.md](../AGENTS.md). Start with the observable
acceptance condition and the smallest representative fixture. For a bug, run a
test against the unfixed behavior and confirm that the expected assertion (not
an import/build/environment error) fails. Record the red command, exit code and
cause. Fix the root cause, rerun the same test, then select regression coverage.
For refactors, keep behavior unchanged and run existing regression tests.

The implementing Agent owns this loop: derive acceptance criteria from the
Goal, inspect nearby tests, add the smallest tests that distinguish correct
behavior from the bug, implement, run, diagnose, fix, and verify. Do not wait
for the user to approve each ordinary test or fix. Reuse existing fixtures
and assert durable state and observable effects, including the absence of
unintended writes or repeated delivery. Cover only the boundaries affected by
the change; do not add tests merely to inflate counts, mandatory Hooks, or
independent review for every small task.

| Change | Fast iteration | Final validation for affected scope |
| --- | --- | --- |
| Docs only | Check links and diff | `git diff --check` |
| Go behavior | `go -C apps/gotobot test -mod=readonly ./internal/scheduler/tasks -run TestName -count=1` (choose actual package/test) | Affected packages, full Go suite and vet for cross-package changes |
| Python service | `cd services/monitor; python -B -m unittest test_monitor_safety.TestClass.test_method` (use actual name) | Run the component root via `tools/run_python_tests.py`; check dependent services when contracts change |
| WebUI / HTTP contract | Targeted Go HTTP tests and Python browser smoke | Full browser entrypoint plus affected Go API/ops tests |
| Queue, ledger, delivery or concurrency | Fault-injection and targeted regression | Full relevant Go tests, SQLite integration where affected, targeted race detector |
| CI / test harness | Runner regression and workflow syntax/logic | Execute the changed CI entrypoints locally; hosted runner evidence after authorized integration |

### Go

- Put tests in adjacent `*_test.go` files using `testing`. Use a named
  table and `t.Run` for cases sharing a setup: valid, empty, invalid, boundary,
  repeated and conflict cases as appropriate. Include inputs and got/want in
  failure messages; assert actual effects as well as returned errors.
- Use `t.TempDir()`, `t.Cleanup()` and `httptest` for independent filesystem,
  process and HTTP fixtures. Inject failures at real boundaries (persistence,
  HTTP, queue dispatch) rather than mocking the logic under test. Reopen
  persisted state to verify restart behavior. Use explicit synchronization
  channels/barriers for concurrency; bounded waits rather than fixed sleeps.
  Only use `t.Parallel()` when no global environment, working directory,
  mutable fixture or shared port can conflict.
- Repository examples: [atomic ledger save](../apps/gotobot/internal/scheduler/tasks/ledger_atomic_test.go),
  [rollback on persistence failure](../apps/gotobot/internal/scheduler/tasks/ledger_rollback_test.go),
  [idempotent concurrent reservation](../apps/gotobot/internal/scheduler/tasks/legacy_forward_idempotency_test.go),
  [concurrent cancel/retry](../apps/gotobot/internal/scheduler/tasks/cancel_ledger_test.go),
  [persist-before-enqueue](../apps/gotobot/internal/scheduler/taskqueue/dispatcher_test.go).

### Python

- Use the existing `unittest.TestCase` framework. Place importable test modules
  named `test_*.py` or `*_test.py` directly in each component root. The shared
  runner deduplicates matching names, runs all tests in the component working
  directory, fails on import errors, empty modules/suites or failed assertions,
  and does not recurse into vendored upstream packages or production scripts.
  A new test root/component must be explicitly added to CI and this document;
  do not hide tests in subdirectories that this runner does not scan.
- Use `setUp`, `addCleanup`, `TemporaryDirectory`, and context-managed
  `mock.patch`/fixtures. Patch the object at its use site and keep parsing,
  durable state transitions and receipt validation real. Test call counts,
  wrong/missing receipts, timeouts, error-body redaction, retained media,
  restart/retry and cleanup failures; use fake credentials and bounded network
  stubs. Do not start polling or uploads at import time.
- See [Instagram pool safety](../services/monitor/test_instagram_pool.py),
  [SHOWROOM delivery and recovery](../services/showroom/fullchain_showroom_p0_test.py),
  [AcFun upload recovery](../services/showroom/test_acfun_upload_recovery.py),
  [Streamlink durable receipt](../services/streamlink/test_delivery_integrity.py),
  and [runner regressions](../tools/test_run_python_tests.py).

### Test resource lifecycle

Each test or test invocation owns its fixtures and cleanup. Register cleanup
immediately after allocating a resource, not only at the successful end of a
test. Use a uniquely created temporary directory outside the checkout, isolate
temporary environment variables for child processes, and restore them afterward.
Use Go `t.Cleanup` and `t.TempDir`, Python context managers / `addCleanup`,
and browser/context `finally` blocks. Keep databases disposable and
loopback-only, allocate independent ports, retain handles to processes started
by the test, stop them and wait for exit before removing their data directories.
Bound waits and arrange cleanup on failure, timeout and ordinary interruption
where the runner supports it. Do not terminate processes by executable name
or sweep shared temporary directories, caches or Worktrees.

When changing a test runner or cleanup behavior, add a regression for the
failure path as well as success: create a known fixture, trigger the failure,
verify the failing exit is preserved and the owned resource is gone; where
appropriate also verify an unrelated sentinel remains. Keep sanitized failure
evidence outside the checkout; do not retain private configs or raw credentials.
Hard process termination or power loss may bypass cleanup: report any known
owned leftovers for targeted cleanup, never infer ownership from a filename
prefix alone. This lifecycle applies to test resources, not production media
retention or business backups.

### Worktree lifecycle and cleanup

Manual worktrees live in `dev/worktrees/<task>`; client-managed
worktrees stay in their own official directories. Audit and reclaim them with
the repository tool:

```powershell
python -B tools/worktree_governance.py status
python -B tools/worktree_governance.py plan --json
python -B tools/worktree_governance.py apply --manifest <plan.json> --yes
python -B tools/worktree_governance.py restore --manifest <plan.json>
python -B tools/worktree_governance.py verify
```

`status` and `plan` never modify anything. A worktree is only eligible when it
is clean, unlocked, idle beyond the window, free of non-cache ignored content,
and its branch is merged into `master`; unmerged branches need
`--include-unmerged` and owner confirmation. Uncommitted changes, untracked
files, `.codex-live-work/` handoffs, artifacts, cookies, databases and local
state always block reclamation. Before every removal `apply` re-reads the live
Git state and refuses if HEAD, branch, `git worktree lock` or the real
`index.lock` (resolved through `git rev-parse --git-path`) changed since the
plan. If running processes cannot be enumerated, the whole apply is refused —
an unknown process state is never treated as "no process". Removal never
deletes the branch ref: the manifest records path, branch and HEAD, and
`restore` recreates the checkout. Repeated `apply` keeps the original removal
record instead of overwriting recovery history. The tool has no force switch.

Sanitized build and test evidence belongs in `artifacts/`; manifests
and history belong in `_archive/`. Do not add new content to the legacy
in-repo `artifacts/`, `output/` or `.testdeps/` directories.

### Browser / WebUI

Use role/name, label, or stable explicit IDs when a role/label cannot uniquely
identify a control. Test user-observable flows and state: select a source without
writing a global binding, show conflicts without saving a rule, retry partial
save without rewriting the existing binding, reload and verify consistency,
show unknown/partial delivery instead of success, and verify desktop/mobile
layout. Use isolated contexts and explicit API fixtures with unexpected writes
rejected. Wait for the observable notice/state or locator, not fixed sleep;
check page errors and negative cases as well as successful navigation.
See [delivery platform](../apps/gotobot/tools/smoke_delivery_platform_ui.py),
[collector evidence](../apps/gotobot/tools/smoke_collector_integrity_ui.cjs),
[source binding](../apps/gotobot/tools/smoke_delivery_source_binding_ui.cjs),
and [Telegram target](../apps/gotobot/tools/smoke_telegram_target_ui.mjs).

### Integration and security

- Run the SQLite suite for changes to the persistent queue, ledger, or worker. It
  covers the queue and store packages alongside the end-to-end pipeline.
- For a ledger/queue/worker change, verify persistence before dispatch, unique
  source/task identity, restart replay, stale generation rejection, retries
  without duplicated external effects, partial/uncertain receipts, and file
  ownership plus complete required receipts before cleanup. Simulated network
  or HTTP 200 only proves the tested contract, not a real delivery.
- For MCP/OAuth integration, test protocol method/input validation, scope and
  role denial, read vs write authorization, approval expiry/replay, PKCE/state
  and redirect validation where applicable, missing/expired/revoked credentials,
  concurrent/repeated actions, and sanitized errors. Use synthetic tokens,
  isolated state and fake provider/loopback HTTP servers. Add the relevant
  tests to the integrated branch's CI: untagged Go tests under the existing
  module are included by `./...`; separately rooted modules, tagged suites or
  external dependencies need explicit job/step coverage and failing-path
  verification. Do not mark a separate MCP branch or real provider flow as
  validated before it is integrated and actually exercised.

### Race, flaky tests and performance

Linux CI runs a separate, bounded race-detector job for the ledger, queue and
worker. For relevant changes on a supported development environment with CGO
and a C compiler, run:

```sh
CGO_ENABLED=1 go -C apps/gotobot test -race -mod=readonly ./internal/scheduler/tasks ./internal/scheduler/taskqueue ./internal/scheduler/worker -count=1
```

The detector only checks paths that actually execute. Investigate failures
using stacks and a targeted reproduction; for new or suspected unstable tests,
repeat the affected test at least five times when practical (e.g. Go
`-count=5`, or repeat the browser/component command). Preserve the original
failure; do not use retries or skips to hide an intermittent defect. Expand
race and SQLite coverage according to the changed concurrency boundary.

Performance and memory tests are separate, opt-in checks when the change
affects resource use. Use a fixed isolated workload, compare with the same
baseline/environment and record time, allocation or peak memory evidence
(e.g. Go `test -run '^$' -bench <name> -benchmem -count=5`). Do not set
unfounded coverage thresholds or run resource stress against production.

## CI and completion evidence

The unified runner [tools/run_acceptance.py](../tools/run_acceptance.py) covers Go, race, Python, SQLite, end-to-end pipeline, WebUI Playwright, MCP, Docker, Linux amd64 release and rollback, and security hygiene:

```sh
python -B tools/run_acceptance.py --list
python -B tools/run_acceptance.py --suite go --suite python --suite pipeline --suite release --suite security
```

On a Linux host with an isolated Docker Engine, run `python -B tools/run_acceptance.py --suite docker`. The suite builds the repository Dockerfile, verifies HTTP health inside a loopback-only container namespace, replaces the container while keeping its named volume, and restores a verified backup into a fresh named volume. Its synthetic Telegram proxy discards input and has no external network.

Pull requests and pushes to master, main and review/rc-* use the
[CI scope policy](../tools/ci_scope.py). The hygiene summary explains each
selection. Documentation-only changes can skip all test jobs. Embedded UI
assets select Go and WebUI. Worker changes select Go, race, MCP and Python
to exercise the Streamlink cross-process scenario. Release rehearsal also
requires Go. Unknown changes or unavailable history run everything.
The ci-gate job rejects a failed plan or a mismatch between planned and
actual job results. Security checks run separately and must also pass.
A `review/rc-*` push or manual CI dispatch runs all suites. The release gate now
credits an already completed CI run on the exact `master` commit — either the
routine `push` run or a manual `workflow_dispatch` run — so a second full CI run
is no longer forced after every merge.

Before publishing, confirm a completed CI run (`push` or `workflow_dispatch`) on
the target `master` commit whose `ci-gate` passed and whose required jobs are all
`success` or a legitimate path-filtered `skipped`. **Build and release** requires
that CI run plus passing Security checks for the exact same `master` commit, then
builds and verifies the immutable archive. A normal push does not publish or
deploy. If `master` moves, wait for CI on the new commit. The Linux full job keeps
the rehearsal artifact and its checksum; Docker retains its acceptance report.

All temporary artifacts and binaries are isolated under a per-run temp root and removed on exit (pass, fail, or abnormal exception). Sanitized summaries (`summary.json`, `summary.md` recording Git SHA, exit codes, executed items, and explicit skip reasons) and redacted failure logs (`failures/*.log`) are written outside the checkout (`$TEMP/gotorelay-acceptance-reports/...` by default or `--report-dir`). Unselected suites and gated sub-checks are recorded in `skipped_items` with explicit reasons, zero discovered tests fail closed, and missing prerequisites fail rather than silently skipping. `summary.json` also records per-step `test_counts` (`discovered`, `started`, `passed`, `failed`, `skipped`, `no_final_result`) and required `business_evidence` outcomes; `summary.md` renders those outcomes and names each fixture/mock/loopback boundary. Required business tests that are missing, skipped, failed, or lack a final result fail the step, while auxiliary optional-dependency skips remain allowed. These evidence rows verify local control-plane behavior and are not real platform success receipts. The `go-race` suite runs `-race` across `./...` in both `apps/gotobot` and `apps/mcp`, so new Go packages are covered automatically.

The workflow [ci.yml](../.github/workflows/ci.yml) keeps Windows/Linux Go
tests, vet, builds, Linux payload/rollback verification, and SQLite integration; it discovers
all component Python tests (including `deploy`, `apps/gotobot/tools`, and `apps/gotobot/tools/publisher_auth`), runs the end-to-end pipeline, browser, MCP/OAuth, workflow hygiene, and expanded race jobs. [security.yml](../.github/workflows/security.yml) runs sensitive-file/workflow scanning, pinned `gitleaks` history scanning, `govulncheck` across `apps/gotobot`, `apps/mcp`, and `apps/mcp/poc`, `pip-audit` across all Python requirements files, and `npm audit --omit=dev` for the OAuth gateway. CI uses the same test commands as local verification.
Do not add `continue-on-error` or shell constructs that discard failing exits.
Check workflow syntax (e.g. `go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.7 .github/workflows/ci.yml .github/workflows/security.yml .github/workflows/release-candidate.yml`)
and demonstrate changed runners reject an injected synthetic failure. Confirm
the new tests appear in the logs, not merely in the source tree.

Record the worktree/HEAD, exact commands and exit codes, relevant counts,
observed failures and subsequent fixes, and scope not exercised. Keep logs
and fixtures outside the checkout; do not commit private data or raw logs.
Local mock, local integration, hosted CI, release and production validation
are distinct evidence. Without an authorized push, new hosted CI and required
branch checks are pending, regardless of a local pass.

### Agent-owned remote CI loop (only with current-task authorization)

Reuse the existing GitHub Actions workflows and GitHub CLI rather than
building an additional CI controller. When the user authorizes remote review
validation for the current task, the Agent may perform the following steps
without a new approval for each iteration, within that authorization:

1. Complete the affected local tests, fix failures, and commit only reviewed
   task files in the task's own branch. Exclude all private configuration,
   runtime state, media, backups and other Agents' changes.
2. Follow D-002 ([release security](release-security.md)) and [SECURITY.md](../SECURITY.md): export the
   reviewed source snapshot through the project's approved separate GitHub
   history. Inspect the actual exported files and reachable history, scan for
   secrets with redacted output before any push, and verify disclosure and
   distribution scope. Never attach or push an internal ref/history, even to a
   private review branch. If the approved export path, clean history, or
   authorization cannot be established, stop before pushing and report the
   concrete blocker; do not improvise an unsafe sync.
3. Push only the task-owned exported review branch to the authorized repository.
   Open or update a PR against the reviewed GitHub base branch. The existing
   workflows run on `pull_request`; a push to an arbitrary review branch by
   itself does not trigger the configured `main`/`master` push workflows.
   Do not push to the base branch or merge the PR.
4. Observe the PR's current head and associated workflow runs; wait for all
   expected CI and security checks. Use the actual PR number and run IDs,
   not an unrelated latest successful run:

   ```sh
   gh pr view <pr-number> --json headRefOid,statusCheckRollup
   gh pr checks <pr-number> --watch --interval 15
   gh run watch <run-id> --exit-status
   gh run view <run-id> --log-failed
   ```

5. On a test failure, read the relevant sanitized failure output, reproduce
   locally where possible, fix the underlying issue in the internal task
   worktree, rerun the affected tests, and repeat the approved export and PR
   validation. Verify the checks belong to the new PR head (or its generated
   test merge revision), not a superseded revision. Do not change workflow
   filters, permissions, assertions or expected results merely to obtain green
   checks. Use bounded waiting; if Actions is unavailable, required checks are
   missing/skipped, or repeated attempts cannot resolve the failure, report
   the blocker and evidence rather than looping indefinitely.
6. On success, record the local commit, exported commit, PR and run IDs,
   test results, cleanup and any unverified scope. Stop at the validated
   review branch; merging, release and production deployment require separate
   authorization. If remote validation was not authorized, finish locally
   without pushing and explicitly mark hosted CI pending.

These are execution instructions for the active Agent, not a background
service or automatic push permission. A Markdown policy cannot grant tools,
credentials or authorization, or enforce branch protection; verify those
capabilities when they are needed.

## Official references and adopted practices

The rules above adapt the existing repository structure rather than importing
another agent workflow or test framework:

- [Claude Code best practices](https://code.claude.com/docs/en/best-practices):
  runnable checks, root-cause iteration and observed evidence.
- [Codex AGENTS.md](https://github.com/openai/codex/blob/main/AGENTS.md)
  and [Codex iterative development workflow](https://github.com/openai/openai-cookbook/blob/main/examples/codex/iterating-development-workflows-with-codex.md):
  adjacent test modules, review intentional UI expectation changes,
  red/green/refactor, bounded phases and evidence; no mandatory parallel harness.
- [Gemini CLI GEMINI.md](https://github.com/google-gemini/gemini-cli/blob/main/GEMINI.md)
  and [integration tests](https://geminicli.com/docs/integration-tests/):
  targeted iteration, broader final validation, repeat flaky candidates and
  keep expensive memory/performance checks separate.
- [Go table tests](https://go.dev/wiki/TableDrivenTests),
  [subtests](https://go.dev/blog/subtests) and
  [race detector](https://go.dev/doc/articles/race_detector):
  named cases, independent fixtures and runtime race checks.
- [Python unittest](https://docs.python.org/3.11/library/unittest.html):
  test fixtures, suites, cleanup and explicit discovery/import boundaries.
- [Playwright best practices](https://playwright.dev/docs/best-practices):
  user-visible behavior, isolation, resilient locators and state-based waits.
- GitHub Actions [Go](https://docs.github.com/en/actions/tutorials/build-and-test-code/go)
  and [Python](https://docs.github.com/en/actions/tutorials/build-and-test-code/python):
  versioned toolchains, OS matrix and local-equivalent test commands.
- Git [worktree](https://git-scm.com/docs/git-worktree) and
  [GitHub branch cleanup](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/configuring-pull-request-merges/managing-the-automatic-deletion-of-branches):
  remove only clean worktrees, keep branch refs, and prune merged heads.

## Git 管理

一个任务使用一个有名字的分支和一个独立工作区。跨客户端共用 [AGENTS.md](../AGENTS.md)。
先审查工具，再在可信工作区执行一次安装。依赖 Git、uv、Python 3.11+ 和 Gitleaks 8，在线查询另需已登录的 GitHub CLI。
正式远端命名为 `public`，主线为 `public/master`。

```sh
uv run --no-project python -B tools/git_health.py --install
git relay-health --online
git relay-health --note "采集维护人 · 修复快拍状态 · 单测通过 · 等待 PR 检查 · 绿灯后复核基线"
```

- 安装只影响本仓库。共享 Git 目录中的工具副本供全部工作区使用，避免切换分支改变钩子代码。更新工具后从已审查的版本重新安装。遇到已有钩子先手动集成。
- 提交前拦截主线、游离 HEAD、常见私人文件、空白错误和 Gitleaks 对暂存区的发现。推送前检查远端名、目标分支、主线保护及非快进更新。钩子仅为本地辅助，不能替代人工审查、远端权限和 CI。推送前还要核对 public 的实际地址。
- 每次提交自动在主工作区的 `artifacts/handoffs/` 更新分支与提交号，保留人工摘要。摘要仅写脱敏信息，禁止写入凭据、私有路径或用户数据。未提交的修改仍只在对应工作区。
- `git relay-health` 离线生成 `artifacts/git-status.md`。开工、收尾与日常巡检加 `--online` 查询真实远端和 PR。查询失败显示未核实，退出码非零。报告不修改索引、分支和业务数据，不证明部署或业务验收成功。
- 工作区回收只用 `tools/worktree_governance.py`，先 status 和 plan，再核对清单。保留恢复所需分支及清单；过期或无同名远端不足以证明代码可删。
- 需要撤销本工具时，先确认当前 `core.hooksPath` 指向共享 Git 目录的 `relay-hooks`，再执行 `git config --local --unset core.hooksPath` 和 `git config --local --unset alias.relay-health`，保留交接记录。
