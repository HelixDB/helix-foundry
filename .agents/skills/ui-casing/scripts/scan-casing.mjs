#!/usr/bin/env node
// scan-casing.mjs — find user-facing UI strings, group them by role
// (button, title, heading, tab, menu-item, label, placeholder, badge…)
// and report the letter case each one uses, plus the outliers.
//
// Zero dependencies. Heuristic, not a parser: treat the output as a
// first pass that a human (or Claude) confirms.
//
//   node scan-casing.mjs [dirs…] [--rules ui-casing.json] [--names A,B]
//                        [--lang en] [--json] [--check] [--all]
//
// --rules   convention file; without it the dominant style per role is used
// --names   extra proper nouns that keep their own case (comma separated)
// --lang    locale for case conversion (tr → İ/ı handled correctly)
// --json    machine-readable output
// --check   exit 1 when outliers exist (for CI / pre-commit)
// --all     list every string, not only outliers

import fs from 'node:fs';
import path from 'node:path';

// ---------- args ----------
const argv = process.argv.slice(2);
const opt = { dirs: [], rules: null, names: [], lang: null, json: false, check: false, all: false };
for (let i = 0; i < argv.length; i++) {
  const a = argv[i];
  if (a === '--rules') opt.rules = argv[++i];
  else if (a === '--names') opt.names = argv[++i].split(',').map(s => s.trim()).filter(Boolean);
  else if (a === '--lang') opt.lang = argv[++i];
  else if (a === '--json') opt.json = true;
  else if (a === '--check') opt.check = true;
  else if (a === '--all') opt.all = true;
  else opt.dirs.push(a);
}
if (!opt.dirs.length) opt.dirs.push('.');
if (!opt.rules && fs.existsSync('ui-casing.json')) opt.rules = 'ui-casing.json';

let rules = { default: null, roles: {}, names: [], ignore: [], lang: 'en' };
if (opt.rules) rules = { ...rules, ...JSON.parse(fs.readFileSync(opt.rules, 'utf8')) };
const lang = opt.lang || rules.lang || 'en';
const locale = { tr: 'tr-TR', az: 'az-AZ' }[lang] || lang;

const BUILTIN_NAMES = `Google Apple Microsoft GitHub GitLab Slack Figma Notion Linear Stripe
Shopify LinkedIn Facebook Instagram Twitter YouTube WhatsApp Discord Zoom Dropbox Spotify Amazon
Android Windows Mac Chrome Safari Firefox Gmail Outlook Excel Word PowerPoint Jira Asana Trello
Vercel Netlify Claude Anthropic OpenAI ChatGPT JavaScript TypeScript React Vue Svelte Node Python
English Turkish Türkçe Monday Tuesday Wednesday Thursday Friday Saturday Sunday January February
March April May June July August September October November December Pro Plus Premium`;
const NAMES = new Set([...BUILTIN_NAMES.split(/\s+/), ...rules.names, ...opt.names].map(s => s.toLowerCase()));

const ignoreRes = (rules.ignore || []).map(g => new RegExp(
  '^' + g.replace(/[.+^${}()|[\]\\]/g, '\\$&').replace(/\*\*\/?/g, '\u0000').replace(/\*/g, '[^/]*').replace(/\u0000/g, '.*') + '$'));

// ---------- file walk ----------
const SKIP_DIRS = new Set(['node_modules', '.git', 'dist', 'build', '.next', 'out', 'coverage', 'vendor',
  '.svelte-kit', '.nuxt', '.turbo', '.cache', 'public/build', '__snapshots__']);
const MARKUP = new Set(['.html', '.htm', '.jsx', '.tsx', '.js', '.ts', '.mjs', '.vue', '.svelte', '.astro',
  '.erb', '.hbs', '.njk', '.liquid', '.twig']);
const STYLE = new Set(['.css', '.scss', '.sass', '.less']);
const LOCALE_PATH = /(^|\/)(locales?|i18n|lang|langs|messages|translations)(\/|$)|(^|\/)(en|en-US|en-GB|tr|tr-TR)\.json$/i;

const files = [];
function walk(p) {
  let st; try { st = fs.statSync(p); } catch { return; }
  if (st.isDirectory()) {
    const base = path.basename(p);
    if (SKIP_DIRS.has(base) || (base.startsWith('.') && base.length > 1 && p !== '.' && !opt.dirs.includes(p))) return;
    for (const f of fs.readdirSync(p)) walk(path.join(p, f));
  } else if (st.size < 1_000_000 && !/\.min\.|\.test\.|\.spec\.|\.stories\./.test(p)) {
    const rel = path.relative('.', p).split(path.sep).join('/');
    if (ignoreRes.some(r => r.test(rel))) return;
    files.push(rel);
  }
}
opt.dirs.forEach(walk);

// ---------- helpers ----------
function lineAt(src) {
  const starts = [0];
  for (let i = 0; i < src.length; i++) if (src[i] === '\n') starts.push(i + 1);
  return idx => { let lo = 0, hi = starts.length - 1;
    while (lo < hi) { const m = (lo + hi + 1) >> 1; if (starts[m] <= idx) lo = m; else hi = m - 1; }
    return lo + 1; };
}
const decode = s => s.replace(/&nbsp;|&#160;/g, ' ').replace(/&amp;/g, '&').replace(/&rsquo;|&#39;|&apos;/g, '’')
  .replace(/&lsquo;/g, '‘').replace(/&quot;|&ldquo;|&rdquo;/g, '"').replace(/&hellip;/g, '…').replace(/&mdash;/g, '—')
  .replace(/&ndash;/g, '–').replace(/&[a-z]+;/g, ' ');
const looksLikeCode = s => /=>|[;{}]|\(\)|&&|\|\||^\s*[.#]?[a-z]+[-_][a-z-_]+\s*$|^https?:|\$\{/.test(s);

const VOID = new Set('area base br col embed hr img input link meta source track wbr path circle rect line polyline polygon use stop'.split(' '));

function roleOf(tag, attrs) {
  const t = tag.toLowerCase();
  const cls = (attrs.match(/(?:class|className)\s*=\s*["'{`]([^"'}`]*)/) || [, ''])[1];
  const aria = (attrs.match(/\brole\s*=\s*["']([^"']+)/) || [, ''])[1];
  if (aria === 'tab' || /Tab$|TabsTrigger|Segment/.test(tag)) return 'tab';
  if (aria === 'menuitem' || /MenuItem|DropdownItem|ContextMenuItem|CommandItem/.test(tag)) return 'menu-item';
  if (t === 'button' || aria === 'button' || /Button$|^Btn$|CTA/.test(tag) || /\b(btn|button|cta)\b/i.test(cls)) return 'button';
  if (t === 'h1' || /^(PageTitle|PageHeader|H1)$/.test(tag)) return 'title';
  if (/^h[2-6]$/.test(t) || /(Heading|Title|Header)$/.test(tag) || t === 'summary' || t === 'legend') return 'heading';
  if (t === 'title') return 'document-title';
  if (/Badge|Tag$|Chip|Pill|Eyebrow|Overline|Kicker/.test(tag) || /\b(badge|tag|chip|pill|eyebrow|overline|kicker)\b/i.test(cls)) return 'badge';
  if (/Tooltip/.test(tag)) return 'tooltip';
  if (/Toast|Snackbar|Alert/.test(tag)) return 'toast';
  if (t === 'label' || /Label$/.test(tag)) return 'label';
  if (t === 'th') return 'table-header';
  if (t === 'option' || /^(Option|SelectItem)$/.test(tag)) return 'option';
  if (t === 'nav') return 'nav';
  if (t === 'a' || tag === 'Link' || tag === 'NavLink') return 'link';
  return null;
}

function roleFromKey(key) {
  const k = key.toLowerCase();
  if (/(button|btn|cta|action|submit|confirm|cancel)/.test(k)) return 'button';
  if (/(page_?title|pagetitle)/.test(k)) return 'title';
  if (/(title|heading|header|headline)/.test(k)) return 'heading';
  if (/placeholder/.test(k)) return 'placeholder';
  if (/(tab)\b|tabs?\./.test(k)) return 'tab';
  if (/(menu|nav)/.test(k)) return 'menu-item';
  if (/label/.test(k)) return 'label';
  if (/(badge|tag|chip|pill)/.test(k)) return 'badge';
  if (/(tooltip|hint)/.test(k)) return 'tooltip';
  if (/(toast|snackbar|notification|success|error|warning)/.test(k)) return 'toast';
  return null;
}

// ---------- extraction ----------
const items = [];   // { file, line, role, text }
// Words seen in lowercase somewhere in the project, plus common UI vocabulary. A capitalised
// mid-string word from this set is a casing choice; one outside it may be a proper noun.
const VOCAB = new Set(`account accounts settings setting order orders changes change history preferences details
profile payment payments email password team members member billing notifications notification message messages
new edit delete remove add create save cancel continue back next previous submit search filter filters sort view
all more less show hide open close start get sign log learn read try contact help support about home dashboard
overview project projects file files folder upload download share export import invite user users admin role
plan plans pricing free trial upgrade subscription invoice invoices address name phone company date time day week
month year today recent activity status active archived draft drafts published review your our my this that now
here first last general advanced security privacy terms policy integrations integration apps app connected tools
reports report analytics data store items item cart checkout product products price total summary list grid card
page section content media image images video videos link links button buttons menu tab tabs label labels`.split(/\s+/));
const transforms = []; // { file, line, value, selector }
const ATTR_RE = /\b(placeholder|aria-label|title|label|tooltip|heading|cta|buttonText|confirmText|cancelText)\s*=\s*(?:"([^"]*)"|'([^']*)'|\{\s*["'`]([^"'`$]*)["'`]\s*\})/g;
const TAG_RE = /<(\/?)([A-Za-z][\w.:-]*)((?:[^>"'{]|"[^"]*"|'[^']*'|\{(?:[^{}]|\{[^{}]*\})*\})*?)(\/?)>/g;

function push(file, line, role, raw) {
  if (!role) return;
  let text = decode(raw).replace(/\$?\{(?:[^{}]|\{[^{}]*\})*\}/g, ' ').replace(/\s+/g, ' ').trim();
  if (!text || looksLikeCode(text)) return;
  if ((text.match(/\p{L}/gu) || []).length < 2) return;
  if (text.split(' ').length > 14) return;               // long prose: sentence by nature, not a casing decision
  items.push({ file, line, role, text });
}

for (const file of files) {
  const ext = path.extname(file).toLowerCase();
  let src; try { src = fs.readFileSync(file, 'utf8'); } catch { continue; }
  const L = lineAt(src);

  if (STYLE.has(ext) || ext === '.html' || ext === '.vue' || ext === '.svelte' || ext === '.astro') {
    const re = /([^{};]*)\{[^{}]*?text-transform\s*:\s*(uppercase|capitalize|lowercase)/g;
    let m; while ((m = re.exec(src))) transforms.push({ file, line: L(m.index + m[0].lastIndexOf('text-transform')), value: m[2], selector: m[1].trim().split('\n').pop().trim().slice(0, 60) });
  }

  if (ext === '.json' && LOCALE_PATH.test(file)) {
    let data; try { data = JSON.parse(src); } catch { continue; }
    const flat = (o, pre) => { for (const [k, v] of Object.entries(o)) {
      const key = pre ? pre + '.' + k : k;
      if (v && typeof v === 'object') flat(v, key);
      else if (typeof v === 'string') {
        const i = src.indexOf(JSON.stringify(v).slice(1, -1));
        push(file, i >= 0 ? L(i) : 1, roleFromKey(key), v);
      } } };
    flat(data, '');
    continue;
  }

  if (!MARKUP.has(ext)) continue;
  if (/\.(m?js|ts)$/.test(ext) && !/<\/[A-Za-z]/.test(src)) continue; // no markup in this file

  const stack = [];
  let last = 0, m;
  TAG_RE.lastIndex = 0;
  const textChunk = (from, to) => {
    if (to <= from) return;
    if (stack.some(s => s.raw)) return;
    const raw = src.slice(from, to);
    for (const w of raw.match(/(?<![\p{L}.])\p{Ll}{3,}(?!\p{L})/gu) || []) VOCAB.add(w);
    const role = [...stack].reverse().find(s => s.role)?.role;
    if (!role) return;
    const lead = raw.length - raw.trimStart().length;
    push(file, L(from + lead), role, raw);
  };
  while ((m = TAG_RE.exec(src))) {
    if (m[0].length > 3000) { TAG_RE.lastIndex = m.index + 1; continue; }
    textChunk(last, m.index);
    last = TAG_RE.lastIndex;
    const [, close, tag, attrs, self] = m;
    if (close) {
      const i = stack.map(s => s.tag).lastIndexOf(tag);
      if (i >= 0) stack.length = i;
      continue;
    }
    const role = roleOf(tag, attrs);
    // attributes carry their own UI text
    let a; ATTR_RE.lastIndex = 0;
    while ((a = ATTR_RE.exec(attrs))) {
      const name = a[1], val = a[2] ?? a[3] ?? a[4];
      let r = name === 'placeholder' ? 'placeholder'
        : name === 'aria-label' ? (role || 'aria-label')
        : name === 'title' ? (/(Title|Heading|Header|Modal|Dialog|Card|Page|Section|Sheet|Drawer)$/.test(tag) ? 'heading' : role === 'document-title' ? null : 'tooltip')
        : /^(buttonText|confirmText|cancelText|cta)$/.test(name) ? 'button'
        : name === 'heading' ? 'heading'
        : name === 'tooltip' ? 'tooltip'
        : (role && role !== 'link' ? role : 'label');
      if (name === 'title' && /^(svg|iframe|abbr)$/i.test(tag)) r = null;
      push(file, L(m.index + m[0].indexOf(a[0])), r, val);
    }
    if (self || VOID.has(tag.toLowerCase())) continue;
    const raw = /^(script|style|code|pre|textarea)$/i.test(tag);
    stack.push({ tag, role, raw });
  }
  textChunk(last, src.length);
}

// ---------- classification ----------
const STYLES = ['sentence', 'title', 'start', 'upper', 'lower'];
const MINOR = new Set('a an the and but or nor for so yet as at by in of off on per to up via vs with from into onto over than is are be if'.split(' '));
const words = t => t.split(/\s+/).map(w => w.replace(/^[^\p{L}\p{N}]+|[^\p{L}\p{N}]+$/gu, '')).filter(w => /\p{L}/u.test(w));
// words that keep their own case: names, acronyms (API, PDFs), camel brands (GitHub, iPhone),
// single letters (X, I), numbers, handles, domains. `shouting` = the whole string is caps,
// so caps words there are not acronyms.
let shouting = false;
const isNeutral = w => NAMES.has(w.toLowerCase()) || (!shouting && /^\p{Lu}{2,}s?$/u.test(w) && w.length <= 5)
  || /\p{Ll}\p{Lu}/u.test(w) || /\d/.test(w) || w.length === 1 || /[@/]|\p{L}\.\p{L}/u.test(w);
const isCap = w => /^\p{Lu}/u.test(w);
const isLow = w => !/\p{Lu}/u.test(w);

// returns the list of styles this string is compatible with ([] = mixed).
// "Section: Welcome" — each segment after : . ! ? starts fresh.
function classify(text) {
  const segs = text.split(/[:.!?]\s+/).filter(x => words(x).length);
  if (segs.length > 1) {
    // after a colon a lowercase continuation is still sentence case ("Composer: expand on focus")
    const rs = segs.map((x, k) => { const r = classify1(x); return k && r && r.length === 1 && r[0] === 'lower' ? ['sentence', 'lower'] : r; });
    if (rs.every(r => r === null)) return null;
    return rs.filter(Boolean).reduce((a, b) => a.filter(x => b.includes(x)));
  }
  return classify1(text);
}
function classify1(text) {
  if (/^[@#]|^\S+@\S+$|^\S+\.(com|io|ai|dev|app|org|net)\b/.test(text)) return null;
  shouting = false;
  const ws = words(text);
  if (!ws.length || ws.every(isNeutral)) return null;
  const letters = ws.join('');
  if (!/\p{Lu}/u.test(letters)) return ['lower'];
  if (!/\p{Ll}/u.test(letters)) return letters.length <= 3 ? null : ['upper'];
  const [first, ...rest] = ws;
  const restN = rest.filter(w => !isNeutral(w));
  if (!isNeutral(first) && !isCap(first)) return restN.every(isLow) ? ['lower'] : [];
  const minor = restN.filter(w => MINOR.has(w.toLowerCase()));
  const content = restN.filter(w => !MINOR.has(w.toLowerCase()));
  const out = [];
  if (restN.every(isLow)) out.push('sentence');
  if (content.every(isCap) && minor.every(isLow)) out.push('title');
  if (restN.every(isCap)) out.push('start');
  return out;
}

const up = s => s.toLocaleUpperCase(locale), low = s => s.toLocaleLowerCase(locale);
const capWord = w => up(w[0]) + w.slice(1);
function convert(text, style) {
  if (style === 'upper') return up(text);
  shouting = !/\p{Ll}/u.test(text);
  let idx = 0;
  const parts = text.split(/(\s+)/);
  const count = parts.filter(p => /\p{L}/u.test(p)).length;
  return parts.map(p => {
    if (!/\p{L}/u.test(p)) return p;
    const i = idx++;
    const core = p.replace(/^[^\p{L}\p{N}]+|[^\p{L}\p{N}]+$/gu, '');
    if (isNeutral(core)) return p;
    const lower = low(p);
    const m = lower.match(/\p{L}/u); if (!m) return p;
    const at = m.index, cap = lower.slice(0, at) + capWord(lower.slice(at));
    if (style === 'lower') return lower;
    if (style === 'sentence') return i === 0 ? cap : lower;
    if (style === 'start') return cap;
    if (style === 'title') return (i === 0 || i === count - 1 || !MINOR.has(low(core))) ? cap : lower;
    return p;
  }).join('');
}

// ---------- report ----------
for (const it of items) it.styles = classify(it.text);
const byRole = {};
for (const it of items) if (it.styles) (byRole[it.role] ||= []).push(it);

const pref = ['sentence', 'title', 'upper', 'lower', 'start'];
const report = [];
let outlierCount = 0;
for (const [role, list] of Object.entries(byRole).sort((a, b) => b[1].length - a[1].length)) {
  const votes = Object.fromEntries(STYLES.map(s => [s, list.filter(i => i.styles.includes(s)).length]));
  const decisive = list.filter(i => i.styles.length && i.styles.length < 3);   // single words fit everything
  const dVotes = Object.fromEntries(STYLES.map(s => [s, decisive.filter(i => i.styles.includes(s)).length]));
  const dominant = pref.slice().sort((a, b) => dVotes[b] - dVotes[a] || votes[b] - votes[a] || pref.indexOf(a) - pref.indexOf(b))[0];
  const ruled = rules.roles[role] || rules.default;
  const expected = ruled || dominant;
  // low confidence: one word, or capitalised words after the first that may be proper nouns
  // ("Venice Inc", "Ravenna"). Listed with "?" and not counted by --check.
  const midCaps = t => words(t).slice(1).filter(w => isCap(w) && !isNeutral(w));
  const unsure = i => words(i.text).length === 1 && expected !== 'upper'
    || /\p{Ll}/u.test(i.text) && (expected === 'sentence' || expected === 'lower') && midCaps(i.text).some(w => !VOCAB.has(low(w)));
  const outliers = list.filter(i => !i.styles.includes(expected))
    .map(i => ({ ...i, found: i.styles.length ? i.styles[0] : 'mixed', fix: convert(i.text, expected), sure: !unsure(i) }));
  outlierCount += outliers.filter(o => o.sure).length;
  report.push({ role, total: list.length, decisive: decisive.length, votes: dVotes, dominant, expected,
    source: ruled ? 'rules' : 'dominant', share: decisive.length ? dVotes[dominant] / decisive.length : 1, outliers,
    examples: decisive.filter(i => i.styles.includes(dominant)).slice(0, 3).map(i => i.text), items: opt.all ? list : undefined });
}

if (opt.json) {
  console.log(JSON.stringify({ files: files.length, strings: items.length, roles: report, textTransforms: transforms }, null, 2));
} else {
  console.log(`Scanned ${files.length} files, ${items.length} UI strings in ${report.length} roles.${opt.rules ? `  Rules: ${opt.rules}` : '  No rules file: expected = dominant style per role.'}\n`);
  for (const r of report) {
    const split = STYLES.filter(s => r.votes[s]).map(s => `${s} ${r.votes[s]}`).join(' · ') || 'only single words';
    const weak = r.source === 'dominant' && r.decisive >= 4 && r.share < 0.75 ? '   ⚠ no clear convention' : '';
    console.log(`■ ${r.role}  ${r.total} strings  → ${r.expected} (${r.source})   [${split}]${weak}`);
    if (r.examples.length) console.log(`    e.g. ${r.examples.map(e => `"${e}"`).join(', ')}`);
    for (const o of r.outliers.sort((a, b) => b.sure - a.sure)) console.log(`    ${o.sure ? '✗' : '?'} ${o.file}:${o.line}  ${o.found.padEnd(8)} "${o.text}"  →  "${o.fix}"`);
    if (opt.all) for (const i of r.items) console.log(`      ${i.file}:${i.line}  [${(i.styles.join('|') || 'mixed')}] "${i.text}"`);
    console.log('');
  }
  if (transforms.length) {
    console.log(`CSS text-transform (${transforms.length}) — what users see differs from the source text here:`);
    for (const t of transforms.slice(0, 20)) console.log(`    ${t.file}:${t.line}  ${t.value.padEnd(10)} ${t.selector}`);
    if (transforms.length > 20) console.log(`    … ${transforms.length - 20} more`);
    console.log('');
  }
  const unsureCount = report.reduce((n, r) => n + r.outliers.filter(o => !o.sure).length, 0);
  console.log(`${outlierCount} outlier${outlierCount === 1 ? '' : 's'} (✗)${unsureCount ? `, ${unsureCount} to check by eye (? — single words or possible proper nouns)` : ''}.`);
  console.log('Heuristic: confirm each before changing it. Proper nouns → add to "names" in ui-casing.json.');
}
if (opt.check && outlierCount) process.exit(1);
