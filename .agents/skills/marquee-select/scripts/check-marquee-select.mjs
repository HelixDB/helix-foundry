#!/usr/bin/env node
// check-marquee-select.mjs — find the marquee (lasso, rubber-band, drag-to-select) code that feels like
// a prototype: drags with no autoscroll (so nothing past the fold can be reached), autoscroll that
// only runs inside pointermove (so it stops the moment the pointer holds still at the edge), hit
// tests that call getBoundingClientRect for every item on every move, selection with no keyboard way
// in (Shift+arrows, Cmd/Ctrl+A), drags that ignore Shift and Cmd/Ctrl, boxes that add items but never
// let them go when the box shrinks, boxes that appear on a plain click, drags that highlight the
// page's text, move listeners on the element (the drag dies when the pointer leaves it), and boxes
// built from client coordinates alone (they slide off the content as soon as it scrolls). It knows
// Selecto, DragSelect, Viselect and @air/react-drag-to-select.
//
// Zero dependencies. Heuristic, not a parser: treat the output as a first pass that a human
// (or Claude) confirms in context.
//
//   node check-marquee-select.mjs [dirs…] [--only rule,rule] [--json] [--check] [--all]
//
// --only    run some rules: autoscroll, autoscroll-loop, hit-testing, keyboard, modifiers,
//           live-deselect, threshold, text-selection, pointer-capture, scroll-coords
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
const RULES = ['autoscroll', 'autoscroll-loop', 'hit-testing', 'keyboard', 'modifiers', 'live-deselect', 'threshold', 'text-selection', 'pointer-capture', 'scroll-coords'];
const on = r => !opt.only || opt.only.has(r);

// ---------- file walk ----------
const SKIP_DIRS = new Set(['node_modules', '.git', 'dist', 'build', '.next', 'out', 'coverage', 'vendor', '.svelte-kit',
  '.nuxt', '.turbo', '.cache', '.output', '.vercel', '__snapshots__', '__tests__', '__mocks__', 'storybook-static', 'fixtures', 'test', 'tests', 'e2e']);
const CODE = new Set(['.html', '.htm', '.jsx', '.tsx', '.js', '.ts', '.mjs', '.cjs', '.vue', '.svelte', '.astro']);
const STYLE = new Set(['.css', '.scss', '.less', '.pcss']);
const files = [], roots = new Set();
function walk(p, top, root) {
  let st; try { st = fs.statSync(p); } catch { return; }
  if (st.isDirectory()) {
    const b = path.basename(p);
    if (!top && (SKIP_DIRS.has(b) || b.startsWith('.'))) return;
    const r = fs.existsSync(path.join(p, 'package.json')) ? p : root;
    roots.add(r);
    for (const f of fs.readdirSync(p)) walk(path.join(p, f), false, r);
    return;
  }
  const ext = path.extname(p).toLowerCase(), base = path.basename(p);
  if (!CODE.has(ext) && !STYLE.has(ext)) return;
  if (/\.min\.|\.d\.ts$|\.test\.|\.spec\.|\.stories\.|^marquee-select\.(js|css)$/.test(base)) return;
  const src = fs.readFileSync(p, 'utf8');
  if (src.length > 600_000 || src.split('\n', 5).some(l => l.length > 3000)) return;   // bundles, minified
  files.push({ file: p, ext, src, style: STYLE.has(ext), root });
}
opt.dirs.forEach(d => { const r = path.resolve(d); walk(r, true, fs.statSync(r).isDirectory() ? r : path.dirname(r)); });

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
  return src.slice(i + 1, i + 4000);
}
const stripComments = s => s.replace(/\/\*[\s\S]*?\*\//g, m => m.replace(/[^\n]/g, ' ')).replace(/(^|[^:"'`\\])\/\/[^\n]*/g, (m, p) => p + ' '.repeat(m.length - p.length));
/* the body of a function named `name` defined in the file: function name(…) {…}, const name = (…) => {…}, name(…) {…} (methods) */
function bodyOf(src, name) {
  const re = new RegExp(`(?:function\\s+${name}\\s*\\([^)]*\\)\\s*|(?:const|let|var)\\s+${name}\\s*=\\s*(?:useCallback\\(\\s*)?(?:async\\s*)?(?:\\([^)]*\\)|\\w+)\\s*=>\\s*|(?:^|\\n)\\s*(?:async\\s+)?${name}\\s*\\([^)]*\\)\\s*)\\{`, 'g');
  const m = re.exec(src); if (!m) return null;
  return { at: m.index, body: balanced(src, m.index + m[0].length - 1) };
}
/* the handlers a file runs on every pointer move: addEventListener('pointermove' | 'mousemove' | 'touchmove'),
   onPointerMove / onMouseMove props, @pointermove / on:pointermove, and the callbacks drag-select libraries call per move */
function moveHandlers(f) {
  const s = f.code, out = [];
  const push = (at, expr, kind) => {
    expr = expr.trim();
    const name = expr.match(/^(?:this\.)?([A-Za-z_$][\w$]*)$/)?.[1] ?? expr.match(/^(?:this\.)?([A-Za-z_$][\w$]*)\.bind\(/)?.[1];
    if (name) { const b = bodyOf(s, name); if (b) out.push({ at, def: b.at, body: b.body, name, kind }); return; }
    const brace = expr.indexOf('{');
    out.push({ at, body: brace >= 0 ? balanced(expr, brace) : expr, kind });
  };
  for (const m of s.matchAll(/(\b[\w$.\]\)]+)?\.addEventListener\(\s*['"](pointermove|mousemove|touchmove)['"]\s*,\s*/g)) {
    const start = m.index + m[0].length, rest = s.slice(start, start + 6000);
    const expr = rest[0] === '(' || /^(async\s+)?function|^\w+\s*=>/.test(rest) ? rest.slice(0, (() => { const i = rest.indexOf('{'); return i < 0 ? 200 : i + balanced(rest, i).length + 2; })()) : rest.match(/^[\w$.]+(\.bind\([^)]*\))?/)?.[0] ?? '';
    push(m.index, expr, 'listener:' + (m[1] ?? ''));
  }
  for (const m of s.matchAll(/(?<!(?:const|let|var|function)\s+)(?:\bon(?:Pointer|Mouse|Touch)Move|@(?:pointer|mouse|touch)move|on:(?:pointer|mouse|touch)move|\(\s*(?:pointer|mouse|touch)move\s*\))\s*=\s*\{?\s*["']?/g)) {
    const start = m.index + m[0].length, rest = s.slice(start, start + 6000);
    const brace = rest.search(/[{]/), name = rest.match(/^(?:this\.)?[\w$]+/)?.[0];
    if (name && !/^\(|^async|^function/.test(rest) && (brace < 0 || brace > name.length + 2)) push(m.index, name, 'prop');
    else if (brace >= 0 && brace < 120) push(m.index, rest.slice(0, brace + balanced(rest, brace).length + 2), 'prop');
  }
  /* methods: Foo.prototype.mouseMove = function (…) {…}, mouseMove: function (…) {…}, handlePointerMove(e) {…} in a class */
  for (const m of s.matchAll(/(?:\.prototype\.|\b)((?:handle|on)?(?:Mouse|Pointer|mouse|pointer)Move)\s*(?:[:=]\s*(?:async\s+)?function\s*\([^)]*\)|\([^)]*\))\s*\{/g)) {
    if (/addEventListener|on(Pointer|Mouse)Move\s*=/.test(s.slice(Math.max(0, m.index - 40), m.index))) continue;
    out.push({ at: m.index, def: m.index, body: balanced(s, m.index + m[0].length - 1), name: m[1], kind: 'method' });
  }
  for (const m of s.matchAll(/\b(onSelectionChange|onMove|onDrag|onDragMove|onSelecting)\s*[:=]\s*/g)) {
    const start = m.index + m[0].length, rest = s.slice(start, start + 6000), brace = rest.indexOf('{');
    if (brace >= 0 && brace < 120) push(m.index, rest.slice(0, brace + balanced(rest, brace).length + 2), 'callback');
  }
  return out.filter((m, i) => out.findIndex(n => n.body === m.body) === i);   // one handler wired twice is one finding
}

// ---------- which files draw a marquee ----------
const LIBS = { selecto: /from\s+['"](react-selecto|selecto|vue-selecto|vue3-selecto|svelte-selecto|ngx-selecto|preact-selecto|lit-selecto)['"]|new\s+Selecto\s*\(/,
  dragselect: /from\s+['"]dragselect['"]|require\(\s*['"]dragselect['"]\s*\)|new\s+DragSelect\s*\(/,
  viselect: /from\s+['"](@viselect\/[\w-]+|@simonwep\/selection-js|selection-js)['"]|new\s+SelectionArea\s*\(/,
  air: /from\s+['"]@air\/react-drag-to-select['"]|useSelectionContainer\s*\(/,
  ds: /from\s+['"](react-ds|react-drag-to-select|react-selectable-fast|react-selectable|vue-drag-select|@coleh\/react-drag-select)['"]/ };
const NAME = /marquee|lasso|rubber[-_ ]?band|drag[-_]?select|dragToSelect|selection[-_]?(box|rect|area|frame|overlay)|select(ion)?(Box|Rect|Area)\b|brush[-_]?select|area[-_]?select|box[-_]?select/i;
const NOT_MARQUEE = /react-fast-marquee|<marquee\b|@keyframes\s+marquee|\bMarquee\b[^\n]{0,80}(speed|gradient|autoFill|pauseOnHover)|animation\s*:\s*[^;]*marquee|ticker/;
const GEOM = /Math\.min\([^)]*\b(start|origin|anchor|initial|down|begin|from|first)\w*[\w.[\]'"]*\s*,|Math\.abs\(\s*\w*\.?(client|page|offset)?[xXyY]\w*\s*-\s*\w*(start|origin|anchor|initial|down|begin|first)/i;
const INTERSECT = /intersect|overlap|contains?Rect|rectsIntersect|isInside|hitTest|\.right\s*[<>]=?\s*\w+\.left|\.left\s*[<>]=?\s*\w+\.right|\.bottom\s*[<>]=?\s*\w+\.top|\.top\s*[<>]=?\s*\w+\.bottom/;
for (const f of files) if (!f.style) f.code = stripComments(f.src);
const marquees = files.filter(f => {
  if (f.style) return false;
  f.lib = Object.keys(LIBS).find(k => LIBS[k].test(f.code)) ?? null;
  if (f.lib) return true;
  if (/from\s+['"][^'"]*marquee-select(\.js)?['"]/.test(f.code)) { f.runtime = true; return true; }
  const prose = f.code.replace(/(['"`])((?:\\.|(?!\1)[^\\\n]){60,}?)\1/g, '""').replace(/\bnew\s+[\w.]*(Rubberband|RubberBand|Marquee|Lasso|SelectionArea)\w*\s*\(/g, 'new X(');   // using a library's box isn't drawing one   // help text that mentions a marquee isn't one
  const name = NAME.test(prose) && !NOT_MARQUEE.test(f.code);
  f.moves = moveHandlers(f);
  return name && f.moves.length && (GEOM.test(f.code) || INTERSECT.test(f.moves.map(m => m.body).join('\n')));
});
for (const f of marquees) f.moves ??= moveHandlers(f);

// facts per package (the nearest package.json): keyboard selection is often in a sibling file
const pkgCode = new Map();
for (const f of files) if (!f.style) pkgCode.set(f.root, (pkgCode.get(f.root) ?? '') + '\n' + f.code);
const pkgStyle = new Map();
for (const f of files) if (f.style || /<style|css`|styled\./.test(f.src)) pkgStyle.set(f.root, (pkgStyle.get(f.root) ?? '') + '\n' + f.src);

const found = [];
const add = (rule, f, i, sure, snippet, msg) => { if (on(rule)) found.push({ rule, file: path.relative(process.cwd(), f.file) || f.file, line: i == null ? 0 : lineAt(f, i), sure, snippet: clip(snippet), msg }); };
const firstAt = (f, re) => { const m = f.code.search(re); return m < 0 ? 0 : m; };
const SCROLL_WRITE = /\.scrollBy\(|\.scrollTo\(|\bscrollBy\(|\bscrollTo\(|\.scrollTop\s*(\+|-)?=(?!=)|\.scrollLeft\s*(\+|-)?=(?!=)|scrollIntoView|autoScroll|autoscroll|scrollOptions|edgeScroll|scrollSpeed|scrolling\s*:|panBy\(|pan\(/;
const LOOP = /\.(forEach|map|filter|some|every|reduce|find|findIndex|flatMap)\s*\(|\bfor\s*\(|\bwhile\s*\(/g;

const kbSeen = new Set();
for (const f of marquees) {
  if (f.runtime) continue;                                                       // the skill's own runtime: nothing to find
  const c = f.code, moves = f.moves, moveText = moves.map(m => m.body).join('\n');
  const anchor = moves[0]?.at ?? firstAt(f, NAME);
  const lib = f.lib;

  // 1. autoscroll: a drag-select that can't reach what's off screen
  if (lib === 'selecto') {
    if (!/scrollOptions/.test(c)) add('autoscroll', f, firstAt(f, /<Selecto\b|new\s+Selecto/), true, 'Selecto with no scrollOptions', 'Selecto never scrolls by itself: dragging to the edge of the list stops at what is on screen. Pass scrollOptions ({ container, threshold: 56, getScrollPosition }) and scroll in onScroll (container.scrollBy(e.direction[0] * speed, e.direction[1] * speed)), with speed rising with depth.');
    else if (!/onScroll/.test(c)) add('autoscroll', f, firstAt(f, /scrollOptions/), true, 'scrollOptions with no onScroll', 'Selecto only reports that the pointer is at an edge (onScroll); without a handler that scrolls the container nothing moves.');
  } else if (lib === 'dragselect') {
    const m = c.match(/autoScrollSpeed\s*:\s*0(?![.\d])/);
    if (m) add('autoscroll', f, c.indexOf(m[0]), true, m[0], 'autoScrollSpeed: 0 turns DragSelect\'s edge scrolling off: nothing past the fold can be reached by dragging. Keep it on and give the area a real scroll container.');
  } else if (lib === 'air') {
    if (!SCROLL_WRITE.test(c)) add('autoscroll', f, firstAt(f, /useSelectionContainer/), false, 'useSelectionContainer with no scrolling', 'nothing here scrolls the container while the box is drawn: if the list is taller than its view, rows below the fold can\'t be reached by dragging. Scroll from your own frame loop when the pointer is within ~56 px of an edge (speed() in the runtime).');
  } else if (!lib && !SCROLL_WRITE.test(c)) {
    const scrolls = /overflow(-[xy])?\s*:\s*['"]?(auto|scroll)|overflow(-[xy])?-(auto|scroll)|scrollTop|scrollHeight|virtual|Virtuoso|useVirtualizer|react-window/i.test(c);
    if (!scrolls) add('autoscroll', f, anchor, false, moves[0] ? clip(c.slice(moves[0].at, moves[0].at + 80)) : 'marquee', 'nothing here scrolls or pans while the box is drawn. On a fixed canvas that is fine; if the view scrolls or pans (a list taller than its frame, an infinite canvas), anything outside it can\'t be reached without letting go: scroll or pan when the pointer is within ~56 px of an edge, faster the deeper it is, from a frame loop.');
    else add('autoscroll', f, anchor, true, moves[0] ? clip(c.slice(moves[0].at, moves[0].at + 80)) : 'marquee', 'the box can be dragged but the view never scrolls: anything past the fold can\'t be reached without letting go. Scroll the container when the pointer is within ~56 px of an edge, faster the deeper it is (quadratic up to the edge, faster still past it), from a requestAnimationFrame loop.');
  }

  // 2. autoscroll-loop: scrolling that only happens when the pointer moves
  if (!lib && /\.scrollBy\(|\bscrollBy\(|\.scrollTop\s*(\+|-)=|\.scrollLeft\s*(\+|-)=/.test(moveText) && !/requestAnimationFrame|setInterval|setTimeout|useAnimationFrame|\.animate\(/.test(c))
    add('autoscroll-loop', f, moves.find(m => /scrollBy|scrollTop\s*[+-]=|scrollLeft\s*[+-]=/.test(m.body))?.at ?? anchor, true, 'scrollBy inside the move handler',
      'the view scrolls only when a pointermove arrives: hold the pointer still at the edge (what everyone does) and it stops. Run the scroll in a requestAnimationFrame loop that keeps going while the pointer is in the edge band, with a time-based speed (px/s × dt) so it is the same at 60 and 120 Hz.');

  // 3. hit-testing: a layout read per item per move
  if (!lib || lib === 'air') {
    const seen = new Set();
    const scan = (body, at, via) => {
      for (const m of body.matchAll(LOOP)) {
        const open = body.indexOf(m[0].includes('for') || m[0].includes('while') ? '(' : '(', m.index);
        let inside = balanced(body, open);
        if (/\bfor\s*\(|\bwhile\s*\(/.test(m[0])) { const after = open + inside.length + 2, br = body.slice(after).search(/\S/); inside += body[after + br] === '{' ? balanced(body, after + br) : body.slice(after, after + 200); }
        if (/getBoundingClientRect\(\)|getClientRects\(\)|offset(Top|Left|Width|Height)\b/.test(inside) && !seen.has(at)) {
          seen.add(at);
          const sure = /getBoundingClientRect\(\)|getClientRects\(\)/.test(inside);
          add('hit-testing', f, at, sure, `${via ? via + ': ' : ''}${clip(m[0] + inside.slice(0, 60))}`, `every move reads the layout of every item (${/getBoundingClientRect/.test(inside) ? 'getBoundingClientRect' : 'offsetTop/Left'} in a loop): with a few hundred items that's a forced layout and thousands of reads per frame, and the box stutters. Read the rects once when the drag starts (in content coordinates, so scrolling doesn't change them), keep them sorted by top, and per move only test the rows the box spans (index() in the runtime); for virtualized lists compute rects from the layout instead.`);
        }
      }
    };
    for (const m of moves) {
      scan(m.body, m.def ?? m.at);
      for (const call of new Set([...m.body.matchAll(/\b([a-zA-Z_$][\w$]*)\s*\(/g)].map(x => x[1]))) {
        if (/^(if|for|while|switch|return|function|Math|requestAnimationFrame|setState|useState|forEach|map|filter)$/.test(call)) continue;
        const b = bodyOf(c, call); if (b && b.body.length < 8000) scan(b.body, b.at, call + '()');
      }
    }
  }

  // 4. keyboard: no way to select without a pointer (per package)
  const pkg = pkgCode.get(f.root) ?? c;
  const shiftArrows = /shiftKey[\s\S]{0,300}?Arrow|Arrow\w*['"][\s\S]{0,300}?shiftKey|['"]shift\+(up|down|left|right|arrow)/i.test(pkg);
  const selectAll = /(\.key\s*={2,3}\s*['"][aA]['"]|keyCode\s*={2,3}\s*65|\.code\s*={2,3}\s*['"]KeyA['"])[\s\S]{0,200}?(metaKey|ctrlKey)|(metaKey|ctrlKey)[\s\S]{0,200}?(\.key\s*={2,3}\s*['"][aA]['"]|keyCode\s*={2,3}\s*65|\.code\s*={2,3}\s*['"]KeyA['"])|['"](mod|meta|ctrl|cmd|\$mod|command)\+a['"]|selectAll\s*\(/i.test(pkg);
  if (!kbSeen.has(f.root)) {
    kbSeen.add(f.root);
    if (!shiftArrows && !selectAll) add('keyboard', f, anchor, true, 'drag-select with no keyboard selection', 'selection only works with a pointer: no Shift+arrow ranges and no Cmd/Ctrl+A anywhere in this package. Give the view one tab stop (roving tabindex), arrows that move focus (up and down by row in a grid), Shift+arrows that extend from the anchor, Space to toggle, Cmd/Ctrl+A for all (preventDefault so the page text isn\'t selected) and Escape to clear, with aria-multiselectable and aria-selected.');
    else if (!shiftArrows) add('keyboard', f, anchor, false, 'Cmd/Ctrl+A but no Shift+arrows', 'there is a select-all key but no way to select a range from the keyboard: Shift+arrows (and Shift+Home/End) should extend the selection from the anchor, in reading order.');
    else if (!selectAll) add('keyboard', f, anchor, false, 'Shift+arrows but no Cmd/Ctrl+A', 'no select-all key: Cmd+A (Ctrl+A off a Mac) inside the view should select every item, not the page\'s text.');
  }

  // 5. modifiers: every drag replaces the selection
  if (lib === 'selecto' && !/toggleContinueSelect|continueSelect/.test(c)) add('modifiers', f, firstAt(f, /<Selecto\b|new\s+Selecto/), false, 'Selecto with no toggleContinueSelect', 'every drag starts a new selection: Shift can\'t add a second region and Cmd/Ctrl can\'t flip one. Set toggleContinueSelect={[["shift"], [mac ? "meta" : "ctrl"]]} and keep the earlier selection on those keys.');
  else if (!lib && !/shiftKey|metaKey|ctrlKey|getModifierState|isMultiSelect|multiSelect|modifier|is(Shift|Control|Meta|Alt)Down|isToggleEvent/i.test(c)) add('modifiers', f, anchor, true, 'drag-select with no modifiers', 'the box always replaces the selection: Shift can\'t add a second region and Cmd/Ctrl can\'t flip one, which is how every desktop file manager and design tool works. Keep the selection from when the drag began and combine it per frame: Shift = union, Cmd (Ctrl off a Mac) = symmetric difference, nothing = replace. Read the keys on every move and on keydown/keyup, so pressing one mid-drag answers at once.');
  if (!lib && /shiftKey|metaKey|ctrlKey|altKey/.test(moveText) === false && /shiftKey|metaKey|ctrlKey/.test(c) && !/keydown|keyup|onKeyDown|onKeyUp/.test(c) && moves.length)
    add('modifiers', f, anchor, false, 'modifiers read only at pointerdown', 'the modifier keys are read when the drag starts and never again: pressing or letting go of Shift or Alt mid-drag does nothing until the next drag. Read them on every move and on keydown/keyup while the drag is live.');

  // 6. live-deselect: items join the selection but never leave it while the box shrinks
  if (!lib) for (const m of moves) {
    const adds = /\b\w*(sel|selected|selection|picked|chosen)\w*\.(add|push)\(|classList\.add\(\s*['"][^'"]*(selected|active|picked)[^'"]*['"]|\bset\w*Selected\w*\(\s*\(?\s*\w+\s*\)?\s*=>\s*\[\s*\.\.\.\w+/i.exec(m.body);
    if (!adds) continue;
    const removes = /\.(delete|splice|remove|toggle)\(|classList\.remove|classList\.toggle|\bfilter\(|new\s+Set\(|=\s*\[\s*\]|\.clear\(\)|toggleAttribute|setAttribute\(\s*['"]aria-selected/i.test(m.body);
    if (!removes) add('live-deselect', f, m.def ?? m.at, /classList\.add\(\s*['"][^'"]*(selected|active|picked)/i.test(m.body), clip(adds[0]), 'the move handler only ever adds to the selection: drag past an item and back and it stays selected, so the only way to undo an overshoot is to start again. Recompute the selection every frame from the selection at drag start and what the box covers now.');
  }

  // 7. threshold: a box on every click
  if (!lib && moves.length && !/Math\.hypot|Math\.sqrt|\*\*\s*2|(\w+)\s*\*\s*\1\b|Math\.abs\([^)]*\)\s*[<>]=?\s*\d|[<>]=?\s*(THRESHOLD|threshold|DRAG_?\w*|dragThreshold|MIN_\w+|minDistance|distance)|distance\s*[<>]|tolerance/i.test(c))
    add('threshold', f, anchor, false, 'no movement threshold', 'the box starts on pointerdown: a plain click on empty space draws a zero-size box (and can flash it, clear the selection twice, or swallow the click). Start the marquee only after the pointer moves 4 px from where it went down, measured from that first point.');

  // 8. text-selection: the page's text highlights while the box is drawn
  const sty = pkgStyle.get(f.root) ?? '';
  if (!lib && !/preventDefault\(\)/.test(c) && !/user-?select|userSelect|select-none|selectstart|getSelection\(\)\.removeAllRanges/i.test(c) && !/(drag|select|marquee|lasso)[\w-]*[^{]*\{[^}]*user-select\s*:\s*none/i.test(sty))
    add('text-selection', f, anchor, false, 'no user-select: none while dragging', 'nothing stops the browser\'s own text selection: dragging the box across file names highlights them in blue as well. Add user-select: none to the view while the drag is live (a class on pointerdown) and preventDefault() on the pointerdown that starts it.');

  // 9. pointer-capture: the drag dies when the pointer leaves the element
  if (!lib) {
    const elementMoves = moves.filter(m => m.kind.startsWith('listener:') && !/^(window|document|globalThis|self|document\.body|document\.documentElement|doc|win|ownerDocument)\.?$/.test(m.kind.slice(9)) && m.kind !== 'listener:');
    const propMoves = moves.filter(m => m.kind === 'prop');
    const global = /(window|document|globalThis|ownerDocument)\s*\.\s*addEventListener\(\s*['"](pointermove|mousemove|pointerup|mouseup)/.test(c);
    if (!/setPointerCapture/.test(c) && !global && (elementMoves.length || propMoves.length))
      add('pointer-capture', f, (elementMoves[0] ?? propMoves[0]).at, !!elementMoves.length, clip(c.slice((elementMoves[0] ?? propMoves[0]).at, (elementMoves[0] ?? propMoves[0]).at + 70)), 'the move and up listeners are on the element, with no pointer capture: drag out of it (toward the edge, where autoscroll lives) and the box freezes, and letting go outside leaves the drag stuck on. Call setPointerCapture(e.pointerId) on pointerdown, or listen on window while the drag is live.');
  }

  // 10. scroll-coords: a box in client coordinates detaches from scrolled content
  if (!lib && /client[XY]/.test(c) && !/scroll(Top|Left|X|Y)\b|page[XY]Offset|page[XY]\b/.test(c))
    add('scroll-coords', f, firstAt(f, /client[XY]/), SCROLL_WRITE.test(c), 'clientX/clientY with no scroll offset', 'the box and the hit test use client coordinates only: as soon as the content scrolls (autoscroll, a wheel mid-drag) the start corner slides away from the item it was on and the wrong items get selected. Keep the start point in content coordinates (client − the view\'s origin + scrollTop/scrollLeft) and draw the box inside the scrolled content.');
}

// ---------- report ----------
const sure = found.filter(x => x.sure).length, unsure = found.filter(x => !x.sure).length;
const libs = [...new Set(marquees.map(f => f.lib).filter(Boolean))];
if (opt.json) {
  console.log(JSON.stringify({ files: files.length, marquees: marquees.length, libraries: libs, findings: found }, null, 2));
} else {
  console.log(`Scanned ${files.length} files, ${marquees.length} with drag selection.${libs.length ? `  libraries: ${libs.join(', ')}` : ''}${marquees.some(f => f.runtime) ? ' · marquee-select runtime in use' : ''}\n`);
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
  if (!marquees.length) console.log('No marquee or drag-to-select code found.');
  console.log(`${sure} problem${sure === 1 ? '' : 's'} (✗)${unsure ? `, ${unsure} to check by eye (?)` : ''}.`);
  console.log('Heuristic: read each one in context before changing it.');
}
if (opt.check && sure) process.exit(1);
