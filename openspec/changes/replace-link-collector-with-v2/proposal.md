# Change: Replace LINK collector protocol with LINK 2.x Connect RPC

## Why
The legacy LINK REST collector (`v3.api.equal-love.link.cosm.jp` / `api.entertainment-platform-auth.cosm.jp`) returns HTTP 403 online. Patching the legacy REST client is not viable. This change replaces the LINK session, request protocol, room catalog, message pagination, and media variant selection inside `apps/gotobot/internal/collector/melink` with the LINK 2.x Connect RPC + protobuf logic from `talk-vault-v2-0.1.0-source.zip` (SHA-256 `8b76678fcc92d81f5bb2ed205882b9edf6ab8e5eacfe63d24b33660fe7979a00`), while keeping GoToBot scheduling, SQLite state, archive/replay, dedup, receipts, and delivery rules intact.

## Scope

### Replace
- Legacy REST session/auth, room listing, message pagination, and media URL parsing for sources explicitly switched to `protocol_version: v2`.

### Keep
- Source ID to LINK 2.x tenant mapping (strictly isolated, never merged):
  - `melink` → `not-equal-me` (`≠ME LINK`)
  - `joylink` → `nearly-equal-joy` (`≒JOY LINK`)
  - `lovelink` → `equal-love` (`＝LOVE LINK`)
- Reuse existing VPS `username_ref` / `password_ref` only for initial `LOGGED_OUT` v2 login so the owner does not have to re-enter credentials. Never reuse legacy v1 tokens and never fall back to password login from `UNKNOWN` / `SAFE_STOPPED` / `REAUTH_REQUIRED`.
- Single collector entry point (`bootstrap.buildLINK`), production polling defaults (`35m`), SQLite state, archive/replay, idempotent dedup, receipts, and cleanup gates.
- No Python CLI, full archiver, alarm tool, or new daemon service is added.
- No Telegram, TikTok, or Instagram changes.

## Old Entry → New API → Output Fields

| Stage | Legacy REST (v1 rollback only) | LINK 2.x Connect RPC (v2) | Output / State Mapping |
| --- | --- | --- | --- |
| Gateway precheck | none | `link.api.public.v3.TenantService/ResolveTenant` (anonymous) | `tenant_uuid`, `slug`, `launch.phase` |
| Auth / refresh | `POST /login`, `POST /token/refresh` (JSON) | `link.api.public.v3.SessionService/{LoginWithPassword,SelectTenant,RefreshSession,RevokeSession}` (`application/proto`) | Tenant-isolated `V2Session` + lifecycle state (`LOGGED_OUT`..`SAFE_STOPPED`, `UNKNOWN` on ambiguous refresh) |
| Rooms | `GET /user/v2/talk-room?page=N` | `link.api.fan.v3.TalkService/ListTalkRooms`, `GetTalkRoom` | UUID `talk_room_uuid`, `accessible`, artist name |
| Messages | `GET /user/v2/chat/{room_id}` (numeric IDs) | `link.api.fan.v3.TalkService/ListMessages` (`ORDER_BY_AT_DESC`/`ASC`, opaque `page.cursor`) | `CollectedPost{Source:{Platform, Account:room_uuid, ContentID:message_uuid}, PublishedAt, Text, Media[]}` |
| Media | Flat URL list | `AssetRef.variants[]` (`ORIGINAL > HIGH > DISPLAY > STILL > THUMBNAIL`) | `https://`-only in-memory signed URL; metadata flags `media_variant`, `media_degraded`, `media_metadata_only` |

## Safety, Cutover & Rollback
- **No automatic token reuse**: v1 tokens are never fed into v2 sessions.
- **No old↔new identity mapping**: numeric room/message IDs cannot be used as v2 UUIDs or opaque cursors. First switch to v2 preserves legacy ledger and builds a read-only baseline (`baseline_ready`) without backfilling old messages.
- **Single-flight refresh**: concurrent refreshes share one call. Timeout, incomplete response, or save failure persists `UNKNOWN` and safe-stops without blind resend or password fallback.
- **Stage-tagged errors**: 403/risk-control/terms errors report exact stage (`gateway_precheck`, `login_refresh`, `rooms`, `messages`, `media`) without forging proofs or bypassing checks.
- **Controlled switch & rollback**: `protocol_version` accepts `""`/`"v1"` (default, keeps production untouched) or `"v2"`. Exactly one implementation runs per source (no dual-run). HTTP 403 never auto-falls back to v1.
- **Read-only switch preview**: `melink.PreviewV2Switch` classifies each configured source as ready, needs official re-login, disabled/unmapped, or legacy-only.
