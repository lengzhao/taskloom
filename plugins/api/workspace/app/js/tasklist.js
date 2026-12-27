// ---------- Task list component and its pages ----------
// One component serves 全部任务, 我参与的 and a project's tasks. Filters live
// in the address (#/tasks?project=…&status=…), so a reload or a shared link
// shows the same list; 我负责的, 我处理的 and 我的 Agent are links to filters
// (owner=me, assignee=me, assignee=agents). A preset (joined, project) is a
// fixed part of the page and never appears in the address.
const LIST_STATUSES = [['', '全部'], ['unassigned', '待分配'], ['handling', '处理中'], ['blocked', '已阻塞'], ['accepting', '验收中'], ['completed', '已完成'], ['cancelled', '已取消']];
const LIST_LEVELS = [['', '全部层级'], ['top', '顶层任务'], ['sub', '子任务']];
const ATTENTION = [['', '全部'], ['claim', 'Agent 待认领'], ['returned', '进行中且至少两份结果被退回'], ['quiet', '进行中且 7 天无时间线更新']];
const LIST_KEYS = ['q', 'project', 'status', 'tag', 'owner', 'assignee', 'level', 'attention', 'layout'];
// The list on screen, repainted by render() when data changes.
let activeList = null;
function repaintTaskList() {
  if (!activeList) return;
  if (activeList.root.isConnected) activeList.paint(); else activeList = null;
}

const isAgent = s => !!s && (people || []).some(m => m.Subject === s && m.Kind === 'agent');
const personText = s => s ? (isAgent(s) ? '🤖 ' : '') + who(s) : '—';
// "blocked" is a mark on active work waiting for subtasks, not a state of its own.
const statusMatches = (d, status) => !status || (status === 'blocked'
  ? !!d.Position.WaitingOnSubtasks
  : stateOf(d.Position, overview.get(d.Task.ID)?.Assignee).key === status);

function readListFilters() {
  const q = parseRoute(location.hash).query, f = {};
  for (const k of LIST_KEYS) f[k] = q.get(k) || '';
  if (!ATTENTION.some(([v]) => v === f.attention)) f.attention = '';
  if (!LIST_STATUSES.some(([v]) => v === f.status)) f.status = '';
  // Goals used to be a level; an old link asking for it now filters by the goal tag.
  if (f.level === 'goal') { f.level = ''; f.tag = f.tag || GOAL_TAG }
  if (!LIST_LEVELS.some(([v]) => v === f.level)) f.level = '';
  f.layout = f.layout === 'board' ? 'board' : 'list';
  return f;
}
// The address is rewritten in place: the page is already showing this state,
// so no navigation (and no re-render that would drop the typing focus).
function writeListFilters(f) {
  const cur = parseRoute(location.hash), q = new URLSearchParams();
  for (const k of LIST_KEYS) if (f[k] && !(k === 'layout' && f[k] === 'list')) q.set(k, f[k]);
  const hash = formatRoute(cur.name, cur.id, q);
  history.replaceState(history.state, '', location.pathname + location.search + hash);
  lastListHash = hash;
  markNav();
}

function listMatches(d, f, preset, kids, search) {
  const o = overview.get(d.Task.ID) || {}, me = v => v === 'me' ? viewer.Subject : v;
  if (preset.project && d.Task.ProjectID !== preset.project) return false;
  // Joined: tasks the viewer only takes part in; their own work has its own pages.
  if (preset.joined && !(o.Joined && d.Task.Owner !== viewer.Subject && o.Assignee !== viewer.Subject)) return false;
  if (f.project && !preset.project && (f.project === 'none' ? d.Task.ProjectID : d.Task.ProjectID !== f.project)) return false;
  if (f.owner && d.Task.Owner !== me(f.owner)) return false;
  if (f.assignee && !assigneeMatches(o.Assignee || '', f.assignee)) return false;
  if (f.tag && !(d.Task.Tags || []).includes(f.tag)) return false;
  if (f.attention === 'claim' && !(o.NeedsClaim && isAgent(o.Assignee))) return false;
  if (f.attention === 'returned' && !(o.RejectedResults >= 2)) return false;
  if (f.attention === 'quiet' && !(d.Position.Status === 'active' && Date.now() - Date.parse(o.UpdatedAt) >= 7 * 86400000)) return false;
  if (f.level && levelOf(d) !== f.level) return false;
  return !search || [d.Task.Title, d.Task.Goal, d.Task.ID].some(x => (x || '').toLowerCase().includes(search));
}

// The assignee filter takes a subject, me, none (unassigned) or agents: any
// of the viewer's own Agents (from the member directory).
function assigneeMatches(a, v) {
  if (v === 'none') return !a;
  if (v === 'agents') return !!a && myAgents().some(m => m.Subject === a);
  return a === (v === 'me' ? viewer.Subject : v);
}
const assigneeText = v => v === 'me' ? '我' : v === 'none' ? '未分配' : v === 'agents' ? '我的 Agent' : who(v);

function agentSetupLink() { const a = el('a', '去凭证与 Agent 新建'); a.href = formatRoute('agent-setup'); return a }

function renderTaskList(container, { preset = {}, hideProject = false, head = null, signal = undefined } = {}) {
  const f = readListFilters();
  if (parseRoute(location.hash).query.get('level') === 'goal') writeListFilters(f);
  const root = h('div', 'tl');
  const headSlot = h('div', 'tl-head');
  const search = el('input'); search.type = 'search'; search.value = f.q;
  search.setAttribute('aria-label', '搜索任务'); search.placeholder = '搜索标题、期望结果或任务编号';
  const project = el('select'); project.setAttribute('aria-label', '筛选项目'); project.hidden = hideProject;
  const moreWrap = h('div', 'tl-more'), more = el('button', '更多筛选'); more.type = 'button';
  more.setAttribute('aria-haspopup', 'dialog'); more.setAttribute('aria-expanded', 'false');
  moreWrap.append(more);
  const layoutBtns = [['list', '列表'], ['board', '看板']].map(([v, t]) => {
    const b = el('button', t); b.type = 'button';
    b.onclick = () => { f.layout = v; writeListFilters(f); paint() };
    return [v, b];
  });
  const layout = h('div', 'seg'); layout.setAttribute('role', 'group'); layout.setAttribute('aria-label', '任务视图');
  layout.append(...layoutBtns.map(x => x[1]));
  const create = el('button', '+ 新建任务', 'primary'); create.type = 'button';
  create.onclick = handle(() => openCreateTask({ projectID: preset.project || '' }));
  const bar = h('div', 'tl-bar', search, project, moreWrap, layout, create);
  const statusBar = h('div', 'seg tl-status'); statusBar.setAttribute('role', 'group'); statusBar.setAttribute('aria-label', '按状态筛选');
  const statusBtns = LIST_STATUSES.map(([v, t]) => {
    const b = el('button'); b.type = 'button'; b.dataset.status = v; b.dataset.text = t;
    b.onclick = () => { f.status = v; writeListFilters(f); paint() };
    return b;
  });
  statusBar.append(...statusBtns);
  const chips = h('div', 'tl-chips'), results = h('div', 'tl-results');
  root.append(headSlot, bar, statusBar, chips, results);
  container.append(root);

  search.oninput = () => { f.q = search.value.trim(); writeListFilters(f); paint() };
  project.onchange = () => { f.project = project.value; writeListFilters(f); paint() };
  const set = (k, v) => { f[k] = v; writeListFilters(f); paint() };

  // The extra filters live in a popover, filled from the loaded tasks when it opens.
  let pop = null;
  const closePop = () => { pop?.remove(); pop = null; more.setAttribute('aria-expanded', 'false') };
  const peopleOptions = (all, mine, subjects, extra = []) => [['', all], ['me', mine], ...extra, ...[...subjects].filter(n => n && n !== viewer.Subject).sort().map(n => [n, who(n)])];
  function popField(label, ariaLabel, key, options) {
    const sel = el('select'); sel.setAttribute('aria-label', ariaLabel);
    if (f[key] && !options.some(([v]) => v === f[key])) options = [...options, [f[key], who(f[key]) || f[key]]];
    for (const [v, t] of options) { const o = el('option', t); o.value = v; sel.append(o) }
    sel.value = f[key];
    sel.onchange = () => set(key, sel.value);
    return field(label, sel);
  }
  function openPop() {
    pop = h('div', 'tl-pop');
    pop.setAttribute('role', 'dialog'); pop.setAttribute('aria-label', '更多筛选');
    if (tags.length) pop.append(popField('标签', '筛选标签', 'tag', [['', '全部标签'], ...tags.map(t => [t.ID, tagLabel(t) + (t.Archived ? '（已归档）' : '')])]));
    pop.append(popField('负责人', '筛选负责人', 'owner', peopleOptions('全部负责人', '我负责的', new Set(taskCache.map(d => d.Task.Owner)))));
    const agents = myAgents().length || f.assignee === 'agents' ? [['agents', '我的 Agent 处理的']] : [];
    pop.append(popField('处理人', '筛选处理人', 'assignee', peopleOptions('全部处理人', '我处理的', new Set([...overview.values()].map(o => o.Assignee)), [...agents, ['none', '未分配']])));
    pop.append(popField('需要关注', '筛选需要关注的任务', 'attention', ATTENTION));
    pop.append(popField('层级', '筛选层级', 'level', LIST_LEVELS));
    moreWrap.append(pop); more.setAttribute('aria-expanded', 'true');
    // Keep the popover on screen when the button sits near the right edge.
    if (pop.getBoundingClientRect().right > document.documentElement.clientWidth - 8) { pop.style.left = 'auto'; pop.style.right = '0' }
  }
  more.onclick = () => pop ? closePop() : openPop();
  // The document-level listeners end with the page (signal, aborted on route leave).
  document.addEventListener('click', e => { if (pop && !moreWrap.contains(e.target)) closePop() }, { signal });
  document.addEventListener('keydown', e => { if (e.key === 'Escape' && pop) { closePop(); more.focus() } }, { signal });

  function chipOf(key, text) {
    const b = el('button', text + ' ✕', 'tl-chip'); b.type = 'button'; b.setAttribute('aria-label', '清除筛选：' + text);
    b.onclick = () => set(key, '');
    return b;
  }
  const levelText = Object.fromEntries(LIST_LEVELS);

  function paint() {
    if (inboxOnly) { results.replaceChildren(el('p', '正在读取任务…', 'muted')); return }
    if (preset.project && !projects.some(p => p.ID === preset.project)) {
      navigate(formatRoute('projects'), { replace: true }); // clears the notice before its first wait
      notice('该项目不存在或你已无权查看');
      return;
    }
    headSlot.replaceChildren(...(head ? [].concat(head() || []) : []));
    if (document.activeElement !== project) { projectOptions(project, true); project.value = f.project }
    create.hidden = !!projects.find(p => p.ID === preset.project)?.Archived;
    for (const [v, b] of layoutBtns) { b.classList.toggle('on', f.layout === v); b.setAttribute('aria-pressed', String(f.layout === v)) }
    const kids = childrenIndex(), term = f.q.toLowerCase();
    // Status counts follow every other active filter, but not the status itself.
    const base = taskCache.filter(d => listMatches(d, f, preset, kids, term));
    for (const b of statusBtns) {
      const v = b.dataset.status;
      b.textContent = b.dataset.text + ' ' + base.filter(d => statusMatches(d, v)).length;
      b.classList.toggle('on', f.status === v); b.setAttribute('aria-pressed', String(f.status === v));
    }
    const shown = base.filter(d => statusMatches(d, f.status));
    const tag = tagByID(f.tag);
    chips.replaceChildren(...[
      f.tag ? chipOf('tag', '标签：' + (tag ? tagLabel(tag) : f.tag)) : null,
      f.owner ? chipOf('owner', '负责人：' + (f.owner === 'me' ? '我' : who(f.owner))) : null,
      f.assignee ? chipOf('assignee', '处理人：' + assigneeText(f.assignee)) : null,
      f.attention ? chipOf('attention', Object.fromEntries(ATTENTION)[f.attention]) : null,
      f.level ? chipOf('level', '层级：' + levelText[f.level]) : null,
    ].filter(Boolean));
    results.replaceChildren(shown.length ? (f.layout === 'board' ? boardOf(shown, kids) : tableOf(shown, kids))
      : f.assignee === 'agents' && !myAgents().length ? h('p', 'empty', '你名下还没有 Agent。', agentSetupLink())
      : el('p', taskCache.some(d => listMatches(d, {}, preset, kids, '')) ? '没有符合条件的任务' : '还没有任务', 'empty'));
  }
  activeList = { root, paint };
  paint();
}

const updatedOf = d => overview.get(d.Task.ID)?.UpdatedAt || '';
const byUpdated = rows => [...rows].sort((a, b) => updatedOf(b).localeCompare(updatedOf(a)));
// A row or card opens the task; the title is a real link, so a modifier click
// still opens a new tab.
function openRow(node, id) {
  node.onclick = e => {
    if (e.metaKey || e.ctrlKey || e.shiftKey) return;
    e.preventDefault();
    navigate(formatRoute('task', id));
  };
}
// titleCell is the task's name, number and marks (目标, 等你：role,
// 新), shared by the table and the board.
// idTag shows the first 8 characters of a task number; the full one is the tooltip.
function idTag(id) { const s = el('span', id.slice(0, 8), 'tl-id'); s.title = id; return s }
function titleCell(d, titles, kids) {
  const id = d.Task.ID, o = overview.get(id) || {};
  const a = el('a', d.Task.Title, 'title'); a.href = formatRoute('task', id);
  const sub = h('div', 'tl-sub', idTag(id),
    isGoal(d) ? el('span', '目标', 'pill goal') : null,
    inboxMap.has(id) ? el('span', '等你：' + ACTOR_LABEL[inboxMap.get(id)], 'pill mine') : null,
    o.NeedsClaim && isAgent(o.Assignee) ? el('span', 'Agent 待认领', 'pill blocked') : null,
    o.RejectedResults >= 2 ? el('span', o.RejectedResults + ' 份结果被退回', 'pill blocked') : null,
    freshIDs.has(id) ? el('span', '新', 'pill mine') : null,
    titles.has(o.ParentID) ? el('span', '属于「' + titles.get(o.ParentID) + '」', 'small muted') : null,
    ...tagPills(d.Task.Tags));
  return [a, sub];
}
function waitPill(wait) {
  const badge = el('span', '等待中', 'pill blocked');
  badge.title = wait.Reason;
  return badge;
}
function tableOf(rows, kids) {
  const titles = new Map(taskCache.map(x => [x.Task.ID, x.Task.Title]));
  const tbody = el('tbody');
  for (const d of byUpdated(rows)) {
    const o = overview.get(d.Task.ID) || {}, tr = el('tr');
    const first = el('td'); first.append(...titleCell(d, titles, kids));
    const state = el('td'); state.append(d.Wait ? waitPill(d.Wait) : pill(stateOf(d.Position, o.Assignee)), ...(d.Position.WaitingOnSubtasks ? [' ', el('span', '阻塞：等待子任务', 'pill blocked')] : []));
    tr.append(first, state, el('td', personText(o.Assignee)), el('td', personText(d.Task.Owner)), el('td', o.UpdatedAt ? ago(o.UpdatedAt) : '', 'muted'));
    openRow(tr, d.Task.ID);
    tbody.append(tr);
  }
  const thead = el('thead'), hr = el('tr');
  for (const t of ['任务', '状态', '处理人', '负责人', '更新']) hr.append(el('th', t));
  thead.append(hr);
  const table = el('table', undefined, 'tl-table'); table.append(thead, tbody);
  return h('div', 'tl-scroll', table);
}
function boardOf(rows, kids) {
  const titles = new Map(taskCache.map(x => [x.Task.ID, x.Task.Title]));
  const lanes = new Map(STATES.map(([key, text]) => [key, h('section', 'tl-lane', el('h3', text))]));
  for (const d of byUpdated(rows)) {
    const o = overview.get(d.Task.ID) || {}, card = h('div', 'tl-card');
    card.append(...titleCell(d, titles, kids), h('div', 'tl-sub', d.Wait ? waitPill(d.Wait) : d.Position.WaitingOnSubtasks ? el('span', '阻塞：等待子任务', 'pill blocked') : null, el('span', personText(o.Assignee), 'small'), o.UpdatedAt ? el('span', ago(o.UpdatedAt), 'small muted') : null));
    openRow(card, d.Task.ID);
    lanes.get(stateOf(d.Position, o.Assignee).key).append(card);
  }
  const board = h('div', 'tl-board');
  for (const lane of lanes.values()) if (lane.children.length > 1) board.append(lane);
  return board;
}

// ---------- New task ----------
// A dialog shared by the list pages, the palette and the subtask entry. The
// goal is required: a task states what it should achieve from the start.
async function openCreateTask({ projectID = '', parentID = '', goal: asGoal = false } = {}) {
  const members = await directory();
  const title = el('input'); title.name = 'Title'; title.required = true; title.maxLength = 200;
  // A subtask starts in its parent's project, kept selectable even when archived.
  const project = el('select'); project.name = 'ProjectID'; project.required = true; projectOptions(project, false, parentID ? projectID : '');
  project.value = projectID; if (project.value !== projectID) project.value = '';
  const goal = textarea('Goal', true, '要达成什么');
  const criteria = textarea('Criteria', false, '怎样算完成；不填则由验收人判断');
  const acceptance = el('select'); acceptance.name = 'Acceptance'; acceptanceOptions(acceptance);
  const assignee = el('select'); assignee.name = 'Assignee'; assigneeOptions(assignee, members);
  const picker = tagPicker();
  const status = el('p', '', 'form-error'); status.setAttribute('role', 'alert');
  // Goals make the final review explicit even when the deployment defaults to none.
  // The tag itself never changes the acceptance contract of an existing task.
  if (asGoal) acceptance.value = 'manual';
  const projectField = h('div', null, field('所属项目（必选）', project),
    button('+ 新建项目', () => openProject(null, id => {
      projectOptions(project, false, parentID ? projectID : '');
      project.value = id;
    }), 'link'));
  const criteriaField = field('验收标准（可选）', criteria);
  const acceptanceField = field('验收方式', acceptance);
  const handler = field(asGoal ? '交给谁推进（可选）' : '处理人（可选）', searchable(assignee));
  const submit = el('button', parentID ? '创建子任务' : asGoal ? '创建目标' : '创建', 'primary');
  const hint = el('p', '', 'muted small');
  if (asGoal) {
    const explain = () => {
      const agent = members.some(m => m.Subject === assignee.value && m.Kind === 'agent');
      submit.textContent = agent ? '创建并交给 Agent' : '创建目标';
      hint.textContent = acceptance.value === 'manual'
        ? assignee.value === viewer.Subject ? '你是负责人，自己提交结果时无需再次验收。'
          : '负责人可自行验收最终结果或转交给自己的 Agent。Agent 可自行拆分、委派并汇总子任务。'
        : acceptance.value === 'none' ? '提交有效结果后无需负责人验收。' : '验收方式按部署默认值确定，创建后无法修改。';
    };
    assignee.onchange = acceptance.onchange = explain;
    explain();
  }
  const more = h('details', 'form-more', el('summary', '更多'),
    asGoal ? null : criteriaField, asGoal ? null : acceptanceField,
    h('div', null, el('span', '标签（可选）', 'small'), picker.node));
  const form = h('form', null, field('标题', title), field('期望结果', goal),
    asGoal && criteriaField, handler, projectField,
    asGoal && acceptanceField, asGoal && hint, more, status, h('div', 'actions', submit));
  const dlg = openDialog(parentID ? '新建子任务' : asGoal ? '新建目标' : '新建任务', form);
  dlg.node.classList.add('wide');
  form.onsubmit = handle(async () => {
    status.textContent = '';
    try {
      const v = formdata(form);
      checkCreate(v, goal);
      const body = { ...v, Tags: asGoal ? [...picker.value(), GOAL_TAG] : picker.value() };
      if (parentID) Object.assign(body, { ParentID: parentID });
      const d = await api('/tasks', 'POST', body);
      dlg.close();
      // A subtask placed under the open task changes that task too: it is
      // listed there and the parent stays on screen.
      await refresh(parentID ? [d.Task.ID, parentID] : [d.Task.ID]);
      if (parentID) { if (selected === parentID) await show(); else repaintTaskList(); return }
      // A goal stays on the goals page, where it now shows.
      if (asGoal && parseRoute(location.hash).name === 'goals') { repaintTaskList(); return }
      await navigate(formatRoute('task', d.Task.ID));
    } catch (x) {
      if (!dlg.node.open) throw x;
      status.textContent = x.message;
    }
  });
  title.focus();
}

// ---------- Pages ----------
// The list paints from what is loaded at once; list() then brings it up to
// date and render() repaints, so a slow read never blocks the page.
function listPage(name, options) {
  route(name, async r => {
    selected = '';
    const box = h('div'), stop = new AbortController();
    r.onLeave(() => stop.abort());
    $('content').append(box);
    renderTaskList(box, { ...options(r), signal: stop.signal });
    await list();
  });
}
const heading = text => () => h('div', 'page-head', el('h2', text));
// 全部任务 takes the name of a lit filter link (我负责的 …) while its filter holds.
listPage('tasks', () => ({ head: () => { const n = navEntry(); return heading(n?.dataset.query ? n.textContent : '全部任务')() } }));
listPage('joined', () => ({ preset: { joined: true }, head: heading('我参与的') }));
listPage('project', r => ({ preset: { project: r.id }, hideProject: true, head: () => projectHead(r.id) }));

function projectHead(id) {
  const p = projects.find(p => p.ID === id);
  if (!p) return null;
  const actions = h('div', 'actions');
  actions.style.marginTop = '0';
  if (viewer.CanAdmin || p.Owner === viewer.Subject) {
    actions.append(button('编辑项目', () => openProject(p)),
      button(p.Archived ? '恢复项目' : '归档项目', () => confirmThen(p.Archived ? '恢复后可以向项目添加任务。继续？' : '归档后不能新增或移入任务，已有任务及历史保留。继续？',
        async () => { await api('/projects/' + p.ID, 'PATCH', { Name: p.Name, Description: p.Description, Owner: p.Owner, Members: p.Members || [], Archived: !p.Archived, ExpectedVersion: p.Version }); await list() })));
  }
  return h('div', null,
    h('div', null, button('← 所有项目', () => navigate(formatRoute('projects')), 'link')),
    h('div', 'page-head', el('h2', p.Name + (p.Archived ? ' · 已归档' : '')), actions),
    el('p', p.Description || '尚未填写项目说明', 'muted'),
    el('p', '负责人 ' + who(p.Owner) + ' · ' + memberText(p) + ' · ' + counts(p.ID), 'small'),
    p.Archived ? el('p', '项目已归档，已有任务仍可处理。', 'muted') : null);
}

// ---------- Shared helpers: selectors, hierarchy, tags, creation choices ----------
function projectOptions(select,filter=false,current=''){
 select.replaceChildren();
 if(filter){const o=el('option','全部项目');o.value='';select.append(o)}
 const none=el('option',filter?'未归属项目':'请选择项目');none.value=filter?'none':'';select.append(none);
 for(const p of projects.filter(p=>filter||!p.Archived||p.ID===current)){const o=el('option',p.Name+(p.Archived?'（已归档）':''));o.value=p.ID;select.append(o)}
}
// ---------- Hierarchy and tags ----------
// Levels are derived from parent links, never stored: a subtask has a parent
// (readable or not). A goal is not a level: it is a task carrying the
// built-in goal tag, which its owner sets.
const parentOf=id=>overview.get(id)?.ParentID||'';
function childrenIndex(){const m=new Map();for(const d of taskCache){const p=parentOf(d.Task.ID);if(p){if(!m.has(p))m.set(p,[]);m.get(p).push(d)}}return m}
function levelOf(d){return parentOf(d.Task.ID)?'sub':'top'}
const GOAL_TAG='goal';
const isGoal=d=>(d.Task.Tags||[]).includes(GOAL_TAG);
// plainTags is the vocabulary people pick from; the built-in goal tag has its own controls.
const plainTags=()=>tags.filter(t=>!t.BuiltIn);
const tagLabel=t=>(t.BuiltIn?'':'#')+t.Name;
function subtree(id,kids){const out=[],stack=[...(kids.get(id)||[])];while(stack.length){const d=stack.pop();out.push(d);stack.push(...(kids.get(d.Task.ID)||[]))}return out}
const tagByID=id=>tags.find(t=>t.ID===id);
function tagPills(ids){return (ids||[]).map(id=>{const t=tagByID(id);return t&&!t.BuiltIn?el('span','#'+t.Name,'pill tag'):null})}
// tagPicker offers active tags, plus archived ones already chosen so they can be kept or removed.
function tagPicker(chosen=[]){
 const set=new Set(chosen),box=h('div','tag-picker');
 for(const t of plainTags().filter(t=>!t.Archived||set.has(t.ID))){const c=el('input');c.type='checkbox';c.value=t.ID;c.checked=set.has(t.ID);c.style.width='auto';const l=el('label');l.title=t.Description||'';l.append(c,document.createTextNode('#'+t.Name+(t.Archived?'（已归档）':'')));box.append(l)}
 if(!box.children.length)box.append(el('span','空间还没有标签，'+(viewer.CanAdmin?'可在「空间设置」中导入推荐标签或自行添加。':'请联系管理员在「空间设置」中导入推荐标签。'),'muted small'));
 return {node:box,value:()=>[...box.querySelectorAll('input:checked')].map(c=>c.value)};
}
// Creation choices shared by the task and subtask forms. Empty acceptance
// keeps the deployment default; an empty assignee leaves the task to assign later.
function acceptanceOptions(select) {
  select.replaceChildren();
  for (const [value, text] of [['', '按部署默认'], ['manual', '完成前需要验收'], ['none', '免验收：提交结果即完成']]) { const o = el('option', text); o.value = value; select.append(o) }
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
  if (!(v.Goal || '').trim()) { goal?.focus(); throw Error('请填写期望结果') }
}

