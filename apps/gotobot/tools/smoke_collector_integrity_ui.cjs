// Offline UI smoke: the HTML and JS are served by the local candidate.
// Every API request is intercepted; no external service or delivery is used.
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const base = process.env.TGBOT_VISUAL_BASE || '';
const destination = process.env.TGBOT_SCREENSHOT_DIR;
if (!/^http:\/\/(127\.0\.0\.1|localhost):\d+$/.test(base)) throw new Error('local preview required');
if (!destination) throw new Error('temporary screenshot directory required');
fs.mkdirSync(destination, { recursive: true });
const now = '2026-11-03T03:00:00Z';
const source = { id:'source-x', source_id:'source-x', platform:'x', account_id:'demo', handle:'demo', display_name:'测试来源', enabled:true, revision:1, state:'applied', registry_state:'applied', person_id:'person-demo', person_display_name:'测试人物', runtime:{scope:'go_collector_polling',source_key:'x:demo',native_configured:true,managed:true,polling_enabled:false,enabled_applied:false,reason:'legacy_owner_conflict'} };
const people = [{id:'person-demo',display_name:'测试人物',enabled:true,bindings:[{id:'binding-demo',source_id:'source-x',platform:'x',account_id:'demo',handle:'demo',enabled:true}]}];
function record(id, platform, state) {
  return {id,external_key:platform+':demo:'+id,source:{platform,account:'demo',content_id:id},status:'task_created',task_id:'task-'+id,text:'测试正文与附件关联',updated_at:now,pipeline:{discovery_state:'discovered',download_state:'recorded',media_count:2,downloaded_media_count:2,delivery_state:state}};
}
const collectorOverview = {configured_sources:['x:demo','melink:main'],paused_sources:['x:demo'],states:[{source_key:'x:demo',last_success_at:now},{source_key:'melink:main',cursor:'historical-cursor',last_success_at:'0001-01-01T00:00:00Z',consecutive_failures:0}],archive:[record('uncertain-x','x','uncertain'),record('partial-link','melink','partial'),record('cached-link','melink','replay_cached'),record('complete-link','melink','required_complete')],by_platform:{x:1,melink:1},by_archive_state:{task_created:4},replays:[],replay_cache:[],replay_format:{}};
async function mockAPI(page, writes) {
  await page.route('**/*', async route => {
    const request=route.request(), url=new URL(request.url());
    if(url.origin!==base)return route.abort();
    if(!url.pathname.startsWith('/api/'))return route.continue();
    const endpoint=url.pathname.replace(/^\/api\//,'');
    if(request.method()!=='GET'){writes.push(endpoint);return route.fulfill({status:405,body:'unexpected write'});}
    if(endpoint==='collectors/stream')return route.fulfill({status:200,contentType:'text/event-stream',body:'retry: 60000\n\n'});
    let value={};
    if(endpoint==='collectors/overview')value=collectorOverview;
    else if(endpoint==='collectors/archive')value=collectorOverview.archive;
    else if(endpoint==='source-options')value=[source];
    else if(endpoint==='sources/registry')value=[source];
    else if(endpoint==='people')value=people;
    else if(endpoint==='sources/x')value={enabled:true,poll_interval_minutes:15,fetch_limit:8,cooldown_minutes:60};
    else if(endpoint==='overview')value={tasks:{},task_summary:{},capabilities:{telegram_verification:false},status:'ready'};
    else if(endpoint==='showroom/overview')value={status:'ready',rooms:[]};
    else if(/^(accounts|tasks|events|delivery\/rules|notifications\/rules|collectors\/replays)/.test(endpoint))value=[];
    return route.fulfill({status:200,contentType:'application/json',body:JSON.stringify(value)});
  });
}
(async () => {
  const browser=await chromium.launch({headless:true,...(process.env.EDGE_EXE ? {executablePath:process.env.EDGE_EXE} : {})});
  const results=[];
  try {
    for(const width of [1280,390]){
      const context=await browser.newContext({viewport:{width,height:900},serviceWorkers:'block'});
      const page=await context.newPage(),errors=[],writes=[];
      page.on('pageerror',error=>errors.push(error.message));
      page.on('console',message=>{if(message.type()==='error')errors.push(message.text());});
      await mockAPI(page,writes);
      for(const routePath of ['/','/sources/x','/sources/melink']){
        const response=await page.goto(base+routePath,{waitUntil:'domcontentloaded'});
        assert.equal(response.status(),200);
        await page.getByRole('heading',{name:routePath==='/'?'运行工作台':routePath==='/sources/x'?'X':'ME LINK',exact:true}).waitFor();
        if(routePath==='/sources/x'){
          await page.getByText('旧监控仍管理此来源，Go 轮询被阻止',{exact:true}).waitFor();
          await page.getByRole('heading',{name:'Go 采集与交付证据',exact:true}).waitFor();
          assert.match(await page.locator('#recent-records').innerText(),/交付结果不确定/);
          assert.doesNotMatch(await page.locator('#recent-records').innerText(),/必要交付已完成/);
        }
        if(routePath==='/sources/melink'){
          await page.getByText('已配置 · 尚无成功检查记录',{exact:true}).waitFor();
          await page.getByText(/部分交付成功/).first().waitFor();
          const body=await page.locator('body').innerText();
          assert.match(body,/交付见目标回放记录/);
          assert.match(body,/必要交付已完成/);
          assert.doesNotMatch(body,/运行正常/);
        }
        await page.screenshot({path:path.join(destination,'collector-'+width+'-'+(routePath==='/'?'overview':routePath.split('/').pop())+'.png'),fullPage:true});
        assert.deepEqual(errors,[],JSON.stringify({routePath,width,errors}));
        assert.deepEqual(writes,[]);
        results.push({width,route:routePath,rendered:true,console_errors:0,api_writes:0});
      }
      await context.close();
    }
  } finally { await browser.close(); }
  fs.writeFileSync(path.join(destination,'collector-ui-smoke.json'),JSON.stringify({results},null,2)+'\n');
  process.stdout.write(JSON.stringify({passed:results.length,results},null,2)+'\n');
})().catch(error=>{console.error(error);process.exitCode=1;});
