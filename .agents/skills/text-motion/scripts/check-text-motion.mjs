#!/usr/bin/env node
// check-text-motion.mjs — find the classic janks of text that changes: numbers that update without
// tabular figures, text swapped inside setInterval, streamed replies that re-render the whole
// message, labels whose width snaps, live regions that announce every tick, and animation with no
// prefers-reduced-motion path.
//
// Zero dependencies. Heuristic, not a parser: treat the output as a first pass that a human
// (or Claude) confirms in context.
//
//   node check-text-motion.mjs [dirs…] [--only rule,rule] [--json] [--check]
//
// --only    run some rules: tabular-nums, interval-text, stream-rerender, width-snap,
//           live-ticker, reduced-motion
// --json    machine-readable output
// --check   exit 1 when there are ✗ findings (for CI / pre-commit)

import fs from 'node:fs';
import path from 'node:path';

// ---------- args ----------
const argv = process.argv.slice(2);
const opt = { dirs: [], only: null, json: false, check: false };
for (let i = 0; i < argv.length; i++) {
  const a = argv[i];
  if (a === '--only') opt.only = new Set(argv[++i].split(',').map(s => s.trim()));
  else if (a === '--json') opt.json = true;
  else if (a === '--check') opt.check = true;
  else opt.dirs.push(a);
}
if (!opt.dirs.length) opt.dirs.push('.');
const RULES = ['tabular-nums', 'interval-text', 'stream-rerender', 'width-snap', 'live-ticker', 'reduced-motion'];
const on = r => !opt.only || opt.only.has(r);

// ---------- file walk ----------
const SKIP_DIRS = new Set(['node_modules', '.git', 'dist', 'build', '.next', 'out', 'coverage', 'vendor',
  '.svelte-kit', '.nuxt', '.turbo', '.cache', '.output', '.vercel', '__snapshots__', 'storybook-static']);
const CODE = new Set(['.html', '.htm', '.jsx', '.tsx', '.js', '.ts', '.mjs', '.cjs', '.vue', '.svelte', '.astro']);
const STYLE = new Set(['.css', '.scss', '.sass', '.less', '.pcss']);
const files = [];
function walk(p) {
  let st; try { st = fs.statSync(p); } catch { return; }
  if (st.isDirectory()) {
    if (SKIP_DIRS.has(path.basename(p)) || (path.basename(p).startsWith('.') && p !== '.')) return;
    for (const f of fs.readdirSync(p)) walk(path.join(p, f));
  } else {
    const ext = path.extname(p).toLowerCase(), base = path.basename(p);
    if (!CODE.has(ext) && !STYLE.has(ext)) return;
    if (/\.min\.|\.d\.ts$|\.test\.|\.spec\.|\.stories\./.test(base) || base === 'text-motion.js') return;
    const src = fs.readFileSync(p, 'utf8');
    if (src.length > 600_000 || src.split('\n', 5).some(l => l.length > 3000)) return;   // bundles, minified
    files.push({ file: p, ext, src, style: STYLE.has(ext) });
  }
}
opt.dirs.forEach(walk);

// ---------- helpers ----------
const lineAt = (src, i) => { let n = 1; for (let k = 0; k < i && k < src.length; k++) if (src.charCodeAt(k) === 10) n++; return n; };
const clip = s => { s = s.replace(/\s+/g, ' ').trim(); return s.length > 70 ? s.slice(0, 67) + '…' : s; };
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
/* CSS rule blocks: [selector, body, index] (nesting flattened; good enough for these checks) */
function rules(src) {
  const out = [], re = /([^{}]+)\{([^{}]*)\}/g; let m;
  const clean = src.replace(/\/\*[\s\S]*?\*\//g, m => m.replace(/[^\n]/g, ' '));
  while ((m = re.exec(clean))) out.push([m[1].trim(), m[2], m.index + m[0].indexOf(m[1].trim())]);
  return out;
}
const styleText = f => f.style ? f.src : [...f.src.matchAll(/<style[^>]*>([\s\S]*?)<\/style>/gi)].map(m => m[1]).join('\n');

// ---------- project facts ----------
const TNUM = /tabular-nums|["']tnum["']|\btnum\b|fontVariantNumeric\s*:\s*["']tabular|font-variant-numeric:\s*tabular/;
const tabularClasses = new Set();
let globalTabular = false;
for (const f of files) for (const [sel, body] of rules(styleText(f))) {
  if (!TNUM.test(body)) continue;
  if (/(^|,)\s*(html|body|:root|\*|:host)\s*(?=,|$)/.test(sel)) globalTabular = true;
  for (const m of sel.matchAll(/\.([\w-]+)/g)) tabularClasses.add(m[1]);
}
if (files.some(f => !f.style && /<(html|body)\b[^>]*class(Name)?=["'{][^>]*\btabular-nums\b/.test(f.src))) globalTabular = true;
const REDUCE = /prefers-reduced-motion|useReducedMotion|reducedMotion|usePrefersReducedMotion|matchMedia\([^)]*reduce/;
const reduceAnywhere = files.some(f => REDUCE.test(f.src));
const cssReduce = files.some(f => /prefers-reduced-motion/.test(styleText(f)));

// ---------- findings ----------
const found = [];
const add = (rule, f, idx, sure, snippet, msg) => found.push({ rule, file: f.file, line: lineAt(f.src, idx), sure, snippet: clip(snippet), msg });

const NUMERIC_WORDS = new Set(`count counter counts total totals price prices amount balance cost costs score points timer elapsed
remaining countdown seconds secs minutes mins hours duration progress percent percentage pct qty quantity views likes followers
votes tokens credits usage revenue mrr arr eta stock bid ask rate fps ms kb mb gb`.split(/\s+/));
const numericName = e => (e.match(/[A-Za-z_$][\w$]*/g) || []).find(id => id.replace(/([a-z\d])([A-Z])/g, '$1 $2').toLowerCase().split(/[\s_$]+/).some(w => NUMERIC_WORDS.has(w)));
const NUMERIC_CALL = /\.(toFixed|toLocaleString|toPrecision)\s*\(|\bformat(Number|Currency|Price|Money|Duration|Time|Bytes|Percent|Compact)\s*\(|NumberFormat|\bnumeral\(|\bpadStart\s*\(\s*2/;
const TICKY = /\b(timer|elapsed|remaining|countdown|seconds|secs|clock|eta)\b/i;
const UPDATES = /setInterval|requestAnimationFrame|onmessage|subscribe\(|\.on\(\s*['"]|useInterval|setTimeout|addEventListener\(\s*['"](message|tick)/;

for (const f of files) {
  const { src } = f;
  const css = styleText(f);
  const states = new Set([...src.matchAll(/\[\s*(\w+)\s*,\s*set\w+\s*\]\s*=\s*(React\.)?use(State|Reducer)/g)].map(m => m[1]));
  const updates = UPDATES.test(src) || states.size > 0;

  // 1. numbers that update, without tabular figures
  if (on('tabular-nums') && !globalTabular && !f.style) {
    const mustache = /\.(vue|svelte|html?|astro)$/.test(f.ext);
    const exprs = [...src.matchAll(mustache ? /\{\{\s*([^{}]{1,120}?)\s*\}\}|\{\s*([^{}]{1,120}?)\s*\}/g : /\{\s*([^{}]{1,120}?)\s*\}/g)];
    const seen = new Set();
    for (const m of exprs) {
      const e = (m[1] ?? m[2]).trim(), i = m.index, j = i + m[0].length;
      // only text children: plain text back to a tag's ">" and forward to the next "<"
      const back = src.slice(Math.max(0, i - 200), i), gt = back.lastIndexOf('>');
      if (gt < 0 || back[gt - 1] === '=' || /[<>{}();=]/.test(back.slice(gt + 1)) || !/^[^<>{}();=]*</.test(src.slice(j, j + 200))) continue;
      if (!e || /^\.\.\.|=>|^["'`]|^\/\*/.test(e)) continue;
      const name = numericName(e), call = NUMERIC_CALL.test(e);
      if (!name && !call) continue;
      const tags = [...src.slice(Math.max(0, i - 700), i).matchAll(/<([a-zA-Z][\w.-]*)((?:[^<>"']|"[^"]*"|'[^']*'|\{[^{}]*\})*)>/g)].slice(-3);
      if (!tags.length) continue;
      const attrs = tags.map(t => t[2]).join(' ');
      if (TNUM.test(attrs) || [...attrs.matchAll(/class(?:Name)?=\s*(?:"([^"]*)"|'([^']*)'|\{[^}]*?["'`]([^"'`]*)["'`])/g)].some(c => (c[1] ?? c[2] ?? c[3] ?? '').split(/\s+/).some(k => tabularClasses.has(k) || k === 'tabular-nums' || k === 'font-mono'))) continue;
      const ln = lineAt(src, i); if (seen.has(ln)) continue; seen.add(ln);
      if (!updates) continue;                                                                 // static tables and labels
      const sure = states.has(name) || TICKY.test(e);
      add('tabular-nums', f, i, sure, `${m[0]} in <${tags.at(-1)[1]}>`, 'digits change width as it updates. Add font-variant-numeric: tabular-nums (Tailwind: tabular-nums) to the element, or render it with roll().');
    }
    for (const m of src.matchAll(/\.(textContent|innerText)\s*=\s*([^;\n]{1,120})/g)) {
      if ((numericName(m[2]) || NUMERIC_CALL.test(m[2])) && !/['"]\s*$/.test(m[2]) && !TNUM.test(src)) add('tabular-nums', f, m.index, UPDATES.test(src), m[0], 'a number written as text with no tabular figures in this file: its width jitters on every update. Set tabular-nums on the element (or use roll()).');
    }
  }

  // 2. text swapped inside setInterval / per-frame count-ups
  if (on('interval-text') && !f.style) {
    for (const m of src.matchAll(/\bsetInterval\s*\(/g)) {
      const body = balanced(src, m.index + m[0].length - 1);
      const w = body.match(/\.(textContent|innerText|innerHTML|nodeValue)\s*\+?=|\.text\(\s*[^)]/);
      if (w) add('interval-text', f, m.index + m[0].length + body.indexOf(w[0]), true, w[0], 'text replaced on a timer snaps every tick. Animate the change instead: roll() for numbers, scramble() for codes, swap() for words; compute time displays from Date.now(), not from tick counts.');
    }
    const loops = new Set([...src.matchAll(/\brequestAnimationFrame\s*\(\s*(\w+)\s*\)/g)].map(m => m[1]));
    for (const name of loops) {
      const def = src.match(new RegExp(`function\\s+${name}\\s*\\([^)]*\\)\\s*\\{|(const|let|var)\\s+${name}\\s*=\\s*(\\([^)]*\\)|\\w+)\\s*=>\\s*\\{`));
      if (!def) continue;
      const at = def.index + def[0].length - 1, body = balanced(src, at);
      const w = body.match(/\.(textContent|innerText)\s*=\s*[^;\n]*(Math\.(round|floor|ceil)|toFixed|toLocaleString|format)/);
      if (w) add('interval-text', f, at + 1 + body.indexOf(w[0]), false, w[0], `a per-frame count-up in ${name}(): digits flicker through values nobody reads, and a live region would announce each one. Roll the digits once with roll(), or keep it with tabular-nums and a reduced-motion path.`);
    }
  }

  // 3. streamed replies that re-render the whole message
  if (on('stream-rerender') && !f.style && /for\s+await\s*\(|getReader\s*\(|EventSource|text\/event-stream|streamText|useChat|useCompletion|\.on\(\s*['"]data['"]|onmessage\s*=|fetchEventSource/.test(src)) {
    for (const m of src.matchAll(/\.innerHTML\s*(\+)?=\s*([^;\n]{0,120})/g)) {
      if (m[1] || /marked|markdown|md\.render|parse|render|html/i.test(m[2])) add('stream-rerender', f, m.index, true, m[0], 'the whole message DOM is rebuilt on every chunk: text reflows, selection is lost, nothing can fade in. Append only new words (stream()), and render markdown per finished block.');
    }
    for (const m of src.matchAll(/\.(textContent|innerText)\s*\+=/g)) add('stream-rerender', f, m.index, true, m[0], 'textContent += rewrites the entire text node per chunk and reveals half words. Append words with stream(el).push(delta).');
    for (const m of src.matchAll(/\bset(\w+)\(\s*\(?\s*(\w+)\s*\)?\s*=>\s*\2\s*\+\s*(?!\d)|\bset(\w+)\(\s*(\w+)\s*\+\s*(chunk|delta|token|text|content|part|piece|value)\b/g)) add('stream-rerender', f, m.index, false, m[0], 'each token re-renders the full message (and re-parses its markdown). Memoize finished blocks and stream only the last one, or push deltas to stream() through a ref.');
    for (const m of src.matchAll(/<(ReactMarkdown|Markdown|MarkdownRenderer|MDXRemote)\b[^>]*>\s*\{\s*([\w.?]+)\s*\}/g)) add('stream-rerender', f, m.index, false, m[0], `markdown for the whole message is parsed again on every token. Split it into blocks, memoize the finished ones, and render only the streaming tail.`);
  }

  // 4. widths that snap
  if (on('width-snap')) {
    for (const [sel, body, i] of rules(css)) {
      if (/transition[^;]*\b(width|inline-size|all)\b/.test(body) && /(^|;)\s*(width|inline-size)\s*:\s*(auto|fit-content|max-content|min-content)/.test(body) && !/interpolate-size|calc-size/.test(src))
        add('width-snap', f, f.style ? i : src.indexOf(sel), true, `${sel} { width: auto; transition: width }`, 'a transition to or from width: auto does nothing: the width snaps. Add interpolate-size: allow-keywords (Chromium), or measure and animate pixel widths (swap() does).');
    }
    if (!f.style) for (const m of src.matchAll(/(?<![=\w])\{\s*([\w.!?]+)\s*\?\s*(['"`])([^'"`{}$]{1,40})\2\s*:\s*(['"`])([^'"`{}$]{1,40})\4\s*\}/g)) {
      if (/=\s*$/.test(src.slice(Math.max(0, m.index - 2), m.index)) || Math.abs(m[3].length - m[5].length) < 2) continue;
      if (/mac|windows|win32|mobile|ios|android|rtl|ltr|platform|locale|lang|server|client|touch/i.test(m[1])) continue;   // fixed per device, never swaps
      add('width-snap', f, m.index, false, m[0], `the label swaps between "${m[3]}" and "${m[5]}" in one frame and its width snaps. Reserve the wider label (both in one grid cell, the inactive one visibility: hidden) or animate the swap with swap().`);
    }
  }

  // 5. live regions that announce every tick
  if (on('live-ticker') && !f.style) {
    for (const m of src.matchAll(/<([a-zA-Z][\w.-]*)([^<>]*\baria-live\s*=\s*\{?["']?(polite|assertive)["']?\}?[^<>]*)>/g)) {
      const content = /\/\s*$/.test(m[2]) ? '' : src.slice(m.index + m[0].length, m.index + m[0].length + 240).split('<')[0];
      const ticking = TICKY.test(m[2]) || /\{[^}]*(\b(count|timer|elapsed|remaining|seconds|progress|percent)\w*|toFixed|toLocaleString)/i.test(content);
      if (ticking) add('live-ticker', f, m.index, true, m[0], `a live region around a value that ticks announces every update${m[3] === 'assertive' ? ', interrupting the user' : ''}. Make the ticking element aria-hidden or role="timer" (not announced), and announce only milestones or the final value in a separate polite region.`);
      else if (m[3] === 'assertive') add('live-ticker', f, m.index, false, m[0], 'aria-live="assertive" interrupts whatever the screen reader is saying. Use polite unless this is an error the user must hear now.');
    }
  }
}

// 6. reduced motion
const motionFiles = files.filter(f => /\.animate\s*\(|@keyframes|\banimation\s*:|transition\s*:\s*[^;]*(transform|opacity|width|all)|framer-motion|from\s+["']motion|text-motion/.test(f.src));
if (on('reduced-motion')) {
  if (motionFiles.length && !reduceAnywhere) {
    const f = motionFiles[0];
    found.push({ rule: 'reduced-motion', file: '(project)', line: 0, sure: true, snippet: `${motionFiles.length} file${motionFiles.length > 1 ? 's' : ''} animate, none checks prefers-reduced-motion`, msg: `e.g. ${f.file}. Add @media (prefers-reduced-motion: reduce) for CSS motion, and a matchMedia check before every el.animate() / JS text effect.` });
    for (const g of motionFiles.slice(0, 12)) found.push({ rule: 'reduced-motion', file: g.file, line: 0, sure: true, snippet: 'animates', msg: '' });
  } else for (const f of motionFiles) {
    if (f.style || REDUCE.test(f.src)) continue;
    const js = f.src.match(/\.animate\s*\(|setInterval\s*\([^)]*\b(textContent|innerText)/);
    if (js) add('reduced-motion', f, js.index, !cssReduce, js[0], 'JavaScript motion ignores the CSS @media (prefers-reduced-motion) rule. Check matchMedia("(prefers-reduced-motion: reduce)") here and change the text in place instead.');
  }
}

// ---------- report ----------
const sure = found.filter(x => x.sure && x.msg).length, unsure = found.filter(x => !x.sure).length;
if (opt.json) {
  console.log(JSON.stringify({ files: files.length, globalTabular, reducedMotion: reduceAnywhere, findings: found }, null, 2));
} else {
  console.log(`Scanned ${files.length} files.  tabular-nums globally: ${globalTabular ? 'yes' : 'no'} · prefers-reduced-motion handled: ${reduceAnywhere ? 'yes' : 'no'}\n`);
  for (const r of RULES) {
    const list = found.filter(x => x.rule === r);
    if (!list.length) continue;
    console.log(`■ ${r}  ${list.filter(x => x.msg).length}`);
    for (const x of list.sort((a, b) => b.sure - a.sure || a.file.localeCompare(b.file) || a.line - b.line)) {
      if (!x.msg) { console.log(`      ${x.file}`); continue; }
      console.log(`    ${x.sure ? '✗' : '?'} ${x.file}${x.line ? ':' + x.line : ''}  ${x.snippet}`);
      console.log(`      ${x.msg}`);
    }
    console.log('');
  }
  console.log(`${sure} problem${sure === 1 ? '' : 's'} (✗)${unsure ? `, ${unsure} to check by eye (?)` : ''}.`);
  console.log('Heuristic: read each one in context before changing it.');
}
if (opt.check && sure) process.exit(1);
