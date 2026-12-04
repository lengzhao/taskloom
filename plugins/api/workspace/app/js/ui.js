function button(text, fn, cls = '') {
  const b = el('button', text, cls);
  b.type = 'button';
  b.onclick = handle(fn);
  return b;
}
function field(labelText, input) { const l = el('label', labelText); l.append(input); return l }
function textarea(name, required, placeholder) {
  const t = el('textarea'); t.name = name; t.required = !!required; if (placeholder) t.placeholder = placeholder; return t;
}
function pill(s) { return el('span', s.text, 'pill ' + s.cls) }

// ---------- Dialogs ----------
// Self-drawn replacements for the browser's confirm() and prompt(), so the
// look matches the page and dark mode. openDialog is the shared frame: a
// modal <dialog> labelled by its title, removed from the page when closed.
let dialogSeq = 0;
function openDialog(title, bodyNode) {
  const d = document.createElement('dialog');
  const titleID = 'dialog-title-' + (++dialogSeq);
  const t = el('h2', title); t.id = titleID;
  const x = el('button', '关闭'); x.type = 'button';
  x.onclick = () => d.close();
  d.setAttribute('aria-labelledby', titleID);
  d.classList.add('modal');
  d.append(h('div', 'head', t, x), bodyNode);
  let done;
  const closed = new Promise(r => { done = r });
  d.addEventListener('close', () => { d.remove(); done() });
  document.body.append(d);
  d.showModal();
  return { close: () => d.close(), node: d, closed };
}
// confirmDialog resolves true only when the user confirms; Esc, 取消 and
// the close button all resolve false.
function confirmDialog(message) {
  return new Promise(resolve => {
    let ok = false;
    const yes = el('button', '确认', 'primary'), no = el('button', '取消');
    yes.type = no.type = 'button';
    const dlg = openDialog('请确认', h('div', null, el('p', message), h('div', 'actions', no, yes)));
    yes.onclick = () => { ok = true; dlg.close() };
    no.onclick = () => dlg.close();
    dlg.closed.then(() => resolve(ok));
    no.focus();
  });
}
// promptDialog resolves the entered text, or null when dismissed. An empty
// answer is valid unless required.
function promptDialog({ title, label, value = '', required = false, maxlength }) {
  return new Promise(resolve => {
    let result = null;
    const input = el('input');
    input.value = value; input.required = !!required;
    if (maxlength) input.maxLength = maxlength;
    const cancel = el('button', '取消'), save = el('button', '确定', 'primary');
    cancel.type = 'button';
    const form = h('form', null, field(label, input), h('div', 'actions', cancel, save));
    const dlg = openDialog(title, form);
    form.onsubmit = e => { e.preventDefault(); result = input.value; dlg.close() };
    cancel.onclick = () => dlg.close();
    dlg.closed.then(() => resolve(result));
    input.focus();
  });
}
async function confirmThen(message, fn) { if (await confirmDialog(message)) return fn() }
