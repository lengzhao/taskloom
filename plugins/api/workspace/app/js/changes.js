// ---------- New work arriving ----------
// Nothing is stored for this: the inbox is derived on the server, and a task
// that enters it between two reads is new. Tasks this page itself just wrote
// to are skipped on the next read of them, so nobody is told about their own move.
let freshIDs = new Set(), ownWrites = new Set(), inboxSeen = false;
const ARRIVAL_LABEL = { owner: '等你安排', assignee: '分配给你处理', reviewer: '等你验收', addressee: '有人向你提问' };
function needsPlan(row) {
  return row?.ForMe && row.NextActor === 'owner' && row.Position.WaitingOnSubtasks;
}
function arrivalLabel(id, actor) {
  return needsPlan(overview.get(id)) ? '等你调整计划' : ARRIVAL_LABEL[actor];
}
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
    const viewing = id === selected || (id === inboxSelected && !!inbox?.root.isConnected);
    if (before.get(id) === actor || own.has(id) || (viewing && !document.hidden)) continue;
    freshIDs.add(id); fresh.push([id, actor]);
  }
  for (const id of freshIDs) if (!inboxMap.has(id)) freshIDs.delete(id);
  if (!fresh.length) return;
  const title = id => taskCache.find(d => d.Task.ID === id)?.Task.Title || '任务 ' + id;
  notice('新的待处理：' + fresh.map(([id, a]) => '「' + title(id) + '」' + (arrivalLabel(id, a) || '')).join('，'));
  if (!('Notification' in window) || Notification.permission !== 'granted') return;
  for (const [id, a] of fresh.slice(0, 3)) {
    const n = new Notification('Taskloom · ' + (arrivalLabel(id, a) || '等你处理'), { body: title(id), tag: 'taskloom-' + id + '-' + a });
    n.onclick = () => { window.focus(); n.close(); handle(() => openTask(id))() };
  }
}

// isEditing is true while the user is typing, a dialog is open, a page form
// holds unsaved changes (data-dirty, set by the space settings) or the
// command palette (#palette) is showing; a refresh must not replace the page then.
function isEditing() {
  const palette = document.getElementById('palette');
  return !!document.activeElement?.matches('input,textarea,select')
    || !!document.querySelector('dialog[open]')
    || !!document.querySelector('#content form[data-dirty]')
    || !!(palette && !palette.hidden);
}

// Poll the authorized change feed; never overwrite a form the user is editing.
setInterval(async () => {
  if (!cursor || busy || dispatching || $('work').hidden) return;
  // A logout (or another login) during an await ends this poll: nothing it
  // read may reach the cursor or the screen of the next session.
  const me = viewer, ended = () => viewer !== me;
  try {
    const p = await api('/changes?cursor=' + encodeURIComponent(cursor));
    if (ended()) return;
    cursor = p.Cursor;
    // A task change re-reads that task only; membership, space or project
    // changes (access.changed) re-read everything.
    for (const c of p.Changes) {
      if (c.Kind === 'task.changed' && c.TaskID) pendingIDs.add(c.TaskID); else pendingRefresh = true;
    }
    const due = pendingRefresh || pendingIDs.size > 0;
    const editing = isEditing();
    if (due && !editing) {
      const all = pendingRefresh || pendingIDs.size > 100, open = selected && (pendingRefresh || pendingIDs.has(selected));
      if (pendingRefresh) people = null;
      if (all) { await directory(); if (ended()) return; await list(); } else await refresh([...pendingIDs]);
      if (ended()) return;
      if (open && selected) await show();
      if (ended()) return;
      pendingRefresh = false; pendingIDs.clear();
    } else if (due && editing) notice('任务有新变化，已保留你的输入；完成编辑后刷新。');
  } catch (e) {
    if (ended()) return;
    // Events older than the retained range are gone: start over from a fresh
    // cursor and full lists instead of guessing what was missed.
    if (e.code === 'resync_required') {
      try {
        const c = (await api('/changes')).Cursor;
        if (ended()) return;
        cursor = c; people = null; pendingRefresh = false; pendingIDs.clear();
        await directory(); if (ended()) return;
        await list(); if (ended()) return;
        if (selected) await show();
        if (ended()) return;
        notice('已重新同步任务列表', { ok: true });
      } catch (e2) { if (ended()) return; cursor = ''; notice(e2.message + '；请刷新同步。') }
      return;
    }
    cursor = '';
    // Access changed: nothing read before may stay on screen, and a task page
    // leaves its address.
    if (e.status === 403) dropAccess();
    notice(e.message + '；请刷新同步。');
  }
}, 4000);

// readEpoch changes at a logout and when access changes; a list read that
// started before either never reaches the caches, the inbox mark or the
// screen. accessDropped holds until the page reloads or someone logs in, so
// a write still in flight cannot refill a row either.
let readEpoch = 0, accessDropped = false;
const readsStale = epoch => epoch !== readEpoch || accessDropped;

// dropAccess empties everything read before access changed and shows only
// the 访问权限已变更 panel (polling stays stopped until the page is reloaded).
function dropAccess() {
  dispatchSeq++; // a page still loading must not paint over the panel
  readEpoch++; accessDropped = true;
  detailKeep = null; current = null; dropInbox();
  taskCache = []; overview = new Map(); inboxMap = new Map(); projects = [];
  activeList = null; selected = ''; leavePage();
  forgetPalette();
  paintDropped();
}
// paintDropped shows the panel; the address becomes the inbox without
// rendering it, and the sidebar marks the inbox to match.
function paintDropped() {
  document.querySelectorAll('dialog.modal[open]').forEach(d => d.close());
  $('content').replaceChildren(h('div', 'panel empty', '访问权限已变更'));
  lastListHash = formatRoute('inbox');
  history.replaceState(history.state, '', location.pathname + location.search + lastListHash);
  markNav();
  $('mine-count').hidden = true; $('bell').classList.remove('dot');
}

// ---------- Task list ----------
// index derives the lookups from task rows: each row by ID, and the rows
// waiting on me (display only; the server decides who is next).
function index(rows) {
 for (const x of rows) {
  overview.set(x.Task.ID, x);
  if (x.ForMe) inboxMap.set(x.Task.ID, x.NextActor);
 }
}
// A mine-only read is complete for the inbox, never for a project or goal.
let inboxOnly = false;
async function list() {
 const epoch=readEpoch;
 const mine = parseRoute(location.hash).name === 'inbox';
 if(readsStale(epoch))return;
 const [tasks,ps,sp,tg]=await Promise.all([allTasks(mine ? '&mine=true' : ''),api('/projects'),api('/space'),api('/tags')]);
 if(readsStale(epoch) || (mine && parseRoute(location.hash).name !== 'inbox'))return;
 inboxOnly = mine;
 const before=inboxMap;
 taskCache=tasks;projects=ps;spaceInfo=sp;tags=tg;overview=new Map();inboxMap=new Map();index(tasks);
 pendingIDs.clear();
 arrivals(before, null);
 render();
}
// refresh re-reads only the named tasks (at most 100) and merges them; a task
// missing from the answer is no longer readable and leaves every list.
async function refresh(ids) {
 const epoch=readEpoch;
 if(readsStale(epoch))return;
 const q=ids.map(id=>'id='+encodeURIComponent(id)).join('&');
 const tasks=await api('/tasks?'+q);
 if(readsStale(epoch))return;
 const before=new Map(inboxMap);
 const gone=new Set(ids);
 taskCache=taskCache.filter(d=>!gone.has(d.Task.ID)).concat(tasks).sort((a,b)=>a.Task.ID<b.Task.ID?-1:a.Task.ID>b.Task.ID?1:0);
 for(const id of ids){overview.delete(id);inboxMap.delete(id)}
 index(tasks);
 arrivals(before, ids);
 render();
}
function render() {
 const sp=spaceInfo;
 $('space-name').textContent=sp.Name;$('mine-count').hidden=!inboxMap.size;$('mine-count').textContent=inboxMap.size;$('bell').classList.toggle('dot',inboxMap.size>0);
 repaintTaskList();
 if(selected&&!taskCache.some(d=>d.Task.ID===selected)){closeTask();notice('任务访问权限已变更')}
}
