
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
    // The provider sends the browser back to app without the hash; keep the page
    // asked for (such as #/connect from a local script) for start() to restore.
    b.onclick = () => { if (location.hash) sessionStorage.setItem('taskloom.after-login', location.hash); location.href = prefix + '/session/oauth/' + encodeURIComponent(p.ID) };
    return b;
  }));
  $('providers').hidden = !list.length;
}
function showLogin() {
  viewer = null; retryKeys.clear();
  $('account-password').hidden=true;$('account-name').hidden=true;closeAccountMenu();setSession(false);
  $('password-dialog').close();$('change-password').reset();
  $('project-dialog').close();activeList=null;leavePage();showArchived=false;goalsMine=true;skillTrust='';skillSearch='';
  selected = ''; inboxSelected = ''; cursor = ''; people = null; ownAgents = []; current = null;
  freshIDs = new Set(); ownWrites = new Set(); inboxSeen = false; $('desktop-notify').hidden = true;
  detailKeep = null; earlier = { id: '', commits: [], more: false };
  // The next user's ⌘K must not list this user's recently opened tasks.
  forgetPalette();
  readEpoch++; accessDropped = false;
  $('notice').textContent = '';
  $('content').replaceChildren();
  $('work').hidden = true; $('login').hidden = false; $('logout').hidden = true;
  document.querySelectorAll('dialog.modal[open]').forEach(d => d.close());
  loadProviders();
  if (loginFailed) { loginFailed = false; notice('外部登录失败或无权访问') }
}
async function start() {
  viewer = await api('/me');
  accessDropped = false;
  showViewer();
  $('account-password').hidden=external(viewer.Subject);$('account-name').hidden=false;
  const p = await api('/changes');
  cursor = p.Cursor;
  setSession(true);
  await directory();
  await Promise.all([list(), probeSkills()]);
  $('work').hidden = false; $('login').hidden = true; $('logout').hidden = false;
  $('desktop-notify').hidden = !('Notification' in window) || Notification.permission !== 'default';
  const back = sessionStorage.getItem('taskloom.after-login'); sessionStorage.removeItem('taskloom.after-login');
  if (!location.hash) history.replaceState(null, '', location.pathname + location.search + (back && back.startsWith('#/') ? back : formatRoute('inbox')));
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
  notice(r === 'granted' ? '已开启桌面通知：页面打开期间，有任务新开始等你时会弹出提醒。' : '浏览器未允许桌面通知。', { ok: r === 'granted' });
});

function showViewer() { showLarkMention(); $('nav-members').hidden = $('nav-settings').hidden = !viewer.CanAdmin; const n = $('viewer-name'); n.textContent = viewer.Name || viewer.Subject; n.title = viewer.Subject; $('account').textContent = [...(viewer.Name || viewer.Subject)][0].toUpperCase() }
async function renameSelf() {
  const name = await promptDialog({ title: '改名', label: '昵称（最多 64 个字符，留空则显示 ID）', value: viewer.Name || '', maxlength: 64 });
  if (name === null) return;
  await api('/account/profile', 'POST', { Name: name });
  viewer = await api('/me'); showViewer(); people = null; await directory(); await list();
}

// ---------- Wiring ----------
function showLarkMention() {
  const button = $('lark-mention');
  button.hidden = viewer.Kind !== 'human';
  button.setAttribute('aria-checked', String(viewer.LarkOwnerMention));
  button.textContent = 'Lark 新建卡片时，作为负责人 @我：' + (viewer.LarkOwnerMention ? '开' : '关');
}
$('lark-mention').onclick = handle(async () => {
  const enabled = !viewer.LarkOwnerMention;
  try {
    await api('/account/lark-mention', 'POST', { LarkOwnerMention: enabled, LarkMentionVersion: viewer.LarkMentionVersion });
  } finally {
    viewer = await api('/me');
    showLarkMention();
  }
  notice('已' + (enabled ? '开启' : '关闭') + '负责人建卡提醒。提问和验收仍会提醒你。', { ok: true });
});
$('account-name').onclick = handle(renameSelf);
$('logout').onclick = handle(async () => {
  await api('/session', 'DELETE');
  showLogin();
});
$('password-login').onsubmit=handle(async()=>{
  try{await api('/session','POST',{Username:$('username').value.trim(),Password:$('password').value});await start()}
  finally{$('password').value=''}
});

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

// ---------- Route table ----------
// The inbox (inbox.js), task lists (tasklist.js), a task's own page
// (detail.js), the remaining pages (pages.js) and members (members.js)
// register their own routes; this file only wires the shell.
window.addEventListener('hashchange', dispatch);

start().catch(() => {});
