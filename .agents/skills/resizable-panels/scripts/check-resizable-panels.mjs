#!/usr/bin/env node
// check-resizable-panels.mjs — find the split panes that resize like a prototype: drag handles a
// screen reader and a keyboard can't use (no role="separator", no aria-valuenow, no keys), drag
// handlers that write a width or a React state on every pointermove instead of once per frame (and
// read layout while they do), panels with no minimum or no maximum, layouts that forget their sizes
// on reload, panels that animate width with a CSS transition while they are also dragged (the drag
// lags behind the pointer), 1–4 px handles with no wider hit area, and drags that drop when the
// pointer outruns the handle or slides over an iframe.
//
// Zero dependencies. Heuristic, not a parser: treat the output as a first pass that a human
// (or Claude) confirms in context.
//
//   node check-resizable-panels.mjs [dirs…] [--only rule,rule] [--json] [--check] [--all]
//
// --only    run some rules: separator, raf, min-size, persist, drag-transition, hit-area, capture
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
const RULES = ['separator', 'raf', 'min-size', 'persist', 'drag-transition', 'hit-area', 'capture'];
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
  if (/\.min\.|\.d\.ts$|\.test\.|\.spec\.|\.stories\.|^(resizable-panels\.(js|css)|check-resizable-panels\.mjs)$/.test(base)) return;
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
  return src.slice(i + 1, i + 2000);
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
const classes = attrs => [...attrs.matchAll(/(?:class|className|:class)\s*=\s*(?:"([^"]*)"|'([^']*)'|\{([\s\S]*?)\}(?=\s|\/?$))/g)].map(m => m[1] ?? m[2] ?? m[3] ?? '').join(' ');
const decl = (body, prop) => { const m = body.match(new RegExp(`(?:^|[;{\\s])${prop}\\s*:\\s*([^;]+)`)); return m ? m[1].trim().replace(/\s*!important$/, '') : null; };

/* CSS → flat rules { sels, body, at } with nesting resolved, for .css, .scss, .less and <style> blocks */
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
        out.push({ sels, sel: sels.join(', '), body: f.body, at: f.at });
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
  return f.css = out;
}
const allCss = files.flatMap(f => cssOf(f).map(r => ({ ...r, f })));
const clsTokens = s => [...s.matchAll(/\.([\w-]+)/g)].map(m => m[1]);

/* project facts are per package (the nearest package.json), so one example in a monorepo that gets
   it right doesn't excuse the others */
const roots = new Map();
const rootOf = file => { let d = path.dirname(path.resolve(file)); const seen = [];
  while (true) { if (roots.has(d)) break; seen.push(d); if (fs.existsSync(path.join(d, 'package.json')) || path.dirname(d) === d) { roots.set(d, d); break; } d = path.dirname(d); }
  const r = roots.get(d); seen.forEach(x => roots.set(x, r)); return r; };
files.forEach(f => f.root = rootOf(f.file));
const fact = test => { const by = new Set(); for (const f of files) if (test(f)) by.add(f.root); return f => by.has(f.root); };
const deps = Object.assign({}, ...pkgs.map(p => ({ ...p.dependencies, ...p.devDependencies, ...p.peerDependencies })));
const LIBS = ['react-resizable-panels', 'allotment', 'split.js', 'react-split', 'split-grid', 'splitpanes', 'react-split-pane', 'angular-split', '@column-resizer/react', 'dockview', 'flexlayout-react'].filter(l => deps[l]);

// ---------- what counts as a resize ----------
const RESIZEY = /resiz|split|gutter|sash|divider|drag-?handle|sidebar|side-?panel|panel|pane\b|inspector|drawer/i;
const MOVE_EV = 'mousemove|pointermove|touchmove';
const SIZE_STYLE = /\.style\.(width|height|flexBasis|minWidth|minHeight|gridTemplateColumns|gridTemplateRows)\s*=(?!=)|\.style\.setProperty\(\s*['"`]--[\w-]*(width|height|size|basis|split|-w|-h)\b[\w-]*['"`]|\.style\.cssText\s*=|\bstyle\s*\(\s*\{\s*(width|height)/i;
const SIZE_SET = /\bset\w*(Width|Height|Size|Sizes|Ratio|Split|Basis|Percent)\w*\s*\(|\b\w*(Width|Height|Size)\.set\(|\bupdate\w*(Width|Height|Size)\w*\(/;
const SIZE_ASSIGN = /(?<!(?:const|let|var)\s+)(?<![\w.])((?:\$?\w*)(width|Width|height|Height|size|Size|Ratio|ratio))(\.value)?\s*=(?![=>])/;
const sizeState = body => body.match(SIZE_SET) ?? body.match(SIZE_ASSIGN);
const LAYOUT_READ = /getBoundingClientRect\(|\.offset(Width|Height|Left|Top)\b|\.client(Width|Height)\b|getComputedStyle\(|\.scroll(Width|Height)\b/;
const RAF = /requestAnimationFrame|\braf\w*\(|rafId|useRafFn|rafSchd|raf-schd|throttle\w*\(|scheduleFrame|frameRef|animationFrame/;
const MIN = /Math\.max\(|clamp\w*\(|constrain\w*\(|\bmin\w*\b|\bMIN\w*|\w+Min\b|\w+_MIN\b|[<>]=?\s*-?\d{2,}|[<>]=?\s*\w*[mM]in/;
const MAX = /Math\.min\(|clamp\w*\(|constrain\w*\(|\bmax\w*\b|\bMAX\w*|\w+Max\b|innerWidth|innerHeight|[<>]=?\s*\w*[mM]ax|<=?\s*\d{3,}/;
const PERSIST = /localStorage|sessionStorage|document\.cookie|\bcookies?\b|persist|autoSaveId|autoSave|useLocalStorage|useStorage|useSessionStorage|setItem\(|indexedDB|\bidb\b|electron-store|preferences|Preferences|\bsettings\b|Settings\(|savePanel|saveLayout|storage/;

/* the handler a move listener names: an inline function, or the function it refers to in this file */
function fnBody(f, ref) {
  ref = ref.trim();
  const inline = ref.match(/^(?:async\s*)?(?:function\s*\w*\s*)?\(?[\w\s,{}:=.]*\)?\s*(?:=>)?\s*(\{)?/);
  if (/=>|^function/.test(ref)) {
    const b = ref.indexOf('{'); const arrowExpr = !inline?.[1];
    if (arrowExpr || b < 0) return { body: ref, calls: [...ref.matchAll(/\b([a-zA-Z_$][\w$]*)\s*\(/g)].map(m => m[1]) };
    return { body: ref, calls: [...ref.matchAll(/\b([a-zA-Z_$][\w$]*)\s*\(/g)].map(m => m[1]) };
  }
  const name = ref.match(/^(?:this\.)?([a-zA-Z_$][\w$]*)/)?.[1]; if (!name) return null;
  const re = new RegExp(`(?:function\\s+${name}\\s*\\(|(?:const|let|var)\\s+${name}\\s*=\\s*(?:useCallback\\(\\s*|useEvent\\(\\s*|useMemoizedFn\\(\\s*)?(?:async\\s*)?(?:function\\s*)?(?:\\([^)]*\\)|\\w+)\\s*(?::\\s*\\w+\\s*)?=?>?\\s*|^\\s*(?:private\\s+|public\\s+|protected\\s+)?${name}\\s*\\([^)]*\\)\\s*(?::\\s*[\\w<>]+\\s*)?)`, 'm');
  const m = f.src.match(re); if (!m) return null;
  const b = f.src.indexOf('{', m.index + m[0].length - 1);
  if (b < 0 || b - (m.index + m[0].length) > 40) { const e = f.src.indexOf('\n', m.index + m[0].length); return { body: f.src.slice(m.index + m[0].length, e), at: m.index, calls: [] }; }
  const body = balanced(f.src, b);
  return { body, at: m.index, calls: [...body.matchAll(/\b([a-zA-Z_$][\w$]*)\s*\(/g)].map(x => x[1]) };
}
/* the body plus one level of the functions it calls in this file, so handleMove → resizeTo is seen */
function deepBody(f, ref) {
  const h = fnBody(f, ref); if (!h) return null;
  let body = h.body; const unresolved = [];
  for (const c of new Set(h.calls)) {
    if (/^(if|for|while|switch|return|catch|function|Math|Number|String|Object|Array|clamp\w*|requestAnimationFrame|parseInt|parseFloat)$/.test(c)) continue;
    const g = fnBody(f, c); if (g && g.body.length < 4000) body += '\n' + g.body;
    else if (!g && !/^(getBoundingClientRect|getComputedStyle|addEventListener|removeEventListener|preventDefault|stopPropagation|querySelector\w*|getElementById|setPointerCapture|releasePointerCapture|toFixed|round|floor|ceil)$/.test(c)
      && !new RegExp(`\\[\\s*\\w+\\s*,\\s*${c}\\s*\\]\\s*=\\s*(?:React\\.)?use(State|Reducer)`).test(f.src)) unresolved.push(c);
  }
  return { ...h, body, unresolved };
}

/* every move handler in a file: addEventListener, useEventListener, JSX / Vue / Svelte / Angular bindings */
function moveHandlers(f) {
  const out = [];
  for (const m of f.src.matchAll(new RegExp(`(?:addEventListener|useEventListener)\\(\\s*(?:[\\w.$]+\\s*,\\s*)?['"\`](${MOVE_EV})['"\`]\\s*,\\s*`, 'g'))) {
    const s = m.index + m[0].length; let ref;
    if (/^(?:async\s*)?(?:\(|function|\w+\s*=>)/.test(f.src.slice(s, s + 40))) {
      const b = f.src.indexOf('{', s), arrow = f.src.indexOf('=>', s);
      ref = b >= 0 && b - s < 120 ? f.src.slice(s, b) + '{' + balanced(f.src, b) + '}' : f.src.slice(s, f.src.indexOf(')', arrow > 0 ? arrow : s) + 1);
    } else ref = f.src.slice(s).match(/^[\w.$]+/)?.[0] ?? '';
    out.push({ at: m.index, ev: m[1], ref, kind: 'listener' });
  }
  for (const m of f.src.matchAll(/(?:\bon(?:Mouse|Pointer|Touch)Move|\bon:(?:mouse|pointer|touch)move|@(?:mouse|pointer|touch)move(?:\.\w+)*|v-on:(?:mouse|pointer|touch)move|\((?:document:|window:)?(?:mouse|pointer|touch)move\))\s*=\s*/g)) {
    const s = m.index + m[0].length, c = f.src[s];
    const ref = c === '{' ? balanced(f.src, s) : c === '"' || c === "'" ? f.src.slice(s + 1, f.src.indexOf(c, s + 1)) : '';
    if (!ref) continue;
    const call = ref.match(/^\s*(?:\([^)]*\)|\w+)\s*=>\s*(?:[\w.]+\s*&&\s*)?([a-zA-Z_$][\w$]*)\s*\(/)?.[1] ?? ref.match(/^\s*([a-zA-Z_$][\w$.]*)\s*(\(|$)/)?.[1];
    out.push({ at: m.index, ev: m[0], ref: call && !/=>\s*\{/.test(ref) ? call : ref, kind: 'binding', inline: ref });
  }
  for (const m of f.src.matchAll(/@HostListener\(\s*['"](?:document:|window:)?(mousemove|pointermove)['"][^)]*\)\s*(\w+)\s*\(/g)) out.push({ at: m.index, ev: m[1], ref: m[2], kind: 'listener' });
  return out;
}

/* where a component is defined in this tree, whether it renders a role="separator" */
const compCache = new Map();
function componentFile(name) {
  if (compCache.has(name)) return compCache.get(name);
  const re = new RegExp(`(?:function\\s+${name}\\b|(?:const|let)\\s+${name}\\s*[:=]|export\\s+default\\s+function\\s+${name}\\b)`);
  const f = code.find(f => re.test(f.src)) ?? code.find(f => path.basename(f.file).replace(/\.\w+$/, '').toLowerCase() === name.toLowerCase().replace(/(?<=[a-z])(?=[A-Z])/g, '-') || path.basename(f.file, path.extname(f.file)) === name);
  const v = !f ? null : /role\s*=\s*\{?["'`]separator|role:\s*["']separator/.test(f.src) ? 'separator' : 'plain';
  compCache.set(name, v); return v;
}

// ---------- findings ----------
const found = [];
const add = (rule, f, idx, sure, snippet, msg) => found.push({ rule, file: f.file, line: idx < 0 ? 0 : lineAt(f, idx), sure, snippet: clip(snippet), msg });
const code = files.filter(f => !f.style);
const persistedIn = fact(f => !f.style && PERSIST.test(f.src));
const resizeFiles = new Set();
let separatorsOk = 0, separatorsAll = 0;

// the custom drag handlers that change a size
const drags = [];
for (const f of code) {
  if (!RESIZEY.test(f.src)) continue;
  for (const h of moveHandlers(f)) {
    const d = deepBody(f, h.ref); if (!d) continue;
    const style = d.body.match(SIZE_STYLE), state = sizeState(d.body);
    if (!style && !state) continue;
    if (/\b(x|y|left|top|translate|offsetX|offsetY|position|pos)\s*[:=]/.test(d.body) && !/width|height|size|basis/i.test((style ?? state)[0])) continue;
    const canvasy = /<(svg|canvas|foreignObject|circle|rect)\b|ReactFlow|useReactFlow|xyflow|konva|fabric|diagram|\bzoom\b|transform\s*[:=]/i.test(f.src);
    if (canvasy && !/sidebar|side-?panel|panel|pane\b|split|drawer|inspector|gutter|divider|terminal/i.test(h.ref + d.body.slice(0, 600))) continue;
    drags.push({ f, h, d, style, state });
    resizeFiles.add(f.file);
  }
}

// 1. raf: a size written on every pointermove
if (on('raf')) for (const { f, h, d, style, state } of drags) {
  if (RAF.test(d.body)) continue;
  const read = d.body.match(LAYOUT_READ);
  const react = /\bset\w+\(/.test((state ?? [''])[0]) && (/\.(jsx|tsx)$/.test(f.ext) || /from\s+['"]react['"]/.test(f.src)) && /use(State|Reducer|Store)|useCallback|create\(|zustand/.test(f.src);
  const what = style ? style[0].trim() : state[0].trim();
  if (style && read) add('raf', f, h.at, true, `${h.ev} → ${what}`, `reads layout (${read[0].replace(/\($/, '')}) and writes a size in the same pointer event: a forced synchronous layout on every move, several per frame on a high-rate mouse or pen. Store the pointer position, write the size once in requestAnimationFrame, and measure the container once at pointerdown.`);
  else if (style) add('raf', f, h.at, true, `${h.ev} → ${what}`, 'writes the size on every pointermove. Browsers that align input to frames hide it; others, and pens and 1000 Hz mice, lay the page out several times a frame. Keep the latest pointer position and write the size once per frame in requestAnimationFrame.');
  else if (react) add('raf', f, h.at, true, `${h.ev} → ${what}`, `sets React state on every pointermove, so everything under the panel re-renders${read ? ', after a forced layout read,' : ''} on each move. Drive the drag with a style or CSS variable written in requestAnimationFrame, and commit the size to state on pointerup.`);
  else add('raf', f, h.at, false, `${h.ev} → ${what}`, 'updates the size on every pointermove; each one re-renders what reads it. Coalesce into requestAnimationFrame (one write per frame) and keep the reactive state for pointerup.');
}

// 2. min-size: no minimum (or no maximum) in the drag
if (on('min-size')) {
  for (const { f, h, d } of drags) {
    const hasMin = MIN.test(d.body), hasMax = MAX.test(d.body), elsewhere = (d.unresolved ?? []).some(c => /resiz|clamp|constrain|limit|bound|size|width|height|layout|split/i.test(c));
    if (!hasMin) add('min-size', f, h.at, !elsewhere, h.ev, 'the drag has no minimum: the panel can be pulled to 0 px (or negative), its content squeezes into a sliver and its handle can end up under the other pane. Clamp between a min and a max, and make sidebars collapse past a threshold instead of shrinking forever.');
    else if (!hasMax) add('min-size', f, h.at, false, h.ev, 'the drag has a minimum but no maximum: the panel can push the main pane to nothing or past the window. Clamp to a max (and to the container minus the other panes\' minimums).');
  }
  for (const f of code) {
    const bare = [];
    for (const m of f.src.matchAll(/<(Panel|ResizablePanel|Allotment\.Pane|SplitPane)\b/g)) {
      if (m[1] === 'Panel' && !/react-resizable-panels|components\/ui\/resizable|PanelGroup|<Group\b/.test(f.src)) continue;
      const t = tagAt(f.src, m.index);
      if (!/\bminSize\b|\bmin-size\b|:min-size|\bminWidth\b|snap/.test(t.attrs)) bare.push({ m, t });
    }
    if (!bare.length) continue;
    resizeFiles.add(f.file);
    const { m, t } = bare[0];
    add('min-size', f, m.index, false, `<${m[1]}${t.attrs.trim() ? ' ' + clip(t.attrs).slice(0, 50) : ''}>${bare.length > 1 ? ` and ${bare.length - 1} more` : ''}`, `${bare.length > 1 ? `${bare.length} resizable panels have` : 'a resizable panel has'} no minSize, so they can be dragged down to nothing. Give each a minSize, and make a sidebar collapsible with a collapsedSize (an icon rail) so it shuts instead of squeezing.`);
  }
}

// 3. persist: sizes that reset on reload
if (on('persist')) {
  const seen = new Set();
  for (const { f, h, state } of drags) {
    if (seen.has(f.file) || PERSIST.test(f.src)) continue; seen.add(f.file);
    const local = state && new RegExp(`\\[\\s*\\w+\\s*,\\s*${state[0].match(/set\w+/)?.[0] ?? '#'}\\s*\\]\\s*=\\s*(?:React\\.)?use(State|Reducer)|\\b(let|const)\\s+${(state[2] ?? '#').replace('.value', '')}\\b`).test(f.src);
    add('persist', f, h.at, !!local && !persistedIn(f), h.ev, `the size lives in ${local ? 'local state' : 'memory'} and nothing saves it: every reload, route change or new window puts the panel back to its default. Save it on pointerup (localStorage or the user's settings; a cookie if the server renders the layout) and restore it before the first paint.`);
  }
  for (const f of code) for (const m of f.src.matchAll(/<(PanelGroup|ResizablePanelGroup|Group|Allotment|SplitPane|Splitpanes)\b/g)) {
    if (m[1] === 'Group' && !/react-resizable-panels/.test(f.src)) continue;
    const t = tagAt(f.src, m.index);
    if (/autoSaveId|storage|onLayout|onLayoutChange|onLayoutChanged|defaultLayout|defaultSizes|onChange|onDragEnd|onResize|@resized|@resize|persist|sizes=|:sizes/.test(t.attrs) || /useDefaultLayout|localStorage|cookies?\(/.test(f.src)) continue;
    if (/no-splitter/.test(t.attrs)) continue;
    resizeFiles.add(f.file);
    const nested = f.src.slice(0, m.index).split(new RegExp(`<${m[1]}\\b`)).length - f.src.slice(0, m.index).split(new RegExp(`</${m[1]}>`)).length > 1;
    const shell = /layout|shell|workbench|workspace|sidebar|dashboard|(^|[\/_-])app[\/_.-]|editor|ide[\/_.-]/i.test(f.file) || /collapsible/.test(f.src);
    add('persist', f, m.index, !nested && shell, `<${m[1]}${t.attrs.trim() ? ' ' + clip(t.attrs).slice(0, 50) : ''}>`, `this ${m[1] === 'PanelGroup' || m[1] === 'ResizablePanelGroup' || m[1] === 'Group' ? 'panel group has no autoSaveId (or storage / onLayout)' : 'split has no size callback or saved sizes'}, so the layout the user dragged into place is gone on reload. Persist it, and restore it before the first paint (for SSR, from a cookie).`);
  }
}

// 4. separator: drag handles with no role, value or keys
const HANDLE_CLS = /\b[\w-]*(resizer|resize-handle|resize-bar|resizeHandle|splitter|gutter|sash|divider|drag-?handle|ResizeHandle)\b|cursor-(col|row|ew|ns)-resize|cursor:\s*(col|row|ew|ns)-resize/;
const START = /(?:\bon(?:Mouse|Pointer|Touch)Down|\bon:(?:mouse|pointer|touch)down|@(?:mouse|pointer|touch)down(?:\.\w+)*|v-on:(?:mouse|pointer|touch)down|\((?:mouse|pointer|touch)down\))\s*=\s*(\{[\s\S]{0,200}?\}|"[^"]*"|'[^']*')/;
if (on('separator') || on('hit-area') || on('capture')) {
  const resizeCssCls = new Set(allCss.filter(r => /cursor\s*:\s*(col|row|ew|ns|e|w|n|s)-resize/.test(r.body)).flatMap(r => r.sels.flatMap(s => clsTokens(s))));
  for (const f of code) {
    if (!/<\w/.test(f.src)) continue;
    for (const m of f.src.matchAll(/<([a-zA-Z][\w.-]*)\b/g)) {
      const t = tagAt(f.src, m.index), cls = classes(t.attrs);
      const start = t.attrs.match(START);
      if (!start) continue;
      const handleLike = HANDLE_CLS.test(cls) || HANDLE_CLS.test(t.attrs) || cls.split(/[\s'"`{}]+/).some(c => resizeCssCls.has(c)) || /resiz|split|gutter|sash|setResiz\w*\(\s*true|isResizing|startDrag\w*Width|dragStart\w*(Width|Panel|Sidebar)/i.test(start[1]);
      if (!handleLike || /corner|\b(nw|ne|sw|se)\b|top-left|bottom-right|rotate|knob|thumb|slider|scrub|resize-x|resize-y|bend|vertex|anchor|nodrag|edge-handle/i.test(cls + start[1]) || /^(input|button|img|svg|canvas|circle|rect|path|g|line|ellipse|polygon|foreignObject)$/i.test(t.name)) continue;
      if (/^[A-Z]/.test(t.name) && !/role\s*=/.test(t.attrs)) {                       // a component: look inside it
        const def = componentFile(t.name);
        if (def === 'separator') { separatorsAll++; separatorsOk++; continue; }
        if (def === null && /ResizeHandle|PanelResizeHandle|Separator|Gutter|Sash/.test(t.name)) continue;   // a library's own handle
      }
      resizeFiles.add(f.file);
      separatorsAll++;
      const role = /role\s*=\s*\{?["'`]separator/.test(t.attrs), value = /aria-valuenow|ariaValueNow/.test(t.attrs), keys = /onKeyDown|on:keydown|@keydown|\(keydown\)|onKeydown/.test(t.attrs), tab = /tabIndex|tabindex/.test(t.attrs);
      if (role && value && keys) separatorsOk++;
      if (on('separator')) {
        if (!role) add('separator', f, m.index, true, `<${t.name} ${clip(cls).slice(0, 40)}> ${start[0].slice(0, 30)}`, 'a drag handle with no role="separator": a screen reader finds nothing between the panes, and a keyboard can\'t reach or move it. Make it role="separator" with aria-orientation, aria-valuenow (and min/max), aria-controls, a label, tabindex="0" and arrow keys.');
        else if (!value) add('separator', f, m.index, true, `<${t.name} role="separator">`, 'a separator with no aria-valuenow: once it is focusable, it must say where it is (the controlled panel\'s size, 0–100) and update as it moves.');
        else if (!keys || !tab) add('separator', f, m.index, false, `<${t.name} role="separator">`, `the separator ${!tab ? 'isn\'t in the tab order' : 'has no key handling'}: arrows should move it (Shift for bigger steps), Home/End to its limits, Enter to collapse the panel.`);
      }
      if (on('hit-area')) {
        const thin = cls.match(/\b(w|h)-(px|0\.5|\[[1-4]px\]|1)\b/) ?? t.attrs.match(/(width|height)\s*:\s*['"]?([1-4])px/);
        const widened = /\b(before|after):|\b-?inset-|\bp[xy]?-\d|-m[xy]-|\bpadding|hit|::before|::after/.test(cls + t.attrs) || allCss.some(r => /::?(before|after)/.test(r.sel) && cls.split(/\s+/).some(c => c && r.sel.includes('.' + c)));
        if (thin && !widened) add('hit-area', f, m.index, false, `<${t.name} class="${clip(cls).slice(0, 50)}">`, `the handle is ${thin[0]} wide and so is its target: the pointer has to land on a ${thin[0].match(/px|0\.5/) ? '1–2' : '2–4'} px line. Keep the line thin but give it a 12 px hit area (a ::before with negative inset), 24 px on touch.`);
      }
      if (on('capture')) {
        const moveHere = /\bon(?:Mouse|Pointer)Move\b|on:(?:mouse|pointer)move|@(?:mouse|pointer)move/.test(t.attrs);
        if (moveHere && !/setPointerCapture/.test(f.src)) add('capture', f, m.index, true, `<${t.name}> ${start[0].slice(0, 24)} + move on the handle`, 'the move listener is on the handle itself, so the drag stops the moment the pointer outruns a few-pixel-wide handle. Call setPointerCapture on pointerdown (or listen on window until pointerup).');
      }
    }
  }
  /* handles wired in plain JS: el.addEventListener("pointerdown") on something named like a handle */
  for (const f of code) for (const m of f.src.matchAll(/\b([\w$.]+)\.addEventListener\(\s*['"](mousedown|pointerdown|touchstart)['"]/g)) {
    const v = m[1].split('.').pop();
    const def = f.src.match(new RegExp(`\\b${v}\\s*=\\s*[^;\\n]*(querySelector|getElementById|createElement)\\(\\s*['"\`]([^'"\`]*)`));
    if (!/resiz|split|gutter|sash|divider|handle|separator/i.test(v + ' ' + (def?.[2] ?? ''))) continue;
    if (/thumb|knob|slider|scrub/i.test(v + (def?.[2] ?? ''))) continue;
    resizeFiles.add(f.file); separatorsAll++;
    const role = new RegExp(`${v}\\.(setAttribute\\(\\s*['"]role['"]\\s*,\\s*['"]separator|role\\s*=\\s*['"]separator)`).test(f.src) || /role=["']separator/.test(f.src);
    const value = /aria-valuenow|ariaValueNow/.test(f.src), keys = new RegExp(`${v}\\.addEventListener\\(\\s*['"]keydown`).test(f.src) || /onkeydown/.test(f.src);
    if (role && value && keys) { separatorsOk++; continue; }
    if (on('separator')) add('separator', f, m.index, !role || !value, `${m[1]}.addEventListener("${m[2]}")`, !role ? 'a drag handle wired in JS with no role="separator": a screen reader finds nothing between the panes, and a keyboard can\'t reach or move it. Give it role="separator", aria-orientation, aria-valuenow (and min/max), aria-controls, a label, tabindex="0" and arrow keys.' : !value ? 'a separator with no aria-valuenow: it must say where it is (the controlled panel\'s size, 0–100) and update as it moves.' : 'the separator has no key handling: arrows should move it, Home/End to its limits, Enter to collapse the panel.');
    if (on('capture')) {
      const moveOnIt = new RegExp(`\\b${m[1].replace(/[.$]/g, '\\$&')}\\.addEventListener\\(\\s*['"](mousemove|pointermove)`).test(f.src);
      if (moveOnIt && !/setPointerCapture/.test(f.src)) add('capture', f, m.index, true, `${m[1]}: down + move on the handle`, 'the move listener is on the handle itself, so the drag stops the moment the pointer outruns a few-pixel-wide handle. Call setPointerCapture on pointerdown (or listen on window until pointerup).');
    }
  }
  /* CSS handles: a col-resize / row-resize cursor on a 1–4 px box with no ::before or ::after around it */
  if (on('hit-area')) for (const r of allCss) {
    if (!/cursor\s*:\s*(col|row|ew|ns)-resize/.test(r.body) || /::?(before|after)/.test(r.sel)) continue;
    const w = r.body.match(/(?:^|[;{\s])(width|height|flex-basis|flex)\s*:\s*(?:0\s+0\s+)?([1-4])px/);
    if (!w) continue;
    const cls = clsTokens(r.sel);
    if (allCss.some(x => x.f.root === r.f.root && /::?(before|after)/.test(x.sel) && cls.some(c => x.sel.includes('.' + c)))) continue;
    if (/padding|margin\s*:\s*0\s+-|margin-(left|right|top|bottom)\s*:\s*-|background-clip/.test(r.body)) continue;
    add('hit-area', r.f, r.at, false, `${r.sel.slice(0, 40)} { ${w[0].trim()} }`, `the handle is ${w[2]} px and so is its target: the pointer has to land on a ${w[2]} px line. Keep the line thin but give it a 12 px hit area (a ::before with negative inset), 24 px on touch.`);
  }
  for (const f of code) for (const m of f.src.matchAll(/\bSplit\(\s*\[/g)) {
    resizeFiles.add(f.file);
    const call = balanced(f.src, f.src.indexOf('(', m.index));
    if (on('separator') && !/gutter\s*[:(]/.test(call)) add('separator', f, m.index, false, 'Split([…])', 'Split.js gutters are plain divs: no role, no value, no keyboard. Pass a gutter() that returns a role="separator" element with tabindex and aria-valuenow, and move it with the keys yourself (setSizes).');
  }
}

// 5. drag-transition: a CSS transition on the size the drag writes
if (on('drag-transition')) {
  for (const { f, h } of drags) {
    const tw = [...f.src.matchAll(/(?:class|className)\s*=\s*(?:\{`[^`]*`\}|"[^"]*"|'[^']*'|\{[^}]*\})/g)].filter(c => /\btransition-(all|\[[^\]]*(width|height|flex|basis|grid)[^\]]*\])/.test(c[0]) && !/resiz|dragging|isDragging|isResizing|active/i.test(c[0]));
    for (const c of tw) {
      const near = f.src.slice(c.index - 400, c.index + c[0].length + 400);
      if (!/(style\s*=\s*\{\{[^}]*\b(width|height|flexBasis)|:style\s*=\s*["'][^"']*\b(width|height)|style:(width|height)|style\s*=\s*["'`][^"'`]*\b(width|height)\s*:\s*\{|\$\{\w*(width|Width|height|Height))/.test(near)) continue;
      add('drag-transition', f, c.index, true, c[0].match(/transition-[\w[\]-]+/)[0], 'the dragged panel has a transition on its size, so during the drag it eases 150–300 ms behind the pointer and feels like rubber. Turn the transition off while dragging (only animate collapse and reset), or let the runtime animate those.');
      break;
    }
  }
  for (const r of allCss) {
    const tr = decl(r.body, 'transition') ?? decl(r.body, 'transition-property') ?? '';
    if (!/(^|[\s,])(width|height|flex-basis|flex|max-width|min-width|grid-template-columns|grid-template-rows|all)\b/.test(tr) || !RESIZEY.test(r.sel) || /handle|resizer|gutter|sash|splitter|divider|button|btn|icon|toggle|::?(before|after)/i.test(r.sel)) continue;
    const pkgDrag = drags.some(d => d.f.root === r.f.root), sameFile = resizeFiles.has(r.f.file) || drags.some(d => d.f.file === r.f.file);
    if (!pkgDrag && !LIBS.length) continue;
    if (/resiz|dragging|no-transition/i.test(r.sel)) continue;
    const off = allCss.some(x => x.f.root === r.f.root && /resiz|dragging/i.test(x.sel) && /transition\s*:\s*none|transition-duration\s*:\s*0/.test(x.body) && x.sels.some(s => clsTokens(r.sel).some(c => s.includes(c))));
    if (off) continue;
    add('drag-transition', r.f, r.at, sameFile, `${r.sel.slice(0, 50)} { transition: ${clip(tr)} }`, `${r.sel.split(',')[0]} transitions its size; if the same panel is dragged, the edge trails the pointer by the transition's length. Keep the transition for collapse only, and switch it off while a drag is on ([data-rp-dragging] or a .resizing class).`);
  }
}

// 6. capture: drags that drop over iframes, or select text as they go
if (on('capture')) {
  const iframes = fact(f => !f.style && /<iframe\b|<webview\b|<(Monaco|Editor|CodeMirror)\b/.test(f.src));
  const seen = new Set(), pkgSeen = new Set();
  for (const { f, h, d } of drags) {
    if (seen.has(f.file)) continue; seen.add(f.file);
    const target = f.src.slice(Math.max(0, h.at - 80), h.at).match(/([\w$.]+)\.$/)?.[1] ?? '';
    const start = f.src.match(/(mousedown|pointerdown|onMouseDown|onPointerDown|@mousedown|on:pointerdown|on:mousedown)/);
    const handleDown = target && new RegExp(`\\b${target.replace(/[.$]/g, '\\$&')}\\.addEventListener\\(\\s*['"](mousedown|pointerdown)`).test(f.src);
    if (h.kind === 'listener' && target && !handleDown && !/window|document|body|globalThis|self/.test(target) && !/setPointerCapture/.test(f.src) && !/useEventListener/.test(f.src.slice(h.at, h.at + 20)))
      add('capture', f, h.at, false, h.ev, 'the move listener is on an element rather than window/document and there is no setPointerCapture: the drag drops when the pointer leaves it.');
    if (!/user-?select|userSelect|select-none|preventDefault\(\)|setPointerCapture/.test(f.src))
      add('capture', f, start ? start.index : h.at, false, h.ev, 'nothing stops text selection while dragging: the drag highlights the panes\' text as it goes. preventDefault() the pointerdown (or user-select: none on the page while a drag is on).');
    if (iframes(f) && !pkgSeen.has(f.root) && !/pointer-?events|pointerEvents/.test(f.src) && (pkgSeen.add(f.root), true))
      add('capture', f, h.at, false, h.ev, 'this package renders iframes (or an editor in one): when the pointer crosses one mid-drag, the iframe takes the events and the drag stops or sticks. Set pointer-events: none on iframes while dragging.');
  }
}

// ---------- report ----------
const sure = found.filter(x => x.sure).length, unsure = found.filter(x => !x.sure).length;
const rafOk = drags.filter(d => RAF.test(d.d.body)).length;
if (opt.json) {
  console.log(JSON.stringify({ files: files.length, layouts: resizeFiles.size, libraries: LIBS, dragHandlers: drags.length, dragHandlersWithRaf: rafOk, separators: separatorsAll, separatorsWithAria: separatorsOk, findings: found }, null, 2));
} else {
  console.log(`Scanned ${files.length} files, ${resizeFiles.size} with resizable layouts.  drag handlers: ${drags.length}${drags.length ? ` (${rafOk} per frame)` : ''} · handles with separator ARIA: ${separatorsOk}/${separatorsAll}${LIBS.length ? ` · libraries: ${LIBS.join(', ')}` : ''}\n`);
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
