#!/usr/bin/env node
// check-chart-motion.mjs — find the charts that redraw instead of moving: chart libraries with their
// animation switched off, charts rebuilt from nothing or remounted on every range switch, d3 paths
// tweened between strings with different point counts, tooltips that need a pixel-perfect hit or
// follow the raw pointer, axes whose ticks snap while the data glides (or land on odd values), live
// charts that re-render one step to the left on every tick, chart numbers in proportional figures,
// and chart motion with no reduced-motion path.
//
// Zero dependencies. Heuristic, not a parser: treat the output as a first pass that a human
// (or Claude) confirms in context.
//
//   node check-chart-motion.mjs [dirs…] [--only rule,rule] [--json] [--check] [--all]
//
// --only    run some rules: no-transition, redraw, path-morph, tooltip, axis, stream, numbers,
//           reduced-motion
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
const RULES = ['no-transition', 'redraw', 'path-morph', 'tooltip', 'axis', 'stream', 'numbers', 'reduced-motion'];
const on = r => !opt.only || opt.only.has(r);

// ---------- file walk ----------
const SKIP_DIRS = new Set(['node_modules', '.git', 'dist', 'build', '.next', 'out', 'coverage', 'vendor', '.svelte-kit',
  '.nuxt', '.turbo', '.cache', '.output', '.vercel', '__snapshots__', '__tests__', '__mocks__', 'storybook-static', 'fixtures', 'priv']);
const CODE = new Set(['.html', '.htm', '.jsx', '.tsx', '.js', '.ts', '.mjs', '.cjs', '.vue', '.svelte', '.astro']);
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
  if (base === 'package.json') { try { pkgs.push({ dir: path.dirname(path.resolve(p)), json: JSON.parse(fs.readFileSync(p, 'utf8')) }); } catch {} return; }
  if (!CODE.has(ext) && !STYLE.has(ext)) return;
  if (/\.min\.|\.d\.ts$|\.test\.|\.spec\.|\.stories\.|^chart-motion\.(js|css)$|^check-chart-motion\.mjs$/.test(base)) return;
  const src = fs.readFileSync(p, 'utf8');
  if (src.length > 600_000 || src.split('\n', 5).some(l => l.length > 3000)) return;   // bundles, minified
  files.push({ file: p, ext, src, style: STYLE.has(ext) });
}
opt.dirs.forEach(d => walk(d, true));

// ---------- helpers ----------
function lines(f) { if (!f.nl) { f.nl = [0]; for (let i = 0; i < f.src.length; i++) if (f.src.charCodeAt(i) === 10) f.nl.push(i + 1); } return f.nl; }
function lineAt(f, i) { const nl = lines(f); let lo = 0, hi = nl.length - 1; while (lo < hi) { const m = (lo + hi + 1) >> 1; nl[m] <= i ? lo = m : hi = m - 1; } return lo + 1; }
const clip = s => { s = s.replace(/\s+/g, ' ').trim(); return s.length > 72 ? s.slice(0, 69) + '…' : s; };
/* the text of the balanced (…), […] or {…} that opens at src[i] */
function balanced(src, i) {
  const open = src[i], close = { '(': ')', '[': ']', '{': '}' }[open]; let d = 0, q = null;
  for (let j = i; j < src.length && j < i + 20000; j++) {
    const c = src[j];
    if (q) { if (c === '\\') { j++; continue; } if (c === q) q = null; continue; }
    if (c === '"' || c === "'" || c === '`') { q = c; continue; }
    if (c === open) d++; else if (c === close && --d === 0) return src.slice(i, j + 1);
  }
  return src.slice(i, i + 2000);
}
const all = (re, s) => [...s.matchAll(new RegExp(re.source, re.flags.includes('g') ? re.flags : re.flags + 'g'))];
/* the statement (a d3 chain) around index i: back to the previous ; or blank line, forward to the next */
function statement(src, i) {
  let a = i; while (a > 0 && src[a - 1] !== ';' && !(src[a - 1] === '\n' && src[a - 2] === '\n') && i - a < 600) a--;
  let b = i; while (b < src.length && src[b] !== ';' && !(src[b] === '\n' && src[b + 1] === '\n') && b - i < 600) b++;
  return src.slice(a, b);
}

// ---------- what each file is ----------
const LIBS = [
  ['recharts', /from\s+['"]recharts['"]|require\(['"]recharts['"]\)/],
  ['chart.js', /from\s+['"](chart\.js(\/auto)?|react-chartjs-2|vue-chartjs)['"]|new\s+Chart(JS)?\s*\(/],
  ['d3', /from\s+['"]d3(-[a-z-]+)?['"]|require\(['"]d3['"]\)|\bd3\.(select|scale\w+|line|area)\b/],
  ['echarts', /from\s+['"](echarts(\/core)?|echarts-for-react|vue-echarts)['"]|echarts\.init\(/],
  ['nivo', /from\s+['"]@nivo\//],
  ['victory', /from\s+['"]victory(-native)?['"]/],
  ['visx', /from\s+['"]@visx\//],
  ['apexcharts', /from\s+['"](react-)?apexcharts['"]|new\s+ApexCharts\(/],
  ['highcharts', /from\s+['"]highcharts(-react-official)?['"]|Highcharts\.chart\(/],
  ['tremor', /from\s+['"]@tremor\/react['"]/],
  ['mui-x-charts', /from\s+['"]@mui\/x-charts/],
  ['uplot', /from\s+['"]uplot['"]|new\s+uPlot\(/],
  ['lightweight-charts', /from\s+['"]lightweight-charts['"]/],
  ['plotly', /from\s+['"](plotly\.js[\w-]*|react-plotly\.js)['"]/],
];
for (const f of files) f.libs = f.style ? [] : LIBS.filter(([, re]) => re.test(f.src)).map(([n]) => n);
/* shadcn's chart wrapper is Recharts underneath */
for (const f of files) if (!f.style && /<ChartContainer\b/.test(f.src) && !f.libs.includes('recharts')) f.libs.push('recharts');
const charts = files.filter(f => f.libs.length);
const libsUsed = [...new Set(charts.flatMap(f => f.libs))];

/* package roots: facts like "reduced motion is handled" are per package, so one good example in a
   monorepo doesn't excuse the rest */
const roots = pkgs.map(p => p.dir).sort((a, b) => b.length - a.length);
const rootOf = file => { const abs = path.resolve(file); return roots.find(r => abs.startsWith(r + path.sep)) ?? '.'; };
for (const f of files) f.root = rootOf(f.file);
const byRoot = new Map(); for (const f of files) { if (!byRoot.has(f.root)) byRoot.set(f.root, []); byRoot.get(f.root).push(f); }
const REDUCED_JS = /useReducedMotion|prefersReducedMotion|reducedMotion|matchMedia\(\s*['"`]\(prefers-reduced-motion|motion-safe:|motion-reduce:|MotionConfig[^>]*reducedMotion/;
const REDUCED_CSS = /prefers-reduced-motion/;
const TNUM = /tabular-nums|["']tnum["']|font-variant-numeric|fontVariantNumeric/;
const factIn = test => root => (byRoot.get(root) ?? []).some(test);
const reducedJs = factIn(f => !f.style && REDUCED_JS.test(f.src)), reducedCss = factIn(f => REDUCED_CSS.test(f.src));
const tabular = factIn(f => TNUM.test(f.src));

const found = [];
const add = (rule, f, idx, sure, snippet, msg) => on(rule) && found.push({ rule, file: f.file, line: idx < 0 ? 0 : lineAt(f, idx), sure, snippet: clip(snippet), msg });

// ---------- rules ----------
for (const f of charts) {
  const s = f.src, L = new Set(f.libs);

  // no-transition: the library's own motion switched off
  if (L.has('recharts')) for (const m of all(/<(Line|Area|Bar|Pie|Radar|RadialBar|Scatter|Funnel|Tooltip)\b[^>]*?\bisAnimationActive\s*=\s*\{\s*false\s*\}/, s)) {
    if (m[1] === 'Tooltip') add('tooltip', f, m.index, true, m[0], 'isAnimationActive={false} on the Tooltip: it jumps from point to point instead of gliding. Keep its animation (animationDuration about 120–160 ms) or use crosshair().');
    else add('no-transition', f, m.index, true, m[0], `isAnimationActive={false} on <${m[1]}>: every new range or dataset replaces the ${m[1].toLowerCase()} in one frame. Let it animate (animationDuration 480, animationEasing "ease-in-out"), or morph it with series().`);
  }
  if (L.has('chart.js') || L.has('echarts') || L.has('highcharts')) {
    for (const m of all(/\banimations?\s*:\s*false\b|\banimation\s*:\s*\{\s*duration\s*:\s*0\s*[,}]|\banimationDuration(Update)?\s*:\s*0\b/, s))
      add('no-transition', f, m.index, true, m[0], 'chart animation is off: a new range or dataset redraws in one frame and the reader loses the line. Animate updates (about 480 ms, ease-in-out) and keep only the resize instant.');
    for (const m of all(/\.update\(\s*['"]none['"]\s*\)/, s))
      add('no-transition', f, m.index, false, statement(s, m.index), "update('none') skips the transition: fine for a resize or an annotation, but a data change through it snaps. Use update() for data.");
  }
  if (L.has('apexcharts')) for (const m of all(/animations\s*:\s*\{[^}]*enabled\s*:\s*false/, s))
    add('no-transition', f, m.index, true, m[0], 'ApexCharts animations are off: updates snap. Keep dynamicAnimation on (speed about 480).');
  if (L.has('nivo')) for (const m of all(/\banimate\s*=\s*\{\s*false\s*\}/, s))
    add('no-transition', f, m.index, true, m[0], 'animate={false} on a nivo chart: data changes snap. Leave animate on with a gentle motionConfig.');
  if (L.has('mui-x-charts')) for (const m of all(/\bskipAnimation\b(?!\s*=\s*\{\s*(false|reduced\w*|prefers\w*)\s*\})/, s))
    add('no-transition', f, m.index, true, m[0], 'skipAnimation on a MUI X chart: updates snap. Skip it only under reduced motion.');
  if (L.has('tremor')) for (const m of all(/<(AreaChart|LineChart|BarChart|DonutChart|ScatterChart)\b[^>]*>/, s))
    if (!/showAnimation(?!\s*=\s*\{\s*false)/.test(m[0])) add('no-transition', f, m.index, false, m[0], 'Tremor charts animate only with showAnimation (off by default): range and data changes snap.');
  if (L.has('victory')) for (const m of all(/<VictoryChart\b[^>]*>/, s))
    if (!/\banimate\b/.test(m[0])) add('no-transition', f, m.index, false, m[0], 'VictoryChart without animate: data changes snap. animate={{ duration: 480, easing: "cubicInOut" }}.');

  // redraw: the chart is rebuilt from nothing, so nothing can move from where it was
  for (const m of all(/\.selectAll\(\s*['"`](\*|svg|g|path|\.[\w-]+)['"`]\s*\)\s*\.remove\(\)|\.html\(\s*['"`]{2}\s*\)|\.innerHTML\s*=\s*['"`]{2}|\.replaceChildren\(\s*\)/, s)) {
    if (!L.has('d3') && !/innerHTML|replaceChildren/.test(m[0])) continue;
    if (/return\s*\(\s*\)\s*=>\s*\{?\s*[\w.]*\s*$/.test(s.slice(Math.max(0, m.index - 80), m.index)) && /^[^;]*?\)?\s*;?\s*\}?\s*\}\s*,\s*\[\s*\]/.test(s.slice(m.index, m.index + 120))) continue;   // an unmount cleanup
    const sure = /\*|svg/.test(m[1] ?? '') || /innerHTML|html\(/.test(m[0]);
    add('redraw', f, m.index, sure, statement(s, m.index), 'the chart is cleared and drawn again on every update: lines, bars and ticks can\'t move from where they were, so every change is a cut. Keep the elements and update them (a d3 join with transitions, or series() / axis() / bars()).');
  }
  for (const m of all(/useEffect\(\s*\(\s*\)\s*=>\s*\{/, s)) {
    const body = balanced(s, s.indexOf('{', m.index)), after = s.slice(s.indexOf('{', m.index) + body.length, s.indexOf('{', m.index) + body.length + 300);
    const deps = after.match(/^\s*,\s*\[([^\]]*)\]/);
    if (!deps || !deps[1].trim()) continue;
    const mk = body.match(/new\s+(Chart(JS)?|ApexCharts|uPlot)\s*\(|echarts\.init\(|Highcharts\.chart\(|createChart\(/);
    if (mk) add('redraw', f, m.index, true, `useEffect(… ${mk[0]} …, [${deps[1].trim()}])`, `a new chart instance on every change of [${clip(deps[1])}]: the old one is destroyed and the new one draws in from nothing. Create it once (deps []) and update its data in a second effect.`);
  }
  for (const m of all(/<(\w*(Chart|Graph|Plot|Sparkline)\w*|ResponsiveContainer|ChartContainer|Line|Area|Bar)\b[^>]*\bkey\s*=\s*\{([^}]*)\}/, s))
    if (/range|period|time|days|interval|window|metric|data|filter|tab|series|view/i.test(m[3]))
      add('redraw', f, m.index, true, m[0], `key={${clip(m[3])}} remounts the chart whenever that changes: it draws in from empty instead of moving to the new data. Drop the key and let the chart update.`);

  // path-morph: d strings tweened number by number
  if (L.has('d3')) for (const m of all(/\.transition\([^)]*\)[\s\S]{0,200}?\.attr\(\s*['"]d['"]/, s)) {
    if (/attrTween|interpolatePath|d3-interpolate-path|interpolateString|resample/.test(f.src)) continue;
    add('path-morph', f, m.index, false, statement(s, m.index), 'a transition on the path\'s d: d3 interpolates the numbers in the two strings, so when the point count changes (7 → 30 days) the line scrambles on the way. Draw both through the same timestamps or resample them (interpolatePath, series()).');
  }
  for (const m of all(/<motion\.path\b[^>]*\banimate\s*=\s*\{\{[^}]*\bd\s*:/, s))
    add('path-morph', f, m.index, false, m[0], 'motion.path animating d: Framer interpolates the strings by position, so paths with different points distort or snap. Give both the same commands (interpolatePath) first.');

  // tooltip
  if (L.has('chart.js')) {
    const isLine = /type\s*:\s*['"](line|area)['"]|<Line\b|\bLineController\b/.test(s);
    for (const m of all(/\bintersect\s*:\s*true\b/, s)) add('tooltip', f, m.index, false, statement(s, m.index), 'intersect: true: the tooltip only answers when the pointer is exactly on a point. Use interaction { mode: "index", intersect: false } so it snaps to the nearest x.');
    if (isLine && !/intersect\s*:/.test(s)) { const m = s.match(/new\s+Chart(JS)?\s*\(|<Line\b/); if (m) add('tooltip', f, m.index, false, m[0], 'a Chart.js line chart with the default intersect: true: the tooltip needs a pixel-perfect hit on a point. Set interaction { mode: "index", intersect: false }.'); }
  }
  if (L.has('echarts') && /type\s*:\s*['"]line['"]/.test(s)) for (const m of all(/trigger\s*:\s*['"]item['"]/, s))
    add('tooltip', f, m.index, false, m[0], "trigger: 'item' on a line chart: the tooltip needs a hit on a symbol. Use trigger: 'axis' with axisPointer.");
  for (const m of all(/(?:\.style\.(?:left|top|transform)\s*=|\.style\(\s*['"](?:left|top|transform)['"]\s*,|\b(?:left|top)\s*:)\s*[^;\n]{0,80}?\b(?:e|ev|evt|event|pointer|mouse)\.(?:clientX|pageX|offsetX|x|layerX)\b/, s)) {
    if (/bisect|nearest|closest|findIndex|minIndex|leastIndex|Voronoi|delaunay|Math\.round\(\s*\w+\.invert/i.test(s)) continue;
    add('tooltip', f, m.index, false, m[0], 'the tooltip follows the raw pointer: it never settles on a value and jitters with the hand. Snap to the nearest point (bisect on x), then glide 120–160 ms.');
  }

  // axis
  if (L.has('d3')) {
    const animated = /\.transition\(/.test(s);
    for (const m of all(/\.call\(\s*(?:d3\.)?axis(Left|Right|Bottom|Top)\b|\.call\(\s*(\w*[aA]xis\w*)\s*[,)]/, s)) {
      const st = statement(s, m.index), before = st.slice(0, st.indexOf(m[0]) >= 0 ? st.indexOf(m[0]) : st.length);
      if (/\.transition\(/.test(before)) continue;
      add('axis', f, m.index, animated, st, animated ? 'the data animates but this axis is called without a transition: its ticks snap to the new scale while the line is still on the old one. Call it on a transition with the data\'s duration and easing.' : 'the axis is re-called without a transition: on every update the ticks jump. Put it on a transition (480 ms, same easing as the data) or use axis().');
    }
    for (const m of all(/\.domain\(\s*(?:d3\.extent\(|\[\s*0\s*,\s*d3\.max\(|\[\s*d3\.min\()/, s)) {
      const st = statement(s, m.index);
      if (/\.nice\(/.test(st) || /scale(Time|Utc|Band|Point|Ordinal)\b/.test(st)) continue;   // time and band domains are meant to be exact
      add('axis', f, m.index, false, st, 'a domain from the data\'s extent without .nice(): the top tick lands on an odd value and the axis rescales on every small change. Use .nice() (or domain() here, which also holds the domain while the data still fits).');
    }
  }
  if (L.has('recharts') && /useState[^;\n]*\b(range|period|timeRange|timeframe|interval|days)\b|\b(range|period|timeRange|timeframe)\b\s*[,\]]\s*=\s*useState|set(Range|Period|TimeRange|Timeframe)\b/.test(s))
    for (const m of all(/<YAxis\b(?![^>]*\bdomain\s*=)[^>]*>/, s))
      add('axis', f, m.index, false, m[0], 'the y axis fits each range separately and Recharts redraws its ticks without a transition: switching ranges makes the labels jump. Give it a nice domain that holds across ranges (domain([0, niceMax])), or animate ticks with axis().');

  // stream: live data re-rendered one step left per tick
  for (const m of all(/setInterval\(|setTimeout\(\s*function\s+\w*tick|\.on\(\s*['"]message['"]|onmessage\s*=|new\s+(WebSocket|EventSource)\(/, s)) {
    const win = s.slice(m.index, m.index + 900);
    if (!/\.shift\(\)|\.slice\(\s*1\s*\)|\.slice\(\s*-\s*\w+\s*\)|\.splice\(\s*0\s*,\s*1\s*\)/.test(win)) continue;
    if (/translate|stream\(|scroll|transform/.test(s)) continue;
    add('stream', f, m.index, false, statement(s, m.index), 'live data shifts the window and re-renders: the whole line jumps one step left on every tick (or the library tweens each point vertically). Slide the line at constant speed and append off the edge (stream()).');
  }
}

// numbers and reduced motion, once per package that has charts
for (const [root, list] of byRoot) {
  const ch = list.filter(f => f.libs?.length); if (!ch.length) continue;
  const first = ch[0];
  const pkgName = pkgs.find(p => p.dir === root)?.json.name ?? path.basename(path.resolve(root));
  if (!tabular(root)) add('numbers', first, -1, false, `package ${pkgName}`, 'no tabular figures anywhere in this package: axis labels, tooltip values and rolling totals change width as they change, so they shimmy sideways. font-variant-numeric: tabular-nums on charts and their numbers.');
  const jsMotion = ch.find(f => /\.transition\(|\.animate\(|<motion\.|useSpring|animationDuration|isAnimationActive(?!\s*=\s*\{\s*false)/.test(f.src) || f.libs.some(l => ['recharts', 'chart.js', 'echarts', 'apexcharts', 'highcharts', 'nivo', 'mui-x-charts'].includes(l)));
  if (!jsMotion) continue;
  if (!reducedJs(root)) {
    const cssOnly = reducedCss(root);
    add('reduced-motion', jsMotion, -1, !cssOnly, `package ${pkgName}`, cssOnly
      ? 'prefers-reduced-motion is handled in CSS only, but this chart animates from JS (the library, d3 transitions or the Web Animations API), which a media query doesn\'t stop. Check matchMedia and pass duration 0 / isAnimationActive={false} under reduce.'
      : 'charts animate here and nothing checks prefers-reduced-motion: morphs, rescales and scrolling run for everyone. Under reduce, change states at once (duration 0) and keep the crosshair\'s values.');
  }
}

// ---------- report ----------
const sure = found.filter(x => x.sure).length, unsure = found.filter(x => !x.sure).length;
const anyReduced = [...byRoot.keys()].some(r => reducedJs(r)), anyTab = [...byRoot.keys()].some(r => tabular(r));
if (opt.json) {
  console.log(JSON.stringify({ files: files.length, charts: charts.length, libraries: libsUsed, reducedMotionJs: anyReduced, tabularNums: anyTab, findings: found }, null, 2));
} else {
  console.log(`Scanned ${files.length} files, ${charts.length} with charts.  Libraries: ${libsUsed.join(', ') || 'none'} · reduced motion checked in JS: ${anyReduced ? 'yes' : 'no'} · tabular figures: ${anyTab ? 'yes' : 'no'}\n`);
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
