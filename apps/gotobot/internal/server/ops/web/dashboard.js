(function () {
  'use strict';
  const themeStorageKey = 'gotorelay.ui.theme';
  function applyTheme(value) {
    const theme = value === 'modern' ? 'modern' : 'classic';
    document.documentElement.dataset.theme = theme;
    const icon = document.querySelector('link[rel="icon"]');
    if (icon) {
      const color = theme === 'modern' ? '1F40ED' : 'C96442';
      icon.href = "data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 32 32'%3E%3Crect width='32' height='32' rx='8' fill='%23" + color + "'/%3E%3Ctext x='16' y='22' font-size='17' font-weight='700' font-family='sans-serif' fill='white' text-anchor='middle'%3EG%3C/text%3E%3C/svg%3E";
    }
    return theme;
  }
  let savedTheme = 'classic';
  try { savedTheme = window.localStorage.getItem(themeStorageKey); } catch (_) {}
  applyTheme(savedTheme);
  const app = document.getElementById('app');
  const apiBase = '/api/';
  const rawPath = window.location.pathname.replace(/\/+$/, '') || '/';
  const pageQuery = new URLSearchParams(window.location.search);
  const sourcePlatform = rawPath.indexOf('/sources/') === 0 ? decodeURIComponent(rawPath.slice('/sources/'.length)) : '';
  const personID = rawPath.indexOf('/people/') === 0 ? decodeURIComponent(rawPath.slice('/people/'.length)) : '';
  const sourcePlatforms = [
    {id:'showroom',path:'/sources/showroom',name:'Showroom',objectLabel:'房间',status:'configured',description:'录制器已接入，网站读取安全摘要。'},
    {id:'x',path:'/sources/x',name:'X',objectLabel:'人物身份',status:'configured',description:'监控身份来自 People 人物绑定；登录 Cookie 由服务器安全配置管理。'},
    {id:'instagram',path:'/sources/instagram',name:'Instagram',objectLabel:'人物身份',status:'configured',description:'监控身份来自 People 人物绑定；登录 Cookie 由服务器安全配置管理。'},
    {id:'youtube',path:'/sources/youtube',name:'YouTube',objectLabel:'人物身份',status:'configured',description:'频道身份来自 People 人物绑定；凭据由服务器安全配置管理。'},
    {id:'melink',path:'/sources/melink',name:'ME LINK',objectLabel:'授权房间',status:'configured',description:'与 JOY LINK 只共享 LINK 协议实现；服务地址、凭据、设备状态、游标与运行状态全部独立。'},
    {id:'joylink',path:'/sources/joylink',name:'JOY LINK',objectLabel:'授权房间',status:'configured',description:'复用 LINK 协议解析与重试逻辑，但使用 JOY 自己的服务地址、凭据、设备状态、游标与运行状态。'},
    {id:'tiktok',path:'/sources/tiktok',name:'TikTok',objectLabel:'账号身份',status:'configured',description:'视频、图文与媒体元数据先归档，再交给统一任务路由。'},
    {id:'tiktoklive',path:'/sources/tiktoklive',name:'TikTok Live',objectLabel:'直播间',status:'configured',description:'开播会话、TS 分段、MP4 封装和投递状态分别记录。'},
    {id:'streamlink',path:'/sources/streamlink',name:'Streamlink 通用录制',objectLabel:'直播地址',status:'configured',description:'录制 Streamlink 支持的网站或直接 HLS/DASH 地址，完成后进入统一交付链。'},
    {id:'targets',path:'/sources/targets',name:'兼容目标',objectLabel:'旧目标',status:'configured',description:'由 People 自动生成的旧 targets 兼容视图。'}
  ];
  const platformAliases = {telegram:'Telegram',x:'X（Twitter）',instagram:'Instagram',youtube:'YouTube',showroom:'Showroom',streamlink:'Streamlink 通用录制',melink:'ME LINK',joylink:'JOY LINK',tiktok:'TikTok',tiktoklive:'TikTok Live',bilibili:'哔哩哔哩',acfun:'AcFun',openlist:'OpenList'};
  function platformAlias(value){return platformAliases[value]||value||'未知平台';}
  const sourceTabs = [
    {id:'platform-overview',label:'平台概览'},
    {id:'monitored-objects',label:'监控对象'},
    {id:'detection-settings',label:'检测设置'},
    {id:'delivery-settings',label:'交付配置'},
    {id:'recent-records',label:'最近记录'}
  ];
  const pageMeta = {
    overview:{eyebrow:'Operations',title:'运行工作台',description:'开播、录制、交付、失败与系统状态的统一工作台。'},
    tasks:{eyebrow:'Media pipeline',title:'任务中心',description:'筛选任务，查看执行记录与各目标回执。'},
    recordings:{eyebrow:'Recording',title:'录制记录',description:'查看检测开播、开始录制、录制完成和文件生成状态。'},
    sources:{eyebrow:'Sources',title:'内容来源',description:'按平台管理实际监控的房间、账号和频道。'},
    source:{eyebrow:'Source platform',title:'来源详情',description:'查看平台监控对象、检测设置、交付配置和最近记录。'},
    people:{eyebrow:'People',title:'人物',description:'把同一个人物在不同平台上的身份关联起来。'},
    person:{eyebrow:'Person',title:'人物详情',description:'查看人物的平台身份、监控、交付、通知和历史。'},
    delivery:{eyebrow:'Delivery',title:'交付管理',description:'查看交付规则、任务和回执。'},
    notifications:{eyebrow:'Notifications',title:'通知中心',description:'独立管理 Telegram 日记频道和运行事件开关。'},
    history:{eyebrow:'History',title:'历史记录',description:'查看经过脱敏和合并的运行活动与管理员操作审计。'},
    accounts:{eyebrow:'Cookies',title:'Cookie 管理',description:'统一查看账号凭据、真实登录态、用途和共享池状态；采集 / 下载与投稿凭据分别管理。'},
    integrations:{eyebrow:'Integrations',title:'平台连接',description:'查看平台的检测、下载、录制、上传和认证能力。'},
    system:{eyebrow:'System',title:'系统状态',description:'查看服务入口、数据更新时间和运行边界。'}
  };
  const routeKey = rawPath === '/' ? 'overview' :
    rawPath === '/tasks' ? 'tasks' :
    rawPath === '/recordings' ? 'recordings' :
    rawPath === '/sources' ? 'sources' :
    sourcePlatform ? 'source' :
    rawPath === '/people' ? 'people' :
    personID ? 'person' :
    rawPath === '/delivery' ? 'delivery' :
    rawPath === '/notifications' ? 'notifications' :
    rawPath === '/history' ? 'history' :
    rawPath === '/accounts' ? 'accounts' :
    rawPath === '/integrations' ? 'integrations' :
    rawPath === '/system' ? 'system' : 'overview';
  // Read-only views live-refresh; form-bearing views never auto-reload. Native
  // collector views use the sanitized SSE stream instead of fixed polling.
  const collectorStreamRoute = routeKey === 'sources' || (routeKey === 'source' && ['melink','joylink','tiktok','tiktoklive'].indexOf(sourcePlatform) >= 0);
  const autoRefreshMs = routeKey === 'overview' || routeKey === 'recordings' || (routeKey === 'source' && sourcePlatform === 'showroom') ? 30000 : routeKey === 'history' || routeKey === 'system' ? 60000 : 0;
  let liveCollectorOverview = null;
  let sourcePageStatic = null;

  function node(tag, text, className) {
    const element = document.createElement(tag);
    if (text !== undefined && text !== null) element.textContent = String(text);
    if (className) element.className = className;
    return element;
  }
  const navIconPaths = {
    overview:['M4 4h6v6H4z M14 4h6v6h-6z M4 14h6v6H4z M14 14h6v6h-6z'],
    tasks:['M5 5h10 M5 12h7 M5 19h10 M17 10l4 2-4 2z'],
    recordings:['M12 7a5 5 0 1 0 0 10 5 5 0 0 0 0-10z M12 10v4'],
    sources:['M12 4 3 9l9 5 9-5-9-5z M5 13l7 4 7-4 M5 17l7 4 7-4'],
    people:['M12 12a4 4 0 1 0 0-8 4 4 0 0 0 0 8z M5 21a7 7 0 0 1 14 0'],
    delivery:['M4 12h13 M13 8l4 4-4 4 M5 5v14'],
    notifications:['M6 17h12l-2-3V9a4 4 0 0 0-8 0v5l-2 3z M10 20h4'],
    history:['M4 12a8 8 0 1 0 3-6 M4 4v5h5 M12 8v5l3 2'],
    integrations:['M8 3v5 M16 3v5 M6 8h12v3a6 6 0 0 1-12 0V8z M12 17v4'],
    accounts:['M10 11a3 3 0 1 0 0-6 3 3 0 0 0 0 6z M4 20a6 6 0 0 1 9-5 M17 14l1 1 2-1 1 2-1 2-2-1-1 1-2-2 2-2z'],
    system:['M3 12h4l2-5 4 10 2-5h6']
  };
  function navIcon(name) {
    const namespace = 'http://www.w3.org/2000/svg';
    const wrap = node('span', null, 'nav-glyph');
    const svg = document.createElementNS(namespace, 'svg');
    svg.setAttribute('aria-hidden', 'true');
    [['viewBox','0 0 24 24'],['fill','none'],['stroke','currentColor'],['stroke-width','1.8'],['stroke-linecap','round'],['stroke-linejoin','round']].forEach(function (entry) {
      svg.setAttribute(entry[0], entry[1]);
    });
    const path = document.createElementNS(namespace, 'path');
    path.setAttribute('d', navIconPaths[name] || navIconPaths.overview);
    svg.append(path);
    wrap.append(svg);
    return wrap;
  }
  function link(text, href, className) {
    const element = node('a', text, className);
    element.href = href;
    return element;
  }
  function button(text, handler, className) {
    const element = node('button', text, 'btn' + (className ? ' ' + className : ''));
    element.type = 'button';
    if (handler) element.addEventListener('click', handler);
    return element;
  }
  function submitButton(text, className) {
    const element = node('button', text, 'btn' + (className ? ' ' + className : ''));
    element.type = 'submit';
    return element;
  }
  function input(type, value, placeholder) {
    const element = document.createElement('input');
    element.type = type;
    if (value !== undefined && value !== null) element.value = value;
    if (placeholder) element.placeholder = placeholder;
    return element;
  }
  function select(options, selected) {
    const element = document.createElement('select');
    options.forEach(function (item) {
      const option = node('option', item.label);
      option.value = item.value;
      if (item.value === selected) option.selected = true;
      element.append(option);
    });
    return element;
  }
  function field(labelText, control, size) {
    const wrap = node('div', null, 'field' + (size ? ' ' + size : ''));
    const label = node('label', labelText);
    wrap.append(label, control);
    return wrap;
  }
  function checkboxField(labelText, control) {
    const wrap = node('label', null, 'check-field');
    wrap.append(control, node('span', labelText));
    return wrap;
  }
  function panel(title, description, className) {
    const section = node('section', null, 'panel' + (className ? ' ' + className : ''));
    const head = node('div', null, 'panel-head');
    const copy = node('div');
    copy.append(node('h2', title));
    if (description) copy.append(node('p', description));
    const actions = node('div', null, 'toolbar');
    head.append(copy, actions);
    const body = node('div', null, 'panel-body');
    section.append(head, body);
    return {root:section, head:head, actions:actions, body:body};
  }
  function statusPill(status, label) {
    const map = {
      done:['success','已完成'], success:['success','成功'], ready:['success','可用'], verified:['success','已验证'], active:['success','启用'], downloaded:['success','已下载'],
      pending:['warning','待处理'], pending_verification:['warning','待验证'], cleanup_pending:['warning','待清理'], cooling_down:['warning','冷却中'], stale:['warning','数据陈旧'], recording:['warning','录制中'],
      failed:['danger','失败'], unavailable:['danger','不可用'], needs_login:['danger','需登录'], disabled:['danger','已停用'],
      downloading:['info','下载中'], uploading:['info','交付中'], idle:['','空闲'], cleaned:['','已清理'], unconfigured:['','未配置'], canceled:['','已取消'], skipped:['','已跳过'], waiting:['warning','等待依赖'], uncertain:['danger','结果待对账'],
      configured:['info','已配置'], experimental:['warning','实验性'], unimplemented:['danger','未实现'], missing_credentials:['warning','缺少凭据']
    };
    const entry = map[status] || ['', label || status || '未知'];
    const liveCls = (status === 'recording' || status === 'downloading' || status === 'uploading') ? ' is-live' : '';
    return node('span', label || entry[1], 'pill' + (entry[0] ? ' ' + entry[0] : '') + liveCls);
  }
  function formatDate(value) {
    if (!value) return '—';
    const date = new Date(value);
    if (Number.isNaN(date.getTime()) || date.getUTCFullYear() === 1) return '—';
    return date.toLocaleString();
  }
  function accountDate(value){if(!value)return '—';const date=new Date(value);return Number.isNaN(date.getTime())||date.getUTCFullYear() === 1?'—':date.toLocaleString();}
  function relativeTime(value) {
    if (!value) return '—';
    const time = new Date(value).getTime();
    if (Number.isNaN(time)) return '—';
    const seconds = Math.round((Date.now() - time) / 1000);
    if (Math.abs(seconds) < 60) return Math.max(0, seconds) + ' 秒前';
    const minutes = Math.round(seconds / 60);
    if (Math.abs(minutes) < 60) return minutes + ' 分钟前';
    const hours = Math.round(minutes / 60);
    if (Math.abs(hours) < 24) return hours + ' 小时前';
    return formatDate(value);
  }
  function maskChatID(value) {
    const raw = String(value === undefined || value === null ? '' : value);
    if (!raw) return '—';
    if (raw.length <= 5) return raw.slice(0, 1) + '***';
    return raw.slice(0, 4) + '***' + raw.slice(-3);
  }
  function sourceText(task) {
    return [task.source && task.source.site, task.source && task.source.account, task.source && task.source.content_id].filter(Boolean).join(' · ') || '未知来源';
  }
  function taskLabel(task) {
    const source = sourceText(task);
    if (source !== '未知来源') return source;
    const targets = (task.deliveries || []).map(item => item.display_name || item.target_id).filter(Boolean);
    return targets.length ? targets.join('、') + ' · 交付任务' : task.id;
  }

  function platformMeta(site) {
    const raw = String(site || '').trim();
    const key = raw.toLowerCase();
    const map = {
      x:['X','plat-x'], twitter:['X','plat-x'],
      youtube:['YouTube','plat-youtube'], yt:['YouTube','plat-youtube'],
      instagram:['Instagram','plat-instagram'], ig:['Instagram','plat-instagram'],
      showroom:['Showroom','plat-showroom'],
      streamlink:['Streamlink','plat-streamlink'],
      tiktok:['TikTok','plat-tiktok'],
      bilibili:['Bilibili','plat-bilibili']
    };
    if (map[key]) return {label:map[key][0], cls:map[key][1]};
    return raw ? {label:raw, cls:''} : null;
  }

  function taskDisplayParts(task) {
    const site = task && task.source && task.source.site ? String(task.source.site).trim() : '';
    const account = task && task.source && task.source.account ? String(task.source.account).trim() : '';
    const contentId = task && task.source && task.source.content_id ? String(task.source.content_id).trim() : '';
    const full = taskLabel(task);
    let badge = platformMeta(site);
    let title = [account, contentId].filter(Boolean).join(' · ');
    if (!badge && full.indexOf(' · ') > -1) {
      const segs = full.split(' · ');
      const guessed = platformMeta(segs[0]);
      if (guessed) {
        badge = guessed;
        title = segs.slice(1).join(' · ');
      }
    }
    if (!title) title = badge ? badge.label : full;
    return {badge:badge, title:title, full:full};
  }

  function buildTaskTitleLine(task) {
    const parts = taskDisplayParts(task);
    const head = node('div', null, 'task-line-head');
    if (parts.badge) head.append(node('span', parts.badge.label, 'platform-tag' + (parts.badge.cls ? ' ' + parts.badge.cls : '')));
    const taskLink = link(parts.title, '/tasks?id=' + encodeURIComponent(task.id), 'workbench-task-link');
    taskLink.title = parts.full;
    head.append(taskLink);
    return head;
  }
  let initialRenderDone = false;
  function animateCount(el, target) {
    const num = Number(target);
    if (initialRenderDone || !Number.isFinite(num) || num <= 0 || (window.matchMedia && window.matchMedia('(prefers-reduced-motion: reduce)').matches)) {
      el.textContent = String(target);
      return;
    }
    const start = performance.now();
    const dur = Math.min(480, 220 + num * 18);
    el.textContent = '0';
    function tick(now) {
      const t = Math.min(1, (now - start) / dur);
      const eased = 1 - Math.pow(1 - t, 3);
      el.textContent = String(Math.round(num * eased));
      if (t < 1) window.requestAnimationFrame(tick);
      else el.textContent = String(target);
    }
    window.requestAnimationFrame(tick);
  }
  function targetText(task) {
    return (task.deliveries || []).map(function (item) { return item.display_name || item.target_id; }).filter(Boolean).join('、') || '未指定目标';
  }
  function sourceInitial(task) {
    const value = task.source && (task.source.site || task.source.account) || 'M';
    return String(value).slice(0, 2);
  }
  function emptyState(title, detail) {
    const wrap = node('div', null, 'empty');
    wrap.append(node('div', '○', 'empty-mark'), node('h3', title), node('p', detail || '', 'muted small'));
    return wrap;
  }
  function statCard(label, value, foot, tone, href) {
    const card = href ? link('', href, 'stat stat-link') : node('div', null, 'stat');
    const top = node('div', null, 'stat-label');
    top.append(node('span', label), node('span', null, 'status-dot' + (tone ? ' ' + tone : '')));
    card.append(top, node('div', value, 'stat-value'), node('div', foot || '', 'stat-foot'));
    return card;
  }
  function pageHeader(actions, overrideMeta) {
    const meta = overrideMeta || pageMeta[routeKey] || pageMeta.overview;
    const head = node('div', null, 'page-head');
    const copy = node('div', null, 'page-title-wrap');
    copy.append(node('p', meta.eyebrow, 'eyebrow'), node('h1', meta.title), node('p', meta.description, 'lead'));
    const actionWrap = node('div', null, 'toolbar');
    (actions || []).forEach(function (item) { actionWrap.append(item); });
    head.append(copy, actionWrap);
    return head;
  }
  let noticeTimer = null;
  function showNotice(host, message, isError) {
    host.textContent = message || '';
    host.className = 'notice visible' + (isError ? ' error' : '');
    host.setAttribute('role', isError ? 'alert' : 'status');
    host.setAttribute('aria-live', isError ? 'assertive' : 'polite');
    if (noticeTimer) { window.clearTimeout(noticeTimer); noticeTimer = null; }
    if (!isError) {
      noticeTimer = window.setTimeout(function () { host.className = 'notice'; }, 4200);
    }
  }
  async function api(pathPart, options) {
    const init = options || {};
    init.credentials = 'same-origin';
    init.headers = Object.assign({'Accept':'application/json'}, init.headers || {});
    if (init.method && init.method !== 'GET') init.headers['X-CSRF-Token'] = opsCsrf;
    const response = await fetch(apiBase + pathPart, init);
    const raw = await response.text();
    let body = null;
    if (raw) { try { body = JSON.parse(raw); } catch (_) { body = raw; } }
    if (!response.ok) {
      if (response.status === 401) { window.location.href = '/login'; }
      const detail = typeof body === 'string' ? body : body && body.error;
      const error = new Error(detail || response.statusText || '请求失败');
      error.status = response.status;
      throw error;
    }
    return body;
  }
  async function optionalAPI(pathPart, fallback) {
    try { return await api(pathPart); } catch (error) {
      if (error && (error.status === 401 || error.status === 403)) throw error;
      return fallback;
    }
  }
  async function readAPI(pathPart) {
    try { return {value:await api(pathPart),error:null}; } catch (error) {
      if (error && (error.status === 401 || error.status === 403)) throw error;
      return {value:null,error:error};
    }
  }
  function jsonOptions(method, value) {
    const options = {method:method,headers:{'Content-Type':'application/json'}};
    if (value !== undefined) options.body = JSON.stringify(value);
    return options;
  }
  function identityInputPlaceholder(platform) {
    if (platform === 'youtube') return '例如 @ArtistExample-13 或频道主页链接';
    if (platform === 'x') return '例如 @username 或 https://x.com/username';
    if (platform === 'instagram') return '例如 @username 或 Instagram 主页链接';
    if (platform === 'showroom') return '输入已配置的房间 key 或 Showroom 主页链接';
    if (platform === 'streamlink') return '输入已配置的目标 ID 或直播间 URL';
    return '账号、主页链接或用户名';
  }
  async function resolveSourceIdentity(platform, value) {
    return api('source-identities/resolve', jsonOptions('POST', {platform:platform,input:String(value || '').trim()}));
  }
  function publicIdentityURL(platform, resolution) {
    var raw=String(resolution&&resolution.canonical_url||'').trim();
    if(raw){try{var parsed=new URL(raw);if(parsed.protocol==='http:'||parsed.protocol==='https:'){parsed.username='';parsed.password='';parsed.search='';parsed.hash='';return parsed.toString();}}catch(error){}}
    var handle=String(resolution&&resolution.handle||resolution&&resolution.account_id||'').trim().replace(/^@/, '');
    if(!handle)return '';
    if(platform==='x')return 'https://x.com/'+encodeURIComponent(handle);
    if(platform==='instagram')return 'https://www.instagram.com/'+encodeURIComponent(handle)+'/';
    if(platform==='youtube')return handle.indexOf('UC')===0?'https://www.youtube.com/channel/'+encodeURIComponent(handle):'https://www.youtube.com/@'+encodeURIComponent(handle);
    return '';
  }
  async function ensureRegistrySource(platform, resolution, registryPath, extraFields) {
    registryPath=registryPath||'sources/registry';extraFields=extraFields||{};
    var accountID=String(resolution&&resolution.account_id||'').trim();
    if(!accountID)throw new Error('自动识别结果缺少稳定账号 ID');
    function match(source){return source&&source.state!=='archived'&&String(source.platform||'').toLowerCase()===String(platform||'').toLowerCase()&&String(source.account_id||'').toLowerCase()===accountID.toLowerCase();}
    function desired(existing){
      var payload={platform:platform,account_id:accountID,display_name:String(resolution&&resolution.display_name||resolution&&resolution.handle||existing&&existing.display_name||accountID),target_url:existing&&existing.target_url||'',room_id:existing&&existing.room_id||'',status_url:existing&&existing.status_url||'',status_path:existing&&existing.status_path||'',enabled:true};
      var targetURL=publicIdentityURL(platform,resolution);if(targetURL)payload.target_url=targetURL;
      ['display_name','target_url','room_id','status_url','status_path'].forEach(function(key){if(Object.prototype.hasOwnProperty.call(extraFields,key))payload[key]=String(extraFields[key]||'').trim();});
      return payload;
    }
    async function reconcile(existing){
      if(!existing.enabled||existing.state==='disabled')existing=await api(registryPath+'/'+encodeURIComponent(existing.id)+'/enable',jsonOptions('POST',{}));
      var payload=desired(existing);var changed=['display_name','target_url','room_id','status_url','status_path'].some(function(key){return String(existing[key]||'')!==String(payload[key]||'');});
      if(!changed)return existing;
      payload.revision=existing.revision;
      return api(registryPath+'/'+encodeURIComponent(existing.id),jsonOptions('PUT',payload));
    }
    var sources=await api(registryPath);var existing=(sources||[]).find(match);if(existing)return reconcile(existing);
    try{return await api(registryPath,jsonOptions('POST',desired(null)));}catch(error){
      if(error&&error.status===400){sources=await api(registryPath);existing=(sources||[]).find(match);if(existing)return reconcile(existing);}
      throw error;
    }
  }
  function renderIdentityResolution(host, resolution, loading, errorText) {
    host.replaceChildren();
    if (loading) { host.append(statusPill('downloading','识别中…')); return; }
    if (errorText) { host.append(statusPill('failed','识别失败'), node('span', errorText, 'item-sub wrap-text')); return; }
    if (!resolution) { host.append(node('span','填写账号后点击“自动识别”，保存时也会自动识别。','item-sub')); return; }
    const title = node('div', null, 'item-main');
    title.append(node('div', resolution.display_name || resolution.handle || resolution.account_id, 'item-title'), node('div', (resolution.handle || resolution.account_id) + ' · ' + (resolution.provider || 'resolved'), 'item-sub'));
    host.append(statusPill(resolution.verified ? 'verified' : 'configured', resolution.verified ? '平台身份已核验' : ((resolution.provider==='stored'||resolution.provider==='local-catalog')?'已复用绑定 · 身份待核验':'已规范化 · 身份待核验')), title);
    if (resolution.warning) host.append(node('div', resolution.warning, 'safety-note'));
  }
  function layout() {
    app.replaceChildren();
    const shell = node('div', null, 'app-shell');
    const sidebar = node('aside', null, 'sidebar');
    sidebar.id = 'dashboard-sidebar';
    const brand = link('', '/', 'brand');
    brand.append(node('span', 'G', 'brand-mark'));
    const brandCopy = node('span', null, 'brand-copy');
    brandCopy.append(node('strong', 'GotoRelay'), node('span', 'Media Operations'));
    brand.append(brandCopy);
    sidebar.append(brand);
    const activeKey = routeKey === 'source' ? 'sources' : routeKey === 'person' ? 'people' : routeKey;
    const groups = [
      {label:'日常',items:[
        {key:'overview',label:'总览',path:'/',icon:'overview'},
        {key:'recordings',label:'直播录制',path:'/recordings',icon:'recordings'},
        {key:'tasks',label:'任务记录',path:'/tasks',icon:'tasks'}
      ]},
      {label:'管理',items:[
        {key:'sources',label:'来源平台',path:'/sources',icon:'sources'},
        {key:'people',label:'人物',path:'/people',icon:'people'},
        {key:'delivery',label:'交付规则',path:'/delivery',icon:'delivery'},
        {key:'notifications',label:'通知设置',path:'/notifications',icon:'notifications'}
      ]},
      {label:'更多设置',details:true,items:[
        {key:'history',label:'历史记录',path:'/history',icon:'history'},
        {key:'integrations',label:'平台连接',path:'/integrations',icon:'integrations'},
        {key:'accounts',label:'Cookie 管理',path:'/accounts',icon:'accounts'},
        {key:'system',label:'系统状态',path:'/system',icon:'system'}
      ]}
    ];
    groups.forEach(function (group) {
      const wrap = group.details ? node('details', null, 'nav-group nav-more') : node('nav', null, 'nav-group');
      if (group.details) {
        const summary = node('summary', group.label, 'nav-label');
        summary.setAttribute('aria-label', '展开更多设置');
        if (group.items.some(function (item) { return item.key === activeKey; })) wrap.open = true;
        wrap.append(summary);
      } else {
        wrap.append(node('div', group.label, 'nav-label'));
      }
      const list = node('div', null, 'nav-list');
      const hoverPill = node('div', null, 'nav-hover-pill');
      hoverPill.setAttribute('aria-hidden', 'true');
      list.append(hoverPill);
      group.items.forEach(function (item) {
        const itemLink = link('', item.path, 'nav-item' + (activeKey === item.key ? ' active' : ''));
        if (activeKey === item.key) itemLink.setAttribute('aria-current', 'page');
        itemLink.append(navIcon(item.icon), node('span', item.label));
        itemLink.addEventListener('mouseenter', function () {
          if (itemLink.classList.contains('active')) { hoverPill.classList.remove('visible'); return; }
          hoverPill.style.height = itemLink.offsetHeight + 'px';
          hoverPill.style.transform = 'translateY(' + itemLink.offsetTop + 'px)';
          hoverPill.classList.add('visible');
        });
        list.append(itemLink);
      });
      list.addEventListener('mouseleave', function () { hoverPill.classList.remove('visible'); });
      wrap.append(list); sidebar.append(wrap);
    });
    const statusCard = node('div', null, 'sidebar-status-card');
    const statusHead = node('div', null, 'sidebar-status-head');
    statusHead.append(node('span', '页面刷新方式'), node('span', null, 'sidebar-status-dot'));
    statusCard.append(
      statusHead,
      node('p', collectorStreamRoute ? '通过事件流更新来源状态；实际采集与交付结果请查看运行证据。' : autoRefreshMs ? '每 ' + Math.round(autoRefreshMs / 1000) + ' 秒尝试刷新；操作表单或展开详情时暂停。' : '当前页面不自动刷新；保存结果和实际运行状态以接口回读为准。'),
      link('查看系统状态 →', '/system', 'sidebar-status-link')
    );
    const skinPicker = node('label', null, 'skin-picker');
    const skinSelect = node('select');
    skinSelect.setAttribute('aria-label', '界面皮肤');
    [['classic', '经典暖橙'], ['modern', '现代蓝']].forEach(function ([value, label]) {
      const option = node('option', label);
      option.value = value;
      skinSelect.append(option);
    });
    skinSelect.value = document.documentElement.dataset.theme;
    skinSelect.addEventListener('change', function () {
      const theme = applyTheme(skinSelect.value);
      try { window.localStorage.setItem(themeStorageKey, theme); } catch (_) {}
    });
    skinPicker.append(node('span', '界面皮肤'), skinSelect);
    sidebar.append(skinPicker, statusCard);
    const mainShell = node('div', null, 'main-shell');
    const topbar = node('div', null, 'topbar');
    function setMenuOpen(open) {
      document.body.classList.toggle('menu-open', !!open);
      menu.setAttribute('aria-expanded', open ? 'true' : 'false');
    }
    const menu = button('菜单', function () { setMenuOpen(!document.body.classList.contains('menu-open')); }, 'secondary small mobile-menu');
    menu.setAttribute('aria-controls', 'dashboard-sidebar');
    menu.setAttribute('aria-expanded', 'false');
    const breadcrumb = link('GotoRelay', '/', 'breadcrumb');
    const topActions = node('div', null, 'top-actions');
    const refresh = button('刷新', function () { window.location.reload(); }, 'secondary small');
    if (autoRefreshMs) {
      const secs = Math.round(autoRefreshMs / 1000);
      const chip = node('span', null, 'refresh-chip');
      chip.style.setProperty('--refresh-duration', secs + 's');
      const bar = node('span', null, 'refresh-chip-bar');
      bar.append(node('span'));
      chip.append(node('span', null, 'refresh-chip-dot'), node('span', '自动刷新 ' + secs + 's'), bar);
      topActions.append(chip);
    }
    topActions.append(refresh);
    topActions.append(button('退出', function () {
      fetch('/logout', {method:'POST', credentials:'same-origin'}).finally(function () { window.location.href = '/login'; });
    }, 'ghost small'));
    topbar.append(menu, breadcrumb, topActions);
    const page = node('main', null, 'page');
    const notice = node('div', '', 'notice');
    mainShell.append(topbar, page, notice);
    const dock = node('nav', null, 'mobile-dock');
    dock.setAttribute('aria-label', '常用页面');
    const shortcuts = [
      ['overview','总览','/'], ['tasks','任务','/tasks'], ['recordings','录制','/recordings'],
      ['sources','来源','/sources'], ['delivery','规则','/delivery']
    ];
    shortcuts.forEach(function ([key,label,path]) {
      const shortcut = link('', path);
      shortcut.append(navIcon(key), node('span', label));
      if (key === activeKey) shortcut.setAttribute('aria-current','page');
      dock.append(shortcut);
    });
    shell.append(sidebar, mainShell, dock); app.append(shell);
    document.addEventListener('click', function (event) {
      if (document.body.classList.contains('menu-open') && !sidebar.contains(event.target) && !menu.contains(event.target)) setMenuOpen(false);
    });
    document.addEventListener('keydown', function (event) {
      if (event.key === 'Escape' && document.body.classList.contains('menu-open')) { setMenuOpen(false); menu.focus(); }
    });
    return {content:page,notice:notice};
  }
  function mediaRetainedManaged(task) {
    return !!(task.media_retained && task.managed_by_tgbot && task.media_presence !== 'missing');
  }
  function artifactEvidenceText(task) {
    const artifacts = task.artifacts || [];
    if (!artifacts.length) return task.media_retained ? '\u4ecd\u5728\u4fdd\u7559\uff08\u65e0\u8be6\u7ec6\u72b6\u6001\uff09' : '\u4e0d\u5b58\u5728\u6216\u5df2\u6e05\u7406';
    const map = {creating:'\u751f\u6210\u4e2d', verifying:'\u6821\u9a8c\u4e2d', ready:'\u5c31\u7eea', quarantined:'\u5df2\u9694\u79bb', retained:'\u4fdd\u7559', deleting:'\u5220\u9664\u4e2d', deleted:'\u5df2\u5220\u9664'};
    return artifacts.map(function (artifact) { return (map[artifact.state] || artifact.state) + (artifact.last_error ? '\uff08' + artifact.last_error + '\uff09' : ''); }).join('\uff1b');
  }
  function mediaPresenceText(task) {
    const map = {present:'\u8ddf\u8e2a\u8def\u5f84\u5b58\u5728', missing:'\u8ddf\u8e2a\u8def\u5f84\u5f53\u524d\u672a\u627e\u5230', partial:'\u90e8\u5206\u8ddf\u8e2a\u8def\u5f84\u5b58\u5728', path_present_non_regular:'\u8def\u5f84\u5b58\u5728\uff0c\u4f46\u4e0d\u662f\u666e\u901a\u6587\u4ef6', unknown:'\u5f53\u524d\u65e0\u6cd5\u786e\u8ba4'};
    const checked = task.presence_checked_at ? ' \u00b7 \u68c0\u67e5\u4e8e ' + formatDate(task.presence_checked_at) : '';
    const evidence = task.presence_evidence === 'filesystem_lstat' ? ' \u00b7 \u6587\u4ef6\u7cfb\u7edf\u8def\u5f84\u68c0\u67e5' : '';
    const why = task.presence_evidence === 'no_path_in_ledger' ? ' \u00b7 \u8d26\u672c\u672a\u8bb0\u5f55\u8def\u5f84' : task.presence_evidence === 'filesystem_lstat_unavailable' || task.presence_evidence === 'filesystem_lstat_partial' ? ' \u00b7 \u672c\u5730\u72b6\u6001\u4e0d\u53ef\u8bfb\u53d6' : '';
    return (map[task.media_presence] || map.unknown) + evidence + why + checked + ' \uff08\u53ea\u68c0\u67e5\u8def\u5f84\uff0c\u672a\u6821\u9a8c\u5185\u5bb9\u8eab\u4efd\uff09';
  }
  function cleanupPlanText(task) {
    if (task.next_cleanup_at) return '\u5df2\u5c1d\u8bd5 ' + Number(task.cleanup_attempts || 0) + '\u6b21 \u00b7 \u4e0b\u6b21\u91cd\u8bd5\u4e8e ' + formatDate(task.next_cleanup_at);
    if (task.cleanup_at) return '\u8ba1\u5212\u4e8e ' + formatDate(task.cleanup_at);
    return '\u672a\u5b89\u6392\uff1a' + (task.cleanup_reason || '\u540e\u7aef\u6ca1\u6709\u63d0\u4f9b\u9884\u8ba1\u65f6\u95f4');
  }
  function cleanupPolicyText(task) {
    const map = {after_retention:'GotoBot 按保留期清理', external_owner:'外部录制器负责清理', never:'自动清理禁用', mixed:'多个文件采用不同策略', unknown:'策略未记录'};
    return map[task.cleanup_policy] || task.cleanup_policy || map.unknown;
  }
  function cleanupTimelineText(task) {
    if (task.cleanup_completed_at) return '\u8bb0\u5f55\u5b8c\u6210\u4e8e ' + formatDate(task.cleanup_completed_at) + (task.media_presence === 'present' || task.media_presence === 'partial' ? '\uff1b\u6587\u4ef6\u7cfb\u7edf\u4ecd\u53ef\u89c1\u8def\u5f84\uff0c\u9700\u6838\u5bf9' : '\uff1b\u5f53\u524d\u8def\u5f84\u672a\u627e\u5230');
    return cleanupPlanText(task);
  }
  function deliveryStateText(delivery) {
    const map = {done:'\u5df2\u4ea4\u4ed8', success:'\u5df2\u4ea4\u4ed8', failed:'\u5931\u8d25', pending:'\u5f85\u5904\u7406', waiting:'\u7b49\u5f85\u4f9d\u8d56', uploading:'\u4ea4\u4ed8\u4e2d', uncertain:'\u7ed3\u679c\u4e0d\u786e\u5b9a', skipped:'\u5df2\u8df3\u8fc7', unselected:'\u672a\u9009\u62e9', unconfigured:'\u672a\u914d\u7f6e'};
    return map[delivery.status] || delivery.status || '\u672a\u77e5';
  }
  function deliveryAbandonText(abandon) {
    if (!abandon) return '';
    return '\u4eba\u5de5\u653e\u5f03 \u00b7 ' + (abandon.by || '\u64cd\u4f5c\u8005') + ' \u00b7 ' + (abandon.reason || '') + ' \u00b7 ' + formatDate(abandon.at);
  }
  function releaseMediaFlow(task, notice, onDone) {
    const typed = window.prompt('\u91ca\u653e\u4f1a\u628a\u5a92\u4f53\u4ea4\u7ed9 janitor \u5f02\u6b65\u6e05\u7406\uff0c\u5220\u9664\u4e0d\u53ef\u9006\u3002\n\u8bf7\u91cd\u65b0\u8f93\u5165\u4efb\u52a1 ID \u4ee5\u786e\u8ba4\uff1a' + task.id);
    if (typed === null) return;
    if (typed.trim() !== task.id) { showNotice(notice, '\u786e\u8ba4\u8f93\u5165\u4e0e\u4efb\u52a1 ID \u4e0d\u4e00\u81f4\uff0c\u5df2\u53d6\u6d88\u3002', true); return; }
    api('media/release', jsonOptions('POST', { task_id: task.id, confirm: task.id })).then(function (result) {
      if (result && result.audit_recorded === false) showNotice(notice, '\u5df2\u6279\u51c6\u91ca\u653e\uff0c\u4f46\u5ba1\u8ba1\u8bb0\u5f55\u5199\u5165\u5931\u8d25\uff0c\u8bf7\u68c0\u67e5\u670d\u52a1\u65e5\u5fd7\u3002', true);
      else showNotice(notice, '\u5df2\u6279\u51c6\u91ca\u653e\uff1b\u5b9e\u9645\u5220\u9664\u7531 janitor \u5f02\u6b65\u6267\u884c\uff0c\u53ef\u7a0d\u540e\u5237\u65b0\u67e5\u770b\u3002', false);
      if (onDone) onDone();
    }).catch(function (error) { showNotice(notice, error.message, true); });
  }
  function abandonDeliveryFlow(task, delivery, notice, onDone) {
    const label = delivery.display_name || delivery.target_id || '\u76ee\u6807';
    const reason = window.prompt('\u653e\u5f03\u76ee\u6807\u300c' + label + '\u300d\uff1a\u8bf7\u8f93\u5165\u660e\u786e\u7684\u653e\u5f03\u539f\u56e0\uff08\u5fc5\u586b\uff0c\u8fdb\u5165\u5ba1\u8ba1\u8bb0\u5f55\uff09\u3002');
    if (reason === null) return;
    if (!reason.trim()) { showNotice(notice, '\u5fc5\u987b\u586b\u5199\u653e\u5f03\u539f\u56e0\uff0c\u64cd\u4f5c\u5df2\u53d6\u6d88\u3002', true); return; }
    if (!window.confirm('\u786e\u8ba4\u653e\u5f03\u4efb\u52a1 ' + task.id + ' \u7684\u76ee\u6807 ' + delivery.target_id + '\uff1f\u5df2\u4ea4\u4ed8\u76ee\u6807\u4e0d\u53d7\u5f71\u54cd\u3002')) return;
    api('media/abandon', jsonOptions('POST', { task_id: task.id, target_id: delivery.target_id, reason: reason.trim() })).then(function (result) {
      if (result && result.audit_recorded === false) showNotice(notice, '\u5df2\u653e\u5f03\uff0c\u4f46\u5ba1\u8ba1\u8bb0\u5f55\u5199\u5165\u5931\u8d25\uff0c\u8bf7\u68c0\u67e5\u670d\u52a1\u65e5\u5fd7\u3002', true);
      else showNotice(notice, '\u5df2\u653e\u5f03\u8be5\u76ee\u6807\uff1b\u5168\u90e8\u76ee\u6807\u7ed3\u7b97\u540e\u624d\u80fd\u7533\u8bf7\u91ca\u653e\u5a92\u4f53\u3002', false);
      if (onDone) onDone();
    }).catch(function (error) { showNotice(notice, error.message, true); });
  }
  function reconcileOpenListFlow(task, delivery, notice, onDone) {
    const label = delivery.display_name || delivery.target_id || 'OpenList 目标';
    if (!window.confirm('对任务 ' + task.id + ' 的 ' + label + ' 执行只读对账？不会重传、覆盖或删除任何文件。')) return;
    api('tasks/' + encodeURIComponent(task.id) + '/reconcile', jsonOptions('POST', { target_id: delivery.target_id || '' })).then(function (result) {
      const target = (result && result.deliveries || []).find(function (item) { return item.target_id === delivery.target_id; });
      if (target && target.status === 'uncertain') showNotice(notice, '逐文件核验未通过：' + (target.error || '远端内容与本地证据不一致，目标仍保持冻结。'), true);
      else showNotice(notice, 'OpenList 逐文件核验完成；请以任务详情中的回执强度为准。', false);
      if (onDone) onDone();
    }).catch(function (error) { showNotice(notice, '对账未完成，目标仍保持不确定：' + error.message, true); });
  }
  function openListReceiptText(delivery) {
    if (!delivery || delivery.platform !== 'openlist') return '';
    const strength = delivery.receipt_strength || 'unverified';
    const paths = (delivery.remote_paths || []).join('、') || delivery.external_id || '未记录';
    const label = {hash:'驱动哈希已核验',range_sample:'仅 1 KiB 样本',size_only:'仅大小匹配',unverified:'未核验'}[strength] || strength;
    return '回执强度：' + label + ' · 远端路径：' + paths + (delivery.receipt_verified_at ? ' · 核验时间：' + formatDate(delivery.receipt_verified_at) : '');
  }
  function taskStatePill(task) {
    if (task.entry === 'legacy-tiktok-sqlite') return statusPill('configured', '历史投递');
    if (task.status === 'failed' && (task.deliveries || []).some(function (item) { return item.status === 'uncertain'; })) {
      return statusPill('pending', '待对账');
    }
    return statusPill(task.status, taskStage(task) === '未知阶段' ? '未知' : undefined);
  }

  function observedDuration(start, end) {
    if (!start || !end) return '未知';
    const ms = new Date(end) - new Date(start);
    if (!Number.isFinite(ms) || ms < 0) return '未知';
    if (ms < 1000) return ms + ' 毫秒';
    if (ms < 60000) return (ms / 1000).toFixed(1) + ' 秒';
    return Math.floor(ms / 60000) + ' 分 ' + Math.floor(ms / 1000 % 60) + ' 秒';
  }

  function taskStage(task) {
    if (task.entry === 'legacy-tiktok-sqlite') return '历史投递';
    if (task.status === 'pending') {
      const queueLabels = {pending:'待调度', dispatching:'正在入队', enqueued:'已排队', scheduled:'等待计划执行', blocked:'队列已阻塞', running:'已由 Worker 领取'};
      return queueLabels[task.queue_state] || '待处理';
    }
    if (task.status === 'failed') {
      const delivery = (task.deliveries || []).find(function (item) { return ['failed', 'uncertain'].includes(item.status); });
      return delivery ? (delivery.platform || 'Telegram') + ' · ' + (delivery.status === 'uncertain' ? '待对账' : '交付失败') : '失败阶段见详情';
    }
    return {downloading:'媒体下载', uploading:'逐目标交付', cleanup_pending:'待清理', cleaned:'已清理', done:'任务结束', canceled:'已取消'}[task.status] || '未知阶段';
  }

  function executionCard(task, notice) {
    const result = panel('执行记录', '', 'execution-panel');
    const steps = (task.execution_steps || []).slice().sort(function (a, b) {
      return new Date(a.started_at) - new Date(b.started_at);
    });
    const queue = node('p', '队列启动 ' + formatDate(task.started_at) + ' · 结束 ' + formatDate(task.finished_at) + ' · 耗时 ' + observedDuration(task.started_at, task.finished_at), 'item-sub execution-queue');
    result.body.append(queue);
    if (!steps.length) {
      result.body.append(node('p', '该任务暂无命令记录，步骤、工具和耗时未知。', 'item-sub'));
      return result.root;
    }
    if (task.execution_steps_dropped) result.body.append(node('p', '早期 ' + task.execution_steps_dropped + ' 条记录已超出保留范围。', 'item-sub'));
    const filter = input('search', '', '搜索步骤、命令或诊断摘要');
    filter.setAttribute('aria-label', '搜索执行记录');
    result.body.append(filter);
    const groups = new Map();
    const names = {success:'进程成功', exit:'退出失败', start:'启动失败', canceled:'已取消', timeout:'运行超时'};
    const latestError = steps.slice().reverse().find(function (step) { return ['exit', 'start', 'timeout'].includes(step.result); });
    steps.forEach(function (step) {
      if (!groups.has(step.retry)) {
        const group = node('section', null, 'execution-attempt');
        group.append(node('h3', '任务尝试 ' + (step.retry + 1)));
        result.body.append(group);
        groups.set(step.retry, group);
      }
      const failure = ['exit', 'start', 'timeout'].includes(step.result);
      const detail = node('details', null, 'execution-step' + (failure ? ' step-failed' : ''));
      const delivery = (task.deliveries || []).find(function (item) { return step.target_id === item.target_id && step.platform === (item.platform || 'telegram'); });
      const phase = step.phase === 'download' ? '下载' : step.phase === 'delivery' ? '交付' : '执行';
      const target = step.target_id ? ' · ' + (delivery && delivery.display_name || step.target_id) : '';
      const attempt = step.target_attempt ? ' · 目标尝试 ' + step.target_attempt : '';
      const summary = node('summary');
      summary.append(node('strong', phase + ' · ' + step.tool + target), statusPill(failure ? 'failed' : step.result, names[step.result] || '未知'), node('span', observedDuration(step.started_at, step.ended_at), 'item-sub'));
      const output = node('div', null, 'execution-output');
      output.append(node('p', '开始 ' + formatDate(step.started_at) + ' · 结束 ' + formatDate(step.ended_at) + ' · 退出码 ' + (Number.isInteger(step.exit_code) && step.exit_code >= 0 ? step.exit_code : '未知') + attempt, 'item-sub'));
      output.append(node('p', '命令摘要', 'item-sub'), node('pre', step.command || '命令未知'));
      const diagnostics = [['stdout', step.stdout], ['stderr', step.stderr], ['combined', step.combined]].filter(function (pair) { return pair[1]; }).map(function (pair) { return pair.join(' · '); }).join('\n');
      if (diagnostics) {
        output.append(node('p', '诊断摘要（按输出来源分类）', 'item-sub'), node('pre', diagnostics), button('复制诊断摘要', async function () {
          try { await navigator.clipboard.writeText(diagnostics); showNotice(notice, '已复制诊断摘要', false); }
          catch (error) { showNotice(notice, '复制失败，请手动选择诊断摘要。', true); }
        }, 'secondary small'));
      } else {
        output.append(node('p', '无可安全展示的输出。', 'item-sub'));
      }
      detail.append(summary, output);
      detail.open = step === latestError;
      groups.get(step.retry).append(detail);
    });
    const noMatch = node('p', '没有匹配的执行步骤。', 'item-sub');
    noMatch.hidden = true;
    result.body.append(noMatch);
    filter.addEventListener('input', function () {
      const query = filter.value.trim().toLowerCase();
      groups.forEach(function (group) {
        const rows = Array.from(group.querySelectorAll('details'));
        rows.forEach(function (row) { row.hidden = !row.textContent.toLowerCase().includes(query); });
        group.hidden = rows.every(function (row) { return row.hidden; });
      });
      noMatch.hidden = !Array.from(groups.values()).every(function (group) { return group.hidden; });
    });
    return result.root;
  }

  function taskWriteButton(label, action, tone) {
    const control = button(label, action, tone);
    control.dataset.taskWrite = '';
    return control;
  }

  function disableTaskWrites(host) {
    host.querySelectorAll('[data-task-write]').forEach(function (control) { control.disabled = true; });
  }
  function formatDelay(dtime) {
    const seconds = Number(dtime || 0);
    if (!seconds || seconds <= 0) return null;
    const hours = Math.floor(seconds / 3600);
    const minutes = Math.floor((seconds % 3600) / 60);
    if (hours > 0 && minutes > 0) return hours + ' 小时 ' + minutes + ' 分钟';
    return hours > 0 ? hours + ' 小时' : minutes + ' 分钟';
  }
  const biliPartitionNames = {171:'电子竞技',20:'宅舞',17:'单机游戏',21:'日常',138:'搞笑',24:'MAD·AMV',27:'综合',130:'音乐综合',137:'明星综合'};
  function biliPartitionLabel(tid) {
    const num = Number(tid || 0);
    if (!num) return '默认(171)';
    return num + (biliPartitionNames[num] ? '(' + biliPartitionNames[num] + ')' : '');
  }
  function biliCopyrightLabel(value) {
    const num = Number(value || 0);
    if (num === 1) return '自制';
    if (num === 2) return '转载';
    return '自动';
  }
  function formatBilibiliTitleClient(raw) {
    const compact = String(raw || '').trim().replace(/\s+/g, ' ');
    if (!compact) return '自动上传视频';
    const runes = Array.from(compact);
    return runes.length <= 80 ? compact : runes.slice(0, 77).join('') + '...';
  }
  function formatBilibiliDescClient(raw) {
    const text = String(raw || '').replace(/\r\n/g, '\n').replace(/\r/g, '\n').split('\n').map(function (line) {
      return line.replace(/[^\S\n]+/g, ' ').trim();
    });
    const out = [];
    let lastBlank = true;
    text.forEach(function (line) {
      if (!line) {
        if (!lastBlank && out.length) out.push('');
        lastBlank = true;
      } else {
        out.push(line);
        lastBlank = false;
      }
    });
    while (out.length && !out[out.length - 1]) out.pop();
    const joined = out.join('\n');
    const runes = Array.from(joined);
    return runes.length <= 2000 ? joined : runes.slice(0, 1997).join('').replace(/[ \n\t]+$/, '') + '...';
  }
  function formatBilibiliTagsClient(tags) {
    const seen = {};
    const out = [];
    (tags || []).forEach(function (raw) {
      let tag = String(raw || '').trim();
      if (!tag) return;
      const runes = Array.from(tag);
      if (runes.length > 20) tag = runes.slice(0, 20).join('');
      if (seen[tag] || out.length >= 12) return;
      seen[tag] = true;
      out.push(tag);
    });
    return out;
  }
  function copyToClipboard(text, btn, originalLabel, notice) {
    const value = String(text || '');
    if (!value) return;
    function done() {
      if (btn) {
        btn.textContent = '已复制';
        window.setTimeout(function () { btn.textContent = originalLabel; }, 1600);
      }
      if (notice) showNotice(notice, '已复制到剪贴板', false);
    }
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(value).then(done).catch(function () {
        if (notice) showNotice(notice, '剪贴板不可用，请手动复制详情。', true);
      });
    } else if (notice) {
      showNotice(notice, '当前浏览器不支持自动复制，请手动复制详情。', true);
    }
  }
  function taskProgressInfo(task) {
    const deliveries = task.deliveries || [];
    if (task.status === 'pending' || task.status === 'downloading') {
      return {active:true, indeterminate:true, percent:0, label:task.status === 'downloading' ? '下载媒体中…' : '排队等待中'};
    }
    if (task.status === 'uploading') {
      if (!deliveries.length) return {active:true, indeterminate:true, percent:0, label:'交付处理中…'};
      const settled = deliveries.filter(function (d) { return d.status === 'done' || d.status === 'success' || d.status === 'skipped'; }).length;
      const pct = Math.max(12, Math.round((settled / deliveries.length) * 100));
      return {active:true, indeterminate:false, percent:pct, label:'交付进度 ' + settled + '/' + deliveries.length};
    }
    return {active:false};
  }
  function taskInlineErrorSummary(task) {
    const parts = [];
    if (task.error) parts.push('任务错误：' + task.error);
    (task.deliveries || []).forEach(function (d) {
      if (d.status === 'failed' || d.status === 'uncertain') {
        const name = (d.platform || 'telegram') + ' → ' + (d.display_name || d.target_id || '目标');
        parts.push(name + ' [' + deliveryStateText(d) + ']' + (d.error ? '：' + d.error : '') + (d.diagnostic_hint ? '（' + d.diagnostic_hint + '）' : ''));
      }
    });
    return parts.join('\n');
  }
  function taskRow(task, onOpen, onRetry, uiState, notice) {
    const row = node('article', null, 'item-row task-row');
    row.dataset.taskId = task.id;
    const main = node('div', null, 'task-source');
    if (uiState && task.retryable) {
      const check = input('checkbox');
      check.checked = uiState.selectedIds.has(task.id);
      check.setAttribute('aria-label', '选择可重试任务 ' + task.id);
      check.addEventListener('click', function (event) { event.stopPropagation(); });
      check.addEventListener('change', function () {
        if (check.checked) uiState.selectedIds.add(task.id);
        else uiState.selectedIds.delete(task.id);
        if (uiState.onSelectionChange) uiState.onSelectionChange();
      });
      main.append(check);
    }
    main.append(node('div', sourceInitial(task), 'source-badge'));
    const copy = node('div', null, 'item-main');
    const title = button(sourceText(task), function (event) { event.stopPropagation(); onOpen(task); }, 'run-name');
    title.title = sourceText(task);
    title.dataset.taskId = task.id;
    copy.append(title, node('div', task.id + (task.kind ? ' · ' + task.kind : '') + ' · ' + relativeTime(task.created_at), 'item-sub mono'));
    const progress = taskProgressInfo(task);
    if (progress.active) {
      const wrap = node('div', null, 'task-progress-wrap');
      const track = node('div', null, 'task-progress-track');
      const fill = node('span', null, 'task-progress-fill' + (progress.indeterminate ? ' indeterminate' : ''));
      if (!progress.indeterminate) fill.style.width = progress.percent + '%';
      track.append(fill);
      wrap.append(track, node('span', progress.label, 'item-sub'));
      copy.append(wrap);
    }
    main.append(copy);
    const status = node('div', null, 'run-status'); status.append(taskStatePill(task));
    const stage = node('div', null, 'run-stage'); stage.append(node('strong', taskStage(task)), node('span', task.last_execution_tool || '工具未知', 'item-sub'));
    const timing = node('div', null, 'run-timing');
    timing.append(node('span', task.started_at ? formatDate(task.started_at) : '开始未知'), node('span', observedDuration(task.started_at, task.finished_at), 'item-sub'));
    const target = node('div', null, 'item-meta');
    target.append(node('div', targetText(task)));
    const hasProblem = task.status === 'failed' || (task.deliveries || []).some(function (d) { return d.status === 'failed' || d.status === 'uncertain'; });
    if (task.error || task.warning) target.append(node('div', task.error || task.warning, 'item-sub'));
    const actions = node('div', null, 'item-actions');
    actions.append(button('详情', function (event) { event.stopPropagation(); onOpen(task); }, 'secondary small'));
    let inlineErrorBox = null;
    if (hasProblem && uiState) {
      const errorText = taskInlineErrorSummary(task);
      const isExpanded = uiState.expandedErrors.has(task.id);
      const toggleBtn = button(isExpanded ? '收起失败详情' : '失败详情', function (event) {
        event.stopPropagation();
        if (uiState.expandedErrors.has(task.id)) uiState.expandedErrors.delete(task.id);
        else uiState.expandedErrors.add(task.id);
        if (inlineErrorBox) inlineErrorBox.hidden = !uiState.expandedErrors.has(task.id);
        toggleBtn.textContent = uiState.expandedErrors.has(task.id) ? '收起失败详情' : '失败详情';
        toggleBtn.setAttribute('aria-expanded', String(uiState.expandedErrors.has(task.id)));
      }, 'secondary small');
      toggleBtn.setAttribute('aria-expanded', String(isExpanded));
      actions.append(toggleBtn);
      if (errorText) {
        inlineErrorBox = node('div', null, 'task-inline-error');
        inlineErrorBox.hidden = !isExpanded;
        inlineErrorBox.addEventListener('click', function (event) { event.stopPropagation(); });
        const errBody = node('div', errorText, 'task-inline-error-body desc-pre');
        const copyBtn = button('复制错误', function (event) {
          event.stopPropagation();
          copyToClipboard('任务 ' + task.id + ' (' + sourceText(task) + ')\n' + errorText, copyBtn, '复制错误', notice);
        }, 'secondary small');
        inlineErrorBox.append(errBody, copyBtn);
      }
    }
    if (task.retryable) actions.append(taskWriteButton('重试', function (event) { event.stopPropagation(); onRetry(task, event.currentTarget); }, 'small'));
    if (task.status === 'pending' || task.status === 'downloading') actions.append(taskWriteButton('取消', function (event) {
      event.stopPropagation();
      if (!window.confirm('取消任务 ' + task.id + '？只清理该任务自己的临时文件，已交付的媒体不受影响。')) return;
      api('tasks/' + encodeURIComponent(task.id) + '/cancel', jsonOptions('POST')).then(function () {
        if (uiState && uiState.onRefresh) uiState.onRefresh();
        else window.location.reload();
      }).catch(function (error) {
        window.alert('取消失败：' + error.message);
      });
    }, 'danger small'));
    const uncertain = (task.deliveries || []).some(function (delivery) { return delivery.status === 'uncertain'; });
    if (!uncertain && mediaRetainedManaged(task) && ['done', 'failed', 'canceled', 'cleanup_pending'].indexOf(task.status) >= 0) {
      actions.append(taskWriteButton(task.status === 'cleanup_pending' ? '\u5f85\u6e05\u7406' : '\u91ca\u653e\u5a92\u4f53', function (event) {
        event.stopPropagation();
        if (task.status === 'cleanup_pending') { window.alert('\u5a92\u4f53\u5df2\u6279\u51c6\u91ca\u653e\uff0c\u7b49\u5f85 janitor \u5f02\u6b65\u6e05\u7406\u3002'); return; }
        const typed = window.prompt('\u91ca\u653e\u4f1a\u628a\u5a92\u4f53\u4ea4\u7ed9 janitor \u5f02\u6b65\u6e05\u7406\uff0c\u5220\u9664\u4e0d\u53ef\u9006\u3002\n\u8bf7\u91cd\u65b0\u8f93\u5165\u4efb\u52a1 ID \u4ee5\u786e\u8ba4\uff1a' + task.id);
        if (typed === null) return;
        if (typed.trim() !== task.id) { window.alert('\u786e\u8ba4\u8f93\u5165\u4e0e\u4efb\u52a1 ID \u4e0d\u4e00\u81f4\uff0c\u5df2\u53d6\u6d88\u3002'); return; }
        api('media/release', jsonOptions('POST', { task_id: task.id, confirm: task.id })).then(function (result) {
          window.alert(result && result.audit_recorded === false ? '\u5df2\u6279\u51c6\u91ca\u653e\uff0c\u4f46\u5ba1\u8ba1\u8bb0\u5f55\u5199\u5165\u5931\u8d25\uff0c\u8bf7\u68c0\u67e5\u670d\u52a1\u65e5\u5fd7\u3002' : '\u5df2\u6279\u51c6\u91ca\u653e\uff1b\u5b9e\u9645\u5220\u9664\u7531 janitor \u5f02\u6b65\u6267\u884c\u3002');
          if (uiState && uiState.onRefresh) uiState.onRefresh();
          else window.location.reload();
        }).catch(function (error) { window.alert('\u91ca\u653e\u5931\u8d25\uff1a' + error.message); });
      }, 'danger small'));
    }
    row.append(main, status, stage, timing, target, actions);
    if (inlineErrorBox) row.append(inlineErrorBox);
    row.addEventListener('click', function () { onOpen(task); });
    return row;
  }
  function requestTaskRetry(task) {
    return api('tasks/' + encodeURIComponent(task.id) + '/retry', jsonOptions('POST'));
  }
  function biliPublicationLabel(state) {
    return ({published:'已公开',reviewing:'审核/处理中',unverified:'回执未核验'})[state] || state || '';
  }
  function detailsCard(task, notice, reload, close, onRetry) {
    const detail = panel('任务详情', task.id, 'task-detail-panel');
    detail.actions.append(button('刷新详情', reload, 'secondary small'), button('关闭详情', close, 'ghost small'));
    if (task.entry === 'legacy-tiktok-sqlite') {
      detail.body.append(node('div', sourceText(task), 'item-title'), taskStatePill(task));
      detail.body.append(node('p', formatDate(task.created_at), 'item-sub'));
      (task.deliveries || []).forEach(function (delivery) {
        const receipt = node('div', null, 'item-actions');
        const id = String(delivery.external_id || '');
        receipt.append(node('span', id ? '旧库投稿编号：' + id : '旧库无投稿编号'));
        if (/^(?:BV[0-9A-Za-z]{10}|av[0-9]+)$/.test(id)) {
          receipt.append(link('打开 B 站投稿', 'https://www.bilibili.com/video/' + id, 'btn secondary small'));
        }
        detail.body.append(receipt);
      });
      return detail.root;
    }
    const copyDiagBtn = button('复制任务诊断', function () {
      const lines = ['任务ID: ' + task.id, '来源: ' + sourceText(task), '状态: ' + task.status];
      if (task.error) lines.push('错误: ' + task.error);
      (task.deliveries || []).forEach(function (d) {
        lines.push((d.platform || 'telegram') + ' -> ' + (d.display_name || d.target_id) + ': ' + d.status + (d.external_id ? ' (' + d.external_id + ')' : '') + (d.error ? ' | ' + d.error : ''));
      });
      copyToClipboard(lines.join('\n'), copyDiagBtn, '复制任务诊断', notice);
    }, 'secondary small');
    detail.actions.append(copyDiagBtn);
    if (task.retryable) detail.actions.append(taskWriteButton('重试', function (event) {
      onRetry(task, event.currentTarget);
    }, 'small'));
    const summary = node('div', null, 'section-grid');
    const source = node('div', null, 'span-4'); source.append(node('h4', '来源'), node('p', sourceText(task)));
    const state = node('div', null, 'span-4'); state.append(node('h4', '当前状态'), taskStatePill(task));
    const created = node('div', null, 'span-4'); created.append(node('h4', '创建时间'), node('p', formatDate(task.created_at)));
    const updated = node('div', null, 'span-4'); updated.append(node('h4', '更新时间'), node('p', formatDate(task.updated_at)));
    const retries = node('div', null, 'span-4'); retries.append(node('h4', '已重试次数'), node('p', Number.isInteger(task.retry_count) ? String(task.retry_count) : '未知'));
    const retained = node('div', null, 'span-4'); retained.append(node('h4', '媒体路径状态'), node('p', mediaPresenceText(task)));
    const evidence = node('div', null, 'span-4'); evidence.append(node('h4', '媒体证据'), node('p', artifactEvidenceText(task)));
    const cleanup = node('div', null, 'span-4'); cleanup.append(node('h4', '预计 / 重试时间'), node('p', cleanupPlanText(task)));
    const policy = node('div', null, 'span-4'); policy.append(node('h4', '清理策略'), node('p', cleanupPolicyText(task) + (task.external_cleanup_state ? ' · 外部状态 ' + task.external_cleanup_state : '')));
    const actualCleanup = node('div', null, 'span-4'); actualCleanup.append(node('h4', '实际清理记录'), node('p', formatDate(task.cleanup_completed_at) + (task.cleanup_evidence_source === 'streamlink_recorder_status' ? ' · Streamlink 录制器状态' : '')));
    const cleanupReason = node('div', null, 'span-12'); cleanupReason.classList.add('wrap-text'); cleanupReason.append(node('h4', '未清理原因 / 状态'), node('p', task.cleanup_reason || cleanupTimelineText(task)));
    const target = node('div', null, 'span-4'); target.append(node('h4', 'Telegram 目标'), node('p', targetText(task)));
    summary.append(source, state, created, updated, retries, retained, evidence, cleanup, policy, actualCleanup, cleanupReason, target);
    if (task.error || task.warning) {
      const warning = node('div', null, 'safety-note wrap-text');
      warning.textContent = task.error ? '失败原因（已脱敏）：' + task.error : '任务警告：' + task.warning;
      detail.body.append(warning);
    }
    detail.body.append(executionCard(task, notice));
    const reviewTargets = (task.deliveries || []).filter(function (d) { return d.status === 'failed' || d.status === 'uncertain' || d.platform === 'bilibili'; });
    if (reviewTargets.length) {
      const reviewBox = node('div', null, 'review-box');
      const reviewHead = node('div', null, 'review-box-head');
      reviewHead.append(node('strong', '投稿审核与核对摘要'), node('span', '只读状态与真实回执核验', 'item-sub'));
      reviewBox.append(reviewHead);
      reviewTargets.forEach(function (d) {
        const row = node('div', null, 'item-sub wrap-text');
        row.append(node('strong', (d.platform || 'telegram') + ' → ' + (d.display_name || d.target_id) + ' · ' + deliveryStateText(d)));
        if (d.bilibili_publication_state) {
          row.append(document.createTextNode(' '), statusPill(d.bilibili_publication_state === 'published' ? 'success' : d.bilibili_publication_state === 'reviewing' ? 'warning' : 'danger', biliPublicationLabel(d.bilibili_publication_state)));
        }
        if (d.external_url && /^https:\/\//.test(d.external_url)) {
          const ext = link('查看稿件 ' + (d.external_id || ''), d.external_url, 'btn secondary small');
          ext.target = '_blank';
          ext.rel = 'noopener noreferrer';
          row.append(document.createTextNode(' '), ext);
        }
        if (d.diagnostic_hint) {
          const hintEl = node('div', '诊断建议' + (d.diagnostic_code ? ' [' + d.diagnostic_code + ']' : '') + '：' + d.diagnostic_hint, 'desc-pre');
          row.append(hintEl);
        }
        reviewBox.append(row);
      });
      detail.body.append(reviewBox);
    }
    const receipts = panel('逐目标回执', '', 'task-receipts');
    const timeline = node('div', null, 'timeline');
    if (!(task.deliveries || []).length) receipts.body.append(node('p', '账本暂无目标记录。', 'item-sub'));
    (task.deliveries || []).forEach(function (delivery) {
      const item = node('div', null, 'timeline-item' + (delivery.receipt_confirmed === true ? ' success' : delivery.status === 'failed' || delivery.status === 'uncertain' ? ' danger' : ''));
      const complete = ['done', 'success'].includes(delivery.status);
      const state = complete && !delivery.receipt_confirmed ? '账本已结束 · 回执待核验' : deliveryStateText(delivery);
      const span = node('span', '状态 ' + state + ' · 尝试 ' + (delivery.attempts || 0) + (delivery.external_id ? ' · 平台标识 ' + delivery.external_id : '') + (delivery.error ? ' · ' + delivery.error : ''));
      const proof = delivery.receipt_confirmed === true ? '已核验回执' : delivery.external_id ? '有平台标识 · 回执待核验' : '暂无可核验回执';
      span.append(node('div', proof + ' · 最后更新 ' + formatDate(delivery.updated_at), 'item-sub'));
      if ((delivery.depends_on || []).length) span.append(node('div', '依赖 ' + delivery.depends_on.join('、'), 'item-sub'));
      if (delivery.season_id || delivery.collection_status) {
        const colText = '合集 ' + (delivery.season_id || '—') + ' · 状态 ' + (delivery.collection_status || 'PENDING') + (delivery.collection_attempts ? '（尝试 ' + delivery.collection_attempts + ' 次）' : '') + (delivery.collection_error ? ' · ' + delivery.collection_error : '');
        span.append(node('div', colText, 'item-sub'));
      }
      if (delivery.status === 'uncertain') span.append(node('div', '该目标结果不确定：平台可能已发布，媒体是唯一证据，系统不会自动重试或删除。', 'item-sub'));
      const openListText = openListReceiptText(delivery);
      if (openListText) span.append(node('div', openListText, 'item-sub'));
      const abandonText = deliveryAbandonText(delivery.abandon);
      if (abandonText) span.append(node('div', abandonText, 'item-sub'));
      item.append(node('strong', (delivery.platform || 'telegram') + ' → ' + (delivery.display_name || delivery.target_id || '目标')), span);
      if (delivery.platform === 'openlist' && delivery.status === 'uncertain') {
        item.append(taskWriteButton('安全对账', function (event) {
          event.stopPropagation();
          reconcileOpenListFlow(task, delivery, notice, function () { if (reload) reload(); });
        }, 'secondary small'));
      }
      if (task.managed_by_tgbot && task.media_retained && ['pending', 'waiting', 'failed', 'skipped'].indexOf(delivery.status) >= 0 && !delivery.abandon) {
        item.append(taskWriteButton('放弃', function (event) {
          event.stopPropagation();
          abandonDeliveryFlow(task, delivery, notice, function () { if (reload) reload(); });
        }, 'danger small'));
      }
      timeline.append(item);
    });
    receipts.body.append(timeline);
    const metadata = node('details', null, 'task-metadata');
    metadata.append(node('summary', '任务信息与媒体清理'), summary);
    detail.body.append(receipts.root, metadata);
    if (task.release) {
      const releaseNote = node('div', null, 'safety-note wrap-text');
      releaseNote.textContent = task.release.state === 'deleted'
        ? '媒体已由 janitor 清理完成。'
        : '释放已批准，等待 janitor 异步清理（删除完成前媒体仍在磁盘上）；清理结果与失败原因记录在任务与工件事件中。';
      detail.body.append(releaseNote);
    }
    if (!task.managed_by_tgbot && task.media_retained) {
      const recorderNote = node('div', null, 'safety-note wrap-text');
      recorderNote.textContent = '该媒体由录制器（Showroom / Streamlink）拥有，不属于 GotoBot 自有产物：面板不提供放弃或释放操作，也不会自动删除；请按录制器自身的保留与删除规则人工处置。';
      detail.body.append(recorderNote);
    }
    if (task.managed_by_tgbot && task.media_retained && !task.release) {
      const mediaPanel = panel('媒体处置', '未完成目标必须先逐个放弃（填写原因），且至少一个渠道已成功交付，释放才会被接受；删除始终由 janitor 异步执行。', 'media-disposition-panel');
      const actions = node('div', null, 'item-actions');
      const hasUncertain = (task.deliveries || []).some(function (delivery) { return delivery.status === 'uncertain'; });
      const unfinished = (task.deliveries || []).filter(function (delivery) { return ['pending', 'waiting', 'uploading', 'failed'].indexOf(delivery.status) >= 0 || (delivery.status === 'skipped' && !delivery.abandon); });
      if (hasUncertain) {
        actions.append(node('span', '存在结果不确定的交付：媒体是唯一证据，必须先由真实结果结算；OpenList 目标可在交付时间线中执行只读逐文件对账。', 'item-sub'));
      } else if (unfinished.length) {
        actions.append(node('span', '有 ' + unfinished.length + ' 个目标未结算（见交付时间线，可逐个放弃）。', 'item-sub'));
      } else if (['done', 'failed', 'canceled'].indexOf(task.status) >= 0) {
        actions.append(taskWriteButton('申请释放媒体', function (event) {
          event.stopPropagation();
          releaseMediaFlow(task, notice, function () { if (reload) reload(); });
        }, 'danger small'));
      } else {
        actions.append(node('span', '任务仍在处理中，媒体不可释放。', 'item-sub'));
      }
      mediaPanel.body.append(actions);
      detail.body.append(mediaPanel.root);
    }
    return detail.root;
  }

  async function renderOverview(view, notice) {
    view.replaceChildren();
    const values = await Promise.all([
      api('overview'),
      readAPI('tasks?limit=50&order=updated'),
      readAPI('showroom/overview'),
      readAPI('accounts/failures'),
      readAPI('accounts'),
      readAPI('accounts/targets'),
      readAPI('accounts/rooms'),
      readAPI('tasks?running_only=true&limit=6')
    ]);
    const data = values[0] || {};
    const tasks = data.tasks || {};
    const taskSummary = data.task_summary || {};
    const taskList = values[1].value || [];
    const showroom = values[2].value || {};
    const failures = values[3].value || [];
    const accounts = values[4].value || [];
    const targets = values[5].value || [];
    const roomRules = values[6].value || [];
    const running = (tasks.downloading || 0) + (tasks.uploading || 0);
    const queue = data.queue || {};
    const recording = (showroom.rooms || []).filter(function (room) { return room.state === 'recording'; });
    const recordingKnown = !values[2].error && showroom.status === 'ready';
    const roomRuleKeys = new Set(roomRules.filter(function (rule) { return (rule.source_platform || 'showroom') === 'showroom'; }).map(function (rule) { return String(rule.room_key||'').trim().toLowerCase(); }).filter(Boolean));
    const missingRoomRules = recordingKnown && !values[6].error ? (showroom.rooms || []).filter(function (room) {
      return !roomRuleKeys.has(String(room.room_key||'').trim().toLowerCase());
    }).length : null;
    const hero = node('section', null, 'exa-hero');
    const heroTop = node('div', null, 'exa-hero-top');
    heroTop.append(
      node('h1', '运行工作台', 'exa-hero-title'),
      node('span', '更新于 ' + formatDate(data.generated_at), 'exa-hero-sub')
    );
    const cmdForm = node('form', null, 'exa-command-form');
    const cmdIcon = node('span', null, 'exa-command-icon');
    const searchSVG = navIcon('overview').firstChild;
    searchSVG.replaceChildren();
    const searchPath = document.createElementNS('http://www.w3.org/2000/svg', 'path');
    searchPath.setAttribute('d', 'M18 11a7 7 0 1 1-14 0 7 7 0 0 1 14 0 M20 20l-3.5-3.5');
    searchSVG.append(searchPath);
    cmdIcon.append(searchSVG);
    const cmdInput = input('search', '', '搜索任务 ID、来源平台、账号或内容 ID…');
    cmdInput.className = 'exa-command-input';
    cmdInput.setAttribute('aria-label', '快速检索任务或来源');
    const cmdBtn = submitButton('检索', 'small');
    cmdForm.append(cmdIcon, cmdInput, node('span', 'Enter', 'exa-command-kbd'), cmdBtn);
    cmdForm.addEventListener('submit', function (event) {
      event.preventDefault();
      const q = cmdInput.value.trim();
      window.location.href = q ? '/tasks?q=' + encodeURIComponent(q) : '/tasks';
    });
    const chips = node('div', null, 'exa-chips');
    [
      ['运行中 (' + running + ')', '/tasks?running_only=true', 'is-accent'],
      ['待处理 (' + (tasks.pending || 0) + ')', '/tasks?status=pending', 'is-warn'],
      ['异常失败 (' + (tasks.failed || 0) + ')', '/tasks?failed_only=true', 'is-danger'],
      ['直播录制', '/recordings', 'is-ok'],
      ['交付规则', '/delivery', '']
    ].forEach(function ([text, href, dotCls]) {
      const chip = link('', href, 'exa-chip');
      chip.append(node('span', null, 'exa-chip-dot' + (dotCls ? ' ' + dotCls : '')), node('span', text));
      chips.append(chip);
    });
    hero.append(heroTop, cmdForm, chips);
    view.append(hero);

    const overview = panel('运行状态', '', 'workbench-status');
    overview.actions.append(statusPill('ready', '任务账本可读'), button('刷新状态', function () { renderOverview(view, notice); }, 'secondary small'));
    const metrics = node('div', null, 'workbench-metrics');
    [
      ['运行中', running, '/tasks?running_only=true', 'tasks'],
      ['已排队', queue.enqueued || 0, '/tasks?queue_state=enqueued', 'history'],
      ['待处理', tasks.pending || 0, '/tasks?status=pending', 'sources'],
      ['失败', tasks.failed || 0, '/tasks?failed_only=true', 'system'],
      ['今日完成', taskSummary.today_done || 0, '/tasks?time_range=today&completed_only=true&order=updated&failed_first=false', 'delivery'],
      ['录制中', recordingKnown ? recording.length : '未知', '/recordings', 'recordings']
    ].forEach(function ([label, value, href, icon]) {
      const numVal = Number(value);
      const toneCls = (label === '失败' && numVal > 0) ? ' metric-danger' : ((label === '运行中' || label === '录制中') && numVal > 0 ? ' metric-active' : '');
      const metric = link('', href, 'workbench-metric' + toneCls);
      if (icon === 'recordings') metric.title = 'Showroom 录制中';
      const valEl = node('strong', value);
      metric.append(node('span', label, 'metric-label'), navIcon(icon), valEl);
      animateCount(valEl, value);
      metrics.append(metric);
    });
    overview.body.append(metrics);
    view.append(overview.root);
    const priority = node('div', null, 'section-grid priority-grid workbench-feed');
    const recordingPanel = panel('正在录制', 'Showroom · 更新于 ' + formatDate(showroom.updated_at), 'span-4');
    recordingPanel.actions.append(link('查看录制', '/recordings', 'btn secondary small'));
    const recordingList = node('div', null, 'priority-list');
    if (!recordingKnown) {
      recordingList.append(emptyState('录制状态未知', values[2].error ? '录制摘要读取失败，请检查录制器状态。' : showroom.status === 'stale' ? '最近摘要已过期，无法确认现在是否录制。' : '录制摘要尚不可用。'));
    } else {
      recording.slice(0,6).forEach(function(room){
        const item=node('div',null,'priority-item');item.append(node('strong',room.display_name||room.room_key||'未知房间'),statusPill('recording','录制中'));recordingList.append(item);
      });
      if(!recordingList.childNodes.length)recordingList.append(emptyState('当前没有录制', '录制器已响应；没有房间报告正在录制。'));
    }
    recordingPanel.body.append(recordingList);
    const recent = panel('近期任务', '', 'span-4 recent-runs');
    recent.actions.append(link('查看任务', '/tasks?order=updated&failed_first=false', 'btn secondary small'));
    const recentList = node('div', null, 'priority-list');
    if (values[1].error) {
      recentList.append(emptyState('任务记录读取失败', '请刷新工作台。'));
    } else {
      taskList.slice(0, 6).forEach(function (task) {
        const confirmed = (task.deliveries || []).filter(function (delivery) { return delivery.receipt_confirmed === true; }).length;
        const item = node('div', null, 'priority-item');
        const copy = node('div', null, 'priority-copy');
        const metaLine = node('div', null, 'task-meta-line');
        metaLine.append(node('span', relativeTime(task.updated_at), 'mono'));
        if (confirmed) {
          metaLine.append(node('span', '·', 'task-meta-sep'), node('span', confirmed + ' 个核验回执'));
        }
        if (task.id) {
          metaLine.append(node('span', '·', 'task-meta-sep'), node('span', task.id, 'mono'));
        }
        copy.append(buildTaskTitleLine(task), metaLine);
        item.append(copy, taskStatePill(task));
        recentList.append(item);
      });
      if (!recentList.childNodes.length) recentList.append(emptyState('暂无任务记录', '任务进入账本后会显示在这里。'));
    }
    recent.body.append(recentList);
    const attentionPanel = panel('需要处理', '', 'span-4 issues');
    const attentionList = node('div', null, 'attention-list');
    taskList.filter(function (task) { return task.entry !== 'legacy-tiktok-sqlite' && (task.status === 'failed' || task.warning); }).slice(0, 4).forEach(function (task) {
      const item = node('div', null, 'attention'); item.append(node('span', null, 'status-dot danger'));
      const copy = node('div');
      const metaLine = node('div', null, 'task-meta-line');
      metaLine.append(node('span', taskStage(task)), node('span', '·', 'task-meta-sep'), node('span', task.id, 'mono'));
      copy.append(buildTaskTitleLine(task), metaLine); item.append(copy); attentionList.append(item);
    });
    failures.filter(function(failure){return failure.current===true;}).slice(0, 3).forEach(function (failure) {
      const item = node('div', null, 'attention'); item.append(node('span', null, 'status-dot warning'));
      const copy = node('div'); copy.append(node('strong', (failure.platform || '平台') + ' · ' + (failure.room_key || '未知房间')), node('p', failure.error_code || '上传失败')); item.append(copy); attentionList.append(item);
    });
    if(!recordingKnown){
      const item=node('div',null,'attention');item.append(node('span',null,'status-dot warning'));const copy=node('div');copy.append(link('录制器状态需要核对','/recordings'),node('p',showroom.status==='stale'?'Showroom 摘要已过期':'Showroom 摘要不可用或读取失败'));item.append(copy);attentionList.append(item);
    }
    if(showroom.status==='stale'){
      const item=node('div',null,'attention');item.append(node('span',null,'status-dot warning'));const copy=node('div');copy.append(link('Showroom 数据已过期','/sources/showroom'),node('p','摘要更新于 '+formatDate(showroom.updated_at)));item.append(copy);attentionList.append(item);
    }
    accounts.filter(function(account){return account.status==='cooling_down'||account.status==='needs_login'||account.status==='failed'||account.status==='unavailable';}).slice(0,2).forEach(function(account){const item=node('div',null,'attention');item.append(node('span',null,'status-dot warning'));const copy=node('div');copy.append(link(account.display_name||account.id,'/accounts'),node('p','账号状态：'+account.status));item.append(copy);attentionList.append(item);});
    targets.filter(function(target){return target.verification!=='verified'||!target.enabled||target.last_failure;}).slice(0,2).forEach(function(target){const item=node('div',null,'attention');item.append(node('span',null,'status-dot danger'));const copy=node('div');copy.append(link(target.display_name||target.id,'/delivery'),node('p',target.last_failure||'目标未验证或未启用'));item.append(copy);attentionList.append(item);});
    if(missingRoomRules){const item=node('div',null,'attention');item.append(node('span',null,'status-dot warning'));const copy=node('div');copy.append(link(missingRoomRules+' 个房间缺少交付规则','/delivery'),node('p','录制不受影响，但后续交付目标不完整'));item.append(copy);attentionList.append(item);}
    if(values[1].error||values[3].error||values[4].error||values[5].error||values[6].error){
      const item=node('div',null,'attention');item.append(node('span',null,'status-dot warning'));const copy=node('div');copy.append(node('strong','部分管理数据读取失败'),node('p','无法确认全部告警，请刷新或查看系统状态。'));item.append(copy);attentionList.append(item);
    }
    if (!attentionList.childNodes.length) attentionList.append(emptyState('没有已知待处理问题', '当前已读取的数据中没有失败或告警。'));
    attentionPanel.body.append(attentionList);
    const live = panel('正在执行', '', 'span-4');
    live.actions.append(link('全部运行', '/tasks?running_only=true', 'btn secondary small'));
    const activeTasks = (values[7].value || []).filter(task => ['downloading','uploading'].includes(task.status));
    activeTasks.forEach(function (task) {
      const row = node('div',null,'priority-item');
      const copy = node('div',null,'priority-copy');
      copy.append(buildTaskTitleLine(task), node('span', relativeTime(task.updated_at), 'item-sub mono'));
      row.append(copy, statusPill(task.status));
      live.body.append(row);
    });
    if (!activeTasks.length) live.body.append(emptyState(values[7].error ? '运行列表读取失败' : '当前没有执行中的任务'));
    for (const [section, icon] of [[recordingPanel,'recordings'], [live,'tasks'], [attentionPanel,'system'], [recent,'history']]) {
      section.head.querySelector('h2').prepend(navIcon(icon));
    }
    priority.append(recordingPanel.root, live.root, attentionPanel.root, recent.root);
    view.append(priority);
    const footer = node('footer', null, 'workbench-footer');
    footer.append(node('span', 'GotoRelay · Media Operations · ' + formatDate(data.generated_at), 'mono'));
    const quickNav = node('div', null, 'workbench-footer-links');
    [['来源','/sources'],['人物','/people'],['交付规则与目标','/delivery'],['历史记录','/history'],['平台连接','/integrations'],['系统状态','/system']].forEach(function (item) {
      quickNav.append(link(item[0], item[1]));
    });
    footer.append(quickNav);
    view.append(footer);
  }

  async function renderTasks(view, notice) {
    const refreshBtn = button('就地刷新', function () { load(); }, 'secondary');
    refreshBtn.id = 'tasks-refresh-btn';
    view.replaceChildren(pageHeader([refreshBtn]));
    const urlFilters = new URLSearchParams(window.location.search);
    const filters = panel('查找任务', '', 'run-filters');
    const form = node('form', null, 'form-grid');
    const search = input('search', urlFilters.get('q') || '', '任务 ID、站点、账号或内容');
    const status = select([{value:'',label:'全部状态'},{value:'pending',label:'待处理'},{value:'downloading',label:'下载中'},{value:'uploading',label:'交付中'},{value:'failed',label:'失败'},{value:'done',label:'已完成'},{value:'canceled',label:'已取消'},{value:'cleanup_pending',label:'待清理'},{value:'cleaned',label:'已清理'}], urlFilters.get('status') || '');
    const source = input('search', urlFilters.get('source') || '', '站点、账号或内容 ID');
    const target = input('search', urlFilters.get('target') || '', '目标 ID、名称或用户名');
    const order = select([{value:'',label:'最新创建'},{value:'oldest',label:'最早创建'},{value:'updated',label:'最近更新'}], urlFilters.get('order') || '');
    const queueState = select([{value:'',label:'全部队列状态'},{value:'enqueued',label:'已排队'},{value:'running',label:'正在执行'},{value:'scheduled',label:'计划执行'},{value:'blocked',label:'已阻塞'}], urlFilters.get('queue_state') || '');
    const failureKind = select([{value:'',label:'全部失败类型'},{value:'download',label:'下载失败'},{value:'telegram',label:'Telegram 发送失败'},{value:'file_missing',label:'文件不存在或已清理'}], urlFilters.get('failure_kind') || '');
    failureKind.name = 'failure_kind';
    const timeRange = select([{value:'',label:'全部时间'},{value:'today',label:'今日'},{value:'24h',label:'最近 24 小时'},{value:'7d',label:'最近 7 天'},{value:'30d',label:'最近 30 天'}], urlFilters.get('time_range') || '');
    timeRange.name = 'time_range';
    const retryable = input('checkbox'); retryable.name='retryable'; retryable.checked = urlFilters.get('retryable') === 'true';
    const failedOnly = input('checkbox'); failedOnly.name='failed_only'; failedOnly.checked = urlFilters.get('failed_only') === 'true';
    const activeOnly = input('checkbox'); activeOnly.name='active_only'; activeOnly.checked = urlFilters.get('active_only') === 'true';
    const runningOnly = input('checkbox'); runningOnly.name='running_only'; runningOnly.checked = urlFilters.get('running_only') === 'true';
    const completedOnly = input('checkbox'); completedOnly.name='completed_only'; completedOnly.checked = urlFilters.get('completed_only') === 'true';
    const failedFirst = input('checkbox'); failedFirst.name='failed_first'; failedFirst.checked = urlFilters.get('failed_first') === 'true' || failedOnly.checked;
    const top = node('div', null, 'run-filter-fields');
    const extra = node('details', null, 'advanced-filters');
    const extraFields = node('div', null, 'advanced-filter-fields');
    const switches = node('div', null, 'toolbar run-filter-switches');
    [['任务搜索',search],['状态',status],['来源',source],['排序',order]].forEach(function (item) {
      item[1].setAttribute('aria-label', item[0]);
      top.append(field(item[0], item[1]));
    });
    [['交付目标',target],['失败类型',failureKind],['时间范围',timeRange],['队列状态',queueState]].forEach(function (item) {
      item[1].setAttribute('aria-label', item[0]);
      extraFields.append(field(item[0], item[1]));
    });
    switches.append(checkboxField('仅可重试', retryable), checkboxField('仅失败', failedOnly), checkboxField('仅进行中', activeOnly), checkboxField('仅运行中', runningOnly), checkboxField('仅已完成', completedOnly), checkboxField('失败优先', failedFirst));
    extra.append(node('summary', '更多筛选'), extraFields, switches);
    extra.open = ['target', 'queue_state', 'failure_kind', 'time_range', 'retryable', 'active_only', 'running_only', 'completed_only', 'failed_only'].some(function (key) { return urlFilters.has(key); });
    const filterActions = node('div', null, 'toolbar run-filter-actions');
    filterActions.append(submitButton('应用筛选'), link('清空', '/tasks', 'btn secondary'));
    const quickFilters = node('nav', null, 'toolbar run-quick-filters');
    quickFilters.setAttribute('aria-label', '常用任务筛选');
    const quick = source.value === 'tiktok' ? 'tiktok' : failedOnly.checked ? 'failed' : activeOnly.checked ? 'active' : !status.value && !source.value && !search.value && !runningOnly.checked && !completedOnly.checked && !queueState.value ? 'all' : '';
    [['all','全部','/tasks'],['active','进行中','/tasks?active_only=true'],['failed','失败','/tasks?failed_only=true&failed_first=true'],['tiktok','TikTok 投递','/tasks?source=tiktok&limit=500']].forEach(function (entry) {
      const tab = link(entry[1], entry[2], 'btn ghost small' + (entry[0] === quick ? ' active' : ''));
      if (entry[0] === quick) tab.setAttribute('aria-current', 'page');
      quickFilters.append(tab);
    });
    filterActions.append(quickFilters);
    form.append(top, extra, filterActions);
    filters.body.append(form);
    view.append(filters.root);

    const summaryBar = node('div', null, 'task-summary-bar'); summaryBar.id = 'tasks-summary-bar';
    const countsWrap = node('div', null, 'task-summary-counts');
    const actionsWrap = node('div', null, 'task-summary-actions');
    const selectAllRetry = input('checkbox'); selectAllRetry.id = 'tasks-select-retryable';
    const selectAllWrap = node('label', null, 'checkbox-row');
    selectAllWrap.append(selectAllRetry, node('span', '全选可重试'));
    const batchRetryBtn = button('重试已选 (0)', batchRetrySelected, 'secondary small');
    batchRetryBtn.id = 'tasks-batch-retry-btn';
    batchRetryBtn.disabled = true;
    const autoPollCheck = input('checkbox'); autoPollCheck.id = 'tasks-auto-refresh';
    const autoPollLabel = node('label', null, 'checkbox-row');
    autoPollLabel.append(autoPollCheck, node('span', '自动刷新 15s'));
    actionsWrap.append(selectAllWrap, batchRetryBtn, autoPollLabel);
    summaryBar.append(countsWrap, actionsWrap);
    view.append(summaryBar);

    const workbench = node('div', null, 'task-workbench');
    const list = panel('任务运行', '', 'task-list-panel flush');
    const listHeader = node('div', null, 'run-columns');
    ['任务 / 来源', '状态', '阶段 / 工具', '开始 / 耗时', '交付目标', '操作'].forEach(function (text) { listHeader.append(node('span', text)); });
    listHeader.setAttribute('aria-hidden', 'true');
    const listHost = node('div', null, 'item-list');
    const detailHost = node('div', null, 'task-detail-host');
    detailHost.hidden = true;
    const refreshList = button('刷新列表', function () { load(true); }, 'secondary small');
    const listCount = node('span', '', 'item-sub');
    listCount.setAttribute('role', 'status');
    list.actions.append(listCount, refreshList);
    list.body.append(listHeader, listHost);
    workbench.append(list.root, detailHost);
    view.append(workbench);
    let currentTasks = [];
    let selectedID = urlFilters.get('id') || '';
    const detailReadStatus = node('div', null, 'safety-note');
    detailReadStatus.setAttribute('role', 'status');
    const listReadStatus = node('div', null, 'safety-note');
    listReadStatus.setAttribute('role', 'status');
    listReadStatus.hidden = true;
    list.body.insertBefore(listReadStatus, listHost);
    let detailRequest = 0;
    let listRequest = 0;
    const uiState = {
      selectedIds: new Set(),
      expandedErrors: new Set(),
      onSelectionChange: syncBatchRetryControls,
      onRefresh: function () { return load(true); }
    };
    function syncBatchRetryControls() {
      const retryableTasks = currentTasks.filter(function (t) { return !!t.retryable && !awaitingRetryEvidence(t); });
      const validSet = new Set(retryableTasks.map(function (t) { return t.id; }));
      Array.from(uiState.selectedIds).forEach(function (id) { if (!validSet.has(id)) uiState.selectedIds.delete(id); });
      const count = uiState.selectedIds.size;
      batchRetryBtn.textContent = '重试已选 (' + count + ')';
      batchRetryBtn.disabled = count === 0;
      selectAllRetry.disabled = retryableTasks.length === 0;
      selectAllRetry.checked = retryableTasks.length > 0 && count === retryableTasks.length;
    }
    selectAllRetry.addEventListener('change', function () {
      const retryableTasks = currentTasks.filter(function (t) { return !!t.retryable && !awaitingRetryEvidence(t); });
      if (selectAllRetry.checked) retryableTasks.forEach(function (t) { uiState.selectedIds.add(t.id); });
      else uiState.selectedIds.clear();
      renderTaskRows(currentTasks);
    });
    async function batchRetrySelected() {
      const ids = Array.from(uiState.selectedIds);
      if (!ids.length) return;
      if (!window.confirm('确认重新入队选中的 ' + ids.length + ' 个可重试任务？结果不确定（uncertain）目标不会被包含或重传。')) return;
      batchRetryBtn.disabled = true;
      let okCount = 0; let failCount = 0;
      const concurrency = 4;
      let cursor = 0;
      async function worker() {
        while (cursor < ids.length) {
          const id = ids[cursor++];
          try { await api('tasks/' + encodeURIComponent(id) + '/retry', jsonOptions('POST')); okCount++; uiState.selectedIds.delete(id); }
          catch (_) { failCount++; }
        }
      }
      const workers = [];
      for (let i = 0; i < Math.min(concurrency, ids.length); i++) workers.push(worker());
      await Promise.all(workers);
      showNotice(notice, '批量重试完成：成功 ' + okCount + ' 个' + (failCount ? '，失败 ' + failCount + ' 个' : ''), failCount > 0);
      await load(true);
    }
    const retryInFlight = new Set();
    const retrySubmitted = new Map();
    function awaitingRetryEvidence(task) {
      return retryInFlight.has(task.id) || (
        retrySubmitted.has(task.id) && !(task.retry_count > retrySubmitted.get(task.id))
      );
    }
    async function retryTask(task, action) {
      if (awaitingRetryEvidence(task)) return;
      retryInFlight.add(task.id);
      retrySubmitted.set(task.id, task.retry_count || 0);
      listHost.querySelectorAll('.task-row').forEach(function (row) {
        if (row.querySelector('.run-name').dataset.taskId === task.id) disableTaskWrites(row);
      });
      if (selectedID === task.id) disableTaskWrites(detailHost);
      action.disabled = true;
      action.textContent = '正在提交…';
      try {
        await requestTaskRetry(task);
        retryInFlight.delete(task.id);
        showNotice(notice, '已重新入队：' + task.id, false);
        await load(true);
      } catch (error) {
        action.textContent = '请刷新核对';
        showNotice(notice, '重试请求未获确认，请刷新列表核对任务状态。' + error.message, true);
      } finally {
        retryInFlight.delete(task.id);
      }
    }
    function updateSelection() {
      listHost.querySelectorAll('.run-name').forEach(function (button) {
        const active = button.dataset.taskId === selectedID;
        button.setAttribute('aria-expanded', String(active));
        button.closest('.task-row').classList.toggle('run-selected', active);
      });
    }
    function closeTask(restoreFocus) {
      const previousID = selectedID;
      selectedID = '';
      detailRequest++;
      detailHost.hidden = true;
      workbench.classList.remove('has-selection');
      updateSelection();
      const next = new URL(window.location.href);
      next.searchParams.delete('id');
      window.history.replaceState({}, '', next);
      if (restoreFocus) {
        const active = Array.from(listHost.querySelectorAll('.run-name')).find(function (button) { return button.dataset.taskId === previousID; });
        (active || search).focus();
      }
    }
    function updateCounts(items) {
      const activeN = items.filter(function (t) { return t.status === 'pending' || t.status === 'downloading' || t.status === 'uploading'; }).length;
      const failedN = items.filter(function (t) { return t.status === 'failed'; }).length;
      const retryN = items.filter(function (t) { return !!t.retryable; }).length;
      const uncertainN = items.filter(function (t) { return (t.deliveries || []).some(function (d) { return d.status === 'uncertain'; }); }).length;
      const doneN = items.filter(function (t) { return t.status === 'done' || t.status === 'cleaned'; }).length;
      countsWrap.replaceChildren(
        statusPill(activeN ? 'downloading' : 'idle', '进行中 ' + activeN),
        statusPill(failedN ? 'failed' : 'idle', '失败 ' + failedN),
        statusPill(retryN ? 'warning' : 'idle', '可重试 ' + retryN),
        statusPill(uncertainN ? 'danger' : 'idle', '结果不确定 ' + uncertainN),
        statusPill('done', '已完成 ' + doneN)
      );
    }
    function renderTaskRows(items) {
      listHost.replaceChildren();
      items.forEach(function (task) {
        const row = taskRow(task, function (entry) { openTask(entry, true); }, retryTask, uiState, notice);
        if (awaitingRetryEvidence(task)) disableTaskWrites(row);
        listHost.append(row);
      });
      if (!items.length) listHost.append(emptyState('没有匹配任务', '调整筛选条件后再试。'));
      syncBatchRetryControls();
    }
    async function openTask(task, moveFocus) {
      const request = ++detailRequest;
      selectedID = task.id;
      updateSelection();
      const next = new URL(window.location.href);
      next.searchParams.set('id', task.id);
      window.history.replaceState({}, '', next);
      workbench.classList.add('has-selection');
      detailHost.hidden = false;
      if (!detailHost.childNodes.length || detailHost.dataset.task !== task.id) {
        detailHost.replaceChildren(node('p', '读取任务详情…', 'loading'));
        detailHost.dataset.task = task.id;
      }
      try {
        const fresh = await api('tasks/' + encodeURIComponent(task.id));
        if (request !== detailRequest) return;
        const card = detailsCard(fresh, notice, function () { openTask(fresh, false); }, function () { closeTask(true); }, retryTask);
        if (awaitingRetryEvidence(fresh)) {
          disableTaskWrites(card);
          card.querySelector('.panel-body').prepend(node('p', '重试后的状态仍待核对。请刷新详情。', 'safety-note'));
        }
        detailHost.replaceChildren(card);
        if (moveFocus) {
          const heading = detailHost.querySelector('h2');
          heading.tabIndex = -1;
          heading.focus({preventScroll:true});
          if (window.innerWidth <= 1080) detailHost.scrollIntoView({block:'start'});
        }
      } catch (error) {
        if (request !== detailRequest) return;
        const previous = detailHost.querySelector('.panel');
        detailReadStatus.replaceChildren(node('span', previous ? '详情更新中断，以下为上次读取的记录。' : '任务详情读取失败。'),
          button('重新加载详情', function () { openTask(task, moveFocus); }, 'secondary small'),
          button('关闭详情', function () { closeTask(true); }, 'ghost small'));
        if (previous) {
          disableTaskWrites(previous);
          detailHost.prepend(detailReadStatus);
        } else {
          detailHost.replaceChildren(detailReadStatus);
        }
      }
    }
    async function load(preserve) {
      const request = ++listRequest;
      const query = new URLSearchParams();
      [
        ['status',status.value],['source',source.value.trim()],['target',target.value.trim()],['q',search.value.trim()],
        ['order',order.value],['queue_state',queueState.value],['failure_kind',failureKind.value],['time_range',timeRange.value]
      ].forEach(function (pair) { if (pair[1]) query.set(pair[0], pair[1]); });
      if (urlFilters.get('limit')) query.set('limit', urlFilters.get('limit'));
      if (retryable.checked) query.set('retryable', 'true');
      if (failedOnly.checked) query.set('failed_only', 'true');
      if (activeOnly.checked) query.set('active_only', 'true');
      if (runningOnly.checked) query.set('running_only', 'true');
      if (completedOnly.checked) query.set('completed_only', 'true');
      query.set('failed_first', String(failedFirst.checked));
      const next = new URL(window.location.href);
      next.search = query.toString();
      if (preserve && selectedID) next.searchParams.set('id', selectedID);
      window.history.replaceState({}, '', next);
      listHost.setAttribute('aria-busy', 'true');
      try {
        const data = await api('tasks?' + query.toString());
        if (request !== listRequest) return;
        currentTasks = Array.isArray(data) ? data : [];
        updateCounts(currentTasks);
        renderTaskRows(currentTasks);
        listReadStatus.hidden = true;
        listCount.textContent = currentTasks.length + ' 条';
        const exact = currentTasks.find(function (task) { return task.id === search.value.trim(); });
        const id = (preserve ? selectedID : '') || (exact && exact.id);
        if (id) await openTask({id:id}, false);
        else if (selectedID) closeTask(false);
      } catch (error) {
        if (request !== listRequest) return;
        listReadStatus.hidden = false;
        listReadStatus.textContent = listHost.childNodes.length ? '刷新失败，当前显示上次读取的列表。请点击刷新列表重试。' : '任务列表读取失败，请点击刷新列表重试。';
        disableTaskWrites(listHost);
        detailRequest++;
        disableTaskWrites(detailHost);
      } finally {
        if (request === listRequest) listHost.removeAttribute('aria-busy');
      }
    }
    const pollTimer = window.setInterval(function () {
      if (!view.isConnected) { window.clearInterval(pollTimer); return; }
      if (!autoPollCheck.checked || document.hidden) return;
      const active = document.activeElement;
      if (active && view.contains(active) && /^(INPUT|SELECT|TEXTAREA)$/.test(active.tagName)) return;
      load(true);
    }, 15000);
    form.addEventListener('submit', function (event) { event.preventDefault(); load(false); });
    await load(true);
  }

  function targetCard(target, notice, reload, canVerify, references, outcome) {
    const card = node('article', null, 'entity-card');
    const head = node('div', null, 'entity-card-head');
    const copy = node('div'); copy.append(node('h3', target.display_name || target.id), node('div', target.id, 'sub mono'));
    head.append(copy, statusPill(target.verification, target.enabled ? '已启用' : undefined)); card.append(head);
    const facts = node('div', null, 'entity-facts');
    [['Chat ID',maskChatID(target.chat_id)],['验证',target.verification || 'pending'],['启用',target.enabled ? '是' : '否'],['最后验证',formatDate(target.verified_at)],['规则引用',references ? references+' 个交付规则' : '未引用'],['最近交付',outcome || target.last_failure || '暂无记录']].forEach(function (entry) {
      const fact = node('div', null, 'fact'); fact.append(node('span', entry[0]), node('strong', entry[1])); facts.append(fact);
    });
    card.append(facts);
    const actions = node('div', null, 'item-actions');
    if (target.verification !== 'verified' && canVerify) actions.append(button('发送验证消息', async function () {
      try { await api('accounts/targets/' + encodeURIComponent(target.id) + '/verify', jsonOptions('POST', {})); showNotice(notice, '目标验证成功：' + target.display_name, false); await reload(); } catch (error) { showNotice(notice, error.message, true); }
    }, 'secondary small'));
    if (target.verification !== 'verified' && !canVerify) {
      const unavailable = button('验证服务未接入', null, 'secondary small');
      unavailable.disabled = true;
      actions.append(unavailable);
    }
    card.append(actions); return card;
  }
  function roomRuleCard(rule, targetMap, accountMap, roomNames, onEdit) {
    const card = node('article', null, 'entity-card');
    const head = node('div', null, 'entity-card-head');
    const copy = node('div'); const friendly = (roomNames || {})[rule.room_key];
    copy.append(node('h3', friendly || rule.room_key), node('div', (friendly ? rule.room_key + ' · ' : '') + '规则版本 ' + (rule.version || 1), 'sub'));
    const invalidTargets=(rule.telegram_target_ids||[]).filter(function(id){const target=targetMap[id];return !target||!target.enabled||target.verification!=='verified';});
    const missingAccounts=[rule.bilibili_enabled&&rule.bilibili_account_id,rule.acfun_enabled&&rule.acfun_account_id].filter(function(id){return id&&!accountMap[id];});
    const complete=(rule.telegram_enabled?(rule.telegram_target_ids||[]).length>0:true)&&invalidTargets.length===0&&missingAccounts.length===0;
    head.append(copy, statusPill(!complete?'failed':rule.telegram_enabled || rule.bilibili_enabled || rule.acfun_enabled ? 'active' : 'disabled',!complete?'配置不完整':undefined));
    card.append(head);
    const facts = node('div', null, 'entity-facts');
    [['Telegram',(rule.telegram_target_ids || []).map(function(id){return targetMap[id]&&targetMap[id].display_name||id;}).join('、') || '关闭'],['B站',accountMap[rule.bilibili_account_id]&&accountMap[rule.bilibili_account_id].display_name||rule.bilibili_account_id||'关闭'],['AcFun',accountMap[rule.acfun_account_id]&&accountMap[rule.acfun_account_id].display_name||rule.acfun_account_id||'关闭'],['OpenList',(rule.openlist_target_ids || []).join('、') || '关闭'],['远端目录',rule.openlist_remote_dir || '默认'],['完整性',complete?'完整':'存在失效目标或缺失账号'],['启用',rule.telegram_enabled||rule.bilibili_enabled||rule.acfun_enabled||rule.openlist_enabled?'是':'否'],['更新时间',relativeTime(rule.updated_at)]].forEach(function (entry) {
      const fact = node('div', null, 'fact'); fact.append(node('span', entry[0]), node('strong', entry[1])); facts.append(fact);
    }); card.append(facts);
    if (onEdit) {
      const actions = node('div', null, 'item-actions'); actions.style.marginTop = '10px';
      actions.append(button('编辑', function () { onEdit(rule); }, 'secondary small'));
      card.append(actions);
    }
    return card;
  }
  async function renderDelivery(view, notice) {
    view.replaceChildren(pageHeader());
    var state = {targets:[], openListTargets:[], rules:[], accounts:[], people:[], sourceOptions:[], integrations:[], integrationsAvailable:false, canVerify:false,qqLink:null,qqLinkAvailable:false,
      collectorOverview:null,collectorOverviewAvailable:false,showroomOverview:null,showroomOverviewAvailable:false,
      streamlinkData:null,streamlinkDataAvailable:false,recordingTasks:[],recordingTasksAvailable:false,tasks:[],tasksAvailable:false,biliupOptions:null};
    var editingKey = '';
    var editingTarget = '';
    var queryApplied = false;
    var draftNewPersonID = '';
    var activeDeliveryPlatform = 'all';

    var stats = node('div', null, 'stats delivery-stats'); stats.hidden=true;
    view.append(stats);
    var tabs = node('div', null, 'segmented delivery-tabs');
    var targetTab = button('Telegram 目标', function(){ showTab('targets'); }, '');
    var openListTab = button('OpenList 目标', function(){ showTab('openlist'); }, '');
    openListTab.id = 'delivery-openlist-tab';
    var ruleTab = button('多平台交付规则', function(){ showTab('rules'); }, 'active');
    tabs.append(targetTab, openListTab, ruleTab); view.append(tabs);

    var grid = node('div', null, 'section-grid');
    var targetPanel = panel('Telegram 目标', '', 'span-12 tab-section');
    targetPanel.actions.append(button('刷新目标', function () { refreshDelivery.click(); }, 'secondary small'));
    targetPanel.root.dataset.tab = 'targets'; targetPanel.root.hidden = true;
    var targetEditor = node('details', null, 'editor');
    var targetSummary = node('summary', '添加 Telegram 目标'); targetEditor.append(targetSummary);
    var targetForm = node('form', null, 'form-grid');
    var targetID = input('text', '', 'tg-main');
    var chatID = input('number', '', '-100...');
    var targetName = input('text', '', '主频道');
    targetForm.append(field('目标标识', targetID, 'wide'), field('Chat ID', chatID, 'wide'), field('显示名', targetName, 'wide'));
    var targetActions = node('div', null, 'field full item-actions'); var targetSave=submitButton('保存并等待验证'); var targetCancel=button('取消编辑',resetDeliveryTarget,'secondary');targetCancel.hidden=true;targetActions.append(targetCancel,targetSave);targetForm.append(targetActions);
    var targetContent = node('div', null, 'editor-content');
    targetContent.append(node('div', '加入机器人并授予发消息权限。保存后发送验证消息。', 'safety-note'), targetForm);
    targetEditor.append(targetContent); targetPanel.body.append(targetEditor);
    var targetCards = node('div', null, 'card-grid'); targetCards.style.marginTop = '14px'; targetPanel.body.append(targetCards);

    var openListPanel = panel('OpenList 目标', '', 'span-12 tab-section');
    openListPanel.actions.append(button('刷新目标', function () { refreshDelivery.click(); }, 'secondary small'));
    openListPanel.root.dataset.tab = 'openlist'; openListPanel.root.hidden = true;
    var openListEditor = node('details', null, 'editor');
    var openListSummary = node('summary', '添加 OpenList 目标'); openListEditor.append(openListSummary);
    var openListForm = node('form', null, 'form-grid'); openListForm.id = 'delivery-openlist-form';
    var olID = input('text', '', 'ol-main'); olID.id = 'delivery-openlist-id';
    var olName = input('text', '', '主存储'); olID.readOnly = false;
    var olBaseURL = input('url', '', 'https://cloud.example.com'); olBaseURL.id = 'delivery-openlist-base-url';
    var olPublicBaseURL = input('url', '', 'https://play.example.com（留空回退 API 地址）'); olPublicBaseURL.id = 'delivery-openlist-public-base-url';
    var olMount = input('text', '', '/tgdrive');
    var olAccount = input('text', '', '凭据账号别名，默认使用目标 ID');
    var olVerify = select([{value:'auto',label:'自动（优先驱动哈希）'},{value:'hash',label:'仅接受驱动哈希'},{value:'range',label:'仅接受 Range 样本'},{value:'size',label:'仅大小（弱回执，不授权清理）'}], 'auto');
    var olConcurrency = input('number', '2', '2'); olConcurrency.min = '1'; olConcurrency.max = '4';
    var olEnabled = input('checkbox'); olEnabled.checked = true;
    openListForm.append(field('目标标识', olID, 'wide'), field('显示名', olName, 'wide'), field('API 地址', olBaseURL, 'wide'), field('公网入口（网页/VLC）', olPublicBaseURL, 'wide'), field('挂载路径', olMount, 'wide'), field('凭据账号别名', olAccount, 'wide'), field('校验模式', olVerify, 'wide'), field('并发数（1-4）', olConcurrency, 'wide'), checkboxField('启用该目标', olEnabled));
    var olActions = node('div', null, 'field full item-actions');
    var olSave = submitButton('保存目标'); var olCancel = button('取消编辑', resetOpenListTargetForm, 'secondary'); olCancel.hidden = true; var olDelete = button('删除目标', function(){ if(editingOpenListTarget && window.confirm('删除 OpenList 目标 '+editingOpenListTarget+'？现有规则会失效。')){ api('accounts/openlist-targets/'+encodeURIComponent(editingOpenListTarget),jsonOptions('DELETE')).then(function(){resetOpenListTargetForm();return load();}).catch(function(error){showNotice(notice,error.message,true);}); } }, 'danger'); olDelete.hidden = true;
    olActions.append(olCancel, olDelete, olSave); openListForm.append(olActions);
    openListEditor.append(openListForm); openListPanel.body.append(openListEditor);
    var openListCards = node('div', null, 'card-grid'); openListCards.id = 'delivery-openlist-list'; openListCards.style.marginTop = '14px'; openListPanel.body.append(openListCards);
    var editingOpenListTarget = '';

    var rulePanel = panel('多平台交付规则', '', 'span-12 tab-section');
    rulePanel.root.dataset.tab = 'rules'; rulePanel.root.hidden = false;
    var refreshDelivery = button('刷新交付', async function () {
      if (ruleEditor.open || targetEditor.open || openListEditor.open) {
        showNotice(notice, '请先保存或取消编辑。', true);
        return;
      }
      refreshDelivery.disabled = true;
      try { await load(); } catch (error) { showNotice(notice, error.message, true); }
      finally { refreshDelivery.disabled = false; }
    }, 'secondary small');
    rulePanel.actions.append(refreshDelivery, link('任务账本', '/tasks', 'btn ghost small'), link('TikTok 投递', '/tasks?source=tiktok&limit=500', 'btn ghost small'), link('录制记录', '/recordings', 'btn ghost small'));
    var deliveryPlatformNav = node('div', null, 'delivery-platform-nav'); deliveryPlatformNav.id = 'delivery-platform-nav';
    rulePanel.body.append(deliveryPlatformNav);
    var deliveryBrowseControls = node('div', null, 'delivery-browse-controls');
    var deliverySearch = input('search', '', '搜索来源账号、房间或人物'); deliverySearch.id = 'delivery-search';
    var deliveryFilter = select([
      {value:'all',label:'全部账号'},
      {value:'has_rule',label:'已配置交付规则'},
      {value:'enabled_rule',label:'已选择交付目标'},
      {value:'attention',label:'需要检查'},
      {value:'no_rule',label:'尚无规则'}
    ], 'all'); deliveryFilter.id = 'delivery-rule-filter';
    deliveryBrowseControls.append(field('搜索', deliverySearch, 'wide'), field('筛选', deliveryFilter, 'wide'));
    rulePanel.body.append(deliveryBrowseControls);
    var deliveryPlatformOverview = node('div', null, 'delivery-platform-overview'); deliveryPlatformOverview.id = 'delivery-platform-overview';
    rulePanel.body.append(deliveryPlatformOverview);
    var ruleEditor = node('details', null, 'editor');
    ruleEditor.id = 'delivery-rule-editor';
    var ruleSummary = node('summary', '添加交付规则'); ruleSummary.id='delivery-add-rule'; ruleEditor.append(ruleSummary);
    var ruleForm = node('form', null, 'form-grid');
    ruleForm.id = 'delivery-rule-form';
    var sourcePlatform = select([
      {value:'showroom',label:'Showroom'},
      {value:'x',label:'X（Twitter）'},
      {value:'instagram',label:'Instagram'},
      {value:'youtube',label:'YouTube'},
      {value:'streamlink',label:'Streamlink 通用录制'},
      {value:'melink',label:'ME LINK'},
      {value:'joylink',label:'JOY LINK'},
      {value:'tiktok',label:'TikTok'},
      {value:'tiktoklive',label:'TikTok Live'}
    ], 'showroom');
    sourcePlatform.id = 'delivery-source-platform';
    var sourcePerson = select([{value:'',label:'暂不绑定人物'}], '');
    sourcePerson.id = 'delivery-source-person';
    var sourceAccount = select([{value:'',label:'请选择来源账号'}], '');
    sourceAccount.id = 'delivery-source-account';
    var customAccount = input('text', '', '找不到时输入稳定账号标识');
    var sourceAlias = input('text', '', '页面显示名称');
    var sourcePlatformField = field('来源平台', sourcePlatform, 'wide'); sourcePlatformField.id='delivery-source-platform-field';
    var sourceAccountField = field('监控账号', sourceAccount, 'wide');
    var customAccountField = field('自定义账号标识', customAccount, 'wide'); customAccountField.hidden = true;
    var sourceAliasField = field('来源显示名称', sourceAlias, 'wide');
    var sourcePersonField = field('关联人物', sourcePerson, 'wide');
    var newPersonName = input('text', '', '人物显示名称');
    var newPersonNameField = field('新人物名称', newPersonName, 'wide'); newPersonNameField.hidden = true;
    var sourceIdentitySummary = node('div', '先选择一个已登记或实际配置的来源账号。', 'source-identity-summary');
    var sourceIdentityField = node('div', null, 'field full'); sourceIdentityField.append(sourceIdentitySummary);
    var sourcePlatformNote=node('div',null,'safety-note delivery-source-guidance');sourcePlatformNote.id='delivery-source-platform-guidance';
    var sourceAdvanced = node('details', null, 'showroom-room-details');
    sourceAdvanced.append(node('summary', '来源名称（可选）'), sourceAliasField);
    ruleForm.append(sourcePlatformField, sourceAccountField, customAccountField, sourceIdentityField, sourcePlatformNote, sourcePersonField, newPersonNameField);

    var deliveryPreset = select([
      {value:'custom',label:'自定义交付目标'},
      {value:'telegram',label:'仅 Telegram'},
      {value:'telegram_bilibili',label:'Telegram + B站'},
      {value:'telegram_acfun',label:'Telegram + AcFun'},
      {value:'telegram_openlist',label:'Telegram + OpenList'},
      {value:'all',label:'全部可用平台（推荐）— QQ 群单独选择'},
      {value:'none',label:'暂不交付'}
    ], 'custom');
    deliveryPreset.id = 'delivery-preset';
    ruleForm.append(field('快速交付方案', deliveryPreset, 'full'));
    var targetChoices = node('div', null, 'choice-grid');
    var targetChoiceField = node('div', null, 'field full'); targetChoiceField.append(node('label', 'Telegram 目标'), targetChoices);
    var telegramChoiceActions=node('div',null,'item-actions');
    var chooseAllTelegram=button('选择全部已验证目标',null,'secondary small');
    var clearTelegram=button('清空 Telegram 目标',null,'secondary small');
    telegramChoiceActions.append(chooseAllTelegram,clearTelegram);targetChoiceField.append(telegramChoiceActions);ruleForm.append(targetChoiceField);
    var qqChoices=node('div',null,'choice-grid');var qqChoiceField=node('div',null,'field full');qqChoiceField.id='delivery-qq-field';
    qqChoiceField.append(node('label','QQ 群'),qqChoices,node('div','QQ 群使用独立投递记录；修改后需重启机器人才能生效。','muted small'));
    qqChoiceField.hidden=true;ruleForm.append(qqChoiceField);var qqSelectionDirty=false;
    var biliSelect = select([{value:'',label:'关闭 B站交付'}], ''); biliSelect.id = 'delivery-bilibili-account';
    var biliSeasonID = input('text', '', '可选：B站合集 ID，例如 9000011'); biliSeasonID.id = 'delivery-bilibili-season-id';
    var acfunSelect = select([{value:'',label:'关闭 AcFun 交付'}], ''); acfunSelect.id = 'delivery-acfun-account';
    var openListChoices = node('div', null, 'choice-grid'); openListChoices.id = 'delivery-openlist-choices';
    var openListDir = input('text', '', '可选：远端子目录，例如 2026/11'); openListDir.id = 'delivery-openlist-remote-dir';
    ruleForm.append(field('B站上传账号', biliSelect, 'wide'), field('B站合集 ID', biliSeasonID, 'wide'), field('AcFun 上传账号', acfunSelect, 'wide'), field('OpenList 目标（可多选）', openListChoices, 'full'), field('OpenList 远端子目录', openListDir, 'wide'));
    var namingDetails=node('details',null,'showroom-room-details');namingDetails.append(node('summary','命名、简介与标签（可选）'));
    var namingBody=node('div',null,'form-grid');
    var titlePreset=select([
      {value:'',label:'沿用运行时默认标题'},
      {value:'【{person}】{site} {date}',label:'人物 + 平台 + 日期（推荐）'},
      {value:'【{date}】{person} {site}',label:'日期 + 人物 + 平台'},
      {value:'{person} {site} {datetime}',label:'人物 + 平台 + 完整时间'},
      {value:'{person} {account} {date}',label:'人物 + 账号 + 日期'},
      {value:'__custom__',label:'自定义标题模板…'}
    ], '');
    var titleTemplate = input('text', '', '可用：{person} {date} {datetime} {site} {account} {content_id}');
    var titleTemplateField=field('自定义标题模板',titleTemplate,'full');titleTemplateField.hidden=true;
    var description = node('textarea'); description.id = 'delivery-description'; description.rows = 4; description.placeholder = '留空时保留运行时原配置。';
    var tags = input('text', '', '用逗号分隔；也可点击下方推荐标签');
    var tagActions=node('div',null,'field full item-actions');
    var recommendTags=button('使用人物与平台标签',null,'secondary small');
    var liveTags=button('添加“直播录像”',null,'secondary small');
    var clearTags=button('清空标签',null,'secondary small');tagActions.append(recommendTags,liveTags,clearTags);
    var formatCounter=node('div','标题 0/80 · 简介 0/2000 · 标签 0/12','format-counter-row');
    formatCounter.id='delivery-format-counter';
    var previewFormatBtn=button('预览投稿格式',null,'secondary small');
    previewFormatBtn.id='delivery-format-preview-btn';
    var previewFormatBox=node('div',null,'cli-preview-box');
    previewFormatBox.id='delivery-format-preview-box';
    previewFormatBox.hidden=true;
    namingBody.append(field('标题样式',titlePreset,'full'),titleTemplateField,field('简介',description,'full'),field('标签',tags,'full'),tagActions,formatCounter,previewFormatBtn,previewFormatBox);
    namingDetails.append(namingBody);ruleForm.append(namingDetails);

    var biliupTemplateDetails=node('details',null,'showroom-room-details');
    biliupTemplateDetails.id='delivery-biliup-template-details';
    biliupTemplateDetails.append(node('summary','B站投稿模板与参数（biliup CLI，可选）'));
    var biliupTemplateBody=node('div',null,'form-grid');
    var biliPartitionSelect=select([
      {value:'0',label:'沿用运行时默认分区 (171)'},
      {value:'171',label:'171 · 电子竞技'},
      {value:'20',label:'20 · 宅舞'},
      {value:'17',label:'17 · 单机游戏'},
      {value:'21',label:'21 · 日常'},
      {value:'138',label:'138 · 搞笑'},
      {value:'24',label:'24 · MAD·AMV'},
      {value:'27',label:'27 · 综合'},
      {value:'130',label:'130 · 音乐综合'},
      {value:'137',label:'137 · 明星综合'},
      {value:'__custom__',label:'自定义分区 tid…'}
    ],'0');
    biliPartitionSelect.id='delivery-bilibili-partition';
    var biliPartitionCustom=input('number','','例如 20');
    biliPartitionCustom.id='delivery-bilibili-partition-custom';
    biliPartitionCustom.min='1';
    var biliPartitionCustomField=field('自定义分区 tid',biliPartitionCustom,'wide');
    biliPartitionCustomField.hidden=true;
    var biliCopyrightSelect=select([
      {value:'0',label:'自动（有转载来源时选转载）'},
      {value:'1',label:'1 · 自制'},
      {value:'2',label:'2 · 转载'}
    ],'0');
    biliCopyrightSelect.id='delivery-bilibili-copyright';
    var biliDTimeSelect=select([
      {value:'0',label:'立即投稿（不定时）'},
      {value:'14400',label:'4 小时后（14400s）'},
      {value:'28800',label:'8 小时后（28800s）'},
      {value:'43200',label:'12 小时后（43200s）'},
      {value:'86400',label:'24 小时后（86400s）'}
    ],'0');
    biliDTimeSelect.id='delivery-bilibili-dtime';
    var biliLineSelect=select([
      {value:'',label:'自动选择线路'},
      {value:'tx',label:'tx（腾讯云）'},
      {value:'bda2',label:'bda2（百度云）'},
      {value:'bldsa',label:'bldsa（B站自建）'},
      {value:'txa',label:'txa'},
      {value:'bda',label:'bda'}
    ],'');
    biliLineSelect.id='delivery-bilibili-line';
    var biliSubmitSelect=select([
      {value:'',label:'默认接口（Web 投稿）'},
      {value:'web',label:'web（Web 投稿接口）'},
    ],'');
    biliSubmitSelect.id='delivery-bilibili-submit';
    var biliDynamicInput=input('text','','可选：投稿同步发布空间动态');
    biliDynamicInput.id='delivery-bilibili-dynamic';
    var biliNoReprintCheck=input('checkbox');
    biliNoReprintCheck.id='delivery-bilibili-no-reprint';
    var biliAccountStatusNote=node('div','','safety-note');
    biliAccountStatusNote.id='delivery-bilibili-account-note';
    var biliBackendNote=node('div','Showroom Bilibili backend: 尚未读取','safety-note');
    biliupTemplateBody.append(
      field('投稿分区 (tid)',biliPartitionSelect,'wide'),
      biliPartitionCustomField,
      field('稿件类型',biliCopyrightSelect,'wide'),
      field('定时延迟 (dtime)',biliDTimeSelect,'wide'),
      field('上传线路 (--line)',biliLineSelect,'wide'),
      field('提交接口 (--submit)',biliSubmitSelect,'wide'),
      field('投稿后端',biliBackendNote,'full'),
      field('空间动态 (--dynamic)',biliDynamicInput,'full'),
      checkboxField('禁止转载 (--no-reprint)',biliNoReprintCheck),
      biliAccountStatusNote
    );
    biliupTemplateDetails.append(biliupTemplateBody);
    ruleForm.append(biliupTemplateDetails);
    var namingHelp = node('div', '账号选择只读；点击保存后才写入全局人物绑定和交付规则。若两项保存结果不同，会分别提示。', 'delivery-save-status');
    var ruleActions = node('div', null, 'field full toolbar');
    var cancelEdit = button('取消编辑', function(){ resetRuleForm(); }, 'secondary'); cancelEdit.hidden = true;
    var saveRule = submitButton('保存交付规则'); ruleActions.append(cancelEdit, saveRule); ruleForm.append(ruleActions);
    ruleForm.insertBefore(sourceAdvanced, namingDetails);
    ruleForm.insertBefore(namingHelp, ruleActions);
    var ruleContent = node('div', null, 'editor-content'); ruleContent.append(ruleForm); ruleEditor.append(ruleContent); rulePanel.body.append(ruleEditor);
    var ruleCards = node('div', null, 'delivery-rule-results'); ruleCards.id='delivery-rule-list'; rulePanel.body.append(ruleCards);
    grid.append(targetPanel.root,openListPanel.root,rulePanel.root);view.append(grid);
    function showTab(name) {
      targetPanel.root.hidden = name !== 'targets'; openListPanel.root.hidden = name !== 'openlist'; rulePanel.root.hidden = name !== 'rules';
      stats.hidden = name === 'rules';
      targetTab.classList.toggle('active', name === 'targets'); openListTab.classList.toggle('active', name === 'openlist'); ruleTab.classList.toggle('active', name === 'rules');
    }
    function sourceKey(platform, accountID) { return String(platform || '') + '\u0000' + String(accountID || ''); }
    function normalizeDeliveryKey(value) { return String(value || '').trim().replace(/^@/, '').toLowerCase(); }
    function sourceObjectLabel(platform) {
      return ({showroom:'Showroom 房间',streamlink:'Streamlink 目标',x:'X 账号',instagram:'Instagram 账号',youtube:'YouTube 频道',melink:'ME LINK 房间',joylink:'JOY LINK 房间',tiktok:'TikTok 账号',tiktoklive:'TikTok 直播间'})[platform] || '来源账号';
    }
    function sourcePlatformGuidance(platform) {
      var guidance={
        showroom:'Showroom 录制状态在来源页核对；交付规则只影响后续新录制任务，不会回补旧录像。',
        streamlink:'Streamlink 录制目标和最近状态在来源页核对；交付规则不会启动录制。',
        x:'X 来源身份与 Go / 旧监控状态在来源页核对；本规则只处理已产生的内容，不会启动采集。',
        instagram:'Instagram 仅按 Stories 来源规则管理；Cookie 与采集状态在来源页核对，本规则不会启动抓取。',
        youtube:'YouTube 频道和采集状态在来源页核对；本规则只决定新任务的交付目标。',
        melink:'ME LINK 房间和定时检查状态在来源详情核对；本规则只决定已发现内容的交付目标。',
        joylink:'JOY LINK 房间和定时检查状态在来源详情核对；本规则只决定已发现内容的交付目标。',
        tiktok:'TikTok 来源与 Go Collector 状态在来源页核对；本规则不会启动下载或自动补发。',
        tiktoklive:'TikTok Live 房间和录制状态在来源页核对；本规则只决定完成后的交付目标。'
      };
      return guidance[platform]||'这里设置来源到目标的路由；采集或录制是否运行请查看对应来源页面。';
    }
    function updateSourcePlatformGuidance() { sourcePlatformNote.textContent=sourcePlatformGuidance(sourcePlatform.value); }
    function deliveryPlatformLabel(platform) {
      if(platform==='all')return '全部概览';
      if(platform==='other')return '其他已有平台';
      return platformAlias(platform);
    }
    function hasConfiguredDestinations(rule) {
      return !!(rule&&(rule.telegram_enabled||rule.bilibili_enabled||rule.acfun_enabled||rule.openlist_enabled));
    }
    function eligibleUploadAccount(account, platform) {
      return !!(account&&account.platform===platform&&account.enabled&&account.status==='ready'&&(account.purpose==='upload'||account.purpose==='both'));
    }
    function deliveryDestinationState(rule, targetMap, accountMap) {
      if(!rule)return '尚未配置交付规则';
      var entries=[];
      if(rule.telegram_enabled){
        var targets=(rule.telegram_target_ids||[]).map(function(id){return targetMap[id];}).filter(Boolean);
        var usable=targets.filter(function(target){return target.enabled&&target.verification==='verified';}).length;
        entries.push(usable?('Telegram '+usable+' 个目标可用'):'Telegram 目标待验证');
      }
      if(rule.bilibili_enabled){var bili=accountMap[rule.bilibili_account_id];entries.push(eligibleUploadAccount(bili,'bilibili')?'B站账号可用':'B站账号需检查');}
      if(rule.acfun_enabled){var acfun=accountMap[rule.acfun_account_id];entries.push(eligibleUploadAccount(acfun,'acfun')?'AcFun 账号可用':'AcFun 账号需检查');}
      if(rule.openlist_enabled)entries.push((rule.openlist_target_ids||[]).length?'OpenList '+(rule.openlist_target_ids||[]).length+' 个目标':'OpenList 目标需检查');
      return entries.length?entries.join(' · '):'规则已保存，但尚未选择交付目标';
    }
    function latestCollectorRecord(platform, accountID) {
      if(!state.collectorOverviewAvailable||!state.collectorOverview)return null;
      var records=(state.collectorOverview.archive||[]).filter(function(record){
        return record.source&&String(record.source.platform||'').toLowerCase()===String(platform||'').toLowerCase()&&normalizeDeliveryKey(record.source.account)===normalizeDeliveryKey(accountID);
      });
      records.sort(function(a,b){return new Date(b.updated_at||b.created_at||0)-new Date(a.updated_at||a.created_at||0);});
      return records[0]||null;
    }
    function latestTaskForSource(platform, accountID) {
      var tasks=[];
      if(platform==='showroom'&&state.recordingTasksAvailable)tasks=state.recordingTasks||[];
      else if(state.tasksAvailable)tasks=state.tasks||[];
      var matches=tasks.filter(function(task){
        var taskSource=(task.task&&task.task.source)||task.source||{};
        var p3=task.p3||{};
        if(platform==='showroom'&&normalizeDeliveryKey(p3.room_key)===normalizeDeliveryKey(accountID))return true;
        return String(taskSource.site||'').toLowerCase()===String(platform||'').toLowerCase()&&normalizeDeliveryKey(taskSource.account)===normalizeDeliveryKey(accountID);
      });
      matches.sort(function(a,b){return new Date(b.updated_at||b.created_at||0)-new Date(a.updated_at||a.created_at||0);});
      return matches[0]||null;
    }
    function collectionStatus(row) {
      var platform=row.platform;
      if(platform==='showroom'){
        if(!state.showroomOverviewAvailable||!state.showroomOverview)return{label:'录制状态不可用',tone:'warning',kind:'unknown',known:false};
        var overview=state.showroomOverview;
        if(overview.status!=='ready')return{label:overview.status==='stale'?'录制摘要已过期':'录制器摘要不可用',tone:'warning',kind:'unknown',known:false};
        var room=(overview.rooms||[]).find(function(item){return normalizeDeliveryKey(item.room_key)===normalizeDeliveryKey(row.account_id);});
        if(!room)return{label:'新鲜摘要未找到该房间',tone:'warning',kind:'unavailable',known:true};
        var label=room.state==='recording'?'录制中':room.state==='idle'?'空闲':String(room.state||'状态未知');
        if(room.last_download_at)label+=' · 最近记录 '+relativeTime(room.last_download_at);
        return{label:label,tone:room.state==='recording'?'live':'configured',kind:room.state==='recording'?'recording':room.state==='idle'?'idle':'unknown',known:true};
      }
      if(platform==='streamlink'){
        if(!state.streamlinkDataAvailable||!state.streamlinkData)return{label:'录制状态不可用',tone:'warning',kind:'unknown',known:false};
        var target=(state.streamlinkData.targets||[]).find(function(item){return normalizeDeliveryKey(item.id)===normalizeDeliveryKey(row.account_id);});
        if(!target)return{label:'录制目标状态不可用',tone:'warning',kind:'unavailable',known:true};
        if(!state.streamlinkData.enabled||target.enabled===false)return{label:'录制目标已停用',tone:'disabled',kind:'paused',known:true};
        var streamState=((state.streamlinkData.status||{}).targets||{})[target.id];
        if(!streamState)return{label:'目标已配置 · 暂无运行快照',tone:'configured',kind:'configured',known:true};
        var streamLabels={recording:'录制中',waiting_or_recording:'等待或录制中',idle:'空闲',error:'录制失败',stopped:'已停止',starting:'启动中'};
        var streamLabel=streamLabels[streamState.state]||'运行状态未知';
        if(streamState.last_checked_at)streamLabel+=' · 检查 '+relativeTime(streamState.last_checked_at);
        if(streamState.state==='error'&&streamState.last_error)streamLabel+=' · 错误详情见来源页';
        return{label:streamLabel,tone:streamState.state==='error'?'warning':streamState.state==='recording'?'live':'configured',kind:streamState.state==='error'?'error':streamState.state==='recording'?'recording':streamState.state==='idle'?'idle':'checked',known:true};
      }
      var runtime=row.option&&row.option.runtime;
      if(runtime&&runtime.reason==='legacy_source_requires_migration')return{label:'Go 原生采集未接管 · 旧监控状态另查',tone:'warning',kind:'unmanaged',known:true};
      if(runtime&&runtime.scope==='go_collector_room_polling'){
        if(runtime.enabled_applied===true&&runtime.polling_enabled===true)return{label:sourceRuntimeControlText(row.option),tone:'configured',kind:'configured',known:true};
        if(runtime.enabled_applied===true&&runtime.polling_enabled===false)return{label:sourceRuntimeControlText(row.option),tone:'warning',kind:'paused',known:true};
        return{label:sourceRuntimeControlText(row.option),tone:'warning',kind:'unavailable',known:false};
      }
      if(runtime&&runtime.enabled_applied===true&&runtime.polling_enabled===false)return{label:sourceRuntimeControlText(row.option),tone:'warning',kind:'paused',known:true};
      if(!state.collectorOverviewAvailable||!state.collectorOverview){
        if(runtime&&runtime.native_configured&&runtime.managed&&runtime.polling_enabled===true)return{label:'Go 轮询配置已启用 · 实际检查状态不可用',tone:'warning',kind:'unknown',known:false};
        if(runtime&&runtime.reason&&runtime.reason!=='enabled')return{label:sourceRuntimeControlText(row.option),tone:'warning',kind:'unavailable',known:false};
        return{label:'采集状态不可用',tone:'warning',kind:'unknown',known:false};
      }
      var sourceKey=runtime&&runtime.source_key||String(platform||'').toLowerCase()+':'+normalizeDeliveryKey(row.account_id);
      var data=state.collectorOverview;
      var paused=(data.paused_sources||[]).indexOf(sourceKey)>=0;
      var configured=(data.configured_sources||[]).indexOf(sourceKey)>=0;
      var collectorState=(data.states||[]).find(function(item){return item.source_key===sourceKey;});
      if(paused)return{label:'Go 定时采集已暂停',tone:'warning',kind:'paused',known:true};
      if(collectorState&&collectorState.last_error)return{label:'最近检查失败 · '+collectorState.last_error,tone:'warning',kind:'error',known:true};
      if(collectorState&&collectorHasSuccessfulCheck(collectorState))return{label:'最近检查成功 '+relativeTime(collectorState.last_success_at),tone:'success',kind:'success',known:true};
      if(configured)return{label:'Go 采集已配置 · 暂无成功检查记录',tone:'configured',kind:'configured',known:true};
      if(runtime&&runtime.reason&&runtime.reason!=='enabled')return{label:sourceRuntimeControlText(row.option),tone:'warning',kind:'unavailable',known:true};
      return{label:'需要检查采集器配置',tone:'warning',kind:'unavailable',known:true};
    }
    function queueStateForRow(row, collectorRecord, task) {
      if(task){
        var status=String(task.status||((task.p3||{}).state)||'任务已创建');
        var deliveryList=task.deliveries||((task.p3||{}).deliveries)||[];
        var deliverySummary=deliveryList.map(function(item){return platformAlias(item.platform)+': '+String(item.status||'未知');}).join(' · ');
        return{label:'已创建 '+(task.id||'任务'),deliveryLabel:deliverySummary||('任务状态：'+status),tone:status==='failed'?'warning':status==='done'||status==='cleaned'?'success':'configured',taskID:task.id||''};
      }
      if(collectorRecord){
        var pipeline=collectorRecord.pipeline||{};
        var map={not_submitted:'尚未提交任务',pending_submission:'等待提交任务',baseline:'历史基线（不自动入队）',replay_cached:'已缓存，查看回执',accepted_unverified:'旧监控已受理，交付未核实',legacy_history:'旧历史记录',legacy_unconfirmed:'旧任务状态未确认',unrouted:'尚无交付路由',submission_failed:'任务提交失败',replay_failed:'回放交付失败',receipt_unavailable:'任务回执暂不可用',receipt_missing:'任务回执缺失',receipt_identity_mismatch:'任务来源不一致',uncertain:'交付结果不确定',failed:'交付失败',partial:'部分目标完成',pending:'任务处理中',required_complete:'必要交付已完成',unconfirmed:'交付未确认'};
        var queueLabel=collectorRecord.task_id?'已记录任务编号':pipeline.delivery_state==='pending_submission'?'等待创建任务':pipeline.delivery_state==='unrouted'?'尚无交付路由':'暂无任务编号';
        return{label:queueLabel,deliveryLabel:map[pipeline.delivery_state]||'交付证据未知',tone:pipeline.delivery_state==='failed'||pipeline.delivery_state==='submission_failed'?'warning':pipeline.delivery_state==='required_complete'?'success':'configured',taskID:collectorRecord.task_id||''};
      }
      if(row.platform==='showroom'){
        if(!state.recordingTasksAvailable)return{label:'任务账本不可用',deliveryLabel:'交付状态不可用',tone:'warning',taskID:''};
        return{label:'暂无匹配的录制任务',deliveryLabel:'尚无上传回执',tone:'configured',taskID:''};
      }
      if(!state.tasksAvailable)return{label:'任务状态不可用',deliveryLabel:'交付状态不可用',tone:'warning',taskID:''};
      return{label:'近期任务列表中未找到该来源',deliveryLabel:'尚无交付回执',tone:'configured',taskID:''};
    }
    function downloadStateForRow(row, collectorRecord, task) {
      if(collectorRecord&&collectorRecord.pipeline){
        var stateText={not_required:'无需下载',not_recorded:'尚无下载记录',unavailable:'下载证据不可用',partial_recorded:'部分媒体有记录',recorded:'下载完成已记录',failed:'媒体下载失败'};
        return stateText[collectorRecord.pipeline.download_state]||'下载状态未知';
      }
      if(task){
        var p3=task.p3||{};
        var p3Text={detected:'已检测',recording:'录制中',file_ready:'文件就绪',waiting:'等待交付',uploading:'交付中',success:'成功',failed:'失败',uncertain:'结果不确定',retention:'保留期',cleaned:'已清理'};
        return p3Text[p3.state]||'任务已创建';
      }
      return row.platform==='showroom'?(state.recordingTasksAvailable?'暂无录制任务':'下载状态不可用'):(!state.tasksAvailable?'下载状态不可用':'暂无近期下载任务');
    }
    function deliveryPipelineCard(row, collectorRecord, task, collection) {
      var facts=node('div',null,'delivery-flow-grid');
      var discovered=collectorRecord?collectorDiscoveryLabel(collectorRecord)+' '+relativeTime(collectorRecord.updated_at||collectorRecord.created_at):task?'任务账本存在该来源记录':row.platform==='showroom'&&state.showroomOverviewAvailable?'录制摘要中暂无近期任务':state.collectorOverviewAvailable?'近期摘要中无此来源记录':'采集状态不可用';
      var discoveryTone=collectorRecord&&collectorRecord.pipeline&&collectorRecord.pipeline.discovery_state==='discovered'?'success':'configured';
      var queue=queueStateForRow(row,collectorRecord,task);
      var steps=[
        ['来源配置',sourceConfigurationStatus(row.option).label,sourceConfigurationStatus(row.option).tone],
        ['采集 / 录制',collection.label,collection.tone],
        ['发现内容',discovered,discoveryTone],
        ['创建任务',queue.label,queue.tone],
        ['下载',downloadStateForRow(row,collectorRecord,task),collectorRecord||task?'configured':'warning'],
        ['上传 / 转发',queue.deliveryLabel||'交付状态不可用',queue.tone]
      ];
      steps.forEach(function(step){var item=node('div',null,'delivery-flow-step '+(step[2]||''));item.append(node('span',step[0]),node('strong',step[1]));facts.append(item);});
      return facts;
    }
    function readDeliveryAPI(pathPart) {
      return api(pathPart).then(function(data){return{available:true,data:data};}).catch(function(error){
        if(error&&error.status===401)throw error;
        return{available:false,data:null};
      });
    }
    function deliveryPlatformOrder() {
      var known=['showroom','streamlink','x','instagram','tiktok','melink','joylink','youtube','tiktoklive'];
      var present={};
      state.sourceOptions.forEach(function(item){if(item.platform)present[item.platform]=true;});
      state.rules.forEach(function(item){var platform=item.source_platform||'showroom';if(platform)present[platform]=true;});
      var result=known.filter(function(platform){return present[platform];});
      if(Object.keys(present).some(function(platform){return known.indexOf(platform)<0;}))result.push('other');
      return result;
    }
    function otherDeliveryPlatforms() {
      var known=['showroom','streamlink','x','instagram','tiktok','melink','joylink','youtube','tiktoklive'];var present={};
      state.sourceOptions.forEach(function(item){if(item.platform&&known.indexOf(item.platform)<0)present[item.platform]=true;});
      state.rules.forEach(function(item){var platform=item.source_platform||'showroom';if(platform&&known.indexOf(platform)<0)present[platform]=true;});
      return Object.keys(present).sort();
    }
    function syncDeliverySourcePlatformOptions() {
      var known=Array.prototype.map.call(sourcePlatform.options,function(option){return option.value;});
      var extras=otherDeliveryPlatforms();
      extras.forEach(function(platform){if(known.indexOf(platform)>=0)return;var option=document.createElement('option');option.value=platform;option.textContent=platformAlias(platform);sourcePlatform.append(option);});
    }
    function integrationEnabled(platform) {
      if(!state.integrationsAvailable)return null;
      var entry=(state.integrations||[]).find(function(item){return item.platform===platform;});
      return entry?entry.enabled!==false:true;
    }
    function deliveryRows(platform) {
      var rows={};
      state.sourceOptions.forEach(function(option){
        if(platform!=='other'&&option.platform!==platform)return;
        if(platform==='other'&&otherDeliveryPlatforms().indexOf(option.platform)<0)return;
        var key=normalizeDeliveryKey(option.platform)+'\u0000'+normalizeDeliveryKey(option.account_id);
        rows[key]={platform:option.platform,account_id:option.account_id,display_name:option.display_name||option.account_id,option:option,rule:null};
      });
      state.rules.forEach(function(rule){
        var rulePlatform=rule.source_platform||'showroom';
        if(platform!=='other'&&rulePlatform!==platform)return;
        if(platform==='other'&&otherDeliveryPlatforms().indexOf(rulePlatform)<0)return;
        var key=normalizeDeliveryKey(rulePlatform)+'\u0000'+normalizeDeliveryKey(rule.room_key);
        var row=rows[key]||{platform:rulePlatform,account_id:rule.room_key,display_name:rule.source_display_name||rule.room_key,option:null,rule:null};
        row.rule=rule;
        row.display_name=rule.source_display_name||row.display_name;
        rows[key]=row;
      });
      return Object.keys(rows).map(function(key){return rows[key];}).sort(function(a,b){return String(a.display_name).localeCompare(String(b.display_name));});
    }
    function deliveryRuleHasAvailableTarget(rule,targetMap,accountMap) {
      if(!hasConfiguredDestinations(rule))return false;
      var telegramGate=integrationEnabled('telegram');
      var bilibiliGate=integrationEnabled('bilibili');
      var acfunGate=integrationEnabled('acfun');
      var telegram=(rule.telegram_enabled&&telegramGate!==false)&&(rule.telegram_target_ids||[]).some(function(id){var target=targetMap[id];return !!(target&&target.enabled&&target.verification==='verified');});
      var bilibili=rule.bilibili_enabled&&bilibiliGate!==false&&eligibleUploadAccount(accountMap[rule.bilibili_account_id],'bilibili');
      var acfun=rule.acfun_enabled&&acfunGate!==false&&eligibleUploadAccount(accountMap[rule.acfun_account_id],'acfun');
      var openListGate=integrationEnabled('openlist');
      var openList=rule.openlist_enabled&&openListGate!==false&&(rule.openlist_target_ids||[]).some(function(id){return enabledOpenListTargets().some(function(target){return target.id===id;});});
      return state.integrationsAvailable&&(telegram||bilibili||acfun||openList);
    }
    function deliveryDestinationState(rule,targetMap,accountMap) {
      if(!rule)return '未配置交付规则';
      var entries=[];
      function gateLabel(platform){var enabled=integrationEnabled(platform);return enabled===null?'平台开关状态不可用':enabled?'':'平台总开关已停用';}
      if(rule.telegram_enabled){
        var telegramGate=gateLabel('telegram');
        var targets=(rule.telegram_target_ids||[]).map(function(id){return targetMap[id];}).filter(Boolean);
        var usable=targets.filter(function(target){return target.enabled&&target.verification==='verified';}).length;
        entries.push(telegramGate|| (usable?'Telegram '+usable+' 个目标已验证':'Telegram 目标未验证或已停用'));
      }
      if(rule.bilibili_enabled){var biliGate=gateLabel('bilibili');entries.push(biliGate||(eligibleUploadAccount(accountMap[rule.bilibili_account_id],'bilibili')?'B站账号状态就绪 · 投稿器状态未核验':'B站上传账号需检查'));}
      if(rule.acfun_enabled){var acfunGate=gateLabel('acfun');entries.push(acfunGate||(eligibleUploadAccount(accountMap[rule.acfun_account_id],'acfun')?'AcFun 账号状态就绪 · 投稿器状态未核验':'AcFun 投稿账号需检查'));}
      if(rule.openlist_enabled){var olGate=gateLabel('openlist');var usable=enabledOpenListTargets().filter(function(target){return (rule.openlist_target_ids||[]).indexOf(target.id)>=0;}).length;entries.push(olGate||(usable?'OpenList '+usable+' 个目标可用':'OpenList 目标未启用或不存在'));}
      return entries.length?entries.join(' · '):'规则已保存，但尚未选择交付目标';
    }
    function deliverySourceRowsForSearch(platforms) {
      var rows=[];
      (platforms||[]).forEach(function(platform){rows=rows.concat(deliveryRows(platform));});
      return rows;
    }
    function deliverySearchText(row) {
      var option=row.option||{};var rule=row.rule||{};
      return [row.platform,row.account_id,row.display_name,option.handle,option.person_display_name,rule.person_id,rule.source_display_name].filter(Boolean).join(' ').toLowerCase();
    }
    function deliveryFilterMatches(row,filter,targetMap,accountMap) {
      if(filter==='has_rule')return !!row.rule;
      if(filter==='enabled_rule')return hasConfiguredDestinations(row.rule);
      if(filter==='no_rule')return !row.rule;
      if(filter==='attention'){
        var collection=collectionStatus(row);
        var record=latestCollectorRecord(row.platform,row.account_id);
        var task=latestTaskForSource(row.platform,row.account_id);
        return !row.rule||!deliveryRuleHasAvailableTarget(row.rule,targetMap,accountMap)||['warning','danger','unknown','unavailable','error','unmanaged','configured'].indexOf(collection.kind)>=0||(!record&&!task);
      }
      return true;
    }
    function resetDeliveryTarget(){editingTarget='';targetForm.reset();targetID.readOnly=false;targetSummary.textContent='添加 Telegram 目标';targetSave.textContent='保存并等待验证';targetCancel.hidden=true;targetEditor.open=false;}
    function editDeliveryTarget(target){editingTarget=target.id;targetID.value=target.id;targetID.readOnly=true;chatID.value=String(target.chat_id||'');targetName.value=target.display_name||'';targetSummary.textContent='编辑：'+(target.display_name||target.id);targetSave.textContent='保存修改';targetCancel.hidden=false;targetEditor.open=true;targetEditor.scrollIntoView({behavior:'smooth',block:'start'});}
    function optionLabel(option) {
      var identity = option.display_name || option.account_id;
      var account = option.account_id !== identity ? ' · ' + option.account_id : '';
      var person = option.binding_conflict?' · 人物归属冲突':option.person_id ? ' · '+(option.person_display_name || option.person_id) : '';
      return identity + account + person;
    }
    function selectedPerson() {
      return state.people.find(function(person){ return person.id === sourcePerson.value; }) || null;
    }
    function populatePeople(selectedID, preserveExisting) {
      var requested = selectedID === undefined ? sourcePerson.value : selectedID;
      var choices = [{value:'',label:'暂不绑定人物'}];
      state.people.filter(function(person){ return person.enabled !== false; }).forEach(function(person){ choices.push({value:person.id,label:person.display_name || person.id}); });
      choices.push({value:'__new__',label:'＋ 新建人物'});
      if (preserveExisting && requested && !choices.some(function(choice){return choice.value===requested;})) choices.push({value:requested,label:requested+'（人物已停用或已删除）'});
      var replacement = select(choices, requested || '');
      replacement.id = 'delivery-source-person';
      sourcePerson.replaceWith(replacement); sourcePerson = replacement; sourcePersonField.replaceChildren(node('label','关联人物'), sourcePerson);
      sourcePerson.addEventListener('change', function(){
        var account = selectedSourceOption();
        if(account && account.person_id && sourcePerson.value !== account.person_id){
          populatePeople(account.person_id,true);sourcePerson.disabled=true;
          showNotice(notice,'该账号已归属 '+(account.person_display_name||account.person_id)+'，不能直接改绑。',true);return;
        }
        if(sourcePerson.value==='__new__' && !draftNewPersonID){
          draftNewPersonID='person-'+(globalThis.crypto&&globalThis.crypto.randomUUID?globalThis.crypto.randomUUID():Date.now().toString(36)+'-'+Math.random().toString(36).slice(2,10));
        }
        newPersonNameField.hidden = sourcePerson.value!=='__new__';
      });
      newPersonNameField.hidden = sourcePerson.value!=='__new__';
    }
    function selectedSourceOption() {
      var id = sourceAccount.value === '__custom__' ? customAccount.value.trim() : sourceAccount.value;
      return state.sourceOptions.find(function(option){ return option.platform === sourcePlatform.value && option.account_id === id; }) || null;
    }
    function populateSourceAccounts(selectedID, preserveExisting) {
      var options = state.sourceOptions.filter(function(option){
        // Existing People-backed legacy monitors are configured sources too;
        // keep them selectable without claiming registry apply status.
        return option.platform === sourcePlatform.value && (option.source_id || !option.legacy || option.person_id) && option.registry_state!=='archived';
      });
      var seen={};options=options.filter(function(option){var key=String(option.account_id||'').trim().toLowerCase();if(!key||seen[key])return false;seen[key]=true;return true;});
      var values = [{value:'',label:options.length ? '请选择 '+platformAlias(sourcePlatform.value)+' 账号' : '暂无已登记或运行时配置的账号'}];
      options.forEach(function(option){ values.push({value:option.account_id,label:optionLabel(option)}); });
      if (preserveExisting && selectedID && !options.some(function(option){return option.account_id===selectedID;})) values.push({value:selectedID,label:selectedID+'（既有规则；当前来源未配置）'});
      var replacement = select(values, selectedID || '');
      replacement.id = 'delivery-source-account';
      sourceAccount.replaceWith(replacement); sourceAccount = replacement; sourceAccountField.replaceChildren(node('label','监控账号'), sourceAccount);
      sourceAccountField.querySelector('label').textContent=sourceObjectLabel(sourcePlatform.value);
      updateSourcePlatformGuidance();
      sourceAccount.disabled = false;
      sourceAccount.addEventListener('change', syncSourceSelection);
      syncSourceSelection();
    }
    function syncSourceSelection() {
      rebuildQQChoices();
      customAccountField.hidden = sourceAccount.value !== '__custom__';
      var option = selectedSourceOption();
      var requested = option && option.binding_conflict ? '' : option && option.person_id ? option.person_id : sourcePerson.disabled ? '' : sourcePerson.value;
      populatePeople(requested,!!requested);
      sourcePerson.disabled=!!(option&&(option.person_id||option.binding_conflict));
      sourceIdentitySummary.replaceChildren();
      if(option){
        var stateText = option.binding_conflict?'人物归属冲突（须在人物管理解决）':option.source_id ? (option.registry_state==='applied'?'注册来源 · 配置已保存':'注册来源 · '+(option.registry_state==='pending_apply'?'待应用':'运行状态待确认')) : option.legacy?'现有 People/旧监控来源 · 运行状态待确认':'运行时已配置来源';
        var main = node('strong', (option.display_name||option.account_id)+' · '+option.account_id);
        sourceIdentitySummary.append(main, node('span',stateText+(option.enabled===false?' · 已停用':'')+' · '+(option.person_id?'已绑定 '+(option.person_display_name||option.person_id):'尚未绑定人物')));
        if(option.binding_conflict)sourceIdentitySummary.append(link('前往人物管理（未保存的规则会丢失）','/people','btn secondary small'));
        if(option.handle && option.handle!==option.account_id)sourceIdentitySummary.append(node('div',option.handle,'mono'));
        sourceAlias.value = option.display_name || option.handle || option.account_id;
      }else{
        sourceIdentitySummary.textContent=sourceAccount.value?'这是既有规则的账号，当前无法确认监控来源；可编辑交付规则，但不能新增全局人物绑定。':'只展示已经登记或实际配置的账号；未登记账号请先到内容来源配置。';
        var sourcePage=sourcePlatforms.find(function(platform){return platform.id===sourcePlatform.value;});
        if(sourcePage)sourceIdentitySummary.append(link('前往 '+sourcePage.name+' 来源管理（未保存的规则会丢失）',sourcePage.path,'btn secondary small'));
        if(!sourceAccount.value)sourceAlias.value='';
      }
    }
    function qqGroupsForSource(platform,accountID){
      if(!state.qqLinkAvailable||!state.qqLink||['melink','joylink'].indexOf(platform)<0||!accountID)return [];
      return (state.qqLink.targets||[]).filter(function(target){return ((target.source_rooms||{})[platform]||[]).some(function(room){return String(room)===String(accountID);});});
    }
    function rebuildQQChoices(){
      var platform=sourcePlatform.value,accountID=sourceAccount.value==='__custom__'?customAccount.value.trim():sourceAccount.value;
      qqChoiceField.hidden=['melink','joylink'].indexOf(platform)<0;qqChoices.replaceChildren();qqSelectionDirty=false;
      if(qqChoiceField.hidden)return;
      if(!state.qqLinkAvailable||!state.qqLink){qqChoices.append(node('span','QQ 配置不可用，无法修改 QQ 群。','muted'));return;}
      if(!state.qqLink.enabled)qqChoices.append(node('span','QQ LINK 当前已停用；保存群配置不会自动启用。','muted'));
      var eligible=(state.qqLink.targets||[]).filter(function(target){return target.bound&&target.enabled;});
      if(!eligible.length){qqChoices.append(node('span','暂无已绑定且启用的 QQ 群，请先在集成设置中配置。','muted'));return;}
      var selected=qqGroupsForSource(platform,accountID).map(function(target){return String(target.id);});
      eligible.forEach(function(target){var check=input('checkbox');check.value=String(target.id);check.checked=selected.indexOf(check.value)>=0;check.disabled=!accountID;var choice=node('label',null,'choice');choice.append(check,node('span','QQ群 '+(target.group_number||target.id)));qqChoices.append(choice);});
      if(state.qqLink.restart_required)qqChoices.append(node('span','QQ 配置已更改，等待重启生效。','muted small'));
      qqChoices.addEventListener('change',function(){qqSelectionDirty=true;});
    }
    function rebuildTargetChoices(selected) {
      targetChoices.replaceChildren();
      state.targets.forEach(function(target){
        var check = input('checkbox'); check.value = target.id;
        check.checked = (selected || []).indexOf(target.id) >= 0;
        check.disabled = !target.enabled || target.verification !== 'verified';
        var label = target.display_name || target.id;
        if (check.disabled) label += '（未验证或已停用）';
        var choice = node('label', null, 'choice'); choice.append(check, node('span', label)); targetChoices.append(choice);
      });
      if (!state.targets.length) targetChoices.append(node('span','暂无 Telegram 目标','muted small'));
    }
    function rebuildUploadAccounts(rule) {
      var eligible=function(item){return item.enabled && item.status === 'ready' && (item.purpose === 'upload' || item.purpose === 'both');};
      var bili = state.accounts.filter(function(item){ return item.platform === 'bilibili' && eligible(item); });
      var acfun = state.accounts.filter(function(item){ return item.platform === 'acfun' && eligible(item); });
      var nextBili = select([{value:'',label:'关闭 B站交付'}].concat(bili.map(function(item){return {value:item.id,label:item.display_name || item.id};})), rule && rule.bilibili_account_id || '');
      var nextAcfun = select([{value:'',label:'关闭 AcFun 交付'}].concat(acfun.map(function(item){return {value:item.id,label:item.display_name || item.id};})), rule && rule.acfun_account_id || '');
      nextBili.id='delivery-bilibili-account';nextAcfun.id='delivery-acfun-account';
      biliSelect.replaceWith(nextBili); acfunSelect.replaceWith(nextAcfun); biliSelect = nextBili; acfunSelect = nextAcfun;
      biliSelect.addEventListener('change',function(){deliveryPreset.value='custom';});acfunSelect.addEventListener('change',function(){deliveryPreset.value='custom';});
      var fields = Array.prototype.slice.call(ruleForm.querySelectorAll('.field'));
      fields.forEach(function(f){ var l=f.querySelector('label'); if(!l)return; if(l.textContent==='B站上传账号')f.replaceChildren(l,biliSelect); if(l.textContent==='AcFun 上传账号')f.replaceChildren(l,acfunSelect); });
    }
    function enabledOpenListTargets(){return state.openListTargets.filter(function(target){return target.enabled;});}
    function rebuildOpenListChoices(selected){
      var ids = selected || [];
      openListChoices.replaceChildren();
      if(!state.openListTargets.length){openListChoices.append(node('span','尚无 OpenList 目标，请先在“OpenList 目标”页添加。','muted small'));return;}
      state.openListTargets.forEach(function(target){
        var wrap = node('label', null, 'check-field'); var check = input('checkbox'); check.value = target.id; check.checked = ids.indexOf(target.id)>=0;
        if(!target.enabled)check.disabled = true;
        wrap.append(check, node('span',(target.display_name||target.id)+(target.enabled?'':'（已停用）'))); openListChoices.append(wrap);
      });
    }
    function selectedOpenListTargets(){return Array.prototype.slice.call(openListChoices.querySelectorAll('input[type=checkbox]:checked')).map(function(check){return check.value;});}
    function setOpenListTargets(ids){Array.prototype.slice.call(openListChoices.querySelectorAll('input[type=checkbox]')).forEach(function(check){check.checked=ids.indexOf(check.value)>=0;});}
    function resetOpenListTargetForm(){editingOpenListTarget='';openListForm.reset();olEnabled.checked=true;olVerify.value='auto';olConcurrency.value='2';olID.readOnly=false;openListSummary.textContent='添加 OpenList 目标';olSave.textContent='保存目标';olCancel.hidden=true;olDelete.hidden=true;openListEditor.open=false;}
    function editOpenListTarget(target){editingOpenListTarget=target.id;olID.value=target.id;olID.readOnly=true;olName.value=target.display_name||'';olBaseURL.value=target.base_url||'';olPublicBaseURL.value=target.public_base_url||'';olMount.value=target.mount_path||'/';olAccount.value=target.account_id||'';olVerify.value=target.verify_mode||'auto';olConcurrency.value=String(target.max_concurrency||2);olEnabled.checked=!!target.enabled;openListSummary.textContent='编辑：'+(target.display_name||target.id);olSave.textContent='保存修改';olCancel.hidden=false;olDelete.hidden=false;openListEditor.open=true;openListEditor.scrollIntoView({behavior:'smooth',block:'start'});}
    function drawOpenListTargets(){
      openListCards.replaceChildren();
      state.openListTargets.forEach(function(target){
        var card=node('article',null,'entity-card');card.dataset.openlistTarget=target.id;
        var head=node('div',null,'entity-card-head');var copy=node('div');copy.append(node('h3',target.display_name||target.id),node('div',target.id,'sub mono'));head.append(copy,statusPill(target.enabled?'active':'disabled',target.enabled?'已启用':'已停用'));card.append(head);
        var facts=node('div',null,'entity-facts');
        [['API 地址',target.base_url],['公网入口',target.public_base_url||'（回退 API 地址）'],['挂载路径',target.mount_path||'/'],['凭据别名',target.account_id||target.id],['校验模式',target.verify_mode||'auto'],['并发',target.max_concurrency||2],['更新时间',formatDate(target.updated_at)]].forEach(function(entry){var fact=node('div',null,'fact');fact.append(node('span',entry[0]),node('strong',entry[1]));facts.append(fact);});card.append(facts);
        var actions=node('div',null,'item-actions');
        actions.append(button('编辑',function(){editOpenListTarget(target);},'secondary small'));
        actions.append(button(target.enabled?'停用':'启用',async function(){try{await api('accounts/openlist-targets/'+encodeURIComponent(target.id)+'/enabled',jsonOptions('PUT',{enabled:!target.enabled}));await load();}catch(error){showNotice(notice,error.message,true);}},'secondary small'));
        card.append(actions);openListCards.append(card);
      });
      if(!state.openListTargets.length)openListCards.append(emptyState('暂无 OpenList 目标','添加后可绑定到任意来源规则，并与 Telegram / B站组合投递。'));
    }
    function verifiedTelegramTargets(){return state.targets.filter(function(target){return target.enabled&&target.verification==='verified';});}
    function firstUploadAccount(platform){return state.accounts.find(function(item){return item.platform===platform&&(item.purpose==='upload'||item.purpose==='both')&&item.enabled&&item.status==='ready';})||null;}
    function setTelegramTargets(ids){Array.prototype.slice.call(targetChoices.querySelectorAll('input[type=checkbox]')).forEach(function(check){check.checked=ids.indexOf(check.value)>=0;});}
    function applyDeliveryPreset(value){
      if(value==='custom')return;
      var telegramIDs=(value==='telegram'||value==='telegram_bilibili'||value==='telegram_acfun'||value==='telegram_openlist'||value==='all')?verifiedTelegramTargets().map(function(target){return target.id;}):[];
      setTelegramTargets(telegramIDs);
      var bili=(value==='telegram_bilibili'||value==='all')?firstUploadAccount('bilibili'):null;
      var acfun=(value==='telegram_acfun'||value==='all')?firstUploadAccount('acfun'):null;
      var ol=(value==='telegram_openlist'||value==='all')?enabledOpenListTargets().map(function(target){return target.id;}):[];
      setOpenListTargets(ol);
      biliSelect.value=bili?bili.id:'';acfunSelect.value=acfun?acfun.id:'';
      if(value!=='none'&&!telegramIDs.length&&!bili&&!acfun&&!ol.length)showNotice(notice,'当前没有已验证 Telegram 目标、可用上传账号或 OpenList 目标，请先在目标/账号管理中配置。',true);
    }
    function applyTitlePreset(value){titleTemplateField.hidden=value!=='__custom__';if(value&&value!=='__custom__')titleTemplate.value=value;if(!value)titleTemplate.value='';if(value==='__custom__')titleTemplate.focus();}
    function suggestedTagValues(){var option=selectedSourceOption();var person=selectedPerson();var out=[];var name=person&&(person.display_name||person.id)||option&&(option.person_display_name||option.display_name);if(name)out.push(name);out.push(platformAlias(sourcePlatform.value));return Array.from(new Set(out.filter(Boolean)));}
    function parseTags(value) { return String(value || '').split(/[，,\n]/).map(function(item){return item.trim();}).filter(Boolean); }
    function currentBiliPartitionValue() {
      if (biliPartitionSelect.value === '__custom__') {
        var n = parseInt(biliPartitionCustom.value, 10);
        return Number.isFinite(n) && n > 0 ? n : 0;
      }
      var v = parseInt(biliPartitionSelect.value, 10);
      return Number.isFinite(v) && v > 0 ? v : 0;
    }
    function setBiliPartitionValue(tid) {
      var val = Number(tid || 0);
      if (!val) {
        biliPartitionSelect.value = '0';
        biliPartitionCustom.value = '';
        biliPartitionCustomField.hidden = true;
        return;
      }
      var str = String(val);
      if (Array.prototype.some.call(biliPartitionSelect.options, function (opt) { return opt.value === str; })) {
        biliPartitionSelect.value = str;
        biliPartitionCustom.value = '';
        biliPartitionCustomField.hidden = true;
      } else {
        biliPartitionSelect.value = '__custom__';
        biliPartitionCustom.value = str;
        biliPartitionCustomField.hidden = false;
      }
    }
    function updateFormatCounter() {
      var titleLen = Array.from(titleTemplate.value.trim()).length;
      var descLen = Array.from(description.value.trim()).length;
      var parsedTags = parseTags(tags.value);
      formatCounter.textContent = '标题 ' + titleLen + '/80 · 简介 ' + descLen + '/2000 · 标签 ' + parsedTags.length + '/12';
    }
    function updateBiliAccountStatusNote() {
      var readyBili = state.accounts.filter(function (item) {
        return item.platform === 'bilibili' && item.enabled && item.status === 'ready' && (item.purpose === 'upload' || item.purpose === 'both');
      });
      biliAccountStatusNote.replaceChildren();
      if (readyBili.length) {
        biliAccountStatusNote.textContent = '当前有 ' + readyBili.length + ' 个就绪 B站投稿账号，实际上传由 biliup CLI 携带对应账号凭据执行并核验 BV 回执。';
      } else {
        biliAccountStatusNote.append(document.createTextNode('暂无就绪 B站投稿账号；如需配置 B站投稿，请先在账号管理完成登录：'), link('前往账号管理', '/accounts', 'btn secondary small'));
      }
    }
    function renderFormatPreviewResult(preview) {
      previewFormatBox.replaceChildren();
      previewFormatBox.hidden = false;
      previewFormatBox.append(node('strong', '投稿格式预览（biliup CLI + Y2A 格式规范）'));
      previewFormatBox.append(node('div', '标题（' + preview.title_runes + '/80）：' + preview.title, 'item-sub wrap-text'));
      if (preview.description) {
        previewFormatBox.append(node('div', '简介（' + preview.description_runes + '/2000）：', 'item-sub'));
        previewFormatBox.append(node('div', preview.description, 'desc-pre'));
      }
      if ((preview.tags || []).length) {
        var tagRow = node('div', null, 'bili-tags-row');
        preview.tags.forEach(function (t) { tagRow.append(node('span', '#' + t, 'bili-chip')); });
        previewFormatBox.append(tagRow);
      }
      if ((preview.warnings || []).length) {
        previewFormatBox.append(node('div', '提示：' + preview.warnings.join('；'), 'safety-note'));
      }
      if ((preview.cli_args_preview || []).length) {
        previewFormatBox.append(node('div', 'biliup ' + preview.cli_args_preview.join(' '), 'code-block'));
      }
    }
    async function runFormatPreview() {
      var reqBody = {
        title: titleTemplate.value,
        description: description.value,
        tags: parseTags(tags.value),
        source_url: '',
        partition: currentBiliPartitionValue(),
        copyright: Number(biliCopyrightSelect.value || 0),
        dtime: Number(biliDTimeSelect.value || 0),
        line: biliLineSelect.value || '',
        submit: biliSubmitSelect.value || '',
        dynamic: biliDynamicInput.value || '',
        no_reprint: !!biliNoReprintCheck.checked
      };
      try {
        var res = await api('delivery/format-preview', jsonOptions('POST', reqBody));
        renderFormatPreviewResult(res);
      } catch (_) {
        var localTitle = formatBilibiliTitleClient(reqBody.title);
        var localDesc = formatBilibiliDescClient(reqBody.description);
        var localTags = formatBilibiliTagsClient(reqBody.tags);
        var localArgs = ['--user-cookie', '<user-cookie>', 'upload', '--title', localTitle, '--tid', String(reqBody.partition || 171)];
        if (reqBody.submit) localArgs.push('--submit', reqBody.submit);
        if (reqBody.line) localArgs.push('--line', reqBody.line);
        if (reqBody.dtime > 0) localArgs.push('--dtime', '<unix+' + reqBody.dtime + 's>');
        renderFormatPreviewResult({
          title: localTitle,
          title_runes: Array.from(localTitle).length,
          description: localDesc,
          description_runes: Array.from(localDesc).length,
          tags: localTags,
          warnings: [],
          cli_args_preview: localArgs
        });
      }
    }
    function resetRuleForm() {
      editingKey = ''; ruleSummary.textContent = activeDeliveryPlatform==='all'||activeDeliveryPlatform==='other'?'添加交付规则':'添加 '+deliveryPlatformLabel(activeDeliveryPlatform)+' 交付规则'; cancelEdit.hidden = true; saveRule.textContent = '保存交付规则';
      var lockedPlatform=activeDeliveryPlatform!=='all'&&activeDeliveryPlatform!=='other';sourcePlatform.disabled=lockedPlatform;sourcePlatform.value=lockedPlatform?activeDeliveryPlatform:'showroom';sourcePlatformField.querySelector('label').textContent=lockedPlatform?'当前平台':'来源平台';sourceAccount.disabled = false; customAccount.readOnly = false; customAccount.value = ''; sourceAlias.value = ''; deliveryPreset.value='custom'; biliSeasonID.value = ''; setBiliPartitionValue(0); biliCopyrightSelect.value = '0'; biliDTimeSelect.value = '0'; biliLineSelect.value = ''; biliSubmitSelect.value = ''; biliDynamicInput.value = ''; biliNoReprintCheck.checked = false; biliupTemplateDetails.open = false; previewFormatBox.hidden = true; previewFormatBox.replaceChildren(); titlePreset.value=''; titleTemplate.value = ''; titleTemplateField.hidden=true; description.value = ''; tags.value = ''; updateFormatCounter();
      syncBilibiliUploadOptions('', '');
      newPersonName.value='';draftNewPersonID='';sourceAdvanced.open=false;namingDetails.open=false;namingHelp.textContent='账号选择只读；点击保存后才写入全局人物绑定和交付规则。若两项保存结果不同，会分别提示。';
      openListDir.value='';
      populatePeople('', false); populateSourceAccounts(''); rebuildTargetChoices([]); rebuildUploadAccounts(null); rebuildOpenListChoices([]); ruleEditor.open = false;
    }
    function editRule(rule) {
      editingKey = sourceKey(rule.source_platform || 'showroom', rule.room_key);
      activeDeliveryPlatform = rule.source_platform || 'showroom';
      ruleSummary.textContent = '编辑：' + (rule.source_display_name || rule.room_key);
      sourcePlatform.value = rule.source_platform || 'showroom'; sourcePlatform.disabled = true;
      syncBilibiliUploadOptions(rule.bilibili_line || '', rule.bilibili_submit || '');
      sourcePlatformField.querySelector('label').textContent = '来源平台（当前规则）';
      var knownSource = state.sourceOptions.find(function(option){return option.platform===sourcePlatform.value&&option.account_id===rule.room_key;});
      populatePeople(knownSource&&knownSource.person_id || rule.person_id || '', true);
      populateSourceAccounts(rule.room_key, true);
      sourceAccount.disabled = true; customAccount.readOnly = true;
      sourceAlias.value = rule.source_display_name || (selectedSourceOption() && selectedSourceOption().display_name) || rule.room_key;
      rebuildTargetChoices(rule.telegram_target_ids || []); rebuildUploadAccounts(rule); rebuildOpenListChoices(rule.openlist_target_ids || []);
      openListDir.value = rule.openlist_remote_dir || '';
      biliSeasonID.value = rule.bilibili_season_id || '';
      setBiliPartitionValue(rule.bilibili_partition || 0);
      biliCopyrightSelect.value = String(rule.bilibili_copyright || 0);
      biliDTimeSelect.value = String(rule.bilibili_dtime || 0);
      biliLineSelect.value = rule.bilibili_line || '';
      biliSubmitSelect.value = rule.bilibili_submit || '';
      biliDynamicInput.value = rule.bilibili_dynamic || '';
      biliNoReprintCheck.checked = !!rule.bilibili_no_reprint;
      biliupTemplateDetails.open = !!(rule.bilibili_partition || rule.bilibili_copyright || rule.bilibili_dtime || rule.bilibili_line || rule.bilibili_submit || rule.bilibili_dynamic || rule.bilibili_no_reprint);
      previewFormatBox.hidden = true; previewFormatBox.replaceChildren();
      titleTemplate.value = rule.title_template || '';titlePreset.value=Array.prototype.slice.call(titlePreset.options).some(function(option){return option.value===titleTemplate.value;})?titleTemplate.value:(titleTemplate.value?'__custom__':'');titleTemplateField.hidden=titlePreset.value!=='__custom__'; description.value = rule.description || ''; tags.value = (rule.tags || []).join(', ');deliveryPreset.value='custom'; updateFormatCounter();
      cancelEdit.hidden = false; saveRule.textContent = '保存修改'; ruleEditor.open = true; ruleEditor.scrollIntoView({behavior:'smooth',block:'nearest'});
      renderDeliveryBrowser();
    }
    function syncBilibiliUploadOptions(lineValue, submitValue) {
      var options=state.biliupOptions||{};
      var backend=options.backend||'unavailable';
      var isShowroom=sourcePlatform.value==='showroom';
      var lines=isShowroom?(backend==='legacy'?options.legacy_lines:backend==='gotobot'?options.lines:[]):options.lines;
      var submits=isShowroom?(backend==='legacy'?options.legacy_submits:backend==='gotobot'?options.submits:[]):options.submits;
      function replace(selectElement, choices, desired) {
        desired=String(desired===undefined?selectElement.value:desired);
        var present=(choices||[]).some(function(choice){return String(choice.value)===desired;});
        var nodes=(choices||[]).map(function(choice){return new Option(choice.label,String(choice.value));});
        if (!present && desired!=='') { var stale=new Option('当前配置值不受此平台/后端支持：'+desired,desired);stale.disabled=true;nodes.push(stale); }
        selectElement.replaceChildren.apply(selectElement,nodes);
        selectElement.value=desired;
      }
      replace(biliLineSelect,lines,lineValue);
      replace(biliSubmitSelect,submits,submitValue);
      if (!isShowroom) biliBackendNote.textContent='当前来源使用 Bilibili CLI 选项；Showroom backend 设置不限制此平台。';
      else if (backend==='legacy') biliBackendNote.textContent='当前后端：legacy（支持 Web；线路限空值自动选择、bda、bda2、bldsa、tx、txa）';
      else if (backend==='gotobot') biliBackendNote.textContent='当前后端：gotobot（使用 Go CLI 投稿选项）';
      else biliBackendNote.textContent='当前后端不可读取；Showroom Bilibili 保存将被拒绝，请检查 config.json 与 biliup.backend。';
    }
    function ruleCard(row, targetMap, accountMap) {
      var rule=row.rule;var platform=row.platform;var accountID=row.account_id;var source=row.option;
      var title = row.display_name || accountID;
      var card = node('article', null, 'entity-card delivery-rule-card');
      card.dataset.platform=platform;card.dataset.account=accountID;
      var copy = node('div'); copy.append(node('h3', title), node('div', platformAlias(platform) + ' · ' + (source && source.handle || accountID), 'sub'));
      var qqGroups=qqGroupsForSource(platform,accountID);var ruleConfigured=!!rule||qqGroups.length>0;var ruleEnabled=hasConfiguredDestinations(rule)||qqGroups.length>0;
      var head = node('div', null, 'entity-card-head');
      var statuses=node('div',null,'delivery-card-statuses');
      var rulePresentation=deliveryRulePresentation(ruleConfigured,ruleEnabled,state.integrationsAvailable,ruleEnabled&&deliveryRuleHasAvailableTarget(rule,targetMap,accountMap));
      if(!rule&&qqGroups.length)rulePresentation={tone:'configured',label:'QQ 已配置（独立投递）'};
      statuses.append(statusPill(rulePresentation.tone,rulePresentation.label));
      var collection=collectionStatus(row);statuses.append(statusPill(collection.tone,collection.label));
      head.append(copy,statuses);card.append(head);
      var facts = node('div', null, 'entity-facts');
      var personName=source&&source.person_id?(source.person_display_name||source.person_id):rule&&rule.person_id?(source&&source.binding_conflict?'人物归属冲突':'规则中关联了人物，待核对全局绑定'):'未绑定';
      var destinations=deliveryDestinationState(rule,targetMap,accountMap)+(qqGroups.length?' · QQ '+qqGroups.length+' 个群已配置'+(state.qqLink&&state.qqLink.restart_required?'，等待重启':''):'');
      var sourceStatus=sourceConfigurationStatus(source).label;
      var sourceStatusLabel='来源配置';
      [['来源账号',accountID],['关联人物',personName],['交付目标',destinations],[sourceStatusLabel,sourceStatus],['B站合集',rule&&rule.bilibili_season_id?rule.bilibili_season_id:'未设置'],['OpenList',rule&&rule.openlist_enabled?(rule.openlist_target_ids||[]).join('、')||'需选择目标':'关闭'],['OpenList 远端目录',rule&&rule.openlist_remote_dir?rule.openlist_remote_dir:'默认'],['标题规则',rule?(rule.title_template||'沿用运行时默认'):'未配置'],['标签',rule?((rule.tags||[]).join('、')||'沿用运行时默认'):'未配置']].forEach(function(entry){var fact=node('div',null,'fact');fact.append(node('span',entry[0]),node('strong',entry[1]));facts.append(fact);});
      card.append(facts);
      if(rule&&(rule.bilibili_enabled||rule.bilibili_partition||rule.bilibili_dtime||rule.bilibili_line||rule.bilibili_submit||(rule.tags&&rule.tags.length))){
        var biliStrip=node('div',null,'bili-template-strip');
        var biliMeta=node('div',null,'bili-template-meta');
        var biliAcc=rule.bilibili_account_id?(accountMap[rule.bilibili_account_id]&&accountMap[rule.bilibili_account_id].display_name||rule.bilibili_account_id):'未选';
        biliMeta.append(
          node('span','B站账号：'+biliAcc),
          node('span','类型：'+biliCopyrightLabel(rule.bilibili_copyright)),
          node('span','分区：'+biliPartitionLabel(rule.bilibili_partition))
        );
        var delayText=formatDelay(rule.bilibili_dtime);
        if(delayText)biliMeta.append(node('span','定时：'+delayText));
        if(rule.bilibili_line||rule.bilibili_submit)biliMeta.append(node('span','线路/接口：'+[rule.bilibili_line||'auto',rule.bilibili_submit||'default'].join(' · ')));
        biliStrip.append(biliMeta);
        var cardTags=rule.tags||[];
        if(cardTags.length){
          var tagRow=node('div',null,'bili-tags-row');
          cardTags.slice(0,4).forEach(function(tag){tagRow.append(node('span','#'+tag,'bili-chip'));});
          if(cardTags.length>4)tagRow.append(node('span','+'+(cardTags.length-4),'bili-chip'));
          biliStrip.append(tagRow);
        }
        card.append(biliStrip);
      }
      var collectorRecord=latestCollectorRecord(platform,accountID);
      var task=latestTaskForSource(platform,accountID);
      var flow=deliveryPipelineCard(row,collectorRecord,task,collection);card.append(flow);
      var evidenceNote=node('div',null,'delivery-evidence-note');
      if(collectorRecord){evidenceNote.textContent=collectorPipelineText(collectorRecord);}
      else if(!state.collectorOverviewAvailable&&platform!=='showroom'&&platform!=='streamlink')evidenceNote.textContent='Go 采集归档状态不可用；没有状态数据时不推断已采集或已入队。';
      else if(task)evidenceNote.textContent='最近任务 '+relativeTime(task.updated_at||task.created_at)+'；具体回执见任务详情。';
      else evidenceNote.textContent='近期无任务。';
      card.append(evidenceNote);
      var actions = node('div', null, 'item-actions delivery-card-actions');
      var taskID=task&&task.id||collectorRecord&&collectorRecord.task_id||'';
      var deliveryRowsForTask=task&&(task.deliveries||((task.p3||{}).deliveries)||[])||[];
      var hasFailure=!!(task&&task.status==='failed')||deliveryRowsForTask.some(function(item){return item.status==='failed'||item.status==='uncertain';})||!!(collectorRecord&&collectorRecord.pipeline&&['failed','partial','uncertain','submission_failed','replay_failed','receipt_missing'].indexOf(collectorRecord.pipeline.delivery_state)>=0);
      var taskURL=taskID?'/tasks?id='+encodeURIComponent(taskID):'/tasks?source='+encodeURIComponent(accountID);
      actions.append(link(hasFailure?'失败详情':'查看任务',taskURL,'btn secondary small'));
      if(task && task.retryable){
        var retry = button('重试', async function () {
          if (ruleEditor.open) { showNotice(notice, '请先保存或取消编辑。', true); return; }
          retry.disabled = true;
          try {
            await requestTaskRetry(task);
            showNotice(notice, '已重新入队', false);
            await load();
          } catch (error) { showNotice(notice, error.message, true); }
          finally { retry.disabled = false; }
        }, 'small');
        actions.append(retry);
      }
      var platformMeta=sourcePlatforms.find(function(item){return item.id===platform;});
      actions.append(link('查看来源',platformMeta?platformMeta.path:'/sources','btn ghost small'));
      if(rule){
        actions.append(button('编辑', function(){editRule(rule);}, 'secondary small'), button('删除', async function(){
          if(!confirm('删除 ' + title + ' 的交付规则？')) return;
          try { await api('delivery/rules/' + encodeURIComponent(platform) + '/' + encodeURIComponent(rule.room_key), jsonOptions('DELETE')); showNotice(notice,'交付规则已删除',false); await load(); } catch(error){showNotice(notice,error.message,true);}
        }, 'danger small'));
      }else if(row.option){
        actions.append(button(qqGroups.length?'编辑 QQ / 添加规则':'添加规则',function(){openRuleForSource(row);},'secondary small'));
      }
      card.append(actions); return card;
    }
    function setDeliveryPlatform(platform) {
      if(ruleEditor.open){showNotice(notice,'请先保存或取消当前编辑，再切换平台。',true);return;}
      activeDeliveryPlatform=platform;
      if(platform==='all'){
        resetRuleForm();
      }else if(platform!=='other'&&Array.prototype.some.call(sourcePlatform.options,function(option){return option.value===platform;})){
        sourcePlatform.value=platform;sourcePlatform.disabled=true;sourcePlatformField.querySelector('label').textContent='当前平台';
        ruleSummary.textContent='添加 '+platformAlias(platform)+' 交付规则';
        populateSourceAccounts('',false);
      }else{
        sourcePlatform.disabled=false;sourcePlatformField.querySelector('label').textContent='来源平台';
        ruleSummary.textContent='添加交付规则';
      }
      syncBilibiliUploadOptions();
      renderDeliveryBrowser();
    }
    function openRuleForSource(row) {
      if(!row.option){showNotice(notice,'该来源状态不可核实，请先查看来源页。',true);return;}
      activeDeliveryPlatform=row.platform;
      editingKey='';editingTarget='';
      ruleSummary.textContent='添加 '+platformAlias(row.platform)+' 交付规则';
      sourcePlatform.value=row.platform;sourcePlatform.disabled=true;sourcePlatformField.querySelector('label').textContent='当前平台';
      syncBilibiliUploadOptions();
      populateSourceAccounts(row.account_id,true);sourceAccount.value=row.account_id;sourceAccount.disabled=true;
      syncSourceSelection();
      sourcePerson.disabled=!!(row.option.person_id||row.option.binding_conflict);
      customAccount.readOnly=true;sourceAlias.value=row.display_name||row.account_id;
      deliveryPreset.value='custom';titlePreset.value='';titleTemplate.value='';titleTemplateField.hidden=true;description.value='';tags.value='';
      cancelEdit.hidden=true;saveRule.textContent='保存交付规则';rebuildTargetChoices([]);rebuildUploadAccounts(null);ruleEditor.open=true;
      renderDeliveryBrowser();ruleEditor.scrollIntoView({behavior:'smooth',block:'start'});
    }
    function deliveryPlatformOverviewCard(platform,targetMap,accountMap) {
      var rows=deliveryRows(platform);var ruleRows=rows.filter(function(row){return !!row.rule;});
      var targetConfiguredRules=ruleRows.filter(function(row){return hasConfiguredDestinations(row.rule);}).length;
      var availableRules=ruleRows.filter(function(row){return deliveryRuleHasAvailableTarget(row.rule,targetMap,accountMap);}).length;
      var statuses=rows.map(collectionStatus);var known=statuses.filter(function(item){return item.known;}).length;
      var attention=statuses.filter(function(item){return ['warning','danger','unknown','unavailable','error','unmanaged','configured','paused'].indexOf(item.kind)>=0;}).length;
      var runtimeSummary=!rows.length?'暂无来源账号':!known?'采集状态不可用':('可读状态 '+known+'/'+rows.length+' · '+attention+' 项需核对');
      var card=node('article',null,'entity-card delivery-platform-summary');card.dataset.platform=platform;
      var head=node('div',null,'entity-card-head');var title=node('div');title.append(node('h3',deliveryPlatformLabel(platform)),node('div',runtimeSummary,'sub'));head.append(title,statusPill('configured',rows.length+' 个来源'));card.append(head);
      var facts=node('div',null,'entity-facts');
      [['账号数量',rows.length],['已配置规则',ruleRows.length],['已选择目标规则',targetConfiguredRules],['当前有可用目标',state.integrationsAvailable?availableRules:'未知']].forEach(function(entry){var fact=node('div',null,'fact');fact.append(node('span',entry[0]),node('strong',String(entry[1])));facts.append(fact);});
      card.append(facts);
      card.append(button('管理 '+deliveryPlatformLabel(platform),function(){setDeliveryPlatform(platform);},'secondary small'));
      return card;
    }
    function renderDeliveryBrowser(targetMap,accountMap) {
      if(!targetMap){targetMap={};state.targets.forEach(function(item){targetMap[item.id]=item;});}
      if(!accountMap){accountMap={};state.accounts.forEach(function(item){accountMap[item.id]=item;});}
      var platforms=deliveryPlatformOrder();var allRows=deliverySourceRowsForSearch(platforms);
      deliveryPlatformNav.replaceChildren();deliveryPlatformNav.append(node('span','来源平台','delivery-platform-nav-label'));
      function addPlatformButton(platform,label,count){
        var tab=node('button',null,'delivery-platform-tab'+(activeDeliveryPlatform===platform?' active':''));tab.type='button';tab.dataset.platform=platform;tab.setAttribute('aria-pressed',String(activeDeliveryPlatform===platform));
        tab.append(node('span',label),node('span',String(count),'delivery-platform-count'));
        tab.addEventListener('click',function(){setDeliveryPlatform(platform);});deliveryPlatformNav.append(tab);
      }
      addPlatformButton('all','全部概览',allRows.length);
      var navPlatforms=platforms.slice();
      if(activeDeliveryPlatform!=='all'&&activeDeliveryPlatform!=='other'&&navPlatforms.indexOf(activeDeliveryPlatform)<0)navPlatforms.push(activeDeliveryPlatform);
      navPlatforms.forEach(function(platform){addPlatformButton(platform,deliveryPlatformLabel(platform),deliveryRows(platform).length);});
      if(activeDeliveryPlatform==='all')deliveryPlatformNav.scrollLeft=0;
      var query=String(deliverySearch.value||'').trim().toLowerCase();var filter=deliveryFilter.value||'all';
      var showRows=activeDeliveryPlatform!=='all'||!!query||filter!=='all';
      deliveryPlatformOverview.hidden=showRows;ruleCards.hidden=!showRows;
      deliveryPlatformOverview.replaceChildren();ruleCards.replaceChildren();
      if(!showRows){
        platforms.forEach(function(platform){deliveryPlatformOverview.append(deliveryPlatformOverviewCard(platform,targetMap,accountMap));});
        if(!platforms.length)deliveryPlatformOverview.append(emptyState('暂无已登记来源','先在内容来源页面登记或接入账号，再配置交付规则。'));
        return;
      }
      var selectedPlatforms=activeDeliveryPlatform==='all'?platforms:[activeDeliveryPlatform];
      var grouped={};
      selectedPlatforms.forEach(function(platform){
        deliveryRows(platform).forEach(function(row){
          if(query&&deliverySearchText(row).indexOf(query)<0)return;
          if(!deliveryFilterMatches(row,filter,targetMap,accountMap))return;
          var groupKey=platform==='other'?row.platform:platform;
          if(!grouped[groupKey])grouped[groupKey]=[];
          grouped[groupKey].push(row);
        });
      });
      var groupKeys=Object.keys(grouped).sort(function(a,b){
        var order=deliveryPlatformOrder();var ai=order.indexOf(a);var bi=order.indexOf(b);
        return (ai<0?999:ai)-(bi<0?999:bi)||String(a).localeCompare(String(b));
      });
      groupKeys.forEach(function(platform){
        var section=node('section',null,'delivery-platform-group');section.dataset.platform=platform;
        if(activeDeliveryPlatform==='all'||activeDeliveryPlatform==='other'){
          var groupHead=node('div',null,'delivery-platform-group-head');groupHead.append(node('h2',deliveryPlatformLabel(platform)),node('span',grouped[platform].length+' 个来源','item-meta'));
          if(activeDeliveryPlatform==='other')groupHead.append(button('查看平台',function(){setDeliveryPlatform(platform);},'secondary small'));
          section.append(groupHead);
        }
        var grid=node('div',null,'card-grid delivery-rule-grid');
        grouped[platform].forEach(function(row){grid.append(ruleCard(row,targetMap,accountMap));});
        section.append(grid);ruleCards.append(section);
      });
      if(!groupKeys.length)ruleCards.append(emptyState('没有匹配的来源或规则','调整平台、账号搜索或规则筛选条件。'));
    }
    function draw() {
      stats.replaceChildren(
        statCard('Telegram 目标', state.targets.length, state.targets.filter(function(item){return item.enabled && item.verification === 'verified';}).length + ' 个已验证目标', ''),
        statCard('来源交付规则', state.rules.length, new Set(state.rules.map(function(item){return item.source_platform || 'showroom';})).size + ' 个来源平台', ''),
        statCard('规则中选择 B站', state.rules.filter(function(item){return item.bilibili_enabled;}).length, '目标配置，不代表已入队', ''),
        statCard('规则中选择 AcFun', state.rules.filter(function(item){return item.acfun_enabled;}).length, '目标配置，不代表已投稿', ''),
        statCard('OpenList 目标', state.openListTargets.length, state.openListTargets.filter(function(item){return item.enabled;}).length + ' 个已启用', '')
      );
      var refs = {}; state.rules.forEach(function(rule){(rule.telegram_target_ids || []).forEach(function(id){refs[id]=(refs[id]||0)+1;});});
      targetCards.replaceChildren();
      state.targets.forEach(function(target){
        var card = targetCard(target, notice, load, state.canVerify, refs[target.id] || 0, '');
        var actions = card.querySelector('.item-actions') || node('div',null,'item-actions');
        var toggle = button(target.enabled ? '停用' : '启用', async function(){try{await api('accounts/targets/'+encodeURIComponent(target.id)+'/enabled',jsonOptions('PUT',{enabled:!target.enabled}));await load();}catch(error){showNotice(notice,error.message,true);}},'secondary small');
        var remove = button('删除', async function(){if(!confirm('删除目标 '+(target.display_name||target.id)+'？'))return;try{await api('accounts/targets/'+encodeURIComponent(target.id),jsonOptions('DELETE'));await load();}catch(error){showNotice(notice,error.message,true);}},'danger small');
        actions.prepend(button('编辑',function(){editDeliveryTarget(target);},'secondary small'));
        actions.append(toggle,remove); if(!actions.parentNode)card.append(actions); targetCards.append(card);
      });
      if(!state.targets.length)targetCards.append(emptyState('暂无 Telegram 目标','添加并验证后，可绑定到任意来源交付规则。'));
      drawOpenListTargets();
      var targetMap={};state.targets.forEach(function(item){targetMap[item.id]=item;}); var accountMap={};state.accounts.forEach(function(item){accountMap[item.id]=item;});
      renderDeliveryBrowser(targetMap,accountMap);
      updateBiliAccountStatusNote();
      populatePeople(sourcePerson.value, !!sourcePerson.value); populateSourceAccounts(sourceAccount.value, !!editingKey); rebuildTargetChoices([]); rebuildUploadAccounts(null); rebuildOpenListChoices(editingKey?((state.rules.find(function(rule){return sourceKey(rule.source_platform||'showroom',rule.room_key)===editingKey;})||{}).openlist_target_ids||[]):[]);
    }
    async function load() {
      var data = await Promise.all([api('accounts/targets'),api('delivery/rules'),api('accounts'),api('people'),api('source-options'),optionalAPI('overview',{}),
        readDeliveryAPI('integrations'),readDeliveryAPI('collectors/overview'),readDeliveryAPI('showroom/overview'),readDeliveryAPI('sources/streamlink'),readDeliveryAPI('tasks?kind=recording&limit=200'),readDeliveryAPI('tasks?limit=200'),        readDeliveryAPI('integrations/qq-link'),optionalAPI('accounts/openlist-targets',[]),optionalAPI('delivery/biliup-options',null)]);
      state.openListTargets=data[13]||[];
      state.biliupOptions=data[14]||null;
      syncBilibiliUploadOptions();
      state.targets=data[0]||[]; state.rules=data[1]||[]; state.accounts=data[2]||[]; state.people=data[3]||[]; state.sourceOptions=data[4]||[]; state.canVerify=!!(data[5]&&data[5].capabilities&&data[5].capabilities.telegram_verification);
      syncDeliverySourcePlatformOptions();
      state.integrationsAvailable=data[6].available;state.integrations=data[6].data||[];
      state.collectorOverviewAvailable=data[7].available;state.collectorOverview=data[7].data;
      state.showroomOverviewAvailable=data[8].available;state.showroomOverview=data[8].data;
      state.streamlinkDataAvailable=data[9].available;state.streamlinkData=data[9].data;
      state.recordingTasksAvailable=data[10].available;state.recordingTasks=data[10].data||[];
      state.tasksAvailable=data[11].available;state.tasks=data[11].data||[];
      state.qqLinkAvailable=data[12].available;state.qqLink=data[12].data;
      draw();
      if(!queryApplied){
        queryApplied=true;var wantedPlatform=pageQuery.get('platform');var wantedAccount=pageQuery.get('account');
        if(wantedPlatform&&(deliveryPlatformOrder().indexOf(wantedPlatform)>=0||otherDeliveryPlatforms().indexOf(wantedPlatform)>=0)){
          activeDeliveryPlatform=wantedPlatform;renderDeliveryBrowser();
          showTab('rules');sourcePlatform.value=wantedPlatform;populateSourceAccounts(wantedAccount||'');
          if(wantedAccount){var existing=state.rules.find(function(rule){return (rule.source_platform||'showroom')===wantedPlatform&&rule.room_key===wantedAccount;});
            if(existing){editRule(existing);}else if(['melink','joylink','tiktoklive'].indexOf(wantedPlatform)<0){if(sourceAccount.value!==wantedAccount){sourceAccount.value='__custom__';customAccount.value=wantedAccount;customAccountField.hidden=false;}syncSourceSelection();ruleEditor.open=true;ruleEditor.scrollIntoView({behavior:'smooth',block:'start'});}
            else { ruleEditor.open=true; ruleEditor.scrollIntoView({behavior:'smooth',block:'start'}); }
          }
        }
      }
    }
    deliverySearch.addEventListener('input',function(){renderDeliveryBrowser();});
    deliveryFilter.addEventListener('change',function(){renderDeliveryBrowser();});
    deliveryPreset.addEventListener('change',function(){applyDeliveryPreset(deliveryPreset.value);});
    chooseAllTelegram.addEventListener('click',function(){setTelegramTargets(verifiedTelegramTargets().map(function(target){return target.id;}));deliveryPreset.value='custom';});
    clearTelegram.addEventListener('click',function(){setTelegramTargets([]);deliveryPreset.value='custom';});
    openListChoices.addEventListener('change',function(){deliveryPreset.value='custom';});
    openListForm.addEventListener('submit', async function(event){
      event.preventDefault();
      var payload={id:editingOpenListTarget||olID.value.trim(),display_name:olName.value.trim(),base_url:olBaseURL.value.trim(),public_base_url:olPublicBaseURL.value.trim(),mount_path:olMount.value.trim()||'/',account_id:olAccount.value.trim(),verify_mode:olVerify.value,max_concurrency:Number(olConcurrency.value)||2,enabled:!!olEnabled.checked};
      if(!payload.id||!payload.base_url){showNotice(notice,'目标标识和 API 地址必填。',true);return;}
      try{
        var path=editingOpenListTarget?'accounts/openlist-targets/'+encodeURIComponent(editingOpenListTarget):'accounts/openlist-targets';
        await api(path,jsonOptions(editingOpenListTarget?'PUT':'POST',payload));
        var updated=!!editingOpenListTarget;resetOpenListTargetForm();await load();showNotice(notice,updated?'OpenList 目标已更新。':'OpenList 目标已保存；凭据文件仍由服务器凭据库管理。',false);
      }catch(error){showNotice(notice,error.message,true);}
    });
    biliSelect.addEventListener('change',function(){deliveryPreset.value='custom';});
    acfunSelect.addEventListener('change',function(){deliveryPreset.value='custom';});
    targetChoices.addEventListener('change',function(){deliveryPreset.value='custom';});
    titlePreset.addEventListener('change',function(){applyTitlePreset(titlePreset.value);updateFormatCounter();});
    titleTemplate.addEventListener('input',updateFormatCounter);
    description.addEventListener('input',updateFormatCounter);
    tags.addEventListener('input',updateFormatCounter);
    biliPartitionSelect.addEventListener('change',function(){biliPartitionCustomField.hidden=biliPartitionSelect.value!=='__custom__';});
    previewFormatBtn.addEventListener('click',function(){runFormatPreview();});
    recommendTags.addEventListener('click',function(){tags.value=suggestedTagValues().join(', ');updateFormatCounter();});
    liveTags.addEventListener('click',function(){var current=parseTags(tags.value);if(current.indexOf('直播录像')<0)current.push('直播录像');tags.value=current.join(', ');updateFormatCounter();});
    clearTags.addEventListener('click',function(){tags.value='';updateFormatCounter();});
    sourcePlatform.addEventListener('change', function(){sourcePlatformField.querySelector('label').textContent='来源平台';sourceAccountField.querySelector('label').textContent=sourceObjectLabel(sourcePlatform.value);syncBilibiliUploadOptions();sourceAlias.value='';newPersonName.value='';draftNewPersonID='';populatePeople('', false);populateSourceAccounts('');});
    targetForm.addEventListener('submit', async function(event){event.preventDefault();try{var payload={id:(editingTarget||targetID.value.trim()),platform:'telegram',chat_id:Number(chatID.value),display_name:targetName.value.trim()};var path=editingTarget?'accounts/targets/'+encodeURIComponent(editingTarget):'accounts/targets';await api(path,jsonOptions(editingTarget?'PUT':'POST',payload));var changed=!!editingTarget;resetDeliveryTarget();showNotice(notice,changed?'Telegram 目标已更新；如修改 Chat ID，目标会回到待验证状态。':'Telegram 目标已保存，请继续验证。',false);await load();}catch(error){showNotice(notice,error.message,true);}});
    ruleForm.addEventListener('submit', async function(event){
      event.preventDefault();
      var accountID = sourceAccount.value === '__custom__' ? customAccount.value.trim() : sourceAccount.value;
      if(!accountID){showNotice(notice,'请选择来源账号',true);return;}
      var option = selectedSourceOption();
      var selectedID=sourcePerson.value;
      if(option && option.binding_conflict){showNotice(notice,'同一来源存在多个全局人物归属，请先到人物管理解决冲突；没有修改任何数据。',true);return;}
      if(option && option.person_id && selectedID !== option.person_id){showNotice(notice,'该来源已经绑定到 '+(option.person_display_name||option.person_id)+'，不能改绑到其他人物',true);return;}
      if(option && !option.enabled && !editingKey){showNotice(notice,'这个来源已停用，不能新增交付规则',true);return;}
      if(!option && !editingKey){showNotice(notice,'当前没有已登记或运行时配置的来源，不能创建虚构监控账号',true);return;}
      if(!option && selectedID && !editingKey){showNotice(notice,'请先在内容来源登记此账号，再关联人物',true);return;}
      if(selectedID==='__new__' && !newPersonName.value.trim()){showNotice(notice,'请填写新人物名称',true);return;}
      var selectedTargets = Array.prototype.slice.call(targetChoices.querySelectorAll('input[type=checkbox]:checked')).map(function(check){return check.value;});
      var selectedOpenList = selectedOpenListTargets();
      var saveQQ=qqSelectionDirty&&['melink','joylink'].indexOf(sourcePlatform.value)>=0;
      var qqSelected=Array.prototype.slice.call(qqChoices.querySelectorAll('input[type=checkbox]:checked')).map(function(check){return check.value;});
      var saveUnified=!!editingKey||!saveQQ||!!selectedTargets.length||!!biliSelect.value||!!biliSeasonID.value.trim()||!!acfunSelect.value||!!selectedOpenList.length||!!openListDir.value.trim()||!!titleTemplate.value.trim()||!!description.value.trim()||!!tags.value.trim();
      var path = 'delivery/rules'; var method = 'POST';
      if(editingKey){path += '/' + encodeURIComponent(sourcePlatform.value) + '/' + encodeURIComponent(accountID);method='PUT';}
      var bindingResult='skipped';
      var savedPersonID=selectedID==='__new__'?'':selectedID;
      var bindingAttempted=false,ruleAttempted=false,ruleSaved=false,qqAttempted=false,qqSaved=false;
      saveRule.disabled=true;
      try{
        if(selectedID && selectedID!=='__new__' && !option){
          // An old rule may be edited, but a missing source cannot acquire
          // a new global binding through the delivery form.
          if(!editingKey)throw new Error('来源当前未配置，不能新增人物绑定');
          var oldRule=state.rules.find(function(rule){return sourceKey(rule.source_platform||'showroom',rule.room_key)===editingKey;});
          if(!oldRule || oldRule.person_id!==selectedID)throw new Error('来源当前未配置，不能修改全局人物归属');
        }
        if(option && selectedID && (!option.person_id || selectedID==='__new__')){
          var bindPayload={platform:sourcePlatform.value,account_id:option.account_id,source_id:option.source_id||''};
          if(selectedID==='__new__'){
            if(!draftNewPersonID)draftNewPersonID='person-'+(globalThis.crypto&&globalThis.crypto.randomUUID?globalThis.crypto.randomUUID():Date.now().toString(36)+'-'+Math.random().toString(36).slice(2,10));
            bindPayload.new_person_id=draftNewPersonID;bindPayload.new_person_name=newPersonName.value.trim();
          }else bindPayload.person_id=selectedID;
          bindingAttempted=true;
          var savedBinding=await api('people/bind-source',jsonOptions('POST',bindPayload));
          if(!savedBinding || !savedBinding.bound || !savedBinding.person || !savedBinding.person.id)throw new Error('无法确认人物绑定是否保存，请刷新检查');
          savedPersonID=savedBinding.person.id;
          bindingResult='saved';
          state.people=await api('people');state.sourceOptions=await api('source-options');
          populateSourceAccounts(accountID,true);populatePeople(savedPersonID,true);sourcePerson.disabled=true;
        }else if(option && option.person_id){
          savedPersonID=option.person_id;bindingResult='already-bound';
        }
        var payload = {source_platform:sourcePlatform.value,room_key:accountID,person_id:savedPersonID||'',source_display_name:sourceAlias.value.trim()||(option&&option.display_name)||accountID,telegram_enabled:selectedTargets.length>0,telegram_target_ids:selectedTargets,bilibili_enabled:!!biliSelect.value,bilibili_account_id:biliSelect.value,bilibili_season_id:biliSeasonID.value.trim(),bilibili_partition:currentBiliPartitionValue(),bilibili_copyright:Number(biliCopyrightSelect.value||0),bilibili_dtime:Number(biliDTimeSelect.value||0),bilibili_line:biliLineSelect.value||'',bilibili_submit:biliSubmitSelect.value||'',bilibili_dynamic:biliDynamicInput.value.trim(),bilibili_no_reprint:!!biliNoReprintCheck.checked,acfun_enabled:!!acfunSelect.value,acfun_account_id:acfunSelect.value,openlist_enabled:selectedOpenList.length>0,openlist_target_ids:selectedOpenList,openlist_remote_dir:openListDir.value.trim(),title_template:titleTemplate.value.trim(),description:description.value.trim(),tags:parseTags(tags.value)};
        if(saveUnified){ruleAttempted=true;await api(path,jsonOptions(method,payload));ruleSaved=true;}
        if(saveQQ){qqAttempted=true;state.qqLink=await api('integrations/qq-link/room',jsonOptions('PUT',{platform:sourcePlatform.value,room:accountID,group_ids:qqSelected}));qqSaved=true;}
        namingHelp.textContent='人物绑定：'+(bindingResult==='saved'?'已保存':bindingResult==='already-bound'?'已存在':'未选择')+'；交付规则：'+(ruleSaved?'已保存':'未修改')+(qqSaved?'；QQ 群已保存，等待重启':'')+'。';
        showNotice(notice,(ruleSaved?'交付规则已保存':'交付规则未修改')+(bindingResult==='saved'?'；全局人物绑定已保存':savedPersonID?'；沿用已有全局人物绑定':'')+(qqSaved?'；QQ 群已保存，等待重启生效':'')+'。',false);
        await load();resetRuleForm();showTab('rules');
      }catch(error){
        var detail;
        if(qqAttempted&&!qqSaved)detail=(ruleSaved?'交付规则已保存；':'交付规则未修改；')+(bindingResult==='saved'?'人物绑定已保存；':'')+'QQ 群未确认保存，请刷新核对 QQ 设置：';
        else if(ruleSaved)detail='人物绑定与交付规则已保存'+(qqSaved?'，QQ 群也已保存':'')+'，但页面刷新失败；请手动刷新核对：';
        else if(qqSaved)detail='QQ 群已保存，但页面刷新失败；请手动刷新核对：';
        else if(ruleAttempted)detail=(bindingResult==='saved'?'全局人物绑定已保存，但交付规则未确认保存。请核对规则后重试：':bindingResult==='already-bound'?'已有全局人物绑定，交付规则未确认保存：':'未选择人物绑定，交付规则未确认保存：');
        else if(bindingAttempted)detail=(error.status===409?'人物绑定未保存（来源归属冲突），交付规则未提交：':'人物绑定未确认保存，交付规则未提交；请先刷新人物管理核对：');
        else detail='人物绑定及交付规则均未提交：';
        namingHelp.textContent=detail+error.message;
        showNotice(notice,detail+error.message,true);
      }finally{saveRule.disabled=false;}
    });
    await load();
  }
  function accountCard(account, notice, reload, referencedRooms, onEdit) {
    const card = node('article', null, 'entity-card');
    const head = node('div', null, 'entity-card-head');
    const copy = node('div'); copy.append(node('h3', account.display_name || account.id), node('div', platformAlias(account.platform) + ' · ' + account.purpose, 'sub'));
    head.append(copy, statusPill(account.status)); card.append(head);
    const facts = node('div', null, 'entity-facts');
    [['用途',account.purpose==='download'?'下载账号（可轮换）':account.purpose==='upload'?'上传账号（固定绑定）':'下载与上传'],['凭据',account.credential_present?'已安全保存':'不存在'],['冷却至',accountDate(account.cooldown_until)],['最近成功','后端未记录'],['最近失败',account.last_failure||'无'],['房间引用',(referencedRooms||[]).join('、')||'未引用']].forEach(function (entry) {
      const fact = node('div', null, 'fact'); fact.append(node('span', entry[0]), node('strong', entry[1])); facts.append(fact);
    }); card.append(facts);
    if (account.last_failure) card.append(node('div', '最近失败：' + account.last_failure, 'safety-note'));
    const actions = node('div', null, 'item-actions');
    if(onEdit) actions.append(button('编辑',function(){onEdit(account);},'secondary small'));
    if (account.platform !== 'telegram') {
      const cookieFile = document.createElement('input'); cookieFile.type='file'; cookieFile.accept='application/json,.json'; cookieFile.className='screen-reader';
      const cookieLabel = button('导入 cookie JSON', function () { cookieFile.click(); }, 'secondary small');
      cookieFile.addEventListener('change', async function () {
        try { const file=cookieFile.files&&cookieFile.files[0]; if(!file) return; await api('accounts/'+encodeURIComponent(account.id)+'/cookie',{method:'POST',headers:{'Content-Type':'application/json'},body:await file.text()}); cookieFile.value=''; await reload(); showNotice(notice,'cookie JSON 已导入，未在页面回显',false); } catch(error){showNotice(notice,error.message,true);}
      });
      actions.append(cookieFile,cookieLabel);
    }
    if(account.status==='cooling_down'||account.status==='failed'||account.status==='needs_login'){
      actions.append(button('手动恢复',async function(){try{await api('accounts/'+encodeURIComponent(account.id)+'/recover',jsonOptions('PUT',{}));await reload();showNotice(notice,'账号已恢复为可用状态',false);}catch(error){showNotice(notice,error.message,true);}},'secondary small'));
    }
    card.append(actions); return card;
  }
  async function renderAccounts(view, notice) {
    view.replaceChildren(pageHeader());
    view.append(node('div', '列表默认显示全部站点，包括旧通用 Cookie 和 Instagram 共享池账号。文件格式、真实登录态、用途与工具能力分别显示；登录检查结果只对当前凭据有效。Cookie 内容不会回显。', 'safety-note'));
    let [cookieEntries, cookieScopes, cookieCaps] = await Promise.all([
      optionalAPI('cookies', null), optionalAPI('cookies/scopes', null), optionalAPI('cookies/capabilities', {})
    ]);
    let cookieListUnavailable = !Array.isArray(cookieEntries);
    let cookieScopesUnavailable = !Array.isArray(cookieScopes);
    if(cookieListUnavailable)cookieEntries=[];if(cookieScopesUnavailable)cookieScopes=[];
    const cookiePanel = panel('采集 / 下载 Cookie 账号', 'Instagram 共享池账号由现有 manifest 管理；替换凭据会保留恢复副本并清除旧登录检查结果，沿用共享锁且不解除风控暂停。真实登录态与采集 / 下载工具能力分开检查。', 'span-12');
    cookiePanel.root.id = 'cookie-manager';
    if(cookieListUnavailable||cookieScopesUnavailable)cookiePanel.body.append(node('div','Cookie 列表或用途读取失败，请刷新后重试；当前无法确认已有配置。','safety-note'));
    const refreshCookies = button('刷新 Cookie', async function () {
      refreshCookies.disabled = true;
      try {
        const results = await Promise.all([api('cookies'), api('cookies/scopes'), optionalAPI('cookies/capabilities', cookieCaps)]);
        cookieEntries = results[0] || [];
        cookieScopes = results[1] || [];
        cookieListUnavailable = cookieScopesUnavailable = false;
        cookieCaps = results[2];
        const usage = selectedCookieUsage.value;
        syncSelectedCookieSite();
        selectedCookieUsage.value = usage;
      } catch (error) { showNotice(notice, error.message, true); }
      finally { refreshCookies.disabled = false; }
    }, 'secondary small');
    cookiePanel.actions.append(refreshCookies);
    const siteOptions = [
      {value:'all',label:'全部站点'},
      {value:'x',label:'X'},
      {value:'instagram',label:'Instagram'},
      {value:'youtube',label:'YouTube'},
      {value:'tiktok',label:'TikTok'},
      {value:'bilibili',label:'Bilibili'},
      {value:'acfun',label:'AcFun'},
      {value:'missav',label:'MissAV'}
    ];
    const selectedCookieSite = select(siteOptions, 'all');
    selectedCookieSite.id = 'cookie-site-select';
    const sharedPoolNotice = node('div', 'Instagram 由共享会话池管理，请通过共享池更新 Cookie。', 'item-sub');
    sharedPoolNotice.hidden = true;
    const newCookieName = input('text', '', '例如 ins1、ins2、backup；每个平台唯一，仅限字母、数字、-、_');
    newCookieName.id = 'cookie-account-name';
    const accountAliasList = document.createElement('datalist');
    accountAliasList.id = 'cookie-account-aliases';
    newCookieName.setAttribute('list', accountAliasList.id);
    newCookieName.disabled = selectedCookieSite.value === 'all';
    const selectedCookieUsage = select([{value:'',label:'请先选择网站'}], '');
    selectedCookieUsage.id = 'cookie-usage-select';
    selectedCookieUsage.dataset.cookieUsage='true';
    const usageField=field('用途',selectedCookieUsage,'wide');
    usageField.id='cookie-usage-field';
    function cookieScopeAllowedForSite(site, scope) {
      const exact={x:['download.x','legacy.x'],instagram:['download.instagram','legacy.instagram'],youtube:['download.youtube'],tiktok:['download.tiktok'],bilibili:['download.bilibili'],acfun:['download.acfun'],missav:['download.missav']};
      if((exact[site]||[]).indexOf(scope.id)>=0)return true;
      return scope.id.indexOf('collector:'+site+':')===0;
    }
    function instagramSharedPoolMode() {
      return selectedCookieSite.value==='instagram'&&(cookieEntries||[]).some(function(entry){return entry.platform==='instagram'&&entry.pool_managed;});
    }
    function sharedPoolBlockedSelectedSite() {
      return selectedCookieSite.value==='instagram'&&!!(cookieCaps&&cookieCaps.instagram_shared_pool)&&!instagramSharedPoolMode();
    }
    function rebuildCookieUsageChoices() {
      const site=selectedCookieSite.value;
      const poolMode=instagramSharedPoolMode();
      const blockedPool=sharedPoolBlockedSelectedSite();
      const choices=(cookieScopes||[]).filter(function(scope){return cookieScopeAllowedForSite(site,scope);}).map(function(scope){return{value:scope.id,label:(scope.group?scope.group+' · ':'')+scope.label};});
      selectedCookieUsage.disabled=site==='all'||poolMode||blockedPool;
      usageField.hidden=poolMode;
      selectedCookieUsage.replaceChildren();
      [{value:'',label:poolMode?'Instagram 共享池 manifest 管理用途':site==='all'?'请先选择网站':'请选择用途'}].concat(choices).forEach(function(choice){const option=document.createElement('option');option.value=choice.value;option.textContent=choice.label;selectedCookieUsage.append(option);});
    }
    const newCookieFile = input('file'); newCookieFile.accept = '.txt,.cookies,text/plain'; newCookieFile.className = 'screen-reader';
    newCookieFile.id = 'cookie-file-input';
    function syncSelectedCookieSite() {
      const blockedPool = sharedPoolBlockedSelectedSite();
      newCookieName.disabled = selectedCookieSite.value === 'all' || blockedPool;
      accountAliasList.replaceChildren();
      const poolAliases = (cookieEntries || []).filter(function (entry) { return entry.platform === 'instagram' && entry.pool_managed; });
      poolAliases.forEach(function (entry) {
        const option = document.createElement('option');
        option.value = entry.slot_id || entry.name || '';
        accountAliasList.append(option);
      });
      newCookieName.placeholder = selectedCookieSite.value === 'instagram' && poolAliases.length
        ? '选择已登记的共享池账号别名'
        : '例如 ins1、ins2、backup；仅限字母、数字、-、_';
      sharedPoolNotice.hidden = !blockedPool;
      rebuildCookieUsageChoices();
      newCookieButton.disabled=cookieListUnavailable||(cookieScopesUnavailable&&!instagramSharedPoolMode())||blockedPool;
      drawCookieEntries();
    }
    selectedCookieSite.addEventListener('change', syncSelectedCookieSite);
    rebuildCookieUsageChoices();
    const newCookieButton = button('导入采集 Cookie 文件', function () {
      if (selectedCookieSite.value === 'all') {
        showNotice(notice, '“全部站点”仅用于查看；上传前请先选择一个具体站点。', true);
        return;
      }
      if (selectedCookieSite.value !== 'general' && !newCookieName.value.trim()) {
        showNotice(notice, '请填写 Cookie 别名，例如 ins1、ins2 或 backup。', true);
        return;
      }
      const instagramPoolAccounts=(cookieEntries||[]).filter(function(entry){return entry.platform==='instagram'&&entry.pool_managed;});
      if(selectedCookieSite.value==='instagram'&&instagramPoolAccounts.length&&!instagramPoolAccounts.some(function(entry){return entry.slot_id===newCookieName.value.trim();})){
        showNotice(notice,'Instagram 共享池只允许替换 manifest 中已有的账号；不能在此新增或改绑账号。',true);
        return;
      }
      const poolMode=selectedCookieSite.value==='instagram'&&instagramPoolAccounts.length>0;
      if (!poolMode&&!selectedCookieUsage.value) {
        showNotice(notice, '请先选择这个 Cookie 要用于哪个网站功能。', true);
        return;
      }
      newCookieFile.click();
    }, 'secondary small');
    newCookieButton.id = 'cookie-import-button';
    newCookieButton.disabled=cookieListUnavailable||(cookieScopesUnavailable&&!instagramSharedPoolMode());
    const newCookieTools = node('div', null, 'toolbar cookie-import-toolbar');
    newCookieTools.append(field('网站', selectedCookieSite, 'wide'), field('账号别名', newCookieName, 'wide'), accountAliasList, usageField, newCookieFile, newCookieButton);
    cookiePanel.body.append(newCookieTools, sharedPoolNotice);
    const cookieChecks = new Map();
    const cookieHost = node('div');
    cookiePanel.body.append(cookieHost);
    view.append(cookiePanel.root);

    async function uploadCookie(targetID, slotID, file, usageID) {
      const instagramPoolAccounts=(cookieEntries||[]).filter(function(entry){return entry.platform==='instagram'&&entry.pool_managed;});
      if (!file || (targetID === 'instagram' && cookieCaps && cookieCaps.instagram_shared_pool && !instagramPoolAccounts.some(function(entry){return entry.slot_id===slotID;}))) return;
      try {
        const existing=cookieEntries.find(function(entry){return entry.target_id===targetID&&String(entry.slot_id||'')===String(slotID||'')&&entry.present!==false;});
        if(existing&&!window.confirm('此网站的“'+(existing.name||slotID||'默认')+'”账号已存在。替换前会保留仅属于该账号的恢复副本。确定更新吗？'))return;
        const params=[];if(slotID)params.push('slot='+encodeURIComponent(slotID));if(usageID)params.push('scope='+encodeURIComponent(usageID));const query=params.length?'?'+params.join('&'):'';
        await api('cookies/' + encodeURIComponent(targetID) + query, {method:'POST',headers:{'Content-Type':'text/plain'},body:await file.text()});
        cookieChecks.delete(targetID + (slotID ? ':' + slotID : ''));
        cookieEntries = await api('cookies') || [];
        drawCookieEntries();
        const poolAccount=cookieEntries.find(function(entry){return entry.target_id===targetID&&String(entry.slot_id||'')===String(slotID||'')&&entry.pool_managed;});
        showNotice(notice, poolAccount
          ? 'Instagram 凭据已通过共享池锁替换；旧登录检查已清除，风控暂停状态未更改。'
          : targetID + ' · ' + slotID + ' Cookie 已校验并分配所选用途；真实登录态尚未验证。', false);
      } catch (error) { showNotice(notice, error.message, true); }
    }
    newCookieFile.addEventListener('change', async function () {
      const file = newCookieFile.files && newCookieFile.files[0];
      await uploadCookie(selectedCookieSite.value, newCookieName.value.trim(), file, selectedCookieUsage.value);
      newCookieFile.value = '';
      newCookieName.value = '';
    });

    function cookieEntryMatchesSite(entry) {
      if (selectedCookieSite.value === 'all') return true;
      if (selectedCookieSite.value === 'x') return entry.platform === 'x';
      if (selectedCookieSite.value === 'instagram') return entry.platform === 'instagram';
      return entry.target_id === selectedCookieSite.value;
    }

    function cookieLoginStatusLabel(status) {
      const labels={valid:'已确认有效',invalid:'未登录或已失效',missing_fields:'缺少登录字段',challenge_required:'需要完成验证',rate_limited:'平台限流',invalid_format:'格式无效',pool_paused:'共享池已暂停',pool_busy:'共享池繁忙',unknown:'结果不明确',unverified:'未验证',unsupported:'暂不支持'};
      return labels[status] || status || '未验证';
    }

    function instagramPoolStatusLabel(status) {
      const labels={ready:'可用',cooling:'请求冷却中',paused:'全局暂停',blocked:'账号暂停',unknown:'状态无法读取'};
      return labels[status] || status || '状态未知';
    }

    function drawCookieEntries() {
      cookieHost.replaceChildren();
      const visibleEntries = cookieEntries.filter(function (entry) { return entry.present !== false || entry.pool_managed; }).filter(cookieEntryMatchesSite);
      if (!visibleEntries.length) {
        cookieHost.append(cookieListUnavailable?emptyState('Cookie 列表不可用','请检查连接并刷新，现有配置不会在这里显示为零。'):emptyState('暂无 Cookie 配置', '当前筛选下没有已保存 Cookie；上传前请先选择一个具体站点。'));
        return;
      }
      const grid = node('div', null, 'card-grid');
      visibleEntries.forEach(function (entry) {
        const card = node('article', null, 'entity-card');
        card.dataset.cookieId = entry.id || '';
        card.dataset.loginStatus = entry.login_status || 'unverified';
        card.dataset.poolStatus = entry.pool_status || '';
        const head = node('div', null, 'entity-card-head');
        const copy = node('div');
        let detail = entry.name ? '别名：' + entry.name : (entry.file_name || entry.id);
        if (entry.file_name) detail += ' · 文件：' + entry.file_name;
        if (entry.using_fallback && entry.fallback_file_name) detail += ' · 当前回退：' + entry.fallback_file_name;
        if (entry.shared_by && entry.shared_by.length) detail += ' · 使用方：' + entry.shared_by.join('、');
        copy.append(node('h3', entry.label || entry.id), node('div', detail, 'sub mono'));
        const hasUsage = Array.isArray(entry.usage_scopes) && entry.usage_scopes.length > 0;
        const state = entry.using_fallback ? 'configured' : hasUsage ? 'active' : entry.present ? 'configured' : 'unavailable';
        const stateLabel = entry.using_fallback ? '旧共享回退（只读）' : !entry.present ? '文件不存在' : !entry.format_valid ? '文件存在 · 格式无效' : hasUsage ? '格式有效 · 用途已分配' : '格式有效 · 尚未分配用途';
        const badges=node('div',null,'cookie-account-badges');
        badges.append(statusPill(state, stateLabel));
        if(entry.pool_managed) badges.append(statusPill(entry.pool_status==='ready'?'ready':'pending','共享池 · '+instagramPoolStatusLabel(entry.pool_status)));
        head.append(copy, badges); card.append(head);
        const summaryFacts=node('div',null,'entity-facts');
        const loginFact=node('div',null,'fact cookie-login-fact');
        loginFact.append(node('span','实际登录态'),node('strong',cookieLoginStatusLabel(entry.login_status)));
        if(entry.login_message) loginFact.title=entry.login_message;
        summaryFacts.append(loginFact);
        card.append(summaryFacts);
        const more = node('details', null, 'editor');
        more.append(node('summary', '用途与详情'));
        const moreBody = node('div', null, 'editor-content');
        more.append(moreBody);
        const facts = node('div', null, 'entity-facts');
        [['站点', entry.platform || '—'], ['文件', entry.present ? '存在' : '不存在'], ['Netscape 格式', entry.format_valid ? '有效' : '无效或未验证'], ['用途', hasUsage ? entry.usage_scopes.join('、') : '未分配'], ['登录检查时间', formatDate(entry.login_checked_at)], ['文件大小', entry.present ? String(entry.size_bytes || 0) + ' B' : '未找到'], ['最后替换', formatDate(entry.updated_at)], ['检查方式', entry.can_check ? '自动使用已保存链接或任务记录' : '登录态检查 / 共享池']].forEach(function (item) {
          const fact = node('div', null, 'fact'); fact.append(node('span', item[0]), node('strong', item[1])); facts.append(fact);
        });
        moreBody.append(facts);
        const usageBox = node('div', null, 'usage-box');
        if(entry.pool_managed){
          const bindings=entry.pool_bindings||[];
          usageBox.append(node('div','Instagram 共享池来源绑定（只读）','item-label'));
          usageBox.append(node('div',bindings.length?bindings.join('、'):'未显式绑定来源；共享池按现有稳定分配规则选择账号','item-sub'));
          usageBox.append(node('div','账号清单管理来源绑定，替换凭据不会解除风控暂停。','item-sub'));
        }else{
        usageBox.append(node('div', '用途（可多选）', 'item-label'));
        const usageHint = node('div', '同一用途内按稳定顺序轮询；不同用途互不影响。兼容用途以 Cookie 内容中的站点域名判断。', 'item-sub');
        usageBox.append(usageHint);
        const usageInputs = [];
        const selectedScopes = entry.usage_scopes || [];
        const compatibleScopes = entry.compatible_scopes || [];
        const groupedScopes = {};
        compatibleScopes.forEach(function (scopeID) {
          const scope = (cookieScopes || []).find(function (item) { return item.id === scopeID; });
          if (!scope) return;
          const group = scope.group || '其他';
          if (!groupedScopes[group]) groupedScopes[group] = [];
          groupedScopes[group].push(scope);
        });
        Object.keys(groupedScopes).sort().forEach(function (group) {
          const groupBox = node('div', null, 'usage-group');
          groupBox.append(node('div', group, 'item-sub strong'));
          groupedScopes[group].forEach(function (scope) {
            const compatible = compatibleScopes.indexOf(scope.id) >= 0;
            const check = document.createElement('input'); check.type = 'checkbox'; check.value = scope.id; check.checked = selectedScopes.indexOf(scope.id) >= 0; check.disabled = !compatible;
            check.setAttribute('aria-label', scope.label || scope.id);
            const label = node('label', null, 'checkbox-row');
            label.append(check, node('span', scope.label || scope.id));
            if (!compatible) label.append(node('span', '不兼容', 'item-sub'));
            const state = entry.usage_states && entry.usage_states[scope.id];
            if (state && state.status) {
              const parts = [state.status === 'disabled' ? '已停用' : state.status === 'cooling' ? '冷却至 ' + formatDate(state.cooldown_until) : '可用'];
              if (state.failure_streak > 0) parts.push('连续失败 ' + state.failure_streak + ' 次');
              if (state.alert_level > 0) parts.push('告警等级 ' + state.alert_level);
              if (state.last_error) parts.push('原因：' + state.last_error);
              const stateBadge = node('span', parts.join(' · '), 'item-sub');
              if (state.updated_at) stateBadge.title = '更新于 ' + formatDate(state.updated_at);
              label.append(stateBadge);
              if ((state.status === 'disabled' || state.status === 'cooling') && compatible) {
                label.append(button('恢复 Cookie', async function () {
                  try {
                    const slotQuery = entry.slot_id ? '?slot=' + encodeURIComponent(entry.slot_id) + '&scope=' : '?scope=';
                    await api('cookies/' + encodeURIComponent(entry.target_id) + '/usage/recover' + slotQuery + encodeURIComponent(scope.id), {method:'POST'});
                    cookieEntries = await api('cookies') || [];
                    drawCookieEntries();
                    showNotice(notice, 'Cookie 已恢复：' + (scope.label || scope.id), false);
                  } catch (error) { showNotice(notice, error.message, true); }
                }, 'secondary small'));
              }
            }
            usageInputs.push(check);
            groupBox.append(label);
          });
          usageBox.append(groupBox);
        });
        selectedScopes.filter(function (scopeID) { return compatibleScopes.indexOf(scopeID) < 0; }).forEach(function (scopeID) {
          const preserved = input('checkbox');
          preserved.value = scopeID;
          preserved.checked = true;
          preserved.setAttribute('aria-hidden', 'true');
          preserved.tabIndex = -1;
          usageInputs.push(preserved);
        });
        if (!compatibleScopes.length) usageBox.append(node('div', '当前 Cookie 没有可绑定的用途；检查文件内容中的站点域名。', 'item-sub'));
        const saveUsage = button('保存用途', async function () {
          saveUsage.disabled = true;
          try {
            const scopes = usageInputs.filter(function (input) { return input.checked && !input.disabled; }).map(function (input) { return input.value; });
            const slotQuery = entry.slot_id ? '?slot=' + encodeURIComponent(entry.slot_id) : '';
            await api('cookies/' + encodeURIComponent(entry.target_id) + '/usage' + slotQuery, jsonOptions('PUT', {scopes:scopes}));
            cookieEntries = await api('cookies') || [];
            drawCookieEntries();
            showNotice(notice, scopes.length ? 'Cookie 用途已保存。' : 'Cookie 已明确设置为不用于任何用途。', false);
          } catch (error) { showNotice(notice, error.message, true); } finally { saveUsage.disabled = false; }
        }, 'secondary small');
        usageBox.append(saveUsage);
        }
        moreBody.append(usageBox);
        const actions = node('div', null, 'item-actions');
        if (entry.kind === 'directory' && !entry.slot_id) {
          actions.append(node('span', '请在上方填写 Cookie 别名后上传', 'item-sub'));
        }
        if ((entry.can_delete && entry.present && !entry.using_fallback) || (entry.using_fallback && entry.present && entry.fallback_file_name)) {
          const deletingFallback = entry.using_fallback && entry.fallback_file_name;
          const deleteButton = button(deletingFallback ? '删除旧通用 Cookie' : '删除 Cookie', async function () {
            const confirmText = deletingFallback
              ? '这是 X、Bilibili、MissAV 共用的旧通用 Cookie。删除后这三个站点都会失去回退 Cookie，确定继续吗？'
              : '确定删除“' + (entry.name || entry.file_name || entry.id) + '”吗？删除后不可恢复。';
            if (!window.confirm(confirmText)) return;
            deleteButton.disabled = true;
            try {
              const deleteTarget = deletingFallback ? 'general' : entry.target_id;
              const slotQuery = !deletingFallback && entry.slot_id ? '?slot=' + encodeURIComponent(entry.slot_id) : '';
              await api('cookies/' + encodeURIComponent(deleteTarget) + '/delete' + slotQuery, {method:'DELETE'});
              cookieChecks.delete(entry.id);
              cookieEntries = await api('cookies') || [];
              drawCookieEntries();
              showNotice(notice, deletingFallback ? '旧通用 Cookie 已删除，X、Bilibili、MissAV 不再回退使用它。' : 'Cookie 已删除。', false);
            } catch (error) { showNotice(notice, error.message, true); } finally { deleteButton.disabled = false; }
          }, 'danger small');
          actions.append(deleteButton);
        }
        moreBody.append(actions);
        const replaceActions = node('div', null, 'item-actions');
        if (entry.login_supported && entry.present) {
          const loginCheckButton = button(entry.login_checked_at ? '重新检查登录态' : '检查真实登录态', async function () {
            loginCheckButton.disabled = true;
            try {
              const slotQuery = entry.slot_id ? '?slot=' + encodeURIComponent(entry.slot_id) : '';
              const result = await api('cookies/' + encodeURIComponent(entry.target_id) + '/login-check' + slotQuery, {method:'POST'});
              cookieEntries = await api('cookies') || [];
              drawCookieEntries();
              showNotice(notice, result.message || cookieLoginStatusLabel(result.status), result.status !== 'valid');
            } catch (error) { showNotice(notice, error.message, true); } finally { loginCheckButton.disabled = false; }
          }, 'secondary small');
          loginCheckButton.title = entry.pool_managed ? '共享池会先获取现有池锁；池暂停或请求进行中时不会访问平台。' : '只验证当前 Cookie 的登录状态，不下载或投稿。';
          replaceActions.append(loginCheckButton);
        }
        if (entry.can_check && entry.present) {
          const resultText = node('div', null, 'item-sub');
          resultText.setAttribute('role', 'status');
          const revision = JSON.stringify([entry.updated_at, entry.file_name, entry.using_fallback]);
          function showCheck() {
            const state = cookieChecks.get(entry.id);
            const current = state && state.revision === revision ? state : null;
            checkButton.disabled = !!(current && current.pending);
            customButton.disabled = checkButton.disabled;
            resultText.textContent = current ? current.message : '';
          }
          async function checkCookie(url) {
            const state = {revision:revision, pending:true, message:'检查中…'};
            cookieChecks.set(entry.id, state);
            showCheck();
            try {
              const slotQuery = entry.slot_id ? '?slot=' + encodeURIComponent(entry.slot_id) : '';
              const result = await api('cookies/' + encodeURIComponent(entry.target_id) + '/check' + slotQuery, jsonOptions('POST', {url:url}));
              if (result.status === 'target_required' && checkButton.isConnected) {
                more.open = true;
                checkURL.focus();
              }
              const sourceLabel = {history:'任务记录',saved:'已保存链接',manual:'指定链接'}[result.sample_source];
              if (result.status === 'reachable' && result.sample_source === 'manual') more.open = false;
              state.message = (result.message || '无法确认') + (sourceLabel ? ' · ' + sourceLabel : '') + (result.checked_at && result.status !== 'target_required' ? ' · ' + formatDate(result.checked_at) : '');
            } catch (error) { state.message = error.message; }
            finally {
              state.pending = false;
              if (checkButton.isConnected) showCheck();
              else drawCookieEntries();
            }
          }
          const checkURL = input('url', '', '单条视频链接');
          checkURL.setAttribute('aria-label', '检查链接');
          const checkButton = button('检查', function () { checkCookie(''); }, 'secondary small');
          const customButton = button('检查连通', function () { checkCookie(checkURL.value.trim()); }, 'secondary small');
          actions.append(checkURL, customButton);
          replaceActions.append(checkButton);
          card.append(resultText);
          showCheck();
        }
        if (entry.present && (entry.can_delete || entry.can_replace) && !entry.using_fallback) {
          const fileInput = input('file');
          fileInput.accept = '.txt,.cookies,text/plain';
          fileInput.className = 'screen-reader';
          fileInput.addEventListener('change', function () {
            uploadCookie(entry.target_id, entry.slot_id, fileInput.files[0]);
            fileInput.value = '';
          });
          replaceActions.append(fileInput, button('替换 Cookie', function () { fileInput.click(); }, 'secondary small'));
        }
        if (replaceActions.childNodes.length) card.append(replaceActions);
        card.append(more);
        grid.append(card);
      });
      cookieHost.append(grid);
    }
    drawCookieEntries();
    await renderY2APublishingCookies(view, notice);
  }

  async function renderY2APublishingCookies(view, notice) {
    const publishing = panel('Bilibili / AcFun 投稿账号（Y2A）',
      '扫码登录或导入 Cookie 文件。', 'span-12');
    publishing.root.id = 'y2a-publishing-cookies';
    view.append(publishing.root);
    let accounts = null;
    try { accounts = await api('y2a/accounts'); }
    catch(error) {
      if(error && error.status === 401) throw error;
      publishing.body.append(node('div', 'Y2A 投稿 Cookie 管理暂未启用。请先配置 y2a_python_path、y2a_bridge_path、y2a_cookie_root，并为面板设置管理员登录密码。', 'safety-note'));
      return;
    }
    if(!Array.isArray(accounts) || !accounts.length) {
      publishing.body.append(emptyState('还没有可管理的投稿账号', '请先在投递配置中创建用途为 upload / both 的 Bilibili 或 AcFun 账号。'));
      return;
    }
    const selector = select(accounts.map(function(a){
      return {value:a.platform + ':' + a.id, label:(a.platform === 'bilibili' ? 'Bilibili' : 'AcFun') + ' · ' + (a.display_name || a.id) + ' (' + a.id + ')'};
    }), accounts[0].platform + ':' + accounts[0].id);
    const state = node('div', '', 'safety-note');
    const actions = node('div', null, 'toolbar');
    const qrArea = node('div', null, 'y2a-login-area');
    const picker = input('file'); picker.accept = '.txt,.json,text/plain,application/json'; picker.className = 'screen-reader';
    let sessionID = '';
    let activeAccountKey = '';
    let polling = false;
    let checkButton = null;
    let deleteButton = null;
    const current = () => accounts.find(function(a){ return (a.platform + ':' + a.id) === selector.value; });
    const setState = function(){
      const a = current();
      state.textContent = a ? (a.present
        ? (a.format_ok ? '文件存在 · Y2A 格式检查通过 · 登录状态未验证' : '文件存在，但格式不符合 Y2A 上传器要求')
        : '尚无投稿 Cookie 文件；可扫码登录或导入 cookies.txt。') : '未选择账号';
      if(checkButton) checkButton.disabled = !a || !a.present;
      if(deleteButton) deleteButton.disabled = !a || !a.present;
    };
    const startButton = button('生成扫码二维码', async function(){
      const a = current(); if(!a) return;
      startButton.disabled = true;
      try{
        const response = await api('y2a/login', jsonOptions('POST',{platform:a.platform,account:a.id}));
        sessionID = response.id;
        activeAccountKey = selector.value;
        cancelButton.disabled = false;
        selector.disabled = true;
        importButton.disabled = true;
        qrArea.replaceChildren(node('div','正在生成登录二维码…','item-sub'));
        polling = true;
        poll();
      }catch(error){
        showNotice(notice,error.message,true);
        startButton.disabled = false;
        selector.disabled = false;
        importButton.disabled = false;
      }
    },'secondary small');
    const cancelButton = button('取消扫码', async function(){
      if(!sessionID) return;
      const id = sessionID;
      sessionID = ''; polling = false;
      try{ await api('y2a/login/'+encodeURIComponent(id)+'/cancel',jsonOptions('POST',{})); }
      catch(error){ showNotice(notice,error.message,true); }
      qrArea.replaceChildren(node('div','已取消本次扫码。','item-sub'));
      cancelButton.disabled = true;
      startButton.disabled = false;
      selector.disabled = false;
      importButton.disabled = false;
    },'secondary small');
    cancelButton.disabled = true;
    const importButton = button('导入投稿 cookies.txt / JSON',function(){picker.click();},'secondary small');
    checkButton = button('验证远程登录态',async function(){
      const a=current(); if(!a || !a.present) return;
      checkButton.disabled=true;
      try{
        const result=await api('y2a/accounts/'+encodeURIComponent(a.platform)+'/'+encodeURIComponent(a.id)+'/check',jsonOptions('POST',{}));
        showNotice(notice,result.status==='valid'?'平台已确认 Cookie 登录有效。':'平台未确认登录，请重新扫码。',result.status!=='valid');
      }catch(error){showNotice(notice,'登录态检测失败：'+error.message,true);}
      finally{checkButton.disabled=false;}
    },'secondary small');
    deleteButton = button('删除投稿 Cookie',async function(){
      const a=current(); if(!a || !a.present) return;
      if(!window.confirm('确定删除此投稿账号保存的 Y2A Cookie？')) return;
      deleteButton.disabled=true;
      try{
        await api('y2a/accounts/'+encodeURIComponent(a.platform)+'/'+encodeURIComponent(a.id)+'/delete',{method:'DELETE'});
        accounts=await api('y2a/accounts');
        setState();
        showNotice(notice,'投稿 Cookie 已删除。',false);
      }catch(error){showNotice(notice,'Cookie 删除失败：'+error.message,true);}
      finally{setState();}
    },'danger small');
    selector.addEventListener('change',function(){
      setState();
      if(sessionID && activeAccountKey !== selector.value){
        qrArea.replaceChildren(node('div','另一账号的扫码仍在进行，请先取消后切换操作。','item-sub'));
      }
    });
    picker.addEventListener('change',async function(){
      const file = picker.files && picker.files[0]; picker.value='';
      if(!file) return;
      const a=current(); if(!a) return;
      if(file.size > 1024*1024) {showNotice(notice,'Cookie JSON 超过 1 MB',true);return;}
      if(a.present && !window.confirm('此操作将替换该投稿账号的现有 Cookie。确定继续吗？')) return;
      importButton.disabled = true;
      try {
        await api('y2a/accounts/'+encodeURIComponent(a.platform)+'/'+encodeURIComponent(a.id)+'/import', {
          method:'POST',headers:{'Content-Type':/\.txt$/i.test(file.name)?'text/plain':'application/json'},body:await file.text()
        });
        accounts = await api('y2a/accounts');
        setState();
        showNotice(notice,'投稿 Cookie 文件已校验并安全保存；真实登录仍需单独验证。',false);
      }catch(error){showNotice(notice,error.message,true);}
      finally{importButton.disabled=false;}
    });
    const poll=async function(){
      const id=sessionID;
      if(!id || !polling) return;
      if(!publishing.root.isConnected) {
        polling=false;
        try{await api('y2a/login/'+encodeURIComponent(id)+'/cancel',jsonOptions('POST',{}));}catch(_){}
        return;
      }
      try{
        const response = await api('y2a/login/'+encodeURIComponent(id));
        if(id !== sessionID) return;
        if(response.status === 'waiting' && response.qr_image_base64) {
          const img=document.createElement('img');
          img.className='y2a-login-qr';
          img.alt='Y2A 投稿账号扫码登录二维码';
          img.src='data:image/png;base64,' + response.qr_image_base64;
          qrArea.replaceChildren(img,node('div','请使用对应平台手机 App 扫码并确认登录。二维码仅在当前登录会话有效。','item-sub'));
        }else if(response.status === 'starting') {
          qrArea.replaceChildren(node('div','等待平台生成二维码…','item-sub'));
        }else{
          polling=false; sessionID='';
          qrArea.replaceChildren(node('div',response.status === 'done' ? '扫码已完成，Cookie 已保存。' : '登录失败、取消或二维码过期，请重新生成。','item-sub'));
          startButton.disabled=false;cancelButton.disabled=true;selector.disabled=false;importButton.disabled=false;
          if(response.status === 'done') {
            accounts=await api('y2a/accounts');setState();
            showNotice(notice,'扫码登录完成，投稿 Cookie 已保存。',false);
          }
          return;
        }
      }catch(error){
        polling=false;sessionID='';
        startButton.disabled=false;cancelButton.disabled=true;selector.disabled=false;importButton.disabled=false;
        showNotice(notice,'扫码状态检查失败：'+error.message,true);
        return;
      }
      if(polling && id === sessionID) window.setTimeout(poll,2000);
    };
    actions.append(field('投稿账号',selector,'wide'),startButton,cancelButton,picker,importButton,checkButton,deleteButton);
    publishing.body.append(actions,state,qrArea);
    setState();
  }

  function sourceDefinition(id) {
    return sourcePlatforms.find(function (platform) { return platform.id === id; }) || null;
  }
  function sourceTabBar() {
    const tabs = node('nav', null, 'source-tabs');
    tabs.setAttribute('aria-label', '来源页面分区');
    sourceTabs.forEach(function (tab) { tabs.append(link(tab.label, '#' + tab.id)); });
    return tabs;
  }
  function detectionSettingsPanel(platform, overview) {
    const section = panel('检测设置', '当前连接器没有提供可写的 Web 检测计划接口；这里只展示后端真实可读摘要，不保存或推断不存在的配置。', 'span-12');
    section.root.id = 'detection-settings';
    const timezone = overview && overview.today && overview.today.timezone || '后端摘要未提供';
    const facts = node('div', null, 'entity-facts');
    [
      ['配置能力','只读'],
      ['检测间隔','后端摘要未提供'],
      ['每天生效时段','后端摘要未提供'],
      ['时区',timezone],
      ['最后检测时间','后端摘要未提供'],
      ['下次检测时间','后端摘要未提供']
    ].forEach(function (entry) {
      const fact=node('div',null,'fact');fact.append(node('span',entry[0]),node('strong',entry[1]));facts.append(fact);
    });
    section.body.append(facts);
    section.body.append(node('div', platform.name + ' 的只读页面不会改变录制、来源身份、凭据或交付行为。', 'safety-note'));
    return section.root;
  }
  function sourceEmptyPanel(id, title, description, emptyTitle, emptyDescription, className) {
    const section = panel(title, description, className || 'span-12');
    section.root.id = id;
    section.body.append(emptyState(emptyTitle, emptyDescription));
    return section.root;
  }

  var deliveryChannelLabels = {bilibili:'B站',telegram:'TG观看',openlist:'OpenList备份'};
  var deliveryStageLabels = {bilibili:'等待B站',telegram:'等待TG观看',openlist:'等待OpenList备份',complete:'三渠道已完成',blocked:'已阻塞'};
  var deliveryStatusLabels = {not_started:'未开始',uploading:'上传中',success:'成功',done:'成功',blocked:'阻塞',failed:'失败',pending:'等待中'};
  function deliveryTone(status) {
    if (status === 'success' || status === 'done') return 'success';
    if (status === 'blocked' || status === 'failed') return 'danger';
    if (status === 'uploading') return 'warning';
    return '';
  }
  function deliveryChannelText(channel) {
    if (!channel) return '—';
    if (channel.completed_parts || channel.total_parts) return channel.completed_parts + '/' + channel.total_parts;
    return deliveryStatusLabels[channel.status] || channel.status || '—';
  }
  function renderShowroomDeliveries(view) {
    var data = view.__showroomDeliveries;
    var items = data && data.items || [];
    var section = panel('三渠道交付进度', '顺序固定：B站 → TG观看频道 → OpenList备份盘。各渠道的回执独立显示；原片是否可删除以录制器当前的成功核验与文件身份保护规则为准，本页不操作原片。', 'span-12');
    var table = node('div', null, 'item-list');
    var head = node('div', null, 'item-row');
    head.append(
      node('div', '视频文件', 'item-title'),
      node('div', 'B站', 'item-meta'),
      node('div', 'TG观看', 'item-meta'),
      node('div', 'OpenList备份', 'item-meta'),
      node('div', '当前阶段', 'item-meta')
    );
    table.append(head);
    items.forEach(function (item) {
      var row = node('div', null, 'item-row');
      var main = node('div', null, 'item-main');
      main.append(node('div', item.file_name || '未知文件', 'item-title'), node('div', item.recorded_at || '—', 'item-sub mono'));
      var bili = node('div');
      bili.append(statusPill(item.bilibili && item.bilibili.status, deliveryStatusLabels[(item.bilibili || {}).status] || '—', deliveryTone((item.bilibili || {}).status)));
      var tg = node('div');
      tg.append(node('span', deliveryChannelText(item.telegram), 'mono'), statusPill(item.telegram && item.telegram.status, deliveryStatusLabels[(item.telegram || {}).status] || '', deliveryTone((item.telegram || {}).status)));
      var openlist = node('div');
      openlist.append(node('span', deliveryChannelText(item.openlist), 'mono'), statusPill(item.openlist && item.openlist.status, deliveryStatusLabels[(item.openlist || {}).status] || '', deliveryTone((item.openlist || {}).status)));
      var stage = node('div');
      stage.append(node('span', deliveryStageLabels[item.current_stage] || item.current_stage || '—', 'item-meta'));
      if (item.blocked_channel) stage.append(node('div', '阻塞：' + (deliveryChannelLabels[item.blocked_channel] || item.blocked_channel), 'item-meta'));
      row.append(main, bili, tg, openlist, stage);
      table.append(row);
    });
    if (!items.length) {
      table.append(emptyState(data && data.status === 'ready'?'暂无交付记录':'交付记录暂不可确认',data && data.status === 'ready'?'当前状态文件中没有交付记录。':'交付状态文件不存在、不可用或读取失败；请查看录制器日志。'));
    }
    section.body.append(table);
    return section.root;
  }

  async function renderRecordings(view, notice) {
    view.replaceChildren(pageHeader());
    const showroomResult = await readAPI('showroom/overview');
    const data = showroomResult.value || {status:'unavailable',rooms:[]};
    const recordingKnown = !showroomResult.error && data.status === 'ready';
    const rooms = data.rooms || [];
    const recording = rooms.filter(function (room) { return room.state === 'recording'; }).length;
    const stats = node('div', null, 'stats');
    stats.append(
      statCard('当前录制', recordingKnown?recording:'未知', recordingKnown?'Showroom 安全摘要':'摘要不可用或已过期', recordingKnown?(recording?'live':'success'):'warning', '/sources/showroom'),
      statCard('监控对象', recordingKnown?rooms.length:'未知', recordingKnown?'当前已知房间':'摘要不可用或已过期', recordingKnown?'success':'warning', '/sources/showroom'),
      statCard('今日完成', recordingKnown&&data.today?data.today.downloaded:'未知', '录制完成记录', recordingKnown?'success':'warning'),
      statCard('今日失败', recordingKnown&&data.today?data.today.failed:'未知', '录制失败记录', recordingKnown&&data.today&&data.today.failed?'danger':recordingKnown?'success':'warning')
    );
    view.append(stats);
    const diskResult = await readAPI('system/disk');
    const disk = diskResult.value || {known:false,state:'unknown'};
    const diskPanel = panel('磁盘与保留', '阈值 20 / 5 / 1 GiB：低于 5 GiB 暂停新下载，任何阈值都不会自动删除媒体。', 'span-12');
    const diskFacts = node('div', null, 'entity-facts');
    const diskFreeText = disk.known ? (disk.free_bytes / (1024 * 1024 * 1024)).toFixed(1) + ' GiB' : '不可用';
    const diskStateText = {ok:'正常', warning:'偏低', paused:'已暂停新下载', critical:'严重不足', unknown:'未知'}[disk.state] || '未知';
    [['剩余空间', diskFreeText], ['磁盘状态', diskStateText], ['暂停任务', diskResult.error?'未知':disk.paused_tasks], ['保留待处理', diskResult.error?'未知':disk.retained_records]].forEach(function (entry) {
      const fact = node('div', null, 'fact');
      fact.append(node('span', entry[0]), node('strong', String(entry[1])));
      diskFacts.append(fact);
    });
    diskPanel.body.append(diskFacts);
    view.append(diskPanel.root);
    const section = panel('Showroom 录制状态', '录制器独立运行；此页只读取状态，不控制正在进行的录制。', 'span-12');
    const list = node('div', null, 'item-list');
    rooms.forEach(function (room) {
      const row=node('div',null,'item-row');
      const main=node('div',null,'item-main');
      main.append(node('div',room.display_name||room.room_key||'未知房间','item-title'),node('div',room.room_key||'—','item-sub mono'));
      const state=node('div');state.append(statusPill(room.state,room.state==='recording'?'录制中':room.state==='idle'?'空闲':room.state||'未知'));
      row.append(main,state,node('div','最后记录 '+relativeTime(room.last_download_at),'item-meta'),link('查看来源','/sources/showroom','btn secondary small'));
      list.append(row);
    });
    if(!rooms.length)list.append(emptyState(recordingKnown?'暂无录制对象':'录制状态不可确认',recordingKnown?'录制器写入房间摘要后会显示。':'Showroom 摘要当前不可用或读取失败。'));
    section.body.append(list);view.append(section.root);
    view.__showroomDeliveries = await optionalAPI('showroom/deliveries', {status:'unavailable',items:[]});
    view.append(renderShowroomDeliveries(view));
    const ledgerTasks = await optionalAPI('tasks?kind=recording&limit=200', []);
    const ledgerPanel = panel('Showroom 交付账本（GotoBot 任务）', 'GotoBot 任务台账的只读投影：每个录制的交付证据、未完成依赖与不确定结果。原片由录制器拥有，面板不提供删除。', 'span-12');
    const ledgerList = node('div', null, 'item-list');
    (ledgerTasks || []).forEach(function (task) {
      const row = node('div', null, 'item-row');
      const main = node('div', null, 'item-main');
      const room = (task.p3 && (task.p3.room_name || task.p3.room_key)) || task.id;
      const stateText = (task.p3 && ({detected:'已检测', recording:'录制中', file_ready:'文件就绪', waiting:'等待交付', uploading:'交付中', success:'成功', failed:'失败', uncertain:'不确定', retention:'保留期', cleaned:'已清理'}[task.p3.state])) || task.status;
      main.append(node('div', room, 'item-title'), node('div', task.id + ' · ' + relativeTime(task.updated_at), 'item-sub mono'));
      const status = node('div'); status.append(statusPill(task.status, stateText));
      const evidenceBox = node('div', null, 'item-meta');
      evidenceBox.append(node('div', deliveryEvidenceText(task)));
      if (task.p3 && task.p3.retention_until) evidenceBox.append(node('div', '保留期至 ' + formatDate(task.p3.retention_until), 'item-sub'));
      row.append(main, status, evidenceBox);
      ledgerList.append(row);
    });
    if (!(ledgerTasks || []).length) ledgerList.append(emptyState('暂无台账录制记录', 'Showroom 录制进入 GotoBot 任务台账后会显示在这里。'));
    ledgerPanel.body.append(ledgerList);
    ledgerPanel.body.append(node('div', '此面板只读。录制器原片的删除由录制器自身的安全门禁决定；GotoBot 只管理自己接手的任务工件。', 'safety-note'));
    view.append(ledgerPanel.root);
    const streamlinkData = await optionalAPI('sources/streamlink', null);
    const streamlinkPanel = panel('Streamlink 录制状态', '录制器独立运行；停止自动删源后原片保留为 retained_manual，需按其保留规则人工处置。', 'span-12');
    const streamlinkList = node('div', null, 'item-list');
    const slTargets = (streamlinkData && streamlinkData.targets) || [];
    const slStatus = (streamlinkData && streamlinkData.status && streamlinkData.status.targets) || {};
    slTargets.forEach(function (target) {
      const state = slStatus[target.id] || {};
      const row = node('div', null, 'item-row');
      const main = node('div', null, 'item-main');
      main.append(node('div', target.display_name || target.id, 'item-title'), node('div', target.id, 'item-sub mono'));
      const status = node('div'); status.append(statusPill(state.state || (target.enabled ? 'unknown' : 'disabled'), streamlinkStateText(state.state)));
      const meta = node('div', null, 'item-meta');
      meta.append(node('div', state.output_name ? '最近输出 ' + state.output_name : '暂无输出记录'));
      if (state.last_error) meta.append(node('div', '最近错误：' + state.last_error, 'item-sub'));
      meta.append(node('div', '最近检查 ' + relativeTime(state.last_checked_at) + ' · 最近完成 ' + relativeTime(state.last_finished_at), 'item-sub'));
      row.append(main, status, meta);
      streamlinkList.append(row);
    });
    if (!slTargets.length) streamlinkList.append(emptyState('暂无 Streamlink 目标', streamlinkData ? '在来源页添加录制目标后显示。' : 'Streamlink 状态当前不可用。'));
    streamlinkPanel.body.append(streamlinkList);
    view.append(streamlinkPanel.root);
  }

  function deliveryEvidenceText(task) {
    const deliveries = task.deliveries || [];
    if (!deliveries.length) return '尚未冻结交付目标';
    const labels = {success:'成功', done:'成功', failed:'失败', pending:'待处理', waiting:'等待依赖', uploading:'交付中', uncertain:'不确定', skipped:'已跳过', unselected:'未选择', unconfigured:'未配置'};
    const counts = {};
    deliveries.forEach(function (delivery) { const label = labels[delivery.status] || delivery.status || '未知'; counts[label] = (counts[label] || 0) + 1; });
    return Object.keys(counts).map(function (label) { return label + ' ' + counts[label]; }).join(' · ');
  }

  function streamlinkStateText(state) {
    const map = {recording:'录制中', idle:'空闲', error:'错误', stopped:'已停止', starting:'启动中'};
    return map[state] || state || '未知';
  }

  function sourceFlowStepper(activeStep) {
    const stepper = node('div', null, 'flow-stepper');
    [
      ['Step 1', '来源身份登记'],
      ['Step 2', '采集 / 录制执行'],
      ['Step 3', '交付规则与模板'],
      ['Step 4', '回执核验与归档']
    ].forEach(function (item, idx) {
      const box = node('div', null, 'flow-step');
      if (idx + 1 === activeStep) box.style.borderColor = 'var(--accent)';
      box.append(node('span', item[0]), node('strong', item[1]));
      stepper.append(box);
    });
    return stepper;
  }

  async function renderSources(view) {
    view.replaceChildren(pageHeader());
    view.append(sourceFlowStepper(1));
    const sources = await api('sources/registry');
    const grid=node('div',null,'card-grid');
    sourcePlatforms.filter(function(p){return p.id!=='targets';}).forEach(function(platform){
      var items=sources.filter(function(s){return s.platform===platform.id && s.state!=='archived';});
      var count=items.length,active=items.filter(function(s){return s.enabled;}).length;
      var liveStatus=count?(active?'configured':'disabled'):'unavailable';
      var last=items.length?relativeTime(items.slice().sort(function(a,b){return new Date(b.updated_at)-new Date(a.updated_at);})[0].updated_at):'—';
      var next='注册表统一管理';
      const card=node('article',null,'entity-card platform-card');
      const head=node('div',null,'entity-card-head');const copy=node('div');
      copy.append(node('h3',platform.name),node('div',platform.description,'sub'));head.append(copy,statusPill(liveStatus));card.append(head);
      const facts=node('div',null,'entity-facts');
      [['监控对象',count],['当前启用',active],['配置 / 应用状态',items.length?'已配置':'未配置'],['更新时间',last]].forEach(function(entry){const fact=node('div',null,'fact');fact.append(node('span',entry[0]),node('strong',entry[1]));facts.append(fact);});
      const actions=node('div',null,'item-actions');
      var primaryAction = '管理 / 编辑';
      actions.append(link(primaryAction,platform.path,'btn primary small'));
      actions.append(link('配置交付','/delivery?platform='+encodeURIComponent(platform.id),'btn secondary small'));
      actions.append(link('人物总表','/people','btn ghost small'));
      card.append(facts,actions);grid.append(card);
    });
    view.append(grid);
    view.append(node('div','所有来源平台均由来源注册表统一管理；凭据、Cookie、Token、路径不会在此显示或提交。','safety-note'));
  }

  function registryFields(platform, source) {
    var form=node('form',null,'form-grid');
    var account=input('text',source&&source.account_id||'', '账号 ID');
    var display=input('text',source&&source.display_name||'', '显示名称（可选）');
    form.append(field('账号 ID',account,'compact'),field('显示名称',display,'compact'));
    function add(label,key,placeholder){var c=input('text',source&&source[key]||'',placeholder);form.append(field(label,c,'span-6'));return c;}
    if(['x','instagram','youtube','tiktok','streamlink'].indexOf(platform)>=0) form._targetURL=add('目标 URL','target_url','https://…');
    if(platform==='tiktok') form._startDate=add('起始日期（YYYYMMDD）','start_date','20260108（可选）');
    if(platform==='showroom') form._roomID=add('房间 key','room_id','room key');
    if(platform==='tiktoklive'){form._roomID=add('房间 ID','room_id','room id');form._statusURL=add('状态 URL','status_url','https://…');form._statusPath=add('状态路径','status_path','/status');}
    if(['x','instagram','youtube'].indexOf(platform)>=0){var preview=button('解析预览',async function(){try{var result=await resolveSourceIdentity(platform,form._targetURL.value.trim());if(result&&result.account_id)account.value=result.account_id;if(result&&result.display_name)display.value=result.display_name;showNotice(form._previewNotice,result&&result.verified?'解析成功（仅预览）':'已规范化（仅预览）',false);}catch(e){showNotice(form._previewNotice,e.message,true);}},'secondary small');form.append(preview);form._previewNotice=node('div',null,'notice');form.append(form._previewNotice);}
    form._account=account;form._display=display;return form;
  }
  async function renderRegistrySource(view, notice, meta, platform) {
    view.replaceChildren(pageHeader([button('新增来源',function(){openEditor();},'primary'),link('配置交付','/delivery?platform='+encodeURIComponent(platform.id),'btn secondary')],meta));
    view.append(sourceFlowStepper(1));
    var all=await api('sources/registry'); var items=all.filter(function(s){return s.platform===platform.id;});
    var list=panel('监控对象','来源注册表是此平台唯一配置入口。','span-12');list.root.id='monitored-objects';
    var searchBox=input('search','','搜索账号或显示名称');
    list.body.append(field('筛选来源',searchBox,'wide'));
    var cards=node('div',null,'item-list');
    function draw(){
      var q=String(searchBox.value||'').trim().toLowerCase();
      cards.replaceChildren();
      items.filter(function(s){
        if(s.state==='archived')return false;
        if(!q)return true;
        return [s.account_id,s.display_name,s.room_id,s.target_url].filter(Boolean).join(' ').toLowerCase().indexOf(q)>=0;
      }).forEach(function(s){
        var row=node('div',null,'item-row registry-source-row');
        var main=node('div',null,'item-main');
        main.append(node('div',s.display_name||s.account_id,'item-title'),node('div',s.account_id+' · rev '+s.revision,'item-sub mono'),node('div',sourceRuntimeControlText(s),'item-sub'));
        row.append(main,statusPill(s.enabled?'configured':'disabled',s.enabled?'配置已启用':'配置已停用'),node('div',formatDate(s.updated_at),'item-meta'));
        var actions=node('div',null,'item-actions');
        actions.append(link('交付规则','/delivery?platform='+encodeURIComponent(platform.id)+'&account='+encodeURIComponent(s.account_id),'btn secondary small'),button('编辑',function(){openEditor(s);},'secondary small'),button(s.enabled?'停用':'启用',function(){toggle(s);},'secondary small'),button('手动应用',function(){apply(s);},'secondary small'));
        var more=node('details',null,'registry-more');more.append(node('summary','更多'));more.append(button('归档',function(){archive(s);},'danger small'));actions.append(more);
        row.append(actions);cards.append(row);
      });
      if(!cards.childNodes.length)cards.append(emptyState('暂无来源','点击“新增来源”添加，或调整搜索条件。'));
    }
    searchBox.addEventListener('input',draw);
    async function refresh(){all=await api('sources/registry');items=all.filter(function(s){return s.platform===platform.id;});draw();}
    async function toggle(s){try{var result=await api('sources/registry/'+encodeURIComponent(s.id)+'/'+(s.enabled?'disable':'enable'),jsonOptions('POST',{}));await refresh();showNotice(notice,'来源配置已保存。'+sourceRuntimeControlText(result)+'。',false);}catch(e){showNotice(notice,e.message,true);}}
    async function archive(s){if(!confirm('确认归档 '+(s.display_name||s.account_id)+'？'))return;try{await api('sources/registry/'+encodeURIComponent(s.id),{method:'DELETE'});await refresh();showNotice(notice,'来源已归档。',false);}catch(e){showNotice(notice,e.message,true);}}
    async function apply(s){try{var result=await api('sources/registry/'+encodeURIComponent(s.id)+'/apply',jsonOptions('POST',{revision:s.revision}));var blockers=(result&&result.blockers)||[];var preconditions=(result&&result.preconditions)||[];var details=blockers.concat(preconditions);showNotice(notice,(details.length?'手动应用计划存在阻塞/前置条件：'+details.join('、')+'；':'')+'未自动执行任何服务。',false);}catch(e){showNotice(notice,(e.status===503?'手动应用不可用：':'')+e.message+'；未自动执行任何服务。',true);}}
    function openEditor(source){var details=node('details',null,'editor');details.open=true;details.append(node('summary',source?'编辑来源':'新增来源'));var form=registryFields(platform.id,source);var enabled=input('checkbox');enabled.checked=source?source.enabled:true;form.append(checkboxField('启用',enabled));form.append(submitButton(source?'保存（需要 revision）':'创建'));details.append(form);form.addEventListener('submit',async function(ev){ev.preventDefault();var payload={platform:platform.id,account_id:form._account.value.trim(),display_name:form._display.value.trim(),enabled:enabled.checked};if(form._targetURL)payload.target_url=form._targetURL.value.trim();if(form._startDate)payload.start_date=form._startDate.value.trim();if(form._roomID)payload.room_id=form._roomID.value.trim();if(form._statusURL)payload.status_url=form._statusURL.value.trim();if(form._statusPath)payload.status_path=form._statusPath.value.trim();if(source)payload.revision=source.revision;try{var saved=await api('sources/registry'+(source?'/'+encodeURIComponent(source.id):''),jsonOptions(source?'PUT':'POST',payload));details.remove();await refresh();showNotice(notice,'来源配置已保存。'+sourceRuntimeControlText(saved)+'。',false);}catch(e){if(e.status===409){await refresh();showNotice(notice,'来源版本已变化，已刷新列表，请重新编辑。',true);}else showNotice(notice,e.message,true);}});list.body.prepend(details);}
    draw();view.append(list.root);
  }

  function sourceConfigurationStatus(option) {
    if(!option)return{label:'来源状态不可用',tone:'warning'};
    if(option.binding_conflict)return{label:'人物归属冲突 · 来源状态待处理',tone:'warning'};
    if(option.source_id){
      if(option.enabled===false||option.registry_state==='disabled'||option.registry_state==='archived')return{label:'已登记 · 配置开关已停用',tone:'disabled'};
      if(option.registry_state==='pending_apply')return{label:'已登记 · 待应用',tone:'pending'};
      if(option.registry_state==='pending_credential')return{label:'已登记 · 待配置凭据',tone:'pending'};
      if(option.registry_state==='applied')return{label:'已登记 · 配置已保存',tone:'configured'};
      return{label:'已登记 · 状态待确认',tone:'warning'};
    }
    if(option.legacy)return{label:option.enabled===false?'People / 旧监控来源已停用':'People / 旧监控来源 · 运行状态待确认',tone:option.enabled===false?'disabled':'warning'};
    return{label:option.enabled===false?'运行时来源已停用':'运行时来源已配置',tone:option.enabled===false?'disabled':'configured'};
  }

  function deliveryRulePresentation(ruleConfigured, destinationsConfigured, availabilityKnown, destinationAvailable) {
    if(!ruleConfigured)return{label:'未配置交付规则',tone:'disabled'};
    if(!destinationsConfigured)return{label:'规则已保存 · 未选择目标',tone:'configured'};
    if(!availabilityKnown)return{label:'规则已配置 · 目标可用性未确认',tone:'warning'};
    if(destinationAvailable)return{label:'规则已配置 · 当前有可用目标',tone:'active'};
    return{label:'规则已配置 · 当前无可用目标',tone:'warning'};
  }

  function collectorDiscoveryLabel(record) {
    const discovery=record&&record.pipeline&&record.pipeline.discovery_state;
    const labels={discovered:'已发现并归档',baseline:'历史基线记录',replay_cached:'历史补发缓存',legacy_history:'旧监控历史记录'};
    return labels[discovery]||'归档记录';
  }

  function collectorCurrentStateSet(data, platformID) {
    const prefix=String(platformID||'').toLowerCase()+':';
    const configured=(data&&data.configured_sources||[]).filter(function(key){return String(key||'').toLowerCase().indexOf(prefix)===0;});
    const stored=(data&&data.states||[]).filter(function(state){return String(state&&state.source_key||'').toLowerCase().indexOf(prefix)===0;});
    const byKey={};stored.forEach(function(state){byKey[String(state.source_key||'').toLowerCase()]=state;});
    const current=configured.map(function(sourceKey){return byKey[String(sourceKey||'').toLowerCase()]||{source_key:sourceKey,consecutive_failures:0};});
    const configuredSet={};configured.forEach(function(sourceKey){configuredSet[String(sourceKey||'').toLowerCase()]=true;});
    const historical=stored.filter(function(state){return !configuredSet[String(state.source_key||'').toLowerCase()];});
    return{configured:configured,states:current,historical_states:historical};
  }

  function sourceRuntimeControlText(source) {
    const runtime=source&&source.runtime;
    if(!runtime||['go_collector_polling','go_collector_room_polling'].indexOf(runtime.scope)<0)return 'Go 轮询生效情况尚未核对';
    const roomScope=runtime.scope==='go_collector_room_polling';
    if(runtime.reason==='enabled'&&runtime.enabled_applied===true&&runtime.polling_enabled===true)return roomScope?'共享 Go 房间后续轮询已启用；实际检查记录按登录来源显示':'Go 后续轮询已启用；采集与交付结果见回执';
    if(runtime.reason==='registry_disabled'&&runtime.enabled_applied===true&&runtime.polling_enabled===false)return roomScope?'共享 Go 房间后续轮询已停用；在途任务继续完成':'Go 后续轮询已停用；在途任务继续完成';
    const reasons={person_disabled:'人物已停用，Go 后续轮询暂停',binding_disabled:'该人物来源绑定已停用，Go 后续轮询暂停',people_configuration_unverified:'人物配置暂不可核实，Go 轮询被阻止',source_binding_conflict:'人物来源绑定冲突，Go 轮询被阻止',startup_polling_disabled:'启动配置暂停了 Go 轮询',legacy_source_requires_migration:'尚待迁移到 Go 原生采集',legacy_owner_conflict:'旧监控仍管理此来源，Go 轮询被阻止',legacy_ownership_unverified:'旧监控归属尚未核实，Go 轮询被阻止',shared_runtime_requires_configuration:'此来源共享采集配置，单独启停尚未生效',configuration_mismatch:'来源配置与 Go 运行配置不一致',requires_configuration:'尚需配置 Go 原生采集',control_not_attached:'Go 运行控制尚未接入',source_not_registered:'来源尚未登记，Go 轮询状态未核实',source_registry_unavailable:'来源登记信息暂不可用'};
    return reasons[runtime.reason]||'Go 轮询生效情况尚未核对';
  }

  function collectorHasSuccessfulCheck(state) {
    const at=Date.parse(state&&state.last_success_at||'');
    return Number.isFinite(at)&&at>0;
  }

  function collectorPipelineText(record) {
    const evidence=record&&record.pipeline;
    if(!evidence)return '已发现内容 · 交付证据未加载';
    const discoveries={discovered:'已发现内容',baseline:'历史基线',replay_cached:'历史补发缓存',legacy_history:'旧监控历史'};
    const downloads={not_required:'纯文字 · 无需下载',not_recorded:'尚无下载完成记录',unavailable:'下载证据正在更新',partial_recorded:'部分媒体有下载记录',recorded:'下载完成已记录',failed:'媒体下载失败'};
    const deliveries={not_submitted:'尚未提交交付',pending_submission:'等待提交任务',baseline:'历史基线 · 不自动发送',replay_cached:'已缓存 · 交付见目标回放记录',accepted_unverified:'旧监控已受理 · 逐目标交付未核实',legacy_history:'旧去重历史 · 交付未复核',legacy_unconfirmed:'旧交付待核对',unrouted:'尚无交付路由',submission_failed:'任务提交失败',replay_failed:'历史回放交付失败',receipt_unavailable:'任务账本暂不可用',receipt_missing:'任务回执缺失 · 待核对',receipt_identity_mismatch:'任务来源不一致 · 待核对',uncertain:'交付结果不确定',failed:'交付失败',partial:'部分交付成功',pending:'交付处理中',required_complete:'必要交付已完成',unconfirmed:'交付尚未确认'};
    const reasons={media_download_failed:'下载未完成',replay_cache_failed:'缓存写入失败',replay_delivery_failed:'回放交付失败',task_submission_failed:'任务提交失败',archive_operation_failed:'归档操作失败',task_receipt_missing:'原任务记录可能已过保留期',task_receipt_identity_mismatch:'回执不能关联到当前内容',delivery_outcome_unconfirmed:'需核对已发送内容',delivery_failed:'仍有失败目标',queue_not_settled:'队列尚未结束',delivery_receipt_incomplete:'缺少完整交付证明'};
    let text=(discoveries[evidence.discovery_state]||'归档记录')+' · '+(downloads[evidence.download_state]||'下载证据未知')+' · '+(deliveries[evidence.delivery_state]||'交付证据未知');
    if(Number(evidence.media_count)>0)text+=' · 媒体下载记录 '+Number(evidence.downloaded_media_count||0)+'/'+Number(evidence.media_count);
    if(reasons[evidence.reason_code])text+=' · '+reasons[evidence.reason_code];
    return text;
  }

  async function renderCollectorEvidenceSummary(view, platform) {
    const section=panel('Go 采集与交付证据','检查、发现、下载与交付分别读取运行状态、归档和任务回执；下载记录不代表文件仍在本地。','span-12');section.root.id='recent-records';
    const data=liveCollectorOverview||await optionalAPI('collectors/overview',null);
    if(!data){section.body.append(emptyState('Go 采集证据暂不可用','无法读取运行快照；此状态不代表采集或交付成功。'));view.append(section.root);return;}
    const prefix=platform.id+':';
    const configured=(data.configured_sources||[]).filter(function(key){return String(key).toLowerCase().indexOf(prefix)===0;});
    const states=(data.states||[]).filter(function(state){return configured.indexOf(state.source_key)>=0;});
    const successes=states.filter(collectorHasSuccessfulCheck).length;
    const errors=states.filter(function(state){return Boolean(state.last_error);}).length;
    const facts=node('div',null,'entity-facts');
    [['Go 已配置来源',configured.length],['有成功检查记录',successes],['最近检查失败',errors]].forEach(function(entry){const fact=node('div',null,'fact');fact.append(node('span',entry[0]),node('strong',String(entry[1])));facts.append(fact);});
    section.body.append(facts);
    const records=(data.archive||[]).filter(function(record){return record.source&&String(record.source.platform).toLowerCase()===platform.id;});
    const list=node('div',null,'item-list');
    records.slice().reverse().forEach(function(record){const row=node('div',null,'item-row');const main=node('div',null,'item-main');main.append(node('div',record.source.content_id||record.external_key,'item-title'),node('div',collectorPipelineText(record),'item-sub'));row.append(main,node('div',relativeTime(record.updated_at),'item-meta'));list.append(row);});
    if(!records.length)list.append(emptyState(configured.length?'尚无 Go 内容记录':'尚未配置 Go 原生采集','旧监控的配置与日志不能替代 Go 采集和交付回执。'));
    section.body.append(list);view.append(section.root);
  }

  async function renderNativeCollectorSource(view, notice, meta, platform) {
    const data=liveCollectorOverview || await optionalAPI('collectors/overview',{configured_sources:[],paused_sources:[],states:[],archive:[],by_platform:{},by_archive_state:{},replay_format:{}});
    const currentState=collectorCurrentStateSet(data,platform.id);
    const configured=currentState.configured;
    const states=currentState.states;
    const historicalStates=currentState.historical_states;
	const pausedSources=(data.paused_sources||[]);
    let archive=(data.archive||[]).filter(function(record){return record.source&&String(record.source.platform||'').toLowerCase()===platform.id;});
    view.replaceChildren(pageHeader([],meta),sourceTabBar());
    const stats=node('div',null,'stats');stats.id='platform-overview';
    const failureCount=states.reduce(function(sum,state){return sum+(state.consecutive_failures||0);},0);
    const pendingCount=archive.filter(function(record){return record.status==='task_pending';}).length;
    stats.append(statCard('当前来源数量',states.length,'仅统计当前 Go Collector Runtime',states.length?'success':'warning'),statCard('持久化归档',archive.length,'可能包含已停用来源的历史记录；实时摘要最多 100 条',archive.length?'configured':''),statCard('当前连续失败',failureCount,'只统计当前 Runtime SourceKey',failureCount?'warning':'success'),statCard('待提交归档',pendingCount,'Archive task_pending；最终队列状态以任务台账为准',pendingCount?'live':'success'));
    view.append(stats);

    const statePanel=panel('监控对象','成员摘要由 Collector 动态发现，本页只读。每个已配置来源都有独立 SourceKey、游标、限速和退避；本页不会显示凭据、签名 URL 或绝对路径。','span-12');statePanel.root.id='monitored-objects';
    const stateList=node('div',null,'item-list');
    states.forEach(function(state){
      const sourceKey=state.source_key||'';const accountID=sourceKey.indexOf(':')>=0?sourceKey.slice(sourceKey.indexOf(':')+1):sourceKey;
	  const paused=pausedSources.indexOf(sourceKey)>=0;
      const row=node('div',null,'item-row');const main=node('div',null,'item-main');
      main.append(node('div',accountID||'未知来源','item-title'),node('div',sourceKey,'item-sub mono'));
      const hasSuccess=collectorHasSuccessfulCheck(state);
      const status=node('div');status.append(statusPill(paused?'disabled':state.last_error?'warning':hasSuccess?'success':'configured',paused?'定时查询已暂停':state.last_error?'最近扫描失败':hasSuccess?'最近检查成功':'已配置 · 尚无成功检查记录'));
      const metaBox=node('div',paused?'定时查询已暂停；可手动历史补发':hasSuccess?'最近成功检查 '+relativeTime(state.last_success_at)+' · 下次 '+formatDate(state.next_allowed_at):'尚无成功检查记录；游标或配置存在不代表执行成功','item-meta');
      const actions=node('div',null,'item-actions');
      const runNow=button('立即检查',async function(){
        runNow.disabled=true;
        try{
          const result=await api('collectors/run',jsonOptions('POST',{source_key:sourceKey}));
          showNotice(notice,result.baseline?'检查完成：已建立基线':result.handled?'检查完成：处理 '+result.handled+' 条':result.skipped?'检查完成：跳过 '+result.skipped+' 条':'检查完成',false);
          liveCollectorOverview=await optionalAPI('collectors/overview',data);
          await renderNativeCollectorSource(view,notice,meta,platform);
        }catch(error){showNotice(notice,error.message,true);}
        finally{runNow.disabled=false;}
      },'primary small');
	  if(paused){runNow.disabled=true;runNow.title='此来源暂停定时查询；请使用下方历史补发。';runNow.textContent='定时查询已暂停';}
      actions.append(runNow,link('配置交付','/delivery?platform='+encodeURIComponent(platform.id)+'&account='+encodeURIComponent(accountID),'btn secondary small'));
      row.append(main,status,metaBox,actions);stateList.append(row);
    });
    if(!states.length)stateList.append(emptyState('当前 Runtime 暂无已配置来源','该平台的来源由启动配置 collector_sources 管理；持久化历史状态不会在这里冒充当前来源。'));
    statePanel.body.append(stateList);
    if(historicalStates.length)statePanel.body.append(node('div','另有 '+historicalStates.length+' 个持久化历史 SourceKey 状态未出现在当前 Runtime 配置中；这些记录只作为历史证据，不表示采集器当前正在运行或仍已配置。','safety-note'));
    view.append(statePanel.root);

    if(['melink','joylink'].indexOf(platform.id)>=0){
      const linkName=platform.name;
      const replayFormat=data.replay_format||{header_template:'#{{room_name_without_spaces}}\n{{published_at_jst}}',text_template:'#{{room_name_without_spaces}}\n{{published_at_jst}}\n{{original_text}}',media_mode:'preview_media',preview:'#示例成员10\n2026-06-19 23:21:37 JST'};
      const formatPanel=panel('补发格式','当前补发使用固定安全模板；房间名中的空格会被移除，图片和视频使用 Telegram 媒体发送。','span-12');
      const formatFacts=node('div',null,'entity-facts');
      [['标题模板',replayFormat.header_template],['正文模板',replayFormat.text_template],['媒体模式',replayFormat.media_mode==='preview_media'?'图片/视频可预览':replayFormat.media_mode]].forEach(function(entry){const fact=node('div',null,'fact');fact.append(node('span',entry[0]),node('strong',entry[1]||'—'));formatFacts.append(fact);});
      formatPanel.body.append(node('div','示例预览','item-sub'),node('pre',replayFormat.preview||'#示例成员10\n2026-06-19 23:21:37 JST','code-block'),formatFacts);view.append(formatPanel.root);
      const replayPanel=panel('一次性历史补发','选择已验证的 Telegram 频道后，服务端会从最早消息开始严格串行补发。每条文字和媒体均成功才记入该频道的持久化账本；同一频道之后只发新消息，换频道可独立补发。','span-12');
      const replayList=node('div',null,'item-list');replayPanel.body.append(replayList);view.append(replayPanel.root);
      const targets=(await optionalAPI('accounts/targets',[])).filter(function(target){return target&&target.enabled&&target.verification==='verified';});
      const rooms={};(data.replay_cache||[]).forEach(function(item){if(item&&String(item.platform||'').toLowerCase()===platform.id&&Number(item.count||0)>0){const room=String(item.room_id||'').trim();if(room)rooms[room]={count:Number(item.count||0),missing_published:Number(item.missing_published||0)};}});
      const knownRooms=Object.keys(rooms).sort();
      function replayView(sourceKey,room,targetID){if(!targetID)return '请选择 Telegram 目标频道';const match=(data.replays||[]).filter(function(item){return item.source_key===sourceKey&&String(item.room_id)===room&&item.target_id===targetID;})[0];if(!match)return '未开始';if(match.status==='completed')return '已完成 '+(match.completed||0)+' 条';if(match.status==='reading_history')return '正在读取 VPS 缓存，尚未发送';if(match.status==='queued')return '补发已排队，等待开始';if(match.status==='running')return '正在补发 '+(match.completed||0)+' 条';if(match.status==='attention')return '需人工确认（上次发送结果不确定）';return '可继续：已完成 '+(match.completed||0)+' 条';}
      function replayTargetFor(sourceKey,room){const matches=(data.replays||[]).filter(function(item){return item.source_key===sourceKey&&String(item.room_id)===room&&item.target_id;});return matches.length===1?matches[0].target_id:'';}
      function redrawReplay(){replayList.replaceChildren();states.forEach(function(state){const sourceKey=state.source_key||'';knownRooms.forEach(function(room){const roomInfo=rooms[room]||{count:0,missing_published:0};const needsTimestampRefresh=roomInfo.missing_published>0;const row=node('div',null,'item-row');const main=node('div',null,'item-main');const guidance=needsTimestampRefresh?'有 '+roomInfo.missing_published+' 条缓存记录缺少原始发布时间，请先同步；不会发送 Telegram。':targets.length?'选择目标频道后，点击“首次 / 继续补发”才会开始；只读取 VPS 缓存，不会访问 '+linkName+'。':'请先在交付页添加并验证 Telegram 频道';main.append(node('div',linkName+' 房间 '+room,'item-title'),node('div',guidance,'item-sub'));const targetSelect=node('select');const placeholder=node('option','请选择 Telegram 目标频道');placeholder.value='';placeholder.disabled=true;targetSelect.append(placeholder);targets.forEach(function(target){const option=node('option',target.display_name||'Telegram 频道');option.value=target.id;targetSelect.append(option);});targetSelect.value=replayTargetFor(sourceKey,room);const status=node('div',targets.length?replayView(sourceKey,room,targetSelect.value):'暂无可用频道','item-meta');const actions=node('div',null,'item-actions');const refresh=button('同步原始发布时间',async function(){if(!needsTimestampRefresh)return;if(!confirm('将从 '+linkName+' 原始历史读取房间 '+room+' 的发送时间，只更新缓存时间，不会发送 Telegram。确认继续？'))return;refresh.disabled=true;try{const result=await api('collectors/replay/refresh-timestamps',jsonOptions('POST',{source_key:sourceKey,room_id:room,confirm:true}));showNotice(notice,result.missing_published?'仍有 '+result.missing_published+' 条记录缺少原始发布时间，请检查来源历史。':'已同步 '+result.updated+' 条原始发布时间；现在可以补发。',Boolean(result.missing_published));liveCollectorOverview=await optionalAPI('collectors/overview',data);await renderNativeCollectorSource(view,notice,meta,platform);}catch(error){showNotice(notice,error.message,true);}finally{refresh.disabled=false;}},'secondary small');refresh.disabled=!needsTimestampRefresh;const start=button('首次 / 继续补发',async function(){if(!targetSelect.value||needsTimestampRefresh)return;if(!confirm('确认从 VPS 缓存完整补发 '+linkName+' 历史？该频道会按原始时间顺序逐条发送。'))return;start.disabled=true;try{await api('collectors/replay',jsonOptions('POST',{source_key:sourceKey,room_id:room,target_id:targetSelect.value,confirm:true}));showNotice(notice,'缓存补发已开始；页面会显示服务端进度。',false);liveCollectorOverview=await optionalAPI('collectors/overview',data);await renderNativeCollectorSource(view,notice,meta,platform);}catch(error){showNotice(notice,error.message,true);}finally{start.disabled=!targetSelect.value||needsTimestampRefresh;}},'primary small');const reset=button('重新完整补发',async function(){if(!targetSelect.value||needsTimestampRefresh)return;if(!confirm('这会清除该频道当前的历史投递记录，并再次从最早缓存消息发送。确认继续？'))return;if(!confirm('最后确认：允许对这个频道重新完整补发吗？'))return;reset.disabled=true;try{await api('collectors/replay',jsonOptions('POST',{source_key:sourceKey,room_id:room,target_id:targetSelect.value,confirm:true,reset:true,reset_confirmed:true}));showNotice(notice,'已确认重新完整补发。',false);liveCollectorOverview=await optionalAPI('collectors/overview',data);await renderNativeCollectorSource(view,notice,meta,platform);}catch(error){showNotice(notice,error.message,true);}finally{reset.disabled=!targetSelect.value||needsTimestampRefresh;}},'danger small');function refreshReplayControls(){status.textContent=needsTimestampRefresh?'请先同步原始发布时间':replayView(sourceKey,room,targetSelect.value);start.disabled=!targetSelect.value||needsTimestampRefresh;reset.disabled=!targetSelect.value||needsTimestampRefresh;}targetSelect.addEventListener('change',refreshReplayControls);refreshReplayControls();actions.append(targetSelect,refresh,start,reset);row.append(main,status,actions);replayList.append(row);});});if(!states.length||!knownRooms.length)replayList.append(emptyState('尚未导入可补发缓存','请先同步本机 '+linkName+' 缓存到 VPS；检测和发送互不触发。'));}
      redrawReplay();
    }

    const memberPanel=panel('动态成员摘要','只读汇总 Collector 归档中已经发现的成员/房间账号；这里只展示公开身份，不提供成员配置写入。','span-12');
    const memberList=node('div',null,'item-list');memberPanel.body.append(memberList);view.append(memberPanel.root);
    function drawMembers(){
      const members={};
      archive.forEach(function(record){const account=String(record&&record.source&&record.source.account||'').trim();if(!account)return;const current=members[account]||{account:account,count:0,updated_at:''};current.count++;if(!current.updated_at||String(record.updated_at||'')>String(current.updated_at))current.updated_at=record.updated_at;members[account]=current;});
      memberList.replaceChildren();Object.keys(members).sort().forEach(function(account){const item=members[account];const row=node('div',null,'item-row');const main=node('div',null,'item-main');main.append(node('div',item.account,'item-title'),node('div','由归档动态发现 · '+item.count+' 条记录','item-sub'));row.append(main,statusPill('configured','只读'),node('div',formatDate(item.updated_at),'item-meta'));memberList.append(row);});
      if(!memberList.childNodes.length)memberList.append(emptyState('尚未发现动态成员','Collector 产生归档记录后，会按 source.account 在这里汇总。'));
    }
    drawMembers();

    if(platform.id==='joylink'){
      const joyGuide=panel('账号配置前置条件','JOY LINK 账号必须先由服务器启动配置完成；WebUI 不读取、不显示也不修改登录凭据。','span-12');
      const joyFacts=node('div',null,'entity-facts');
      [['安全模式','只读展示脱敏状态，不写账号或设备信息'],['当前 Runtime',states.length?'已配置 '+states.length+' 个 SourceKey':'当前未配置该平台 SourceKey'],['验证路径','配置完成后在监控对象中点击“立即检查”']].forEach(function(entry){const fact=node('div',null,'fact');fact.append(node('span',entry[0]),node('strong',entry[1]));joyFacts.append(fact);});
      joyGuide.body.append(joyFacts,node('div','“立即检查”只触发已有 SourceKey 的一次 Collector 检查，不会创建或修改账号配置。','safety-note'));view.append(joyGuide.root);
    }

    const detection=panel('检测设置','这里只展示真实运行状态。Collector 来源身份、服务地址、凭据和请求参数仍由启动配置管理，避免 WebUI 成为第二套配置权威。','span-12');detection.root.id='detection-settings';
    const detectionFacts=node('div',null,'entity-facts');
    detectionFacts.append(
      (function(){const f=node('div',null,'fact');f.append(node('span','配置来源'),node('strong','collector_sources（只读）'));return f;}()),
      (function(){const f=node('div',null,'fact');f.append(node('span','手动执行'),node('strong','支持单 SourceKey 立即检查'));return f;}()),
      (function(){const f=node('div',null,'fact');f.append(node('span','状态隔离'),node('strong','每个 SourceKey 独立游标 / 退避'));return f;}()),
      (function(){const f=node('div',null,'fact');f.append(node('span','凭据'),node('strong','不在 WebUI 读取或回显'));return f;}())
    );
    detection.body.append(detectionFacts);view.append(detection.root);

    const delivery=panel('交付配置','Go 的统一 DeliveryRule 已支持该来源平台；只为当前已经配置存在的 SourceKey 建立规则，不在这里新增 Collector。','span-12');delivery.root.id='delivery-settings';
    const deliveryActions=node('div',null,'item-actions');
    states.forEach(function(state){const sourceKey=state.source_key||'';const accountID=sourceKey.indexOf(':')>=0?sourceKey.slice(sourceKey.indexOf(':')+1):sourceKey;deliveryActions.append(link('配置 '+accountID,'/delivery?platform='+encodeURIComponent(platform.id)+'&account='+encodeURIComponent(accountID),'btn secondary small'));});
    if(!states.length)delivery.body.append(emptyState('暂无可配置来源','Collector Runtime 中没有该平台的已配置 SourceKey。'));else delivery.body.append(deliveryActions);
    view.append(delivery.root);

    const archivePanel=panel('最近记录','归档成功与投递成功是两个独立状态。实时摘要只传最近记录；需要时可从已有 Collector Archive API 拉取该平台最近 500 条。','span-12');archivePanel.root.id='recent-records';
    const archiveActions=node('div',null,'toolbar');const loadArchive=button('拉取最近 500 条',async function(){loadArchive.disabled=true;try{archive=await api('collectors/archive?platform='+encodeURIComponent(platform.id)+'&limit=500')||[];drawArchive();drawMembers();showNotice(notice,'已拉取 '+archive.length+' 条 '+platform.name+' 归档记录',false);}catch(error){showNotice(notice,error.message,true);}finally{loadArchive.disabled=false;}},'secondary small');archiveActions.append(loadArchive);archivePanel.body.append(archiveActions);
    const archiveList=node('div',null,'item-list');
    function drawArchive(){archiveList.replaceChildren();archive.slice().reverse().slice(0,500).forEach(function(record){const row=node('div',null,'item-row');const main=node('div',null,'item-main');main.append(node('div',(record.source&&record.source.content_id)||record.external_key,'item-title'),node('div',(record.text||'无正文').slice(0,140),'item-sub'),node('div',collectorPipelineText(record),'item-sub'));row.append(main,statusPill(record.status,record.status),node('div',relativeTime(record.updated_at),'item-meta'));archiveList.append(row);});if(!archive.length)archiveList.append(emptyState('暂无归档','来源发现内容后会先写入归档，再进入任务台账。'));}
    drawArchive();archivePanel.body.append(archiveList);view.append(archivePanel.root);
  }

  async function renderSource(view, notice) {
    const platform=sourceDefinition(sourcePlatform);
    if(!platform){view.replaceChildren(pageHeader());view.append(emptyState('未知来源平台','该平台不在当前来源注册表中。'));return;}
    const meta={eyebrow:'Source platform',title:platform.name,description:platform.objectLabel+'监控、检测设置、交付配置和最近记录。'};
    if(platform.id==='showroom'){await renderShowroom(view,notice,meta,platform);return;}
    if(['x','instagram','youtube'].indexOf(platform.id)>=0){await renderIdentitySource(view,notice,meta,platform);return;}
    if(platform.id==='streamlink'){await renderStreamlinkSource(view,notice,meta,platform);return;}
    if(platform.id==='targets'){await renderTargetsSource(view,notice,meta,platform);return;}
    if(platform.id==='tiktok'){await renderTikTokSource(view,notice,meta,platform);return;}
    if(['melink','joylink','tiktoklive'].indexOf(platform.id)>=0){await renderNativeCollectorSource(view,notice,meta,platform);return;}
    view.replaceChildren(pageHeader([],meta),sourceTabBar());view.append(emptyState('来源页面不可用','该平台没有可用的专用管理页面。'));
  }

  async function renderTikTokSource(view, notice, meta, platform) {
    await renderNativeCollectorSource(view, notice, meta, platform);
    const regPanel = panel('TikTok 来源登记（账号与起始日期）', '登记账号 ID、主页 URL 与 start_date（YYYYMMDD）；保存后可在交付规则绑定人物与目标。', 'span-12');
    const regForm = node('form', null, 'form-grid');
    const regAccount = input('text', '', '例如 demo_creator_1');
    const regDisplay = input('text', '', '显示名称（可选）');
    const regURL = input('url', '', 'https://www.tiktok.com/@...');
    const regStart = input('text', '', '20260108（可选 YYYYMMDD）');
    const regEnabled = input('checkbox'); regEnabled.checked = true;
    regForm.append(field('账号 ID', regAccount, 'compact'), field('显示名称', regDisplay, 'compact'), field('主页 URL', regURL, 'span-6'), field('起始日期', regStart, 'compact'), checkboxField('启用', regEnabled), submitButton('保存 TikTok 来源'));
    const regList = node('div', null, 'item-list');
    async function loadRegistry() {
      const all = await optionalAPI('sources/registry', []);
      const items = (all || []).filter(function (s) { return s.platform === 'tiktok' && s.state !== 'archived'; });
      regList.replaceChildren();
      items.forEach(function (s) {
        const row = node('div', null, 'item-row');
        const main = node('div', null, 'item-main');
        main.append(node('div', s.display_name || s.account_id, 'item-title'), node('div', s.account_id + (s.start_date ? ' · start_date=' + s.start_date : '') + ' · rev ' + s.revision, 'item-sub mono'));
        row.append(main, statusPill(s.enabled ? 'configured' : 'disabled', s.enabled ? '已启用' : '已停用'), link('配置交付', '/delivery?platform=tiktok&account=' + encodeURIComponent(s.account_id), 'btn secondary small'));
        regList.append(row);
      });
      if (!items.length) regList.append(emptyState('暂无已登记 TikTok 来源', '使用上方表单添加来源账号与起始日期。'));
    }
    regForm.addEventListener('submit', async function (ev) {
      ev.preventDefault();
      try {
        await api('sources/registry', jsonOptions('POST', { platform: 'tiktok', account_id: regAccount.value.trim(), display_name: regDisplay.value.trim(), target_url: regURL.value.trim(), start_date: regStart.value.trim(), enabled: regEnabled.checked }));
        regAccount.value = ''; regDisplay.value = ''; regURL.value = ''; regStart.value = '';
        await loadRegistry();
        showNotice(notice, 'TikTok 来源已保存。', false);
      } catch (e) { showNotice(notice, e.message, true); }
    });
    regPanel.body.append(regForm, regList);
    view.append(regPanel.root);
    await loadRegistry();
  }

  async function renderStreamlinkSource(view, notice, meta, platform) {
    view.replaceChildren(pageHeader([],meta),sourceTabBar());
    var data=await optionalAPI('sources/streamlink',{enabled:false,poll_interval_seconds:15,max_concurrent:3,targets:[],status:{targets:{}}});
    var editing='';
    var stats=node('div',null,'stats');stats.id='platform-overview';
    var statuses=data.status&&data.status.targets||{};
    function drawStats(){statuses=data.status&&data.status.targets||{};var active=(data.targets||[]).filter(function(target){var state=statuses[target.id]&&statuses[target.id].state||'';return state==='waiting_or_recording';}).length;stats.replaceChildren(statCard('录制目标',(data.targets||[]).length,'Streamlink URL','success'),statCard('等待 / 录制中',active,'真实 recorder 进程',active?'live':'success'),statCard('全局状态',data.enabled?'已启用':'已停用','配置重启后保持',data.enabled?'success':'warning'),statCard('并发上限',data.max_concurrent||3,'同时运行的 Streamlink 进程','success'));}
    drawStats();view.append(stats);

    var targetsPanel=panel('通用录制目标','支持 Streamlink 内置插件的网站以及直接 HLS/DASH 地址。不是所有网站都能录制；受 DRM 保护的流不会绕过。','span-12');targetsPanel.root.id='monitored-objects';
    var editor=node('details',null,'editor');var editorSummary=node('summary','添加 Streamlink 录制目标');editor.append(editorSummary);
    var form=node('form',null,'form-grid');
    var targetID=input('text','','自动生成');targetID.readOnly=true;
    var displayName=input('text','','例如 示例丙 NicoNico 直播');
    var streamURL=input('url','','https://live.nicovideo.jp/watch/lv...');
    var quality=select([{value:'best',label:'最佳画质（推荐）'},{value:'1080p',label:'1080p'},{value:'720p',label:'720p'},{value:'480p',label:'480p'},{value:'worst',label:'最低画质'},{value:'__custom__',label:'自定义画质…'}],'best');
    var qualityCustom=input('text','','例如 1080p60,best');var qualityCustomField=field('自定义画质',qualityCustom,'wide');qualityCustomField.hidden=true;
    var authProfile=input('text','','可选：服务器已安装的凭据配置名');
    var timeshiftPreset=select([{value:'',label:'从头开始'},{value:'30m',label:'从 30 分钟后开始'},{value:'1h',label:'从 1 小时后开始'},{value:'1h30m',label:'从 1 小时 30 分钟后开始'},{value:'__custom__',label:'自定义偏移…'}],'');
    var timeshiftOffset=input('text','','例如 01:30:00');var timeshiftCustomField=field('自定义 Timeshift 偏移',timeshiftOffset,'wide');timeshiftCustomField.hidden=true;
    var retryStreams=select([{value:'5',label:'5 秒'},{value:'10',label:'10 秒'},{value:'15',label:'15 秒（推荐）'},{value:'30',label:'30 秒'},{value:'60',label:'60 秒'}],'15');
    var retryOpen=select([{value:'3',label:'3 次'},{value:'5',label:'5 次（推荐）'},{value:'10',label:'10 次'},{value:'20',label:'20 次'}],'5');
    var enabled=input('checkbox');enabled.checked=true;
    var recordOnce=input('checkbox');
    var remux=input('checkbox');remux.checked=true;
    var removeAfter=input('checkbox');removeAfter.checked=true;
    var advancedTarget=node('details',null,'showroom-room-details');advancedTarget.append(node('summary','高级录制设置'));var advancedTargetBody=node('div',null,'form-grid');advancedTargetBody.append(field('稳定目标 ID',targetID,'wide'),field('凭据配置名',authProfile,'wide'),field('NicoNico Timeshift 起始偏移',timeshiftPreset,'wide'),timeshiftCustomField,field('未开播重试',retryStreams,'compact'),field('打开失败重试',retryOpen,'compact'));advancedTarget.append(advancedTargetBody);
    form.append(field('显示名称',displayName,'wide'),field('直播或频道 URL',streamURL,'full'),field('画质',quality,'wide'),qualityCustomField,checkboxField('启用目标',enabled),checkboxField('只录制一次',recordOnce),checkboxField('完成后无损封装 MP4',remux),checkboxField('全部交付成功后删除本地文件',removeAfter),advancedTarget);
    var actions=node('div',null,'field full toolbar');var cancel=button('取消编辑',function(){reset();},'secondary');cancel.hidden=true;actions.append(cancel,submitButton('保存录制目标'));form.append(actions);
    var content=node('div',null,'editor-content');content.append(node('div','稳定目标 ID 根据规范化 URL 自动生成，用户无需填写。Streamlink 录制任务当前只读取本目标的凭据配置。NicoNico 等一次性 lv 链接建议勾选“只录制一次”。自动删除只在 GotoBot 返回完整成功回执且源文件身份未变化后执行；失败会记录原因并重试。','safety-note'),form);editor.append(content);targetsPanel.body.append(editor);
    var cards=node('div',null,'card-grid');cards.style.marginTop='14px';targetsPanel.body.append(cards);view.append(targetsPanel.root);

    function normalizeStreamlinkURL(raw){var parsed=new URL(String(raw||'').trim());if(parsed.protocol!=='http:'&&parsed.protocol!=='https:')throw new Error('直播或频道 URL 必须使用 http 或 https');parsed.protocol=parsed.protocol.toLowerCase();parsed.hostname=parsed.hostname.toLowerCase();parsed.username='';parsed.password='';parsed.hash='';if((parsed.protocol==='http:'&&parsed.port==='80')||(parsed.protocol==='https:'&&parsed.port==='443'))parsed.port='';var query=[];parsed.searchParams.forEach(function(value,key){query.push([key,value]);});query.sort(function(a,b){var left=a[0]===b[0]?a[1]:a[0],right=a[0]===b[0]?b[1]:b[0];return left<right?-1:left>right?1:0;});parsed.search='';query.forEach(function(entry){parsed.searchParams.append(entry[0],entry[1]);});return parsed.toString();}
    function stableURLHash(value){var hash=14695981039346656037n;for(var i=0;i<value.length;i++){hash^=BigInt(value.charCodeAt(i));hash=BigInt.asUintN(64,hash*1099511628211n);}return('0000000000000'+hash.toString(36)).slice(-13);}
    function safeStreamURL(raw){try{var parsed=new URL(raw);parsed.search='';parsed.hash='';return parsed.toString();}catch(error){return raw||'';}}
    function targetSlug(){var normalized=normalizeStreamlinkURL(streamURL.value);var parsed=new URL(normalized);var value=(parsed.hostname+'-'+parsed.pathname).toLowerCase().replace(/[^a-z0-9]+/g,'-').replace(/^-+|-+$/g,'').slice(0,46);return(value||'stream')+'-'+stableURLHash(normalized);}
    function actualQuality(){return quality.value==='__custom__'?qualityCustom.value.trim():quality.value;}
    function actualTimeshift(){return timeshiftPreset.value==='__custom__'?timeshiftOffset.value.trim():timeshiftPreset.value;}
    function setQuality(value){var known=['best','1080p','720p','480p','worst'];if(known.indexOf(value)>=0){quality.value=value;qualityCustom.value='';qualityCustomField.hidden=true;}else{quality.value='__custom__';qualityCustom.value=value||'';qualityCustomField.hidden=false;}}
    function setTimeshift(value){var known=['','30m','1h','1h30m'];if(known.indexOf(value)>=0){timeshiftPreset.value=value;timeshiftOffset.value='';timeshiftCustomField.hidden=true;}else{timeshiftPreset.value='__custom__';timeshiftOffset.value=value||'';timeshiftCustomField.hidden=false;}}
    quality.addEventListener('change',function(){qualityCustomField.hidden=quality.value!=='__custom__';if(!qualityCustomField.hidden)qualityCustom.focus();});timeshiftPreset.addEventListener('change',function(){timeshiftCustomField.hidden=timeshiftPreset.value!=='__custom__';if(!timeshiftCustomField.hidden)timeshiftOffset.focus();});
    function reset(){editing='';editorSummary.textContent='添加 Streamlink 录制目标';targetID.value='';displayName.value='';streamURL.value='';streamURL.readOnly=false;setQuality('best');authProfile.value='';setTimeshift('');retryStreams.value='15';retryOpen.value='5';enabled.checked=true;recordOnce.checked=false;remux.checked=true;removeAfter.checked=true;advancedTarget.open=false;cancel.hidden=true;editor.open=false;}
    function edit(target){editing=target.id;editorSummary.textContent='编辑：'+target.display_name;targetID.value=target.id;displayName.value=target.display_name||'';streamURL.value=target.url||'';streamURL.readOnly=true;setQuality(target.quality||'best');authProfile.value=target.auth_profile||'';setTimeshift(target.niconico_timeshift_offset||'');retryStreams.value=String(target.retry_streams_seconds||15);retryOpen.value=String(target.retry_open_attempts||target.retry_open_seconds||5);enabled.checked=target.enabled!==false;recordOnce.checked=!!target.record_once;remux.checked=target.remux_to_mp4!==false;removeAfter.checked=target.delete_after_delivery!==false;cancel.hidden=false;editor.open=true;editor.scrollIntoView({behavior:'smooth',block:'start'});}
    function draw(){cards.replaceChildren();statuses=data.status&&data.status.targets||{};(data.targets||[]).forEach(function(target){var status=statuses[target.id]||{};var card=node('article',null,'entity-card');var head=node('div',null,'entity-card-head');var copy=node('div');copy.append(node('h3',target.display_name||target.id),node('div',target.id+' · '+(target.quality||'best'),'sub mono'));head.append(copy,statusPill(status.state||(!target.enabled?'disabled':'configured'),status.state||(!target.enabled?'已停用':'等待运行')));card.append(head);var facts=node('div',null,'entity-facts');[['URL',safeStreamURL(target.url)],['录制模式',target.record_once?'一次性':'持续监控'],['输出',target.remux_to_mp4?'MP4（失败时保留 TS）':'TS'],['凭据配置',target.auth_profile||'无'],['Timeshift 偏移',target.niconico_timeshift_offset||'从头开始'],['进程',status.pid||'—'],['最近完成',formatDate(status.last_finished_at)],['媒体清理状态',status.cleanup_state||status.source_disposition||'未报告'],['实际清理时间',formatDate(status.cleanup_at)],['下次清理重试',formatDate(status.next_cleanup_at)],['清理尝试',status.cleanup_attempts||0],['保留原因',status.retained_reason||status.last_error||'无'],['最近错误',status.last_error||'无']].forEach(function(entry){var fact=node('div',null,'fact');fact.append(node('span',entry[0]),node('strong',entry[1]));facts.append(fact);});card.append(facts);var row=node('div',null,'item-actions');row.append(button('编辑',function(){edit(target);},'secondary small'),button('检测支持',async function(){try{var result=await api('sources/streamlink/targets/'+encodeURIComponent(target.id)+'/probe',jsonOptions('POST',{}));showNotice(notice,(result.handled?'可处理：':'未匹配：')+(result.message||''),!result.handled);}catch(error){showNotice(notice,error.message,true);}},'secondary small'),link('配置交付','/delivery?platform=streamlink&account='+encodeURIComponent(target.id),'btn secondary small'),button('删除',async function(){if(!confirm('删除录制目标 '+(target.display_name||target.id)+'？'))return;try{await api('sources/streamlink/targets/'+encodeURIComponent(target.id),{method:'DELETE'});showNotice(notice,'录制目标已删除。',false);await reload();}catch(error){showNotice(notice,error.message,true);}},'danger small'));card.append(row);cards.append(card);});if(!(data.targets||[]).length)cards.append(emptyState('暂无 Streamlink 目标','添加 URL 后，录制器会等待开播并将完成文件送入统一交付规则。'));}
    async function reload(){data=await api('sources/streamlink');drawStats();draw();}
    draw();
    form.addEventListener('submit',async function(event){
      event.preventDefault();
      if(!streamURL.value.trim()){showNotice(notice,'请填写直播或频道 URL',true);return;}
      var normalized;try{normalized=normalizeStreamlinkURL(streamURL.value);}catch(error){showNotice(notice,error.message,true);return;}
      var duplicate=(data.targets||[]).find(function(target){if(editing&&target.id===editing)return false;try{return normalizeStreamlinkURL(target.url)===normalized;}catch(error){return false;}});
      if(duplicate){edit(duplicate);showNotice(notice,'该规范化 URL 已有录制目标，已进入现有目标编辑，未创建重复项。',true);return;}
      var id=targetID.value.trim()||targetSlug();var title=displayName.value.trim()||id;var selectedQuality=actualQuality()||'best';
      if(quality.value==='__custom__'&&!qualityCustom.value.trim()){showNotice(notice,'请填写自定义画质',true);return;}
      var payload={id:id,display_name:title,url:normalized,quality:selectedQuality,auth_profile:authProfile.value.trim(),niconico_timeshift_offset:actualTimeshift(),retry_streams_seconds:Number(retryStreams.value),retry_open_attempts:Number(retryOpen.value),enabled:enabled.checked,record_once:recordOnce.checked,remux_to_mp4:remux.checked,delete_after_delivery:removeAfter.checked};
      try{
        var path='sources/streamlink/targets'+(editing?'/'+encodeURIComponent(editing):'');var saved=await api(path,jsonOptions(editing?'PUT':'POST',payload));var registryError=null;
        try{await ensureRegistrySource('streamlink',{account_id:saved&&saved.id||id,display_name:saved&&saved.display_name||title,handle:normalized,canonical_url:normalized},'sources/registry',{display_name:saved&&saved.display_name||title});}catch(error){registryError=error;}
        reset();
        if(registryError){try{await reload();}catch(refreshError){}showNotice(notice,'Streamlink 目标已保存，但来源元数据未同步：'+registryError.message,true);return;}
        await reload();showNotice(notice,'Streamlink 目标已保存，录制器会在下一个轮询周期重载。',false);
      }catch(error){showNotice(notice,error.message,true);}
    });

    var settings=panel('检测与并发设置','常用参数直接选择。配置由 Streamlink recorder 每个轮询周期重读；关闭后会终止等待或录制进程。','span-12');settings.root.id='detection-settings';var settingsForm=node('form',null,'form-grid');var globalEnabled=input('checkbox');globalEnabled.checked=data.enabled!==false;var poll=select([{value:'5',label:'5 秒'},{value:'10',label:'10 秒'},{value:'15',label:'15 秒（推荐）'},{value:'30',label:'30 秒'},{value:'60',label:'60 秒'}],String(data.poll_interval_seconds||15));var concurrent=select([{value:'1',label:'1 个（最稳妥）'},{value:'2',label:'2 个'},{value:'3',label:'3 个（推荐）'},{value:'5',label:'5 个'},{value:'8',label:'8 个'}],String(data.max_concurrent||3));settingsForm.append(checkboxField('启用 Streamlink 录制器',globalEnabled),field('配置轮询',poll,'compact'),field('最大并发录制',concurrent,'compact'));var save=node('div',null,'field full');save.append(submitButton('保存运行设置'));settingsForm.append(save);settings.body.append(settingsForm);view.append(settings.root);settingsForm.addEventListener('submit',async function(event){event.preventDefault();try{await api('sources/streamlink',jsonOptions('PUT',{enabled:globalEnabled.checked,poll_interval_seconds:Number(poll.value),max_concurrent:Number(concurrent.value)}));showNotice(notice,'Streamlink 运行设置已保存。',false);await renderStreamlinkSource(view,notice,meta,platform);}catch(error){showNotice(notice,error.message,true);}});
    var delivery=panel('交付配置','每个 Streamlink 目标都可以独立上传到 Telegram、B站或 AcFun，并使用自己的标题模板、简介和标签。','span-12');delivery.root.id='delivery-settings';delivery.body.append(link('打开多平台交付规则','/delivery','btn secondary'));view.append(delivery.root);
    var recent=panel('最近记录','来自 recorder 状态文件的脱敏运行状态。','span-12');recent.root.id='recent-records';var list=node('div',null,'item-list');Object.keys(statuses).forEach(function(id){var item=statuses[id];var matched=(data.targets||[]).find(function(t){return t.id===id;});var row=node('div',null,'item-row');var main=node('div',null,'item-main');main.append(node('div',matched&&matched.display_name||id,'item-title'),node('div',item.output_name||'尚无输出','item-sub'));row.append(main,statusPill(item.state||'unknown'),node('div',relativeTime(item.last_checked_at),'item-meta'));list.append(row);});if(!list.childNodes.length)list.append(emptyState('暂无运行记录','录制器启动并写入 state.json 后显示。'));recent.body.append(list);view.append(recent.root);
  }

  async function renderPeople(view, notice) {
    view.replaceChildren(pageHeader());
    const editor=panel('人物资料','人物只需要填写名称；稳定 ID 由系统生成。绑定来源时直接选择平台账号或 Showroom 房间。','span-5');
    const form=node('form',null,'form-grid');
    const id=input('text','','自动生成');id.disabled=true;
    const display=input('text','','人物显示名称');
    const aliases=document.createElement('textarea');aliases.placeholder='每行一个别名，例如日文名、中文译名';
    const enabled=input('checkbox');enabled.checked=true;
    const bindingHost=node('div',null,'field full');
    const bindingTitle=node('div',null,'section-title');bindingTitle.append(node('strong','绑定来源'),node('span','一个人物可绑定多个平台账号；列表显示平台中文名和账号别名','sub'));bindingHost.append(bindingTitle);
    const bindingRows=node('div',null,'item-list');bindingHost.append(bindingRows);
    const addBinding=button('新增来源绑定',function(){addBindingRow({enabled:true});},'secondary small');bindingHost.append(addBinding);
    const actions=node('div',null,'field full item-actions');const save=submitButton('保存人物');const cancel=button('清空表单',resetForm,'secondary');actions.append(save,cancel);
    form.append(field('人物 ID',id,'full'),field('显示名称',display,'full'),field('别名',aliases,'full'),checkboxField('启用人物监控',enabled),bindingHost,actions);editor.body.append(form);
    const listing=panel('人物与平台身份','这里显示可读的平台名称和账号别名；技术 ID 只放在展开详情中。','span-7');const list=node('div',null,'item-list');listing.body.append(list);
    const grid=node('div',null,'section-grid');grid.append(editor.root,listing.root);view.append(grid);
    let people=[];let sourceOptions=[];let editing='';
    function makeID(prefix){return prefix+'-'+(globalThis.crypto&&crypto.randomUUID?crypto.randomUUID():Date.now().toString(36)+Math.random().toString(36).slice(2));}
    function optionsFor(platform){return sourceOptions.filter(function(item){return item.platform===platform;});}
    function bindingLabel(binding){const option=sourceOptions.find(function(item){return item.platform===binding.platform&&item.account_id===binding.account_id;});return binding.display_name||(option&&option.display_name)||binding.handle||binding.account_id;}
    function addBindingRow(binding){
      binding=binding||{};const card=node('article',null,'entity-card binding-editor');
      const platform=select([{value:'x',label:'X（Twitter）'},{value:'instagram',label:'Instagram'},{value:'youtube',label:'YouTube'},{value:'showroom',label:'Showroom'},{value:'streamlink',label:'Streamlink 通用录制'}],binding.platform||'x');
      const rawInput=input('text',binding.handle||binding.account_id||'',identityInputPlaceholder(binding.platform||'x'));
      const resolveButton=button('自动识别',null,'secondary small');
      const resolutionHost=node('div',null,'item-row identity-resolution');
      const sourceSelect=select([],binding.account_id||'');
      const label=input('text',binding.display_name||'','留空时使用平台显示名称');
      const bindingID=input('text',binding.id||makeID('binding'));bindingID.disabled=true;
      const accountID=input('text',binding.account_id||'','自动识别后生成');
      const handle=input('text',binding.handle||'','自动识别后生成');
      accountID.readOnly=true;handle.readOnly=true;
      const active=input('checkbox');active.checked=binding.enabled!==false;
      let manualMode=false;let dirty=!binding.account_id;let labelAuto=!binding.display_name;let resolution=binding.account_id?{platform:binding.platform||'x',platform_label:platformAlias(binding.platform||'x'),account_id:binding.account_id,handle:binding.handle||binding.account_id,display_name:binding.display_name||binding.handle||binding.account_id,verified:false,provider:'stored'}:null;
      const existingDetails=node('details',null,'showroom-room-details');existingDetails.append(node('summary','从已有账号 / 房间选择'));
      const existingBody=node('div',null,'form-grid');const useExisting=button('使用所选来源',null,'secondary small');existingBody.append(field('已有来源',sourceSelect,'full'),useExisting);existingDetails.append(existingBody);
      const optional=node('details',null,'showroom-room-details');optional.append(node('summary','可选设置'));const optionalBody=node('div',null,'form-grid');optionalBody.append(field('显示别名',label,'full'));optional.append(optionalBody);
      const advanced=node('details',null,'showroom-room-details');advanced.append(node('summary','高级信息'));const advancedBody=node('div',null,'form-grid');const manualToggle=button('无法自动识别？手动填写高级信息',null,'secondary small');advancedBody.append(field('现有账号键（X/IG 可为用户名）',accountID,'full'),field('运行时定位',handle,'full'),field('绑定 ID',bindingID,'full'),manualToggle);advanced.append(advancedBody);
      function applyResolution(next){resolution=next;dirty=false;accountID.value=next&&next.account_id||'';handle.value=next&&next.handle||next&&next.account_id||'';if(next&&(labelAuto||!label.value))label.value=next.display_name||next.handle||next.account_id||'';renderIdentityResolution(resolutionHost,resolution,false,'');}
      function rebuildChoices(){
        const values=[{value:'',label:'请选择已有 '+platformAlias(platform.value)+' 来源'}].concat(optionsFor(platform.value).map(function(item){return{value:item.account_id,label:(item.display_name||item.account_id)+(item.handle&&item.handle!==item.account_id?' · '+item.handle:'')+(item.bound?'（已绑定）':'')};}));
        const wanted=binding.account_id||sourceSelect.value;const replacement=select(values,values.some(function(item){return item.value===wanted;})?wanted:'');sourceSelect.replaceChildren.apply(sourceSelect,Array.from(replacement.childNodes));sourceSelect.value=values.some(function(item){return item.value===wanted;})?wanted:'';
      }
      function chooseExisting(){const option=sourceOptions.find(function(item){return item.platform===platform.value&&item.account_id===sourceSelect.value;});if(!option){showNotice(notice,'请选择已有来源',true);return;}rawInput.value=option.handle||option.account_id;applyResolution({platform:option.platform,platform_label:option.platform_label||platformAlias(option.platform),account_id:option.account_id,handle:option.handle||option.account_id,display_name:option.display_name||option.handle||option.account_id,canonical_url:'',verified:false,provider:'local-catalog'});}
      async function resolveNow(){const value=rawInput.value.trim();if(!value)throw new Error('请输入账号、主页链接或用户名');resolveButton.disabled=true;renderIdentityResolution(resolutionHost,null,true,'');try{const next=await resolveSourceIdentity(platform.value,value);applyResolution(next);return next;}catch(error){resolution=null;dirty=true;renderIdentityResolution(resolutionHost,null,false,error.message);throw error;}finally{resolveButton.disabled=false;}}
      platform.addEventListener('change',function(){binding.account_id='';rawInput.value='';label.value='';labelAuto=true;accountID.value='';handle.value='';resolution=null;dirty=true;manualMode=false;accountID.readOnly=true;handle.readOnly=true;rawInput.placeholder=identityInputPlaceholder(platform.value);rebuildChoices();renderIdentityResolution(resolutionHost,null,false,'');});
      rawInput.addEventListener('input',function(){dirty=true;resolution=null;if(labelAuto)label.value='';accountID.value='';handle.value='';renderIdentityResolution(resolutionHost,null,false,'');});
      label.addEventListener('input',function(){labelAuto=false;});
      resolveButton.addEventListener('click',function(){resolveNow().catch(function(error){showNotice(notice,error.message,true);});});
      useExisting.addEventListener('click',chooseExisting);
      manualToggle.addEventListener('click',function(){manualMode=!manualMode;accountID.readOnly=!manualMode;handle.readOnly=!manualMode;manualToggle.textContent=manualMode?'退出手动填写':'无法自动识别？手动填写高级信息';if(manualMode){advanced.open=true;showNotice(notice,'手动填写不会验证平台身份，请确认稳定 ID 和运行时定位正确。',false);}});
      const fields=node('div',null,'form-grid');const inputActions=node('div',null,'field full item-actions');inputActions.append(resolveButton);fields.append(field('平台',platform,'full'),field('账号、主页链接或用户名',rawInput,'full'),inputActions,resolutionHost,checkboxField('启用此绑定',active),existingDetails,optional,advanced);
      const remove=button('解除绑定',function(){card.remove();},'danger small');card.append(fields,remove);
      card._resolve=async function(){if(manualMode){const idValue=accountID.value.trim();if(!idValue)throw new Error('手动模式必须填写内部账号键');const manual={platform:platform.value,platform_label:platformAlias(platform.value),account_id:idValue,handle:handle.value.trim()||idValue,display_name:label.value.trim()||handle.value.trim()||idValue,verified:false,provider:'manual'};applyResolution(manual);return manual;}if(resolution&&!dirty)return resolution;return resolveNow();};
      card._binding=function(){if(!resolution)throw new Error('来源身份尚未识别');return{id:bindingID.value.trim(),platform:platform.value,account_id:resolution.account_id,handle:resolution.handle||resolution.account_id,display_name:label.value.trim()||resolution.display_name||resolution.handle||resolution.account_id,enabled:active.checked};};
      bindingRows.append(card);rebuildChoices();renderIdentityResolution(resolutionHost,resolution,false,'');
    }
    function resetForm(){editing='';form.reset();id.value='自动生成';enabled.checked=true;bindingRows.replaceChildren();addBindingRow({enabled:true});save.textContent='保存人物';}
    function editPerson(person){editing=person.id;id.value=person.id;display.value=person.display_name||'';aliases.value=(person.aliases||[]).join('\n');enabled.checked=person.enabled!==false;bindingRows.replaceChildren();(person.bindings||[]).forEach(addBindingRow);if(!(person.bindings||[]).length)addBindingRow({enabled:true});save.textContent='更新人物';window.scrollTo({top:0,behavior:'smooth'});}
    function payload(){const bindings=Array.from(bindingRows.children).map(function(row){return row._binding();});return{id:(editing||makeID('person')),display_name:display.value.trim(),aliases:aliases.value.split(/\r?\n/).map(function(v){return v.trim();}).filter(Boolean),enabled:enabled.checked,bindings:bindings};}
    async function load(){const values=await Promise.all([api('people'),optionalAPI('source-options',[])]);people=values[0]||[];sourceOptions=values[1]||[];draw();}
    function draw(){list.replaceChildren();people.forEach(function(person){const card=node('article',null,'entity-card');const head=node('div',null,'entity-card-head');const copy=node('div');copy.append(node('h3',person.display_name||person.id),node('div',(person.aliases||[]).join(' · ')||'无别名','sub'));head.append(copy,statusPill(person.enabled?'active':'disabled',person.enabled?'已启用':'已停用'));card.append(head);const facts=node('div',null,'entity-facts');[['平台身份',(person.bindings||[]).length],['启用身份',(person.bindings||[]).filter(function(item){return item.enabled!==false;}).length],['更新时间',formatDate(person.updated_at)]].forEach(function(entry){const fact=node('div',null,'fact');fact.append(node('span',entry[0]),node('strong',entry[1]));facts.append(fact);});card.append(facts);const bindings=node('div',null,'item-list');(person.bindings||[]).forEach(function(item){const row=node('div',null,'item-row');const main=node('div',null,'item-main');main.append(node('div',platformAlias(item.platform)+' · '+bindingLabel(item),'item-title'),node('div',(item.handle||item.account_id),'item-sub'));row.append(main,statusPill(item.enabled?'active':'disabled',item.enabled?'启用':'停用'));bindings.append(row);});if(bindings.childNodes.length)card.append(bindings);const technical=node('details',null,'showroom-room-details');technical.append(node('summary','查看人物稳定 ID'));technical.append(node('div',person.id,'code-block'));card.append(technical);const row=node('div',null,'item-actions');row.append(button('编辑',function(){editPerson(person);},'secondary small'),button(person.enabled?'停用':'启用',async function(){try{await api('people/'+encodeURIComponent(person.id),jsonOptions('PUT',Object.assign({},person,{enabled:!person.enabled})));await load();showNotice(notice,'人物状态已保存，并会影响后续监控。',false);}catch(error){showNotice(notice,error.message,true);}},'secondary small'),link('详情','/people/'+encodeURIComponent(person.id),'btn secondary small'),button('删除',async function(){if(!confirm('删除人物及其全部来源绑定？'))return;try{await api('people/'+encodeURIComponent(person.id),{method:'DELETE'});if(editing===person.id)resetForm();await load();showNotice(notice,'人物已删除。',false);}catch(error){showNotice(notice,error.message,true);}},'danger small'));card.append(row);list.append(card);});if(!people.length)list.append(emptyState('尚未建立人物','新增人物后，可直接从 Showroom 房间或已有平台账号中选择绑定。'));}
    form.addEventListener('submit',async function(event){event.preventDefault();try{const rows=Array.from(bindingRows.children);for(const row of rows)await row._resolve();const body=payload();if(!body.display_name)throw new Error('人物显示名称不能为空');if(body.bindings.some(function(item){return!item.account_id;}))throw new Error('每个来源绑定都必须识别账号');const seen={};body.bindings.forEach(function(item){const key=item.platform+'\u0000'+String(item.account_id).toLowerCase();if(seen[key])throw new Error('同一个人物不能重复绑定相同的平台账号');seen[key]=true;});const path=editing?'people/'+encodeURIComponent(editing):'people';await api(path,jsonOptions(editing?'PUT':'POST',body));resetForm();await load();showNotice(notice,'人物和平台身份已保存。刷新或重启后仍会保留。',false);}catch(error){showNotice(notice,error.message,true);}});
    await load();resetForm();
  }

  async function renderLegacyPeopleRegistry(view, notice) {
    view.replaceChildren(pageHeader([button('新增人物',function(){openEditor(null);},'primary')]));
    var people=await api('people'); var sources=await api('sources/registry');
    var section=panel('人物与来源绑定','只能绑定现有来源注册表项目；旧绑定仅展示并可解除。','span-12');
    var list=node('div',null,'item-list');
    function newPersonID(){return'person-'+(globalThis.crypto&&globalThis.crypto.randomUUID?globalThis.crypto.randomUUID():Date.now().toString(36)+'-'+Math.random().toString(36).slice(2,10));}
    function sourceOwner(sourceID){for(var i=0;i<(people||[]).length;i++){var owner=people[i];if((owner.bindings||[]).some(function(binding){return binding.source_id===sourceID;}))return owner;}return null;}
    function draw(){list.replaceChildren();(people||[]).forEach(function(person){var card=node('article',null,'entity-card');card.append(node('h3',person.display_name||person.id),statusPill(person.enabled===false?'disabled':'active',person.enabled===false?'已停用':'已启用'));var bindings=node('div',null,'item-list');(person.bindings||[]).forEach(function(b){var source=sources.filter(function(s){return s.id===b.source_id;})[0];var row=node('div',null,'item-row');row.append(node('div',(source?source.platform+': '+(source.display_name||source.account_id):'旧绑定（不可自动迁移）'),'item-main'),statusPill(b.enabled===false?'disabled':'active',b.enabled===false?'停用':'启用'));bindings.append(row);});card.append(bindings);var edit=button('编辑绑定',function(){openEditor(person);},'secondary small');var remove=button('删除人物',async function(){if(!confirm('确认删除人物及其绑定？'))return;try{await api('people/'+encodeURIComponent(person.id),{method:'DELETE'});people=await api('people');draw();showNotice(notice,'人物已删除，来源注册表未修改。',false);}catch(e){showNotice(notice,e.message,true);}},'danger small');card.append(node('div',null,'item-actions'));card.lastChild.append(edit,remove);list.append(card);});if(!people.length)list.append(emptyState('尚未建立人物','点击“新增人物”创建，再从已有来源中选择绑定。'));}
    function openEditor(person){var form=node('form',null,'form-grid');var name=input('text',person&&person.display_name||'','显示名称');var aliases=input('text',person&&(person.aliases||[]).join('、')||'','别名（用、分隔）');var enabled=input('checkbox');enabled.checked=!person||person.enabled!==false;form.append(field('显示名称',name,'compact'),field('别名',aliases,'compact'),checkboxField('启用人物',enabled));if(person&&person.bindings){person.bindings.forEach(function(b){if(!b.source_id){var legacy=input('checkbox');legacy.checked=true;legacy.setAttribute('data-binding-id',b.id||'');form.append(checkboxField('旧绑定（保留；取消即解除） '+(b.platform||''),legacy));}});}sources.filter(function(s){var owner=sourceOwner(s.id);return s.state!=='archived'&&(!owner||(person&&owner.id===person.id));}).forEach(function(s){var c=input('checkbox');c.checked=!!(person&&person.bindings||[]).some(function(b){return b.source_id===s.id;});c.setAttribute('data-source-id',s.id);form.append(checkboxField((s.display_name||s.account_id)+' · '+s.platform,c));});form.append(submitButton(person?'保存绑定':'创建人物'));section.body.prepend(form);form.addEventListener('submit',async function(ev){ev.preventDefault();var bindings=[];(person&&person.bindings||[]).forEach(function(b){if(!b.source_id){var keep=form.querySelector('input[data-binding-id="'+b.id+'"]');if(keep&&keep.checked)bindings.push(b);}});Array.prototype.slice.call(form.querySelectorAll('input[data-source-id]')).filter(function(c){return c.checked;}).forEach(function(c){var sid=c.getAttribute('data-source-id');var s=sources.filter(function(x){return x.id===sid;})[0];var old=(person&&person.bindings||[]).filter(function(b){return b.source_id===s.id;})[0];bindings.push(old||{source_id:s.id,platform:s.platform,account_id:s.account_id,enabled:true});});try{var payload={id:person?person.id:newPersonID(),display_name:name.value,aliases:aliases.value.split('、').map(function(v){return v.trim();}).filter(Boolean),enabled:enabled.checked,bindings:bindings};await api('people'+(person?'/'+encodeURIComponent(person.id):''),jsonOptions(person?'PUT':'POST',payload));form.remove();people=await api('people');draw();showNotice(notice,'人物及绑定已保存。',false);}catch(e){showNotice(notice,e.message,true);}});}
    draw();section.body.append(list);view.append(section.root);
  }

  async function renderPeopleRegistry(view, notice) {
    view.replaceChildren(pageHeader([button('新增人物',function(){startNewPerson();},'primary')]));
    var people=[];
    var sources=[];
    var platformChoices=[
      {value:'x',label:'X（Twitter）'},{value:'instagram',label:'Instagram'},
      {value:'youtube',label:'YouTube'},{value:'showroom',label:'Showroom'},
      {value:'streamlink',label:'Streamlink 通用录制'},{value:'melink',label:'ME LINK'},
      {value:'joylink',label:'JOY LINK'},{value:'tiktok',label:'TikTok'},
      {value:'tiktoklive',label:'TikTok Live'}
    ];
    var bindingPanel=panel('人物与来源绑定','人物绑定顺序：平台 → 人物 → 来源。来源一旦保存，只能归属一个人物，不会再铺成一大排勾选框。','span-12');
    var bindingForm=node('form',null,'form-grid');
    var platformSelect = select(platformChoices, 'melink');
    var personSelect = select([{value:'',label:'请选择人物'},{value:'__new__',label:'新建人物…'}], '');
    var sourceSelect = select([{value:'',label:'请先选择人物'}], ''); sourceSelect.disabled=true;
    var newPersonName=input('text','','人物显示名称');
    var newPersonNameField=field('新人物名称',newPersonName,'wide');newPersonNameField.hidden=true;
    var newPersonNameManuallyEdited=false;
    var personField=field('关联人物',personSelect,'wide');
    var sourceField=field('来源账号 / 房间',sourceSelect,'wide');
    var bindingHint=node('div','先选择来源平台和人物，再选择来源。','safety-note');
    var bindingActions=node('div',null,'field full item-actions');var copySourceName=button('复制来源名称',async function(){var name=sourceReadableDisplayName(currentSource());if(!name){showNotice(notice,'所选来源没有可复制的可读显示名称。',true);return;}try{if(navigator.clipboard&&navigator.clipboard.writeText){await navigator.clipboard.writeText(name);}else{var temporary=document.createElement('textarea');temporary.value=name;temporary.setAttribute('readonly','');temporary.style.position='fixed';temporary.style.left='-9999px';document.body.append(temporary);temporary.select();var copied=document.execCommand('copy');temporary.remove();if(!copied)throw new Error('浏览器不允许复制');}showNotice(notice,'来源名称已复制。',false);}catch(error){showNotice(notice,'复制失败，请手动复制：'+name,true);}},'secondary small');copySourceName.disabled=true;var saveBinding=submitButton('保存人物与来源绑定');bindingActions.append(copySourceName,saveBinding);
    bindingForm.append(field('来源平台',platformSelect,'wide'),personField,newPersonNameField,sourceField,node('div',null,'field full'));bindingForm.lastChild.append(bindingHint);bindingForm.append(bindingActions);
    bindingPanel.body.append(bindingForm);
    view.append(bindingPanel.root);

    var profilePanel=panel('人物资料','修改显示名称、别名或启用状态；这里不会把来源改回勾选墙。','span-12');
    var profileEditor=node('details',null,'editor');var profileSummary=node('summary','编辑人物资料');profileEditor.append(profileSummary);
    var profileForm=node('form',null,'form-grid');var profileName=input('text','','人物显示名称');var profileAliases=input('text','','别名，用、分隔');var profileEnabled=input('checkbox');var profileSave=submitButton('保存人物资料');var profileCancel=button('取消',resetProfileEditor,'secondary');profileCancel.hidden=true;var profileActions=node('div',null,'field full item-actions');profileActions.append(profileCancel,profileSave);profileForm.append(field('显示名称',profileName,'wide'),field('别名',profileAliases,'wide'),checkboxField('启用人物',profileEnabled),profileActions);var profileBody=node('div',null,'editor-content');profileBody.append(profileForm);profileEditor.append(profileBody);profilePanel.body.append(profileEditor);
    var peopleList=node('div',null,'people-grid');profilePanel.body.append(peopleList);view.append(profilePanel.root);
    var editingProfileID='';

    function stableID(prefix){return prefix+'-'+(globalThis.crypto&&globalThis.crypto.randomUUID?globalThis.crypto.randomUUID():Date.now().toString(36)+'-'+Math.random().toString(36).slice(2,10));}
    function newPersonID(){return stableID('person');}
    function sourceOwner(sourceID){for(var i=0;i<people.length;i++){var owner=people[i];if((owner.bindings||[]).some(function(binding){return binding.source_id===sourceID;}))return owner;}return null;}
    function currentPerson(){return people.find(function(person){return person.id===personSelect.value;})||null;}
    function currentSource(){return sources.find(function(source){return source.id===sourceSelect.value;})||null;}
    function sourceLabel(source){return (source.display_name||source.account_id)+' · '+(source.room_id||source.account_id);}
    function sourceReadableDisplayName(source){var name=String(source&&source.display_name||'').trim();if(!name)return '';var technicalIDs=[source.account_id,source.room_id].filter(Boolean).map(function(value){return String(value).trim().toLowerCase();});return technicalIDs.indexOf(name.toLowerCase())>=0?'':name;}
    function prefillNewPersonNameFromSource(source){if(personSelect.value!=='__new__'||newPersonNameManuallyEdited)return;var name=sourceReadableDisplayName(source);if(name)newPersonName.value=name;}
    function sourceHandle(source){return source.room_id||source.target_url||source.account_id;}
    function rebuildPeopleSelection(selectedID){
      var wanted=selectedID===undefined?personSelect.value:selectedID;
      var choices=[{value:'',label:'请选择人物'}];
      people.filter(function(person){return person.enabled!==false;}).forEach(function(person){choices.push({value:person.id,label:person.display_name||person.id});});
      choices.push({value:'__new__',label:'新建人物…'});
      if(wanted&&wanted!=='__new__'&&!choices.some(function(choice){return choice.value===wanted;}))choices.push({value:wanted,label:wanted+'（人物已停用或已删除）'});
      var replacement=select(choices,wanted||'');personSelect.replaceWith(replacement);personSelect=replacement;personField.replaceChildren(node('label','关联人物'),personSelect);
      personSelect.addEventListener('change',function(){newPersonNameField.hidden=personSelect.value!=='__new__';if(!newPersonNameField.hidden)newPersonName.focus();rebuildBindingSources();});
      newPersonNameField.hidden=personSelect.value!=='__new__';
    }
    function rebuildBindingSources(){
      var wanted=sourceSelect.value;var personID=personSelect.value;
      var choices=[{value:'',label:personID?'请选择 '+platformAlias(platformSelect.value)+' 来源':'请先选择人物'}];
      if(personID){sources.filter(function(source){if(source.state==='archived'||source.enabled===false||source.platform!==platformSelect.value)return false;var owner=sourceOwner(source.id);return !owner||(personID!=='__new__'&&owner.id===personID);}).forEach(function(source){var owner=sourceOwner(source.id);choices.push({value:source.id,label:sourceLabel(source)+(owner?'（已绑定到此人物）':'（尚未绑定）')});});}
      var replacement=select(choices,choices.some(function(choice){return choice.value===wanted;})?wanted:'');sourceSelect.replaceWith(replacement);sourceSelect=replacement;sourceField.replaceChildren(node('label','来源账号 / 房间'),sourceSelect);sourceSelect.disabled=!personID;sourceSelect.addEventListener('change',function(){updateBindingHint();prefillNewPersonNameFromSource(currentSource());});updateBindingHint();
    }
    function updateBindingHint(){var source=currentSource();copySourceName.disabled=!sourceReadableDisplayName(source);if(!personSelect.value){bindingHint.textContent='先选择人物，才会显示可以归属给该人物的来源。';return;}if(personSelect.value==='__new__'){bindingHint.textContent='填写新人物名称后，只能选择尚未绑定的来源。';return;}if(!source){bindingHint.textContent='只显示未绑定来源，以及已经属于当前人物的来源。';return;}var owner=sourceOwner(source.id);bindingHint.textContent=owner?'此来源已经属于 '+(owner.display_name||owner.id)+'。':'保存后将 '+sourceLabel(source)+' 绑定到 '+(currentPerson()&&currentPerson().display_name||personSelect.value)+'。';}
    function clonePerson(person){return Object.assign({},person,{aliases:(person.aliases||[]).slice(),bindings:(person.bindings||[]).map(function(binding){return Object.assign({},binding);})});}
    function startNewPerson(){rebuildPeopleSelection('__new__');rebuildBindingSources();bindingPanel.root.scrollIntoView({behavior:'smooth',block:'start'});newPersonName.focus();}
    function startBinding(person){rebuildPeopleSelection(person.id);rebuildBindingSources();bindingPanel.root.scrollIntoView({behavior:'smooth',block:'start'});}
    function resetProfileEditor(){editingProfileID='';profileForm.reset();profileEnabled.checked=true;profileSummary.textContent='编辑人物资料';profileCancel.hidden=true;profileEditor.open=false;}
    function editProfile(person){editingProfileID=person.id;profileName.value=person.display_name||'';profileAliases.value=(person.aliases||[]).join('、');profileEnabled.checked=person.enabled!==false;profileSummary.textContent='编辑：'+(person.display_name||person.id);profileCancel.hidden=false;profileEditor.open=true;profileEditor.scrollIntoView({behavior:'smooth',block:'nearest'});}
    function drawPeople(){
      peopleList.replaceChildren();people.forEach(function(person){
        var items=person.bindings||[];var card=node('article',null,'entity-card person-card');var head=node('div',null,'person-card-head');var copy=node('div',null,'person-heading');copy.append(node('h3',person.display_name||person.id));if((person.aliases||[]).length)copy.append(node('div',person.aliases.join(' · '),'person-aliases'));head.append(copy,statusPill(person.enabled===false?'disabled':'active',person.enabled===false?'已停用':'已启用'));card.append(head);
        var legacy=items.filter(function(binding){return !binding.source_id;}).length;var counts={};var keys={};items.forEach(function(binding){var platform=String(binding.platform||'').toLowerCase();counts[platform]=(counts[platform]||0)+1;var value=String(binding.handle||binding.account_id||'').trim().toLowerCase();try{if(/^https?:\/\//.test(value))value=new URL(value).pathname.split('/').filter(Boolean)[0]||value;}catch(_){}value=value.replace(/^@/,'').replace(/\/$/,'');var key=platform+'\u0000'+value;if(value)keys[key]=(keys[key]||0)+1;});
        var summary=node('div',null,'person-summary');summary.append(node('span',items.length+' 个来源','person-count'));var platformCounts=Object.keys(counts).map(function(platform){return platformAlias(platform)+' '+counts[platform];});if(platformCounts.length)summary.append(node('span',platformCounts.join(' · '),'person-platforms-text'));if(legacy)summary.append(node('span',legacy+' 个旧绑定','person-legacy-count'));if(Object.keys(keys).some(function(key){return keys[key]>1;}))summary.append(node('span','存在疑似重复账号','person-legacy-count'));card.append(summary);
        if(items.length){var detail=node('details',null,'person-bindings');var detailSummary=node('summary','展开来源明细（'+items.length+'）');detail.append(detailSummary);var list=node('div',null,'person-binding-list');items.forEach(function(binding){var source=sources.find(function(item){return item.id===binding.source_id;});var platform=String(binding.platform||source&&source.platform||'').toLowerCase();var value=String(binding.handle||binding.account_id||'').trim();var normalized=value.toLowerCase();try{if(/^https?:\/\//.test(normalized))normalized=new URL(normalized).pathname.split('/').filter(Boolean)[0]||normalized;}catch(_){}normalized=normalized.replace(/^@/,'').replace(/\/$/,'');var row=node('div',null,'person-binding-row');var main=node('div',null,'person-binding-main');main.append(node('span',platformAlias(platform),'person-binding-platform'),node('span',source&&source.display_name||binding.display_name||value||'未提供账号','person-binding-name'));var meta=node('div',null,'person-binding-meta');if(value)meta.append(node('span',value,'person-binding-account'));meta.append(node('span',source?'已登记来源':binding.source_id?(sourceCatalogAvailable?'来源不存在':'来源状态未确认'):'兼容旧绑定',source?'person-binding-kind':'person-binding-warning'));if(normalized&&keys[platform+'\u0000'+normalized]>1)meta.append(node('span','疑似重复账号','person-binding-warning'));main.append(meta);row.append(main,statusPill(binding.enabled===false?'disabled':'active',binding.enabled===false?'停用':'启用'));list.append(row);});detail.append(list);card.append(detail);}else card.append(node('div','尚未绑定来源','person-empty'));
        var actions=node('div',null,'person-actions');actions.append(button('绑定来源',function(){startBinding(person);},'secondary small'),button('编辑资料',function(){editProfile(person);},'ghost small'),link('详情','/people/'+encodeURIComponent(person.id),'btn ghost small'));var more=node('details',null,'person-more');more.append(node('summary','更多操作'));more.append(button('删除人物',async function(){if(!confirm('确认删除 '+(person.display_name||person.id)+' 及其来源绑定？'))return;try{await api('people/'+encodeURIComponent(person.id),{method:'DELETE'});await load();showNotice(notice,'人物已删除。',false);}catch(error){showNotice(notice,error.message,true);}},'danger small'));actions.append(more);card.append(actions);peopleList.append(card);
      });if(!people.length)peopleList.append(emptyState('尚未建立人物','从上方依次选择平台、人物和来源；选择“新建人物”即可创建。'));
    }
    async function load(){var data=await Promise.all([api('people'),api('sources/registry')]);people=data[0]||[];sources=data[1]||[];rebuildPeopleSelection(personSelect.value||'');rebuildBindingSources();drawPeople();}

    newPersonName.addEventListener('input',function(){newPersonNameManuallyEdited=true;});
    platformSelect.addEventListener('change',function(){rebuildPeopleSelection('');rebuildBindingSources();});
    bindingForm.addEventListener('submit',async function(event){event.preventDefault();try{var source=currentSource();if(!personSelect.value)throw new Error('请先选择人物');if(!source)throw new Error('请选择来源账号或房间');var personID=personSelect.value;var person;if(personID==='__new__'){var displayName=newPersonName.value.trim();if(!displayName)throw new Error('请填写新人物名称');person={id:newPersonID(),display_name:displayName,aliases:[],enabled:true,bindings:[]};}else{person=currentPerson();if(!person)throw new Error('所选人物不存在，请刷新后重试');person=clonePerson(person);}var existing=(person.bindings||[]).find(function(binding){return binding.source_id===source.id;});if(!existing)person.bindings.push({id:stableID('binding'),source_id:source.id,platform:source.platform,account_id:source.account_id,handle:sourceHandle(source),display_name:source.display_name||source.account_id,enabled:true});var path=personID==='__new__'?'people':'people/'+encodeURIComponent(person.id);await api(path,jsonOptions(personID==='__new__'?'POST':'PUT',person));showNotice(notice,existing?'该来源已属于此人物。':'人物与来源绑定已保存。',false);newPersonName.value='';newPersonNameManuallyEdited=false;await load();rebuildPeopleSelection(person.id);rebuildBindingSources();}catch(error){showNotice(notice,error.message,true);}});
    profileForm.addEventListener('submit',async function(event){event.preventDefault();try{var person=people.find(function(item){return item.id===editingProfileID;});if(!person)throw new Error('请先选择要编辑的人物');person=clonePerson(person);person.display_name=profileName.value.trim();person.aliases=profileAliases.value.split('、').map(function(value){return value.trim();}).filter(Boolean);person.enabled=profileEnabled.checked;await api('people/'+encodeURIComponent(person.id),jsonOptions('PUT',person));resetProfileEditor();await load();showNotice(notice,'人物资料已保存。',false);}catch(error){showNotice(notice,error.message,true);}});
    resetProfileEditor();await load();
  }

  async function renderPerson(view, notice) {
    const displayID=personID||'';const meta={eyebrow:'Person',title:'人物详情',description:'跨平台身份、交付和监控状态'};view.replaceChildren(pageHeader([],meta));
    if(!displayID){view.append(emptyState('缺少人物 ID','请从人物管理页面进入。'));return;}
    try{const values=await Promise.all([api('people/'+encodeURIComponent(displayID)),optionalAPI('sources/registry',null)]);const person=values[0];const sourceCatalogAvailable=Array.isArray(values[1]);const sourceCatalog=sourceCatalogAvailable?values[1]:[];const summary=panel('基本信息','人物停用后，其全部来源身份都会从兼容监控目标中移除。','span-5');const facts=node('div',null,'entity-facts');[['显示名称',person.display_name],['状态',person.enabled?'启用':'停用'],['别名',(person.aliases||[]).join('、')||'—'],['平台身份',(person.bindings||[]).length],['更新时间',formatDate(person.updated_at)]].forEach(function(entry){const fact=node('div',null,'fact');fact.append(node('span',entry[0]),node('strong',entry[1]));facts.append(fact);});summary.body.append(facts);const technical=node('details',null,'showroom-room-details');technical.append(node('summary','查看人物稳定 ID'));technical.append(node('div',person.id,'code-block'));summary.body.append(technical);const actions=node('div',null,'item-actions');actions.append(link('返回人物管理','/people','btn secondary small'),link('配置交付规则','/delivery','btn secondary small'),button(person.enabled?'停用人物':'启用人物',async function(){try{await api('people/'+encodeURIComponent(person.id),jsonOptions('PUT',Object.assign({},person,{enabled:!person.enabled})));await renderPerson(view,notice);showNotice(notice,'人物状态已保存。',false);}catch(error){showNotice(notice,error.message,true);}},'secondary small'));summary.body.append(actions);
      const sourcesPanel=panel('平台身份','保留并标注全部来源，包括兼容旧绑定和来源缺失记录；技术 ID 可展开查看。','span-7');sourcesPanel.root.classList.add('person-detail-panel');const list=node('div',null,'person-detail-list');const identityCounts={};(person.bindings||[]).forEach(function(binding){var platform=String(binding.platform||'').toLowerCase();var locator=String(binding.handle||binding.account_id||'').trim().toLowerCase();try{if(/^https?:\/\//.test(locator))locator=new URL(locator).pathname.split('/').filter(Boolean)[0]||locator;}catch(_){}locator=locator.replace(/^@/,'').replace(/\/$/,'');var key=platform+'\u0000'+locator;if(locator)identityCounts[key]=(identityCounts[key]||0)+1;});(person.bindings||[]).forEach(function(binding){const source=sourceCatalog.find(function(item){return item.id===binding.source_id;});const platform=String(binding.platform||source&&source.platform||'').toLowerCase();const locator=String(binding.handle||binding.account_id||'').trim();var normalized=locator.toLowerCase();try{if(/^https?:\/\//.test(normalized))normalized=new URL(normalized).pathname.split('/').filter(Boolean)[0]||normalized;}catch(_){}normalized=normalized.replace(/^@/,'').replace(/\/$/,'');const row=node('div',null,'person-binding-row');const main=node('div',null,'person-binding-main');main.append(node('span',platformAlias(platform),'person-binding-platform'),node('span',source&&source.display_name||binding.display_name||locator||'未提供账号','person-binding-name'));const meta=node('div',null,'person-binding-meta');meta.append(node('span',locator||'未提供账号','person-binding-account'),node('span',source?'已登记来源':binding.source_id?(sourceCatalogAvailable?'来源不存在':'来源状态未确认'):'兼容旧绑定',source?'person-binding-kind':'person-binding-warning'));if(normalized&&identityCounts[platform+'\u0000'+normalized]>1)meta.append(node('span','疑似重复账号','person-binding-warning'));main.append(meta);const tech=node('details',null,'person-technical-details');tech.append(node('summary','查看稳定 ID'));tech.append(node('div','账号 '+binding.account_id+'\n来源 '+(binding.source_id||'旧绑定')+'\n绑定 '+binding.id,'code-block'));main.append(tech);row.append(main,statusPill(binding.enabled?'active':'disabled',binding.enabled?'已启用':'已停用'));list.append(row);});if(!list.childNodes.length)list.append(emptyState('暂无来源绑定','返回人物管理页面添加平台账号。'));sourcesPanel.body.append(list);const grid=node('div',null,'section-grid');grid.append(summary.root,sourcesPanel.root);view.append(grid);}catch(error){showNotice(notice,error.message,true);view.append(emptyState('人物不存在或无法读取',error.message));}
  }

  async function renderNotifications(view, notice) {
    view.replaceChildren(pageHeader());
    const eventDefinitions=[
      {id:'recording.completed',label:'录制完成',group:'录制'},
      {id:'delivery.started',label:'开始交付',group:'交付'},
      {id:'delivery.telegram.completed',label:'Telegram 交付完成',group:'交付'},
      {id:'delivery.telegram.failed',label:'Telegram 交付失败',group:'失败'},
      {id:'delivery.telegram.uncertain',label:'Telegram 交付结果待确认',group:'失败'},
      {id:'delivery.bilibili.completed',label:'Bilibili 交付完成',group:'交付'},
      {id:'delivery.bilibili.failed',label:'Bilibili 交付失败',group:'失败'},
      {id:'delivery.bilibili.uncertain',label:'Bilibili 交付结果待确认',group:'失败'},
      {id:'delivery.acfun.completed',label:'AcFun 交付完成',group:'交付'},
      {id:'delivery.acfun.failed',label:'AcFun 交付失败',group:'失败'},
      {id:'delivery.acfun.uncertain',label:'AcFun 交付结果待确认',group:'失败'}
    ];
    const eventLabelMap={};eventDefinitions.forEach(function(item){eventLabelMap[item.id]=item.label;});
    const presetDefinitions={
      important:{label:'关键事件（推荐）',name:'关键运行通知',events:['recording.completed','delivery.telegram.failed','delivery.telegram.uncertain','delivery.bilibili.failed','delivery.bilibili.uncertain','delivery.acfun.failed','delivery.acfun.uncertain']},
      failures:{label:'失败与待确认',name:'失败告警',events:['delivery.telegram.failed','delivery.telegram.uncertain','delivery.bilibili.failed','delivery.bilibili.uncertain','delivery.acfun.failed','delivery.acfun.uncertain']},
      recording:{label:'录制完成（已接入）',name:'录制完成通知',events:['recording.completed']},
      delivery:{label:'交付全过程',name:'交付状态通知',events:['delivery.started','delivery.telegram.completed','delivery.telegram.failed','delivery.telegram.uncertain','delivery.bilibili.completed','delivery.bilibili.failed','delivery.bilibili.uncertain','delivery.acfun.completed','delivery.acfun.failed','delivery.acfun.uncertain']},
      all:{label:'全部事件',name:'全部运行通知',events:eventDefinitions.map(function(item){return item.id;})},
      custom:{label:'自定义事件',name:'自定义通知规则',events:[]}
    };
    function makeID(prefix){return prefix+'-'+(globalThis.crypto&&crypto.randomUUID?crypto.randomUUID():Date.now().toString(36)+Math.random().toString(36).slice(2));}
    function sameValues(left,right){left=(left||[]).slice().sort();right=(right||[]).slice().sort();return left.length===right.length&&left.every(function(value,index){return value===right[index];});}
    function matchingPreset(events){var keys=['important','failures','recording','delivery','all'];for(var i=0;i<keys.length;i++){if(sameValues(events,presetDefinitions[keys[i]].events))return keys[i];}return'custom';}

    const targetPanel=panel('通知发送到哪里','每张卡片显示这个频道关联的规则和事件。频道启用后，还需要有启用中的规则才会接收运行通知。','span-12');
    const platformNotice=node('div',null,'safety-note');targetPanel.body.append(platformNotice);
    const targetList=node('div',null,'notification-target-grid');targetPanel.body.append(targetList);
    const targetEditor=node('details',null,'editor');const targetEditorTitle=node('summary','添加 Telegram 目标');targetEditor.append(targetEditorTitle);
    const targetContent=node('div',null,'editor-content');
    const targetForm=node('form',null,'form-grid');
    const targetID=input('text','','自动生成');targetID.readOnly=true;
    const targetName=input('text','','例如：运行通知频道');
    const chatID=input('number','','频道、群组或用户 Chat ID');
    const adminAlert=input('checkbox');
    const targetAdvanced=node('details',null,'showroom-room-details');targetAdvanced.append(node('summary','高级信息'));const targetAdvancedBody=node('div',null,'form-grid');targetAdvancedBody.append(field('目标稳定 ID',targetID,'full'));targetAdvanced.append(targetAdvancedBody);
    const targetActions=node('div',null,'field full item-actions');const targetSave=submitButton('保存并等待验证');const targetCancel=button('取消编辑',resetTarget,'secondary');targetCancel.hidden=true;targetActions.append(targetCancel,targetSave);
    targetForm.append(field('显示名称',targetName,'full'),field('目标 Chat ID',chatID,'full'),checkboxField('同时接收管理告警',adminAlert),targetAdvanced,targetActions);
    targetContent.append(node('div','Telegram Bot API 不能安全列出机器人加入过的全部聊天，因此 Chat ID 只需在首次添加目标时填写一次；之后所有规则都从列表选择。','safety-note'),targetForm);targetEditor.append(targetContent);targetPanel.body.append(targetEditor);

    const rulePanel=panel('通知什么事件','规则决定哪些事件发往哪些频道；一条规则可以同时关联多个频道。','span-12');
    const ruleForm=node('form',null,'form-grid');
    const presetSelect=select(Object.keys(presetDefinitions).map(function(key){return{value:key,label:presetDefinitions[key].label};}),'important');
    const targetChoiceHost=node('div',null,'field full choice-grid');
    const targetChoiceActions=node('div',null,'field full item-actions');const chooseVerified=button('选择全部已验证目标',null,'secondary small');const chooseAdmin=button('只选管理告警目标',null,'secondary small');const clearTargets=button('清空目标',null,'secondary small');targetChoiceActions.append(chooseVerified,chooseAdmin,clearTargets);
    const ruleEnabled=input('checkbox');ruleEnabled.checked=true;
    const ruleName=input('text',presetDefinitions.important.name,'可选；自动使用方案名称');
    const ruleID=input('text','','自动生成');ruleID.readOnly=true;
    const eventHost=node('div',null,'choice-grid');
    eventDefinitions.forEach(function(item){const control=input('checkbox');control.value=item.id;const label=checkboxField(item.label,control);label.dataset.eventGroup=item.group;eventHost.append(label);});
    const customDetails=node('details',null,'showroom-room-details');customDetails.append(node('summary','自定义事件与高级信息'));const customBody=node('div',null,'form-grid');customBody.append(field('触发事件',eventHost,'full'),field('规则名称',ruleName,'full'),field('规则稳定 ID',ruleID,'full'),checkboxField('启用规则',ruleEnabled));customDetails.append(customBody);
    const selectedSummary=node('div','将通知：关键开播、完成与失败事件','safety-note');
    const ruleActions=node('div',null,'field full item-actions');const ruleSave=submitButton('保存通知规则');const ruleCancel=button('取消编辑',resetRule,'secondary');ruleCancel.hidden=true;ruleActions.append(ruleCancel,ruleSave);
    ruleForm.append(field('通知方案',presetSelect,'full'),field('通知目标',targetChoiceHost,'full'),targetChoiceActions,selectedSummary,customDetails,ruleActions);
    const ruleList=node('div',null,'item-list');rulePanel.body.append(ruleList);
    const ruleEditor=node('details',null,'editor');ruleEditor.append(node('summary','添加或编辑通知规则'));const ruleEditorBody=node('div',null,'editor-content');ruleEditorBody.append(ruleForm);ruleEditor.append(ruleEditorBody);rulePanel.body.append(ruleEditor);
    const grid=node('div',null,'section-grid');grid.append(targetPanel.root,rulePanel.root);view.append(grid);
    view.append(node('div','通知目标与媒体交付目标使用同一份 Telegram 目标列表。禁用 Telegram 平台后，运行时不会发送通知，但网站历史记录仍会保留。','safety-note'));

    let targets=[];let rules=[];let telegramEnabled=null;let extraEvents=[];let editingTarget='';let editingRule='';let ruleNameAuto=true;
    function checkedEvents(){return Array.from(eventHost.querySelectorAll('input:checked')).map(function(control){return control.value;}).concat(extraEvents);}
    function setEvents(values){values=values||[];extraEvents=values.filter(function(value){return !eventDefinitions.some(function(item){return item.id===value;});});Array.from(eventHost.querySelectorAll('input')).forEach(function(control){control.checked=values.indexOf(control.value)>=0;});updateEventSummary();}
    function updateEventSummary(){var labels=checkedEvents().map(function(id){return eventLabelMap[id]||id;});selectedSummary.textContent=labels.length?'将通知：'+labels.join('、'):'尚未选择任何事件';}
    function applyPreset(key){var preset=presetDefinitions[key]||presetDefinitions.custom;if(key!=='custom')setEvents(preset.events);if(ruleNameAuto||!ruleName.value.trim())ruleName.value=preset.name;customDetails.open=key==='custom';}
    function resetTarget(){editingTarget='';targetForm.reset();targetID.value='';targetName.value='';chatID.value='';adminAlert.checked=false;targetSave.textContent='保存并等待验证';targetCancel.hidden=true;targetEditorTitle.textContent='添加 Telegram 目标';targetEditor.open=false;}
    function resetRule(){editingRule='';ruleForm.reset();ruleID.value='';ruleEnabled.checked=true;presetSelect.value='important';ruleNameAuto=true;ruleName.value=presetDefinitions.important.name;ruleSave.textContent='保存通知规则';ruleCancel.hidden=true;setEvents(presetDefinitions.important.events);Array.from(targetChoiceHost.querySelectorAll('input')).forEach(function(control){control.checked=false;});customDetails.open=false;}
    function rebuildTargetChoices(selected){selected=selected||[];targetChoiceHost.replaceChildren();targets.forEach(function(target){const control=input('checkbox');control.value=target.id;control.checked=selected.indexOf(target.id)>=0;control.disabled=!target.enabled||target.verification!=='verified';var text=target.display_name||target.id;if(control.disabled)text+='（未验证或已停用）';else if(target.admin_alert)text+='（管理告警）';targetChoiceHost.append(checkboxField(text,control));});if(!targets.length)targetChoiceHost.append(node('span','暂无 Telegram 目标；可在左侧添加，或到交付管理创建并验证。','muted small'));}
    function selectedTargetIDs(){return Array.from(targetChoiceHost.querySelectorAll('input:checked')).map(function(control){return control.value;});}
    function setTargetIDs(ids){Array.from(targetChoiceHost.querySelectorAll('input')).forEach(function(control){control.checked=(ids||[]).indexOf(control.value)>=0&&!control.disabled;});}
    function editTarget(target){editingTarget=target.id;targetID.value=target.id;targetName.value=target.display_name||'';chatID.value=String(target.chat_id||'');adminAlert.checked=!!target.admin_alert;targetSave.textContent='更新通知目标';targetCancel.hidden=false;targetEditorTitle.textContent='编辑通知目标';targetEditor.open=true;targetEditor.scrollIntoView({behavior:'smooth',block:'start'});}
    function editRule(rule){editingRule=rule.id;ruleID.value=rule.id;ruleName.value=rule.name||'';ruleNameAuto=false;ruleEnabled.checked=!!rule.enabled;var preset=matchingPreset(rule.event_types||[]);presetSelect.value=preset;setEvents(rule.event_types||[]);customDetails.open=preset==='custom';rebuildTargetChoices(rule.target_ids||[]);ruleSave.textContent='更新通知规则';ruleCancel.hidden=false;ruleEditor.open=true;ruleEditor.scrollIntoView({behavior:'smooth',block:'start'});}
    async function load(){const values=await Promise.all([api('accounts/targets'),api('notifications/rules'),optionalAPI('integrations',null)]);targets=values[0]||[];rules=values[1]||[];const telegram=Array.isArray(values[2])?values[2].find(function(item){return item.platform==='telegram';}):null;telegramEnabled=telegram?!!telegram.enabled:null;platformNotice.textContent=telegramEnabled===false?'Telegram 总开关已关闭，当前不会发送通知。':telegramEnabled===null?'无法读取 Telegram 总开关状态，请到平台开关检查。':'Telegram 总开关已开启；频道须验证通过并启用。运行通知按规则发送；Cookie 管理告警优先发往已标记的可用目标。';var selected=editingRule?(rules.find(function(rule){return rule.id===editingRule;})||{}).target_ids:[];rebuildTargetChoices(selected);drawTargets();drawRules();}
    function drawTargets(){
      targetList.replaceChildren();
      targets.forEach(function(target){
        const linked=rules.filter(function(rule){return (rule.target_ids||[]).indexOf(target.id)>=0;});
        const active=linked.filter(function(rule){return rule.enabled;});
        const card=node('article',null,'entity-card notification-target-card');
        const head=node('div',null,'entity-card-head');const copy=node('div');
        copy.append(node('h3',target.display_name||target.id),node('div','Chat '+target.chat_id,'sub mono'));
        const ready=target.enabled&&target.verification==='verified';
        head.append(copy,statusPill(ready?'active':target.verification==='failed'?'failed':'disabled',ready?'目标可用':target.verification==='verified'?'目标已停用':target.verification==='failed'?'验证失败':'待验证'));card.append(head);
        if(!ready)card.append(node('div','此目标当前不能接收通知；以下为已保存的配置。','notification-note'));
        card.append(node('div','管理告警目标标记（如 Cookie 告警）：'+(target.admin_alert?'已开启':'未开启'),'notification-note'));
        card.append(node('div','运行通知：'+active.length+' 条启用规则，'+(linked.length-active.length)+' 条停用规则','notification-heading'));
        if(!linked.length)card.append(node('div','未配置运行通知规则','notification-note'));
        linked.forEach(function(rule){
          const block=node('div',null,'notification-rule-summary');const title=node('div',null,'notification-rule-title');
          title.append(node('strong',rule.name||rule.id),statusPill(rule.enabled?'active':'disabled',rule.enabled?'规则启用':'规则停用'));
          const eventNames=(rule.event_types||[]).map(function(id){return eventLabelMap[id]||id;});
          block.append(title,node('div',eventNames.join('、')||'未选择事件','notification-events'));
          if((rule.target_ids||[]).length>1)block.append(node('div','此规则与其他频道共用，编辑会同时影响这些频道。','notification-note'));
          block.append(button('编辑此规则',function(){editRule(rule);},'secondary small'));card.append(block);
        });
        const actions=node('div',null,'item-actions');const addRule=button('为此频道添加规则',function(){resetRule();rebuildTargetChoices([target.id]);ruleEditor.open=true;ruleEditor.scrollIntoView({behavior:'smooth',block:'start'});},'primary small');addRule.disabled=!ready;actions.append(addRule,button('编辑目标',function(){editTarget(target);},'secondary small'),button('发送验证消息',async function(){try{await api('accounts/targets/'+encodeURIComponent(target.id)+'/verify',{method:'POST'});await load();showNotice(notice,'验证消息发送成功，目标已启用。',false);}catch(error){showNotice(notice,error.message,true);}},'secondary small'),button(target.enabled?'停用':'启用',async function(){try{await api('accounts/targets/'+encodeURIComponent(target.id)+'/enabled',jsonOptions('PUT',{enabled:!target.enabled}));await load();showNotice(notice,'通知目标状态已保存。',false);}catch(error){showNotice(notice,error.message,true);}},'secondary small'),button('删除',async function(){if(!confirm('删除该通知目标？已被规则引用时后端会拒绝。'))return;try{await api('accounts/targets/'+encodeURIComponent(target.id),{method:'DELETE'});await load();showNotice(notice,'通知目标已删除。',false);}catch(error){showNotice(notice,error.message,true);}},'danger small'));card.append(actions);targetList.append(card);
      });
      if(!targets.length)targetList.append(emptyState('暂无通知目标','添加一个 Telegram Chat ID 并发送验证消息，之后规则只需点击选择。'));
    }
    function drawRules(){ruleList.replaceChildren();rules.forEach(function(rule){const card=node('article',null,'entity-card');const head=node('div',null,'entity-card-head');const copy=node('div');copy.append(node('h3',rule.name||rule.id),node('div',(matchingPreset(rule.event_types||[])!=='custom'?presetDefinitions[matchingPreset(rule.event_types||[])].label:'自定义事件')+' · '+(rule.target_ids||[]).length+' 个目标','sub'));head.append(copy,statusPill(rule.enabled?'active':'disabled',rule.enabled?'已启用':'已停用'));card.append(head,node('div',(rule.event_types||[]).map(function(id){return eventLabelMap[id]||id;}).join('、')||'未选择事件','sub'),node('div','目标：'+(rule.target_ids||[]).map(function(id){const target=targets.find(function(item){return item.id===id;});return target?target.display_name:id;}).join('、'),'sub'));const row=node('div',null,'item-actions');row.append(button('编辑',function(){editRule(rule);},'primary small'),button(rule.enabled?'停用':'启用',async function(){try{await api('notifications/rules/'+encodeURIComponent(rule.id),jsonOptions('PUT',Object.assign({},rule,{enabled:!rule.enabled})));await load();showNotice(notice,'通知规则状态已保存。',false);}catch(error){showNotice(notice,error.message,true);}},'secondary small'),button('删除',async function(){if(!confirm('删除通知规则？'))return;try{await api('notifications/rules/'+encodeURIComponent(rule.id),{method:'DELETE'});if(editingRule===rule.id)resetRule();await load();showNotice(notice,'通知规则已删除。',false);}catch(error){showNotice(notice,error.message,true);}},'danger small'));card.append(row);ruleList.append(card);});if(!rules.length)ruleList.append(emptyState('暂无通知规则','选择“关键事件（推荐）”和一个已验证目标即可保存。'));}

    presetSelect.addEventListener('change',function(){applyPreset(presetSelect.value);});
    ruleName.addEventListener('input',function(){ruleNameAuto=false;});
    eventHost.addEventListener('change',function(){presetSelect.value=matchingPreset(checkedEvents());customDetails.open=presetSelect.value==='custom';updateEventSummary();});
    chooseVerified.addEventListener('click',function(){setTargetIDs(targets.filter(function(target){return target.enabled&&target.verification==='verified';}).map(function(target){return target.id;}));});
    chooseAdmin.addEventListener('click',function(){setTargetIDs(targets.filter(function(target){return target.enabled&&target.verification==='verified'&&target.admin_alert;}).map(function(target){return target.id;}));});
    clearTargets.addEventListener('click',function(){setTargetIDs([]);});
    targetForm.addEventListener('submit',async function(event){event.preventDefault();try{const body={id:(editingTarget||targetID.value.trim()||makeID('telegram-target')),platform:'telegram',display_name:targetName.value.trim(),chat_id:Number(chatID.value),admin_alert:adminAlert.checked};await api(editingTarget?'accounts/targets/'+encodeURIComponent(editingTarget):'accounts/targets',jsonOptions(editingTarget?'PUT':'POST',body));resetTarget();await load();showNotice(notice,'通知目标已保存；Chat ID 变化时需要重新验证。',false);}catch(error){showNotice(notice,error.message,true);}});
    ruleForm.addEventListener('submit',async function(event){event.preventDefault();try{var eventTypes=checkedEvents();var targetIDs=selectedTargetIDs();if(!eventTypes.length)throw new Error('请选择至少一个通知事件');if(!targetIDs.length)throw new Error('请选择至少一个已验证通知目标');const body={id:(editingRule||ruleID.value.trim()||makeID('notification-rule')),name:ruleName.value.trim()||(presetDefinitions[presetSelect.value]||presetDefinitions.custom).name,enabled:ruleEnabled.checked,event_types:eventTypes,target_ids:targetIDs};await api(editingRule?'notifications/rules/'+encodeURIComponent(editingRule):'notifications/rules',jsonOptions(editingRule?'PUT':'POST',body));resetRule();await load();showNotice(notice,'通知规则已保存。',false);}catch(error){showNotice(notice,error.message,true);}});
    resetTarget();resetRule();await load();
  }

  async function renderSystem(view) {
    view.replaceChildren(pageHeader());
    const values=await Promise.all([optionalAPI('overview',null),optionalAPI('showroom/overview',null),optionalAPI('system/disk',null)]);
    const data=values[0];const showroom=values[1];const disk=values[2];const tasks=data&&data.tasks||{};
    const stats=node('div',null,'stats');
    stats.append(
      statCard('面板 API',data?'已响应':'状态未知',data?'当前页面与 API 已响应':'任务状态接口暂不可读取',data?'success':'warning'),
      statCard('Showroom 录制摘要',showroom?showroom.status||'状态未知':'暂不可读取',showroom?'更新 '+relativeTime(showroom.updated_at):'无法读取外部录制状态',showroom&&showroom.status==='ready'?'success':showroom&&showroom.status==='stale'?'warning':'danger'),
      statCard('活动任务',data&&data.tasks?(tasks.pending||0)+(tasks.downloading||0)+(tasks.uploading||0):'未知',data&&data.tasks?'待处理、下载和交付':'任务台账暂不可读取',data&&data.tasks?'success':'warning'),
      statCard('失败任务',data&&data.tasks?tasks.failed||0:'未知',data&&data.tasks?'从任务台账读取':'任务台账暂不可读取',data&&data.tasks&&tasks.failed?'danger':data&&data.tasks?'success':'warning','/tasks?failed_only=true'),
      statCard('磁盘剩余',disk&&disk.known?(disk.free_bytes/1073741824).toFixed(1)+' GiB':'未知',disk?'状态：'+(disk.state||'未知'):'磁盘状态暂不可读取',disk&&disk.state==='ok'?'success':'warning')
    );
    view.append(stats);
    const section=panel('运行边界','系统状态只展示现有 API 能确认的信息。','span-12');
    const facts=node('div',null,'entity-facts');
    [['可用空间',disk&&disk.known?(disk.free_bytes/1073741824).toFixed(1)+' GiB':'未知'],['磁盘保护暂停任务',disk&&disk.paused_tasks!==undefined?disk.paused_tasks:'未知'],['媒体待处理',disk&&disk.retained_records!==undefined?disk.retained_records:'未知'],['录制控制','由独立录制器负责'],['自动刷新','60 秒']].forEach(function(entry){const fact=node('div',null,'fact');fact.append(node('span',entry[0]),node('strong',entry[1]));facts.append(fact);});
    section.body.append(facts);view.append(section.root);
  }

  function recordList(title, records, limit, type) {
    const section = node('section'); section.append(node('h4', title));
    const list = node('div', null, 'record-list');
    records.slice(0,limit).forEach(function (record) {
      const row=node('div',null,'record');
      if(type==='download') row.append(node('span',record.result||'—'),node('span',formatDate(record.finished_at)));
      else row.append(node('span',record.kind||'—'),node('span',formatDate(record.at)));
      list.append(row);
    });
    if(!records.length) list.append(node('p','暂无记录','muted small')); section.append(list); return section;
  }
  async function renderShowroom(view, notice, meta, platform) {
    view.replaceChildren(pageHeader([], meta), sourceTabBar());
    try {
      const values=await Promise.all([api('showroom/overview'),optionalAPI('accounts/rooms',[]),optionalAPI('accounts/targets',[]),optionalAPI('source-options?platform=showroom',[]),api('people'),api('sources/registry'),optionalAPI('showroom/rooms',null)]);
      const data=values[0];const rules=values[1]||[];const targets=values[2]||[];const roomOptions=values[3]||[];const people=values[4]||[];const registeredSources=(values[5]||[]).filter(function(source){return source.platform==='showroom'&&source.state!=='archived';});const recorderConfigAvailable=!!(values[6]&&Array.isArray(values[6].rooms));const recorderConfigRooms=recorderConfigAvailable?values[6].rooms:[];
      const roomRuleMap={};rules.filter(function(rule){return (rule.source_platform||'showroom')==='showroom';}).forEach(function(rule){roomRuleMap[rule.room_key]=rule;});const targetMap={};targets.forEach(function(target){targetMap[target.id]=target;});
      const rooms=data.rooms||[];
      const roomOptionMap={};roomOptions.forEach(function(option){roomOptionMap[String(option.account_id||'').toLowerCase()]=option;});
      const selectableRooms=rooms.map(function(room){const key=String(room.room_key||'');const option=roomOptionMap[key.toLowerCase()]||{};return{account_id:key,display_name:room.display_name||option.display_name||key,handle:key};}).filter(function(room){return room.account_id;});
      const recording=rooms.filter(function(room){return room.state==='recording';}).length;
      const idle=rooms.filter(function(room){return room.state==='idle';}).length;
      const missingRule=rooms.filter(function(room){return !roomRuleMap[room.room_key];}).length;
      const stale=data.status==='stale';
      const stats=node('div',null,'stats');
      stats.id='platform-overview';
      stats.append(
        statCard('监控房间',rooms.length,'安全摘要中的房间','success'),
        statCard('录制中',recording,'录制器独立运行',recording?'live':'success'),
        statCard('空闲房间',idle,'当前未录制','success'),
        statCard('数据过期',stale?rooms.length:0,'摘要更新 '+relativeTime(data.updated_at),stale?'warning':'success'),
        statCard('今日成功',data.today&&data.today.downloaded||0,'录制完成记录','success'),
        statCard('今日失败',data.today&&data.today.failed||0,stale?'数据可能不完整':'摘要正常',(data.today&&data.today.failed)?'danger':stale?'warning':'success'),
        statCard('缺少交付规则',missingRule,'仅提示，不影响录制器',missingRule?'warning':'success','/delivery'),
        statCard('最近更新时间',relativeTime(data.updated_at),'Showroom 安全摘要',stale?'warning':'success')
      );view.append(stats,detectionSettingsPanel(platform,data));
      if(data.status!=='ready'){
        const warning=node('div',null,'hero-status');warning.append(node('div','·','hero-orb warning'));
        const copy=node('div');copy.append(node('strong',data.status==='stale'?'Showroom 摘要数据已陈旧':'Showroom 摘要不可用'),node('p','录制器不会被 WebUI 状态影响。请检查摘要文件的更新时间。'));warning.append(copy);view.append(warning);
      }
      const roomCards={};
      function showroomSourceOwner(source){for(var i=0;i<people.length;i++){var person=people[i];if((person.bindings||[]).some(function(binding){return binding.source_id===source.id||(binding.platform==='showroom'&&String(binding.account_id||'').toLowerCase()===String(source.account_id||'').toLowerCase());}))return person;}return null;}
      function showroomRoomKey(raw){var value=String(raw||'').trim();if(!value)throw new Error('请输入 Showroom 房间主页或 room key');var key=value;if(/^https?:\/\//i.test(value)||/^(?:www\.)?showroom-live\.com\//i.test(value)){var parsed=new URL(/^https?:\/\//i.test(value)?value:'https://'+value);var host=parsed.hostname.toLowerCase();if((host!=='showroom-live.com'&&host!=='www.showroom-live.com')||(parsed.protocol!=='https:'&&parsed.protocol!=='http:'))throw new Error('主页链接必须来自 showroom-live.com');var segments=parsed.pathname.split('/').filter(Boolean);if(segments.length===2&&segments[0].toLowerCase()==='r')key=segments[1];else if(segments.length===1)key=segments[0];else throw new Error('主页链接格式无法识别，请填写 room key');}if(!/^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$/.test(key))throw new Error('room key 只能包含英文字母、数字、短横线和下划线');return key;}
      function showroomPersonID(){return'person-'+(globalThis.crypto&&globalThis.crypto.randomUUID?globalThis.crypto.randomUUID():Date.now().toString(36)+'-'+Math.random().toString(36).slice(2,10));}
      const roomPicker=panel('登记 Showroom 房间并关联人物','保存时会把新 room key 安全写入外部 recorder config.json，并保留可恢复副本。此页面不会自动启动录制或重启录制器；新配置要等安全窗口重启后读取。','span-12');
      const roomSelect=select([{value:'',label:'新建 Showroom 房间'}].concat(registeredSources.filter(function(source){return source.enabled!==false&&!showroomSourceOwner(source);}).map(function(source){return{value:source.id,label:(source.display_name||source.account_id)+' · '+source.account_id};})),'');
      const roomLookup=input('text','', 'Showroom 房间主页或 room key');const roomDisplayName=input('text','','房间可读名称');
      const personChoices=[{value:'',label:'请选择人物'}].concat(people.filter(function(person){return person.enabled!==false;}).map(function(person){return{value:person.id,label:person.display_name||person.id};}));personChoices.push({value:'__new__',label:'新建人物…'});
      const roomPerson=select(personChoices,'');const roomNewPersonName=input('text','','新人物名称');const roomNewPersonField=field('新人物名称',roomNewPersonName,'wide');roomNewPersonField.hidden=true;
      const roomForm=node('div',null,'form-grid');roomForm.append(field('选择已登记未绑定房间（可选）',roomSelect,'wide'),field('Showroom 房间主页或 room key',roomLookup,'wide'),field('房间可读名称',roomDisplayName,'wide'),field('关联人物',roomPerson,'wide'),roomNewPersonField);
      const roomActions=node('div',null,'field full item-actions');const roomRegister=button('登记房间并保存人物关联',async function(){
        var createdSource=false;var roomConfigSaved=false;var roomBound=false;var source=null;
        try{
          var key=roomSelect.value?String(roomLookup.value||'').trim():showroomRoomKey(roomLookup.value);
          if(!key)throw new Error('请选择已登记房间或填写新房间主页 / room key');
          source=registeredSources.find(function(item){return item.id===roomSelect.value;})||registeredSources.find(function(item){return item.account_id.toLowerCase()===key.toLowerCase();})||null;
          if(source&&!source.enabled)throw new Error('该来源已停用，不能新增人物绑定。');
          var owner=source?showroomSourceOwner(source):null;var requestedPersonID=roomPerson.value;roomBound=!!owner;
          if(!requestedPersonID)throw new Error('请选择已有或新建人物');
          if(requestedPersonID==='__new__'&&!roomNewPersonName.value.trim())throw new Error('请填写新人物名称');
          if(requestedPersonID&&requestedPersonID!=='__new__'&&!people.some(function(person){return person.id===requestedPersonID;}))throw new Error('所选人物不存在，请刷新后重试');
          if(owner&&requestedPersonID&&(requestedPersonID==='__new__'||requestedPersonID!==owner.id))throw new Error('此房间已绑定给 '+(owner.display_name||owner.id)+'，本页保留现有绑定。');
          if(!source){var displayName=roomDisplayName.value.trim();if(!displayName)throw new Error('请填写房间可读名称');source=await api('sources/registry',jsonOptions('POST',{platform:'showroom',account_id:key,display_name:displayName,target_url:'https://www.showroom-live.com/r/'+encodeURIComponent(key),room_id:key,enabled:true}));createdSource=true;}
          var configResult=await api('showroom/rooms',jsonOptions('POST',{room_key:source.room_id||key}));roomConfigSaved=true;
          if(requestedPersonID==='__new__'){
            var newName=roomNewPersonName.value.trim();
            await api('people',jsonOptions('POST',{id:showroomPersonID(),display_name:newName,aliases:[],enabled:true,bindings:[{id:'binding-'+(globalThis.crypto&&globalThis.crypto.randomUUID?globalThis.crypto.randomUUID():Date.now().toString(36)+'-'+Math.random().toString(36).slice(2,10)),source_id:source.id,platform:'showroom',account_id:source.account_id,handle:source.room_id||source.account_id,display_name:source.display_name||source.account_id,enabled:true}]}));
            roomBound=true;
          }else if(requestedPersonID&&!owner){
            var selectedPerson=people.find(function(person){return person.id===requestedPersonID;});var updatedPerson=Object.assign({},selectedPerson,{aliases:(selectedPerson.aliases||[]).slice(),bindings:(selectedPerson.bindings||[]).map(function(binding){return Object.assign({},binding);})});updatedPerson.bindings.push({id:'binding-'+(globalThis.crypto&&globalThis.crypto.randomUUID?globalThis.crypto.randomUUID():Date.now().toString(36)+'-'+Math.random().toString(36).slice(2,10)),source_id:source.id,platform:'showroom',account_id:source.account_id,handle:source.room_id||source.account_id,display_name:source.display_name||source.account_id,enabled:true});await api('people/'+encodeURIComponent(updatedPerson.id),jsonOptions('PUT',updatedPerson));roomBound=true;
          }
          await renderShowroom(view,notice,meta,platform);var recorderRoom=rooms.find(function(item){return String(item.room_key||'').toLowerCase()===String(source.account_id||'').toLowerCase();});var effective=!!(recorderRoom&&data.status==='ready');var outcome='房间已登记'+(roomBound?'并绑定人物':'')+'；'+(configResult.already_present?'录制器配置原已包含此房间。':'录制器配置已安全写入并留有恢复副本。')+(effective?'新鲜摘要已显示该房间。':'新房间需在无录制和上传时重启录制器后加载；当前摘要尚未确认生效。');showNotice(notice,outcome,false);
        }catch(error){if(createdSource||roomConfigSaved){await renderShowroom(view,notice,meta,platform);var partial=roomConfigSaved?'录制器配置已保存'+(roomBound?'，人物已绑定':'，人物关联尚未完成')+'；录制器仍需在安全窗口重启加载。':'GotoBot 来源已登记，但录制器配置未保存；尚未确认生效。';showNotice(notice,partial+' '+error.message,true);}else showNotice(notice,error.message,true);}finally{roomRegister.disabled=false;}
      },'primary small');roomActions.append(roomRegister);roomForm.append(roomActions);
      roomSelect.addEventListener('change',function(){var selected=registeredSources.find(function(source){return source.id===roomSelect.value;});if(selected){roomLookup.value=selected.account_id;roomLookup.readOnly=true;roomDisplayName.value=selected.display_name||'';roomDisplayName.readOnly=true;}else{roomLookup.value='';roomLookup.readOnly=false;roomDisplayName.value='';roomDisplayName.readOnly=false;}});
      var roomNewPersonManuallyEdited=false;roomNewPersonName.addEventListener('input',function(){roomNewPersonManuallyEdited=true;});roomDisplayName.addEventListener('input',function(){if(roomPerson.value==='__new__'&&!roomNewPersonManuallyEdited)roomNewPersonName.value=roomDisplayName.value;});
      roomPerson.addEventListener('change',function(){roomNewPersonField.hidden=roomPerson.value!=='__new__';if(!roomNewPersonField.hidden){if(!roomNewPersonManuallyEdited)roomNewPersonName.value=roomDisplayName.value.trim();roomNewPersonName.focus();}});
      roomPicker.body.append(roomForm,node('div','“已登记”表示 GotoBot 来源注册表已保存；“已绑定人物”表示人物资料已保存；“已写入录制器配置”表示 room key 已保存到外部 config.json。外部进程启动时读取该配置，需在没有录制或上传时重启；“录制器实际生效”仍以新鲜摘要确认为准。','safety-note'));
      view.append(roomPicker.root);
      const registeredPanel=panel('已登记的 Showroom 房间','已登记、人物归属和录制器摘要分别显示，避免把 GotoBot 登记误当作已开始监控。','span-12');const registeredList=node('div',null,'card-grid');
      registeredSources.forEach(function(source){const owner=showroomSourceOwner(source);const recorderRoom=data.status==='ready'?rooms.find(function(room){return String(room.room_key||'').toLowerCase()===String(source.account_id||'').toLowerCase();}):null;const configIncluded=recorderConfigRooms.some(function(room){return String(room).toLowerCase()===String(source.room_id||source.account_id||'').toLowerCase();});const card=node('article',null,'entity-card');const title=node('div',null,'entity-card-head');title.append(node('h3',source.display_name||source.account_id),statusPill(source.enabled?'active':'disabled',source.enabled?'已登记':'已登记·停用'));card.append(title);card.append(node('div',source.account_id,'item-sub mono'));const facts=node('div',null,'entity-facts');[['登记状态',source.state==='pending_apply'?'已登记·待应用':'已登记'],['已绑定人物',owner?owner.display_name||owner.id:'未绑定人物'],['录制器配置',!recorderConfigAvailable?'配置文件未连接或不可读':configIncluded?'已写入 config.json（需重启加载）':'未写入录制器 config.json'],['录制器实际生效',data.status!=='ready'?'录制器摘要中未确认（摘要不可用或已过期）':recorderRoom?'新鲜摘要已显示·'+(recorderRoom.state==='recording'?'录制中':recorderRoom.state==='idle'?'空闲':recorderRoom.state||'状态未知'):'新鲜摘要尚未显示']].forEach(function(entry){const fact=node('div',null,'fact');fact.append(node('span',entry[0]),node('strong',entry[1]));facts.append(fact);});card.append(facts);if(!owner&&source.enabled){card.append(button('在上方关联人物',function(){roomSelect.value=source.id;roomSelect.dispatchEvent(new Event('change'));roomPicker.root.scrollIntoView({behavior:'smooth',block:'start'});roomPerson.focus();},'secondary small'));}registeredList.append(card);});
      if(!registeredSources.length)registeredList.append(emptyState('尚无已登记房间','输入 Showroom room key 和可读名称后，可以在这里登记并关联人物。'));registeredPanel.body.append(registeredList);view.append(registeredPanel.root);
      const delivery=panel('交付配置','与交付管理共用现有房间规则；本页不建立平行配置。','span-12');
      delivery.root.id='delivery-settings';
      const deliveryFacts=node('div',null,'entity-facts');
      [['可用媒体目标','Telegram、Bilibili、AcFun'],['已有 Showroom 规则',Object.keys(roomRuleMap).length],['缺少规则',missingRule]].forEach(function(entry){const fact=node('div',null,'fact');fact.append(node('span',entry[0]),node('strong',entry[1]));deliveryFacts.append(fact);});
      delivery.actions.append(link('打开交付管理','/delivery','btn secondary small'));delivery.body.append(deliveryFacts);view.append(delivery.root);
      const grid=node('div',null,'room-grid');
      grid.id='monitored-objects';
      rooms.forEach(function(room){
        const rule=roomRuleMap[room.room_key];
        const card=node('article',null,'showroom-card');
        roomCards[String(room.room_key||'').toLowerCase()]=card;
        const head=node('div',null,'room-head');const copy=node('div');copy.append(node('h3',room.display_name||room.room_key||'—'),node('div',room.room_key||'—','sub mono'));
        head.append(copy,statusPill(room.state,room.state==='recording'?'录制中':room.state==='idle'?'空闲':room.state||'未知'));card.append(head);
        const body=node('div',null,'room-body');const facts=node('div',null,'room-facts');
        const deliveryNames=rule&&rule.telegram_enabled?(rule.telegram_target_ids||[]).map(function(id){const target=targetMap[id];return target&&target.display_name||id;}).join('、'):'未配置';
        [['房间下载',(room.downloads||[]).length],['最近结果',room.last_result||'—'],['最后更新',relativeTime(room.last_download_at)],['Telegram 目标',deliveryNames],['交付规则',rule?'已配置':'缺少规则'],['摘要状态',stale?'数据过期':'正常']].forEach(function(entry){const fact=node('div',null,'room-fact');fact.append(node('span',entry[0]),node('strong',entry[1]));facts.append(fact);});body.append(facts);
        const downloads=room.downloads||[];const events=room.events||[];
        const recentGrid=node('div',null,'section-grid');const d=node('div',null,'span-6');d.append(recordList('下载记录',downloads,3,'download'));const e=node('div',null,'span-6');e.append(recordList('运行日志',events,3,'event'));recentGrid.append(d,e);body.append(recentGrid);
        const details=document.createElement('details');details.className='showroom-room-details';details.append(node('summary','展开全部记录'));details.append(recordList('下载记录',downloads,20,'download'),recordList('运行日志',events,30,'event'));body.append(details);
        const roomActions=node('div',null,'item-actions');roomActions.append(link(rule?'编辑交付规则':'配置交付','/delivery?platform=showroom&account='+encodeURIComponent(room.room_key),'btn primary small'),link('管理人物绑定','/people','btn secondary small'));body.append(roomActions);card.append(body);grid.append(card);
      });
      if(!rooms.length)grid.append(emptyState('暂无房间','录制器写入安全摘要后会显示房间。'));view.append(grid);
      const recent=panel('最近记录','Showroom 最近完成的录制摘要','span-12');
      recent.root.id='recent-records';
      recent.body.append(recordList('录制结果',data.recent||data.recent_downloads||[],20,'download'));
      view.append(recent.root);
    }catch(error){showNotice(notice,error.message,true);view.append(emptyState('无法读取 Showroom 摘要',error.message));}
  }

  async function renderEvents(view, notice) {
    view.replaceChildren(pageHeader());
    try{
      const values=await Promise.all([api('events?limit=200'),api('audit'),readAPI('tasks')]);
      const rawEvents=values[0]||[];const taskIDs=new Set((values[2].value||[]).map(function(task){return task.id;}));
      if(values[2].error)view.append(node('div','任务索引读取失败；运行事件仍可查看，但部分任务链接暂不可确认。','safety-note'));
      const filterPanel=panel('事件筛选','运行事件经过脱敏并适当合并，不是原始日志文件','span-12');const filterForm=node('form',null,'form-grid');
      const severity=select([{value:'',label:'全部严重程度'},{value:'failed',label:'错误'},{value:'warning',label:'警告'},{value:'success',label:'成功'}],'');
      const modules=Array.from(new Set(rawEvents.map(function(event){return event.source;}).filter(Boolean))).sort();const moduleFilter=select([{value:'',label:'全部模块'}].concat(modules.map(function(value){return{value:value,label:value};})),'');
      const eventTime=select([{value:'',label:'全部时间'},{value:'24h',label:'最近 24 小时'},{value:'7d',label:'最近 7 天'}],'');
      const eventFilters={severity:severity,module:moduleFilter,time:eventTime};
      filterForm.append(field('严重程度',severity),field('模块',moduleFilter),field('时间',eventTime));const apply=node('div',null,'field full');apply.append(submitButton('应用筛选'));filterForm.append(apply);filterPanel.body.append(filterForm);view.append(filterPanel.root);
      const grid=node('div',null,'section-grid');
      const production=panel('运行事件','下载、录制与交付活动记录','span-7');const feed=node('div',null,'event-feed');production.body.append(feed);
      const audit=panel('管理审计','配置变更与重试操作','span-5');const auditFeed=node('div',null,'event-feed');
      (values[1]||[]).forEach(function(entry){const row=node('div',null,'event-row');row.append(node('div',relativeTime(entry.at),'event-time'),node('span',null,'status-dot'));const copy=node('div',null,'event-body');copy.append(node('strong',entry.action||'operation'),node('p',(entry.subject||'—')+(entry.detail?' · '+entry.detail:'')));row.append(copy);auditFeed.append(row);});
      if(!auditFeed.childNodes.length)auditFeed.append(emptyState('暂无管理审计','配置修改后会留下记录。'));audit.body.append(auditFeed);grid.append(production.root,audit.root);view.append(grid);
      function drawEvents(){
        const now=Date.now();const windowMs=eventFilters.time.value==='24h'?86400000:eventFilters.time.value==='7d'?604800000:0;const merged=new Map();
        rawEvents.filter(function(event){const wanted=eventFilters.severity.value;const severityMatch=!wanted||(wanted==='success'?(event.status==='success'||event.status==='done'||event.status==='downloaded'):wanted==='warning'?(event.status==='warning'||event.status==='uncertain'):event.status===wanted);if(!severityMatch)return false;if(eventFilters.module.value&&event.source!==eventFilters.module.value)return false;if(windowMs&&now-new Date(event.at).getTime()>windowMs)return false;return true;}).forEach(function(event){const key=[event.source,event.stage,event.status,event.subject,event.message].join('|');const existing=merged.get(key);if(existing){existing.count++;}else{merged.set(key,Object.assign({count:1},event));}});
        feed.replaceChildren();Array.from(merged.values()).forEach(function(event){const row=node('div',null,'event-row');row.append(node('div',relativeTime(event.at),'event-time'),node('span',null,'status-dot '+(event.status==='failed'?'danger':event.status==='success'||event.status==='done'?'success':event.status==='warning'?'warning':'')));const copy=node('div',null,'event-body');copy.append(node('strong',(event.source||'system')+' · '+(event.stage||'event')+(event.count>1?' × '+event.count:'')));const subject=taskIDs.has(event.subject)?link(event.subject,'/tasks?q='+encodeURIComponent(event.subject),'mono'):node('span',event.subject||'—');const message=node('p',null,'wrap-text');message.append(subject);if(event.message)message.append(node('span',' · '+event.message));copy.append(message);row.append(copy);feed.append(row);});if(!feed.childNodes.length)feed.append(emptyState('暂无匹配事件','调整严重程度、模块或时间筛选。'));
      }
      filterForm.addEventListener('submit',function(event){event.preventDefault();drawEvents();});drawEvents();
    }catch(error){showNotice(notice,error.message,true);view.append(emptyState('历史记录读取失败','运行事件或管理审计接口读取失败，请检查接口后重试。'));}
  }

  async function renderIntegrations(view, notice) {
    view.replaceChildren(pageHeader());
    const platforms=await api('integrations');const names={telegram:'Telegram',bilibili:'Bilibili',acfun:'AcFun',x:'X',instagram:'Instagram',youtube:'YouTube',showroom:'Showroom',streamlink:'Streamlink'};const descriptions={telegram:'通知与 Telegram 媒体交付运行时总开关。',bilibili:'Bilibili 账号选择、路由与 Showroom 上传开关。',acfun:'AcFun 账号选择、路由与 Showroom 上传开关。',x:'X 来源监控与下载账号选择开关。',instagram:'Instagram 来源监控与下载账号选择开关。',youtube:'YouTube 来源监控与下载账号选择开关。',showroom:'GotoBot 内部 Showroom 消费者开关；外部录制器主开关不在当前源码快照。',streamlink:'通用直播录制器与其统一交付路由总开关。'};
    const grid=node('div',null,'card-grid');platforms.forEach(function(item){const card=node('article',null,'entity-card platform-card');const head=node('div',null,'entity-card-head');const copy=node('div');copy.append(node('h3',names[item.platform]||item.platform),node('div',descriptions[item.platform]||'平台运行时开关','sub'));head.append(copy,statusPill(item.enabled?'active':'disabled',item.enabled?'开关已开启':'开关已关闭'));card.append(head);const detail=node('details',null,'advanced-filters');detail.append(node('summary','查看配置来源和状态'));const facts=node('div',null,'entity-facts');[['配置保存位置',item.persisted_by||'—'],['运行时使用位置',item.enforced_by||'—'],['说明',item.detail||'—'],['更新时间',formatDate(item.updated_at)]].forEach(function(entry){const fact=node('div',null,'fact');fact.append(node('span',entry[0]),node('strong',entry[1]));facts.append(fact);});detail.append(facts);card.append(detail);const controls=node('div',null,'item-actions');const toggle=input('checkbox');toggle.checked=!!item.enabled;toggle.disabled=!item.writable;const label=node('label',null,'toggle-control');label.append(toggle,node('span',item.enabled?'启用':'停用'));toggle.addEventListener('change',async function(){toggle.disabled=true;try{await api('integrations/'+encodeURIComponent(item.platform),jsonOptions('PUT',{enabled:toggle.checked}));showNotice(notice,(names[item.platform]||item.platform)+' 开关已保存。外部服务状态仍需单独核实。',false);await renderIntegrations(view,notice);}catch(error){toggle.checked=!toggle.checked;toggle.disabled=!item.writable;showNotice(notice,error.message,true);}});controls.append(label);if(!item.writable)controls.append(node('span','当前配置源不可写','muted small'));card.append(controls);grid.append(card);});view.append(grid);view.append(node('div','这些开关控制本面板管理的运行门控，不代表外部平台登录或完整业务链已通过验证。Showroom 录制器由独立服务管理。','safety-note'));await renderQQLinkSettings(view,notice);
  }

  async function renderQQLinkSettings(view, notice) {
    var data;
    try { data = await api('integrations/qq-link'); }
    catch (error) { view.append(emptyState('QQ LINK 设置不可用', '读取现有 QQ LINK 配置或网关状态失败；没有修改配置。')); return; }
    var section = panel('QQ LINK 转发机器人', '使用采集器共享缓存投递到已绑定的 QQ 群，与 Telegram 路由分开运行。', 'span-12');
    var runtime = data.runtime || {};
    var runtimeNames = {connected:'QQ 网关已连接', disconnected:'QQ 网关已断开', disabled:'配置已停用', not_started:'采集来源未启用，运行时未启动', unknown:'运行状态未知'};
    var heading = node('div', null, 'entity-card-head');
    heading.append(node('div', runtimeNames[runtime.state] || runtimeNames.unknown, 'item-title'), statusPill(runtime.state === 'connected' ? 'active' : runtime.state === 'disconnected' ? 'warning' : 'unknown', runtimeNames[runtime.state] || runtimeNames.unknown));
    section.body.append(heading);
    if (!data.configured) {
      section.body.append(emptyState('QQ LINK 配置文件不存在', '面板不会创建不完整的 QQ 凭据文件。先按现有 QQ LINK 启动契约初始化配置后，这里即可读取和管理。'));
      view.append(section.root);
      return;
    }
    var runtimeFacts = node('div', null, 'entity-facts');
    [['最近心跳', formatDate(runtime.heartbeat_ack_at)], ['状态更新时间', formatDate(runtime.observed_at)], ['运行错误', runtime.last_error || '无'], ['保存配置更新时间', formatDate(data.updated_at)], ['目标模式', data.legacy_single_group ? '旧版单群配置' : '多群配置'], ['运行配置变化', data.restart_required ? '已修改，等待重启生效' : '与启动配置一致']].forEach(function (entry) {
      var fact = node('div', null, 'fact'); fact.append(node('span', entry[0]), node('strong', entry[1])); runtimeFacts.append(fact);
    });
    section.body.append(runtimeFacts);
    if (runtime.last_error) section.body.append(node('div', '网关最近错误：' + runtime.last_error, 'safety-note wrap-text'));
    var form = node('form', null, 'form-grid');
    var enabled = input('checkbox'); enabled.checked = !!data.enabled;
    var appID = input('text'); appID.value = data.app_id || ''; appID.autocomplete = 'off';
    var secret = input('password'); secret.value = ''; secret.autocomplete = 'new-password'; secret.placeholder = '留空保留现有凭据';
    var secretState = node('div', data.secret_configured ? 'Secret 已配置；不会回显。填写新值可替换。' : '尚未配置 Secret。启用 QQ LINK 前需要填写。', 'muted small');
    form.append(checkboxField('启用 QQ LINK', enabled), field('QQ 应用 App ID', appID, 'wide'));
    var secretField = field('QQ 客户端 Secret', secret, 'wide'); secretField.append(secretState); form.append(secretField);
    var targetInputs = [];
    function roomText(rooms) { return Object.keys(rooms || {}).sort().map(function (platform) { return platform + ':' + (rooms[platform] || []).join(','); }).join('; '); }
    function baselineText(baselines) { return Object.keys(baselines || {}).sort().map(function (key) { return key + '=' + baselines[key]; }).join('; '); }
    (data.targets || []).forEach(function (target) {
      var card = node('article', null, 'entity-card qq-link-target');
      var copy = node('div'); copy.append(node('h4', target.group_number || target.id), node('div', target.bound ? '群已绑定；绑定由 QQ 群内指令完成' : '等待在 QQ 群内完成绑定', 'sub'));
      var groupPermission = runtime.active_allowed_by_group && target.group_number ? runtime.active_allowed_by_group[target.group_number] : undefined;
      if (groupPermission === undefined && data.legacy_single_group) groupPermission = runtime.active_allowed;
      var permissionText = groupPermission === true ? '主动消息允许' : groupPermission === false ? '主动消息未授权' : '群权限未知';
      var groupHead = node('div', null, 'entity-card-head'); groupHead.append(copy, statusPill(groupPermission === true ? 'active' : groupPermission === false ? 'warning' : 'unknown', permissionText));
      var groupEnabled = input('checkbox'); groupEnabled.checked = !!target.enabled;
      var rooms = node('textarea'); rooms.rows = 2; rooms.value = roomText(target.source_rooms); rooms.autocomplete = 'off';
      var baselines = node('textarea'); baselines.rows = 2; baselines.value = baselineText(target.baseline_ids); baselines.autocomplete = 'off';
      var notBefore = input('text'); notBefore.placeholder = '可选 RFC3339 时间，例如 2026-11-03T12:00:00Z';
      if (target.not_before && !String(target.not_before).startsWith('0001-')) notBefore.value = target.not_before;
      card.append(groupHead);
      if (!data.legacy_single_group) card.append(checkboxField('此 QQ 群启用转发', groupEnabled));
      card.append(field('转发来源房间（joylink:ID,ID; melink:ID）', rooms, 'full'), field('历史起始 ID（平台:房间=ID）', baselines, 'full'), field('最早允许转发时间', notBefore, 'full'));
      targetInputs.push({target:target, enabled:groupEnabled, rooms:rooms, baselines:baselines, notBefore:notBefore});
      form.append(card);
    });
    var warning = node('div', '来源房间和历史起始 ID 控制转发范围与回溯边界；修改后需重启 GotoBot。修改起始 ID 可能跳过或重放历史内容。群绑定 ID 不在此编辑，仍通过现有 QQ 群内绑定流程管理。', 'safety-note wrap-text');
    form.append(warning);
    var actions = node('div', null, 'field full toolbar'); actions.append(submitButton('保存 QQ LINK 设置')); form.append(actions);
    form.addEventListener('submit', async function (event) {
      event.preventDefault();
      function parseRooms(raw) {
        var result = {};
        String(raw || '').split(/[;\n]+/).forEach(function (part) {
          part = part.trim(); if (!part) return;
          var colon = part.indexOf(':'); if (colon < 1) throw new Error('来源房间格式应为 joylink:ID,ID; melink:ID');
          var platform = part.slice(0, colon).trim();
          if (platform !== 'joylink' && platform !== 'melink') throw new Error('QQ 来源只支持 joylink 和 melink');
          var ids = part.slice(colon + 1).split(',').map(function (value) { return value.trim(); }).filter(Boolean);
          if (!ids.length) throw new Error('每个来源平台至少需要一个房间 ID');
          result[platform] = (result[platform] || []).concat(ids);
        });
        return result;
      }
      function parseBaselines(raw) {
        var result = {};
        String(raw || '').split(/[;\n]+/).forEach(function (part) {
          part = part.trim(); if (!part) return;
          var equal = part.indexOf('='); if (equal < 1) throw new Error('历史起始 ID 格式应为 joylink:房间=数字 ID');
          var key = part.slice(0, equal).trim(), value = part.slice(equal + 1).trim();
          if (!/^\d+$/.test(value) || Number(value) <= 0) throw new Error('历史起始 ID 必须是正整数');
          result[key] = value;
        });
        return result;
      }
      try {
        var targets = targetInputs.map(function (item) {
          var row = {id:item.target.id, enabled:item.enabled.checked, source_rooms:parseRooms(item.rooms.value), baseline_ids:parseBaselines(item.baselines.value)};
          if (item.notBefore.value.trim()) {
            var date = new Date(item.notBefore.value.trim());
            if (Number.isNaN(date.getTime())) throw new Error('最早允许转发时间必须是有效时间');
            row.not_before = date.toISOString();
          } else row.clear_not_before = true;
          return row;
        });
        var result = await api('integrations/qq-link', jsonOptions('PUT', {enabled:enabled.checked, app_id:appID.value.trim(), client_secret:secret.value, targets:targets}));
        secret.value = '';
        showNotice(notice, result.restart_required ? 'QQ LINK 配置已安全保存；重启 GotoBot 后生效。运行状态仍按网关心跳单独显示。' : 'QQ LINK 配置已保存。', false);
        await renderIntegrations(view, notice);
      } catch (error) { showNotice(notice, error.message, true); }
    });
    section.body.append(form);
    if (data.changes_require_restart) section.body.append(node('div', 'QQ LINK 在 GotoBot 启动时读取配置，不支持热加载。面板保存不会立即改变当前运行中的机器人。', 'safety-note'));
    view.append(section.root);
  }

  async function appendP3Integration(view, notice) {
    const section=document.createElement('details');section.id='p3';section.className='editor';
    section.append(node('summary','P3 实验配置'));
    const content=node('div',null,'editor-content');
    const warning=node('div','实验配置不代表真实二维码登录、cookie 迁移或 B站 / AcFun 上传已经启用。','safety-note');content.append(warning);
    const grid=node('div',null,'section-grid');
    const accountsPanel=panel('B站实验账号','不保存 cookie 到后台状态','span-7');const form=node('form',null,'form-grid');const id=input('text');const display=input('text');const enabled=input('checkbox');enabled.checked=true;form.append(field('账号标识',id,'wide'),field('显示名',display,'wide'),checkboxField('启用',enabled));const saveWrap=node('div',null,'field full');saveWrap.append(submitButton('登记实验账号'));form.append(saveWrap);accountsPanel.body.append(form);const accountHost=node('div');accountHost.style.marginTop='14px';accountsPanel.body.append(accountHost);
    const preview=panel('生效配置预览','只读查看组合与房间的合并结果','span-5');const controls=node('form',null,'form-grid');const group=input('text');const room=input('text');controls.append(field('组合',group,'full'),field('房间',room,'full'));const previewButton=submitButton('预览','secondary');const previewAction=node('div',null,'field full');previewAction.append(previewButton);controls.append(previewAction);const resultText=node('pre','尚未预览','code-block');preview.body.append(controls,resultText);grid.append(accountsPanel.root,preview.root);content.append(grid);section.append(content);view.append(section);
    async function loadAccounts(){try{const data=await api('p3/accounts');accountHost.replaceChildren();const cards=node('div',null,'card-grid');data.forEach(function(account){const card=node('article',null,'entity-card');const head=node('div',null,'entity-card-head');const copy=node('div');copy.append(node('h3',account.display_name),node('div',account.id,'sub mono'));head.append(copy,statusPill(account.status));card.append(head);cards.append(card);});if(!data.length)cards.append(emptyState('暂无实验账号','这里不会执行真实上传。'));accountHost.append(cards);}catch(error){accountHost.replaceChildren(emptyState('P3 配置不可用',error.message));}}
    form.addEventListener('submit',async function(event){event.preventDefault();try{await api('p3/accounts',jsonOptions('POST',{id:id.value.trim(),display_name:display.value.trim(),enabled:enabled.checked,status:'unconfigured'}));form.reset();showNotice(notice,'实验账号已登记',false);await loadAccounts();}catch(error){showNotice(notice,error.message,true);}});
    controls.addEventListener('submit',async function(event){event.preventDefault();try{const data=await api('p3?group='+encodeURIComponent(group.value.trim())+'&room='+encodeURIComponent(room.value.trim()));resultText.textContent=JSON.stringify(data.effective,null,2);}catch(error){showNotice(notice,error.message,true);}});await loadAccounts();
  }

async function renderIdentitySource(view, notice, meta, platform) {
    var platformID = platform.id;
    var values = await Promise.all([
      optionalAPI('sources/' + platformID, null),
      optionalAPI('source-options?platform=' + encodeURIComponent(platformID), null),
      optionalAPI('people', null)
    ]);
    var settingsAvailable=!!values[0], identitiesAvailable=Array.isArray(values[1])&&Array.isArray(values[2]);
    var settings = values[0] || {};
    var options = values[1] || [];
    var people = values[2] || [];
    view.replaceChildren(pageHeader([], meta), sourceTabBar());
    if(!identitiesAvailable){view.append(emptyState('监控身份暂不可用','人物或来源接口读取失败，请刷新后重试。现有配置未被更改。'));return;}
    if(!settingsAvailable)view.append(node('div','检测设置读取失败，平台状态暂未确认；身份列表仍可查看。','safety-note'));

    function stableID(prefix) {
      if (window.crypto && window.crypto.randomUUID) return prefix + '-' + window.crypto.randomUUID();
      return prefix + '-' + Date.now().toString(36) + '-' + Math.random().toString(36).slice(2,10);
    }
    function optionTitle(option) { return option.display_name || option.handle || option.account_id; }
    function personFor(option) { return people.find(function(person){return person.id === option.person_id;}); }
    function numericChoices(values, current, suffix) {
      var out=values.map(function(value){return{value:String(value),label:String(value)+(suffix||'')};});
      var wanted=String(current===undefined||current===null?'':current);
      if(wanted&&!out.some(function(item){return item.value===wanted;}))out.push({value:wanted,label:wanted+(suffix||'')+'（当前值）'});
      return out;
    }

    var overview = panel('平台概览', platform.description, 'span-12');
    overview.root.id = 'platform-overview';
    var overviewFacts = node('div', null, 'entity-facts');
    var activeCount = options.filter(function(option){return option.enabled;}).length;
    [
      ['平台状态', !settingsAvailable ? '未确认' : settings.enabled === false ? '已停用' : '已启用'],
      ['监控身份', options.length + ' 个'],
      ['标记启用', activeCount + ' 个'],
      ['身份来源', '来源注册表 / People / Runtime'],
      ['登录凭据', '服务器安全配置管理，本页不显示']
    ].forEach(function(entry){var fact=node('div',null,'fact');fact.append(node('span',entry[0]),node('strong',entry[1]));overviewFacts.append(fact);});
    overview.body.append(overviewFacts, node('div','监控对象与登录账号已分离：这里管理要监控的人物身份；Cookie、Token 和文件路径由服务器运维配置管理。','safety-note'));
    view.append(overview.root);

    var identities = panel('监控对象', '可在这里直接新增、编辑、启停或解除 ' + platformAlias(platformID) + ' 身份，不必跳到其他页面手工修改技术字段。', 'span-12');
    identities.root.id = 'monitored-objects';
    var listHost = node('div', null, 'card-grid'); identities.body.append(listHost);
    var editor = node('details', null, 'editor'); var editorSummary=node('summary','添加 ' + platformAlias(platformID) + ' 监控身份');editor.append(editorSummary);
    var editorContent = node('div', null, 'editor-content');
    var form = node('form', null, 'form-grid');
    var personChoices = [{value:'',label:'请选择人物'}].concat(people.map(function(person){return {value:person.id,label:person.display_name + (person.enabled ? '' : '（人物已停用）')};})).concat([{value:'__new__',label:'新建人物…'}]);
    var personSelect = select(personChoices, '');
    var newPersonName = input('text', '', '人物显示名称');
    var newPersonField = field('新人物名称', newPersonName, 'wide'); newPersonField.hidden = true;
    var identityInput = input('text', '', identityInputPlaceholder(platformID));
    var resolveButton = button('自动识别', null, 'secondary small');
    var resolutionHost = node('div', null, 'item-row identity-resolution');
    var displayAlias = input('text', '', '可选；留空时使用平台显示名称');
    var accountID = input('text', '', '自动识别后生成'); accountID.readOnly = true;
    var handle = input('text', '', '自动识别后生成'); handle.readOnly = true;
    var enabled = input('checkbox'); enabled.checked = true;
    var resolution = null; var dirty = true; var manualMode = false; var aliasAuto = true;
    var editingBindingID='';var editingPersonID='';
    var optionalSettings = node('details', null, 'showroom-room-details'); optionalSettings.append(node('summary','可选设置'));
    var optionalBody = node('div', null, 'form-grid'); optionalBody.append(field('页面显示别名',displayAlias,'wide')); optionalSettings.append(optionalBody);
    var advanced = node('details', null, 'showroom-room-details'); advanced.append(node('summary','高级信息'));
    var advancedBody = node('div', null, 'form-grid'); var manualToggle = button('无法自动识别？手动填写高级信息', null, 'secondary small'); advancedBody.append(field('现有账号键（X/IG 可为用户名）',accountID,'wide'),field('运行时定位',handle,'wide'),manualToggle); advanced.append(advancedBody);
    function applyResolution(next){resolution=next;dirty=false;accountID.value=next&&next.account_id||'';handle.value=next&&next.handle||next&&next.account_id||'';if(next&&(aliasAuto||!displayAlias.value))displayAlias.value=next.display_name||next.handle||next.account_id||'';renderIdentityResolution(resolutionHost,resolution,false,'');}
    async function resolveCurrent(){var value=identityInput.value.trim();if(!value)throw new Error('请输入账号、主页链接或用户名');resolveButton.disabled=true;renderIdentityResolution(resolutionHost,null,true,'');try{var next=await resolveSourceIdentity(platformID,value);applyResolution(next);return next;}catch(error){resolution=null;dirty=true;renderIdentityResolution(resolutionHost,null,false,error.message);throw error;}finally{resolveButton.disabled=false;}}
    identityInput.addEventListener('input',function(){dirty=true;resolution=null;if(aliasAuto)displayAlias.value='';accountID.value='';handle.value='';renderIdentityResolution(resolutionHost,null,false,'');});
    displayAlias.addEventListener('input',function(){aliasAuto=false;});
    resolveButton.addEventListener('click',function(){resolveCurrent().catch(function(error){showNotice(notice,error.message,true);});});
    manualToggle.addEventListener('click',function(){manualMode=!manualMode;accountID.readOnly=!manualMode;handle.readOnly=!manualMode;manualToggle.textContent=manualMode?'退出手动填写':'无法自动识别？手动填写高级信息';if(manualMode){advanced.open=true;showNotice(notice,'手动填写不会验证平台身份，请确认稳定 ID 和运行时定位正确。',false);}});
    form.append(field('绑定到人物',personSelect,'wide'),newPersonField,field('账号、主页链接或用户名',identityInput,'wide'));
    var resolveActions = node('div',null,'field full item-actions');resolveActions.append(resolveButton);form.append(resolveActions,resolutionHost,checkboxField('启用监控',enabled),optionalSettings,advanced);
    var addActions = node('div',null,'field full item-actions');var identitySave=submitButton('自动识别并保存');var cancelIdentityEdit=button('取消编辑',function(){resetIdentityEditor();},'secondary');cancelIdentityEdit.hidden=true;addActions.append(cancelIdentityEdit,identitySave);form.append(addActions);
    editorContent.append(form);editor.append(editorContent);identities.body.append(editor);view.append(identities.root);
    renderIdentityResolution(resolutionHost,null,false,'');
    personSelect.addEventListener('change',function(){newPersonField.hidden=personSelect.value!=='__new__';if(!newPersonField.hidden)newPersonName.focus();});

    function resetIdentityEditor(){
      editingBindingID='';editingPersonID='';editorSummary.textContent='添加 '+platformAlias(platformID)+' 监控身份';personSelect.disabled=false;personSelect.value='';newPersonName.value='';newPersonField.hidden=true;identityInput.value='';displayAlias.value='';accountID.value='';handle.value='';enabled.checked=true;resolution=null;dirty=true;manualMode=false;aliasAuto=true;accountID.readOnly=true;handle.readOnly=true;manualToggle.textContent='无法自动识别？手动填写高级信息';optionalSettings.open=false;advanced.open=false;cancelIdentityEdit.hidden=true;identitySave.textContent='自动识别并保存';renderIdentityResolution(resolutionHost,null,false,'');editor.open=false;
    }
    function editBinding(option){
      var person=personFor(option);if(!person){showNotice(notice,'找不到绑定人物，无法编辑',true);return;}
      editingBindingID=option.binding_id;editingPersonID=person.id;editorSummary.textContent='编辑：'+optionTitle(option);personSelect.value=person.id;personSelect.disabled=true;newPersonField.hidden=true;identityInput.value=option.handle||option.account_id;displayAlias.value=option.display_name||option.handle||option.account_id;enabled.checked=option.enabled!==false;aliasAuto=false;manualMode=false;accountID.readOnly=true;handle.readOnly=true;manualToggle.textContent='无法自动识别？手动填写高级信息';applyResolution({platform:platformID,platform_label:platformAlias(platformID),account_id:option.account_id,handle:option.handle||option.account_id,display_name:option.display_name||option.handle||option.account_id,verified:false,provider:'stored'});cancelIdentityEdit.hidden=false;identitySave.textContent='更新监控身份';editor.open=true;editor.scrollIntoView({behavior:'smooth',block:'start'});
    }
    async function removeBinding(option) {
      var person = personFor(option);
      if (!person) { showNotice(notice,'找不到绑定人物，无法解除',true); return; }
      if (!confirm('解除 ' + person.display_name + ' 的 ' + platformAlias(platformID) + ' 身份 ' + optionTitle(option) + '？')) return;
      var next = Object.assign({}, person, {bindings:(person.bindings||[]).filter(function(binding){return binding.id !== option.binding_id;})});
      try { await api('people/' + encodeURIComponent(person.id), jsonOptions('PUT', next)); showNotice(notice,'绑定已解除；下一监控周期不再调度该身份。',false); await renderIdentitySource(view,notice,meta,platform); } catch(error){showNotice(notice,error.message,true);}
    }
    function drawIdentities() {
      listHost.replaceChildren();
      options.forEach(function(option){
        var card=node('article',null,'entity-card');var person=personFor(option);var head=node('div',null,'entity-card-head');var copy=node('div');
        copy.append(node('h3',optionTitle(option)),node('div',platformAlias(platformID)+(option.handle?' · '+option.handle:'')+(person?' · '+person.display_name:''),'sub'));
        var identityStatus = sourceConfigurationStatus(option);
        head.append(copy,statusPill(identityStatus.tone,identityStatus.label));card.append(head);if(option.runtime)card.append(node('div',sourceRuntimeControlText(option),'item-sub'));
        var facts=node('div',null,'entity-facts');[['人物',person&&person.display_name||'未绑定'],['平台别名',platformAlias(platformID)],['账号标识',option.account_id],['运行时访问名',option.handle||option.account_id],['配置开关',option.enabled?'启用':'停用']].forEach(function(entry){var fact=node('div',null,'fact');fact.append(node('span',entry[0]),node('strong',entry[1]));facts.append(fact);});card.append(facts);
        var actions=node('div',null,'item-actions');actions.style.marginTop='10px';
        if(person){actions.append(button('编辑绑定',function(){editBinding(option);},'primary small'),link('编辑人物','/people/'+encodeURIComponent(option.person_id),'btn secondary small'));}
        else actions.append(link('关联人物','/delivery?platform='+encodeURIComponent(platformID)+'&account='+encodeURIComponent(option.account_id),'btn secondary small'));
        actions.append(link('配置交付','/delivery?platform='+encodeURIComponent(platformID)+'&account='+encodeURIComponent(option.account_id),'btn secondary small'));
        if(person)actions.append(button('解除绑定',function(){removeBinding(option);},'danger small'));
        card.append(actions);listHost.append(card);
      });
      if(!options.length)listHost.append(emptyState('暂无 '+platformAlias(platformID)+' 监控身份','点击“添加监控身份”，选择人物并填写平台账号。无需填写 Cookie 文件路径。'));
    }
    drawIdentities();

    form.addEventListener('submit',async function(event){
      event.preventDefault();
      try{
        if(manualMode){var manualID=accountID.value.trim();if(!manualID)throw new Error('手动模式必须填写内部账号键');applyResolution({platform:platformID,platform_label:platformAlias(platformID),account_id:manualID,handle:handle.value.trim()||manualID,display_name:displayAlias.value.trim()||handle.value.trim()||manualID,verified:false,provider:'manual'});}else if(!resolution||dirty){await resolveCurrent();}
        var id=resolution.account_id;var runtimeHandle=resolution.handle||id;
        var registrySource=await ensureRegistrySource(platformID,resolution,'sources/registry');
        var occupied=options.find(function(option){return option.source_id===registrySource.id&&option.person_id&&option.person_id!==editingPersonID;});if(occupied)throw new Error('该来源已绑定到人物 '+(occupied.person_display_name||occupied.person_id)+'，请编辑现有绑定。');
        if(editingBindingID){
          var editPerson=people.find(function(item){return item.id===editingPersonID;});if(!editPerson)throw new Error('原绑定人物不存在');
          editPerson=Object.assign({},editPerson,{bindings:(editPerson.bindings||[]).slice()});
          var duplicateEdit=editPerson.bindings.some(function(binding){return binding.id!==editingBindingID&&binding.platform===platformID&&String(binding.account_id).toLowerCase()===String(id).toLowerCase();});if(duplicateEdit)throw new Error('该人物已经绑定这个平台账号');
          var found=false;editPerson.bindings=editPerson.bindings.map(function(binding){if(binding.id!==editingBindingID)return binding;found=true;return{id:binding.id,source_id:registrySource.id,platform:platformID,account_id:id,handle:runtimeHandle,display_name:displayAlias.value.trim()||resolution.display_name||runtimeHandle,enabled:enabled.checked};});if(!found)throw new Error('原绑定已经不存在，请刷新页面后重试');
          await api('people/'+encodeURIComponent(editPerson.id),jsonOptions('PUT',editPerson));showNotice(notice,'监控身份已更新。',false);await renderIdentitySource(view,notice,meta,platform);return;
        }
        var personID=personSelect.value;var person;
        if(personID==='__new__'){
          var name=newPersonName.value.trim();if(!name)throw new Error('请填写新人物名称');
          person={id:stableID('person'),display_name:name,enabled:true,aliases:[],bindings:[]};
        }else{
          person=people.find(function(item){return item.id===personID;});
          if(!person)throw new Error('请选择人物');
          person=Object.assign({},person,{bindings:(person.bindings||[]).slice()});
        }
        var duplicate=(person.bindings||[]).some(function(binding){return binding.platform===platformID&&String(binding.account_id).toLowerCase()===String(id).toLowerCase();});if(duplicate)throw new Error('该人物已经绑定这个平台账号');
        person.bindings.push({id:stableID('binding'),source_id:registrySource.id,platform:platformID,account_id:id,handle:runtimeHandle,display_name:displayAlias.value.trim()||resolution.display_name||runtimeHandle,enabled:enabled.checked});
        var method=personID==='__new__'?'POST':'PUT';var path=personID==='__new__'?'people':'people/'+encodeURIComponent(person.id);
        await api(path,jsonOptions(method,person));showNotice(notice,'监控身份已保存；人物绑定将由监控程序读取。',false);await renderIdentitySource(view,notice,meta,platform);
      }catch(error){showNotice(notice,error.message,true);}
    });

    var settingsPanel=panel('检测设置','常用参数直接选择；登录 Cookie、Token 和文件路径不会在页面中出现或被覆盖。','span-12');settingsPanel.root.id='detection-settings';
    var settingsForm=node('form',null,'form-grid');var platformEnabled=input('checkbox');platformEnabled.checked=settings.enabled!==false;
    var fetchInput=select(numericChoices([3,5,8,10,20,50,100],settings.fetch_limit||8,' 条'),String(settings.fetch_limit||8));
    var cooldownInput=select(numericChoices([15,30,60,120,360,999],settings.cooldown_minutes||60,' 分钟'),String(settings.cooldown_minutes||60));
    settingsForm.append(checkboxField('启用 '+platformAlias(platformID),platformEnabled),field('每次获取条数',fetchInput,'compact'),field('失败冷却',cooldownInput,'compact'));
    var settingsActions=node('div',null,'field full');settingsActions.append(submitButton('保存检测设置'));settingsForm.append(settingsActions);settingsPanel.body.append(settingsForm,node('div','凭据由服务器安全配置管理。保存此表单时使用 preserve_accounts，不会清空或改写现有 Cookie/Token 账号配置。','safety-note'));view.append(settingsPanel.root);
    if(!settingsAvailable){settingsForm.hidden=true;settingsPanel.body.append(emptyState('检测设置暂不可用','无法读取当前配置，请刷新后再编辑。'));}
    settingsForm.addEventListener('submit',async function(event){event.preventDefault();if(!settingsAvailable)return;try{await api('sources/'+platformID,jsonOptions('PUT',{enabled:platformEnabled.checked,fetch_limit:Number(fetchInput.value),cooldown_minutes:Number(cooldownInput.value),preserve_accounts:true}));showNotice(notice,platformAlias(platformID)+' 检测设置已保存',false);await renderIdentitySource(view,notice,meta,platform);}catch(error){showNotice(notice,error.message,true);}});

    var deliveryPanel=panel('交付配置','该平台的每个人物或账号都可以单独绑定 Telegram、B站或 AcFun，并设置自己的命名规则。','span-12');deliveryPanel.root.id='delivery-settings';deliveryPanel.body.append(link('打开多平台交付规则','/delivery','btn secondary'));view.append(deliveryPanel.root);
    await renderCollectorEvidenceSummary(view,platform);
  };

  async function renderXSource(view, notice, meta, platform) { return renderIdentitySource(view, notice, meta, platform); };
  async function renderInstagramSource(view, notice, meta, platform) { return renderIdentitySource(view, notice, meta, platform); };
  async function renderYoutubeSource(view, notice, meta, platform) { return renderIdentitySource(view, notice, meta, platform); };

  async function renderTargetsSource(view, notice, meta, platform) {
    var data=await optionalAPI('sources/targets',{people:[],targets:[]});
    view.replaceChildren(pageHeader([],meta),sourceTabBar());
    var section=panel('兼容目标视图','监控目标已经迁移到 People 人物与平台身份。这里仅显示 Python 旧监控器的兼容投影。','span-12');section.root.id='platform-overview';
    var actions=node('div',null,'toolbar');actions.append(link('打开人物管理','/people','btn primary'),link('查看来源平台','/sources','btn secondary'));section.body.append(actions);view.append(section.root);
    var legacy=panel('旧 targets 投影','由 People 自动生成，不应在这里单独编辑。','span-12');legacy.root.id='monitored-objects';var list=node('div',null,'item-list');(data.targets||[]).forEach(function(target){var row=node('div',null,'item-row');var main=node('div',null,'item-main');main.append(node('div',target.name,'item-title'),node('div','X: '+(target.x_username||'—')+' · Instagram: '+(target.ins_username||'—'),'item-sub'));row.append(main,statusPill(target.enabled===false?'disabled':'active'));list.append(row);});if(!list.childNodes.length)list.append(emptyState('暂无兼容目标','请在 People 中新增人物和平台身份。'));legacy.body.append(list);view.append(legacy.root);
    view.append(sourceEmptyPanel('detection-settings','检测设置','请进入具体平台设置。','请选择平台','X、Instagram、YouTube 分别管理检测频率。'));
    view.append(sourceEmptyPanel('delivery-settings','交付配置','请在统一交付页面配置。','统一管理','前往交付管理设置 Telegram、B站、AcFun 和命名规则。'));
    view.append(sourceEmptyPanel('recent-records','最近记录','兼容视图不产生独立事件。','暂无',''));
  };

  async function draw(shell) {
    if(routeKey==='overview') await renderOverview(shell.content,shell.notice);
    else if(routeKey==='tasks') await renderTasks(shell.content,shell.notice);
    else if(routeKey==='recordings') await renderRecordings(shell.content,shell.notice);
    else if(routeKey==='sources') await renderSources(shell.content,shell.notice);
    else if(routeKey==='source') await renderSource(shell.content,shell.notice);
    else if(routeKey==='people') await renderPeopleRegistry(shell.content,shell.notice);
    else if(routeKey==='person') await renderPerson(shell.content,shell.notice);
    else if(routeKey==='delivery') await renderDelivery(shell.content,shell.notice);
    else if(routeKey==='notifications') await renderNotifications(shell.content,shell.notice);
    else if(routeKey==='history') await renderEvents(shell.content,shell.notice);
    else if(routeKey==='accounts') await renderAccounts(shell.content,shell.notice);
    else if(routeKey==='integrations') await renderIntegrations(shell.content,shell.notice);
    else await renderSystem(shell.content,shell.notice);
  }
  function refreshBlocked(shell) {
    // Never yank the page out from under an interacting user.
    if (document.hidden) return true;
    if (shell.content.querySelector('details[open]')) return true;
    const active = document.activeElement;
    return !!(active && shell.content.contains(active) && /^(INPUT|SELECT|TEXTAREA|BUTTON)$/.test(active.tagName));
  }
  async function run() {
    const shell=layout();
    try {
      await draw(shell);
      initialRenderDone = true;
    } catch(error) {
      showNotice(shell.notice,error.message,true);
      shell.content.append(emptyState('页面加载失败',error.message));
    }
    if(collectorStreamRoute && typeof window.EventSource === 'function') {
      const stream = new window.EventSource(apiBase + 'collectors/stream');
      let streamRefreshRunning = false;
      stream.addEventListener('collectors', async function (event) {
        if (refreshBlocked(shell) || streamRefreshRunning) return;
        try {
          liveCollectorOverview = JSON.parse(event.data || '{}');
        } catch (_) {
          return;
        }
        streamRefreshRunning = true;
        try {
          await draw(shell);
        } catch (_) { /* keep the currently rendered shell on transient errors */
        } finally {
          streamRefreshRunning = false;
        }
      });
      window.addEventListener('beforeunload', function () { stream.close(); }, {once:true});
    } else if(autoRefreshMs) {
      window.setInterval(async function () {
        if (refreshBlocked(shell)) return;
        try {
          await draw(shell);
        } catch (_) { /* keep last-known-good page on transient errors */ }
      }, autoRefreshMs);
    }
  }
  run();
}());
