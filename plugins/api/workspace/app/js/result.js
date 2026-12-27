// ---------- Result page ----------
// #/task/<ID>/result shows the task's current result on its own page, and
// #/task/<ID>/result/<RID> one result commit, which stays readable after a
// newer result replaces it. The page reads the task view and its files like
// the task page; an older result off the view's timeline page is read through
// GET /tasks/<ID>/results/<RID>. Every read checks access again, so a copied
// address grants nothing.
route('result', async r => {
  selected = ''; detailKeep = null;
  const d = await showTask(r.id);
  if (!r.current()) return;
  if (!d) { await navigate('#/inbox', { replace: true }); notice('该任务不存在或你已无权查看'); return }
  let c = null;
  try { c = await resultCommit(d, r.rid) } catch (e) { if (e.status !== 404) throw e }
  if (!r.current()) return;
  rememberOpened(d.Task.ID, d.Task.Title);
  paintResult(d, c, r.rid);
});

// resultCommit finds the result to show: the current one, one on the view's
// timeline page, or one read page by page from the results endpoint.
async function resultCommit(d, rid) {
  if (!rid || d.ResultCommit?.ID === rid) return d.ResultCommit || null;
  const known = (d.Commits || []).find(c => c.ID === rid && c.Kind === 'result');
  if (known) return known;
  const path = '/tasks/' + encodeURIComponent(d.Task.ID) + '/results/' + encodeURIComponent(rid);
  let body = '', page = { next_cursor: '' }, first = null;
  do {
    page = await api(path + (page.next_cursor ? '?cursor=' + encodeURIComponent(page.next_cursor) : ''));
    first ||= page;
    body += page.text || '';
  } while (page.next_cursor);
  return { ID: rid, Kind: 'result', Body: body, Files: first.files || [], Links: first.links || [] };
}

// resultURL is the full address of one result commit, for sharing.
function resultURL(taskID, rid) {
  return location.origin + location.pathname + resultRoute(taskID, rid);
}

// copyLink puts an address on the clipboard. Where the browser refuses, the
// address is shown selected next to the button, to copy by hand.
async function copyLink(url, actions) {
  try { await navigator.clipboard.writeText(url); notice('已复制结果链接', { ok: true }); return }
  catch {}
  let box = actions.querySelector('input.rs-url');
  if (!box) { box = el('input', null, 'rs-url'); box.readOnly = true; box.setAttribute('aria-label', '结果链接'); actions.append(box) }
  box.value = url; box.focus(); box.select();
  notice('浏览器不允许写入剪贴板，请手动复制链接');
}

function paintResult(d, c, rid) {
  const { w, files, path } = makeContext(d);
  const isCurrent = !!c && d.ResultCommit?.ID === c.ID;
  const back = el('button', '← 返回', 'link'); back.type = 'button'; back.onclick = goBack;
  const task = el('a', '任务：' + d.Task.Title); task.href = formatRoute('task', d.Task.ID);
  const crumb = h('nav', 'dt-crumb', back, el('span', '/', 'muted'), task);
  crumb.setAttribute('aria-label', '位置');
  const page = h('div', 'rs', crumb);
  page.id = 'result-page';
  if (!c) {
    page.append(h('div', 'dt-title', el('h2', d.Task.Title)),
      el('p', rid ? '找不到这个结果：它不属于该任务，或不是一条结果记录。' : '还没有提交结果。处理人明确提交后会显示在这里。', 'muted'));
    $('content').replaceChildren(page);
    return;
  }
  let state;
  if (!isCurrent) state = el('span', '历史结果（已被替换）', 'pill');
  else if (w.Review) state = el('span', OUTCOME_LABEL[w.Review.Outcome] || w.Review.Outcome, 'pill' + (w.Review.Outcome === 'approved' ? ' done' : w.Review.Outcome === 'pending' ? ' review' : ''));
  else state = el('span', '当前结果 · 无需验收', 'pill');
  const actions = h('div', 'actions rs-actions');
  actions.append(button('复制链接', () => copyLink(resultURL(d.Task.ID, c.ID), actions)));
  if (!isCurrent && d.ResultCommit) { const a = el('a', '查看当前结果'); a.href = resultRoute(d.Task.ID, d.ResultCommit.ID); actions.append(a) }
  page.append(
    h('div', 'dt-title', el('h2', d.Task.Title), state),
    h('div', 'rs-meta muted small', c.Author ? el('span', who(c.Author) + ' · ' + time(c.CreatedAt)) : null, actions),
    h('article', 'rs-body', c.Body ? markdown(c.Body) : el('p', '（结果只有附件或链接）', 'muted')),
    attachmentsView(c, files, path),
    isCurrent && w.Review?.Reviewer ? el('p', '验收人：' + who(w.Review.Reviewer), 'muted small') : null,
    isCurrent && w.Review?.Reason ? el('p', '验收意见：' + w.Review.Reason, 'dt-reason') : null);
  $('content').replaceChildren(page);
}
