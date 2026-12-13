# Integrated local read API contract

The authoritative registry is the real MCP tools/list capture in ../../integrations/chatgpt/workflows/tools-list.json, contracts.json, and spec/gotobot-curated.yaml. The domain-contract.json lists 36 additional domain queries, besides six task/status tools.

The runtime uses the shared production NewBusinessProvider, not a mock. It never falls back to old API routes or credentials. Dedicated GET-only loopback, read scopes, private signing key and separate MCP adapter HTTP client token. All lists are bounded, cursors are opaque signed and query/identity/node/limit/expiry bound. Task keyset pagination uses the ledger's ordered identities; domain and receipt/media inventory changes invalidate the cursor. Freshness and observation time are distinct; missing data is unknown or an explicit unavailable error.

Read-only tool annotations, typed inputs and outputs, fixed safe errors, no generic JSON passthrough. The old V1/V2 spec and PoC are archival only. See integrations/chatgpt/tests/acceptance.py and the committed coverage evidence. No Host installation, OAuth, write capability or production deployment is implied.
