#!/usr/bin/env node
// check-table-behaviors.mjs — find the data tables that behave like a default <table>: div tables
// a screen reader can't read as a table, sortable headers with no aria-sort, numbers that aren't
// right-aligned or don't use tabular figures, row actions that only appear on hover (so touch never
// sees them), clickable rows that swallow their own buttons or a text selection, select-all with no
// "some" state, sticky headers with no background or stacking order, expand animations that guess a
// max-height, column widths that follow the data, and tables that blank out on every refetch.
//
// Zero dependencies. Heuristic, not a parser: treat the output as a first pass that a human
// (or Claude) confirms in context.
//
//   node check-table-behaviors.mjs [dirs…] [--only rule,rule] [--json] [--check] [--all]
//
// --only    run some rules: grid-role, aria-sort, numeric, touch-actions, row-click, select-all,
//           sticky, expand, widths, refetch
// --json    machine-readable output
// --check   exit 1 when there are ✗ findings (for CI / pre-commit)
// --all     list every ? finding instead of folding them per file

import fs from 'node:fs';
import path from 'node:path';

// ---------- args ----------
const argv = process.argv.slice(2);
const opt = { dirs: [], only: null, json: false, check: false, all: false };
for (let i = 0; i < argv.length; i++) {
  const a = argv[i];
  if (a === '--only') opt.only = new Set(argv[++i].split(',').map(s => s.trim()));
  else if (a === '--json') opt.json = true;
  else if (a === '--check') opt.check = true;
  else if (a === '--all') opt.all = true;
  else opt.dirs.push(a);
}
if (!opt.dirs.length) opt.dirs.push('.');
const RULES = ['grid-role', 'aria-sort', 'numeric', 'touch-actions', 'row-click', 'select-all', 'sticky', 'expand', 'widths', 'refetch'];
const on = r => !opt.only || opt.only.has(r);

// ---------- file walk ----------
const SKIP_DIRS = new Set(['node_modules', '.git', 'dist', 'build', '.next', 'out', 'coverage', 'vendor', '.svelte-kit',
  '.nuxt', '.turbo', '.cache', '.output', '.vercel', '__snapshots__', '__tests__', '__mocks__', 'storybook-static', 'fixtures']);
const CODE = new Set(['.html', '.htm', '.jsx', '.tsx', '.js', '.ts', '.mjs', '.vue', '.svelte', '.astro']);
const STYLE = new Set(['.css', '.scss', '.less', '.pcss']);
const files = [], pkgs = [];
function walk(p, top) {
  let st; try { st = fs.statSync(p); } catch { return; }
  if (st.isDirectory()) {
    const b = path.basename(p);
    if (!top && (SKIP_DIRS.has(b) || b.startsWith('.'))) return;
    for (const f of fs.readdirSync(p)) walk(path.join(p, f));
    return;
  }
  const ext = path.extname(p).toLowerCase(), base = path.basename(p);
  if (base === 'package.json') { try { pkgs.push(JSON.parse(fs.readFileSync(p, 'utf8'))); } catch {} return; }
  if (!CODE.has(ext) && !STYLE.has(ext)) return;
  if (/\.min\.|\.d\.ts$|\.test\.|\.spec\.|\.stories\.|^table-behaviors\.(js|css)$/.test(base)) return;
  const src = fs.readFileSync(p, 'utf8');
  if (src.length > 600_000 || src.split('\n', 5).some(l => l.length > 3000)) return;   // bundles, minified
  files.push({ file: p, ext, src, style: STYLE.has(ext) });
}
opt.dirs.forEach(d => walk(d, true));

// ---------- helpers ----------
function lines(f) { if (!f.nl) { f.nl = [0]; for (let i = 0; i < f.src.length; i++) if (f.src.charCodeAt(i) === 10) f.nl.push(i + 1); } return f.nl; }
function lineAt(f, i) { const nl = lines(f); let lo = 0, hi = nl.length - 1; while (lo < hi) { const m = (lo + hi + 1) >> 1; nl[m] <= i ? lo = m : hi = m - 1; } return lo + 1; }
const clip = s => { s = s.replace(/\s+/g, ' ').trim(); return s.length > 72 ? s.slice(0, 69) + '…' : s; };
/* text between the bracket at i and its partner, skipping strings, templates and comments */
function balanced(src, i) {
  const open = src[i], close = { '(': ')', '{': '}', '[': ']' }[open];
  let depth = 0;
  for (let k = i; k < src.length; k++) {
    const c = src[k];
    if (c === '"' || c === "'" || c === '`') { for (k++; k < src.length && src[k] !== c; k++) if (src[k] === '\\') k++; continue; }
    if (c === '/' && src[k + 1] === '/') { k = src.indexOf('\n', k); if (k < 0) break; continue; }
    if (c === '/' && src[k + 1] === '*') { k = src.indexOf('*/', k + 2); if (k < 0) break; k++; continue; }
    if (c === open) depth++;
    else if (c === close && --depth === 0) return src.slice(i + 1, k);
  }
  return src.slice(i + 1);
}
/* an opening tag from "<" at i: its attributes (quotes and {…} skipped) and the index after ">" */
function tagAt(src, i) {
  let k = i + 1, depth = 0;
  for (; k < src.length; k++) {
    const c = src[k];
    if (c === '"' || c === "'") { if (depth) continue; const j = src.indexOf(c, k + 1); if (j < 0) break; k = j; continue; }
    if (c === '{') depth++; else if (c === '}') depth--;
    else if (c === '>' && depth <= 0) break;
  }
  const raw = src.slice(i, k + 1), name = raw.match(/^<([\w.:-]+)/)?.[1] ?? '';
  return { name, attrs: raw.slice(name.length + 1, -1), end: k + 1, self: /\/\s*>$/.test(raw) };
}
/* the element's inside, up to its matching close tag (same name, nesting counted), capped */
function inner(src, t, cap = 6000) {
  if (t.self) return '';
  const re = new RegExp(`<(/?)${t.name.replace(/[.$]/g, '\\$&')}\\b[^>]*?(/?)>`, 'g'); re.lastIndex = t.end; let depth = 1, m;
  while ((m = re.exec(src)) && m.index - t.end < cap) { if (m[1]) { if (--depth === 0) return src.slice(t.end, m.index); } else if (!m[2]) depth++; }
  return src.slice(t.end, t.end + Math.min(cap, 1500));
}
const attr = (attrs, re) => attrs.match(new RegExp(`(?:^|\\s)(?::|v-bind:)?(?:${re})\\s*=\\s*(?:"([^"]*)"|'([^']*)'|\\{([^}]*)\\})`));
const classes = attrs => [...attrs.matchAll(/(?:class|className|:class)\s*=\s*(?:"([^"]*)"|'([^']*)'|\{([\s\S]*?)\}(?=\s|\/?$))/g)].map(m => m[1] ?? m[2] ?? m[3] ?? '').join(' ');
const decl = (body, prop) => { const m = body.match(new RegExp(`(?:^|[;{\\s])${prop}\\s*:\\s*([^;]+)`)); return m ? m[1].trim().replace(/\s*!important$/, '') : null; };

/* CSS → flat rules { sels, body, at, media } with nesting resolved, for .css, .scss, .less,
   <style> blocks and styled-components / css`` templates */
function splitSel(s) { const out = []; let d = 0, cur = ''; for (const c of s) { if (c === '(' || c === '[') d++; if (c === ')' || c === ']') d--; if (c === ',' && !d) { out.push(cur.trim()); cur = ''; } else cur += c; } if (cur.trim()) out.push(cur.trim()); return out; }
function parseCss(text, offset, scss) {
  let t = text.replace(/\/\*[\s\S]*?\*\//g, m => m.replace(/[^\n]/g, ' '));
  if (scss) t = t.replace(/(^|[^:"'\\])\/\/[^\n]*/g, (m, p) => p + ' '.repeat(m.length - p.length));
  t = t.replace(/#\{[^}]*\}/g, m => 'x'.repeat(m.length));
  const out = [], stack = []; let buf = '', at = 0;
  for (let i = 0; i < t.length; i++) {
    const c = t[i];
    if (c === '"' || c === "'") { const j = t.indexOf(c, i + 1); if (j < 0) break; if (!buf.trim()) at = i; buf += t.slice(i, j + 1); i = j; continue; }
    if (c === '{') { const pre = buf.trim(); stack.push({ pre, at: offset + at, body: '', rule: !pre.startsWith('@') && !stack.some(f => /^@(-\w+-)?keyframes|^@font-face/.test(f.pre)) }); buf = ''; continue; }
    if (c === ';') { if (stack.length) stack.at(-1).body += buf + ';'; buf = ''; continue; }
    if (c === '}') {
      const f = stack.pop(); if (!f) { buf = ''; continue; }
      f.body += buf; buf = '';
      if (f.rule && f.pre) {
        let sels = [''];
        for (const g of [...stack.filter(s => s.rule), f]) {
          const next = [];
          for (const p of sels) for (const s of splitSel(g.pre)) next.push(!p ? s.replace(/&/g, '') : s.includes('&') ? s.replace(/&/g, p) : `${p} ${s}`);
          sels = next.slice(0, 60);
        }
        out.push({ sels, sel: sels.join(', '), body: f.body, at: f.at, media: stack.filter(s => /^@media/.test(s.pre)).map(s => s.pre).join(' ') });
      }
      continue;
    }
    if (!buf.trim() && /\S/.test(c)) at = i;
    buf += c;
  }
  return out;
}
function cssOf(f) {
  if (f.css) return f.css;
  const scss = /\.(scss|less)$/.test(f.ext);
  if (f.style) return f.css = parseCss(f.src, 0, scss);
  const out = [];
  for (const m of f.src.matchAll(/<style[^>]*>([\s\S]*?)<\/style>/gi)) out.push(...parseCss(m[1], m.index + m[0].indexOf(m[1]), /lang=["'](scss|less)/.test(m[0])));
  for (const m of f.src.matchAll(/\b(?:styled(?:\.\w+|\([^)]*\))(?:\.attrs\([^`]*?\))?|css|createGlobalStyle)\s*`/g)) {
    const s = m.index + m[0].length, e = f.src.indexOf('`', s); if (e < 0) continue;
    const body = f.src.slice(s, e).replace(/\$\{[^}]*\}/g, x => '0'.repeat(x.length));
    const name = f.src.slice(Math.max(0, m.index - 80), m.index).match(/(\w+)\s*=\s*$/)?.[1] ?? '';
    out.push(...parseCss('._{' + body + '}', s - 3, true).map(r => ({ ...r, comp: name, sels: r.sels.map(x => x.replace(/^\._/, '&')), sel: r.sel.replace(/(^|, )\._/g, '$1&') })));
  }
  return f.css = out;
}
const allCss = files.flatMap(f => cssOf(f).map(r => ({ ...r, f })));
const compound = s => s.split(/\s*[\s>+~]\s*/).pop() || '';
const keyTokens = s => [...s.matchAll(/\.[\w-]+|\[role=["']?\w+["']?\]|^\w+|(?<=[\s>+~])\w+/g)].map(m => m[0]);

// ---------- project facts ----------
const markup = files.filter(f => !f.style && /\.(jsx|tsx|html?|vue|svelte|astro)$/.test(f.ext) || !f.style && /\.(js|ts)$/.test(f.ext) && /<\w[^>]*>[\s\S]*<\/\w+>|\/>/.test(f.src) && /return\s*\(?\s*</.test(f.src));
const TABLEISH = /<(table|thead|tbody|tr|th|td)\b|<(Table|TableRow|TableCell|TableHead|TableHeader|Tr|Td|Th|DataTable|DataGrid)\b|role\s*=\s*\{?["'](grid|table|treegrid|row|gridcell|columnheader|rowgroup)["']|useReactTable|useTable\(|createSvelteTable|useVueTable|flexRender|getCoreRowModel/;
const tableFiles = new Set(files.filter(f => !f.style && TABLEISH.test(f.src)).map(f => f.file));
const tableCss = r => tableFiles.has(r.f.file) || r.f.style || /\b(table|thead|tbody|tr|th|td)\b|row|cell|grid|column|col-/i.test(r.sel);
const tw = pkgs.map(p => ({ ...p.dependencies, ...p.devDependencies }.tailwindcss)).find(Boolean);
/* project facts are per package (the nearest package.json), so one example in a monorepo that
   gets it right doesn't excuse the others */
const roots = new Map();
const rootOf = file => { let d = path.dirname(path.resolve(file)); const seen = [];
  while (true) { if (roots.has(d)) break; seen.push(d); if (fs.existsSync(path.join(d, 'package.json')) || path.dirname(d) === d) { roots.set(d, d); break; } d = path.dirname(d); }
  const r = roots.get(d); seen.forEach(x => roots.set(x, r)); return r; };
files.forEach(f => f.root = rootOf(f.file));
const fact = test => { const by = new Set(); for (const f of files) if (test(f)) by.add(f.root); return f => by.has(f.root ?? rootOf(f.file)); };
const cssFact = test => fact(f => cssOf(f).some(test));
const ariaSortIn = fact(f => !f.style && /aria-sort|ariaSort/.test(f.src) || cssOf(f).some(r => /aria-sort/.test(r.sel)));
const fixedCss = cssFact(r => /table-layout\s*:\s*fixed/.test(r.body)), fixedTw = fact(f => !f.style && /\btable-fixed\b|tableLayout\s*:\s*['"]fixed/.test(f.src));
const fixedIn = f => fixedCss(f) || fixedTw(f);
const tabCss = cssFact(r => /tabular-nums|"tnum"|'tnum'/.test(r.body) && r.sels.some(s => /^(html|body|:root|\*|table|\.?[\w-]*table[\w-]*|td|th|\[role=["']?gridcell)$/i.test(compound(s))));
const tabTw = fact(f => !f.style && /<(table|Table|body|html)\b[^>]*tabular-nums/.test(f.src));
const tabularIn = f => tabCss(f) || tabTw(f);
const shiftIn = fact(f => !f.style && /shiftKey/.test(f.src));
const ariaSortAnywhere = files.some(ariaSortIn), fixedLayoutAnywhere = files.some(fixedIn), tabularGlobal = files.some(tabularIn);

// ---------- findings ----------
const found = [];
const add = (rule, f, idx, sure, snippet, msg) => found.push({ rule, file: f.file, line: idx < 0 ? 0 : lineAt(f, idx), sure, snippet: clip(snippet), msg });
const CLICK = /(?:^|\s)(onClick|onclick|@click(?:\.\w+)*|v-on:click|on:click|\(click\))\s*=/;
const INTERACTIVE = /<(button|a|input|select|textarea|label|Button|IconButton|Link|NavLink|Checkbox|Switch|Select|Menu|DropdownMenu|DropdownMenuTrigger|Popover|PopoverTrigger|Tooltip|ActionIcon|RowActions|\w*Actions?|\w*Menu)\b/;

// 1. grid-role: div tables with no table or grid roles
if (on('grid-role')) for (const f of markup) {
  if (/<(table|Table\w*|Tr|Td|Th|Thead|Tbody)\b/.test(f.src)) continue;      // a real table, or a library's table components
  const rowCls = [...f.src.matchAll(/<(div|li|section|article)\b[^>]*\b(?:class|className)\s*=\s*\{?["'`]([^"'`]*\b[\w-]*(?:row|Row)\b[^"'`]*)/g)];
  const cellCls = /<(div|span)\b[^>]*\b(?:class|className)\s*=\s*\{?["'`][^"'`]*\b[\w-]*(cell|Cell|col|column|td)\b/;
  const tableCls = f.src.match(/<(div|section)\b[^>]*\b(?:class|className)\s*=\s*\{?["'`]([^"'`]*\b[\w-]*(table|Table|datagrid|data-grid|DataGrid|grid-table)[\w-]*\b[^"'`]*)/);
  if (!tableCls || !rowCls.length || !cellCls.test(f.src)) continue;
  const roles = /role\s*=\s*\{?["'](grid|table|treegrid|row|rowgroup|columnheader|gridcell|cell|rowheader)["']/.test(f.src);
  if (roles) continue;
  add('grid-role', f, tableCls.index, true, `<${tableCls[1]} class="${tableCls[2]}">`, 'a table built from divs with no roles: a screen reader hears a flat run of text, with no columns, no headers and no "row 3 of 40". Use <table>, or role="table"/"grid" with role="row", "columnheader" and "cell"/"gridcell" on the parts.');
}
/* the same with styled components: Styled…Table, …Row, …Cell are all styled.div, and no roles anywhere in the package */
if (on('grid-role')) {
  const parts = new Map(), roled = fact(f => !f.style && /role\s*[=:]\s*\{?["'](grid|table|treegrid|row|gridcell|cell|columnheader)["']|setAttribute\(\s*["']role["']\s*,\s*["'](grid|table|row)/.test(f.src));
  for (const f of files.filter(f => !f.style)) for (const m of f.src.matchAll(/\b(?:const|let)\s+(\w*?(Table|Grid|Row|Tr|Cell|Td|Th)\w*)\s*=\s*styled(?:\.div|\(\s*["']div["']\s*\))/g)) {
    const kind = /Cell|Td|Th$/.test(m[2]) ? 'cell' : /Row|Tr/.test(m[2]) ? 'row' : 'table';
    const p = parts.get(f.root) ?? parts.set(f.root, {}).get(f.root); (p[kind] ??= { f, m });
  }
  for (const [, p] of parts) if (p.table && p.row && p.cell && !roled(p.table.f))
    add('grid-role', p.table.f, p.table.m.index, true, `${p.table.m[1]}, ${p.row.m[1]}, ${p.cell.m[1]} = styled.div`, 'a table built from styled divs with no table or grid roles anywhere: screen readers get no columns, no headers and no row count. Use <table> elements, or role="grid" (with keyboard navigation) / role="table" on the container and role="row", "columnheader", "gridcell" on the parts.');
}
if (on('grid-role')) for (const f of markup) {
  const g = f.src.match(/role\s*=\s*\{?["']grid["']/); if (!g) continue;
  if (/keydown|useGridNavigation|useKeyboard|roving|tabIndex=\{[^}]*(active|focus)|grid\(/i.test(f.src) || /react-data-grid|ag-grid|mui|DataGrid/.test(f.src)) continue;
  add('grid-role', f, g.index, false, g[0], 'role="grid" promises arrow-key navigation between cells (one tab stop, arrows, Home/End). Nothing here handles keys: implement it (grid() in the runtime), or use role="table" for a read-only table.');
}

// 2. aria-sort: sortable headers that never say which way they sort
if (on('aria-sort')) for (const f of markup) {
  let n = 0;
  for (const m of f.src.matchAll(/<(th|TableHead|TableHeader|Th|TableColumnHeader|HeaderCell|ColumnHeader|div|span|button|Button)\b/g)) {
    const t = tagAt(f.src, m.index);
    const header = /^(th|TableHead|Th|TableColumnHeader|HeaderCell|ColumnHeader)$/.test(t.name) || /columnheader/.test(t.attrs);
    const sortsHere = /getToggleSortingHandler|toggleSorting|onSort|handleSort|setSort|sortBy|requestSort|changeSort|\bsort\(|setOrder|toggleSort/.test(t.attrs);
    if (!sortsHere || !header && !/^(button|Button|div|span)$/.test(t.name)) continue;
    if (!header) {                                 // a sort button: is it inside a header cell of this file, or a header component?
      const before = f.src.slice(Math.max(0, m.index - 1500), m.index);
      if (!/<(th|TableHead|Th)\b[^>]*>[^]*$/.test(before) && !/ColumnHeader|HeaderCell|TableHead|SortableHeader|header/i.test(path.basename(f.file) + before.slice(-600))) continue;
    }
    const near = f.src.slice(Math.max(0, m.index - 1500), t.end + 1500);
    if (/aria-sort|ariaSort/.test(near) || /aria-sort|ariaSort/.test(f.src) && header) continue;
    if (++n > 6) break;
    const call = t.attrs.match(/[\w.$]*(getToggleSortingHandler|toggleSorting|onSort|handleSort|setSort|sortBy|requestSort|changeSort|sort|setOrder|toggleSort)\b(\([^)]*\)?)?/)?.[0] ?? '';
    add('aria-sort', f, m.index, !ariaSortIn(f), `<${t.name} … ${clip(call)} …>`, header
      ? 'a sortable header cell with no aria-sort: screen readers can\'t tell which column the table is sorted by, or in which direction. Set aria-sort="ascending" | "descending" on the sorted <th> (omit it on the others).'
      : 'a sort button in a header with no aria-sort anywhere near it. aria-sort belongs on the <th> itself ("ascending" / "descending"), with the button inside it; an arrow icon alone isn\'t announced.');
  }
}

// 3. numeric: number cells not right-aligned, or without tabular figures
const NUMVAL = /toFixed\(|toLocaleString\(|Intl\.NumberFormat|\bformat(Currency|Number|Price|Amount|Percent(age)?|Bytes|Money|Decimal|Count)\b|numberFormat|currencyFormatter|\.format\(\s*(row\.\w+\.)?(amount|price|total|cost|balance|value)|\b(amount|price|total|subtotal|qty|quantity|balance|revenue|cost|score|percent(age)?|seats|budget|salary|fee|rate|mrr|arr|count)\b(?=[\s)}"'\]]|\.(toFixed|toLocale))/i;
const RIGHT = /\btext-right\b|\btext-end\b|\bjustify-end\b|\bjustify-self-end\b|\bml-auto\b|\bitems-end\b|align\s*=\s*\{?["'](right|end)["']|textAlign\s*:\s*["'](right|end)|text-align\s*:\s*(right|end)|\b[\w-]*(num|numeric|number|amount|money|price|currency|right|end)[\w-]*\b|isNumeric|align:\s*["'](right|end)|numeric\b|type:\s*["']number["']/;
const TNUM = /tabular-nums|font-variant-numeric|tnum|font-mono|\bmono\b|monospace/;
if (on('numeric')) {
  const rightCls = new Set(), tnumCls = new Set();
  for (const r of allCss) for (const s of r.sels) for (const t of keyTokens(compound(s))) {
    if (/text-align\s*:\s*(right|end)|justify-content\s*:\s*(flex-)?end/.test(r.body)) rightCls.add(t.slice(1));
    if (/tabular-nums|tnum|monospace/.test(r.body)) tnumCls.add(t.slice(1));
  }
  for (const f of markup) {
    if (!tableFiles.has(f.file)) continue;
    let n = 0;
    for (const m of f.src.matchAll(/<(td|TableCell|Td|Cell|DataTableCell|div|span)\b/g)) {
      const t = tagAt(f.src, m.index); if (t.self) continue;
      const isCell = /^(td|TableCell|Td|Cell|DataTableCell)$/.test(t.name) || /gridcell|role=["']cell/.test(t.attrs);
      const kids = inner(f.src, t, 600);
      if (!isCell) {                                  // a cell renderer: cell: ({ row }) => <div>…</div>
        const lead = f.src.slice(Math.max(0, m.index - 120), m.index);
        if (!/\bcell\s*:\s*(\([^)]*\)|\w+)\s*=>\s*\(?\s*$|renderCell\s*[:=]\s*(\([^)]*\)|\w+)\s*=>\s*\(?\s*$|accessor\w*\s*[:=][^\n]*=>\s*\(?\s*$/.test(lead)) continue;
      }
      if (/<(td|TableCell|Td|div|table|button|Button|input|Checkbox|Badge|a|Link)\b/.test(kids) && isCell && kids.length > 300) continue;   // a container cell
      if (/colspan|colSpan/.test(t.attrs) || /[A-Za-z]{3,}/.test(kids.replace(/\{[^{}]*(\{[^{}]*\}[^{}]*)*\}/g, '').replace(/<[^>]*>/g, ''))) continue;   // a label or a footer, not a value
      const text = (kids.match(/\{[^{}]*(\{[^{}]*\}[^{}]*)*\}/g) ?? []).join(' ') + ' ' + (attr(t.attrs, 'key|data-key|headers')?.[0] ?? '');   // the values, not the words
      if (!NUMVAL.test(text) || /\b(date|time|ago|day|Date|phone|zip|id|Id|ID|version|year)\b/.test(kids.slice(0, 160)) && !/toFixed|NumberFormat|format(Currency|Price|Amount)/.test(kids)) continue;
      const back = f.src.slice(Math.max(0, m.index - 4000), m.index);
      const rowTag = [...back.matchAll(/<(tr|TableRow|Tr)\b/g)].pop(), tblTag = [...back.matchAll(/<(table|Table|TableBody|tbody)\b/g)].pop();
      const up = [rowTag, tblTag].filter(Boolean).map(x => tagAt(back, x.index).attrs).join(' ');
      const c = classes(t.attrs), near = t.attrs + ' ' + up + ' ' + f.src.slice(Math.max(0, m.index - 300), m.index).split(/<(td|TableCell|Td)\b/).pop();
      const own = c.split(/[\s"'`{}()]+/).filter(Boolean);
      const right = RIGHT.test(t.attrs) || /\btext-(right|end)\b|textAlign\s*:\s*["'](right|end)/.test(up) || own.some(x => rightCls.has(x)) || RIGHT.test(kids.match(/^\s*<\w+[^>]*>/)?.[0] ?? '');
      const tnum = tabularIn(f) || TNUM.test(near) || own.some(x => tnumCls.has(x)) || TNUM.test(kids.match(/^\s*<\w+[^>]*>/)?.[0] ?? '');
      if (right && tnum) continue;
      if (++n > 8) break;
      const what = NUMVAL.exec(text)?.[0] ?? 'a number';
      if (!right) add('numeric', f, m.index, isCell, `<${t.name}> … ${what} …`, `a number cell that isn't right-aligned: units, tens and decimals don't line up, so the column can't be scanned or compared. text-align: right (Tailwind text-right)${tnum ? '' : ' and font-variant-numeric: tabular-nums'}, on the header cell too.`);
      else add('numeric', f, m.index, false, `<${t.name}> … ${what} …`, 'right-aligned but in proportional figures: a 1 is narrower than an 8, so digits drift between rows. Add font-variant-numeric: tabular-nums (Tailwind tabular-nums) to the cell or the whole table.');
    }
  }
}

/* column definitions (TanStack, AG Grid, MUI, Mantine) for number fields with nothing that aligns them */
const NUMKEY = /^(amount|price|total|subtotal|qty|quantity|balance|revenue|cost|score|risk\w*|percent\w*|seats|budget|salary|fee|rate|count|visits|views|clicks|age|progress|size|mrr|arr|units|stock|population|value)$/i;
if (on('numeric')) for (const f of files.filter(f => !f.style)) {
  let n = 0;
  for (const m of f.src.matchAll(/\b(accessorKey|accessor|field|dataIndex)\s*:\s*["'`]([\w.]+)["'`]/g)) {
    if (!NUMKEY.test(m[2].split('.').pop())) continue;
    const obj = f.src.slice(Math.max(0, f.src.lastIndexOf('{', m.index)), m.index + 500).split(/\n\s*\},?\s*\n|\}\s*\)\s*,/)[0];
    if (/align|text-right|text-end|justify-end|numeric|type\s*:\s*["'](number|numericColumn|rightAligned)|cellClass|className|tabular|meta\s*:/i.test(obj)) continue;
    if (++n > 6) break;
    add('numeric', f, m.index, false, m[0], `a number column ("${m[2]}") with nothing that right-aligns it: rendered as text, the digits of different rows don't line up. Right-align its header and cells (e.g. meta: { align: "right" } read by your cell renderer, or type: "number"), with tabular figures.`);
  }
}

// 4. touch-actions: row actions that only exist on hover
const HOVERMEDIA = /hover\s*:\s*hover|any-hover\s*:\s*hover|pointer\s*:\s*fine/;
if (on('touch-actions')) {
  const touchFallback = allCss.some(r => /hover\s*:\s*none|pointer\s*:\s*coarse|any-pointer\s*:\s*coarse/.test(r.media) && /opacity\s*:\s*1|visibility\s*:\s*visible|display\s*:\s*(?!none)/.test(r.body));
  const ROWHOVER = /(^|[\s>])(tr|\.[\w-]*(row|Row|item|line|record)[\w-]*|\[role=["']?row["']?\]|&)(\.[\w-]+|\[[^\]]+\])*:hover\s*[>\s]\s*\S/;
  const hidden = new Map();
  for (const r of allCss) if (/(^|;)\s*(opacity\s*:\s*0(\.0+)?\s*(;|$|!)|visibility\s*:\s*hidden|display\s*:\s*none)/.test(r.body) && !/:hover/.test(r.sel))
    for (const s of r.sels) for (const t of keyTokens(compound(s))) hidden.set(t, r);
  for (const r of allCss) {
    if (!tableCss(r) || !r.sels.some(s => ROWHOVER.test(s))) continue;
    if (!/(^|;)\s*(opacity\s*:\s*(1|\.?[5-9])|visibility\s*:\s*visible|display\s*:\s*(?!none))/.test(r.body)) continue;
    const toks = r.sels.flatMap(s => keyTokens(compound(s)));
    if (toks.every(t => /resiz|handle|grip|drag/i.test(t))) continue;               // a column resize handle, not an action
    const h = toks.map(t => hidden.get(t)).find(Boolean);
    if (!h || HOVERMEDIA.test(h.media)) continue;                                 // hidden only where a pointer can hover: fine
    const focus = allCss.some(x => /:focus-within/.test(x.sel) && x.sels.some(s => toks.some(t => compound(s).includes(t))));
    add('touch-actions', r.f, r.at, !touchFallback, `${r.sel} { ${clip(r.body)} }`, `row actions that appear on hover only. On a phone or tablet there is no hover, so they never appear at all${focus ? '' : ', and keyboard users don\'t see them either'}. Hide them only inside @media (hover: hover) and (pointer: fine), and show them on :focus-within${focus ? '' : ' (and for the selected row)'}.`);
  }
  for (const f of markup) {
    for (const m of f.src.matchAll(/(?:^|[\s"'`{])(opacity-0|invisible|hidden)(?=[\s"'`}])[^"'`]{0,300}?\bgroup-hover(?:\/[\w-]+)?:(opacity-100|visible|flex|block|inline-flex|grid)\b/g)) {
      const cls = f.src.slice(Math.max(0, f.src.lastIndexOf('"', m.index) , f.src.lastIndexOf('`', m.index), f.src.lastIndexOf("'", m.index)), m.index + m[0].length + 200).split(/["'`]/)[1] ?? m[0];
      const all = f.src.slice(Math.max(0, m.index - 200), m.index + m[0].length + 200);
      if (/\[@media\(hover:none\)\]:|pointer-coarse:|\[@media\(pointer:coarse\)\]:|max-\[?hover|touch:|can-hover:|hover-none:|\[@media\(hover:hover\)\]:(opacity-0|invisible|hidden)|pointer-fine:(opacity-0|invisible|hidden)|(md|lg|sm):(opacity-0|invisible|hidden)/.test(all)) continue;
      if (!tableFiles.has(f.file) && !/row|Row|<tr|TableRow|item|Item|list|List/.test(all + path.basename(f.file))) continue;
      const focus = /group-focus-within:|focus-within:|group-has-\[:focus|group-data-\[(state=)?selected/.test(all);
      add('touch-actions', f, m.index, true, m[0].length > 72 ? `${m[1]} … group-hover:${m[2]}` : m[0], `actions hidden until their row (or header cell) is hovered. Touch screens have no hover, so they stay hidden${focus ? '' : ', and keyboard focus never reveals them'}. Hide them only where a pointer can hover ([@media(hover:hover)]:opacity-0, or pointer-fine:opacity-0 with a custom variant), and add group-focus-within:opacity-100.`);
    }
    for (const m of f.src.matchAll(/onMouseEnter\s*=\s*\{\s*\(\)\s*=>\s*set(\w*Hover\w*)\(\s*(true|[\w.]+)\s*\)/g)) {
      const v = m[1][0].toLowerCase() + m[1].slice(1).replace(/^set/, '');
      const use = f.src.match(new RegExp(`\\{\\s*!?\\(?\\s*(is)?${m[1].replace(/^set/, '').replace(/^\w/, c => `[${c}${c.toLowerCase()}]`)}\\w*[^}]{0,40}&&\\s*\\(?\\s*<`));
      if (use && (tableFiles.has(f.file) || /row/i.test(f.file))) add('touch-actions', f, use.index, true, clip(use[0]), 'row actions rendered only while the mouse is over the row: touch never fires mouseenter in a way that shows them, and keyboard users never see them. Render them always and hide them with CSS inside @media (hover: hover), revealed on :hover and :focus-within.');
      void v;
    }
  }
}

// 5. row-click: clickable rows that swallow their buttons, or a text selection
if (on('row-click')) for (const f of markup) {
  for (const m of f.src.matchAll(/<(tr|TableRow|Tr|Row|DataTableRow|div|li)\b/g)) {
    const t = tagAt(f.src, m.index); if (t.self) continue;
    const rowish = /^(tr|TableRow|Tr|Row|DataTableRow)$/.test(t.name) || /role\s*=\s*["']row["']|\b(class|className)\s*=\s*[{"'`][^"'`]*\b[\w-]*(table-?row|tr|row)\b/.test(t.attrs);
    const click = t.attrs.match(CLICK); if (!rowish || !click) continue;
    if (t.name !== 'tr' && t.name !== 'TableRow' && t.name !== 'Tr' && (!tableFiles.has(f.file) || !/cell|Cell|<td|gridcell|flexRender|renderCell/.test(inner(f.src, t, 4000)))) continue;
    const at = click.index + click[0].length;
    let handler = t.attrs.slice(at).trim().startsWith('{') ? balanced(t.attrs, t.attrs.indexOf('{', at)) : t.attrs.slice(at, at + 120);
    const named = handler.match(/^\s*(?:\(\)\s*=>\s*)?(?:this\.)?([\w$]+)\s*(?:\(|$)/)?.[1];
    if (named) { const def = f.src.match(new RegExp(`(?:function\\s+${named}\\s*\\(|(?:const|let|var)\\s+${named}\\s*=|${named}\\s*\\([^)]*\\)\\s*\\{)`)); if (def) handler += f.src.slice(def.index, def.index + 800); }
    const kids = inner(f.src, t, 8000);
    const guard = /closest\(|\.tagName|target\s*!==?\s*\w*\.?currentTarget|currentTarget\s*!==?\s*\w*\.?target|isInteractive|composedPath|stopPropagation|\.contains\(\s*e(vent)?\.target|data-no-row-click|rowClick\(/.test(handler) || /stopPropagation|data-tb-stop|onClickCapture/.test(kids);
    const inside = kids.match(INTERACTIVE);
    const cellRender = /flexRender\(|\.render\(['"]Cell|renderCell|cell\.column\.columnDef\.cell|<\w*Cell\b/.test(kids);
    const snip = `<${t.name} ${clip(click[0] + handler.split('\n')[0])}>`;
    if (!guard && (inside || cellRender))
      add('row-click', f, m.index, !!inside, snip, inside
        ? `the whole row opens on click, and it contains ${/^[aeiouAEIOU]/.test(inside[1]) ? 'an' : 'a'} ${inside[1]}: clicking that ${inside[1]} also opens the row (the click bubbles). Ignore clicks whose target is inside a control: if (e.target.closest("a, button, input, label, [data-row-stop]")) return; or rowClick() from the runtime.`
        : 'the whole row opens on click and renders arbitrary cells (checkboxes, menus, links): their clicks bubble up and open the row too. Ignore clicks from inside controls with e.target.closest(…), or rowClick() from the runtime.');
    if (!/getSelection|selectionchange|rowClick\(/.test(handler + f.src.slice(0, 0)) && !/getSelection/.test(f.src))
      add('row-click', f, m.index, false, snip, 'a click that ends a text selection opens the row, so nobody can select and copy a value from it. Return early when window.getSelection().toString() is not empty (and on a pointer drag of more than 4 px).');
    if (/onMouseDown\s*=\s*\{[^}]*preventDefault|select-none|user-select\s*:\s*none|userSelect\s*:\s*["']none/.test(t.attrs))
      add('row-click', f, m.index, true, snip, 'the row blocks text selection (preventDefault on mousedown, or user-select: none), so emails, IDs and amounts can\'t be copied. Let the row select text and skip the click when a selection exists instead.');
  }
}

// 6. select-all: a header checkbox with no "some" state; selection with no shift-click range
if (on('select-all')) {
  const SELECTALL = /toggleAllRowsSelected|toggleAllPageRowsSelected|getToggleAllRowsSelectedHandler|getToggleAllPageRowsSelectedHandler|getIsAllRowsSelected|getIsAllPageRowsSelected|onSelectAll|handleSelectAll|toggleAll\w*|selectAll\w*|isAllSelected|allSelected|aria-label\s*=\s*\{?["'`]Select all/;
  const SOME = /indeterminate|getIsSomeRowsSelected|getIsSomePageRowsSelected|["']mixed["']|isIndeterminate|someSelected|isSomeSelected|partial(ly)?Selected|checked\s*=\s*\{[^}]*["']indeterminate["']/i;
  let rowsSelect = null;
  for (const f of markup) {
    const m = [...f.src.matchAll(new RegExp(SELECTALL.source, 'g'))].find(x => /checkbox|Checkbox|type\s*=\s*["']checkbox/.test(f.src.slice(Math.max(0, x.index - 400), x.index + 400)));
    if (/getToggleSelectedHandler|toggleSelected|onSelectRow|onRowSelect|selectedRows|rowSelection/.test(f.src) && tableFiles.has(f.file)) rowsSelect ??= f;
    if (!m || !tableFiles.has(f.file) && !/checkbox|Checkbox/.test(f.src)) continue;
    if (!/checkbox|Checkbox|type\s*=\s*["']checkbox/.test(f.src)) continue;
    if (SOME.test(f.src) || /slot\s*=\s*["']selection["']/.test(f.src)) continue;   // React Aria's selection slot draws the mixed state itself
    add('select-all', f, m.index, true, m[0], 'a select-all checkbox with no indeterminate state: with 3 of 40 rows selected it shows empty, as if nothing were selected. Set input.indeterminate = some && !all (it\'s a property, not an attribute; React needs a ref), or checked="indeterminate" / aria-checked="mixed" on a custom checkbox.');
  }
  if (rowsSelect && !shiftIn(rowsSelect)) found.push({ rule: 'select-all', file: rowsSelect.file, line: 0, sure: false, snippet: 'row selection with no shiftKey anywhere', msg: 'rows can be selected one by one, but nothing handles shift-click: selecting 20 rows takes 20 clicks. Select the range from the last clicked row when e.shiftKey is set (and prevent text selection on shift-mousedown).' });
}

// 7. sticky: sticky headers or columns with no background, or no stacking order
if (on('sticky')) {
  const STICKYSEL = /(^|[\s>,])(thead|th|tr|\[role=["']?(columnheader|row|rowgroup)["']?\]|\.[\w-]*(head|header|Head|Header|th|col|column|pin|pinned|sticky|frozen|fixed|first)[\w-]*)(\.[\w-]+|\[[^\]]+\]|:[\w-]+(\([^)]*\))?)*$/;
  const bgFor = new Set(), zFor = new Set();
  for (const r of allCss) for (const s of r.sels) for (const t of keyTokens(compound(s).replace(/::?[\w-]+(\([^)]*\))?/g, ''))) {
    if (/background(-color)?\s*:\s*(?!none|transparent|inherit|initial|unset)/.test(r.body)) bgFor.add(t);
    if (/z-index\s*:\s*(?!auto|0\b|initial|unset)/.test(r.body)) zFor.add(t);
  }
  for (const r of allCss) {
    if (!/position\s*:\s*(-webkit-)?sticky/.test(r.body) || !tableCss(r)) continue;
    if (!r.sels.some(s => STICKYSEL.test(compound(s).replace(/::?[\w-]+(\([^)]*\))?$/, '')) || /\b(thead|th)\b/.test(s))) continue;
    const toks = r.sels.flatMap(s => keyTokens(compound(s).replace(/::?[\w-]+(\([^)]*\))?/g, '')));
    const cellBg = toks.every(t => t.startsWith('.')) && bgFor.has('td') && bgFor.has('th');   // a class on cells whose td/th rules paint the background
    const bg = /background(-color)?\s*:\s*(?!none|transparent|inherit|initial|unset)/.test(r.body) || toks.some(t => bgFor.has(t)) || cellBg;
    const z = /z-index\s*:\s*(?!auto|0\b|initial|unset)/.test(r.body) || toks.some(t => zFor.has(t));
    const thead = r.sels.some(s => /\bthead\b|^tr$|\[role=["']?rowgroup/.test(compound(s)));
    const inherits = allCss.some(x => x.f.root === r.f.root && /\b(thead|th)\b/.test(x.sel) && /background(-color)?\s*:\s*inherit/.test(x.body)) && allCss.some(x => x.f.root === r.f.root && /table/i.test(compound(x.sels[0] ?? '')) && /background(-color)?\s*:\s*(?!none|transparent|inherit)/.test(x.body));
    if (!bg && !(thead && allCss.some(x => /\bth\b/.test(x.sel) && /background/.test(x.body))))
      add('sticky', r.f, r.at, !inherits, `${r.sel} { position: sticky }`, 'a sticky header or column with no background: the rows scroll through it and the text of both is printed over each other. Give the sticky cells the table\'s opaque surface color (not transparent, not a translucent tint).');
    if (!z) add('sticky', r.f, r.at, true, `${r.sel} { position: sticky }`, 'sticky with no z-index: anything positioned inside the rows (badges, avatars, pinned cells, menus) paints over the header as it scrolls under. Give the header its own stacking level (z-index above pinned cells, which sit above plain cells).');
  }
  for (const r of allCss) if (/border-collapse\s*:\s*collapse/.test(r.body) && r.sels.some(s => /^table$|^\.[\w-]*(table|grid)$/i.test(compound(s))) && allCss.some(x => /position\s*:\s*sticky/.test(x.body) && x.f === r.f))
    add('sticky', r.f, r.at, false, `${r.sel} { border-collapse: collapse }`, 'collapsed borders don\'t move with sticky cells: the header\'s bottom line stays behind in the scroller. Use border-collapse: separate; border-spacing: 0 and put the borders on the cells.');
  for (const f of markup) for (const m of f.src.matchAll(/<(thead|th|tr|TableHeader|TableHead|Thead|Th|div)\b/g)) {
    const t = tagAt(f.src, m.index), c = classes(t.attrs);
    if (!/(^|\s|["'`])sticky(\s|["'`]|$)/.test(c)) continue;
    if (t.name === 'div' && !/header|head|col|th\b|pinned/i.test(c + t.attrs) || !tableFiles.has(f.file)) continue;
    const bg = /\bbg-(?!transparent|none|opacity|clip|gradient|blend)[\w[/#.-]+/.test(c) || /background/.test(t.attrs), z = /\bz-(\d+|\[\d+\])/.test(c) || /zIndex/.test(t.attrs);
    if (!bg) add('sticky', f, m.index, true, `<${t.name} class="${clip(c)}">`, 'sticky with no background class: rows show through the header as they scroll under it. Add the surface color (bg-background, bg-white dark:bg-…).');
    if (!z) add('sticky', f, m.index, !/<thead|TableHeader|Thead/.test(`<${t.name}`) ? true : false, `<${t.name} class="${clip(c)}">`, 'sticky with no z- class: positioned content in the rows (badges, avatars, pinned cells) paints over it while scrolling. Add z-10 (and z-20 where a pinned column meets the header).');
  }
  for (const f of files.filter(f => !f.style && tableFiles.has(f.file)))
    for (const m of f.src.matchAll(/position\s*:\s*["']sticky["']/g)) {
      const obj = f.src.slice(Math.max(0, f.src.lastIndexOf('{', m.index)), f.src.indexOf('}', m.index) + 1);
      if (!/background/.test(obj) && obj.length < 600) add('sticky', f, m.index, false, clip(obj), 'an inline sticky style with no background next to it: check that the cell gets an opaque background somewhere, or rows will show through.');
    }
}

// 8. expand: expandable rows animated with a fixed (max-)height
if (on('expand')) {
  const EXPANDISH = /row|detail|expand|expanded|sub-?row|nested|child|collapse|collapsible|drawer|reveal|panel|content|open/i;
  for (const r of allCss) {
    const tr = decl(r.body, 'transition') ?? decl(r.body, 'transition-property') ?? '';
    if (!/max-height|(^|[\s,])height\b|\ball\b/.test(tr)) continue;
    if (!tableFiles.has(r.f.file) && !/\b(tr|td)\b|row|detail|expand|sub-?row/i.test(r.sel)) continue;
    if (!EXPANDISH.test(r.sel)) continue;
    const siblings = allCss.filter(x => x.f === r.f && x.sels.some(s => r.sels.some(y => keyTokens(compound(y)).some(t => compound(s).includes(t)))));
    const fixed = siblings.map(x => x.body.match(/max-height\s*:\s*(\d{3,}|[5-9]\d)(px|rem|em|vh)/) ?? x.body.match(/(?:^|;)\s*height\s*:\s*(\d{2,})(px|rem|em)/)).find(Boolean);
    if (!fixed) continue;
    add('expand', r.f, r.at, true, `${r.sel} { transition: ${clip(tr)} } … ${fixed[0].trim()}`, `the expand animates towards a fixed ${/max/.test(fixed[0]) ? 'max-height' : 'height'} (${fixed[1]}${fixed[2]}), a guess. Taller content gets cut off; shorter content runs the easing at a speed you never chose, and the close sits still before it moves. Animate the measured height (expand() in the runtime), grid-template-rows 0fr → 1fr, or height: auto with interpolate-size: allow-keywords.`);
  }
  for (const f of markup) {
    for (const m of f.src.matchAll(/\bmax-h-0\b[^"'`]{0,200}|\bmax-h-(\[\d+(px|rem|vh)\]|\d{2,}|screen)\b[^"'`]{0,200}/g)) {
      const around = f.src.slice(Math.max(0, m.index - 300), m.index + 300);
      if (!/transition|duration-/.test(around) || !/max-h-0|h-0/.test(around) || !/max-h-(\[\d+|\d{2,}|screen)/.test(around)) continue;
      if (!tableFiles.has(f.file) && !/row|expand|detail/i.test(around)) continue;
      add('expand', f, m.index, true, m[0].slice(0, 60), 'max-h-0 to a fixed max-h-[…] is a height guess: content taller than it is clipped, and the close waits while the max-height shrinks down to the real height. Animate the real height (expand() in the runtime, or grid-rows-[0fr] → grid-rows-[1fr]).');
      break;
    }
    for (const m of f.src.matchAll(/\b(maxHeight|height)\s*:\s*[\w.?!]*\s*(isExpanded|expanded|open|isOpen|getIsExpanded\(\))\s*\?\s*["']?(\d{2,})(px)?["']?\s*:\s*["']?0/g))
      add('expand', f, m.index, true, m[0], `the row opens to a hard-coded ${m[3]}px: content taller than that is cut off, shorter content leaves a gap. Measure the content (scrollHeight) and animate to that, then let it go back to auto.`);
  }
}

// 9. widths: tables whose column widths come from the data
if (on('widths')) for (const f of markup) {
  if (!tableFiles.has(f.file) || fixedIn(f)) continue;
  const tm = f.src.match(/<(table|Table|DataTable)\b(?![^>]*role\s*=\s*["']presentation)/); if (!tm) continue;
  const hint = /table-fixed|table-layout|tableLayout|<colgroup|<col\b|getSize\(\)|\.getSize\(|columnSizing|columnResizeMode|\bsize\s*:\s*\d|\bwidth\s*=\s*\{?["']?\d|style\s*=\s*\{\{[^}]*\b(min)?[wW]idth|\bw-\[\d|\bw-\d+\b|\bmin-w-\[\d|\bmin-w-\d|width:\s*["']?\d|minSize|maxSize|colWidths|columnWidths|gridTemplateColumns|grid-cols-\[/.test(f.src);
  if (hint) continue;
  const async = /useQuery|useSWR|useInfiniteQuery|fetch\(|axios|\$fetch|useFetch|isLoading|isFetching|loading|createResource|load\s*\(|useAsync|trpc\.|api\./.test(f.src);
  if (!async && !/\.map\(\s*\(?\s*\w+/.test(f.src)) continue;
  add('widths', f, tm.index, async, `<${tm[1]}> with no column widths`, `the columns are sized by their content (table-layout: auto), so they jump when the data ${async ? 'loads, ' : ''}changes, sorts or pages, and the skeleton has different widths from the rows that replace it. Give each column a width (<colgroup>, th widths, TanStack size) and set table-layout: fixed.`);
}

// 10. refetch: tables that blank out while they refetch
if (on('refetch')) for (const f of files.filter(f => !f.style && tableFiles.has(f.file))) {
  for (const m of f.src.matchAll(/\b(isFetching|isRefetching|isValidating|fetching|refreshing|isRefreshing)\b\s*(\?|&&|\)\s*(\{\s*)?return)\s*\(?\s*(<\s*([\w.]+)|null)/g)) {
    const what = m[5] ?? 'null';
    if (!/spin|load|skeleton|progress|placeholder|null|empty|fallback/i.test(what)) continue;
    add('refetch', f, m.index, true, m[0], `${m[1]} is true on every background refetch, not just the first load, so the table is swapped for ${what === 'null' ? 'nothing' : `<${what}>`} each time: rows vanish, scroll and selection reset. Show the table with its rows and a thin progress line (aria-busy) while refetching; reserve the skeleton for the very first load (isPending / no data yet).`);
  }
  const local = f.src.match(/\[\s*(\w*[lL]oading\w*)\s*,\s*(set\w+)\s*\]\s*=\s*(?:React\.)?useState/);
  if (local) {
    const [, v, set] = local;
    const toggles = new RegExp(`${set}\\(\\s*true\\s*\\)`).test(f.src);
    const blank = f.src.match(new RegExp(`(if\\s*\\(\\s*${v}\\s*\\)\\s*(\\{\\s*)?return|\\{\\s*${v}\\s*\\?\\s*\\(?\\s*<\\s*(\\w+))`));
    const deps = /useEffect\(\s*\(\)\s*=>[\s\S]{0,800}?\},\s*\[[^\]]*\b(page|sort|order|filter|query|search|params|pageIndex|sorting|pagination|cursor)\w*/i.test(f.src);
    if (toggles && blank && deps)
      add('refetch', f, blank.index, true, clip(blank[0]), `${v} is set again on every page, sort or filter change, and the table is replaced while it's true: the rows blank out and the layout collapses on each refetch. Keep the old rows on screen until the new ones arrive (aria-busy and a progress line), and use the skeleton only when there are no rows yet.`);
  }
  for (const m of f.src.matchAll(/\b(set(?:Data|Rows|Items|Records|List|Results|Users|Entries))\(\s*\[\s*\]\s*\)/g)) {
    const after = f.src.slice(m.index, m.index + 400);
    if (/await|fetch\(|\.then\(|axios|api\./.test(after)) add('refetch', f, m.index, !/Results|List|Entries/.test(m[1]), m[0], 'the rows are cleared before the request goes out, so the table flashes empty (or to its empty state) on every refresh. Replace the rows when the response arrives instead.');
  }
  const q = f.src.match(/useQuery\(\s*\{[\s\S]{0,400}?queryKey\s*:\s*\[[^\]]*\b(page|pageIndex|sorting|sort|filters?|search|pagination|cursor)\b[^\]]*\]/);
  if (q && !/keepPreviousData|placeholderData/.test(f.src) && /isLoading|isPending|status\s*===\s*["'](loading|pending)/.test(f.src))
    add('refetch', f, q.index, false, clip(q[0]), 'the query key changes with the page, sort or filter, and nothing keeps the previous rows: each change is a fresh load, so the table drops back to its loading state. Add placeholderData: keepPreviousData (React Query 5) or keepPreviousData: true (4).');
}

// ---------- report ----------
const sure = found.filter(x => x.sure).length, unsure = found.filter(x => !x.sure).length;
if (opt.json) {
  console.log(JSON.stringify({ files: files.length, tables: tableFiles.size, ariaSort: ariaSortAnywhere, fixedLayout: fixedLayoutAnywhere, tabularNums: tabularGlobal, tailwind: tw || null, findings: found }, null, 2));
} else {
  console.log(`Scanned ${files.length} files, ${tableFiles.size} with tables.  aria-sort used: ${ariaSortAnywhere ? 'yes' : 'no'} · table-layout fixed: ${fixedLayoutAnywhere ? 'yes' : 'no'} · tabular figures on tables: ${tabularGlobal ? 'yes' : 'no'}${tw ? ` · Tailwind: ${tw}` : ''}\n`);
  for (const r of RULES) {
    const list = found.filter(x => x.rule === r).sort((a, b) => b.sure - a.sure || a.file.localeCompare(b.file) || a.line - b.line);
    if (!list.length) continue;
    console.log(`■ ${r}  ${list.filter(x => x.sure).length} ✗ · ${list.filter(x => !x.sure).length} ?`);
    const folded = new Map();
    for (const x of list) {
      const same = list.filter(y => !y.sure && !x.sure && y.file === x.file && y.msg === x.msg);
      if (!opt.all && !x.sure && same.length > 3) {
        if (folded.has(x.file + x.msg)) continue; folded.set(x.file + x.msg, 1);
        console.log(`    ? ${x.file}  ${same.length}× lines ${same.slice(0, 8).map(y => y.line).join(', ')}${same.length > 8 ? '…' : ''}`);
        console.log(`      ${x.msg}`); continue;
      }
      console.log(`    ${x.sure ? '✗' : '?'} ${x.file}${x.line ? ':' + x.line : ''}  ${x.snippet}`);
      console.log(`      ${x.msg}`);
    }
    console.log('');
  }
  console.log(`${sure} problem${sure === 1 ? '' : 's'} (✗)${unsure ? `, ${unsure} to check by eye (?)` : ''}.`);
  console.log('Heuristic: read each one in context before changing it.');
}
if (opt.check && sure) process.exit(1);
