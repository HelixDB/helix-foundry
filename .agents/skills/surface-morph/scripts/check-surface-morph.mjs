#!/usr/bin/env node
// check-surface-morph.mjs — find surfaces that appear from nowhere: popovers and menus that scale
// from their centre (or a default transform-origin), entrances from scale(0), dialogs that only fade
// in, surfaces that animate in but vanish in one frame (display: none, unmounting), animated
// top/left/width, custom dialogs that never give focus back, and motion with no reduced-motion path.
//
// Zero dependencies. Heuristic, not a parser: treat the output as a first pass that a human
// (or Claude) confirms in context.
//
//   node check-surface-morph.mjs [dirs…] [--only rule,rule] [--json] [--check]
//
// --only    run some rules: origin, scale-zero, dialog-fade, no-exit, layout-anim,
//           focus-return, reduced-motion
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
const RULES = ['origin', 'scale-zero', 'dialog-fade', 'no-exit', 'layout-anim', 'focus-return', 'reduced-motion'];
const on = r => !opt.only || opt.only.has(r);

// ---------- file walk ----------
const SKIP_DIRS = new Set(['node_modules', '.git', 'dist', 'build', '.next', 'out', 'coverage', 'vendor',
  '.svelte-kit', '.nuxt', '.turbo', '.cache', '.output', '.vercel', '__snapshots__', 'storybook-static', '__tests__', '__fixtures__', 'fixtures']);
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
    if (/\.min\.|\.d\.ts$|\.test\.|\.spec\.|\.stories\./.test(base) || base === 'surface-morph.js') return;
    const src = fs.readFileSync(p, 'utf8');
    if (src.length > 600_000 || src.split('\n', 5).some(l => l.length > 3000)) return;   // bundles, minified
    files.push({ file: p, ext, src, style: STYLE.has(ext) });
  }
}
opt.dirs.forEach(walk);

// ---------- helpers ----------
const lineAt = (src, i) => { let n = 1; for (let k = 0; k < i && k < src.length; k++) if (src.charCodeAt(k) === 10) n++; return n; };
const clip = s => { s = s.replace(/\s+/g, ' ').trim(); return s.length > 70 ? s.slice(0, 67) + '…' : s; };
/* text between the bracket at i and its partner, skipping strings and comments */
function balanced(src, i) {
  const open = src[i], close = { '(': ')', '{': '}', '[': ']' }[open];
  let depth = 0;
  for (let k = i; k < src.length; k++) {
    const c = src[k];
    if (c === '"' || c === "'" || c === '`') { for (k++; k < src.length && src[k] !== c; k++) if (src[k] === '\\') k++; continue; }
    if (c === '/' && src[k + 1] === '/' && src[k - 1] !== ':') { k = src.indexOf('\n', k); if (k < 0) break; continue; }
    if (c === '/' && src[k + 1] === '*') { k = src.indexOf('*/', k + 2); if (k < 0) break; k++; continue; }
    if (c === open) depth++;
    else if (c === close && --depth === 0) return src.slice(i + 1, k);
  }
  return src.slice(i + 1);
}
const uncomment = s => s.replace(/\/\*[\s\S]*?\*\//g, m => m.replace(/[^\n]/g, ' '));
/* the CSS of a file: a stylesheet, or its <style> blocks with their offsets kept (for line numbers) */
function styleText(f) {
  if (f.style) return uncomment(f.src);
  let out = f.src.replace(/[^\n]/g, ' '), any = false;
  for (const m of f.src.matchAll(/<style[^>]*>([\s\S]*?)<\/style>/gi)) { any = true; const at = m.index + m[0].indexOf(m[1]); out = out.slice(0, at) + uncomment(m[1]) + out.slice(at + m[1].length); }
  return any ? out : '';
}
/* CSS rule blocks: [selector, body, index], innermost blocks only (media queries and nesting flattened) */
function rules(css) {
  const out = [], re = /([^{}]+)\{([^{}]*)\}/g; let m;
  while ((m = re.exec(css))) {
    let sel = m[1].split(';').at(-1).trim(); const at = m.index + m[0].lastIndexOf(sel, m[0].indexOf('{'));
    if (/^(from|to|\d+(\.\d+)?%)(\s*,\s*(from|to|\d+%))*$/.test(sel)) continue;
    if (sel.startsWith('@')) sel = parentSel(css, at) || sel; else if (sel.startsWith('&')) sel = parentSel(css, at) + sel.slice(1);
    out.push([sel, m[2], at]);
  }
  return out;
}
/* the selector a nested @media / & block belongs to, for readable output */
function parentSel(css, i) {
  for (let k = i - 1, d = 0; k >= 0; k--) {
    if (css[k] === '}') d++;
    else if (css[k] === '{') { if (d) { d--; continue; } const s = css.slice(0, k).split(/[{};]/).at(-1).trim(); if (!s.startsWith('@')) return s; }
  }
  return '';
}
function keyframes(css) {
  const out = new Map();
  for (const m of css.matchAll(/@(?:-webkit-)?keyframes\s+([\w-]+)\s*\{/g)) out.set(m[1], balanced(css, m.index + m[0].length - 1));
  return out;
}

const SURF = /popover|popup|menu(?!-?item|bar|-?button|-?trigger|-?toggle|-?icon|-?label|-?link|-?separator|-?group)|dropdown(?!-?toggle|-?item|-?trigger|-?button)|tooltip|tippy|hover-?card|flyout|listbox|select-?content|combobox-?(list|content)|context-?menu|autocomplete|picker-?(panel|content)/i;
const DIALOG = /dialog|modal|sheet|drawer|lightbox/i;
const NOT_SURF = /backdrop|overlay|scrim|mask|trigger|toggle|item|btn|button|arrow|icon|caret|close|header|footer|title|description|body|label/i;
const TINY = /dot|badge|ripple|indicator|check|radio|bullet|pulse|spinner|loader|progress|thumb|knob|cursor|caret|underline|bar\b|icon|\bsvg\b|\b(Sun|Moon)\b/i;
const CENTER_ORIGIN = /^\s*(center|50%\s+50%|center\s+center|50%|50%\s+50%\s+0(px)?)\s*;?\s*$/i;
const FOCUS_LIBS = /@radix-ui|radix-vue|reka-ui|@headlessui|@base-ui|react-aria|@react-aria|@ariakit|ariakit|focus-trap|@reach\/|vaul|@floating-ui\/react|react-modal|@mui\/|@chakra-ui|@mantine|bits-ui|melt-ui|@melt-ui|@angular\/cdk|@ark-ui|@zag-js|react-focus-lock|focus-lock|@kobalte|@primer\/|@fluentui|antd|@nextui|@heroui|@ionic|vuetify|primevue|element-plus|naive-ui|quasar|bootstrap/;
const REDUCE = /prefers-reduced-motion|useReducedMotion|reducedMotion|usePrefersReducedMotion|matchMedia\([^)]*reduce|motion-reduce:|motion-safe:/;
const reduceAnywhere = files.some(f => REDUCE.test(f.src));
const focusLib = files.some(f => FOCUS_LIBS.test(f.src));

// ---------- findings ----------
const found = [];
const add = (rule, f, idx, sure, snippet, msg) => found.push({ rule, file: f.file, line: lineAt(f.src, idx), sure, snippet: clip(snippet), msg });
const MSG = {
  origin: 'scales from its centre, so it grows out of nothing in mid-air. Set transform-origin to the point nearest the trigger (placement bottom-start → top left), use the library variable (--radix-…-content-transform-origin, Base UI --transform-origin), or compute it with origin() / openFrom().',
  zero: 'enters from scale(0): it pops out of a point and reads as a bounce. Start small surfaces at scale .96 (tooltips .98) with opacity 0, from the trigger’s side.',
  fade: 'fades in from nowhere: nothing tells the eye where it came from. Grow it out of the button that opened it (openFrom), or slide a sheet from its edge; keep the fade for the backdrop.',
};

for (const f of files) {
  const { src } = f;
  const css = styleText(f);
  const discreteAnywhere = files.some(g => /allow-discrete|transition-behavior/.test(g.src));

  // ----- CSS -----
  if (css) {
    const kfs = keyframes(css), all = rules(css);
    const kfInfo = name => { const b = kfs.get(name) || ''; return { scale: /scale\s*\(|(^|[;{\s])scale\s*:/.test(b), zero: /scale\s*\(\s*0(\.0+)?\s*(,\s*0(\.0+)?\s*)?\)|(^|[;{\s])scale\s*:\s*0(\.0+)?\s*[;}]/.test(b), move: /transform|translate|scale|clip-path/.test(b), opacity: /opacity/.test(b), layout: (b.match(/(^|[;{\s])(top|left|right|bottom|width|height|max-height|margin(-\w+)?|inset)\s*:/g) || []).map(s => s.replace(/[;{\s:]/g, '')) }; };
    const animNames = body => [...body.matchAll(/animation(?:-name)?\s*:\s*([^;]+)/g)].flatMap(m => m[1].split(',').map(p => p.trim().split(/\s+/).find(t => kfs.has(t))).filter(Boolean));
    // group rules by their surface's base class (".dropdown-menu.show" → "dropdown-menu")
    const groups = new Map();
    for (const [sel, body, i] of all) for (const part of sel.split(',')) {
      const base = (part.match(/[.#]([\w-]+)|\[(?:data-)?(?:slot|role)=["']?([\w-]+)/) || [])[1] ?? (part.match(/\[(?:data-)?(?:slot|role)=["']?([\w-]+)/) || [])[1] ?? (part.trim().match(/^(dialog|menu)\b/) || [])[1] ?? (/\[popover\]|:popover-open/.test(part) ? 'popover' : null);
      if (!base) continue;
      const g = groups.get(base) ?? { base, rules: [] }; g.rules.push([part.trim(), body, i]); groups.set(base, g);
    }
    for (const g of groups.values()) {
      const surf = SURF.test(g.base) && !NOT_SURF.test(g.base), dlg = DIALOG.test(g.base) && !NOT_SURF.test(g.base);
      if (!surf && !dlg) continue;
      const bodies = g.rules.map(r => r[1]).join(';'), names = g.rules.flatMap(r => animNames(r[1]));
      const inStarting = g.rules.some(r => new RegExp(`@starting-style\\s*\\{[^@]*${g.base.replace(/[-]/g, '\\-')}`).test(css));
      const scaleIn = names.some(n => kfInfo(n).scale) || /(^|[;\s])(scale\s*:\s*(0?\.\d|\d{1,2}(\.\d+)?%)|transform\s*:[^;]*scale\()/.test(bodies) && /transition[^;]*(transform|scale|all)/.test(bodies);
      const originRule = g.rules.find(r => /transform-origin\s*:|@apply[^;]*\borigin-/.test(r[1]));
      const originVal = originRule && (originRule[1].match(/transform-origin\s*:\s*([^;]+)/) || originRule[1].match(/\borigin-([\w-]+)/))[1].replace(/^center$/, 'center');
      const at = g.rules[0][2];
      if (on('origin') && surf && scaleIn && (!originRule || CENTER_ORIGIN.test(originVal)))
        add('origin', f, originRule ? originRule[2] : at, true, `.${g.base} { ${originRule ? 'transform-origin: ' + originVal.trim() : 'scale, no transform-origin'} }`, MSG.origin);
      else if (on('dialog-fade') && dlg && scaleIn && !originRule)
        add('dialog-fade', f, at, false, `.${g.base} { scale from its own centre }`, 'grows from the middle of the screen, not from what opened it. When a button opens it, grow it out of that button (openFrom); a centred zoom is fine for dialogs nobody clicked open.');
      if (on('dialog-fade') && dlg && (names.length || /transition/.test(bodies) || inStarting)) {
        const moves = names.some(n => kfInfo(n).move) || /(^|[;\s])(transform|translate|scale|clip-path)\s*:/.test(bodies);
        const fades = names.some(n => kfInfo(n).opacity) || /transition[^;]*opacity|opacity\s*:\s*0/.test(bodies);
        const wrapper = /inset-0|inset\s*:\s*0|100d?vh|\bh-full\b[^;]*\bw-full\b|\bw-full\b[^;]*\bh-full\b|h-screen/.test(bodies)   // a full-screen wrapper fading as a backdrop,
          || [...groups.values()].some(o => o !== g && o.base.startsWith(g.base.split('-')[0]) && /(^|[;\s{])(translate|scale|transform)\s*:/.test(o.rules.map(r => r[1]).join(';')));   // while an inner part moves
        if (fades && !moves && !wrapper) add('dialog-fade', f, at, true, `.${g.base} { opacity only }`, MSG.fade);
      }
      if (on('no-exit')) {
        const none = g.rules.find(r => /(^|[;\s{])display\s*:\s*none/.test(r[1])), shown = g.rules.find(r => /(^|[;\s{])display\s*:\s*(block|flex|grid|inline|table)/.test(r[1]) && /\.(open|show|active|visible|is-open|is-active|in)\b|\[open\]|\[data-(state|open)|:popover-open|\[aria-expanded|:hover|:focus/.test(r[0]));
        const animated = names.length > 0 || /transition/.test(bodies) || inStarting;
        const exitRule = /allow-discrete|transition-behavior/.test(css) || g.rules.some(r => /closed|closing|leave|exit|hide|out\b/.test(r[0]));
        if (none && shown && animated && !exitRule) add('no-exit', f, shown[2], true, `${clip(shown[0])} { display: … ; animation }`, 'animates in, but display: none removes it in one frame on close. Add an exit: transition display and overlay with allow-discrete plus @starting-style, a closing class whose animation ends before display: none, or openFrom().close().');
        else if (none && shown && !animated && (surf || dlg)) add('no-exit', f, shown[2], false, `${clip(shown[0])} { display: … }`, 'snaps in and out with display. Give it an entrance from its trigger and a faster exit (CSS: @starting-style + transition-behavior: allow-discrete).');
      }
    }
    if (on('no-exit') && /@starting-style/.test(css) && /display\s*:\s*none|\[popover\]|<dialog|popover/.test(f.src + css) && !/allow-discrete|transition-behavior/.test(css) && !(discreteAnywhere && /@include|@apply|var\(--[\w-]*transition/.test(css))) {
      const i = css.indexOf('@starting-style');
      add('no-exit', f, i, true, '@starting-style without allow-discrete', '@starting-style animates the entrance only; without transition-behavior: allow-discrete on display (and overlay for top-layer surfaces), the exit is cut in one frame.');
    }
    for (const [sel, body, i] of all) {
      // scale(0) entrances
      if (on('scale-zero')) {
        const direct = /scale\s*\(\s*0(\.0+)?\s*(,\s*0(\.0+)?\s*)?\)|(^|[;\s])scale\s*:\s*0(\.0+)?\s*(;|$)/.test(body);
        const via = animNames(body).find(n => kfInfo(n).zero);
        if ((direct || via) && !TINY.test(sel + (via || ''))) {
          const sure = (SURF.test(sel) || DIALOG.test(sel)) && !NOT_SURF.test(sel.replace(/\.(open|show|active)/g, ''));
          add('scale-zero', f, i, sure, `${sel} { ${via ? 'animation: ' + via : 'scale(0)'} }`, MSG.zero);
        }
      }
      // layout properties that animate
      if (on('layout-anim')) {
        const tr = body.match(/transition(?:-property)?\s*:\s*([^;]+)/);
        if (tr) {
          const props = [...tr[1].matchAll(/(?:^|,)\s*(top|left|right|bottom|width|height|max-height|min-height|margin(?:-\w+)?|inset|padding(?:-\w+)?)\b/g)].map(m => m[1]);
          if (props.length) add('layout-anim', f, i, /top|left|right|bottom|margin|inset/.test(props.join()) || SURF.test(sel) || DIALOG.test(sel), `${sel} { transition: ${props.join(', ')} }`, `animating ${props.join(', ')} re-runs layout every frame and moves everything around it. Move with translate/scale, size with clip-path (growInPlace, morph), and let the layout change once.`);
        }
        for (const n of animNames(body)) { const l = kfInfo(n).layout; if (l.length) add('layout-anim', f, i, /top|left|right|bottom|margin|inset/.test(l.join()), `${sel} { animation: ${n} } → ${[...new Set(l)].join(', ')}`, `@keyframes ${n} animates ${[...new Set(l)].join(', ')}: layout on every frame. Animate translate, scale and clip-path instead.`); }
      }
    }
  }
  if (f.style) continue;

  // ----- class strings (Tailwind, tailwindcss-animate / tw-animate-css) -----
  const strings = [...src.matchAll(/"([^"\n]{0,800})"|'([^'\n]{0,800})'|`([^`]{0,1600})`/g)];
  for (const m of strings) {
    const s = m[1] ?? m[2] ?? m[3];
    if (!/\b(animate-in|zoom-in|scale-\d|fade-in|slide-in)/.test(s)) continue;
    const before = src.slice(Math.max(0, m.index - 2500), m.index), tagText = before.slice(before.lastIndexOf('<'));
    const comp = [(before.match(/(?:function|const|let|class)\s+([A-Z]\w*)/g) || []).at(-1)?.split(/\s+/)[1], (tagText.match(/^<([A-Za-z][\w.]*)/) || [])[1]].filter(Boolean).join(' ');
    const ctx = [comp, (tagText.match(/role=["'{]*(\w+)/) || [])[1], (tagText.match(/data-slot=["']([\w-]+)/) || [])[1]].filter(Boolean).join(' ');
    const overlay = /overlay|backdrop|scrim/i.test(comp) || (/\binset-0\b/.test(s) && /\bbg-(black|white|background|foreground|neutral|zinc|gray|slate)/.test(s));
    if (overlay) continue;
    const surf = SURF.test(ctx) && !/Trigger|Item|Button|Arrow|Icon|Label|Separator|Shortcut/.test(comp.split(' ').at(-1) || ''), dlg = DIALOG.test(ctx) && !surf;
    const zoom = s.match(/(?:^|\s)(?:[\w[\]=:-]*:)?zoom-in(?:-(\d+))?(?=\s|$)/), scale0 = /(?:^|\s)(?:[\w[\]=:-]*:)?scale-0(?=\s|$)/.test(s) && /scale-(9\d|100)\b/.test(s);
    if (on('scale-zero') && ((zoom && (!zoom[1] || zoom[1] === '0')) || scale0) && !TINY.test(comp))
      add('scale-zero', f, m.index, surf || dlg, zoom ? zoom[0].trim() + (zoom[1] ? '' + ' (scale 0)' : ' (defaults to scale 0)') : 'scale-0 → scale-100', MSG.zero);
    else if (on('origin') && surf && (zoom || /scale-9\d/.test(s)) && !/\borigin-/.test(s))
      add('origin', f, m.index, true, `${comp.split(' ').at(-1) || 'surface'}: ${zoom ? zoom[0].trim() : 'scale-95'}, no origin-*`, MSG.origin);
    if (on('dialog-fade') && dlg && /fade-in/.test(s) && !/slide-in|translate-|origin-/.test(s)) {
      if (!zoom && !/scale-/.test(s)) add('dialog-fade', f, m.index, true, `${comp.split(' ').at(-1) || 'dialog'}: fade-in only`, MSG.fade);
      else add('dialog-fade', f, m.index, false, `${comp.split(' ').at(-1) || 'dialog'}: ${zoom ? zoom[0].trim() : 'scale'} from its own centre`, 'grows from the middle of the screen, not from what opened it. When a button opens it, grow it out of that button (openFrom); a centred zoom is fine for dialogs nobody clicked open.');
    }
    if (on('no-exit') && (surf || dlg) && /animate-in/.test(s) && !/animate-out|data-\[state=closed\]|data-closed|data-\[closed\]|data-\[ending-style\]/.test(src) && !FOCUS_LIBS.test(src))
      add('no-exit', f, m.index, true, `${comp.split(' ').at(-1) || 'element'}: animate-in, no animate-out`, 'animates in, then unmounts in one frame. Keep it mounted until its exit ends (a presence wrapper, data-[state=closed]:animate-out) and exit faster than it entered.');
  }

  // ----- Motion (framer-motion), Svelte transitions, Web Animations, jQuery -----
  const compAt = i => ([...src.slice(Math.max(0, i - 2500), i).matchAll(/(?:function|const|let|class)\s+([A-Z]\w*)|<([A-Za-z][\w.]*)/g)].slice(-3).map(x => x[1] ?? x[2]).join(' '));
  for (const m of src.matchAll(/\binitial=\{\{/g)) {
    const obj = balanced(src, m.index + m[0].length - 1), tagStart = src.lastIndexOf('<', m.index), tag = src.slice(tagStart, m.index + 600).split(/\/?>/)[0];
    const ctx = compAt(m.index) + ' ' + tag.slice(0, 200), surf = SURF.test(ctx), dlg = DIALOG.test(ctx) && !/overlay|backdrop|scrim/i.test(ctx);
    if (on('scale-zero') && /\bscale\s*:\s*0(\.0+)?\s*[,}]/.test(obj + '}') && !TINY.test(ctx)) add('scale-zero', f, m.index, surf || dlg, `initial={{${clip(obj)}}}`, MSG.zero);
    else if (on('origin') && surf && /\bscale\s*:/.test(obj) && !/transformOrigin|originX|originY|origin-/.test(tag)) add('origin', f, m.index, true, `initial={{${clip(obj)}}} without transformOrigin`, MSG.origin);
    if (on('dialog-fade') && dlg && /opacity/.test(obj) && !/scale|\by\s*:|\bx\s*:|clipPath/.test(obj)) add('dialog-fade', f, m.index, true, `initial={{${clip(obj)}}}`, MSG.fade);
  }
  if (on('no-exit') && /from\s+["'](framer-motion|motion\/react|motion)["']/.test(src) && /\binitial=\{/.test(src) && !/<AnimatePresence\b|import[^;]*\bAnimatePresence\b/.test(src) && /\{\s*[\w.!?]+\s*&&\s*\(?\s*<motion\./.test(src)) {
    const i = src.search(/\{\s*[\w.!?]+\s*&&\s*\(?\s*<motion\./);
    add('no-exit', f, i, true, clip(src.slice(i, i + 60)), 'a motion element mounted with && has no exit: without AnimatePresence it unmounts in one frame, and exit= is ignored. Wrap it in <AnimatePresence> and give it an exit that is faster than the entrance.');
  }
  if (/\.svelte$/.test(f.ext)) for (const m of src.matchAll(/\b(in|transition):(scale|fade|fly|blur|slide)\b(=\{([^}]*)\})?/g)) {
    if (on('scale-zero') && m[2] === 'scale' && !/start\s*:\s*0?\.\d/.test(m[4] || '')) add('scale-zero', f, m.index, true, m[0], 'Svelte’s scale starts at 0 by default: pass { start: 0.96 } (0.98 for tooltips) and an opacity.');
    if (on('no-exit') && m[1] === 'in') { const el = src.slice(src.lastIndexOf('<', m.index), src.indexOf('>', m.index)); if (!/\bout:|transition:/.test(el) && (SURF.test(el) || DIALOG.test(el))) add('no-exit', f, m.index, true, m[0], 'in: without out: — it enters, then vanishes in one frame. Add out: with a shorter duration.'); }
  }
  if (on('layout-anim')) {
    for (const m of src.matchAll(/\.animate\(\s*\[/g)) {
      const kf = balanced(src, m.index + m[0].length - 1), l = [...new Set([...kf.matchAll(/\b(top|left|right|bottom|width|height|marginTop|marginLeft|maxHeight)\s*:/g)].map(x => x[1]))];
      if (l.length) add('layout-anim', f, m.index, /top|left|right|bottom|margin/.test(l.join()), `.animate([{ ${l.join(', ')} … }])`, `animates ${l.join(', ')}: layout on every frame. Use translate, scale and clip-path keyframes (morph, growInPlace).`);
    }
    for (const m of src.matchAll(/\banimate=\{\{/g)) {
      const obj = balanced(src, m.index + m[0].length - 1), l = [...new Set([...obj.matchAll(/\b(top|left|right|bottom|width|height)\s*:/g)].map(x => x[1]))];
      if (l.length) add('layout-anim', f, m.index, /top|left|right|bottom/.test(l.join()), `animate={{ ${l.join(', ')} }}`, `Motion animates ${l.join(', ')} through layout. Use x/y/scale, or layout / layoutId, which animate transforms.`);
    }
    for (const m of src.matchAll(/\.animate\(\s*\{([^}]*)\}/g)) if (/\b(top|left|width|height|marginTop|marginLeft)\s*:/.test(m[1]) && /\$\(|jQuery/.test(src)) add('layout-anim', f, m.index, true, m[0], 'jQuery .animate() steps layout properties on a timer. Use a CSS transition on transform, or the Web Animations API.');
    for (const m of src.matchAll(/\brequestAnimationFrame\s*\(/g)) {
      const body = src.slice(m.index, m.index + 600), w = body.match(/\.style\.(top|left|width|height)\s*=/);
      if (w) add('layout-anim', f, m.index + body.indexOf(w[0]), w[1] === 'top' || w[1] === 'left', w[0], `writing style.${w[1]} per frame forces layout each time. Write style.translate / transform instead.`);
    }
  }

  // ----- focus: custom dialogs that never give focus back -----
  if (on('focus-return') && !FOCUS_LIBS.test(src) && !focusLib) {
    const m = src.match(/role\s*=\s*\{?\s*["']dialog["']|role\s*:\s*["']dialog["']|aria-modal|setAttribute\(\s*["']role["']\s*,\s*["']dialog/);
    if (m && !/showModal\s*\(|surface-morph|openFrom|morph\(/.test(src)) {
      const focuses = /\.focus\s*\(/.test(src), inert = /\binert\b|focus-?trap|tabbable/i.test(src);
      if (!focuses) add('focus-return', f, m.index, true, m[0], 'a custom dialog that never moves focus: keyboard users stay on the page behind it, and on close focus is lost to <body>. Focus its first field on open, return focus to the trigger on close, make the rest inert (or use <dialog>.showModal(), or openFrom).');
      else if (!inert) add('focus-return', f, m.index, false, m[0], 'focus moves, but nothing keeps it in: Tab walks out of the dialog into the page behind. Set inert on the rest of the page (or use <dialog>.showModal()) and check focus returns to the trigger.');
    }
  }
}

// ---------- reduced motion ----------
const motionFiles = files.filter(f => /\.animate\s*\(|@keyframes|\banimation\s*:|transition\s*:\s*[^;]*(transform|scale|opacity|all)|framer-motion|motion\/react|animate-in|transition:(scale|fly|fade)|startViewTransition/.test(f.src));
if (on('reduced-motion')) {
  if (motionFiles.length && !reduceAnywhere) {
    const f = motionFiles[0];
    found.push({ rule: 'reduced-motion', file: '(project)', line: 0, sure: true, snippet: `${motionFiles.length} file${motionFiles.length > 1 ? 's' : ''} animate, none checks prefers-reduced-motion`, msg: `e.g. ${f.file}. Under prefers-reduced-motion: reduce, surfaces crossfade (opacity, 150 ms) and nothing scales, slides or grows. CSS: @media (prefers-reduced-motion: reduce); JS: check matchMedia before el.animate(); Tailwind: motion-reduce:.` });
    for (const g of motionFiles.slice(0, 12)) found.push({ rule: 'reduced-motion', file: g.file, line: 0, sure: true, snippet: 'animates', msg: '' });
  } else for (const f of motionFiles) {
    if (f.style || REDUCE.test(f.src)) continue;
    const js = f.src.match(/\.animate\s*\(\s*[[{]/);
    if (js) add('reduced-motion', f, js.index, false, js[0], 'Web Animations ignore the CSS @media (prefers-reduced-motion) rule. Check matchMedia("(prefers-reduced-motion: reduce)") here and crossfade instead.');
  }
}

// ---------- report ----------
const sure = found.filter(x => x.sure && x.msg).length, unsure = found.filter(x => !x.sure).length;
if (opt.json) {
  console.log(JSON.stringify({ files: files.length, reducedMotion: reduceAnywhere, focusLibrary: focusLib, findings: found }, null, 2));
} else {
  console.log(`Scanned ${files.length} files.  prefers-reduced-motion handled: ${reduceAnywhere ? 'yes' : 'no'} · focus handled by a library: ${focusLib ? 'yes' : 'no'}\n`);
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
