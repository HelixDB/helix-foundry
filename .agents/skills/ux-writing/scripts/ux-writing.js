// ux-writing.js — a copy linter and copy builder for interface text: buttons that say the verb and
// the thing ("Delete project", never "OK"), errors that say what happened and how to fix it,
// confirmations that name what they destroy (never "Are you sure?"), empty states with a next step,
// toasts that say what was done, one name per concept across the product, Sentence case, numerals,
// no "please" in controls, contractions, inclusive words, front-loaded sentences and a length budget
// per role. Every finding comes with a suggested rewrite, and the safe ones apply themselves.
// Zero dependencies; runs in the browser, in Node and in a build step.
//
//   import { lint, fix, confirm, error, empty, toast, scan } from "./ux-writing.js";
//   lint("OK", { role: "button" })              [{ rule: "vague-button", sure: true, message, suggest }]
//   fix("Delete Account", { role: "button" })   "Delete account"
//   confirm({ verb: "delete", thing: "Q4 roadmap", kind: "project", consequence: "its 12 pages and 38 comments" })
//                                               { title: "Delete “Q4 roadmap”?", body: "This permanently deletes…", confirm: "Delete project", cancel: "Cancel" }
//   error({ what: "Your card was declined", fix: "Try another card or contact your bank" })
//   scan(document.body)                         every visible string on the page, linted by its role
//   overlay(document.body)                      a dev overlay: a wavy underline under each finding
//
// Roles: button (buttons, links, menu items, tabs), title (headings, dialog titles), label (field
// labels, legends), error, toast, empty, placeholder, tooltip, body. The role sets the length budget,
// whether Title Case and "please" are certain misses, and how strict the tone is.

/* ---------- the numbers ---------- */
// words and characters per role. chars leave room for German and Finnish (≈ +35%) in the same box
export const LIMITS = {
  button:      { words: 4, chars: 24 },
  title:       { words: 8, chars: 48 },
  label:       { words: 4, chars: 32 },
  tooltip:     { words: 14, chars: 80 },
  toast:       { words: 10, chars: 64, sentences: 1 },
  error:       { words: 30, chars: 140, sentences: 2 },
  empty:       { words: 25, chars: 140, sentences: 2 },
  placeholder: { words: 5, chars: 32 },
  body:        { sentenceWords: 20, grade: 8 },
};
// tone by moment: how much warmth the words carry, and what they never do
export const TONE = {
  success:     { exclamation: 1, please: false, sorry: false, voice: "warm and brief: say what's done, offer the next step", example: "Invite sent to Mira Sol" },
  routine:     { exclamation: 0, please: false, sorry: false, voice: "neutral and plain: the verb, the thing, nothing else", example: "Save changes" },
  waiting:     { exclamation: 0, please: false, sorry: false, voice: "honest about progress and time", example: "Uploading 3 of 12 files…" },
  error:       { exclamation: 0, please: false, sorry: "only when it's our fault", voice: "calm and specific: what happened, then how to fix it; never a joke", example: "Couldn’t sync 3 files. Check your connection and retry." },
  destructive: { exclamation: 0, please: false, sorry: false, voice: "serious and exact: name the thing and what it takes with it", example: "Delete “Q4 roadmap”?" },
  onboarding:  { exclamation: 1, please: false, sorry: false, voice: "encouraging, one idea per screen", example: "Create your first project" },
};

/* ---------- vocabularies ---------- */
const VAGUE_BUTTON = new Map(Object.entries({
  ok: "the verb of what happens: “Save changes”, “Delete project”, “Got it” for a notice",
  okay: "the verb of what happens", yes: "the action itself: “Delete project”, “Leave call”", no: "the alternative: “Keep project”, “Cancel”",
  submit: "what submitting does: “Create account”, “Send invite”, “Pay $240”", send: "what is sent: “Send invite”, “Send message”",
  confirm: "the action you're confirming: “Delete project”", proceed: "where it goes: “Continue to payment”", accept: "what is accepted: “Accept invite”",
  apply: "what applies: “Apply filters”, “Apply coupon”", go: "the destination or the action", save: "", done: "", continue: "", cancel: "", close: "",
  "click here": "the destination as the link: “Read the billing guide”", here: "the destination as the link", "this link": "the destination as the link",
  "learn more": "what there is to learn: “Learn about roles”", "read more": "what there is to read", more: "what's behind it: “More options”, “Show 8 more”", "see more": "what there is to see",
  "click": "the action itself", "press here": "the action itself", "next": "", "back": "", "retry": "", "try again": "",
}).filter(([, v]) => v));
// clear enough in some places (Send in a chat composer, Apply beside filters): a look, not a certain miss
const SOFT = new Set(["send", "apply", "accept", "go", "more", "see more"]);
const VAGUE_TOAST = new Set(["success", "saved", "updated", "completed", "action completed", "operation successful", "successful", "succeeded"]);
const GENERIC_ERROR = [
  [/\bsomething went wrong\b/i, "says nothing happened in particular"],
  [/\b(an?\s+)?(unknown|unexpected|internal)?\s*error\s+(has\s+)?occurr?ed\b/i, "names no cause and no way out"],
  [/^\s*(error|failed|failure|oops|whoops|uh[- ]oh)[.!…]*\s*$/i, "is one word: say what failed and what to do"],
  [/^\s*oops\b|^\s*whoops\b|^\s*uh[- ]oh\b/i, "jokes about a problem the user now has"],
  [/^\s*invalid(\s+(input|value|data|entry|request|field))?[.!]*\s*$/i, "doesn't say what's expected"],
  [/\b(unknown|unexpected) error\b/i, "names no cause"],
  [/\binternal server error\b|\bbad request\b|\bstatus code \d{3}\b|^\s*error:?\s*\d{3}\b/i, "shows the server's words instead of the user's"],
  [/\b(null|undefined|NaN|\[object Object\])\b/, "leaks a value from the code"],
  [/\b[a-z]+(_[a-z]+)+\b/, "shows the API's error code instead of words"],
  [/^\s*(request|operation|action) failed[.!]*\s*$/i, "doesn't say which request or what to do"],
];
const BLAME = /\b(invalid|illegal|incorrect|wrong|bad|you (must|forgot|failed|didn't|did not|need to)|not allowed|forbidden|denied)\b/i;
const NEXT_STEP = /\b(try|check|enter|choose|pick|select|use|contact|ask|sign in|sign up|refresh|reload|retry|update|remove|add|wait|reconnect|connect|reset|upgrade|open|go to|make sure|turn on|allow|verify|change|edit|create|upload|download|install|restart|call|email|see|review|undo)\b/i;
// the product's word ← its banned variants. scan() and the checker use these groups to find one concept
// under two names; lint() and fix() enforce a glossary only when you pass one ({ terms: TERMS } or your own)
export const TERMS = {
  "sign in": ["log in", "login", "log-in", "logon", "log on", "signin"],
  "sign out": ["log out", "logout", "log-out", "logoff", "log off", "signout"],
  "signed in": ["logged in", "logged on"],
  "signed out": ["logged out", "logged off"],
  "sign up": ["signup"],
  "email": ["e-mail", "e mail", "eMail"],
  "username": ["user name", "user-name", "user id", "userid"],
  "website": ["web site", "web-site"],
};
const INCLUSIVE = [
  [/\bwhite[- ]?list(s|ed|ing)?\b/gi, m => "allowlist" + (m.match(/(s|ed|ing)$/i)?.[0] ?? ""), true],
  [/\bblack[- ]?list(s|ed|ing)?\b/gi, m => "blocklist" + (m.match(/(s|ed|ing)$/i)?.[0] ?? ""), true],
  [/\bmaster\s*\/\s*slave\b/gi, () => "primary/replica", true],
  [/\bslaves?\b/gi, m => /s$/i.test(m) ? "replicas" : "replica", true],
  [/\bsanity[- ]check\b/gi, () => "quick check", false],
  [/\bdummy\b/gi, () => "placeholder", false],
  [/\bgrandfathered\b/gi, () => "legacy", false],
  [/\bman[- ]hours?\b/gi, m => /s$/i.test(m) ? "person-hours" : "person-hour", true],
  [/\b(hey|hi) guys\b|\byou guys\b/gi, m => m.replace(/guys/i, "everyone").replace(/^you everyone$/i, "everyone"), true],
  [/\b(crazy|insane)\b/gi, () => "surprising", false],
  [/\bcrippl(e|ed|es|ing)\b/gi, () => "slow down", false],
];
const MINIMIZERS = /\b(simply|just|easy|easily|obviously|of course|clearly|straightforward)\b/i;
const CONTRACTIONS = [["cannot", "can’t"], ["can not", "can’t"], ["do not", "don’t"], ["does not", "doesn’t"], ["did not", "didn’t"], ["is not", "isn’t"],
  ["are not", "aren’t"], ["was not", "wasn’t"], ["were not", "weren’t"], ["will not", "won’t"], ["could not", "couldn’t"], ["would not", "wouldn’t"],
  ["should not", "shouldn’t"], ["has not", "hasn’t"], ["have not", "haven’t"]];
const FILLER = [[/^in order to\s+/i, "To "], [/^please note(,)? that\s+/i, ""], [/^note that\s+/i, ""], [/^it (looks|seems) like\s+/i, ""],
  [/^(we're|we are) sorry,?\s+but\s+/i, ""], [/^unfortunately,?\s+/i, ""], [/^there (is|are)\s+/i, null], [/^you can\s+/i, null], [/^this (button|page|screen) (lets you|allows you to)\s+/i, null]];
const NUMBER_WORDS = ["zero", "one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "ten", "eleven", "twelve"];
const SMALL = new Set("a an and as at but by for from in into nor of off on onto or per the to up via vs with without".split(" "));
// ordinary words that Title Case capitalizes and nobody's name contains: a capital here is never a proper noun
const COMMON = new Set(("account accounts add address all billing cancel change changes continue create delete details edit email export file files filter filters " +
  "data get help home import info information invite invites learn log manage member members message messages more name new next notifications now " +
  "here open order orders password role roles payment payments plan plans preferences privacy profile project projects remove reset review save search see send " +
  "settings share sign started submit team teams try update upgrade upload user users view workspace your you our my " +
  "document documents recipient recipients subscription subscriptions organization organisation organizations organisations company billing " +
  "invoice invoices customer customers contact contacts group groups folder folders page pages report reports dashboard event events task tasks " +
  "comment comments note notes link links template templates field fields form forms list lists item items product products card cards key keys " +
  "token tokens method methods access permission permissions role details overview history activity integration integrations app apps api " +
  "guide guides start quick getting back close cancel confirm continue done finish next previous submit select choose download copy move " +
  "rename duplicate archive restore enable disable connect disconnect verify resend request send approve reject sign out up in").split(" "));
const NAMES = new Set(("I Monday Tuesday Wednesday Thursday Friday Saturday Sunday January February March April May June July August September October " +
  "November December English Google Apple Microsoft Slack GitHub GitLab Figma Notion Linear Stripe Visa Mastercard PayPal Zoom Jira Okta Salesforce " +
  "HubSpot Datadog Chrome Safari Firefox Edge Windows Android Mac Pro Plus").split(" "));

/* ---------- small helpers ---------- */
const words = s => s.match(/[\p{L}\p{N}][\p{L}\p{N}'’.-]*/gu) ?? [];
const sentences = s => s.split(/(?<=[.!?…])\s+(?=[\p{Lu}\p{N}“"])/u).filter(x => x.trim());
const cap = s => s ? s[0].toLocaleUpperCase() + s.slice(1) : s;
const isAcronym = w => /^[\p{Lu}\p{N}]{2,}s?$/u.test(w) && /\p{Lu}/u.test(w);
const isMixed = w => /^\p{Ll}+\p{Lu}|^\p{Lu}\p{Ll}+\p{Lu}/u.test(w);            // iPhone, GitHub, macOS
const keepCase = (w, names) => isAcronym(w) || isMixed(w) || names.has(w) || NAMES.has(w) || /\d/.test(w);
const quoted = (s, i) => { let open = 0; for (let k = 0; k < i; k++) { const c = s[k]; if (c === "“") open++; else if (c === "”") open--; else if (c === '"') open = open ? 0 : 1; } return open > 0; };
const preserve = (from, to) => from[0] === from[0].toUpperCase() && from[0] !== from[0].toLowerCase() ? cap(to) : to;
const third = v => /(s|sh|ch|x|z|o)$/.test(v) ? v + "es" : /[^aeiou]y$/.test(v) ? v.slice(0, -1) + "ies" : v + "s";
const PAST = { send: "sent", make: "made", leave: "left", get: "got", take: "taken", set: "set", put: "put", pay: "paid", buy: "bought", find: "found", hide: "hidden", write: "written", run: "ran" };
const past = v => PAST[v] ?? (/e$/.test(v) ? v + "d" : /[^aeiou]y$/.test(v) ? v.slice(0, -1) + "ied" : /^(stop|drop|plan|pin|tag|ship)$/.test(v) ? v + v.at(-1) + "ed" : v + "ed");
const end = s => /[.!?…]$/.test(s.trim()) ? s.trim() : s.trim() + ".";
const toSet = n => n instanceof Set ? n : new Set(n ?? []);
const norm = s => s.replace(/[\s ]+/g, " ").replace(/^[\s.!…:]+|[\s.!…:]+$/g, "").replace(/[→›»>]+$/, "").trim().toLowerCase();

/* ---------- transforms (each one is safe on its own) ---------- */
/* Sentence case: the first word and every word after . ? ! or : capitalized; acronyms (API, Q4), mixed case
   (GitHub, iOS), names you pass, days, months and quoted names keep their case */
export function sentenceCase(text, { names } = {}) {
  const keep = toSet(names);
  let first = true;
  return text.replace(/([\p{L}\p{N}][\p{L}\p{N}'’-]*)|([.!?:]\s+)|(\S)/gu, (m, w, stop, other, i) => {
    if (stop) { first = true; return m; }
    if (!w) return m;
    const out = first ? cap(w) : keepCase(w, keep) || quoted(text, i) ? w : w.toLocaleLowerCase();
    first = false; return out;
  });
}
/* the words Title Case capitalized that Sentence case wouldn't (per sentence: "Diagrams. Made. Simple." is three) */
export function titleWords(text, { names } = {}) {
  const keep = toSet(names), out = [];
  for (const part of text.replace(/“[^”]*”|"[^"]*"|\([^)]*\)/g, "").split(/[.!?:]\s+/)) {
    const ws = words(part);
    if (ws.length < 2) continue;
    const rest = ws.slice(1).filter(w => !SMALL.has(w.toLowerCase()) && !keepCase(w, keep) && /^\p{L}/u.test(w));
    const capped = rest.filter(w => /^\p{Lu}/u.test(w));
    if (capped.length && capped.length === rest.length) out.push(...capped);
  }
  return out;
}
export const isTitleCase = (text, opts) => titleWords(text, opts).length > 0;
/* numerals: "three files" → "3 files". Numbers are faster to scan than words; "one" stays a word
   ("one more step", "no one"), and so does a number that starts a sentence in body copy if you prefer */
export function numerals(text) {
  return text.replace(new RegExp(`\\b(${NUMBER_WORDS.slice(2).join("|")})\\b(?=[\\s\\u00a0]+[\\p{L}])`, "giu"), w => String(NUMBER_WORDS.indexOf(w.toLowerCase())));
}
export function contractions(text) {
  let t = text;
  for (const [a, b] of CONTRACTIONS) t = t.replace(new RegExp(`\\b${a}\\b`, "gi"), m => preserve(m, b));
  return t;
}
export function dropPlease(text) {
  return text.replace(/^\s*please,?\s+(\p{L})/iu, (m, c) => c.toLocaleUpperCase()).replace(/,?\s+please\b(?=[\s.!?,]|$)/gi, "").replace(/\bplease\s+/gi, "");
}
export function frontLoad(text) {
  for (const [re, to] of FILLER) if (to !== null && re.test(text)) return cap(text.replace(re, to));
  return text;
}
export function inclusive(text) {
  let t = text;
  for (const [re, to] of INCLUSIVE) t = t.replace(re, m => preserve(m, to(m)));
  return t;
}
/* one name per concept: replaces every banned variant with the glossary's word, keeping capitals */
export function glossary(terms = TERMS) {
  const key = s => s.toLowerCase().replace(/[\s-]+/g, " ");
  const to = new Map(Object.entries(terms).flatMap(([word, bad]) => bad.map(b => [key(b), word])));
  const alts = [...new Set(Object.values(terms).flat())].sort((a, b) => b.length - a.length).map(b => b.replace(/[.*+?^${}()|[\]\\]/g, "\\$&").replace(/[\s-]+/g, "[\\s-]+"));
  const re = alts.length ? new RegExp(`\\b(?:${alts.join("|")})\\b`, "gi") : null;
  const find = text => re ? [...String(text).matchAll(re)].map(m => ({ at: m.index, len: m[0].length, found: m[0], word: to.get(key(m[0])) })).filter(h => h.word && h.found.toLowerCase() !== h.word) : [];
  const swap = (m, w) => m === m.toUpperCase() && /[A-Z]/.test(m) ? w.toUpperCase() : preserve(m, w);
  return {
    find, terms,
    replace: text => re ? String(text).replace(re, m => { const w = to.get(key(m)); return w && m.toLowerCase() !== w ? swap(m, w) : m; }) : String(text),
    /* across many strings: which concepts appear under more than one name, and how often each */
    check(strings) {
      const seen = {};
      const count = (word, v) => { const o = (seen[word] ??= {}); o[v] = (o[v] ?? 0) + 1; };
      for (const s of strings) {
        for (const h of find(s)) count(h.word, h.found.toLowerCase());
        for (const word of Object.keys(terms)) if (new RegExp(`\\b${word}\\b`, "i").test(s)) count(word, word);
      }
      return Object.entries(seen).filter(([, v]) => Object.keys(v).length > 1).map(([word, variants]) => ({ word, variants }));
    },
  };
}
/* plurals through Intl.PluralRules, never "file(s)" or n + " files": plural(1, { one: "file", other: "files", zero: "No files" }) */
export function plural(n, forms, locale = "en") {
  if (n === 0 && forms.zero) return forms.zero;
  const k = new Intl.PluralRules(locale).select(n);
  return `${new Intl.NumberFormat(locale).format(n)} ${forms[k] ?? forms.other}`;
}
/* reading grade (Flesch–Kincaid) and the sentence lengths: UI copy aims for grade 8 or below */
export function readability(text) {
  const ws = words(text), ss = sentences(text);
  const syl = w => { const x = w.toLowerCase().replace(/[^a-z]/g, ""); if (x.length <= 3) return 1; return Math.max(1, (x.replace(/(?:[^laeiouy]es|ed|[^laeiouy]e)$/, "").replace(/^y/, "").match(/[aeiouy]{1,2}/g) ?? []).length); };
  const s = Math.max(1, ss.length), w = Math.max(1, ws.length), y = ws.reduce((a, b) => a + syl(b), 0);
  return { words: ws.length, sentences: ss.length, longest: Math.max(0, ...ss.map(x => words(x).length)), grade: Math.max(0, Math.round((0.39 * w / s + 11.8 * y / w - 15.59) * 10) / 10) };
}

/* ---------- the linter ---------- */
/* lint(text, { role, terms, names, context }) → [{ rule, sure, message, at, len, suggest }]
   sure: true is almost certainly a miss; false needs a look. suggest is a full rewrite of the string
   when one can be made from the text (and context: { verb, thing, kind }) alone. terms: your glossary */
export function lint(text, { role = "body", terms = {}, names, context = {} } = {}) {
  const out = [], t = String(text ?? ""), n = norm(t), add = (rule, sure, message, suggest, at = 0, len = t.length) => out.push({ rule, sure, message, at, len, ...(suggest && suggest !== t ? { suggest } : {}) });
  if (!n) return out;
  const isControl = role === "button" || role === "label" || role === "title";
  const { verb, thing, kind } = context;

  if (role === "toast" && VAGUE_TOAST.has(n)) add("vague-toast", true, `“${t.trim()}” says something happened, not what. Lead with the thing and the past-tense verb: “Ada Lin removed from Design”.`, verb && thing ? toast({ verb, thing }).message : null);
  if (role === "button" && VAGUE_BUTTON.has(n)) {
    const s = verb ? button(verb, kind ?? thing ?? "") : null;
    add(n.includes("here") || n.includes("more") || n === "click" ? "vague-link" : "vague-button", !SOFT.has(n), `“${t.trim()}” doesn't say what happens. Use ${VAGUE_BUTTON.get(n)}.`, s);
  } else if (role === "button" && /\bclick here\b|\bhere\b$/i.test(t)) add("vague-link", true, "the link text must make sense on its own (screen readers list links out of context). Make the destination the link.");
  else if (role === "button" && /^(learn|read|see) more$/i.test(n)) add("vague-link", true, "say what there is to learn: “Learn about roles”.");
  const ays = t.match(/\bare you (sure|certain)\b(\s+(you\s+)?want\b[^?]*\??|\s*\?|\s*$)/i);
  if (ays) add("are-you-sure", true, "“Are you sure?” makes people read twice and decide nothing. Name the action and the thing: “Delete “Q4 roadmap”?”, and say what goes with it.", verb && thing ? `${cap(verb)} “${thing}”?` : null, ays.index, ays[0].length);
  if (role === "error" || role === "toast" || role === "body" || role === "title" || role === "empty") for (const [re, why] of GENERIC_ERROR) {
    const m = t.match(re); if (!m) continue;
    if (role !== "error" && !/error|fail|wrong|oops/i.test(m[0])) continue;
    add("generic-error", true, `“${m[0].trim()}” ${why}. Say what happened and how to fix it: “Couldn’t save “Q4 roadmap”. Check your connection and try again.”`, null, m.index, m[0].length); break;
  }
  if (role === "error") {
    const b = !out.some(x => x.rule === "generic-error") && t.match(BLAME); if (b) add("blame", false, `“${b[0]}” puts the fault on the person. Say what's needed instead: “Enter an email like name@company.com”.`, null, b.index, b[0].length);
    if (!out.some(x => x.rule === "generic-error") && !NEXT_STEP.test(t) && words(t).length > 1) add("no-fix", false, "says what went wrong but not what to do next. Add the fix: “Try another card or contact your bank.”");
    const ex = t.indexOf("!"); if (ex >= 0) add("exclamation", true, "an error never shouts. End it with a period.", t.replace(/!+/g, "."), ex, 1);
  } else if ((t.match(/!/g) ?? []).length > 1) add("exclamation", false, "more than one exclamation mark. Keep at most one per screen, and only for success.", t.replace(/!+(?=.*!)/g, "."));
  const tw = isControl ? titleWords(t, { names }) : [];
  if (tw.length) add("title-case", tw.length >= 2 || tw.some(w => COMMON.has(w.toLowerCase())), "Title Case in UI text: use Sentence case (only the first word and names capitalized). It reads faster and nobody has to decide which words get a capital.", sentenceCase(t, { names }));
  const pl = t.match(/\bplease\b/i);
  if (pl) add("please", isControl, isControl ? "no “please” in a control: the label is a verb, not a request." : "“please” on routine steps makes the product sound like it's begging. Keep it for asking someone to do us a favor.", dropPlease(t), pl.index, pl[0].length);
  const g = glossary(terms);
  for (const h of g.find(t)) add("terms", true, `“${h.found}”: this product says “${h.word}”. One name per thing, everywhere.`, g.replace(t), h.at, h.len);
  const nw = t.match(new RegExp(`\\b(${NUMBER_WORDS.slice(2).join("|")})\\b(?=[\\s\\u00a0]+\\p{L})`, "iu"));
  if (nw) add("numerals", false, `write numbers as numerals: “${NUMBER_WORDS.indexOf(nw[1].toLowerCase())}”. They stand out in a line of words, and people scan for them.`, numerals(t), nw.index, nw[0].length);
  for (const [a, b] of CONTRACTIONS) { const m = t.match(new RegExp(`\\b${a}\\b`, "i")); if (m) { add("contractions", false, `“${m[0]}” reads stiff in a UI. Use “${b}”.`, contractions(t), m.index, m[0].length); break; } }
  for (const [re, to, sure] of INCLUSIVE) { re.lastIndex = 0; const m = re.exec(t); if (m) add("inclusive", sure, `“${m[0]}”: use “${to(m[0])}”.`, inclusive(t), m.index, m[0].length); }
  const mn = t.match(MINIMIZERS);
  if (mn && role !== "button") add("inclusive", false, `“${mn[0]}” tells someone who is stuck that it should have been easy. Cut it.`, null, mn.index, mn[0].length);
  for (const [re, to] of FILLER) if (re.test(t)) { add("front-load", false, "start with the words that matter: people read the first two words of a line and skip the rest.", to === null ? null : frontLoad(t)); break; }
  if (role === "placeholder" && /^(please\s+)?(enter|type|input|write|provide)\b/i.test(t)) add("placeholder", false, "a placeholder vanishes on the first keystroke: put instructions in the label or hint, and show an example here (name@company.com).");
  if (/\(s\)|\(es\)|\(ies\)/.test(t)) add("plural", true, "“(s)” plurals: write both forms with Intl.PluralRules (plural(n, { one, other })).", null, t.search(/\(e?s\)|\(ies\)/), 3);
  const L = LIMITS[role], ws = words(t);
  if (L?.words && ws.length > L.words) add("length", false, `${ws.length} words for a ${role}; the budget is ${L.words}.`);
  else if (L?.chars && t.length > L.chars) add("length", false, `${t.length} characters for a ${role}; keep it under ${L.chars} so translations fit.`);
  if (L?.sentences && sentences(t).length > L.sentences) add("length", false, `${sentences(t).length} sentences; a ${role} has ${L.sentences === 1 ? "one" : L.sentences}.`);
  if (role === "body" || role === "empty" || role === "error") { const r = readability(t); if (r.longest > 25) add("length", false, `a ${r.longest}-word sentence. Keep sentences under 20 words.`); }
  return out;
}
/* every safe rewrite at once: Sentence case for controls, the glossary, numerals, no "please", contractions,
   inclusive words, filler cut, no shouting in errors. What needs context (vague buttons, "Are you sure?",
   generic errors) is left for you: lint() says what's needed */
export function fix(text, { role = "body", terms = {}, names } = {}) {
  let t = String(text ?? "");
  t = glossary(terms).replace(t);
  t = inclusive(contractions(numerals(dropPlease(t))));
  t = frontLoad(t);
  if (role === "error") t = t.replace(/!+/g, ".");
  if ((role === "button" || role === "label" || role === "title") && isTitleCase(t, { names })) t = sentenceCase(t, { names });
  return t;
}

/* ---------- builders: the right copy from the facts ---------- */
/* verb + object, Sentence case: button("delete", "project") → "Delete project" */
export function button(verb, object = "", { names } = {}) {
  return sentenceCase(`${verb} ${object}`.trim().replace(/\s+/g, " "), { names });
}
/* a destructive confirmation: confirm({ verb: "delete", thing: "Q4 roadmap", kind: "project",
   consequence: "its 12 pages and 38 comments", who: "everyone in Acme", undoable: false })
   Reversible actions don't need a dialog: { undoable: true } returns prefer: "undo" and the toast to show */
export function confirm({ verb = "delete", thing, kind = "item", consequence, who, undoable = false, names } = {}) {
  const v = verb.toLowerCase(), named = thing ? `“${thing}”` : `this ${kind}`;
  if (undoable) return { prefer: "undo", toast: toast({ verb: v, thing: thing ?? cap(kind), undo: true }) };
  return {
    title: `${cap(v)} ${named}?`,
    body: `This permanently ${third(v)} ${consequence ?? `the ${kind}`}${who ? ` for ${who}` : ""}. You can’t undo this.`,
    confirm: button(v, kind, { names }), cancel: "Cancel", tone: "destructive",
  };
}
/* an error: what happened (past tense, plain), why when it helps, how to fix it. The code is a detail line */
export function error({ what, why, fix: next, code } = {}) {
  const message = [what, why, next].filter(Boolean).map(s => end(cap(s.trim()))).join(" ").replace(/!/g, ".");
  return { message, ...(code ? { detail: `Error ${code}` } : {}), tone: "error" };
}
/* an empty state: what goes here and the next step. empty({ thing: "project", things: "projects", purpose })
   or the filtered kind: empty({ things: "projects", query: "zoom" }) */
export function empty({ thing, things = thing ? thing + "s" : "items", purpose, query, action } = {}) {
  if (query != null) return { title: `No ${things} match “${query}”`, body: "Try another search, or clear the filters.", action: action ?? "Clear filters" };
  return { title: `No ${things} yet`, body: purpose ? end(cap(purpose)) : "", action: action ?? button("create", thing ?? things) };
}
/* a toast: the thing first, then what happened to it, in the past tense: toast({ verb: "remove", thing: "Ada Lin", where: "from Design", undo: true }) */
export function toast({ verb, thing, where, undo = false } = {}) {
  return { message: `${cap(thing ?? "")} ${past(verb.toLowerCase())}${where ? " " + where : ""}`.trim(), ...(undo ? { action: "Undo" } : {}), tone: "success" };
}

/* ---------- the DOM: lint a whole page by role ---------- */
const ROLE_OF = [
  ["button", "button,[role=button],[role=menuitem],[role=menuitemradio],[role=menuitemcheckbox],[role=tab],[role=option],a[href],input[type=submit],input[type=button]"],
  ["title", "h1,h2,h3,h4,h5,h6,[role=heading],[role=dialog] [id][class*=title],dialog [class*=title],legend,th"],
  ["label", "label,[class*=label]:not(:has(*))"],
  ["error", "[role=alert],[aria-invalid=true]~*,[class*=error]:not(:has(*)),[data-copy-role=error]"],
  ["toast", "[role=status],[aria-live],[class*=toast]:not(:has(*))"],
  ["body", "p,li,dd,figcaption"],
];
export function scan(root = document.body, { terms, names, visible = true } = {}) {
  const found = [], seen = new Set(), strings = [];
  const visibleEl = el => !visible || (el.getClientRects().length > 0 && getComputedStyle(el).visibility !== "hidden");
  const take = (el, role, text) => {
    text = (text ?? "").replace(/\s+/g, " ").trim(); if (!text || seen.has(el) || [...seen].some(s => s.contains(el))) return; seen.add(el); strings.push(text);
    const issues = lint(text, { role: el.dataset?.copyRole ?? role, terms, names });
    found.push({ el, role, text, issues });
  };
  for (const [role, sel] of ROLE_OF) for (const el of root.querySelectorAll(sel)) if (visibleEl(el)) take(el, role, el.value && el.tagName === "INPUT" ? el.value : el.innerText ?? el.textContent);
  for (const el of root.querySelectorAll("[placeholder]")) if (visibleEl(el)) { strings.push(el.placeholder); found.push({ el, role: "placeholder", text: el.placeholder, issues: lint(el.placeholder, { role: "placeholder", terms, names }) }); }
  for (const el of root.querySelectorAll("[aria-label],[title]")) if (!seen.has(el) && visibleEl(el)) { const t = el.getAttribute("aria-label") ?? el.title; found.push({ el, role: "button", text: t, attr: true, issues: lint(t, { role: el.matches(ROLE_OF[0][1]) ? "button" : "tooltip", terms, names }) }); }
  const mixed = glossary(terms ?? TERMS).check(strings);              // one concept under two names on this page
  return Object.assign(found.filter(f => f.issues.length), { terms: mixed, strings: strings.length });
}
/* a dev overlay: a wavy underline under every string with a finding (red when sure, amber when not),
   the finding and its rewrite in a title. Returns { el, remove() }. Never ship it on */
export function overlay(root = document.body, opts = {}) {
  const layer = document.createElement("div"), list = scan(root, opts);
  layer.style.cssText = "position:absolute;left:0;top:0;pointer-events:none;z-index:2147483646";
  for (const f of list) {
    const r = document.createRange(); r.selectNodeContents(f.el);
    const box = [...r.getClientRects()].filter(b => b.width)[0] ?? f.el.getBoundingClientRect();
    const sure = f.issues.some(i => i.sure), u = document.createElement("span");
    u.title = f.issues.map(i => `${i.rule}: ${i.message}${i.suggest ? `\n→ ${i.suggest}` : ""}`).join("\n\n");
    u.style.cssText = `position:absolute;pointer-events:auto;left:${box.left + scrollX}px;top:${box.bottom + scrollY - 1}px;width:${box.width}px;height:4px;` +
      `background:url("${squiggle(sure ? "#e5484d" : "#f5a524")}") repeat-x 0 0/6px 4px`;
    layer.append(u);
  }
  document.body.append(layer);
  return { el: layer, findings: list, remove: () => layer.remove() };
}
/* the wavy underline as a data URL: 6 × 4 px, one period of the wave */
export const squiggle = (color = "#e5484d") => `data:image/svg+xml,${encodeURIComponent(`<svg xmlns="http://www.w3.org/2000/svg" width="6" height="4" viewBox="0 0 6 4"><path d="M0 3 Q1.5 0 3 2 T6 1" fill="none" stroke="${color}" stroke-width="1.1" stroke-linecap="round"/></svg>`)}`;
