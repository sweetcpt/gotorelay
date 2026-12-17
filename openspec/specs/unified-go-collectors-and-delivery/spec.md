# unified-go-collectors-and-delivery Specification

## Purpose

TBD - created by archiving change isolate-uncertain-replay-delivery. Update Purpose after archive.

## Requirements

### Requirement: Single-message uncertain quarantine for cached replay
When a cached replay delivery ends with an uncertain outcome or a message remains in `sending` across a process restart, the replay subsystem SHALL quarantine only that single message as `uncertain`, emit a deduplicated operator alert, and allow subsequent cached messages for the same target to continue delivering without blocking the queue. Quarantined messages MUST NOT be retried automatically and MUST NOT satisfy source media cleanup gates.

#### Scenario: Uncertain delivery quarantines only the affected message
- **WHEN** delivering message M1 to a replay target returns an uncertain delivery error while newer message M2 is cached
- **THEN** message M1 is persisted as `uncertain` and a single management alert identifying the source, target, and message key is emitted
- **AND** message M1 is not automatically re-sent and its cached media is retained
- **AND** subsequent message M2 continues delivering to the target without locking the target in a permanently blocked state

#### Scenario: Process restart quarantines residual sending markers
- **WHEN** the service restarts and loads a replay ledger containing a message still marked `sending`
- **THEN** that message transitions to `uncertain` on startup rather than blocking future incremental deliveries
- **AND** previously completed messages remain `completed` and new incoming messages continue delivering normally

### Requirement: Collector backoff decoupled from downstream replay blocks
Downstream cached replay failures or blocks SHALL NOT trigger upstream collector source-level failure backoff (`NextAllowedAt`) or halt polling of new source items.

#### Scenario: Replay block does not stall source polling
- **WHEN** a collector fetches new posts and downstream cached replay reports a target failure or block
- **THEN** the collector persists the newly fetched posts into the local archive and replay cache
- **AND** the collector records an alert without incrementing source-level consecutive failure backoff or deferring `NextAllowedAt`
- **AND** remaining posts in the same fetch batch continue to be processed

### Requirement: Independent multi-target replay delivery
When a source is mapped to multiple replay targets, a failure or block on one target SHALL NOT prevent delivery to other healthy targets for the same post.

#### Scenario: Blocked target does not starve sibling targets
- **WHEN** a source has Target A in a failed or blocked state and Target B in a healthy state, and a new post is cached
- **THEN** Target B receives the new post normally
- **AND** Target A's error is reported independently without resending any uncertain message on Target A

### Requirement: Explicit operator resolution for quarantined replay messages
The management API SHALL expose an admin-authenticated action allowing an operator to explicitly resolve a quarantined (`uncertain`) replay message either as `completed` (confirmed delivered in the destination) or as `pending` (confirmed absent and eligible for redelivery).

#### Scenario: Operator confirms message was already delivered
- **WHEN** an authenticated administrator resolves an `uncertain` replay message with decision `mark_completed`
- **THEN** the message transitions to `completed` without sending any external message
- **AND** the target's uncertain count decreases accordingly

#### Scenario: Operator confirms message was not delivered and requests redelivery
- **WHEN** an authenticated administrator resolves an `uncertain` replay message with decision `retry_pending`
- **THEN** the message transitions to `pending` so the next explicit or incremental replay pass delivers it once
