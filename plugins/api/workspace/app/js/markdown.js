// ---------- Markdown ----------
// markdown renders a result body as Markdown: headings, paragraphs, lists
// (nested by indentation), quotes, fenced code, rules, tables, and inline
// code, bold, italic, strikethrough and links. It builds DOM nodes only and
// never parses HTML, so any tags in the text show as text. Links open in a
// new tab without referrer and only http(s) and mailto addresses become
// links; images are shown as links, never loaded.
function markdown(text) {
  return h('div', 'md', ...mdBlocks(String(text || '').replace(/\r\n?/g, '\n').split('\n')));
}

const MD_FENCE = /^ {0,3}(```+|~~~+)\s*(\S*)/;
const MD_HEADING = /^ {0,3}(#{1,6})\s+(.*?)\s*#*\s*$/;
const MD_RULE = /^ {0,3}([-*_])(\s*\1){2,}\s*$/;
const MD_QUOTE = /^ {0,3}> ?/;
const MD_ITEM = /^( *)([-*+]|\d{1,9}[.)])\s+(.*)$/;
const MD_TABLE_SEP = /^\s*\|?\s*:?-+:?\s*(\|\s*:?-+:?\s*)*\|?\s*$/;
const mdIndent = s => s.match(/^ */)[0].length;
const mdStartsBlock = (line, next) => MD_FENCE.test(line) || MD_HEADING.test(line) || MD_RULE.test(line) || MD_QUOTE.test(line) || MD_ITEM.test(line) || (line.includes('|') && next !== undefined && MD_TABLE_SEP.test(next) && next.includes('-'));

// mdBlocks turns lines into block nodes.
function mdBlocks(lines) {
  const out = [];
  let i = 0;
  while (i < lines.length) {
    const line = lines[i];
    if (!line.trim()) { i++; continue }
    let m;
    if ((m = line.match(MD_FENCE))) {
      const fence = m[1], body = [];
      for (i++; i < lines.length && !lines[i].trim().startsWith(fence); i++) body.push(lines[i]);
      i++;
      const code = el('code', body.join('\n'));
      if (m[2]) code.dataset.lang = m[2];
      out.push(h('pre', null, code));
      continue;
    }
    if ((m = line.match(MD_HEADING))) { out.push(h('h' + m[1].length, null, ...mdInline(m[2]))); i++; continue }
    if (MD_RULE.test(line)) { out.push(el('hr')); i++; continue }
    if (MD_QUOTE.test(line)) {
      const body = [];
      for (; i < lines.length && lines[i].trim() && MD_QUOTE.test(lines[i]); i++) body.push(lines[i].replace(MD_QUOTE, ''));
      out.push(h('blockquote', null, ...mdBlocks(body)));
      continue;
    }
    if (MD_ITEM.test(line)) { const r = mdList(lines, i); out.push(r.node); i = r.next; continue }
    if (line.includes('|') && MD_TABLE_SEP.test(lines[i + 1] || '') && lines[i + 1].includes('-')) {
      const r = mdTable(lines, i); out.push(r.node); i = r.next; continue;
    }
    const para = [line.trim()];
    for (i++; i < lines.length && lines[i].trim() && !mdStartsBlock(lines[i], lines[i + 1]); i++) para.push(lines[i].trim());
    out.push(h('p', null, ...mdInline(para.join('\n'))));
  }
  return out;
}

// mdList reads one list starting at line i: its items share the first item's
// indentation and kind; deeper lines belong to the item above them.
function mdList(lines, i) {
  const first = lines[i].match(MD_ITEM), base = first[1].length, ordered = /\d/.test(first[2]);
  const list = el(ordered ? 'ol' : 'ul');
  if (ordered && parseInt(first[2], 10) !== 1) list.start = parseInt(first[2], 10);
  while (i < lines.length) {
    const m = lines[i].match(MD_ITEM);
    if (!m || m[1].length !== base || /\d/.test(m[2]) !== ordered) break;
    const inner = m[1].length + m[2].length + 1, body = [m[3]];
    for (i++; i < lines.length; i++) {
      const l = lines[i];
      if (!l.trim()) {
        // A blank line ends the item unless indented content follows it.
        if (i + 1 < lines.length && lines[i + 1].trim() && mdIndent(lines[i + 1]) > base) { body.push(''); continue }
        break;
      }
      if (mdIndent(l) > base) { body.push(l.slice(Math.min(mdIndent(l), inner))); continue }
      // A plain line right after the item text continues it (lazy line).
      if (!mdStartsBlock(l, lines[i + 1]) && body[body.length - 1].trim()) { body.push(l.trim()); continue }
      break;
    }
    const blocks = mdBlocks(body);
    // A one-paragraph item shows its text without a paragraph box.
    const li = el('li');
    if (blocks[0]?.tagName === 'P') li.append(...blocks.shift().childNodes);
    li.append(...blocks);
    list.append(li);
    while (i < lines.length && !lines[i].trim() && MD_ITEM.test(lines[i + 1] || '') && lines[i + 1].match(MD_ITEM)[1].length === base) i++;
  }
  return { node: list, next: i };
}

// mdTable reads a pipe table: a header row, the separator, then body rows.
function mdTable(lines, i) {
  const cells = l => { let s = l.trim(); if (s.startsWith('|')) s = s.slice(1); if (s.endsWith('|') && !s.endsWith('\\|')) s = s.slice(0, -1); return s.split(/(?<!\\)\|/).map(c => c.trim().replace(/\\\|/g, '|')) };
  const align = cells(lines[i + 1]).map(c => c.endsWith(':') ? (c.startsWith(':') ? 'center' : 'right') : c.startsWith(':') ? 'left' : '');
  const row = (l, tag) => h('tr', null, ...cells(l).slice(0, align.length).map((c, k) => { const n = h(tag, null, ...mdInline(c)); if (align[k]) n.style.textAlign = align[k]; return n }));
  const head = h('thead', null, row(lines[i], 'th')), body = el('tbody');
  for (i += 2; i < lines.length && lines[i].trim() && lines[i].includes('|'); i++) body.append(row(lines[i], 'td'));
  return { node: h('div', 'md-table', h('table', null, head, body)), next: i };
}

// mdLink makes a link for an allowed address, otherwise plain text.
function mdLink(label, url) {
  const href = String(url || '').trim();
  if (!/^(https?:\/\/|mailto:)/i.test(href)) return label.length ? label : [document.createTextNode(href)];
  const a = h('a', null, ...label);
  a.href = href; a.target = '_blank'; a.rel = 'noopener noreferrer';
  return [a];
}

// Inline patterns, tried at every position; the earliest match wins.
const MD_INLINE = [
  { re: /\\([\\`*_~\[\]()#+\-.!|>])/y, make: m => [document.createTextNode(m[1])] },
  { re: /(`+)([\s\S]*?[^`])\1(?!`)/y, make: m => [el('code', m[2].trim() || m[2])] },
  { re: /!\[([^\]]*)\]\(\s*<?((?:[^\s()<>]|\([^\s()<>]*\))+)>?(?:\s+"[^"]*")?\s*\)/y, make: m => mdLink([document.createTextNode('图片：' + (m[1] || m[2]))], m[2]) },
  { re: /\[((?:[^\[\]]|\[[^\]]*\])+)\]\(\s*<?((?:[^\s()<>]|\([^\s()<>]*\))+)>?(?:\s+"[^"]*")?\s*\)/y, make: m => mdLink(mdInline(m[1]), m[2]) },
  { re: /<((?:https?:\/\/|mailto:)[^\s<>]+)>/y, make: m => mdLink([document.createTextNode(m[1])], m[1]) },
  { re: /(\*\*|__)(?=\S)([\s\S]*?\S)\1/y, make: m => [h('strong', null, ...mdInline(m[2]))] },
  { re: /~~(?=\S)([\s\S]*?\S)~~/y, make: m => [h('del', null, ...mdInline(m[1]))] },
  { re: /\*(?=[^\s*])([\s\S]*?[^\s*])\*/y, make: m => [h('em', null, ...mdInline(m[1]))] },
  { re: /(?<![\w])_(?=[^\s_])([\s\S]*?[^\s_])_(?![\w])/y, make: m => [h('em', null, ...mdInline(m[1]))] },
  // A bare address ends at whitespace, CJK punctuation or a closing bracket;
  // trailing sentence punctuation is not part of it.
  { re: /https?:\/\/[^\s<>"'`，。、；：！？（）《》【】「」『』“”‘’｜]+/y, make: m => { const url = m[0].replace(/[.,;:!?)\]]+$/, ''); return mdLink([document.createTextNode(url)], url).concat(url.length < m[0].length ? [document.createTextNode(m[0].slice(url.length))] : []) } },
];
const MD_INLINE_START = /[\\`!\[<*_~h]/g;

// mdInline turns one stretch of text into inline nodes.
function mdInline(text) {
  const out = [];
  let plain = '', i = 0;
  const flush = () => { if (plain) { out.push(document.createTextNode(plain)); plain = '' } };
  while (i < text.length) {
    MD_INLINE_START.lastIndex = i;
    const s = MD_INLINE_START.exec(text);
    if (!s) break;
    plain += text.slice(i, s.index);
    i = s.index;
    let hit = null;
    for (const p of MD_INLINE) {
      p.re.lastIndex = i;
      const m = p.re.exec(text);
      if (m) { hit = { m, p }; break }
    }
    if (!hit) { plain += text[i]; i++; continue }
    flush();
    out.push(...hit.p.make(hit.m));
    i += hit.m[0].length;
  }
  plain += text.slice(i);
  flush();
  return out;
}
