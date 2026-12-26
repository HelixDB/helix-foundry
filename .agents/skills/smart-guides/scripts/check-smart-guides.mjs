#!/usr/bin/env node
// check-smart-guides.mjs — find the canvas drags whose snapping feels broken: snap thresholds in
// canvas units that vanish when zoomed out and grab everything when zoomed in, snapping with no
// ⌘/Ctrl escape, no Shift axis lock and modifiers that only change on the next mouse move,
// pointermove handlers that measure every neighbour or lay out on every event, positions built up
// from per-event deltas (so a snapped box can't get away), unrounded positions, and snap thresholds
// too small to hit or too big to escape.
//
// Zero dependencies. Heuristic, not a parser: treat the output as a first pass that a human
// (or Claude) confirms in context.
//
//   node check-smart-guides.mjs [dirs…] [--only rule,rule] [--json] [--check] [--all]
//
// --only    run some rules: canvas-units, modifiers, move-layout, sticky, rounding, threshold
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
const RULES = ['canvas-units', 'modifiers', 'move-layout', 'sticky', 'rounding', 'threshold'];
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
  if (/\.min\.|\.d\.ts$|\.test\.|[-_]test\.|\.spec\.|\.stories\.|^smart-guides\.(js|css)$|^check-smart-guides\.mjs$/.test(base)) return;
  const src = fs.readFileSync(p, 'utf8');
  if (src.length > 600_000 || src.split('\n', 5).some(l => l.length > 3000)) return;   // bundles, minified
  files.push({ file: p, ext, src, style: STYLE.has(ext) });
}
opt.dirs.forEach(d => walk(d, true));
const sources = files.filter(f => !f.style);

// ---------- helpers ----------
function lines(f) { if (!f.nl) { f.nl = [0]; for (let i = 0; i < f.src.length; i++) if (f.src.charCodeAt(i) === 10) f.nl.push(i + 1); } return f.nl; }
function lineAt(f, i) { const nl = lines(f); let lo = 0, hi = nl.length - 1; while (lo < hi) { const m = (lo + hi + 1) >> 1; nl[m] <= i ? lo = m : hi = m - 1; } return lo + 1; }
const lineOf = (src, i) => src.slice(src.lastIndexOf('\n', i - 1) + 1, (src.indexOf('\n', i) + 1 || src.length + 1) - 1);
const clip = s => { s = s.replace(/\s+/g, ' ').trim(); return s.length > 72 ? s.slice(0, 69) + '…' : s; };
const esc = s => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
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
/* comments blanked out (offsets kept), so commented-out code and prose don't count */
const uncomment = s => s.replace(/\/\*[\s\S]*?\*\//g, m => m.replace(/[^\n]/g, ' ')).replace(/(^|[^:"'`\\])\/\/[^\n]*/g, (m, a) => a + m.slice(a.length).replace(/./g, ' '));
const codeOf = f => f.code ??= uncomment(f.src);

/* the body of the function that starts at i (function …, (…) =>, x =>, a method's "(…) {"):
   { at, body }, at being the offset of the body in the file */
function fnAt(src, i) {
  let k = i; const ws = () => { while (k < src.length && /\s/.test(src[k])) k++; };
  ws(); if (src.startsWith('useCallback', k)) { k = src.indexOf('(', k) + 1; ws(); }
  if (/^async\b/.test(src.slice(k, k + 6))) { k += 5; ws(); }
  if (/^function\b/.test(src.slice(k, k + 9))) { k = src.indexOf('(', k); if (k < 0) return null; }
  if (src[k] === '(') k += balanced(src, k).length + 2;
  else { const m = src.slice(k, k + 60).match(/^[\w$]+/); if (!m) return null; k += m[0].length; }
  const rest = src.slice(k, k + 200).match(/^\s*(?::\s*[^={;]+?)?\s*(=>)?\s*/); k += rest[0].length;
  if (src[k] === '{') return { at: k + 1, body: balanced(src, k) };
  if (!rest[1]) return null;
  let e = k, d = 0;
  for (; e < src.length && e - k < 600; e++) { const c = src[e]; if ('([{'.includes(c)) d++; else if (')]}'.includes(c)) { if (!d) break; d--; } else if ((c === ',' || c === ';' || c === '\n') && !d) break; }
  return { at: k, body: src.slice(k, e) };
}
/* named functions of a file: function x(), const x = (…) => / useCallback, class methods and fields, object methods */
const KEYWORDS = new Set(['if', 'for', 'while', 'switch', 'catch', 'function', 'return', 'with', 'else', 'do', 'try', 'constructor', 'super', 'new', 'typeof', 'await', 'import', 'export']);
function defsOf(f) {
  if (f.defs) return f.defs;
  const d = new Map(), src = codeOf(f);
  const put = (name, i) => { if (KEYWORDS.has(name)) return; const fn = fnAt(src, i); if (fn && fn.body.length < 30000) (d.get(name) ?? d.set(name, []).get(name)).push(fn); };
  for (const m of src.matchAll(/\bfunction\s*\*?\s*([\w$]+)\s*(?=\()/g)) put(m[1], m.index + m[0].length);
  for (const m of src.matchAll(/(?:\b(?:const|let|var)\s+|^[ \t]*(?:(?:private|public|protected|static|readonly|override)\s+)*)([\w$]+)\s*(?::\s*[^=\n]+)?=\s*(?=(?:useCallback\s*\(\s*)?(?:async\s*)?(?:function\b|\([^)]*\)\s*(?::[^=\n]+)?=>|[\w$]+\s*=>))/gm)) put(m[1], m.index + m[0].length);
  for (const m of src.matchAll(/^[ \t]*(?:(?:private|public|protected|static|async|override)\s+)*([\w$]+)\s*(?=\((?:[^()]|\([^()]*\))*\)\s*(?::\s*[^{;\n]+)?\{)/gm)) put(m[1], m.index + m[0].length);
  for (const m of src.matchAll(/\b([\w$]+)\s*:\s*(?=(?:async\s*)?(?:function\b|\([^)]*\)\s*=>|[\w$]+\s*=>))/g)) put(m[1], m.index + m[0].length);
  return f.defs = d;
}
/* is offset i of a body inside a loop (for / while / forEach / map …) in that same body? */
function inLoop(body, i) {
  for (const m of body.matchAll(/\.(forEach|map|filter|some|every|reduce|find|findIndex|flatMap)\s*\(|\b(for|while)\s*\(/g)) {
    if (m.index > i) break;
    const p = m.index + m[0].length - 1, head = balanced(body, p);
    let end = p + head.length + 2;
    if (m[2]) { let k = end; while (/\s/.test(body[k] ?? '')) k++; end = body[k] === '{' ? k + balanced(body, k).length + 2 : body.indexOf(';', k) + 1 || body.length; }
    if (i > m.index && i < end) return true;
  }
  return false;
}

// ---------- what counts as snapping ----------
/* "snap" that isn't canvas snapping: scroll snap, snapshots, sheet detents and carousel snap
   points (those are drag-physics), and React Native scroll-view snapping */
const NOT_SNAP = /^(?:scroll-?snap[\w-]*|scrollSnap\w*|snap-(?:start|end|center|always|normal|x|y|mandatory|proximity|both|align|stop|none|point)[\w-]*|\w*snapshot\w*|snapchat|\w*snap_?points?\w*|snapTo(?:Index|Interval|Alignment|Offsets|Item|Start|End|Slide|Step|Prev|Next|Page)\w*|\w*snapBack\w*|snapIndex|\w*snapGrid\w*|snapAlign\w*)$/i;
/* the words around each "snap" (and "detent"), so the exclusions above test whole words without backtracking */
const snapWords = code => { const out = []; for (const m of code.matchAll(/snap|detent/gi)) { let a = m.index, b = m.index + m[0].length; while (a > 0 && /[\w$-]/.test(code[a - 1])) a--; while (b < code.length && /[\w$-]/.test(code[b])) b++; if (!/angle|Angle|rotat|Rotat|degree|Degree/.test(lineOf(code, a))) out.push(code.slice(a, b)); } return out; };   // rotation snapping is something else
const GUIDE = /\b(?:smartGuides?|alignmentGuides?|alignmentLines?|alignGuides?|alignLines?|guideLines?|guidelines?|snapLines?|guideStops?|guides?\.(?:push|v|h|x|y|vertical|horizontal)|nearestEdge|magnet\w*)\b/i;
const LIBS = [
  ['konva', /\bGUIDELINE_OFFSET\b|\bgetLineGuideStops\b|\bgetObjectSnappingEdges\b/],
  ['fabric', /\baligningLine(?:Margin|Offset)\b|\binitAligningGuidelines\b|\bAligningGuidelines\b|@fabric\/aligning-guidelines|aligning-guidelines/],
  ['moveable', /\bsnappable\b|\belementGuidelines\b|\b(?:vertical|horizontal)Guidelines\b|\bsnapThreshold\b[^\n]*(?:Moveable|=\s*\{)/],
  ['interact.js', /\binteract\.modifiers\.snap\w*|\bmodifiers\.snap(?:Size|Edges)?\s*\(/],
  ['react-rnd/react-draggable', /<(?:Rnd|Draggable|DraggableCore)\b[^>]*\b(?:grid|dragGrid|resizeGrid)\s*=\s*\{/],
  ['tldraw', /\bSnapManager\b|\bBoundsSnaps\b|\bHandleSnaps\b|\bgetSnapThreshold\b|\bisSnapMode\b|\bsnapIndicator\w*/],
  ['excalidraw', /\bisSnappingEnabled\b|\bgetSnapDistance\b|\bsnapDraggedElements\b|\bSnapLine\b|\bsnapResizingElements\b/],
  ['react-flow', /\bsnapToGrid\b[^\n]*\bsnapGrid\b|<ReactFlow\b[^>]*\bsnapToGrid/],
];
const DRAG = /pointermove|mousemove|touchmove|onPointerMove|onMouseMove|\bonDrag\w*|\bdragmove\b|object:moving|object:scaling|on\(\s*['"]drag|\buseDrag\b|\buseGesture\b|\bisDragging\b|\bdragging\b|\bonTranslate\w*|\btranslating\b|\bonResize\w*|\bresizing\b|\bpointerMove\b|\bDragMove\b|\bDragging\b|\bTranslating\b|\bResizing\b|<(?:Moveable|Rnd|Draggable)\b|interact\(/;
const GEOM = /Math\.(?:abs|min|round|hypot)|threshold|distance|tolerance|\bgrid|guide|align|nearest|closest/i;
const NOT_CANVAS = /\b(?:slider|Slider|thumb|Thumb|carousel|Carousel|swiper|Swiper|embla|Embla|sheet|Sheet|drawer|Drawer|vaul|knob|Knob|scrubber|Scrubber|playhead|Playhead|scrollTo|scrollIntoView)\b/;
const ZOOM = /zoom|Zoom|viewportTransform|\bcamera\b|\bstage\.scale\w*\(|\b(?:viewScale|canvasScale|worldScale|stageScale|viewportScale|boardScale)\b|\bd3\.zoom|\bzoomTransform\b|\btransform\.k\b|\bviewport\.scale\b|\bview\.scale\b/;
const MOD = /\b(?:metaKey|ctrlKey|cmdKey|CTRL_OR_CMD|isCtrlOrCmd\w*|ctrlOrMeta\w*|metaOrCtrl\w*|isModKey\w*|modKey)\b|\bkey\s*===?\s*['"](?:Meta|Control)['"]/;
const TOGGLE = /\b(?:snapping\s*[:=]|snapToObjects|snapToGrid\s*(?:[:=?&]|\)|\|\|)|objectsSnapModeEnabled|gridModeEnabled|isGridOn|showGuides|guidesEnabled|smartGuidesEnabled)\b/;
const TOGGLE_WORD = /^(?:[\w$]*[sS]nap[\w$]*(?:Enabled|Disabled|Mode|On|Off|Active|Toggle)[\w$]*|(?:enable|disable|toggle|is|should|allow|use|can)Snap[\w$]*)$/;
const toggles = f => f.toggles ??= TOGGLE.test(codeOf(f)) || snapWords(codeOf(f)).some(w => TOGGLE_WORD.test(w));
const SHIFT = /\bshiftKey\b|['"]Shift['"]|\bisShift\w*|\bshiftPressed\b|\bkeepRatio\b|\bkeepAspectRatio\b|\blockAspectRatio\b|\blockAxis\b|\bconstrain\w*\(/;

for (const f of sources) {
  const code = codeOf(f), words = snapWords(code);
  f.libs = LIBS.filter(([, re]) => re.test(code)).map(([n]) => n);
  const drag = DRAG.test(code), snap = words.some(w => /snap/i.test(w) && !NOT_SNAP.test(w)), guide = GUIDE.test(code);
  const helper = snap && /\b[\w$]*(?:snap|guide|align|magnet)[\w$]*(?:threshold|distance|dist|tolerance|offset|margin|radius|range)[\w$]*\s*(?::\s*number\s*)?[=:]\s*\d/i.test(code) && /Math\.abs|[<>]=?/.test(code);   // a pure snapping helper: snap.ts with SNAP_TOLERANCE = 2
  f.snaps = f.libs.length > 0 || (helper || drag && (snap || guide) && GEOM.test(code)) && (guide || !NOT_CANVAS.test(code));
  f.zooms = ZOOM.test(code);
}
const snapFiles = sources.filter(f => f.snaps);

/* project facts are per package (the nearest package.json), so one demo that gets it right
   doesn't excuse another */
const roots = new Map();
const rootOf = file => { let d = path.dirname(path.resolve(file)); const seen = [];
  while (true) { if (roots.has(d)) break; seen.push(d); if (fs.existsSync(path.join(d, 'package.json')) || path.dirname(d) === d) { roots.set(d, d); break; } d = path.dirname(d); }
  const r = roots.get(d); seen.forEach(x => roots.set(x, r)); return r; };
files.forEach(f => f.root = rootOf(f.file));
const fact = test => { const by = new Set(); for (const f of sources) if (test(f)) by.add(f.root); return f => by.has(f.root ?? rootOf(f.file)); };
const zoomIn = fact(f => f.zooms && (f.snaps || /canvas|viewport|camera|stage|board/i.test(f.file)));
const modInSnap = fact(f => f.snaps && (MOD.test(codeOf(f)) || toggles(f)));
const modIn = fact(f => MOD.test(codeOf(f)) || toggles(f));
const shiftIn = fact(f => SHIFT.test(codeOf(f)));
const keysIn = fact(f => /keydown|keyup|onKeyDown|onKeyUp|KeyboardEvent|['"]keypress['"]/.test(codeOf(f)) && /shiftKey|metaKey|ctrlKey|altKey|['"](?:Shift|Meta|Control|Alt)['"]/.test(codeOf(f)) && (f.snaps || /drag|pointer|move|inputs/i.test(codeOf(f))));
const rafIn = fact(f => f.snaps && /requestAnimationFrame|\braf\(|rafSchd|useAnimationFrame|throttleRAF|withBatchedUpdatesThrottled/.test(codeOf(f)));
const ROUND = /Math\.(?:round|floor|ceil|trunc)\b|\bround\w*\s*\(|toFixed\(|\|\s*0\b|~~|\bsnapToPixel\w*|\bpixelSnap\w*|\bquantize\w*\(/;
const pkgList = [...new Set(snapFiles.map(f => f.root))];
const anyPkg = test => pkgList.length > 0 && pkgList.some(r => test({ root: r }));
const libsUsed = [...new Set(snapFiles.flatMap(f => f.libs))];

// ---------- move handlers ----------
/* pointermove / mousemove / drag handlers: { evt, at, body, calls } with calls the bodies of the
   local functions the handler calls (one level), so a helper that measures still counts */
const SKIPCALL = new Set([...KEYWORDS, 'Math', 'Number', 'parseFloat', 'parseInt', 'String', 'Array', 'Object', 'console', 'set', 'get', 'push', 'map', 'forEach', 'filter', 'find', 'some', 'every', 'reduce', 'preventDefault', 'stopPropagation', 'requestAnimationFrame', 'cancelAnimationFrame', 'setState']);
function handlersOf(f) {
  if (f.handlers) return f.handlers;
  const out = [], src = codeOf(f), seen = new Set();
  const take = (evt, i, at) => {
    const ref = src.slice(i, i + 120).match(/^\s*(?:this\.|props\.)?([\w$]+)(?:\.bind\([^)]*\))?\s*(?=[,)}"'\n])/);
    let fn;
    if (ref && !/^(function|async|e|ev|evt|event)$/.test(ref[1])) fn = defsOf(f).get(ref[1])?.[0];
    else fn = fnAt(src, i);
    if (fn && !seen.has(fn.at)) { seen.add(fn.at); out.push({ evt, at, ...fn }); }
  };
  for (const m of src.matchAll(/\.addEventListener\(\s*['"](pointermove|mousemove|touchmove|drag)['"]\s*,\s*/g)) take(m[1], m.index + m[0].length, m.index);
  for (const m of src.matchAll(/\.on\(\s*['"]((?:[\w.:]+\s+)*?(dragmove|drag|object:moving|object:scaling|object:resizing|mouse:move|pointermove|mousemove)(?:\.[\w-]+)?(?:\s+[\w.:]+)*)['"]\s*,\s*/g)) take(m[2], m.index + m[0].length, m.index);
  for (const m of src.matchAll(/\bon(PointerMove|MouseMove|TouchMove|Drag|DragMove|Resize)\s*=\s*\{/g)) take(`on${m[1]}`, m.index + m[0].length, m.index);
  for (const m of src.matchAll(/(?:@|on:|v-on:)(pointermove|mousemove|drag)\s*=\s*["{]/g)) take(m[1], m.index + m[0].length, m.index);
  for (const m of src.matchAll(/\b(onmove|onDrag|onDragMove|ondragmove|onResize)\s*:\s*/gi)) take(m[1], m.index + m[0].length, m.index);
  for (const m of src.matchAll(/\.(pointerMove|onpointermove|onmousemove|onPointerMove|onMouseMove|mouseMove|onDragMove)\s*=(?!=)\s*/g)) take(m[1], m.index + m[0].length, m.index);
  for (const [name, defs] of defsOf(f))
    if (/^_?(?:on|handle)(?:Pointer|Mouse|Touch)Move$|^_?(?:on|handle)(?:Drag|DragMove|Dragging|Move|Resize|Resizing|Translate|Translating)$|^drag(?:Move|ging|MoveListener)$|^(?:pointer|mouse)Move$/i.test(name))
      for (const fn of defs) if (!seen.has(fn.at)) { seen.add(fn.at); out.push({ evt: name, at: fn.at, ...fn }); }
  for (const h of out) {
    h.calls = [];
    for (const m of h.body.matchAll(/(?:\bthis\.)?\b([\w$]+)\s*\(/g)) {
      if (SKIPCALL.has(m[1]) || h.calls.length >= 8) continue;
      for (const fn of defsOf(f).get(m[1]) ?? []) if (fn.at !== h.at && !h.calls.some(c => c.at === fn.at)) h.calls.push(fn);
    }
    h.segs = [{ at: h.at, body: h.body }, ...h.calls];
  }
  return f.handlers = out;
}

// ---------- thresholds ----------
/* numeric snap thresholds: const SNAP_THRESHOLD = 6, snapThreshold: 8, GUIDELINE_OFFSET = 5,
   aligningLineMargin = 4, snapThreshold={5}, modifiers.snap({ range: 10 }) */
const TNAME = /^(?=[\w$]*(?:snap|guide|align|magnet|attract))(?=[\w$]*(?:threshold|distance|dist|tolerance|offset|margin|radius|range|sensitivity|px))(?![\w$]*(?:line(?:width|offset)|label|text|stroke|dash|color|width|angle|rotat|deg|render|shadow|ms|time|delay|duration))/i;
const COMPARE = /<=?|>=?|Math\.(?:abs|min|max)|inRange|isInRange|\bfor\s*\(/;
function thresholdsOf(f) {
  if (f.thresholds) return f.thresholds;
  const src = codeOf(f), out = [];
  for (const m of src.matchAll(/\b([A-Za-z_$][\w$]*)\s*(?::\s*number\s*)?(=|:)\s*(\d+(?:\.\d+)?)\s*(\/\s*[\w$.()[\]]+)?\s*(?=[;,\n)}])/g)) {
    if (!TNAME.test(m[1]) || m[2] === ':' && /=\s*$/.test(src.slice(Math.max(0, m.index - 2), m.index))) continue;
    out.push({ name: m[1], value: +m[3], at: m.index, scaled: !!m[4], lib: f.libs.some(l => /moveable|interact|react-rnd|tldraw/.test(l)), snippet: m[0] });
  }
  for (const m of src.matchAll(/\b(snapThreshold|snapDistance|snapTolerance|snapRadius|snapOffset|snapRange)\s*=\s*\{\s*(\d+(?:\.\d+)?)\s*\}/g))
    out.push({ name: m[1], value: +m[2], at: m.index, scaled: false, lib: true, snippet: m[0] });
  for (const m of src.matchAll(/modifiers\.snap\w*\(\s*\{/g)) {
    const r = balanced(src, src.indexOf('{', m.index)).match(/\brange\s*:\s*(\d+(?:\.\d+)?)/);
    if (r) out.push({ name: 'range', value: +r[1], at: m.index, scaled: false, lib: true, snippet: `modifiers.snap({ ${r[0]} })` });
  }
  for (const t of out) {
    const re = new RegExp(`\\b${esc(t.name)}\\b`, 'g');
    t.uses = [...src.matchAll(re)].filter(u => u.index !== t.at && Math.abs(u.index - t.at) > t.name.length).map(u => ({ f, at: u.index, line: lineOf(src, u.index) }));
    /* an exported constant: its uses in the files that import it count too */
    t.files = [f];
    if (/\bexport\s+(?:const|let|var)\s*$/.test(src.slice(Math.max(0, t.at - 20), t.at)))
      for (const x of sources) if (x !== f && x.src.includes(t.name) && new RegExp(`import[^;]*\\b${esc(t.name)}\\b`).test(codeOf(x))) {
        t.files.push(x);
        for (const u of codeOf(x).matchAll(re)) t.uses.push({ f: x, at: u.index, line: lineOf(codeOf(x), u.index) });
      }
    t.compared = t.uses.some(u => COMPARE.test(u.line) && !/angle|Angle|rotat|Rotat|\bdeg|Deg\b|radian/.test(u.line));   // rotation snapping is in degrees
  }
  return f.thresholds = out;
}
/* divided by the zoom somewhere in the package (THRESHOLD / zoom, or an alias of it), or compared
   on a line that brings the zoom in */
function scaledIn(t, f) {
  if (t.scaled) return true;
  const names = [t.name];
  const pkg = [...new Set([...snapFiles.filter(x => x.root === f.root), ...t.files])];
  for (const x of pkg) for (const m of codeOf(x).matchAll(new RegExp(`\\b([\\w$]+)\\s*[:=]\\s*(?:this\\.|options\\.|opts\\.|props\\.|config\\.|\\w+\\.)?${esc(t.name)}\\b(?!\\s*\\/)`, 'g'))) if (m[1] !== t.name) names.push(m[1]);
  return pkg.some(x => names.some(n => new RegExp(`\\b${esc(n)}\\b\\s*(?:\\/(?![/*])|\\*\\s*(?:\\(\\s*1\\s*\\/|inv|\\w*(?:Inv|inverse)))|\\b${esc(n)}\\b[^;\\n]*\\b(?:zoom|Zoom|scale|Scale|camera|viewportTransform|screen|Screen)`).test(codeOf(x))))
    || t.uses.some(u => /zoom|Zoom|scale|Scale|camera|viewportTransform|screen|Screen/.test(u.line));
}

/* the files that do the snapping on drag: a move handler and a distance comparison; or a snapping
   library configured where the drag happens */
const SNAPCMP = /Math\.abs\([^)]*\)\s*<=?|<=?\s*[\w$.]*(?:threshold|Threshold|THRESHOLD|DISTANCE|Distance|TOLERANCE|Tolerance|GUIDELINE_OFFSET|Margin)\b/;
for (const f of snapFiles) {
  f.self = handlersOf(f).length > 0 && (thresholdsOf(f).some(t => t.compared) || SNAPCMP.test(codeOf(f)));
  f.libHost = !f.self && f.libs.some(l => /moveable|interact|react-rnd/.test(l)) && (handlersOf(f).length > 0 || /<Moveable\b|new Moveable\(|interact\(/.test(codeOf(f)));
}

// ---------- findings ----------
const found = [];
const add = (rule, f, idx, sure, snippet, msg) => found.push({ rule, file: f.file, line: idx < 0 ? 0 : lineAt(f, idx), sure, snippet: clip(snippet), msg });

// 1. canvas-units: a snap threshold in canvas units that doesn't follow the zoom
if (on('canvas-units')) for (const f of snapFiles) for (const t of thresholdsOf(f)) {
  if (t.lib || !t.compared || t.value <= 0 || t.value > 50 || scaledIn(t, f)) continue;   // > 50: a time or a size, not a px threshold
  const zoomsHere = t.files.some(x => x.zooms), zoomsPkg = t.files.some(x => zoomIn(x));
  if (!zoomsHere && !zoomsPkg) continue;
  const v = t.value, at25 = +(v * 0.25).toFixed(2), at400 = v * 4;
  add('canvas-units', f, t.at, zoomsHere, t.snippet, `${t.name} = ${v} is compared against canvas positions and never divided by the zoom${zoomsHere ? '' : ' (this package zooms)'}: at 25% zoom it's ${at25} screen px (you can't hit it, snapping seems broken), at 400% it's ${at400} px (everything sticks). Keep the threshold in screen px and convert it per move: ${t.name} / zoom (6 px → 6 / zoom canvas units; 10 px for touch). snapMove() takes the zoom and does this.`);
}

// 2. modifiers: no ⌘/Ctrl escape, no Shift axis lock, modifiers that only change on the next move
if (on('modifiers')) {
  for (const root of pkgList) {
    const pkg = snapFiles.filter(f => f.root === root), probe = { root };
    /* the file that does the snapping on drag: a move handler and a threshold, else a threshold, else any */
    const self = pkg.filter(f => f.self), host = self[0] ?? pkg.find(f => f.libHost);
    if (!host) continue;                                             // snapping helpers or settings; the drag is elsewhere
    const h = handlersOf(host)[0], t = thresholdsOf(host)[0];
    const at = h?.at ?? t?.at ?? 0, what = h ? `${h.evt} handler` : t ? t.snippet : 'snapping';
    if (!modInSnap(probe)) {
      const sure = host.self && !modIn(probe);
      add('modifiers', host, at, sure, `${what}, no metaKey/ctrlKey or snap toggle${sure ? ' anywhere' : ' in the snapping code'}`, sure
        ? 'snapping on drag with no way out: nothing reads metaKey/ctrlKey or a snap setting, so an object can\'t be placed 2 px from a neighbour, it jumps onto the edge every time. Hold ⌘ (Ctrl on Windows) to suspend snapping, read live on every move and on keydown/keyup, and offer a "Snap to objects" toggle. drag() passes the live modifiers to guides().move().'
        : `the drag snaps but no snapping code reads metaKey/ctrlKey or a snap toggle${modIn(probe) ? ' (the package reads them elsewhere, for shortcuts?)' : ' (a library does the snapping)'}. Check that holding ⌘/Ctrl suspends snapping mid-drag; without it objects can't be placed near a neighbour without jumping onto it.`);
    }
    if (!shiftIn(probe))
      add('modifiers', host, at, false, `${what}, no shiftKey anywhere`, 'nothing reads shiftKey: a drag can\'t be locked to one axis (a box moved sideways drifts up and down by a pixel or two), and a resize can\'t keep its aspect ratio. With Shift, lock to the axis with the larger movement from the pointerdown position (constrain()); on resize, keep the pointerdown box\'s ratio.');
    const fromEvent = pkg.filter(f => f.self || f.libHost).map(f => ({ f, m: codeOf(f).match(/\b(?:e|ev|evt|event|pe|nativeEvent|\w+Event|info\.event)\.(shiftKey|metaKey|ctrlKey|altKey)\b/) })).find(x => x.m);
    if (fromEvent && !keysIn(probe))
      add('modifiers', fromEvent.f, fromEvent.m.index, false, fromEvent.m[0], 'modifiers are read only from pointer events: pressing or releasing Shift or ⌘ mid-drag does nothing until the mouse moves again, so the box sits in the wrong mode (snapped when it should be free, unlocked when it should be on its axis). Listen to keydown/keyup during the drag and re-run the last move with the new modifiers (drag() does this).');
  }
}

// 3. move-layout: measuring or laying out on every pointermove
const LAYOUT_READ = /\bgetBoundingClientRect\s*\(|(?<!(?:state|props|appState|store|model|data|opts|options|config))\.offset(?:Left|Top|Width|Height)\b(?!\s*=[^=])|\.client(?:Width|Height|Left|Top)\b|\bgetComputedStyle\s*\(|\.scroll(?:Height|Width|Top|Left)\b(?!\s*=[^=])|\bgetClientRects\s*\(|\.getBBox\s*\(/g;
const LIB_READ = /\.getClientRect\s*\(|\.getBoundingRect\s*\(/g;
const LAYOUT_WRITE = /\.style\.(left|top|width|height|right|bottom)\s*=(?!=)|\.style\.setProperty\(\s*['"](left|top|width|height)['"]|\.setAttribute\(\s*['"](x|y|width|height|cx|cy|x1|x2|y1|y2)['"]|\.style\.cssText\s*=(?!=)/g;
if (on('move-layout')) for (const f of snapFiles) {
  let n = 0;
  for (const h of handlersOf(f)) {
    const seen = new Set();
    for (const s of h.segs) {
      for (const m of s.body.matchAll(LAYOUT_READ)) {
        const at = s.at + m.index; if (seen.has(at)) continue; seen.add(at);
        if (++n > 8) break;
        const loop = inLoop(s.body, m.index), what = m[0].replace(/^\./, '').replace(/\s*\($/, '()');
        add('move-layout', f, at, loop, lineOf(f.src, at), loop
          ? `${what} inside a loop, on every ${h.evt}: every neighbour is measured on every move, and pointermove fires 120–240 times a second on modern mice and trackpads, so each event forces layout once per object and the drag stutters as the canvas fills up. Measure the neighbours once at pointerdown, from your model rather than the DOM, into sorted edge lists (index()), and coalesce moves into one requestAnimationFrame.`
          : `reads layout (${what}) on every ${h.evt}: pointermove fires 120–240 times a second, and a read after the last move's write forces a synchronous layout each time. Measure once at pointerdown (the canvas rect, the neighbours' boxes from your model: index()) and reuse it until pointerup.`);
      }
      for (const m of s.body.matchAll(LIB_READ)) {
        const at = s.at + m.index; if (seen.has(at) || !inLoop(s.body, m.index)) continue; seen.add(at);
        if (++n > 8) break;
        add('move-layout', f, at, false, lineOf(f.src, at), `measures every shape (${m[0].replace(/^\./, '').replace(/\s*\($/, '()')} in a loop) on every ${h.evt}: each move recomputes every neighbour's transform and bounding box, which is fine for 10 shapes and stutters at 500. Collect the edges once when the drag starts into sorted lists (index()) and reuse them until it ends.`);
      }
    }
    if (rafIn(f)) continue;
    const w = h.body.match(new RegExp(LAYOUT_WRITE.source));
    if (w && ++n <= 8) add('move-layout', f, h.at + w.index, false, lineOf(f.src, h.at + w.index), `writes ${w[1] || w[2] ? `style.${w[1] ?? w[2]}` : `the ${w[3] ?? 'style'} attribute`} straight from the ${h.evt} handler, with no requestAnimationFrame: at 120–240 events a second the element is laid out several times per frame. Keep the latest pointer, apply it once per frame in requestAnimationFrame, and move with transform: translate() rather than left/top (drag() does both).`);
  }
}

// 4. sticky: snapping the already-snapped position
if (on('sticky')) for (const f of snapFiles) {
  const src = codeOf(f), seen = new Set();
  const flag = (at, snip) => { if (seen.has(at)) return; seen.add(at); add('sticky', f, at, true, snip, `${clip(snip)} adds each move's delta to the current, already-snapped position: once snapped, small moves never escape (the snap pulls it back every frame), and when they do the box creeps away from the pointer. Keep the pointerdown position and compute raw = start + (pointer − origin) / zoom on every move, then snap the raw box (snapMove()).`); };
  for (const m of src.matchAll(/[\w$.[\]'"]+\s*[+-]=\s*(?:[\w$]+\.)*movement[XY]\b|\.(?:x|y|left|top)\s*[+-]\s*(?:[\w$]+\.)*movement[XY]\b/g)) flag(m.index, m[0]);
  for (const h of handlersOf(f))
    for (const m of h.body.matchAll(/(?:\b[\w$]+\.)?(?:\b(?:x|y|left|top|posX|posY|offsetX|offsetY))\s*[+-]=\s*(?:[\w$]+\.)?(?:dx|dy|deltaX|deltaY|delta\.x|delta\.y|diffX|diffY|moveX|moveY)\b|=\s*parseFloat\(\s*[\w$.]+\.style\.(?:left|top)\s*\)\s*[+-]|=\s*[\w$.]+\.offset(?:Left|Top)\s*[+-]\s*(?:[\w$]+\.)?(?:dx|dy|delta\w*|movement[XY])/g)) {
      if (/\b(start|origin|initial|down|begin|base|orig|anchor|from)\w*\./i.test(m[0])) continue;
      const v = m[0].match(/^[\w$.]+(?=\s*[+-]=)/)?.[0];
      if (v && new RegExp(`(?:^|[^\\w$.])${esc(v)}\\s*=(?!=)`).test(h.body.slice(0, m.index))) continue;   // set from the raw pointer first, then the snap correction added: fine
      flag(h.at + m.index, m[0].replace(/^=\s*/, ''));
    }
}

// 5. rounding: positions from pointer maths that are never rounded
if (on('rounding')) for (const f of snapFiles) {
  if (!f.self || ROUND.test(codeOf(f))) continue;
  for (const h of handlersOf(f)) {
    const body = h.segs.map(s => s.body).join('\n');
    if (!/client[XY]|page[XY]|movement[XY]|offset[XY]|\/\s*[\w$.]*(?:zoom|scale|Zoom|Scale)|\bdelta\w*|\bd[xy]\b/.test(body)) continue;
    const w = h.body.match(/\.style\.(?:left|top|width|height|transform)\s*=(?!=)|\.setAttribute\(\s*['"](?:x|y|width|height|transform)['"]|\.(?:x|y|left|top|width|height)\s*=(?!=)|\bset\w*\(\s*\{\s*(?:x|y|left|top)\b|\.set\(\s*\{|\bsetPosition\w*\(|\.position\(\s*\{|\babsolutePosition\(\s*[\w{]|translate3?d?\(/);
    if (!w) continue;
    add('rounding', f, h.at + w.index, false, lineOf(f.src, h.at + w.index), `positions come straight from pointer maths (clientX / zoom, deltas) and nothing in this file rounds them: boxes land on 120.37 px, so 1 px borders blur across two pixels, the size label reads 120.37, and spacing that should be equal is off by a fraction. Round edges to whole canvas px after snapping (round()), before writing them to the model.`);
    break;
  }
}

// 6. threshold: too small to hit, or too big to escape
if (on('threshold')) for (const f of snapFiles) for (const t of thresholdsOf(f)) {
  if (!t.lib && !t.compared || t.value <= 0 || t.value > 50) continue;
  if (t.value >= 3 && t.value <= 12) continue;
  if (/arrow|bind|label|handle|connect|anchor|port/i.test(t.name + ' ' + path.basename(f.file))) continue;   // connection targets are meant to grab from further away
  add('threshold', f, t.at, false, t.snippet, t.value < 3
    ? `a snap threshold of ${t.value} px is too small to hit: you have to land within ${t.value} px by hand, so snapping seems not to work (and on a touch screen never does). Use 6 screen px to engage and 8 px to release, 10 px for touch.`
    : `a snap threshold of ${t.value} px is sticky: everything within ${t.value} px jumps onto a neighbour, so nothing can be placed near anything else, and the guides flash on from far away. Use 6 screen px to engage and 8 px to release (10 px for touch).`);
}

// ---------- report ----------
const sure = found.filter(x => x.sure).length, unsure = found.filter(x => !x.sure).length;
const facts = { zoom: anyPkg(zoomIn), snapToggle: anyPkg(modInSnap), shiftKey: anyPkg(shiftIn), keyEvents: anyPkg(keysIn), requestAnimationFrame: anyPkg(rafIn), rounding: snapFiles.some(f => ROUND.test(codeOf(f))) };
if (opt.json) {
  console.log(JSON.stringify({ files: files.length, snapping: snapFiles.length, ...facts, libraries: libsUsed, findings: found }, null, 2));
} else {
  const yn = b => b ? 'yes' : 'no';
  console.log(`Scanned ${files.length} files, ${snapFiles.length} with snapping.  zoom: ${yn(facts.zoom)} · ⌘/Ctrl or snap toggle: ${yn(facts.snapToggle)} · shiftKey: ${yn(facts.shiftKey)} · keydown/keyup modifiers: ${yn(facts.keyEvents)} · requestAnimationFrame: ${yn(facts.requestAnimationFrame)} · rounding: ${yn(facts.rounding)}${libsUsed.length ? ` · libraries: ${libsUsed.join(', ')}` : ''}\n`);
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
