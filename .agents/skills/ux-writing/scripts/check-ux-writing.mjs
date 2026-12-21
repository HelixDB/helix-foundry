#!/usr/bin/env node
// check-ux-writing.mjs — find the interface copy that makes people guess: buttons and links that
// say "OK", "Submit", "Yes" or "Click here" instead of what happens, "Are you sure?" dialogs,
// errors that say "Something went wrong" or "Invalid input" (or show error.message and API codes)
// with no way out, Title Case buttons and headings, "please" in controls, one thing called by two
// names ("Log in" here, "Sign in" there), numbers spelled out, "file(s)" plurals, and words that
// exclude. Reads JSX/TSX, Vue, Svelte, Astro, HTML and English locale files (en.json and friends).
//
// Zero dependencies; the rules themselves live in ux-writing.js beside this file (copy both).
// Heuristic, not a parser: treat the output as a first pass that a human (or Claude) confirms in
// context.
//
//   node check-ux-writing.mjs [dirs…] [--only rule,rule] [--json] [--check] [--all]
//
// --only    run some rules: vague, are-you-sure, errors, title-case, please, terms, numerals,
//           inclusive, plural, tone
// --json    machine-readable output
// --check   exit 1 when there are ✗ findings (for CI / pre-commit)
// --all     list every ? finding instead of folding them per file
//
// Reads ux-writing.json at a scanned root (a glossary: { "terms": { "sign in": ["log in"] },
// "names": ["Acme"], "ignore": ["src/legal/**"] }) and ui-casing.json (its names, and roles whose
// casing isn't Sentence case are left alone).

import fs from 'node:fs';
import path from 'node:path';
import { lint, glossary, TERMS } from './ux-writing.js';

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
const RULES = ['vague', 'are-you-sure', 'errors', 'title-case', 'please', 'terms', 'numerals', 'inclusive', 'plural', 'tone'];
const on = r => !opt.only || opt.only.has(r);
// the linter's findings, grouped into the checker's rules
const GROUP = { 'vague-button': 'vague', 'vague-link': 'vague', 'vague-toast': 'vague', 'are-you-sure': 'are-you-sure', 'generic-error': 'errors', blame: 'errors',
  'no-fix': 'errors', exclamation: 'errors', 'title-case': 'title-case', please: 'please', terms: 'terms', numerals: 'numerals', inclusive: 'inclusive',
  plural: 'plural', contractions: 'tone', 'front-load': 'tone', length: 'tone', placeholder: 'tone' };

// ---------- config: the glossary and the casing rule ----------
const readJson = f => { try { return JSON.parse(fs.readFileSync(f, 'utf8')); } catch { return null; } };
const up = (dir, name) => { let d = path.resolve(dir); for (let i = 0; i < 6; i++) { const f = path.join(d, name); if (fs.existsSync(f)) return f; const p = path.dirname(d); if (p === d) break; d = p; } return null; };
const cfgFile = opt.dirs.map(d => up(d, 'ux-writing.json')).find(Boolean), cfg = cfgFile ? readJson(cfgFile) ?? {} : {};
const casingFile = opt.dirs.map(d => up(d, 'ui-casing.json')).find(Boolean), casing = casingFile ? readJson(casingFile) ?? {} : {};
const names = [...(cfg.names ?? []), ...(casing.names ?? [])];
const glossed = cfg.terms ?? null;                                     // a glossary: every banned variant is a miss
const sentenceFor = role => { const r = casing.roles?.[role === 'button' ? 'button' : role] ?? casing.default ?? 'sentence'; return /sentence/i.test(r); };
const globRe = g => new RegExp('^' + g.split('**').map(p => p.split('*').map(s => s.replace(/[.+?^${}()|[\]\\]/g, '\\$&')).join('[^/]*')).join('.*') + '$');
const ignore = [...(cfg.ignore ?? []), ...(casing.ignore ?? [])].map(globRe);

// ---------- file walk ----------
const SKIP_DIRS = new Set(['node_modules', '.git', 'dist', 'build', '.next', 'out', 'coverage', 'vendor', '.svelte-kit',
  '.nuxt', '.turbo', '.cache', '.output', '.vercel', '__snapshots__', '__tests__', '__mocks__', 'storybook-static', 'fixtures', '__fixtures__', '__stories__', 'stories', 'test', 'tests', 'e2e', 'cypress', 'playwright', 'mocks', 'seeds', 'seed', 'dev-seeder']);
const CODE = new Set(['.html', '.htm', '.jsx', '.tsx', '.js', '.ts', '.mjs', '.vue', '.svelte', '.astro']);
const LOCALE = /(^|[\\/])(en|en[-_](US|GB|AU|CA))(\.[\w-]+)?\.json$|[\\/](locales?|i18n|lang|langs|translations|messages|strings)[\\/](en|en[-_](US|GB))[\\/][^\\/]+\.json$/i;
const files = [];
function walk(p, top) {
  let st; try { st = fs.statSync(p); } catch { return; }
  if (st.isDirectory()) {
    const b = path.basename(p);
    if (!top && (SKIP_DIRS.has(b) || b.startsWith('.'))) return;
    for (const f of fs.readdirSync(p)) walk(path.join(p, f));
    return;
  }
  const ext = path.extname(p).toLowerCase(), base = path.basename(p), rel = p.split(path.sep).join('/');
  if (ignore.some(re => re.test(rel) || re.test(path.relative(process.cwd(), p).split(path.sep).join('/')))) return;
  const locale = ext === '.json' && LOCALE.test(p) && !/package|tsconfig|manifest/.test(base);
  if (!CODE.has(ext) && !locale) return;
  if (/\.min\.|\.d\.ts$|\.test\.|\.spec\.|\.stories\.|\.config\.|^ux-writing\.js$/.test(base)) return;
  const src = fs.readFileSync(p, 'utf8');
  if (src.length > 800_000 || (!locale && src.split('\n', 5).some(l => l.length > 3000))) return;   // bundles, minified
  files.push({ file: p, ext, src, locale });
}
opt.dirs.forEach(d => walk(d, true));

// ---------- helpers ----------
function lines(f) { if (!f.nl) { f.nl = [0]; for (let i = 0; i < f.src.length; i++) if (f.src.charCodeAt(i) === 10) f.nl.push(i + 1); } return f.nl; }
function lineAt(f, i) { const nl = lines(f); let lo = 0, hi = nl.length - 1; while (lo < hi) { const m = (lo + hi + 1) >> 1; nl[m] <= i ? lo = m : hi = m - 1; } return lo + 1; }
const clip = s => { s = s.replace(/\s+/g, ' ').trim(); return s.length > 72 ? s.slice(0, 69) + '…' : s; };
const decode = s => s.replace(/&nbsp;/g, ' ').replace(/&amp;/g, '&').replace(/&apos;|&#39;|&rsquo;/g, '’').replace(/&quot;|&ldquo;|&rdquo;/g, '"').replace(/&hellip;/g, '…').replace(/&lt;/g, '<').replace(/&gt;/g, '>');
// text that reads like UI copy, not code: words with spaces or a capital, no paths, keys, classes or URLs
const looksLikeCopy = s => /\p{L}{2}/u.test(s) && !/^[\w.-]+\/[\w./-]*$|^[a-z]+([A-Z][a-z]+)+$|^[a-z0-9_.-]+$|^https?:|^#|^\.|[{}<>=;]|^\s*$/u.test(s.trim()) && s.trim().length <= 400;

/* the element names and attributes that carry copy, and the role each gives it */
const TAG_ROLE = [
  [/^(button|Button|IconButton|LoadingButton|SubmitButton|AlertDialogAction|AlertDialogCancel|DialogClose|a|Link|NavLink|RouterLink|router-link|nuxt-link|NuxtLink|Anchor|TextLink|MenuItem|DropdownMenuItem|ContextMenuItem|MenubarItem|CommandItem|SelectItem|Tab|TabsTrigger|Chip|ToggleGroupItem|[A-Z]\w*(Button|MenuItem|Action|Link|Cta|CTA))$/, 'button'],
  [/^(h[1-6]|Heading|Title|DialogTitle|AlertDialogTitle|SheetTitle|DrawerTitle|CardTitle|ModalTitle|ModalHeader|PageTitle|SectionTitle|EmptyTitle|EmptyStateTitle|legend|[A-Z]\w*Title)$/, 'title'],
  [/^(label|Label|FormLabel|FieldLabel|InputLabel)$/, 'label'],
  [/^(FormMessage|FormError|ErrorMessage|FieldError|InputError|FormErrorMessage|ValidationMessage|AlertDescription)$/, 'error'],
  [/^(Toast|ToastTitle|ToastDescription)$/, 'toast'],
  [/^(EmptyState|EmptyDescription|EmptyStateDescription)$/, 'empty'],
  [/^(p|DialogDescription|AlertDialogDescription|SheetDescription|CardDescription|Description|Text|Paragraph|Subtitle|[A-Z]\w*Description)$/, 'body'],
];
const ATTR_ROLE = [
  [/^(label|aria-label|ariaLabel|buttonText|buttonLabel|confirmText|confirmLabel|cancelText|cancelLabel|okText|submitText|submitLabel|ctaText|ctaLabel|actionLabel|actionText|primaryAction|linkText)$/, 'button'],
  [/^(title|heading|header|headline|dialogTitle|modalTitle|emptyTitle)$/, 'title'],
  [/^(placeholder)$/, 'placeholder'],
  [/^(errorMessage|errorText|error|invalidMessage|validationMessage)$/, 'error'],
  [/^(description|message|helperText|hint|subtitle|body|emptyText|emptyMessage|noDataText|noResultsText|tooltip|content)$/, 'body'],
];
const roleOf = (list, name) => list.find(([re]) => re.test(name))?.[1];
/* a key path in a locale file → the role its string plays */
const keyRole = k => {
  const leaf = k.split('.').pop(), all = k.toLowerCase();
  if (/(^|[._-])(button|btn|cta|action|actions|submit|cancel|confirm|ok|link|menu|tab|nav)([._-]|$)|(button|btn|cta|label)$/i.test(k) && !/(desc|description|message|hint|tooltip|body|text$)/i.test(leaf)) return /label$/i.test(leaf) && !/button|btn|action/i.test(all) ? 'label' : 'button';
  if (/title|heading|header|headline/i.test(leaf)) return 'title';
  if (/placeholder/i.test(leaf)) return 'placeholder';
  if (/error|invalid|fail|required|denied/i.test(all)) return 'error';
  if (/toast|notification|snackbar|success|saved|deleted|copied/i.test(all)) return 'toast';
  if (/empty|no[-_]?(results|data|items)|nothing/i.test(all)) return 'empty';
  if (/tooltip|hint/i.test(leaf)) return 'tooltip';
  if (/label$/i.test(leaf)) return 'label';
  return 'body';
};

// ---------- collect every string with its role ----------
const strings = [];   // { file, at, text, role, dynamic, how }
const push = (f, at, text, role, how, dynamic = false) => {
  text = decode(text).replace(/\s+/g, ' ').trim();
  if (!text || !looksLikeCopy(text)) return;
  strings.push({ f, at, text, role, how, dynamic });
};
/* the literal text inside a JSX/HTML element: nested tags dropped, {"strings"} kept, other {expressions} marked */
function innerText(src, from, name, cap = 1500) {
  const re = new RegExp(`<(/?)${name.replace(/[.$]/g, '\\$&')}(?=[\\s>/])[^>]*?(/?)>`, 'g'); re.lastIndex = from; let depth = 1, m, end = -1;
  while ((m = re.exec(src)) && m.index - from < cap) { if (m[1]) { if (--depth === 0) { end = m.index; break; } } else if (!m[2]) depth++; }
  if (end < 0) return null;
  let s = src.slice(from, end), dynamic = false;
  s = s.replace(/\{\s*\/\*[\s\S]*?\*\/\s*\}/g, '').replace(/\{\s*(["'`])([^"'`{}$]*)\1\s*\}/g, '$2')
    .replace(/\{\s*(?:t|msg|i18n\._|_)\s*(?:`([^`$]*)`|\(\s*(["'])([^"']*)\2\s*\))\s*\}/g, (m, a, q, b) => a ?? b);   // Lingui / gettext: {t`Save`}, {_("Save")}
  if (/<[A-Za-z]/.test(s) && /<(svg|path|img|Icon|[A-Z]\w*Icon)\b/.test(s)) s = s.replace(/<(svg)[\s\S]*?<\/svg>/g, '');
  s = s.replace(/<[^>]*>/g, ' ');
  if (/\{[^}]*\}|\{\{[^}]*\}\}/.test(s)) { dynamic = true; s = s.replace(/\{\{[^}]*\}\}|\{[^}]*\}/g, ' … '); }
  return { text: s, dynamic };
}
function collectMarkup(f) {
  const src = f.src;
  // elements
  for (const m of src.matchAll(/<([A-Za-z][\w.:-]*)(?=[\s>\/])((?:[^>"'{]|"[^"]*"|'[^']*'|\{(?:[^{}]|\{[^{}]*\})*\})*)>/g)) {
    const name = m[1].split('.').pop(), attrs = m[2] ?? '', role = roleOf(TAG_ROLE, name);
    if (role && !/\/\s*$/.test(attrs)) {
      const it = innerText(src, m.index + m[0].length, m[1]);
      if (it && it.text.replace(/…/g, '').trim()) {
        const r = name === 'Button' || name === 'button' || /Button$/.test(name) ? 'button' : role;
        push(f, m.index, it.text, /type\s*=\s*["']submit/.test(attrs) && r === 'button' ? 'button' : r, `<${m[1]}>`, it.dynamic);
      }
    }
    // copy in attributes: label="…", title="…", placeholder="…", aria-label={"…"}, :label="'…'"
    for (const a of attrs.matchAll(/(?:^|\s)(?::|v-bind:)?([\w-]+)\s*=\s*(?:"([^"]*)"|'([^']*)'|\{\s*(?:(?:t|msg|_)\s*)?(["'`])([^"'`$]*)\4\s*\})/g)) {
      const ar = roleOf(ATTR_ROLE, a[1]); if (!ar) continue;
      let v = a[2] ?? a[3] ?? a[5] ?? ''; if (a[0].includes(':') && /^'.*'$/.test(v)) v = v.slice(1, -1); else if (/^[:@]|v-bind/.test(a[0].trim()) && a[2] != null) continue;
      if (a[1] === 'title' && /^(svg|path|g|iframe|abbr|link|meta|style)$/.test(name)) continue;
      push(f, m.index + m[0].indexOf(a[0]), v, a[1] === 'label' && /^(input|Input|Field|FormField|TextField|Select|Checkbox|Switch|Radio|Textarea)$/.test(name) ? 'label' : (a[1] === 'title' && TAG_ROLE[0][0].test(name) ? 'tooltip' : ar), `${a[1]}=`);
    }
    if (/^input$/i.test(name)) { const t = attrs.match(/type\s*=\s*["'](submit|button)["']/), v = attrs.match(/\svalue\s*=\s*["']([^"']+)["']/); if (t && v) push(f, m.index, v[1], 'button', '<input value>'); }
  }
  // calls that put text on screen: toasts, alerts, confirms, form errors, validation schemas
  const CALLS = [
    [/\b(?:toast|sonner|notify|showToast|enqueueSnackbar|addToast|message|notification|Notify|snackbar)(?:\.(success|info|warning|warn|loading|message|show|open))?\s*\(\s*(["'`])((?:(?!\2)[^\\$]|\\.)*)\2/g, 'toast'],
    [/\b(?:toast|message|notification|notify|snackbar)\.(error|danger)\s*\(\s*(["'`])((?:(?!\2)[^\\$]|\\.)*)\2/g, 'error'],
    [/\b(?:window\.)?(alert)\s*\(\s*(["'`])((?:(?!\2)[^\\$]|\\.)*)\2/g, 'body'],
    [/\b(?:window\.)?(confirm)\s*\(\s*(["'`])((?:(?!\2)[^\\$]|\\.)*)\2/g, 'title'],
    [/\b(setError|setFormError|setErrorMessage|setErrorMsg|setFieldError|setSubmitError|addError)\s*\(\s*(?:["'][\w.[\]-]+["']\s*,\s*\{\s*(?:type\s*:\s*["'][\w-]+["']\s*,\s*)?message\s*:\s*)?(["'`])((?:(?!\2)[^\\$]|\\.)*)\2/g, 'error'],
    [/\.(min|max|email|url|regex|nonempty|required|length|positive|int|matches|refine|oneOf|typeError)\s*\([^()]*?,?\s*(["'`])((?:(?!\2)[^\\$]|\\.){6,})\2\s*\)/g, 'error'],
    [/\b(message|errorMessage|required|invalid_type_error|required_error)\s*:\s*(["'`])((?:(?!\2)[^\\$]|\\.){6,})\2/g, 'error'],
  ];
  for (const [re, role] of CALLS) for (const m of src.matchAll(re)) {
    if (role === 'error' && /^(message|errorMessage|required|invalid_type_error|required_error)$/.test(m[1]) && !/\bz\.\w+\(|\byup\.|\bzod\b|\bschema\b|\brules\s*[:=]|register\(|useForm|setError|\bvalidate\s*:/.test(src.slice(Math.max(0, m.index - 300), m.index))) continue;
    push(f, m.index, m[3].replace(/\\(.)/g, '$1'), role, m[1] ? `${m[1]}()` : 'call');
  }
  // the exception's own message on screen: toast.error(err.message), {error.message} in markup
  for (const m of src.matchAll(/\b(?:toast|message|notification|snackbar|notify)\.error\s*\(\s*(\w+)\.message\b|(?:>|\}\s*)\s*\{\s*(err|error|e|exception)\??\.message\s*\}/g))
    raw.push({ f, at: m.index, snippet: clip(m[0]) });
}
const raw = [];
function collectLocale(f) {
  let data; try { data = JSON.parse(f.src); } catch { return; }
  const walkObj = (o, keys) => {
    if (typeof o === 'string') {
      const k = keys.join('.'), needle = JSON.stringify(o).slice(1, -1), leaf = JSON.stringify(keys.at(-1)).slice(1, -1);
      const hit = f.src.search(new RegExp(`"${leaf.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}"\\s*:\\s*"${needle.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}"`)), at = hit >= 0 ? hit : Math.max(0, f.src.indexOf(needle));
      const text = o.replace(/\{\{?\s*[\w.]+\s*(,[^}]*)?\}?\}|%\{?\w+\}?|\$t\([^)]*\)|<\/?\w+>/g, ' X ').replace(/\s+/g, ' ').trim();
      push(f, at, text, keyRole(k), k, /\bX\b/.test(text));
      return;
    }
    if (o && typeof o === 'object') for (const [k, v] of Object.entries(o)) walkObj(v, [...keys, k]);
  };
  walkObj(data, []);
}
for (const f of files) f.locale ? collectLocale(f) : collectMarkup(f);

// ---------- lint each string ----------
const found = [];
const add = (rule, f, at, sure, snippet, msg) => found.push({ rule, file: f.file, line: f.locale && at === 0 ? 0 : lineAt(f, at), sure, snippet: clip(snippet), msg });
for (const s of strings) {
  for (const x of lint(s.text, { role: s.role, names, terms: glossed ?? {} })) {
    const rule = GROUP[x.rule]; if (!rule || !on(rule)) continue;
    if (rule === 'title-case' && (!sentenceFor(s.role) || s.dynamic)) continue;
    if (x.rule === 'length' && s.dynamic) continue;
    if (x.rule === 'no-fix' && (s.text.length < 12 || s.dynamic)) continue;
    let sure = x.sure;
    if (rule === 'vague' && s.dynamic) sure = false;
    add(rule, s.f, s.at, sure, `${s.f.locale ? s.how + ': ' : ''}"${s.text}"`, x.message + (x.suggest ? ` → "${x.suggest}"` : ''));
  }
}
if (on('errors')) for (const r of raw) add('errors', r.f, r.at, false, r.snippet, 'shows the exception\'s own message, written for developers ("Network request failed", "Unexpected token <"). Map known failures to what happened and how to fix it, and keep the raw message for logs.');

// ---------- one thing, one name: concepts used under more than one name across the project ----------
const terms = [];
if (on('terms') && !glossed) {
  const g = glossary(TERMS), groups = {};
  for (const s of strings) {
    for (const h of g.find(s.text)) ((groups[h.word] ??= {})[h.found.toLowerCase()] ??= []).push(s);
    for (const word of Object.keys(TERMS)) if (new RegExp(`\\b${word}\\b`, 'i').test(s.text)) ((groups[word] ??= {})[word] ??= []).push(s);
  }
  for (const [word, v] of Object.entries(groups)) {
    const forms = Object.entries(v).sort((a, b) => b[1].length - a[1].length);
    if (forms.length < 2) continue;
    const [main] = forms[0], tally = forms.map(([k, l]) => `"${k}" ${l.length}×`).join(', ');
    terms.push({ word, variants: Object.fromEntries(forms.map(([k, l]) => [k, l.length])) });
    for (const [form, list] of forms.slice(1)) for (const s of list)
      add('terms', s.f, s.at, true, `"${s.text}"`, `the same thing has ${forms.length} names here (${tally}). Pick one${main !== word ? ` (most of the product says "${main}")` : ''} and write it into ux-writing.json so every string follows it.`);
  }
}

// ---------- report ----------
const sure = found.filter(x => x.sure).length, unsure = found.filter(x => !x.sure).length;
const roles = strings.reduce((o, s) => (o[s.role] = (o[s.role] ?? 0) + 1, o), {});
if (opt.json) {
  console.log(JSON.stringify({ files: files.length, strings: strings.length, roles, glossary: cfgFile ?? null, casing: casingFile ?? null, terms, findings: found }, null, 2));
} else {
  console.log(`Scanned ${files.length} files, ${strings.length} strings (${Object.entries(roles).sort((a, b) => b[1] - a[1]).map(([k, v]) => `${v} ${k}`).join(', ') || 'none'}).  glossary: ${cfgFile ? path.relative(process.cwd(), cfgFile) : 'none (default term groups)'} · casing: ${casingFile ? path.relative(process.cwd(), casingFile) : 'Sentence case'}\n`);
  for (const r of RULES) {
    const list = found.filter(x => x.rule === r).sort((a, b) => b.sure - a.sure || a.file.localeCompare(b.file) || a.line - b.line);
    if (!list.length) continue;
    console.log(`■ ${r}  ${list.filter(x => x.sure).length} ✗ · ${list.filter(x => !x.sure).length} ?`);
    const folded = new Map();
    for (const x of list) {
      const key = x.file + x.msg.replace(/"[^"]*"|“[^”]*”|\d+/g, '');
      const same = list.filter(y => !y.sure && !x.sure && y.file === x.file && y.msg.replace(/"[^"]*"|“[^”]*”|\d+/g, '') === x.msg.replace(/"[^"]*"|“[^”]*”|\d+/g, ''));
      if (!opt.all && !x.sure && same.length > 3) {
        if (folded.has(key)) continue; folded.set(key, 1);
        console.log(`    ? ${x.file}  ${same.length}× lines ${same.slice(0, 8).map(y => y.line).join(', ')}${same.length > 8 ? '…' : ''}`);
        console.log(`      e.g. ${x.snippet}: ${x.msg}`); continue;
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
