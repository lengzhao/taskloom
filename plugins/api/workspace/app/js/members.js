// ---------- Issued credential (shared with #/agent-setup) ----------
// issuedCredentialView shows a freshly issued credential: the plaintext once
// (copy or download taskloom-credential.json) or, on an idempotent replay,
// only its ID. onRevoke revokes this one credential; null hides the button
// (an Agent's owner and people revoke their one credential elsewhere).
function issuedCredentialView(issued, input, onRevoke) {
  const view = h('div', null);
  if (!issued.Secret) view.append(el('p', '这次请求已签发过凭据，明文不能重新读取。请重新签发，新凭据会替换它。', 'muted'));
  else {
    const secret = el('textarea'); secret.readOnly = true; secret.value = issued.Secret; secret.autocomplete = 'off';
    const download = () => {
      const blob = new Blob([JSON.stringify({ ...input, ID: issued.ID, Secret: issued.Secret, Server: location.origin + prefix }, null, 2)], { type: 'application/json' });
      const url = URL.createObjectURL(blob), a = el('a'); a.href = url; a.download = 'taskloom-credential.json'; a.click(); setTimeout(() => URL.revokeObjectURL(url), 1000);
    };
    view.append(el('p', '请立即复制或下载并妥善保管。离开本页后将不再展示明文；签发会替换该成员原有的凭据。', 'muted'), field('本次生成的凭据', secret),
      h('div', 'actions', button('复制凭据', async () => { await navigator.clipboard.writeText(issued.Secret); notice('凭据已复制', { ok: true }) }), button('下载凭据文件', download)));
  }
  view.append(el('p', '凭据编号：' + issued.ID, 'muted small'));
  if (onRevoke) view.append(button('撤销本次凭据', async () => { await onRevoke(); view.replaceChildren(el('p', '凭据已撤销')) }, 'danger'));
  return view;
}

// ---------- Members and Agents (#/members) ----------
// Administrators only. The page never keeps an issued credential beyond the
// visit: leaving it (or any rebuild of the page) drops the secret and the
// issue form's pending retry.
async function paintMembers(box, r, preselect = '') {
  const members = await api('/admin/members');
  if (!box.isConnected || (r && !r.current())) return;
  box.replaceChildren(); // Never retain a previously issued secret across reloads.
  const reload = async (select = '') => { await paintMembers(box, r, select) };
  box.append(pageHead('成员与 Agent'));

  // Registered members.
  const directoryBox = h('section', 'panel', el('h3', '已登记成员'));
  for (const m of members) {
    const actions = h('div', 'actions'); actions.style.marginTop = '0';
    if (m.Kind === 'human' && !external(m.Subject)) actions.append(button('设置 / 重置密码', () => openPassword(m.Subject)));
    actions.append(button('改昵称', async () => {
      const name = await promptDialog({ title: '改昵称', label: '「' + m.Subject + '」的昵称（最多 64 个字符，留空则显示 ID）', value: m.Name || '', maxlength: 64 });
      if (name === null) return;
      await api('/admin/identities/rename', 'POST', { Subject: m.Subject, Name: name }); people = null; await directory(); await reload();
    }));
    if (m.Active) actions.append(button('签发凭据', () => { subject.value = m.Subject; credentialForm.scrollIntoView({ block: 'center' }) }));
    if (m.Subject !== viewer.Subject) actions.append(button(m.Active ? '停用' : '启用', () => confirmThen(
      m.Active ? '停用后，该成员将不能访问和处理任务。继续？' : '启用后将恢复仍保留的任务关系。继续？',
      async () => { await api('/admin/members', 'POST', { Subject: m.Subject, Role: m.Role, Active: !m.Active }); await reload() }), m.Active ? 'danger' : ''));
    directoryBox.append(h('article', 'member-row', h('div', null, el('strong', memberLabel(m)),
      el('p', (m.Kind === 'agent' ? 'Agent · 所属人：' + m.OwnerID : '用户') + ' · ' + (m.Role === 'admin' ? '管理员' : '成员') + ' · ' + (m.Active ? '已启用' : '已停用'), 'muted small')), actions));
  }
  box.append(directoryBox);

  // Add a member.
  const kind = el('select');
  for (const [value, text] of [['human', '用户'], ['agent', 'Agent']]) { const o = el('option', text); o.value = value; kind.append(o) }
  const id = el('input'); id.required = true; id.maxLength = 128; id.placeholder = '例如 zhangsan 或 assistant-1';
  const displayName = el('input'); displayName.maxLength = 64; displayName.placeholder = '可选，例如 张三；留空则显示标识';
  const initialPassword = el('input'); initialPassword.type = 'password'; initialPassword.autocomplete = 'new-password'; initialPassword.minLength = 8; initialPassword.maxLength = 128; initialPassword.placeholder = '8–128 位';
  const passwordField = field('初始密码', initialPassword);
  const owner = memberSelect(members.filter(m => m.Kind === 'human' && m.Active), '请选择所属用户');
  const ownerField = field('Agent 所属用户', owner);
  function chooseKind() { ownerField.hidden = kind.value !== 'agent'; owner.required = kind.value === 'agent'; passwordField.hidden = kind.value !== 'human'; initialPassword.required = kind.value === 'human'; if (kind.value === 'agent') initialPassword.value = '' }
  kind.onchange = chooseKind; chooseKind();
  const create = h('form', 'panel', el('h3', '添加用户或 Agent'), field('成员类型', kind), field('用户名 / Agent 标识', id), field('昵称', displayName), passwordField, ownerField,
    el('p', '用户创建后即可用用户名和密码登录，也可签发凭据供脚本或工具调用 API；Agent 添加后签发接入凭据。', 'muted small'), h('div', 'actions', el('button', '添加成员', 'primary')));
  create.onsubmit = handle(async () => {
    const subjectID = id.value.trim();
    await api('/admin/identities', 'POST', { Subject: subjectID, Kind: kind.value, OwnerID: kind.value === 'agent' ? owner.value : '', Password: kind.value === 'human' ? initialPassword.value : '', Name: displayName.value });
    const human = kind.value === 'human';
    people = null; await directory();
    await reload(human ? '' : subjectID);
    notice(human ? '用户已创建，可用用户名和密码登录。' : 'Agent 已添加，请签发接入凭据。', { ok: true });
  });
  box.append(create);

  // Issue a credential. The same subject and days, retried, reuses one
  // ExpiresAt, so the request keeps its idempotency key.
  const active = members.filter(m => m.Active);
  const subject = memberSelect(active, '请选择签发对象');
  if (active.some(m => m.Subject === preselect)) subject.value = preselect;
  const days = el('select');
  for (const n of [1, 7, 30, 90, 180, 360]) { const o = el('option', n + ' 天'); o.value = n; days.append(o) }
  days.value = '7';
  const agentFields = h('details', null, el('summary', '凭据怎么用'), el('p', '用户和 Agent 都用 Authorization: Bearer 调用同一套 API。每个成员只保留一张签发凭据，签发新的会立即作废旧的（登录不受影响）。对 Agent，一张凭据对应一个运行实例，不能同时运行两个实例；重新签发后旧执行端下次请求即被拒绝。用户的凭据只用于认证，与处理无关。改密码不影响已签发的凭据。', 'muted small'));
  const result = h('div', null); result.id = 'issued-credential';
  const credentialForm = h('form', 'panel', el('h3', '签发接入凭据'), field('签发对象', subject), field('有效期', days), agentFields,
    h('div', 'actions', el('button', '生成凭据', 'primary')), result);
  let pendingIssue = null;
  credentialForm.onsubmit = handle(async () => {
    result.replaceChildren();
    const fields = { Subject: subject.value, Days: days.value };
    const fingerprint = JSON.stringify(fields);
    if (!pendingIssue || pendingIssue.fingerprint !== fingerprint) pendingIssue = { fingerprint, input: { Subject: subject.value, ExpiresAt: new Date(Date.now() + Number(days.value) * 86400000).toISOString() } };
    const input = pendingIssue.input;
    const issued = await api('/admin/credentials', 'POST', input);
    pendingIssue = null;
    if (!result.isConnected) return; // the visit ended while the request ran
    result.append(issuedCredentialView(issued, input, async () => { await api('/admin/credentials/revoke', 'POST', { CredentialID: issued.ID }) }));
  });
  if (active.length) box.append(credentialForm);

  // Audit trail: every committed or rejected command, newest first.
  const trail = h('div', null);
  box.append(h('section', 'panel', el('h3', '审计记录'), h('div', 'actions', button('查看最近 100 条', async () => {
    const items = await api('/admin/audit?limit=100');
    trail.replaceChildren(...(items.length ? items.map(a => el('p', time(a.At) + ' · ' + a.Subject + ' · ' + a.Operation + ' · ' + a.Resource + ' · ' + (a.Outcome === 'committed' ? '成功' : '被拒绝') + (a.Reason ? ' · ' + a.Reason : ''), 'muted small')) : [el('p', '暂无记录', 'muted')]));
  })), trail));
  if (preselect) credentialForm.scrollIntoView({ block: 'center' });
}

route('members', async r => {
  // Only administrators have this page; others never reach /admin/*.
  if (!viewer.CanAdmin) { await navigate(formatRoute('inbox'), { replace: true }); return }
  selected = '';
  const box = h('div', 'page');
  $('content').append(box);
  r.onLeave(() => { if (passwordTarget && $('password-dialog').open) $('password-dialog').close(); box.replaceChildren(); if (viewer) pendingRefresh = true }); // drops issued secrets and the issue form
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
  else notice('用户密码已更新，旧会话已失效，已签发的凭据不受影响。', { ok: true });
});
