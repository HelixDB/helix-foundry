#!/usr/bin/env node
// check-date-craft.mjs — find the date and time handling that reads wrong to someone, somewhere:
// date fields with no hint of what to type, numeric dates that mean two different days (01/02),
// date-only strings parsed as UTC midnight (yesterday, west of London), "today" taken from
// toISOString() (tomorrow, after 9 pm in New York), times shown with no time zone, user text handed
// to new Date(), relative labels ("3 min ago") rendered once and never updated, months added with
// setMonth (Jan 31 + 1 → Mar 3), and days added as 24 hours (wrong twice a year).
//
// Zero dependencies. Heuristic, not a parser: treat the output as a first pass that a human
// (or Claude) confirms in context.
//
//   node check-date-craft.mjs [dirs…] [--only rule,rule] [--json] [--check] [--all]
//
// --only    run some rules: format-hint, ambiguous, utc-parse, utc-day, timezone, parse, relative,
//           month-math, day-math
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
const RULES = ['format-hint', 'ambiguous', 'utc-parse', 'utc-day', 'timezone', 'parse', 'relative', 'month-math', 'day-math'];
const on = r => !opt.only || opt.only.has(r);

// ---------- file walk ----------
const SKIP_DIRS = new Set(['node_modules', '.git', 'dist', 'build', '.next', 'out', 'coverage', 'vendor', '.svelte-kit',
  '.nuxt', '.turbo', '.cache', '.output', '.vercel', '__snapshots__', '__tests__', '__mocks__', 'storybook-static', 'fixtures', 'locale', 'locales', 'i18n']);
const CODE = new Set(['.html', '.htm', '.jsx', '.tsx', '.js', '.ts', '.mjs', '.cjs', '.vue', '.svelte', '.astro', '.py', '.rb', '.php', '.erb']);
const files = [];
function walk(p, top) {
  let st; try { st = fs.statSync(p); } catch { return; }
  if (st.isDirectory()) {
    const b = path.basename(p);
    if (!top && (SKIP_DIRS.has(b) || b.startsWith('.'))) return;
    for (const f of fs.readdirSync(p)) walk(path.join(p, f));
    return;
  }
  const ext = path.extname(p).toLowerCase(), base = path.basename(p);
  if (!CODE.has(ext)) return;
  if (/\.min\.|\.d\.ts$|\.test\.|\.spec\.|\.stories\.|^date-craft\.(js|css)$|^check-date-craft\.mjs$/.test(base)) return;
  const src = fs.readFileSync(p, 'utf8');
  if (src.length > 600_000 || src.split('\n', 5).some(l => l.length > 3000)) return;   // bundles, minified
  files.push({ file: p, ext, src, markup: ['.html', '.htm', '.jsx', '.tsx', '.vue', '.svelte', '.astro', '.erb', '.php'].includes(ext) || /<\w+[^>]*>/.test(src) && /return\s*\(|render|template/.test(src) });
}
opt.dirs.forEach(d => walk(d, true));

// ---------- helpers ----------
function lines(f) { if (!f.nl) { f.nl = [0]; for (let i = 0; i < f.src.length; i++) if (f.src.charCodeAt(i) === 10) f.nl.push(i + 1); } return f.nl; }
function lineAt(f, i) { const nl = lines(f); let lo = 0, hi = nl.length - 1; while (lo < hi) { const m = (lo + hi + 1) >> 1; nl[m] <= i ? lo = m : hi = m - 1; } return lo + 1; }
const clip = s => { s = s.replace(/\s+/g, ' ').trim(); return s.length > 72 ? s.slice(0, 69) + '…' : s; };
/* comments and string contents blanked to spaces, so code patterns don't match prose (positions kept) */
function code(f) {
  if (f.code) return f.code;
  let out = '', i = 0; const s = f.src, js = !['.html', '.htm', '.py', '.rb'].includes(f.ext);
  while (i < s.length) {
    const c = s[i];
    if (js && c === '/' && s[i + 1] === '/' && s[i - 1] !== ':') { const j = s.indexOf('\n', i); const e = j < 0 ? s.length : j; out += ' '.repeat(e - i); i = e; continue; }
    if (js && c === '/' && s[i + 1] === '*') { const j = s.indexOf('*/', i + 2); const e = j < 0 ? s.length : j + 2; out += s.slice(i, e).replace(/[^\n]/g, ' '); i = e; continue; }
    if (s.startsWith('<!--', i)) { const j = s.indexOf('-->', i); const e = j < 0 ? s.length : j + 3; out += s.slice(i, e).replace(/[^\n]/g, ' '); i = e; continue; }
    out += c; i++;
  }
  return f.code = out;
}
/* an opening tag from "<" at i: its attributes (quotes and {…} skipped) and the index after ">" */
function tagAt(src, i) {
  let k = i + 1, depth = 0;
  for (; k < src.length; k++) {
    const c = src[k];
    if (c === '"' || c === "'") { if (depth) continue; const j = src.indexOf(c, k + 1); if (j < 0) break; k = j; continue; }
    if (c === '{') depth++; else if (c === '}') depth--;
    else if (c === '>' && depth <= 0) break;
  }
  const raw = src.slice(i, k + 1), name = raw.match(/^<([\w.:-]+)/)?.[1] ?? '';
  return { name, attrs: raw.slice(name.length + 1, -1), end: k + 1 };
}
const attr = (attrs, re) => { const m = attrs.match(new RegExp(`(?:^|\\s)(?::|v-bind:)?(?:${re})\\s*=\\s*(?:"([^"]*)"|'([^']*)'|\\{([^}]*)\\})`)); return m ? (m[1] ?? m[2] ?? m[3] ?? '') : null; };
const has = (attrs, re) => new RegExp(`(?:^|\\s)(?::|v-bind:)?(?:${re})(?=[\\s=/>]|$)`).test(attrs);

const found = [];
const add = (rule, f, index, sure, snippet, msg) => { if (on(rule) && !found.some(x => x.rule === rule && x.file === (path.relative(process.cwd(), f.file) || f.file) && x.line === lineAt(f, index ?? 0) && x.msg === msg)) found.push({ rule, file: path.relative(process.cwd(), f.file) || f.file, line: index == null ? 0 : lineAt(f, index), sure, snippet: clip(snippet), msg }); };

/* what a project already does right, so the report can say so */
const facts = { parser: false, live: false, zone: false };
for (const f of files) {
  if (/chrono-node|chrono\.parse|date-craft|\bparse\(\s*[\w.]+\s*,\s*\{\s*now|sugar-date|any-date-parser/.test(f.src)) facts.parser = true;
  if (/setInterval|useInterval|useNow|useMinute|useTick|relative\(\s*document|requestAnimationFrame/.test(f.src)) facts.live = true;
  if (/timeZone\s*:|timeZoneName|\btz\(|zonedTimeToUtc|toZonedTime|formatInTimeZone|Temporal\.|setZone\(|\.tz\(/.test(f.src)) facts.zone = true;
}

const DATEY = /(date|dob|birth|birthday|expir|deadline|due|schedul|\bwhen\b|start[-_ ]?(date|on|at|day)|end[-_ ]?(date|on|at|day)|check[-_ ]?(in|out)|arriv|depart|appointment|travel|until|from[-_ ]?date|to[-_ ]?date)/i;
const HINTED = /\d|yyyy|yy|mm|dd|\be\.g\.|for example|try\b|tomorrow|today|next\b|jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec|month|weekday|format/i;

// 1. format-hint: a text field for a date that gives no idea what to type
if (on('format-hint')) for (const f of files.filter(f => f.markup)) {
  const s = code(f);
  for (const m of s.matchAll(/<(input|Input|TextField|TextInput|v-text-field|el-input|q-input|NInput)\b/g)) {
    const t = tagAt(s, m.index), a = t.attrs;
    const type = attr(a, 'type');
    if (type && !/^["']?text["']?$/.test(type) && type !== '') continue;               // date, datetime-local, number… have their own UI
    const id = [attr(a, 'name'), attr(a, 'id'), attr(a, 'aria-label|ariaLabel'), attr(a, 'label'), attr(a, 'placeholder'), attr(a, 'v-model|bind:value|value|formControlName')].filter(Boolean).join(' ');
    if (!DATEY.test(id) || /update|validat|candidate|mandate|accommodat|todo|undue|due_?diligence|dueAmount|amountDue/i.test(id)) continue;
    const ph = attr(a, 'placeholder');
    const around = f.src.slice(Math.max(0, m.index - 400), t.end + 500);
    if (has(a, 'aria-describedby|ariaDescribedby|aria-describedby') || /dateField\(|DatePicker|datepicker|flatpickr|pikaday|mask|imask|inputmask|cleave|react-day-picker|Calendar/i.test(around)) continue;
    const hint = /class(Name)?=["'][^"']*(hint|help|description|caption|supporting)/i.test(f.src.slice(t.end, t.end + 400));
    if (ph && HINTED.test(ph)) continue;
    if (hint) continue;
    add('format-hint', f, m.index, !ph || /^\s*["']?(date|select( a)? date|pick( a)? date|enter( a)? date|when\??|due( date)?|start( date)?|end( date)?|birthday|date of birth)\s*["']?$/i.test(ph),
      `<${t.name} ${clip(a)}>`, `a text field for a date with ${ph ? `the placeholder ${ph.trim()}` : 'no placeholder'} and no hint: people guess between 12/03, 03/12, 12.03.2026 and "next Tuesday", and half of them guess wrong. Show the format or an example under the field ("e.g. Dec 24 or next fri"), accept what people type (parse() in the runtime), and echo the date it understood in words before they submit.`);
  }
}

// 2. ambiguous: numeric dates that mean two days (03/04 is March 4 in the US, April 3 almost everywhere else)
if (on('ambiguous')) for (const f of files) {
  const s = f.src, c = code(f);
  const shown = /return\s*\(|<\w|innerHTML|textContent|render|template|jsx|\$\{/.test(s);
  /* a list of formats the user picks from (with a spelled-out month among them) is a choice, not a default */
  const catalog = (s.match(/["'`][^"'`\n]{0,8}\b(MM?M?M?|dd?|DD?|yyyy|YYYY)\b[^"'`\n]{0,16}["'`]/g) ?? []).length >= 4 && /["'`][^"'`\n]*\bMMMM?\b/.test(s);
  /* format strings: date-fns, dayjs, moment, luxon, strftime, Java/Python style */
  for (const m of s.matchAll(/(["'`])((?:[^"'`\n]{0,20}?)(?:\b(MM?|dd?|DD?)([/.-])(dd?|DD?|MM?)\4(y{2,4}|Y{2,4})\b|\b(y{2,4}|Y{2,4})([/.])(MM?)\8(dd?|DD?)\b|\b(MM?|DD?|dd?)([/.])(DD?|dd?|MM?)\b(?![/.-]))(?:[^"'`\n]{0,20}?))\1/g)) {
    const str = m[2], tok = [m[3], m[5], m[9], m[10], m[11], m[13]].filter(Boolean);
    if (!tok.some(x => /^M/.test(x)) || !tok.some(x => /^[dD]/.test(x))) continue;
    if (/^\s*(yyyy|YYYY)-MM-(dd|DD)/.test(str)) continue;                                // ISO: unambiguous, sortable
    if (!/format|toFormat|strftime|dayjs|moment|luxon|date-fns|DateTime|tz\(|parse\(/i.test(s.slice(Math.max(0, m.index - 160), m.index + 40))) continue;
    if (/parse\w*\(\s*$/.test(s.slice(Math.max(0, m.index - 40), m.index))) continue;  // a parse pattern for a known input format
    add('ambiguous', f, m.index, !catalog, str, `${catalog ? "(one of several formats on offer) " : ""}"${str}" prints the day as two numbers, so 03/04 is March 4 to an American and April 3 to nearly everyone else. Show the month by name ("MMM d, yyyy" → Mar 4, 2026; Intl.DateTimeFormat with month: "short"), or ISO (2026-03-04) where it's data rather than prose.`);
  }
  for (const m of s.matchAll(/%(m|d)([/.-])%(d|m)(\2%[yY])?/g))
    if (!(m[2] === '-' && /%[yY]-$/.test(s.slice(Math.max(0, m.index - 3), m.index))) && !(m[2] === '-' && !m[4]))   // %Y-%m-%d is ISO
    add('ambiguous', f, m.index, true, m[0], `strftime "${m[0]}" is a numeric day and month: 03/04 reads as two different dates on either side of the Atlantic. Use "%b %-d, %Y" (Mar 4, 2026) or ISO "%Y-%m-%d".`);
  /* hand-built: `${d.getMonth() + 1}/${d.getDate()}` */
  for (const m of c.matchAll(/getMonth\(\)\s*\+\s*1[\s\S]{0,40}?[/.-]\s*\$?\{?[\s\S]{0,20}?getDate\(\)|getDate\(\)[\s\S]{0,30}?[/.-]\s*\$?\{?[\s\S]{0,20}?getMonth\(\)\s*\+\s*1/g))
    if (!/getFullYear\(\)[^;\n]{0,24}-[^;\n]{0,24}$/.test(c.slice(Math.max(0, m.index - 60), m.index)) && /[/.]/.test(m[0].replace(/getMonth\(\)\s*\+\s*1|getDate\(\)/g, '')))   // year-first with hyphens is ISO
    add('ambiguous', f, m.index, true, m[0], 'a date assembled by hand from getMonth() + 1 and getDate(): a numeric month/day that half the world reads backwards, in the device\'s zone whatever the user chose. Format with Intl.DateTimeFormat (month: "short") or the runtime\'s format().');
  /* toLocaleDateString() with no options: numeric in most locales */
  if (shown) for (const m of c.matchAll(/\.toLocaleDateString\(\s*(\)|(["'`][^"'`]*["'`]|undefined|[\w.]+)\s*\))/g))
    add('ambiguous', f, m.index, false, m[0], 'toLocaleDateString() without options prints 3/4/2026 (en-US) or 04/03/2026 (en-GB): numeric, and different per device. Pass { month: "short", day: "numeric", year: "numeric" } so the month is a word.');
  for (const m of c.matchAll(/(?:DateTimeFormat|toLocaleDateString|toLocaleString)\([^)]*?\{([^}]*)\}/g)) {
    const o = m[1];
    if (/formatToParts/.test(c.slice(m.index, m.index + 700))) continue;               // parts for arithmetic, not for display
    if (/month\s*:\s*["'](numeric|2-digit)["']/.test(o) && /day\s*:/.test(o)) add('ambiguous', f, m.index, true, m[0], 'month: "numeric" or "2-digit" with a day prints 03/04 — two readings. Use month: "short" or "long".');
    if (/dateStyle\s*:\s*["']short["']/.test(o)) add('ambiguous', f, m.index, false, m[0], 'dateStyle: "short" is numeric (3/4/26) in most locales. "medium" spells the month (Mar 4, 2026).');
  }
}

// 3. utc-parse: date-only strings parsed as UTC midnight
if (on('utc-parse')) for (const f of files) {
  for (const m of f.src.matchAll(/new Date\(\s*(["'`])(\d{4}-\d{2}-\d{2})\1\s*\)|Date\.parse\(\s*(["'`])(\d{4}-\d{2}-\d{2})\3\s*\)|(?:dayjs|moment)\.utc\b/g)) {
    if (/utc/.test(m[0])) continue;
    add('utc-parse', f, m.index, true, m[0], `"${m[2] ?? m[4]}" with no time is parsed as midnight UTC, which is the evening before anywhere west of London: the calendar shows the 23rd. Build the day in the user's zone (new Date(y, m - 1, d), or wall() in the runtime), or keep plain dates as "YYYY-MM-DD" strings and never turn them into instants.`);
  }
  for (const m of code(f).matchAll(/new Date\(\s*([\w.]+(?:\.(?:date|day|dueDate|due_on|due|startDate|start_date|endDate|end_date|birthday|dob)))\s*\)/g))
    add('utc-parse', f, m.index, false, m[0], `if ${m[1]} is a plain date ("2026-12-24"), new Date() reads it as midnight UTC and the day shifts by one west of London. Parse plain dates into a calendar day, not an instant.`);
}

// 4. utc-day: "today" taken from the UTC clock
if (on('utc-day')) for (const f of files) {
  for (const m of code(f).matchAll(/toISOString\(\)\s*\.\s*(slice|substring|substr)\(\s*0\s*,\s*10\s*\)|toISOString\(\)\s*\.\s*split\(\s*["'`]T["'`]\s*\)\s*\[\s*0\s*\]|toJSON\(\)\s*\.\s*slice\(\s*0\s*,\s*10\s*\)/g))
    /* a UTC day said out loud nearby, or a seed script: look, don't assume */
    add('utc-day', f, m.index, !/\bUTC\b/.test(f.src.slice(Math.max(0, m.index - 240), m.index + 240)) && !/[/\\](scripts?|seeds?|migrations?)[/\\]/.test(f.file), m[0], 'toISOString() is the UTC date: after 9 pm in New York (or before 3 am in Istanbul) this is tomorrow\'s (or yesterday\'s) day. Take the calendar day in the user\'s zone (Intl.DateTimeFormat("en-CA", { timeZone }) gives YYYY-MM-DD; isoDay() in the runtime).');
  for (const m of code(f).matchAll(/getUTC(Date|Day|Month|FullYear)\(\)/g)) {
    const around = f.src.slice(Math.max(0, m.index - 300), m.index + 300);
    if (/today|isToday|sameDay|startOfDay|calendar|weekday|label|render|format/i.test(around) && !/server|cron|utc\s*day|UTC day/i.test(around))
      add('utc-day', f, m.index, false, m[0], `getUTC${m[1]}() near calendar or display code: the UTC day isn't the user's for several hours a day. Use the user's zone unless this really is a UTC calendar.`);
  }
}

// 5. timezone: times shown with no zone, in apps whose people are in more than one
if (on('timezone')) for (const f of files) {
  const s = f.src;
  for (const m of s.matchAll(/(["'`])([^"'`\n]{0,24}?\b(HH|hh?|H)[:.]mm\b[^"'`\n]{0,16}?)\1/g)) {
    const str = m[2];
    if (/\b(z{1,4}|Z{1,5}|O{1,4}|x{1,5}|X{1,5}|VV|zzzz|ZZZZ)\b|\bZ\b/.test(str)) continue;
    if (!/format|toFormat|dayjs|moment|luxon|date-fns|DateTime|strftime/i.test(s.slice(Math.max(0, m.index - 160), m.index + 40))) continue;
    if (/parse\w*\(\s*$/.test(s.slice(Math.max(0, m.index - 40), m.index))) continue;
    add('timezone', f, m.index, false, str, `"${str}" prints a time with no zone: "3:00 PM" is a different moment for each attendee, and nothing says whose. Shared times (meetings, deadlines, logs, launches) show the zone ("3:00 PM GMT+3"), or the viewer's zone with the event's on hover.`);
  }
  for (const m of code(f).matchAll(/(?:DateTimeFormat|toLocaleString|toLocaleTimeString)\([^)]*?\{([^}]*\bhour\s*:[^}]*)\}/g))
    if (!/timeZoneName|timeZone\s*:/.test(m[1])) add('timezone', f, m.index, false, m[0], 'a time formatted with neither timeZone nor timeZoneName: it silently uses the device\'s zone and doesn\'t say so. Pass the user\'s chosen zone, and timeZoneName: "shortOffset" when the time is shared.');
  for (const m of f.src.matchAll(/<input\b[^>]*type\s*=\s*["']datetime-local["'][^>]*>/g)) {
    const around = f.src.slice(m.index, m.index + 600);
    if (!/zone|tz|GMT|UTC|offset/i.test(around)) add('timezone', f, m.index, false, m[0], 'datetime-local has no zone: the value is a wall time in whatever zone the device is in. Show which zone it is in beside the field, and send the zone (or the instant) with it.');
  }
}

// 6. parse: text people typed handed to new Date() / Date.parse()
if (on('parse')) for (const f of files) {
  for (const m of code(f).matchAll(/(new Date|Date\.parse|moment|dayjs)\(\s*((?:e|ev|event)\.(?:target|currentTarget)\.value|[\w.]*(?:inputValue|inputText|typed|rawText|userInput|searchTerm|textValue)\b|[\w.]*(?:[rR]ef|[iI]nput|[fF]ield|[eE]l|current)\.value)\s*\)/g)) {
    if (/valueOf|\.value\.(getTime|toISOString)/.test(m[0])) continue;
    const around = f.src.slice(Math.max(0, m.index - 600), m.index + 200);
    if (/type\s*=\s*["']date|datetime-local|valueAsDate|valueAsNumber/.test(around)) continue;
    add('parse', f, m.index, /target\.value|\.current\.value|[iI]nput\.value|typed|userInput/.test(m[2]), m[0], `${m[1]}() on what someone typed: "12/24" works in Chrome, is NaN in Safari, "24/12" is Invalid Date everywhere, and "tomorrow 3pm" never works. Parse with a real parser in the user's zone and locale (parse() in the runtime, chrono-node), show what it understood, and keep the field's text as typed.`);
  }
}

// 7. relative: relative labels rendered once and never updated
if (on('relative')) for (const f of files) {
  const c = code(f);
  const hits = [...c.matchAll(/\b(formatDistanceToNow(?:Strict)?|formatDistance|formatRelative|fromNow|toNow|timeAgo|timeago|ago)\s*\(|new Intl\.RelativeTimeFormat|humanize\(\s*true/g)];
  if (!hits.length) continue;
  const ticks = /setInterval|setTimeout\([^)]*(?:tick|update|refresh|now)|useInterval|useNow|useMinute|useTick|useCurrentTime|useTimeAgo|<TimeAgo|<RelativeTime|<relative-time|<time-ago|refreshInterval|requestAnimationFrame|relative\(\s*(document|root|el|this\.\$el)|\$effect|onMount\([^)]*setInterval|interval\(|timer\(/i.test(f.src);
  const nowParam = /\bnow\b\s*[,)}=:]|currentTime|props\.now|\{\s*now\s*\}/.test(c);
  for (const m of hits.slice(0, 6)) {
    const name = m[1] ?? 'RelativeTimeFormat';
    if (name === 'ago' && !/(\.ago\(|\bago\(\s*[\w.]+\s*\))/.test(m[0])) continue;
    if (ticks) continue;
    add('relative', f, m.index, !nowParam && !facts.live, m[0], `${name} renders "3 minutes ago" once: an hour later the page still says 3 minutes, and a list rendered at different times disagrees with itself. Re-render on a schedule that matches the label (each minute under an hour, each hour under a day; one shared timer, paused while the tab is hidden — relative() in the runtime), and put the absolute time in <time datetime> and its title.`);
  }
  for (const m of f.src.matchAll(/<time\b(?![^>]*\b(dateTime|datetime|:datetime)\s*=)[^>]*>/g))
    add('relative', f, m.index, false, m[0], '<time> without datetime: screen readers, search and copy-paste get only "3 min ago". Add datetime with the ISO instant and a title (or tooltip) with the absolute time and zone.');
}

// 8. month-math: setMonth(getMonth() + n) overflows
if (on('month-math')) for (const f of files) {
  for (const m of code(f).matchAll(/\.setMonth\(\s*[\w.]*getMonth\(\)\s*[+-]\s*[\w.]+\s*\)|\.setUTCMonth\(\s*[\w.]*getUTCMonth\(\)\s*[+-]\s*[\w.]+\s*\)/g))
    add('month-math', f, m.index, true, m[0], 'setMonth(getMonth() + 1) on Jan 31 gives Mar 3 (Feb 31 rolls over), and on Mar 31 minus one, Mar 3 again. Add months by calendar and clamp to the month\'s last day (addMonths from date-fns, Temporal, or the runtime\'s month math).');
}

// 9. day-math: days as 24 hours of milliseconds
if (on('day-math')) for (const f of files) {
  for (const m of code(f).matchAll(/([+-]\s*\(?\s*\w*\s*\*?\s*)?(86400000|864e5|8\.64e7|24\s*\*\s*60\s*\*\s*60\s*\*\s*1000|1000\s*\*\s*60\s*\*\s*60\s*\*\s*24|24\s*\*\s*3600\s*\*\s*1000|1000\s*\*\s*3600\s*\*\s*24|ONE_DAY|DAY_MS|MS_PER_DAY|MS_IN_DAY|DAY_IN_MS)\b/g)) {
    const around = f.src.slice(Math.max(0, m.index - 160), m.index + 120);
    if (!/(getTime\(\)|Date\.now\(\)|new Date\(|\+\s*date|\bdate\s*[+-]|setTime|valueOf\(\))/.test(around)) continue;
    if (/Math\.(floor|round)\([^)]*\/\s*(86400000|864e5|8\.64e7|ONE_DAY|DAY_MS|MS_PER_DAY)/.test(around) && /Date\.UTC/.test(around)) continue;   // UTC day numbers: fine
    const ls = f.src.lastIndexOf('\n', m.index) + 1, le = f.src.indexOf('\n', m.index);
    add('day-math', f, m.index, false, f.src.slice(ls, le < 0 ? undefined : le), 'a day as 86,400,000 ms: across a daylight-saving change a day is 23 or 25 hours, so "tomorrow" lands at 11 pm or 1 am, and counting days by dividing gives 0.96. Add days on the calendar (setDate(getDate() + n), date-fns addDays, Temporal) and count days between calendar dates.');
  }
}

// ---------- report ----------
const sure = found.filter(x => x.sure).length, unsure = found.filter(x => !x.sure).length;
if (opt.json) {
  console.log(JSON.stringify({ files: files.length, parser: facts.parser, liveRelative: facts.live, zones: facts.zone, findings: found }, null, 2));
} else {
  console.log(`Scanned ${files.length} files.  date parser: ${facts.parser ? 'yes' : 'no'} · relative labels updated: ${facts.live ? 'somewhere' : 'no'} · time zones handled: ${facts.zone ? 'somewhere' : 'no'}\n`);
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
