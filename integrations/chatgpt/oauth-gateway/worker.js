import { OAuthProvider, AuthorizationError, authorizationErrorRedirect, OAuthError } from "@cloudflare/workers-oauth-provider";
import baseline from "../workflows/tools-list.json";
import diagnostic from "../workflows/diagnostic-contract.json";

const READ = "mcp:read", WRITE = "mcp:write";
const READ_TOOLS = new Set([...baseline.tools.map(t => t.name), ...(diagnostic.tools ? Object.keys(diagnostic.tools) : []),
  "relay_overview", "relay_tasks", "relay_monitor", "relay_recording", "relay_config", "relay_logs", "vps_monitor"]);
const WRITE_TOOLS = new Set(["relay_mutate", "vps_config", "vps_service", "vps_exec_safe"]);
const METHODS = new Set(["initialize", "notifications/initialized", "server/discover", "ping", "tools/list", "tools/call", "resources/list", "resources/templates/list", "prompts/list"]);
const LIMIT = 1024 * 1024;
const text = (message, status = 400) => new Response(message, {status, headers: {"Cache-Control":"no-store", "Content-Type":"text/plain; charset=utf-8"}});
const escape = s => String(s).replace(/[&<>"']/g, c => "&#" + c.charCodeAt(0) + ";");
const allowed = (env, id) => typeof id === "string" && /^[1-9][0-9]*$/.test(id) && env.GITHUB_OWNER_ID === id;
const writeEnabled = env => env.REMOTE_WRITE_ENABLED === "true";
const geminiEnabled = env => env.GEMINI_OAUTH_ENABLED === "true";
const GEMINI_REDIRECT_ORIGINS = new Set([
  "https://oauth-redirect.googleusercontent.com",
  "https://oauth-redirect-sandbox.googleusercontent.com",
  "https://oauth-redirect-test.googleusercontent.com"
]);
function isAllowedRedirectUri(uri, env) {
  if (uri === env.CHATGPT_REDIRECT_URI) return true;
  if (!geminiEnabled(env)) return false;
  let u;
  try { u = new URL(uri); } catch { return false; }
  if (u.protocol !== "https:" || u.username || u.password || u.hash || u.search) return false;
  if (!GEMINI_REDIRECT_ORIGINS.has(u.origin)) return false;
  if (!(u.pathname.startsWith("/r/") || u.pathname.startsWith("/a/")) || u.pathname.length <= 3) return false;
  return u.href === uri;
}
function isAllowedOrigin(origin, env) {
  if (origin === "https://chatgpt.com" || origin === new URL(env.PUBLIC_MCP_URL).origin) return true;
  return geminiEnabled(env) && origin === "https://gemini.google.com";
}
function parseTTL(raw, fallback, min, max) {
  if (raw === undefined || raw === "") return fallback;
  if (typeof raw !== "string" || !/^[1-9][0-9]*$/.test(raw)) throw new Error("invalid TTL");
  const n = Number(raw);
  if (!Number.isSafeInteger(n) || n < min || n > max) throw new Error("invalid TTL");
  return n;
}
function canonical(value, path) {
  const u = new URL(value);
  if (u.protocol !== "https:" || u.username || u.password || u.search || u.hash || u.pathname !== path || u.href !== value)
    throw new Error("invalid canonical HTTPS configuration");
  return u;
}
function validate(env) {
  const publicUrl = canonical(env.PUBLIC_MCP_URL, "/mcp");
  const upstream = new URL(env.UPSTREAM_MCP_URL);
  if (upstream.protocol !== "https:" || upstream.username || upstream.password || upstream.search || upstream.hash ||
      upstream.origin === publicUrl.origin || upstream.href !== env.UPSTREAM_MCP_URL) throw new Error("invalid upstream");
  if (!/^[1-9][0-9]*$/.test(env.GITHUB_OWNER_ID || "") || !env.GITHUB_CLIENT_ID || !env.GITHUB_CLIENT_SECRET ||
      !env.CF_ACCESS_CLIENT_ID || !env.CF_ACCESS_CLIENT_SECRET || !env.UPSTREAM_CLIENT_TOKEN || env.UPSTREAM_CLIENT_TOKEN.length < 32)
    throw new Error("missing owner or gateway secrets");
  const redirect = new URL(env.CHATGPT_REDIRECT_URI);
  if (redirect.protocol !== "https:" || redirect.origin !== "https://chatgpt.com" || redirect.username || redirect.password || redirect.hash)
    throw new Error("invalid ChatGPT callback");
  if (!["false","true"].includes(env.REMOTE_WRITE_ENABLED)) throw new Error("explicit write mode required");
  if (env.GEMINI_OAUTH_ENABLED !== undefined && !["false", "true"].includes(env.GEMINI_OAUTH_ENABLED)) throw new Error("invalid Gemini mode");
  const accessTokenTTL = parseTTL(env.ACCESS_TOKEN_TTL, 3600, 60, 2592000);
  const refreshTokenTTL = parseTTL(env.REFRESH_TOKEN_TTL, 5184000, 300, 5184000);
  return { publicUrl, accessTokenTTL, refreshTokenTTL };
}
function resourceMetadataURL(publicMcpUrl) {
  return new URL("/.well-known/oauth-protected-resource/mcp", publicMcpUrl).href;
}
function authErrorResponse(status, wwwAuth, message, id = null) {
  return Response.json({
    jsonrpc: "2.0",
    id,
    error: { code: status === 401 ? -32001 : -32003, message },
    _meta: { "mcp/www_authenticate": [wwwAuth] }
  }, {
    status,
    headers: { "Cache-Control": "no-store", "WWW-Authenticate": wwwAuth }
  });
}
function requestPolicy(req, env) {
  return req.resource === env.PUBLIC_MCP_URL && isAllowedRedirectUri(req.redirectUri, env) &&
    req.responseType === "code" && req.codeChallengeMethod === "S256" &&
    /^[A-Za-z0-9_-]{43}$/.test(req.codeChallenge || "") &&
    req.scope.includes(READ) && req.scope.every(s => s === READ || (s === WRITE && writeEnabled(env)));
}
function redirect(headers, url) {
  headers.set("Location", url); headers.set("Cache-Control", "no-store");
  return new Response(null, {status:302, headers});
}
async function boundedBody(request, limit = LIMIT) {
  const reader = request.body?.getReader();
  if (!reader) return "";
  const chunks = []; let size = 0;
  try {
    while (true) {
      const {done, value} = await reader.read();
      if (done) break;
      size += value.byteLength;
      if (size > limit) { await reader.cancel(); throw new Error("body limit"); }
      chunks.push(value);
    }
  } finally { reader.releaseLock(); }
  const bytes = new Uint8Array(size); let offset = 0;
  for (const c of chunks) { bytes.set(c, offset); offset += c.byteLength; }
  return new TextDecoder("utf-8", {fatal:true}).decode(bytes);
}
async function s256(verifier) {
  const hash = new Uint8Array(await crypto.subtle.digest("SHA-256", new TextEncoder().encode(verifier)));
  return btoa(String.fromCharCode(...hash)).replace(/=/g,"").replace(/\+/g,"-").replace(/\//g,"_");
}
const defaultHandler = {
  async fetch(req, env) {
    const url = new URL(req.url), oauth = env.OAUTH_PROVIDER;
    let stage = "authorize";
    try {
      if (url.pathname === "/authorize" && req.method === "GET") {
        const auth = await oauth.parseAuthRequest(req);
        if (!requestPolicy(auth, env)) return redirect(new Headers(), authorizationErrorRedirect(auth,"access_denied"));
        const d = await oauth.describeConsent(auth), c = await oauth.beginConsent(auth);
        c.headers.set("Content-Type","text/html; charset=utf-8");
        return new Response('<!doctype html><meta charset="utf-8"><title>GotoRelay authorization</title><h1>Authorize GotoRelay access</h1><p>Client: '+escape(d.clientName)+'; publisher: '+escape(d.clientDomain || "self-registered, unverified")+'; redirect: '+escape(d.redirectHost)+'</p><p>Requested permissions: '+escape(auth.scope.join(", "))+'. Write scope does not bypass owner approval.</p><form method="post"><input type="hidden" name="handle" value="'+escape(c.handle)+'"><button name="decision" value="approve">Allow and sign in with GitHub</button> <button name="decision" value="deny">Deny</button></form>', {headers:c.headers});
      }
      if (url.pathname === "/authorize" && req.method === "POST") {
        if (req.headers.get("Origin") !== url.origin || !req.headers.get("Content-Type")?.startsWith("application/x-www-form-urlencoded")) return text("Forbidden",403);
        const form = new URLSearchParams(await boundedBody(req,8192));
        const handle = form.get("handle") || "";
        if (form.get("decision") !== "approve") {
          const denied = await oauth.denyConsent(req,handle);
          return new Response(null,{status:302,headers:denied.headers});
        }
        const approved = await oauth.approveConsent(req,handle);
        if (!requestPolicy(approved.request,env)) return text("Forbidden",403);
        const verifier = crypto.randomUUID()+crypto.randomUUID();
        const tx = await oauth.beginUpstream(approved.request,{data:{verifier},headers:approved.headers});
        const gh = new URL("https://github.com/login/oauth/authorize");
        gh.search = new URLSearchParams({client_id:env.GITHUB_CLIENT_ID,redirect_uri:url.origin+"/github/callback",
          state:tx.state,code_challenge:await s256(verifier),code_challenge_method:"S256",allow_signup:"false",prompt:"select_account"}).toString();
        return redirect(tx.headers,gh.href);
      }
      if (url.pathname === "/github/callback" && req.method === "GET") {
        stage = "resume";
        const tx = await oauth.finishUpstream(req);
        const deny = () => redirect(tx.headers, authorizationErrorRedirect(tx.request,"access_denied"));
        const code = url.searchParams.get("code");
        if (url.searchParams.has("error") || !code || code.length > 1024 || !requestPolicy(tx.request,env)) return deny();
        stage = "github-exchange";
        const tokenResponse = await fetch("https://github.com/login/oauth/access_token",{
          method:"POST",redirect:"manual",headers:{"Accept":"application/json","Content-Type":"application/x-www-form-urlencoded"},
          body:new URLSearchParams({client_id:env.GITHUB_CLIENT_ID,client_secret:env.GITHUB_CLIENT_SECRET,code,
            redirect_uri:url.origin+"/github/callback",code_verifier:tx.data.verifier})
        });
        if (!tokenResponse.ok) return deny();
        const grant = await tokenResponse.json();
        if (typeof grant.access_token !== "string" || grant.error) return deny();
        stage = "github-user";
        const userResponse = await fetch("https://api.github.com/user",{redirect:"manual",headers:{"Authorization":"Bearer "+grant.access_token,"Accept":"application/vnd.github+json","User-Agent":"GotoRelay-OAuth","X-GitHub-Api-Version":"2022-11-28"}});
        if (!userResponse.ok) return deny();
        const user = await userResponse.json();
        if (!Number.isSafeInteger(user.id) || !allowed(env,String(user.id))) return deny();
        // Identity only: no GitHub access token is retained or forwarded.
        stage = "issue-grant";
        const result = await oauth.completeAuthorization({request:tx.request,userId:String(user.id),metadata:{},scope:tx.request.scope,props:{userId:String(user.id)}});
        return redirect(tx.headers,result.redirectTo);
      }
      return text("Not found",404);
    } catch (e) {
      if (e instanceof AuthorizationError && e.redirectTo) return redirect(new Headers(),e.redirectTo);
      if (e instanceof AuthorizationError) return text("Authorization could not be completed",400);
      console.error("GotoRelay authorization failure", stage, e?.name || "Error");
      return text("Authorization service unavailable",503);
    }
  }
};
function normalizeSchema(node) {
  if (!node || typeof node !== "object" || Array.isArray(node)) return node;
  const out = { ...node };
  if (Array.isArray(out.type)) {
    const nonNull = out.type.filter(t => t !== "null");
    if (nonNull.length === 1) out.type = nonNull[0];
  }
  if (out.type === "object" && (!out.properties || typeof out.properties !== "object")) {
    out.properties = {};
  }
  if (out.properties && typeof out.properties === "object") {
    const props = {};
    for (const [k, v] of Object.entries(out.properties)) props[k] = normalizeSchema(v);
    out.properties = props;
  }
  if (out.items && typeof out.items === "object") {
    out.items = normalizeSchema(out.items);
  }
  return out;
}
const apiHandler = {
  async fetch(req, env, ctx) {
    const reqUrl = new URL(req.url);
    const hasSessionId = req.headers.has("Mcp-Session-Id");
    const hasOrigin = req.headers.has("Origin");
    const rawCT = req.headers.get("Content-Type")?.split(";")[0].trim() || "";
    const logApi = (status, reason, rpcMethod = null) => {
      console.log(JSON.stringify({tag:"mcp-api", method:req.method,  status, reason, rpcMethod:METHODS.has(rpcMethod)?rpcMethod:null, hasSessionId, hasOrigin}));
    };
    if (!allowed(env,ctx.props?.userId)) { logApi(403, "owner_denied"); return text("Forbidden",403); }
    if (reqUrl.href !== env.PUBLIC_MCP_URL) { logApi(404, "url_mismatch"); return text("Not found",404); }
    const origin = req.headers.get("Origin");
    if (origin && !isAllowedOrigin(origin, env)) { logApi(403, "origin_denied"); return text("Forbidden origin",403); }
    if (req.method !== "POST") { logApi(405, "method_not_post"); return new Response(null,{status:405,headers:{Allow:"POST","Cache-Control":"no-store"}}); }
    if (hasSessionId) { logApi(400, "has_session_id"); return text("Stateless endpoint",400); }
    if (rawCT !== "application/json") { logApi(415, "bad_content_type"); return text("JSON required",415); }
    let body, msg;
    try { body = await boundedBody(req); msg = JSON.parse(body); } catch { logApi(400, "bad_json"); return text("Invalid or oversized JSON",400); }
    if (!msg || Array.isArray(msg) || msg.jsonrpc !== "2.0" || !METHODS.has(msg.method) ||
        Object.keys(msg).some(k => !["jsonrpc","id","method","params"].includes(k))) { logApi(400, "unsupported_request", typeof msg?.method === "string" ? msg.method : null); return text("Unsupported request",400); }
    const scopes = ctx.auth?.scope;
    if (!Array.isArray(scopes) || !scopes.includes(READ)) { logApi(403, "missing_read_scope", msg.method); return text("Forbidden",403); }
    if (msg.method === "tools/call") {
      if (!msg.params || typeof msg.params !== "object" || Array.isArray(msg.params) ||
          Object.keys(msg.params).some(k => !["name","arguments","_meta"].includes(k))) {
        logApi(400, "bad_tool_params", msg.method);
        return text("Unsupported tool parameters",400);
      }
      const name = msg.params?.name;
      if (!READ_TOOLS.has(name) && !WRITE_TOOLS.has(name)) { logApi(403, "unknown_tool", msg.method); return text("Unknown tool",403); }
      if (WRITE_TOOLS.has(name) && (!writeEnabled(env) || !scopes.includes(WRITE))) {
        logApi(403, "insufficient_write_scope", msg.method);
        const wwwAuth = 'Bearer error="insufficient_scope", scope="mcp:read mcp:write", resource_metadata="' + resourceMetadataURL(env.PUBLIC_MCP_URL) + '"';
        return authErrorResponse(403, wwwAuth, "Insufficient scope; reconnect with write permission.", msg.id ?? null);
      }
    }
    // Rebuild headers; never pass OAuth, user-controlled upstream identity, cookies or session IDs.
    const headers = new Headers({"Accept":"application/json, text/event-stream","Content-Type":"application/json",
      "X-MCP-Client-Token":env.UPSTREAM_CLIENT_TOKEN,"CF-Access-Client-Id":env.CF_ACCESS_CLIENT_ID,
      "CF-Access-Client-Secret":env.CF_ACCESS_CLIENT_SECRET});
    const version = req.headers.get("MCP-Protocol-Version");
    if (version) headers.set("MCP-Protocol-Version",version);
    if (req.headers.has('Mcp-Method')) headers.set('Mcp-Method', msg.method);
    if (msg.method === 'tools/call' && req.headers.has('Mcp-Name')) headers.set('Mcp-Name', msg.params.name);
    let response;
    // Re-encode the validated object rather than forwarding the original JSON
    // (duplicate keys and case-insensitive Go fields must not change the call).
    try { response = await fetch(env.UPSTREAM_MCP_URL,{method:"POST",headers,body:JSON.stringify(msg),redirect:"manual"}); }
    catch { logApi(502, "upstream_fetch_error", msg.method); return text("Upstream unavailable",502); }
    if (!response.ok) {
      if ((response.status === 400 || response.status === 404) && response.headers.get("Content-Type")?.startsWith("application/json")) {
        try {
          const errBody = JSON.parse(await boundedBody(response, LIMIT));
          if (errBody && errBody.jsonrpc === "2.0" && errBody.error && typeof errBody.error.code === "number") {
            logApi(response.status, "upstream_rpc_error_" + errBody.error.code, msg.method);
            return Response.json({jsonrpc:"2.0",id:msg.id ?? null,error:{code:errBody.error.code,message:"Upstream request failed"}}, {status: response.status, headers: {"Cache-Control": "no-store"}});
          }
        } catch {}
      }
      logApi(502, "upstream_status_" + response.status, msg.method);
      return text("Upstream request failed",502);
    }
    if (response.status === 202 || response.status === 204) { logApi(response.status, "ok_empty", msg.method); return new Response(null,{status:response.status,headers:{"Cache-Control":"no-store"}}); }
    if (!response.headers.get("Content-Type")?.startsWith("application/json")) { logApi(502, "upstream_not_json", msg.method); return text("Expected stateless JSON upstream",502); }
    try {
      const result = JSON.parse(await boundedBody(response, 4*LIMIT));
      if (msg.method === "tools/list" && Array.isArray(result.result?.tools)) {
        result.result.tools = result.result.tools.filter(t => READ_TOOLS.has(t.name) || (writeEnabled(env) && WRITE_TOOLS.has(t.name))).map(t => {
          const scheme = [{type:"oauth2",scopes:WRITE_TOOLS.has(t.name)?[READ,WRITE]:[READ]}];
          const inputSchema = t.inputSchema ? normalizeSchema(t.inputSchema) : t.inputSchema;
          return {...t, ...(inputSchema ? {inputSchema} : {}), securitySchemes:scheme, _meta:{...t._meta, securitySchemes:scheme}};
        });
      }
      logApi(200, "ok", msg.method);
      return Response.json(result,{headers:{"Cache-Control":"no-store"}});
    } catch { logApi(502, "upstream_invalid_json", msg.method); return text("Invalid upstream response",502); }
  }
};
export default {
  async fetch(req,env,ctx) {
    let config;
    try { config = validate(env); } catch { return text("Gateway not configured",503); }
    const url = config.publicUrl;
    if (new URL(req.url).origin !== url.origin) return text("Forbidden origin",403);
    const provider = new OAuthProvider({
      apiRoute:"/mcp",apiHandler,defaultHandler,authorizeEndpoint:"/authorize",tokenEndpoint:"/token",
      clientRegistrationEndpoint:"/register",resourceMetadata:{resource:url.href,authorization_servers:[url.origin],resource_name:"GotoRelay"},
      scopesSupported:writeEnabled(env)?[READ,WRITE]:[READ],requiredScopes:[READ],
      clientIdMetadataDocumentEnabled:false,
      accessTokenTTL:config.accessTokenTTL,refreshTokenTTL:config.refreshTokenTTL,
      clientRegistrationCallback:({clientMetadata:m}) => Array.isArray(m.redirect_uris) && m.redirect_uris.length >= 1 && m.redirect_uris.length <= 10 && m.redirect_uris.every(u => typeof u === "string" && isAllowedRedirectUri(u, env)) ? undefined : {description:"Unapproved callback"},
      tokenExchangeCallback:({userId,scope}) => { if (!allowed(env,userId) || (!writeEnabled(env)&&scope.includes(WRITE))) throw new OAuthError("invalid_grant"); }
    });
    const reqPath = new URL(req.url).pathname;
    if (reqPath === "/.well-known/oauth-protected-resource" && req.method === "GET") {
      return Response.json({
        resource: url.href,
        authorization_servers: [url.origin],
        scopes_supported: writeEnabled(env) ? [READ, WRITE] : [READ],
        bearer_methods_supported: ["header"],
        resource_name: "GotoRelay"
      }, { status: 200, headers: { "Cache-Control": "no-store" } });
    }
    const res = await provider.fetch(req,env,ctx);
    console.log(JSON.stringify({tag:"gw", method:req.method, status:res.status}));
    if (reqPath === "/.well-known/oauth-protected-resource/mcp" && req.method === "GET" && res.status === 200) {
      try {
        const meta = await res.clone().json();
        meta.scopes_supported = writeEnabled(env) ? [READ, WRITE] : [READ];
        const headers = new Headers(res.headers);
        headers.delete("Content-Length");
        return Response.json(meta, { status: 200, headers });
      } catch {
        return res;
      }
    }
    if (reqPath === "/mcp" && res.status === 401) {
      const resourceMeta = resourceMetadataURL(url);
      const scopeStr = writeEnabled(env) ? `${READ} ${WRITE}` : READ;
      let wwwAuth = res.headers.get("WWW-Authenticate") || `Bearer error="invalid_token", scope="${scopeStr}", resource_metadata="${resourceMeta}"`;
      if (!wwwAuth.includes("resource_metadata=")) {
        wwwAuth += `, resource_metadata="${resourceMeta}"`;
      }
      if (writeEnabled(env) && wwwAuth.includes(`scope="${READ}"`)) {
        wwwAuth = wwwAuth.replace(`scope="${READ}"`, `scope="${scopeStr}"`);
      }
      return authErrorResponse(401, wwwAuth, "Authentication required; reconnect OAuth.");
    }
    return res;
  }
};
