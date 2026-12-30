// ---------- Goals, projects, skills and space settings ----------
// Goals, project cards and the settings forms repaint from loaded data when
// render() runs (activeList); the Skill page loads its own list.
function pageHead(title, ...actions) {
  const a = h('div', 'actions', ...actions); a.style.marginTop = '0';
  return h('div', 'page-head', el('h2', title), actions.length ? a : null);
}
// plainPage puts a page's box in the content area and lets render() repaint it.
function plainPage(paint) {
  selected = '';
  const box = h('div', 'page');
  $('content').append(box);
  activeList = { root: box, paint: () => { box.replaceChildren(); paint(box) } };
  activeList.paint();
}

// ---------- Goals ----------
// renderGoals rolls each goal up over its whole readable subtree. Only the
// caller's goals by default; everything shown is derived from the loaded list.
let goalsMine = true;
function renderGoals(root) {
  if (inboxOnly) { root.append(el('p', '正在读取任务…', 'muted')); return }
  const kids = childrenIndex();
  const mine = el('input'); mine.type = 'checkbox'; mine.style.width = 'auto'; mine.checked = goalsMine;
  mine.onchange = () => { goalsMine = mine.checked; activeList.paint() };
  const toggle = field(' 只看我负责的目标', mine); toggle.className = 'check';
  const create = () => button('+ 新建目标', () => openCreateTask({ goal: true }), 'primary');
  root.append(pageHead('目标', create()), el('p', '把想达成的结果立为目标，再自己拆分或交给 Agent 拆分。这里汇总每个目标的子任务进度，并列出需要你处理的事。', 'muted'), toggle);
  const rank = d => d.Position.Status === 'active' ? 0 : d.Position.Status === 'completed' ? 1 : 2;
  const goals = taskCache.filter(d => isGoal(d) && (!goalsMine || d.Task.Owner === viewer.Subject))
    .sort((a, b) => rank(a) - rank(b) || (overview.get(b.Task.ID)?.UpdatedAt || '').localeCompare(overview.get(a.Task.ID)?.UpdatedAt || ''));
  if (!goals.length) { root.append(h('div', 'empty', el('p', goalsMine ? '你还没有负责的目标。' : '还没有目标。'), h('div', 'actions', create()))); return }
  const open = id => () => openTask(id);
  for (const g of goals) {
    const all = subtree(g.Task.ID, kids), live = all.filter(d => d.Position.Status !== 'cancelled');
    const done = live.filter(d => d.Position.Status === 'completed'), auto = done.filter(d => d.Position.Acceptance === 'none');
    const unassigned = live.filter(d => d.Position.Status === 'active' && !overview.get(d.Task.ID)?.Assignee);
    const forMe = [g, ...all].filter(d => inboxMap.has(d.Task.ID));
    const blocked = [g, ...all].filter(d => d.Position.WaitingOnSubtasks);
    const pct = live.length ? Math.round(done.length * 100 / live.length) : 0;
    const card = h('div', 'panel goal-card');
    const link = button(g.Task.Title, open(g.Task.ID), 'link'); link.title = g.Task.ID;
    const head = h('div', 'head', h('div', null, link, h('div', 'meta muted small', el('span', '负责人 ' + who(g.Task.Owner)), el('span', projects.find(p => p.ID === g.Task.ProjectID)?.Name || '未归属项目'), ...tagPills(g.Task.Tags))), pill(stateOf(g.Position, overview.get(g.Task.ID)?.Assignee)));
    const bar = h('div', 'progress'); const fill = el('span'); fill.style.width = pct + '%'; bar.append(fill);
    const facts = [`可见子任务完成 ${done.length}/${live.length}`, auto.length ? `其中免验收自动完成 ${auto.length}` : null, unassigned.length ? `待分配 ${unassigned.length}` : null, all.length - live.length ? `已取消 ${all.length - live.length}` : null].filter(Boolean).join(' · ');
    // A goal not split yet has no progress to show; while it is active its
    // owner can start splitting here. A finished one shows only its status.
    if (all.length) card.append(head, bar, el('p', facts, 'small'));
    else if (!g.CanSplit) card.append(head);
    else card.append(head, h('div', 'actions', el('span', '尚未拆分', 'muted small'),
      button('添加子任务', () => openCreateTask({ parentID: g.Task.ID, projectID: g.Task.ProjectID || '' }), 'link')));
    if (blocked.length) card.append(el('p', '仍在等待子任务结束', 'pill blocked'));
    if (forMe.length) {
      const ul = el('ul', undefined, 'timeline');
      for (const d of forMe) ul.append(h('li', null, el('span', arrivalLabel(d.Task.ID, inboxMap.get(d.Task.ID)) || '等你处理', 'pill mine'), ' ', button(d.Task.Title, open(d.Task.ID), 'link')));
      card.append(ul);
    }
    root.append(card);
  }
}
route('goals', async r => { plainPage(renderGoals); await list() });

// ---------- My Agents ----------
// 我的 Agent is the task list filtered to the viewer's own Agents
// (#/tasks?assignee=agents); its sidebar link shows only while they have one.
// Creating and managing the Agents themselves is #/agent-setup. The viewer's
// own active Agents, from GET /agents (loaded with the directory).
const myAgents = () => ownAgents.filter(a => a.Active);
function syncAgentNav() {
  const n = $('nav-agents'); if (n) n.hidden = !viewer || !myAgents().length;
  for (const id of ['nav-agent-setup','nav-devices','nav-credentials']) $(id).hidden = viewer?.Kind !== 'human';
  if (viewer) markNav(); // a link that appears or goes may change which entry is lit
}

// ---------- Agent setup ----------
// #/agent-setup (under 管理, Agent 管理): the viewer's own credential and Agents (GET /agents, inactive
// ones included). Any person creates them here, issues and revokes their
// one credential each, deactivates and renames them; administrators manage everyone's
// in 成员与 Agent. An issued secret is kept only for the visit: leaving the
// page drops it.
let ownAgents = [], issuedViews = new Map(), pendingAgentIssue = new Map(), pendingSelfIssue = new Map(), selfView = null;
async function loadOwnAgents() { ownAgents = await api('/agents') }
async function refreshOwnAgents() {
  const page = activeList; // the setup page that triggered this; the user may leave while we await
  people = null; await directory(); // reloads ownAgents too
  if (page && activeList === page && page.root.isConnected) page.paint();
}
// The setup page is two compact lists: your personal credential, then your
// Agents. Each row keeps its name on the left and its actions on the right:
// one primary 签发新凭证, the rest as links or in the ⋯ menu. An issued secret
// shows under its row and is kept only for the visit.
let creatingAgent = false, copyDraft = null;
function daysSelect() {
  const days = el('select', null, 'days');
  for (const n of [1, 7, 30, 90, 180, 360, 365]) { const o = el('option', n + ' 天'); o.value = n; days.append(o) }
  days.value = '365';
  return days;
}
// issueControls: 有效期 + 签发新凭证 for one subject. pending holds the last
// unanswered request per subject, so retrying with the same days reuses one
// ExpiresAt (and so one idempotency key). show(view) stores the issued view.
// extra joins the request body (the admin path names its Subject there);
// revoke(issued), when given, adds a 撤销本次凭证 button to the issued view.
function issueControls({ confirm, path, subject, pending, show, slot, extra = {}, revoke = null }) {
  const days = daysSelect();
  const issue = button('签发新凭证', async () => {
    if (!await confirmDialog(confirm)) return;
    const page = activeList; // the setup page this request belongs to; a repaint may detach slot
    const last = pending.get(subject);
    const input = last && last.days === days.value ? last.input : { ...extra, ExpiresAt: new Date(Date.now() + Number(days.value) * 86400000).toISOString() };
    pending.set(subject, { days: days.value, input });
    const issued = await api(path, 'POST', input);
    pending.delete(subject);
    const here = !!page && activeList === page && page.root.isConnected;
    if (!slot.isConnected && !here) return; // the visit ended while the request ran: keep no secret
    const view = issuedCredentialView(issued, { Subject: subject, ...input }, revoke && (() => revoke(issued)));
    show(view);
    if (slot.isConnected) slot.replaceChildren(view); else page.paint(); // repainted meanwhile: show it in the new row
  }, 'primary');
  return [h('label', 'inline-field', '有效期', days), issue];
}
// moreMenu: secondary actions behind ⋯; closes after a choice.
function moreMenu(items) {
  const menu = h('details', 'more-menu', el('summary', '⋯'));
  menu.querySelector('summary').title = '更多操作';
  const list = h('div', 'more-list');
  for (const [text, fn, cls] of items) list.append(button(text, async () => { menu.open = false; await fn() }, cls || ''));
  menu.append(list);
  return menu;
}
function setupRow(title, meta, actions, slot) {
  return h('div', 'setup-row', h('div', 'setup-line', h('div', 'setup-name', title, ...meta), h('div', 'setup-actions', ...actions)), slot);
}
// ownCredentialRow: the viewer's own personal credential (POST /account/
// credential), one per person; issuing replaces the old one and never touches
// the browser login.
function ownCredentialRow() {
  const slot = h('div', 'setup-slot');
  if (selfView) slot.append(selfView);
  const controls = issueControls({
    confirm: '签发新凭证会立即作废你原有的个人凭证（登录不受影响）。继续？',
    path: '/account/credential', subject: viewer.Subject, pending: pendingSelfIssue, slot,
    show: v => { selfView = v },
  });
  const revoke = button('作废', async () => {
    if (!await confirmDialog('作废后，使用它的脚本或客户端会在下次请求时被拒绝。登录不受影响。')) return;
    await api('/account/credential/revoke', 'POST', {});
    selfView = null; pendingSelfIssue.clear();
    if (slot.isConnected) slot.replaceChildren(el('p', '我的凭证已作废。', 'muted small'));
  }, 'link danger-link');
  return setupRow(el('strong', '个人凭证'), [el('span', '给你自己的脚本或 MCP 客户端用', 'muted small')], [...controls, revoke], slot);
}
// Presence is local to the setup route. Update individual fields without
// repainting forms, credentials or a user's unsaved edits.
let runtimeHosts = [];
function hostFor(runtime, subject) {
  const candidates = runtimeHosts.filter(h => h.Runtime === runtime);
  return candidates.find(h => h.Agents?.includes(subject)) ||
    candidates.find(h => h.State === 'ready') || candidates[0];
}
function hostLabel(h) { return (h.Name || 'AgentDock') + ' · ' + h.Host.slice(-8) }
function runtimeSummary(a) {
  const bound = runtimeHosts.filter(h => (!a.Host || h.Host === a.Host) && h.Agents?.includes(a.Subject));
  const device = runtimeHosts.find(h => h.Host === a.Host && h.Runtime === a.Runtime);
  const host = a.Runtime ? bound.find(h => h.Runtime === a.Runtime) : bound[0];
  let last = {};
  try { last = JSON.parse(a.RuntimeReport || '{}') || {} } catch {}
  const state = !host ? (bound.length ? '异常 · 绑定不匹配' : !a.Host ? '待接入' :
    !device ? '离线' : !device.Auto ? '待接入 · 本机未授权' : device.State === 'error' ? '异常 · 执行器不可用' : '接入中') :
    host.State === 'error' || last.Confirmed === false ? '异常 · 检查执行器与配置' :
    host.State !== 'ready' || (a.Runtime && !last.Confirmed) ? '待验证' :
    '就绪' + (a.Runtime ? (last.Probe ? ' · 预检通过' : ' · 执行已确认') : ' · 本机默认');
  return [device ? hostLabel(device) : a.Host?.slice(-8), a.Runtime || host?.Runtime || '本机配置', a.Model || last.Model || host?.Default || '默认模型',
    a.Effort || last.Effort || '默认强度', state].join(' · ');
}
function runtimeFields(role = {}, subject) {
  function picker(label, fallback, change) {
    const select = el('select'), input = el('input');
    input.placeholder = '输入自定义 ID';
    input.setAttribute('aria-label', label + '自定义 ID');
    const custom = new Option('自定义…', '');
    const manual = () => custom.selected;
    const show = () => {
      input.hidden = !manual();
      input.required = manual() && !select.disabled;
      input.disabled = !input.required;
      input.pattern = '.*\\S.*';
    };
    select.onchange = () => { input.value = ''; show(); if (manual()) input.focus(); change() };
    input.oninput = change;
    return {
      fields: [field(label, select), input], manual,
      get value() { return manual() ? input.value.trim() : select.value },
      set(values, value = '', disabled = false) {
        select.replaceChildren(new Option(fallback, ''));
        for (const id of new Set([...values, value].filter(Boolean))) select.add(new Option(id, id));
        select.add(custom);
        select.value = value;
        select.disabled = disabled;
        show();
      }
    };
  }
  const device = el('select'), deviceField = field('执行设备',device);
  let chosen = role.Host || '', needsChoice = false;
  function devices(reset = false) {
    const hosts = runtimeHosts.filter(h => h.Runtime === runtime.value && h.Auto);
    if (reset) {
      chosen = hosts.length === 1 ? hosts[0].Host : '';
      needsChoice = hosts.length > 1;
    }
    if (!hosts.length) needsChoice = false;
    device.replaceChildren(new Option('手动接入', ''));
    for (const h of hosts) device.add(new Option(hostLabel(h), h.Host));
    if (chosen && !hosts.some(h => h.Host === chosen)) device.add(new Option('离线或未授权 · ' + chosen.slice(-8),chosen));
    device.value = chosen;
    deviceField.hidden = !runtime.value || (!chosen && !hosts.length);
    if (needsChoice) {
      const prompt = new Option('请选择执行设备', '');
      prompt.disabled = true; device.insertBefore(prompt,device.firstChild); device.selectedIndex = 0;
    }
  }
  device.onchange = () => { needsChoice = false; chosen = device.value; loadModels(); sync() };
  const runtime = picker('运行时', '沿用本机配置', () => { devices(true); loadModels(); sync() });
  const model = picker('模型（可选）', '使用运行时默认', () => { loadEfforts(); sync() });
  const effort = picker('推理强度（可选）', '使用模型默认', () => sync());
  const status = el('p', '', 'muted small');
  function report(agent) {
    try { return JSON.parse(agent.RuntimeReport || '{}') || {} } catch { return {} }
  }
  let observation = report(role);
  const hint = el('p', '', 'muted small');
  let requested = '', attemptedAt = 0;
  function host() { return chosen ? runtimeHosts.find(h => h.Host === chosen && h.Runtime === runtime.value) : hostFor(runtime.value, subject) }
  function loadEfforts(value) {
    const current = host(), id = model.value;
    const known = current && Object.hasOwn(current.Efforts || {}, id);
    const choices = known ? current.Efforts[id] :
      runtime.value === role.Runtime && id === observation.Model ? observation.Efforts || [] : [];
    if (!effort.manual() || value === undefined) effort.set(choices, id ? value : '', !id);
    const discover = id && !known && current?.State === 'ready' && current.Models?.includes(id);
    hint.textContent = !runtime.value ? (runtimeHosts.length ? '' : '未检测到在线执行器，可连接 AgentDock 或自定义。') :
      !current ? '离线 · 未检测到此执行器' : current.State === 'error' ? '异常 · 执行器探测失败' :
      current.State !== 'ready' ? '待验证 · 正在探测执行器' : discover ? '正在获取此模型的推理强度…' :
      '执行器在线' + (current.Default ? ' · 默认模型 ' + current.Default : '');
    if (!discover) { requested = ''; return }
    const query = {Host:current.Host,Runtime:current.Runtime,Model:id};
    const key = JSON.stringify(query);
    if (requested === key && Date.now()-attemptedAt < 30000) return;
    requested = key; attemptedAt = Date.now();
    api('/agents/runtimes/inspect-model','POST',query).catch(() => {
      if (requested === key) hint.textContent = '暂时无法探测，可选择默认强度。';
    });
  }
  function loadModels(value, strength) {
    const choices = host()?.Models || (runtime.value === role.Runtime ? observation.Models : []) || [];
    model.set(choices, runtime.value ? value : '', !runtime.value);
    effort.set([], '', true);
    loadEfforts(strength);
  }
  function runtimes() { return runtimeHosts.map(h => h.Runtime).sort() }
  const sync = () => {
    const current = runtime.value;
    const matches = current && current === role.Runtime && chosen === (role.Host || '');
    if (!current) { status.textContent = '留空沿用本机配置。'; return }
    if (!matches || model.value.trim() !== (role.Model || '') || effort.value.trim() !== (role.Effort || '')) {
      status.textContent = chosen ? '保存后由已授权设备自动接入。' : '保存后需在 AgentDock 手动接入。'; return;
    }
    const when = observation.ObservedAt ? ' · ' + new Date(observation.ObservedAt).toLocaleString() : '';
    status.textContent = (observation.Confirmed === true
      ? (observation.Probe ? '预检通过' : '执行已确认') + ' · ' + (observation.Model || '默认模型') + ' / ' + (observation.Effort || '默认强度')
      : observation.Reason === 'binding' ? '本机执行器不匹配，请检查 AgentDock 绑定。'
      : observation.Confirmed === false ? '验证失败，请检查登录、模型和推理强度。'
      : '等待执行端验证，连接后可刷新结果。') + when;
  };
  function fill(v) {
    runtime.set(runtimes(), v.Runtime);
    chosen = v.Host || '';
    devices(!subject && !chosen);
    loadModels(v.Model, v.Effort);
    sync();
  }
  fill(role);
  let signature = '';
  status.addEventListener('runtime-refresh', () => {
    const agent = ownAgents.find(a => a.Subject === subject);
    if (agent && agent.RuntimeVersion === role.RuntimeVersion) observation = report(agent);
    const next = JSON.stringify([runtimeHosts,observation]);
    if (signature !== next) {
      signature = next;
      if (!runtime.manual()) runtime.set(runtimes(),runtime.value);
      devices();
      if (!model.manual()) model.set(host()?.Models || (runtime.value === role.Runtime ? observation.Models : []) || [],model.value,!runtime.value);
      loadEfforts(effort.value);
      sync();
    } else if (requested && Date.now()-attemptedAt >= 30000) loadEfforts(effort.value);
  });
  status.dataset.runtimeRefresh = '';
  return { fields: [...runtime.fields, deviceField, ...model.fields, ...effort.fields, hint, status],
    fill, update(v) { observation = report(v); loadEfforts(effort.value); sync() },
    read() {
      if (needsChoice) throw new Error('请选择执行设备或手动接入');
      return {Host:chosen, Runtime:runtime.value, Model:model.value, Effort:effort.value};
    } };
}
async function editRuntime(a) {
  const role = await api('/account/prompt?subject=' + encodeURIComponent(a.Subject));
  const cfg = runtimeFields(role, a.Subject), error = el('p','','muted small');
  const exported = el('textarea'); exported.readOnly = true; exported.rows = 8; exported.hidden = true;
  const show = button('导出 YAML', () => {
    const values = {name:a.Name,runtime:role.Runtime,model:role.Model,effort:role.Effort,description:a.Description,instructions:role.Prompt};
    if (!role.Runtime) { error.textContent = '请先保存运行时'; return }
    exported.value = Object.entries(values).filter(([,v]) => v).map(([k,v]) => k + ': ' + JSON.stringify(v)).join('\n');
    exported.hidden = false; exported.select();
  });
  const refresh = button('刷新结果',async () => {
    const latest = await api('/account/prompt?subject=' + encodeURIComponent(a.Subject));
    if (latest.RuntimeVersion !== role.RuntimeVersion) { error.textContent = '配置已更新，请关闭后重新打开'; return }
    cfg.update(latest);
  });
  const form = h('form',null,...cfg.fields,el('p','导出已保存的配置，包含角色指令，分享前请检查。','muted small'),exported,error,
    h('div','actions',show,refresh,el('button','保存','primary')));
  const dialog = openDialog('运行配置 · ' + a.Name,form);
  form.onsubmit = handle(async () => {
    try {
      await api('/account/runtime','POST',{Subject:a.Subject,RuntimeVersion:role.RuntimeVersion,...cfg.read()});
      dialog.close(); await refreshOwnAgents(); notice('已保存，已连接的执行端将自动验证。',{ok:true});
    } catch(e) { error.textContent=e.message }
  });
}
function createAgentRow() {
  const name = el('input'); name.required = true; name.maxLength = 64; name.placeholder = 'Agent 名称，例如 我的写作助手';
  const cfg = runtimeFields(), description = el('input'), prompt = el('textarea'), yaml = el('textarea');
  if (copyDraft) {
    name.value = copyDraft.Name + ' 副本'; description.value = copyDraft.Description || '';
    prompt.value = copyDraft.Prompt || ''; cfg.fill(copyDraft);
  }
  yaml.placeholder = 'name: Forge\nruntime: codex'; yaml.rows = 5;
  const preview = button('预览并填入表单',async () => {
    const v = await api('/agents/preview','POST',{YAML:yaml.value});
    name.value=v.Name; description.value=v.Description||''; prompt.value=v.Prompt||''; cfg.fill(v);
  });
  const form = h('form','panel',field('名称',name),...cfg.fields,field('职责（可选）',description),field('角色指令（可选）',prompt),
    h('details',null,el('summary','从 YAML 导入'),yaml,preview),
    h('div','actions',el('button','新建','primary'),button('取消',()=>{creatingAgent=false;copyDraft=null;activeList.paint()},'link')));
  form.onsubmit = handle(async () => {
    await api('/agents','POST',{Name:name.value.trim(),Description:description.value,Prompt:prompt.value,...cfg.read()});
    creatingAgent=false; copyDraft=null; notice(cfg.read().Host ? 'Agent 已新建，正在等待设备接入。' : 'Agent 已新建，请连接执行端。',{ok:true}); await refreshOwnAgents();
  });
  setTimeout(() => name.focus()); return form;
}
function renderCredentials(root) {
  root.append(pageHead('凭证管理'), h('section', 'setup-section', h('div', 'setup-head', el('h3', '我的凭证')), h('div', 'panel setup-list', ownCredentialRow())), connectSection());
}
function renderDevices(root) {
  root.append(pageHead('执行环境'));
  const devices = new Map();
  for (const h of runtimeHosts) {
    if (!devices.has(h.Host)) {
      const card = el('section',null,'panel');
      card.append(el('strong',hostLabel(h))); devices.set(h.Host,card);
    }
    const box = devices.get(h.Host);
    box.append(el('p', [h.Runtime, h.State === 'ready' ? '在线' : h.State === 'error' ? '异常' : '探测中',
      h.Auto ? '已授权自动接入' : '手动接入', (h.Models || []).length + ' 个模型', (h.Agents || []).length + ' 个连接'].join(' · ')));
  }
  for (const a of ownAgents) if (a.Host && !devices.has(a.Host)) devices.set(a.Host,h('section','panel',el('strong','离线设备 · ' + a.Host.slice(-8))));
  if (!devices.size) root.append(el('p','尚未连接设备，请先在本机接入 AgentDock。','muted'));
  root.append(...devices.values(), h('section','panel',el('h3','接入设备'),el('p','在本机选择允许自动运行的执行器。授权仅限本人创建并分配到此设备的 Agent。修改设备授权后重启一次 AgentDock。'),el('code','agentdock setup --taskloom-account --taskloom-device MyMac --taskloom-auto codex'),el('p','撤销自动接入'),el('code','agentdock setup --taskloom-account --taskloom-no-auto')));
}
function renderAgentSetup(root) {
  const add = button('+ 新建 Agent', () => { copyDraft=null; creatingAgent = true; activeList.paint() },'primary');
  root.append(pageHead('Agent 管理',add));
  const list = h('div', 'panel setup-list');
  if (creatingAgent) list.append(createAgentRow());
  for (const a of ownAgents) list.append(agentRow(a));
  if (!ownAgents.length && !creatingAgent) list.append(el('p', '你名下还没有 Agent。新建后，已授权的执行设备将自动接入。', 'muted setup-empty'));
  root.append(h('section', 'setup-section', h('div', 'setup-head', el('h3', '我的 Agent')), list));
}
// agentRow: the owner's actions on one Agent. Issuing a new credential,
// revoking and deactivating make the old execution side fail on its next
// request, so all three ask first.
function agentRow(a) {
  const subject = a.Subject, path = '/agents/' + encodeURIComponent(subject), label = displayMember(a);
  const title = el('strong', '🤖 ' + label);
  const state = el('span', a.Active ? '有效' : '已停用', a.Active ? 'pill done' : 'pill stopped');
  const rename = ['改名', () => renameAgent(a, path)];
  const tasks = el('a', '查看任务'); tasks.href = formatRoute('tasks', '', { assignee: subject });
  if (!a.Active) {
    const enable = button('启用', async () => { await api(path + '/active', 'POST', { Active: true }); await refreshOwnAgents() });
    return setupRow(title, [state], [tasks, enable, moreMenu([rename])], null);
  }
  const slot = h('div', 'setup-slot');
  if (issuedViews.has(subject)) slot.append(issuedViews.get(subject));
  const controls = issueControls({
    confirm: '签发新凭证会立即作废「' + label + '」原有的凭证，正在运行的执行端下次请求即被拒绝。继续？',
    path: path + '/credentials', subject, pending: pendingAgentIssue, slot,
    show: v => issuedViews.set(subject, v),
  });
  const menu = moreMenu([
    ['复制 Agent', async () => {
      const role = await api('/account/prompt?subject=' + encodeURIComponent(subject));
      copyDraft = {...role, Name:a.Name, Description:a.Description, Host:''};
      creatingAgent = true; activeList.paint();
    }],
    rename,
    ['作废凭证', async () => {
      if (!await confirmDialog('作废「' + label + '」的凭证？执行端会在下次请求时被拒绝。')) return;
      await api(path + '/credentials/revoke', 'POST', {});
      issuedViews.delete(subject); if (slot.isConnected) slot.replaceChildren(el('p', '凭证已作废。', 'muted small'));
    }, 'danger-link'],
    ['停用', async () => {
      if (!await confirmDialog('停用「' + label + '」？执行端会在下次请求时被拒绝。')) return;
      await api(path + '/active', 'POST', { Active: false }); issuedViews.delete(subject); await refreshOwnAgents();
    }, 'danger-link'],
  ]);
  a.DescriptionVersion ??= 0;
  const description = el('p', a.Description || '暂无描述', 'agent-description muted small');
  const edit = button('编辑描述', () => editDescription(a, description), 'link');
  const prompt = button('角色 Prompt', () => editAgentPrompt(a), 'link');
  const row = setupRow(title, [state], [tasks, edit, prompt, button('运行配置', () => editRuntime(a), 'link'), ...controls, menu], slot);
  slot.before(description);
  const summary = button(runtimeSummary(a), () => editRuntime(a), 'link');
  summary.dataset.runtimeRefresh = '';
  summary.addEventListener('runtime-refresh', () => {
    const agent = ownAgents.find(item => item.Subject === subject);
    if (agent) summary.textContent = runtimeSummary(agent);
  });
  slot.before(summary);
  return row;
}
async function renameAgent(a, path) {
  const name = await promptDialog({ title: '改名', label: '「' + a.Subject + '」的名称（最多 64 个字符）', value: a.Name || '', required: true, maxlength: 64 });
  if (name === null) return;
  await api(path + '/rename', 'POST', { Name: name.trim() }); await refreshOwnAgents();
}
route('credentials', async r => {
  selfView = null; pendingSelfIssue = new Map();
  r.onLeave(() => { selfView = null; pendingSelfIssue.clear() });
  plainPage(renderCredentials); await list();
});
for (const name of ['agent-setup','devices']) route(name, async r => {
  issuedViews = new Map(); pendingAgentIssue = new Map(); creatingAgent = false; copyDraft = null;
  let left = false, timer, tag = '';
  r.onLeave(() => { left = true; clearTimeout(timer); runtimeHosts = []; issuedViews.clear(); copyDraft = null });
  async function refresh() {
    const previous = ownAgents;
    const resp = await fetch(prefix + '/agents/overview',{headers:{'X-Taskloom-Request':'1',...(tag ? {'If-None-Match':tag} : {})}});
    if (left || resp.status === 304) return;
    const data = await answer(resp,'');
    if (left || previous !== ownAgents) { tag = ''; return }
    tag = resp.headers.get('ETag') || '';
    runtimeHosts = data.Hosts || []; ownAgents = data.Agents || [];
    if (name === 'devices' && activeList?.paint && timer) activeList.paint();
    for (const node of document.querySelectorAll('[data-runtime-refresh]')) node.dispatchEvent(new Event('runtime-refresh'));
  }
  async function poll() {
    try { if (!document.hidden) await refresh() }
    catch {
      if (!left) {
        tag = ''; runtimeHosts = [];
        if (name === 'devices') activeList.paint();
        for (const node of document.querySelectorAll('[data-runtime-refresh]')) node.dispatchEvent(new Event('runtime-refresh'));
      }
    } finally { if (!left) timer = setTimeout(poll, 5000) }
  }
  await refresh();
  if (left) return;
  timer = setTimeout(poll, 5000);
  plainPage(name === 'devices' ? renderDevices : renderAgentSetup); await list();
});

// ---------- Projects ----------
let showArchived = false;
const memberText = p => '成员 ' + ((p.Members || []).map(who).join('、') || '无');
function counts(id) {
  const ts = taskCache.filter(d => d.Task.ProjectID === id);
  const done = ts.filter(d => d.Position.Status === 'completed').length, cancelled = ts.filter(d => d.Position.Status === 'cancelled').length;
  return `可见任务 ${ts.length} · 完成 ${done} · 未完成 ${ts.length - done - cancelled} · 取消 ${cancelled}`;
}
function renderProjects(root) {
  if (inboxOnly) { root.append(el('p', '正在读取任务…', 'muted')); return }
  const archived = el('input'); archived.type = 'checkbox'; archived.style.width = 'auto'; archived.checked = showArchived;
  archived.onchange = () => { showArchived = archived.checked; activeList.paint() };
  const toggle = field('显示已归档项目', archived); toggle.className = 'check';
  root.append(pageHead('项目', button('+ 新建项目', () => openProject(), 'primary')), toggle);
  const grid = h('div', 'project-grid'); root.append(grid);
  for (const p of projects.filter(p => showArchived || !p.Archived)) {
    const card = button('', () => navigate(formatRoute('project', p.ID)), 'project-card');
    card.append(el('strong', p.Name + (p.Archived ? ' · 已归档' : '')), el('p', p.Description || '尚未填写项目说明', 'muted small'), el('p', '负责人 ' + who(p.Owner) + ' · ' + memberText(p), 'small'), el('p', counts(p.ID), 'small'));
    grid.append(card);
  }
  if (!grid.children.length) grid.append(el('p', '还没有项目。你也可以直接在“全部任务”中创建任务。', 'empty'));
}
route('projects', async r => { plainPage(renderProjects); await list() });

let onProjectCreated;
async function openProject(p = null, onCreated = null) {
  onProjectCreated = onCreated;
  editingProject = p; const members = await directory(); $('project-form').reset(); $('project-notice').textContent = ''; $('project-title').textContent = p ? '编辑项目' : '新建项目'; $('project-name').value = p?.Name || ''; $('project-description').value = p?.Description || '';
  const owner = $('project-owner'); owner.replaceChildren(); for (const m of members.filter(m => m.Kind === 'human')) { const o = el('option', memberLabel(m)); o.value = m.Subject; owner.append(o) } owner.value = p?.Owner || viewer.Subject;
  const box = $('project-members'); box.replaceChildren(); const current = new Set(p?.Members || []);
  for (const m of members) { const c = el('input'); c.type = 'checkbox'; c.value = m.Subject; c.checked = current.has(m.Subject); c.style.width = 'auto'; const l = el('label', '', null); l.style.display = 'inline-flex'; l.style.gap = '4px'; l.style.marginRight = '14px'; l.append(c, document.createTextNode(memberLabel(m) + (m.Kind === 'agent' ? ' · Agent' : ''))); box.append(l) }
  // The owner already belongs to the project, so their own box is hidden (and
  // left out on save); a tick survives switching the owner back and forth.
  const sync = () => { for (const c of box.querySelectorAll('input')) c.parentElement.hidden = c.value === owner.value };
  owner.onchange = sync; sync();
  const chat = $('project-chat'); chat.replaceChildren();
  $('project-dialog').showModal();
  if (!p || !viewer.CanAdmin || viewer.Kind !== 'human') return;
  const path = '/admin/lark/projects/' + encodeURIComponent(p.ID) + '/chat';
  let group;
  try { group = await api(path) } catch (err) {
    if (err.status !== 404 && editingProject === p) notice(err.message);
    return;
  }
  if (!group.ChatID || editingProject !== p) return;
  chat.append(button('解散 Lark 群', async () => {
    if (!confirm('确定解散「' + group.Name + '」？解散后不会自动重建，项目和任务将保留。')) return;
    await api(path, 'DELETE', null, { 'If-Match': JSON.stringify(group.ChatID) });
    if (editingProject === p) { chat.replaceChildren(); notice('Lark 群已解散', { ok: true }) }
  }, 'danger'));
}
$('project-close').onclick = () => $('project-dialog').close();
$('project-form').onsubmit = handle(async () => {
  const p = editingProject;
  const result = await api(p ? '/projects/' + p.ID : '/projects', p ? 'PATCH' : 'POST', { Name: $('project-name').value, Description: $('project-description').value, Owner: $('project-owner').value, Members: [...$('project-members').querySelectorAll('input:checked')].map(c => c.value).filter(v => v !== $('project-owner').value), Archived: p?.Archived || false, ExpectedVersion: p?.Version || 0 });
  const done = onProjectCreated;
  onProjectCreated = null;
  $('project-dialog').close(); await list();
  if (done) done(result.ID);
  else await navigate(formatRoute('project', result.ID));
  notice('项目已保存', { ok: true });
});

// ---------- Space settings ----------
// Only administrators have this page: they edit the space profile and the tag
// vocabulary. A form typed into is marked data-dirty, so the change poll
// leaves the page alone until it is saved (see isEditing).
function renderSettings(root) {
  const name = el('input'); name.name = 'Name'; name.required = true; name.value = spaceInfo.Name; name.maxLength = 200;
  const description = textarea('Description'); description.value = spaceInfo.Description; description.maxLength = 20000;
  const form = h('form', 'panel', el('h3', '空间资料'), field('空间名称', name), field('空间说明', description), h('div', 'actions', el('button', '保存空间设置', 'primary')));
  form.onsubmit = handle(async () => { await api('/space', 'PATCH', { Name: name.value, Description: description.value, ExpectedVersion: spaceInfo.Version }); await list(); notice('空间设置已保存', { ok: true }) });
  root.append(pageHead('空间设置'), form, renderTagAdmin());
}
route('settings', async r => {
  if (!viewer.CanAdmin) { await navigate(formatRoute('inbox'), { replace: true }); return }
  plainPage(renderSettings);
  activeList.root.addEventListener('input', e => { if (e.target.form) e.target.form.dataset.dirty = '1' });
  await list();
});

// renderTagAdmin shows the vocabulary for administrators to add, rename and archive.
function renderTagAdmin() {
  const box = h('div', 'panel', el('h3', '标签'), el('p', '标签只用于分类和筛选，不影响流程和权限。归档后不能再加到任务上，已打上的保留。', 'muted small'));
  const rows = h('div', 'tag-admin'); box.append(rows);
  rows.append(h('div', 'meta', el('span', '目标', 'pill goal'), el('span', '内置：标为目标的任务出现在「目标」页，不能改名或归档。', 'muted small')));
  // Recommended tags come from the deployment; the administrator previews
  // the missing ones and imports them explicitly.
  const recommend = h('div'); rows.append(recommend);
  api('/tags/recommended').then(missing => {
    if (!missing.length || !recommend.isConnected) return;
    const names = missing.map(r => r.Name).join('、');
    recommend.append(h('div', 'actions', button('导入推荐标签（' + missing.length + ' 个）', () => confirmThen('将添加：' + names + '。导入后可以像其他标签一样改名或归档。继续？', async () => { await api('/tags/recommended', 'POST'); await list(); notice('已导入推荐标签', { ok: true }) }), 'primary'), el('span', names, 'muted small')));
  }).catch(e => notice(e.message));
  const save = (t, v) => api(t ? '/tags/' + t.ID : '/tags', t ? 'PATCH' : 'POST', { Name: v.Name, Description: v.Description || '', Archived: v.Archived || false, ExpectedVersion: t?.Version || 0 });
  for (const t of plainTags().sort((a, b) => a.Archived - b.Archived)) {
    const name = el('input'); name.name = 'Name'; name.value = t.Name; name.maxLength = 40; name.required = true;
    const desc = el('input'); desc.name = 'Description'; desc.value = t.Description || ''; desc.placeholder = '说明（可选）';
    const f = h('form', null, name, desc, el('button', '保存'), button(t.Archived ? '恢复' : '归档', async () => { await save(t, { Name: t.Name, Description: t.Description, Archived: !t.Archived }); await list() }), t.Archived ? el('span', '已归档', 'pill stopped') : null);
    f.onsubmit = handle(async () => { await save(t, { Name: name.value, Description: desc.value, Archived: t.Archived }); await list(); notice('标签已保存', { ok: true }) });
    rows.append(f);
  }
  const name = el('input'); name.name = 'Name'; name.placeholder = '新标签名称'; name.maxLength = 40; name.required = true;
  const desc = el('input'); desc.name = 'Description'; desc.placeholder = '说明（可选）';
  const add = h('form', null, name, desc, el('button', '添加标签', 'primary'));
  add.onsubmit = handle(async () => { await save(null, { Name: name.value, Description: desc.value }); await list(); notice('标签已添加', { ok: true }) });
  rows.append(add);
  return box;
}

// ---------- Skills ----------
// The entry appears only when the deployment mounts the skill module group.
// Everyone browses what they may see; human administrators also review the
// current release, their own included.
const TRUST_LABEL = { approved: '已通过审核', rejected: '已拒绝', unreviewed: '待审核' };
let skillTrust = '', skillSearch = '';
async function probeSkills() {
  try { await api('/skills/capabilities?size=1'); $('nav-skills').hidden = false } catch { $('nav-skills').hidden = true }
}
async function renderSkills(root, r) {
  const q = el('input'); q.placeholder = '按名字或描述筛选'; q.value = skillSearch; q.setAttribute('aria-label', '筛选 Skill');
  const trust = el('select'); trust.setAttribute('aria-label', '筛选审核状态');
  for (const [v, t] of [['', '全部审核状态'], ['unreviewed', '待审核'], ['approved', '已通过审核'], ['rejected', '已拒绝']]) { const o = el('option', t); o.value = v; trust.append(o) }
  trust.value = skillTrust;
  const box = h('div', null);
  root.append(pageHead('Skill', button('上传 Skill', () => uploadSkill(loadSkills), 'primary')), h('div', 'toolbar', q, trust), box);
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
      if (viewer.CanAdmin && viewer.Kind !== 'agent') {
        const verdict = v => async () => {
          const reason = await promptDialog({ title: v === 'approved' ? '通过审核' : '拒绝审核', label: v === 'approved' ? '审核意见（可选）' : '拒绝理由（必填）', required: v === 'rejected' });
          if (reason === null) return;
          if (v === 'rejected' && !reason.trim()) throw Error('拒绝时请写明理由');
          await api('/skills/admin/releases/' + encodeURIComponent(c.Release.Ref) + '/reviews', 'POST', { Verdict: v, Reason: reason });
          notice(c.Name + ' v' + c.Release.Version + (v === 'approved' ? ' 已通过审核' : ' 已拒绝'), { ok: true });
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
    const all = [];
    for (let page = 1; ; page++) {
      const p = await api('/skills/capabilities?size=100&page=' + page + (skillTrust ? '&trust=' + skillTrust : ''));
      all.push(...p.Items);
      if (all.length >= p.Total || !p.Items.length) break;
    }
    if (r && !r.current()) return;
    items = all;
    paintSkills();
  };
  await loadSkills();
}
// skillZip posts one archive's raw bytes. A rejected archive answers 400 with
// Diagnostics instead of Code/Message, so it is read here rather than in answer().
// The same file keeps its Idempotency-Key until a definite answer, like upload().
async function skillZip(path, file) {
  const fingerprint = 'skill ' + path + ' ' + file.name + ' ' + file.size + ' ' + file.lastModified;
  const requestKey = retryKeys.get(fingerprint) || crypto.randomUUID();
  retryKeys.set(fingerprint, requestKey);
  const r = await fetch(prefix + path, {
    method: 'POST',
    headers: { 'Content-Type': 'application/zip', 'X-Taskloom-Request': '1', 'Idempotency-Key': requestKey },
    body: file,
  });
  if (r.status === 400) {
    let p = null;
    try { p = JSON.parse(await r.clone().text()) } catch {}
    if (Array.isArray(p?.Diagnostics)) { retryKeys.delete(fingerprint); return { Publishable: false, Diagnostics: p.Diagnostics } }
  }
  return answer(r, fingerprint);
}
// uploadSkill picks a zip, shows the server's preflight report (name, version,
// blocking findings and hints), then publishes. A first release creates a
// private skill; the share box makes it visible to the space's members and Agents.
function uploadSkill(reload) {
  const picker = el('input'); picker.type = 'file'; picker.accept = '.zip,application/zip';
  const report = h('div', 'skill-report');
  const share = el('input'); share.type = 'checkbox'; share.checked = true;
  const shareLabel = el('label', '发布后设为空间内可见（成员与 Agent 可检索和使用）', 'check'); shareLabel.prepend(share);
  const cancel = el('button', '取消'); cancel.type = 'button';
  const publish = el('button', '发布', 'primary'); publish.type = 'button'; publish.disabled = true;
  const dlg = openDialog('上传 Skill', h('div', null,
    el('p', 'zip 内只有一个根目录，目录名等于 SKILL.md 的 name，frontmatter 带 metadata.version（semver）；同名 Skill 须发更高版本。发布后由管理员审核。', 'muted small'),
    field('Skill 压缩包（.zip）', picker), report, shareLabel, h('div', 'actions', cancel, publish)));
  dlg.node.classList.add('wide');
  cancel.onclick = () => dlg.close();
  let file = null, checking = false;
  const fail = x => report.replaceChildren(el('p', x.status === 413 ? '压缩包超过大小上限' : x.message, 'form-error'));
  const paint = rep => {
    report.replaceChildren();
    if (rep.Name) report.append(el('p', rep.Name + ' · v' + rep.Version + ' · ' + Math.max(1, Math.ceil((rep.Size || 0) / 1024)) + ' KB', 'small'));
    const diags = rep.Diagnostics || [];
    const blocking = diags.filter(d => d.Blocking), hints = diags.filter(d => !d.Blocking);
    report.append(el('p', rep.Publishable ? (hints.length ? '可以发布，另有 ' + hints.length + ' 条提示：' : '检查通过，可以发布。') : '不能发布，请先修复以下问题：', rep.Publishable ? 'small' : 'form-error'));
    if (diags.length) {
      const ul = h('ul', 'small');
      for (const d of [...blocking, ...hints]) ul.append(el('li', (d.Blocking ? '必须修复：' : '提示：') + (d.Message || d.Code) + (d.Message && d.Code ? '（' + d.Code + '）' : '')));
      report.append(ul);
    }
    publish.disabled = !rep.Publishable;
  };
  picker.onchange = async () => {
    file = picker.files[0] || null; publish.disabled = true; report.replaceChildren();
    if (!file) return;
    checking = true;
    report.append(el('p', '正在检查…', 'muted small'));
    try { paint(await skillZip('/skills/capabilities/publication-preflight', file)) } catch (x) { fail(x) } finally { checking = false }
  };
  publish.onclick = async () => {
    if (!file || checking) return;
    publish.disabled = true;
    try {
      const rel = await skillZip('/skills/capabilities', file);
      if (rel.Diagnostics) { paint(rel); return }
      let note = rel.Name + ' v' + rel.Version + ' 已发布，等待管理员审核';
      if (share.checked) {
        try { await api('/skills/capabilities/' + encodeURIComponent(rel.CapabilityID), 'PATCH', { Visibility: 'tenant' }) }
        catch (x) { note += '；未能设为空间内可见：' + x.message }
      }
      dlg.close();
      await reload();
      notice(note);
    } catch (x) { publish.disabled = false; fail(x) }
  };
}
route('skills', async r => {
  selected = '';
  const box = h('div', 'page');
  $('content').append(box);
  await renderSkills(box, r);
});
