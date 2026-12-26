#!/usr/bin/env node
// check-drag-physics.mjs — find drags that feel dead or broken: touch and mouse listeners instead of
// pointer events, draggables with no touch-action (the page scrolls instead), drags that move top/left,
// releases decided by distance alone (a flick does nothing), pointer drags with no setPointerCapture,
// gestures with no keyboard or button path, CSS transitions left on while dragging, and release motion
// with no reduced-motion path.
//
// Zero dependencies. Heuristic, not a parser: treat the output as a first pass that a human
// (or Claude) confirms in context.
//
//   node check-drag-physics.mjs [dirs…] [--only rule,rule] [--json] [--check]
//
// --only    run some rules: pointer-events, touch-action, layout-drag, distance-only,
//           pointer-capture, keyboard, drag-transition, reduced-motion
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
const RULES = ['pointer-events', 'touch-action', 'layout-drag', 'distance-only', 'pointer-capture', 'keyboard', 'drag-transition', 'reduced-motion'];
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
    if (/\.min\.|\.d\.ts$|\.test\.|\.spec\.|\.stories\./.test(base) || /^drag-physics\.(js|css)$|^check-drag-physics\.mjs$/.test(base)) return;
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
const uncomment = s => s.replace(/\/\*[\s\S]*?\*\//g, m => m.replace(/[^\n]/g, ' ')).replace(/(^|[^:"'`])\/\/[^\n]*/g, (m, a) => a + m.slice(a.length).replace(/./g, ' '));
/* the CSS of a file: a stylesheet, or its <style> blocks with their offsets kept (for line numbers) */
function styleText(f) {
  if (f.style) return f.src.replace(/\/\*[\s\S]*?\*\//g, m => m.replace(/[^\n]/g, ' '));
  let out = f.src.replace(/[^\n]/g, ' '), any = false;
  for (const m of f.src.matchAll(/<style[^>]*>([\s\S]*?)<\/style>/gi)) { any = true; const at = m.index + m[0].indexOf(m[1]); out = out.slice(0, at) + m[1] + out.slice(at + m[1].length); }
  return any ? out : '';
}
/* CSS rule blocks: [selector, body, index], innermost blocks only */
function rules(css) {
  const out = [], re = /([^{}]+)\{([^{}]*)\}/g; let m;
  while ((m = re.exec(css))) { const sel = m[1].split(';').at(-1).trim(); if (!/^(from|to|\d+%)/.test(sel)) out.push([sel, m[2], m.index + m[0].indexOf(sel)]); }
  return out;
}
/* the body of a handler: an inline function after the event name, or the named function it points to */
function handlerBody(src, at) {
  const rest = src.slice(at, at + 400);
  const inline = rest.search(/=>\s*\{|function\s*\w*\s*\([^)]*\)\s*\{|=>\s*[^{\s]/);
  /* a reference: addEventListener("pointerup", onUp) · onPointerUp={onUp} · @pointerup="up" · on:pointerup={up} */
  const named = rest.match(/^\s*[,=]?\s*["'{]?\s*([A-Za-z_$][\w$.]*)\s*(?:\(\))?\s*["'}),]/);
  if (named) {
    const name = named[1].split('.').at(-1);
    const def = src.match(new RegExp(`(?:function\\s+${name}\\s*\\([^)]*\\)|(?:const|let|var)\\s+${name}\\s*=\\s*(?:useCallback\\(\\s*)?(?:async\\s*)?\\([^)]*\\)\\s*=>|(?:const|let|var)\\s+${name}\\s*=\\s*(?:async\\s*)?\\w+\\s*=>|\\b${name}\\s*\\([^)]*\\)\\s*)\\s*\\{`));
    if (def) return balanced(src, def.index + def[0].length - 1);
    return '';
  }
  if (inline < 0) return '';
  const brace = rest.indexOf('{', inline);
  if (/=>\s*[^{\s]/.test(rest.slice(inline, inline + 4)) || brace < 0) return rest.slice(inline, inline + 300).split(/\n\s*\n|\)\s*;/)[0];
  return balanced(src, at + brace);
}
const classesIn = src => new Set([...src.matchAll(/class(?:Name)?\s*=\s*\{?\s*["'`]([^"'`]+)["'`]|classList\.(?:add|toggle)\(\s*["']([\w-]+)|querySelector(?:All)?\(\s*["'`][^"'`]*?\.([\w-]+)|\.([\w-]+)\s*\{/g)].flatMap(m => (m[1] ?? m[2] ?? m[3] ?? m[4]).split(/\s+/)).filter(c => /^[\w-]+$/.test(c)));

const RUNTIME = /from\s+["'][^"']*drag-physics(\.js)?["']|\b(sheet|swipe|swipeActions|pull|throwable)\s*\(\s*\w/;
const VELOCITY = /velocity|veloc|\bv[xy]\b|speed|momentum|project\s*\(|flick|fling|inertia|\btracker\b|swipe(Velocity|Power)/i;
const KEYBOARD = /keydown|keyup|onKey(Down|Up)|@key(down|up)|on:key(down|up)|aria-keyshortcuts|role\s*=\s*["']slider|\bhotkey/i;
const REDUCE = /prefers-reduced-motion|useReducedMotion|reducedMotion|usePrefersReducedMotion|matchMedia\([^)]*reduce|motion-reduce:|motion-safe:/;
const GESTURE_LIBS = /from\s+["'](vaul|@use-gesture\/\w+|react-use-gesture|hammerjs|interactjs|@dnd-kit\/[\w-]+|react-draggable|react-swipeable|swiper|embla-carousel[\w-]*|keen-slider|@formkit\/drag-and-drop)["']/;
const SELF_HANDLED = /from\s+["'](vaul|react-draggable|swiper|embla-carousel[\w-]*|keen-slider|@dnd-kit\/[\w-]+)["']/;   // these set touch-action and capture themselves

// the CSS of the whole project, for touch-action and transitions set far from the code that drags
const projectCSS = files.map(f => ({ f, css: styleText(f) })).filter(x => x.css);
const cssRules = projectCSS.flatMap(({ f, css }) => rules(css).map(([sel, body, i]) => ({ f, sel, body, i })));
const reduceAnywhere = files.some(f => REDUCE.test(f.src));

// ---------- findings ----------
const found = [];
const add = (rule, f, idx, sure, snippet, msg) => found.push({ rule, file: f.file, line: idx == null ? 0 : lineAt(f.src, idx), sure, snippet: clip(snippet), msg });
const MSG = {
  touch: 'touch events: a second code path for one input, no pen, no capture, and a non-passive touchmove blocks scrolling. Use pointerdown/pointermove/pointerup with setPointerCapture, and touch-action on the element.',
  mouse: 'a mouse drag: it never starts on a phone or a pen, and moves on document are lost in iframes. Use pointer events with setPointerCapture.',
  touchAction: 'a draggable with no touch-action: on a phone the browser starts scrolling, fires pointercancel and the drag dies after a few pixels. Set touch-action: none (sheets, thrown cards), pan-y (horizontal swipes) or pan-x in CSS, before any script runs.',
  layout: 'moves the element with top/left on every move: layout and paint per frame, it lags behind the finger and nudges its neighbours. Write translate (or transform) and keep top/left for the resting place.',
  distance: 'decides the release by distance alone: a quick flick that travels 40 px does nothing, a slow drag past the line dismisses. Track the velocity (last 100 ms) and decide on position + project(velocity), so a flick dismisses or moves a snap.',
  capture: 'pointer drag without setPointerCapture: the drag drops when the finger leaves the element or crosses an iframe, and pointerup can land elsewhere. Call el.setPointerCapture(e.pointerId) on pointerdown and listen for moves on the element.',
  keyboard: 'a gesture with no keyboard path: people on a keyboard, a switch or a screen reader can never do it. Give every gesture a button and keys: a grabber button and arrow keys for sheets, a close button and Escape for toasts, focusable actions for swipe rows, a refresh button, arrow keys for a draggable card.',
  transition: 'a CSS transition on transform/translate stays on while it is dragged: every move eases over the transition time, so the element trails the finger and lands late. Turn it off while dragging (transition: none on [data-dragging], or style.transition = "none" on pointerdown) and run the release from the velocity instead.',
};

for (const f of files) {
  if (f.style) continue;
  const src = uncomment(f.src), runtime = RUNTIME.test(src);
  const lib = (src.match(GESTURE_LIBS) || [])[1];
  // ----- the gesture code in this file -----
  const L = (re) => [...src.matchAll(re)];
  const evAt = name => L(new RegExp(`addEventListener\\(\\s*["'\`]${name}["'\`]|\\bon${name[0].toUpperCase() + name.slice(1).replace(/(start|move|end|up|down|cancel)$/, m => m[0].toUpperCase() + m.slice(1))}\\s*[=:]|[@:]${name}\\b|on:${name}\\b|\\.on\\(\\s*["']${name}`, 'gi'));
  const pdown = evAt('pointerdown'), pmove = evAt('pointermove'), pup = [...evAt('pointerup'), ...evAt('pointercancel')];
  const tstart = evAt('touchstart'), tmove = evAt('touchmove'), tend = evAt('touchend');
  const mdown = evAt('mousedown'), mmove = evAt('mousemove'), mup = evAt('mouseup');
  const motionDrag = /<motion\.\w+[^>]*\sdrag(=|\s|>)/.test(src) || /\bdrag\s*=\s*\{?["']?[xy]["']?\}?/.test(src) && /framer-motion|motion\/react/.test(src);
  const useGesture = /\buse(Drag|Gesture)\s*\(/.test(src);
  const pointerDrag = pdown.length && pmove.length, touchDrag = tstart.length && (tmove.length || tend.length), mouseDrag = mdown.length && mmove.length;
  const isDrag = pointerDrag || touchDrag || mouseDrag || motionDrag || useGesture || /\bnew\s+Hammer\b|interact\(/.test(src);
  if (!isDrag) continue;
  const at0 = (pdown[0] ?? tstart[0] ?? mdown[0] ?? { index: src.search(/\bdrag\b|use(Drag|Gesture)/) }).index;

  // ----- pointer-events: touch and mouse listeners -----
  if (on('pointer-events')) {
    for (const m of [...tstart, ...tmove]) {
      const body = handlerBody(src, m.index + m[0].length);
      if (/^\s*$/.test(body.replace(/[(){}=>\s]|function/g, '')) || /passive\s*:\s*true[^)]*\)\s*;?\s*$/.test(src.slice(m.index, m.index + 120)) && !tmove.length) continue;   // the empty iOS :active listener
      add('pointer-events', f, m.index, !pointerDrag, m[0], pointerDrag ? 'touch listeners beside pointer listeners: the gesture runs twice on touch screens (pointer and touch events both fire). Drop the touch path.' : MSG.touch);
      break;
    }
    if (mouseDrag && !pointerDrag) add('pointer-events', f, mdown[0].index, true, `${mdown[0][0]} + mousemove`, MSG.mouse);
    else if (mdown.length && !pointerDrag && !mouseDrag && /mousemove/.test(src)) add('pointer-events', f, mdown[0].index, false, mdown[0][0], MSG.mouse);
  }
  if (runtime && !pointerDrag && !touchDrag && !mouseDrag) continue;   // the runtime does the rest

  // ----- touch-action on the dragged element -----
  if (on('touch-action') && !(lib && SELF_HANDLED.test(src))) {
    const local = /touch-action\s*:\s*(none|pan-[xy]|pan-(up|down|left|right))|touchAction\s*[:=]\s*["'`](none|pan-)|\btouch-(none|pan-[xy]|pan-(up|down|left|right))\b/.test(f.src);
    const cls = classesIn(f.src);
    const remote = cssRules.some(r => /touch-action\s*:\s*(none|pan-)/.test(r.body) && [...cls].some(c => new RegExp(`\\.${c}(?![\\w-])`).test(r.sel)));
    const anyTA = cssRules.some(r => /touch-action\s*:\s*(none|pan-)/.test(r.body)) || files.some(g => /touchAction\s*[:=]\s*["'`](none|pan-)|\btouch-(none|pan-)/.test(g.src));
    if (!local && !remote && (pointerDrag || useGesture || motionDrag)) add('touch-action', f, at0, !anyTA && !motionDrag, pointerDrag ? 'pointerdown + pointermove, no touch-action' : useGesture ? 'useDrag, no touch-action' : 'motion drag, no touch-action', MSG.touchAction + (anyTA ? ' (the project sets touch-action somewhere; check it reaches this element.)' : ''));
  }

  // ----- layout-drag: top/left written while dragging -----
  if (on('layout-drag')) {
    /* writes inside the move handlers (or the functions they name), and top/left bound to state in a template */
    const W = /\.style\.(top|left|right|bottom|marginTop|marginLeft|inset)\s*=|\.style\.setProperty\(\s*["'](top|left|right|bottom|margin-top|margin-left)["']|Object\.assign\(\s*[\w.]*style\s*,\s*\{[^}]*\b(top|left)\s*:|gsap\.(to|set)\([^)]*\{[^}]*\b(top|left)\s*:|\$\([^)]*\)\.css\(\s*\{?[^)]*\b(top|left)\b/;
    const bodies = [...pmove, ...tmove, ...mmove, ...L(/\bonDrag\s*[=:]\s*|\buse(Drag|Gesture)\s*\(/g)].map(m => /use(Drag|Gesture)/.test(m[0]) ? balanced(src, src.indexOf('(', m.index)) : handlerBody(src, m.index + m[0].length));
    const inMove = bodies.map(b => b.match(W)).find(Boolean);
    const at = inMove ? src.indexOf(inMove[0]) : -1;
    const jsx = L(/style\s*=\s*\{\{([^}]*)\}\}|:style\s*=\s*"\{([^"]*)\}"|style:(top|left)\s*=\s*\{/g).find(m => /\b(top|left|right|bottom)\s*:\s*[^,}]*[a-zA-Z_$]/.test(m[1] ?? m[2] ?? '') || m[3]);
    if (inMove) add('layout-drag', f, at, true, inMove[0], MSG.layout);
    else if (jsx) add('layout-drag', f, jsx.index, true, jsx[0], MSG.layout);
  }

  // ----- distance-only releases -----
  if (on('distance-only')) {
    const ends = [...pup, ...tend, ...mup, ...L(/\bonDragEnd\s*[=:]\s*|\bonPanEnd\s*[=:]\s*|\bonSwipeEnd\s*[=:]\s*|\buse(Drag|Gesture)\s*\(/g)];
    const anyVelocity = VELOCITY.test(src);
    for (const m of ends) {
      let body = handlerBody(src, m.index + m[0].length);
      if (/use(Drag|Gesture)/.test(m[0])) { body = balanced(src, src.indexOf('(', m.index)); if (!/\blast\b|down\s*===?\s*false|!down|\bactive\b/.test(body)) continue; }
      const cmp = body.match(/(Math\.abs\(\s*)?\b(delta|offset|dist(ance)?|d[xy]|delta[XY]|diff[XY]?|moved|dragged|drag[XY]?|translate[XY]?|current[XY]?|movement|m[xy]|pos(ition)?[XY]?|swipe[A-Z]?\w*|pull\w*|y|x)\b[\w.[\]]*\)?\s*[<>]=?\s*-?\s*([\d.]+|[\w.]*?(threshold|height|width|limit|half|max|min)\w*[\w.*/ ]*)/i);
      if (!cmp || VELOCITY.test(body)) continue;
      add('distance-only', f, m.index, !anyVelocity, `${clip(m[0])} … ${cmp[0]}`, MSG.distance + (anyVelocity ? ' (the file mentions velocity; check this release uses it.)' : ''));
      break;
    }
  }

  // ----- pointer capture -----
  if (on('pointer-capture') && pointerDrag && !/setPointerCapture/.test(src)) {
    const onDoc = /(window|document|document\.documentElement|globalThis|self)\.addEventListener\(\s*["'`]pointermove/.test(src);
    add('pointer-capture', f, pdown[0].index, !onDoc, pdown[0][0], onDoc ? 'moves are tracked on window/document, so the drag survives leaving the element, but pointerup over an iframe is lost and touch can still be cancelled. setPointerCapture on the element is the dependable form.' : MSG.capture);
  }

  // ----- keyboard / button path -----
  if (on('keyboard') && !KEYBOARD.test(src)) {
    const buttons = /<button\b|role\s*=\s*["']button|onClick\s*=|@click|on:click|addEventListener\(\s*["']click/.test(src);
    add('keyboard', f, at0, !buttons, buttons ? 'a gesture, buttons but no keys' : 'a gesture, no keys or buttons', buttons ? 'there are buttons here but no keyboard handling: check a button does what the gesture does (closes the sheet, dismisses the toast, archives the row), and add the keys (Escape, arrows).' : MSG.keyboard);
  }

  // ----- transitions left on while dragging -----
  if (on('drag-transition')) {
    const moves = /\.style\.(transform|translate)\s*=|\.style\.setProperty\(\s*["'](transform|translate|--[\w-]+)["']|transform\s*:\s*`[^`]*\$\{|translate\s*:\s*`[^`]*\$\{|style\s*=\s*\{\{[^}]*transform\s*:/.test(src);
    const off = /transition\s*[:=]\s*["'`]?\s*none|\.style\.transition\s*=\s*["'`]{2}|transition-none|\[data-dragging\]|\.(is-)?dragging\b|isDragging|dragging\s*\?|data-dragging|setProperty\(\s*["']transition["']\s*,\s*["']none/.test(f.src) || cssRules.some(r => /\[data-dragging\]|\.(is-)?dragging\b|:active/.test(r.sel) && /transition\s*:\s*none|transition-property\s*:\s*none/.test(r.body));
    const cls = classesIn(f.src);
    const local = f.src.match(/transition\s*[:=]\s*["'`]?[^;"'`]*(transform|translate|\ball\b)|transition:\s*(all|transform)|\btransition(-transform|-all)?\b(?=[^"'`\n]*["'`])(?![\w-]*:)/);
    const remote = cssRules.find(r => /transition(-property)?\s*:[^;]*(transform|translate|\ball\b)|transition\s*:\s*[\d.]+m?s(\s|;|$)/.test(r.body) && [...cls].some(c => new RegExp(`\\.${c}(?![\\w-])`).test(r.sel)) && !/:hover|:focus|:active/.test(r.sel));
    if (moves && !off && (local || remote)) add('drag-transition', f, local ? local.index : at0, true, local ? local[0] : `${remote.sel} { ${clip(remote.body)} } (${path.basename(remote.f.file)})`, MSG.transition);
  }
}

// ---------- reduced motion ----------
const animated = files.filter(f => !f.style && /pointermove|touchmove|mousemove|use(Drag|Gesture)|\bdrag\b/i.test(f.src) && /requestAnimationFrame|\.animate\s*\(|spring|transition|animate=|useSpring/.test(f.src) && !RUNTIME.test(f.src));
if (on('reduced-motion')) {
  if (animated.length && !reduceAnywhere) {
    const f = animated[0];
    found.push({ rule: 'reduced-motion', file: '(project)', line: 0, sure: true, snippet: `${animated.length} file${animated.length > 1 ? 's animate' : ' animates'} a release, none checks prefers-reduced-motion`, msg: `e.g. ${f.file}. Under prefers-reduced-motion: reduce, keep the drag 1:1 (it is the user's own motion), but let releases land without momentum or springs: a 150 ms dissolve into the new place. JS: check matchMedia before the spring; CSS: @media (prefers-reduced-motion: reduce).` });
    for (const g of animated.slice(0, 12)) found.push({ rule: 'reduced-motion', file: g.file, line: 0, sure: true, snippet: 'animates', msg: '' });
  } else for (const f of animated) {
    if (REDUCE.test(f.src)) continue;
    const m = f.src.match(/requestAnimationFrame\s*\(|\.animate\s*\(\s*[[{]/);
    if (m) add('reduced-motion', f, m.index, false, m[0], 'a release animated in JS ignores the CSS @media (prefers-reduced-motion) rule. Check matchMedia("(prefers-reduced-motion: reduce)") and dissolve instead.');
  }
}

// ---------- report ----------
const sure = found.filter(x => x.sure && x.msg).length, unsure = found.filter(x => !x.sure).length;
const dragFiles = new Set(found.filter(x => x.line).map(x => x.file)).size;
if (opt.json) {
  console.log(JSON.stringify({ files: files.length, reducedMotion: reduceAnywhere, findings: found }, null, 2));
} else {
  console.log(`Scanned ${files.length} files.  prefers-reduced-motion handled: ${reduceAnywhere ? 'yes' : 'no'} · files with findings: ${dragFiles}\n`);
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
