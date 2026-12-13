# GotoRelay WebUI visual language

**Direction:** Operations workbench with the GotoRelay warm orange, cream and
gray palette. The compact run list and its drill-down take cues from
[Trigger.dev Runs](https://trigger.dev/docs/runs). Expandable execution steps
and diagnostics take cues from [GitHub Actions](https://github.com/features/actions).
People, sources, delivery, notifications, accounts and system pages share the
same tokens and controls.

## Skins

The sidebar offers Classic Warm Orange and Modern Blue. Classic is the default.
Selection applies immediately and is stored in this browser under
`gotorelay.ui.theme`. Invalid or unavailable storage falls back to Classic.
Switching preserves the current page, filters and unsaved form inputs.
Both skins use the same pages, actions and business state. The blue theme is
scoped to `html[data-theme="modern"]`; shared components inherit the selected palette.

Run `python -B apps/gotobot/tools/smoke_ui_skins.py` to check both skins across
desktop and mobile routes, persistence and unavailable storage.

## Tokens and hierarchy

- Warm paper canvas `#F4F3EE`, cream surfaces `#FBFAF6`, warm gray secondary
  surfaces `#EFEDE6`, and fine beige borders `#E2DDD1`. The original terracotta
  accent `#C96442` appears in the brand mark and subtle highlights; its darker
  counterpart `#B55335` is used for readable primary actions and focus.
- Use system/Inter sans-serif with Chinese/Japanese fallbacks. Titles are
  21px on desktop, 18px on small phones. Body is 13px. Secondary text is
  11–12px. Statuses use semantic colors only where meaning requires them.
- The standard spacing rhythm is 5/7/10/12/15px. Default panel padding is
  14–15px, list rows 9px vertical, small controls at least 27px tall.
- Prefer thin borders, little shadow, restrained radius (6–9px) and no
  decorative gradient. Keep the entire app keyboard navigable with visible
  focus indication.

## Information order

1. Show a meaningful item title (person, source, account, task).
2. Put its status beside the title when space permits. Never force long
   multilingual names or IDs underneath a badge.
3. Show concise source/platform/identity metadata below the title.
4. Keep the main action available, with secondary actions visually quieter.
   Destructive actions belong in a separate, clearly red secondary area and
   retain their confirmation flow.
5. Expose complete technical data in an expandable details panel; never
   hide an existing capability to reduce visual density.

## Layout patterns

- Use compact rows or expandable groups for identities and sources. People
  remain one row per person regardless of binding count; all bindings remain
  available on expansion.
- Use lists for activity, jobs and feeds; use two-column cards when complex
  forms or multiple independent grouped facts are necessary.
- Prevent overflow with `min-width:0`, flex-shrink-safe status pills,
  `overflow-wrap:anywhere` for account IDs and CJK/Latin mixed strings.
- Keep mobile navigation and action controls touch-friendly. Collapse
  multi-column forms on widths below 820px; retain dense two-column counters
  on narrow screens unless content does not fit.
- Render empty states compactly with plain guidance instead of large artwork.

## Workbench and task center

- The workbench summarizes the task and queue ledgers, with a timestamp for
  the snapshot. Links preserve the scope of each count. Showroom recording
  state comes from its own summary and is labelled unknown when unreadable or
  stale. Recent activity and failures link directly to tasks.
- Tasks use search, source and status filters plus chronological sorting.
  The desktop list opens a side pane, while narrow screens place detail
  above the list. Closing detail returns focus to the task and preserves filters.
- Task details show completed process invocations observed by the Go worker
  through `processrun`, grouped by task retry with target attempt where available.
  Each has an actual start, end and process result. Queue timestamps come from
  the ledger. Historical tasks and operations outside this observer can have
  no recorded command. Long-running commands appear after they exit.
- The ledger retains the latest 32 process summaries per task. The task detail
  API returns those summaries on demand. The list returns the latest observed
  tool only for the current retry. Command summaries show recognized tool names
  and allowlisted option names with an argument redaction marker. Diagnostic summaries use fixed classifications
  by output stream. Raw arguments, environment, process output and executable
  paths are excluded from the evidence collector.
- A process exit, task state and target receipt are independent signals. Show
  verified receipts only when the target carries verifiable evidence. In the
  absence of that evidence, a platform identifier remains a reconciliation
  reference. Keep uncertain targets, retry, cancellation and cleanup under
  existing ledger rules.

## Delivery rules and global People binding

- The delivery rule editor follows `platform -> monitoring account -> person ->
  delivery destinations`. Platform choices come from the existing API-safe
  `/api/source-options` projection; existing People-only legacy sources remain
  visible with an explicit unverified runtime-state label.
- Selecting a monitoring account never writes a binding. Registered accounts
  with an existing global owner show that person read-only. For unbound sources,
  an operator can select an existing person or create a new person during save.
- Explicit `POST /api/people/bind-source` updates the existing canonical People
  YAML with a conflict check under the store lock. Source Registry remains the
  public source identity authority; no parallel mapping database is created.
- The UI saves the global binding first, then the established DeliveryRule API.
  Each result is reported separately; if rule save fails after binding save,
  the binding remains visible and the rule editor stays available for a safe
  retry. Unknown network outcomes are labelled *unconfirmed*, never success.
- An existing delivery rule for a now-missing runtime source can still be
  edited, but it cannot create an unverified source or new global binding.
- Verify local backend persistence, idempotence, conflict rejection, error
  recovery and restart-read with `TestDeliverySourceBinding*`, and run the
  desktop/mobile mock browser regression through the shared browser entrypoint
  `python -B apps/gotobot/tools/smoke_delivery_platform_ui.py --all` from
  the repository root (see [development guide](../../../docs/development.md)). Live credential writes and
  real external deliveries need independent production authorization.

## Acceptance evidence

- Open all canonical management routes in a real browser at desktop and mobile
  widths; capture screenshots and inspect more than the home page.
- Check the long mixed-language person and six-source fixture, including
  expansion, all status labels and the dangerous operation menu.
- Exercise mobile navigation, inspect horizontal overflow and JavaScript
  exceptions, and run the Go dashboard UI tests and `node --check`. The workbench
  path is covered by `python -B apps/gotobot/tools/smoke_execution_workbench.py`.
- Screenshot/mocked-API tests establish layout and client interaction only;
  production persistence and live external delivery require independent
  deployment checks.
