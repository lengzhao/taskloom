// ---------- Task detail ----------
// The task page (#/task/<ID>): a main column (breadcrumb, title, next step,
// requirements, result, subtasks, questions, timeline, composer) and a
// properties column. The blocks renderNextBar, renderResultCard and
// renderBasisView draw into any container, so the inbox preview shows the
// same operations as this page.
//
// current is the shown task's view and files; earlier holds older timeline
// pages the user asked for, kept while the same task stays open; detailKeep
// keeps the composer (typed text, chosen files) across refreshes of the same
// task until a write of this page succeeds.
let current = null, earlier = { id: '', commits: [], more: false }, detailKeep = null;
// What the next step asks of the viewer when it is theirs.
const MINE_LABEL = { reviewer: '等你验收', addressee: '等你回答问题', owner: '等你安排', assignee: '等你处理' };
// A view read by showTask remembers its file list; a view returned by a write does not.
const filesOf = new WeakMap();

// showTask reads one task and its files; null when it does not exist or the
// viewer may no longer read it.
async function showTask(id) {
  const path = '/tasks/' + encodeURIComponent(id);
  try {
    const [d, files] = await Promise.all([api(path), api(path + '/files')]);
    filesOf.set(d, files);
    return d;
  } catch (e) {
    if (e.status === 404 || e.status === 403) return null;
    throw e;
  }
}
// show repaints the open task page: from a view a write returned (only the
// files are read), or by reading the task again. It does nothing when no task
// page is on screen.
async function show(view) {
  const id = selected;
  if (!id || !document.getElementById('task-page')) return;
  let d = view;
  if (d) filesOf.set(d, await api('/tasks/' + encodeURIComponent(id) + '/files'));
  else d = await showTask(id);
  if (id !== selected) return;
  if (!d) { closeTask(); notice('该任务不存在或你已无权查看'); return }
  paintDetail(d);
}
// older loads the timeline page before the oldest one shown.
async function older() {
  const id = current.d.Task.ID;
  const oldest = (earlier.commits[0] || current.d.Commits[0]);
  const page = await api('/tasks/' + encodeURIComponent(id) + '?before=' + oldest.Sequence);
  if (id !== selected) return;
  earlier = { id, commits: page.Commits.concat(earlier.commits), more: !!page.Earlier };
  paintDetail(current.d);
}
// settle shows what a write to task id (fixed before the request) returned:
// that task's list row is re-read, the page renders from the answer. 204
// means the task left the caller's view.
async function settle(view, id) {
  await refresh([id]);
  await afterWrite(view, id);
}
// afterWrite touches the page only while task id's own page is still shown;
// a write that finishes after the user moved on leaves that page alone.
async function afterWrite(view, id) {
  if (accessDropped) return;
  if (selected !== id || parseRoute(location.hash).id !== id) {
    notice(view ? '已保存' : '该任务已不在你的可见范围内', { ok: !!view });
    return;
  }
  detailKeep = null;
  if (!view) { closeTask(); render(); notice('该任务已不在你的可见范围内'); return }
  if (view.Task.ID !== id) { await navigate(formatRoute('task', view.Task.ID)); return }
  await show(view);
}

// makeContext gathers what the blocks of one task need. onDone receives the
// view a write returned (null for 204) after the task's list row is re-read.
function makeContext(d, onDone) {
  const w = d; // the task view carries the snapshot fields too
  const ex = w.Execution;
  const active = w.Position.Status === 'active';
  const path = '/tasks/' + encodeURIComponent(d.Task.ID);
  const files = filesOf.get(d);
  const done = async view => { await refresh([d.Task.ID]); if (onDone) await onDone(view) };
  return {
    d, w, ex, active, path, done,
    files: files ? new Map(files.map(f => [f.ID, f])) : null,
    // Selectors for assignee, participant and addressee; any active task may ask any member.
    candidates: people || [],
    ref: ex ? { ExecutionID: ex.ID } : {},
    async send(route, input) { await done(await api(path + route, 'POST', input)) },
  };
}

// ---------- Page ----------
route('task', async r => {
  const missing = async () => { selected = ''; await navigate('#/inbox', { replace: true }); notice('该任务不存在或你已无权查看') };
  selected = ''; detailKeep = null;
  if (inboxOnly || !taskCache.some(d => d.Task.ID === r.id)) await list();
  if (!r.current()) return;
  if (!taskCache.some(d => d.Task.ID === r.id)) return missing();
  selected = r.id; freshIDs.delete(r.id); render();
  const d = await showTask(r.id);
  if (!r.current()) return;
  if (!d) return missing();
  rememberOpened(d.Task.ID, d.Task.Title);
  paintDetail(d);
});

// goBack returns to the page before this one, or to the inbox when the task
// was the first page opened.
function goBack() {
  if (historyDepth() > 0) history.back();
  else navigate(formatRoute('inbox'));
}

// paintDetail renders a task view on the task page without reading anything.
function paintDetail(d) {
  const id = d.Task.ID;
  if (earlier.id !== id) earlier = { id, commits: [], more: !!d.Earlier };
  // Once older pages are shown, commits that slid off the newest page stay
  // with them, so new activity never leaves a gap in the timeline.
  else if (earlier.commits.length && current?.d.Task.ID === id) {
    const kept = new Set(earlier.commits.map(c => c.ID));
    earlier.commits = earlier.commits.concat(current.d.Commits.filter(c => !kept.has(c.ID)));
  }
  current = { d };
  const ctx = makeContext(d, view => afterWrite(view, id));
  const seen = new Set(d.Commits.map(c => c.ID));
  const commits = earlier.commits.filter(c => !seen.has(c.ID)).concat(d.Commits);
  ctx.commits = new Map(commits.map(c => [c.ID, c]));
  ctx.more = earlier.commits.length ? earlier.more : !!d.Earlier;

  const composer = keptComposer(ctx);
  ctx.correct = composer?.correct;
  const main = h('div', 'dt-main', renderCrumb(ctx), renderTitle(ctx));
  renderWait(main,d,id);
  const audit = isGoal(d) && d.Result;
  const actions = () => renderNextBar(main, d, { onDone: view => afterWrite(view, id) });
  if (!audit || !d.CanReview) actions();
  if (audit) renderGoalAudit(main, d, commits, ctx.more);
  else {
    main.append(sec('任务要求'));
    renderBasisView(main,d);
    main.append(sec('当前结果'));
    renderResultCard(main, d);
  }
  if (audit && d.CanReview) actions();
  main.append(...[renderPlan(ctx), renderQuestions(ctx), renderTimeline(ctx, commits), composer?.node].filter(Boolean));
  const page = h('div', 'dt', main, renderProps(ctx));
  page.id = 'task-page';
  const old = document.getElementById('task-page');
  if (old) old.replaceWith(page); else $('content').replaceChildren(page);
}
const sec = (text, extra) => h('h3', 'dt-sec', text, extra ? el('span', ' · ' + extra, 'muted') : null);

function renderGoalAudit(main, d, commits, more) {
  const kids = d.Children || [];
  const summary = ['completed', 'active', 'cancelled'].map((status, i) =>
    ['完成', '进行中', '取消'][i] + ' ' + kids.filter(k => k.Status === status).length);
  const criteria = h('div', null, sec('目标与验收标准'));
  renderBasisView(criteria, d);
  if (kids.length) criteria.append(el('p', '可见直接子任务 · ' + summary.join(' · '), 'muted small'));
  if (d.HiddenChildren) criteria.append(el('p', '部分子任务不可见，请核实交付证据。', 'muted small'));
  const result = h('div', null, sec('当前交付', ACCEPTANCE_LABEL[d.Position.Acceptance]));
  renderResultCard(result, d);
  main.append(h('section', 'goal-audit', criteria, result));
  const previous = commits.filter(c => c.Kind === 'review.rejected' && c.RefID !== d.Result.CommitID);
  if (previous.length) {
    const history = h('details', 'goal-reviews', el('summary', '此前退回意见（已加载 ' + previous.length + ' 条）'));
    for (const c of previous) history.append(h('p', null, who(c.Author) + ' · ' + time(c.CreatedAt) + ' · ' + c.Body + ' ', resultLink(d.Task.ID, c.RefID)));
    main.append(history);
  }
  if (more) main.append(el('p', '更早的记录可在时间线中加载。', 'muted small'));
}

// Project → direct parent (if visible) → current task.
function renderCrumb({ d, w }, { back: withBack = true } = {}) {
  const back = withBack ? el('button', '← 返回', 'link') : null;
  if (back) { back.type = 'button'; back.onclick = goBack }
  const p = projects.find(p => p.ID === d.Task.ProjectID);
  const parts = [];
  if (p) { const a = el('a', p.Name); a.href = formatRoute('project', p.ID); parts.push(a) } else parts.push(el('span', '未归属项目'));
  if (w.Parent) { const a = el('a', w.Parent.Title); a.href = formatRoute('task', w.Parent.TaskID); parts.push(a) }
  const current = el('span', d.Task.Title, 'dt-current');
  current.setAttribute('aria-current', 'page');
  current.title = d.Task.Title;
  parts.push(current);
  const no = el('span', d.Task.ID.slice(0, 8), 'dt-id'); no.title = d.Task.ID;
  const crumb = h('nav', 'dt-crumb', back, back ? el('span', '/', 'muted') : null);
  crumb.setAttribute('aria-label', '位置');
  parts.forEach((x, i) => { if (i) crumb.append(el('span', '›', 'muted')); crumb.append(x) });
  crumb.append(no);
  return crumb;
}
function renderTitle({ d, w }) {
  return h('div', 'dt-title', el('h2', d.Task.Title), pill(stateOf(w.Position, w.Assignee)),
    w.Position.WaitingOnSubtasks ? el('span', '等待子任务', 'pill blocked') : null);
}

// ---------- Next step ----------
// renderNextBar draws the next step and what the viewer can do about it. In
// compact form (the inbox preview) the submit and assign forms fold into
// details, and the open questions, which the task
// page shows in their own places, are drawn in the bar.
function renderNextBar(container, view, { compact = false, onDone } = {}) {
  const ctx = makeContext(view, onDone);
  const { d, w, active } = ctx;
  // The view itself says whether the next step is the viewer's, judged as for a list row.
  const mine = w.ForMe ? w.NextActor : '';
  const panel = h('div', 'next' + (mine ? ' mine' : ''));
  let title;
  if (w.Position.Status === 'completed') title = w.Position.Acceptance === 'none' ? '已完成：结果已提交（免验收），需要返工请新建任务' : '已完成：结果与验收已满足，需要返工请新建任务';
  else if (w.Position.Status === 'cancelled') title = '已取消，需要继续时请新建任务';
  else if (w.Position.WaitingOnSubtasks && !w.NextActor) {
    // Blocked is a wait cause, not a step: the work is still this task's, only delivery waits.
    const kids = (w.Children || []).filter(c => c.Status !== 'cancelled');
    const done = kids.filter(c => c.Status === 'completed').length;
    title = '阻塞：等待子任务结束' + (kids.length ? `（可见 ${done}/${kids.length}）` : '');
  }
  else if (w.NextActor) title = mine ? '下一步：' + MINE_LABEL[mine] : '下一步等待：' + ACTOR_LABEL[w.NextActor];
  else title = '暂无需要处理的事项';
  const head = h('div', 'next-head', el('strong', title));
  const actions = h('div', 'actions');
  panel.append(head);
  if (w.Questions?.length) panel.append(el('p', '有待回答的问题，回答前任务不能完成。', 'muted small'));
  else if (w.Position.Waiting) panel.append(el('p', w.Position.Waiting, 'muted small'));
  if (active && w.Blocked?.review) panel.append(el('p', '暂不能验收：' + w.Blocked.review.Message, 'muted small'));
  // The worker otherwise only sees the submit form vanish, e.g. while a question is open and the title names the addressee.
  // A claim is the next move when one is open; the old execution's submit block is moot then.
  if (active && !w.CanOpen && w.Blocked?.submit) panel.append(el('p', '暂不能提交结果：' + w.Blocked.submit.Message, 'muted small'));

  if (compact && questionBoxes(ctx, panel)) panel.classList.add('mine');
  // Only people sign in here; Agents work through the API.
  if (w.CanOpen) actions.append(button('开始处理', () => ctx.send('/start', {}), 'primary'));
  const agents = delegationAgents(ctx);
  if (agents.length === 1) {
    actions.append(button('交给 ' + displayMember(agents[0]), () => delegateToAgent(ctx, agents[0]), compact ? 'primary' : ''));
  } else if (agents.length) {
    const pick = agentPicker(agents, '交给 Agent');
    pick.onchange = handle(() => {
      const target = agents[pick.selectedIndex - 1];
      pick.selectedIndex = 0;
      if (target) return delegateToAgent(ctx, target);
    });
    actions.append(pick);
  }
  if (agents.length) panel.append(el('p', '转交后由 Agent 认领，未提交的草稿不会转交。', 'muted small'));
  if (w.CanSubmit) {
    const body = textarea('Body', false, '填写本次任务的处理结果；也可以只交付文件或链接');
    const extra = attachInputs();
    const replacing = !!w.Result;
    // The owner handling their own task has nobody to accept it: submitting completes it
    // and closes what they were asked; only questions to others still hold it.
    const label = d.Task.Owner === w.Viewer && !w.Questions?.some(q => q.Addressee !== d.Task.Owner) ? '提交并完成' : replacing ? '替换结果' : '提交结果';
    const form = h('form', null, field(replacing ? '新的处理结果（会替换当前结果）' : '提交处理结果', body), extra.node, h('div', 'actions', el('button', label, replacing ? '' : 'primary')));
    form.onsubmit = handle(async () => { await ctx.send('/results', { ...ctx.ref, Body: body.value, ...await extra.collect(ctx.path, body.value) }); });
    panel.append(replacing ? h('details', null, el('summary', '替换已提交的结果'), form) : compact ? h('details', null, el('summary', '提交处理结果'), form) : form);
  }
  // Review is the current reviewer’s decision; it lives here, next to the result summary.
  if (w.CanReview && w.Result && w.Review?.Outcome === 'pending') {
    panel.classList.add('mine');
    const reason = el('input');
    reason.placeholder = '验收意见（不通过时必填）';
    reason.setAttribute('aria-label', '验收意见');
    const res = w.Result;
    const verdict = outcome => {
      if (outcome === 'rejected' && !reason.value.trim()) { reason.focus(); throw Error('验收不通过时请写明需要修改的地方') }
      return ctx.send('/review', { CommitID: res.CommitID, Outcome: outcome, Reason: reason.value });
    };
    // The owner's own result completes on submit, so a pending result is always someone else's.
    panel.append(h('div', 'next-review', el('label', '验收当前结果'), reason));
    actions.append(button('验收通过', () => verdict('approved'), 'primary'), button('不通过，退回修改', () => verdict('rejected'), 'danger'));
    const reviewers = w.Viewer === d.Task.Owner ? myAgents().filter(a => a.Subject !== w.ResultCommit?.Author) : [];
    if (reviewers.length) {
      const pick = agentPicker(reviewers, '转交 Agent 验收');
      pick.onchange = handle(() => {
        const agent = reviewers[pick.selectedIndex - 1];
        pick.selectedIndex = 0;
        if (!agent) return;
        return confirmThen('将本次验收交给 ' + displayMember(agent) + '？该 Agent 可通过或退回当前结果。你仍是负责人，新结果由你验收。', async () => {
          await ctx.send('/review/delegate', { CommitID: res.CommitID, Agent: agent.Subject });
          notice('已将本次验收交给 ' + displayMember(agent), { ok: true });
        });
      });
      actions.append(pick);
    }
  }
  // Assigning an executor is the owner's next step when nobody is assigned yet.
  // Assigning stays open while blocked on subtasks: only delivery waits, the work may start.
  if (w.CanAssign && active && !w.Assignee && (w.NextActor === 'owner' || w.Position.WaitingOnSubtasks)) {
    panel.classList.add('mine');
    const form = assignForm(ctx, '选择处理人');
    panel.append(compact && form.tagName === 'FORM' ? h('details', null, el('summary', '分配处理人'), form) : form);
  }
  if (!compact) {
    const jump = (text, sel) => { const l = el('button', text, 'link'); l.type = 'button'; l.onclick = () => document.querySelector(sel)?.scrollIntoView({ block: 'start', behavior: 'smooth' }); panel.append(h('p', 'small', l)) };
    if (mine === 'addressee' && w.Questions?.length) jump('↓ 到下方回答问题', '.dt-questions');
  }
  if (actions.children.length) head.append(actions);
  container.append(panel);
  return panel;
}

// ---------- Questions ----------
// Open requests for input. Only the person each question was asked of gets an
// answer box; the task is then in their "等你处理". questionBoxes appends one
// box per question and says whether one waits on the viewer.
function questionBoxes(ctx, parent) {
  const qs = ctx.w.Questions || [];
  let mine = false;
  for (const q of qs) {
    // The snapshot carries who asked, what and when.
    const canAnswer = q.Addressee === viewer.Subject;
    mine = mine || canAnswer;
    const box = h('div', 'result',
      el('div', who(q.Asker) + ' 问 ' + (q.Addressee === ctx.d.Task.Owner ? '负责人 ' : '') + who(q.Addressee) + ' · ' + time(q.AskedAt), 'muted small'),
      el('p', q.Body));
    const opts = optionList(q);
    if (opts.length && !canAnswer) {
      box.append(el('div', '选项：' + opts.map(o => o === q.Recommended ? o + '（推荐）' : o).join(' / '), 'muted small'));
    }
    if (canAnswer) {
      const answerWith = text => ctx.send('/questions/' + encodeURIComponent(q.ID) + '/answer', { Body: text });
      // One click answers with a ready answer; the recommended one leads as the primary button.
      if (opts.length) box.append(h('div', 'actions', ...opts.map(o => o === q.Recommended
        ? button(o + '（推荐）', () => answerWith(o), 'primary')
        : button(o, () => answerWith(o)))));
      const body = textarea('Body', true, opts.length ? '或自由回答，回答后处理人可在任务中查看' : '回答后处理人可在任务中查看');
      const f = h('form', null, body, h('div', 'actions', el('button', '回答', opts.length ? '' : 'primary')));
      f.onsubmit = handle(() => ctx.send('/questions/' + encodeURIComponent(q.ID) + '/answer', { Body: body.value }));
      box.append(f);
    }
    // The asker may withdraw a question and the owner may release the task from it.
    if (!canAnswer && (q.Asker === viewer.Subject || ctx.d.Task.Owner === viewer.Subject)) {
      const reason = el('input'); reason.required = true; reason.placeholder = '关闭理由，例如：已从其他渠道确认';
      reason.setAttribute('aria-label', '关闭理由');
      const f = h('form', null, h('details', null, el('summary', '不再需要回答？关闭问题'), reason, h('div', 'actions', el('button', '关闭问题'))));
      f.onsubmit = handle(() => ctx.send('/questions/' + encodeURIComponent(q.ID) + '/close', { Reason: reason.value }));
      box.append(f);
    }
    parent.append(box);
  }
  return mine;
}
// optionList puts the recommended ready answer first.
function optionList(q) {
  const opts = q.Options || [];
  return q.Recommended ? [q.Recommended, ...opts.filter(o => o !== q.Recommended)] : opts;
}
function renderQuestions(ctx) {
  if (!ctx.w.Questions?.length) return null;
  const box = h('section', 'dt-questions', sec('提问', ctx.w.Questions.length + ' 个待回答'));
  if (questionBoxes(ctx, box)) box.classList.add('mine');
  return box;
}

function memberSelect(members, placeholder) {
  const select = el('select'); select.required = true;
  const empty = el('option', placeholder); empty.value = ''; empty.disabled = true; empty.selected = true;
  select.append(empty);
  for (const m of members) {
    const option = el('option', memberLabel(m) + (m.Kind === 'agent' ? ' · Agent' : ' · 用户'));
    option.value = m.Subject;
    select.append(option);
  }
  return select;
}

function canHandover({ active, w }) {
  return active && w.CanAssign && w.Assignee && (!w.Result || w.Review?.Outcome === 'rejected');
}

function agentGroup(agent) {
  if (agent.OwnerID === viewer.Subject) return '我的 Agent';
  return agent.OwnerID ? '其他人的 Agent' : '公共 Agent';
}

function delegationAgents(ctx) {
  if (!canHandover(ctx) || ctx.w.Assignee !== ctx.w.Viewer) return [];
  const shared = [], others = [];
  for (const m of people || []) {
    if (m.Kind !== 'agent' || m.OwnerID === viewer.Subject) continue;
    (m.OwnerID ? others : shared).push(m);
  }
  return [...myAgents(), ...shared, ...others];
}

function agentPicker(agents, label) {
  const pick = el('select');
  pick.setAttribute('aria-label', label);
  pick.append(new Option(label, ''));
  let group;
  for (const a of agents) {
    const name = agentGroup(a);
    if (group?.label !== name) {
      group = el('optgroup');
      group.label = name;
      pick.append(group);
    }
    group.append(new Option(memberLabel(a), a.Subject));
  }
  return pick;
}

async function delegateToAgent(ctx, target, message = '') {
  await ctx.send('/assign', { Subject: target.Subject, Delegate: true, Message: message });
  const other = target.OwnerID && target.OwnerID !== viewer.Subject;
  notice('已交给 ' + displayMember(target) + (other ? '，是否自动启动取决于其接单规则。' : '，可在任务详情查看认领进度。'), { ok: true });
}

function assignForm(ctx, text) {
  const members = ctx.candidates;
  if (!members.length) return el('p', '暂无可分配的用户或 Agent。请联系管理员登记并启用成员，然后刷新页面。', 'muted');
  const input = memberSelect(members, '请选择用户或 Agent');
  const f = h('form', null, field(text, searchable(input)), h('div', 'actions', el('button', '分配', 'primary')));
  f.onsubmit = handle(() => ctx.send('/assign', { Subject: input.value }));
  return f;
}

// ---------- Result ----------
// renderResultCard shows the current result: author and time, the text
// (long text folded), attachments and the review outcome and comment.
function renderResultCard(container, view) {
  const card = h('div', 'dt-result');
  container.append(card);
  const draw = () => {
    const { w, files, path } = makeContext(view);
    if (!w.Result) {
      card.replaceChildren(el('p', '还没有提交结果。处理人明确提交后会显示在这里；普通评论不算交付。', 'muted'));
      return;
    }
    const outcome = w.Review ? (OUTCOME_LABEL[w.Review.Outcome] || w.Review.Outcome) : '免验收';
    const c = w.ResultCommit;
    card.replaceChildren(...[
      h('div', 'meta muted small', c ? el('span', who(c.Author) + ' · ' + time(c.CreatedAt)) : null, el('span', outcome, 'pill' + (w.Review?.Outcome === 'approved' ? ' done' : w.Review?.Outcome === 'pending' ? ' review' : '')), c ? resultLink(view.Task.ID, c.ID) : null),
      c?.Body ? folded(c.Body) : null,
      c ? attachmentsView(c, files, path) : null,
      w.Review?.Reviewer ? el('span', '验收人：' + who(w.Review.Reviewer), 'muted small') : null,
      w.Review?.Reason ? el('p', '验收意见：' + w.Review.Reason, 'dt-reason') : null].filter(Boolean));
  };
  draw();
  // A view returned by a write carries no file list; names follow once read.
  if (view.ResultCommit?.Files?.length && !filesOf.has(view)) {
    api('/tasks/' + encodeURIComponent(view.Task.ID) + '/files').then(files => { filesOf.set(view, files); if (card.isConnected) draw() }, () => {});
  }
  return card;
}

// attachInputs picks files to upload and links to attach. The chosen files are
// listed and can be removed one by one. Everything that can be checked here
// (count, empty files, link shape) is checked before any upload; files are
// uploaded when the form is sent, and an upload stays private until the
// form's commit references it. A file already uploaded by a send that then
// failed is reused, not uploaded again, even if it was picked again.
// Count and size limits come from GET /files/limits; the link shape rules
// mirror domain/attachment.
let fileLimits = null;
async function limits() { return fileLimits ||= await api('/files/limits') }
function attachInputs() {
  const picker = el('input'); picker.type = 'file'; picker.multiple = true; picker.hidden = true;
  const chosen = new Map();   // file key -> File, in pick order
  const uploaded = new Map(); // file key -> uploaded file ID
  const fileKey = f => f.name + '\n' + f.size + '\n' + f.lastModified;
  const list = el('ul', undefined, 'attachments chosen');
  const add = el('button', '选择文件…'); add.type = 'button'; add.onclick = () => picker.click();
  const count = el('span', '', 'muted small');
  const render = () => {
    list.replaceChildren(...[...chosen].map(([k, f]) => {
      const x = el('button', '移除', 'link small'); x.type = 'button';
      x.onclick = () => { chosen.delete(k); render() };
      return h('li', null, '📎 ' + f.name + ' ', el('span', size(f.size) + ' ', 'muted small'), x);
    }));
    count.textContent = (chosen.size ? ' 已选 ' + chosen.size + ' 个' : '') + (fileLimits ? '（最多 ' + fileLimits.MaxFiles + ' 个，单个不超过 ' + size(fileLimits.MaxBytes) + '）' : '');
  };
  limits().then(render, () => {});
  picker.onchange = () => { for (const f of picker.files) chosen.set(fileKey(f), f); picker.value = ''; render() };
  render();
  const links = textarea('Links', false, '每行一个链接：https://… 后面可空格加标题；只保存链接，不保存页面内容');
  links.style.minHeight = '44px';
  const files = h('div', null, h('div', null, add, count), list, picker);
  const node = h('details', 'attach', el('summary', '附件与链接'), h('div', 'attach-files', el('div', '文件', 'attach-label'), files), field('链接', links));
  return {
    node, hasDraft: () => chosen.size > 0 || !!links.value.trim(),
    // collect returns the Files and Links to send with body, uploading files
    // first; it refuses an invalid or empty send before any upload.
    async collect(path, body) {
      const out = {};
      const lim = await limits();
      const ls = [];
      for (const line of links.value.split('\n').map(x => x.trim()).filter(Boolean)) {
        const i = line.search(/\s/);
        const l = i < 0 ? { URL: line } : { URL: line.slice(0, i), Title: line.slice(i).trim() };
        let u = null;
        try { u = new URL(l.URL) } catch {}
        if (!u || !/^https?:$/.test(u.protocol) || u.username || u.password || l.URL.length > 2048)
          throw Error('链接格式不对：' + l.URL + '（需以 http:// 或 https:// 开头）');
        if ((l.Title || '').length > 200) throw Error('链接标题太长（最多 200 字）：' + l.Title.slice(0, 20) + '…');
        ls.push(l);
      }
      if (ls.length > lim.MaxLinks) throw Error('链接最多 ' + lim.MaxLinks + ' 个，当前 ' + ls.length + ' 个');
      if (chosen.size > lim.MaxFiles) throw Error('文件最多 ' + lim.MaxFiles + ' 个，当前 ' + chosen.size + ' 个');
      const empty = [...chosen.values()].filter(f => f.size === 0).map(f => f.name);
      if (empty.length) throw Error('空文件不能作为附件：' + empty.join('、'));
      const big = [...chosen.values()].filter(f => f.size > lim.MaxBytes).map(f => f.name + '（' + size(f.size) + '）');
      if (big.length) throw Error('超过单个文件上限 ' + size(lim.MaxBytes) + '：' + big.join('、'));
      if (!body.trim() && !chosen.size && !ls.length) throw Error('请填写内容，或附上文件、链接');
      const ids = [];
      let n = 0;
      for (const [k, file] of chosen) {
        n++;
        if (!uploaded.has(k)) {
          notice('正在上传 ' + file.name + '（' + n + '/' + chosen.size + '）…');
          try { uploaded.set(k, (await upload(path, file)).ID) }
          catch (e) { throw Error('「' + file.name + '」上传失败：' + (e.status === 413 ? '超过文件大小上限' : e.message.trim())) }
        }
        ids.push(uploaded.get(k));
      }
      notice('');
      if (ids.length) out.Files = ids;
      if (ls.length) out.Links = ls;
      return out;
    },
  };
}
function size(n) { return n < 1024 ? n + ' B' : n < 1048576 ? (n / 1024).toFixed(1) + ' KB' : (n / 1048576).toFixed(1) + ' MB' }
// Read authenticated bytes without navigating to uploaded HTML.
async function viewAttachment(file, url) {
  const body = el('div', '正在加载…', 'attachment-body');
  const dialog = openDialog(file.Name, body);
  dialog.node.classList.add('attachment-view');
  const controller = new AbortController();
  dialog.closed.then(() => controller.abort());
  try {
    const response = await fetch(url, { signal: controller.signal, headers: { 'X-Taskloom-Request': '1' } });
    if (!response.ok) return await answer(response);
    const bytes = await response.arrayBuffer();
    if (!dialog.node.open) return;
    const text = new TextDecoder('utf-8', { fatal: true }).decode(bytes);
    if (text.includes('\0')) throw new TypeError();
    body.replaceChildren(/\.(md|markdown)$/i.test(file.Name) ? markdown(text) : el('pre', text));
  } catch (error) {
    body.textContent = error.status ? error.message : '无法预览该附件，请下载查看。';
  }
}

function attachmentsView(c, files, path) {
  if (!c.Files?.length && !c.Links?.length) return null;
  const ul = el('ul', undefined, 'attachments');
  for (const id of c.Files || []) {
    const f = files?.get(id);
    const a = el('a', '下载');
    a.href = prefix + path + '/files/' + encodeURIComponent(id);
    a.download = f ? f.Name : '';
    const view = f && f.Size <= 1024 * 1024
      ? button('查看', () => viewAttachment(f, a.href), 'link') : null;
    ul.append(h('li', null, '📎 ', f ? f.Name : id.slice(0, 8),
      f ? el('span', ' ' + size(f.Size), 'muted small') : null, ' ', view, ' ', a));
  }
  for (const l of c.Links || []) {
    const a = el('a', l.Title || l.URL);
    if (/^https?:\/\//i.test(l.URL)) { a.href = l.URL; a.target = '_blank'; a.rel = 'noopener noreferrer' }
    ul.append(h('li', null, '🔗 ', a, l.Title ? el('span', ' ' + l.URL, 'muted small') : null));
  }
  return ul;
}

// folded shows a long result as its first lines; the full text, rendered as
// Markdown, is one click away here and on the result's own page.
function folded(body) {
  const lines = body.split('\n');
  if (lines.length <= 4 && body.length <= 240) return markdown(body);
  return h('details', null, el('summary', lines.slice(0, 3).join('\n').slice(0, 200) + ' …（展开全文）'), markdown(body));
}
// resultLink opens one result commit on its own page.
function resultLink(taskID, rid) {
  const a = el('a', '单独打开 ↗', 'small');
  a.href = resultRoute(taskID, rid);
  return a;
}

// ownerText turns a task.owner body into words.
function ownerText(c) {
  try { const v = JSON.parse(c.Body); return v.From + ' → ' + v.To + (v.Reason ? '：' + v.Reason : '') } catch { return c.Body }
}


// ---------- Timeline and composer ----------
// Match historical plan entries only against children visible in this view.
function childAddedLine(commit, children) {
  const child = children.get(commit.Body);
  if (!child) return el('p', '子任务详情不可见', 'muted');
  const task = overview.get(child.TaskID);
  return h('p', null, button(child.Title, () => openTask(child.TaskID), 'link'),
    task ? el('span', task.Assignee ? ' · 当前处理人：' + personText(task.Assignee) : ' · 待分配', 'muted small') : null);
}

function renderTimeline({ d, w, path, files, more, correct }, commits) {
  const children = new Map((w.Children || []).map(child => ['新增子任务 ' + child.TaskID, child]));
  const box = h('section', 'dt-timeline', sec('时间线'));
  const byID = new Map(commits.map(c => [c.ID, c]));
  const ul = el('ul', undefined, 'timeline');
  if (more) box.append(h('div', 'actions dt-older', button('加载更早记录', older, 'link')));
  if (!commits.length) ul.append(el('p', '暂无记录', 'muted'));
  for (const c of commits) {
    const li = h('li', c.Kind === 'result' ? 'result' : '',
      h('div', 'who', (KIND_LABEL[c.Kind] || c.Kind) + ' · ' + who(c.Author) + ' · ' + time(c.CreatedAt), c.Kind === 'result' ? ' · ' : null, c.Kind === 'result' ? resultLink(d.Task.ID, c.ID) : null),
      (c.Kind === 'answer' || c.Kind === 'question.closed') && byID.has(c.RefID) ? el('div', (c.Kind === 'answer' ? '回答：' : '关闭的问题：') + byID.get(c.RefID).Body, 'muted small') : null,
      c.Kind === 'plan.changed' ? childAddedLine(c, children) :
      c.Kind === 'result' ? (c.Body ? folded(c.Body) : null) : c.Body || c.Kind !== 'comment' ? el('p', c.Kind === 'task.owner' ? ownerText(c) : c.Body) : null,
      attachmentsView(c, files, path),
      c.RefID && c.Kind === 'comment' ? el('div', '更正：' + (byID.get(c.RefID)?.Body || '').slice(0, 80), 'muted small') : null);
    if (correct && d.CanComment && c.Kind === 'comment' && c.Author === viewer?.Subject) li.append(button('追加更正', () => correct(c), 'link'));
    ul.append(li);
  }
  box.append(ul);
  return box;
}

// keptComposer returns this task's composer, kept from the previous paint
// while nothing it depends on changed, so a refresh never drops a draft.
function keptComposer(ctx) {
  const { d, w, active, candidates } = ctx;
  const sig = [d.Task.ID, delegationAgents(ctx).map(a => a.Subject).join(), d.CanComment, active, d.Task.Owner, (w.Participants || []).join(), candidates.map(m => m.Subject).join()].join('|');
  if (detailKeep?.sig !== sig) detailKeep = { sig, ...(renderComposer(ctx) || {}) };
  return detailKeep.node ? detailKeep : null;
}
// renderComposer is the input at the foot of the timeline: a comment by
// default (with files and links, or as a correction of one's own comment), or
// a question to the owner or any other member while the task is active.
function renderComposer(ctx) {
  const { d, w, active, candidates, path } = ctx;
  let comment = null, ask = null, correct = null;
  if (d.CanComment) {
    const body = textarea('Body', false, '补充说明、纠正方向或提出要求，处理人可在任务中查看；留言不算交付结果');
    const ref = el('input'); ref.name = 'RefID'; ref.type = 'hidden';
    const fixing = el('div', '', 'muted small dt-fixing'); fixing.hidden = true;
    const extra = attachInputs();
    const send = el('button', '发送留言', 'primary');
    const agents = delegationAgents(ctx);
    const pick = agentPicker(agents, '@ 交给 Agent');
    pick.hidden = !agents.length;
    function updateTarget() {
      const target = agents[pick.selectedIndex - 1];
      send.textContent = target ? '发送并交给 ' + displayMember(target) : '发送留言';
      extra.node.hidden = !!target;
    }
    pick.onchange = () => {
      if (pick.value && extra.hasDraft()) {
        pick.selectedIndex = 0;
        notice('请先发送或移除附件和链接，再转交。');
      }
      if (pick.value && body.value === '@') body.value = '';
      updateTarget();
      body.focus();
    };
    body.addEventListener('input', () => {
      if (body.value === '@' && !pick.hidden && !pick.value) {
        pick.focus();
        try { pick.showPicker?.() } catch { /* native select remains available */ }
      }
    });
    comment = h('form', null, field('给处理人留言 / 引导', body), fixing, extra.node, ref, h('div', 'actions', pick, send));
    comment.onsubmit = handle(async () => {
      if (pick.value) return delegateToAgent(ctx, agents[pick.selectedIndex - 1], body.value.trim());
      const v = formdata(comment);
      await settle(await api(path + '/commits', 'POST', { Body: v.Body, RefID: v.RefID, ...await extra.collect(path, v.Body) }), d.Task.ID);
    });
    const undo = button('取消更正', () => { ref.value = ''; fixing.hidden = true; pick.hidden = !agents.length }, 'link');
    correct = c => {
      setMode('comment');
      pick.selectedIndex = 0; pick.hidden = true; updateTarget();
      ref.value = c.ID;
      fixing.replaceChildren('更正：' + (c.Body || '').slice(0, 80) + ' ', undo); fixing.hidden = false;
      body.focus();
      notice('更正将追加新记录，原内容保留。');
      comment.scrollIntoView({ block: 'center' });
    };
  }
  // Ask anyone for input or help. The owner is the default; any other active
  // member joins the task as a participant when asked. Unanswered questions hold completion.
  if (active) {
    const to = el('select'); to.setAttribute('aria-label', '问谁');
    if (d.Task.Owner !== viewer.Subject) { const o = el('option', '负责人 ' + who(d.Task.Owner)); o.value = ''; to.append(o); }
    const joined = new Set(w.Participants || []);
    for (const m of candidates) {
      if (m.Subject === viewer.Subject || m.Subject === d.Task.Owner) continue;
      const o = el('option', memberLabel(m) + (m.Kind === 'agent' ? ' · Agent' : ' · 用户') + (joined.has(m.Subject) ? ' · 参与者' : '')); o.value = m.Subject; to.append(o);
    }
    if (to.children.length) {
      const body = textarea('Body', true, '说明问题、为什么卡住、需要对方做什么');
      ask = h('form', null, field('问谁', searchable(to)), field('问题', body),
        el('p', '可问任一成员；对方不在任务中时会自动加为参与者。未回答前任务不能完成。', 'muted small'),
        h('div', 'actions', el('button', '提问', 'primary')));
      ask.onsubmit = handle(async () => { await settle(await api(path + '/questions', 'POST', { Body: body.value, Addressee: to.value }), d.Task.ID) });
    }
  }
  if (!comment && !ask) return null;
  const tabs = h('div', 'seg'); tabs.setAttribute('role', 'group'); tabs.setAttribute('aria-label', '输入类型');
  const modes = [['comment', '留言', comment], ['ask', '提问', ask]].filter(m => m[2]);
  const btns = modes.map(([m, t]) => { const b = el('button', t); b.type = 'button'; b.onclick = () => setMode(m); tabs.append(b); return [m, b] });
  function setMode(mode) {
    for (const [m, , form] of modes) form.hidden = m !== mode;
    for (const [m, b] of btns) { b.classList.toggle('on', m === mode); b.setAttribute('aria-pressed', String(m === mode)) }
  }
  setMode(modes[0][0]);
  const node = h('section', 'dt-composer', modes.length > 1 ? tabs : null, comment, ask);
  return { node, correct };
}

// ---------- Requirements ----------
function renderBasisView(container, d) {
  const box = h('div', 'dt-basis',
    el('p', d.Task.Goal || '未填写', d.Task.Goal ? '' : 'muted'),
    el('p', '验收标准：' + (d.Task.Criteria || '未填写：由验收人判断'), 'muted small'));
  container.append(box);
  return box;
}

// ---------- Subtasks ----------
function renderPlan(ctx) {
  const { d, w } = ctx;
  const manage = w.CanSplit;
  if (!w.Parent && !w.Children?.length && !w.HiddenChildren && !manage) return null;
  const kids = w.Children || [];
  const req = kids.filter(c => c.Status !== 'cancelled');
  const open = id => () => openTask(id);
  const status = t => pill(stateOf({ Status: t.Status, State: t.State }, overview.get(t.TaskID)?.Assignee));
  const plan = document.createDocumentFragment();
  if (w.Parent) {
    const parent = w.Parent;
    plan.append(h('section', 'dt-plan', sec('父任务'),
      h('ul', 'dt-kids', h('li', null, button(parent.Title, open(parent.TaskID), 'link'), status(parent)))));
  }
  const box = h('section', 'dt-plan');
  if (kids.length || w.HiddenChildren) {
    box.append(sec('子任务', req.length ? `完成 ${req.filter(c => c.Status === 'completed').length}/${req.length}` : ''));
  }
  const ul = el('ul', undefined, 'dt-kids');
  for (const c of kids) {
    const mode = ACCEPTANCE_LABEL[overview.get(c.TaskID)?.Position.Acceptance];
    ul.append(h('li', null, button(c.Title, open(c.TaskID), 'link'), status(c), el('span', mode || '', 'muted small')));
  }
  if (ul.children.length) box.append(ul);
  if (w.HiddenChildren) box.append(el('p', '另有你无权查看的子任务。', 'muted small'));
  // One command creates the subtask, places it under this task and, when
  // chosen, assigns it, atomically; the new-task dialog carries the subtask fields.
  if (manage) box.append(h('div', 'actions', button('+ 新建子任务', () => openCreateTask({ parentID: d.Task.ID, projectID: d.Task.ProjectID || '' })),
    el('span', '子任务完成或取消后才能提交父任务结果。', 'muted small')));
  if (box.children.length) plan.append(box);
  return plan;
}

// ---------- Properties ----------
// The properties column: owner (handover), handler (reassign, execution),
// participants, project (move), tags (edit), acceptance mode, and the task
// controls at the foot.
function renderProps(ctx) {
  const { d, w, ex, active, path, candidates } = ctx;
  const prop = (label, ...body) => h('div', 'dt-prop', el('div', label, 'dt-prop-label'), ...body);
  const side = h('aside', 'dt-side');
  side.setAttribute('aria-label', '任务属性');

  // Owner. Handover: responsibility and review move to another member; the handler and work stay.
  const owner = prop('负责人', el('div', who(d.Task.Owner), 'dt-prop-value'));
  const newOwners = candidates.filter(m => m.Subject !== d.Task.Owner);
  if (w.CanManage && newOwners.length) {
    const to = memberSelect(newOwners, '选择新的负责人'), reason = el('input');
    reason.placeholder = '更换原因（可选）'; reason.maxLength = 2000;
    const form = h('form', null, field('新的负责人', searchable(to)), field('原因', reason), h('div', 'actions', el('button', '更换负责人')));
    form.onsubmit = handle(() => confirmThen('更换后，' + to.value + ' 成为负责人并负责验收；你仍可查看任务。继续？', async () => {
      await settle(await api(path + '/owner', 'POST', { Owner: to.value, SeenOwner: d.Task.Owner, Reason: reason.value }), d.Task.ID);
      notice('负责人已更换为 ' + to.value, { ok: true });
    }));
    owner.append(h('details', null, el('summary', '更换负责人'), form));
  }
  side.append(owner);

  // Handler, its execution and the latest progress.
  const handler = prop('处理人', el('div', w.Assignee ? personText(w.Assignee) : '待分配', 'dt-prop-value'));
  if (active && w.Position.State === 'executing' && myAgents().some(a => a.Subject === w.Assignee)) {
    const claimed = ex?.Writable && ex.Subject === w.Assignee;
    handler.append(el('div', claimed ? 'Agent 已认领' : '等待 Agent 认领', 'small muted'));
  }
  if (ex && ex.Subject === w.Assignee && (ex.Writable || !active)) {
    handler.append(el('div', execLabel(ex, w.Position) + (ex.CredentialID ? '' : ' · 人工处理'), 'small muted'));
    if (ex.ProgressAt && !ex.ProgressAt.startsWith('0001')) handler.append(el('div', '最近进展 ' + ago(ex.ProgressAt) + '（' + time(ex.ProgressAt) + '）', 'small muted'));
  }
  // A rejected result returns work to the executor; the owner may also hand it to someone else.
  if (canHandover(ctx)) {
    // The owner of the handling Agent may take its work over in one step.
    if (myAgents().some(a => a.Subject === w.Assignee)) handler.append(h('div', 'actions', button('我来接手', () => confirmThen('接手后由你处理并提交结果，' + who(w.Assignee) + ' 当前的执行随即失效。继续？', () => ctx.send('/assign', { Subject: viewer.Subject })))));
    handler.append(h('details', null, el('summary', '更换处理人（用户或 Agent）'), assignForm(ctx, '选择新的处理人')));
  }
  side.append(handler);

  // Participants may be asked questions besides the owner; the snapshot lists them.
  // The owner holds every right on the task, so it is never listed or offered as a participant.
  const joined = (w.Participants || []).filter(s => s !== d.Task.Owner);
  if (w.CanManage || joined.length) {
    const set = (subject, present) => async () => { await settle(await api(path + '/participants', 'POST', { Subject: subject, Present: present }), d.Task.ID) };
    const ul = el('ul', undefined, 'dt-people');
    for (const s of joined) {
      const span = el('span', personText(s)); span.title = s; const li = h('li', null, span);
      if (w.CanManage) li.append(' ', button('移出', () => confirmThen('移出后不能再向对方提问。继续？', set(s, false)), 'link'));
      ul.append(li);
    }
    const box = prop('参与者', joined.length ? ul : el('p', '暂无参与者；被提问或被分配的人会自动加入。', 'muted small'));
    if (w.CanManage) {
      const input = memberSelect(candidates.filter(m => !joined.includes(m.Subject) && m.Subject !== d.Task.Owner), '请选择用户或 Agent');
      const f = h('form', null, field('加入参与者', searchable(input)), h('div', 'actions', el('button', '加入任务')));
      f.onsubmit = handle(() => set(input.value, true)());
      box.append(h('details', null, el('summary', '加入参与者'), f));
    }
    side.append(box);
  }

  // A task's project is chosen when it is created and never changes.
  const p = projects.find(p => p.ID === d.Task.ProjectID);
  side.append(prop('项目', el('div', p?.Name || '未归属', 'dt-prop-value')));

  // Tags only classify; the owner or an administrator (who may edit) changes them.
  // A goal is the owner's statement, kept as the built-in tag: shown and
  // changed here, apart from the tags that classify.
  if (isGoal(d) || w.CanManage) {
    const goalBox = prop('目标', isGoal(d) ? el('span', '目标', 'pill goal') : el('div', '不是目标', 'muted'));
    if (w.CanManage) goalBox.append(h('div', 'actions', button(isGoal(d) ? '取消目标' : '设为目标', async () => {
      await settle(await api(path + '/tags', 'POST', isGoal(d) ? { Remove: [GOAL_TAG] } : { Add: [GOAL_TAG] }), d.Task.ID);
    }, 'link')));
    side.append(goalBox);
  }
  const plain = (d.Task.Tags || []).filter(id => id !== GOAL_TAG);
  const tagBox = prop('标签', plain.length ? h('div', 'meta', ...tagPills(plain)) : el('div', '无', 'muted'));
  if (w.CanManage && plainTags().length) {
    const picker = tagPicker(plain);
    tagBox.append(h('details', null, el('summary', '编辑标签'), picker.node, h('div', 'actions', button('保存标签', async () => {
      const now = new Set(picker.value()), was = new Set(plain);
      await settle(await api(path + '/tags', 'POST', { Add: [...now].filter(x => !was.has(x)), Remove: [...was].filter(x => !now.has(x)) }), d.Task.ID);
    }, 'primary'))));
  }
  side.append(tagBox);

  side.append(prop('验收方式', el('div', ACCEPTANCE_LABEL[w.Position.Acceptance] || '—', 'dt-prop-value')));

  if (w.CanManage) {
    const controls = h('div', 'actions');
    if (active) controls.append(button('取消任务', async () => {
      const reason = await promptDialog({title:'取消任务', label:'取消原因（必填，将写入时间线）', required:true});
      if (reason === null) return;
      if (!reason.trim()) throw new Error('请填写取消原因');
      await confirmThen('取消后处理人不能再提交结果，任务不能重开。确认取消？', () => ctx.send('/cancel', {Reason:reason.trim()}));
    }, 'danger'));
    if (controls.children.length) side.append(h('div', 'dt-prop dt-control', el('div', '任务控制', 'dt-prop-label'), controls));
  }
  return side;
}

// A replacement carries the revision read when this editor opened.
function renderWait(main,d,id) {
  const w=d.Wait;
  if (!w && !d.CanWait) return;
  const box=h('div','panel');
  if (w) {
    box.append(el('strong','等待中 · '+w.Reason),el('p',who(w.CreatedBy)+' · '+ago(w.CreatedAt),'small muted'));
    for(const target of w.Tasks||[]) {
      const row=taskCache.find(x=>x.Task.ID===target);
      const a=el('a',row ? row.Task.Title+' · '+(row.Wait?'等待中':row.Position.Status) : target);
      a.href=formatRoute('task',target);
      box.append(h('div',null,a));
    }
    if(w.Hidden) box.append(el('p','另有 '+w.Hidden+' 个无权查看的依赖'));
  }
  const save=async body=> {
    const target=d.CanReview ? {ResultID:d.Result.CommitID} : {};
    const view=await api('/tasks/'+id+'/wait','PUT',{ExpectedVersion:d.WaitVersion,...target,...body});
    await afterWrite(view,id);
  };
  if(d.CanWait || d.CanClearWait) {
    const actions=h('div','actions');
    if(d.CanWait && !w?.Hidden) actions.append(button(w?'修改等待条件':'设置等待',()=>{
      const reason=textarea('Reason',false,'可选，说明依赖原因');
      reason.value=w?.Reason||'';
      const ids=textarea('Tasks',true,'至少输入一个依赖任务 ID，多个用逗号或换行分隔。需要答复请用提问');
      ids.value=(w?.Tasks||[]).join('\n');
      const error=el('p','','form-error');
      const form=h('form',null,field('等待原因（可选）',reason),field('依赖任务（必填）',ids),error,el('button','保存等待条件','primary'));
      const dlg=openDialog('设置等待',form);
      form.onsubmit=handle(async()=>{
        try{await save({Reason:reason.value,Tasks:ids.value.split(/[\s,，]+/).filter(Boolean)});dlg.close()}
        catch(e){error.textContent=e.message}
      });
    },'link'));
    if(w && d.CanClearWait) actions.append(button('解除等待',()=>save({Clear:true}),'primary'));
    if(w && d.CanClearWait && d.CanComment) actions.append(button(d.CanReview?'留言并恢复验收':'留言并恢复执行',()=>{
        const body=textarea('Message',true,'向处理人说明下一步');
        const error=el('p','','form-error');
        const form=h('form',null,body,error,el('button','发送并解除等待','primary'));
        const dlg=openDialog('留言并恢复执行',form);
        form.onsubmit=handle(async()=>{
          try{await save({Clear:true,Message:body.value});dlg.close()}
          catch(e){error.textContent=e.message}
        });
      },'link'));
    box.append(actions);
  }
  main.append(box);
}
