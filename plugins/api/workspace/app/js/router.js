// ---------- Hash routes ----------
// Addresses are plain hashes (#/inbox, #/task/<ID>, #/tasks?status=…); the
// server serves one page and knows nothing about them.
const ROUTE_NAMES = new Set(['inbox', 'owned', 'assigned', 'goals', 'projects', 'tasks', 'skills', 'settings', 'members']);
const routes = new Map();
let lastListHash = '#/inbox'; // where "back to the list" goes from a task
let dispatchSeq = 0;

function parseRoute(hash) {
  const raw = String(hash || '').replace(/^#\/?/, '');
  const cut = raw.indexOf('?');
  const path = cut < 0 ? raw : raw.slice(0, cut);
  const query = new URLSearchParams(cut < 0 ? '' : raw.slice(cut + 1));
  const [name, id] = path.split('/').filter(Boolean).map(part => { try { return decodeURIComponent(part) } catch { return part } });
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
// navigate moves to a hash (pushState, so back returns here) or, with
// replace, swaps the current entry; then it renders the page itself.
function navigate(hash, { replace = false } = {}) {
  const url = location.pathname + location.search + hash;
  if (replace) history.replaceState(null, '', url);
  else if (location.hash !== hash) history.pushState(null, '', url);
  return dispatch();
}
function route(name, render) { routes.set(name, render) }
// dispatch clears the page area, marks the sidebar entry and renders. A name
// without a registered page falls back to the inbox. r.current() tells a slow
// page whether a newer navigation has replaced it.
async function dispatch() {
  if (!viewer) return;
  let r = parseRoute(location.hash);
  if (!routes.has(r.name)) r = { name: 'inbox', query: new URLSearchParams() };
  const seq = ++dispatchSeq;
  r.current = () => seq === dispatchSeq;
  if (r.name !== 'task') lastListHash = formatRoute(r.name, r.id, r.query);
  $('content').replaceChildren();
  const entry = r.name === 'project' ? 'projects' : r.name;
  for (const a of document.querySelectorAll('#sidebar a[data-route]')) {
    const on = a.dataset.route === entry;
    a.classList.toggle('on', on);
    if (on) a.setAttribute('aria-current', 'page'); else a.removeAttribute('aria-current');
  }
  document.body.classList.remove('nav-open');
  try { await routes.get(r.name)(r) } catch (e) { notice(e.message) }
}
