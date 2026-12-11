// ---------- Hash routes ----------
// Addresses are plain hashes (#/inbox, #/task/<ID>, #/tasks?status=…); the
// server serves one page and knows nothing about them. A result has its own
// address: #/task/<ID>/result shows the current result, #/task/<ID>/result/<RID>
// one result commit, which never changes.
const ROUTE_NAMES = new Set(['inbox', 'owned', 'assigned', 'joined', 'agents', 'goals', 'projects', 'tasks', 'skills', 'settings', 'members', 'agent-setup']);
const routes = new Map();
let lastListHash = '#/inbox'; // where "back to the list" goes from a task
let dispatchSeq = 0;
// dispatching counts route renders in flight; the change poll waits them out
// so its refresh never interleaves with a page's own list().
let dispatching = 0;
// Each history entry of this page carries its depth (0 for the entry the page
// was opened on), so a back button knows whether there is an earlier page of
// ours to return to. An entry made by a plain link has no state yet and gets
// one more than the page shown before it.
let shownDepth = -1;
const historyDepth = () => history.state?.depth ?? 0;

function parseRoute(hash) {
  const raw = String(hash || '').replace(/^#\/?/, '');
  const cut = raw.indexOf('?');
  const path = cut < 0 ? raw : raw.slice(0, cut);
  const query = new URLSearchParams(cut < 0 ? '' : raw.slice(cut + 1));
  const [name, id, sub, rid] = path.split('/').filter(Boolean).map(part => { try { return decodeURIComponent(part) } catch { return part } });
  if (name === 'task' && id && sub === 'result') return { name: 'result', id, rid: rid || '', query };
  if (name === 'task' && id) return { name: 'task', id, query };
  if (name === 'projects' && id) return { name: 'project', id, query };
  if (ROUTE_NAMES.has(name)) return { name, query };
  return { name: 'inbox', query: new URLSearchParams() };
}
function formatRoute(name, id, query) {
  let path = name === 'project' ? 'projects' : name;
  if (id) path += '/' + encodeURIComponent(id);
  const q = new URLSearchParams(query || '').toString();
  return '#/' + path + (q ? '?' + q : '');
}
// resultRoute is the address of a task's current result, or of one result
// commit when rid is given.
function resultRoute(id, rid) {
  return '#/task/' + encodeURIComponent(id) + '/result' + (rid ? '/' + encodeURIComponent(rid) : '');
}
// navigate moves to a hash (pushState, so back returns here) or, with
// replace, swaps the current entry; then it renders the page itself.
function navigate(hash, { replace = false } = {}) {
  const url = location.pathname + location.search + hash;
  if (replace) history.replaceState(history.state, '', url);
  else if (location.hash !== hash) history.pushState({ depth: historyDepth() + 1 }, '', url);
  return dispatch();
}
function route(name, render) { routes.set(name, render) }
// A page that holds something it must not keep (an issued credential) names a
// cleanup with r.onLeave(fn); it runs when the next page is shown or the
// session ends.
let leaveFn = null;
function leavePage() {
  const f = leaveFn; leaveFn = null;
  if (f) try { f() } catch (e) { console.error(e) }
}
// dispatch clears the page area, marks the sidebar entry and renders. A name
// without a registered page falls back to the inbox. r.current() tells a slow
// page whether a newer navigation has replaced it.
// markNav highlights the sidebar entry for a page name.
function markNav(entry) {
  for (const a of document.querySelectorAll('#sidebar a[data-route]')) {
    const on = a.dataset.route === entry;
    a.classList.toggle('on', on);
    if (on) a.setAttribute('aria-current', 'page'); else a.removeAttribute('aria-current');
  }
}
async function dispatch() {
  if (!viewer) return;
  // After access changed nothing may be read or shown again until a reload
  // or a new login: every address shows the same panel.
  if (accessDropped) { paintDropped(); return }
  let r = parseRoute(location.hash);
  if (!routes.has(r.name)) r = { name: 'inbox', query: new URLSearchParams() };
  if (history.state?.depth === undefined) history.replaceState({ depth: shownDepth + 1 }, '', location.href);
  shownDepth = history.state.depth;
  const seq = ++dispatchSeq;
  r.current = () => seq === dispatchSeq;
  r.onLeave = fn => { if (r.current()) leaveFn = fn };
  leavePage();
  if (r.name !== 'task' && r.name !== 'result') lastListHash = formatRoute(r.name, r.id, r.query);
  $('content').replaceChildren();
  markNav(r.name === 'project' ? 'projects' : r.name);
  document.body.classList.remove('nav-open');
  dispatching++;
  try { await routes.get(r.name)(r) } catch (e) { notice(e.message) } finally { dispatching-- }
}
