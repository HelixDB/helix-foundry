// date-craft.js — date and time input that reads like a person wrote it: a parser for what people
// actually type ("tomorrow 3pm", "next fri", "in 2 weeks", "dec 24", "dec 21 - jan 8", "last 7 days")
// that resolves in the user's time zone and says which reading it chose, a live preview chip whose
// text slides instead of snapping, a two-month range calendar with a hover preview of the range,
// drag across months, presets and a keyboard grid, time zone display that switches in place,
// relative labels ("in 9 days", "3 min ago") that update on their own schedule, and formats that
// never print an ambiguous 01/02. Pair it with date-craft.css. Zero dependencies.
//
//   import { parse, dateField, rangePicker, relative } from "./date-craft.js";
//   parse("next fri 3pm", { now })          { start: Date, end: null, allDay: false, grain: "minute", … }
//   dateField(input, { chip })              live preview chip; Enter commits, ↑/↓ step a day
//   rangePicker(el, { presets: true })      two months, hover preview, drag across months, presets
//   relative(document.body)                 every <time data-relative> stays true, one shared timer
//   relative(date, { now })                 "in 9 days" · "yesterday" · "3 min ago"
//
// Every calendar day is computed in a time zone (opts.timeZone, else the user's own), so "tomorrow"
// is tomorrow where the user is, and midnight never slips a day through UTC. Calls that animate
// return their Animation objects: pause them and set currentTime to scrub. Under
// prefers-reduced-motion nothing slides; every value still changes and is still announced.

export const EASE = "cubic-bezier(.65,0,.25,1)", OUT = "cubic-bezier(.2,0,0,1)", IN = "cubic-bezier(.4,0,1,1)";
export const T = { swap: 260, swapOut: 220, width: 240, month: 360, fade: 120, pill: 160, mark: 200, hint: 700, edge: 600 };
const DAY = 864e5;
const reduced = () => typeof matchMedia === "function" && matchMedia("(prefers-reduced-motion: reduce)").matches;
const nowOf = o => typeof o?.now === "function" ? new Date(o.now()) : o?.now != null ? new Date(o.now) : new Date();
const esc = s => String(s).replace(/[&<>"]/g, c => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" }[c]));
/* a page may be zoomed or scaled around the control (a preview, a slide): rects are visual px, styles layout px */
const scale = el => { const w = el.offsetWidth; return w ? el.getBoundingClientRect().width / w : 1; };

/* ---------------------------------------------------------------------------------------------
   Time zones and calendar days. A "day number" is days since 1970-01-01 on the calendar, with no
   zone: day arithmetic never crosses a DST change. wall() turns a wall-clock time in a zone into
   the instant, zoneParts() the other way.
   --------------------------------------------------------------------------------------------- */
const fmts = new Map();
const dtf = (locale, o) => { const k = locale + JSON.stringify(o); let f = fmts.get(k); if (!f) fmts.set(k, f = new Intl.DateTimeFormat(locale, o)); return f; };
export const localZone = () => Intl.DateTimeFormat().resolvedOptions().timeZone;
export function zoneParts(date, timeZone = localZone()) {
  const p = {};
  for (const x of dtf("en-US", { timeZone, hourCycle: "h23", year: "numeric", month: "numeric", day: "numeric", hour: "numeric", minute: "numeric", second: "numeric" }).formatToParts(date)) p[x.type] = +x.value;
  return { y: p.year, mo: p.month, d: p.day, h: p.hour % 24, mi: p.minute, s: p.second };
}
const offsetAt = (t, tz) => { const p = zoneParts(new Date(t), tz); return Date.UTC(p.y, p.mo - 1, p.d, p.h, p.mi, p.s) - Math.floor(t / 1000) * 1000; };
export function wall(y, mo, d, h = 0, mi = 0, timeZone = localZone()) {
  const g = Date.UTC(y, mo - 1, d, h, mi);
  let t = g - offsetAt(g, timeZone);
  const o2 = offsetAt(t, timeZone);
  if (g - o2 !== t && offsetAt(g - o2, timeZone) === o2) t = g - o2;   // the other side of a DST change
  return new Date(t);
}
export const dayNum = (y, mo, d) => Math.round(Date.UTC(y, mo - 1, d) / DAY);
export const ymd = n => { const t = new Date(n * DAY); return { y: t.getUTCFullYear(), mo: t.getUTCMonth() + 1, d: t.getUTCDate() }; };
const weekday = n => (((n + 4) % 7) + 7) % 7;                    // 0 = Sunday
const monthLen = (y, mo) => new Date(Date.UTC(y, mo, 0)).getUTCDate();
const dayOf = (date, tz) => { const p = zoneParts(date, tz); return dayNum(p.y, p.mo, p.d); };
/* a date's calendar day in a zone, as "YYYY-MM-DD": how plain dates (due dates, birthdays) are stored */
export const plainDay = (date, timeZone = localZone()) => isoDay(dayOf(new Date(date), timeZone));
export const isoDay = n => { const { y, mo, d } = ymd(n); return `${y}-${String(mo).padStart(2, "0")}-${String(d).padStart(2, "0")}`; };
/* months add by calendar, clamped: Jan 31 + 1 month is Feb 28, never Mar 3 */
const addMonths = (n, k) => { const { y, mo, d } = ymd(n), m = (y * 12 + mo - 1) + k, Y = Math.floor(m / 12), M = m - Y * 12 + 1; return dayNum(Y, M, Math.min(d, monthLen(Y, M))); };

/* locale facts: the order people write numeric dates in, the first day of the week, 12 or 24 hours */
const localeCache = new Map();
export function localeInfo(locale) {
  locale ??= typeof navigator !== "undefined" ? navigator.language : "en-US";
  let i = localeCache.get(locale); if (i) return i;
  const order = dtf(locale, { year: "numeric", month: "numeric", day: "numeric" }).formatToParts(new Date(2026, 11, 24)).map(p => p.type[0]).filter(c => "ymd".includes(c)).join("").toUpperCase();
  let first = /^(en-US|ja|he|pt-BR)/.test(locale) ? 0 : 1;          // the fallback where Intl has no week info
  try { const l = new Intl.Locale(locale), w = l.getWeekInfo?.() ?? l.weekInfo; if (w) first = w.firstDay % 7; } catch {}
  const hour12 = /h1[12]/.test(dtf(locale, { hour: "numeric" }).resolvedOptions().hourCycle ?? "h12");
  localeCache.set(locale, i = { locale, order, weekStart: first, hour12 });
  return i;
}

/* ---------------------------------------------------------------------------------------------
   parse(text, opts) — what people type, resolved. Returns null when the text isn't a date.
   { start: Date, end: Date | null, allDay, grain, days?, ambiguous?: { other: Date }, conflict?,
     text, index }   end is the last included day for all-day ranges, the end instant for timed ones.
   --------------------------------------------------------------------------------------------- */
const WD = ["sunday", "monday", "tuesday", "wednesday", "thursday", "friday", "saturday"];
const WD_ABBR = { sun: 0, mon: 1, tue: 2, tues: 2, wed: 3, weds: 3, thu: 4, thur: 4, thurs: 4, fri: 5, sat: 6 };
const MO = ["january", "february", "march", "april", "may", "june", "july", "august", "september", "october", "november", "december"];
const MO_ABBR = { jan: 1, feb: 2, mar: 3, apr: 4, jun: 6, jul: 7, aug: 8, sep: 9, sept: 9, oct: 10, nov: 11, dec: 12 };
const NUMW = { a: 1, an: 1, one: 1, two: 2, three: 3, four: 4, five: 5, six: 6, seven: 7, eight: 8, nine: 9, ten: 10, eleven: 11, twelve: 12, couple: 2, few: 3 };
const UNITS = [["second", /^(s|secs?|seconds?)$/], ["minute", /^(m|mins?|minutes?)$/], ["hour", /^(h|hrs?|hours?)$/], ["day", /^(d|days?)$/],
  ["week", /^(w|wks?|weeks?)$/], ["month", /^(mo|mos|mths?|months?)$/], ["quarter", /^(qtrs?|quarters?)$/], ["year", /^(y|yrs?|years?)$/]];
const PERIODS = new Set(["week", "weekend", "month", "quarter", "year"]);
const PARTS = { morning: [9, 0], afternoon: [14, 0], evening: [18, 0], night: [21, 0], tonight: [20, 0], noon: [12, 0], midday: [12, 0], midnight: [0, 0], eod: [17, 0] };
const FILLER = new Set(["on", "the", "of", "by", "due", "@", "at", "from", "between"]);
/* every word the parser knows, so a half-typed last word can be completed ("next f" → friday) */
const VOCAB = [...WD, ...Object.keys(WD_ABBR), ...MO, ...Object.keys(MO_ABBR), "today", "tomorrow", "tonight", "yesterday", "now", "next", "last", "this", "past", "coming",
  "week", "weekend", "month", "quarter", "year", "days", "weeks", "months", "years", "hours", "minutes", "ago", "later", "end", "start", "noon", "midnight", "morning", "afternoon", "evening", "night"];
/* words that are dates only in a date field, not inside a sentence ("I may", "sun", "march on") */
const RISKY = new Set(["may", "sun", "mar", "sat", "wed", "now", "second", "jun", "night", "morning", "evening", "afternoon", "noon", "a", "an", "dec", "jan"]);

const unitOf = w => UNITS.find(([, re]) => re.test(w))?.[0];
const numOf = w => /^\d+$/.test(w) ? +w : NUMW[w];
const wdOf = w => { if (w in WD_ABBR) return WD_ABBR[w]; const i = WD.findIndex(n => w.length >= 3 && n.startsWith(w)); return i; };
const moOf = w => { if (w in MO_ABBR) return MO_ABBR[w]; const i = MO.indexOf(w); if (i >= 0) return i + 1; const j = MO.findIndex(n => w.length >= 4 && n.startsWith(w)); return j >= 0 ? j + 1 : 0; };
const isTomorrow = w => w === "tmr" || w === "tmrw" || w === "tmw" || (w.length >= 3 && "tomorrow".startsWith(w));
const isYesterday = w => w.length >= 3 && "yesterday".startsWith(w);
const yearOf = w => { if (/^\d{4}$/.test(w)) return +w; if (/^'\d{2}$/.test(w)) return 2000 + +w.slice(1); return 0; };
const dom = w => /^\d{1,2}$/.test(w) && +w >= 1 && +w <= 31 ? +w : 0;

function tokenize(text) {
  const out = [];
  for (const m of String(text).matchAll(/[^\s,]+/g)) {
    let w = m[0].toLowerCase().replace(/[.;!?)]+$/, "").replace(/^[(]+/, "");
    let ord = false;
    if (/^\d{1,2}(st|nd|rd|th)$/.test(w)) { w = w.replace(/\D+$/, ""); ord = true; }
    w = w.replace(/^(\d{1,2}(?::\d{2})?)\s*(a\.m|p\.m)$/, (_, a, b) => a + b[0] + "m").replace(/^(a|p)\.m$/, "$1m");
    /* "21-28", "3-4pm", "9:30–11" split into three tokens; "12-24" alone stays a numeric date */
    const r = w.match(/^(\d{1,2}(?::\d{2})?(?:am|pm|a|p)?)[-–—](\d{1,2}(?::\d{2})?(?:am|pm|a|p)?)$/);
    if (r && (/[:ap]/.test(w) || (out.length && moOf(out.at(-1).w)))) {
      const a = m.index, mid = a + r[1].length;
      out.push({ w: r[1], i: a, e: mid }, { w: "-", i: mid, e: mid + 1 }, { w: r[2], i: mid + 1, e: a + m[0].length });
      continue;
    }
    if (w) out.push({ w, i: m.index, e: m.index + m[0].length, ord });
  }
  return out;
}

function ctxOf(o = {}) {
  const tz = o.timeZone ?? localZone(), now = nowOf(o), info = localeInfo(o.locale);
  return { tz, now, today: dayOf(now, tz), info, weekStart: o.weekStartsOn ?? info.weekStart, prefer: o.prefer ?? "future", order: o.order ?? info.order, inText: !!o.inText };
}

/* a time of day at tokens[k]: "3pm", "3:30 pm", "15:30", "noon", "at 3"; { h, mi, n (tokens used), sure } */
function timeAt(t, k, c) {
  const w = t[k]?.w, nx = t[k + 1]?.w; if (!w) return null;
  const mer = (h, m) => m ? (m[0] === "p" ? (h % 12) + 12 : h % 12) : h;
  let m;
  if ((m = w.match(/^(\d{1,2})(?::(\d{2}))?(am|pm|a|p)$/)) && +m[1] <= 12 && +m[1] > 0) return { h: mer(+m[1], m[3]), mi: +(m[2] ?? 0), n: 1, mer: m[3][0] };
  if ((m = w.match(/^(\d{1,2}):(\d{2})$/)) && +m[1] < 24 && +m[2] < 60) {
    if (/^(am|pm|a|p)$/.test(nx ?? "") && +m[1] <= 12) return { h: mer(+m[1], nx), mi: +m[2], n: 2, mer: nx[0] };
    return { h: guessHour(+m[1], true, c), mi: +m[2], n: 1 };
  }
  if (/^\d{1,2}$/.test(w) && /^(am|pm|a|p)$/.test(nx ?? "") && +w <= 12 && +w > 0) return { h: mer(+w, nx), mi: 0, n: 2, mer: nx[0] };
  if (w in PARTS && w !== "tonight") return { h: PARTS[w][0], mi: PARTS[w][1], n: 1, part: true };
  return null;
}
/* an hour with no am/pm: 13–23 and 0 are 24-hour; with a colon in a 24-hour locale it is literal;
   otherwise 1–6 is afternoon and 7–11 morning, the hours people book */
function guessHour(h, colon, c) {
  if (h === 0 || h >= 13) return h;
  if (colon && !c.info.hour12) return h;
  return h <= 6 ? h + 12 : h;
}

/* a calendar expression with no time in it → { day } | { a, b, grain } | { instant } | { none } | null */
function dateOf(w, c, raw) {
  const n = w.length, T0 = c.today, fut = c.prefer !== "past";
  if (!n) return { none: true };
  const one = n === 1 ? w[0] : null;
  if (one === "now" || (n === 2 && w[0] === "right" && w[1] === "now")) return { instant: +c.now };
  if (one === "today" || one === "tod" || one === "tdy" || one === "tonight") return { day: T0, rel: true };
  if (one && isTomorrow(one)) return { day: T0 + 1, rel: true };
  if (one && isYesterday(one)) return { day: T0 - 1, rel: true };
  if (n === 3 && w[0] === "day" && w[1] === "after" && isTomorrow(w[2])) return { day: T0 + 2, rel: true };
  if (n === 3 && w[0] === "day" && w[1] === "before" && isYesterday(w[2])) return { day: T0 - 2, rel: true };
  const wk0 = T0 - ((weekday(T0) - c.weekStart + 7) % 7);          // first day of this week
  /* weekdays: "fri" is the next one (today excluded), "this fri" the one in this week (or the next
     if it has passed), "next fri" the one in next week, "last fri" the most recent one */
  if (n <= 2) {
    const mod = n === 2 ? w[0] : "", wd = wdOf(w[n - 1]);
    if (wd >= 0 && (!mod || ["this", "next", "last", "coming", "past"].includes(mod))) {
      const ahead = (wd - weekday(T0) + 7) % 7 || 7;
      if (!mod || mod === "coming") return { day: c.prefer === "past" && !mod ? T0 + ahead - 7 : T0 + ahead, rel: true };
      if (mod === "this") { const d = wk0 + ((wd - c.weekStart + 7) % 7); return { day: d < T0 && fut ? d + 7 : d, rel: true }; }
      if (mod === "next") return { day: wk0 + 7 + ((wd - c.weekStart + 7) % 7), rel: true };
      return { day: T0 + ahead - 7, rel: true };
    }
    if (n === 2 && ["this", "next", "last", "past"].includes(w[0]) && PERIODS.has(w[1])) {
      if (c.inText && w[0] === "past") return null;
      const k = w[0] === "this" ? 0 : w[0] === "next" ? 1 : -1;
      return period(w[1], k, c);
    }
  }
  /* "in 2 weeks", "in a month", "3 days ago", "2 weeks from now", "+3d", "2w" */
  {
    let k = 0, sign = 1, num, unit, end = n;
    if (w[0] === "in") k = 1;
    if (w.at(-1) === "ago") { sign = -1; end = n - 1; }
    else if (w.at(-1) === "later") end = n - 1;
    else if (n >= 3 && ["now", "today"].includes(w.at(-1)) && unitOf(w.at(-2))) end = n - 1;   // "2 weeks from now" ("from" is filler)
    const s = w.slice(k, end);
    let cm;
    if (s.length === 1 && (cm = s[0].match(/^\+?(\d+)(mo|d|w|y|h|m)$/))) { num = +cm[1]; unit = unitOf(cm[2]); }
    else if (s.length === 2) { num = numOf(s[0]); unit = unitOf(s[1]); }
    else if (s.length === 3 && s[0] === "couple" && s[1] === "of") { num = 2; unit = unitOf(s[2]); }
    else if (s.length === 1 && k === 1) { num = 1; unit = unitOf(s[0]); }
    const marked = k || end < n || /^\+/.test(raw?.[0] ?? "");      // "in", "ago", "later", "from now" or "+3d"
    if (unit && num != null && (marked || !c.inText)) {
      if (marked || !["second", "minute", "hour"].includes(unit)) {
        const q = sign * num;
        if (unit === "second" || unit === "minute" || unit === "hour") return { instant: +c.now + q * { second: 1e3, minute: 6e4, hour: 36e5 }[unit] };
        if (unit === "day") return { day: T0 + q, rel: true };
        if (unit === "week") return { day: T0 + 7 * q, rel: true };
        return { day: addMonths(T0, q * { month: 1, quarter: 3, year: 12 }[unit]), rel: true };
      }
    }
  }
  /* "last 7 days", "past 2 weeks", "next 30 days": ranges that end (or start) today */
  if (n === 3 && ["last", "past", "next"].includes(w[0]) && numOf(w[1]) && unitOf(w[2]) && !["second", "minute", "hour"].includes(unitOf(w[2]))) {
    const q = numOf(w[1]), u = unitOf(w[2]);
    const span = d => u === "day" ? d + (w[0] === "next" ? q - 1 : -(q - 1)) : u === "week" ? d + (w[0] === "next" ? 7 * q - 1 : -(7 * q - 1))
      : w[0] === "next" ? addMonths(d, q * { month: 1, quarter: 3, year: 12 }[u]) - 1 : addMonths(d, -q * { month: 1, quarter: 3, year: 12 }[u]) + 1;
    return w[0] === "next" ? { a: T0, b: span(T0), grain: "day" } : { a: span(T0), b: T0, grain: "day" };
  }
  /* "end of month", "eom", "start of next week" */
  {
    const short = { eow: ["end", "week"], eom: ["end", "month"], eoq: ["end", "quarter"], eoy: ["end", "year"] }[one];
    let edge, k = 0, p;
    if (short) [edge, p] = short;
    else if ((w[0] === "end" || w[0] === "start" || w[0] === "beginning") && n >= 2) {
      edge = w[0] === "end" ? "end" : "start";
      const rest = w.slice(1);
      if (rest.length === 2 && ["this", "next", "last"].includes(rest[0])) { k = rest[0] === "next" ? 1 : rest[0] === "last" ? -1 : 0; p = rest[1]; }
      else if (rest.length === 1) p = rest[0];
    }
    if (edge && PERIODS.has(p) && p !== "weekend") {
      const r = period(p, k, c);
      /* end of week means the end of the working week: Friday */
      if (p === "week" && edge === "end") { const f = r.a + ((5 - weekday(r.a) + 7) % 7); return { day: f, rel: true }; }
      return { day: edge === "end" ? r.b : r.a, rel: true };
    }
  }
  /* quarters: "q1", "q4 2026", "this quarter" is above */
  {
    const q = (one ?? w[0]).match(/^q([1-4])$/), y = n === 2 ? yearOf(w[1]) : 0;
    if (q && (n === 1 || y) && !(c.inText && !y)) {
      const cy = ymd(T0).y; let Y = y || cy;
      const a = dayNum(Y, 3 * (+q[1] - 1) + 1, 1);
      if (!y && fut && addMonths(a, 3) - 1 < T0) Y++;
      const A = dayNum(Y, 3 * (+q[1] - 1) + 1, 1);
      return { a: A, b: addMonths(A, 3) - 1, grain: "quarter" };
    }
    if (one === "ytd") return { a: dayNum(ymd(T0).y, 1, 1), b: T0, grain: "day" };
    if (one === "mtd") { const { y: Y, mo: M } = ymd(T0); return { a: dayNum(Y, M, 1), b: T0, grain: "day" }; }
  }
  /* ISO 8601: 2026-12-24, 2026-12-24T15:00, with Z or an offset when the source had one */
  if (one && /^\d{4}-\d{2}-\d{2}/.test(one)) {
    const m = one.match(/^(\d{4})-(\d{2})-(\d{2})(?:t(\d{2}):(\d{2})(?::(\d{2}))?(z|[+-]\d{2}:?\d{2})?)?$/);
    if (!m || +m[2] < 1 || +m[2] > 12 || +m[3] < 1 || +m[3] > monthLen(+m[1], +m[2])) return null;
    if (m[4] && m[7]) return { instant: Date.parse(one.toUpperCase()) };
    return m[4] ? { day: dayNum(+m[1], +m[2], +m[3]), time: { h: +m[4], mi: +m[5] } } : { day: dayNum(+m[1], +m[2], +m[3]) };
  }
  /* numeric dates: 12/24, 24.12.2026, 3/4 — read in the locale's order; when both readings are real
     dates the result says so, so the UI can show the month by name */
  if (one && /^\d{1,4}[/.-]\d{1,2}(?:[/.-]\d{2,4})?$/.test(one)) {
    const p = one.split(/[/.-]/).map(Number);
    let y, mo, d, alt = null;
    if (String(one.split(/[/.-]/)[0]).length === 4) [y, mo, d] = p;
    else {
      const dmy = c.order === "DMY";
      [mo, d] = dmy ? [p[1], p[0]] : [p[0], p[1]];
      y = p[2] != null ? (p[2] < 100 ? 2000 + p[2] : p[2]) : 0;
      if (p[0] <= 12 && p[1] <= 12 && p[0] !== p[1]) alt = { mo: d, d: mo };
    }
    /* only one reading is a real date (24/12 in en-US, 12/24 in en-GB): that one, unambiguous */
    if ((mo > 12 || d > 31) && p.length && !alt && String(one.split(/[/.-]/)[0]).length < 4 && d <= 12 && mo <= 31) [mo, d] = [d, mo];
    if (!mo || mo > 12 || !d) return null;
    const r = monthDay(mo, d, y, c); if (!r) return null;
    if (alt) { const o = monthDay(alt.mo, alt.d, y, c); if (o) r.alt = o.day; }
    return r;
  }
  /* month names: "dec 24", "24 dec", "december 24 2027", "dec", "december 2027", "fri dec 18" */
  {
    let s = w, wd = -1;
    if (s.length >= 2 && wdOf(s[0]) >= 0) { wd = wdOf(s[0]); s = s.slice(1); }
    const [p, q, r] = s;
    let mo = 0, d = 0, y = 0;
    if (s.length >= 2 && moOf(p) && dom(q) && (s.length === 2 || (s.length === 3 && (y = yearOf(r))))) { mo = moOf(p); d = dom(q); }
    else if (s.length >= 2 && dom(p) && moOf(q) && (s.length === 2 || (s.length === 3 && (y = yearOf(r))))) { mo = moOf(q); d = dom(p); }
    if (mo) {
      const res = monthDay(mo, d, y, c); if (!res) return null;
      if (wd >= 0 && weekday(res.day) !== wd) res.conflict = true;
      return res;
    }
    if (wd < 0 && s.length <= 2 && moOf(p) && (s.length === 1 || (y = yearOf(q)))) {
      if (c.inText && s.length === 1) return null;
      mo = moOf(p); const cy = ymd(T0).y; let Y = y || cy;
      if (!y && fut && dayNum(Y, mo, monthLen(Y, mo)) < T0) Y++;
      if (!y && !fut && dayNum(Y, mo, 1) > T0) Y--;
      return { a: dayNum(Y, mo, 1), b: dayNum(Y, mo, monthLen(Y, mo)), grain: "month" };
    }
  }
  /* "the 24th": this month, or next month once it has passed */
  if (one && dom(one) && (raw?.ord || raw?.the)) {
    const { y: Y, mo: M } = ymd(T0); let r = monthDay(M, dom(one), Y, c);
    if (r && r.day < T0 && fut) r = monthDay(M === 12 ? 1 : M + 1, dom(one), M === 12 ? Y + 1 : Y, c);
    return r;
  }
  return null;
}
/* a month and day with the year inferred toward the future (or the past, for filters and logs) */
function monthDay(mo, d, y, c) {
  const cy = ymd(c.today).y;
  if (y) return d <= monthLen(y, mo) ? { day: dayNum(y, mo, d) } : null;
  let Y = cy;
  if (d > monthLen(Y, mo) && !(mo === 2 && d === 29)) return null;
  const at = Y2 => d <= monthLen(Y2, mo) ? dayNum(Y2, mo, d) : null;
  let day = at(Y);
  if (c.prefer === "future" && (day == null || day < c.today)) { for (Y = cy + 1; Y < cy + 9 && at(Y) == null; Y++); day = at(Y); }
  if (c.prefer === "past" && (day == null || day > c.today)) { for (Y = cy - 1; Y > cy - 9 && at(Y) == null; Y--); day = at(Y); }
  return day == null ? null : { day };
}
/* this/next/last week, weekend, month, quarter, year → { a, b, grain } */
function period(p, k, c) {
  const T0 = c.today, { y, mo } = ymd(T0);
  if (p === "week") { const a = T0 - ((weekday(T0) - c.weekStart + 7) % 7) + 7 * k; return { a, b: a + 6, grain: "week" }; }
  if (p === "weekend") { let sat = T0 + ((6 - weekday(T0) + 7) % 7); if (weekday(T0) === 0) sat = T0 - 1; sat += 7 * k; return { a: k === 0 && weekday(T0) === 0 ? T0 : sat, b: sat + 1, grain: "weekend" }; }
  if (p === "month") { const a = addMonths(dayNum(y, mo, 1), k); return { a, b: addMonths(a, 1) - 1, grain: "month" }; }
  if (p === "quarter") { const a = addMonths(dayNum(y, 3 * Math.floor((mo - 1) / 3) + 1, 1), 3 * k); return { a, b: addMonths(a, 3) - 1, grain: "quarter" }; }
  const a = dayNum(y + k, 1, 1); return { a, b: dayNum(y + k, 12, 31), grain: "year" };
}

/* one expression: pull the time out, parse what's left as a calendar expression, put them together */
function single(tok, c, base) {
  let t = tok.slice(), time = null;
  const tonight = t.findIndex(x => x.w === "tonight");
  for (let k = 0; k < t.length; k++) {
    let hit = timeAt(t, k, c), from = k;
    if (!hit && t[k].w === "at" && t[k + 1] && /^\d{1,2}(:\d{2})?$/.test(t[k + 1].w)) {
      const [h, mi = 0] = t[k + 1].w.split(":").map(Number);
      if (h < 24 && mi < 60) hit = { h: guessHour(h, t[k + 1].w.includes(":"), c), mi, n: 2 };
      else return null;
    }
    if (hit) { if (time) return null; time = hit; t.splice(from, hit.n); k--; }
  }
  if (!time && tonight >= 0) time = { h: 20, mi: 0, n: 0, part: true };
  const words = t.filter(x => !FILLER.has(x.w));
  const the = t.some(x => x.w === "the");
  let d = dateOf(words.map(x => x.w), c, { ord: words.length === 1 && words[0].ord, the, 0: words[0]?.w });
  /* "fri 3": a bare hour after a day word */
  if (!d && !time && words.length >= 2 && /^\d{1,2}$/.test(words.at(-1).w) && +words.at(-1).w <= 23) {
    const rest = dateOf(words.slice(0, -1).map(x => x.w), c, {});
    if (rest?.rel) { d = rest; time = { h: guessHour(+words.at(-1).w, false, c), mi: 0, n: 1 }; }
  }
  /* the second half of a range leans on the first: "dec 21 - 28", "3pm - 4pm", "fri - mon" */
  if (!d && base && words.length === 1 && dom(words[0].w)) {
    const { y, mo } = ymd(base.day ?? base.b); const dd = dom(words[0].w);
    if (dd <= monthLen(y, mo)) d = { day: dayNum(y, mo, dd) };
  }
  if (!d) return null;
  if (d.none && !time) return null;
  if (d.time && time) return null;
  if (d.time) time = { ...d.time, n: 0 };
  return { ...d, time };
}

function build(r, c, extra = {}) {
  const tz = c.tz, at = (n, tm) => { const { y, mo, d } = ymd(n); return tm ? wall(y, mo, d, tm.h, tm.mi, tz) : wall(y, mo, d, 0, 0, tz); };
  if (r.instant != null) return { start: new Date(r.instant), end: null, allDay: false, grain: "minute", ...extra };
  if (r.a != null) {
    if (r.time) return null;
    return { start: at(r.a), end: at(r.b), allDay: true, grain: r.grain, days: r.b - r.a + 1, ...extra };
  }
  let day = r.none ? c.today : r.day;
  if (r.none && r.time) {
    const s = at(day, r.time);
    if (s < c.now && c.prefer === "future") day++;
  }
  const out = { start: at(day, r.time), end: null, allDay: !r.time, grain: r.time ? "minute" : "day", ...extra };
  if (r.alt != null) out.ambiguous = { other: at(r.alt, r.time) };
  if (r.conflict) out.conflict = true;
  return out;
}

const SEP = new Set(["-", "–", "—", "to", "until", "till", "thru", "through"]);
function parseTokens(tok, c) {
  if (!tok.length) return null;
  /* ranges: "dec 21 - jan 8", "from mon to fri", "between 3 and 5pm", "3-4pm" */
  const k = tok.findIndex((x, i) => i > 0 && i < tok.length - 1 && (SEP.has(x.w) || (x.w === "and" && tok.some(y => y.w === "between"))));
  if (k > 0) {
    const L = tok.slice(0, k).filter((x, i) => i || !["from", "between"].includes(x.w)), R = tok.slice(k + 1);
    let a = single(L, c);
    /* "3 - 4pm": a bare number on the left is a time when the right side is one */
    if (!a && L.length === 1 && /^\d{1,2}(:\d{2})?$/.test(L[0].w) && R.length === 1 && timeAt(R, 0, c)) {
      const [h, m = 0] = L[0].w.split(":").map(Number);
      if (h < 24 && m < 60) a = { none: true, time: { h: guessHour(h, L[0].w.includes(":"), c), mi: m, n: 1 } };
    }
    if (a) {
      let b = single(R, c, a);
      /* "3 - 4pm": the left side takes the right's am/pm when that keeps it before the right */
      if (b?.time && a.time && !a.time.mer && b.time.mer && a.none && b.none) {
        const h = +L.find(x => /^\d/.test(x.w)).w.split(":")[0] % 12, alt = b.time.mer === "p" ? h + 12 : h;
        if (alt * 60 + a.time.mi <= b.time.h * 60 + b.time.mi) a = { ...a, time: { ...a.time, h: alt } };
      }
      /* "mon - fri": a weekday on the right is the first one on or after the left */
      if (b?.rel && a.day != null && b.day != null && R.length === 1 && wdOf(R[0].w) >= 0) b = { ...b, day: a.day + ((weekday(b.day) - weekday(a.day) + 7) % 7) };
      if (b) {
        if (b.none && b.time) b = { ...a, ...b, none: a.none, day: a.day, instant: undefined, time: b.time };
        const A = build(a, c), B = build(b, c);
        if (A && B && !A.end && !B.end) {
          let s = A.start, e = B.start, reversed = false;
          if (A.allDay && B.allDay) {
            /* "dec 21 - jan 8" with no years: the end moves to the next year rather than before the start */
            if (e < s && b.day != null && !R.some(x => yearOf(x.w))) { const { y, mo, d } = ymd(b.day); const n2 = dayNum(y + 1, mo, Math.min(d, monthLen(y + 1, mo))); e = wall(ymd(n2).y, ymd(n2).mo, ymd(n2).d, 0, 0, c.tz); }
            if (e < s) { [s, e] = [e, s]; reversed = true; }
            const days = dayOf(e, c.tz) - dayOf(s, c.tz) + 1;
            return { start: s, end: e, allDay: true, grain: "day", days, ...(reversed && { reversed }) };
          }
          if (A.allDay !== B.allDay) return null;
          if (e <= s && a.none && b.none) e = new Date(+e + DAY);
          if (e < s) { [s, e] = [e, s]; reversed = true; }
          return { start: s, end: e, allDay: false, grain: "minute", ...(reversed && { reversed }) };
        }
      }
    }
  }
  const r = single(tok, c);
  return r ? build(r, c) : null;
}

export function parse(text, opts = {}) {
  const c = ctxOf(opts), tok = tokenize(text);
  if (!tok.length) return null;
  const done = r => r && Object.assign(r, { text: String(text).slice(tok[0].i, tok.at(-1).e), index: tok[0].i });
  const exact = parseTokens(tok, c);
  if (exact || !opts.partial) return done(exact);
  return done(complete(tok, c));
}
/* the last word is still being typed: try every word it could become; if they all agree (or only
   one parses), that is the answer, otherwise there is none yet */
function complete(tok, c) {
  const last = tok.at(-1);
  if (!/^[a-z]+$/.test(last.w)) return null;
  const seen = new Map();
  for (const v of new Set(VOCAB)) {
    if (v === last.w || !v.startsWith(last.w)) continue;
    const r = parseTokens([...tok.slice(0, -1), { ...last, w: v }], c);
    if (r) seen.set(`${+r.start}|${r.end ? +r.end : ""}|${r.allDay}`, r);
  }
  return seen.size === 1 ? [...seen.values()][0] : null;
}

/* find(text, opts) — the date phrase inside a sentence ("Send the report next fri 3pm"), for
   inline highlighting. The longest phrase wins, then the latest; single risky words never count. */
export function find(text, opts = {}) {
  const c = ctxOf({ ...opts, inText: true }), tok = tokenize(text);
  let best = null;
  for (let i = 0; i < tok.length; i++) for (let j = Math.min(tok.length, i + 8); j > i; j--) {
    const span = tok.slice(i, j);
    if (span.length === 1 && (RISKY.has(span[0].w) || /^\d+$/.test(span[0].w) && !span[0].ord)) continue;
    if (FILLER.has(span[0].w) || SEP.has(span.at(-1).w) || SEP.has(span[0].w) || span[0].w === "and") continue;
    const atEnd = j === tok.length && /\S$/.test(String(text));
    let r = parseTokens(span, c);
    if (!r && atEnd && opts.partial && !(span.length === 1 && span[0].w.length < 3)) r = complete(span, c);
    if (!r) continue;
    const len = span.at(-1).e - span[0].i;
    if (!best || len > best.len || (len === best.len && span[0].i > best.index)) best = Object.assign(r, { text: String(text).slice(span[0].i, span.at(-1).e), index: span[0].i, len });
  }
  if (best) delete best.len;
  return best;
}

/* ---------------------------------------------------------------------------------------------
   Formats. Month names, never a numeric 01/02; the year only when it isn't this year (or the range
   spans two); a time zone only when it isn't the viewer's, or when asked.
   --------------------------------------------------------------------------------------------- */
export function format(date, o = {}) {
  const tz = o.timeZone ?? localZone(), now = nowOf(o), d = new Date(date);
  const showYear = o.year === "always" || (o.year !== "never" && zoneParts(d, tz).y !== zoneParts(now, tz).y);
  const f = { timeZone: tz, month: o.month ?? "short", day: "numeric", ...(o.weekday !== false && { weekday: "short" }), ...(showYear && { year: "numeric" }),
    ...(o.time && { hour: "numeric", minute: "2-digit" }), ...(o.zone && { timeZoneName: "shortOffset" }) };
  return tidy(dtf(o.locale, f).format(d));
}
export function formatTime(date, o = {}) {
  return tidy(dtf(o.locale, { timeZone: o.timeZone ?? localZone(), hour: "numeric", minute: "2-digit", ...(o.zone && { timeZoneName: "shortOffset" }) }).format(new Date(date)));
}
export function formatRange(start, end, o = {}) {
  const tz = o.timeZone ?? localZone(), now = nowOf(o), a = new Date(start), b = new Date(end ?? start);
  const ya = zoneParts(a, tz).y, yb = zoneParts(b, tz).y, yn = zoneParts(now, tz).y;
  const f = o.time
    ? { timeZone: tz, hour: "numeric", minute: "2-digit", ...(o.date !== false && { month: "short", day: "numeric", weekday: "short" }) }
    : { timeZone: tz, month: "short", day: "numeric", ...(o.weekday && { weekday: "short" }), ...((ya !== yb || ya !== yn || o.year === "always") && o.year !== "never" && { year: "numeric" }) };
  const fm = dtf(o.locale, f);
  return tidy(fm.formatRange ? fm.formatRange(a, b) : `${fm.format(a)} – ${fm.format(b)}`);
}
/* "GMT+3 · Istanbul": the offset the clock is actually at on that date, and a place people know */
export function zoneName(timeZone = localZone(), date = new Date(), o = {}) {
  const off = dtf(o.locale ?? "en-US", { timeZone, timeZoneName: "shortOffset" }).formatToParts(new Date(date)).find(p => p.type === "timeZoneName")?.value ?? "";
  const city = timeZone.split("/").pop().replace(/_/g, " ");
  return { offset: tidy(off), city, label: timeZone === "UTC" || timeZone === "Etc/UTC" ? "UTC" : `${tidy(off)} · ${city}` };
}
/* typographic minus and thin spaces where Intl puts plain ones */
const tidy = s => s.replace(/GMT-(\d)/g, "GMT−$1").replace(/ /g, " ");

/* describe(result) → the words for a parse result: { date, time, range, relative, label } */
export function describe(r, o = {}) {
  if (!r) return null;
  const opts = { ...o }, rel = relative(r.start, { ...opts, day: r.allDay });
  if (r.end) {
    const range = formatRange(r.start, r.end, { ...opts, time: !r.allDay });
    return { range, relative: rel, days: r.days, label: r.allDay && r.days ? `${range}` : range };
  }
  const date = format(r.start, { ...opts }), time = r.allDay ? "" : formatTime(r.start, opts);
  return { date, time, relative: rel, label: time ? `${date}, ${time}` : date };
}

/* ---------------------------------------------------------------------------------------------
   relative(date, opts) → "in 9 days" · "yesterday" · "3 min ago" · "now"
   relative(element, opts) → keeps every <time datetime data-relative> under it true, on one timer
   that wakes exactly when some label would change, and sleeps while the page is hidden.
   --------------------------------------------------------------------------------------------- */
export function relative(target, o = {}) {
  if (target && typeof target === "object" && "querySelectorAll" in target) return live(target, o);
  const now = nowOf(o), d = new Date(target), tz = o.timeZone ?? localZone();
  const rtf = new Intl.RelativeTimeFormat(o.locale, { numeric: o.numeric ?? "auto", style: o.style ?? "long" });
  const ms = +d - +now, a = Math.abs(ms), s = Math.sign(ms) || 1;
  if (o.absoluteAfter != null && a > o.absoluteAfter) return format(d, { ...o, time: false });
  if (!o.day) {
    if (a < 6e4) return rtf.format(0, "second");
    if (a < 36e5) return rtf.format(s * Math.floor(a / 6e4), "minute");
    if (a < DAY) return rtf.format(s * Math.floor(a / 36e5), "hour");
  }
  const days = dayOf(d, tz) - dayOf(now, tz), ad = Math.abs(days);
  if (ad < 14) return rtf.format(days, "day");
  if (ad < 56) return rtf.format(Math.trunc(days / 7), "week");
  const months = (zoneParts(d, tz).y - zoneParts(now, tz).y) * 12 + zoneParts(d, tz).mo - zoneParts(now, tz).mo;
  if (Math.abs(months) < 12) return rtf.format(months, "month");
  return rtf.format(Math.trunc(months / 12), "year");
}
/* when the label for date would next change, in ms from now */
function nextChange(d, now, o) {
  const ms = +d - +now, a = Math.abs(ms);
  if (!o.day) {
    if (a < 6e4) return ms > 0 ? ms : 6e4 - a;
    if (a < 36e5) return ms > 0 ? (a % 6e4) || 6e4 : 6e4 - (a % 6e4);
    if (a < DAY) return ms > 0 ? (a % 36e5) || 36e5 : 36e5 - (a % 36e5);
  }
  const tz = o.timeZone ?? localZone(), { y, mo, d: dd } = ymd(dayOf(now, tz) + 1);
  return +wall(y, mo, dd, 0, 0, tz) - +now;
}
function live(root, o = {}) {
  const els = new Set(), sel = o.selector ?? "time[data-relative]";
  let timer = 0, dead = false;
  const scan = () => { if (root.matches?.(sel)) els.add(root); root.querySelectorAll(sel).forEach(e => els.add(e)); };
  const tick = () => {
    clearTimeout(timer); if (dead) return;
    const now = nowOf(o); let soon = Infinity;
    for (const el of els) {
      if (!el.isConnected) { els.delete(el); continue; }
      const d = new Date(el.getAttribute("datetime") ?? el.dataset.relative);
      if (isNaN(d)) continue;
      const eo = { ...o, now, day: el.dataset.relative === "day" };
      const text = relative(d, eo);
      if (el.textContent !== text) el.textContent = text;                 // quiet: updates that happen on their own don't move
      if (!el.title && o.title !== false) el.title = `${format(d, { ...o, time: !eo.day, year: "always" })}${eo.day ? "" : " " + zoneName(o.timeZone, d).offset}`;
      soon = Math.min(soon, nextChange(d, now, eo));
    }
    if (soon < Infinity && (typeof document === "undefined" || document.visibilityState !== "hidden") && !o.manual) timer = setTimeout(tick, Math.min(2 ** 31 - 1, soon + 50));
  };
  const vis = () => document.visibilityState === "visible" ? tick() : clearTimeout(timer);
  const mo = typeof MutationObserver !== "undefined" ? new MutationObserver(() => { scan(); tick(); }) : null;
  scan(); tick();
  if (typeof document !== "undefined") document.addEventListener("visibilitychange", vis);
  mo?.observe(root, { childList: true, subtree: true });
  return { update: now => { if (now != null) o = { ...o, now }; tick(); }, add: el => { els.add(el); tick(); }, destroy() { dead = true; clearTimeout(timer); mo?.disconnect(); if (typeof document !== "undefined") document.removeEventListener("visibilitychange", vis); } };
}

/* ---------------------------------------------------------------------------------------------
   swap(el, html) — a value changes in place: the old text slides up and out, the new one in from
   below, and the box eases to its new width, so nothing beside it jumps. dir -1 slides down
   (an earlier time, a smaller number).
   --------------------------------------------------------------------------------------------- */
export function swap(el, html, o = {}) {
  const cur = el.dataset.dcSwap ?? el.innerHTML;
  if (cur === html) return [];
  el.dataset.dcSwap = html;
  el.querySelectorAll(":scope > .dc-swap-out").forEach(g => g.remove());
  const prev = el.querySelector(":scope > .dc-swap-in")?.innerHTML ?? el.innerHTML;
  if (reduced() || !el.isConnected || o.animate === false || !el.getClientRects().length) { el.innerHTML = `<span class="dc-swap-in">${html}</span>`; return []; }
  const k = scale(el), w0 = el.getBoundingClientRect().width / k;
  el.getAnimations().forEach(a => a.cancel());
  el.innerHTML = `<span class="dc-swap-in">${html}</span>`;
  const w1 = el.getBoundingClientRect().width / k;
  const ghost = document.createElement("span"); ghost.className = "dc-swap-out"; ghost.setAttribute("aria-hidden", "true"); ghost.innerHTML = prev;
  if (o.align === "end") ghost.style.right = "0"; else ghost.style.left = "0";
  el.prepend(ghost);
  /* each value travels a full line, so the two never overlap inside the clipped slot */
  const dir = o.dir ?? 1, dist = o.distance ?? "100%", D = o.duration ?? T.swap, up = dir > 0 ? "-" : "", down = dir > 0 ? "" : "-";
  const out = ghost.animate({ transform: ["translateY(0)", `translateY(${up}${dist})`], opacity: [1, 0] }, { duration: o.durationOut ?? T.swapOut, easing: EASE, fill: "forwards" });
  out.finished.then(() => ghost.remove(), () => {});
  const inn = el.lastElementChild.animate({ transform: [`translateY(${down}${dist})`, "translateY(0)"], opacity: [0, 1] }, { duration: D, easing: EASE, delay: o.delay ?? 40, fill: "backwards" });
  const anims = [out, inn];
  if (Math.abs(w1 - w0) > 0.5 && o.width !== false) anims.push(el.animate({ width: [`${w0}px`, `${w1}px`] }, { duration: o.widthDuration ?? T.width, easing: EASE }));
  return anims;
}

/* ---------------------------------------------------------------------------------------------
   dateField(input, opts) — a text field that understands dates, with a live preview chip.
   The chip shows what the text means as you type; a half-typed word holds the last answer dimmed
   rather than flashing an error; a hint appears only after a pause. Enter (or blur) commits:
   the field keeps what the user typed and the value is the resolved date. ↑/↓ step a day.
   With { inText: true } the field is free text (a task title) and the date phrase is highlighted.
   --------------------------------------------------------------------------------------------- */
export function dateField(input, o = {}) {
  const field = input.closest(".dc-field") ?? input.parentElement;
  const chip = o.chip ?? field.querySelector(".dc-chip");
  const body = chip?.querySelector(".dc-chip-text") ?? chip;
  const empty = o.empty ?? body?.innerHTML ?? "";
  let mirror = null, value = null, last = null, timer = 0, marked = null;
  if (o.inText) {
    field.dataset.inText = "";
    mirror = field.querySelector(".dc-mirror") ?? field.insertBefore(Object.assign(document.createElement("div"), { className: "dc-mirror" }), input);
    mirror.setAttribute("aria-hidden", "true");
    /* the mirror sits exactly over the input's content box and sets its text the same way */
    const cs = getComputedStyle(input);
    for (const k of ["fontFamily", "fontSize", "fontWeight", "fontStyle", "letterSpacing", "wordSpacing", "lineHeight", "textIndent", "textTransform", "fontFeatureSettings", "fontVariantNumeric",
      "paddingTop", "paddingRight", "paddingBottom", "paddingLeft", "borderTopWidth", "borderRightWidth", "borderBottomWidth", "borderLeftWidth", "borderStyle"]) mirror.style[k] = cs[k];
    Object.assign(mirror.style, { boxSizing: "border-box", left: `${input.offsetLeft}px`, top: `${input.offsetTop}px`, width: `${input.offsetWidth}px`, height: `${input.offsetHeight}px`, display: "flex", alignItems: "center" });
  }
  if (chip) { chip.id ||= `dc-chip-${Math.random().toString(36).slice(2, 8)}`; input.setAttribute("aria-describedby", [input.getAttribute("aria-describedby"), chip.id].filter(Boolean).join(" ")); }
  const ctx = () => ({ now: nowOf(o), locale: o.locale, timeZone: o.timeZone, prefer: o.prefer, order: o.order, weekStartsOn: o.weekStartsOn });
  const words = r => {
    const d = describe(r, ctx());
    const main = r.end ? d.range : d.label;
    const amb = r.ambiguous ? ` <span class="dc-chip-note">not ${esc(format(r.ambiguous.other, { ...ctx(), weekday: false }))}</span>` : "";
    return o.render ? o.render(r, d) : `<span class="dc-chip-main">${esc(main)}</span>${o.relative === false ? "" : ` <span class="dc-chip-rel">${esc(r.end ? `${r.days ?? ""}${r.days ? (r.days === 1 ? " day" : " days") : ""}` : d.relative)}</span>`}${amb}`;
  };
  const paintMark = r => {
    if (!mirror) return;
    const s = input.value;
    if (!r) { mirror.innerHTML = `<span>${esc(s)}&#8203;</span>`; marked = null; return; }
    const a = r.index, b = r.index + r.text.length;
    mirror.innerHTML = `<span>${esc(s.slice(0, a))}<mark class="dc-mark">${esc(s.slice(a, b))}</mark>${esc(s.slice(b))}&#8203;</span>`;
    const m = mirror.querySelector("mark");
    if (marked == null || marked !== a) {
      if (!reduced() && m.isConnected) m.animate({ backgroundColor: ["transparent", getComputedStyle(m).backgroundColor], color: [getComputedStyle(mirror).color, getComputedStyle(m).color] }, { duration: o.markDuration ?? T.mark, easing: OUT });
    }
    marked = a;
    mirror.scrollLeft = input.scrollLeft;
  };
  const show = (state, html, dir) => {
    if (!chip) return [];
    chip.dataset.state = state;
    return body ? swap(body, html, { dir, ...o.swap }) : [];
  };
  const run = () => {
    clearTimeout(timer);
    const s = input.value, partial = input.selectionStart == null || input.selectionStart >= s.length;
    const r = (o.inText ? find : parse)(s, { ...ctx(), partial });
    paintMark(r);
    if (r) {
      const dir = last && r.start < last.start ? -1 : 1;
      last = r; o.onPreview?.(r);
      return show(r.ambiguous || r.conflict ? "ambiguous" : "ok", words(r), dir);
    }
    if (!s.trim() || o.inText) { last = null; o.onPreview?.(null); return show("empty", empty, -1); }
    if (chip) chip.dataset.state = last ? "pending" : "empty";
    if (o.hintDelay !== Infinity) timer = setTimeout(() => { if (!parse(input.value, ctx())) { last = null; show("hint", esc(o.hint ?? `Try “tomorrow 3pm”, “next fri” or “dec 24”`)); } }, o.hintDelay ?? T.hint);
    return [];
  };
  const commit = () => {
    const r = (o.inText ? find : parse)(input.value, ctx());
    if (!r) { if (input.value.trim() && !o.inText) { chip && (chip.dataset.state = "error"); input.setAttribute("aria-invalid", "true"); } return null; }
    input.removeAttribute("aria-invalid");
    value = r; input.dataset.value = r.allDay ? isoDay(dayOf(r.start, o.timeZone ?? localZone())) : r.start.toISOString();
    announce(describe(r, ctx()).label);
    o.onChange?.(r);
    return r;
  };
  const step = k => {
    const r = last ?? value; if (!r || o.inText) return;
    const tz = o.timeZone ?? localZone(), p = zoneParts(r.start, tz), n = dayNum(p.y, p.mo, p.d) + k, { y, mo, d } = ymd(n);
    const s = r.allDay ? wall(y, mo, d, 0, 0, tz) : wall(y, mo, d, p.h, p.mi, tz);
    input.value = r.allDay ? format(s, { ...ctx() }) : `${format(s, { ...ctx() })}, ${formatTime(s, ctx())}`;
    run();
  };
  const onKey = e => {
    if (e.key === "Enter" && !o.inText) { if (commit()) e.preventDefault(); }
    else if ((e.key === "ArrowUp" || e.key === "ArrowDown") && !o.inText && (last || value)) { e.preventDefault(); step((e.key === "ArrowUp" ? 1 : -1) * (e.shiftKey ? 7 : 1)); }
    else if (e.key === "Escape" && value && !o.inText) { input.value = value.text; run(); }
  };
  const onScroll = () => { if (mirror) mirror.scrollLeft = input.scrollLeft; };
  input.addEventListener("input", run); input.addEventListener("keydown", onKey); input.addEventListener("blur", commit); input.addEventListener("scroll", onScroll);
  if (input.value) run(); else paintMark(null);
  return {
    get value() { return value; }, get preview() { return last; },
    set(text) { input.value = text; return run(); }, commit, run,
    destroy() { clearTimeout(timer); input.removeEventListener("input", run); input.removeEventListener("keydown", onKey); input.removeEventListener("blur", commit); input.removeEventListener("scroll", onScroll); },
  };
}

/* ---------------------------------------------------------------------------------------------
   rangePicker(el, opts) — a range calendar: N months side by side (always six weeks tall, so it
   never changes height), presets, a hover preview of the range from the first day you picked,
   drag across days and months, a keyboard grid, and a summary line with the length and time zone.
   --------------------------------------------------------------------------------------------- */
export const PRESETS = [
  ["Today", t => [t, t]], ["Yesterday", t => [t - 1, t - 1]], ["Last 7 days", t => [t - 6, t]], ["Last 30 days", t => [t - 29, t]],
  ["This month", t => { const { y, mo } = ymd(t); return [dayNum(y, mo, 1), t]; }],
  ["Last month", t => { const { y, mo } = ymd(t), a = addMonths(dayNum(y, mo, 1), -1); return [a, dayNum(y, mo, 1) - 1]; }],
  ["This quarter", t => { const { y, mo } = ymd(t); return [dayNum(y, 3 * Math.floor((mo - 1) / 3) + 1, 1), t]; }],
  ["This year", t => [dayNum(ymd(t).y, 1, 1), t]],
].map(([label, range]) => ({ label, range }));
const CHEV = d => `<svg viewBox="0 0 16 16" width="16" height="16" aria-hidden="true"><path d="${d}" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"/></svg>`;

export function rangePicker(el, o = {}) {
  const tz = o.timeZone ?? localZone(), N = o.months ?? 2, info = localeInfo(o.locale), ws = o.weekStartsOn ?? info.weekStart;
  const single = o.mode === "single";
  const today = () => dayOf(nowOf(o), tz);
  const toDn = v => v == null ? null : typeof v === "number" ? v : typeof v === "string" && /^\d{4}-\d{2}-\d{2}$/.test(v) ? dayNum(...v.split("-").map(Number)) : dayOf(new Date(v), tz);
  let value = o.value ? [toDn(o.value.start ?? o.value[0]), toDn(o.value.end ?? o.value[1] ?? o.value.start ?? o.value[0])] : null;
  let anchor = null, hover = null, focusDn = value?.[0] ?? today(), drag = null, edgeTimer = 0, keyboard = false, wasPv = false;
  const mi = n => { const { y, mo } = ymd(n); return y * 12 + mo - 1; };
  const first = m => dayNum(Math.floor(m / 12), (m % 12) + 1, 1);
  let view = o.view != null ? mi(toDn(o.view)) : value ? Math.max(mi(value[0]), mi(value[1]) - N + 1) : mi(today()) - (N > 1 && o.past ? N - 1 : 0);
  const presets = o.presets === true ? PRESETS : o.presets || [];
  const fmtMonth = m => dtf(o.locale, { month: "long", year: "numeric", timeZone: "UTC" }).format(new Date(first(m) * DAY));
  const fmtLong = n => dtf(o.locale, { weekday: "long", month: "long", day: "numeric", year: "numeric", timeZone: "UTC" }).format(new Date(n * DAY));
  const wkNames = Array.from({ length: 7 }, (_, i) => { const n = 3 + ((ws + i) % 7); return [dtf(o.locale, { weekday: "short", timeZone: "UTC" }).format(new Date(n * DAY)), dtf(o.locale, { weekday: "long", timeZone: "UTC" }).format(new Date(n * DAY))]; });
  const allowed = n => (o.min == null || n >= toDn(o.min)) && (o.max == null || n <= toDn(o.max));

  el.classList.add("dc-picker"); el.style.setProperty("--dc-months", N);
  el.innerHTML = `${presets.length ? `<div class="dc-presets" role="group" aria-label="${esc(o.presetsLabel ?? "Presets")}">${presets.map((p, i) => `<button type="button" class="dc-preset" data-i="${i}" aria-pressed="false">${esc(p.label)}</button>`).join("")}</div>` : ""}
<div class="dc-cal"><div class="dc-nav"><button type="button" class="dc-prev" aria-label="Previous month">${CHEV("M10 3.5 5.5 8l4.5 4.5")}</button><button type="button" class="dc-next" aria-label="Next month">${CHEV("M6 3.5 10.5 8 6 12.5")}</button></div>
<div class="dc-viewport"><div class="dc-track"></div></div></div>
${o.footer === false ? "" : `<div class="dc-foot"><div class="dc-summary"><span class="dc-out dc-swap"></span><span class="dc-len dc-swap"></span></div><span class="dc-zone">${esc(zoneName(tz, nowOf(o)).label)}</span></div>`}`;
  const track = el.querySelector(".dc-track"), out = el.querySelector(".dc-out"), len = el.querySelector(".dc-len");

  const monthHTML = m => {
    const a = first(m), lead = (weekday(a) - ws + 7) % 7, L = monthLen(Math.floor(m / 12), (m % 12) + 1);
    let rows = "";
    for (let r = 0; r < 6; r++) {
      rows += `<div class="dc-row" role="row">`;
      for (let c = 0; c < 7; c++) {
        const i = r * 7 + c - lead, n = a + i;
        rows += i < 0 || i >= L ? `<div class="dc-cell" role="gridcell" data-out></div>`
          : `<div class="dc-cell" role="gridcell" data-dn="${n}"${c === 0 || i === 0 ? ' data-l=""' : ""}${c === 6 || i === L - 1 ? ' data-r=""' : ""}><button type="button" class="dc-day" tabindex="-1" data-dn="${n}" aria-label="${esc(fmtLong(n))}"${allowed(n) ? "" : ' aria-disabled="true"'}>${i + 1}</button></div>`;
      }
      rows += `</div>`;
    }
    return `<div class="dc-month" data-m="${m}"><div class="dc-caption">${esc(fmtMonth(m))}</div><div class="dc-grid" role="grid" aria-label="${esc(fmtMonth(m))}"><div class="dc-row dc-wk" role="row">${wkNames.map(([s, l]) => `<span role="columnheader" aria-label="${esc(l)}">${esc(s)}</span>`).join("")}</div>${rows}</div></div>`;
  };
  /* rebuilding the months keeps keyboard focus on the same day */
  const render = (from = view, count = N) => {
    const had = track.contains(document.activeElement);
    track.innerHTML = Array.from({ length: count }, (_, i) => monthHTML(from + i)).join(""); paint();
    if (had) track.querySelector(`.dc-day[data-dn="${focusDn}"]`)?.focus({ preventScroll: true });
  };

  /* what each day shows: the committed range, or the preview while a range is being picked */
  const paint = () => {
    const T0 = today(), pv = anchor != null ? [Math.min(anchor, hover ?? anchor), Math.max(anchor, hover ?? anchor)] : null;
    const [a, b] = pv ?? value ?? [null, null];
    for (const cell of track.querySelectorAll(".dc-cell[data-dn]")) {
      const n = +cell.dataset.dn, btn = cell.firstElementChild;
      const st = a == null || n < a || n > b ? "" : a === b ? "single" : n === a ? "start" : n === b ? "end" : "mid";
      if (pv) { cell.dataset.preview = st; delete cell.dataset.range; } else { cell.dataset.range = st; delete cell.dataset.preview; }
      if (!st) { delete cell.dataset.range; delete cell.dataset.preview; }
      cell.toggleAttribute("data-anchor", pv != null && n === anchor);
      btn.toggleAttribute("data-today", n === T0);
      btn.setAttribute("aria-selected", String(!!st && !pv));
      btn.tabIndex = n === focusDn ? 0 : -1;
    }
    presets.forEach((p, i) => { const [x, y] = p.range(T0); el.querySelector(`.dc-preset[data-i="${i}"]`)?.setAttribute("aria-pressed", String(!pv && !!value && value[0] === x && value[1] === y)); });
    summary(pv);
  };
  const summary = pv => {
    if (!out) return;
    const r = pv ?? value;
    el.toggleAttribute("data-previewing", !!pv);
    if (!r) { out.textContent = o.placeholder ?? "Pick a start date"; len.textContent = ""; wasPv = false; return; }
    const s = wall(ymd(r[0]).y, ymd(r[0]).mo, ymd(r[0]).d, 0, 0, tz), e = wall(ymd(r[1]).y, ymd(r[1]).mo, ymd(r[1]).d, 0, 0, tz);
    const text = esc(r[0] === r[1] ? format(s, { now: nowOf(o), locale: o.locale, timeZone: tz, weekday: false, year: "always" }) : formatRange(s, e, { now: nowOf(o), locale: o.locale, timeZone: tz, year: "always" }));
    const d = r[1] - r[0] + 1, lt = `${d} ${d === 1 ? "day" : "days"}`;
    /* entering or leaving the preview slides; the preview itself follows the pointer without motion */
    if (pv && wasPv) { out.dataset.dcSwap = text; out.innerHTML = `<span class="dc-swap-in">${text}</span>`; len.dataset.dcSwap = lt; len.innerHTML = `<span class="dc-swap-in">${lt}</span>`; return; }
    wasPv = !!pv;
    swap(out, text); swap(len, lt);
  };

  /* months move by sliding when it's one step, by a short directional fade when it's a jump */
  let shiftAnims = [];
  const show = (m, { animate = true } = {}) => {
    if (m === view) return [];
    const d = m - view;
    shiftAnims.forEach(a => a.cancel()); shiftAnims = [];
    el.querySelectorAll(".dc-ghost").forEach(g => g.remove());
    if (!animate || reduced() || !el.isConnected || !track.getClientRects().length) { view = m; render(); return []; }
    const k = scale(track);
    if (Math.abs(d) === 1) {
      render(Math.min(view, m), N + 1);
      const ms = [...track.children], step = (ms[1].getBoundingClientRect().left - ms[0].getBoundingClientRect().left) / k;
      const x0 = d > 0 ? 0 : -step, x1 = d > 0 ? -step : 0;
      view = m;
      const opt = { duration: o.monthDuration ?? T.month, easing: EASE, fill: "forwards" };
      shiftAnims = [track.animate({ transform: [`translateX(${x0}px)`, `translateX(${x1}px)`] }, opt),
        (d > 0 ? ms[0] : ms.at(-1)).animate({ opacity: [1, 0] }, { ...opt, easing: OUT, duration: opt.duration * 0.7 }),
        (d > 0 ? ms.at(-1) : ms[0]).animate({ opacity: [0, 1] }, { ...opt, easing: IN })];
      shiftAnims[0].finished.then(() => { shiftAnims = []; render(); }, () => {});
      return shiftAnims;
    }
    const ghost = track.cloneNode(true); ghost.classList.add("dc-ghost"); ghost.setAttribute("aria-hidden", "true");
    ghost.querySelectorAll("[id]").forEach(x => x.removeAttribute("id"));
    track.parentElement.append(ghost);
    view = m; render();
    const s = Math.sign(d), D = o.monthDuration ?? T.month;
    shiftAnims = [ghost.animate({ transform: ["translateX(0)", `translateX(${-s * 24}px)`], opacity: [1, 0] }, { duration: D * 0.6, easing: IN, fill: "forwards" }),
      track.animate({ transform: [`translateX(${s * 24}px)`, "translateX(0)"], opacity: [0, 1] }, { duration: D, easing: OUT, delay: D * 0.25, fill: "backwards" })];
    shiftAnims[0].finished.then(() => ghost.remove(), () => {});
    return shiftAnims;
  };
  /* show the range's end; when the whole range fits, show all of it */
  const reveal = (a, b) => {
    if (mi(a) >= view && mi(b) <= view + N - 1) return [];
    return show(mi(b) - mi(a) < N ? Math.max(mi(a), mi(b) - N + 1) : mi(b) - N + 1);
  };

  const commit = (a, b, why) => {
    if (b < a) [a, b] = [b, a];
    value = [a, b]; anchor = hover = null; drag = null;
    paint();
    const r = get();
    o.onChange?.(r, why);
    announce(`${r.label}, ${r.days} ${r.days === 1 ? "day" : "days"} selected`);
    return r;
  };
  const get = () => {
    if (!value) return null;
    const [s, e] = value.map(n => { const { y, mo, d } = ymd(n); return wall(y, mo, d, 0, 0, tz); });
    return { start: s, end: e, days: value[1] - value[0] + 1, from: isoDay(value[0]), to: isoDay(value[1]), label: formatRange(s, e, { now: nowOf(o), locale: o.locale, timeZone: tz }) };
  };
  const preview = n => { if (anchor == null || n === hover) return; hover = n; paint(); o.onPreview?.(n); };
  const pick = n => {
    if (!allowed(n)) return;
    if (single) return commit(n, n, "click");
    if (anchor == null) { anchor = hover = n; focusDn = n; paint(); return; }
    return commit(anchor, n, "click");
  };

  /* pointer: press starts a range, moving previews it (across the gap between months too: a point
     between days keeps the last day, so the band never blinks), release on another day commits it */
  const dayAt = (x, y) => { const t = document.elementFromPoint(x, y)?.closest?.(".dc-day[data-dn]"); return t && el.contains(t) ? +t.dataset.dn : null; };
  const onDown = e => {
    if (e.button !== 0) return;
    const t = e.target.closest?.(".dc-day[data-dn]"); if (!t || t.getAttribute("aria-disabled") === "true") return;
    keyboard = false;
    const n = +t.dataset.dn;
    drag = { n, second: anchor != null, id: e.pointerId };
    if (single) return;
    if (anchor == null) { anchor = hover = n; focusDn = n; paint(); }
    try { el.setPointerCapture(e.pointerId); } catch {}
  };
  const onMove = e => {
    if (anchor == null) return;
    const n = dayAt(e.clientX, e.clientY);
    if (n != null && allowed(n)) preview(n);
    const nav = document.elementFromPoint(e.clientX, e.clientY)?.closest?.(".dc-prev,.dc-next");
    if (drag && nav && !edgeTimer) edgeTimer = setTimeout(() => { edgeTimer = 0; show(view + (nav.classList.contains("dc-next") ? 1 : -1)); }, o.edgeDelay ?? T.edge);
    else if (!nav && edgeTimer) { clearTimeout(edgeTimer); edgeTimer = 0; }
  };
  const onUp = e => {
    if (!drag) return;
    clearTimeout(edgeTimer); edgeTimer = 0;
    const n = dayAt(e.clientX, e.clientY) ?? hover, d = drag; drag = null;
    if (single) { if (n != null) commit(n, n, "click"); return; }
    if (n == null) return;
    if (n !== d.n || d.second) commit(anchor, n, n !== d.n ? "drag" : "click");
  };
  const onLeave = e => { if (anchor != null && !drag && !el.contains(e.relatedTarget)) { /* keep the preview where it was */ } };
  const onClick = e => {
    const p = e.target.closest?.(".dc-preset");
    if (p) { const [a, b] = presets[+p.dataset.i].range(today()); focusDn = b; reveal(a, b); commit(a, b, "preset"); return; }
    if (e.target.closest?.(".dc-prev")) show(view - 1);
    if (e.target.closest?.(".dc-next")) show(view + 1);
    if (e.detail === 0) { const t = e.target.closest?.(".dc-day[data-dn]"); if (t) pick(+t.dataset.dn); }   // Enter/Space on a day button
  };
  /* keyboard: one tab stop in the grid; arrows a day or a week, Home/End the week's ends, PageUp/
     PageDown a month (Shift: a year), Enter picks; the preview follows focus once a start is set */
  const move = (n, opts = {}) => {
    if (!allowed(n)) return;
    focusDn = n; keyboard = opts.keyboard ?? true;
    if (mi(n) < view) show(mi(n)); else if (mi(n) > view + N - 1) show(mi(n) - N + 1);
    if (anchor != null) hover = n;
    paint();
    if (keyboard && !opts.silent) track.querySelector(`.dc-day[data-dn="${n}"]`)?.focus({ preventScroll: true });
  };
  const key = name => {
    const n = focusDn, { y, mo, d } = ymd(n), col = (weekday(n) - ws + 7) % 7;
    const mo2 = k => { const t = addMonths(dayNum(y, mo, 1), k), { y: Y, mo: M } = ymd(t); return dayNum(Y, M, Math.min(d, monthLen(Y, M))); };
    const to = { ArrowLeft: n - 1, ArrowRight: n + 1, ArrowUp: n - 7, ArrowDown: n + 7, Home: n - col, End: n + 6 - col, PageUp: mo2(-1), PageDown: mo2(1), "Shift+PageUp": mo2(-12), "Shift+PageDown": mo2(12) }[name];
    if (to != null) { move(to); return true; }
    if (name === "Enter" || name === " ") { pick(n); return true; }
    if (name === "Escape" && anchor != null) { anchor = hover = null; paint(); return true; }
    return false;
  };
  const onFocus = e => { const t = e.target.closest?.(".dc-day[data-dn]"); if (t && +t.dataset.dn !== focusDn) { focusDn = +t.dataset.dn; track.querySelectorAll(".dc-day[data-dn]").forEach(b => { b.tabIndex = +b.dataset.dn === focusDn ? 0 : -1; }); } };
  const onKey = e => {
    if (!e.target.closest?.(".dc-day") || e.key === "Enter" || e.key === " ") return;   // the button's own click picks the day
    onFocus(e);
    const name = (e.shiftKey && e.key.startsWith("Page") ? "Shift+" : "") + e.key;
    if (key(name)) e.preventDefault();
  };
  el.addEventListener("pointerdown", onDown); el.addEventListener("pointermove", onMove); el.addEventListener("pointerup", onUp);
  el.addEventListener("pointerleave", onLeave); el.addEventListener("click", onClick); el.addEventListener("keydown", onKey); el.addEventListener("focusin", onFocus);
  render();
  return {
    el, get value() { return get(); }, get view() { return view; },
    set(v, { animate = true } = {}) { const a = toDn(v.start ?? v[0]), b = toDn(v.end ?? v[1] ?? a); if (animate) reveal(a, b); else { view = Math.max(mi(a), mi(b) - N + 1); render(); } return commit(a, b, "set"); },
    preset(i) { const p = typeof i === "number" ? presets[i] : presets.find(x => x.label === i); if (!p) return null; const [a, b] = p.range(today()); focusDn = b; reveal(a, b); return commit(a, b, "preset"); },
    show: (y, m, opts) => show(y * 12 + m - 1, opts), next: () => show(view + 1), prev: () => show(view - 1),
    start: n => { anchor = hover = toDn(n); paint(); }, preview: n => preview(toDn(n)), pick: n => pick(toDn(n)), move: (n, opts) => move(toDn(n), opts), key,
    clear() { value = null; anchor = hover = null; paint(); },
    destroy() { clearTimeout(edgeTimer); shiftAnims.forEach(a => a.cancel()); ["pointerdown", "pointermove", "pointerup", "pointerleave", "click", "keydown", "focusin"].forEach((t, i) => el.removeEventListener(t, [onDown, onMove, onUp, onLeave, onClick, onKey, onFocus][i])); },
  };
}

/* ---------------------------------------------------------------------------------------------
   zoned(el, { start, end, zones, zone, home }) — one event's time shown in a chosen zone; set(zone)
   slides the date, time and zone name to their new values (later slides up, earlier down) and
   marks a day shift ("+1 day") against the home zone.
   --------------------------------------------------------------------------------------------- */
export function zoned(el, o = {}) {
  el.classList.add("dc-zoned");
  el.innerHTML = `<div class="dc-zline"><span class="dc-zdate dc-swap"></span><span class="dc-zshift"></span></div><div class="dc-ztime dc-swap"></div><div class="dc-zname dc-swap"></div>`;
  const [date, shift, time, name] = [".dc-zdate", ".dc-zshift", ".dc-ztime", ".dc-zname"].map(s => el.querySelector(s));
  const home = o.home ?? o.zone ?? localZone();
  let zone = null;
  const wallMin = (d, tz) => { const p = zoneParts(d, tz); return dayNum(p.y, p.mo, p.d) * 1440 + p.h * 60 + p.mi; };
  const set = (tz, { animate = true } = {}) => {
    const prev = zone; zone = tz;
    const dir = prev ? Math.sign(wallMin(o.start, tz) - wallMin(o.start, prev)) || 1 : 1, opt = { dir, animate: animate && !!prev };
    const ds = dayOf(new Date(o.start), tz) - dayOf(new Date(o.start), home);
    const anims = [
      ...swap(date, esc(format(o.start, { now: nowOf(o), locale: o.locale, timeZone: tz })), opt),
      ...swap(time, esc(o.end ? formatRange(o.start, o.end, { locale: o.locale, timeZone: tz, time: true, date: false }) : formatTime(o.start, { locale: o.locale, timeZone: tz })), opt),
      ...swap(name, esc(zoneName(tz, o.start, o).label), opt),
    ];
    const txt = ds ? `${ds > 0 ? "+" : "−"}${Math.abs(ds)} day` : "";
    if (txt) shift.textContent = txt;
    const on = !!txt, was = shift.hasAttribute("data-on");
    shift.toggleAttribute("data-on", on);
    if (on !== was && animate && prev && !reduced()) anims.push(shift.animate({ opacity: on ? [0, 1] : [1, 0], transform: on ? ["translateY(.4em)", "none"] : ["none", "translateY(.4em)"] }, { duration: T.swap, easing: on ? OUT : IN, delay: on ? 60 : 0 }));
    return anims;
  };
  set(o.zone ?? localZone(), { animate: false });
  return { set, get zone() { return zone; } };
}

/* ---------------------------------------------------------------------------------------------
   announce(text): one shared polite live region, for what changed after the user acted
   --------------------------------------------------------------------------------------------- */
let region;
export function announce(text) {
  if (typeof document === "undefined" || !text) return;
  if (!region?.isConnected) {
    region = document.createElement("div"); region.setAttribute("role", "status"); region.setAttribute("aria-live", "polite");
    region.style.cssText = "position:absolute;width:1px;height:1px;overflow:hidden;clip-path:inset(50%);white-space:nowrap";
    document.body.append(region);
  }
  region.textContent = ""; setTimeout(() => { region.textContent = text; }, 30);
}
