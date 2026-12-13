// Mock-only UI contract test; all writes stay in in-memory fixtures.
// Run through smoke_delivery_platform_ui.py --all (local mock dashboard).
const {chromium} = require(process.env.PLAYWRIGHT_MODULE || 'playwright');
const assert = require('node:assert/strict');
const path = require('node:path');
const fs = require('node:fs');

const base = process.env.TGBOT_VISUAL_BASE || '';
const dest = process.env.TGBOT_SCREENSHOT_DIR;
if (!/^http:\/\/(127\.0\.0\.1|localhost):\d+$/.test(base)) throw new Error('local preview required');
if (!dest) throw new Error('temporary screenshot directory required');
fs.mkdirSync(dest,{recursive:true});

function model(){
  const people=[
    {id:'person-hanako',display_name:'山田 花子 / Hanako',enabled:true,bindings:[{id:'binding-hanako',source_id:'src-bound',platform:'instagram',account_id:'hanako_123',enabled:true}]},
    {id:'person-b',display_name:'新人 さくら',enabled:true,bindings:[]}
  ];
  const sources=[
    {platform:'instagram',account_id:'hanako_123',display_name:'山田 花子 / Hanako',handle:'@hanako_123',source_id:'src-bound',registry_state:'applied',enabled:true,person_id:'person-hanako',person_display_name:'山田 花子 / Hanako'},
    {platform:'instagram',account_id:'new_artist_123456789012345',display_name:'長い日本語表示名 / Long Name',handle:'@new_artist_123456789012345',source_id:'src-unbound',registry_state:'applied',enabled:true},
    {platform:'instagram',account_id:'fresh_person',display_name:'山田の長い日本語アカウント',handle:'@fresh_person',source_id:'src-new',registry_state:'pending_apply',enabled:true},
    {platform:'instagram',account_id:'race_conflict',display_name:'竞争账号',source_id:'src-conflict',registry_state:'applied',enabled:true},
    {platform:'instagram',account_id:'partial_failure',display_name:'部分失败回归',source_id:'src-partial',registry_state:'applied',enabled:true},
    {platform:'instagram',account_id:'disabled_source',display_name:'已停用登记',source_id:'src-disabled',registry_state:'disabled',enabled:false},
    {platform:'x',account_id:'x_source',display_name:'X 用户',source_id:'src-x',registry_state:'applied',enabled:true}
  ];
  return {people,sources,rules:[],calls:{bind:[],rule:[],unexpected:[]},forceRuleFailure:false};
}

async function attachMock(page,state){
  await page.route('**/*',async route=>{
    const req=route.request(),url=new URL(req.url());
    if(url.origin!==base)return route.abort();
    if(!url.pathname.startsWith('/api/'))return route.continue();
    const endpoint=url.pathname.replace(/^\/api\//,''),method=req.method();
    let body=null;try{body=req.postDataJSON();}catch{}
    const reply=async(status,value)=>route.fulfill({status,contentType:'application/json',body:JSON.stringify(value)});
    if(endpoint==='people/bind-source' && method==='POST'){
      state.calls.bind.push(body);
      const source=state.sources.find(x=>x.platform===body.platform&&x.account_id===body.account_id);
      if(!source)return reply(409,{message:'Source is not registered or configured'});
      if(body.account_id==='race_conflict')return route.fulfill({status:409,body:'Source already belongs to another person'});
      const id=body.person_id||body.new_person_id;
      if(source.person_id && source.person_id!==id)return route.fulfill({status:409,body:'Source already belongs to another person'});
      let person=state.people.find(x=>x.id===id);
      if(!person){if(!body.new_person_id)return reply(404,{message:'person missing'});person={id,display_name:body.new_person_name,enabled:true,bindings:[]};state.people.push(person);}
      const saved=!source.person_id;
      if(saved){source.person_id=id;source.person_display_name=person.display_name;person.bindings.push({id:'binding-'+source.source_id,source_id:source.source_id,platform:source.platform,account_id:source.account_id,enabled:true});}
      return reply(200,{person,bound:true,binding_saved:saved});
    }
    if(endpoint==='delivery/rules' && method==='POST'){
      state.calls.rule.push(body);
      if(state.forceRuleFailure){state.forceRuleFailure=false;return route.fulfill({status:503,body:'Injected delivery-rule write failure'});}
      state.rules.push(body);return reply(201,body);
    }
    if(method!=='GET'){state.calls.unexpected.push({endpoint,method});return reply(405,{error:'unexpected write'});}
    if(endpoint==='people')return reply(200,state.people);
    if(endpoint==='source-options'){
      const platform=new URL(req.url()).searchParams.get('platform');
      return reply(200,platform?state.sources.filter(x=>x.platform===platform):state.sources);
    }
    if(endpoint==='sources/registry')return reply(200,state.sources.filter(x=>x.source_id).map(x=>({id:x.source_id,platform:x.platform,account_id:x.account_id,display_name:x.display_name,enabled:x.enabled,state:x.registry_state,revision:1})));
    if(endpoint==='sources/instagram')return reply(200,{enabled:true,fetch_limit:8,cooldown_minutes:60});
    if(endpoint==='delivery/rules')return reply(200,state.rules);
    if(endpoint==='accounts/targets'||endpoint==='accounts'||endpoint==='accounts/openlist-targets')return reply(200,[]);
    if(endpoint==='overview')return reply(200,{capabilities:{telegram_verification:false}});
    if(endpoint==='notifications/rules'||endpoint==='tasks'||endpoint==='events')return reply(200,[]);
    return reply(200,{});
  });
}

async function openRule(page){
  await page.goto(base+'/delivery',{waitUntil:'domcontentloaded'});
  await page.locator("#delivery-platform-nav button[data-platform='instagram']").click();
  const editor=page.locator('#delivery-rule-editor');
  await page.locator('#delivery-add-rule').click();
  const form=page.locator('#delivery-rule-form');
  const platform=form.locator('#delivery-source-platform');
  const account=form.locator('#delivery-source-account');
  const person=form.locator('#delivery-source-person');
  assert.equal(await platform.inputValue(),'instagram');
  return {editor,form,platform,account,person};
}

function elements(page){return page.locator('#delivery-rule-form');}
async function save(page,message='交付规则已保存'){
  await elements(page).getByRole('button',{name:'保存交付规则'}).click();
  await page.locator('.notice').filter({hasText:message}).waitFor({state:'visible'});
  await page.waitForFunction(()=>!document.querySelector('#delivery-rule-form button[type=submit]')?.disabled);
}

(async()=>{
  const browser=await chromium.launch({headless:true,...(process.env.EDGE_EXE ? {executablePath:process.env.EDGE_EXE} : {})});
  const results=[];
  try{
    for(const width of [1280,390]){
      const state=model();
      const context=await browser.newContext({viewport:{width,height:844},serviceWorkers:'block'}),page=await context.newPage(),errors=[];
      page.on('pageerror',err=>errors.push(err.message));
      await attachMock(page,state);
      let ui=await openRule(page);
      let optionText=await ui.account.locator('option').allTextContents();
      assert(optionText.some(x=>x.includes('hanako_123')),'registered Instagram account missing');
      assert(optionText.some(x=>x.includes('new_artist_123456789012345')),'unbound Instagram account missing');
      assert(!optionText.some(x=>x.includes('x_source')),'other platform leaked into Instagram');
      const fields=await ui.form.locator('#delivery-source-platform, #delivery-source-account, #delivery-source-person').evaluateAll(nodes=>nodes.map(n=>n.id));
      assert.deepEqual(fields,['delivery-source-platform','delivery-source-account','delivery-source-person']);
      await ui.account.selectOption('hanako_123');
      assert.equal(await ui.person.inputValue(),'person-hanako');
      assert(await ui.person.isDisabled(),'existing person should be locked');
      assert.equal(state.calls.bind.length,0,'account selection must not mutate People');
      await page.screenshot({path:path.join(dest,`delivery-registered-${width}.png`),fullPage:true});

      await save(page);
      assert.equal(state.calls.bind.length,0,'saving an existing binding must not rewrite People');
      assert.equal(state.calls.rule.length,1,'saving existing binding must persist a rule');
      ui=await openRule(page);

      await ui.account.selectOption('new_artist_123456789012345');
      assert(!(await ui.person.isDisabled()),'unbound account cannot require a person before selection');
      await ui.person.selectOption('person-b');
      await save(page);
      assert.equal(state.calls.bind.length,1);
      assert.equal(state.calls.rule.length,2);
      assert.equal(state.sources.find(x=>x.account_id==='new_artist_123456789012345').person_id,'person-b');
      await page.reload({waitUntil:'domcontentloaded'});
      ui=await openRule(page);
      await ui.account.selectOption('new_artist_123456789012345');
      assert.equal(await ui.person.inputValue(),'person-b','binding lost on reload');

      await page.goto(base+'/people',{waitUntil:'domcontentloaded'});
      const personCard=page.locator('.person-card').filter({hasText:'新人 さくら'});
      await personCard.locator('.person-bindings summary').click();
      assert((await personCard.innerText()).includes('new_artist_123456789012345'),'People page did not read the binding');
      await page.goto(base+'/sources/instagram',{waitUntil:'domcontentloaded'});
      const sourceCard=page.locator('#monitored-objects .entity-card').filter({hasText:'Long Name'});
      assert((await sourceCard.innerText()).includes('新人 さくら'),'source page did not read the same binding');
      ui=await openRule(page);

      await ui.account.selectOption('fresh_person');
      await ui.person.selectOption('__new__');
      await ui.form.locator('input[placeholder="人物显示名称"]').fill('新建 山田 / Hana');
      await save(page);
      assert(state.people.some(x=>x.display_name==='新建 山田 / Hana'),'new person not created');
      assert.equal(state.calls.rule.length,3);

      ui=await openRule(page);
      await ui.account.selectOption('race_conflict');
      await ui.person.selectOption('person-b');
      const ruleBefore=state.calls.rule.length;
      await save(page,'人物绑定未保存');
      assert.equal(state.calls.rule.length,ruleBefore,'rule must not save after binding conflict');
      assert(await ui.editor.isVisible(),'conflict must leave editor available');

      ui=await openRule(page);
      await ui.account.selectOption('partial_failure');
      await ui.person.selectOption('person-b');
      state.forceRuleFailure=true;
      await save(page,'全局人物绑定已保存，但交付规则未确认保存');
      assert(await ui.editor.isVisible(),'partial failure must leave editor available');
      assert.equal(state.sources.find(x=>x.account_id==='partial_failure').person_id,'person-b');
      await page.screenshot({path:path.join(dest,`delivery-partial-${width}.png`),fullPage:true});
      const bindsBeforeRetry=state.calls.bind.length;
      await save(page);
      assert.equal(state.calls.rule.length,ruleBefore+2,'retry must save rule once after failure');
      assert.equal(state.calls.bind.length,bindsBeforeRetry,'retry must not rewrite the saved binding');
      assert.equal(state.rules.filter(rule=>rule.room_key==='partial_failure').length,1);
      assert.deepEqual(state.calls.unexpected,[]);
      assert(!errors.length,'JavaScript error: '+errors.join('; '));
      const overflow=await page.evaluate(()=>document.documentElement.scrollWidth-document.documentElement.clientWidth);
      assert(overflow<=2,'horizontal overflow: '+overflow);
      results.push({viewport:width,sourceOptions:optionText.length,bindCalls:state.calls.bind.length,ruleCalls:state.calls.rule.length,pageErrors:errors,horizontalOverflow:overflow,scenario:'bound, unbound, new, conflict, reload, partial-failure-retry'});
      await context.close();
    }
  }finally{await browser.close();}
  console.log(JSON.stringify({results},null,2));
})().catch(error=>{console.error(error.stack||error);process.exitCode=1;});
