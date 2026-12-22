# GotoRelay MCP v2 remote OAuth gateway

Status: isolated development candidate; no public endpoint or ChatGPT installation verified.

## Architecture and boundaries

ChatGPT -> public HTTPS Cloudflare Worker (OAuth 2.1, PKCE S256, DCR) -> private
Cloudflare Access service-auth hostname/Tunnel -> loopback Go MCP stateless JSON
HTTP -> existing loopback machine API. The Worker uses the pinned MIT-licensed
Cloudflare OAuth Provider instead of a custom authorization server.
The existing stdio and stateful local HTTP modes are unchanged by default.

One explicitly configured GitHub numeric user ID is supported. GitHub OAuth
is only an identity check, requests no repository scopes, and its token is
not retained. This is not a multi-tenant service. Public OAuth access tokens
default to 3600 seconds (1 hour) and refresh tokens to 5184000 seconds (60 days)
with automatic `refresh_token` rotation (`ACCESS_TOKEN_TTL` / `REFRESH_TOKEN_TTL`
in `wrangler.example.jsonc`). Per `@cloudflare/workers-oauth-provider` 1.3.0, each
refresh rotates the refresh token while keeping only the immediately preceding
refresh token valid for 1-step retry tolerance; once rotated again, earlier
refresh tokens are evicted (`invalid_grant`). Expired or invalid access tokens
return `401` with `WWW-Authenticate` (`resource_metadata`) and
`_meta["mcp/www_authenticate"]` so clients can refresh or reconnect cleanly.
Both are bound to the MCP
resource; each call also checks the current owner allowlist. GitHub revocation
does not itself instantly revoke issued MCP grants. For emergency cutoff,
disable the gateway/Access service token first, then revoke grants or replace
its isolated KV namespace and rotate credentials. KV is eventually consistent.

Default remote mode is read-only. `mcp:read` permits only the known read tools
that the backend actually exposes. `mcp:write` requires an explicit gateway
flag and independent backend write mode, precise grants and existing owner
approval. Never grant direct execution merely to make remote calls convenient.
No owner approval token or signing key enters the Worker or plugin.

## Prepare (after explicit deployment authorization)

1. Choose two distinct hostnames, one public and one Access-protected. Register
   a GitHub OAuth App with callback `https://PUBLIC_HOST/github/callback`.
   Verify the intended account's numeric ID independently.
2. Create a dedicated Cloudflare KV namespace; copy
   `wrangler.example.jsonc` to ignored `wrangler.local.jsonc`.
   Fill the public MCP resource URL, private upstream URL, namespace ID,
   GitHub client ID and owner ID. The default ChatGPT stable callback is
   `https://chatgpt.com/connector_platform_oauth_redirect`; verify against
   the actual connection setup before use. Do not wildcard redirect URIs.
3. Configure a separate Cloudflare Access application for the private hostname
   with a Service Auth policy restricted to a dedicated service token.
   Route the Tunnel to the loopback MCP HTTP endpoint only; override origin
   Host header to the loopback host and port. Never expose the machine API,
   local WebUI, or owner approval API through this route. Verify direct
   requests without both service and MCP credentials cannot reach tools.
4. Start a separately configured Go MCP HTTP adapter on loopback with
   `GOTORELAY_MCP_HTTP_STATELESS_JSON=true`, a dedicated
   `GOTORELAY_MCP_HTTP_CLIENT_TOKEN` (at least 32 random characters), and
   existing independent loopback API origin/read credentials. Retain the
   existing local adapter configuration if stateful HTTP is required.
   See ../config/LOCAL-STDIO.md for existing approval and write boundaries.
5. In the authorized Cloudflare account, enter Worker secrets interactively
   using `npx wrangler secret put NAME --config wrangler.local.jsonc`:
   GITHUB_CLIENT_SECRET, CF_ACCESS_CLIENT_ID, CF_ACCESS_CLIENT_SECRET,
   UPSTREAM_CLIENT_TOKEN. The last must match the dedicated adapter token.
   Never commit, paste into chat, or include these values in a ZIP.
   Keep REMOTE_WRITE_ENABLED=false initially.
6. After reviewing the dry-run bundle and receiving deployment approval,
   deploy the Worker with the local config. Verify discovery, OAuth issuer
   and audience, denied unauthorized GitHub users, protected upstream,
   ChatGPT authentication and safe read-only calls. Test write with an
   isolated fixture before considering production write authorization.

## Local evidence

`npm ci`, `npm run build` (dry-run), `npm test`, and
`npm audit --omit=dev --registry=https://registry.npmjs.org`.
The Windows workerd runtime can crash on startup; use Linux/WSL for the
runtime test. No network calls to GitHub or production are made in the E2E
test: the official provider executes against local KV and mocked boundaries.

With Python jsonschema installed, run `python -B test_package_remote.py`.
Generate a deterministic fixture with
`python -B package_remote.py --endpoint https://mcp.example.com/mcp --output gotorelay-v1.1-fixture.zip --fixture`.
Once a real remote URL is verified, omit --fixture and provide that URL
to generate the private-use remote plugin ZIP. The generic Agent Plugins
1.0.0 MCP schema does not yet recognize the documented OpenAI-specific auth
extension; the test validates the portable projection and the extension
separately, not the full host import. Keep the local manifest as stdio.
For private ChatGPT usage, connect the custom MCP endpoint with OAuth first,
then attach the registered connection to a private plugin if applicable.
Do not submit a public directory listing without separate authorization.

## Rollback

Disable/remove the public Worker route and revoke its private Access token
before stopping the isolated adapter. Revert to the original local
transport/config without changing the machine API or task ledger. Actual
production rollback must follow the existing verified release/maintenance
procedure and requires separate authorization.
