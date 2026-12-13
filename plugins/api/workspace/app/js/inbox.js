// ---------- Inbox (home) ----------
// #/inbox: the work waiting on the viewer, grouped, with a preview of the
// selected task beside it. Everything is derived from the loaded task rows
// (taskCache); the preview reuses the detail page's blocks, so it offers the
// same operations. The selection lives only in memory (inboxSelected), never
// in the address.
let inboxSelected = '';
// inbox is the page on screen: its route, nodes, the row order last drawn,
// the drawn row behind the preview (as JSON, to notice changes), and where a
// row that left during the preview's own write stood.
let inbox = null;
// Below this width the preview is hidden and a row opens the task page.
const inboxNarrow = matchMedia('(max-width: 1099.98px)');

// inboxGroups splits the rows waiting on the viewer (ForMe, the same rows the
// sidebar counts) into 待验收 and 等你处理, newest activity first; empty
// groups are left out. Work waiting on its subtasks is marked 已阻塞 in the lists.
function inboxGroups(rows) {
  const review = [], todo = [];
  for (const x of rows) if (x.ForMe) (x.NextActor === 'reviewer' ? review : todo).push(x);
  const newest = list => list.sort((a, b) => (b.UpdatedAt || '').localeCompare(a.UpdatedAt || ''));
  return [['review', '待验收', review], ['todo', '等你处理', todo]]
    .filter(g => g[2].length).map(([key, label, list]) => ({ key, label, rows: newest(list) }));
}
// inboxSummary: what is asked of me · who handles it · how long ago.
function inboxSummary(x) {
  return [needsPlan(x) ? '等你调整计划' : MINE_LABEL[x.NextActor] || '等你处理', '处理人 ' + (x.Assignee ? personText(x.Assignee) : '未分配'), x.UpdatedAt ? ago(x.UpdatedAt) : null].filter(Boolean).join(' · ');
}

route('inbox', async r => {
  selected = '';
  const rows = h('div', 'ib-list');
  rows.tabIndex = 0; rows.setAttribute('role', 'listbox'); rows.setAttribute('aria-label', '收件箱');
  const pane = h('section', 'ib-pane'); pane.setAttribute('aria-label', '预览');
  const root = h('div', 'ib', rows, pane);
  const only = el('input'); only.type = 'checkbox';
  const label = el('label', ' 只看待验收'); label.prepend(only);
  const page = h('div', null, h('div', 'page-head', el('h2', '收件箱'), label), root);
  only.onchange = () => {
    if (busy || !inbox) { only.checked = !only.checked; return }
    inbox.reviewOnly = only.checked;
    if (inboxSelected && only.checked && inboxMap.get(inboxSelected) !== 'reviewer') dropPreview();
    paintInbox();
    if (!inboxSelected && !inboxNarrow.matches && inbox.order.length) selectRow(inbox.order[0]);
  };
  $('content').append(page);
  inbox = { r, root, list: rows, pane, order: [], shown: '', lostAt: -1, seq: 0 };
  rows.addEventListener('keydown', inboxKey);
  activeList = { root: page, paint: paintInbox }; // render() repaints it when data changes
  if (spaceInfo) paintInbox(); // what is loaded now; list() brings it up to date
  await list();
  if (!r.current()) return;
  if (!inboxSelected && !inboxNarrow.matches && inbox.order.length) selectRow(inbox.order[0]);
});

// paintInbox redraws the groups from the loaded rows. A selected task that left
// them is dropped with a notice, unless the preview's own write removed it:
// then that write's onDone picks the next row.
function paintInbox() {
  const s = inbox;
  if (!s) return;
  const groups = inboxGroups(taskCache).filter(g => !s.reviewOnly || g.key === 'review');
  const order = groups.flatMap(g => g.rows.map(x => x.Task.ID));
  if (inboxSelected && !order.includes(inboxSelected)) {
    if (!s.order.includes(inboxSelected)) dropPreview(); // a selection from an earlier visit
    else if (busy) s.lostAt = s.order.indexOf(inboxSelected);
    else {
      // Still readable: it only left the inbox; otherwise it left the viewer's view.
      const readable = taskCache.some(d => d.Task.ID === inboxSelected);
      dropPreview();
      notice(readable ? '该任务已不在收件箱中' : '该任务已不在你的可见范围内');
    }
  }
  s.order = order;
  s.root.classList.toggle('ib-none', !groups.length);
  if (!groups.length) { s.list.replaceChildren(el('p', s.reviewOnly ? '当前没有待验收的结果' : '暂无需要处理的事项', 'empty')); return }
  const hadFocus = s.list.contains(document.activeElement); // a repaint must not drop the arrow keys
  s.list.replaceChildren(...groups.flatMap(g => [el('div', g.label + ' · ' + g.rows.length, 'ib-group'), ...g.rows.map(inboxRow)]));
  if (hadFocus) s.list.focus({ preventScroll: true });
  markSelected();
  // The selected task changed under the preview: read it again. A write from
  // the preview is settled by its own onDone instead.
  const row = inboxSelected && taskCache.find(d => d.Task.ID === inboxSelected);
  if (row && !busy && !inboxNarrow.matches && JSON.stringify(row) !== s.shown) loadPreview(inboxSelected);
}
function inboxRow(x) {
  const id = x.Task.ID;
  const a = el('a', null, 'ib-row'); a.href = formatRoute('task', id); a.dataset.id = id; a.tabIndex = -1;
  a.setAttribute('role', 'option');
  const project = projects.find(p => p.ID === x.Task.ProjectID);
  a.append(h('div', 'ib-row-top', el('strong', x.Task.Title), freshIDs.has(id) ? el('span', '新', 'pill mine') : null),
    el('div', inboxSummary(x), 'small muted'),
    el('div', project?.Name || '未归属项目', 'small muted ib-project'));
  // Wide: the row is previewed. Narrow, or a modifier click: the link opens the task.
  a.onclick = e => {
    if (e.metaKey || e.ctrlKey || e.shiftKey || e.button || inboxNarrow.matches) return;
    e.preventDefault();
    selectRow(id);
  };
  return a;
}
function markSelected() {
  for (const a of inbox.list.querySelectorAll('.ib-row')) {
    const on = a.dataset.id === inboxSelected;
    a.classList.toggle('on', on); a.setAttribute('aria-selected', String(on));
  }
}
function selectRow(id) {
  inboxSelected = id;
  markSelected();
  const row = inbox.list.querySelector('.ib-row.on');
  row?.scrollIntoView({ block: 'nearest' });
  // A previewed task counts as seen, as opening its page does.
  if (freshIDs.delete(id)) row?.querySelector('.ib-row-top .pill.mine')?.remove();
  if (!inboxNarrow.matches) loadPreview(id);
}
// ↑/↓ move the selection while the list has focus; Enter opens the task page.
function inboxKey(e) {
  if (e.isComposing || e.keyCode === 229 || isEditing() || e.altKey || e.metaKey || e.ctrlKey) return;
  const order = inbox.order, i = order.indexOf(inboxSelected);
  if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
    e.preventDefault();
    if (!order.length) return;
    const j = i < 0 ? 0 : Math.max(0, Math.min(order.length - 1, i + (e.key === 'ArrowDown' ? 1 : -1)));
    if (order[j] !== inboxSelected) selectRow(order[j]);
  } else if (e.key === 'Enter' && inboxSelected) {
    e.preventDefault();
    navigate(formatRoute('task', inboxSelected));
  }
}

// ---------- Preview ----------
// loadPreview draws a task: from a view a write returned, or read afresh. A
// newer selection, another page or a task that can no longer be read wins.
async function loadPreview(id, view) {
  const s = inbox, seq = ++s.seq;
  const row = taskCache.find(d => d.Task.ID === id);
  s.shown = row ? JSON.stringify(row) : '';
  if (s.pane.dataset.id !== id) { s.pane.dataset.id = id; s.pane.replaceChildren(el('p', '正在读取…', 'muted')) }
  let d = view;
  try { if (!d) d = await showTask(id) } catch (e) { if (seq === s.seq) notice(e.message); return }
  if (seq !== s.seq || !s.r.current() || inboxSelected !== id) return;
  if (!d) { dropPreview(); notice('该任务已不在你的可见范围内'); return }
  paintPreview(d);
}
function paintPreview(d) {
  const id = d.Task.ID, ctx = makeContext(d);
  const box = h('div', 'ib-preview', renderCrumb(ctx, { back: false }), renderTitle(ctx));
  const reviewing = inboxMap.get(id) === 'reviewer';
  const actions = () => renderNextBar(box, d, { compact: true, onDone: view => previewDone(id, view) });
  if (!reviewing) actions();
  box.append(sec('当前结果'));
  renderResultCard(box, d);
  box.append(sec('任务要求'));
  renderBasisView(box, d, { editable: false });
  if (reviewing) actions();
  const open = el('a', '打开详情 ↗', 'ib-open'); open.href = formatRoute('task', id);
  box.append(h('div', 'actions', open));
  inbox.pane.replaceChildren(box);
}
// previewDone follows a write from the preview, after the task's row was
// re-read: a task still in the inbox is drawn from the returned view; one that
// left it gives way to the row now at its place (else the one before); a task
// the viewer can no longer read (204) clears the preview.
async function previewDone(id, view) {
  const s = inbox;
  if (!s?.root.isConnected || !s.r.current() || inboxSelected !== id) return;
  const at = s.lostAt; s.lostAt = -1;
  if (!view) { dropPreview(); notice('该任务已不在你的可见范围内'); return }
  if (s.order.includes(id)) { await loadPreview(id, view); return }
  const next = s.order[Math.min(Math.max(at, 0), s.order.length - 1)];
  if (next) selectRow(next); else {
    dropPreview();
    if (s.reviewOnly) s.pane.replaceChildren(el('p', '当前没有待验收的结果', 'muted ib-hint'));
  }
}
function dropPreview() {
  inboxSelected = '';
  if (!inbox) return;
  inbox.seq++; inbox.shown = ''; inbox.lostAt = -1;
  delete inbox.pane.dataset.id;
  inbox.pane.replaceChildren(el('p', '选择左侧的一项查看。', 'muted ib-hint'));
  markSelected();
}
// dropInbox clears the page when access changed: no earlier read stays.
function dropInbox() {
  inboxSelected = '';
  if (inbox?.root.isConnected) inbox.root.replaceChildren(h('div', 'panel empty', '访问权限已变更'));
  if (activeList?.paint === paintInbox) activeList = null;
  inbox = null;
}
// Widening the window brings the preview back for the selected row.
inboxNarrow.addEventListener('change', () => {
  if (!inbox?.root.isConnected || inboxNarrow.matches) return;
  if (inboxSelected) loadPreview(inboxSelected);
  else if (inbox.order.length) selectRow(inbox.order[0]);
});
