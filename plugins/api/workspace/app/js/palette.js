// ---------- Command palette (⌘K) ----------
// #palette is a floating layer over any page: a search box, task matches from
// GET /tasks?q= (the server's own search), project matches from the loaded
// project list, and two fixed entries. Empty input lists the tasks opened
// recently in this tab (memory only). While it is showing, isEditing() is true.
const OPENED_MAX = 8, PALETTE_WORDS = 8, PALETTE_DELAY = 200;
const opened = []; // newest first: { id, title }
let palette = null; // { root, input, list, items, at, seq, timer, from, fresh }

function rememberOpened(id, title) {
  const i = opened.findIndex(o => o.id === id);
  if (i >= 0) opened.splice(i, 1);
  opened.unshift({ id, title });
  opened.length = Math.min(opened.length, OPENED_MAX);
}

// marked renders text with the query's words highlighted.
function marked(text, query) {
  const words = [...new Set(query.split(/\s+/).filter(Boolean))].sort((a, b) => b.length - a.length);
  const out = document.createDocumentFragment();
  if (!words.length) { out.append(text); return out }
  const re = new RegExp(words.map(w => w.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')).join('|'), 'gi');
  let last = 0, m;
  while ((m = re.exec(text))) {
    if (m.index > last) out.append(text.slice(last, m.index));
    out.append(el('mark', m[0]));
    last = m.index + m[0].length;
  }
  if (last < text.length) out.append(text.slice(last));
  return out;
}

function buildPalette() {
  const input = el('input');
  input.type = 'text'; input.placeholder = '搜索任务和项目…'; input.autocomplete = 'off';
  input.setAttribute('aria-label', '搜索任务和项目'); input.setAttribute('role', 'combobox');
  input.setAttribute('aria-controls', 'palette-list'); input.setAttribute('aria-expanded', 'true');
  const list = h('div', 'pal-list'); list.id = 'palette-list'; list.setAttribute('role', 'listbox');
  const box = h('div', 'pal-box', input, list);
  box.setAttribute('role', 'dialog'); box.setAttribute('aria-modal', 'true'); box.setAttribute('aria-label', '搜索');
  const root = h('div', null, box);
  root.id = 'palette'; root.hidden = true;
  root.addEventListener('mousedown', e => { if (e.target === root) closePalette() });
  input.addEventListener('input', schedulePalette);
  input.addEventListener('keydown', paletteKey);
  document.body.append(root);
  return { root, input, list, items: [], at: 0, seq: 0, timer: 0, from: null, fresh: true };
}

function openPalette() {
  if (document.querySelector('dialog[open]') || !viewer) return;
  palette ||= buildPalette();
  if (!palette.root.hidden) { palette.input.focus(); return }
  palette.from = document.activeElement;
  palette.root.hidden = false;
  palette.input.value = '';
  schedulePalette();
  palette.input.focus();
}
function closePalette() {
  if (!palette || palette.root.hidden) return;
  clearTimeout(palette.timer); palette.seq++;
  palette.root.hidden = true;
  if (palette.from?.isConnected) palette.from.focus();
  palette.from = null;
}

// forgetPalette closes the palette and drops what it remembers, so nothing
// read before a logout or an access change is offered again.
function forgetPalette() {
  closePalette(); opened.length = 0; palette?.list.replaceChildren();
}

// schedulePalette runs on every input: it invalidates answers still in flight
// (seq) and, after a pause, searches for the text as it is then.
function schedulePalette() {
  const p = palette;
  clearTimeout(p.timer);
  const seq = ++p.seq;
  p.at = 0;
  const query = p.input.value.trim();
  if (!query) { paintPalette(query, [], [], null); return }
  p.fresh = false; // what is drawn belongs to an older input
  p.timer = setTimeout(() => searchPalette(seq, query), PALETTE_DELAY);
}

async function searchPalette(seq, query) {
  const p = palette;
  const words = query.split(/\s+/).filter(Boolean);
  const wanted = words.map(w => w.toLowerCase());
  const projs = projects.filter(x => wanted.every(w => x.Name.toLowerCase().includes(w))).slice(0, 5);
  let tasks = [], failed = null;
  try { tasks = await api('/tasks?limit=8&q=' + encodeURIComponent(words.slice(0, PALETTE_WORDS).join(' '))) }
  catch (x) { failed = x.message }
  if (seq !== p.seq || p.root.hidden) return; // a newer input or a closed palette: drop it
  paintPalette(query, tasks, projs, failed);
}

// paintPalette rebuilds the result list: task rows, project rows, then the two
// fixed entries; p.items holds them in the order the arrow keys walk.
function paintPalette(query, tasks, projs, failed) {
  const p = palette;
  const items = [];
  const group = label => p.list.append(h('div', 'pal-group', label));
  const row = (item, ...children) => {
    const n = h('div', 'pal-item' + (item.kind === 'action' ? ' action' : ''), ...children);
    n.setAttribute('role', 'option'); n.id = 'pal-' + items.length;
    const i = items.length;
    n.addEventListener('mousemove', () => { if (p.at !== i) { p.at = i; markPalette() } });
    n.addEventListener('mousedown', e => e.preventDefault()); // keep the input focused
    n.addEventListener('click', () => runPalette(item));
    item.node = n; items.push(item); p.list.append(n);
  };
  const taskRow = (id, title) => {
    const short = el('span', id.slice(0, 8), 'pal-id'); short.title = id;
    row({ kind: 'task', run: () => openTask(id) }, short, h('span', 'pal-title', marked(title || '(无标题)', query)));
  };
  p.list.replaceChildren();
  if (!query) {
    if (opened.length) group('最近打开');
    for (const o of opened) taskRow(o.id, o.title);
  } else {
    if (failed) p.list.append(h('div', 'pal-empty', '搜索失败：' + failed));
    if (tasks.length) group('任务');
    for (const x of tasks) taskRow(x.Task.ID, x.Task.Title);
    if (projs.length) group('项目');
    for (const x of projs) row({ kind: 'project', run: () => navigate(formatRoute('project', x.ID)) },
      h('span', 'pal-title', marked(x.Name, query)), x.Archived ? el('span', '已归档', 'pal-tag') : null);
    if (!failed && !tasks.length && !projs.length) p.list.append(h('div', 'pal-empty', '没有匹配的任务或项目'));
  }
  group('操作');
  row({ kind: 'action', run: () => navigate(formatRoute('tasks', '', query ? { q: query } : null)) },
    h('span', 'pal-title', query ? '在全部任务中查看全部结果' : '在全部任务中查看'));
  row({ kind: 'action', run: () => openCreateTask() }, h('span', 'pal-title', '新建任务'));
  p.items = items; p.fresh = true;
  p.at = Math.min(p.at, items.length - 1);
  markPalette();
}

function markPalette() {
  const p = palette;
  p.items.forEach((it, i) => it.node.setAttribute('aria-selected', String(i === p.at)));
  const cur = p.items[p.at]?.node;
  if (cur) { p.input.setAttribute('aria-activedescendant', cur.id); cur.scrollIntoView({ block: 'nearest' }) }
}

function runPalette(item) { closePalette(); handle(() => item.run())() }

function paletteKey(e) {
  if (e.isComposing || e.keyCode === 229) return; // committing pinyin is not a command (229: Safari)
  const p = palette, n = p.items.length;
  if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
    e.preventDefault();
    if (n) { p.at = (p.at + (e.key === 'ArrowDown' ? 1 : n - 1)) % n; markPalette() }
  } else if (e.key === 'Enter') {
    e.preventDefault();
    if (!p.fresh) return; // never open a row that belongs to an older input
    const it = p.items[p.at];
    if (it) runPalette(it);
  }
}

document.addEventListener('keydown', e => {
  if ((e.metaKey || e.ctrlKey) && !e.altKey && !e.shiftKey && e.key.toLowerCase() === 'k') {
    e.preventDefault();
    openPalette();
  } else if (e.key === 'Escape' && palette && !palette.root.hidden) {
    e.preventDefault();
    closePalette();
  }
});
document.getElementById('search-trigger').addEventListener('click', openPalette);
