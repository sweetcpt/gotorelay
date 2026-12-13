import test from "node:test";
import assert from "node:assert/strict";
import {createHash} from "node:crypto";
import {readFile} from "node:fs/promises";
import {Miniflare} from "miniflare";
const origin = "https://mcp.example.com", resource = origin+"/mcp";
const callback = "https://chatgpt.com/connector_platform_oauth_redirect";
const verifier = "v".repeat(64);
const challenge = createHash("sha256").update(verifier).digest("base64url");
const bindings = {PUBLIC_MCP_URL:resource,UPSTREAM_MCP_URL:"https://private-mcp.example.com/mcp",
  GITHUB_OWNER_ID:"12345",GITHUB_CLIENT_ID:"fixture-client",GITHUB_CLIENT_SECRET:"fixture-not-a-secret",
  CHATGPT_REDIRECT_URI:callback,REMOTE_WRITE_ENABLED:"true",CF_ACCESS_CLIENT_ID:"fixture-service",
  CF_ACCESS_CLIENT_SECRET:"fixture-service-secret",UPSTREAM_CLIENT_TOKEN:"fixture-"+ "x".repeat(40)};
test("real OAuth provider + mocked GitHub and isolated upstream", async () => {
  let githubID=12345, forwarded=0, last;
  const mf = new Miniflare({modules:true,scriptPath:"dist/worker.js",compatibilityDate:"2026-07-30",
    kvNamespaces:["OAUTH_KV"],bindings,
    outboundService:async req => {
      const url = new URL(req.url);
      if(url.href==="https://github.com/login/oauth/access_token"){
        const f=new URLSearchParams(await req.text());assert.equal(f.get("code"),"fixture-code");assert.ok(f.get("code_verifier").length>=43);
        return Response.json({access_token:"fixture-github-identity",token_type:"bearer"});
      }
      if(url.href==="https://api.github.com/user"){
        assert.equal(req.headers.get("authorization"),"Bearer fixture-github-identity");return Response.json({id:githubID});
      }
      if(url.href===bindings.UPSTREAM_MCP_URL){
        forwarded++;assert.equal(req.headers.get("x-mcp-client-token"),bindings.UPSTREAM_CLIENT_TOKEN);
        assert.equal(req.headers.get("cf-access-client-id"),bindings.CF_ACCESS_CLIENT_ID);
        assert.equal(req.headers.get("authorization"),null);assert.equal(req.headers.get("cookie"),null);
        last=await req.json();
        if(last.method==="tools/list")return Response.json({jsonrpc:"2.0",id:last.id,result:{tools:[{name:"get_task"},{name:"prepare_operation"},{name:"unknown_future_tool"}]}});
        return Response.json({jsonrpc:"2.0",id:last.id,result:{content:[{type:"text",text:"fixture"}]}});
      }
      throw new Error("Unexpected outbound request: "+url.origin);
    }});
  const get=(path,init={})=>mf.dispatchFetch(origin+path,{redirect:"manual",...init});
  const post=(path,body,headers={})=>get(path,{method:"POST",headers:{"Content-Type":"application/x-www-form-urlencoded",...headers},body:new URLSearchParams(body)});
  const cookies=new Map();
  function remember(r){for(const c of r.headers.getSetCookie()){const [kv]=c.split(";");const i=kv.indexOf("=");cookies.set(kv.slice(0,i),kv.slice(i+1));}}
  const cookie=()=>[...cookies].map(([k,v])=>k+"="+v).join("; ");
  try{
    const unauth=await get("/mcp",{method:"POST",headers:{"Content-Type":"application/json"},body:"{}"});
    assert.equal(unauth.status,401);assert.match(unauth.headers.get("www-authenticate"),/resource_metadata/);
    const meta=await (await get("/.well-known/oauth-protected-resource/mcp")).json();
    assert.equal(meta.resource,resource);assert.deepEqual(meta.authorization_servers,[origin]);
    const as=await (await get("/.well-known/oauth-authorization-server")).json();
    assert.equal(as.issuer,origin);assert.ok(as.code_challenge_methods_supported.includes("S256"));
    const register=await get("/register",{method:"POST",headers:{"Content-Type":"application/json"},body:JSON.stringify({client_name:"Fixture",redirect_uris:[callback],token_endpoint_auth_method:"none",grant_types:["authorization_code","refresh_token"],response_types:["code"]})});
    assert.ok(register.status===201||register.status===200,await register.clone().text());
    const client=(await register.json()).client_id;assert.ok(client);
    const rejected=await get("/register",{method:"POST",headers:{"Content-Type":"application/json"},body:JSON.stringify({redirect_uris:["https://evil.example/callback"]})});
    assert.ok(rejected.status>=400);
    function authURL(scope,extra={}) {return "/authorize?"+new URLSearchParams({client_id:client,redirect_uri:callback,response_type:"code",resource,scope,state:"fixture-state",code_challenge:challenge,code_challenge_method:"S256",...extra});}
    const bad=await get(authURL("mcp:read",{code_challenge_method:"plain"}));
    assert.ok(bad.status>=400||new URL(bad.headers.get("location")).searchParams.has("error"));
    const wrongAudience=await get(authURL("mcp:read",{resource:"https://other.example.com/mcp"}));
    assert.ok(wrongAudience.status>=400||new URL(wrongAudience.headers.get("location")).searchParams.has("error"));
    let lastTokenBody;
    async function authorize(scope,owner=true){
      cookies.clear();
      const consent=await get(authURL(scope));assert.equal(consent.status,200,await consent.clone().text());
      remember(consent);const handle=(await consent.text()).match(/name="handle" value="([^"]+)"/)[1];
      const forged=await post("/authorize",{handle,decision:"approve"},{Origin:origin});
      assert.equal(forged.status,400);
      const approved=await post("/authorize",{handle,decision:"approve"},{Origin:origin,Cookie:cookie()});
      assert.equal(approved.status,302,await approved.clone().text());remember(approved);
      const gh=new URL(approved.headers.get("location"));assert.equal(gh.origin,"https://github.com");
      assert.equal(gh.searchParams.get("code_challenge_method"),"S256");
      const cb="/github/callback?"+new URLSearchParams({code:"fixture-code",state:gh.searchParams.get("state")});
      const badcb=await get(cb);assert.equal(badcb.status,400);
      githubID=owner?12345:12346;
      const finish=await get(cb,{headers:{Cookie:cookie()}});assert.equal(finish.status,302,await finish.clone().text());
      const result=new URL(finish.headers.get("location"));assert.equal(result.origin,"https://chatgpt.com");assert.equal(result.searchParams.get("state"),"fixture-state");
      if(!owner){assert.equal(result.searchParams.get("error"),"access_denied");return null;}
      const code=result.searchParams.get("code");assert.ok(code);
      const tokenBody={grant_type:"authorization_code",client_id:client,code,redirect_uri:callback,resource,code_verifier:verifier};
      const exchanged=await post("/token",tokenBody);assert.equal(exchanged.status,200,await exchanged.clone().text());
      const tok=await exchanged.json();assert.ok(tok.access_token);
      lastTokenBody=tokenBody;
      return tok;
    }
    await authorize("mcp:read",false);
    const readTokens=await authorize("mcp:read");
    const rpc=(token,msg,headers={})=>get("/mcp",{method:"POST",headers:{Authorization:"Bearer "+token,"Content-Type":"application/json","Accept":"application/json, text/event-stream",...headers},body:JSON.stringify({jsonrpc:"2.0",id:1,...msg})});
    assert.ok(readTokens.refresh_token);
    const refreshBody={grant_type:"refresh_token",client_id:client,refresh_token:readTokens.refresh_token,resource};
    const refreshedOnce=await post("/token",refreshBody);assert.equal(refreshedOnce.status,200,await refreshedOnce.clone().text());
    const tokensOnce=await refreshedOnce.json();assert.ok(tokensOnce.access_token);assert.ok(tokensOnce.refresh_token);
    assert.notEqual(tokensOnce.refresh_token,readTokens.refresh_token);
    const refreshedTwice=await post("/token",{...refreshBody,refresh_token:tokensOnce.refresh_token});assert.equal(refreshedTwice.status,200,await refreshedTwice.clone().text());
    const tokensTwice=await refreshedTwice.json();assert.ok(tokensTwice.access_token);assert.ok(tokensTwice.refresh_token);
    assert.notEqual(tokensTwice.refresh_token,tokensOnce.refresh_token);
    const read=tokensTwice.access_token;
    const staleRefresh=await post("/token",refreshBody);assert.ok(staleRefresh.status>=400);
    const badToken=await rpc("invalid",{method:"tools/list"});assert.equal(badToken.status,401);
    const list=await rpc(read,{method:"tools/list"});assert.equal(list.status,200,await list.clone().text());
    const tools=(await list.json()).result.tools;assert.deepEqual(tools.map(t=>t.name),["get_task","prepare_operation"]);
    assert.deepEqual(tools[0].securitySchemes[0].scopes,["mcp:read"]);
    assert.deepEqual(tools[1].securitySchemes[0].scopes,["mcp:read","mcp:write"]);
    const count=forwarded;
    const foreignOrigin=await rpc(read,{method:"tools/list"},{Origin:"https://evil.example"});assert.equal(foreignOrigin.status,403);assert.equal(forwarded,count);
    const deny=await rpc(read,{method:"tools/call",params:{name:"prepare_operation"}});assert.equal(deny.status,403);assert.equal(forwarded,count);
    const unknown=await rpc(read,{method:"tools/call",params:{name:"unknown_future_tool"}});assert.equal(unknown.status,403);assert.equal(forwarded,count);
    const ambiguous=await rpc(read,{method:"tools/call",params:{name:"get_task",Name:"execute_operation"}});assert.equal(ambiguous.status,400);assert.equal(forwarded,count);
    const session=await rpc(read,{method:"tools/list"},{"Mcp-Session-Id":"stolen"});assert.equal(session.status,400);
    const query=await rpc(read,{method:"tools/call",params:{name:"get_task",arguments:{id:"fixture"}}},{Cookie:"untrusted=1","X-MCP-Client-Token":"evil"});
    assert.equal(query.status,200);assert.equal(last.params.name,"get_task");
    const replay=await post("/token",lastTokenBody);assert.ok(replay.status>=400);
    assert.equal((await rpc(read,{method:"tools/list"})).status,401);
    const writeTokens=await authorize("mcp:read mcp:write");
    const write=writeTokens.access_token;
    const prep=await rpc(write,{method:"tools/call",params:{name:"prepare_operation",arguments:{fixture:true}}});
    assert.equal(prep.status,200);assert.equal(last.params.name,"prepare_operation");
    const forgedScope=await rpc("not-a-token",{method:"tools/call",params:{name:"execute_operation"}});assert.equal(forgedScope.status,401);
  } finally { await mf.dispose(); }
});

test("remote writing is unavailable when the configured default is read-only", async () => {
  const sample=await readFile(new URL("./wrangler.example.jsonc",import.meta.url),"utf8");
  assert.match(sample,/"REMOTE_WRITE_ENABLED"\s*:\s*"false"/);
  let outbound=0;
  const mf=new Miniflare({modules:true,scriptPath:"dist/worker.js",compatibilityDate:"2026-07-30",
    kvNamespaces:["OAUTH_KV"],bindings:{...bindings,REMOTE_WRITE_ENABLED:"false"},
    outboundService:async req=>{outbound++;throw new Error("unexpected outbound request: "+new URL(req.url).origin);}
  });
  const get=(path,init={})=>mf.dispatchFetch(origin+path,{redirect:"manual",...init});
  try{
    const as=await (await get("/.well-known/oauth-authorization-server")).json();
    assert.deepEqual(as.scopes_supported,["mcp:read"]);
    const unauthorized=await get("/mcp",{method:"POST",headers:{"Content-Type":"application/json"},body:"{}"});
    assert.equal(unauthorized.status,401);
    const challenge=unauthorized.headers.get("www-authenticate")||"";
    assert.match(challenge,/scope="mcp:read"/);
    assert.doesNotMatch(challenge,/mcp:write/);
    const registration=await get("/register",{method:"POST",headers:{"Content-Type":"application/json"},
      body:JSON.stringify({client_name:"Read-only fixture",redirect_uris:[callback],token_endpoint_auth_method:"none",
        grant_types:["authorization_code","refresh_token"],response_types:["code"]})});
    assert.ok(registration.status===201||registration.status===200,await registration.clone().text());
    const client=(await registration.json()).client_id;assert.ok(client);
    const writeAuth=await get("/authorize?"+new URLSearchParams({client_id:client,redirect_uri:callback,
      response_type:"code",resource,scope:"mcp:read mcp:write",state:"read-only-state",
      code_challenge:challenge,code_challenge_method:"S256"}));
    const location=writeAuth.headers.get("location");
    assert.ok(writeAuth.status>=400||(location!==null&&new URL(location).searchParams.has("error")));
    assert.equal(outbound,0);
  } finally { await mf.dispose(); }
});

test("Gemini OAuth mode allows Google redirect prefixes and preserves ChatGPT compatibility", async () => {
  const googleRedirect = "https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp-123";
  const googleSandboxRedirect = "https://oauth-redirect-sandbox.googleusercontent.com/a/test-app";
  const invalidRedirects = [
    "https://oauth-redirect.googleusercontent.com/other/123",
    "https://oauth-redirect.googleusercontent.com/r/",
    "https://oauth-redirect.googleusercontent.com/r/../evil",
    "https://oauth-redirect.googleusercontent.com/r/abc?evil=1",
    "https://evil.example/r/123"
  ];
  const registerRequest = (instance, redirectUris) => instance.dispatchFetch(origin + "/register", {
    method: "POST",
    headers: {"Content-Type":"application/json"},
    body: JSON.stringify({client_name:"Fixture",redirect_uris:redirectUris,token_endpoint_auth_method:"none",grant_types:["authorization_code","refresh_token"],response_types:["code"]})
  });

  // 默认模式（未开启 GEMINI_OAUTH_ENABLED）：Google 回调必须被拒绝。
  const defaultMf = new Miniflare({modules:true,scriptPath:"dist/worker.js",compatibilityDate:"2026-07-30",
    kvNamespaces:["OAUTH_KV"],bindings,
    outboundService:async () => { throw new Error("unexpected outbound request"); }});
  try {
    const rejected = await registerRequest(defaultMf, [googleRedirect]);
    assert.ok(rejected.status >= 400, await rejected.clone().text());
  } finally { await defaultMf.dispose(); }

  let githubID = 12345, forwarded = 0, last;
  const mf = new Miniflare({modules:true,scriptPath:"dist/worker.js",compatibilityDate:"2026-07-30",
    kvNamespaces:["OAUTH_KV"],bindings:{...bindings,GEMINI_OAUTH_ENABLED:"true"},
    outboundService:async req => {
      const url = new URL(req.url);
      if (url.href === "https://github.com/login/oauth/access_token") {
        const f = new URLSearchParams(await req.text());
        assert.equal(f.get("code"), "fixture-code");
        assert.ok(f.get("code_verifier").length >= 43);
        return Response.json({access_token:"fixture-github-identity",token_type:"bearer"});
      }
      if (url.href === "https://api.github.com/user") {
        assert.equal(req.headers.get("authorization"), "Bearer fixture-github-identity");
        return Response.json({id:githubID});
      }
      if (url.href === bindings.UPSTREAM_MCP_URL) {
        forwarded++;
        assert.equal(req.headers.get("x-mcp-client-token"), bindings.UPSTREAM_CLIENT_TOKEN);
        assert.equal(req.headers.get("authorization"), null);
        assert.equal(req.headers.get("cookie"), null);
        last = await req.json();
        if (last.method === "tools/list") return Response.json({jsonrpc:"2.0",id:last.id,result:{tools:[{name:"get_task"}]}});
        return Response.json({jsonrpc:"2.0",id:last.id,result:{content:[{type:"text",text:"fixture"}]}});
      }
      throw new Error("Unexpected outbound request: " + url.origin);
    }});
  const get=(path,init={})=>mf.dispatchFetch(origin+path,{redirect:"manual",...init});
  const post=(path,body,headers={})=>get(path,{method:"POST",headers:{"Content-Type":"application/x-www-form-urlencoded",...headers},body:new URLSearchParams(body)});
  const cookies=new Map();
  function remember(r){for(const c of r.headers.getSetCookie()){const [kv]=c.split(";");const i=kv.indexOf("=");cookies.set(kv.slice(0,i),kv.slice(i+1));}}
  const cookie=()=>[...cookies].map(([k,v])=>k+"="+v).join("; ");
  async function registerClient(redirectUris) {
    const response = await registerRequest(mf, redirectUris);
    assert.ok(response.status===201||response.status===200, await response.clone().text());
    return (await response.json()).client_id;
  }
  async function authorize(clientId, redirectUri) {
    cookies.clear();
    const authPath = "/authorize?"+new URLSearchParams({client_id:clientId,redirect_uri:redirectUri,response_type:"code",resource,scope:"mcp:read",state:"gemini-state",code_challenge:challenge,code_challenge_method:"S256"});
    const consent = await get(authPath);
    assert.equal(consent.status,200,await consent.clone().text());
    remember(consent);
    const handle=(await consent.text()).match(/name="handle" value="([^"]+)"/)[1];
    const approved = await post("/authorize",{handle,decision:"approve"},{Origin:origin,Cookie:cookie()});
    assert.equal(approved.status,302,await approved.clone().text());
    remember(approved);
    const gh = new URL(approved.headers.get("location"));
    assert.equal(gh.origin,"https://github.com");
    const cb="/github/callback?"+new URLSearchParams({code:"fixture-code",state:gh.searchParams.get("state")});
    const finish = await get(cb,{headers:{Cookie:cookie()}});
    assert.equal(finish.status,302,await finish.clone().text());
    const result = new URL(finish.headers.get("location"));
    assert.equal(result.origin, new URL(redirectUri).origin);
    assert.equal(result.searchParams.get("state"),"gemini-state");
    const code = result.searchParams.get("code");
    assert.ok(code);
    const exchanged = await post("/token",{grant_type:"authorization_code",client_id:clientId,code,redirect_uri:redirectUri,resource,code_verifier:verifier});
    assert.equal(exchanged.status,200,await exchanged.clone().text());
    const tokens = await exchanged.json();
    assert.ok(tokens.access_token);
    return tokens.access_token;
  }
  const mcpCall = (token, originHeader) => get("/mcp",{method:"POST",headers:{Authorization:"Bearer "+token,"Content-Type":"application/json","Accept":"application/json, text/event-stream",Origin:originHeader},body:JSON.stringify({jsonrpc:"2.0",id:1,method:"tools/list"})});
  try {
    const metadataResponse = await get("/.well-known/oauth-authorization-server");
    assert.equal(metadataResponse.status,200);
    const metadata = await metadataResponse.json();
    assert.ok(metadata.response_types_supported.includes("code"));
    assert.ok(metadata.registration_endpoint);

    const clientId = await registerClient([googleRedirect, googleSandboxRedirect]);
    const accessToken = await authorize(clientId, googleRedirect);
    const geminiCall = await mcpCall(accessToken, "https://gemini.google.com");
    assert.equal(geminiCall.status,200,await geminiCall.clone().text());
    assert.deepEqual((await geminiCall.json()).result.tools.map(t=>t.name),["get_task"]);

    for (const bad of invalidRedirects) {
      const rejected = await registerRequest(mf, [bad]);
      assert.ok(rejected.status>=400, `expected rejection for ${bad}`);
    }
    const badOrigin = await mcpCall(accessToken, "https://evil.example");
    assert.equal(badOrigin.status,403);

    const chatgptClient = await registerClient([callback]);
    const chatgptToken = await authorize(chatgptClient, callback);
    const chatgptCall = await mcpCall(chatgptToken, "https://chatgpt.com");
    assert.equal(chatgptCall.status,200,await chatgptCall.clone().text());
    assert.deepEqual((await chatgptCall.json()).result.tools.map(t=>t.name),["get_task"]);
  } finally { await mf.dispose(); }
});
