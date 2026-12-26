#!/usr/bin/env node
// check-focus-flow.mjs — find the keyboard accessibility misses. Where focus gets lost or lands
// somewhere senseless: dialogs, menus and popovers that never give focus back (or switch the library's
// return off), delete handlers that remove the focused row without moving focus, client-side route
// changes with no focus management, pages with no skip link (or one that points nowhere, or can't
// be focused), positive tabindex, outline: none with nothing in its place, focus traps built from a
// Tab keydown handler instead of inert, and click handlers on elements a keyboard can't reach; and the
// keyboard shortcut misses: page-wide shortcuts that fire while typing (or composing), single-key
// shortcuts with no off switch, ⌘ or Ctrl hard-coded for one platform, shortcuts with no visible hint or
// ? sheet, destructive keys with a confirm or no undo, and Space or arrows swallowed for the whole page.
//
// Zero dependencies. Heuristic, not a parser: treat the output as a first pass that a human
// (or Claude) confirms in context.
//
//   node check-focus-flow.mjs [dirs…] [--only rule,rule] [--json] [--check] [--all]
//
// --only    run some rules: focus-return, delete-focus, route-focus, skip-link, tabindex,
//           outline, keydown-trap, click-target, typing-guard, single-key-off, mod-key,
//           shortcut-hint, destructive-undo, global-prevent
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
const RULES = ['focus-return', 'delete-focus', 'route-focus', 'skip-link', 'tabindex', 'outline', 'keydown-trap', 'click-target',
  'typing-guard', 'single-key-off', 'mod-key', 'shortcut-hint', 'destructive-undo', 'global-prevent'];
const on = r => !opt.only || opt.only.has(r);

// ---------- file walk ----------
const SKIP_DIRS = new Set(['node_modules', '.git', 'dist', 'build', '.next', 'out', 'coverage', 'vendor', '.svelte-kit',
  '.nuxt', '.turbo', '.cache', '.output', '.vercel', '__snapshots__', '__tests__', '__mocks__', '__fixtures__', 'storybook-static', 'fixtures', 'e2e', 'cypress', 'playwright']);
const CODE = new Set(['.html', '.htm', '.jsx', '.tsx', '.js', '.ts', '.mjs', '.cjs', '.vue', '.svelte', '.astro']);
const STYLE = new Set(['.css', '.scss', '.less', '.pcss']);
const files = [], pkgs = [];
function walk(p, top) {
  let st; try { st = fs.statSync(p); } catch { return; }
  if (st.isDirectory()) {
    const b = path.basename(p);
    if (!top && (SKIP_DIRS.has(b) || b.startsWith('.'))) return;
    for (const f of fs.readdirSync(p).sort()) walk(path.join(p, f));
    return;
  }
  const ext = path.extname(p).toLowerCase(), base = path.basename(p);
  if (base === 'package.json') { try { const j = JSON.parse(fs.readFileSync(p, 'utf8')); pkgs.push({ dir: path.dirname(p), deps: { ...j.dependencies, ...j.devDependencies, ...j.peerDependencies } }); } catch {} return; }
  if (!CODE.has(ext) && !STYLE.has(ext)) return;
  if (/\.min\.|\.d\.ts$|\.test\.|\.spec\.|\.stories\.|^focus-flow\.(js|css)$|^check-focus-flow\.mjs$/.test(base)) return;
  const src = fs.readFileSync(p, 'utf8');
  if (src.length > 600_000 || src.split('\n', 5).some(l => l.length > 3000)) return;   // bundles, minified
  files.push({ file: p, ext, src, style: STYLE.has(ext) });
}
opt.dirs.forEach(d => walk(d, true));
const sources = files;
/* the nearest package.json above a file: project facts (router, skip link) are per package */
const ROOT = { dir: '.', deps: {} };
const pkgOf = f => pkgs.filter(p => f.file.startsWith(p.dir + path.sep) || path.dirname(f.file) === p.dir).sort((a, b) => b.dir.length - a.dir.length)[0] ?? ROOT;
for (const f of files) f.pkg = pkgOf(f);
const groups = [...new Set(files.map(f => f.pkg))];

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
    if ((c === '"' || c === "'") && !depth) { const j = src.indexOf(c, k + 1); if (j < 0) break; k = j; continue; }
    if (c === '{') depth++; else if (c === '}') depth--;
    else if (c === '>' && depth <= 0) break;
  }
  const raw = src.slice(i, k + 1), name = raw.match(/^<([\w.:-]+)/)?.[1] ?? '';
  return { name, attrs: raw.slice(name.length + 1, -1), end: k + 1, self: /\/\s*>$/.test(raw) };
}
const attr = (attrs, re) => attrs.match(new RegExp(`(?:^|\\s)(?::|v-bind:)?(?:${re})\\s*=\\s*(?:"([^"]*)"|'([^']*)'|\\{([^}]*)\\})`));
const attrVal = (attrs, re) => { const m = attr(attrs, re); return m ? (m[1] ?? m[2] ?? m[3] ?? '').trim().replace(/^['"`]|['"`]$/g, '') : null; };
const isMarkup = f => !f.style && (/\.(jsx|tsx|html?|vue|svelte|astro)$/.test(f.ext) || /\.(js|ts)$/.test(f.ext) && /<[a-z][\w-]*[\s>][\s\S]*?<\/[a-z]|\/>/.test(f.src) && /return\s*\(?\s*</.test(f.src));
const isCode = f => !f.style;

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
    out.push(...parseCss('._{' + body + '}', s - 3, true).map(r => ({ ...r, sels: r.sels.map(x => x.replace(/^\._/, '&')), sel: r.sel.replace(/(^|, )\._/g, '$1&') })));
  }
  return f.css = out;
}
const allCss = sources.flatMap(f => cssOf(f).map(r => ({ ...r, f })));
const keyTokens = s => [...s.matchAll(/\.[\w-]+|\[role=["']?\w+["']?\]|^\w+|(?<=[\s>+~])\w+/g)].map(m => m[0]);
const compound = s => s.split(/\s*[\s>+~]\s*/).pop() || '';

// ---------- findings ----------
const found = [];
const add = (rule, f, idx, sure, snippet, msg) => found.push({ rule, file: f.file, line: idx < 0 ? 0 : lineAt(f, idx), sure, snippet: clip(snippet), msg });
const FOCUS_FIX = /\.focus\s*\(|\bleaving\s*\(|focusNext|focusPrev|nextFocus|moveFocus|restoreFocus|returnFocus|focusAfter|useFocusManager|focusManager|FocusScope|requestFocus|setFocus\w*\s*\(|focusRow|focusItem|focusCell|\.move\s*\(|autoFocus/;
const LIB = /from\s+['"](?:@radix-ui\/|radix-ui|@headlessui\/|react-aria|@react-aria\/|react-aria-components|@ariakit\/|ariakit|@mui\/|@material-ui\/|@chakra-ui\/|@mantine\/|vaul|@reach\/|@base-ui|@ark-ui\/|bits-ui|@melt-ui\/|melt|reka-ui|radix-vue|radix-svelte|@kobalte\/|@angular\/cdk|@angular\/material|primevue|primereact|vuetify|element-plus|naive-ui|antd|@nextui-org\/|@heroui\/|react-modal|@floating-ui\/react|a11y-dialog|micromodal|@zag-js\/|@fluentui\/|@adobe\/react-spectrum|@shopify\/polaris|@carbon\/|@salt-ds\/)|from\s+['"][@~]\/(?:components\/ui|ui|lib\/ui)\/(?:dialog|alert-dialog|popover|dropdown-menu|sheet|drawer|menubar|context-menu|select|command|combobox|hover-card)/;
const RUNTIME = /focus-flow(\.js)?['"]|\bfrom\s+['"][^'"]*focus-flow/;

// 1. focus-return: dialogs, menus and popovers that never give focus back
if (on('focus-return')) {
  const ESCAPES = [
    [/onCloseAutoFocus\s*=\s*\{\s*(?:\(\s*(\w+)[^)]*\)|(\w+))\s*=>\s*(\{[\s\S]{0,300}?\}|[^}]{0,200})\s*\}/g, m => { const v = m[1] ?? m[2], body = m[3]; return new RegExp(`\\b${v}\\.preventDefault\\(`).test(body) && !/\.focus\s*\(/.test(body); }, 'onCloseAutoFocus calls preventDefault() and puts focus nowhere'],
    [/\bdisableRestoreFocus\b(?!\s*=\s*\{\s*false)/g, () => true, 'disableRestoreFocus'],
    [/\brestoreFocus\s*(?:=\s*\{\s*false\s*\}|:\s*false)/g, () => true, 'restoreFocus false'],
    [/\breturnFocusOnClose\s*=\s*\{\s*false\s*\}/g, () => true, 'returnFocusOnClose={false}'],
    [/\breturnFocus\s*(?:=\s*\{\s*false\s*\}|:\s*false)|\breturnFocusOnDeactivate\s*:\s*false|\bsetReturnFocus\s*:\s*false/g, () => true, 'returnFocus false'],
    [/\b(?:finalFocus|autoFocusOnHide)\s*=\s*\{\s*false\s*\}/g, () => true, 'finalFocus / autoFocusOnHide false'],
    [/\bshouldReturnFocusAfterClose\s*=\s*\{\s*false\s*\}/g, () => true, 'shouldReturnFocusAfterClose={false}'],
  ];
  const DIALOG = /role\s*=\s*\{?\s*["'`](?:alert)?dialog["'`]|role\s*:\s*["'](?:alert)?dialog["']|aria-modal\s*=|setAttribute\(\s*["']role["']\s*,\s*["'](?:alert)?dialog/;
  const MENU = /role\s*=\s*\{?\s*["'`](?:menu|listbox)["'`]|role\s*:\s*["'](?:menu|listbox)["']/;
  const NATIVE = /\.showModal\s*\(/;
  const REMEMBERS = /\breturnFocus\s*\(|\brestoreFocus\b|\bmodal\s*\(|previous(?:ly)?Focus(?:ed)?|last(?:Focus(?:ed)?|Active)\w*|trigger(?:Ref|El|Element|Button)?\b[\s\S]{0,60}?\.focus\(|\.focus\(\)[\s\S]{0,40}?(?:trigger|opener|invoker)|(?:opener|invoker|anchor(?:Ref|El)?|buttonRef|toggleRef|menuButton(?:Ref)?|triggerRef)(?:\.current)?\??\.focus\(|(?:const|let|var)\s+\w+\s*=\s*document\.activeElement|=\s*document\.activeElement\s*(?:as\s+\w+)?\s*;?/;
  for (const f of sources.filter(isCode)) {
    for (const [re, bad, what] of ESCAPES) for (const m of f.src.matchAll(re)) if (bad(m))
      add('focus-return', f, m.index, true, m[0], `${what}: the library's focus return is switched off, so focus falls to <body> when it closes. Remove it, or focus a specific element in its place (the trigger, the next row).`);
    if (LIB.test(f.src) || RUNTIME.test(f.src)) continue;
    const d = f.src.match(DIALOG), n = f.src.match(NATIVE), menu = f.src.match(MENU);
    if (d && !n && !REMEMBERS.test(f.src)) {
      const focuses = /\.focus\s*\(|autoFocus|\bautofocus\b/.test(f.src);
      add('focus-return', f, d.index, true, d[0], focuses
        ? 'this dialog moves focus in, but nothing remembers what opened it: when it closes, focus falls to <body> and the next Tab starts from the top. Keep the trigger and focus it at the start of the exit (modal(el, { trigger }) or returnFocus(trigger)).'
        : 'a custom dialog that never moves focus: keyboard users stay on the page behind it, and on close focus is lost to <body>. Focus its first field on open and return focus to the trigger on close (modal(el, { trigger })).');
    } else if (n && !REMEMBERS.test(f.src)) {
      add('focus-return', f, n.index, false, n[0], 'showModal() returns focus to what was focused when it opened, but Safari doesn\'t focus a clicked button, so there focus falls to <body> on close. Keep the trigger and focus it on close (modal(dialog, { trigger })).');
    }
    if (menu && !d && !REMEMBERS.test(f.src) && /aria-expanded/.test(f.src)) add('focus-return', f, menu.index, false, menu[0], 'a custom menu or listbox: when it closes (Escape, a choice, a click outside), focus must go back to its button, and nothing here remembers the button. Check it with the keyboard.');
  }
}

// 2. delete-focus: the focused row is removed and nothing moves focus
if (on('delete-focus')) {
  const NAME = /^(?:handle|on|do)?(?:delete|remove|archive|trash|discard|destroy|dismiss|revoke|unlink|unassign|clear)(?:[A-Z_]\w*)?$|^(?:delete|remove|archive|trash|discard|destroy|revoke)\w*$/i;
  const ASK = /confirm|ask|prompt|open|show|modal|dialog|setTo|setDeleting|setPending|setRemoving|setSelected|setTarget|toggle/i;
  const LOOP = /\.map\s*\(\s*(?:\(\s*)?[\w{[]|v-for\s*=|\{#each\b|\*ngFor\s*=|@for\s*\(|x-for\s*=|\.forEach\s*\(/;
  const defs = f => f.defs ??= (() => {
    const m = new Map();
    for (const x of f.src.matchAll(/(?:function\s+([\w$]+)\s*\(|(?:const|let|var)\s+([\w$]+)\s*=\s*(?:useCallback\(\s*)?(?:async\s*)?(?:\([^)]*\)|[\w$]+)\s*=>|^\s*(?:async\s+)?([\w$]+)\s*\([^)]*\)\s*\{)/gm)) {
      const name = x[1] ?? x[2] ?? x[3], b = f.src.indexOf('{', x.index + x[0].length - 1);
      if (name && b >= 0 && b - x.index < 200 && !m.has(name)) m.set(name, f.src.slice(x.index, b + 2 + balanced(f.src, b).length));
    }
    return m;
  })();
  for (const f of sources.filter(isMarkup)) {
    for (const m of f.src.matchAll(/(?:^|\s)(?:onClick|onclick|@click(?:\.\w+)*|v-on:click|on:click|\(click\)|onKeyDown|@keydown(?:\.\w+)*|on:keydown|\(keydown\))\s*=\s*(\{|"|')/g)) {
      const start = m.index + m[0].length - 1, q = m[1];
      const val = q === '{' ? balanced(f.src, start) : f.src.slice(start + 1, f.src.indexOf(q, start + 1));
      const called = [...val.matchAll(/([\w$]+)\s*\(/g)].map(x => x[1]).filter(x => x !== 'preventDefault' && x !== 'stopPropagation');
      const ref = val.trim().match(/^[\w$.]+$/)?.[0]?.split('.').pop();
      const names = ref ? [ref] : called;
      const del = names.find(x => NAME.test(x));
      if (!del || names.some(x => ASK.test(x) && !NAME.test(x)) || ASK.test(del.replace(NAME, ''))) continue;
      if (!LOOP.test(f.src.slice(Math.max(0, m.index - 2500), m.index))) continue;   // the button lives in a repeated item
      const lt = f.src.lastIndexOf('<', m.index), el = lt >= 0 ? tagAt(f.src, lt) : null;
      if (el && /^(?:div|span|li|td|tr|p|img|i|svg|path|small|b|em|strong)$/.test(el.name) && !/tab[iI]ndex/.test(el.attrs)) continue;   // it can't hold focus (click-target reports it)
      if (/key(?:Down)?/i.test(m[0]) && !/Delete|Backspace/.test(val)) continue;
      const body = val + (defs(f).get(del) ?? '');
      if (FOCUS_FIX.test(body)) continue;
      const elsewhere = FOCUS_FIX.test(f.src);
      add('delete-focus', f, m.index, !elsewhere, `${m[0].trim()}${clip(val).slice(0, 40)}`, elsewhere
        ? `${del}() removes the item that holds this control and doesn't move focus itself; something else in the file does focus work. Check that focus lands on the next row, the previous one, or the empty state.`
        : `${del}() removes the item that holds the focused button, and nothing moves focus: it falls to <body> and the keyboard user starts again from the top of the page. Before it goes, move focus to the next row, else the previous one, else the empty state: leaving(row).`);
    }
  }
  for (const f of sources.filter(isCode)) {
    for (const m of f.src.matchAll(/addEventListener\(\s*['"](click|keydown)['"]\s*,\s*(?:async\s*)?(?:\([^)]*\)|\w+)\s*=>\s*\{|addEventListener\(\s*['"](click|keydown)['"]\s*,\s*(?:async\s+)?function\s*\w*\s*\([^)]*\)\s*\{/g)) {
      const body = balanced(f.src, m.index + m[0].length - 1);
      if (!/\.closest\([^)]*\)[\s\S]{0,300}?\.remove\(\)|\b(?:row|item|li|card|entry|el|node|tr)\??\.remove\(\)|removeChild\(/.test(body)) continue;
      if (FOCUS_FIX.test(body)) continue;
      add('delete-focus', f, m.index, !FOCUS_FIX.test(f.src), m[0].slice(0, 60), 'this handler removes an element (likely the one that holds focus) and doesn\'t move focus first: it falls to <body>. Use const land = leaving(item); item.remove(); land().');
    }
  }
}

// 3. route-focus: client-side navigation with no focus management
const SHELL = /(?:^|[\/\\])(?:index|app)\.html?$|[\/\\]app[\/\\](?:\([^)]*\)[\/\\])?layout\.[jt]sx?$|[\/\\]pages[\/\\]_(?:app|document)\.[jt]sx?$|[\/\\]src[\/\\]App\.(?:jsx|tsx|vue|svelte)$|\+layout\.svelte$|[\/\\]layouts?[\/\\][^\/\\]+\.(?:astro|vue|tsx|jsx|svelte)$|[\/\\]app\.vue$|app\.component\.html$|[\/\\](?:root|__root|_layout)\.[jt]sx$/;
const ROUTERS = [
  [/from\s+['"](?:react-router(?:-dom)?|react-router\/dom|@remix-run\/react)['"]/, 'react-router', true],
  [/from\s+['"]@tanstack\/(?:react|solid|vue)-router['"]/, 'TanStack Router', true],
  [/from\s+['"]vue-router['"]/, 'vue-router', true],
  [/from\s+['"]@solidjs\/router['"]/, '@solidjs/router', true],
  [/from\s+['"]wouter(?:\/[\w-]+)?['"]/, 'wouter', true],
  [/from\s+['"](?:preact-router|preact-iso)['"]/, 'preact-router', true],
  [/from\s+['"]@angular\/router['"]/, '@angular/router', true],
  [/from\s+['"]next\/(?:navigation|router|link)['"]/, 'Next.js', false],
  [/from\s+['"]\$app\/(?:navigation|stores|state)['"]/, 'SvelteKit', false],
  [/\bhistory\.pushState\s*\(/, 'history.pushState', true],
];
const ROUTE_FOCUS = /\broutes\s*\(\s*[{)]|\.arrived\s*\(|RouteAnnouncer|route-?announcer|data-ff-route-focus|focusOnNavigate|FocusOnNavigate|(?:afterEach|afterNavigate|onNavigate|NavigationEnd|routeChangeComplete|beforeResolve)[\s\S]{0,900}?\.focus\s*\(|useEffect\s*\(\s*\(\)\s*=>\s*\{[\s\S]{0,700}?\.focus\s*\([\s\S]{0,500}?\[\s*[\w.?]*(?:location|pathname|asPath|route|key)[\w.?]*\s*\]|(?:useLocation|usePathname|useRouterState|useRoute)\s*\([\s\S]{0,1500}?\.focus\s*\(/;
const routeFacts = new Map();
for (const g of groups) {
  const fs_ = sources.filter(f => f.pkg === g && isCode(f));
  const hit = ROUTERS.map(([re, name, none]) => ({ name, none, f: fs_.find(f => re.test(f.src)) })).find(x => x.f);
  const managed = fs_.some(f => ROUTE_FOCUS.test(f.src));
  routeFacts.set(g, hit ? `${hit.name}${managed ? '' : ' (no focus management)'}` : null);
  if (!on('route-focus') || !hit || managed) continue;
  const SETUP = /createBrowserRouter|createHashRouter|<BrowserRouter|<RouterProvider|createRouter\s*\(|new\s+VueRouter|provideRouter\s*\(|RouterModule\.forRoot|<Router\b|history\.pushState/;
  const setup = fs_.find(f => SETUP.test(f.src)) ?? fs_.find(f => SHELL.test(f.file) && !/\.html?$/.test(f.ext)) ?? hit.f;
  const si = setup.src.search(SETUP), i = si >= 0 ? si : Math.max(0, setup.src.search(/<body\b|export\s+default|from\s+['"]/));
  const msg = hit.name === 'Next.js'
    ? 'Next.js announces the new page\'s title after a client navigation, but nothing here moves focus: check where it lands after pressing a link, and move it to the new page\'s h1 (tabindex -1) so the next Tab starts in the new content.'
    : hit.name === 'SvelteKit'
      ? 'SvelteKit resets focus to <body> after every navigation (and announces the title), so the next Tab starts from the top of the page. Move it to the new h1 in afterNavigate, or keep the reset on purpose.'
      : `${hit.name} changes the page without a page load, and nothing here moves focus: after a link press, focus stays on a link of the old page (or falls to <body>) while the content changes around it, and a screen reader hears nothing. After each navigation, focus the new h1, announce the title and restore scroll on Back: routes().arrived().`;
  const ls = setup.src.lastIndexOf('\n', i) + 1;
  add('route-focus', setup, i, hit.none, setup.src.slice(ls, setup.src.indexOf('\n', i) < 0 ? undefined : setup.src.indexOf('\n', i)), msg);
}

// 4. skip-link: no skip link, one that points nowhere, or one that can't take focus
const SKIP = /<a\b[^>]*\bhref\s*=\s*\{?\s*["'`]#[\w-]+["'`]\s*\}?[^>]*>\s*(?:<[^>]+>\s*)*skip\b|<a\b[^>]*\bclass(?:Name)?\s*=\s*["'][^"']*\bskip[\w-]*\b[^>]*>|<Skip(?:Nav\w*|Link|ToContent)\b|\bskip[-_ ]?(?:to|link|nav)[-_ ]?(?:main|content)?\b[\s\S]{0,8}[<"']/i;
const skipFacts = new Map();
for (const g of groups) {
  const fs_ = sources.filter(f => f.pkg === g);
  const shells = fs_.filter(f => SHELL.test(f.file) || /\.html?$/.test(f.ext) && /<body\b/i.test(f.src) && /<(?:nav|header)\b/i.test(f.src));
  const links = fs_.filter(f => !f.style).flatMap(f => [...f.src.matchAll(new RegExp(SKIP.source, 'gi'))].map(m => ({ f, m })));
  skipFacts.set(g, links.length ? 'yes' : shells.length ? 'no' : null);
  if (!on('skip-link')) continue;
  const nav = fs_.some(f => /<nav\b|role=["']navigation|<(?:Sidebar|SideNav|Navbar|NavBar|Nav|Header|AppHeader|TopBar)\b/.test(f.src));
  if (!links.length && shells.length) {
    const s = shells.find(f => /<header\b|<nav\b/i.test(f.src)) ?? shells.find(f => !/\.html?$/.test(f.ext) && /<body\b|children|<slot|<RouterView|<router-view|<Outlet|<main\b/i.test(f.src)) ?? shells[0];
    add('skip-link', s, s.src.search(/<body\b|<main\b|<header\b|<nav\b|return\s*\(|<template>/i), nav, path.basename(s.file) + ': no skip link', nav
      ? 'no skip link anywhere: keyboard users Tab through the whole header and navigation on every page before reaching the content. Make the first thing in <body> a link to the main content that appears on focus: <a class="ff-skip" href="#main">Skip to content</a>, with skip().'
      : 'no skip link, and no navigation was found either. Fine for a single-view tool; add one as soon as the page has a header or sidebar before its content.');
  }
  for (const { f, m } of links) {
    const id = m[0].match(/href\s*=\s*\{?\s*["'`]#([\w-]+)/)?.[1];
    const idRe = id && new RegExp(`\\bid\\s*=\\s*\\{?\\s*["'\`]${id}["'\`]|\\bid\\s*:\\s*["'\`]${id}["'\`]`);
    if (id && !fs_.some(x => idRe.test(x.src)))
      add('skip-link', f, m.index, true, m[0], `the skip link points at #${id}, and nothing has that id: pressing it does nothing. Put id="${id}" on <main> (skip() then focuses its h1).`);
    const cls = m[0].match(/class(?:Name)?\s*=\s*["']([^"']+)["']/)?.[1]?.split(/\s+/).find(c => /skip/i.test(c));
    if (cls) for (const r of allCss.filter(r => r.f.pkg === g)) if (r.sels.some(s => s.includes('.' + cls) && !/:focus/.test(s)) && /(?:^|;)\s*(?:display\s*:\s*none|visibility\s*:\s*hidden)/.test(r.body)) {
      add('skip-link', r.f, r.at, true, `${r.sel} { ${r.body.match(/(?:display\s*:\s*none|visibility\s*:\s*hidden)/)[0]} }`, 'the skip link is hidden with display: none or visibility: hidden, which also takes it out of the tab order: it can never be focused, so it never appears. Hide it with opacity and translate (or the clip pattern) and reveal it on :focus.');
      break;
    }
  }
}

// 5. tabindex: positive values reorder the whole page
if (on('tabindex')) {
  const RE = [/(?:^|[\s:])tab[iI]ndex\s*=\s*(?:"\s*\+?(\d+)\s*"|'\s*\+?(\d+)\s*'|\{\s*\+?(\d+)\s*\}|\+?(\d+)\b)/g, /\btabIndex\s*:\s*\+?(\d+)\b/g, /\.tabIndex\s*=\s*\+?(\d+)\b/g, /setAttribute\(\s*['"]tabindex['"]\s*,\s*['"`]?\+?(\d+)/gi, /\btabindex\s*:\s*\+?(\d+)\b/g];
  for (const f of sources.filter(isCode)) for (const re of RE) for (const m of f.src.matchAll(re)) {
    const n = +(m.slice(1).find(x => x != null));
    if (n > 0) add('tabindex', f, m.index, true, m[0].trim(), `tabindex="${n}" jumps this element ahead of the page: Tab visits every positive tabindex first, in number order, then the rest, so the order no longer matches what's on screen. Use 0 and put it in the right place in the DOM, or -1 if only script should focus it.`);
  }
}

// 6. outline: the focus ring removed with nothing in its place
if (on('outline')) {
  const RING = /outline(?:-style|-width|-color)?\s*:\s*(?!none|0\b|0px)[^;]*|box-shadow\s*:\s*(?!none)[^;]*|border(?:-color|-bottom)?\s*:|background(?:-color)?\s*:/;
  const CONTROL = /^(\*|button|a|input|select|textarea|summary|\[tabindex[^\]]*\]|\[role=[^\]]+\]|\[contenteditable[^\]]*\])$|\b(btn|button|input|link|tab|field|control|select|checkbox|radio|switch|toggle|chip|item|option|card|nav|menu)\b/i;
  const ringFor = new Set();
  let globalRing = false;
  for (const r of allCss) for (const s of r.sels) if (/:focus(-visible)?/.test(s) && !/:not\(:focus-visible\)/.test(s) && RING.test(r.body) && !/outline\s*:\s*(none|0)\b/.test(r.body.replace(/box-shadow[^;]*/, ''))) {
    const c = compound(s).replace(/::?[\w-]+(\([^)]*\))?/g, '');
    if (!c || c === '*' || /^(html|body|:root)?$/.test(c)) globalRing = true;
    keyTokens(c).forEach(t => ringFor.add(t));
  }
  for (const r of allCss) {
    if (!/(?:^|;)\s*outline(?:-style)?\s*:\s*(?:none|0)\s*(?:!important)?\s*(?:;|$)|(?:^|;)\s*outline-width\s*:\s*0/.test(r.body)) continue;
    if (r.sels.every(s => /:not\(:focus-visible\)/.test(s))) continue;                      // the right pattern
    const focusy = r.sels.some(s => /:focus(?!-within)/.test(s));
    if (!focusy && r.sels.every(s => !CONTROL.test(compound(s).replace(/::?[\w-]+(\([^)]*\))?/g, '')))) continue;   // not a control
    if (/box-shadow\s*:\s*(?!none)|border(?:-color|-bottom)?\s*:|background(?:-color)?\s*:|text-decoration/.test(r.body) && focusy) {
      add('outline', r.f, r.at, false, `${r.sel} { outline: none; … }`, 'the ring is replaced by a box-shadow, border or background, which forced-colors mode (Windows High Contrast) removes. Keep outline: 2px solid transparent beside it so a ring still shows there.'); continue;
    }
    const toks = r.sels.flatMap(s => keyTokens(compound(s).replace(/::?[\w-]+(\([^)]*\))?/g, '')));
    if (!/:focus-visible/.test(r.sel) && (toks.some(t => ringFor.has(t)) || globalRing)) continue;   // :focus-visible draws one
    if (allCss.some(o => o !== r && o.sels.some(x => r.sels.some(s => x.startsWith(s + '::') || x.startsWith(s + ' ::'))) && RING.test(o.body))) continue;   // drawn by ::before / ::after
    const bare = r.sels.map(s => compound(s).replace(/::?[\w-]+(\([^)]*\))?/g, ''));
    if (bare.every(c => /input|field|textarea|editor|wysiwyg|search/i.test(c))) { add('outline', r.f, r.at, false, `${r.sel} { outline: none }`, 'a text field whose only focus cue is the caret: check it reads as active before typing (a border or ring change on :focus-visible).'); continue; }
    if (bare.every(c => !/^(\*|button|a|input|select|textarea|summary)$/.test(c) && !/\b(btn|button|link|tab|chip|item|option|card|toggle|switch|checkbox|radio|control)\b/i.test(c) && !/\[tabindex/.test(c))) { add('outline', r.f, r.at, false, `${r.sel} { outline: none }`, 'the ring is removed from a container (a dialog, a panel, a tab panel, the app root). Fine when it only takes focus from script (tabindex="-1") and focus then moves to a control inside it, or a ring on an item inside shows where you are; not if it sits in the tab order on its own.'); continue; }
    add('outline', r.f, r.at, true, `${r.sel} { outline: none }`, 'the focus ring is removed and nothing replaces it: keyboard users lose their place on every Tab. Scope it to :focus:not(:focus-visible), and give :focus-visible a 2 px ring (interaction-states), or let ring() draw the gliding one.');
  }
  for (const f of sources.filter(x => !x.style)) {
    for (const m of f.src.matchAll(/(?:class|className)\s*=\s*(?:"([^"]*)"|'([^']*)'|\{\s*(?:`([^`]*)`|cn\(([^)]*)\)|clsx\(([^)]*)\)|cx\(([^)]*)\)|"([^"]*)"))/g)) {
      const c = m.slice(1).find(x => x != null) ?? '';
      if (!/(?:^|[\s"'`])(?:focus:|focus-visible:)?outline-(?:none|0)\b/.test(c)) continue;
      if (/\b(?:focus-visible|focus|focus-within|group-focus-visible|peer-focus-visible|data-\[focus[^\]]*\]|data-\[highlighted\]|aria-selected|data-\[selected[^\]]*\]):(?:ring|outline-(?!none|0)|border|shadow|bg-|text-|underline)|\bring-\d|\bfocus-ring\b/.test(c)) continue;
      add('outline', f, m.index, true, clip(c), 'outline-none with no focus style beside it: this control shows nothing when it gets keyboard focus. Add focus-visible:outline-2 focus-visible:outline-offset-2 (or a ring), or drop outline-none.');
    }
    for (const m of f.src.matchAll(/\boutline\s*:\s*(?:['"](?:none|0)['"]|0\b(?!\.))/g)) {
      const near = f.src.slice(Math.max(0, m.index - 300), m.index + 300);
      if (/boxShadow|onFocus|focus-visible|:focus/i.test(near)) continue;
      add('outline', f, m.index, !/textarea|<input|contentEditable|editor/i.test(near), m[0], 'an inline outline: none removes the focus ring with nothing in its place.');
    }
    for (const m of f.src.matchAll(/style\s*=\s*"[^"]*\boutline\s*:\s*(?:none|0)\b[^"]*"/g)) add('outline', f, m.index, true, m[0], 'an inline outline: none removes the focus ring with nothing in its place.');
  }
}

// 7. keydown-trap: focus kept in with a Tab handler instead of inert
if (on('keydown-trap')) {
  const TAB = /\.key\s*===?\s*['"]Tab['"]|['"]Tab['"]\s*===?\s*[\w.]+\.key|\.code\s*===?\s*['"]Tab['"]|\.keyCode\s*===?\s*9\b|\.which\s*===?\s*9\b|case\s+['"]Tab['"]\s*:|\bkey\s*===?\s*['"]Tab['"]|@keydown\.tab|on:keydown\|?[^=]*tab|\(keydown\.tab\)/g;
  const INERT = /\binert\b|showModal\s*\(|hideOthers|aria-hidden['"]?\s*[,=:]\s*\{?\s*['"]?true[\s\S]{0,120}?(?:sibling|children|forEach)|\bmodal\s*\(/;
  const TRAPLIB = /from\s+['"](focus-trap|focus-trap-react|focus-trap-vue|react-focus-lock|focus-lock|vue-focus-lock|@vueuse\/integrations\/useFocusTrap|svelte-focus-trap|tabbable)['"]|require\(\s*['"](focus-trap|focus-trap-react|react-focus-lock)['"]\)/;
  for (const f of sources.filter(isCode)) {
    if (LIB.test(f.src) && !TRAPLIB.test(f.src) && !/key\s*===?\s*['"]Tab/.test(f.src)) continue;
    let hit = null;
    for (const m of f.src.matchAll(TAB)) {
      const w = f.src.slice(Math.max(0, m.index - 300), m.index + 900);
      if (/\.focus\s*\(/.test(w) && /preventDefault\s*\(/.test(w) && /first|last|shiftKey|focusable|tabbable|\[0\]|length\s*-\s*1|at\(\s*-1\s*\)/i.test(w)) { hit = m; break; }
    }
    const fin = f.src.match(/addEventListener\(\s*['"]focusin['"][\s\S]{0,500}?\.contains\([\s\S]{0,300}?\.focus\s*\(/);
    const lib = f.src.match(TRAPLIB);
    const at = hit ?? fin;
    if (at) add('keydown-trap', f, at.index, !INERT.test(f.src), at[0].slice(0, 60), INERT.test(f.src)
      ? 'a Tab keydown trap beside inert: inert already keeps focus inside, so the handler only adds edge cases (Shift+Tab, iframes, new content). It can go.'
      : 'a focus trap made of a Tab handler: the page behind stays reachable by a screen reader\'s virtual cursor, by touch and from the address bar, and every new focusable element breaks the first/last bookkeeping. Make everything outside inert (modal(el), or <dialog>.showModal()) and drop the handler.');
    else if (lib && !INERT.test(f.src)) add('keydown-trap', f, lib.index, false, lib[0], `${lib[1] ?? lib[2]} keeps Tab inside with keydown and focusin, but the page behind is still in the accessibility tree: a screen reader's virtual cursor and touch exploration walk right out. Set inert on the rest of the page while it is active, or use <dialog>.showModal().`);
  }
}

// 8. click-target: click handlers on elements a keyboard can't reach
if (on('click-target')) {
  const NONFOCUS = /^(?:div|span|li|td|th|tr|p|img|section|article|header|footer|main|aside|figure|figcaption|i|svg|g|path|h[1-6]|ul|ol|nav|dl|dt|dd|em|strong|small|b|tbody|table|picture)$/;
  const HANDLER = /(?:^|\s)(?:onClick|onclick|@click(?:\.[\w.]+)?|v-on:click(?:\.[\w.]+)?|on:click(?:\|[\w|]+)?|\(click\)|onMouseDown|onmousedown|onPointerDown|@mousedown|on:mousedown)\s*=/;
  const ROLE = /^(?:button|link|tab|menuitem\w*|option|checkbox|radio|switch|treeitem|gridcell|row|slider|combobox|columnheader)$/;
  for (const f of sources.filter(isMarkup)) {
    for (const m of f.src.matchAll(/<([a-z][\w-]*)\b/g)) {
      if (!NONFOCUS.test(m[1])) continue;
      const t = tagAt(f.src, m.index), h = t.attrs.match(HANDLER);
      if (!h) continue;
      const a = t.attrs;
      const val = a.slice(h.index + h[0].length).trim().slice(0, 160);
      if (/^\{?\s*(?:\(\s*\w*\s*\)|\w+)\s*=>\s*\{?\s*\w+\.stopPropagation\(\)\s*;?\s*\}?\s*\}?/.test(val) || /@click\.(?:stop|self)\b|on:click\|self/.test(a) && !/=\s*["'][^"']*\w\(/.test(val.slice(0, 2))) continue;
      if (/backdrop|overlay|scrim|underlay|dimmer|\bmask\b|lightbox|(?:^|[\s_-])(?:modal|dialog|sheet|drawer)?[_-]*background\b|click-?outside/i.test(attrVal(a, 'className|class') ?? '') || /target\s*===?\s*\w+\.currentTarget|currentTarget\s*===?\s*\w+\.target/.test(val)
        || /^\{?\s*(?:this\.)?(?:props\.)?(?:handle|on)?(?:Background|Backdrop|Overlay|Outside|ClickOutside|Close|Dismiss|Hide)\w*\s*\}?$/i.test(val.split(/[\s>]/)[0].replace(/[{}]/g, '')) || /closer\b/.test(attrVal(a, 'className|class') ?? '')) continue;   // a pointer convenience; Escape closes for the keyboard
      if (/aria-hidden\s*=\s*\{?\s*["']?true/.test(a)) continue;
      const role = attrVal(a, 'role'), tab = attrVal(a, 'tabIndex|tabindex');
      const reach = tab != null && !/^-\d/.test(tab), keys = /(?:onKey(?:Down|Up|Press)|onkey(?:down|up)|@key(?:down|up)|on:key(?:down|up)|\(key(?:down|up)[\w.]*\))\s*=/.test(a);
      const tag = `<${m[1]}${role ? ` role="${role}"` : ''} ${h[0].trim().replace(/\s*=$/, '')}>`;
      if (/(?:mouse|pointer)down/i.test(h[0]) && !/(?:^|\s)(?:onClick|onclick|@click|v-on:click|on:click|\(click\))\s*=/.test(a)) { add('click-target', f, m.index, false, tag, 'a pointer-only handler (a drag handle, a scrubber, a canvas tool): fine for the gesture itself, as long as the same result has a keyboard path (arrow keys on a focusable control, a menu item).'); continue; }
      if (role && ROLE.test(role)) {
        if (!reach) add('click-target', f, m.index, !/^(?:gridcell|row|option|menuitem\w*|tab|treeitem|radio)$/.test(role), tag, /^(?:gridcell|row|option|menuitem\w*|tab|treeitem|radio)$/.test(role)
          ? `role="${role}" with no tabindex: fine inside a roving group that sets it from script (roving()); otherwise Tab never reaches it.`
          : `role="${role}" but no tabindex: a screen reader calls it a ${role}, and Tab never reaches it. Use a real <button>${role === 'link' ? ' or <a href>' : ''}.`);
        else if (!keys && !/^(?:option|gridcell|row|tab|menuitem\w*|treeitem)$/.test(role)) add('click-target', f, m.index, false, tag, `role="${role}" takes focus, but nothing handles Enter or Space: a keyboard user reaches it and can't press it. A real <button> does both for free.`);
        continue;
      }
      if (reach) { add('click-target', f, m.index, false, tag, 'focusable, but with no role: a screen reader announces a plain group, not something you can press. Use a <button> (or role="button" with Enter and Space).'); continue; }
      const inner = t.self ? '' : f.src.slice(t.end, t.end + 600);
      const close = inner.search(new RegExp(`</${m[1]}>`));
      if (/<(?:button|a\s[^>]*href|input|select|textarea|Link|NavLink|RouterLink|router-link|Button)\b/.test(close >= 0 ? inner.slice(0, close) : inner)) { add('click-target', f, m.index, false, tag, 'a click handler on a wrapper that holds real controls: fine if it only adds a larger pointer target for one of them (the keyboard uses the control); if it does something of its own, that thing has no keyboard path.'); continue; }
      add('click-target', f, m.index, true, tag, `a click handler on a <${m[1]}>: a keyboard can't reach it or press it, and a screen reader doesn't call it a button. Use <button type="button"> (or <a href> if it navigates); reset its styles if it must look plain.`);
    }
  }
}

// ---------- shortcuts: handlers, bindings and what they know ----------
/* global key handlers (document, window, body), their bodies, and every bound key in the project:
   plain handlers, react-hotkeys-hook, hotkeys-js, Mousetrap, tinykeys and this runtime's keys() */
const handlerBody = (f, at) => {
  const rest = f.src.slice(at, at + 200);
  const id = rest.match(/^\s*([\w$.]+)\s*[,)}]/)?.[1];
  if (id) { const name = id.split('.').pop(); return defsOf(f).get(name) ?? ''; }
  const b = f.src.indexOf('{', at); if (b < 0 || b - at > 200) return rest;
  return balanced(f.src, b);
};
function defsOf(f) {
  if (f.defs) return f.defs;
  const m = new Map();
  for (const x of f.src.matchAll(/(?:function\s+([\w$]+)\s*\(|(?:const|let|var)\s+([\w$]+)\s*=\s*(?:useCallback\(\s*)?(?:async\s*)?(?:\([^)]*\)|[\w$]+)\s*=>|^\s*(?:async\s+)?([\w$]+)\s*\([^)]*\)\s*\{|^\s*(?:(?:private|public|protected|readonly|static)\s+)*([\w$]+)\s*=\s*(?:[\w$.]+\(\s*)?(?:async\s*)?\(?[^()=]*\)?\s*(?::\s*[\w<>]+\s*)?=>)/gm)) {
    const name = x[1] ?? x[2] ?? x[3] ?? x[4], b = f.src.indexOf('{', x.index + x[0].length - 1);
    if (name && b >= 0 && b - x.index < 260 && !m.has(name)) m.set(name, f.src.slice(x.index, b + 2 + balanced(f.src, b).length));
  }
  return f.defs = m;
}
const CODE_KEY = { 32: ' ', 37: 'arrowleft', 38: 'arrowup', 39: 'arrowright', 40: 'arrowdown', 46: 'delete', 8: 'backspace', 191: '/', 13: 'enter', 27: 'escape' };
const keysTested = body => {
  const out = [];
  for (const m of body.matchAll(/\.(?:key|code)\s*(?:\.toLowerCase\(\)|\.toUpperCase\(\))?\s*===?\s*['"`]([^'"`]{1,12})['"`]|['"`]([^'"`]{1,12})['"`]\s*===?\s*[\w$.]+\.(?:key|code)\b|case\s+['"`]([^'"`]{1,12})['"`]\s*:|\.(?:keyCode|which)\s*===?\s*(\d+)/g)) {
    let k = m[1] ?? m[2] ?? m[3];
    if (m[4]) { const n = +m[4]; k = CODE_KEY[n] ?? (n >= 65 && n <= 90 ? String.fromCharCode(n + 32) : n >= 48 && n <= 57 ? String(n - 48) : null); }
    if (!k) continue;
    k = /^Key[A-Z]$/.test(k) ? k.slice(3).toLowerCase() : /^Digit\d$/.test(k) ? k.slice(5) : k === 'Space' || k === 'Spacebar' ? ' ' : k;
    out.push({ key: k.length === 1 ? k.toLowerCase() : k.toLowerCase(), at: m.index });
  }
  return out;
};
const isSingle = (k, ctx = '') => k.length === 1 && !/(?:ctrlKey|metaKey|altKey)\s*(?:&&|\))/.test(ctx);
const GUARD = /isContentEditable|contentEditable|\.tagName|\.nodeName|['"](?:INPUT|TEXTAREA|SELECT)['"]|(?:matches|closest)\(\s*['"`][^'"`]*(?:input|textarea|select|contenteditable|\[role=.?textbox)|instanceof\s+HTML(?:Input|TextArea|Select)Element|is(?:Typing|Editable|Input|TextField|FormField|EditableTarget|InputFocused|Writable\w*|TextInput\w*)\w*\s*\(|(?:typing|editable)Target|inputFocused|shouldIgnore\w*\(/i;
const IME = /isComposing|keyCode\s*===?\s*229|compositionstart|composing/;
const shortcutsOf = new Map();
function shortcutScan(f) {
  if (shortcutsOf.has(f)) return shortcutsOf.get(f);
  const list = [], globals = [];
  const GLOBAL_KEY = /\b(?:document|window|globalThis|self|document\.body|document\.documentElement)\s*\.\s*addEventListener\(\s*(?:['"](?:keydown|keyup|keypress)['"]|[\w$.]*KEY_?(?:DOWN|UP)\b)\s*,\s*|\b(?:document|window)\.onkey(?:down|up|press)\s*=\s*|useEventListener\(\s*(?:document|window)\s*,\s*['"]key(?:down|up)['"]\s*,\s*|<svelte:(?:window|document|body)\b[^>]*?\bon:?keydown\s*=\s*\{\s*/g;
  for (const m of f.src.matchAll(GLOBAL_KEY)) {
    const body = handlerBody(f, m.index + m[0].length);
    const tested = keysTested(body);
    globals.push({ at: m.index, body, tested, snippet: f.src.slice(m.index, m.index + 70).split('\n')[0] });
    tested.forEach((t, i) => {
      const near = body.slice(Math.max(0, t.at - 60), tested[i + 1]?.at ?? t.at + 300);          // this key's branch, up to the next key's test
      list.push({ key: t.key, single: isSingle(t.key, near.slice(0, 140)), at: m.index, body: near, guarded: GUARD.test(body), ime: IME.test(body), lib: null });
    });
  }
  const LIBS = [
    [/\buseHotkeys\(\s*['"`]([^'"`]+)['"`]/g, 'react-hotkeys-hook', true],
    [/\bhotkeys\(\s*['"`]([^'"`]+)['"`]/g, 'hotkeys-js', true],
    [/\bMousetrap\.bind\(\s*(?:\[([^\]]+)\]|['"`]([^'"`]+)['"`])/g, 'Mousetrap', true],
  ];
  for (const [re, lib, skipsFields] of LIBS) for (const m of f.src.matchAll(re)) {
    const call = f.src.slice(m.index, m.index + 500);
    const keysStr = (m[1] ?? m[2] ?? '').replace(/['"`\s]/g, '');
    const onFields = /enableOnFormTags\s*:\s*(?:true|\[)|enableOnContentEditable\s*:\s*true|filter\s*=\s*\(\)\s*=>\s*true/.test(call);
    for (const k of keysStr.split(/[,|]/).filter(Boolean)) {
      const last = k.split('+').pop().toLowerCase(), mods = k.toLowerCase().split('+').slice(0, -1);
      list.push({ key: k.toLowerCase(), single: last.length === 1 && !mods.some(x => /ctrl|control|meta|cmd|command|alt|option|mod/.test(x)), at: m.index, body: call, guarded: skipsFields && !onFields, ime: true, lib });
    }
  }
  for (const m of f.src.matchAll(/\b(tinykeys|createKeybindingsHandler|keys)\(\s*[\w$.]+\s*,\s*\{/g)) {
    const ff = m[1] === 'keys';
    if (ff && !RUNTIME.test(f.src)) continue;
    const obj = balanced(f.src, f.src.indexOf('{', m.index + m[1].length));
    for (const k of obj.matchAll(/(?:^\s*|[,{]\s*)['"`]([^'"`]+)['"`]\s*:/g)) for (const c of k[1].split(',').map(s => s.trim()).filter(Boolean)) {
      const last = c.split(/[+\s]/).pop().replace(/^Key/, '').toLowerCase(), mods = c.toLowerCase().split('+').slice(0, -1);
      const v = obj.slice(k.index + k[0].length, k.index + k[0].length + 400).split(/\n\s*['"`][^'"`]+['"`]\s*:/)[0];
      list.push({ key: c.toLowerCase(), single: last.length === 1 && !mods.some(x => /ctrl|control|meta|\$mod|mod|alt/.test(x)), at: m.index + k.index, body: v, guarded: ff, ime: ff, lib: ff ? 'focus-flow' : 'tinykeys' });
    }
  }
  const r = { list, globals };
  shortcutsOf.set(f, r);
  return r;
}

// 9. typing-guard: document shortcuts that fire while typing (or composing)
if (on('typing-guard')) for (const f of sources.filter(isCode)) {
  const { list } = shortcutScan(f), seen = new Set();
  for (const s of list) {
    if (!s.single || seen.has(s.at)) continue;
    if (!s.guarded) { seen.add(s.at); add('typing-guard', f, s.at, s.lib !== 'tinykeys', s.lib ? `${s.lib} "${s.key}"` : `document keydown "${s.key}"`, s.lib === 'tinykeys'
      ? `tinykeys fires in text fields too: typing "${s.key}" in a search box would run the shortcut. Return early when the event's target is an input, textarea, select or contenteditable.`
      : `a single-key shortcut ("${s.key}") on the whole page with no check for where the user is typing: typing it into a search field, a comment or a contenteditable runs the action instead. Return early when the target is an input, textarea, select or [contenteditable] (keys() does this), and while e.isComposing.`); continue; }
    if (!s.ime && !s.lib) { seen.add(s.at); add('typing-guard', f, s.at, false, `document keydown "${s.key}"`, 'fields are skipped, but not IME composition: while a Japanese, Chinese or Korean user is composing, keys reach this handler. Return early on e.isComposing (and keyCode 229).'); }
  }
}

// 10. single-key-off: single-character shortcuts with no way to turn them off or remap them (WCAG 2.1.4)
const allShortcuts = groups.map(g => ({ g, items: sources.filter(f => f.pkg === g && isCode(f)).flatMap(f => shortcutScan(f).list.map(s => ({ ...s, f }))) }));
const OFF = /shortcuts\(\s*\{\s*single|\bremap\s*\(|single-?keys?|(?:keyboard)?shortcuts?(?:Enabled|Disabled|Off|On)\b|(?:enable|disable|toggle)(?:Keyboard)?Shortcuts|hotkeysEnabled|keymap|keybindings?|customi[sz]e[\w\s-]{0,20}shortcuts?|shortcut[\w\s-]{0,20}(?:settings|preferences)|character key shortcuts/i;
if (on('single-key-off')) for (const { g, items } of allShortcuts) {
  const singles = items.filter(s => s.single && !/^(escape|enter|tab|arrow\w+|f\d+|delete|backspace|home|end|pageup|pagedown| )$/.test(s.key));
  if (!singles.length) continue;
  const ok = sources.some(f => f.pkg === g && (OFF.test(f.src) || /\bsheet\s*\(/.test(f.src) && RUNTIME.test(f.src)));
  if (!ok) { const s = singles[0]; add('single-key-off', s.f, s.at, true, `${singles.length} single-key shortcut${singles.length === 1 ? '' : 's'} (${[...new Set(singles.map(x => x.key))].slice(0, 6).join(', ')})`, 'single-character shortcuts with no way to turn them off or change them: speech-input users trigger them by talking, and anyone can by brushing a key (WCAG 2.1.4). Offer an off switch and remapping in settings or the ? sheet: shortcuts({ single: false }), remap(id, key).'); }
}

// 11. mod-key: ⌘ or Ctrl hard-coded for one platform
if (on('mod-key')) for (const f of sources.filter(isCode)) {
  const PLATFORM = /isMac|isApple|isOSX|platform|userAgent|navigator\.(?:platform|userAgentData)|\bMac\b|darwin|\$mod|\bmod\+|['"]mod['"]/i;
  for (const m of f.src.matchAll(/(?:on(?:Key(?:Down|Up)|keydown|keyup)\s*=\s*\{|addEventListener\(\s*['"]key(?:down|up)['"]\s*,\s*|@keydown(?:\.[\w.]+)?\s*=\s*["']|on:keydown\s*=\s*\{)/g)) {
    const body = handlerBody(f, m.index + m[0].length);
    if (!body) continue;
    const meta = /\.metaKey\b/.test(body), ctrl = /\.ctrlKey\b/.test(body);
    if (meta === ctrl || PLATFORM.test(body)) continue;
    const mk = body.search(meta ? /\.metaKey\b/ : /\.ctrlKey\b/), k = keysTested(body.slice(Math.max(0, mk - 60), mk + 120)).map(t => t.key).find(x => x.length === 1 || x === 'enter');
    if (meta) add('mod-key', f, m.index, true, `metaKey${k ? ` + ${k}` : ''} without ctrlKey`, 'the shortcut checks metaKey only: it works with ⌘ on a Mac and does nothing on Windows and Linux, where the same command is Ctrl. Accept (isMac ? e.metaKey : e.ctrlKey), or bind "mod+…" with keys().');
    else if (k && /^(?:k|s|enter|z|b|i|u|\/|\.|,|y|o|e|g|a|c|v|x)$/.test(k)) add('mod-key', f, m.index, true, `ctrlKey + ${k} without metaKey`, `the shortcut checks ctrlKey only: Mac users press ⌘${k === 'enter' ? '↵' : k.toUpperCase()} for this everywhere else, and Ctrl does something different there. Accept (isMac ? e.metaKey : e.ctrlKey), or bind "mod+${k}" with keys().`);
  }
  for (const [re, lib] of [[/\buseHotkeys\(\s*['"`]([^'"`]+)['"`]/g, 'react-hotkeys-hook'], [/\bhotkeys\(\s*['"`]([^'"`]+)['"`]/g, 'hotkeys-js'], [/\bMousetrap\.bind\(\s*['"`]([^'"`]+)['"`]/g, 'Mousetrap']]) for (const m of f.src.matchAll(re)) {
    const ks = m[1].toLowerCase().split(',').map(s => s.trim());
    const metaOnly = ks.some(k => /^(?:meta|cmd|command)\+/.test(k)) && !ks.some(k => /^(?:ctrl|control|mod)\+/.test(k));
    if (metaOnly) add('mod-key', f, m.index, true, `${lib} "${m[1]}"`, `bound to ⌘ only: Windows and Linux users get nothing. Bind ${lib === 'Mousetrap' ? '"mod+…"' : 'both ("meta+k, ctrl+k") or "mod+…"'}.`);
  }
  if (isMarkup(f) && !PLATFORM.test(f.src)) { const m = f.src.match(/>[^<]{0,20}⌘\s*[A-Z↵⏎\w][^<]{0,20}</); if (m) add('mod-key', f, m.index, false, clip(m[0].slice(1, -1)), 'a hint that always says ⌘: Windows and Linux users see a key they don\'t have. Render the chip per platform (format("mod+k") gives ⌘K or Ctrl+K).'); }
}

// 12. shortcut-hint: shortcuts nobody can discover
if (on('shortcut-hint')) for (const { g, items } of allShortcuts) {
  const real = items.filter(s => s.key !== 'escape' && s.key !== 'enter' && !/^arrow/.test(s.key) && s.key !== 'tab');
  if (!real.length) continue;
  const fs_ = sources.filter(f => f.pkg === g);
  const HINT = /<kbd\b|aria-keyshortcuts|\bhint\s*\(|<(?:Kbd|KeyboardShortcut|Shortcut|Hotkey|Keycap|KbdKey)\b|class(?:Name)?\s*=\s*["'`][^"'`]*\b(?:kbd|shortcut|hotkey|keycap)\b|data-hotkey|CommandShortcut|DropdownMenuShortcut|MenubarShortcut|ContextMenuShortcut/;
  const SHEET = /['"`](?:\?|shift\+\/|Shift\+Slash|shift\+slash)['"`]|\bsheet\s*\(|shortcuts?[\w\s-]{0,12}(?:dialog|modal|sheet|help|overlay|cheat|panel|list)/i;
  const s = real[0];
  if (!fs_.some(f => HINT.test(f.src))) add('shortcut-hint', s.f, s.at, true, `${real.length} shortcut${real.length === 1 ? '' : 's'}, no visible key anywhere`, 'shortcuts with nothing on screen that says they exist: no <kbd> chip in a menu, a tooltip or a button, no aria-keyshortcuts. Show each action\'s key where the action is (hint(el, "e", { tip: "Archive" })) and set aria-keyshortcuts so screen readers announce it.');
  else if (!fs_.some(f => SHEET.test(f.src))) add('shortcut-hint', s.f, s.at, false, 'no ? sheet', 'keys are hinted one by one, but there is no ? sheet listing what works where you are. Press ? → a dialog of the scoped shortcuts as kbd chips (sheet()).');
}

// 13. destructive-undo: a key that deletes, behind a confirm or with no undo
if (on('destructive-undo')) for (const f of sources.filter(isCode)) {
  const DESTROY = /\b(?:handle|on|do)?(?:delete|remove|archive|trash|destroy|discard|purge|erase)\w*\s*\(|\.(?:remove|delete|destroy)\s*\(\s*[\w$.]*\s*\)/i;
  const seen = new Set();
  for (const s of shortcutScan(f).list) {
    const last = s.key.split(/[ ,]/).pop().split('+').pop();
    if (seen.has(s.at + s.key) || !/^(?:delete|backspace|#|e|d|3|del|x)$/.test(last)) continue;
    const near = s.body;
    if (!DESTROY.test(near)) continue;
    seen.add(s.at + s.key);
    if (/\bconfirm\s*\(|window\.confirm|setConfirm\w*\(|openConfirm|showConfirm|ConfirmDialog|\.showModal\(/.test(near)) { add('destructive-undo', f, s.at, true, `"${s.key}" → confirm`, 'a keyboard delete behind a confirm dialog: the key becomes two presses and a dialog every time, and people learn to press through it. Do it at once and offer undo for a few seconds instead (undoable(do, undo, { say: "Deleted" })).'); continue; }
    if (!/undo|undoable|restore|revert|rollback/i.test(f.src)) add('destructive-undo', f, s.at, true, `"${s.key}" deletes, no undo`, `"${s.key}" removes something at once and nothing can bring it back: one stray key loses work. Keep it reversible for ~5 s with undo, say so ("Deleted · Press Z to undo"), and bind z to take it back (undoable()).`);
  }
}

// 14. global-prevent: Space or arrows swallowed on the whole page
if (on('global-prevent')) for (const f of sources.filter(isCode)) for (const h of shortcutScan(f).globals) {
  const hit = h.tested.find(t => t.key === ' ' || /^arrow/.test(t.key));
  if (!hit || !/preventDefault\s*\(/.test(h.body)) continue;
  const w = h.body.slice(Math.max(0, hit.at - 40), hit.at + 300);
  if (!/preventDefault\s*\(/.test(w)) continue;
  if (/\.target\b|activeElement|closest\(|\.contains\(|isContentEditable|tagName|currentTarget/.test(h.body)) continue;
  add('global-prevent', f, h.at, true, h.snippet, `preventDefault on ${hit.key === ' ' ? 'Space' : 'the arrow keys'} for the whole page: the page no longer scrolls, ${hit.key === ' ' ? 'buttons and checkboxes stop pressing' : 'selects, sliders, radio groups and text carets stop moving'}, and a screen reader's keys go nowhere. Bind it on the element that owns it (the list, the canvas), or return early unless the target is yours.`);
}

// ---------- report ----------
const sure = found.filter(x => x.sure).length, unsure = found.filter(x => !x.sure).length;
const router = [...new Set([...routeFacts.values()].filter(Boolean))].join(', ') || 'none';
const skips = [...skipFacts.values()].filter(Boolean), skipFact = !skips.length ? 'no shell found' : skips.every(s => s === 'yes') ? 'yes' : skips.some(s => s === 'yes') ? 'some packages' : 'no';
const runtime = sources.some(f => RUNTIME.test(f.src));
if (opt.json) {
  console.log(JSON.stringify({ files: sources.length, router, skipLink: skipFact, runtime, findings: found }, null, 2));
} else {
  console.log(`Scanned ${sources.length} files.  router: ${router} · skip link: ${skipFact} · focus-flow runtime: ${runtime ? 'yes' : 'no'}\n`);
  for (const r of RULES) {
    const list = found.filter(x => x.rule === r).sort((a, b) => b.sure - a.sure || a.file.localeCompare(b.file) || a.line - b.line);
    if (!list.length) continue;
    console.log(`■ ${r}  ${list.filter(x => x.sure).length} ✗ · ${list.filter(x => !x.sure).length} ?`);
    const folded = new Set();
    for (const x of list) {
      const same = list.filter(y => !y.sure && !x.sure && y.file === x.file && y.msg === x.msg);
      if (!opt.all && !x.sure && same.length > 3) {
        if (folded.has(x.file + x.msg)) continue; folded.add(x.file + x.msg);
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
