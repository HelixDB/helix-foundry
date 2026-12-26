#!/usr/bin/env node
// check-perceived-speed.mjs — find what makes a product feel slow even when it isn't: images with no
// reserved box, spinners that flash on every fetch, skeletons shaped unlike the content, loading
// states that blank the page, async buttons with no pending state, fonts with no font-display, and
// banners that arrive late and push the page down. Optionally measures a real page: loads a URL in
// headless Chrome over the DevTools protocol and reports CLS, LCP and the elements that moved.
//
// Zero dependencies. The code scan is a heuristic, not a parser: treat it as a first pass that a
// human (or Claude) confirms in context. The URL measurement is real.
//
//   node check-perceived-speed.mjs [dirs…] [--only rule,rule] [--json] [--check]
//   node check-perceived-speed.mjs --url <url> [--mobile] [--throttle] [--wait ms] [--scroll] [--json] [--check]
//
// --only      run some rules: image-size, instant-spinner, skeleton-shape, blank-loading,
//             pending-button, font-display, late-banner
// --url       measure a page (http(s):// or a file path); repeat --url to measure several
// --mobile    390×844 phone viewport (default 1366×900 desktop)
// --throttle  slow 4G and 4× CPU, like Lighthouse's mobile run
// --wait      ms to keep watching after load (default 4000)
// --scroll    scroll to the bottom and back while watching (late, lazy content)
// --json      machine-readable output
// --check     exit 1 when there are ✗ findings, or CLS > 0.1 / LCP > 2.5 s (for CI / pre-commit)

import fs from 'node:fs';
import path from 'node:path';
import os from 'node:os';
import { spawn } from 'node:child_process';
import { pathToFileURL } from 'node:url';

// ---------- args ----------
const argv = process.argv.slice(2);
const opt = { dirs: [], only: null, json: false, check: false, urls: [], mobile: false, throttle: false, wait: 4000, scroll: false };
for (let i = 0; i < argv.length; i++) {
  const a = argv[i];
  if (a === '--only') opt.only = new Set(argv[++i].split(',').map(s => s.trim()));
  else if (a === '--json') opt.json = true;
  else if (a === '--check') opt.check = true;
  else if (a === '--url') opt.urls.push(argv[++i]);
  else if (a === '--mobile') opt.mobile = true;
  else if (a === '--throttle') opt.throttle = true;
  else if (a === '--scroll') opt.scroll = true;
  else if (a === '--wait') opt.wait = +argv[++i];
  else opt.dirs.push(a);
}
if (opt.urls.length) { await measureAll(); process.exit(process.exitCode ?? 0); }
if (!opt.dirs.length) opt.dirs.push('.');
const RULES = ['image-size', 'instant-spinner', 'skeleton-shape', 'blank-loading', 'pending-button', 'font-display', 'late-banner'];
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
    if (/\.min\.|\.d\.ts$|\.test\.|\.spec\.|\.stories\./.test(base) || /^(perceived-speed\.js|check-perceived-speed\.mjs)$/.test(base)) return;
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
    if (c === '/' && src[k + 1] === '/' && src[k - 1] !== ':') { k = src.indexOf('\n', k); if (k < 0) break; continue; }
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
/* a JSX/HTML opening tag with attributes (strings and one level of nested braces) */
const TAG = /<([A-Za-z][\w.:-]*)((?:[^<>"'{}]|"[^"]*"|'[^']*'|\{(?:[^{}]|\{(?:[^{}]|\{[^{}]*\})*\})*\})*?)(\/?)>/g;
const classesOf = attrs => [...attrs.matchAll(/\bclass(?:Name)?\s*=\s*(?:"([^"]*)"|'([^']*)'|\{([^{}]*(?:\{[^{}]*\}[^{}]*)*)\})/g)]
  .map(c => c[1] ?? c[2] ?? (c[3] || '').replace(/[^\w\s:\[\]\/.%-]/g, ' ')).join(' ').split(/\s+/).filter(Boolean);
/* the JSX a component or branch returns: `return (…)`, `=> (…)` or `return <…;` after index i */
function returned(src, i, span = 4000) {
  const s = src.slice(i, i + span), m = s.match(/(?:\breturn|=>)\s*(\(|<)/);
  if (!m) return null;
  const at = i + m.index + m[0].length - 1;
  return src[at] === '(' ? balanced(src, at) : src.slice(at, src.indexOf(';', at) > 0 ? src.indexOf(';', at) : at + 400);
}

/* the component's main return after i: skips early returns guarded by an if (errors, empty states) */
function mainReturn(src, i) {
  const re = /\breturn\s*(\(|<)/g; re.lastIndex = i;
  for (let n = 0, m; n < 8 && (m = re.exec(src)) && m.index - i < 8000; n++) {
    const at = m.index + m[0].length - 1, jsx = src[at] === '(' ? balanced(src, at) : src.slice(at, src.indexOf(';', at) > 0 ? src.indexOf(';', at) : at + 400);
    if (!/\bif\s*\((?:[^()]|\([^()]*\))*\)\s*\{?\s*$/.test(src.slice(Math.max(0, m.index - 300), m.index))) return jsx;
    re.lastIndex = at + jsx.length;
  }
  return null;
}

// ---------- project facts ----------
const LOADING = /\b(?:is|show)?(?:Loading|Fetching|Pending|Submitting|Saving|Sending|Busy)\w*\b|\b(?:loading|fetching|pending|submitting|saving|sending|busy)\b|status\s*===?\s*["'](?:loading|pending)["']|state\s*===?\s*["'](?:loading|submitting)["']/;
const SPINNER = /^(?:Spinner|\w*Spinner|Loader\w*|\w+Loader|Loading(?:Indicator|Icon|Spinner|Dots)?|CircularProgress|ActivityIndicator|Spin|Oval|TailSpin|ThreeDots|Puff|Rings)$/;
const SPIN_CLASS = /\b(animate-spin|spinner|loader|loading-spinner|spin)\b/;
const SKELETON = /Skeleton|skeleton|animate-pulse|shimmer|placeholder-glow|placeholder-wave/;
const DELAY = /delayedSpinner|useSpinDelay|spin-delay|useDelayed\w*|delayMs|showAfter|minDuration|useDeferredValue|animation-delay|\bdelay\s*[=:]\s*\{?\s*\d{3}/;
const PAGEISH = /(^|[\\/])(pages|app|routes|views|screens)[\\/]|(Page|Screen|View|Route|Layout)\.(jsx|tsx|vue|svelte|astro)$|\+page\.svelte$/;
const NEGATED = /!\s*\(?[\w.]+|[\w.]+\s*!==?\s*["'][^"']*["']/g;          // "not loading" is not a loading state
const POSITIONED = /\b(fixed|sticky|absolute)\b|position\s*:\s*["']?(fixed|sticky|absolute)/;

// components: name → returned JSX (to compare a <PostSkeleton/> with the <Post/> it stands in for)
const comps = new Map();
for (const f of files) if (!f.style) for (const m of f.src.matchAll(/(?:function\s+([A-Z]\w*)\s*\(|(?:const|let)\s+([A-Z]\w*)\s*(?::[^=]+)?=\s*(?:React\.)?(?:memo\(|forwardRef\()?\s*(?:\([^)]*\)|\w+)\s*=>)/g)) {
  const jsx = returned(f.src, m.index + m[0].length);
  if (jsx) { const name = m[1] ?? m[2]; comps.set(name, { jsx, file: f }); comps.set(f.file + '#' + name, { jsx, file: f }); }
}
const comp = (f, name) => name && (comps.get(f.file + '#' + name) ?? comps.get(name));
// classes with a reserved box (aspect-ratio or a fixed height) and classes that are positioned
const sizedClasses = new Set(), positionedClasses = new Set();
for (const f of files) for (const [sel, body] of rules(styleText(f))) {
  const names = [...sel.matchAll(/\.([\w-]+)/g)].map(m => m[1]);
  if (!f.style) names.forEach(n => (f.pos ??= new Map()).set(n, (f.pos.get(n) || false) || /position\s*:\s*(fixed|sticky|absolute)/.test(body)));
  if (!f.style) names.forEach(n => (f.local ??= new Map()).set(n, (f.local.get(n) || false) || /aspect-ratio\s*:|(^|;)\s*(height|block-size)\s*:\s*(?!auto|fit|max|min)[\d.]/.test(body)));
  if (/aspect-ratio\s*:|(^|;)\s*(height|block-size)\s*:\s*(?!auto|fit|max|min)[\d.]/.test(body)) names.forEach(n => sizedClasses.add(n));
  if (/position\s*:\s*(fixed|sticky|absolute)/.test(body)) names.forEach(n => positionedClasses.add(n));
}
const hasDelayedSpinner = files.some(f => DELAY.test(f.src) && /Spinner|Loader|spinner|loader|spin/.test(f.src));

// ---------- findings ----------
const found = [];
const add = (rule, f, idx, sure, snippet, msg) => found.push({ rule, file: f.file, line: lineAt(f.src, idx), sure, snippet: clip(snippet), msg });
let images = 0, sizedImages = 0, fontFaces = 0, fontFacesWithDisplay = 0;

for (const f of files) {
  const { src } = f;
  const css = styleText(f);

  // 1. images and embeds with no reserved box
  const jsxOk = !/\.(ts|mts|cts)$/.test(f.file);
  if (on('image-size') && !f.style && jsxOk && !/[\\/]e?mails?[\\/]/.test(f.file)) for (const m of src.matchAll(TAG)) {
    const [whole, tag, attrs] = m;
    if (!attrs.trim()) continue;
    if (!/^(img|Image|video|iframe|NextImage|Img)$/.test(tag)) continue;
    if (/\{\s*\.\.\./.test(attrs) || /\bhidden\b|display\s*:\s*["']?none|aria-hidden/.test(attrs) && /\b(width|height)\s*=\s*["']?\{?1\b/.test(attrs)) continue;
    if (tag === 'img' || tag === 'Image' || tag === 'NextImage' || tag === 'Img') images++;
    const cls = classesOf(attrs);
    const ok = (/\bwidth\s*=/.test(attrs) && /\bheight\s*=/.test(attrs)) || /\bfill\b(?!\s*=\s*\{?\s*false)|\blayout\s*=\s*["'](fill|responsive)/.test(attrs) ||
      /aspect-?ratio|aspectRatio|\bheight\s*:\s*["']?\d/i.test(attrs) || cls.some(c => /^(aspect-|size-|h-(?!auto|full|fit|screen|min|max))|^(w|h)-\[/.test(c.replace(/^\w+:/, '')) || (f.local?.has(c) ? f.local.get(c) : sizedClasses.has(c)));
    if (ok) { if (tag !== 'video' && tag !== 'iframe') sizedImages++; continue; }
    if (tag === 'video' && !/\bsrc\s*=|<source/.test(src.slice(m.index, m.index + 400))) continue;
    const one = /\b(width|height)\s*=/.exec(attrs)?.[1];
    add('image-size', f, m.index, true, whole, `${tag === 'img' || /Image|Img/.test(tag) ? 'image' : tag} with ${one ? `only a ${one}` : 'no width/height or aspect-ratio'}: the browser can't reserve its box before it loads, so everything below jumps (CLS). Add width and height (the intrinsic size; CSS keeps it responsive with height: auto) or aspect-ratio on it or its frame.`);
  }

  // 2. spinners shown the moment a request starts
  if (on('instant-spinner') && !f.style && jsxOk && !/button/i.test(path.basename(f.file))) {   // button components own their spinner
    const fileDelays = DELAY.test(src);
    for (const m of src.matchAll(TAG)) {
      const [whole, tag, attrs] = m;
      const spin = (SPINNER.test(tag) && !/Skeleton|Shimmer|Placeholder/.test(tag)) || (/^(div|span|svg|i)$/.test(tag) && classesOf(attrs).some(c => SPIN_CLASS.test(c)));
      if (!spin || fileDelays || /\bdelay\s*=|\bshowAfter\s*=/.test(attrs) || (SPINNER.test(tag) && comp(f, tag) && DELAY.test(comp(f, tag).jsx + comp(f, tag).file.src))) continue;
      const near = src.slice(Math.max(0, m.index - 500), m.index), open = Math.max(near.lastIndexOf('<button'), near.lastIndexOf('<Button'));
      if (open >= 0 && open > Math.max(near.lastIndexOf('</button>'), near.lastIndexOf('</Button>'))) continue;   // a button's own loading state: not this rule
      const back = src.slice(Math.max(0, m.index - 220), m.index);
      const cond = back.match(/(?:if\s*\(\s*([^()]*(?:\([^()]*\)[^()]*)*)\)\s*(?:\{\s*)?return\s*\(?\s*(?:<[^<>]*>\s*)*|\{\s*([^{}]*?)\s*(?:&&|\?)\s*\(?\s*(?:<[^<>]*>\s*)*|fallback\s*=\s*\{\s*(?:<[^<>]*>\s*)*|v-if\s*=\s*"([^"]*)"[^<>]*>\s*(?:<[^<>]*>\s*)*|\{#if\s+([^}]*)\}\s*(?:<[^<>]*>\s*)*)$/);
      const own = attrs.match(/\bv-(?:if|show)\s*=\s*"([^"]*)"/);                          // Vue: <Spinner v-if="loading" />
      if (!cond && !own) continue;
      const expr = own?.[1] ?? cond[1] ?? cond[2] ?? cond[3] ?? cond[4] ?? '';
      const suspense = !own && /fallback\s*=/.test(cond[0]);
      if (!suspense && !LOADING.test(expr)) continue;
      add('instant-spinner', f, m.index, true, suspense ? `fallback={${whole}}` : `${expr.trim()} → ${whole}`, `the spinner appears the instant the ${suspense ? 'component suspends' : 'request starts'}, so a 150 ms response flashes it for a few frames. Show it only after 300 ms and keep it at least 500 ms (delayedSpinner(), or spin-delay's useSpinDelay(loading, { delay: 300, minDuration: 500 })); for content with a known layout use a skeleton or keep the old content instead.`);
    }
  }

  // 3. skeletons shaped unlike the content they stand in for
  if (on('skeleton-shape') && !f.style) {
    const pairs = [];
    for (const m of src.matchAll(/if\s*\(\s*([^()]*(?:\([^()]*\)[^()]*)*)\)\s*\{?\s*return\s*(\(|<)/g)) {
      if (!LOADING.test(m[1])) continue;
      const at = m.index + m[0].length - 1;
      const sk = src[at] === '(' ? balanced(src, at) : src.slice(at, src.indexOf(';', at));
      const content = mainReturn(src, at + sk.length + 1);
      if (content) pairs.push([m.index, sk, content]);
    }
    for (const m of src.matchAll(/\{\s*([^{}?]{1,80}?)\s*\?\s*(\(|<)/g)) {
      if (!LOADING.test(m[1])) continue;
      const at = m.index + m[0].length - 1;
      const sk = src[at] === '(' ? balanced(src, at) : (src.slice(at).match(/^<[\s\S]*?(\/>|<\/\w+>)/) || [''])[0];
      const rest = src.slice(at + sk.length + (src[at] === '(' ? 2 : 0)).match(/^\s*:\s*(\(|<)/);
      if (!rest) continue;
      const at2 = at + sk.length + (src[at] === '(' ? 2 : 0) + rest[0].length - 1;
      const content = src[at2] === '(' ? balanced(src, at2) : (src.slice(at2).match(/^<[\s\S]*?(\/>|<\/\w+>)/) || [''])[0];
      pairs.push([m.index, sk, content]);
    }
    for (const [i, sk0, content0] of pairs) {
      const expand = jsx => { const m = jsx.trim().match(/^<([A-Z]\w*)[^>]*\/>\s*$/); return m && comp(f, m[1]) ? comp(f, m[1]).jsx : jsx; };
      const sk = expand(sk0), content = expand(content0);
      if (!SKELETON.test(sk) || SKELETON.test(content)) continue;
      const shape = jsx => {
        const tags = [...jsx.matchAll(TAG)];
        return {
          list: /\.map\(|Array\.from|Array\(\d|\[\.\.\.Array|v-for|\{#each/.test(jsx),
          media: tags.some(t => /^(img|Image|Avatar\w*|video|picture|NextImage)$/.test(t[1]) || classesOf(t[2]).some(c => /rounded-full|avatar|circle|aspect-/.test(c))),
          leaves: tags.filter(t => t[3] === '/' || /^(h[1-6]|p|span|img|Image|Avatar|button|Button|a|li|time|small|strong|label|Skeleton\w*)$/.test(t[1])).length,
          root: classesOf(tags[0]?.[2] ?? '').filter(c => /^(\w+:)?(p[xytrbl]?|m[xytrbl]?|gap|space-[xy]|grid|grid-cols|flex|flex-(row|col)|w|h|min-h|max-w|border)(-|$)/.test(c)).sort(),
        };
      };
      const a = shape(sk), b = shape(content), why = [];
      if (b.list && !a.list) why.push('the content is a list, the skeleton is one block');
      if (b.media && !a.media) why.push('the content has an image or avatar, the skeleton has no box for it');
      const missing = b.root.filter(c => !a.root.includes(c)), extra = a.root.filter(c => !b.root.includes(c));
      if (missing.length || extra.length) why.push(`the outer box differs (${[...missing.map(c => '+' + c), ...extra.map(c => '−' + c)].slice(0, 5).join(' ')})`);
      if (!b.list && !a.list && b.leaves >= 3 && a.leaves && Math.abs(a.leaves - b.leaves) >= 3) why.push(`${a.leaves} skeleton parts for ${b.leaves} content parts`);
      if (!why.length) continue;
      add('skeleton-shape', f, i, why.length > 1, sk0.trim().split('\n')[0], `the skeleton is not the content's shape: ${why.join('; ')}. When the content lands, everything moves. Build the skeleton from the same layout (same container, same gaps, one bar per text line at its line height, the media box at its aspect-ratio, the same item count) so it resolves in place.`);
    }
  }

  // 4. loading states that blank the page
  if (on('blank-loading') && !f.style) {
    const page = PAGEISH.test(f.file);
    for (const m of src.matchAll(/if\s*\(\s*([^()]*(?:\([^()]*\)[^()]*)*)\)\s*\{?\s*return\s*(null|undefined|""|''|<>\s*<\/>|\(\s*<>\s*<\/>\s*\))/g)) {
      const loading = LOADING.test(m[1].replace(NEGATED, ''));
      if ((loading && page) || (loading && /\.(jsx|tsx|vue|svelte)$/.test(f.file) && /use[A-Z]\w*\(/.test(src) && !/^use/.test(path.basename(f.file)))) add('blank-loading', f, m.index, page, m[0], `while it loads this renders nothing, so the ${page ? 'page' : 'region'} goes blank and then pops in. Render the same layout as a skeleton, or keep the previous content until the new one is ready (swapWhenReady, startTransition, placeholderData: keepPreviousData).`);
      else if (!loading && (page && /^\s*!\s*(data|\w+Data|user|profile|item|post|page|result|response|res|project|account)\s*$/.test(m[1]))) add('blank-loading', f, m.index, false, m[0], `while it loads this renders nothing, so the page goes blank and then pops in. Render the same layout as a skeleton, or keep the previous content until the new one is ready (swapWhenReady, startTransition, placeholderData: keepPreviousData).`);
    }
    for (const m of src.matchAll(/if\s*\(\s*([^()]*(?:\([^()]*\)[^()]*)*)\)\s*\{?\s*return\s*\(?\s*<(\w+)([^>]*)>/g)) {
      if (!LOADING.test(m[1].replace(NEGATED, '')) || !/h-screen|min-h-screen|100vh|100dvh|fixed inset-0|FullPage|FullScreen|PageLoader|Overlay/.test(m[2] + m[3])) continue;
      add('blank-loading', f, m.index, true, m[0], 'the whole page is replaced by a full-screen loader on every load. Keep the frame (nav, headers, the layout) and load only the part that changes, with a skeleton in its shape.');
    }
    for (const m of src.matchAll(/<Suspense\b[^>]*fallback\s*=\s*\{\s*(null|undefined|<>\s*<\/>)\s*\}[^>]*>/g)) {
      const inner = src.slice(m.index + m[0].length, m.index + m[0].length + 300);
      add('blank-loading', f, m.index, /<(Outlet|Routes|Router|RouterProvider)\b/.test(inner), m[0], 'a null fallback blanks this part of the page while it loads. Give it a skeleton in the final layout, or navigate inside startTransition so React keeps the old page until the new one is ready.');
    }
    if (/^loading\.(t|j)sx?$/.test(path.basename(f.file))) {
      const jsx = returned(src, 0) ?? '';
      if (!SKELETON.test(jsx) && (/null/.test(src.match(/return\s+(null)/)?.[1] ?? '') || /Spinner|Loader|animate-spin|Loading\.\.\.|Loading…/.test(jsx)))
        add('blank-loading', f, 0, false, path.basename(f.file), 'this route loading UI is a spinner (or nothing): every navigation into the segment blanks it. Render the page\'s skeleton in its real layout here, or let the old page stay with startTransition.');
    }
    for (const m of src.matchAll(/\.(innerHTML|textContent)\s*=\s*(["'`])([^"'`]{0,80})\2/g)) {
      const around = src.slice(Math.max(0, m.index - 400), m.index + 600);
      if (!/fetch\(|await\b|\.then\(/.test(around) || !/^\s*$|spinner|loading|Loading/i.test(m[3]) || /\.(card|row|item|cell|btn|button|badge)\b/i.test(src.slice(Math.max(0, m.index - 40), m.index))) continue;
      add('blank-loading', f, m.index, /^\s*$/.test(m[3]) && /\b(main|app|root|page|content|view|outlet)\w*\s*\.\s*(innerHTML|textContent)/i.test(src.slice(Math.max(0, m.index - 30), m.index + 12)), m[0], 'the content is cleared before the new content arrives, so the region blanks for the whole request. Keep it on screen and replace it when the new one is ready (swapWhenReady).');
    }
  }

  // 5. async buttons that don't show they're pending
  if (on('pending-button') && !f.style && jsxOk) {
    const ASYNC = /\bawait\b|fetch\(|\.mutate(Async)?\(|axios|\b(api|http|client|request|ky|\$http|supabase)\w*\.(get|post|put|patch|delete)\(|\.then\(|\.submit\(|\$fetch|useFetcher/;
    const OPTIMISTIC = /optimistic|Optimistic|onMutate/;
    const PEND = /disabled|aria-busy|aria-disabled|\bloading\b|isLoading|pending|isPending|submitting|isSubmitting|\bbusy\b|saving|sending|formState|useFormStatus/i;
    const handlerBody = name => {
      const d = src.match(new RegExp(`(?:async\\s+)?function\\s+${name}\\s*\\([^)]*\\)\\s*\\{|(?:const|let)\\s+${name}\\s*=\\s*(?:useCallback\\(\\s*)?(?:async\\s*)?(?:\\([^)]*\\)|\\w+)\\s*=>\\s*\\{?`));
      if (!d) return null;
      const open = src.indexOf('{', d.index + d[0].length - 1);
      return d[0] + (open > 0 ? balanced(src, open) : '');
    };
    const filePend = /set(Saving|Loading|Pending|Submitting|Sending|Busy)\w*\(|useTransition|isPending|useFormStatus|isSubmitting|\.pending/.test(src);
    const forms = [...src.matchAll(/<form\b((?:[^<>"'{}]|"[^"]*"|'[^']*'|\{(?:[^{}]|\{[^{}]*\})*\})*)>/g)];
    for (const fm of forms) {
      const at = fm[1].match(/(onSubmit|action)\s*=\s*\{/);
      if (!at) continue;
      const expr = balanced(fm[1], at.index + at[0].length - 1).trim();
      const name = expr.match(/^(?:\w+\.)?(?:handleSubmit\(\s*)?(\w+)\s*\)?$/)?.[1];
      const body = name ? handlerBody(name) ?? (at[1] === 'action' ? 'await' : '') : expr;
      if (!ASYNC.test(body) || OPTIMISTIC.test(body)) continue;
      const end = src.indexOf('</form>', fm.index), inner = src.slice(fm.index, end > 0 ? end : fm.index + 3000);
      const btns = [...inner.matchAll(/<(button|Button|SubmitButton|\w*Submit\w*)\b((?:[^<>"'{}]|"[^"]*"|'[^']*'|\{(?:[^{}]|\{[^{}]*\})*\})*)>([\s\S]{0,160}?)<\/\1>|<(button|Button|SubmitButton)\b((?:[^<>"'{}]|"[^"]*"|'[^']*'|\{[^{}]*\})*)\/>|<input\b[^>]*type\s*=\s*["']submit["'][^>]*>/g)];
      const btn = btns.find(b => /type\s*=\s*["']submit/.test(b[0])) ?? btns.at(-1);
      if (!btn || PEND.test(btn[0]) || (comp(f, btn[1] ?? btn[4]) && PEND.test(comp(f, btn[1] ?? btn[4]).jsx))) continue;
      add('pending-button', f, fm.index + btn.index, !filePend, btn[0].split('\n')[0], 'this form submits asynchronously but its button never shows it: nothing answers the click for the whole request, and people click again. Mark it pending within 100 ms of the click (aria-busy, repeat submits ignored, the button keeps its width), or, if the result is predictable, make the change optimistic instead.');
    }
    for (const m of src.matchAll(/<(button|Button|IconButton)\b((?:[^<>"'{}]|"[^"]*"|'[^']*'|\{(?:[^{}]|\{(?:[^{}]|\{[^{}]*\})*\})*\})*)>([\s\S]{0,200}?)<\/\1>/g)) {
      const oc = m[2].match(/onClick\s*=\s*\{/);
      if (!oc || PEND.test(m[2]) || PEND.test(m[3])) continue;
      const handler = balanced(m[2], oc.index + oc[0].length - 1);
      const name = handler.match(/^\s*(?:\(\)\s*=>\s*)?(\w+)\s*(?:\(\s*[^)]*\))?\s*$/)?.[1];
      const body = name ? handlerBody(name) ?? '' : handler;
      if (!ASYNC.test(body) || OPTIMISTIC.test(body)) continue;
      add('pending-button', f, m.index, !filePend, `<${m[1]} onClick={${clip(handler).slice(0, 30)}}>`, 'an async click with no pending state on the button: the request runs, nothing on screen answers, and a second click sends it twice. Mark it pending within 100 ms (aria-busy, repeat clicks ignored), or make the change optimistic().');
    }
  }

  // 6. web fonts with no font-display
  if (on('font-display')) {
    for (const m of css.matchAll(/@font-face\s*\{([^}]*)\}/g)) {
      fontFaces++;
      const d = m[1].match(/font-display\s*:\s*([\w-]+)/)?.[1];
      if (d) fontFacesWithDisplay++;
      const fam = m[1].match(/font-family\s*:\s*([^;]+)/)?.[1]?.trim() ?? '';
      const at = f.style ? m.index : src.indexOf(m[0]);
      if (!d) add('font-display', f, at, true, `@font-face { font-family: ${fam} }`, 'no font-display: Chrome and Firefox hide the text for up to 3 s while the font loads (Safari indefinitely). Add font-display: swap for text fonts (optional for decorative ones), preload the one or two above the fold, and tune the fallback with size-adjust / ascent-override so the swap doesn\'t move lines.');
      else if (/block|auto/.test(d)) add('font-display', f, at, false, `font-display: ${d} (${fam})`, `font-display: ${d} hides the text while the font loads. Use swap for text (block only for icon fonts, where a fallback glyph would be wrong).`);
    }
    for (const m of src.matchAll(/fonts\.googleapis\.com\/css2?\?[^"'`\s)]+/g)) {
      if (!/[?&]display=/.test(m[0])) add('font-display', f, m.index, true, m[0], 'a Google Fonts URL without &display=swap: the text stays invisible while the font downloads. Add &display=swap (or self-host with font-display: swap).');
    }
    if (!f.style) for (const m of src.matchAll(/new\s+FontFace\s*\(([^;]*)\)/g)) if (!/display/.test(m[1])) add('font-display', f, m.index, false, m[0], 'a FontFace with no display descriptor: pass { display: "swap" }.');
  }

  // 7. banners that arrive late and push the page down
  if (on('late-banner') && !f.style) {
    const BANNER = /^(\w*(Banner|Announcement|Promo|Cookie\w*|Consent\w*|Notice|Callout|Ribbon|Nudge|Install\w*Prompt|UpdateAvailable|Upsell|TopBar|AlertBar)\w*)$/;
    for (const m of src.matchAll(/\{\s*([\w.!?]+)\s*&&\s*\(?\s*<([A-Za-z][\w.]*)((?:[^<>"'{}]|"[^"]*"|'[^']*'|\{(?:[^{}]|\{[^{}]*\})*\})*)>/g)) {
      const [, cond, tag, attrs] = m;
      const named = BANNER.test(tag) || /banner|announcement|promo|cookie|consent/i.test(cond) || classesOf(attrs).some(c => /banner|announcement|promo|cookie|consent/i.test(c));
      if (!named || /toast/i.test(tag + cond)) continue;
      const def = comp(f, tag);
      const cls = [...classesOf(attrs), ...(def ? classesOf((def.jsx.match(/<\w+((?:[^<>"'{}]|"[^"]*"|'[^']*'|\{[^{}]*\})*)>/) || ['', ''])[1]) : [])];
      if (POSITIONED.test(attrs) || cls.some(c => /^(\w+:)?(fixed|sticky|absolute)$/.test(c) || (f.pos?.has(c) ? f.pos.get(c) : positionedClasses.has(c))) || (def && POSITIONED.test(def.jsx.slice(0, 300)))) continue;
      const v = cond.replace(/^!/, '').split('.')[0];
      const late = new RegExp(`\\[\\s*${v}\\s*,\\s*(set\\w+)\\s*\\]\\s*=\\s*(?:React\\.)?useState\\(\\s*(false|null|undefined|""|''|0)?\\s*\\)`).exec(src);
      const setLate = late && new RegExp(`(useEffect|setTimeout|\\.then|await)[\\s\\S]{0,400}?${late[1]}\\(`).test(src);
      add('late-banner', f, m.index, !!setLate || /^(\w+\.)?(data|user|session|consent)/.test(cond), `{${cond} && <${tag}…>}`, `the ${tag} appears after the page has rendered, in the flow, so everything below it jumps down. Reserve its slot from the first render (min-height, or render it hidden until decided on the server), or overlay it: position: fixed/sticky at the bottom, or a toast.`);
    }
    for (const m of src.matchAll(/\.(prepend|insertAdjacentHTML|insertAdjacentElement)\s*\(\s*(["']afterbegin["']|["']beforebegin["'])?|\.insertBefore\s*\([^,]+,\s*[\w.]*firstChild/g)) {
      if (m[1] === 'insertAdjacentHTML' || m[1] === 'insertAdjacentElement') { if (!m[2]) continue; }
      const around = src.slice(Math.max(0, m.index - 500), m.index + 300);
      const posd = c => f.pos?.has(c) ? f.pos.get(c) : positionedClasses.has(c);
      if (POSITIONED.test(around) || [...new Set([...positionedClasses, ...(f.pos?.keys() ?? [])])].some(c => posd(c) && new RegExp(`["'.\\s]${c}["'\\s]`).test(around))) continue;
      if (!/banner|announcement|promo|cookie|consent|notice|alert|bar/i.test(around)) continue;
      add('late-banner', f, m.index, /setTimeout|\.then\(|await|onload|addEventListener\(\s*["']load/.test(around), m[0], 'a banner is inserted at the top of the page after it has rendered, pushing everything down. Reserve its space in the first render, or make it position: fixed / sticky so it overlays instead of shifting.');
    }
  }
}

// ---------- report ----------
const sure = found.filter(x => x.sure).length, unsure = found.length - sure;
if (opt.json) {
  console.log(JSON.stringify({ files: files.length, images, sizedImages, fontFaces, fontFacesWithDisplay, delayedSpinner: hasDelayedSpinner, findings: found }, null, 2));
} else {
  console.log(`Scanned ${files.length} files.  images with a reserved box: ${sizedImages}/${images} · @font-face with font-display: ${fontFacesWithDisplay}/${fontFaces} · delayed spinner in use: ${hasDelayedSpinner ? 'yes' : 'no'}\n`);
  for (const r of RULES) {
    const list = found.filter(x => x.rule === r);
    if (!list.length) continue;
    console.log(`■ ${r}  ${list.length}`);
    for (const x of list.sort((a, b) => b.sure - a.sure || a.file.localeCompare(b.file) || a.line - b.line)) {
      console.log(`    ${x.sure ? '✗' : '?'} ${x.file}:${x.line}  ${x.snippet}`);
      console.log(`      ${x.msg}`);
    }
    console.log('');
  }
  console.log(`${sure} problem${sure === 1 ? '' : 's'} (✗)${unsure ? `, ${unsure} to check by eye (?)` : ''}.`);
  console.log('Heuristic: read each one in context before changing it. Measure a real page with --url.');
}
if (opt.check && sure) process.exitCode = 1;

// ---------- --url: CLS and LCP in headless Chrome over the DevTools protocol ----------
async function measureAll() {
  const results = [];
  for (const u of opt.urls) results.push(await measure(/^[a-z]+:\/\//i.test(u) ? u : pathToFileURL(path.resolve(u)).href));
  if (opt.json) console.log(JSON.stringify(results.length === 1 ? results[0] : results, null, 2));
  else results.forEach(report);
  if (opt.check && results.some(r => r.cls > .1 || r.lcp > 2500)) process.exitCode = 1;
}
function chromePath() {
  const c = [process.env.CHROME_PATH, 'google-chrome', 'google-chrome-stable', 'chromium', 'chromium-browser',
    '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome', '/Applications/Chromium.app/Contents/MacOS/Chromium'].filter(Boolean);
  for (const p of c) {
    if (p.includes('/')) { if (fs.existsSync(p)) return p; continue; }
    for (const dir of (process.env.PATH || '').split(path.delimiter)) if (fs.existsSync(path.join(dir, p))) return path.join(dir, p);
  }
  throw new Error('Chrome not found. Install Google Chrome or set CHROME_PATH.');
}
/* installed before any page script runs: collects layout shifts (with what moved) and LCP candidates */
function observer() { return `(() => {
  const S = window.__ps = { shifts: [], lcp: [], fcp: null };
  const desc = n => { if (!n || n.nodeType !== 1) return n && n.nodeType === 3 ? '#text "' + n.textContent.trim().slice(0, 30) + '"' : '(removed)';
    let s = n.tagName.toLowerCase(); if (n.id) s += '#' + n.id; const c = typeof n.className === 'string' ? n.className.trim().split(/\\s+/).slice(0, 2).filter(Boolean) : [];
    if (c.length) s += '.' + c.join('.'); const t = (n.innerText || n.alt || '').trim().replace(/\\s+/g, ' ').slice(0, 32); return t ? s + ' "' + t + '"' : s; };
  const r = x => x && [Math.round(x.x), Math.round(x.y), Math.round(x.width), Math.round(x.height)];
  new PerformanceObserver(l => l.getEntries().forEach(e => S.shifts.push({ t: Math.round(e.startTime), value: e.value, input: e.hadRecentInput,
    sources: (e.sources || []).map(s => ({ node: desc(s.node), from: r(s.previousRect), to: r(s.currentRect) })) }))).observe({ type: 'layout-shift', buffered: true });
  new PerformanceObserver(l => l.getEntries().forEach(e => S.lcp.push({ t: Math.round(e.startTime), size: e.size, node: desc(e.element), url: (e.url || '').slice(0, 80) }))).observe({ type: 'largest-contentful-paint', buffered: true });
  new PerformanceObserver(l => l.getEntries().forEach(e => { if (e.name === 'first-contentful-paint') S.fcp = Math.round(e.startTime); })).observe({ type: 'paint', buffered: true });
})();`; }
async function measure(url) {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'perceived-speed-'));
  const [w, h] = opt.mobile ? [390, 844] : [1366, 900];
  const proc = spawn(chromePath(), ['--headless=new', '--remote-debugging-port=0', '--no-first-run', '--no-default-browser-check', '--hide-scrollbars',
    `--window-size=${w},${h}`, `--user-data-dir=${tmp}`, 'about:blank'], { stdio: 'ignore' });
  const sleep = ms => new Promise(r => setTimeout(r, ms));
  let ws;
  try {
    let port, page;
    for (let i = 0; i < 150 && !page; i++) {
      try {
        port ??= +fs.readFileSync(path.join(tmp, 'DevToolsActivePort'), 'utf8').split('\n')[0];
        page = (await (await fetch(`http://127.0.0.1:${port}/json/list`)).json()).find(t => t.type === 'page');
      } catch { await sleep(100); }
    }
    if (!page) throw new Error('could not connect to Chrome');
    ws = new WebSocket(page.webSocketDebuggerUrl);
    await new Promise((r, j) => { ws.onopen = r; ws.onerror = j; });
    let id = 0; const pend = new Map(), waiters = [];
    ws.onmessage = e => { const m = JSON.parse(e.data);
      if (m.id && pend.has(m.id)) { const p = pend.get(m.id); pend.delete(m.id); m.error ? p.j(new Error(m.error.message)) : p.r(m.result); }
      else if (m.method) for (const w of [...waiters]) if (w.method === m.method) { waiters.splice(waiters.indexOf(w), 1); w.r(m.params); } };
    const send = (method, params = {}) => new Promise((r, j) => { const i = ++id; pend.set(i, { r, j }); ws.send(JSON.stringify({ id: i, method, params })); });
    const once = method => new Promise(r => waiters.push({ method, r }));
    const evaluate = async expr => { const res = await send('Runtime.evaluate', { expression: expr, awaitPromise: true, returnByValue: true }); return res.result?.value; };
    await send('Page.enable'); await send('Runtime.enable'); await send('Network.enable');
    await send('Emulation.setDeviceMetricsOverride', { width: w, height: h, deviceScaleFactor: opt.mobile ? 3 : 1, mobile: opt.mobile });
    if (opt.throttle) {
      await send('Network.emulateNetworkConditions', { offline: false, latency: 150, downloadThroughput: 1.6 * 1024 * 1024 / 8, uploadThroughput: 750 * 1024 / 8 });
      await send('Emulation.setCPUThrottlingRate', { rate: 4 });
    }
    await send('Network.setCacheDisabled', { cacheDisabled: true });
    await send('Page.addScriptToEvaluateOnNewDocument', { source: observer() });
    const loaded = once('Page.loadEventFired'), t0 = Date.now();
    const nav = await send('Page.navigate', { url });
    if (nav.errorText) throw new Error(`${url}: ${nav.errorText}`);
    await Promise.race([loaded, sleep(30000)]);
    const loadMs = Date.now() - t0;
    if (opt.scroll) await evaluate(`(async () => { const s = ms => new Promise(r => setTimeout(r, ms)); for (let y = 0; y < document.documentElement.scrollHeight; y += innerHeight / 2) { scrollTo(0, y); await s(250); } scrollTo(0, 0); await s(250); })()`);
    await sleep(opt.wait);
    const S = await evaluate('window.__ps');
    // CLS = the largest session window: shifts less than 1 s apart, a window at most 5 s long, input-driven shifts excluded
    let cls = 0, win = 0, first = 0, prev = -1e9, worst = [], cur = [];
    for (const s of S.shifts.filter(s => !s.input)) {
      if (s.t - prev > 1000 || s.t - first > 5000) { win = 0; first = s.t; cur = []; }
      win += s.value; cur.push(s); prev = s.t;
      if (win > cls) { cls = win; worst = [...cur]; }
    }
    const lcp = S.lcp.at(-1);
    return { url, viewport: `${w}×${h}${opt.mobile ? ' mobile' : ''}${opt.throttle ? ', slow 4G + 4× CPU' : ''}`, cls: +cls.toFixed(4), lcp: lcp?.t ?? null, lcpElement: lcp?.node ?? null, fcp: S.fcp, load: loadMs,
      shifts: worst.map(s => ({ t: s.t, value: +s.value.toFixed(4), moved: s.sources })) };
  } finally {
    try { ws?.close(); } catch {}
    proc.kill('SIGKILL');
    await sleep(100); fs.rmSync(tmp, { recursive: true, force: true });
  }
}
function report(r) {
  const grade = (v, good, poor) => v == null ? '–' : v <= good ? 'good' : v <= poor ? 'needs work' : 'poor';
  console.log(`${r.url}  (${r.viewport})`);
  console.log(`  CLS  ${r.cls.toFixed(3)}  ${r.cls <= .1 ? '✓' : '✗'} ${grade(r.cls, .1, .25)}   (good ≤ 0.1, poor > 0.25)`);
  console.log(`  LCP  ${r.lcp == null ? '–' : (r.lcp / 1000).toFixed(2) + ' s'}  ${r.lcp != null && r.lcp <= 2500 ? '✓' : '✗'} ${grade(r.lcp, 2500, 4000)}   ${r.lcpElement ?? ''}`);
  console.log(`  FCP  ${r.fcp == null ? '–' : (r.fcp / 1000).toFixed(2) + ' s'}   load event ${(r.load / 1000).toFixed(2)} s`);
  if (r.shifts.length) {
    console.log(`  What moved (worst window):`);
    for (const s of r.shifts) {
      console.log(`    ${String(s.t).padStart(5)} ms  +${s.value.toFixed(3)}`);
      for (const m of s.moved.length ? s.moved : [{ node: '(unknown)' }]) console.log(`      ${m.node}${m.from ? `   y ${m.from[1]} → ${m.to[1]}${m.from[3] !== m.to[3] ? `, h ${m.from[3]} → ${m.to[3]}` : ''}` : ''}`);
    }
  }
  console.log('');
}
