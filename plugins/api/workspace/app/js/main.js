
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
    history.replaceState(null, '', location.pathname + (q.size ? '?' + q : '') + location.hash);
  }
}
// An old shared link /v1/app?task=<ID> becomes #/task/<ID>, without the query.
{
  const q = new URLSearchParams(location.search), linked = q.get('task');
  if (linked) {
    q.delete('task');
    history.replaceState(null, '', location.pathname + (q.size ? '?' + q : '') + formatRoute('task', linked));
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
  $('account-password').hidden=true;$('account-name').hidden=true;closeAccountMenu();setSession(false);
  $('password-dialog').close();$('change-password').reset();
  $('project-dialog').close();legacy.querySelector('#catalog-content').replaceChildren();activeList=null;
  $('members-dialog').close();
  $('members-content').replaceChildren();
  selected = ''; cursor = ''; skillsView = null; inboxIDs = new Set(); blockedMine = new Set(); people = null; current = null;
  freshIDs = new Set(); ownWrites = new Set(); inboxSeen = false; $('desktop-notify').hidden = true;
  detailKeep = null;
  legacy.querySelector('#tasks').replaceChildren();
  $('content').replaceChildren();
  $('work').hidden = true; $('login').hidden = false; $('logout').hidden = true;
  document.querySelectorAll('dialog.modal[open]').forEach(d => d.close());
  loadProviders();
  if (loginFailed) { loginFailed = false; notice('外部登录失败或无权访问') }
}
async function start() {
  viewer = await api('/me');
  showViewer();
  $('account-password').hidden=external(viewer.Subject);$('account-name').hidden=false;
  const p = await api('/changes');
  cursor = p.Cursor;
  setSession(true);
  await directory();
  await Promise.all([list(), probeSkills()]);
  $('work').hidden = false; $('login').hidden = true; $('logout').hidden = false;
  $('desktop-notify').hidden = !('Notification' in window) || Notification.permission !== 'default';
  if (!location.hash) history.replaceState(null, '', location.pathname + location.search + formatRoute('inbox'));
  await dispatch();
}

// openTask shows one task through its own address, so back returns to the list.
function openTask(id) { return navigate(formatRoute('task', id)) }
// closeTask leaves the task page once the task is gone or the user is done with it.
function closeTask() {
  selected = '';
  if (parseRoute(location.hash).name === 'task') navigate(lastListHash, { replace: true });
}
$('desktop-notify').onclick = handle(async () => {
  const r = await Notification.requestPermission();
  $('desktop-notify').hidden = true;
  notice(r === 'granted' ? '已开启桌面通知：页面打开期间，有任务新开始等你时会弹出提醒。' : '浏览器未允许桌面通知。');
});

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
 $('space-name').textContent=sp.Name;$('mine-count').hidden=!inboxMap.size;$('mine-count').textContent=inboxMap.size;$('bell').classList.toggle('dot',inboxMap.size>0);
 // The old browse area exists only while a legacy page is on screen.
 if(legacy.isConnected){
  peopleFilters();tagFilter();
  const prev=$('project-filter').value;projectOptions($('project-filter'),true);$('project-filter').value=prev;
  renderBrowse();
 }
 repaintTaskList();
 if(selected&&!taskCache.some(d=>d.Task.ID===selected)){closeTask();notice('任务访问权限已变更')}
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
 $('page-title').textContent=({mine:'等我处理',goals:'目标',projects:'项目',skills:'Skill',space:'空间设置'})[view];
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
   const card=button('',()=>navigate(formatRoute('project',p.ID)),'project-card');
   card.append(el('strong',p.Name+(p.Archived?' · 已归档':'')),el('p',p.Description||'尚未填写项目说明','muted small'),el('p','负责人 '+who(p.Owner)+' · '+memberText(p),'small'),el('p',counts(p.ID),'small'));grid.append(card)
  }
  if(!grid.children.length)grid.append(el('p','还没有项目。你也可以直接在“全部任务”中创建任务。','empty'));
  return;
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
 const open=id=>()=>openTask(id);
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
 const shown=taskCache.filter(d=>(inboxIDs.has(d.Task.ID)||blockedMine.has(d.Task.ID))&&byPeople(d)&&(!level||levelOf(d,kids)===level)&&(!tag||(d.Task.Tags||[]).includes(tag))&&(!filter||(filter==='none'?!d.Task.ProjectID:d.Task.ProjectID===filter))&&(!status||(status==='blocked'?!!d.Position.WaitingOnSubtasks:stateOf(d.Position,overview.get(d.Task.ID)?.Assignee).key===status))&&(!search||[d.Task.Title,d.Task.Goal,d.Task.ID].some(x=>(x||'').toLowerCase().includes(search))));
 const nav=$('tasks');nav.replaceChildren();const board=$('task-layout').value==='board';nav.classList.toggle('board',board);
 if(!shown.length){nav.append(el('p','没有符合条件的任务','empty'));return}
 // Board lanes follow the work's order; empty lanes are not drawn. Newest activity first.
 const lanes=new Map(STATES.map(([key,text])=>[key,h('section','lane',el('h3',text))]));
 const titles=new Map(taskCache.map(x=>[x.Task.ID,x.Task.Title]));
 const updated=d=>overview.get(d.Task.ID)?.UpdatedAt||'';
 shown.sort((a,b)=>updated(b).localeCompare(updated(a)));
 for(const d of shown){
  const o=overview.get(d.Task.ID)||{};
  const b=button('',()=>openTask(d.Task.ID),'task');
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
$('project-form').onsubmit=handle(async()=>{const p=editingProject;const result=await api(p?'/projects/'+p.ID:'/projects',p?'PATCH':'POST',{Name:$('project-name').value,Description:$('project-description').value,Owner:$('project-owner').value,Members:[...$('project-members').querySelectorAll('input:checked')].map(c=>c.value).filter(v=>v!==$('project-owner').value),Archived:p?.Archived||false,ExpectedVersion:p?.Version||0});$('project-dialog').close();await list();await navigate(formatRoute('project',result.ID));notice('项目已保存')});
for(const id of ['task-search','status-filter','project-filter','level-filter','tag-filter','owner-filter','assignee-filter','task-layout'])$(id).addEventListener(id==='task-search'?'input':'change',()=>renderTasks());

// ---------- Skills ----------
// The tab appears only when the deployment mounts the skill module group.
// Everyone browses what they may see; human administrators also review the
// current release (they cannot review a release they published).
const TRUST_LABEL = { approved: '已通过审核', rejected: '已拒绝', unreviewed: '待审核' };
let skillTrust = '', skillSearch = '', skillsView = null;
async function probeSkills() {
  try { await api('/skills/capabilities?size=1'); $('nav-skills').hidden = false } catch { $('nav-skills').hidden = true }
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
          const reason = await promptDialog({ title: v === 'approved' ? '通过审核' : '拒绝审核', label: v === 'approved' ? '审核意见（可选）' : '拒绝理由（必填）', required: v === 'rejected' });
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

function showViewer() { const n = $('viewer-name'); n.textContent = viewer.Name || viewer.Subject; n.title = viewer.Subject; $('account').textContent = [...(viewer.Name || viewer.Subject)][0].toUpperCase() }
async function renameSelf() {
  const name = await promptDialog({ title: '修改昵称', label: '昵称（最多 64 个字符，留空则显示 ID）', value: viewer.Name || '', maxlength: 64 });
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
      const name = await promptDialog({ title: '改昵称', label: '「' + m.Subject + '」的昵称（最多 64 个字符，留空则显示 ID）', value: m.Name || '', maxlength: 64 });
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
$('logout').onclick = handle(async () => {
  await api('/session', 'DELETE');
  showLogin();
});
$('refresh').onclick = handle(async () => { await list(); if (selected) await show() });

// ---------- Shell: account menu, mobile navigation ----------
// The session-only controls stay hidden on the login screen.
function setSession(on) { for (const id of ['search-trigger', 'bell', 'account', 'nav-toggle']) $(id).hidden = !on }
function closeAccountMenu() { $('account-menu').hidden = true; $('account').setAttribute('aria-expanded', 'false') }
$('account').onclick = () => {
  const open = $('account-menu').hidden;
  $('account-menu').hidden = !open; $('account').setAttribute('aria-expanded', String(open));
};
$('account-menu').addEventListener('click', e => { if (e.target.closest('button')) closeAccountMenu() });
document.addEventListener('click', e => { if (!e.target.closest('#account-wrap')) closeAccountMenu() });
document.addEventListener('keydown', e => { if (e.key === 'Escape') closeAccountMenu() });
$('nav-toggle').onclick = () => document.body.classList.toggle('nav-open');
$('sidebar').addEventListener('click', e => { if (e.target.closest('a')) document.body.classList.remove('nav-open') });
$('bell').onclick = () => navigate(formatRoute('inbox'));

// ---------- Pages ----------
// Until the redesigned pages arrive, these routes show the existing browse
// views (#legacy) in the new shell; a route only picks the view. A task opens
// on its own page (#/task/<ID>, detail.js).
const legacy = $('legacy');
function legacyPage(name, v) {
  route(name, async r => {
    $('content').append(legacy);
    view = v; selected = ''; skillsView = null;
    await list();
  });
}
legacyPage('inbox', 'mine');
legacyPage('goals', 'goals');
legacyPage('projects', 'projects');
legacyPage('skills', 'skills');
legacyPage('settings', 'space');
window.addEventListener('hashchange', dispatch);

start().catch(() => {});
