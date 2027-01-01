const state = { sites: [], listeners: [], jobs: [], providers: [], certificates: [], accessPolicies: [], accessEditing: null, realCertificates: false, realDDNS: false, certEditing: null, providerEditing: null, pendingProvider: null, editing: null, editorListener: null, redirectEditing: null, jobEditing: null, groupEditing: null, siteDDNSDomain: null, siteDDNSInitial: null, banPolicy: null, portCheckGroup: null, portCheckRunning: false, portCheckController: null, portCheckRequest: 0, page:'overview', collapsed: new Set(), setupTokenRequired:false, username:'', mode:'' };
const $ = id => document.getElementById(id);
const esc = value => String(value ?? '').replace(/[&<>'"]/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;',"'":'&#39;','"':'&quot;'}[c]));
const providerLabels = {cloudflare:'Cloudflare',alidns:'阿里云',tencentcloud:'腾讯云 DNSPod',dnspod:'DNSPod.CN'};
const providerIcons = {
  cloudflare:{src:'provider-cloudflare.png',alt:'Cloudflare 标志'},
  alidns:{src:'provider-alidns.ico',alt:'阿里云标志'},
  tencentcloud:{src:'provider-tencentcloud.ico',alt:'腾讯云标志'},
  dnspod:{src:'provider-dnspod.ico',alt:'DNSPod 标志'}
};
const pageInfo = {
  overview:['总览','查看网络服务的运行概况。'],
  proxy:['反向代理','按监听端口管理域名和上游服务。'],
  redirect:['重定向','管理域名到目标网址的 HTTP / HTTPS 跳转。'],
  certs:['证书管理','独立申请、查看和管理 SSL/TLS 证书。'],
  ddns:['动态 DNS','保持域名解析与当前公网 IP 同步。'],
  providers:['DNS 服务商','统一查看证书验证与 DDNS 所用的 API 凭据。'],
  access:['黑白名单','配置可复用的 IP 地址及网段访问控制。'],
  settings:['系统设置','管理管理员账号、配置备份及内置代理引擎。'],
};
const icons = {
  edit:'<svg viewBox="0 0 24 24"><path d="m4 16-1 5 5-1L20 8l-4-4L4 16Zm10-10 4 4"/></svg>',
  delete:'<svg viewBox="0 0 24 24"><path d="M4 7h16M9 7V4h6v3m3 0-1 13H7L6 7m4 3v7m4-7v7"/></svg>',
  check:'<svg viewBox="0 0 24 24"><path d="M20 11a8 8 0 0 0-13-6L3 9m0-5v5h5m-4 4a8 8 0 0 0 13 6l4-4m0 5v-5h-5"/></svg>',
};
let toastTimer;
function message(text,error=false){
  const target=$('message');
  target.textContent=text;target.className='message'+(error?' error':'');
  target.setAttribute('role',error?'alert':'status');
  target.setAttribute('aria-live',error?'assertive':'polite');
  clearTimeout(toastTimer);toastTimer=setTimeout(()=>target.classList.add('hidden'),5000);
}
async function request(url,options={}){
  const response=await fetch(url,{...options,headers:{'Content-Type':'application/json',...(options.headers||{})}});
  const data=await response.json().catch(()=>({}));
  if(!response.ok){const error=new Error(data.error||`请求失败（${response.status}）`);error.status=response.status;throw error;}
  return data;
}
const mobileNav = matchMedia('(max-width: 650px)');
document.querySelectorAll('dialog').forEach(dialog=>{
  if(dialog.hasAttribute('aria-label')||dialog.hasAttribute('aria-labelledby'))return;
  const title=dialog.querySelector('h2');
  if(title?.id)dialog.setAttribute('aria-labelledby',title.id);
  else if(title)dialog.setAttribute('aria-label',title.textContent.trim());
});
function setMobileMenu(open, restoreFocus=false){
  open=mobileNav.matches&&open;
  $('app').classList.toggle('nav-open',open);
  $('mobile-menu-toggle').setAttribute('aria-expanded',String(open));
  $('mobile-menu-toggle').setAttribute('aria-label',open?'关闭菜单':'打开菜单');
  $('sidebar').inert=mobileNav.matches&&!open;
  if(open)$('sidebar').querySelector('.nav-item.active')?.focus();
  else if(restoreFocus&&mobileNav.matches)$('mobile-menu-toggle').focus();
}
function setPage(page){
  const showGeo=page==='settings/geoip';
  if(showGeo)page='settings';
  setMobileMenu(false);
  if(!pageInfo[page])page='overview';
  if(page!=='providers')state.pendingProvider=null;
  state.page=page;
  if(page==='overview')loadTraffic();
  document.querySelectorAll('.page').forEach(node=>node.classList.toggle('hidden',node.id!==`page-${page}`));
  document.querySelectorAll('[data-page-actions]').forEach(node=>node.classList.toggle('hidden',node.dataset.pageActions!==page));
  document.querySelectorAll('[data-page]').forEach(node=>{
    const active=node.dataset.page===page;node.classList.toggle('active',active);
    if(active)node.setAttribute('aria-current','page');else node.removeAttribute('aria-current');
  });
  $('page-title').textContent=pageInfo[page][0];
  $('page-description').textContent=pageInfo[page][1];
  if(showGeo){
    const section=$('geo-settings-panel');
    section.focus({preventScroll:true});
    section.scrollIntoView({block:'start',behavior:'instant'});
  }else{
    window.scrollTo({top:0,behavior:'instant'});
  }
  if(page==='settings')geoRefresh();
}
function showAuth(mode,error=''){
  setMobileMenu(false);
  if($('account-editor').open)$('account-editor').close();
  if($('sensitive-editor').open)$('sensitive-editor').close();
  if($('runtime-editor').open)$('runtime-editor').close();
  if($('ddns-history-editor').open)$('ddns-history-editor').close();
  state.pendingProvider=null;
  state.username='';
  $('auth-screen').classList.remove('hidden');$('app').classList.add('hidden');
  const setup=mode==='setup';
  $('auth-title').textContent=setup?'创建管理员账号':'欢迎回来';
  $('auth-subtitle').textContent=setup?'首次使用，请设置你的管理员账号和密码。':'登录你的网络控制台。';
  $('confirm-row').classList.toggle('hidden',!setup);$('auth-confirm').required=setup;
  $('setup-token-row').classList.toggle('hidden',!(setup&&state.setupTokenRequired));
  $('setup-token').required=setup&&state.setupTokenRequired;
  $('auth-password').autocomplete=setup?'new-password':'current-password';
  $('auth-submit-label').textContent=setup?'完成设置':'进入控制台';
  $('auth-error').textContent=error;
}
async function showApp(){
  if($('auth-screen').contains(document.activeElement))document.activeElement.blur();
  $('admin-account-name').textContent=state.username||'—';
  $('auth-screen').classList.add('hidden');$('app').classList.remove('hidden');
  setPage(location.hash.slice(1)||'overview');
  await refresh();
}
async function authSubmit(event){
  event.preventDefault();
  const button=$('auth-submit'),label=$('auth-submit-label');
  if(button.disabled)return;
  const setup=!$('confirm-row').classList.contains('hidden');
  const body={username:$('auth-username').value.trim(),password:$('auth-password').value};
  if(setup){body.confirmPassword=$('auth-confirm').value;body.setupToken=$('setup-token').value;}
  button.disabled=true;
  label.textContent=setup?'正在设置…':'正在登录…';
  $('auth-error').textContent='';
  try{
    const account=await request(setup?'/api/auth/setup':'/api/auth/login',{method:'POST',body:JSON.stringify(body)});
    state.username=account.username||'';
    $('auth-form').reset();setPasswordVisible(false);
  }catch(error){$('auth-error').textContent=error.message;return;}
  finally{
    label.textContent=setup?'完成设置':'进入控制台';
    button.disabled=false;
  }
  await showApp();
}
async function boot(){
  try{
    const status=await request('/api/auth/status');
    state.setupTokenRequired=status.setupTokenRequired;
    state.username=status.username||'';
    if(status.version){
      document.querySelectorAll('.app-version').forEach(node=>node.textContent=`v${status.version}`);
      document.querySelectorAll('.brand').forEach(node=>node.title=`CaddyGo v${status.version}`);
    }
    if(status.setupRequired)return showAuth('setup');
    if(!status.authenticated)return showAuth('login');
    await showApp();
  }catch(error){showAuth('login',error.message);}
}
function scheme(site){return site.listenScheme||'https';}
function port(site){return site.listenPort||(scheme(site)==='https'?443:80);}
function routeURL(site){
  const domain=site.domain;
  const standard=scheme(site)==='https'?443:80;
  return `${scheme(site)}://${domain}${port(site)!==standard?':'+port(site):''}`;
}
function isRedirect(site){return site.kind==='redirect';}
function groups(query=''){
  return state.listeners.map(item=>{
    const matchesGroup=!query||[item.name,String(item.port),item.scheme].some(v=>String(v||'').toLowerCase().includes(query));
    const sites=state.sites.filter(site=>port(site)===item.port&&(matchesGroup||[site.domain,site.upstream,site.redirectUrl,site.note].some(v=>String(v||'').toLowerCase().includes(query))));
    return {...item,sites,matchesGroup};
  }).filter(group=>group.matchesGroup||group.sites.length).sort((a,b)=>a.port-b.port);
}
function certStatus(site){
  const c=site.certificate||{};
  if(!site.enabled)return {label:'已停用',kind:'off',detail:'规则未启用'};
  if(site.effectiveEnabled===false)return {label:'端口停用',kind:'off',detail:'上级监听端口未启用'};
  if(scheme(site)==='http')return {label:'HTTP',kind:'neutral',detail:'普通 HTTP'};
  if(state.mode==='preview'&&(c.message==='本地预览证书'||(!state.realCertificates&&c.state!=='active')))return {label:c.state==='active'?'本地证书':'预览证书',kind:'neutral',detail:c.message||'本地预览'};
  if(state.mode==='skip')return {label:'预览',kind:'neutral',detail:'未进行证书验证'};
  if(c.state==='active')return {label:c.renewalSoon?'即将续期':'正常',kind:c.renewalSoon?'warning':'',detail:c.expiresAt?`到期 ${new Date(c.expiresAt).toLocaleDateString('zh-CN')}`:'自动续期已启用'};
  if(c.state==='error')return {label:'待重试',kind:'error',detail:c.message||'证书检查失败'};
  return {label:'申请中',kind:'warning',detail:c.message||'等待证书'};
}
function tag(text,kind=''){return `<span class="tag ${kind}">${esc(text)}</span>`;}
function iconButton(icon,label,handler,extra=''){
  const node=document.createElement('button');node.className='icon-button '+extra;
  node.title=label;node.setAttribute('aria-label',label);node.innerHTML=icons[icon];node.onclick=handler;return node;
}
function actionButton(text,handler,extra=''){
  const node=document.createElement('button');node.className='button secondary small '+extra;node.textContent=text;node.onclick=handler;return node;
}
async function mutate(url,method,payload,success){
  try{
    await request(url,{method,...(payload===undefined?{}:{body:JSON.stringify(payload)})});
    if(success)message(success);
    await refresh();
  }catch(error){message(error.message,true);}
}
function updateSiteEnabled(site,enabled){return mutate(`/api/sites/${encodeURIComponent(site.id)}`,'PUT',{...site,enabled},enabled?'规则已启用':'规则已停用');}
function renderOverview(){
  if(state.page==="overview")loadTraffic();
  const ports=groups(),active=state.sites.filter(s=>s.effectiveEnabled??s.enabled),certs=active.filter(s=>scheme(s)==='https');
  const managed=state.certificates.filter(c=>c.enabled);
  const proxies=state.sites.filter(s=>!isRedirect(s));
  $('metric-sites').textContent=proxies.length;$('metric-sites-caption').textContent=`${active.filter(s=>!isRedirect(s)).length} 条已启用`;
  $('nav-proxy-count').textContent=proxies.length;
  $('nav-redirect-count').textContent=state.sites.filter(isRedirect).length;
  $('metric-ports').textContent=ports.length;
  $('metric-certs').textContent=managed.length+certs.length;$('metric-certs-caption').textContent=`${managed.filter(c=>c.certificate?.state==='active').length+certs.filter(s=>s.certificate?.state==='active').length} 张有效证书`;
  $('metric-ddns').textContent=state.jobs.length;$('metric-ddns-caption').textContent=`${state.jobs.filter(j=>j.enabled).length} 条已启用`;
  $('nav-ddns-count').textContent=state.jobs.length;
  const container=$('overview-ports');container.replaceChildren();
  if(!ports.length){container.innerHTML='<div class="summary-empty">尚未配置监听端口</div>';return;}
  ports.slice(0,6).forEach(group=>{
    const button=document.createElement('button');button.className='summary-row';
    button.innerHTML=`<span class="port-badge">${group.port}</span><span><strong>${group.scheme.toUpperCase()} · ${group.sites.length} 条规则</strong><small>${group.sites.filter(s=>s.effectiveEnabled??s.enabled).length} 条已启用</small></span><span class="quick-arrow">›</span>`;
    button.onclick=()=>{navigate('proxy');$('site-search').value=String(group.port);renderSites();};container.append(button);
  });
}
function renderSites(){
  const query=$('site-search').value.trim().toLowerCase();
  const visible=groups(query);
  const container=$('sites');container.replaceChildren();$('expand-all').textContent=state.collapsed.size?'展开全部':'收起全部';
  $('empty').classList.toggle('hidden',state.listeners.length!==0);
  $('no-results').classList.toggle('hidden',!state.listeners.length||!!visible.length);
  visible.forEach(group=>{
    const all=groups().find(g=>g.port===group.port);
    const box=document.createElement('section');box.className='listener surface';
    const heading=document.createElement('div');heading.className='listener-head';
    const active=all.sites.filter(s=>s.effectiveEnabled??s.enabled).length,collapsed=state.collapsed.has(group.port)&&!query;
    const title=document.createElement('button');title.className='listener-title';title.setAttribute('aria-expanded',String(!collapsed));
    const status=all.enabled?(all.listening?'监听中':all.sites.length?'等待启用':'等待子规则'):'已停用';
    const groupTag=tag(status,all.listening?'':all.enabled?'neutral':'off');
    const collapse=document.createElement('button');collapse.type='button';collapse.className='listener-chevron '+(collapsed?'closed':'');
    collapse.setAttribute('aria-expanded',String(!collapsed));collapse.setAttribute('aria-label',collapsed?'展开监听端口':'收起监听端口');
    collapse.innerHTML='<svg viewBox="0 0 24 24" aria-hidden="true"><path d="m6 9 6 6 6-6"/></svg>';
    title.innerHTML=`<span class="port-badge">${group.port}</span><span class="listener-meta"><strong>${esc(all.name||group.scheme.toUpperCase()+' 监听')}</strong>${groupTag}${all.accessPolicyId?tag(accessPolicyName(all.accessPolicyId),'neutral'):''}<span class="listener-counts">${group.scheme.toUpperCase()} · ${all.sites.filter(s=>!isRedirect(s)).length} 反代 · ${all.sites.filter(isRedirect).length} 重定向 · ${active} 运行</span></span>`;
    title.onclick=collapse.onclick=()=>{if(state.collapsed.has(group.port))state.collapsed.delete(group.port);else state.collapsed.add(group.port);renderSites();};
    const actions=document.createElement('div');actions.className='listener-actions';
    const toggle=document.createElement('button');toggle.className='switch listener-switch '+(all.enabled?'on':'');toggle.setAttribute('role','switch');toggle.setAttribute('aria-checked',String(all.enabled));toggle.setAttribute('aria-label',all.enabled?'停用监听端口':'启用监听端口');toggle.innerHTML='<span></span>';
    toggle.onclick=()=>mutate(`/api/listeners/${group.port}`,'PUT',{enabled:!all.enabled},'监听端口状态已更新');
    actions.append(actionButton('端口设置',()=>openGroup(all)),actionButton('＋ 子规则',()=>openEditor(null,all)),actionButton('批量导入',()=>openBatch(all)),iconButton('delete','删除监听端口',()=>{if(confirm(`确定删除端口 ${all.port} 及其 ${all.sites.length} 条子规则？`))mutate(`/api/listeners/${all.port}`,'DELETE',undefined,'监听端口已删除');},'delete'));
    const identity=document.createElement('div');identity.className='listener-identity';
    const check=actionButton('端口监测',()=>openPortCheck(all),'port-check-button');
    check.innerHTML=`<svg viewBox="0 0 24 24" aria-hidden="true"><circle cx="12" cy="12" r="9"/><path d="M3 12h18m-9-9c4 5 4 13 0 18-4-5-4-13 0-18Z"/></svg><span>端口监测</span>`;
    const main=document.createElement('div');main.className='listener-main';main.append(collapse,toggle,title);
    identity.append(main,check);heading.append(identity,actions);box.append(heading);
    const contents=document.createElement('div');contents.className='listener-body'+(collapsed?' hidden':'');
    const proxies=group.sites.filter(s=>!isRedirect(s));
    if(!proxies.length){const empty=document.createElement('div');empty.className='listener-empty';empty.textContent='此端口还没有反代子规则，点击「＋ 子规则」添加。';contents.append(empty);box.append(contents);container.append(box);return;}
    const table=document.createElement('div');table.className='route-table';
    table.innerHTML='<div class="route-heading"><span>备注</span><span>访问地址</span><span></span><span>上游地址</span><span>状态</span><span></span></div>';
    proxies.forEach(site=>{
      const row=document.createElement('article');row.className='route-row';
      const link=esc(routeURL(site));
      const name=site.domain.startsWith('*.')?`<strong title="${link}">${link}</strong>`:`<a href="${link}" title="${link}" target="_blank" rel="noreferrer">${link}</a>`;
      row.innerHTML=`<div class="route-note" title="${esc(site.note||'未备注')}">${esc(site.note||'—')}</div><div class="route-name">${name}</div><span class="route-arrow">→</span><div class="route-upstream" title="${esc(site.upstreamProtocol+'://'+site.upstream)}"><span class="protocol-label ${site.upstreamProtocol==='https'?'secure':''}">${esc(site.upstreamProtocol.toUpperCase())}</span><strong>${esc(site.upstream)}</strong></div><div class="route-state"><button type="button" class="switch ${site.enabled?'on':''}" role="switch" aria-checked="${site.enabled}" aria-label="${site.enabled?'停用':'启用'}规则"><span></span></button><span>${site.enabled?(site.effectiveEnabled===false?'端口停用':'启用'):'停用'}</span></div><div class="row-actions"></div>`;
      if(site.accessPolicyId){const note=row.querySelector('.route-note');note.title+=' · 黑白名单：'+accessPolicyName(site.accessPolicyId);note.classList.add('restricted');}
      row.querySelector('.switch').onclick=()=>updateSiteEnabled(site,!site.enabled);
      row.querySelector('.row-actions').append(iconButton('edit','编辑规则',()=>openEditor(site)),iconButton('delete','删除规则',()=>removeSite(site),'delete'));
      table.append(row);
    });
    contents.append(table);box.append(contents);container.append(box);
  });
}
function portCheckLabel(result){
  const label=result.state==='reachable'?'已开放':result.state==='unreachable'?'未开放':result.state==='unavailable'?'检测不可用':'结果不完整';
  const kind=result.state==='reachable'?'':result.state==='unreachable'?'error':'warning';
  return tag(label,kind);
}
function renderPortCheck(result){
  const box=$('port-check-result');
  box.replaceChildren();
  if(!result){box.innerHTML='<p class="muted">尚未检测，选择地址类型后开始。</p>';return;}
  const when=result.checkedAt&&new Date(result.checkedAt).getFullYear()>1?new Date(result.checkedAt).toLocaleString('zh-CN'):'';
  box.innerHTML=`<div class="probe-result-head">${portCheckLabel(result)}${when?`<small>${esc(when)}</small>`:''}</div><p>${esc(result.message)}</p>${result.address?`<code>${esc(result.address)}</code>`:''}${result.total?`<small>${result.reachable} 个已连接 · ${result.failed} 个未连通 · ${result.total-result.reachable-result.failed} 个未完成</small>`:''}`;
}
function openPortCheck(group){
  cancelPortCheck();
  state.portCheckGroup=group;
  $('port-check-title').textContent=`端口监测 · ${group.port}`;
  $('port-check-family').value='ipv4';
  $('port-check-error').textContent='';
  const button=$('port-check-run');
  button.disabled=false;
  button.textContent='开始检测';
  $('port-check-family').disabled=false;
  renderPortCheck(null);
  $('port-check-local-note').classList.toggle('hidden',state.mode!=='preview');
  $('port-check-editor').showModal();
}
$('port-check-family').onchange=()=>{
  $('port-check-error').textContent='';
  $('port-check-run').textContent='开始检测';
  renderPortCheck(null);
};
$('port-check-form').onsubmit=async event=>{
  event.preventDefault();
  const group=state.portCheckGroup,family=$('port-check-family').value;
  if(state.portCheckRunning||!group)return;
  const requestID=++state.portCheckRequest,controller=new AbortController();
  const isCurrent=()=>requestID===state.portCheckRequest&&state.portCheckGroup===group&&family===$('port-check-family').value&&$('port-check-editor').open;
  state.portCheckController=controller;
  state.portCheckRunning=true;
  $('port-check-run').disabled=true;$('port-check-family').disabled=true;
  $('port-check-run').textContent='检测中…';$('port-check-error').textContent='';
  $('port-check-result').innerHTML='<p class="muted">正在获取公网出口 IP 并等待外部节点连接…</p>';
  try{
    const result=await request(`/api/listeners/${group.port}/check`,{method:'POST',body:JSON.stringify({family}),signal:controller.signal});
    if(!isCurrent())return;
    renderPortCheck(result);
  }catch(error){
    if(!isCurrent()||error.name==='AbortError')return;
    $('port-check-error').textContent=error.message;
    renderPortCheck(null);
  }finally{
    if(!isCurrent())return;
    state.portCheckRunning=false;state.portCheckController=null;
    $('port-check-run').disabled=false;$('port-check-family').disabled=false;$('port-check-run').textContent='重新检测';
  }
};
function cancelPortCheck(){
  state.portCheckRequest++;
  state.portCheckController?.abort();
  state.portCheckController=null;
  state.portCheckRunning=false;
  $('port-check-run').disabled=false;
  $('port-check-family').disabled=false;
  $('port-check-run').textContent='开始检测';
}
document.querySelectorAll('.port-check-cancel').forEach(button=>button.onclick=()=>{cancelPortCheck();$('port-check-editor').close();});
$('port-check-editor').addEventListener('cancel',cancelPortCheck);
$('port-check-editor').addEventListener('close',()=>{if($('port-check-editor').open)return;cancelPortCheck();state.portCheckGroup=null;});
function renderRedirects(){
  const rules=state.sites.filter(isRedirect),query=$('redirect-search').value.trim().toLowerCase();
  const visible=rules.filter(s=>[s.domain,s.redirectUrl,s.note,String(port(s)),String(s.redirectCode)].some(v=>String(v||'').toLowerCase().includes(query)));
  const list=$('redirect-list');list.replaceChildren();
  $('redirect-empty').classList.toggle('hidden',!!rules.length);
  $('redirect-no-results').classList.toggle('hidden',!rules.length||!!visible.length);
  visible.forEach(site=>{
    const row=document.createElement('article');row.className='redirect-rule surface';
    const cert=certStatus(site);
    row.innerHTML=`<div class="redirect-source"><small>来源</small><b>${esc(routeURL(site))}</b></div><span class="route-arrow">→</span><div class="redirect-target"><small>跳转至</small><strong>${esc(site.redirectUrl)}</strong><small>${site.preserveUri?'保留路径及参数':'固定目标网址'}${site.note?' · '+esc(site.note):''}</small></div><div class="redirect-status">${tag(site.redirectCode,'neutral')}${tag(cert.label,cert.kind)}</div><div class="route-state"><button type="button" class="switch ${site.enabled?'on':''}" role="switch" aria-checked="${site.enabled}" aria-label="${site.enabled?'停用':'启用'}重定向"><span></span></button><span>${site.enabled?(site.effectiveEnabled===false?'端口停用':'启用'):'停用'}</span></div><div class="row-actions"></div>`;
    row.querySelector('.switch').onclick=()=>updateSiteEnabled(site,!site.enabled);
    row.querySelector('.row-actions').append(iconButton('edit','编辑重定向',()=>openRedirect(site)),iconButton('delete','删除重定向',()=>removeSite(site),'delete'));
    list.append(row);
  });
}
function renderCertificates(){
  const list=$('certificate-list');list.replaceChildren();
  const certs=state.sites.filter(s=>scheme(s)==='https');
  if(!certs.length){list.innerHTML='<div class="summary-empty">暂无 HTTPS 规则</div>';return;}
  certs.forEach(site=>{
    const c=certStatus(site);
    const reuse=site.certificateReuse,source=reuse?reuseLabel(reuse.domain):(providerLabels[site.dnsProvider]||'自动 HTTP / TLS');
    const row=document.createElement('div');row.className='list-row';
    row.innerHTML=`<div class="list-row-main"><strong>${esc(site.domain)} <span class="muted">:${port(site)}</span></strong><small>${esc(source)} · ${esc(c.detail)}</small></div>${tag(c.label,c.kind)}<div class="list-row-actions"></div>`;
    row.querySelector('.list-row-actions').append(actionButton('明细',()=>openCertificateDetails(site.domain,site.certificate||{},providerLabels[reuse?.provider||site.dnsProvider])));
    if(site.enabled)row.querySelector('.list-row-actions').append(iconButton('check','重新检查证书',()=>mutate(`/api/sites/${encodeURIComponent(site.id)}/certificate`,'POST',undefined,'已安排证书检查')));
    list.append(row);
  });
}
function ddnsTypes(job){return job.type==='A+AAAA'?['A','AAAA']:[job.type];}
function ddnsState(result){
  return {active:['已同步',''],partial:['部分同步','warning'],error:['失败','error'],pending:['检查中','neutral'],disabled:['已停用','off'],unknown:['未执行','warning']}[result.state]||['等待检查','neutral'];
}
function renderJobs(){
  const container=$('ddns-jobs');container.replaceChildren();$('ddns-empty').classList.toggle('hidden',!!state.jobs.length);
  $('ddns-mode').classList.toggle('hidden',state.realDDNS);
  state.jobs.forEach(job=>{
    const row=document.createElement('article');row.className='list-row ddns-job';
    const details=ddnsTypes(job).map(type=>{
      const result=job.records?.[type]||job.status||{};
      const [label,kind]=ddnsState(result);
      return `<div class="ddns-record"><span class="ddns-family">${type==='A'?'A · IPv4':'AAAA · IPv6'}</span><code>${esc(result.ip||'尚未取得 IP')}</code>${tag(label,kind)}<small>${esc(result.message||'等待检查')}${result.source?' · '+esc(result.source):''}${result.checkedAt?' · '+esc(certificateDate(result.checkedAt)):''}</small></div>`;
    }).join('');
    row.innerHTML=`<div class="ddns-job-heading"><button type="button" class="switch ${job.enabled?'on':''}" role="switch" aria-checked="${job.enabled}" aria-label="${job.enabled?'停用':'启用'} DDNS"><span></span></button><div><strong>${esc(job.domain)}</strong><small>${esc(providerLabels[job.provider])}</small></div></div><div class="ddns-records">${details}</div><div class="list-row-actions"></div>`;
    row.querySelector('.switch').onclick=()=>{
      if(!job.enabled&&!ensureProvider(job.provider,null,'ddns'))return;
      mutate(`/api/ddns/${encodeURIComponent(job.id)}`,'PUT',{provider:job.provider,zone:job.zone,domain:job.domain,type:job.type,enabled:!job.enabled},job.enabled?'DDNS 已停用':'DDNS 已启用');
    };
    const actions=row.querySelector('.list-row-actions');
    if(job.enabled&&state.realDDNS)actions.append(iconButton('check','立即检查',()=>mutate(`/api/ddns/${encodeURIComponent(job.id)}/run`,'POST',undefined,'已安排 DDNS 检查')));
    actions.append(iconButton('edit','编辑 DDNS',()=>openJob(job)),iconButton('delete','删除 DDNS',()=>{
      if(confirm(`确定删除 ${job.domain} 的 DDNS 任务？`))mutate(`/api/ddns/${encodeURIComponent(job.id)}`,'DELETE',undefined,'DDNS 任务已删除');
    },'delete'));container.append(row);
  });
}
let providerRequest=null;
function loadProviders(){
  if(!providerRequest){
    providerRequest=request('/api/providers').then(providers=>state.providers=providers).finally(()=>{providerRequest=null;});
  }
  return providerRequest;
}
async function providersReady(){
  if(state.providers.length)return true;
  try{
    await loadProviders();
    renderProviders();
    return true;
  }catch(error){
    if(error.status===401)showAuth('login','登录已过期，请重新登录。');
    else message(error.message,true);
    return false;
  }
}
function providerConfigured(name){
  return state.providers.some(provider=>provider.name===name&&provider.configured);
}
function hasConfiguredProvider(){
  return state.providers.some(provider=>provider.configured);
}
function fillProviderSelect(id,current='',preferred=''){
  const select=$(id),dns01=select.hasAttribute('data-dns-01');
  const providers=state.providers.filter(provider=>provider.configured);
  const options=providers.map(({name})=>new Option(providerLabels[name]+(dns01?' DNS-01':''),name));
  if(dns01)options.unshift(new Option('自动 HTTP / TLS',''));
  if(current&&!providerConfigured(current)){
    // Keep an existing configuration visible without offering it for new selections.
    const previous=new Option(`${providerLabels[current]||current}（未配置凭据）`,current);
    previous.disabled=true;
    previous.hidden=true;
    options.unshift(previous);
  }
  select.replaceChildren(...options);
  select.value=dns01||current?current:(providerConfigured(preferred)?preferred:providers[0]?.name||'');
  select.closest('label').classList.toggle('hidden',!options.length);
  syncProviderHelp(select);
}
function syncProviderHelp(select){
  const missing=select.value&&!providerConfigured(select.value);
  const empty=!hasConfiguredProvider();
  $(`${select.id}-help`).classList.toggle('hidden',!missing&&!empty);
}
function renderProviders(){
  const container=$('provider-list');container.replaceChildren();
  state.providers.forEach(p=>{
    const label=providerLabels[p.name]||p.name;
    const icon=providerIcons[p.name];
    const card=document.createElement('article');card.className='provider-card provider-row';
    card.innerHTML=`<div class="provider-head"><span class="provider-icon">${icon?`<img src="${icon.src}" alt="${esc(icon.alt)}" width="28" height="28">`:``}</span><div class="provider-title"><h2>${esc(label)}</h2><p class="muted">DNS-01 · A / AAAA</p></div></div><div class="provider-actions">${tag(p.configured?'已填写':'未配置',p.configured?'':'off')}</div>`;
    card.querySelector('.provider-actions').append(actionButton(p.configured?'更新凭据':'填写凭据',()=>openProvider(p.name),'provider-cta'));
    container.append(card);
  });
}
async function refresh(){
  $('main-content').setAttribute('aria-busy','true');
  try{
    const [sites,status,jobs,certificates,listeners,accessPolicies]=await Promise.all([request('/api/sites'),request('/api/status'),request('/api/ddns'),request('/api/certificates'),request('/api/listeners'),request('/api/access-policies'),loadProviders()]);
    Object.assign(state,{sites,jobs,certificates,listeners,accessPolicies,mode:status.mode,realCertificates:status.realCertificates,realDDNS:status.realDDNS});
    $('status').textContent=status.message;$('status').className='engine-state '+(status.reachable?'ok':'');
    const statusText=status.mode==='preview'?(state.realCertificates?'本地监听 · ACME 已启用':'本地预览 · 引擎就绪'):status.mode==='skip'?'本地预览':status.reachable?'运行正常':'引擎异常';
    $('header-status-text').textContent=statusText;$('overview-status-text').textContent=statusText;
    document.querySelector('.header-status').classList.toggle('error',!status.reachable&&status.mode==='production');
    document.querySelector('.overview-status-state').classList.toggle('error',!status.reachable&&status.mode==='production');
    $('settings-mode').textContent=status.message;
    const recoveryButton=$('recover-proxy-engine');
    if(recoveryButton){
      recoveryButton.hidden=!status.recoveryRequired;
      recoveryButton.onclick=recoverProxyEngine;
    }
    $('settings-caddy-version').textContent=status.caddyVersion?`Caddy ${status.caddyVersion}`:'内置';
    $('engine-version').textContent=status.caddyVersion?`Caddy ${status.caddyVersion}`:'内置代理引擎';
    renderOverview();renderSites();renderRedirects();renderCertificates();renderManagedCertificates();renderJobs();renderProviders();renderAccessPolicies();
  }catch(error){if(error.status===401)return showAuth('login','登录已过期，请重新登录。');message(error.message,true);}
  finally{$('main-content').removeAttribute('aria-busy');}
}
async function recoverProxyEngine(event){
  const button=event.currentTarget;
  if(button.disabled||!window.confirm('确认使用当前已保存的配置恢复代理引擎？'))return;
  button.disabled=true;
  try{
    const result=await request('/api/engine/recover',{method:'POST'});
    await refresh();
    message(result.message);
  }catch(error){
    await refresh();
    message(error.message,true);
  }finally{button.disabled=false;}
}
function navigate(page){setPage(page);if(location.hash!==`#${page}`)location.hash=page;if(page!=='settings/geoip')$('page-title').focus({preventScroll:true});}
function matchingCertificate(domain,editing=null){
  domain=domain.trim().toLowerCase();
  const dot=domain.indexOf('.');
  const wildcard=dot>0&&!domain.startsWith('*.')?'*'+domain.slice(dot):'';
  return state.certificates.find(c=>c.enabled&&c.domain===domain)
    ||state.certificates.find(c=>c.enabled&&c.domain===wildcard)
    ||state.sites.find(s=>s.id!==editing?.id&&s.effectiveEnabled&&scheme(s)==='https'&&s.domain===wildcard);
}
function reuseLabel(domain){return domain.startsWith('*.')?'复用泛域名证书 '+domain:'复用独立证书 '+domain;}
function syncScheme(){
  const listener=state.editorListener;
  const domain=$('domain').value.trim();
  $('site-address-preview').textContent=domain&&listener
    ?'访问地址 '+routeURL({domain,listenScheme:listener.scheme,listenPort:listener.port})
    :'填写域名后显示访问地址';
  const https=listener?.scheme==='https';
  const reuse=https&&matchingCertificate($('domain').value,state.editing);
  $('dns-row').classList.toggle('hidden',!https||!!reuse);$('https-hint').classList.toggle('hidden',!https);
  $('https-hint').textContent=reuse?reuseLabel(reuse.domain)+'。证书签发后自动使用及续期。':'开启 HTTPS 即自动申请、续期及 HTTP 重定向。泛域名证书请选择 DNS 验证方式。';
}
function jobsForDomain(domain){return state.jobs.filter(j=>j.domain===domain.trim().toLowerCase());}
function syncSiteDDNS(){
  const domain=$('domain').value.trim().toLowerCase(),valid=domain.includes('.')&&!domain.startsWith('*.');
  const jobs=jobsForDomain(domain),ipv4=$('site-ddns-ipv4'),ipv6=$('site-ddns-ipv6');
  if(state.siteDDNSDomain!==domain){
    state.siteDDNSDomain=domain;
    state.siteDDNSInitial={ipv4:jobs.some(j=>j.enabled&&ddnsTypes(j).includes('A')),ipv6:jobs.some(j=>j.enabled&&ddnsTypes(j).includes('AAAA'))};
    ipv4.checked=state.siteDDNSInitial.ipv4;ipv6.checked=state.siteDDNSInitial.ipv6;
    fillProviderSelect('site-ddns-provider','',$('dnsProvider').value);
  }
  ipv4.disabled=ipv6.disabled=!valid;
  const enabled=ipv4.checked||ipv6.checked;
  $('site-ddns-config').classList.toggle('hidden',!valid||!enabled||!!jobs.length);
  const hint=$('site-ddns-hint');
  hint.classList.toggle('hidden',!valid||(!jobs.length&&(!enabled||!hasConfiguredProvider())));
  hint.textContent=jobs.length?`与动态 DNS 页面共用 ${jobs.map(j=>providerLabels[j.provider]+' '+j.type).join('、')} 任务，分别控制两种记录的更新。`:'保存后为所选记录创建 DDNS 任务。';
}
$('site-ddns-ipv4').onchange=$('site-ddns-ipv6').onchange=syncSiteDDNS;
$('basic-on').onchange=()=>$('basic-fields').classList.toggle('hidden',!$('basic-on').checked);
$('ua-mode').onchange=()=>$('ua-keywords').classList.toggle('hidden',!$('ua-mode').value);
$('editor').addEventListener('close',()=>{$('basic-password').value='';});
async function openEditor(site=null,group=null){
  if(!site&&!group){message('请先选择监听端口',true);return;}
  if(!await providersReady())return;
  state.editing=site;
  state.editorListener={scheme:site?scheme(site):group.scheme,port:site?port(site):group.port};
  $('dialog-title').textContent=`${site?'编辑':'添加'}子规则（${state.editorListener.port}端口）`;
  $('domain').value=site?.domain||'';$('upstream').value=site?.upstream||'';
  $('upstreamProtocol').value=site?.upstreamProtocol||'http';
  const guard=site?.guard||{};
  $('rule-guard').open=!!(guard.user||guard.mode);
  $('basic-on').disabled=state.editorListener.scheme!=='https';
  $('basic-on').checked=!!guard.user;$('basic-on').onchange();
  $('basic-user').value=guard.user||'';
  $('basic-password').value='';$('basic-password').placeholder=guard.user?'留空保留原密码':'10–72 字节';
  $('ua-mode').value=guard.mode||'';$('ua-mode').onchange();$('ua-list').value=guard.list||'';
  fillAccessSelect('site-access',site?.accessPolicyId);
  $('note').value=site?.note||'';fillProviderSelect('dnsProvider',site?.dnsProvider);
  $('enabled').checked=site?.enabled??true;$('editor-error').textContent='';
  state.siteDDNSDomain=null;syncScheme();syncSiteDDNS();$('editor').showModal();$('note').focus();
}
async function save(event){
  event.preventDefault();$('save').disabled=true;$('editor-error').textContent='';
  const payload={listenScheme:state.editorListener.scheme,listenPort:state.editorListener.port,domain:$('domain').value,upstream:$('upstream').value,upstreamProtocol:$('upstreamProtocol').value,note:$('note').value,accessPolicyId:$('site-access').value,dnsProvider:$('dnsProvider').value,enabled:$('enabled').checked};
  const basic=$('basic-on').checked,mode=$('ua-mode').value;
  payload.protection={enabled:basic,user:basic?$('basic-user').value:'',password:basic?$('basic-password').value:'',mode,list:mode?$('ua-list').value:''};
  if(payload.enabled&&payload.listenScheme==='https'&&payload.dnsProvider&&!matchingCertificate(payload.domain,state.editing)&&!ensureProvider(payload.dnsProvider,'editor','proxy')){$('save').disabled=false;return;}
  const ipv4=$('site-ddns-ipv4').checked,ipv6=$('site-ddns-ipv6').checked,initial=state.siteDDNSInitial;
  if(!$('site-ddns-ipv4').disabled&&initial&&(ipv4!==initial.ipv4||ipv6!==initial.ipv6)){
    const jobs=jobsForDomain(payload.domain),provider=$('site-ddns-provider').value;
    const added=[];if(ipv4&&!initial.ipv4)added.push('A');if(ipv6&&!initial.ipv6)added.push('AAAA');
    const providers=new Set(added.map(type=>(jobs.find(j=>ddnsTypes(j).includes(type))||jobs[0])?.provider||provider));
    for(const name of providers){
      if(!ensureProvider(name,'editor','proxy')){$('save').disabled=false;return;}
    }
    payload.ddns={ipv4,ipv6,provider};
  }
  try{
    const editing=state.editing;
    await request(editing?`/api/sites/${encodeURIComponent(editing.id)}`:'/api/sites',{method:editing?'PUT':'POST',body:JSON.stringify(payload)});
    state.collapsed.delete(payload.listenPort);
    $('editor').close();navigate('proxy');$('site-search').value='';message('反代规则已保存并应用');await refresh();
  }catch(error){$('editor-error').textContent=error.message;}finally{$('save').disabled=false;}
}
function removeSite(site){
  if(confirm(`确定删除 ${site.domain}:${port(site)}？`))mutate(`/api/sites/${encodeURIComponent(site.id)}`,'DELETE',undefined,isRedirect(site)?'重定向已删除':'反代规则已删除');
}
function syncRedirectListener(){
  const group=state.listeners.find(g=>String(g.port)===$('redirect-listener').value);
  if(group){$('redirect-port').value=group.port;$('redirect-scheme').value=group.scheme;}
  $('redirect-port').disabled=!!group;$('redirect-scheme').disabled=!!group;
  const listenScheme=$('redirect-scheme').value,listenPort=Number($('redirect-port').value),domain=$('redirect-domain').value.trim();
  $('redirect-address-preview').textContent=domain&&Number.isInteger(listenPort)&&listenPort>=1&&listenPort<=65535
    ?'来源地址 '+routeURL({domain,listenScheme,listenPort})
    :'填写来源域名和监听端口后显示地址';
  const https=listenScheme==='https',reuse=https&&matchingCertificate(domain,state.redirectEditing);
  $('redirect-dns-row').classList.toggle('hidden',!https||!!reuse);
  $('redirect-certificate-hint').classList.toggle('hidden',!reuse);
  $('redirect-certificate-hint').textContent=reuse?reuseLabel(reuse.domain)+'。证书签发后自动使用及续期。':'';
}
async function openRedirect(site=null){
  if(!await providersReady())return;
  state.redirectEditing=site;
  $('redirect-title').textContent=site?'编辑重定向':'添加重定向';
  const select=$('redirect-listener');
  select.replaceChildren(...state.listeners.map(g=>new Option(`${g.scheme.toUpperCase()} · ${g.port}${g.name?' · '+g.name:''}`,String(g.port))),new Option('新建监听端口','new'));
  const group=site?state.listeners.find(g=>g.port===port(site)):state.listeners[0];
  select.value=group?String(group.port):'new';
  $('redirect-scheme').value=site?scheme(site):'https';$('redirect-port').value=site?port(site):'';
  $('redirect-domain').value=site?.domain||'';$('redirect-url').value=site?.redirectUrl||'';
  $('redirect-code').value=String(site?.redirectCode||302);$('redirect-preserve').checked=site?.preserveUri??!site;
  fillProviderSelect('redirect-dns',site?.dnsProvider);$('redirect-note').value=site?.note||'';
  fillAccessSelect('redirect-access',site?.accessPolicyId);
  $('redirect-enabled').checked=site?.enabled??true;$('redirect-error').textContent='';
  syncRedirectListener();$('redirect-editor').showModal();$('redirect-domain').focus();
}
$('redirect-listener').onchange=()=>{
  if($('redirect-listener').value==='new')$('redirect-port').value='';
  syncRedirectListener();
};
$('redirect-domain').oninput=syncRedirectListener;
$('redirect-port').oninput=syncRedirectListener;
$('redirect-scheme').onchange=syncRedirectListener;
$('redirect-form').onsubmit=async event=>{
  event.preventDefault();$('redirect-save').disabled=true;$('redirect-error').textContent='';
  const payload={kind:'redirect',domain:$('redirect-domain').value,listenScheme:$('redirect-scheme').value,listenPort:Number($('redirect-port').value),redirectUrl:$('redirect-url').value,redirectCode:Number($('redirect-code').value),preserveUri:$('redirect-preserve').checked,dnsProvider:$('redirect-scheme').value==='https'?$('redirect-dns').value:'',note:$('redirect-note').value,accessPolicyId:$('redirect-access').value,enabled:$('redirect-enabled').checked};
  if(payload.enabled&&payload.listenScheme==='https'&&payload.dnsProvider&&!matchingCertificate(payload.domain,state.redirectEditing)&&!ensureProvider(payload.dnsProvider,'redirect-editor','redirect')){$('redirect-save').disabled=false;return;}
  try{
    const editing=state.redirectEditing;
    await request(editing?`/api/sites/${encodeURIComponent(editing.id)}`:'/api/sites',{method:editing?'PUT':'POST',body:JSON.stringify(payload)});
    $('redirect-editor').close();navigate('redirect');$('redirect-search').value='';message('重定向已保存并应用');await refresh();
  }catch(error){$('redirect-error').textContent=error.message;}finally{$('redirect-save').disabled=false;}
};
$('redirect-add').onclick=$('redirect-empty-add').onclick=()=>openRedirect();
$('redirect-search').oninput=renderRedirects;
document.querySelectorAll('.redirect-cancel').forEach(button=>button.onclick=()=>$('redirect-editor').close());
function openGroup(group=null){
  state.groupEditing=group;
  $('group-title').textContent=group?'编辑监听端口':'添加监听端口';
  $('group-description').textContent=group?`此端口下的 ${group.sites.length} 条子规则将同步调整。`:'先选择监听端口和协议，保存后即可添加多个域名子规则。';
  $('group-port').value=group?.port??'';
  $('group-scheme').value=group?.scheme||'https';$('group-name').value=group?.name||'';$('group-enabled').checked=group?.enabled??true;
  fillAccessSelect('group-access',group?.accessPolicyId);
  $('group-error').textContent='';$('group-save').textContent=group?'保存设置':'添加监听端口';$('group-editor').showModal();
}
$('group-form').onsubmit=async event=>{
  event.preventDefault();$('group-save').disabled=true;$('group-error').textContent='';
  try{
    const group=state.groupEditing,newPort=Number($('group-port').value);
    const payload={port:newPort,scheme:$('group-scheme').value,name:$('group-name').value,accessPolicyId:$('group-access').value,enabled:$('group-enabled').checked};
    await request(group?`/api/listeners/${group.port}`:'/api/listeners',{method:group?'PUT':'POST',body:JSON.stringify(payload)});
    $('group-editor').close();navigate('proxy');state.collapsed.delete(newPort);$('site-search').value='';message(group?'监听端口已更新':'监听端口已添加，可以继续添加子规则');await refresh();
  }catch(error){$('group-error').textContent=error.message;}finally{$('group-save').disabled=false;}
};
async function openJob(job=null){
  if(!await providersReady())return;
  if(!job&&!hasConfiguredProvider()){
    openProviderSettings('',null,'ddns',()=>openJob());
    return;
  }
  state.jobEditing=job;$('ddns-title').textContent=job?'编辑 DDNS':'添加 DDNS';
  fillProviderSelect('job-provider',job?.provider);$('job-zone').value=job?.zone||'';$('job-domain').value=job?.domain||'';$('job-advanced').open=false;state.jobZoneEdited=false;
  const types=job?ddnsTypes(job):['A'];$('job-ipv4').checked=types.includes('A');$('job-ipv6').checked=types.includes('AAAA');$('job-enabled').checked=job?.enabled??true;$('ddns-error').textContent='';$('ddns-editor').showModal();
}
$('ddns-form').onsubmit=async event=>{
  event.preventDefault();$('ddns-error').textContent='';
  const types=[];if($('job-ipv4').checked)types.push('A');if($('job-ipv6').checked)types.push('AAAA');
  if(!types.length){$('ddns-error').textContent='请至少选择 IPv4 或 IPv6';return;}
  $('ddns-save').disabled=true;
  const payload={provider:$('job-provider').value,zone:$('job-zone').value,domain:$('job-domain').value,type:types.join('+'),enabled:$('job-enabled').checked};
  if(payload.enabled&&!ensureProvider(payload.provider,'ddns-editor','ddns')){$('ddns-save').disabled=false;return;}
  try{
    const job=state.jobEditing;
    await request(job?`/api/ddns/${encodeURIComponent(job.id)}`:'/api/ddns',{method:job?'PUT':'POST',body:JSON.stringify(payload)});
    $('ddns-editor').close();navigate('ddns');message('DDNS 任务已保存');await refresh();
  }catch(error){$('ddns-error').textContent=error.message;}finally{$('ddns-save').disabled=false;}
};
document.querySelectorAll('[data-page],[data-jump]').forEach(button=>button.onclick=()=>navigate(button.dataset.page||button.dataset.jump));
$('mobile-menu-toggle').onclick=()=>setMobileMenu(!$('app').classList.contains('nav-open'),true);
$('nav-backdrop').onclick=()=>setMobileMenu(false,true);
mobileNav.addEventListener('change',()=>setMobileMenu(false));
document.addEventListener('keydown',event=>{if(event.key==='Escape'&&$('app').classList.contains('nav-open'))setMobileMenu(false,true);});
setMobileMenu(false);
window.addEventListener('hashchange',()=>{if(!$('app').classList.contains('hidden'))setPage(location.hash.slice(1));});
$('add').onclick=$('empty-add').onclick=$('quick-add').onclick=()=>openGroup();
$('quick-ddns').onclick=$('ddns-add').onclick=()=>openJob();
$('site-search').oninput=renderSites;
$('expand-all').onclick=()=>{const all=groups();if(state.collapsed.size){state.collapsed.clear();$('expand-all').textContent='收起全部';}else{all.forEach(g=>state.collapsed.add(g.port));$('expand-all').textContent='展开全部';}renderSites();};
$('domain').oninput=()=>{syncScheme();syncSiteDDNS();};
$('site-form').addEventListener('submit',save);
document.querySelectorAll('.cancel-edit').forEach(button=>button.onclick=()=>$('editor').close());
document.querySelectorAll('.group-cancel').forEach(button=>button.onclick=()=>$('group-editor').close());
$('ddns-close').onclick=$('ddns-cancel').onclick=()=>$('ddns-editor').close();
function showRuntimeSettings(data){
  const settings=data.settings;
  $('runtime-port').value=data.configuredPort;
  $('runtime-port').placeholder=String(data.defaultPort);
  $('runtime-port-status').textContent=`当前监听 ${data.currentPort}。${data.restartRequired?'已保存 '+data.configuredPort+'，重启后生效。':'修改端口后需重启。'} 清空可恢复部署默认端口 ${data.defaultPort}。使用反向代理时需同步更新上游。`;
  for(const family of ['ipv4','ipv6']){
    const select=$(`runtime-${family}-source`);
    select.replaceChildren(new Option('自动',''),...data[`${family}Sources`].map(source=>new Option(source.label,source.id)));
    select.value=settings[`${family}Source`];
  }
  $('runtime-ipv6-interface').value=settings.ipv6Interface;
  $('runtime-ipv6-interface').placeholder=data.defaultIPv6Interface||'留空使用 HTTPS 查询';
  $('runtime-ipv6-prefix').value=settings.ipv6Prefix;
}
async function openRuntimeSettings(){
  try{
    showRuntimeSettings(await request('/api/settings'));
    $('runtime-error').textContent='';
    $('runtime-editor').showModal();
  }catch(error){message(error.message,true);}
}
$('runtime-edit').onclick=$('ddns-settings').onclick=openRuntimeSettings;
document.querySelectorAll('.runtime-close').forEach(button=>button.onclick=()=>$('runtime-editor').close());
$('runtime-form').onsubmit=async event=>{
  event.preventDefault();
  const button=$('runtime-save');
  if(button.disabled)return;
  button.disabled=true;$('runtime-error').textContent='';
  try{
    const settings=await request('/api/settings',{method:'PUT',body:JSON.stringify({
      panelPort:Number($('runtime-port').value),ipv4Source:$('runtime-ipv4-source').value,ipv6Source:$('runtime-ipv6-source').value,
      ipv6Interface:$('runtime-ipv6-interface').value,ipv6Prefix:$('runtime-ipv6-prefix').value
    })});
    showRuntimeSettings(settings);
    message(settings.restartRequired?'已保存，管理端口重启后生效':'运行设置已保存');
  }catch(error){$('runtime-error').textContent=error.message;}
  finally{button.disabled=false;}
};
async function refreshDDNSHistory(){
  const list=$('ddns-history-list');
  list.textContent='正在读取…';
  try{
    const entries=await request('/api/ddns/history');
    list.replaceChildren();
    if(!entries.length){list.textContent='暂无执行记录。';return;}
    for(const entry of entries){
      const row=document.createElement('div');
      const [label,kind]=ddnsState(entry);
      row.className='list-row';
      row.innerHTML=`<div class="list-row-main"><strong>${esc(entry.domain)} · ${esc(entry.type)}</strong><small>${esc(entry.message)}${entry.source?' · '+esc(entry.source):''}${entry.ip?' · '+esc(entry.ip):''}</small><small>${esc(certificateDate(entry.checkedAt))}</small></div>${tag(label,kind)}`;
      list.append(row);
    }
  }catch(error){list.textContent=error.message;}
}
$('ddns-history-open').onclick=()=>{$('ddns-history-editor').showModal();refreshDDNSHistory();};
$('ddns-history-refresh').onclick=refreshDDNSHistory;
document.querySelectorAll('.ddns-history-close').forEach(button=>button.onclick=()=>$('ddns-history-editor').close());
$('auth-form').addEventListener('submit',authSubmit);
$('account-edit').onclick=()=>{
  $('account-form').reset();$('account-username').value=state.username;$('account-error').textContent='';
  $('account-editor').showModal();
};
document.querySelectorAll('.account-cancel').forEach(button=>button.onclick=()=>$('account-editor').close());
$('account-editor').addEventListener('close',()=>{$('account-form').reset();$('account-error').textContent='';});
$('account-form').addEventListener('submit',async event=>{
  event.preventDefault();
  const button=$('account-save'),error=$('account-error');
  if(button.disabled)return;
  const idleLabel=button.textContent;
  button.disabled=true;button.textContent='正在保存…';error.textContent='';
  const data={username:$('account-username').value.trim(),currentPassword:$('account-current-password').value,newPassword:$('account-new-password').value,confirmPassword:$('account-confirm-password').value};
  try{
    const account=await request('/api/account',{method:'PUT',body:JSON.stringify(data)});
    state.username=account.username;$('admin-account-name').textContent=state.username;
    $('account-editor').close();message('管理员账号已更新，其他登录会话已失效');
  }catch(e){
    if(e.status===401){showAuth('login','登录已过期，请重新登录。');return;}
    error.textContent=e.message;
  }finally{button.textContent=idleLabel;button.disabled=false;}
});
$('job-zone').oninput=()=>{state.jobZoneEdited=true;};$('job-domain').oninput=()=>{if(!state.jobZoneEdited)$('job-zone').value='';};
function setPasswordVisible(visible){
  $('auth-password').type=visible?'text':'password';
  $('password-toggle').setAttribute('aria-label',visible?'隐藏密码':'显示密码');
}
$('password-toggle').onclick=()=>setPasswordVisible($('auth-password').type==='password');
$('logout').onclick=$('settings-logout').onclick=async()=>{try{await request('/api/auth/logout',{method:'POST'});showAuth('login');}catch(error){message(error.message,true);}};
let sensitiveAction=null;
function openSensitive(title,description,action){
  $('sensitive-form').reset();$('sensitive-error').textContent='';
  $('sensitive-title').textContent=title;$('sensitive-description').textContent=description;
  sensitiveAction=action;$('sensitive-editor').showModal();
}
document.querySelectorAll('.sensitive-cancel').forEach(button=>button.onclick=()=>$('sensitive-editor').close());
$('sensitive-editor').addEventListener('cancel',event=>{if($('sensitive-save').disabled)event.preventDefault();});
$('sensitive-editor').addEventListener('close',()=>{$('sensitive-form').reset();$('sensitive-error').textContent='';sensitiveAction=null;});
$('sensitive-form').onsubmit=async event=>{
  event.preventDefault();const action=sensitiveAction,button=$('sensitive-save'),error=$('sensitive-error');
  if(!action)return;button.disabled=true;error.textContent='';
  document.querySelectorAll('.sensitive-cancel').forEach(node=>node.disabled=true);
  try{await action($('sensitive-password').value);$('sensitive-editor').close();}
  catch(e){if(e.status===401){showAuth('login','登录已过期，请重新登录。');return;}error.textContent=e.message;$('sensitive-password').value='';}
  finally{button.disabled=false;document.querySelectorAll('.sensitive-cancel').forEach(node=>node.disabled=false);}
};
async function protectedDownload(url,password,fallback){
  const response=await fetch(url,{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({currentPassword:password})});
  if(!response.ok){const data=await response.json().catch(()=>({}));const error=new Error(data.error||`下载失败（${response.status}）`);error.status=response.status;throw error;}
  const filename=response.headers.get('Content-Disposition')?.match(/filename="?([^";]+)"?/i)?.[1]||fallback;
  const href=URL.createObjectURL(await response.blob()),link=document.createElement('a');link.href=href;link.download=filename;
  document.body.append(link);link.click();link.remove();setTimeout(()=>URL.revokeObjectURL(href),1000);
}
$('backup').onclick=()=>openSensitive('导出完整配置','备份包含管理员与反代认证密码哈希及 DNS 凭据，请验证当前密码。',password=>protectedDownload('/api/config/export',password,'caddygo-config.json'));
$('restore').onchange=async event=>{
  const file=event.target.files[0];if(!file)return;
  try{
    if(file.size>16*1024*1024)throw new Error('配置文件不能超过 16 MB');
    const body=await file.text(),backup=JSON.parse(body);
    if(Array.isArray(backup)){
      if(confirm('导入将覆盖现有路由规则，是否继续？')){await request('/api/restore',{method:'POST',body});message('配置已恢复并应用');await refresh();}
      return;
    }
    openSensitive('导入完整配置','导入将覆盖当前所有管理配置及管理员账号，请验证当前密码。',async password=>{
      const result=await request('/api/config/import',{method:'POST',body:JSON.stringify({...backup,currentPassword:password})});
      if(result.username){state.username=result.username;$('admin-account-name').textContent=state.username;}
      message('配置已恢复并应用');await refresh();
    });
  }catch(error){message(error.message,true);}finally{event.target.value='';}
};

function accessPolicyName(id){return state.accessPolicies.find(p=>p.id===id)?.name||'名单';}
function policyType(p){return p.automation?'自动封禁':p.mode==='allow'?'白名单':'黑名单';}
function fillAccessSelect(id,current=''){
  const select=$(id);
  select.replaceChildren(new Option('不额外限制',''),...state.accessPolicies.map(p=>new Option(`${policyType(p)} · ${p.name}`,p.id)));
  select.value=current||'';
}
function formatBanDuration(seconds){
  return seconds%3600===0?`${seconds/3600} 小时`:seconds%60===0?`${seconds/60} 分钟`:`${seconds} 秒`;
}
function renderAccessPolicies(){
  const list=$('access-list');list.replaceChildren();
  $('access-empty').classList.toggle('hidden',!!state.accessPolicies.length);
  list.classList.toggle('hidden',!state.accessPolicies.length);
  state.accessPolicies.forEach(policy=>{
    const count=state.listeners.filter(g=>g.accessPolicyId===policy.id).length+state.sites.filter(s=>s.accessPolicyId===policy.id).length;
    const row=document.createElement('article');row.className='list-row access-policy-row';
    const a=policy.automation;
    const filters=a?[a.methods?.join('/'),a.pathPrefixes?.join('、'),a.statusCodes?.join('/'),a.userAgents?.join('、')].filter(Boolean).join(' · '):'';
    const description=a?`${a.windowSeconds} 秒内达到 ${a.threshold} 次 · 封禁 ${formatBanDuration(a.banSeconds)}${filters?' · '+filters:''}`:policy.networks.slice(0,4).join(' · ')+(policy.networks.length>4?' …':'');
    row.innerHTML=`<div class="list-row-main"><strong>${esc(policy.name)} ${tag(policyType(policy),policy.mode==='allow'?'':'error')}</strong><small>${esc(description)}</small></div>${tag(a?`${policy.activeBans||0} 个封禁 · ${count} 处引用`:`${policy.networks.length} 个地址 · ${count} 处引用`,'neutral')}<div class="list-row-actions"></div>`;
    const actions=row.querySelector('.list-row-actions');
    if(a)actions.append(actionButton('封禁明细',()=>openAutoBans(policy)));
    actions.append(iconButton('edit','编辑名单',()=>openAccessPolicy(policy)),iconButton('delete','删除名单',()=>{if(confirm(`确定删除「${policy.name}」？`))mutate(`/api/access-policies/${encodeURIComponent(policy.id)}`,'DELETE',undefined,'名单已删除');},'delete'));
    list.append(row);
  });
}
function syncAccessMode(){
  const auto=$('access-mode').value==='auto';
  $('access-auto-fields').classList.toggle('hidden',!auto);
  ['access-window','access-threshold','access-ban-duration','access-ban-unit'].forEach(id=>{$(id).required=auto;$(id).disabled=!auto;});
  $('access-networks').required=!auto;
  $('access-networks-label').textContent=auto?'额外固定黑名单（可选）':'IP 地址或网段';
}
function syncBanDuration(){ $('access-ban-duration').max=String(604800/Number($('access-ban-unit').value)); }
$('access-ban-unit').onchange=syncBanDuration;
function openAccessPolicy(policy=null,mode='deny'){
  state.accessEditing=policy;
  $('access-title').textContent=policy?'编辑黑白名单':'添加黑白名单';
  $('access-name').value=policy?.name||'';$('access-mode').value=policy?.automation?'auto':policy?.mode||mode;
  $('access-networks').value=policy?.networks.join('\n')||'';
  const a=policy?.automation;
  $('access-window').value=a?.windowSeconds??60;$('access-threshold').value=a?.threshold??100;const seconds=a?.banSeconds??600,unit=seconds%3600===0?3600:seconds%60===0?60:1;
  $('access-ban-unit').value=String(unit);$('access-ban-duration').value=seconds/unit;syncBanDuration();
  $('access-methods').value=a?.methods?.join(', ')||'';$('access-paths').value=a?.pathPrefixes?.join('\n')||'';
  $('access-statuses').value=a?.statusCodes?.join(', ')||'';$('access-agents').value=a?.userAgents?.join('\n')||'';
  $('access-filters').open=!!(a?.methods?.length||a?.pathPrefixes?.length||a?.statusCodes?.length||a?.userAgents?.length);
  $('access-error').textContent='';syncAccessMode();$('access-editor').showModal();
}
$('access-mode').onchange=syncAccessMode;
$('access-add').onclick=()=>openAccessPolicy();
$('access-auto-add').onclick=()=>openAccessPolicy(null,'auto');
document.querySelectorAll('.access-cancel').forEach(b=>b.onclick=()=>$('access-editor').close());
$('access-form').onsubmit=async event=>{
  event.preventDefault();$('access-save').disabled=true;$('access-error').textContent='';
  const policy=state.accessEditing,auto=$('access-mode').value==='auto';
  const payload={name:$('access-name').value,mode:auto?'deny':$('access-mode').value,networks:$('access-networks').value.split(/[\s,，]+/).filter(Boolean)};
  if(auto)payload.automation={windowSeconds:Number($('access-window').value),threshold:Number($('access-threshold').value),banSeconds:Number($('access-ban-duration').value)*Number($('access-ban-unit').value),methods:$('access-methods').value.split(/[\s,，]+/).filter(Boolean),pathPrefixes:$('access-paths').value.split(/\r?\n/).map(v=>v.trim()).filter(Boolean),statusCodes:$('access-statuses').value.split(/[\s,，]+/).filter(Boolean).map(Number),userAgents:$('access-agents').value.split(/\r?\n/).map(v=>v.trim()).filter(Boolean)};
  try{
    await request(policy?`/api/access-policies/${encodeURIComponent(policy.id)}`:'/api/access-policies',{method:policy?'PUT':'POST',body:JSON.stringify(payload)});
    $('access-editor').close();message('名单已保存并应用');await refresh();
  }catch(error){$('access-error').textContent=error.message;}finally{$('access-save').disabled=false;}
};
async function refreshAutoBans(){
  const policy=state.banPolicy;if(!policy)return;
  const list=$('access-bans-list');
  try{
    const bans=await request(`/api/access-policies/${encodeURIComponent(policy.id)}/bans`);
    list.replaceChildren();
    if(!bans.length){list.innerHTML='<p class="summary-empty">当前没有封禁的 IP</p>';return;}
    bans.forEach(b=>{
      const row=document.createElement('div');row.className='list-row';
      row.innerHTML=`<div class="list-row-main"><strong>${esc(b.ip)}</strong><small>解封时间 ${esc(certificateDate(b.until))}</small></div>`;
      row.append(actionButton('解封',async()=>{try{await request(`/api/access-policies/${encodeURIComponent(policy.id)}/bans/${encodeURIComponent(b.ip)}`,{method:'DELETE'});await refreshAutoBans();await refresh();}catch(error){message(error.message,true);}}));
      list.append(row);
    });
  }catch(error){list.textContent=error.message;}
}
function openAutoBans(policy){state.banPolicy=policy;$('access-bans-title').textContent=policy.name;$('access-bans').showModal();refreshAutoBans();}
$('access-bans-refresh').onclick=refreshAutoBans;
document.querySelectorAll('.ban-close').forEach(b=>b.onclick=()=>$('access-bans').close());
function certificateDate(value){
  if(!value)return '—';
  return new Intl.DateTimeFormat('zh-CN',{year:'numeric',month:'2-digit',day:'2-digit',hour:'2-digit',minute:'2-digit',second:'2-digit',hour12:false}).format(new Date(value));
}
function managedStatus(entry){
  const c=entry.certificate||{};
  if(!entry.enabled)return {label:'已停用',kind:'off'};
  if(c.state==='active')return {label:!state.realCertificates&&state.mode==='preview'?'本地预览证书':c.renewalSoon?'临近到期':'已签发',kind:c.renewalSoon?'warning':''};
  if(c.state==='error')return {label:'异常',kind:'error'};
  return {label:state.mode==='skip'?'等待申请':'申请中',kind:'warning'};
}
function renderManagedCertificates(){
  const list=$('managed-certificates');list.replaceChildren();
  if(!state.certificates.length){
    const empty=document.createElement('div');empty.className='empty surface';
    empty.innerHTML='<div class="empty-icon">♧</div><h2>申请你的第一张独立证书</h2><p>可直接申请泛域名证书，无需先添加反代规则。</p><button class="button primary">＋ 申请证书</button>';
    empty.querySelector('button').onclick=()=>openCertificate();list.append(empty);return;
  }
  state.certificates.forEach(entry=>{
    const c=entry.certificate||{},status=managedStatus(entry);
    const card=document.createElement('article');card.className='managed-cert surface';
    card.innerHTML=`<div class="managed-cert-header"><div class="cert-identity"><span class="metric-icon green"><svg viewBox="0 0 24 24"><path d="M12 3 21 7v5c0 5-5 8-9 10-4-2-9-5-9-10V7Z"/><path d="m8 12 3 3 5-6"/></svg></span><div><strong>${esc(entry.domain)}</strong><small>${entry.domain.startsWith('*.')?'泛域名证书':'单域名证书'} · DNS-01</small></div></div><div class="cert-identity-actions">${tag(status.label,status.kind)}<button class="switch ${entry.enabled?'on':''}" role="switch" aria-checked="${entry.enabled}" aria-label="${entry.enabled?'停用':'启用'}自动续期"><span></span></button></div></div>
      <div class="cert-facts"><div><small>生效时间</small><strong>${esc(certificateDate(c.startsAt))}</strong></div><div><small>到期时间</small><strong>${esc(certificateDate(c.expiresAt))}</strong></div><div><small>剩余期限</small><strong>${c.expiresAt?esc(c.daysRemaining)+' 天':'—'}</strong></div><div><small>签发机构 / DNS</small><strong>${esc(c.issuer||(!state.realCertificates&&state.mode==='preview'?'本地 CA':entry.issuer==='zerossl'?'ZeroSSL':'Let’s Encrypt'))}</strong><small>${esc(providerLabels[entry.provider])}</small></div></div>
      <div class="managed-cert-footer"><span class="muted">${esc(c.message||'等待签发')}</span><div class="cert-row-actions"></div></div>`;
    const actions=card.querySelector('.cert-row-actions');
    card.querySelector('.switch').onclick=()=>{if(!entry.enabled&&!ensureProvider(entry.provider,null,'certs'))return;mutate(`/api/certificates/${encodeURIComponent(entry.id)}`,'PUT',{domain:entry.domain,provider:entry.provider,issuer:entry.issuer,email:entry.email||'',enabled:!entry.enabled},'证书自动管理已更新');};
    if(entry.enabled)actions.append(actionButton(c.state==='active'?'检查状态':'重试申请',()=>mutate(`/api/certificates/${encodeURIComponent(entry.id)}/retry`,'POST',undefined,'已提交证书检查')));
    actions.append(actionButton('明细',()=>openCertificateDetails(entry.domain,c,providerLabels[entry.provider])));
    if(entry.downloadable)actions.append(actionButton('下载证书',()=>openSensitive('下载证书','下载文件包含证书私钥，请验证当前密码并妥善保管。',password=>protectedDownload(`/api/certificates/${encodeURIComponent(entry.id)}/download`,password,'certificate.zip'))));
    actions.append(iconButton('edit','编辑证书',()=>openCertificate(entry)),iconButton('delete','删除证书任务',()=>{if(confirm(`删除 ${entry.domain} 的自动证书任务？`))mutate(`/api/certificates/${encodeURIComponent(entry.id)}`,'DELETE',undefined,'证书任务已删除');},'delete'));
    list.append(card);
  });
}
function openCertificateDetails(domain,c,provider){
  $('detail-domain').textContent=domain;
  const fields=$('detail-fields');fields.replaceChildren();
  const values=[['域名',(c.names||[domain]).join('，')],['颁发机构',c.issuer||'尚未签发'],['生效时间',certificateDate(c.startsAt)],['到期时间',certificateDate(c.expiresAt)],['剩余期限',c.expiresAt?`${c.daysRemaining} 天`:'—'],['DNS 服务商',provider||'自动验证'],['序列号',c.serial||'—']];
  for(const [label,value] of values){const row=document.createElement('div'),a=document.createElement('span'),b=document.createElement('strong');a.textContent=label;b.textContent=value;row.append(a,b);fields.append(row);}
  $('cert-details').showModal();
}
$('detail-close').onclick=$('detail-dismiss').onclick=()=>$('cert-details').close();
async function openCertificate(entry=null){
  if(!await providersReady())return;
  if(!entry&&!hasConfiguredProvider()){
    openProviderSettings('',null,'certs',()=>openCertificate());
    return;
  }
  state.certEditing=entry;$('cert-title').textContent=entry?'编辑证书':'申请 SSL / TLS 证书';
  $('cert-domain').value=entry?.domain||'';fillProviderSelect('cert-provider',entry?.provider);
  $('cert-issuer').value=entry?.issuer||'letsencrypt';$('cert-email').value=entry?.email||'';syncCertIssuer();
  $('cert-enabled').checked=entry?.enabled??true;$('cert-include-root').checked=false;
  $('cert-root-row').classList.toggle('hidden',!!entry);
  $('cert-error').textContent='';$('cert-save').textContent=entry?'保存设置':'申请证书';
  $('cert-editor').showModal();syncCertRoot();
}
function syncCertRoot(){
  const wildcard=$('cert-domain').value.trim().startsWith('*.');
  $('cert-root-row').classList.toggle('hidden',!!state.certEditing||!wildcard);
  if(!wildcard)$('cert-include-root').checked=false;
}
function syncCertIssuer(){
  const zero=$('cert-issuer').value==='zerossl';
  $('cert-email-row').classList.toggle('hidden',!zero);
  $('cert-email').required=zero;
}
$('cert-issuer').onchange=syncCertIssuer;
$('cert-add').onclick=()=>openCertificate();
$('cert-domain').oninput=syncCertRoot;
document.querySelectorAll('.cert-cancel').forEach(b=>b.onclick=()=>$('cert-editor').close());
$('cert-form').onsubmit=async event=>{
  event.preventDefault();
  const payload={domain:$('cert-domain').value,provider:$('cert-provider').value,issuer:$('cert-issuer').value,email:$('cert-issuer').value==='zerossl'?$('cert-email').value:'',enabled:$('cert-enabled').checked,includeRoot:$('cert-include-root').checked};
  if(payload.enabled&&!ensureProvider(payload.provider,'cert-editor','certs'))return;
  $('cert-save').disabled=true;$('cert-error').textContent='';
  try{
    const editing=state.certEditing;
    await request(editing?`/api/certificates/${encodeURIComponent(editing.id)}`:'/api/certificates',{method:editing?'PUT':'POST',body:JSON.stringify(payload)});
    $('cert-editor').close();navigate('certs');message(!state.realCertificates&&state.mode==='preview'?'已安排本地预览证书签发':'证书申请已提交，正在后台验证');await refresh();
  }catch(error){$('cert-error').textContent=error.message;}finally{$('cert-save').disabled=false;}
};
function ensureProvider(name,dialog,page){
  if(providerConfigured(name))return true;
  openProviderSettings(name,dialog,page);
  return false;
}
function openProviderSettings(name,dialog,page,resume){
  state.pendingProvider={dialog,page,resume};
  if(dialog&&$(dialog).open)$(dialog).close();
  navigate('providers');
  if(providerLabels[name]){
    openProvider(name);
    message(`请先填写 ${providerLabels[name]} 的 DNS API 凭据`,true);
  }else{
    message('请先在「DNS 服务商」填写 API 凭据',true);
  }
}
document.querySelectorAll('[data-dns-provider]').forEach(select=>select.onchange=()=>syncProviderHelp(select));
document.querySelectorAll('[data-configure-dns]').forEach(button=>button.onclick=()=>{
  const select=$(button.dataset.configureDns);
  openProviderSettings(select.value,button.closest('dialog').id,state.page);
});
function openProvider(name){
  state.providerEditing=name;
  const cf=name==='cloudflare';
  $('provider-title').textContent=`配置 ${providerLabels[name]}`;
  $('credential-id-row').classList.toggle('hidden',cf);$('credential-id').required=!cf;
  $('credential-id-label').textContent=name==='dnspod'?'ID':name==='alidns'?'AccessKey ID':'SecretId';
  $('credential-secret-label').textContent=name==='dnspod'?'Token':cf?'API Token':name==='alidns'?'AccessKey Secret':'SecretKey';
  $('credential-id').value='';$('credential-secret').value='';$('provider-error').textContent='';
  $('credential-hint').textContent=name==='dnspod'?'填写 DNSPod.CN 旧版 API Token 的 ID 和 Token。':cf?'请使用限制到目标 Zone 的 Token，授予 Zone Read 和 DNS Edit 权限。':'请使用具有目标域名 DNS 查询和记录变更权限的子账号密钥。';
  $('provider-editor').showModal();
}
document.querySelectorAll('.provider-cancel').forEach(b=>b.onclick=()=>{$('provider-editor').close();state.pendingProvider=null;});
$('provider-editor').addEventListener('cancel',()=>{state.pendingProvider=null;});
$('provider-form').onsubmit=async event=>{
  event.preventDefault();$('provider-save').disabled=true;$('provider-error').textContent='';
  try{
    await request(`/api/providers/${encodeURIComponent(state.providerEditing)}`,{method:'PUT',body:JSON.stringify({keyId:$('credential-id').value,secret:$('credential-secret').value})});
    $('credential-id').value='';$('credential-secret').value='';
    $('provider-editor').close();message('DNS API 凭据已保存');
    if(providerRequest)await providerRequest.catch(()=>{});
    await refresh();
    const pending=state.pendingProvider;state.pendingProvider=null;
    if(pending){
      navigate(pending.page);
      if(pending.resume)await pending.resume();
      if(pending.dialog){
        const dialog=$(pending.dialog);
        dialog.querySelectorAll('[data-dns-provider]').forEach(select=>fillProviderSelect(select.id,select.value));
        if(pending.dialog==='editor')syncSiteDDNS();
        dialog.showModal();
      }
    }
  }catch(error){$('provider-error').textContent=error.message;}finally{$('provider-save').disabled=false;}
};
boot().then(()=>{
  if('serviceWorker' in navigator)navigator.serviceWorker.register('/sw.js').catch(()=>{});
});
let polling=false;
setInterval(async()=>{
  if(document.hidden||$('app').classList.contains('hidden')||document.querySelector('dialog[open]')||polling)return;
  polling=true;try{await refresh();}finally{polling=false;}
},5000);

function batchTarget(domain,url,enabled,note){
  const match=typeof url==='string'&&/^(https?):\/\/([^/?#@\s]+)\/?$/.exec(url);
  if(!match)throw Error('上游须为 http(s)://主机:端口，不支持路径或凭据');
  return {domain,upstream:match[2],upstreamProtocol:match[1],enabled,note};
}
function batchPayload(text,listener){
  text=text.trim();
  if(!text.startsWith('{')){
    const rules=text.split(/\r?\n/).map((line,i)=>{
      const [domain,url,status='on',...note]=line.trim().split(/\s+/);
      try{
        if(!['on','off'].includes(status))throw Error('状态应为 on 或 off');
        return batchTarget(domain,url,status==='on',note.join(' '));
      }catch(e){throw Error('第 '+(i+1)+' 行：'+e.message);}
    });
    return {...listener,rules};
  }
  let input;
  try{input=JSON.parse(text);}catch{throw Error('JSON 格式错误，请检查模板');}
  function only(obj,keys){
    if(!obj||Object.keys(obj).some(k=>!keys.includes(k)))throw Error('存在不支持的字段，请按模板转换。认证、IP/UA 过滤、路径、负载均衡等不能自动迁移。');
  }
  if('ReverseProxyRuleList' in input){
    only(input,['ReverseProxyRuleList']);
    const groups=input.ReverseProxyRuleList;
    if(!Array.isArray(groups)||groups.length!==1)throw Error('请仅保留一个脱敏的 Lucky 监听组');
    const g=groups[0];
    only(g,['ListenPort','EnableTLS','Enable','ProxyList','RuleName','RuleKey']);
    if(typeof g.EnableTLS!=='boolean'||typeof g.Enable!=='boolean'||!Array.isArray(g.ProxyList))throw Error('Lucky 监听配置不完整');
    const rules=g.ProxyList.flatMap((row,i)=>{
      only(row,['Domains','Locations','Enable','Remark','Key']);
      if(!Array.isArray(row.Locations)||row.Locations.length!==1||!Array.isArray(row.Domains)||!row.Domains.length||typeof row.Enable!=='boolean')throw Error('Lucky 第 '+(i+1)+' 条须包含域名、单一上游及启停状态');
      return row.Domains.map(domain=>batchTarget(domain,row.Locations[0],g.Enable&&row.Enable,row.Remark));
    });
    input={listenPort:g.ListenPort,listenScheme:g.EnableTLS?'https':'http',rules};
  }
  only(input,['listenPort','listenScheme','rules']);
  if(input.listenPort!==listener.listenPort||input.listenScheme!==listener.listenScheme)throw Error('请切换到与文件端口及协议一致的监听组');
  if(!Array.isArray(input.rules))throw Error('缺少规则数组');
  input.rules.forEach((row,i)=>{
    try{only(row,['domain','upstream','upstreamProtocol','enabled','note','dnsProvider']);}
    catch(e){throw Error('第 '+(i+1)+' 条：'+e.message);}
  });
  return input;
}
function openBatch(group){
  const dialog=$('batch-editor'),area=$('batch-text'),file=$('batch-file'),result=$('batch-result'),apply=$('batch-apply'),preview=$('batch-preview');
  const listener={listenPort:group.port,listenScheme:group.scheme};
  $('batch-title').textContent='批量导入 · '+group.scheme.toUpperCase()+' :'+group.port;
  $('batch-template').href='data:application/json;charset=utf-8,'+encodeURIComponent(JSON.stringify({...listener,rules:[batchTarget('nas.example.org','http://localhost:8080',false,'示例')]},null,2));
  let pending;
  function clear(){pending=null;apply.disabled=true;result.textContent='';}
  area.value=file.value='';clear();
  area.oninput=clear;
  file.onchange=async()=>{
    clear();
    const f=file.files[0];
    if(!f)return;
    area.value='';
    if(f.size>1048576){result.textContent='文件超过 1 MB';return;}
    area.disabled=preview.disabled=file.disabled=true;
    $('batch-close').disabled=true;dialog.oncancel=e=>e.preventDefault();
    try{area.value=await f.text();clear();}catch{result.textContent='读取文件失败';}
    finally{area.disabled=preview.disabled=file.disabled=$('batch-close').disabled=false;dialog.oncancel=null;}
  };
  dialog.onclose=()=>{pending=null;area.value=file.value=result.textContent='';};
  $('batch-close').onclick=()=>dialog.close();
  async function run(save){
    preview.disabled=apply.disabled=area.disabled=file.disabled=$('batch-close').disabled=true;
    dialog.oncancel=e=>e.preventDefault();
    try{
      const body=save?pending:JSON.stringify(batchPayload(area.value,listener));
      const rows=await request('/api/sites/batch'+(save?'?apply=true':''),{method:'POST',body});
      if(save){
        dialog.close();state.collapsed.delete(group.port);$('site-search').value='';
        message('已添加 '+rows.length+' 条子规则');await refresh();return;
      }
      result.textContent='将添加 '+rows.length+' 条'+(group.enabled===false?'（监听已停用）':'')+'\n'+rows.map(s=>[s.enabled?'开启':'关闭',s.domain,'→',s.upstreamProtocol+'://'+s.upstream,s.dnsProvider||'',s.note].join(' ')).join('\n');
      pending=body;apply.disabled=false;
    }catch(e){result.textContent=e.message;}
    finally{preview.disabled=area.disabled=file.disabled=$('batch-close').disabled=false;dialog.oncancel=null;}
  }
  preview.onclick=()=>run(false);
  apply.onclick=()=>run(true);
  dialog.showModal();
}

let trafficReport,trafficVersion=0;
function trafficBytes(n){
  const i=Math.min(4,Math.floor(Math.log2(Math.max(n,1))/10));
  return (n/1024**i).toLocaleString('zh-CN',{maximumFractionDigits:2})+' '+['B','KiB','MiB','GiB','TiB'][i];
}
function trafficChoices(id,items){
  const el=$(id),selected=el.value;
  if(document.activeElement===el)return;
  el.replaceChildren(el.options[0],...items.map(v=>new Option(v,v)));
  if(items.includes(selected))el.value=selected;
}
async function loadTraffic(){
  const version=++trafficVersion;
  $('traffic').setAttribute('aria-busy','true');
  if(!trafficReport)$('traffic-state').textContent='正在加载访问分析…';
  trafficChoices('traffic-domain',[...new Set(state.sites.map(s=>s.domain))].sort());
  trafficChoices('traffic-port',state.listeners.map(l=>String(l.port)));
  const params=new URLSearchParams(['hours','domain','port'].map(k=>[k,$('traffic-'+k).value]));
  try{
    const data=await request('/api/traffic?'+params);
    if(version!==trafficVersion)return;
    trafficReport=data;
    $('traffic-data').classList.toggle('hidden',!data.options.enabled);
    $('traffic-state').textContent=(data.options.enabled?(data.options.sites?.length?'指定站点':'全部站点')+' · 每 5 秒刷新':'已关闭 · 未采集访问数据')+(data.fault?' · 统计存储异常，请检查磁盘和权限':'')+(data.dropped?' · 本次运行已跳过 '+data.dropped+' 条':'');
    if(!data.options.enabled)return;
    const s=data.summary;
    const security=data.security;
    const cards=[
      ['请求数',s.Requests.toLocaleString()],['出站流量',trafficBytes(s.Out)],
      ['估算访客',s.Visitors.toLocaleString()],['P95 耗时',s.Requests?'≤ '+s.P95+' ms':'—'],
      ['安全拦截',security?.known?security.blocked.toLocaleString():'未统计',security?.known && security.known<s.Requests?'部分统计':''],
      ['当前封禁 IP',security?.activeBannedIPs?.toLocaleString()??'—','全局实时 · 自动封禁']
    ];
    $('traffic-cards').innerHTML=cards.map(([name,value,note])=>'<div><span>'+name+'</span><strong>'+value+'</strong>'+(note?'<small>'+note+'</small>':'')+'</div>').join('');
    renderTrafficPlots();
  }catch(e){if(version===trafficVersion){$('traffic-data').classList.add('hidden');$('traffic-state').textContent=e.message;}}
  finally{if(version===trafficVersion)$('traffic').removeAttribute('aria-busy');}
}
let trafficTrendTime;
function renderTrafficTrend(report,measure){
  const plot=$('traffic-plot'),point=$('traffic-point');
  const values=Array.from(report.series,row=>{
    const value=row?.[measure];
    return Number.isFinite(value)&&value>=0?value:null;
  });
  const peak=values.reduce((max,value)=>Math.max(max,value??0),0);
  const inset=4,top=8,bottom=132;
  const spacing=(100-2*inset)/Math.max(1,values.length-1);
  const samples=values.map((value,i)=>({
    time:report.start+report.step*i,value,
    x:values.length===1?50:inset+i*spacing,
    y:value===null?null:bottom-(peak?value/peak:0)*(bottom-top)
  }));
  const runs=[];
  let run;
  for(const sample of samples){
    if(sample.y===null){run=null;continue;}
    if(!run){run=[];runs.push(run);}
    run.push(sample);
  }
  const svg=(tag,attributes)=>{
    const element=document.createElementNS('http://www.w3.org/2000/svg',tag);
    for(const [name,value] of Object.entries(attributes))element.setAttribute(name,value);
    return element;
  };
  const chart=svg('svg',{'aria-hidden':'true'});
  // Stretch the paths to fit the chart. Draw circles outside this viewBox to keep them round.
  const graph=svg('svg',{viewBox:'0 0 100 140',preserveAspectRatio:'none'});
  const defs=svg('defs',{});
  const gradient=svg('linearGradient',{id:'traffic-trend-gradient',x1:'0%',x2:'0%',y1:'0%',y2:'100%'});
  gradient.append(svg('stop',{offset:'0%','stop-opacity':0.14}),svg('stop',{offset:'100%','stop-opacity':0}));
  defs.append(gradient);
  graph.append(defs);
  for(const y of [top,(top+bottom)/2,bottom]){
    graph.append(svg('line',{class:'traffic-trend-grid',x1:inset,x2:100-inset,y1:y,y2:y,'vector-effect':'non-scaling-stroke'}));
  }
  const lines=runs.map(samples=>'M '+samples.map(({x,y})=>`${x} ${y}`).join(' L '));
  const area=runs.map((samples,i)=>`${lines[i]} L ${samples.at(-1).x} ${bottom} L ${samples[0].x} ${bottom} Z`);
  graph.append(svg('path',{d:area.join(' '),fill:'url(#traffic-trend-gradient)',stroke:'none'}),
    svg('path',{class:'traffic-trend-line',d:lines.join(' '),'vector-effect':'non-scaling-stroke'}));
  chart.append(graph);
  for(const samples of runs){
    if(samples.length===1){
      const [{x,y}]=samples;
      chart.append(svg('circle',{class:'traffic-trend-dot',cx:x+'%',cy:y,r:1.5}));
    }
  }
  const gap=svg('line',{class:'traffic-trend-gap',y1:top,y2:bottom,visibility:'hidden'});
  const marker=svg('circle',{class:'traffic-trend-marker',r:4,visibility:'hidden'});
  chart.append(gap,marker);
  plot.replaceChildren(chart);

  function label({time,value}){
    const date=new Date(time*1000).toISOString();
    const timestamp=date.slice(5,10)+(report.step===3600?' '+date.slice(11,16):'');
    const formatted=value===null?'—':measure==='Out'?trafficBytes(value):value.toLocaleString();
    return timestamp+' UTC · '+formatted;
  }
  const last=samples.length-1;
  let selected=samples.findIndex(sample=>sample.time===trafficTrendTime);
  function select(index){
    if(last<0)return;
    selected=Math.max(0,Math.min(index,last));
    const sample=samples[selected],x=sample.x+'%',caption=label(sample);
    trafficTrendTime=sample.time;
    plot.setAttribute('aria-valuenow',selected);
    plot.setAttribute('aria-valuetext',caption);
    if(point.textContent!==caption)point.textContent=caption;
    if(sample.y===null){
      gap.setAttribute('x1',x);
      gap.setAttribute('x2',x);
    }else{
      marker.setAttribute('cx',x);
      marker.setAttribute('cy',sample.y);
    }
    gap.setAttribute('visibility',sample.y===null?'visible':'hidden');
    marker.setAttribute('visibility',sample.y===null?'hidden':'visible');
  }
  function selectPointer(event){
    const {left,width}=plot.getBoundingClientRect();
    if(width>0){
      const x=100*(event.clientX-left)/width;
      select(last===0?0:Math.round((x-inset)/spacing));
    }
  }
  plot.tabIndex=last<0?-1:0;
  plot.setAttribute('aria-valuemax',Math.max(0,last));
  if(selected>=0||document.activeElement===plot&&last>=0){
    select(selected>=0?selected:last);
  }else{
    trafficTrendTime=undefined;
    const caption=last>=0&&report.summary.Requests?'悬停、点按或使用方向键查看数值':'此期间暂无记录';
    point.textContent=caption;
    plot.setAttribute('aria-valuenow',Math.max(0,last));
    plot.setAttribute('aria-valuetext',last>=0?label(samples[last]):caption);
  }
  plot.onfocus=()=>select(selected>=0?selected:last);
  plot.onpointermove=event=>{if(event.pointerType!=='touch')selectPointer(event);};
  plot.onclick=selectPointer;
  plot.onkeydown=event=>{
    if(last<0)return;
    const index=selected>=0?selected:last;
    switch(event.key){
      case 'ArrowLeft':select(index-1);break;
      case 'ArrowRight':select(index+1);break;
      case 'Home':select(0);break;
      case 'End':select(last);break;
      default:return;
    }
    event.preventDefault();
  };
}
function renderTrafficPlots(){
  const report=trafficReport;
  if(!report?.series)return;
  const measure=$('traffic-measure').value;
  renderTrafficTrend(report,measure);
  const entries=Object.entries(report[$('traffic-dimension').value]||{}).sort((a,b)=>b[1]-a[1]||a[0].localeCompare(b[0])).slice(0,10);
  const list=$('traffic-list');
  list.replaceChildren(...entries.map(([name,n])=>{
    const row=document.createElement('div'),meter=document.createElement('progress');
    meter.value=n;meter.max=entries[0][1];
    meter.setAttribute('aria-label',`${name}：${n.toLocaleString()}`);
    row.innerHTML='<span>'+esc(name)+'</span><b>'+n.toLocaleString()+'</b>';
    row.append(meter);return row;
  }));
  if(!entries.length)list.textContent='暂无记录';
}
for(const field of ['hours','domain','port'])$('traffic-'+field).onchange=loadTraffic;
$('traffic-measure').onchange=$('traffic-dimension').onchange=renderTrafficPlots;
$('traffic-mode').onchange=()=>$('traffic-sites').classList.toggle('hidden',$('traffic-mode').value!=='some');
$('traffic-settings').onclick=async()=>{
  await loadTraffic();
  if(!trafficReport)return;
  const o=trafficReport.options;
  $('traffic-mode').value=!o.enabled?'off':o.sites?.length?'some':'all';
  $('traffic-sites').replaceChildren(...state.sites.map(s=>{
    const label=document.createElement('label'),input=document.createElement('input');
    input.type='checkbox';input.value=s.id;input.checked=o.sites?.includes(s.id)||false;
    label.append(input,document.createTextNode(s.domain+':'+port(s)));return label;
  }));
  $('traffic-mode').onchange();
  $('traffic-days').value=o.days;$('traffic-mb').value=o.mb;
  $('traffic-storage').textContent='日志占用 '+trafficBytes(trafficReport.size)+' · 关闭即停止采集，历史数据按保留期限清理。容量上限仅适用于日志。';
  $('traffic-error').textContent='';$('traffic-dialog').showModal();
};
$('traffic-close').onclick=()=>$('traffic-dialog').close();
$('traffic-form').onsubmit=async event=>{
  event.preventDefault();
  const mode=$('traffic-mode').value;
  const sites=mode==='all'?[]:[...$('traffic-sites').querySelectorAll(':checked')].map(el=>el.value);
  if(mode==='some'&&!sites.length){$('traffic-error').textContent='请选择至少一个站点';return;}
  $('traffic-save').disabled=true;
  try{
    await request('/api/traffic',{method:'PUT',body:JSON.stringify({enabled:mode!=='off',sites,days:Number($('traffic-days').value),mb:Number($('traffic-mb').value)})});
    $('traffic-dialog').close();await loadTraffic();message('统计设置已保存');
  }catch(e){$('traffic-error').textContent=e.message;}
  finally{$('traffic-save').disabled=false;}
};

let trafficLogVersion=0,trafficLogController=null,trafficLogNext='',trafficLogFilters;
const trafficLogLimit=50;
function trafficLogQuery(cursor){
  const params=new URLSearchParams(trafficLogFilters);
  params.set('limit',String(trafficLogLimit));
  const status=$('traffic-log-status');
  if(status.value)params.set('status',String(status.valueAsNumber));
  if(cursor)params.set('cursor',cursor);
  return params;
}
function validTrafficLogItem(item){
  if(!item||typeof item!=='object'||Object.keys(item).length!==7)return false;
  const {timestamp,domain,port,status,method,path,durationMs}=item;
  if(typeof domain!=='string'||typeof path!=='string')return false;
  const host=domain.replace(/^\*\./,''),labels=host.split('.');
  if(host.length>253||labels.length<2||labels.some(label=>!/^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/.test(label)||/\s/.test(label)))return false;
  if(labels.length===4&&labels.every(label=>/^(?:0|[1-9][0-9]{0,2})$/.test(label)&&Number(label)<256))return false;
  const integer=(value,min,max)=>Number.isSafeInteger(value)&&value>=min&&value<=max;
  return integer(timestamp,1,253402300799)&&integer(port,1,65535)&&integer(status,100,599)&&
    integer(durationMs,0,1e12)&&['GET','POST','HEAD','PUT','PATCH','DELETE','OPTIONS','CONNECT','TRACE','OTHER'].includes(method)&&
    (path==='(other)'||(path.startsWith('/')&&path.length<=512&&!/[\r\n\x00?#]/.test(path)));
}
function validTrafficLogResponse(data,cursor){
  if(!data||typeof data!=='object'||Array.isArray(data)||
    Object.keys(data).some(key=>!['items','hasMore','partial','nextCursor','incomplete','reason','disabled'].includes(key)))return false;
  if(typeof data.hasMore!=='boolean'||typeof data.partial!=='boolean'||
    !Array.isArray(data.items)||data.items.length>trafficLogLimit||!data.items.every(validTrafficLogItem))return false;
  if(['incomplete','disabled'].some(key=>key in data&&typeof data[key]!=='boolean'))return false;
  if(data.incomplete&&!data.partial||'reason' in data&&(!data.partial||!['scan_budget','logs_changed'].includes(data.reason)))return false;
  const next=data.nextCursor;
  if(data.hasMore){
    if(typeof next!=='string'||next.length!==64||!/^[0-9a-f]{64}$/.test(next)||next===cursor)return false;
  }else if('nextCursor' in data&&next!=='')return false;
  return !data.disabled||(!data.hasMore&&!data.partial&&data.items.length===0);
}
function trafficLogRow(item){
  const row=document.createElement('article'),time=document.createElement('time'),domain=document.createElement('span'),status=document.createElement('b'),path=document.createElement('span'),duration=document.createElement('span');
  row.className='traffic-log-row';row.setAttribute('role','listitem');
  const date=new Date(item.timestamp*1000);
  time.dateTime=date.toISOString();time.title=date.toISOString();time.textContent=date.toLocaleString();
  const domainLabel=item.domain+(item.domain.startsWith('*.')?'（泛域名汇总）':'');
  domain.className='traffic-log-domain';domain.textContent=domainLabel+' : '+item.port;
  status.className='traffic-log-status status-'+Math.floor(item.status/100)+'xx';status.textContent=item.status;
  path.className='traffic-log-path';path.textContent=item.method+' '+item.path;
  duration.className='traffic-log-duration';duration.textContent=item.durationMs+' ms';
  row.append(time,domain,status,path,duration);return row;
}
async function loadTrafficLogs(continuing=false){
  const dialog=$('traffic-logs-dialog');
  if(!dialog.open)return;
  const cursor=continuing?trafficLogNext:'';
  if(continuing&&!cursor)return;
  const version=++trafficLogVersion;
  trafficLogController?.abort();
  const list=$('traffic-log-list'),state=$('traffic-log-state'),error=$('traffic-log-error');
  const refresh=$('traffic-log-refresh'),more=$('traffic-log-more');
  error.textContent='';
  if(!continuing){
    trafficLogNext='';
    state.textContent='';
  }
  more.hidden=!trafficLogNext;
  if(!$('traffic-log-status').reportValidity()){
    list.textContent='';
    list.setAttribute('aria-busy','false');
    refresh.disabled=more.disabled=false;
    return;
  }
  const controller=new AbortController();trafficLogController=controller;
  list.setAttribute('aria-busy','true');
  if(!continuing&&!list.firstElementChild)list.textContent='正在读取日志…';
  refresh.disabled=more.disabled=true;
  try{
    const data=await request('/api/traffic/logs?'+trafficLogQuery(cursor),{signal:controller.signal});
    if(version!==trafficLogVersion||!dialog.open)return;
    if(!validTrafficLogResponse(data,cursor)){
      trafficLogNext='';
      state.textContent='';
      if(list.firstElementChild)error.textContent='日志响应无效，当前显示上次结果。请刷新日志。';
      else{list.textContent='';error.textContent='日志响应无效，请刷新日志。';}
      return;
    }
    trafficLogNext=data.nextCursor||'';
    if(data.disabled){
      list.textContent='访问分析已关闭，未读取保留日志。';
      state.textContent='';trafficLogNext='';
    }else{
      const rows=data.items.map(trafficLogRow);
      list.replaceChildren(...rows);
      list.scrollTop=0;
      if(!rows.length)list.textContent=data.hasMore?'本页暂无匹配日志。':data.incomplete||continuing?'本页没有更多匹配日志。':'当前筛选条件下暂无日志。';
      if(data.incomplete)state.textContent=data.hasMore?'当前快照有缺失，可继续查看剩余日志。':'当前快照有缺失，可刷新重新查询。';
      else if(data.partial)state.textContent=data.hasMore?'已达本次扫描上限，可继续扫描。':'扫描未完成，可刷新重新查询。';
      else state.textContent=data.hasMore?'还有匹配记录，可继续加载。':'已读完当前快照。';
    }
  }catch(e){
    if(version!==trafficLogVersion||!dialog.open||e.name==='AbortError')return;
    if(cursor&&e.status===400){
      trafficLogNext='';
      state.textContent='';
      error.textContent='继续加载已失效，请刷新日志。';
    }else{
      error.textContent=e.message;
      if(!continuing)list.textContent='';
    }
  }finally{
    if(version===trafficLogVersion&&dialog.open){
      trafficLogController=null;
      list.setAttribute('aria-busy','false');
      refresh.disabled=more.disabled=false;
      more.hidden=!trafficLogNext;
    }
  }
}
$('traffic-logs').onclick=()=>{
  const filters=['hours','domain','port'].map(k=>[k,$('traffic-'+k)]);
  trafficLogFilters=filters.map(([k,select])=>[k,select.value]);
  $('traffic-log-status').value='';$('traffic-log-error').textContent='';
  $('traffic-log-filters').textContent=filters.map(([,select])=>select.selectedOptions[0]?.textContent||'').join(' · ');
  $('traffic-logs-dialog').showModal();loadTrafficLogs();
};
$('traffic-log-refresh').onclick=()=>loadTrafficLogs();
$('traffic-log-more').onclick=()=>loadTrafficLogs(true);
$('traffic-log-status').onchange=()=>loadTrafficLogs();
function clearTrafficLogs(){
  if(!trafficLogFilters)return;
  trafficLogFilters=null;
  trafficLogVersion++;
  trafficLogController?.abort();
  trafficLogController=null;trafficLogNext='';
  $('traffic-log-list').replaceChildren();
  $('traffic-log-list').setAttribute('aria-busy','false');
  $('traffic-log-state').textContent=$('traffic-log-error').textContent='';
  $('traffic-log-more').hidden=true;
}
function closeTrafficLogs(){
  $('traffic-logs-dialog').close();
  clearTrafficLogs();
}
$('traffic-log-close').onclick=$('traffic-logs-close-icon').onclick=closeTrafficLogs;
$('traffic-logs-dialog').addEventListener('cancel',event=>{
  event.preventDefault();
  closeTrafficLogs();
});
$('traffic-logs-dialog').addEventListener('close',()=>{
  if(!$('traffic-logs-dialog').open)clearTrafficLogs();
});

const geoLabels={Country:'国家或地区 · DB-IP Lite',ASN:'网络运营商（AS 归属） · DB-IP Lite',City:'城市估算 · DB-IP Lite（约 120 MB）'};
let geoRefreshID=0;
async function geoRefresh(){
  const refreshID=++geoRefreshID;
  try{
    const slots=await request('/api/geo');
    if(refreshID!==geoRefreshID)return;
    for(const [kind,s] of Object.entries(slots)){
      const row=$('geo-'+kind);
      if(!row)continue;
      const details=[s.State,s.Source,s.Version,s.Size?trafficBytes(s.Size):'',s.Updated?new Date(s.Updated*1000).toLocaleString():'',s.Error];
      if(s.Busy)details.push('下载中 '+trafficBytes(s.Bytes)+(s.Total>0?' / '+trafficBytes(s.Total):''));
      row.querySelector('p').textContent=details.filter(Boolean).join(' · ');
      row.querySelector('input').hidden=s.Mode!=='local'||s.Busy;
      row.querySelector('[data-mode="dbip"]').textContent=s.Mode==='dbip'&&s.Size?'检查 DB-IP 更新':'开启并下载（DB-IP 免账号）';
      row.querySelector('[data-mode="auto"]').textContent=s.Mode==='auto'&&s.Size?'检查 MaxMind 更新':'MaxMind 更新（需凭据）';
      for(const button of row.querySelectorAll('button'))button.disabled=s.Busy&&button.dataset.mode!=='off';
    }
  }catch(e){if(refreshID===geoRefreshID)$('geo-error').textContent=e.message;}
}
async function geoAction(kind,mode,file){
  const error=$('geo-'+kind).querySelector('.geo-action-error');
  error.textContent='';
  try{
    if(file){
      await request('/api/geo/'+kind,{method:'POST',headers:{'Content-Type':'application/octet-stream'},body:file});
    }else{
      if(mode==='clean'&&!confirm('关闭并删除 '+kind+' 数据库？历史统计仍按保留期清理。'))return;
      await request('/api/geo',{method:'PUT',body:JSON.stringify({kind,mode:mode==='clean'?'off':mode,clean:mode==='clean'})});
    }
  }catch(e){error.textContent=e.message;}
  await geoRefresh();
}
$('geo-slots').replaceChildren(...Object.entries(geoLabels).map(([kind,title])=>{
  const row=document.createElement('section');
  row.id='geo-'+kind;
  row.innerHTML='<strong>'+title+'</strong><p class="muted"></p><div class="traffic-filters"></div>';
  for(const [mode,label] of Object.entries({off:'关闭',dbip:'开启并下载（DB-IP 免账号）',auto:'MaxMind 更新（需凭据）',local:'本地上传',clean:'清理'})){
    const button=document.createElement('button');button.className='button secondary';button.dataset.mode=mode;
    if(mode==='dbip')button.className='button primary';
    button.textContent=label;button.onclick=()=>geoAction(kind,mode);row.querySelector('div').append(button);
  }
  const input=document.createElement('input');input.type='file';input.accept='.mmdb';input.hidden=true;
  input.setAttribute('aria-label','上传 '+kind+' MMDB');
  input.onchange=()=>{if(input.files[0])geoAction(kind,null,input.files[0]);input.value='';};
  const error=document.createElement('p');
  error.className='geo-action-error auth-error';
  error.setAttribute('role','alert');
  row.append(input,error);return row;
}));
setInterval(()=>{
  if(state.page==='settings'&&!document.hidden&&!$('app').classList.contains('hidden'))geoRefresh();
},1500);
