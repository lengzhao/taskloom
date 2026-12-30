// ---------- Issued credential (shared with #/agent-setup) ----------
// issuedCredentialView shows a freshly issued credential: the plaintext once
// (copy or download taskloom-credential.json) or, on an idempotent replay,
// only its ID. onRevoke revokes this one credential; null hides the button
// (an Agent's owner and people revoke their one credential elsewhere).
function issuedCredentialView(issued, input, onRevoke) {
  const view = h('div', 'issued-credential');
  if (!issued.Secret) view.append(el('p', '这次请求已签发过凭证，明文不能重新读取。请重新签发，新凭证会替换它。', 'muted'));
  else {
    const secret = el('textarea'); secret.readOnly = true; secret.value = issued.Secret; secret.autocomplete = 'off';
    const download = () => {
      const blob = new Blob([JSON.stringify({ ...input, ID: issued.ID, Secret: issued.Secret, Server: location.origin + prefix }, null, 2)], { type: 'application/json' });
      const url = URL.createObjectURL(blob), a = el('a'); a.href = url; a.download = 'taskloom-credential.json'; a.click(); setTimeout(() => URL.revokeObjectURL(url), 1000);
    };
    view.append(el('p', '请立即复制或下载并妥善保管。离开本页后将不再展示明文；签发会替换该成员原有的凭证。', 'muted'), field('本次生成的凭证', secret),
      h('div', 'actions', button('复制凭证', async () => { await navigator.clipboard.writeText(issued.Secret); notice('凭证已复制', { ok: true }) }), button('下载凭证文件', download)));
  }
  view.append(el('p', '凭证编号：' + issued.ID, 'muted small'));
  if (onRevoke) view.append(button('撤销本次凭证', async () => { await onRevoke(); view.replaceChildren(el('p', '凭证已撤销')) }, 'danger'));
  return view;
}

// ---------- Members and Agents (#/members) ----------
// Administrators only. Each active member's row issues its credential
// (issueControls, shared with #/agent-setup) and shows it in the row's slot.
// The page never keeps an issued credential beyond the visit: leaving it, or
// any repaint, drops the secret and the rows' pending issue retries.
async function paintMembers(box, r, preselect = '') {
  const members = await api('/admin/members');
  if (!box.isConnected || (r && !r.current())) return;
  box.replaceChildren(); // Never retain a previously issued secret across reloads.
  const reload = async (select = '') => { await paintMembers(box, r, select) };
  box.append(pageHead('成员与 Agent'), el('p', '在成员行右侧签发凭证（默认 365 天）。每个成员只保留一张，签发新的会立即作废旧的；Agent 的一张凭证对应一个运行实例，重新签发后旧执行端下次请求即被拒绝。改密码不影响已签发的凭证。', 'muted small'));

  // Registered members.
  const pendingIssue = new Map(); // the last unanswered issue request per member
  const directoryBox = h('section', 'panel', el('h3', '已登记成员'));
  for (const m of members) {
    const actions = h('div', 'actions'); actions.style.marginTop = '0';
    if (m.Kind === 'human' && !external(m.Subject)) actions.append(button('设置 / 重置密码', () => openPassword(m.Subject)));
    actions.append(button('改名', async () => {
      const name = await promptDialog({ title: '改名', label: '「' + m.Subject + '」的昵称（最多 64 个字符，留空则显示 ID）', value: m.Name || '', maxlength: 64 });
      if (name === null) return;
      await api('/admin/identities/rename', 'POST', { Subject: m.Subject, Name: name }); people = null; await directory(); await reload();
    }));
    const slot = h('div', 'setup-slot');
    if (m.Active) actions.append(...issueControls({
      confirm: '签发新凭证会立即作废「' + memberLabel(m) + '」原有的凭证（登录不受影响）。继续？',
      path: '/admin/credentials', subject: m.Subject, pending: pendingIssue, slot, extra: { Subject: m.Subject },
      show: () => {}, revoke: issued => api('/admin/credentials/revoke', 'POST', { CredentialID: issued.ID }),
    }));
    if (m.Subject !== viewer.Subject) actions.append(button(m.Active ? '停用' : '启用', () => confirmThen(
      m.Active ? '停用后，该成员将不能访问和处理任务。继续？' : '启用后将恢复仍保留的任务关系。继续？',
      async () => { await api('/admin/members', 'POST', { Subject: m.Subject, Role: m.Role, Active: !m.Active }); await reload() }), m.Active ? 'danger' : ''));
    const row = setupRow(h('div', null, el('strong', memberLabel(m)),
      el('p', (m.Kind === 'agent' ? (m.OwnerID ? 'Agent · 所属人：' + m.OwnerID : '公共 Agent') : '用户') + ' · ' + (m.Role === 'admin' ? '管理员' : '成员') + ' · ' + (m.Active ? '已启用' : '已停用'), 'muted small')), [], [actions], slot);
    if (m.Subject === preselect) setTimeout(() => row.scrollIntoView({ block: 'center' }));
    directoryBox.append(row);
  }
  box.append(directoryBox);

  // Add a member.
  const kind = el('select');
  for (const [value, text] of [['human', '用户'], ['agent', '个人 Agent'], ['public', '公共 Agent']]) { const o = el('option', text); o.value = value; kind.append(o) }
  const id = el('input'); id.required = true; id.maxLength = 128; id.placeholder = '例如 zhangsan 或 assistant-1';
  const displayName = el('input'); displayName.maxLength = 64; displayName.placeholder = '可选，例如 张三；留空则显示标识';
  const initialPassword = el('input'); initialPassword.type = 'password'; initialPassword.autocomplete = 'new-password'; initialPassword.minLength = 8; initialPassword.maxLength = 128; initialPassword.placeholder = '8–128 位';
  const passwordField = field('初始密码', initialPassword);
  const owner = memberSelect(members.filter(m => m.Kind === 'human' && m.Active), '请选择所属用户');
  const ownerField = field('Agent 所属用户', searchable(owner));
  function chooseKind() { ownerField.hidden = kind.value !== 'agent'; owner.required = kind.value === 'agent'; passwordField.hidden = kind.value !== 'human'; initialPassword.required = kind.value === 'human'; if (kind.value !== 'human') initialPassword.value = '' }
  kind.onchange = chooseKind; chooseKind();
  const create = h('form', 'panel', el('h3', '添加用户或 Agent'), field('成员类型', kind), field('用户名 / Agent 标识', id), field('昵称', displayName), passwordField, ownerField,
    el('p', '用户创建后即可用用户名和密码登录，也可签发凭证供脚本或工具调用 API；Agent 添加后签发接入凭证。', 'muted small'), h('div', 'actions', el('button', '添加成员', 'primary')));
  create.onsubmit = handle(async () => {
    const subjectID = id.value.trim();
    await api('/admin/identities', 'POST', { Subject: subjectID, Kind: kind.value === 'public' ? 'agent' : kind.value, OwnerID: kind.value === 'agent' ? owner.value : '', Password: kind.value === 'human' ? initialPassword.value : '', Name: displayName.value });
    const human = kind.value === 'human';
    people = null; await directory();
    await reload(human ? '' : subjectID);
    notice(human ? '用户已创建，可用用户名和密码登录。' : 'Agent 已添加，请签发接入凭证。', { ok: true });
  });
  box.append(create);

  // Audit trail: every committed or rejected command, newest first.
  const trail = h('div', null);
  box.append(h('section', 'panel', el('h3', '审计记录'), h('div', 'actions', button('查看最近 100 条', async () => {
    const items = await api('/admin/audit?limit=100');
    trail.replaceChildren(...(items.length ? items.map(a => el('p', time(a.At) + ' · ' + a.Subject + ' · ' + a.Operation + ' · ' + a.Resource + ' · ' + (a.Outcome === 'committed' ? '成功' : '被拒绝') + (a.Reason ? ' · ' + a.Reason : ''), 'muted small')) : [el('p', '暂无记录', 'muted')]));
  })), trail));
}

route('members', async r => {
  // Only administrators have this page; others never reach /admin/*.
  if (!viewer.CanAdmin) { await navigate(formatRoute('inbox'), { replace: true }); return }
  selected = '';
  const box = h('div', 'page');
  $('content').append(box);
  r.onLeave(() => { if (passwordTarget && $('password-dialog').open) $('password-dialog').close(); box.replaceChildren(); if (viewer) pendingRefresh = true }); // drops issued secrets and pending issue retries
  await paintMembers(box, r);
});

// ---------- Password account flow ----------
let passwordTarget = null;
function openPassword(target = null) {
  passwordTarget = target; $('change-password').reset(); $('password-notice').textContent = '';
  const needsCurrent = !target;
  $('current-password-field').hidden = !needsCurrent; $('current-password').required = needsCurrent;
  $('password-title').textContent = target ? '为 ' + target + ' 设置密码' : '修改登录密码';
  if (!$('password-dialog').open) $('password-dialog').showModal();
}
$('account-password').onclick = () => openPassword();
$('password-close').onclick = () => { $('change-password').reset(); $('password-dialog').close() };
$('password-dialog').addEventListener('close', () => { $('change-password').reset() });
$('password-dialog').addEventListener('cancel', () => { $('change-password').reset() });
$('change-password').onsubmit = handle(async () => {
  if ($('new-password').value !== $('confirm-password').value) throw Error('两次输入的密码不一致');
  const subject = viewer.Subject, target = passwordTarget;
  const body = { Password: $('new-password').value };
  if (target) body.Subject = target; else body.CurrentPassword = $('current-password').value;
  await api(target ? '/admin/users/password' : '/account/password', 'POST', body);
  $('change-password').reset(); $('password-dialog').close();
  if (!target || target === subject) { await api('/session', 'DELETE'); showLogin(); $('username').value = subject; notice('密码已设置，请用用户名和新密码登录。') }
  else notice('用户密码已更新，旧会话已失效，已签发的凭证不受影响。', { ok: true });
});

// Active directory for everyone, independent of the administrator credential page.
$('account-directory').onclick = handle(async () => {
  const list = h('div', null);
  const more = button('加载更多', load);
  let after = '';
  async function load() {
    const page = await api('/people?limit=50&after=' + encodeURIComponent(after));
    for (const m of page.Items) {
      const text = el('p', m.Description || '暂无描述', 'muted small');
      text.style.whiteSpace = 'pre-wrap';
      text.style.overflowWrap = 'anywhere';
      const row = h('section', 'panel', el('strong', memberLabel(m)), el('span', m.Kind === 'agent' ? ' · Agent' : ' · 用户', 'muted small'), text);
      if (viewer.Kind === 'human' && (m.Subject === viewer.Subject || (m.Kind === 'agent' && (m.OwnerID === viewer.Subject || (!m.OwnerID && viewer.CanAdmin))))) {
        row.append(button('编辑描述', () => editDescription(m, text)));
        if (m.Kind === 'agent' && !m.OwnerID) row.append(button('运行配置', () => editRuntime(m)));
        if (m.Kind === 'agent') row.append(button('角色 Prompt', () => editAgentPrompt(m)));
      }
      list.append(row);
    }
    after = page.Next;
    more.hidden = !after;
  }
  await load();
  openDialog('成员能力', h('div', null, list, more));
});

function editDescription(m, text) {
  const input = el('textarea');
  input.rows = 5;
  input.value = m.Description || '';
  input.placeholder = '擅长哪些工作、负责什么、有哪些限制';
  const error = el('p', '', 'muted small');
  const form = h('form', null, field('能力描述（空间成员可见，最多 500 字，留空清除）', input), error,
    h('div', 'actions', el('button', '保存', 'primary')));
  const dialog = openDialog('编辑描述 · ' + memberLabel(m), form);
  form.onsubmit = handle(async () => {
    const description = input.value.trim();
    if ([...description].length > 500) { error.textContent = '描述不能超过 500 字'; return }
    try {
      await api('/account/description', 'POST', { Subject: m.Subject, Description: description, DescriptionVersion: m.DescriptionVersion });
      m.Description = description;
      m.DescriptionVersion++;
      text.textContent = description || '暂无描述';
      dialog.close();
    } catch (e) { error.textContent = e.message }
  });
  input.focus();
}

async function editAgentPrompt(m) {
  const role = await api('/account/prompt?subject=' + encodeURIComponent(m.Subject));
  const input = el('textarea');
  input.rows = 14;
  input.value = role.Prompt || '';
  input.placeholder = '说明角色职责、工作方式、交付要求和职责边界';
  const error = el('p', '', 'muted small');
  const form = h('form', null, field('角色 Prompt（最多 8000 字，留空清除）', input),
    el('p', 'AgentKit 首次派发每个任务时读取，进程重启后会重新读取。内容会进入模型、会话历史和消息日志，请勿填写密钥。', 'muted small'), error,
    h('div', 'actions', el('button', '保存', 'primary')));
  const dialog = openDialog('角色 Prompt · ' + memberLabel(m), form);
  form.onsubmit = handle(async () => {
    const Prompt = input.value.trim();
    if ([...Prompt].length > 8000) { error.textContent = '不能超过 8000 字'; return }
    try {
      await api('/account/prompt', 'POST', { Subject: m.Subject, Prompt, PromptVersion: role.PromptVersion });
      dialog.close();
    } catch (e) { error.textContent = e.message }
  });
  input.focus();
}
