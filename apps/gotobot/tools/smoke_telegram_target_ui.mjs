// Dependency-free desktop/mobile browser smoke test for the real Dashboard JS.
// All APIs are mocked on localhost; this never touches a Telegram account or VPS.
// Run: node tools/smoke_telegram_target_ui.mjs
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { readFile, mkdtemp, rm } from 'node:fs/promises';
import { createServer } from 'node:http';
import os from 'node:os';
import path from 'node:path';
import { setTimeout as sleep } from 'node:timers/promises';
import { fileURLToPath } from 'node:url';

const directory = path.dirname(fileURLToPath(import.meta.url));
const js = await readFile(path.join(directory, '../internal/server/ops/web/dashboard.js'));
const css = await readFile(path.join(directory, '../internal/server/ops/web/dashboard.css'));
const targets = new Map();
const writes = [];

function respond(res, code, body) {
  res.writeHead(code, {'Content-Type': 'application/json; charset=utf-8'});
  res.end(JSON.stringify(body));
}

const server = createServer(async (req, res) => {
  const pathname = new URL(req.url, 'http://localhost').pathname;
  if (pathname === '/delivery') {
    res.writeHead(200, {'Content-Type': 'text/html; charset=utf-8'});
    res.end('<!doctype html><html><head><meta name="viewport" content="width=device-width, initial-scale=1"><link rel="stylesheet" href="/dashboard.css"></head><body><div id="app"></div><script>const opsCsrf="smoke-csrf";</script><script src="/dashboard.js"></script></body></html>');
    return;
  }
  if (pathname === '/dashboard.js' || pathname === '/dashboard.css') {
    res.writeHead(200, {'Content-Type': pathname.endsWith('.js') ? 'text/javascript; charset=utf-8' : 'text/css; charset=utf-8'});
    res.end(pathname.endsWith('.js') ? js : css);
    return;
  }
  if (!pathname.startsWith('/api/')) { res.writeHead(204).end(); return; }
  const endpoint = pathname.slice('/api/'.length);
  const chunks = [];
  for await (const chunk of req) chunks.push(chunk);
  const body = chunks.length ? JSON.parse(Buffer.concat(chunks).toString()) : {};
  if (req.method !== 'GET') {
    assert.equal(req.headers['x-csrf-token'], 'smoke-csrf');
    writes.push({method: req.method, endpoint, body});
  }
  if (endpoint === 'accounts/targets' && req.method === 'GET') {
    respond(res, 200, [...targets.values()]);
  } else if (endpoint === 'accounts/targets' && req.method === 'POST') {
    const target = {...body, enabled: false, verification: 'pending_verification'};
    targets.set(body.id, target);
    respond(res, 201, target);
  } else if (/^accounts\/targets\/[^/]+$/.test(endpoint) && req.method === 'PUT') {
    const id = decodeURIComponent(endpoint.split('/')[2]);
    const original = targets.get(id);
    if (!original) { respond(res, 404, {error:'missing target'}); return; }
    const changed = original.chat_id !== body.chat_id;
    const next = {...original, ...body, enabled: changed ? false : original.enabled, verification: changed ? 'pending_verification' : original.verification};
    targets.set(id, next);
    respond(res, 200, next);
  } else if (/^accounts\/targets\/[^/]+\/verify$/.test(endpoint) && req.method === 'POST') {
    const id = decodeURIComponent(endpoint.split('/')[2]);
    const original = targets.get(id);
    if (!original) { respond(res, 404, {error:'missing target'}); return; }
    const next = {...original, enabled:true, verification:'verified'};
    targets.set(id, next);
    respond(res, 200, next);
  } else if (endpoint === 'overview') {
    respond(res, 200, {capabilities:{telegram_verification:true}});
  } else if (['delivery/rules', 'accounts', 'people', 'source-options'].includes(endpoint)) {
    respond(res, 200, []);
  } else {
    respond(res, 404, {error:'unmocked API: ' + endpoint});
  }
});

let chrome;
let socket;
let profile;
try {
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const url = `http://127.0.0.1:${server.address().port}/delivery`;
  profile = await mkdtemp(path.join(os.tmpdir(), 'tg-target-cdp-'));
  const browser = process.env.CHROME_PATH || (process.platform === 'win32'
    ? 'C:\\Program Files (x86)\\Microsoft\\Edge\\Application\\msedge.exe'
    : 'google-chrome');
  // Match Playwright's Chromium launch on the isolated Linux runner. The only
  // content this process opens is the local synthetic fixture.
  const runnerArgs = process.platform === 'linux' && process.env.GITHUB_ACTIONS === 'true'
    ? ['--no-sandbox'] : [];
  let browserErrors = '';
  chrome = spawn(browser, [
    '--headless=new', '--disable-gpu', '--no-first-run', '--no-default-browser-check',
    '--disable-extensions', '--disable-background-networking', '--remote-allow-origins=*',
    ...runnerArgs, '--remote-debugging-port=0', `--user-data-dir=${profile}`, 'about:blank',
  ], {stdio: ['ignore', 'ignore', 'pipe'], windowsHide: true});
  chrome.stderr.setEncoding('utf8').on('data', text => {
    browserErrors = (browserErrors + text).slice(-4096);
  });

  let port;
  for (let n=0; n<100; n++) {
    try { port = Number((await readFile(path.join(profile, 'DevToolsActivePort'), 'utf8')).split('\n')[0]); break; }
    catch {
      if (chrome.exitCode !== null) break;
      await sleep(100);
    }
  }
  assert.ok(port, `headless browser did not open its debugging port: ${browserErrors}`);
  const pages = await (await fetch(`http://127.0.0.1:${port}/json/list`)).json();
  const page = pages.find(p => p.type === 'page');
  assert.ok(page, 'headless browser did not expose a page');
  socket = new WebSocket(page.webSocketDebuggerUrl);
  await new Promise((resolve, reject) => {
    socket.addEventListener('open', resolve, {once:true});
    socket.addEventListener('error', reject, {once:true});
  });
  let sequence = 0;
  const pending = new Map();
  const exceptions = [];
  socket.addEventListener('message', event => {
    const message = JSON.parse(event.data);
    if (message.method === 'Runtime.exceptionThrown') exceptions.push(message.params.exceptionDetails.text);
    if (message.id && pending.has(message.id)) {
      const settle = pending.get(message.id);
      pending.delete(message.id);
      message.error ? settle.reject(new Error(message.error.message)) : settle.resolve(message.result);
    }
  });
  function send(method, params={}) {
    const id=++sequence;
    return new Promise((resolve, reject) => {
      pending.set(id, {resolve,reject});
      socket.send(JSON.stringify({id,method,params}));
    });
  }
  async function evaluate(expression) {
    const output = await send('Runtime.evaluate', {expression,returnByValue:true,awaitPromise:true});
    if (output.exceptionDetails) throw new Error(output.exceptionDetails.text + ': ' + (output.result?.description || ''));
    return output.result?.value;
  }
  async function until(expression, description) {
    for (let n=0; n<100; n++) {
      if (await evaluate(expression)) return;
      await sleep(60);
    }
    throw new Error('timed out: '+description+'; notice='+await evaluate('document.querySelector(".notice")?.textContent'));
  }
  await send('Page.enable');
  await send('Runtime.enable');
  for (const {name,width,height,mobile} of [
    {name:'desktop',width:1280,height:800,mobile:false},
    {name:'mobile',width:390,height:844,mobile:true},
  ]) {
    await send('Emulation.setDeviceMetricsOverride', {width,height,deviceScaleFactor:mobile?2:1,mobile});
    await send('Page.navigate', {url});
    await until('Boolean([...document.forms].find(f => f.textContent.includes("目标标识")))', name+' form');
    const id='smoke-'+name;
    const targetName='Smoke '+name;
    const create = `(()=>{const f=[...document.forms].find(f=>f.textContent.includes('目标标识'));f.closest('details').open=true;const i=f.querySelectorAll('input');i[0].value=${JSON.stringify(id)};i[1].value='-1001234';i[2].value=${JSON.stringify(targetName)};f.dispatchEvent(new Event('submit',{bubbles:true,cancelable:true}));return true})()`;
    assert.equal(await evaluate(create), true);
    await until(`document.querySelector('.notice')?.textContent.includes('Telegram 目标已保存') && [...document.querySelectorAll('article.entity-card h3')].some(n=>n.textContent===${JSON.stringify(targetName)})`, name+' create success');
    assert.equal(writes.filter(w=>w.method==='POST' && w.endpoint==='accounts/targets' && w.body.id===id).length,1,'create must issue exactly one POST');
    const verify = `(()=>{const card=[...document.querySelectorAll('article.entity-card')].find(c=>c.querySelector('h3')?.textContent===${JSON.stringify(targetName)});const b=[...card.querySelectorAll('button')].find(b=>b.textContent==='发送验证消息');if(!b)throw Error('verify button missing');b.click();return true})()`;
    assert.equal(await evaluate(verify),true);
    await until(`document.querySelector('.notice')?.textContent.includes('目标验证成功') && [...document.querySelectorAll('article.entity-card')].some(c=>c.querySelector('h3')?.textContent===${JSON.stringify(targetName)} && c.textContent.includes('verified'))`,name+' verify success');
    const edit = `(()=>{const card=[...document.querySelectorAll('article.entity-card')].find(c=>c.querySelector('h3')?.textContent===${JSON.stringify(targetName)});const b=[...card.querySelectorAll('button')].find(b=>b.textContent==='编辑');b.click();const f=[...document.forms].find(f=>f.textContent.includes('目标标识'));const i=f.querySelectorAll('input');if(!i[0].readOnly)throw Error('target id editable');i[1].value='-1005678';i[2].value=${JSON.stringify(targetName+' edited')};f.dispatchEvent(new Event('submit',{bubbles:true,cancelable:true}));return true})()`;
    assert.equal(await evaluate(edit),true);
    await until(`document.querySelector('.notice')?.textContent.includes('Telegram 目标已更新') && [...document.querySelectorAll('article.entity-card h3')].some(n=>n.textContent===${JSON.stringify(targetName+' edited')})`,name+' edit success');
    assert.equal(targets.get(id)?.verification,'pending_verification','changed chat must require verification again');
    const verifyAgain=`(()=>{const card=[...document.querySelectorAll('article.entity-card')].find(c=>c.querySelector('h3')?.textContent===${JSON.stringify(targetName+' edited')});const b=[...card.querySelectorAll('button')].find(b=>b.textContent==='发送验证消息');b.click();return true})()`;
    assert.equal(await evaluate(verifyAgain),true);
    await until(`document.querySelector('.notice')?.textContent.includes('目标验证成功') && [...document.querySelectorAll('article.entity-card')].some(c=>c.querySelector('h3')?.textContent===${JSON.stringify(targetName+' edited')} && c.textContent.includes('verified'))`,name+' reverify success');
    assert.equal(writes.filter(w=>w.method==='PUT'&&w.endpoint===`accounts/targets/${id}`).length,1,'edit must use PUT');
    assert.equal(writes.filter(w=>w.method==='POST'&&w.endpoint===`accounts/targets/${id}/verify`).length,2,'verification calls should be explicit');
    console.log(`${name} PASS: create -> verify -> edit (Chat ID changed) -> reverify; no duplicate create`);
  }
  assert.deepEqual(exceptions,[],'no uncaught browser JavaScript exceptions');
  assert.equal(targets.size,2);
  console.log('PASS: browser smoke tests use mock APIs only; no existing targets touched');
} finally {
  server.close();
  server.closeAllConnections();
  if (chrome?.pid && chrome.exitCode === null && chrome.signalCode === null) {
    const exited = once(chrome, 'exit');
    if (socket?.readyState === WebSocket.OPEN) {
      socket.send(JSON.stringify({id: 0, method: 'Browser.close'}));
      await Promise.race([exited, sleep(3000, undefined, {ref: false})]);
    }
    if (chrome.exitCode === null && chrome.signalCode === null) {
      if (process.platform === 'win32') {
        const stop = spawn('taskkill.exe', ['/PID', String(chrome.pid), '/T', '/F'],
          {stdio: 'ignore', windowsHide: true});
        await once(stop, 'exit', {signal: AbortSignal.timeout(15000)});
      } else {
        chrome.kill('SIGKILL');
      }
      await Promise.race([exited, sleep(15000, undefined, {ref: false})]);
    }
  }
  socket?.close();
  if (profile) await rm(profile,{recursive:true,force:true,maxRetries:8,retryDelay:250});
}
