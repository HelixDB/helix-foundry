#!/usr/bin/env node
// check-interaction-states.mjs — find the controls that don't answer the user: focus rings removed
// with nothing in their place, hover styles that stick on touch, clickable divs a keyboard can't
// reach, buttons with no press or focus state, icon buttons with no name, hit areas under 44 px,
// buttons whose width jumps when the label turns into "Saving…", submit handlers with no
// double-submit guard, cursor mistakes, and viewports that block zoom.
//
// Zero dependencies. Heuristic, not a parser: treat the output as a first pass that a human
// (or Claude) confirms in context.
//
//   node check-interaction-states.mjs [dirs…] [--only rule,rule] [--json] [--check] [--all]
//
// --only    run some rules: focus-ring, hover-touch, clickable-div, button-states, icon-label,
//           hit-area, width-jump, pending-guard, cursor, touch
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
const RULES = ['focus-ring', 'hover-touch', 'clickable-div', 'button-states', 'icon-label', 'hit-area', 'width-jump', 'pending-guard', 'cursor', 'touch'];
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
  if (/^tailwind\.config\./.test(base)) { files.push({ file: p, ext, src: fs.readFileSync(p, 'utf8'), config: true }); return; }
  if (!CODE.has(ext) && !STYLE.has(ext)) return;
  if (/\.min\.|\.d\.ts$|\.test\.|\.spec\.|\.stories\.|^interaction-states\.(js|css)$/.test(base)) return;
  const src = fs.readFileSync(p, 'utf8');
  if (src.length > 600_000 || src.split('\n', 5).some(l => l.length > 3000)) return;   // bundles, minified
  files.push({ file: p, ext, src, style: STYLE.has(ext) });
}
opt.dirs.forEach(d => walk(d, true));
const sources = files.filter(f => !f.config);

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
const attr = (attrs, re) => attrs.match(new RegExp(`(?:^|\\s)(?::|v-bind:)?(?:${re})\\s*=\\s*(?:"([^"]*)"|'([^']*)'|\\{([^}]*)\\})`));
const attrVal = (attrs, re) => { const m = attr(attrs, re); return m ? (m[1] ?? m[2] ?? m[3] ?? '') : null; };
const classes = attrs => [...attrs.matchAll(/(?:class|className|:class)\s*=\s*(?:"([^"]*)"|'([^']*)'|\{([\s\S]*?)\}(?=\s|\/?$))/g)].map(m => m[1] ?? m[2] ?? m[3] ?? '').join(' ');
const px = v => { const m = String(v).trim().match(/^(-?[\d.]+)(px|rem|em)?$/); return m ? +m[1] * (m[2] === 'rem' || m[2] === 'em' ? 16 : 1) : null; };
const decl = (body, prop) => { const m = body.match(new RegExp(`(?:^|[;{\\s])${prop}\\s*:\\s*([^;]+)`)); return m ? m[1].trim().replace(/\s*!important$/, '') : null; };

/* CSS → flat rules { sels, body, at, media } with nesting resolved (& and descendants), for .css,
   .scss, .less, <style> blocks and styled-components / css`` templates */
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
  for (const m of f.src.matchAll(/\b(?:styled(?:\.\w+|\([^)]*\))(?:\.attrs\([^`]*?\))?|css|createGlobalStyle|keyframes)\s*`/g)) {
    const s = m.index + m[0].length, e = f.src.indexOf('`', s); if (e < 0) continue;
    const body = f.src.slice(s, e).replace(/\$\{[^}]*\}/g, x => '0'.repeat(x.length));
    out.push(...parseCss('._{' + body + '}', s - 3, true).map(r => ({ ...r, sels: r.sels.map(x => x.replace(/^\._/, '&')), sel: r.sel.replace(/(^|, )\._/g, '$1&') })));   // & is the component
  }
  return f.css = out;
}
const allCss = sources.flatMap(f => cssOf(f).map(r => ({ ...r, f })));

// ---------- project facts ----------
const RING = /outline(-style|-width)?\s*:\s*(?!none|0\b|0px)[^;]*|box-shadow\s*:\s*(?!none)[^;]*|border(-color)?\s*:/;
const globalRing = allCss.some(r => r.sels.some(s => /^(\*|:root\s+\*|html\s+\*|:where\([^)]*\)|[a-z]+|button|a)?:focus(-visible)?$/.test(s.replace(/\s+/g, ''))) && RING.test(r.body) && !/outline\s*:\s*(none|0)/.test(r.body))
  || sources.some(f => !f.style && /\b(focus-visible:|focus:)(ring|outline)(?!-none)/.test(f.src) && /<(html|body)\b|className=.*\bfocus-visible:ring\b/.test(f.src) && /<(html|body)\b[^>]*class/.test(f.src));
const tw = pkgs.map(p => ({ ...p.dependencies, ...p.devDependencies }.tailwindcss)).find(Boolean);
const twMajor = tw ? +(tw.match(/\d+/)?.[0] ?? 0) : 0;
const hoverOnly = files.some(f => f.config && /hoverOnlyWhenSupported\s*:\s*true/.test(f.src));
const keyTokens = s => [...s.matchAll(/\.[\w-]+|\[role=["']?\w+["']?\]|^\w+|(?<=[\s>+~])\w+/g)].map(m => m[0]);
const tokensWith = (pred, where = () => true) => { const set = new Set(); for (const r of allCss) if (where(r)) for (const s of r.sels) if (pred(s, r)) keyTokens(s.split(/[\s>+~]+/).pop()).forEach(t => set.add(t)); return set; };
const BTNISH = /^\.([\w-]*[-_])?(btn|button|cta)([-_][\w-]*)?$|^button$|^\[role=["']?button/i;
const compound = s => s.split(/\s*[\s>+~]\s*/).pop() || '';
const baseTok = s => keyTokens(compound(s).replace(/::?[\w-]+(\([^)]*\))?/g, '')).find(t => BTNISH.test(t));
const disabledSel = /:disabled|\[disabled\]|\.([\w-]*[-_])?disabled\b|\[aria-disabled|\.is-disabled/;

// ---------- findings ----------
const found = [];
const add = (rule, f, idx, sure, snippet, msg) => found.push({ rule, file: f.file, line: idx < 0 ? 0 : lineAt(f, idx), sure, snippet: clip(snippet), msg });
const isMarkup = f => !f.style && /\.(jsx|tsx|html?|vue|svelte|astro)$/.test(f.ext) || (!f.style && /\.(js|ts)$/.test(f.ext) && /<\w[^>]*>[\s\S]*<\/\w+>|\/>/.test(f.src) && /return\s*\(?\s*</.test(f.src));
const visibleProps = /(^|;)\s*(background(-color)?|color|border(-color)?|box-shadow|transform|scale|translate|opacity|filter|visibility|display|fill|stroke)\s*:/;

// 1. focus-ring: outline removed with nothing in its place
if (on('focus-ring')) {
  const ringFor = tokensWith((s, r) => /:focus(-visible|-within)?/.test(s) && RING.test(r.body) && !/outline\s*:\s*(none|0)\b/.test(r.body.replace(/box-shadow[^;]*/, '')) || /:focus(-visible)?/.test(s) && /box-shadow\s*:\s*(?!none)/.test(r.body));
  for (const r of allCss) {
    if (!/(^|;)\s*outline(-style)?\s*:\s*(none|0)\s*(!important)?\s*(;|$)|(^|;)\s*outline-width\s*:\s*0/.test(r.body)) continue;
    if (r.sels.every(s => /:focus:not\(:focus-visible\)|:not\(:focus-visible\)/.test(s))) continue;    // the right pattern
    if (r.sels.every(s => !/:focus|:active/.test(s) && !/^(\*|button|a|input|select|textarea|\[tabindex[^\]]*\])$/.test(s.trim()) && !/\b(btn|button|input|link|tab|field|control|select|checkbox|radio|switch|toggle)/i.test(s))) continue;   // not a control
    const shadow = /box-shadow\s*:\s*(?!none)/.test(r.body) || /border(-color)?\s*:/.test(r.body) && /:focus/.test(r.sel);
    if (shadow && /:focus/.test(r.sel)) { add('focus-ring', r.f, r.at, false, `${r.sel} { outline: none; box-shadow… }`, 'the replacement ring is a box-shadow or border, which forced-colors mode (Windows High Contrast) removes. Keep outline: 2px solid transparent beside it.'); continue; }
    const toks = r.sels.flatMap(s => keyTokens(compound(s).replace(/::?[\w-]+(\([^)]*\))?/g, '')));
    if (toks.length && toks.some(t => ringFor.has(t))) continue;
    if (globalRing && !/:focus/.test(r.sel)) continue;
    const box = r.sels.every(s => !baseTok(s) && /modal|dialog|popup|popover|content|panel|menu\b|root|app\b|container|wrapper|canvas|layer|island|sheet|drawer|region|excalidraw/i.test(compound(s)));
    if (box) { add('focus-ring', r.f, r.at, false, `${r.sel} { outline: none }`, 'the ring is removed from a container (a dialog, a panel, the app root). Fine when it only takes focus from script (tabindex="-1") and focus then moves to a control inside it; not if it is in the tab order.'); continue; }
    add('focus-ring', r.f, r.at, true, `${r.sel} { outline: none }`, 'the focus ring is removed and nothing replaces it: keyboard users lose their place. Delete it, or scope it to :focus:not(:focus-visible) and give :focus-visible a 2px ring with a 2px offset.');
  }
  for (const f of sources) if (!f.style) {
    for (const m of f.src.matchAll(/(?:class|className)\s*=\s*(?:"([^"]*)"|'([^']*)'|\{\s*(?:`([^`]*)`|cn\(([^)]*)\)|clsx\(([^)]*)\)|"([^"]*)"))/g)) {
      const c = m.slice(1).find(x => x != null) ?? '';
      if (!/(^|\s|["'`])(focus:|focus-visible:)?outline-none\b/.test(c)) continue;
      if (/\b(focus-visible|focus|focus-within|data-\[highlighted\]|aria-selected|data-\[selected[^\]]*\]):(ring|outline-(?!none)|border|shadow|bg-|text-)|\bring-|data-\[focus/.test(c)) continue;
      const tag = f.src.slice(Math.max(0, f.src.lastIndexOf('<', m.index)), m.index).match(/^<([\w.]+)/)?.[1] ?? '';
      const field = /input|textarea|editor/i.test(tag) || /placeholder:|resize-none/.test(c), panel = /\bz-\d+\b/.test(c) && /\b(p-[2-9]|shadow-\w+|border)\b/.test(c);
      if (field || panel) { add('focus-ring', f, m.index, false, `<${tag}> ${c}`, field ? 'a text field whose only focus cue is the caret. Add a border or ring change on focus (focus-visible:ring-2) so it reads as active before typing.' : 'outline-none on a floating panel: fine when focus moves to an item inside it, which needs its own focus style.'); continue; }
      add('focus-ring', f, m.index, true, `<${tag}> ${c}`, 'outline-none with no focus style beside it: this control has no visible focus. Add focus-visible:outline-2 focus-visible:outline-offset-2 (or a ring, or a focus:bg- highlight for menu items).');
    }
    for (const m of f.src.matchAll(/\boutline\s*:\s*(['"](none|0)['"]|0\b)/g)) {
      const near = f.src.slice(Math.max(0, m.index - 400), m.index + 400);
      if (/boxShadow|focus/i.test(near)) continue;
      const text = /textarea|<input|contentEditable|editor|wysiwyg/i.test(near);
      add('focus-ring', f, m.index, !text, m[0], text ? 'an inline outline: none on what looks like a text editor: the caret shows focus while typing, but check how a keyboard user finds it.' : 'an inline outline: none removes the focus ring with nothing in its place.');
    }
  }
}

// 2. hover-touch: :hover outside @media (hover: hover)
if (on('hover-touch')) {
  for (const r of allCss) {
    if (!r.sels.some(s => /:hover/.test(s)) || /hover\s*:\s*hover|any-hover\s*:\s*hover|pointer\s*:\s*fine/.test(r.media)) continue;
    if (!visibleProps.test(r.body) || r.sels.some(s => /:focus-within/.test(s))) continue;      // a tap focuses, so :focus-within opens it
    const reveal = r.sels.some(s => /:hover\)?\s*[>+~]?\s*[.\w#[*]/.test(s.replace(/:hover\s*:/g, ':hover:'))) && /(^|;)\s*(opacity\s*:\s*(1|\.?[5-9])|visibility\s*:\s*visible|display\s*:\s*(?!none)|pointer-events\s*:\s*auto)/.test(r.body)
      && !r.sels.some(s => /:focus-visible/.test(s));
    if (reveal) add('hover-touch', r.f, r.at, true, `${r.sel} { ${clip(r.body)} }`, 'content revealed only on hover: touch screens never show it. Show it by default under @media (hover: none), and reveal it on :focus-within too.');
    else add('hover-touch', r.f, r.at, false, `${r.sel}`, 'this hover style sticks after a tap on touch screens. Wrap it in @media (hover: hover).');
  }
  if (twMajor && twMajor < 4 && !hoverOnly && sources.some(f => /\bhover:[\w[-]/.test(f.src))) found.push({ rule: 'hover-touch', file: '(project)', line: 0, sure: true, snippet: `Tailwind ${tw} with hover: variants`, msg: 'Tailwind 3 applies hover: on touch too, so hovers stick after a tap. Set future: { hoverOnlyWhenSupported: true } in tailwind.config (Tailwind 4 does this by default).' });
}

// 3. clickable-div (+ cursor on the same element)
const CLICK = /(?:^|\s)(onClick|onclick|@click(?:\.\w+)*|v-on:click|on:click|onMouseDown|onPointerDown)\s*=/;
if (on('clickable-div') || on('cursor')) for (const f of sources.filter(isMarkup)) {
  for (const m of f.src.matchAll(/<(div|span|li|td|tr|p|img|svg|section|article|header|footer|figure|ul|i|h[1-6])\b/g)) {
    const t = tagAt(f.src, m.index);
    const clicks = /(?:^|\s)(onClick|onclick|@click(?:\.\w+)*|v-on:click|on:click)\s*=/;
    const h = t.attrs.match(clicks) || t.attrs.match(CLICK); if (!h) continue;
    const drag = !clicks.test(t.attrs);                    // pointer-only: usually a drag handle or a scrubber
    const handler = t.attrs.slice(h.index + h[0].length, h.index + h[0].length + 120);
    if (/^\s*\{?\s*\(?\w*\)?\s*=>\s*\w+\.stopPropagation\(\)\s*\}?/.test(handler) || /^["']\s*\w*\.?stop\w*/.test(handler)) continue;
    const role = attrVal(t.attrs, 'role'), tab = /(?:^|\s)(?::)?tab[iI]ndex\s*=/.test(t.attrs), keys = /\bon(KeyDown|KeyUp|KeyPress|keydown|keyup)\b|@keydown|@keyup|on:keydown|on:keyup/.test(t.attrs);
    const backdrop = /overlay|backdrop|scrim|underlay|modal-?bg|__background\b|-background\b|click-?outside/i.test(t.attrs) || t.self;
    const forward = /\.(focus|click)\(\s*\)/.test(handler.startsWith('{') ? balanced(t.attrs, h.index + h[0].length) : handler);
    const spread = /\{\s*\.\.\./.test(t.attrs);
    if (on('clickable-div') && !(role && /presentation|none/.test(role))) {
      if (!role && !tab) add('clickable-div', f, m.index, !backdrop && !spread && !forward && !drag, `<${t.name} ${clip(h[0])}…>`, drag ? 'a pointer-only gesture (pointer or mouse down, no click): fine for a drag handle or a scrubber when the same value can be changed from the keyboard elsewhere.' : backdrop ? 'a click-to-close backdrop: fine if Escape also closes it and the dialog has a real close button.' : forward ? 'a wrapper that forwards clicks to a control inside it (like a label): fine if that inner control is a real, labelled, focusable one.' : 'a clickable element a keyboard can never reach or press, and a screen reader calls it plain text. Use a <button>, or add role="button", tabIndex={0} and Enter/Space handling (press() does all three).');
      else if (!tab) add('clickable-div', f, m.index, !spread, `<${t.name} role="${role}" …>`, 'it has a role but no tabIndex, so the keyboard can\'t reach it. Add tabIndex={0}, or use a <button>.');
      else if (!keys && (role ?? 'button') === 'button') add('clickable-div', f, m.index, false, `<${t.name} role="button" tabIndex…>`, 'focusable but Enter and Space do nothing. Handle both (Space on key up), or call press(el), or use a <button>.');
    }
    if (on('cursor') && !backdrop && !forward && !drag && !/cursor[-:]\s*['"]?pointer|cursor-pointer/.test(t.attrs)) {
      const cls = classes(t.attrs).split(/\s+/).filter(Boolean).map(c => '.' + c);
      const styled = cls.length && allCss.some(r => /cursor\s*:\s*pointer/.test(r.body) && r.sels.some(s => cls.some(c => compound(s).includes(c))));
      if (!styled && !/\bcursor\b/.test(t.attrs)) add('cursor', f, m.index, false, `<${t.name} ${clip(h[0])}…>`, 'a custom clickable element keeps the text cursor. Add cursor: pointer (Tailwind cursor-pointer).');
    }
  }
}

// 4. button-states: styled buttons with no press or focus state
if (on('button-states')) {
  const styledBtn = new Map();
  for (const r of allCss) for (const s of r.sels) {
    if (/:(hover|active|focus|disabled)|\[disabled|\[aria-|::?(before|after)/.test(compound(s))) continue;
    const t = baseTok(s); if (!t) continue;
    const bg = decl(r.body, 'background-color') ?? decl(r.body, 'background');
    if (bg && !/^(none|transparent|inherit|initial|unset)$/.test(bg) && !styledBtn.has(t)) styledBtn.set(t, r);
  }
  const has = re => tokensWith((s, r) => re.test(compound(s)) && /\S/.test(r.body));
  const active = has(/:active|\[data-pressed\]|\[data-active\]|\.(is-)?pressed\b/), focus = has(/:focus(-visible)?\b/);
  const base = t => t.replace(/--[\w-]+$/, '');
  for (const [t, r] of styledBtn) {
    if (base(t) !== t && styledBtn.has(base(t))) continue;
    if (active.has(base(t))) active.add(t); if (focus.has(base(t))) focus.add(t);
    const miss = [!active.has(t) && ':active', !focus.has(t) && !globalRing && ':focus-visible'].filter(Boolean);
    if (miss.length) add('button-states', r.f, r.at, false, `${t} has no ${miss.join(' or ')} style`, `${!active.has(t) ? 'nothing answers the press: add :active { transform: scale(.97); background: a darker fill; transition-duration: 0ms }. ' : ''}${miss.includes(':focus-visible') ? 'Its focus relies on the browser default ring; give it a :focus-visible ring that follows its radius.' : ''}`.trim());
  }
  for (const f of sources.filter(isMarkup)) for (const m of f.src.matchAll(/<button\b/g)) {
    const t = tagAt(f.src, m.index), c = classes(t.attrs);
    if (!/\bbg-/.test(c) || /\{\s*\.\.\./.test(t.attrs)) continue;
    const miss = [!/\bactive:|data-\[pressed|aria-pressed:/.test(c) && 'active:', !/\bfocus(-visible)?:/.test(c) && !globalRing && 'focus-visible:'].filter(Boolean);
    if (miss.length === 2 || (miss[0] === 'active:' && /\bhover:/.test(c))) add('button-states', f, m.index, false, clip(c), `a styled button with ${/\bhover:/.test(c) ? 'a hover' : 'a fill'} but no ${miss.join(' or ')} state. Add active:scale-[.97] active:duration-0 and a darker active:bg-…${miss.includes('focus-visible:') ? ', and focus-visible:outline-2 focus-visible:outline-offset-2' : ''}.`);
  }
}

// 5/7. inside buttons: icon-only with no name; labels that swap and change the width
const ICONISH = /^<(svg|img|i|span[^>]*\b(icon|material-icons|material-symbols)\b|[A-Z][\w.]*(Icon|Svg|Glyph)?\b|Icon\b)/;
const BUSY = /load|pend|submit|sav(e|ing)|busy|progress|fetch|send|work|creat|delet|updat|isMutating|status/i;
if (on('icon-label') || on('width-jump')) for (const f of sources.filter(isMarkup)) {
  for (const m of f.src.matchAll(/<(button|a)\b(?=[\s>])/g)) {
    const t = tagAt(f.src, m.index); if (t.self) continue;
    const close = f.src.indexOf(`</${t.name}>`, t.end); if (close < 0 || close - t.end > 2000) continue;
    const kids = f.src.slice(t.end, close).replace(/\{\s*\/\*[\s\S]*?\*\/\s*\}|<!--[\s\S]*?-->/g, '');
    const spread = /\{\s*\.\.\./.test(t.attrs);
    if (on('icon-label') && !spread && !attr(t.attrs, 'aria-label|aria-labelledby|title|ariaLabel|label') && !/sr-only|visually-?hidden|screen-reader|a11y-hidden/i.test(kids) && (t.name === 'button' || /href/.test(t.attrs))) {
      const text = kids.replace(/<svg[\s\S]*?<\/svg>/g, '').replace(/<[^>]*>/g, '').replace(/&nbsp;|&#\d+;/g, '');
      const exprs = text.match(/\{[^}]*\}/g) || [];
      const bare = text.replace(/\{[^}]*\}/g, '').trim();
      const tags = [...kids.matchAll(/<([\w.]+)\b[^>]*>/g)].map(x => x[0]).filter(x => !/^<\/?(path|g|circle|rect|line|polyline|polygon|use|defs|title|desc|clipPath|mask)\b/.test(x));
      const alt = kids.match(/<img\b[^>]*\balt\s*=\s*["']([^"']+)/);
      const iconOnly = !bare && !alt && tags.length && tags.every(x => ICONISH.test(x)) && exprs.every(e => /Icon\b|icon\}|\{\s*\}/.test(e));
      if (iconOnly && !/<title>/.test(kids)) add('icon-label', f, m.index, true, `<${t.name}>${clip(kids)}</${t.name}>`, `an icon-only ${t.name === 'a' ? 'link' : 'button'} with no accessible name: screen readers say "${t.name === 'a' ? 'link' : 'button'}" and nothing else. Add aria-label="…" (${t.name === 'a' ? 'where it goes, e.g. "Home"' : 'the action, e.g. "Close"'}), and a tooltip with the same words.`);
    }
    if (on('width-jump') && t.name === 'button' && !/\b(min-w-|w-\[|w-\d|w-full)|minWidth|min-width|width\s*:/.test(t.attrs) && !/grid-area|col-start-1|\babsolute\b/.test(kids.split(/<\/?[a-z]/i).filter(x => /spin|load/i.test(x)).join(' '))) {
      const first = (...res) => res.flatMap(re => [...kids.matchAll(re)]).find(x => BUSY.test(x[1]));
      const tern = first(/\{\{?\s*!?\(?\s*([\w.$?]+)\s*\)?\s*\?\s*(['"`])([^'"`]*)\2\s*:\s*(['"`])([^'"`]*)\4\s*\}?\}/g, /\{\s*!?([\w.$?]+)\s*\?\s*(<[\s\S]*?>)\s*:\s*(['"`]?)([\s\S]*?)\3\s*\}/g);
      const and = first(/\{\s*([\w.$?]+)\s*&&\s*\(?\s*<\s*([\w.]+)/g);
      if (tern && BUSY.test(tern[1]) && (tern[3] == null || tern[2]?.startsWith('<') || Math.abs((tern[3] ?? '').length - (tern[5] ?? '').length) >= 1))
        add('width-jump', f, m.index, true, clip(tern[0]), 'the label changes while it works, so the button changes width and everything beside it moves. Keep the label in place (opacity: 0) and lay the spinner over it: pending(button, work) does this.');
      else if (and && BUSY.test(and[1]) && /spin|load|progress|circular|icon/i.test(and[2]) && /\S/.test(kids.replace(/\{[^}]*\}|<[^>]*>/g, '')))
        add('width-jump', f, m.index, true, clip(and[0]), 'a spinner is added beside the label while loading, so the button grows. Put it over the label (absolute, centered) and hide the label with opacity: 0.');
    }
  }
}
if (on('width-jump')) for (const f of sources.filter(f => !f.style)) {
  for (const m of f.src.matchAll(/\b(\w*(?:btn|button|submit)\w*)\.(textContent|innerText|innerHTML)\s*=\s*([^;\n]{1,60})/gi)) {
    if (BUSY.test(m[3]) || /…|\.\.\.|ing\b/.test(m[3])) add('width-jump', f, m.index, true, m[0], 'the button label is replaced while it works, so its width snaps. Use pending(button, work): the label stays and the spinner sits over it.');
  }
}

// 6. hit-area: interactive targets under 44 px
if (on('hit-area')) {
  const slop = tokensWith((s, r) => /::?(before|after)/.test(compound(s)) && /inset\s*:\s*-|(top|left|right|bottom)\s*:\s*-\d|min\((0|0px)\s*,/.test(r.body));
  const coarse = tokensWith((s, r) => true, r => /pointer\s*:\s*coarse|hover\s*:\s*none/.test(r.media));
  for (const r of allCss) {
    if (/pointer\s*:\s*coarse|hover\s*:\s*none/.test(r.media)) continue;
    for (const s of r.sels) {
      const c = compound(s); if (/::?(before|after)|\s(svg|img|i|span)$/.test(s)) continue;
      const t = keyTokens(c.replace(/::?[\w-]+(\([^)]*\))?/g, '')).find(t => /^\.([\w-]*[-_])?(btn|button|icon-?btn|close|toggle|chip|clear|remove|dismiss)([-_][\w-]*)?$|^button$|^\[role=["']?button/i.test(t));
      if (!t || slop.has(t) || coarse.has(t)) continue;
      const h = px(decl(r.body, 'height') ?? decl(r.body, 'block-size') ?? ''), w = px(decl(r.body, 'width') ?? decl(r.body, 'inline-size') ?? '');
      const size = Math.min(h ?? Infinity, w ?? Infinity); if (!isFinite(size) || size <= 0) continue;
      if (size < 44) add('hit-area', r.f, r.at, size < 24, `${s} { ${h != null ? `height: ${h}px` : `width: ${w}px`} }`, size < 24 ? `a ${size}px target: too small for any pointer. Keep the icon small, but grow the button with padding to 24px (44px on touch), or add a ::before hit area.` : `${size}px is fine for a mouse but small for a finger. Add @media (pointer: coarse) { min-height: 44px } or a ::before hit area of 44px (padding, never margin).`);
      break;
    }
  }
  for (const f of sources.filter(isMarkup)) for (const m of f.src.matchAll(/<(button|a)\b/g)) {
    const t = tagAt(f.src, m.index), c = classes(t.attrs);
    if (!c || /\b(before|after):|pointer-coarse:|\[@media\(pointer:coarse\)\]|touch-hitbox/.test(c)) continue;
    const sz = cls => { const x = c.match(new RegExp(`(?:^|\\s|["'\`])${cls}-(\\d+(?:\\.\\d+)?|\\[(\\d+)px\\])(?=\\s|["'\`]|$)`)); return x ? (x[2] ? +x[2] : +x[1] * 4) : null; };
    const v = Math.min(sz('h') ?? Infinity, sz('size') ?? Infinity, sz('w') ?? Infinity);
    if (isFinite(v) && v < 44 && (sz('h') != null || sz('size') != null)) add('hit-area', f, m.index, v < 24, clip(c), v < 24 ? `a ${v}px target. Grow it to at least 24px (44px on touch); keep the icon small inside.` : `${v}px: fine for a mouse, small for a finger. Add pointer-coarse:size-11 (Tailwind 4) or a before: hit area.`);
  }
}

// 8. pending-guard: async submit handlers with nothing that stops a second submit
const GUARD_FILE = /disabled=\{[^}]*(load|pend|submit|sav|busy|send|progress|isPending|formState|mutation)|:disabled="[^"]*(load|pend|submit|sav|busy|send)|disabled=\{\$?\w*(load|pend|submit|sav|busy|send)|\[disabled\]="[^"]*(load|pend|submit|sav|busy)|aria-busy|aria-disabled=\{|useFormStatus|useActionState|data-ix-state|\bpending\(|\.disabled\s*=\s*true/i;
const GUARD_BODY = /if\s*\(\s*!?\s*[\w.$]*(load|pend|submit|sav|busy|send|inFlight|lock|progress)\w*\s*\)\s*\{?\s*return|\bpending\(|\.disabled\s*=\s*true|isSubmitting|isPending/i;
const ASYNC = /\bawait\b|fetch\(|\.then\(|axios|mutate(Async)?\(|\.post\(|\.put\(|\.patch\(|\$fetch|\bapi\.|startTransition|\.submit\(/;
function handlerBody(src, name) {
  const re = new RegExp(`(?:async\\s+)?function\\s+${name}\\s*\\(|(?:const|let|var)\\s+${name}\\s*=\\s*(?:useCallback\\(\\s*)?(async\\s*)?(?:\\([^)]*\\)|\\w+)\\s*(?::\\s*[\\w<>\\[\\]|]+\\s*)?=>|(?:^|\\s)(async\\s+)?${name}\\s*\\([^)]*\\)\\s*\\{`, 'm');
  const d = src.match(re); if (!d) return null;
  const at = d.index + d[0].length, b = src.indexOf('{', at - 1);
  const arrowExpr = /=>$/.test(d[0]) && !/^\s*\{/.test(src.slice(at));
  return { async: /async/.test(d[0]), body: arrowExpr ? src.slice(at, at + 300) : b >= 0 ? balanced(src, b) : '' };
}
if (on('pending-guard')) for (const f of sources.filter(f => !f.style)) {
  const sites = [];
  for (const m of f.src.matchAll(/(?:^|\s)(onSubmit|onsubmit|on:submit(?:\|\w+)*|@submit(?:\.\w+)*|v-on:submit(?:\.\w+)*)\s*=\s*/g)) {
    const at = m.index + m[0].length, c = f.src[at];
    const expr = c === '{' ? balanced(f.src, at) : c === '"' || c === "'" ? f.src.slice(at + 1, f.src.indexOf(c, at + 1)) : '';
    sites.push([m.index, expr]);
  }
  for (const m of f.src.matchAll(/addEventListener\(\s*['"]submit['"]\s*,\s*/g)) { const at = m.index + m[0].length; sites.push([m.index, f.src.slice(at, at + 2000)]); }
  for (const [i, expr0] of sites) {
    let expr = expr0.trim(), isAsync = /^async\b/.test(expr), body = expr;
    const rhf = expr.match(/^handleSubmit\(\s*([\w$]+)/), named = rhf ? rhf[1] : expr.match(/^([\w$.]+)\s*(\(\s*\))?$/)?.[1]?.split('.').pop();
    if (/^(async\s*)?(\([^)]*\)|\w+)\s*=>|^(async\s+)?function/.test(expr)) {
      const b = expr.indexOf('{'); body = b >= 0 && b < expr.indexOf('=>') + 6 + 20 ? balanced(expr, b) : expr;
      const called = body.match(/^\s*(?:e\.preventDefault\(\);?\s*)?(?:void\s+|await\s+|return\s+)?([\w$]+)\(/);
      if (called && !ASYNC.test(body)) { const h = handlerBody(f.src, called[1]); if (h) { body += h.body; isAsync ||= h.async; } }
    } else if (named) { const h = handlerBody(f.src, named); if (!h) continue; body = h.body; isAsync = h.async; }
    else continue;
    if (!(isAsync || ASYNC.test(body))) continue;
    if (GUARD_BODY.test(body) || GUARD_FILE.test(f.src)) continue;
    add('pending-guard', f, i, true, f.src.slice(i, i + 80).split('\n')[0].trim(), 'this submit awaits the network, and nothing stops a second submit while it runs (double click, Enter twice). Mark the button busy and ignore submits while pending: pending(button, work), or aria-disabled + an early return on isSubmitting.');
  }
  for (const m of f.src.matchAll(/<form\b[^>]*\baction=\{\s*[\w$.]+\s*\}/g)) if (!/useFormStatus|useActionState|isPending|pending/.test(f.src)) add('pending-guard', f, m.index, false, clip(m[0]), 'a server action form with no pending state in this file: the submit button never shows it is working. Read useFormStatus().pending in the button and set aria-disabled while it is true.');
}

// 9. cursor: custom controls without the pointer, disabled controls with it
if (on('cursor')) {
  const CUSTOM = /^\[role=["']?(button|tab|option|switch|checkbox|radio|menuitem\w*|link|treeitem)["']?\]$|^summary$|^\.([\w-]*[-_])?(btn|button|clickable|chip|tab|toggle|switch|card-link)([-_][\w-]*)?$/i;
  const pointer = tokensWith((s, r) => /cursor\s*:\s*pointer/.test(r.body));
  const defined = new Map();
  for (const r of allCss) for (const s of r.sels) {
    const c = compound(s); if (/::?(before|after|hover|active|focus|disabled)|\[disabled|\[aria-disabled/.test(c)) continue;
    for (const t of keyTokens(c.replace(/::?[\w-]+(\([^)]*\))?/g, ''))) if (CUSTOM.test(t) && !defined.has(t) && visibleProps.test(r.body)) defined.set(t, r);
  }
  for (const [t, r] of defined) if (!pointer.has(t) && !pointer.has(t.replace(/--[\w-]+$/, '')) && !(t.replace(/--[\w-]+$/, '') !== t && defined.has(t.replace(/--[\w-]+$/, ''))) && !(pointer.has('button') && /btn|button/i.test(t))) add('cursor', r.f, r.at, false, `${t} has no cursor: pointer`, 'a custom control keeps the arrow or text cursor. Add cursor: pointer (and cursor: default on its disabled state).');
  for (const r of allCss) if (/cursor\s*:\s*pointer/.test(r.body) && r.sels.some(s => disabledSel.test(compound(s)))) add('cursor', r.f, r.at, true, `${r.sel} { cursor: pointer }`, 'a disabled control promises a click with the pointer hand. Use cursor: default (or not-allowed if that is the house rule).');
  const disCursor = tokensWith((s, r) => disabledSel.test(compound(s)) && /cursor\s*:/.test(r.body) || disabledSel.test(compound(s)) && /pointer-events\s*:\s*none/.test(r.body));
  for (const r of allCss) for (const s of r.sels) {
    const c = compound(s); if (!/cursor\s*:\s*pointer/.test(r.body) || /:|\[/.test(c)) continue;
    const t = keyTokens(c).find(x => /^button$|^\.([\w-]*[-_])?(btn|button)([-_][\w-]*)?$/i.test(x));
    if (t && !disCursor.has(t) && !disCursor.has('button')) { add('cursor', r.f, r.at, false, `${s} { cursor: pointer }`, `disabled ${t} elements keep the pointer hand. Add ${t}:disabled, ${t}[aria-disabled="true"] { cursor: default }.`); disCursor.add(t); }
  }
  for (const f of sources.filter(isMarkup)) for (const m of f.src.matchAll(/\bdisabled:cursor-pointer\b/g)) add('cursor', f, m.index, true, m[0], 'a disabled control promises a click with the pointer hand. Use disabled:cursor-default.');
}

// 10. touch: viewports that block zoom, documents with no viewport, inputs iOS zooms into
if (on('touch')) {
  for (const f of sources) {
    if (f.style) continue;
    for (const m of f.src.matchAll(/<meta\b[^>]*name=["']viewport["'][^>]*>/gi)) if (/user-scalable\s*=\s*(no|0)|maximum-scale\s*=\s*1(\.0)?\b/i.test(m[0])) add('touch', f, m.index, true, m[0], 'the viewport blocks pinch zoom, which people with low vision rely on. width=device-width alone already removes the 300 ms tap delay.');
    for (const m of f.src.matchAll(/(?:userScalable\s*:\s*false|maximumScale\s*:\s*1\b)/g)) add('touch', f, m.index, true, m[0], 'the viewport export blocks pinch zoom. Remove it: width=device-width already removes the tap delay.');
    if (/\.html?$/.test(f.ext) && /<head\b/i.test(f.src) && !/name=["']viewport["']/i.test(f.src)) add('touch', f, f.src.search(/<head\b/i), true, '<head> without a viewport meta', 'no <meta name="viewport" content="width=device-width, initial-scale=1">: mobile browsers render a zoomed-out desktop page and may wait 300 ms on every tap.');
  }
  for (const r of allCss) {
    if (!r.sels.some(s => !/::?(placeholder|before|after)/.test(s) && /(^|[\s>,])(input|textarea|select)(\[[^\]]*\])?$|\.[\w-]*(input|field|textarea)$/i.test(compound(s)))) continue;
    if (/min-width\s*:\s*(6|7|8|9|\d{4})\d*px|pointer\s*:\s*fine/.test(r.media)) continue;
    const fs_ = px(decl(r.body, 'font-size') ?? '');
    if (fs_ != null && fs_ < 16) add('touch', r.f, r.at, false, `${r.sel} { font-size: ${fs_}px }`, 'iOS Safari zooms the page into any field under 16px when it is focused. Use 16px on touch: @media (pointer: coarse) { font-size: 16px }.');
  }
}

// ---------- report ----------
const sure = found.filter(x => x.sure).length, unsure = found.filter(x => !x.sure).length;
if (opt.json) {
  console.log(JSON.stringify({ files: sources.length, globalFocusRing: globalRing, tailwind: tw || null, findings: found }, null, 2));
} else {
  console.log(`Scanned ${sources.length} files.  global focus ring: ${globalRing ? 'yes' : 'no'} · Tailwind: ${tw ? tw + (twMajor < 4 ? (hoverOnly ? ' (hoverOnlyWhenSupported)' : ' (hover: sticks on touch)') : '') : 'no'}\n`);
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
