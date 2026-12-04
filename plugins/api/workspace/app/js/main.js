// ---------- Labels (display only; flow rules stay on the server) ----------
// One vocabulary everywhere: list, board, filter and detail. "Blocked" is a tag, not a state.
const STATES = [['unassigned', '待分配'], ['handling', '处理中'], ['accepting', '验收中'], ['completed', '已完成'], ['cancelled', '已取消']];
const ACTOR_LABEL = { owner: '负责人', assignee: '处理人', reviewer: '验收人', addressee: '被提问人' };
const execLabel = (ex, pos) => pos && pos.Status !== 'active' ? '任务已结束' : ex.Writable ? '进行中' : '已停止（被取消或转交）';
const OUTCOME_LABEL = { pending: '待验收', approved: '已通过', rejected: '未通过' };
// Acceptance is fixed when a task is created: manual waits for the owner's
// verdict, none completes on a submitted result.
const ACCEPTANCE_LABEL = { manual: '需负责人验收', none: '免验收：提交结果即完成' };
const KIND_LABEL = { 'task.owner': '移交负责人', comment: '留言', result: '结果', question: '提问', answer: '回答', 'review.approved': '验收通过', 'review.rejected': '验收退回', 'task.created': '创建任务', 'task.basis': '修改要求', 'plan.changed': '调整子任务', 'question.closed': '关闭问题' };

// ---------- State ----------
const $ = id => document.getElementById(id);
const prefix = location.pathname.replace(/\/app$/, '');
const retryKeys = new Map();
let selected = '', cursor = '', busy = false, pendingRefresh = false, view = 'mine';
const pendingIDs = new Set(); // changed tasks not yet re-read
let inboxIDs = new Set(); // tasks currently waiting on the signed-in user
let blockedMine = new Set(); // the user's own tasks waiting on required subtasks
let expandBasis = ''; // a task created incomplete keeps its agreement editor open

// ---------- Helpers ----------
function el(tag, text, cls) {
  const n = document.createElement(tag);
  if (text !== undefined && text !== null) n.textContent = text;
  if (cls) n.className = cls;
  return n;
}
function h(tag, cls, ...children) {
  const n = el(tag, undefined, cls);
  for (const c of children) if (c !== null && c !== undefined && c !== false) n.append(c);
  return n;
}
function notice(s) { $('project-notice').textContent=$('project-dialog').open?s:''; $('notice').textContent = s; $('members-notice').textContent = $('members-dialog').open ? s : ''; $('password-notice').textContent = $('password-dialog').open ? s : '' }
function formdata(form) { return Object.fromEntries(new FormData(form)) }
function handle(fn) {
  return async e => {
    e?.preventDefault();
    if (busy) return;
    busy = true;
    try { notice(''); await fn(e) } catch (x) { notice(x.message) } finally { busy = false }
  };
}
function button(text, fn, cls = '') {
  const b = el('button', text, cls);
  b.type = 'button';
  b.onclick = handle(fn);
  return b;
}
function field(labelText, input) { const l = el('label', labelText); l.append(input); return l }
function textarea(name, required, placeholder) {
  const t = el('textarea'); t.name = name; t.required = !!required; if (placeholder) t.placeholder = placeholder; return t;
}
function time(v) { return v ? new Date(v).toLocaleString() : '' }
function ago(v) {
  const m = Math.max(0, Math.round((Date.now() - new Date(v)) / 60000));
  return m < 1 ? '刚刚' : m < 60 ? m + ' 分钟前' : m < 1440 ? Math.round(m / 60) + ' 小时前' : Math.round(m / 1440) + ' 天前';
}

// Writes reuse the same Idempotency-Key until a definite answer arrives.
async function api(path, method = 'GET', data, headers = {}) {
  const fingerprint = method + ' ' + path + ' ' + JSON.stringify(data);
  let requestKey = '';
  if (method !== 'GET') {
    requestKey = retryKeys.get(fingerprint) || crypto.randomUUID();
    if (retryKeys.size >= 256) retryKeys.delete(retryKeys.keys().next().value);
    retryKeys.set(fingerprint, requestKey);
  }
  const r = await fetch(prefix + path, {
    method,
    headers: { 'Content-Type': 'application/json', 'X-Taskloom-Request': '1', ...(method === 'GET' ? {} : { 'Idempotency-Key': requestKey }), ...headers },
    ...(data ? { body: JSON.stringify(data) } : {}),
  });
  const out = await answer(r, fingerprint);
  if (method !== 'GET') wrote(path, out);
  return out;
}
// allTasks reads the task list in bounded pages: the server returns the next
// page's cursor in X-Next-Cursor, so no single request derives every task.
async function allTasks(query = '') {
  let out = [], next = '';
  do {
    const path = '/tasks?limit=200' + query + (next ? '&cursor=' + encodeURIComponent(next) : '');
    const r = await fetch(prefix + path, { headers: { 'X-Taskloom-Request': '1' } });
    next = r.ok ? (r.headers.get('X-Next-Cursor') || '') : '';
    out = out.concat(await answer(r, 'GET ' + path));
  } while (next);
  return out;
}
// upload sends one file's raw bytes; the same file keeps its key until answered.
async function upload(path, file) {
  const fingerprint = 'upload ' + path + ' ' + file.name + ' ' + file.size + ' ' + file.lastModified;
  const requestKey = retryKeys.get(fingerprint) || crypto.randomUUID();
  retryKeys.set(fingerprint, requestKey);
  const r = await fetch(prefix + path + '/files?name=' + encodeURIComponent(file.name), {
    method: 'POST',
    headers: { 'Content-Type': file.type || 'application/octet-stream', 'X-Taskloom-Request': '1', 'Idempotency-Key': requestKey },
    body: file,
  });
  return answer(r, fingerprint);
}
async function answer(r, fingerprint) {
  if (!r.ok) {
    if (r.status >= 400 && r.status < 500) retryKeys.delete(fingerprint);
    if (r.status === 401) showLogin();
    const raw = await r.text();
    let p = null;
    try { p = JSON.parse(raw) } catch {}
    const error = Error(p?.Message ? p.Message + (p.Field ? '（' + p.Field + '）' : '') : raw || '请求失败');
    error.status = r.status; error.code = p?.Code;
    throw error;
  }
  // 204: the write succeeded but the caller can no longer read the task.
  const result = r.status === 204 ? null : await r.json();
  retryKeys.delete(fingerprint);
  return result;
}

// ---------- Status presentation ----------
// stateOf names a task's state for display only; flow rules stay on the server.
// An active task is 验收中 when a result awaits acceptance, else 处理中 once
// someone handles it, else 待分配.
function stateOf(position, assignee) {
  const key = position.Status !== 'active' ? position.Status
    : position.State === 'accepting' ? 'accepting' : assignee ? 'handling' : 'unassigned';
  const cls = { completed: 'done', cancelled: 'stopped' }[key] || 'active';
  return { key, text: Object.fromEntries(STATES)[key], cls };
}
function pill(s) { return el('span', s.text, 'pill ' + s.cls) }

// ---------- Session ----------
// Leaving the session must not leave another user's task details on screen.
let viewer = null;
// External identities are "<provider>:<ID>" and never have a password.
function external(subject) { return subject.includes(':') }
// A failed external login comes back as ?login=failed; say so once and drop it.
let loginFailed = false;
{
  const q = new URLSearchParams(location.search);
  if (q.get('login') === 'failed') {
    loginFailed = true; q.delete('login');
    history.replaceState(null, '', location.pathname + (q.size ? '?' + q : ''));
  }
}
// The buttons only appear for providers the deployment configured.
async function loadProviders() {
  let list = [];
  try { const r = await fetch(prefix + '/session/providers'); if (r.ok) list = await r.json() } catch (e) {}
  $('providers').replaceChildren(...list.map(p => {
    const b = el('button', '用' + p.Label + '登录'); b.type = 'button';
    b.onclick = () => { location.href = prefix + '/session/oauth/' + encodeURIComponent(p.ID) };
    return b;
  }));
  $('providers').hidden = !list.length;
}
function showLogin() {
  viewer = null; retryKeys.clear();
  $('account-password').hidden=true;$('account-name').hidden=true;
  $('password-dialog').close();$('change-password').reset();
  $('project-dialog').close();$('catalog-content').replaceChildren();projectID='';
  $('members-dialog').close();
  $('members-content').replaceChildren();
  selected = ''; cursor = ''; skillsView = null; inboxIDs = new Set(); blockedMine = new Set(); people = null; current = null;
  freshIDs = new Set(); ownWrites = new Set(); inboxSeen = false; $('desktop-notify').hidden = true;
  $('detail').replaceChildren(h('div', 'panel empty', '选择左侧任务，或新建一个任务。'));
  $('tasks').replaceChildren();
  $('work').hidden = true; $('login').hidden = false; $('logout').hidden = true;
  loadProviders();
  if (loginFailed) { loginFailed = false; notice('外部登录失败或无权访问') }
}
async function start() {
  viewer = await api('/me');
  showViewer();
  $('account-password').hidden=external(viewer.Subject);$('account-name').hidden=false;
  const p = await api('/changes');
  cursor = p.Cursor;
  // Open on "待我处理" only when something is actually waiting.
  view = (await allTasks('&mine=true')).length ? 'mine' : 'all';
  await directory();
  await Promise.all([list(), probeSkills()]);
  $('work').hidden = false; $('login').hidden = true; $('logout').hidden = false;
  $('desktop-notify').hidden = !('Notification' in window) || Notification.permission !== 'default';
  // A shared link opens one task directly: /v1/app?task=<ID>.
  const linked = new URLSearchParams(location.search).get('task');
  if (linked) await openTask(linked);
}

// ---------- New work arriving ----------
// Nothing is stored for this: the inbox is derived on the server, and a task
// that enters it between two reads is new. Tasks this page itself just wrote
// to are skipped on the next read of them, so nobody is told about their own move.
let freshIDs = new Set(), ownWrites = new Set(), inboxSeen = false;
const ARRIVAL_LABEL = { owner: '等你安排', assignee: '分配给你处理', reviewer: '等你验收', addressee: '有人向你提问' };
function wrote(path, out) {
  const m = path.match(/^\/tasks\/([^/?]+)/);
  const id = m ? decodeURIComponent(m[1]) : out?.Task?.ID || out?.TaskID;
  if (id) ownWrites.add(id);
}
// read lists the task IDs this inbox read covered; null means all of them.
function arrivals(before, read) {
  const covered = id => !read || read.includes(id);
  const own = new Set([...ownWrites].filter(covered));
  for (const id of own) ownWrites.delete(id);
  if (!inboxSeen) { inboxSeen = true; return }
  const fresh = [];
  for (const [id, actor] of inboxMap) {
    if (before.get(id) === actor || own.has(id) || (id === selected && !document.hidden)) continue;
    freshIDs.add(id); fresh.push([id, actor]);
  }
  for (const id of freshIDs) if (!inboxMap.has(id)) freshIDs.delete(id);
  if (!fresh.length) return;
  const title = id => taskCache.find(d => d.Task.ID === id)?.Task.Title || '任务 ' + id;
  notice('新的待处理：' + fresh.map(([id, a]) => '「' + title(id) + '」' + (ARRIVAL_LABEL[a] || '')).join('，'));
  if (!('Notification' in window) || Notification.permission !== 'granted') return;
  for (const [id, a] of fresh.slice(0, 3)) {
    const n = new Notification('Taskloom · ' + (ARRIVAL_LABEL[a] || '等你处理'), { body: title(id), tag: 'taskloom-' + id + '-' + a });
    n.onclick = () => { window.focus(); n.close(); handle(() => openTask(id))() };
  }
}
async function openTask(id) {
  await list();
  if (!taskCache.some(d => d.Task.ID === id)) { notice('该任务不存在或你已无权查看'); return }
  selected = id; render(); await show();
}
$('desktop-notify').onclick = handle(async () => {
  const r = await Notification.requestPermission();
  $('desktop-notify').hidden = true;
  notice(r === 'granted' ? '已开启桌面通知：页面打开期间，有任务新开始等你时会弹出提醒。' : '浏览器未允许桌面通知。');
});

let tags=[]; // the space's tag vocabulary, archived included
let spaceInfo=null, projects=[], projectID='', taskCache=[], inboxMap=new Map(), overview=new Map(), editingProject=null;
// ---------- Task list ----------
// index derives the list views from task rows: rows waiting on me, and my
// own tasks waiting on their required subtasks (display only; the server
// decides who is next).
function mineBlocked(x) { return !x.ForMe && x.Position.WaitingOnSubtasks && (x.Assignee === viewer.Subject || (viewer.Kind === 'human' && x.Task.Owner === viewer.Subject)) }
function index(rows) {
 for (const x of rows) {
  overview.set(x.Task.ID, x);
  if (x.ForMe) inboxMap.set(x.Task.ID, x.NextActor);
  else if (mineBlocked(x)) blockedMine.add(x.Task.ID);
 }
 inboxIDs = new Set(inboxMap.keys());
}
async function list() {
 const [tasks,ps,sp,tg]=await Promise.all([allTasks(),api('/projects'),api('/space'),api('/tags')]);
 const before=inboxMap;
 taskCache=tasks;projects=ps;spaceInfo=sp;tags=tg;overview=new Map();inboxMap=new Map();blockedMine=new Set();index(tasks);
 pendingIDs.clear();
 arrivals(before, null);
 render();
}
// refresh re-reads only the named tasks (at most 100) and merges them; a task
// missing from the answer is no longer readable and leaves every list.
async function refresh(ids) {
 const q=ids.map(id=>'id='+encodeURIComponent(id)).join('&');
 const tasks=await api('/tasks?'+q);
 const before=new Map(inboxMap);
 const gone=new Set(ids);
 taskCache=taskCache.filter(d=>!gone.has(d.Task.ID)).concat(tasks).sort((a,b)=>a.Task.ID<b.Task.ID?-1:a.Task.ID>b.Task.ID?1:0);
 for(const id of ids){overview.delete(id);inboxMap.delete(id);blockedMine.delete(id)}
 index(tasks);
 arrivals(before, ids);
 render();
}
function render() {
 const sp=spaceInfo;
 $('space-name').textContent=sp.Name;$('mine-count').hidden=!inboxMap.size;$('mine-count').textContent=inboxMap.size;
 for(const name of ['mine','goals','all','projects','skills','space'])$('tab-'+name).classList.toggle('on',view===name);
 peopleFilters();tagFilter();
 if(!$('create-box').open)$('create-tags').replaceChildren((createTags=tagPicker()).node);
 const prev=$('project-filter').value;projectOptions($('project-filter'),true);$('project-filter').value=prev;
 const createPrev=$('create-project').value;projectOptions($('create-project'),false);$('create-project').value=projectID||createPrev;if(!$('create-project').value)$('create-project').value='';
 renderBrowse();
 if(selected&&!taskCache.some(d=>d.Task.ID===selected)){selected='';notice('任务访问权限已变更')}
 $('browse').hidden=!!selected;$('detail-shell').hidden=!selected;
}
function projectOptions(select,filter=false,current=''){
 select.replaceChildren();
 if(filter){const o=el('option','全部项目');o.value='';select.append(o)}
 const none=el('option','未归属项目');none.value=filter?'none':'';select.append(none);
 for(const p of projects.filter(p=>filter||!p.Archived||p.ID===current)){const o=el('option',p.Name+(p.Archived?'（已归档）':''));o.value=p.ID;select.append(o)}
}
const memberText=p=>'成员 '+((p.Members||[]).map(who).join('、')||'无');
function counts(id){const ts=taskCache.filter(d=>d.Task.ProjectID===id);const done=ts.filter(d=>d.Position.Status==='completed').length;const cancelled=ts.filter(d=>d.Position.Status==='cancelled').length;return `可见任务 ${ts.length} · 完成 ${done} · 未完成 ${ts.length-done-cancelled} · 取消 ${cancelled}`}
function renderBrowse(){
 const root=$('catalog-content');root.replaceChildren();$('task-area').hidden=view==='projects'||view==='space'||view==='skills'||view==='goals';
 $('page-title').textContent=({mine:'等我处理',goals:'目标',all:'全部任务',projects:'项目',skills:'Skill',space:'空间设置',project:'项目任务'})[view];
 $('create-box').hidden=false;$('project-filter').hidden=view==='project';
 // The Skill page loads when its tab is opened or its filter changes; task
 // refreshes re-render the page around the same, already loaded list.
 if(view==='goals'){renderGoals(root);return}
 if(view==='skills'){if(!skillsView){skillsView=h('div');renderSkills(skillsView).catch(e=>notice(e.message))}root.append(skillsView);return}
 if(view==='space'){
  const name=el('input');name.name='Name';name.required=true;name.value=spaceInfo.Name;name.maxLength=200;
  const description=textarea('Description');description.value=spaceInfo.Description;description.maxLength=20000;
  name.disabled=description.disabled=!viewer.CanAdmin;
  const form=h('form',null,field('空间名称',name),field('空间说明',description));
  if(viewer.CanAdmin){form.append(h('div','actions',el('button','保存空间设置','primary')));form.onsubmit=handle(async()=>{await api('/space','PATCH',{Name:name.value,Description:description.value,ExpectedVersion:spaceInfo.Version});await list();notice('空间设置已保存')})}
  root.append(form);
  if(viewer.CanAdmin){const b=button('用户与 Agent',()=>openMembers());b.id='members-admin';root.append(h('div','actions',b))}
  else root.append(el('p','空间资料由管理员维护。','muted'));
  root.append(renderTagAdmin());
  return;
 }
 if(view==='projects'){
  root.append(h('div','actions',button('+ 新建项目',()=>openProject(),'primary')));
  const archived=el('input');archived.type='checkbox';archived.style.width='auto';archived.checked=showArchived;
  archived.onchange=()=>{showArchived=archived.checked;renderBrowse()};root.append(field('显示已归档项目',archived));
  const grid=h('div','project-grid');root.append(grid);
  for(const p of projects.filter(p=>showArchived||!p.Archived)){
   const card=button('',async()=>{view='project';projectID=p.ID;selected='';await list() },'project-card');
   card.append(el('strong',p.Name+(p.Archived?' · 已归档':'')),el('p',p.Description||'尚未填写项目说明','muted small'),el('p','负责人 '+who(p.Owner)+' · '+memberText(p),'small'),el('p',counts(p.ID),'small'));grid.append(card)
  }
  if(!grid.children.length)grid.append(el('p','还没有项目。你也可以直接在“全部任务”中创建任务。','empty'));
  return;
 }
 if(view==='project'){
  const p=projects.find(p=>p.ID===projectID);if(!p){view='projects';renderBrowse();return}
  $('page-title').textContent=p.Name;root.append(el('p',p.Description||'尚未填写项目说明','muted'),el('p','负责人 '+who(p.Owner)+' · '+memberText(p)+' · '+counts(p.ID),'small'));
  const actions=h('div','actions',button('← 所有项目',async()=>{view='projects';projectID='';await list()}));root.append(actions);
  if(viewer.CanAdmin||p.Owner===viewer.Subject){
   actions.append(button('编辑项目',()=>openProject(p)),button(p.Archived?'恢复项目':'归档项目',()=>confirmThen(p.Archived?'恢复后可以向项目添加任务。继续？':'归档后不能新增或移入任务，已有任务及历史保留。继续？',async()=>{await api('/projects/'+p.ID,'PATCH',{Name:p.Name,Description:p.Description,Owner:p.Owner,Members:p.Members||[],Archived:!p.Archived,ExpectedVersion:p.Version});await list()})))
  }
  if(p.Archived){root.append(el('p','项目已归档，已有任务仍可处理。','muted'));$('create-box').hidden=true}
 }
 renderTasks();
}
let showArchived=false;
// peopleFilters offers the owners and handlers of the tasks already loaded,
// so filtering needs no extra request; "me" is always first.
function peopleFilters(){
 const fill=(id,all,mine,names,extra=[])=>{const sel=$(id),prev=sel.value;sel.replaceChildren();
  for(const [v,t] of [['',all],['me',mine],...extra,...[...names].filter(n=>n&&n!==viewer.Subject).sort().map(n=>[n,who(n)])]){const o=el('option',t);o.value=v;sel.append(o)}
  sel.value=[...sel.options].some(o=>o.value===prev)?prev:''};
 fill('owner-filter','全部负责人','我负责的',new Set(taskCache.map(d=>d.Task.Owner)));
 fill('assignee-filter','全部处理人','我处理的',new Set([...overview.values()].map(o=>o.Assignee)),[['none','未分配']]);
}
function byPeople(d){
 const owner=$('owner-filter').value,assignee=$('assignee-filter').value,who=overview.get(d.Task.ID)?.Assignee||'';
 const me=v=>v==='me'?viewer.Subject:v;
 return (!owner||d.Task.Owner===me(owner))&&(!assignee||(assignee==='none'?!who:who===me(assignee)));
}
// ---------- Hierarchy and tags ----------
// Levels are derived from parent links, never stored: a goal is a top-level
// task that has been split, a subtask has a parent (readable or not).
const parentOf=id=>overview.get(id)?.ParentID||'';
function childrenIndex(){const m=new Map();for(const d of taskCache){const p=parentOf(d.Task.ID);if(p){if(!m.has(p))m.set(p,[]);m.get(p).push(d)}}return m}
function levelOf(d,kids){return parentOf(d.Task.ID)?'sub':kids.has(d.Task.ID)?'goal':'top'}
function subtree(id,kids){const out=[],stack=[...(kids.get(id)||[])];while(stack.length){const d=stack.pop();out.push(d);stack.push(...(kids.get(d.Task.ID)||[]))}return out}
const tagByID=id=>tags.find(t=>t.ID===id);
function tagPills(ids){return (ids||[]).map(id=>{const t=tagByID(id);return t?el('span','#'+t.Name,'pill tag'):null})}
function tagFilter(){const sel=$('tag-filter'),prev=sel.value;sel.replaceChildren();sel.hidden=!tags.length;
 for(const [v,t] of [['','全部标签'],...tags.map(t=>[t.ID,'#'+t.Name+(t.Archived?'（已归档）':'')])]){const o=el('option',t);o.value=v;sel.append(o)}
 sel.value=[...sel.options].some(o=>o.value===prev)?prev:''}
// tagPicker offers active tags, plus archived ones already chosen so they can be kept or removed.
let createTags=null;
function tagPicker(chosen=[]){
 const set=new Set(chosen),box=h('div','tag-picker');
 for(const t of tags.filter(t=>!t.Archived||set.has(t.ID))){const c=el('input');c.type='checkbox';c.value=t.ID;c.checked=set.has(t.ID);c.style.width='auto';const l=el('label');l.title=t.Description||'';l.append(c,document.createTextNode('#'+t.Name+(t.Archived?'（已归档）':'')));box.append(l)}
 if(!box.children.length)box.append(el('span','空间还没有标签，'+(viewer.CanAdmin?'可在「空间设置」中导入推荐标签或自行添加。':'请联系管理员在「空间设置」中导入推荐标签。'),'muted small'));
 return {node:box,value:()=>[...box.querySelectorAll('input:checked')].map(c=>c.value)};
}
// renderGoals rolls each goal up over its whole readable subtree. Only the
// caller's goals by default; everything shown is derived from the loaded list.
let goalsMine=true;
function renderGoals(root){
 const kids=childrenIndex();
 const mine=el('input');mine.type='checkbox';mine.style.width='auto';mine.checked=goalsMine;mine.onchange=()=>{goalsMine=mine.checked;renderBrowse()};
 root.append(el('p','目标是已经拆出子任务的顶层任务。这里按整棵子任务树汇总进度，并列出需要你处理的事。','muted'),field(' 只看我负责的目标',mine));
 const rank=d=>d.Position.Status==='active'?0:d.Position.Status==='completed'?1:2;
 const goals=taskCache.filter(d=>levelOf(d,kids)==='goal'&&(!goalsMine||d.Task.Owner===viewer.Subject)).sort((a,b)=>rank(a)-rank(b)||(overview.get(b.Task.ID)?.UpdatedAt||'').localeCompare(overview.get(a.Task.ID)?.UpdatedAt||''));
 if(!goals.length){root.append(el('p',goalsMine?'你负责的任务还没有拆分出子任务。':'还没有拆分出子任务的顶层任务。','empty'));return}
 const open=id=>async()=>{selected=id;render();await show()};
 for(const g of goals){
  const all=subtree(g.Task.ID,kids),live=all.filter(d=>d.Position.Status!=='cancelled');
  const done=live.filter(d=>d.Position.Status==='completed'),auto=done.filter(d=>d.Position.Acceptance==='none');
  const unassigned=live.filter(d=>d.Position.Status==='active'&&!overview.get(d.Task.ID)?.Assignee);
  const forMe=[g,...all].filter(d=>inboxIDs.has(d.Task.ID));
  const pct=live.length?Math.round(done.length*100/live.length):0;
  const card=h('div','panel goal-card');
  const head=h('div','head',h('div',null,button(g.Task.Title,open(g.Task.ID),'link'),h('div','meta muted small',el('span','负责人 '+who(g.Task.Owner)),el('span',projects.find(p=>p.ID===g.Task.ProjectID)?.Name||'未归属项目'),...tagPills(g.Task.Tags))),pill(stateOf(g.Position,overview.get(g.Task.ID)?.Assignee)));
  const bar=h('div','progress');const fill=el('span');fill.style.width=pct+'%';bar.append(fill);
  const facts=[`子任务完成 ${done.length}/${live.length}`,auto.length?`其中免验收自动完成 ${auto.length}`:null,unassigned.length?`待分配 ${unassigned.length}`:null,all.length-live.length?`已取消 ${all.length-live.length}`:null].filter(Boolean).join(' · ');
  card.append(head,bar,el('p',facts,'small'));
  if(forMe.length){const ul=el('ul',undefined,'timeline');for(const d of forMe)ul.append(h('li',null,el('span',ARRIVAL_LABEL[inboxMap.get(d.Task.ID)]||'等你处理','pill mine'),' ',button(d.Task.Title,open(d.Task.ID),'link')));card.append(ul)}
  root.append(card);
 }
}
// renderTagAdmin shows the vocabulary; administrators add, rename and archive.
function renderTagAdmin(){
 const box=h('div','tag-admin',el('h3','标签'),el('p','标签只用于分类和筛选，不影响流程和权限。归档后不能再加到任务上，已打上的保留。','muted small'));
 const list=h('div','tag-admin');list.style.marginTop='8px';box.append(list);
 if(!viewer.CanAdmin){list.append(...(tags.length?tagPills(tags.filter(t=>!t.Archived).map(t=>t.ID)):[el('span','还没有标签。','muted small')]));return box}
 // Recommended tags come from the deployment; the administrator previews
 // the missing ones and imports them explicitly.
 const recommend=h('div');list.append(recommend);
 api('/tags/recommended').then(missing=>{
  if(!missing.length)return;
  const names=missing.map(r=>r.Name).join('、');
  recommend.append(h('div','actions',button('导入推荐标签（'+missing.length+' 个）',()=>confirmThen('将添加：'+names+'。导入后可以像其他标签一样改名或归档。继续？',async()=>{await api('/tags/recommended','POST');await list();notice('已导入推荐标签')}),'primary'),el('span',names,'muted small')));
 }).catch(e=>notice(e.message));
 const save=(t,v)=>api(t?'/tags/'+t.ID:'/tags',t?'PATCH':'POST',{Name:v.Name,Description:v.Description||'',Archived:v.Archived||false,ExpectedVersion:t?.Version||0});
 for(const t of [...tags].sort((a,b)=>a.Archived-b.Archived)){
  const name=el('input');name.name='Name';name.value=t.Name;name.maxLength=40;name.required=true;
  const desc=el('input');desc.name='Description';desc.value=t.Description||'';desc.placeholder='说明（可选）';
  const f=h('form',null,name,desc,el('button','保存'),button(t.Archived?'恢复':'归档',async()=>{await save(t,{Name:t.Name,Description:t.Description,Archived:!t.Archived});await list()}),t.Archived?el('span','已归档','pill stopped'):null);
  f.onsubmit=handle(async()=>{await save(t,{Name:name.value,Description:desc.value,Archived:t.Archived});await list();notice('标签已保存')});
  list.append(f);
 }
 const name=el('input');name.name='Name';name.placeholder='新标签名称';name.maxLength=40;name.required=true;
 const desc=el('input');desc.name='Description';desc.placeholder='说明（可选）';
 const add=h('form',null,name,desc,el('button','添加标签','primary'));
 add.onsubmit=handle(async()=>{await save(null,{Name:name.value,Description:desc.value});await list();notice('标签已添加')});
 list.append(add);
 return box;
}
function renderTasks(){
 const search=$('task-search').value.trim().toLowerCase(),filter=$('project-filter').value,status=$('status-filter').value;
 const kids=childrenIndex(),level=$('level-filter').value,tag=$('tag-filter').value;
 const shown=taskCache.filter(d=>(view!=='mine'||inboxIDs.has(d.Task.ID)||blockedMine.has(d.Task.ID))&&byPeople(d)&&(!level||levelOf(d,kids)===level)&&(!tag||(d.Task.Tags||[]).includes(tag))&&(view!=='project'||d.Task.ProjectID===projectID)&&(!filter||view==='project'||(filter==='none'?!d.Task.ProjectID:d.Task.ProjectID===filter))&&(!status||(status==='blocked'?!!d.Position.WaitingOnSubtasks:stateOf(d.Position,overview.get(d.Task.ID)?.Assignee).key===status))&&(!search||[d.Task.Title,d.Task.Goal,d.Task.ID].some(x=>(x||'').toLowerCase().includes(search))));
 const nav=$('tasks');nav.replaceChildren();const board=$('task-layout').value==='board';nav.classList.toggle('board',board);
 if(!shown.length){nav.append(el('p','没有符合条件的任务','empty'));return}
 // Board lanes follow the work's order; empty lanes are not drawn. Newest activity first.
 const lanes=new Map(STATES.map(([key,text])=>[key,h('section','lane',el('h3',text))]));
 const titles=new Map(taskCache.map(x=>[x.Task.ID,x.Task.Title]));
 const updated=d=>overview.get(d.Task.ID)?.UpdatedAt||'';
 shown.sort((a,b)=>updated(b).localeCompare(updated(a)));
 for(const d of shown){
  const o=overview.get(d.Task.ID)||{};
  const b=button('',async()=>{selected=d.Task.ID;render();await show()},'task');
  const project=projects.find(p=>p.ID===d.Task.ProjectID);
  const state=stateOf(d.Position,o.Assignee);
  // Only the exception is named in the list; the detail names either mode.
  const facts=[project?.Name||'未归属项目','处理人 '+(who(o.Assignee)||'—'),d.Position.Acceptance==='none'?'免验收':null,o.UpdatedAt?'最近动态 '+ago(o.UpdatedAt):null].filter(Boolean).join(' · ');
  b.append(el('strong',d.Task.Title),h('span','meta',levelOf(d,kids)==='goal'?el('span','目标','pill goal'):null,pill(state),d.Position.WaitingOnSubtasks?el('span','阻塞：等待子任务','pill blocked'):null,inboxIDs.has(d.Task.ID)?el('span','等你：'+ACTOR_LABEL[inboxMap.get(d.Task.ID)],'pill mine'):null,freshIDs.has(d.Task.ID)?el('span','新','pill mine'):null),
   el('p',facts,'muted small'));
  if(titles.has(o.ParentID))b.append(el('p','属于「'+titles.get(o.ParentID)+'」','muted small'));
  if(d.Task.Tags?.length)b.append(h('span','meta',...tagPills(d.Task.Tags)));
  if(board)lanes.get(state.key).append(b);else nav.append(b);
 }
 if(board)for(const lane of lanes.values())if(lane.children.length>1)nav.append(lane);
}
async function openProject(p=null){
 editingProject=p;const people=await directory();$('project-form').reset();$('project-notice').textContent='';$('project-title').textContent=p?'编辑项目':'新建项目';$('project-name').value=p?.Name||'';$('project-description').value=p?.Description||'';
 const owner=$('project-owner');owner.replaceChildren();for(const m of people.filter(m=>m.Kind==='human')){const o=el('option',memberLabel(m));o.value=m.Subject;owner.append(o)}owner.value=p?.Owner||viewer.Subject;
 const box=$('project-members');box.replaceChildren();const current=new Set(p?.Members||[]);
 for(const m of people){const c=el('input');c.type='checkbox';c.value=m.Subject;c.checked=current.has(m.Subject);c.style.width='auto';const l=el('label','',null);l.style.display='inline-flex';l.style.gap='4px';l.style.marginRight='14px';l.append(c,document.createTextNode(memberLabel(m)+(m.Kind==='agent'?' · Agent':'')));box.append(l)}
 // The owner already belongs to the project, so their own box is hidden (and
 // left out on save); a tick survives switching the owner back and forth.
 const sync=()=>{for(const c of box.querySelectorAll('input'))c.parentElement.hidden=c.value===owner.value};
 owner.onchange=sync;sync();
 $('project-dialog').showModal();
}
$('project-close').onclick=()=>$('project-dialog').close();
$('project-form').onsubmit=handle(async()=>{const p=editingProject;const result=await api(p?'/projects/'+p.ID:'/projects',p?'PATCH':'POST',{Name:$('project-name').value,Description:$('project-description').value,Owner:$('project-owner').value,Members:[...$('project-members').querySelectorAll('input:checked')].map(c=>c.value).filter(v=>v!==$('project-owner').value),Archived:p?.Archived||false,ExpectedVersion:p?.Version||0});$('project-dialog').close();projectID=result.ID;view='project';selected='';await list();notice('项目已保存')});
for(const id of ['task-search','status-filter','project-filter','level-filter','tag-filter','owner-filter','assignee-filter','task-layout'])$(id).addEventListener(id==='task-search'?'input':'change',()=>renderTasks());
for(const name of ['mine','goals','all','projects','skills','space'])$('tab-'+name).onclick=handle(async()=>{view=name;projectID='';selected='';skillsView=null;await list()});
$('detail-back').onclick=handle(async()=>{selected='';render()});

// ---------- Skills ----------
// The tab appears only when the deployment mounts the skill module group.
// Everyone browses what they may see; human administrators also review the
// current release (they cannot review a release they published).
const TRUST_LABEL = { approved: '已通过审核', rejected: '已拒绝', unreviewed: '待审核' };
let skillTrust = '', skillSearch = '', skillsView = null;
async function probeSkills() {
  try { await api('/skills/capabilities?size=1'); $('tab-skills').hidden = false } catch { $('tab-skills').hidden = true }
}
async function renderSkills(root) {
  const q = el('input'); q.placeholder = '按名字或描述筛选'; q.value = skillSearch; q.setAttribute('aria-label', '筛选 Skill');
  const trust = el('select'); trust.setAttribute('aria-label', '筛选审核状态');
  for (const [v, t] of [['', '全部审核状态'], ['unreviewed', '待审核'], ['approved', '已通过审核'], ['rejected', '已拒绝']]) { const o = el('option', t); o.value = v; trust.append(o) }
  trust.value = skillTrust;
  const box = h('div', null);
  root.append(h('div', 'toolbar', q, trust), box);
  q.oninput = () => { skillSearch = q.value; paintSkills() };
  trust.onchange = handle(async () => { skillTrust = trust.value; await loadSkills() });
  let items = [];
  const paintSkills = () => {
    box.replaceChildren();
    const term = skillSearch.trim().toLowerCase();
    const shown = items.filter(c => !term || [c.Name, c.Release.Description].some(x => (x || '').toLowerCase().includes(term)));
    if (!shown.length) { box.append(el('p', skillTrust === 'unreviewed' ? '没有待审核的 Skill' : '没有符合条件的 Skill', 'empty')); return }
    for (const c of shown) {
      const card = h('div', 'panel skill-card');
      card.append(h('div', 'meta', el('strong', c.Name + ' · v' + c.Release.Version), el('span', TRUST_LABEL[c.Trust] || c.Trust, 'pill ' + (c.Trust === 'approved' ? 'done' : c.Trust === 'rejected' ? 'stopped' : 'mine'))),
        el('p', c.Release.Description || '（无描述）', 'muted small'),
        el('p', '拥有者 ' + who(c.Owner) + ' · 发布者 ' + who(c.Release.Publisher) + ' · ' + (c.Visibility === 'tenant' ? '空间内可见' : '仅拥有者与协作者可见') + ' · ' + time(c.Release.CreatedAt), 'small'));
      const actions = h('div', 'actions');
      const dl = el('a', '下载 zip'); dl.href = prefix + '/skills/releases/' + encodeURIComponent(c.Release.Ref) + '/artifact'; actions.append(dl);
      if (viewer.CanAdmin && viewer.Kind !== 'agent' && c.Release.Publisher !== viewer.Subject) {
        const verdict = (v) => async () => {
          const reason = prompt(v === 'approved' ? '审核意见（可选）' : '拒绝理由（必填）') ?? null;
          if (reason === null) return;
          if (v === 'rejected' && !reason.trim()) throw Error('拒绝时请写明理由');
          await api('/skills/admin/releases/' + encodeURIComponent(c.Release.Ref) + '/reviews', 'POST', { Verdict: v, Reason: reason });
          notice(c.Name + ' v' + c.Release.Version + (v === 'approved' ? ' 已通过审核' : ' 已拒绝'));
          await loadSkills();
        };
        actions.append(button('通过审核', verdict('approved'), 'primary'), button('拒绝', verdict('rejected'), 'danger'));
      }
      card.append(actions);
      box.append(card);
    }
  };
  // Pages of 100 until the list is complete; capability counts stay small.
  const loadSkills = async () => {
    items = [];
    for (let page = 1; ; page++) {
      const p = await api('/skills/capabilities?size=100&page=' + page + (skillTrust ? '&trust=' + skillTrust : ''));
      items = items.concat(p.Items);
      if (items.length >= p.Total || !p.Items.length) break;
    }
    paintSkills();
  };
  await loadSkills();
}

// ---------- Task detail ----------
// current is the shown task's view; earlier holds older timeline pages the
// user asked for, kept while the same task stays open.
let current = null, earlier = { id: '', commits: [], more: false }, people = null;
async function show(view) {
  freshIDs.delete(selected);
  const path = '/tasks/' + encodeURIComponent(selected);
  const [d, files] = await Promise.all([view ? view : api(path), api(path + '/files')]);
  if (earlier.id !== selected) earlier = { id: selected, commits: [], more: !!d.Earlier };
  current = { d, files };
  paint();
}
// paint renders the current view without reading anything.
function paint() {
  const { d, files } = current;
  const w = d; // the task view carries the snapshot fields too
  const path = '/tasks/' + encodeURIComponent(d.Task.ID);
  const seen = new Set(d.Commits.map(c => c.ID));
  const commits = earlier.commits.filter(c => !seen.has(c.ID)).concat(d.Commits);
  const ctx = makeContext(d, w, path);
  // Selectors for assignee, participant and addressee; any active task may ask any member.
  ctx.candidates = people || [];
  ctx.commits = new Map(commits.map(c => [c.ID, c]));
  ctx.files = new Map(files.map(f => [f.ID, f]));
  ctx.more = earlier.commits.length ? earlier.more : !!d.Earlier;
  $('detail').replaceChildren(
    renderHead(ctx),
    renderNext(ctx),
    h('div', 'cols',
      h('div', null, renderResult(ctx), renderTimeline(ctx, commits)),
      h('div', null, renderBasis(ctx), renderPlan(ctx), renderExecution(ctx), renderAsk(ctx), renderParticipants(ctx), renderManage(ctx))));
}
// older loads the timeline page before the oldest one shown.
async function older() {
  const oldest = (earlier.commits[0] || current.d.Commits[0]);
  const page = await api('/tasks/' + encodeURIComponent(selected) + '?before=' + oldest.Sequence);
  earlier = { id: selected, commits: page.Commits.concat(earlier.commits), more: !!page.Earlier };
  paint();
}
// settle shows what a task write returned: that task's list row is re-read,
// the detail renders from the answer. 204 means the task left the caller's view.
async function settle(view, id = selected) {
  await refresh([id]);
  if (!view) { if (id === selected) { selected = ''; render() } notice('该任务已不在你的可见范围内'); return }
  if (view.Task.ID !== selected) { selected = view.Task.ID; render() }
  await show(view);
}

function makeContext(d, w, path) {
  const ex = w.Execution;
  const active = w.Position.Status === 'active';
  return {
    d, w, ex, active, path,
    // Each command pins only what it needs: the basis to claim, the round to reopen.
    claim: { BasisVersion: d.Task.BasisVersion },
    round: { RoundID: w.Position.RoundID },
    ref: ex ? { ExecutionID: ex.ID } : {},
    // The answer is the task's current view; only its list row is re-read.
    async send(route, input) { await settle(await api(path + route, 'POST', input)) },
  };
}

// The head names the task, its owner and project; moving the project is a
// secondary action folded under the project name.
function renderHead(ctx) {
  const { d } = ctx;
  const p = projects.find(p => p.ID === d.Task.ProjectID);
  const mode = ACCEPTANCE_LABEL[ctx.w.Position.Acceptance];
  const meta = h('div', 'meta muted small', el('span', '负责人 ' + who(d.Task.Owner)), el('span', '项目 ' + (p?.Name || '未归属')), mode ? el('span', mode) : null);
  const panel = h('div', 'panel', h('div', 'head', h('div', null, el('h2', d.Task.Title), meta)));
  if (d.Task.Tags?.length) panel.append(h('div', 'meta', ...tagPills(d.Task.Tags)));
  // Tags only classify; the owner or an administrator (who may edit) changes them.
  if (d.CanEdit && tags.length) {
    const picker = tagPicker(d.Task.Tags || []);
    panel.append(h('details', null, el('summary', '编辑标签'), picker.node, h('div', 'actions', button('保存标签', async () => {
      const now = new Set(picker.value()), was = new Set(d.Task.Tags || []);
      await settle(await api(ctx.path + '/tags', 'POST', { Add: [...now].filter(x => !was.has(x)), Remove: [...was].filter(x => !now.has(x)) }));
    }, 'primary'))));
  }
  if (d.CanEdit) {
    const select = el('select'); projectOptions(select, false, d.Task.ProjectID); select.value = d.Task.ProjectID || '';
    panel.append(h('details', null, el('summary', '移动到其他项目'),
      h('div', 'actions', select, button('移动', async () => { await settle(await api(ctx.path + '/project', 'POST', { ProjectID: select.value })) }))));
  }
  return panel;
}
function renderNext(ctx) {
  const { d, w, active, claim, round } = ctx;
  const panel = h('div', 'panel next' + (inboxIDs.has(d.Task.ID) ? ' mine' : ''));
  const s = stateOf(w.Position, w.Assignee);
  let title;
  if (w.Position.Status === 'completed') title = w.Position.Acceptance === 'none' ? '已完成：结果已提交（免验收），需要返工请新建任务' : '已完成：结果与验收已满足，需要返工请新建任务';
  else if (w.Position.WaitingOnSubtasks && !w.NextActor) {
    // Blocked is a wait cause, not a step: the work is still this task's, only delivery waits.
    const kids = (w.Children || []).filter(c => c.Required);
    const done = kids.filter(c => c.Status === 'completed').length;
    title = '阻塞：等待必需子任务完成' + (kids.length ? `（可见 ${done}/${kids.length}）` : '');
  }
  // Approval is recorded but completion still waits on open questions; say both.
  else if (w.Review?.Outcome === 'approved' && w.Questions?.length) title = '已通过，等待问题回答后完成';
  else if (w.NextActor) title = '下一步等待：' + ACTOR_LABEL[w.NextActor];
  else title = '暂无需要处理的事项';
  panel.append(h('div', 'head', el('h3', title), pill(s)));
  if (w.Questions?.length) panel.append(el('p', '有待回答的问题，回答前任务不能完成。', 'muted'));
  else if (w.Position.Waiting) panel.append(el('p', w.Position.Waiting, 'muted'));
  if (active && w.Blocked?.review) panel.append(el('p', '暂不能验收：' + w.Blocked.review.Message, 'muted'));
  // The worker otherwise only sees the submit form vanish, e.g. while a question is open and the title names the addressee.
  // A claim is the next move when one is open; the old execution's submit block is moot then.
  if (active && !w.CanOpen && w.Blocked?.submit) panel.append(el('p', '暂不能提交结果：' + w.Blocked.submit.Message, 'muted'));

  renderQuestions(ctx, panel);
  // Only people sign in here; Agents work through the API.
  if (w.CanOpen) panel.append(h('div', 'actions', button('开始处理', () => ctx.send('/start', claim), 'primary')));
  if (w.CanSubmit) {
    const body = textarea('Body', false, '填写本次任务的处理结果；也可以只交付文件或链接');
    const extra = attachInputs();
    const replacing = !!w.Result;
    const form = h('form', null, field(replacing ? '新的处理结果（会替换当前结果）' : '提交处理结果', body), extra.node, h('div', 'actions', el('button', replacing ? '替换结果' : '提交结果', replacing ? '' : 'primary')));
    form.onsubmit = handle(async () => { await ctx.send('/results', { ...ctx.ref, Body: body.value, ...await extra.collect(ctx.path, body.value) }); });
    panel.append(replacing ? h('details', null, el('summary', '替换已提交的结果'), form) : form);
  }
  const actions = h('div', 'actions');
  // Review is the main human decision; it lives here, next to the result summary.
  if (w.CanReview && w.Result && w.Review?.Outcome === 'pending') {
    panel.classList.add('mine');
    const reason = el('input');
    reason.placeholder = '验收意见（不通过时必填）';
    reason.setAttribute('aria-label', '验收意见');
    const res = w.Result;
    const verdict = outcome => {
      if (outcome === 'rejected' && !reason.value.trim()) { reason.focus(); throw Error('验收不通过时请写明需要修改的地方') }
      return ctx.send('/review', { CommitID: res.CommitID, Outcome: outcome, Reason: reason.value });
    };
    // When the owner handled the task themself there is no second person checking: it is a confirmation.
    const own = w.Assignee === d.Task.Owner;
    panel.append(h('div', null, el('label', own ? '确认自己的结果' : '验收当前结果'), reason));
    actions.append(button(own ? '确认完成' : '验收通过', () => verdict('approved'), 'primary'), button(own ? '还要修改' : '不通过，退回修改', () => verdict('rejected'), 'danger'));
  }
  // Assigning an executor is the owner's next step when nobody is assigned yet.
  // Assigning stays open while blocked on subtasks: only delivery waits, the work may start.
  if (w.CanAssign && active && !w.Assignee && (w.NextActor === 'owner' || w.Position.WaitingOnSubtasks)) {
    panel.classList.add('mine');
    panel.append(assignForm(ctx, '选择处理人'));
  }
  // Only a cancelled task can be reopened; completed is final and rework is a new task.
  if (w.Position.Status === 'cancelled' && w.CanManage) actions.append(button('重开任务', () => confirmThen('重开后任务重新开始，旧结果保留在历史中。继续？', () => ctx.send('/restart', round))));
  if (actions.children.length) panel.append(actions);
  return panel;
}

// Open requests for input. Only the person each question was asked of gets an
// answer box; the task is then in their "待我处理".
function renderQuestions(ctx, panel) {
  const qs = ctx.w.Questions || [];
  if (!qs.length) return;
  let mine = false;
  for (const q of qs) {
    // The snapshot carries who asked, what and when.
    const canAnswer = q.Addressee === viewer.Subject;
    mine = mine || canAnswer;
    const box = h('div', 'result',
      el('div', who(q.Asker) + ' 问 ' + (q.Addressee === ctx.d.Task.Owner ? '负责人 ' : '') + who(q.Addressee) + ' · ' + time(q.AskedAt), 'muted small'),
      el('p', q.Body));
    if (canAnswer) {
      const body = textarea('Body', true, '回答后处理人可在任务中查看');
      const f = h('form', null, body, h('div', 'actions', el('button', '回答', 'primary')));
      f.onsubmit = handle(() => ctx.send('/questions/' + encodeURIComponent(q.ID) + '/answer', { Body: body.value }));
      box.append(f);
    }
    // The asker may withdraw a question and the owner may release the task from it.
    if (!canAnswer && (q.Asker === viewer.Subject || ctx.d.Task.Owner === viewer.Subject)) {
      const reason = el('input'); reason.required = true; reason.placeholder = '关闭理由，例如：已从其他渠道确认';
      reason.setAttribute('aria-label', '关闭理由');
      const f = h('form', null, h('details', null, el('summary', '不再需要回答？关闭问题'), reason, h('div', 'actions', el('button', '关闭问题'))));
      f.onsubmit = handle(() => ctx.send('/questions/' + encodeURIComponent(q.ID) + '/close', { Reason: reason.value }));
      box.append(f);
    }
    panel.append(box);
  }
  if (mine) panel.classList.add('mine');
}

function memberSelect(members, placeholder) {
  const select = el('select'); select.required = true;
  const empty = el('option', placeholder); empty.value = ''; empty.disabled = true; empty.selected = true;
  select.append(empty);
  for (const m of members) {
    const option = el('option', memberLabel(m) + (m.Kind === 'agent' ? ' · Agent' + (m.OwnerID ? ' · 所属人：' + who(m.OwnerID) : '') : ' · 用户'));
    option.value = m.Subject;
    select.append(option);
  }
  return select;
}

function assignForm(ctx, text) {
  const members = ctx.candidates;
  if (!members.length) return el('p', '暂无可分配的用户或 Agent。请联系管理员登记并启用成员，然后刷新页面。', 'muted');
  if (!ctx.d.Task.Goal.trim()) return el('p', '请先在「任务要求」中补充目标，再选择处理人。', 'muted');
  const input = memberSelect(members, '请选择用户或 Agent');
  const f = h('form', null, field(text, input), h('div', 'actions', el('button', '分配', 'primary')));
  f.onsubmit = handle(() => ctx.send('/assign', { Subject: input.value }));
  return f;
}

// The member directory pages by subject; selectors here take the first page of 200.
async function directory() { return people ||= (await api('/people?limit=200')).Items }
// who shows a member's display name; IDs missing from the active directory
// (inactive members) or without a name show as the ID itself.
function who(s) { const m = s && (people || []).find(m => m.Subject === s); return m && m.Name ? m.Name : s }
// memberLabel is a selector option's text: name and ID together.
function memberLabel(m) { return m.Name ? m.Name + '（' + m.Subject + '）' : m.Subject }
function showViewer() { const n = $('viewer-name'); n.textContent = viewer.Name || viewer.Subject; n.title = viewer.Subject }
async function renameSelf() {
  const name = prompt('昵称（最多 64 个字符，留空则显示 ID）', viewer.Name || '');
  if (name === null) return;
  await api('/account/profile', 'POST', { Name: name });
  viewer = await api('/me'); showViewer(); people = null; await directory(); await list();
}

// Creation choices shared by the task and subtask forms. Empty acceptance
// keeps the deployment default; an empty assignee leaves the task to assign later.
function acceptanceOptions(select) {
  select.replaceChildren();
  for (const [value, text] of [['', '按部署默认'], ['manual', '完成前需要负责人验收'], ['none', '免验收：提交结果即完成']]) { const o = el('option', text); o.value = value; select.append(o) }
}
function assigneeOptions(select, members) {
  const prev = select.value;
  select.replaceChildren();
  const none = el('option', '暂不分配'); none.value = ''; select.append(none);
  for (const m of members) { const o = el('option', memberLabel(m) + (m.Kind === 'agent' ? ' · Agent' : ' · 用户')); o.value = m.Subject; select.append(o) }
  select.value = members.some(m => m.Subject === prev) ? prev : '';
}
// The server rejects assigning work without a goal; say so before sending.
function checkCreate(v, goal) {
  if (v.Assignee && !(v.Goal || '').trim()) { goal?.focus(); throw Error('创建时就分配处理人，需要先填写目标') }
}

function confirmThen(message, fn) { if (confirm(message)) return fn() }

function renderResult({ w, active, send, files, path }) {
  const panel = h('div', 'panel', el('h3', '当前结果'));
  if (!w.Result) {
    panel.append(el('p', '还没有提交结果。处理人明确提交后会显示在这里；普通评论不算交付。', 'muted'));
    return panel;
  }
  const outcome = w.Review ? (OUTCOME_LABEL[w.Review.Outcome] || w.Review.Outcome) : '此流程无需人工验收';
  panel.append(h('div', 'meta muted small', el('span', outcome)));
  if (w.ResultCommit) panel.append(h('div', 'result', w.ResultCommit.Body ? el('p', w.ResultCommit.Body) : null, attachmentsView(w.ResultCommit, files, path), el('p', (w.ResultCommit.Author || '') + ' · ' + time(w.ResultCommit.CreatedAt), 'muted small')));
  if (w.Review?.Reason) panel.append(el('p', '验收意见：' + w.Review.Reason, 'muted'));
  return panel;
}

// attachInputs picks files to upload and links to attach. The chosen files are
// listed and can be removed one by one. Everything that can be checked here
// (count, empty files, link shape) is checked before any upload; files are
// uploaded when the form is sent, and an upload stays private until the
// form's commit references it. A file already uploaded by a send that then
// failed is reused, not uploaded again, even if it was picked again.
// Count and size limits come from GET /files/limits; the link shape rules
// mirror domain/attachment.
let fileLimits = null;
async function limits() { return fileLimits ||= await api('/files/limits') }
function attachInputs() {
  const picker = el('input'); picker.type = 'file'; picker.multiple = true; picker.hidden = true;
  const chosen = new Map();   // file key -> File, in pick order
  const uploaded = new Map(); // file key -> uploaded file ID
  const fileKey = f => f.name + '\n' + f.size + '\n' + f.lastModified;
  const list = el('ul', undefined, 'attachments chosen');
  const add = el('button', '选择文件…'); add.type = 'button'; add.onclick = () => picker.click();
  const count = el('span', '', 'muted small');
  const render = () => {
    list.replaceChildren(...[...chosen].map(([k, f]) => {
      const x = el('button', '移除', 'link small'); x.type = 'button';
      x.onclick = () => { chosen.delete(k); render() };
      return h('li', null, '📎 ' + f.name + ' ', el('span', size(f.size) + ' ', 'muted small'), x);
    }));
    count.textContent = (chosen.size ? ' 已选 ' + chosen.size + ' 个' : '') + (fileLimits ? '（最多 ' + fileLimits.MaxFiles + ' 个，单个不超过 ' + size(fileLimits.MaxBytes) + '）' : '');
  };
  limits().then(render, () => {});
  picker.onchange = () => { for (const f of picker.files) chosen.set(fileKey(f), f); picker.value = ''; render() };
  render();
  const links = textarea('Links', false, '每行一个链接：https://… 后面可空格加标题；只保存链接，不保存页面内容');
  links.style.minHeight = '44px';
  const files = h('div', null, h('div', null, add, count), list, picker);
  const node = h('details', 'attach', el('summary', '附件与链接'), h('div', 'attach-files', el('div', '文件', 'attach-label'), files), field('链接', links));
  return {
    node,
    // collect returns the Files and Links to send with body, uploading files
    // first; it refuses an invalid or empty send before any upload.
    async collect(path, body) {
      const out = {};
      const lim = await limits();
      const ls = [];
      for (const line of links.value.split('\n').map(x => x.trim()).filter(Boolean)) {
        const i = line.search(/\s/);
        const l = i < 0 ? { URL: line } : { URL: line.slice(0, i), Title: line.slice(i).trim() };
        let u = null;
        try { u = new URL(l.URL) } catch {}
        if (!u || !/^https?:$/.test(u.protocol) || u.username || u.password || l.URL.length > 2048)
          throw Error('链接格式不对：' + l.URL + '（需以 http:// 或 https:// 开头）');
        if ((l.Title || '').length > 200) throw Error('链接标题太长（最多 200 字）：' + l.Title.slice(0, 20) + '…');
        ls.push(l);
      }
      if (ls.length > lim.MaxLinks) throw Error('链接最多 ' + lim.MaxLinks + ' 个，当前 ' + ls.length + ' 个');
      if (chosen.size > lim.MaxFiles) throw Error('文件最多 ' + lim.MaxFiles + ' 个，当前 ' + chosen.size + ' 个');
      const empty = [...chosen.values()].filter(f => f.size === 0).map(f => f.name);
      if (empty.length) throw Error('空文件不能作为附件：' + empty.join('、'));
      const big = [...chosen.values()].filter(f => f.size > lim.MaxBytes).map(f => f.name + '（' + size(f.size) + '）');
      if (big.length) throw Error('超过单个文件上限 ' + size(lim.MaxBytes) + '：' + big.join('、'));
      if (!body.trim() && !chosen.size && !ls.length) throw Error('请填写内容，或附上文件、链接');
      const ids = [];
      let n = 0;
      for (const [k, file] of chosen) {
        n++;
        if (!uploaded.has(k)) {
          notice('正在上传 ' + file.name + '（' + n + '/' + chosen.size + '）…');
          try { uploaded.set(k, (await upload(path, file)).ID) }
          catch (e) { throw Error('「' + file.name + '」上传失败：' + (e.status === 413 ? '超过文件大小上限' : e.message.trim())) }
        }
        ids.push(uploaded.get(k));
      }
      notice('');
      if (ids.length) out.Files = ids;
      if (ls.length) out.Links = ls;
      return out;
    },
  };
}
function size(n) { return n < 1024 ? n + ' B' : n < 1048576 ? (n / 1024).toFixed(1) + ' KB' : (n / 1048576).toFixed(1) + ' MB' }
// attachmentsView lists a commit's files (downloads) and links (new tab, no referrer).
function attachmentsView(c, files, path) {
  if (!c.Files?.length && !c.Links?.length) return null;
  const ul = el('ul', undefined, 'attachments');
  for (const id of c.Files || []) {
    const f = files?.get(id);
    const a = el('a', f ? f.Name : id.slice(0, 8));
    a.href = prefix + path + '/files/' + encodeURIComponent(id);
    a.download = f ? f.Name : '';
    ul.append(h('li', null, '📎 ', a, f ? el('span', ' ' + size(f.Size), 'muted small') : null));
  }
  for (const l of c.Links || []) {
    const a = el('a', l.Title || l.URL);
    if (/^https?:\/\//i.test(l.URL)) { a.href = l.URL; a.target = '_blank'; a.rel = 'noopener noreferrer' }
    ul.append(h('li', null, '🔗 ', a, l.Title ? el('span', ' ' + l.URL, 'muted small') : null));
  }
  return ul;
}

// folded shows a long result in the timeline as its first lines; the full text
// is one click away and lives in the 当前结果 panel for the current result.
function folded(body) {
  const lines = body.split('\n');
  if (lines.length <= 4 && body.length <= 240) return el('p', body);
  return h('details', null, el('summary', lines.slice(0, 3).join('\n').slice(0, 200) + ' …（展开全文）'), el('p', body));
}

// basisText shows a task.basis body (the saved Edit) as the agreement it set.
function basisText(c) {
  let v;
  try { v = JSON.parse(c.Body) } catch { return c.Body }
  return ['标题：' + (v.Title || ''), '目标：' + (v.Goal || '（空）'), '验收标准：' + (v.Criteria || '（空）')].join('\n');
}

// ownerText turns a task.owner body into words.
function ownerText(c) {
  try { const v = JSON.parse(c.Body); return v.From + ' → ' + v.To + (v.Reason ? '：' + v.Reason : '') } catch { return c.Body }
}
// planText turns a plan.changed body into words; titles come only from subtasks this viewer can read.
function planText(c, d, w) {
  let v;
  try { v = JSON.parse(c.Body) } catch { return c.Body }
  const child = (w.Children || []).find(x => x.TaskID === v.child);
  const name = '子任务「' + (child ? child.Title : v.child.slice(0, 8)) + '」';
  const kind = r => r ? '必需' : '非必需';
  let text;
  if (v.to.parent !== d.Task.ID) text = '移出' + kind(v.from.required) + name;
  else if (v.from.parent === d.Task.ID) text = name + '改为' + kind(v.to.required);
  else text = '加入' + kind(v.to.required) + name;
  return text;
}

function renderTimeline({ d, w, path, files, more }, commits) {
  const panel = h('div', 'panel', el('h3', '时间线'));
  if (d.CanComment) {
    const ref = el('input'); ref.name = 'RefID'; ref.type = 'hidden';
    const extra = attachInputs();
    const f = h('form', null,
      field('给处理人留言 / 引导', textarea('Body', false, '补充说明、纠正方向或提出要求，处理人可在任务中查看；留言不算交付结果')),
      extra.node, ref, h('div', 'actions', el('button', '发送留言', 'primary')));
    f.id = 'comment';
    f.onsubmit = handle(async () => { const v = formdata(f); await settle(await api(path + '/commits', 'POST', { Body: v.Body, RefID: v.RefID, ...await extra.collect(path, v.Body) })) });
    panel.append(f);
  }
  const byID = new Map(commits.map(c => [c.ID, c]));
  const ul = el('ul', undefined, 'timeline');
  ul.style.marginTop = '14px';
  if (more) panel.append(h('div', 'actions', button('加载更早记录', older, 'link')));
  if (!commits.length) ul.append(el('p', '暂无记录', 'muted'));
  for (const c of commits) {
    const li = h('li', c.Kind === 'result' ? 'result' : '',
      el('div', (KIND_LABEL[c.Kind] || c.Kind) + ' · ' + who(c.Author) + ' · ' + time(c.CreatedAt), 'who'),
      (c.Kind === 'answer' || c.Kind === 'question.closed') && byID.has(c.RefID) ? el('div', (c.Kind === 'answer' ? '回答：' : '关闭的问题：') + byID.get(c.RefID).Body, 'muted small') : null,
      c.Kind === 'result' ? (c.Body ? folded(c.Body) : null) : c.Body || c.Kind !== 'comment' ? el('p', c.Kind === 'plan.changed' ? planText(c, d, w) : c.Kind === 'task.basis' ? basisText(c) : c.Kind === 'task.owner' ? ownerText(c) : c.Body) : null,
      attachmentsView(c, files, path),
      c.RefID && c.Kind === 'comment' ? el('div', '更正：' + (byID.get(c.RefID)?.Body || '').slice(0, 80), 'muted small') : null);
    if (d.CanComment && c.Kind === 'comment' && c.Author === viewer?.Subject) {
      li.append(button('追加更正', () => {
        const f = $('comment');
        f.elements.RefID.value = c.ID;
        f.elements.Body.focus();
        notice('更正将追加新记录，原内容保留。');
        f.scrollIntoView({ block: 'center' });
      }, 'link'));
    }
    ul.append(li);
  }
  panel.append(ul);
  return panel;
}

function renderBasis({ d, w, ex, active, path }) {
  const panel = h('div', 'panel', el('h3', '任务要求'),
    el('label', '目标'), el('p', d.Task.Goal || '待补充'),
    el('label', '验收标准'), el('p', d.Task.Criteria || '未填写：由负责人验收时判断'));
  // The basis can change while work runs: a claim or result on the old basis must be redone.
  const editable = d.CanEdit && active;
  if (editable) {
    const f = el('form');
    for (const [name, text] of [['Title', '标题'], ['Goal', '目标'], ['Criteria', '验收标准']]) {
      const input = name === 'Title' ? el('input') : el('textarea');
      input.name = name;
      input.value = d.Task[name];
      f.append(field(text, input));
    }
    if (ex && ex.Writable && ex.RoundID === w.Position.RoundID) f.append(el('p', '处理已开始：保存后处理人需要按新要求重新开始，已提交的结果不再算数。', 'muted small'));
    f.append(h('div', 'actions', el('button', '保存要求', 'primary')));
    f.onsubmit = handle(async () => { await settle(await api(path, 'PATCH', { ...formdata(f), BasisVersion: d.Task.BasisVersion })) });
    const box = h('details', null, el('summary', '修改要求'), f);
    // Stays open across refreshes until the goal is filled in.
    box.open = expandBasis === d.Task.ID && !d.Task.Goal.trim();
    panel.append(box);
  }
  return panel;
}

// Work breakdown. Required subtasks must be completed before this task can
// deliver; the server lists only related tasks this viewer may read.
function renderPlan(ctx) {
  const { d, w, active } = ctx;
  const manage = d.CanEdit && active;
  if (!w.Parent && !w.Children?.length && !w.HiddenRequired && !manage) return null;
  const panel = h('div', 'panel', el('h3', '任务拆分'));
  const open = id => async () => { selected = id; render(); await show() };
  // Placing changes both tasks; this page shows the parent.
  const place = (child, input) => async () => { await api('/tasks/' + encodeURIComponent(child) + '/parent', 'POST', input); await refresh([child, d.Task.ID]); await show() };
  const status = t => pill(stateOf({ Status: t.Status, State: t.State }, overview.get(t.TaskID)?.Assignee));
  if (w.Parent) panel.append(h('p', null, el('span', w.Parent.Required ? '必需子任务，属于 ' : '子任务，属于 ', 'muted'), button(w.Parent.Title, open(w.Parent.TaskID), 'link'), ' ', status(w.Parent)));
  const ul = el('ul', undefined, 'timeline');
  for (const c of w.Children || []) {
    const mode = ACCEPTANCE_LABEL[overview.get(c.TaskID)?.Position.Acceptance];
    const li = h('li', null, h('div', null, button(c.Title, open(c.TaskID), 'link'), ' ', status(c), ' ', el('span', (c.Required ? '必需' : '非必需') + (mode ? ' · ' + mode : ''), 'muted small')));
    if (manage) {
      const seen = { SeenParentID: d.Task.ID, SeenRequired: c.Required };
      li.append(h('div', 'actions',
        button(c.Required ? '改为非必需' : '改为必需', () => confirmThen('调整必需子任务会改变本任务的要求，进行中的处理需要按新要求重新开始。继续？', place(c.TaskID, { ...seen, ParentID: d.Task.ID, Required: !c.Required })), 'link')));
    }
    ul.append(li);
  }
  if (ul.children.length) panel.append(ul);
  if (w.HiddenRequired) panel.append(el('p', '另有你无权查看的必需子任务。', 'muted small'));
  if (manage) {
    const f = el('form');
    const title = el('input'); title.name = 'Title'; title.required = true;
    const required = el('input'); required.type = 'checkbox'; required.style.width = 'auto'; required.checked = true;
    const requiredLabel = el('label', ' 必需：完成后本任务才能提交结果'); requiredLabel.prepend(required);
    let subTags;
    const acceptance = el('select'); acceptance.name = 'Acceptance'; acceptanceOptions(acceptance);
    const assignee = el('select'); assignee.name = 'Assignee'; assigneeOptions(assignee, ctx.candidates);
    const goal = textarea('Goal', false);
    f.append(field('标题', title), field('目标（分配前必填）', goal), field('验收标准（可选）', textarea('Criteria', false)), requiredLabel,
      field('验收方式', acceptance), field('处理人（可选）', assignee), h('div', null, el('span', '标签（可选）', 'small'), (subTags = tagPicker()).node),
      el('p', '已完成的任务不能重开；需要返工时在这里新建子任务。', 'muted small'),
      h('div', 'actions', el('button', '创建子任务', 'primary')));
    // One command creates the subtask, places it under this task and, when
    // chosen, assigns it, atomically.
    f.onsubmit = handle(async () => {
      const v = formdata(f);
      checkCreate(v, goal);
      const created = await api('/tasks', 'POST', { Title: v.Title, Goal: v.Goal, Criteria: v.Criteria, ProjectID: d.Task.ProjectID || '', ParentID: d.Task.ID, Required: required.checked, Acceptance: v.Acceptance, Assignee: v.Assignee, Tags: subTags.value() });
      // A subtask without a goal is opened at once so it gets filled in.
      if (!created.Task.Goal.trim()) await settle(created, created.Task.ID);
      else { await refresh([created.Task.ID, d.Task.ID]); await show() }
      openBasisIfIncomplete(created.Task);
    });
    panel.append(h('details', null, el('summary', '新建子任务'), f));
  }
  return panel;
}

function renderExecution(ctx) {
  const { w, ex } = ctx;
  const dl = el('dl', undefined, 'kv');
  const add = (k, v) => dl.append(el('dt', k), el('dd', v));
  add('处理人', who(w.Assignee) || '待分配');
  if (ex) {
    add('状态', execLabel(ex, w.Position) + (ex.CredentialID ? '' : ' · 人工处理'));
    if (ex.ProgressAt && !ex.ProgressAt.startsWith('0001')) add('最近进展', ago(ex.ProgressAt) + '（' + time(ex.ProgressAt) + '）');
  }
  const panel = h('div', 'panel', el('h3', '处理情况'), dl);
  // A rejected result returns work to the executor; the owner may also hand it to someone else.
  if (w.CanAssign && ctx.active && w.Assignee && (!w.Result || w.Review?.Outcome === 'rejected')) panel.append(h('details', null, el('summary', '转交处理（用户或 Agent）'), assignForm(ctx, '选择新的处理人')));
  return panel;
}

// Ask anyone for input or help. The owner is the default; any other active
// member joins the task as a participant when asked. Unanswered questions hold completion.
function renderAsk(ctx) {
  const { d, w, active, candidates, send } = ctx;
  if (!active) return null;
  const to = el('select');
  if (d.Task.Owner !== viewer.Subject) { const o = el('option', '负责人 ' + who(d.Task.Owner)); o.value = ''; to.append(o); }
  const joined = new Set(w.Participants || []);
  for (const m of candidates || []) {
    if (m.Subject === viewer.Subject || m.Subject === d.Task.Owner) continue;
    const o = el('option', memberLabel(m) + (m.Kind === 'agent' ? ' · Agent' : ' · 用户') + (joined.has(m.Subject) ? ' · 参与者' : '')); o.value = m.Subject; to.append(o);
  }
  if (!to.children.length) return null;
  const body = textarea('Body', true, '说明问题、为什么卡住、需要对方做什么');
  const f = h('form', null, field('问谁', to), field('问题', body),
    el('p', '可问任一成员；对方不在任务中时会自动加为参与者。未回答前任务不能完成。', 'muted small'),
    h('div', 'actions', el('button', '提问')));
  f.onsubmit = handle(() => send('/questions', { RoundID: w.Position.RoundID, Body: body.value, Addressee: to.value }));
  return h('div', 'panel', h('details', null, el('summary', '提问 / 请求协助'), f));
}

// Participants may be asked questions besides the owner; the snapshot lists them.
function renderParticipants({ d, w, path, candidates }) {
  // The owner holds every right on the task, so it is never listed or offered as a participant.
  const current = (w.Participants || []).filter(s => s !== d.Task.Owner);
  if (!d.CanEdit && !current.length) return null;
  const panel = h('div', 'panel', el('h3', '参与者'));
  const set = (subject, present) => async () => {
    await settle(await api(path + '/participants', 'POST', { Subject: subject, Present: present }));
  };
  const ul = el('ul', undefined, 'timeline');
  for (const s of current) {
    const span = el('span', who(s)); span.title = s; const li = h('li', null, span);
    if (d.CanEdit) li.append(' ', button('移出', () => confirmThen('移出后不能再向对方提问。继续？', set(s, false)), 'link'));
    ul.append(li);
  }
  panel.append(current.length ? ul : el('p', '暂无参与者；被提问或被分配的人会自动加入。', 'muted small'));
  if (d.CanEdit) {
    const input = memberSelect(candidates.filter(m => !current.includes(m.Subject) && m.Subject !== d.Task.Owner), '请选择用户或 Agent');
    const f = h('form', null, field('加入参与者', input), h('div', 'actions', el('button', '加入任务')));
    f.onsubmit = handle(() => set(input.value, true)());
    panel.append(f);
  }
  return panel;
}

// Cancelling is the only control on active work: results go back by review,
// people change by reassigning, requirements by editing the basis.
function renderManage(ctx) {
  const { d, w, active, send, path, candidates } = ctx;
  if (!w.CanManage) return null;
  const panel = h('div', 'panel', el('h3', '任务控制'));
  if (active) panel.append(h('div', 'actions', button('取消任务', () => confirmThen('取消后处理人不能再提交结果；之后可以重开任务。继续？', () => send('/cancel', {})), 'danger')));
  // Handover: responsibility and review move to another person; the handler and work stay.
  const people = (candidates || []).filter(m => m.Kind === 'human' && m.Subject !== d.Task.Owner);
  if (people.length) {
    const to = memberSelect(people, '选择新的负责人'), reason = el('input');
    reason.placeholder = '移交原因（可选）'; reason.maxLength = 2000;
    const form = h('form', null, field('移交负责人', to), field('原因', reason), h('div', 'actions', el('button', '移交')));
    form.onsubmit = handle(() => confirmThen('移交后，' + to.value + ' 成为负责人并负责验收；你仍可查看任务。继续？', async () => {
      await settle(await api(path + '/owner', 'POST', { Owner: to.value, SeenOwner: d.Task.Owner, Reason: reason.value }));
      notice('已移交给 ' + to.value);
    }));
    panel.append(form);
  }
  return panel;
}


// ---------- Member administration ----------
async function openMembers(preselect = '') {
  $('members-notice').textContent = '';
  const root = $('members-content');
  root.replaceChildren(); // Never retain a previously issued secret across reloads.
  const members = await api('/admin/members');
  if (!$('members-dialog').open) $('members-dialog').showModal();
  const directory = h('section', null, el('h3', '已登记成员'));
  for (const m of members) {
    const actions = h('div', 'actions');
    if(m.Kind==='human' && !external(m.Subject)) actions.append(button('设置 / 重置密码',()=>openPassword(m.Subject)));
    actions.append(button('改昵称', async () => {
      const name = prompt('「' + m.Subject + '」的昵称（最多 64 个字符，留空则显示 ID）', m.Name || '');
      if (name === null) return;
      await api('/admin/identities/rename', 'POST', { Subject: m.Subject, Name: name }); people = null; await openMembers();
    }));
    if (m.Active) actions.append(button('签发凭据', () => { subject.value = m.Subject; credentialForm.scrollIntoView({block:'center'}); }));
    if (m.Subject !== viewer.Subject) actions.append(button(m.Active ? '停用' : '启用', () => confirmThen(
      m.Active ? '停用后，该成员将不能访问和处理任务。继续？' : '启用后将恢复仍保留的任务关系。继续？',
      async () => { await api('/admin/members', 'POST', {Subject:m.Subject,Role:m.Role,Active:!m.Active}); await openMembers(); }), m.Active ? 'danger' : ''));
    directory.append(h('article', 'member-row', h('div', null, el('strong',memberLabel(m)),
      el('p',(m.Kind === 'agent' ? 'Agent · 所属人：'+m.OwnerID : '用户')+' · '+(m.Role === 'admin' ? '管理员' : '成员')+' · '+(m.Active ? '已启用' : '已停用'),'muted small')),actions));
  }
  root.append(directory);
  const kind=el('select');
  for (const [value,text] of [['human','用户'],['agent','Agent']]) {const o=el('option',text);o.value=value;kind.append(o)}
  const id=el('input');id.required=true;id.maxLength=128;id.placeholder='例如 zhangsan 或 assistant-1';
  const displayName=el('input');displayName.maxLength=64;displayName.placeholder='可选，例如 张三；留空则显示标识';
  const initialPassword=el('input');initialPassword.type='password';initialPassword.autocomplete='new-password';initialPassword.minLength=8;initialPassword.maxLength=128;initialPassword.placeholder='8–128 位';
  const passwordField=field('初始密码',initialPassword);
  const owner=memberSelect(members.filter(m=>m.Kind==='human' && m.Active),'请选择所属用户');
  const ownerField=field('Agent 所属用户',owner);
  function chooseKind(){ownerField.hidden=kind.value!=='agent';owner.required=kind.value==='agent';passwordField.hidden=kind.value!=='human';initialPassword.required=kind.value==='human';if(kind.value==='agent')initialPassword.value=''}
  kind.onchange=chooseKind;chooseKind();
  const create=h('form',null,el('h3','添加用户或 Agent'),field('成员类型',kind),field('用户名 / Agent 标识',id),field('昵称',displayName),passwordField,ownerField,
    el('p','用户创建后即可用用户名和密码登录，也可签发凭据供脚本或工具调用 API；Agent 添加后签发接入凭据。','muted small'),h('div','actions',el('button','添加成员','primary')));
  create.onsubmit=handle(async()=>{
    const subjectID=id.value.trim();
    await api('/admin/identities','POST',{Subject:subjectID,Kind:kind.value,OwnerID:kind.value==='agent'?owner.value:'',Password:kind.value==='human'?initialPassword.value:'',Name:displayName.value});
    const human=kind.value==='human';
    await openMembers(human?'':subjectID);
    notice(human?'用户已创建，可用用户名和密码登录。':'Agent 已添加，请签发接入凭据。');
  });
  root.append(h('section',null,create));
  const active=members.filter(m=>m.Active);
  const subject=memberSelect(active,'请选择签发对象');
  if (active.some(m=>m.Subject===preselect)) subject.value=preselect;
  const days=el('select');
  for (const n of [1,7,30,90,180,360]) {const o=el('option',n+' 天');o.value=n;days.append(o)}
  days.value='7';
  const agentFields=h('details',null,el('summary','凭据怎么用'),el('p','用户和 Agent 都用 Authorization: Bearer 调用同一套 API。对 Agent，一张凭据对应一个运行实例：用同一张凭据重启后可以接着处理；换新凭据开始处理时，旧凭据上进行中的处理会停止。用户的凭据只用于认证，与处理无关。改密码不影响已签发的凭据。','muted small'));
  const result=h('div',null);result.id='issued-credential';
  const credentialForm=h('form',null,el('h3','签发接入凭据'),field('签发对象',subject),field('有效期',days),agentFields,
    h('div','actions',el('button','生成凭据','primary')),result);
  let pendingIssue=null;
  credentialForm.onsubmit=handle(async()=>{
    result.replaceChildren();
    const fields={Subject:subject.value,Days:days.value};
    const fingerprint=JSON.stringify(fields);
    if(!pendingIssue || pendingIssue.fingerprint!==fingerprint) pendingIssue={fingerprint,input:{Subject:subject.value,ExpiresAt:new Date(Date.now()+Number(days.value)*86400000).toISOString()}};
    const input=pendingIssue.input;
    const issued=await api('/admin/credentials','POST',input);
    pendingIssue=null;
    if(!issued.Secret){result.append(el('p','这次请求已签发过凭据，明文不能重新读取。请先撤销该凭据，再生成新的凭据。','muted'));}
    else {
      const secret=el('textarea');secret.readOnly=true;secret.value=issued.Secret;secret.autocomplete='off';
      const download=()=>{
        const blob=new Blob([JSON.stringify({...input,ID:issued.ID,Secret:issued.Secret,Server:location.origin+prefix},null,2)],{type:'application/json'});
        const url=URL.createObjectURL(blob),a=el('a');a.href=url;a.download='taskloom-credential.json';a.click();setTimeout(()=>URL.revokeObjectURL(url),1000);
      };
      result.append(el('p','请立即复制或下载并妥善保管。关闭窗口后将不再展示明文；新增凭据不会自动撤销旧凭据。','muted'),field('本次生成的凭据',secret),
        h('div','actions',button('复制凭据',async()=>{await navigator.clipboard.writeText(issued.Secret);notice('凭据已复制')}),button('下载凭据文件',download)));
    }
    result.append(el('p','凭据编号：'+issued.ID,'muted small'),button('撤销本次凭据',async()=>{await api('/admin/credentials/revoke','POST',{CredentialID:issued.ID});result.replaceChildren(el('p','凭据已撤销'))},'danger'));
  });
  if(active.length) root.append(h('section',null,credentialForm));
  // Audit trail: every committed or rejected command, newest first.
  const trail=h('div',null);
  root.append(h('section',null,el('h3','审计记录'),h('div','actions',button('查看最近 100 条',async()=>{
    const items=await api('/admin/audit?limit=100');
    trail.replaceChildren(...(items.length?items.map(a=>el('p',time(a.At)+' · '+a.Subject+' · '+a.Operation+' · '+a.Resource+' · '+(a.Outcome==='committed'?'成功':'被拒绝')+(a.Reason?' · '+a.Reason:''),'muted small')):[el('p','暂无记录','muted')]));
  })),trail));
  if(preselect) credentialForm.scrollIntoView({block:'center'});
}
/* members entry is created in space settings */
// $('members-admin').onclick=handle(()=>openMembers());
$('members-close').onclick=()=>{$('members-content').replaceChildren();$('members-dialog').close()};
$('members-dialog').addEventListener('cancel',()=>{$('members-content').replaceChildren()});
$('members-dialog').addEventListener('close',()=>{
  $('members-content').replaceChildren();
  // Refresh task selectors too: identity creation need not change a task's state.
  if (viewer) pendingRefresh = true;
});

// ---------- Password account flow ----------
let passwordTarget=null;
function openPassword(target=null){
  passwordTarget=target;$('change-password').reset();$('password-notice').textContent='';
  const needsCurrent=!target;
  $('current-password-field').hidden=!needsCurrent;$('current-password').required=needsCurrent;
  $('password-title').textContent=target?'为 '+target+' 设置密码':'修改登录密码';
  if(!$('password-dialog').open)$('password-dialog').showModal();
}
$('account-password').onclick=()=>openPassword();
$('account-name').onclick=handle(renameSelf);
$('password-close').onclick=()=>{$('change-password').reset();$('password-dialog').close()};
$('password-dialog').addEventListener('close',()=>{$('change-password').reset()});
$('password-dialog').addEventListener('cancel',()=>{$('change-password').reset()});
$('change-password').onsubmit=handle(async()=>{
  if($('new-password').value!==$('confirm-password').value)throw Error('两次输入的密码不一致');
  const subject=viewer.Subject, target=passwordTarget;
  const body={Password:$('new-password').value};
  if(target)body.Subject=target; else body.CurrentPassword=$('current-password').value;
  await api(target?'/admin/users/password':'/account/password','POST',body);
  $('change-password').reset();$('password-dialog').close();
  if(!target || target===subject){await api('/session','DELETE');showLogin();$('username').value=subject;notice('密码已设置，请用用户名和新密码登录。')}
  else notice('用户密码已更新，旧会话已失效，已签发的凭据不受影响。');
});
$('password-login').onsubmit=handle(async()=>{
  try{await api('/session','POST',{Username:$('username').value.trim(),Password:$('password').value});await start()}
  finally{$('password').value=''}
});

// ---------- Wiring ----------
acceptanceOptions($('create-acceptance'));
$('create-box').addEventListener('toggle', () => { if ($('create-box').open) directory().then(m => assigneeOptions($('create-assignee'), m)).catch(x => notice(x.message)) });
$('create').onsubmit = handle(async () => {
  const v = formdata($('create'));
  checkCreate(v, $('create').elements.Goal);
  const d = await api('/tasks', 'POST', { ...v, Tags: createTags ? createTags.value() : [] });
  $('create').reset();
  $('create-box').open = false;
  if(view!=='project') view = 'all';
  await settle(d, d.Task.ID);
  openBasisIfIncomplete(d.Task);
});

// A task saved with only a title opens its requirements editor right away, so it gets a goal before assignment.
function openBasisIfIncomplete(t) {
  if (t.Goal.trim()) return;
  expandBasis = t.ID;
  const d = [...document.querySelectorAll('#detail details')].find(x => x.querySelector('summary')?.textContent === '修改要求');
  if (d) { d.open = true; d.scrollIntoView({ block: 'center' }); }
}
$('logout').onclick = handle(async () => {
  await api('/session', 'DELETE');
  showLogin();
});
$('refresh').onclick = handle(async () => { await list(); if (selected) await show() });



// Poll the authorized change feed; never overwrite a form the user is editing.
setInterval(async () => {
  if (!cursor || busy || $('work').hidden) return;
  try {
    const p = await api('/changes?cursor=' + encodeURIComponent(cursor));
    cursor = p.Cursor;
    // A task change re-reads that task only; membership, space or project
    // changes (access.changed) re-read everything.
    for (const c of p.Changes) {
      if (c.Kind === 'task.changed' && c.TaskID) pendingIDs.add(c.TaskID); else pendingRefresh = true;
    }
    const due = pendingRefresh || pendingIDs.size > 0;
    const editing = document.activeElement?.matches('input,textarea,select') || (view==='space') || $('create-box').open;
    if (due && !editing && !document.querySelector('dialog[open]')) {
      const all = pendingRefresh || pendingIDs.size > 100, open = selected && (pendingRefresh || pendingIDs.has(selected));
      if (pendingRefresh) people = null;
      if (all) { await directory(); await list(); } else await refresh([...pendingIDs]);
      if (open && selected) await show();
      pendingRefresh = false; pendingIDs.clear();
    } else if (due && editing) notice('任务有新变化，已保留你的输入；完成编辑后刷新。');
  } catch (e) {
    // Events older than the retained range are gone: start over from a fresh
    // cursor and full lists instead of guessing what was missed.
    if (e.code === 'resync_required') {
      try {
        cursor = (await api('/changes')).Cursor; people = null; pendingRefresh = false; pendingIDs.clear();
        await directory(); await list();
        if (selected) await show();
        notice('已重新同步任务列表');
      } catch (e2) { cursor = ''; notice(e2.message + '；请刷新同步。') }
      return;
    }
    cursor = '';
    if (e.status === 403) {
      selected = '';
      $('tasks').replaceChildren();
      $('detail').replaceChildren(h('div', 'panel empty', '访问权限已变更'));
    }
    notice(e.message + '；请刷新同步。');
  }
}, 4000);

start().catch(() => {});
