// ---------- Connect a local client (#/connect) ----------
// The connect script (GET /connect.sh) opens #/connect?callback=http://127.0.0.1:<port>/callback&state=<nonce>
// &client=<claude|codex|agentdock|env>&days=<n>. The person picks who the credential is for (one of
// their Agents, a new Agent, or themselves), the page issues it through the same
// endpoints as #/agent-setup and posts only {state, secret} to the loopback
// callback as a top-level form submit; the script reads /me with it to learn
// whom it belongs to. Nothing new on the server. A callback that is not plain
// http on a loopback host is ignored: the page then shows the secret for the
// waiting script to read from a paste, so a crafted link can never make the
// page send a credential anywhere else.
const LOOPBACK_HOSTS = new Set(['127.0.0.1', 'localhost', '[::1]']);
const CONNECT_CLIENTS = { claude: 'Claude Code', codex: 'Codex', agentdock: 'AgentDock', env: '本机凭证文件' };
function connectCallback(query) {
  const raw = query.get('callback') || '', state = query.get('state') || '';
  if (!/^[A-Za-z0-9_-]{16,128}$/.test(state)) return null;
  let u; try { u = new URL(raw) } catch { return null }
  if (u.protocol !== 'http:' || !LOOPBACK_HOSTS.has(u.hostname) || !u.port || u.pathname !== '/callback' || u.search || u.username || u.password) return null;
  return { url: u.href, state };
}
// sendToCallback hands the secret to the waiting script and leaves the page;
// the secret is never kept in this page's state or address.
function sendToCallback(cb, secret) {
  const form = el('form'); form.method = 'POST'; form.action = cb.url; form.hidden = true;
  for (const [name, value] of [['state', cb.state], ['secret', secret]]) {
    const i = el('input'); i.type = 'hidden'; i.name = name; i.value = value; form.append(i);
  }
  document.body.append(form); form.submit(); form.remove();
}
let connectPending = new Map(); // last unanswered issue per choice: a retry reuses its ExpiresAt, hence its idempotency key
function renderConnect(root, r) {
  const cb = connectCallback(r.query), client = CONNECT_CLIENTS[r.query.get('client')] || '本机客户端';
  root.append(pageHead('连接' + client));
  if (viewer.Kind !== 'human') { root.append(el('p', '只有人可以为本机客户端签发凭证。', 'muted')); return }
  root.append(el('p', cb
    ? '本机命令正在 ' + new URL(cb.url).host + ' 等待凭证。选择要以谁的身份接入，签发后凭证直接交给这台电脑上的命令，不在页面上显示。'
    : '没有可用的本机回调（或链接不是本机地址）。签发后复制凭证，粘贴到正在等待的命令里；还没运行命令的话，到「凭证与 Agent」复制本机一键接入命令。', 'muted'));
  const who = el('select');
  for (const a of myAgents()) { const o = el('option', '🤖 ' + (a.Name || a.Subject)); o.value = 'agent:' + a.Subject; o.dataset.label = a.Name || a.Subject; who.append(o) }
  const fresh = el('option', '+ 新建 Agent'); fresh.value = 'new'; who.append(fresh);
  if (r.query.get('client') !== 'agentdock') { const self = el('option', '我本人（个人凭证）'); self.value = 'self'; who.append(self) }
  const name = el('input'); name.maxLength = 64; name.placeholder = 'Agent 名称，例如 ' + client;
  const nameField = field('新 Agent 名称', name);
  const days = daysSelect(); const want = r.query.get('days');
  if ([...days.options].some(o => o.value === want)) days.value = want;
  const warn = el('p', '', 'muted small');
  const slot = h('div', 'setup-slot');
  const sync = () => {
    nameField.hidden = who.value !== 'new'; name.required = who.value === 'new';
    const label = who.value === 'self' ? '你原有的个人凭证' : who.value === 'new' ? '' : '「' + who.selectedOptions[0].dataset.label + '」原有的凭证';
    warn.textContent = label ? '签发会立即作废' + label + '，仍在使用旧凭证的客户端或执行端下次请求即被拒绝。' : '将在你名下新建 Agent 并签发它的第一张凭证。';
  };
  who.onchange = sync; sync();
  const form = h('form', 'panel', field('以谁的身份接入', who), nameField, field('有效期', days), warn,
    h('div', 'actions', el('button', cb ? '签发并交给本机' : '签发', 'primary')), slot);
  form.onsubmit = handle(async () => {
    const choice = who.value === 'new' ? 'new:' + name.value.trim() : who.value;
    const last = connectPending.get(choice);
    const pending = last && last.days === days.value ? last : { days: days.value, input: { ExpiresAt: new Date(Date.now() + Number(days.value) * 86400000).toISOString() } };
    connectPending.set(choice, pending);
    if (who.value === 'new' && !pending.subject) {
      // Remembered at once, so a retry after a failed issue does not create a second Agent.
      pending.subject = (await api('/agents', 'POST', { Name: name.value.trim() })).Subject;
      await loadOwnAgents(); syncAgentNav(); // the nav and #/agent-setup show it; this form keeps its state
    }
    const subject = who.value === 'new' ? pending.subject : who.value.slice('agent:'.length);
    const issued = await api(who.value === 'self' ? '/account/credential' : '/agents/' + encodeURIComponent(subject) + '/credentials', 'POST', pending.input);
    connectPending.delete(choice);
    if (!issued.Secret) { slot.replaceChildren(el('p', '这次请求已签发过凭证，明文不能重新读取。请再签发一次。', 'muted')); return }
    if (cb) { notice('正在发送凭证，请回到终端确认配置结果。'); sendToCallback(cb, issued.Secret); return }
    slot.replaceChildren(issuedCredentialView(issued, pending.input, null));
  });
  root.append(form);
}
// connectCommand is the one line a person runs (or sends a colleague) to connect
// a computer: the server serves the script with its own address filled in.
function connectCommand(target) {
  return "curl -fsSL '" + location.origin + prefix + "/connect.sh' | sh -s -- --target " + target;
}
// connectSection: 本机一键接入 on #/agent-setup.
function connectSection() {
  const target = el('select');
  for (const [v, label] of Object.entries(CONNECT_CLIENTS)) { const o = el('option', label); o.value = v; target.append(o) }
  const cmd = el('code', connectCommand(target.value), 'connect-command');
  target.onchange = () => { cmd.textContent = connectCommand(target.value) };
  const copy = button('复制命令', async () => { await navigator.clipboard.writeText(cmd.textContent); notice('命令已复制', { ok: true }) });
  return h('section', 'setup-section', h('div', 'setup-head', el('h3', '本机一键接入')),
    h('div', 'panel', el('p', '在要接入的电脑终端里运行这行命令：浏览器会打开确认页，选好 Agent（或本人）后，凭证直接写入所选客户端，不经复制粘贴。也可以把命令发给同事。', 'muted small'),
      h('div', 'actions', h('label', 'inline-field', '客户端', target), copy), h('pre', 'connect-pre', cmd)));
}
route('connect', async r => {
  connectPending = new Map();
  await loadOwnAgents();
  plainPage(root => renderConnect(root, r));
});
