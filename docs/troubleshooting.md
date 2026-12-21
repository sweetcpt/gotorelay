# Troubleshoot by component

| Symptom | Check |
| --- | --- |
| API or UI unavailable | Check the service PID, the API `/health` endpoint, and the separate WebUI listener. A login redirect is expected when authentication is enabled. |
| Task stuck or delivery uncertain | Check the durable task ID and the specific destination operation. Reconcile receipts before replaying. |
| Instagram paused | Inspect the configured account or pool pause reason offline. Review [risk pauses and startup cleanup](instagram-safe-collection.md). |
| Missing or duplicate monitor items | Verify the owner, canonical People binding, seen journal, and baseline. Inspect the task ledger before any backfill. |
| Recording retained | Inspect each destination's receipt, file ownership, and cleanup admission. Never delete the source as a substitute for reconciliation. |
| Redis queue offline | Verify the backend selection, loopback reachability, and service credentials without logging their values. |
