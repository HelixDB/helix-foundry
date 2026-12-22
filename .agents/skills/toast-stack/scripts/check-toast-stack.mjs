#!/usr/bin/env node
// check-toast-stack.mjs — find the toasts that get in the way: toasts no screen reader hears (no
// aria-live, no role="status"), timeouts that close a toast while it is being read (no pause on hover,
// focus or a hidden tab), confirm() and "Are you sure?" dialogs in front of actions an Undo would cover,
// toasts that steal focus, stacks with no limit, the same message toasted once per item in a loop or on
// every tick, and toast motion with no reduced-motion path.
//
// Zero dependencies. Heuristic, not a parser: treat the output as a first pass that a human
// (or Claude) confirms in context.
//
//   node check-toast-stack.mjs [dirs…] [--only rule,rule] [--json] [--check]
//
// --only    run some rules: live-region, fixed-timeout, confirm-dialog, focus-steal, no-limit,
//           toast-loop, reduced-motion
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
const RULES = ['live-region', 'fixed-timeout', 'confirm-dialog', 'focus-steal', 'no-limit', 'toast-loop', 'reduced-motion'];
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
    if (/\.min\.|\.d\.ts$|\.test\.|\.spec\.|\.stories\./.test(base) || /^toast-stack\.(js|css)$|^check-toast-stack\.mjs$/.test(base)) return;
    const src = fs.readFileSync(p, 'utf8');
    if (src.length > 600_000 || src.split('\n', 5).some(l => l.length > 3000)) return;   // bundles, minified
    files.push({ file: p, ext, src, style: STYLE.has(ext), code: uncomment(src, ext) });
  }
}

// ---------- helpers ----------
const lineAt = (src, i) => { let n = 1; for (let k = 0; k < i && k < src.length; k++) if (src.charCodeAt(k) === 10) n++; return n; };
const clip = s => { s = s.replace(/\s+/g, ' ').trim(); return s.length > 70 ? s.slice(0, 67) + '…' : s; };
/* comments blanked out (offsets kept), so commented-out code is never reported */
function uncomment(src, ext) {
  const blank = m => m.replace(/[^\n]/g, ' ');
  let s = src.replace(/\/\*[\s\S]*?\*\//g, blank).replace(/<!--[\s\S]*?-->/g, blank);
  if (!STYLE.has(ext) || ext === '.scss' || ext === '.less') s = s.replace(/(^|[^:"'`\\])\/\/[^\n]*/g, (m, p) => p + blank(m.slice(p.length)));
  return s;
}
/* text between the bracket at i and its partner, skipping strings */
function balanced(src, i) {
  const open = src[i], close = { '(': ')', '{': '}', '[': ']' }[open];
  let depth = 0;
  for (let k = i; k < src.length; k++) {
    const c = src[k];
    if (c === '"' || c === "'" || c === '`') { for (k++; k < src.length && src[k] !== c; k++) if (src[k] === '\\') k++; continue; }
    if (c === open) depth++;
    else if (c === close && --depth === 0) return src.slice(i + 1, k);
  }
  return src.slice(i + 1);
}

const TOAST = /toast|snack-?bar|notification|notifier|flash-?(message|msg|notice)|growl/i;
const LIB = /from\s+["'](sonner|svelte-sonner|vue-sonner|react-hot-toast|react-toastify|notistack|@radix-ui\/react-toast|radix-vue|reka-ui|vue-toastification|vue3-toastify|svelte-french-toast|@zag-js\/toast|@ark-ui\/[\w-]+|@chakra-ui\/[\w-]+|@mantine\/notifications|antd|@mui\/material[\w/-]*|@mui\/joy[\w/-]*|primevue\/[\w-]+|ngx-toastr|@angular\/material\/snack-bar|@shopify\/polaris|@heroui\/[\w-]+|@nextui-org\/[\w-]+|@headlessui\/react|[\w@./-]*vue-toast(ed|ification)?|[\w./-]*toast-stack(\.js)?)["']|require\(\s*["'](react-toastify|react-hot-toast|notistack|sonner|toastr|notyf|izitoast)["']\)|\btoastr\.\w+\(|\bnew Notyf\(|\biziToast\.\w+\(|\bToastify\(\{/;
const CALL = /\b(toast(?:\.(?:success|error|info|warning|warn|message|loading|promise|custom))?|notify|showToast|addToast|pushToast|createToast|enqueueSnackbar|showNotification|showSnackbar|message\.(?:success|error|info|warning|warn|loading)|notification\.(?:open|success|error|info|warning)|\$toast(?:\.\w+)?|snackbar\.(?:open|show)|toastr\.\w+)\s*\(/g;
const LIVE = /aria-live|role\s*[=:]\s*\{?\s*["'`](status|alert|log)["'`]|setAttribute\(\s*["']role["']\s*,\s*["'](status|alert|log)["']|setAttribute\(\s*["']aria-live["']/;
const REDUCE = /prefers-reduced-motion|useReducedMotion|reducedMotion|usePrefersReducedMotion|matchMedia\([^)]*reduce|motion-reduce:|motion-safe:/;
const PERMANENT = /permanent|can(?:'|’|no)?t be undone|cannot be undone|irreversibl|forever|for good|no way back|all data will be lost/i;
const REVERSIBLE = /\b(archiv\w*|remov\w*|hid(e|ing)|mark\w*|mov(e|ing)|unsubscrib\w*|mut(e|ing)|unpin\w*|unfollow\w*|clear\w*|discard\w*|trash\w*|dismiss\w*)\b/i;
const DELETE = /\b(delet\w*|leave|leaving|disconnect\w*|revok\w*|reset\w*)\b/i;

opt.dirs.forEach(walk);
const libAnywhere = files.map(f => (f.src.match(LIB) || [])[0]).find(Boolean);
const libName = libAnywhere ? (libAnywhere.match(/["']([^"']+)["']/)?.[1] ?? libAnywhere) : null;
const reduceAnywhere = files.some(f => REDUCE.test(f.src));
const liveAnywhere = files.some(f => TOAST.test(f.src) && LIVE.test(f.code));
const isToastFile = f => TOAST.test(path.basename(f.file)) || /(function|const|class)\s+\w*(Toast|Snackbar|Notification|Notifier)\w*\b/.test(f.code)
  || /(class(Name)?|id)\s*=\s*\{?\s*["'`][^"'`]*(toast|snack-?bar|notification)/i.test(f.code);

// ---------- findings ----------
const found = [];
const add = (rule, f, idx, sure, snippet, msg) => found.push({ rule, file: f.file, line: lineAt(f.src, idx), sure, snippet: clip(snippet), msg });

for (const f of files) {
  const { code, src } = f;
  const usesLib = LIB.test(src);
  const toastFile = isToastFile(f);

  // ----- live-region: toast markup with no aria-live / role="status" -----
  if (on('live-region') && !f.style && !usesLib) {
    const tags = [...code.matchAll(/<([A-Za-z][\w.-]*)\b[^>]*?\b(?:class|className|id|:class)\s*=\s*\{?\s*["'`]([^"'`]*)["'`][^>]*>/g)].filter(m => /^(toasts?|snack-?bars?|notifications?|growl|flash-(message|msg))([-_](container|list|item|stack|region|wrapper|root|viewport|toast|message|content|popup))?$/i.test(m[2].trim().split(/\s+/)[0]) || /(^|[\s"'`])(toast|snack-?bar)([\s_-]|$)/i.test(m[2]));
    const created = [...code.matchAll(/\.(className|id)\s*=\s*["'`]([^"'`]*(toast|snack-?bar|notification)[^"'`]*)["'`]|classList\.add\(\s*["'`]([^"'`]*(toast|snack-?bar|notification)[^"'`]*)["'`]/gi)];
    const hit = tags[0] ?? created[0];
    if (hit && !LIVE.test(code)) {
      const snippet = tags[0] ? `<${tags[0][1]} class="${tags[0][2].trim()}">` : clip(hit[0]);
      add('live-region', f, hit.index, !liveAnywhere, snippet, liveAnywhere
        ? 'toast markup with no live region here; another file has one. Check this toast is rendered inside it, or a screen reader never hears it.'
        : 'a toast no screen reader hears: no aria-live, role="status" or role="alert". Render toasts into a live region that exists before the first one (role="status" for success and info, role="alert" for errors), or use createToaster().');
    }
    for (const m of code.matchAll(/<[A-Za-z][^>]*\brole\s*=\s*\{?\s*["'`]alert["'`][^>]*>/g)) {
      const tag = m[0];
      if (/(toast|snack|notif)/i.test(tag) && !/\?|error|danger|destructive|severity|variant|type/i.test(tag))
        add('live-region', f, m.index, false, clip(tag), 'role="alert" on every toast: each one interrupts what the screen reader is saying, even a "Saved". Use role="status" (polite) and keep alert for errors and warnings.');
    }
  }

  if (f.style) {
    // ----- reduced motion (per stylesheet, with toast motion) -----
    continue;
  }

  // ----- fixed-timeout: a toast closed by a timer that never pauses -----
  if (on('fixed-timeout')) {
    const hover = /onMouseEnter|onPointerEnter|onMouseOver|mouseenter|pointerenter|mouseover|@mouseenter|on:mouseenter|onmouseenter|pauseOnHover(?!\s*[=:]\s*\{?\s*false)/.test(code);
    const focus = /onFocus|focusin|@focus|on:focus|onfocus|addEventListener\(\s*["']focus/.test(code);
    const hidden = /visibilitychange|document\.hidden|visibilityState|pauseOnFocusLoss(?!\s*[=:]\s*\{?\s*false)/.test(code);
    for (const m of code.matchAll(/\bsetTimeout\s*\(/g)) {
      const args = balanced(code, m.index + m[0].length - 1), around = code.slice(Math.max(0, m.index - 400), m.index + 40);
      const closes = /remove|hide|dismiss|close|filter|splice|shift\(\)|(?:set\w*(?:Visible|Show|Open|Shown|Toasts?|Notifications?|Snack\w*|Message))\s*\(\s*(false|null|\[\]|\w+\s*=>)|display\s*=\s*["']none|classList\.remove/i.test(args);
      if (!closes || !(TOAST.test(args) || (toastFile && (TOAST.test(path.basename(f.file)) || TOAST.test(around))))) continue;
      const delay = (args.match(/,\s*(\d[\d_]*)\s*\)?\s*$/) || [])[1]?.replace(/_/g, '');
      const short = delay && +delay < 4000 ? ` ${delay} ms is also shorter than most people read a sentence in; scale it with the text (readTime: about 55 ms a character, 4–10 s).` : '';
      const missing = [!hover && 'hover', !focus && 'focus', !hidden && 'a hidden tab'].filter(Boolean);
      if (usesLib && /\.dismiss\(|\.remove\(|closeSnackbar|toast\.done/.test(args)) add('fixed-timeout', f, m.index, false, `setTimeout(…${delay ? ', ' + delay : ''}) dismisses a toast`, `your own timer dismisses a toast, past the library's pause on hover and focus. If it reports the end of some work, update the toast in place (loading → success) instead.${short}`);
      else if (!hover && !focus) add('fixed-timeout', f, m.index, true, `setTimeout(…${delay ? ', ' + delay : ''}) closes a toast`, `a fixed timer closes the toast even while someone is reading it or has moved to its button. Pause it on hover and focus and while the tab is hidden, and run it only while the toast is in front (createToaster does).${short}`);
      else if (missing.length) add('fixed-timeout', f, m.index, false, `setTimeout(…${delay ? ', ' + delay : ''}) closes a toast`, `the timer pauses, but not on ${missing.join(' or ')}. A toast that closes while the tab is in the background was never seen.${short}`);
      else if (short) add('fixed-timeout', f, m.index, false, `setTimeout(…, ${delay})`, short.trim());
    }
    // library durations that are too short to read, or that turn the pause off
    for (const m of code.matchAll(/\b(duration|autoClose|autoHideDuration|timeout|delay)\s*[:=]\s*\{?\s*(\d[\d_]*)\b/g)) {
      const ms = +m[2].replace(/_/g, ''), ctx = code.slice(Math.max(0, m.index - 300), m.index + 40);
      if (ms > 0 && ms < 3000 && (CALL.test(ctx) || /<(Toaster|ToastContainer|Snackbar|SnackbarProvider|Toast)\b/.test(ctx) || (TOAST.test(ctx) && toastFile))) {
        CALL.lastIndex = 0;
        add('fixed-timeout', f, m.index, false, `${m[1]}: ${ms}`, `${ms} ms is shorter than most people read a toast in. Let the text set it: about 55 ms a character, 4 s at least, errors half again.`);
      }
      CALL.lastIndex = 0;
    }
    for (const m of code.matchAll(/\b(pauseOnHover|pauseOnFocusLoss|pauseWhenPageIsHidden)\s*[=:]\s*\{?\s*false\}?/g))
      add('fixed-timeout', f, m.index, true, m[0], `${m[1]}={false} lets a toast close under the pointer or while its tab is hidden. Remove it.`);
  }

  // ----- confirm-dialog: "Are you sure?" in front of something an Undo would cover -----
  if (on('confirm-dialog')) {
    /* what the dialog guards, from its own words first and the code right after it second */
    const verdict = (msg, ctx, sure) => {
      if (PERMANENT.test(msg + ' ' + ctx)) return null;
      for (const text of [msg, ctx]) {
        if (REVERSIBLE.test(text)) return { sure, verb: text.match(REVERSIBLE)[0] };
        if (DELETE.test(text)) return { sure: false, verb: text.match(DELETE)[0] };
      }
      return { sure: false, verb: '' };
    };
    const own = /import\s*\{[^}]*\bconfirm\b[^}]*\}|(?:const|let|var)\s*\{[^}]*\bconfirm\b[^}]*\}\s*=|function\s+confirm\s*\(|(?:const|let|var)\s+confirm\s*=/.test(code);   // a confirm() of its own (interaction-states', a dialog hook)
    for (const m of code.matchAll(/(?<![\w$.])(?:window\.)?confirm\s*\(/g)) {
      if (/function\s+$|\bconst\s+$|\blet\s+$/.test(code.slice(Math.max(0, m.index - 12), m.index)) || (own && !m[0].startsWith('window'))) continue;
      const arg = balanced(code, m.index + m[0].length - 1), after = code.slice(m.index + m[0].length + arg.length + 1);
      if (/^\s*(:\s*[^={;]+)?\{/.test(after) && !/^\s*\{\s*[\w"']+\s*:/.test(after)) continue;   // a method called confirm, being defined
      const v = verdict(arg, after.slice(0, 160).split(/\n\s*\n|\bfunction\b|\n\s*(async\s+)?[\w$]+\s*\([^)]*\)\s*\{/)[0], true);   // its own words, then the statement it guards
      if (!v) continue;
      add('confirm-dialog', f, m.index, v.sure, `confirm(${clip(arg).slice(0, 50)})`, v.verb
        ? `a blocking confirm() before “${v.verb}”. If it can be undone, do it at once and show an Undo toast (undoable()); keep a confirmation for what is really permanent, and then in place (interaction-states' two-step button), not a browser dialog.`
        : 'a blocking confirm() dialog. If the action can be undone, do it at once and offer Undo instead; if it can\'t, say so in the dialog ("This can\'t be undone").');
    }
    for (const m of code.matchAll(/(?:["'`>]|^)\s*([^"'`<>\n]{0,40}\bare you sure\b[^"'`<>\n]{0,120})/gim)) {
      if (/confirm\s*\($/.test(code.slice(Math.max(0, m.index - 20), m.index).trim())) continue;   // already reported as confirm()
      const v = verdict(m[1], code.slice(m.index + m[0].length, m.index + m[0].length + 250), true);
      if (!v || !v.verb) continue;                                   // "Are you sure you want to sign in?" guards nothing destructive
      add('confirm-dialog', f, m.index, v.sure && !!v.verb, `"${clip(m[1])}"`, v.verb
        ? `an "Are you sure?" step before “${v.verb}”, which can be undone. Do it at once and show an Undo toast; nobody reads the dialog by the tenth time, but everyone finds Undo when they need it.`
        : 'an "Are you sure?" dialog. If this action can be undone, replace the dialog with an Undo toast; if it can\'t, keep it and say what is lost.');
    }
  }

  // ----- focus-steal: a toast that takes focus when it appears -----
  if (on('focus-steal') && (toastFile || TOAST.test(code))) {
    for (const m of code.matchAll(/\b(autoFocus|autofocus)\b(?!\s*[=:]\s*\{?\s*false)/g)) {
      const tag = code.slice(code.lastIndexOf('<', m.index), m.index + 80);
      const block = code.slice(Math.max(0, m.index - 800), m.index);
      if (/(toast|snack|notif)/i.test(tag) || (toastFile && !/<(dialog|Dialog|form|input|Modal)/.test(block.slice(-300))))
        add('focus-steal', f, m.index, /(toast|snack|notif)/i.test(tag) || TOAST.test(path.basename(f.file)), m[0], 'autofocus in a toast pulls the keyboard and screen reader away from what the user was doing. Leave focus where it is; offer a hotkey to the stack (F8) instead.');
    }
    for (const m of code.matchAll(/\.focus\s*\(/g)) {
      const before = code.slice(Math.max(0, m.index - 600), m.index), line = code.slice(code.lastIndexOf('\n', m.index) + 1, m.index + 20);
      if (/keydown|keyup|onKeyDown|onKeyUp|hotkey|shortcut|\bkey\s*===?|e\.code|Escape|returnFocus|restoreFocus|previous|prev\w*\.focus|back\w*\.focus|trigger/i.test(before.slice(-260) + line)) continue;
      const near = /toast|snack|notif/i.test(line) || (TOAST.test(path.basename(f.file)) && /(useEffect|onMount|mounted|componentDidMount|connectedCallback|show|open|add|push|enqueue|append)/.test(before.slice(-300)));
      const afterCall = (CALL.lastIndex = 0, CALL.test(before.slice(-240)));
      CALL.lastIndex = 0;
      if (near || afterCall) add('focus-steal', f, m.index, true, clip(line.trim()), 'focus moves to the toast when it appears: the user loses their place (and their typing) for a message they may not need. Never focus a toast on show; let a hotkey jump to the stack and Escape go back.');
    }
    for (const m of code.matchAll(/<[A-Za-z][^>]*\brole\s*=\s*\{?\s*["'`]alertdialog["'`][^>]*>/g))
      if (/(toast|snack|notif)/i.test(m[0])) add('focus-steal', f, m.index, true, clip(m[0]), 'a toast with role="alertdialog" is a dialog: it takes focus. Use role="status" (or alert for errors) and leave focus alone.');
  }

  // ----- no-limit: stacks that grow without bound -----
  if (on('no-limit')) {
    const limited = /\.slice\(\s*-?\s*\d|\.slice\(\s*0\s*,|\.slice\(\s*-\w|length\s*>=?\s*\w|MAX_|\bmax\w*\s*[:=]|\blimit\b|visibleToasts|maxSnack|maxCount|maxToasts|\.shift\(\)|splice\(\s*0/i;
    const pushes = [...code.matchAll(/\b(set(?:Toasts?|Notifications?|Snack\w*|Messages|Alerts|Flash\w*))\s*\(\s*\(?\s*(\w+)\s*\)?\s*=>\s*\[\s*\.\.\.\2\s*,|\[\s*\.\.\.(toasts?|notifications?|snacks?|snackbars?|this\.toasts|state\.toasts|messages)\s*,|\b(toasts?|notifications?|snackbars?|this\.toasts|state\.toasts|queue)\.(push|unshift)\s*\(/gi)];
    if (pushes.length && !limited.test(code) && (toastFile || pushes.some(p => /toast|notif|snack/i.test(p[0]))))
      add('no-limit', f, pushes[0].index, true, clip(pushes[0][0]), 'toasts are added to a list that never caps: a burst covers the screen. Show three at most, stacked behind the newest (max: 3), and let the rest wait.');
    for (const m of code.matchAll(/<ToastContainer\b[^>]*>/g)) if (!/\blimit\s*=/.test(m[0]))
      add('no-limit', f, m.index, true, clip(m[0]), 'react-toastify shows every toast at once by default. Add limit={3}.');
    if (/from\s+["']react-hot-toast["']/.test(src)) for (const m of code.matchAll(/<Toaster\b[^>]*>/g)) if (!/useToasterStore/.test(src))
      add('no-limit', f, m.index, false, clip(m[0]), 'react-hot-toast has no visible limit. Dismiss beyond three with useToasterStore(), or merge repeats with an id.');
    for (const t of code.matchAll(/<(Toaster|ToastContainer|SnackbarProvider|Notifications)\b[^>]*>|\b(message|notification|toast)\.config\(\s*\{[^}]*\}/g))
      for (const m of t[0].matchAll(/\b(visibleToasts|maxSnack|maxCount|maxToasts|limit)\s*[=:]\s*\{?\s*(\d+)/g)) if (+m[2] > 5)
        add('no-limit', f, t.index, false, m[0], `${m[2]} toasts at once is a wall of text. Three, stacked, with the rest a hover away.`);
    for (const m of code.matchAll(/<Toaster\b[^>]*\bexpand(\s*=\s*\{?\s*true)?[\s/>]/g))
      add('no-limit', f, m.index, false, 'expand', 'the stack is always fanned out, so it covers the page. Let hover and focus fan it out instead.');
  }

  // ----- toast-loop: one toast per item, or the same toast on every tick -----
  if (on('toast-loop')) {
    const loops = [];                                               // [kind, index of the body in code, body]
    for (const m of code.matchAll(/\b(for|while)\s*\(/g)) {
      const head = balanced(code, m.index + m[0].length - 1), at = m.index + m[0].length + head.length, b = code.slice(at).match(/^\)\s*\{/);
      if (b) loops.push(['loop', at + b[0].length, balanced(code, at + b[0].length - 1)]);
    }
    for (const m of code.matchAll(/\.(forEach|map|flatMap|each)\s*\(/g)) {
      const body = balanced(code, m.index + m[0].length - 1), head = body.match(/^\s*(async\s+)?(\([^)]*\)|[\w$]+)\s*=>\s*\{?|^\s*(async\s+)?function\s*\w*\s*\([^)]*\)\s*\{/);
      if (head) loops.push(['.' + m[1], m.index + m[0].length + head[0].length, body.slice(head[0].length)]);
    }
    for (const m of code.matchAll(/\b(setInterval)\s*\(|addEventListener\(\s*["'](scroll|resize|input|mousemove|pointermove)["']\s*,/g)) {
      const open = m[0].endsWith('(') ? m.index + m[0].length - 1 : code.indexOf('(', m.index);
      const body = m[1] ? balanced(code, open) : code.slice(m.index + m[0].length, m.index + m[0].length + 400);
      const head = body.match(/^\s*(async\s+)?(\([^)]*\)|[\w$]+)\s*=>\s*\{?|^\s*(async\s+)?function\s*\w*\s*\([^)]*\)\s*\{/);
      if (head) loops.push([m[1] ?? m[2], (m[1] ? open + 1 : m.index + m[0].length) + head[0].length, body.slice(head[0].length)]);
    }
    /* a toast inside a function the loop only creates (a row's onClick, an action's perform) is not called per item */
    const deferred = (body, i) => {
      for (const a of body.slice(0, i).matchAll(/=>|\bfunction\b/g)) {
        let d = 0, k = a.index, block = false;
        for (; k < body.length; k++) {
          const c = body[k];
          if ('([{'.includes(c)) { d++; if (c === '{' && d === 1) block = true; }
          else if (')]}'.includes(c)) { if (--d < 0 || (block && d === 0 && c === '}')) break; }
          else if ((c === ',' || c === ';') && d === 0 && !block) break;
        }
        if (k > i) return true;
      }
      return false;
    };
    const seen = new Set();
    for (const [kind, at, body] of loops) {
      for (const c of body.matchAll(CALL)) {
        const idx = at + c.index;
        if (seen.has(idx) || deferred(body, c.index)) continue;
        seen.add(idx);
        const args = balanced(body, c.index + c[0].length - 1), keyed = /\b(id|toastId|key)\s*:/.test(args);
        if (kind === 'loop' || kind.startsWith('.')) add('toast-loop', f, idx, true, `${kind}(…) { ${c[0]}… }`, 'one toast per item: twelve files, twelve toasts. Toast once with the count after the loop ("Deleted 12 files", with one Undo), or give them one id so repeats merge.');
        else if (!keyed && !/clearInterval/.test(body)) add('toast-loop', f, idx, kind === 'setInterval', `${kind}(…) → ${c[0]}…`, 'the same toast on every tick or event stacks copies of one message. Give it an id so it updates in place (or merges with a count), and toast only when the state changes.');
        break;
      }
    }
  }

  // ----- reduced motion: hand-written toast animation with no reduced-motion path in this file -----
  if (on('reduced-motion') && toastFile && reduceAnywhere && !REDUCE.test(src)) {
    const js = code.match(/\.animate\s*\(\s*[[{]/);
    if (js) add('reduced-motion', f, js.index, false, js[0], 'Web Animations ignore the CSS prefers-reduced-motion rule. Check matchMedia("(prefers-reduced-motion: reduce)") here and fade in place instead.');
  }
}

// ---------- reduced motion (project) ----------
const motion = f => {
  const css = f.style ? f.code : [...f.code.matchAll(/<style[^>]*>([\s\S]*?)<\/style>/gi)].map(m => m[1]).join('\n');
  if ([...css.matchAll(/([^{}]+)\{([^{}]*)\}/g)].some(m => TOAST.test(m[1]) && /transition|animation/.test(m[2]))) return true;
  return !f.style && isToastFile(f) && /\.animate\s*\(|@keyframes|\banimation\s*:|transition\s*:|framer-motion|motion\/react|animate-in|slide-in|transition:(fly|slide|scale|fade)|<Transition(Group)?\b|<transition(-group)?\b/.test(f.code);
};
if (on('reduced-motion') && !reduceAnywhere) {
  const moving = files.filter(motion);
  if (moving.length) {
    found.push({ rule: 'reduced-motion', file: '(project)', line: 0, sure: true, snippet: `${moving.length} file${moving.length > 1 ? 's animate' : ' animates'} toasts, none checks prefers-reduced-motion`, msg: `e.g. ${moving[0].file}. Under prefers-reduced-motion: reduce, toasts fade in place (150 ms): nothing slides, scales or fans out. CSS: @media (prefers-reduced-motion: reduce); JS: check matchMedia before el.animate(); Tailwind: motion-reduce:.` });
    for (const g of moving.slice(0, 12)) found.push({ rule: 'reduced-motion', file: g.file, line: 0, sure: true, snippet: 'animates toasts', msg: '' });
  }
}

// ---------- report ----------
const sure = found.filter(x => x.sure && x.msg).length, unsure = found.filter(x => !x.sure).length;
if (opt.json) {
  console.log(JSON.stringify({ files: files.length, library: libName, reducedMotion: reduceAnywhere, liveRegion: liveAnywhere, findings: found }, null, 2));
} else {
  console.log(`Scanned ${files.length} files.  toast library: ${libName ?? 'none'} · live region: ${liveAnywhere ? 'yes' : libName ? 'the library\'s' : 'no'} · prefers-reduced-motion handled: ${reduceAnywhere ? 'yes' : 'no'}\n`);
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
