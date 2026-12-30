// ---------- Labels (display only; flow rules stay on the server) ----------
// One vocabulary everywhere: list, board, filter and detail. "Blocked" is a tag, not a state.
const STATES = [['unassigned', '待分配'], ['handling', '处理中'], ['accepting', '验收中'], ['completed', '已完成'], ['cancelled', '已取消']];
const ACTOR_LABEL = { owner: '负责人', assignee: '处理人', reviewer: '验收人', addressee: '被提问人' };
const execLabel = (ex, pos) => pos && pos.Status !== 'active' ? '任务已结束' : ex.Writable ? '进行中' : '已停止（被取消或转交）';
const OUTCOME_LABEL = { pending: '待验收', approved: '已通过', rejected: '未通过' };
// Acceptance is fixed when a task is created: manual waits for the owner's
// verdict, none completes on a submitted result.
const ACCEPTANCE_LABEL = { manual: '需验收', none: '免验收：提交结果即完成' };
const KIND_LABEL = { 'task.cancelled': '取消任务', 'task.owner': '更换负责人', comment: '留言', result: '结果', question: '提问', answer: '回答', 'review.delegated': '转交验收', 'review.approved': '验收通过', 'review.rejected': '验收退回', 'task.created': '创建任务', 'plan.changed': '新增子任务', 'question.closed': '关闭问题' };

// ---------- State ----------
const $ = id => document.getElementById(id);
const prefix = location.pathname.replace(/\/app$/, '');
const retryKeys = new Map();
let selected = '', cursor = '', busy = false, pendingRefresh = false;
const pendingIDs = new Set(); // changed tasks not yet re-read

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
// notice shows one line at the top (and in an open project or password
// dialog). An error stays until the next notice or page; a success passed
// with { ok: true } clears itself after 4 seconds.
let noticeTimer = 0;
function notice(s, { ok = false } = {}) {
  $('project-notice').textContent=$('project-dialog').open?s:''; $('notice').textContent = s; $('password-notice').textContent = $('password-dialog').open ? s : '';
  clearTimeout(noticeTimer);
  if (ok && s) noticeTimer = setTimeout(() => { if ($('notice').textContent === s) notice('') }, 4000);
}
function formdata(form) { return Object.fromEntries(new FormData(form)) }
function handle(fn) {
  return async e => {
    e?.preventDefault();
    if (busy) return;
    busy = true;
    try { notice(''); await fn(e) } catch (x) { notice(x.message) } finally { busy = false }
  };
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
let tags=[]; // the space's tag vocabulary, archived included
let spaceInfo=null, projects=[], taskCache=[], inboxMap=new Map(), overview=new Map(), editingProject=null;
// Collect all active members before publishing the directory to selectors.
async function activeMembers() {
  const items = [];
  let after = '';
  do {
    const page = await api('/people?limit=200&after=' + encodeURIComponent(after));
    items.push(...page.Items);
    after = page.Next;
  } while (after);
  return items;
}
let people = null; // the member directory, read once per session
// directory also reloads the viewer's own Agents (GET /agents, a person only),
// which myAgents reads, so both stay in step with the same refresh.
async function directory() {
  if (!people) {
    const [p] = await Promise.all([activeMembers(), viewer && viewer.Kind === 'human' ? loadOwnAgents() : (ownAgents = [])]);
    people = p; syncAgentNav();
  }
  return people;
}
// who shows a member's display name; IDs missing from the active directory
// (inactive members) or without a name show as the ID itself.
function displayMember(m) {
  const name = m.Name || m.Subject;
  if (m.Kind !== 'agent') return name;
  if (!m.OwnerID) return name + '（公共）';
  const owner = (people || []).find(o => o.Subject === m.OwnerID);
  return name + '（' + (owner?.Name || m.OwnerID) + '）';
}
function who(s) { const m = s && (people || []).find(m => m.Subject === s); return m ? displayMember(m) : s }
// memberLabel is a selector option's text: name and ID together.
function memberLabel(m) { const name = displayMember(m); return name === m.Subject ? name : name + '（' + m.Subject + '）' }
