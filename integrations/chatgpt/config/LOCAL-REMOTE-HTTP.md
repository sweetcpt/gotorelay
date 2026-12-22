# 本地 AI 客户端直连远程 VPS MCP（Cloudflare Access + Bearer Token）

本方案用于 **Codex / Claude Code / Gemini CLI** 直接通过 HTTPS 连接 VPS 上现有的 `cloudflared` + Cloudflare Access 私有域名与 `gotorelay-mcp`（无需维护 SSH 隧道，也无需走浏览器 OAuth 续签）。

> **安全边界**：以下全部为占位符示例，**严禁**将真实 `CF-Access-Client-Id`、`CF-Access-Client-Secret` 或 `MCP_CLIENT_TOKEN` 提交到 Git、Issue 或日志。

## 前置条件

1. VPS 已运行 `gotorelay-mcp`（HTTP 模式监听 `127.0.0.1:8768`，已配置 `GOTORELAY_MCP_HTTP_CLIENT_TOKEN`），且版本已支持 `Authorization: Bearer <token>` 校验。
2. Cloudflare Tunnel 已将私有域名（如 `https://private-mcp.example.com/mcp`）转发至 `http://127.0.0.1:8768/mcp`，并由 Cloudflare Access Service Token 保护。
3. 准备好三项本地凭据（建议通过环境变量注入）：
   - `GOTORELAY_CF_ACCESS_CLIENT_ID`
   - `GOTORELAY_CF_ACCESS_CLIENT_SECRET`
   - `GOTORELAY_MCP_HTTP_CLIENT_TOKEN`

## 1. Codex (`~/.codex/config.toml`)

```toml
[mcp_servers.gotorelay]
url = "https://private-mcp.example.com/mcp"
bearer_token_env_var = "GOTORELAY_MCP_HTTP_CLIENT_TOKEN"

[mcp_servers.gotorelay.http_headers]
CF-Access-Client-Id = "<YOUR_CF_ACCESS_CLIENT_ID>"
CF-Access-Client-Secret = "<YOUR_CF_ACCESS_CLIENT_SECRET>"
```

## 2. Claude Code (`.mcp.json` 或 `~/.claude.json`)

```json
{
  "mcpServers": {
    "gotorelay": {
      "type": "http",
      "url": "https://private-mcp.example.com/mcp",
      "headers": {
        "CF-Access-Client-Id": "${GOTORELAY_CF_ACCESS_CLIENT_ID}",
        "CF-Access-Client-Secret": "${GOTORELAY_CF_ACCESS_CLIENT_SECRET}",
        "Authorization": "Bearer ${GOTORELAY_MCP_HTTP_CLIENT_TOKEN}"
      }
    }
  }
}
```

## 3. Gemini CLI (`~/.gemini/settings.json`)

```json
{
  "mcpServers": {
    "gotorelay": {
      "httpUrl": "https://private-mcp.example.com/mcp",
      "headers": {
        "CF-Access-Client-Id": "$GOTORELAY_CF_ACCESS_CLIENT_ID",
        "CF-Access-Client-Secret": "$GOTORELAY_CF_ACCESS_CLIENT_SECRET",
        "Authorization": "Bearer $GOTORELAY_MCP_HTTP_CLIENT_TOKEN"
      }
    }
  }
}
```

## 连通性自检（本地无状态 JSON-RPC）

```bash
curl -sS -X POST "https://private-mcp.example.com/mcp" \
  -H "Content-Type: application/json" \
  -H "Accept: application/json, text/event-stream" \
  -H "CF-Access-Client-Id: $GOTORELAY_CF_ACCESS_CLIENT_ID" \
  -H "CF-Access-Client-Secret: $GOTORELAY_CF_ACCESS_CLIENT_SECRET" \
  -H "Authorization: Bearer $GOTORELAY_MCP_HTTP_CLIENT_TOKEN" \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}'
```
