// editor-craft.js — the moments that make a rich-text editor feel like Notion or Linear instead of a
// <div contenteditable>: a slash menu that opens at the "/" (not the mouse), ranks commands fuzzily, shows
// a live preview of the block and keeps its side while you type; a selection toolbar that waits for the
// mouse to come up, appears above the selection once and then glides with it, never flickering or stealing
// the selection; @mentions with avatars, listbox roles and atomic chips; markdown shortcuts (## , - , 1. ,
// [] , > , ``` , ---, **bold**, `code`) that convert the block in place while the text eases from its old
// size and place to its new one, undone by one Backspace; one drag handle that follows the hovered block,
// a drop line and blocks that glide to their new order; a placeholder on the empty block you're in; and a
// pasted link that turns into a rich chip, or links the selected text. Pair it with editor-craft.css.
// Zero dependencies.
//
//   import { editor } from "./editor-craft.js";
//   const ed = editor(el, {
//     mentions: { people },                          // [{ id, name, avatar, detail }] or search(q) → Promise
//     toolbar: document.querySelector(".ec-toolbar"),   // your buttons with data-mark="bold|italic|code|link…"
//     links: { unfurl: url => api.unfurl(url) },     // → { title, icon, meta } or null; chips only for known hosts
//   });
//   ed.slash · ed.mentions · ed.toolbar · ed.shortcuts · ed.placeholders · ed.handles · ed.links · ed.destroy()
//
// Every part is also its own export (caretRect, rangeRect, place, fuzzy, rank, suggest, slashMenu, mentions,
// toolbar, mark, shortcuts, turnInto, placeholders, handles, linkPaste, announce), for editors built on
// ProseMirror / Tiptap, Lexical or Slate, where the library owns the document and you only need the
// geometry, the menus and the motion. Calls that animate return their Animation objects: pause them and
// set currentTime to scrub. Under prefers-reduced-motion nothing slides, scales or glides; every state
// still changes and every announcement is still made.

/* open: a critically damped spring (surface-morph's), x(t) = 1 − (1 + ωt)·e^(−ωt), ω = 9.2, as linear() */
const SPRING = `linear(${Array.from({ length: 41 }, (_, i) => i === 40 ? 1 : +(1 - (1 + 9.2 * i / 40) * Math.exp(-9.2 * i / 40)).toFixed(4)).join(",")})`;
export const ENTER = globalThis.CSS?.supports?.("animation-timing-function", SPRING) ? SPRING : "cubic-bezier(.2,.8,.2,1)";
export const EASE = "cubic-bezier(.65,0,.25,1)", OUT = "cubic-bezier(.23,1,.32,1)", RETURN = "cubic-bezier(.4,0,.2,1)";
export const T = {
  menuIn: 200, menuOut: 140, height: 180, swap: 120, preview: 160,   // menus: open, close, height, list changes, preview crossfade
  barIn: 160, barOut: 120, barMove: 160, keyIdle: 300,               // toolbar: in, out, glide, idle before showing for keyboard selections
  convert: 240, marker: 160, weight: 160,                            // markdown: block morph, marker exit, a mark's weight easing in
  chip: 280, mention: 180, handle: 120, drop: 220, line: 100,        // link chip width, mention chip in, handle fade/glide, reorder, drop line
  placeholder: 160, unfurlWait: 1500,                                // placeholder fade, longest wait for a link's title before it stays a link
};
const reduced = () => typeof matchMedia === "function" && matchMedia("(prefers-reduced-motion: reduce)").matches;
const clamp = (v, a, b) => Math.min(b, Math.max(a, v));
const ms = d => reduced() ? 0 : d;
const h = (tag, cls, html) => { const e = document.createElement(tag); if (cls) e.className = cls; if (html != null) e.innerHTML = html; return e; };
const esc = s => String(s).replace(/[&<>"]/g, c => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" }[c]));
let uid = 0; const nextId = p => `ec-${p}-${++uid}`;
const anim = (el, frames, o) => { const a = el.animate(frames, { fill: "both", ...o, duration: ms(o.duration) }); return a; };
const later = (a, fn) => { a.finished.then(fn, () => {}); return a; };

/* ---------- geometry ---------- */
/* the page may be zoomed or scaled around the editor (a preview, a slide): rects are visual px, styles are
   layout px. k converts one into the other for the element's offset parent */
function frameOf(el) {
  const p = el.offsetParent ?? document.documentElement, r = p.getBoundingClientRect();
  const k = p.offsetWidth ? r.width / p.offsetWidth : 1;
  return { p, r, k, x: v => (v - r.left) / k - p.clientLeft + p.scrollLeft, y: v => (v - r.top) / k - p.clientTop + p.scrollTop };
}
const box = (left, top, width, height) => ({ left, top, width, height, right: left + width, bottom: top + height, x: left, y: top });
export function currentRange(root) {
  const s = typeof getSelection === "function" ? getSelection() : null;
  if (!s || !s.rangeCount) return null;
  const r = s.getRangeAt(0);
  return !root || root.contains(r.commonAncestorContainer) ? r : null;
}
/* The caret's own rect: a collapsed range has a client rect inside text, but none in an empty block or at an
   element boundary (Chrome returns an all-zero rect, Safari none). Then a zero-width probe is measured and
   removed, which leaves the DOM and the selection as they were. */
export function caretRect(range = currentRange()) {
  if (!range) return null;
  const r = range.cloneRange(); r.collapse(false);
  const list = [...r.getClientRects()].filter(q => q.height > 0);
  if (list.length) { const q = list.at(-1); return box(q.left, q.top, 0, q.height); }
  const c = r.startContainer;
  if (c.nodeType === 3 && c.length) {                    // the end of a text node: the last character's right edge
    const q = document.createRange(); q.setStart(c, Math.max(0, r.startOffset - 1)); q.setEnd(c, Math.max(1, r.startOffset));
    const b = q.getBoundingClientRect(); if (b.height) return box(r.startOffset ? b.right : b.left, b.top, 0, b.height);
  }
  const probe = h("span", null); probe.textContent = "​";
  const at = r.cloneRange(); at.insertNode(probe);
  const b = probe.getBoundingClientRect(), out = box(b.left, b.top, 0, b.height);
  const parent = probe.parentNode; probe.remove();
  if (c.nodeType === 3) parent?.normalize?.();
  return out;
}
/* A selection's rect: the union of its line boxes, without the zero-width boxes Chrome adds at wrapped line
   ends, plus its first and last lines (a toolbar sits over the first line, centred on the whole selection) */
export function rangeRect(range = currentRange()) {
  if (!range) return null;
  if (range.collapsed) { const c = caretRect(range); return c && { ...c, lines: [c], first: c, last: c }; }
  const rects = [...range.getClientRects()].filter(q => q.width > 0.5 && q.height > 0);
  if (!rects.length) { const c = range.cloneRange(); c.collapse(true); return rangeRect(c); }
  const lines = [];
  for (const q of rects) {
    const l = lines.find(l => Math.abs(l.top - q.top) < q.height / 2);
    if (l) { l.left = Math.min(l.left, q.left); l.right = Math.max(l.right, q.right); l.bottom = Math.max(l.bottom, q.bottom); }
    else lines.push({ left: q.left, right: q.right, top: q.top, bottom: q.bottom });
  }
  lines.sort((a, b) => a.top - b.top);
  const L = Math.min(...lines.map(l => l.left)), R = Math.max(...lines.map(l => l.right));
  const all = box(L, lines[0].top, R - L, lines.at(-1).bottom - lines[0].top);
  const norm = l => box(l.left, l.top, l.right - l.left, l.bottom - l.top);
  return { ...all, lines: lines.map(norm), first: norm(lines[0]), last: norm(lines.at(-1)) };
}
/* Place a floating element against an anchor rect (visual px). side "bottom" | "top", align "start" | "center"
   | "end"; it flips when the side has no room and the other has more, shifts to stay `margin` inside the
   boundary, and sets data-side and a transform-origin at the anchor, so the surface grows out of the caret.
   Pass lock: "top" | "bottom" to keep a side chosen earlier (a menu must not flip while its list shrinks).
   It writes `translate` (not left/top), so a CSS transition on translate makes it glide. */
export function place(el, anchor, { side = "bottom", align = "start", gap = 6, margin = 8, boundary, lock, flip = true } = {}) {
  const f = frameOf(el), k = f.k, w = el.offsetWidth * k, hh = el.offsetHeight * k;
  const b = boundary ? (boundary.getBoundingClientRect?.() ?? boundary) : box(0, 0, innerWidth, innerHeight);
  const below = b.bottom - anchor.bottom - gap * k, above = anchor.top - b.top - gap * k;
  let s = lock ?? side;
  if (!lock && flip) { if (s === "bottom" && below < hh + margin && above > below) s = "top"; else if (s === "top" && above < hh + margin && below > above) s = "bottom"; }
  const ax = align === "center" ? (anchor.left + anchor.right) / 2 : align === "end" ? anchor.right : anchor.left;
  let x = align === "center" ? ax - w / 2 : align === "end" ? ax - w : ax;
  x = clamp(x, b.left + margin * k, Math.max(b.left + margin * k, b.right - margin * k - w));
  const y = s === "bottom" ? anchor.bottom + gap * k : anchor.top - gap * k - hh;
  const lx = Math.round(f.x(x) * 2) / 2, ly = Math.round(f.y(y) * 2) / 2;
  el.style.left = "0px"; el.style.top = "0px"; el.style.translate = `${lx}px ${ly}px`;
  el.dataset.side = s;
  el.style.transformOrigin = `${clamp((ax - x) / k, 0, w / k).toFixed(1)}px ${s === "bottom" ? 0 : (hh / k).toFixed(1)}px`;
  return { x: lx, y: ly, side: s };
}

/* ---------- ranking ---------- */
/* Fuzzy match: the query's letters in order. A contiguous match beats a scattered one, a match at the start of
   the text or of a word beats one inside a word, and shorter texts win ties. Returns { score, hits } (the
   matched character indexes, for highlighting) or null. */
export function fuzzy(query, text) {
  const q = query.toLowerCase().replace(/\s+/g, " ").trim(), t = String(text).toLowerCase();
  if (!q) return { score: 0, hits: [] };
  const word = j => j === 0 || /[\s\-_/.(]/.test(t[j - 1]);
  let at = -1, best = -1;
  for (let j = t.indexOf(q); j >= 0; j = t.indexOf(q, j + 1)) { if (word(j)) { best = j; break; } if (at < 0) at = j; }
  const j = best >= 0 ? best : at, short = q.replace(/ /g, "").length < 3;   // one or two letters must start a word
  if (j >= 0 && (!short || word(j))) return { score: 1000 + (j === 0 ? 400 : 0) + (word(j) ? 200 : 0) - j * 4 - t.length, hits: Array.from({ length: q.length }, (_, i) => j + i) };
  let score = 0, from = 0, prev = -2; const hits = [];
  for (const c of q) {
    if (c === " ") continue;
    let k = -1;
    for (let i = from; i < t.length; i++) if (t[i] === c && word(i)) { k = i; break; }   // prefer a word start…
    const n = t.indexOf(c, from); if (n < 0) return null;
    if (k < 0 || k - n > 6) k = n;                                                        // …unless it's far away
    score += (k === prev + 1 ? 30 : 0) + (word(k) ? 40 : 0) - Math.min(k - from, 10) * 3;
    hits.push(k); prev = k; from = k + 1;
  }
  if (short && !word(hits[0])) return null;
  return { score: score - t.length, hits };
}
/* Rank items by the best of their title and keywords; keyword matches rank a little lower and highlight
   nothing. Ties keep the given order, so the default order (or recency) breaks them. */
export function rank(query, items, { title = i => i.title ?? i.name, keywords = i => i.keywords ?? [], limit = 50 } = {}) {
  if (!query.trim()) return items.slice(0, limit).map(item => ({ item, hits: [] }));
  const out = [];
  items.forEach((item, i) => {
    const m = fuzzy(query, title(item));
    let best = m && { score: m.score, hits: m.hits };
    for (const k of keywords(item)) { const n = fuzzy(query, k); if (n && (!best || n.score * .9 > best.score)) best = { score: n.score * .9, hits: [] }; }
    if (best) out.push({ item, hits: best.hits, score: best.score, i });
  });
  return out.sort((a, b) => b.score - a.score || a.i - b.i).slice(0, limit);
}
export const highlight = (text, hits = []) => { const s = new Set(hits); let o = "", open = false;
  [...String(text)].forEach((c, i) => { if (s.has(i) !== open) { o += open ? "</mark>" : "<mark>"; open = !open; } o += esc(c); });
  return o + (open ? "</mark>" : ""); };

/* ---------- announcements ---------- */
let live;
export function announce(text) {
  if (typeof document === "undefined") return;
  if (!live) { live = h("div", "ec-sr"); live.setAttribute("role", "status"); live.setAttribute("aria-live", "polite"); document.body.append(live); }
  live.textContent = ""; setTimeout(() => live.textContent = text, 60);
}

/* ---------- blocks ---------- */
const LISTS = new Set(["UL", "OL"]);
/* the block a node is in: a direct child of the editor, or an item of a list that is one */
export function blockOf(editor, node) {
  let n = node?.nodeType === 1 ? node : node?.parentElement;
  while (n && n !== editor) {
    const p = n.parentElement;
    if (p === editor && !LISTS.has(n.tagName)) return n;
    if (n.tagName === "LI" && p && LISTS.has(p.tagName) && p.parentElement === editor) return n;
    n = p;
  }
  return null;
}
export const blocks = editor => [...editor.children].flatMap(c => LISTS.has(c.tagName) ? [...c.children] : [c]);
const textOf = b => b.textContent.replace(/​/g, "");
const isEmpty = b => !textOf(b).length && !b.querySelector("img,hr,[contenteditable=false]");
/* caret offset in a block's text, and back */
function offsetIn(block, range) { const r = document.createRange(); r.selectNodeContents(block); r.setEnd(range.endContainer, range.endOffset); return r.toString().length; }
function pointAt(block, offset) {
  const w = document.createTreeWalker(block, NodeFilter.SHOW_TEXT); let n, last = null;
  while ((n = w.nextNode())) { if (offset <= n.length) return [n, offset]; offset -= n.length; last = n; }
  return last ? [last, last.length] : [block, block.childNodes.length && block.lastChild?.nodeName === "BR" ? block.childNodes.length - 1 : block.childNodes.length];
}
export function setCaret(node, offset = 0) {
  const s = getSelection(), r = document.createRange();
  r.setStart(node, offset); r.collapse(true); s.removeAllRanges(); s.addRange(r); return r;
}
const TYPES = { p: "P", h1: "H1", h2: "H2", h3: "H3", quote: "BLOCKQUOTE", code: "PRE", divider: "HR", bullet: "LI", numbered: "LI", todo: "LI" };
export function typeOf(b) {
  if (!b) return null;
  if (b.tagName === "LI") return b.parentElement.tagName === "OL" ? "numbered" : b.parentElement.classList.contains("ec-todo") ? "todo" : "bullet";
  return Object.keys(TYPES).find(k => TYPES[k] === b.tagName && !["bullet", "numbered", "todo"].includes(k)) ?? "p";
}
const listTag = t => t === "numbered" ? "OL" : "UL";
const sameList = (el, t) => el && el.tagName === listTag(t) && el.classList.contains("ec-todo") === (t === "todo");

/* ---------- morph: turn a block into another type, the text easing from where it was ---------- */
/* turnInto(block, type, { strip, lang }) replaces the block with one of `type` (p, h1, h2, h3, bullet, numbered,
   todo, quote, code, divider), dropping the first `strip` characters (the markdown marker). The marker leaves
   as a ghost that fades and slides back; the text is FLIPped from its old size and place to the new one (one
   transform: translate + scale from its first line's top-left); the block's margins ease so the blocks below
   move down smoothly instead of jumping by the height difference. The caret keeps its place in the text. */
export function turnInto(block, type, { strip = 0, lang = "", editor = block.closest("[contenteditable]"), layer, duration = T.convert, caret = true } = {}) {
  const range = currentRange(block), at = range && block.contains(range.endContainer) ? offsetIn(block, range) : null;
  const k = frameOf(block).k, cs = getComputedStyle(block), fs0 = parseFloat(cs.fontSize);
  const before = block.getBoundingClientRect(), mt0 = parseFloat(cs.marginTop), mb0 = parseFloat(cs.marginBottom);
  const text0 = firstLine(block, strip), anims = [];
  let ghost;
  if (strip) {                                                        // the marker, as a ghost that leaves
    const [n0, o0] = pointAt(block, 0), [n1, o1] = pointAt(block, strip), mr = document.createRange();
    mr.setStart(n0, o0); mr.setEnd(n1, o1);
    const q = mr.getBoundingClientRect(), L = layer ?? block.offsetParent ?? document.body;
    ghost = h("span", "ec-ghost"); ghost.textContent = mr.toString().trim();
    Object.assign(ghost.style, { font: cs.font, letterSpacing: cs.letterSpacing, color: cs.color });
    L.append(ghost);
    const f = frameOf(ghost); ghost.style.translate = `${f.x(q.left)}px ${f.y(q.top + (q.height - parseFloat(cs.lineHeight || q.height) * k) / 2)}px`;
    ghost.style.lineHeight = cs.lineHeight;
    mr.deleteContents();
  }
  /* build the new block */
  const isList = ["bullet", "numbered", "todo"].includes(type);
  let el, target;
  if (type === "divider") { el = h("hr"); target = null; }
  else if (type === "code") { el = h("pre"); target = h("code"); el.append(target); if (lang) el.dataset.lang = lang; }
  else { el = h(isList ? "li" : TYPES[type].toLowerCase()); target = el; if (type === "todo") el.dataset.checked = "false"; }
  if (target) { const src = block.tagName === "PRE" ? block.querySelector("code") ?? block : block; while (src.firstChild) target.append(src.firstChild); if (!target.firstChild || !textOf(target)) target.innerHTML = "<br>"; }
  /* put it where the old one was: lists merge with a neighbouring list of the same kind */
  const parentList = block.tagName === "LI" ? block.parentElement : null;
  if (parentList) {                                                   // split the list around the item
    const after = [...parentList.children].slice([...parentList.children].indexOf(block) + 1);
    if (after.length) { const tail = parentList.cloneNode(false); tail.append(...after); parentList.after(tail); }
    block.remove();
    if (isList && sameList(parentList, type)) { parentList.append(el); }
    else if (isList) { const l = h(listTag(type).toLowerCase(), type === "todo" ? "ec-todo" : null); l.append(el); parentList.after(l); }
    else parentList.after(el);
    if (!parentList.children.length) parentList.remove();
  } else if (isList) {
    const prev = block.previousElementSibling, next = block.nextElementSibling;
    if (sameList(prev, type)) { prev.append(el); block.remove(); if (sameList(next, type)) { prev.append(...next.children); next.remove(); } }
    else if (sameList(next, type)) { next.prepend(el); block.remove(); }
    else { const l = h(listTag(type).toLowerCase(), type === "todo" ? "ec-todo" : null); l.append(el); block.replaceWith(l); }
  } else block.replaceWith(el);
  let next = el;
  if (type === "divider") { next = h("p", null, "<br>"); el.after(next); }
  if (caret && editor) { const [n, o] = pointAt(type === "divider" ? next : target, Math.max(0, (at ?? strip) - strip)); setCaret(n, o); }
  /* FLIP: blocks are spaced with margin-top only (no collapsing), so the start margins put the new block's top
     where the old one's was and its bottom margin edge where the old one's was */
  if (!reduced() && duration) {
    const ns = getComputedStyle(el), mt1 = parseFloat(ns.marginTop), mb1 = parseFloat(ns.marginBottom), fs1 = parseFloat(ns.fontSize);
    const now = el.getBoundingClientRect();
    const mtStart = mt1 + (before.top - now.top) / k, mbStart = mb0 + (before.height - now.height) / k;
    el.style.marginTop = mtStart + "px"; el.style.marginBottom = mbStart + "px";
    const text1 = firstLine(el, 0), er = el.getBoundingClientRect();
    el.style.marginTop = el.style.marginBottom = "";
    const s = fs0 / fs1;
    if (text0 && text1 && type !== "divider") {
      const dx = (text0.left - text1.left) / k, dy = (text0.top - text1.top) / k;
      el.style.transformOrigin = `${(text1.left - er.left) / k}px ${(text1.top - er.top) / k}px`;
      if (Math.abs(dx) + Math.abs(dy) > .5 || Math.abs(s - 1) > .01)
        anims.push(anim(el, [{ transform: `translate(${dx}px, ${dy}px) scale(${s})` }, { transform: "none" }], { duration, easing: EASE }));
    }
    anims.push(anim(el, [{ marginTop: mtStart + "px", marginBottom: mbStart + "px" }, { marginTop: mt1 + "px", marginBottom: mb1 + "px" }], { duration, easing: EASE }));
    if (type === "divider") anims.push(anim(el, [{ transform: "scaleX(0)", transformOrigin: "0 50%" }, { transform: "none", transformOrigin: "0 50%" }], { duration, easing: EASE }));
    if (type === "code" || type === "quote") anims.push(anim(el, [{ backgroundColor: "transparent", boxShadow: "none", borderColor: "transparent" }, {}], { duration, easing: OUT }));
    if (isList) el.classList.add("ec-new");
    later(anims.at(-1), () => { el.classList.remove("ec-new"); el.style.transformOrigin = ""; anims.forEach(a => { if (a.playState === "finished") a.cancel(); }); });
  }
  if (ghost) {
    const g = anim(ghost, [{ opacity: 1, transform: "none" }, { opacity: 0, transform: `translateX(-.35em) scale(${type.startsWith("h") ? 1.15 : 1})` }], { duration: T.marker, easing: OUT });
    later(g, () => ghost.remove()); anims.push(g);
  }
  return { el: type === "divider" ? next : el, anims };
}
/* the rect of a block's first line of text (after `skip` characters), or of its caret when it has none */
function firstLine(block, skip) {
  const [n, o] = pointAt(block, skip);
  if (n.nodeType === 3 && o < n.length) {
    const r = document.createRange(); r.setStart(n, o); r.setEnd(n, Math.min(n.length, o + 1));
    const q = r.getClientRects()[0]; if (q) return q;
  }
  const r = document.createRange(); r.setStart(n, o); r.collapse(true);
  return caretRect(r);
}

/* ---------- markdown shortcuts ---------- */
/* Block rules run when the space (or the closing character) is typed at the start of a block; inline rules when
   the closing mark is typed. Never on paste. One Backspace right after a conversion restores the literal text. */
export const BLOCK_RULES = [
  { re: /^(#{1,3})[  ]$/, type: m => `h${m[1].length}` },
  { re: /^[-*+][  ]$/, type: "bullet" },
  { re: /^1[.)][  ]$/, type: "numbered" },
  { re: /^\[[ xX]?\][  ]$/, type: "todo" },
  { re: /^>[  ]$/, type: "quote" },
  { re: /^```(\w*)[  ]?$/, type: "code", on: "`", lang: m => m[1] },
  { re: /^(---|\*\*\*|___)$/, type: "divider", on: "-*_" },
];
export const INLINE_RULES = [
  { re: /\*\*([^*\s][^*]*?)\*\*$/, tag: "strong" }, { re: /__([^_\s][^_]*?)__$/, tag: "strong" },
  { re: /(?:^|[^*])\*([^*\s][^*]*?)\*$/, tag: "em", lead: 1 }, { re: /(?:^|[^_\w])_([^_\s][^_]*?)_$/, tag: "em", lead: 1 },
  { re: /`([^`]+)`$/, tag: "code" }, { re: /~~([^~]+)~~$/, tag: "s" },
];
export function shortcuts(editor, { blocks: rules = BLOCK_RULES, inline = INLINE_RULES, layer, onConvert } = {}) {
  let undo = null;
  function onInput(e) {
    if (e.isComposing) return;                                   // never mid-IME composition
    if (e.inputType !== "insertText" || !e.data) { if (e.inputType !== "deleteContentBackward") undo = null; return; }
    undo = null;
    const range = currentRange(editor); if (!range?.collapsed) return;
    const b = blockOf(editor, range.endContainer); if (!b || b.tagName === "PRE") return;
    const upto = offsetIn(b, range), before = textOf(b).slice(0, upto);
    for (const r of rules) {
      const m = before.match(r.re); if (!m) continue;
      if (r.on && !r.on.includes(e.data)) { if (!/[  ]/.test(e.data)) continue; }
      if (typeOf(b) === (typeof r.type === "function" ? r.type(m) : r.type)) continue;
      const type = typeof r.type === "function" ? r.type(m) : r.type, literal = before;
      const res = turnInto(b, type, { strip: before.length, lang: r.lang?.(m) ?? "", editor, layer });
      undo = { el: res.el, literal, from: typeOf(b) ?? "p" };
      onConvert?.(type, res.el); announce(`${LABEL[type] ?? type}`);
      return res;
    }
    for (const r of inline) {
      const m = before.match(r.re); if (!m) continue;
      const lead = r.lead && m[0].length - m[1].length > (r.tag === "em" ? 2 : 4) ? 1 : 0;
      const start = upto - m[0].length + lead, [n0, o0] = pointAt(b, start), [n1, o1] = pointAt(b, upto);
      const q = document.createRange(); q.setStart(n0, o0); q.setEnd(n1, o1);
      const inner = m[1]; q.deleteContents();
      const w = h(r.tag, "ec-new"); w.textContent = inner; q.insertNode(w);
      const after = document.createTextNode("​"); w.after(after); setCaret(after, 1);
      undo = { inline: w, literal: m[0].slice(lead) };
      return { el: w };
    }
  }
  function onKey(e) {
    if (e.key !== "Backspace" || !undo) return;
    const range = currentRange(editor);
    if (undo.inline) { const t = document.createTextNode(undo.literal); undo.inline.nextSibling?.nodeValue === "​" && undo.inline.nextSibling.remove(); undo.inline.replaceWith(t); setCaret(t, t.length); }
    else if (range && blockOf(editor, range.endContainer) === undo.el) {
      const res = turnInto(undo.el, undo.from, { editor, layer, duration: T.convert * .7, caret: false });
      const t = document.createTextNode(undo.literal); res.el.prepend(t); res.el.querySelector(":scope > br")?.remove(); setCaret(t, t.length);
    } else { undo = null; return; }
    e.preventDefault(); undo = null;
  }
  editor.addEventListener("input", onInput); editor.addEventListener("keydown", onKey);
  return { input: onInput, undo: () => onKey({ key: "Backspace", preventDefault() {} }), destroy() { editor.removeEventListener("input", onInput); editor.removeEventListener("keydown", onKey); } };
}
const LABEL = { p: "Text", h1: "Heading 1", h2: "Heading 2", h3: "Heading 3", bullet: "Bulleted list", numbered: "Numbered list", todo: "To-do list", quote: "Quote", code: "Code", divider: "Divider" };

/* ---------- suggestion menus: the slash menu and mentions share this ---------- */
/* suggest(editor, { trigger, items | search, render, onPick }) opens a listbox when `trigger` is typed at the
   start of a block or after a space, anchored at the trigger character (so it doesn't drift as the query
   grows), filters as you type, and keeps the side it opened on. Keys: ↑/↓ (and Ctrl+P/N) move, Enter or Tab
   picks, Escape closes and leaves the text. The pointer only changes the active row after it moves, so a menu
   opening under a resting mouse doesn't steal the keyboard's choice. The editor gets aria-controls and
   aria-activedescendant; the menu is role=listbox with role=option rows and aria-selected. */
export function suggest(editor, o) {
  const { trigger, label = "Suggestions", className = "", layer = editor.offsetParent ?? document.body, max = 8, spaces = 0,
    empty = "No results", groups = true, preview, nudge = 0 } = o;
  const pop = h("div", `ec-pop ec-menu ${className}`.trim()); pop.id = nextId("menu"); pop.hidden = true;
  pop.setAttribute("role", "listbox"); pop.setAttribute("aria-label", label);
  const body = h("div", "ec-menu-body"), list = h("div", "ec-menu-list"); body.append(list); pop.append(body);
  let pv; if (preview) { pv = h("div", "ec-preview"); pv.setAttribute("aria-hidden", "true"); pop.append(pv); pop.classList.add("ec-has-preview"); }
  layer.append(pop);
  let state = null, moved = false, misses = 0, seq = 0;
  const opts = () => [...list.querySelectorAll(".ec-option")];
  function anchorRect() {
    const r = document.createRange(); r.setStart(state.node, state.at); r.setEnd(state.node, state.at + 1);
    const q = r.getClientRects()[0] ?? r.getBoundingClientRect(), k = frameOf(pop).k; return box(q.left + nudge * k, q.top, q.width, q.height);
  }
  function query() {
    const r = currentRange(editor);
    if (!state || !r?.collapsed || r.endContainer !== state.node || r.endOffset <= state.at || state.node.nodeValue[state.at] !== trigger) return null;
    return state.node.nodeValue.slice(state.at + 1, r.endOffset);
  }
  async function results(q) {
    if (o.search) return (await o.search(q)).map(item => ({ item, hits: item.hits ?? [] }));
    return rank(q, typeof o.items === "function" ? o.items() : o.items, { limit: max * 3 });
  }
  function rowHtml(r) { return o.render ? o.render(r.item, r.hits) : `<span class="ec-option-title">${highlight(r.item.title ?? r.item.name, r.hits)}</span>`; }
  /* re-render with keyed rows: rows that stay glide to their new place, new ones fade in, gone ones fade out;
     the menu's height eases instead of jumping */
  function render(rows, q) {
    const h0 = body.offsetHeight, k = frameOf(list).k;
    const old = new Map(opts().map(e => [e.dataset.key, e])), oldGroups = new Map([...list.querySelectorAll(".ec-group")].map(e => [e.dataset.key, e]));
    const tops = new Map([...old.values(), ...oldGroups.values()].map(e => [e, e.getBoundingClientRect().top]));
    /* measured where they are now (mid-glide included); then drop the old motion so the new layout measures clean */
    [body, ...old.values(), ...oldGroups.values()].forEach(e => e.getAnimations().forEach(a => a.cancel()));
    const shown = rows.slice(0, max * 2), frag = [];
    let lastGroup = null;
    shown.forEach((r, i) => {
      const g = groups && !q && r.item.group;
      if (g && g !== lastGroup) { lastGroup = g; const ge = oldGroups.get(g) ?? Object.assign(h("div", "ec-group"), { textContent: g }); ge.dataset.key = g; ge.setAttribute("role", "presentation"); oldGroups.delete(g); frag.push(ge); }
      const key = String(r.item.id ?? r.item.title ?? i);
      let e = old.get(key); old.delete(key);
      if (!e) { e = h("div", "ec-option"); e.id = nextId("opt"); e.dataset.key = key; e.setAttribute("role", "option"); e._new = true; }
      e.innerHTML = rowHtml(r); e._item = r.item; e.setAttribute("aria-selected", "false"); frag.push(e);
    });
    if (!shown.length) { const n = list.querySelector(".ec-empty") ?? Object.assign(h("div", "ec-empty"), { textContent: empty }); n.dataset.key = "∅"; frag.push(n); }
    const leaving = [...old.values(), ...oldGroups.values(), ...[...list.querySelectorAll(".ec-empty")].filter(n => shown.length && n)];
    const listRect = list.getBoundingClientRect();
    leaving.forEach(e => { const t = (tops.get(e) ?? e.getBoundingClientRect().top) - listRect.top; e.classList.add("ec-leaving"); e.style.top = t / k + "px"; e.removeAttribute("role"); e.removeAttribute("id"); });
    list.replaceChildren(...frag, ...leaving);
    const anims = [];
    if (!reduced()) {
      for (const e of frag) {
        if (e._new || !tops.has(e)) { anims.push(anim(e, [{ opacity: 0 }, { opacity: 1 }], { duration: T.swap, delay: T.swap * .5, easing: OUT })); e._new = false; continue; }
        const dy = (tops.get(e) - e.getBoundingClientRect().top) / k;
        if (Math.abs(dy) > .5) anims.push(anim(e, [{ transform: `translateY(${dy}px)` }, { transform: "none" }], { duration: T.height, easing: EASE }));
      }
      for (const e of leaving) later(anim(e, [{ opacity: 1 }, { opacity: 0 }], { duration: T.swap * .8, easing: OUT }), () => e.remove());
      const h1 = body.offsetHeight;
      if (h0 && Math.abs(h1 - h0) > .5) anims.push(anim(body, [{ height: h0 + "px" }, { height: h1 + "px" }], { duration: T.height, easing: EASE }));
    } else leaving.forEach(e => e.remove());
    state.rows = shown; activate(0, false);
    return anims;
  }
  function activate(i, user = true) {
    const all = opts(); if (!all.length) { editor.removeAttribute("aria-activedescendant"); state.active = -1; return; }
    state.active = (i + all.length) % all.length;
    all.forEach((e, j) => e.setAttribute("aria-selected", String(j === state.active)));
    const a = all[state.active]; editor.setAttribute("aria-activedescendant", a.id);
    if (user) a.scrollIntoView?.({ block: "nearest" });
    if (pv) showPreview(a._item);
  }
  function showPreview(item) {
    const html = preview(item) ?? "";
    const cur = pv.querySelector(".ec-preview-page:not(.ec-leaving)");
    if (cur && cur._html === html) return;
    const page = h("div", "ec-preview-page", html); page._html = html;
    if (cur) { cur.classList.add("ec-leaving"); later(anim(cur, [{ opacity: 1 }, { opacity: 0 }], { duration: T.preview, easing: OUT }), () => cur.remove()); }
    pv.append(page);
    if (cur) anim(page, [{ opacity: 0, transform: "translateY(2px)" }, { opacity: 1, transform: "none" }], { duration: T.preview, easing: OUT });
  }
  function open(node, at) {
    state = { node, at, rows: [], active: 0, side: null }; misses = 0; moved = false;
    const go = rows => {
      if (!state) return [];
      pop.hidden = false; pop.classList.remove("ec-closing");
      render(rows, "");
      const p = place(pop, anchorRect(), { side: "bottom", gap: 6, boundary: o.boundary });
      state.side = p.side;
      editor.setAttribute("aria-controls", pop.id); editor.setAttribute("aria-autocomplete", "list");
      pop.getAnimations().forEach(a => a.cancel());
      announce(`${rows.length} ${o.noun ?? "suggestions"}`);
      return [anim(pop, [{ opacity: 0, transform: "scale(.96)" }, { opacity: 1, offset: .6 }, { opacity: 1, transform: "none" }], { duration: T.menuIn, easing: ENTER })];
    };
    const r = syncResults("");                         // arrays resolve in the same task, so the first frame is complete
    return r?.then ? r.then(go) : go(r);
  }
  function syncResults(q) { if (o.search) return results(q); return rank(q, typeof o.items === "function" ? o.items() : o.items, { limit: max * 3 }); }
  function update() {
    if (!state) return;
    const q = query();
    if (q == null) return close();
    const spacesIn = (q.match(/\s/g) ?? []).length;
    if (spacesIn > spaces && !state.rows.length) return close();
    if (q === state.q) return;
    state.q = q;
    const id = ++seq, apply = rows => {
      if (!state || id !== seq) return;
      misses = rows.length ? 0 : misses + 1;
      if (misses > 3 || spacesIn > spaces + 1) return close();
      render(rows, q); place(pop, anchorRect(), { side: "bottom", gap: 6, boundary: o.boundary, lock: state.side });
    };
    const r = syncResults(q); r?.then ? r.then(apply) : apply(r);
  }
  function close(dismiss = false) {
    if (!state) return; state = null; seq++;
    editor.removeAttribute("aria-activedescendant"); editor.removeAttribute("aria-controls"); editor.removeAttribute("aria-autocomplete");
    pop.classList.add("ec-closing");
    pop.getAnimations().forEach(a => a.cancel());
    later(anim(pop, [{ opacity: 1, transform: "none" }, { opacity: 0, transform: "scale(.98)" }], { duration: T.menuOut, easing: RETURN }), () => { if (!state) pop.hidden = true; });
    void dismiss;
  }
  function pick(i = state?.active) {
    const row = state?.rows[i]; if (!row) return;
    const r = document.createRange(), end = currentRange(editor);
    r.setStart(state.node, state.at); r.setEnd(end.endContainer, end.endOffset);
    const block = blockOf(editor, state.node);
    r.deleteContents();
    if (block && !textOf(block) && !block.querySelector("br,img,[contenteditable=false]")) block.append(h("br"));
    const item = row.item; close();
    return o.onPick?.(item, { editor, block, range: currentRange(editor) ?? r });
  }
  function onInput(e) {
    if (e.isComposing) return;
    if (state) return update();
    if (e.inputType !== "insertText" || e.data !== trigger) return;
    const r = currentRange(editor); if (!r?.collapsed || r.endContainer.nodeType !== 3) return;
    const node = r.endContainer, at = r.endOffset - 1, prev = node.nodeValue[at - 1];
    if (at > 0 && prev && !/[\s ]/.test(prev)) return;
    if (blockOf(editor, node)?.tagName === "PRE") return;
    return open(node, at);
  }
  function onKey(e) {
    if (!state) return;
    const k = e.key, ctrl = e.ctrlKey && !e.metaKey;
    if (k === "ArrowDown" || (ctrl && k === "n")) { e.preventDefault(); activate(state.active + 1); }
    else if (k === "ArrowUp" || (ctrl && k === "p")) { e.preventDefault(); activate(state.active - 1); }
    else if ((k === "Enter" || k === "Tab") && state.rows.length) { e.preventDefault(); e.stopImmediatePropagation?.(); pick(); }
    else if (k === "Escape") { e.preventDefault(); close(true); }
  }
  const onMove = e => { const opt = e.target.closest?.(".ec-option"); if (!opt || !state) return; if (!moved) { moved = true; return; } const i = opts().indexOf(opt); if (i !== state.active) activate(i, false); };
  const onDown = e => e.preventDefault();                               // keep the caret in the editor
  const onClick = e => { const opt = e.target.closest(".ec-option"); if (opt && state) pick(opts().indexOf(opt)); };
  const onSel = () => state && update();
  const onBlur = e => { if (!pop.contains(e.relatedTarget)) close(); };
  editor.addEventListener("input", onInput); editor.addEventListener("keydown", onKey, true); editor.addEventListener("focusout", onBlur);
  pop.addEventListener("pointermove", onMove); pop.addEventListener("pointerdown", onDown); pop.addEventListener("click", onClick);
  document.addEventListener("selectionchange", onSel);
  return {
    el: pop, get open() { return !!state; }, get active() { return state?.rows[state.active]?.item; },
    input: onInput, key: name => onKey({ key: name, preventDefault() {}, stopImmediatePropagation() {} }), move: d => state && activate(state.active + d),
    update, pick, close, place: () => state && place(pop, anchorRect(), { lock: state.side, boundary: o.boundary }),
    destroy() { editor.removeEventListener("input", onInput); editor.removeEventListener("keydown", onKey, true); editor.removeEventListener("focusout", onBlur);
      document.removeEventListener("selectionchange", onSel); pop.remove(); },
  };
}

/* ---------- the slash menu ---------- */
const I = d => `<svg viewBox="0 0 20 20" aria-hidden="true">${d}</svg>`;
export const ICONS = {
  p: I('<path d="M5 5.5h10M10 5.5v9.5"/>'), h1: I('<path d="M4 5v10M11 5v10M4 10h7M14.5 8.5 16.5 7v8"/>'), h2: I('<path d="M3.5 5v10M10 5v10M3.5 10H10M13 8.2c.3-.8 1-1.2 1.9-1.2 1.1 0 1.9.7 1.9 1.7 0 1.9-3.8 3.6-3.8 6.3h3.9"/>'),
  h3: I('<path d="M3.5 5v10M10 5v10M3.5 10H10M13 7.3c.4-.3.9-.4 1.5-.4 1.2 0 2 .6 2 1.6s-.9 1.6-2 1.6c1.3 0 2.2.6 2.2 1.8 0 1.1-.9 1.9-2.2 1.9-.7 0-1.3-.2-1.7-.6"/>'),
  bullet: I('<circle cx="5" cy="6" r="1" fill="currentColor" stroke="none"/><circle cx="5" cy="14" r="1" fill="currentColor" stroke="none"/><path d="M8.5 6H16M8.5 14H16"/>'),
  numbered: I('<path d="M4 4.5 5.2 4v4.2M8.5 6H16M8.5 14H16M3.8 12.3c.2-.5.6-.7 1.1-.7.6 0 1 .4 1 .9 0 .9-2.1 1.6-2.1 3h2.2"/>'),
  todo: I('<rect x="3.5" y="3.5" width="13" height="13" rx="3.5"/><path d="m7 10.2 2.1 2.1L13.3 8"/>'), quote: I('<path d="M5 4.5v11M8.5 7H16M8.5 10H16M8.5 13h5"/>'),
  code: I('<path d="m7.5 6-4 4 4 4M12.5 6l4 4-4 4"/>'), divider: I('<path d="M3.5 10h13"/>'),
};
export const COMMANDS = [
  { id: "p", title: "Text", detail: "Plain paragraph", hint: "", group: "Basic blocks", keywords: ["paragraph", "plain"] },
  { id: "h1", title: "Heading 1", detail: "Big section heading", hint: "#", group: "Basic blocks", keywords: ["h1", "title"] },
  { id: "h2", title: "Heading 2", detail: "Medium section heading", hint: "##", group: "Basic blocks", keywords: ["h2", "subtitle"] },
  { id: "h3", title: "Heading 3", detail: "Small section heading", hint: "###", group: "Basic blocks", keywords: ["h3", "subheading"] },
  { id: "bullet", title: "Bulleted list", detail: "A simple list", hint: "-", group: "Basic blocks", keywords: ["ul", "unordered", "list"] },
  { id: "numbered", title: "Numbered list", detail: "A list with numbers", hint: "1.", group: "Basic blocks", keywords: ["ol", "ordered"] },
  { id: "todo", title: "To-do list", detail: "Track tasks with checkboxes", hint: "[]", group: "Basic blocks", keywords: ["checkbox", "task", "check"] },
  { id: "quote", title: "Quote", detail: "Capture a quote", hint: ">", group: "Basic blocks", keywords: ["blockquote", "citation"] },
  { id: "code", title: "Code", detail: "Code with syntax colours", hint: "```", group: "Basic blocks", keywords: ["snippet", "pre"] },
  { id: "divider", title: "Divider", detail: "Separate sections", hint: "---", group: "Basic blocks", keywords: ["hr", "line", "separator"] },
];
export const PREVIEWS = {
  p: `<p>Just start writing with plain text.</p>`, h1: `<h1>Heading 1</h1><p>Big section heading.</p>`,
  h2: `<h2>Heading 2</h2><p>Medium section heading.</p>`, h3: `<h3>Heading 3</h3><p>Small section heading.</p>`,
  bullet: `<ul><li>First idea</li><li>Second idea</li></ul>`, numbered: `<ol><li>First step</li><li>Second step</li></ol>`,
  todo: `<ul class="ec-todo"><li data-checked="true">Ship it</li><li data-checked="false">Write the notes</li></ul>`,
  quote: `<blockquote>Make it work, then make it feel right.</blockquote>`, code: `<pre><code>const caret = caretRect();</code></pre>`, divider: `<p>Above</p><hr><p>Below</p>`,
};
export function slashMenu(editor, { commands = COMMANDS, onRun, preview = c => c.preview ?? PREVIEWS[c.id], layer, max = 8, boundary, nudge = -6 } = {}) {
  return suggest(editor, {
    trigger: "/", label: "Commands", noun: "commands", className: "ec-slash", layer, max, boundary, nudge, preview: preview && (c => preview(c)),
    items: commands,
    render: (c, hits) => `<span class="ec-icon">${c.icon ?? ICONS[c.id] ?? ""}</span><span class="ec-option-text"><span class="ec-option-title">${highlight(c.title, hits)}</span>${c.detail ? `<span class="ec-option-detail">${esc(c.detail)}</span>` : ""}</span>${c.hint ? `<kbd class="ec-hint">${esc(c.hint)}</kbd>` : ""}`,
    onPick: (c, ctx) => onRun ? onRun(c, ctx) : (c.run ? c.run(ctx) : ctx.block && turnInto(ctx.block, c.id, { editor, layer })),
  });
}

/* ---------- mentions ---------- */
/* @ opens people: recent collaborators first while the query is empty, then by match (first name, last name,
   then letters in order); up to one space, so "@Mira S" still matches. A pick inserts an atomic chip
   (contenteditable=false) that reads as its name, with the avatar's alt empty, followed by a space. */
export function mentions(editor, { people = [], search, onPick, layer, max = 6, boundary, href, nudge = -8 } = {}) {
  const ctl = suggest(editor, {
    trigger: "@", label: "People", noun: "people", className: "ec-mentions", layer, max, spaces: 1, boundary, nudge, groups: false, empty: "No people found",
    items: () => people, search,
    render: (p, hits) => `${p.avatar ? `<img class="ec-avatar" src="${esc(p.avatar)}" alt="">` : `<span class="ec-avatar ec-initials">${esc(p.name.split(" ").map(w => w[0]).join("").slice(0, 2))}</span>`}<span class="ec-option-title">${highlight(p.name, hits)}</span>${p.detail ? `<span class="ec-option-detail">${esc(p.detail)}</span>` : ""}`,
    onPick: (p, ctx) => { const chip = insertMention(ctx.range, p, { href }); onPick?.(p, chip); announce(`Mentioned ${p.name}`); return chip; },
  });
  return ctl;
}
export function insertMention(range, p, { href } = {}) {
  const chip = h(href ? "a" : "span", "ec-mention");
  chip.contentEditable = "false"; chip.dataset.id = p.id ?? p.name; if (href) chip.href = href(p);
  chip.innerHTML = `${p.avatar ? `<img class="ec-avatar" src="${esc(p.avatar)}" alt="">` : ""}<span>${esc(p.name)}</span>`;
  range.insertNode(chip);
  const space = document.createTextNode(" "); chip.after(space); setCaret(space, 1);
  chip.parentElement?.querySelector(":scope > br:last-child")?.remove();
  anim(chip, [{ opacity: 0, transform: "scale(.9)" }, { opacity: 1, transform: "none" }], { duration: T.mention, easing: ENTER });
  return chip;
}

/* ---------- the selection toolbar ---------- */
/* toolbar(editor, el) shows your toolbar above a non-empty selection: after the mouse comes up (never during
   the drag), or 300 ms after a keyboard selection stops changing. It appears once (fade + 4 px rise) and then
   glides to each new selection; it is never re-mounted. It sits centred on the selection, 8 px above its
   first line, flips below when there's no room and stays inside the editor's frame. Buttons keep the
   selection (mousedown is prevented), reflect their state in aria-pressed, and Alt+F10 moves focus into it
   (arrow keys move between buttons, Escape returns to the text with the selection intact). */
export function toolbar(editor, el, { boundary, gap = 8, onAction, marks = { bold: "strong", italic: "em", underline: "u", strike: "s", code: "code" } } = {}) {
  let shown = false, down = false, idle = 0, last = "";
  el.setAttribute("role", "toolbar"); if (!el.hasAttribute("aria-label")) el.setAttribute("aria-label", "Text formatting");
  el.classList.add("ec-toolbar"); el.hidden = false; el.dataset.state = "closed";
  const buttons = () => [...el.querySelectorAll("button")];
  buttons().forEach((b, i) => b.tabIndex = i ? -1 : 0);
  function valid() { const r = currentRange(editor); return r && !r.collapsed && r.toString().trim() ? r : null; }
  function state(r) {
    const out = {};
    for (const [name, tag] of Object.entries(marks)) out[name] = within(r, tag);
    out.link = within(r, "a"); return out;
  }
  function show(r) {
    const rr = rangeRect(r), key = `${rr.left|0},${rr.top|0},${rr.right|0}`;
    const st = state(r); for (const b of buttons()) if (b.dataset.mark) b.setAttribute("aria-pressed", String(!!st[b.dataset.mark]));
    const anchor = { left: rr.left, right: rr.right, top: rr.first.top, bottom: rr.last.bottom };
    if (shown && key === last) return [];
    last = key;
    if (!shown) {
      el.style.transition = "none"; place(el, anchor, { side: "top", align: "center", gap, boundary }); void el.offsetWidth; el.style.transition = "";
      shown = true; el.dataset.state = "open";
      el.getAnimations().forEach(a => a.cancel());
      return [anim(el, [{ opacity: 0, transform: "translateY(4px) scale(.98)" }, { opacity: 1, transform: "none" }], { duration: T.barIn, easing: OUT })];
    }
    el.style.setProperty("--ec-glide", ms(T.barMove) + "ms");
    place(el, anchor, { side: el.dataset.side === "bottom" ? "bottom" : "top", align: "center", gap, boundary, flip: true });
    return [];
  }
  function hide() {
    if (!shown) return []; shown = false; last = ""; el.dataset.state = "closed";
    el.getAnimations().forEach(a => a.cancel());
    return [anim(el, [{ opacity: 1 }, { opacity: 0 }], { duration: T.barOut, easing: OUT })];
  }
  function update({ now = false } = {}) {
    clearTimeout(idle);
    if (down) return shown ? hide() : [];
    const r = valid(); if (!r) return el.contains(document.activeElement) ? [] : hide();
    if (!shown && !now) { idle = setTimeout(() => update({ now: true }), T.keyIdle); return []; }
    return show(r);
  }
  const onDown = e => { if (e.button === 0 && !el.contains(e.target)) { down = true; if (shown) hide(); } };
  const onUp = () => { if (!down) return; down = false; update({ now: true }); };
  const onSel = () => { if (!down && !el.contains(document.activeElement)) update({ now: shown }); };
  const onBarDown = e => e.preventDefault();
  const onClick = e => {
    const b = e.target.closest("button"); if (!b) return;
    if (b.dataset.mark && marks[b.dataset.mark]) mark(editor, marks[b.dataset.mark]);
    onAction?.(b.dataset.mark ?? b.dataset.action, b); update({ now: true });
  };
  const onKey = e => {
    if (e.altKey && e.key === "F10" && shown) { e.preventDefault(); buttons()[0]?.focus(); return; }
    if (e.key === "Escape" && shown) { hide(); }
  };
  const onBarKey = e => {
    const bs = buttons(), i = bs.indexOf(document.activeElement);
    if (e.key === "ArrowRight" || e.key === "ArrowLeft") { e.preventDefault(); const n = bs[(i + (e.key === "ArrowRight" ? 1 : -1) + bs.length) % bs.length]; bs.forEach(b => b.tabIndex = -1); n.tabIndex = 0; n.focus(); }
    if (e.key === "Escape") { e.preventDefault(); editor.focus(); update({ now: true }); }
  };
  editor.addEventListener("pointerdown", onDown); document.addEventListener("pointerup", onUp); document.addEventListener("selectionchange", onSel);
  editor.addEventListener("keydown", onKey); el.addEventListener("mousedown", onBarDown); el.addEventListener("click", onClick); el.addEventListener("keydown", onBarKey);
  return {
    el, get shown() { return shown; }, update, show: () => { const r = valid(); return r ? show(r) : hide(); }, hide,
    pointer(isDown) { if (isDown) { down = true; return shown ? hide() : []; } down = false; return update({ now: true }); },
    destroy() { clearTimeout(idle); editor.removeEventListener("pointerdown", onDown); document.removeEventListener("pointerup", onUp); document.removeEventListener("selectionchange", onSel);
      editor.removeEventListener("keydown", onKey); el.removeEventListener("mousedown", onBarDown); el.removeEventListener("click", onClick); el.removeEventListener("keydown", onBarKey); },
  };
}
function within(r, tag) {
  const up = n => { for (let e = n?.nodeType === 1 ? n : n?.parentElement; e; e = e.parentElement) { if (e.matches?.("[contenteditable=true],[contenteditable='']")) return null; if (e.tagName === tag.toUpperCase()) return e; } return null; };
  if (!r) return null;
  const a = up(r.startContainer), b = up(r.endContainer); if (a && a === b) return a;
  const w = document.createTreeWalker(r.commonAncestorContainer, NodeFilter.SHOW_TEXT); let n, any = false;
  while ((n = w.nextNode())) { if (!r.intersectsNode(n) || !n.nodeValue.trim()) continue; any = true; if (!up(n)) return null; }
  return any ? up(r.startContainer) ?? true : null;
}
/* toggle an inline mark on the selection: unwrap when it's all marked, wrap otherwise (the new element eases its
   weight in on a variable font: .ec-new), and keep the same text selected */
export function mark(editor, tag, attrs = {}) {
  const r = currentRange(editor); if (!r || r.collapsed) return null;
  const on = within(r, tag), s = getSelection();
  if (on && on !== true) {
    const parent = on.parentNode, first = on.firstChild, lastN = on.lastChild;
    while (on.firstChild) parent.insertBefore(on.firstChild, on);
    on.remove(); const q = document.createRange(); q.setStartBefore(first); q.setEndAfter(lastN); s.removeAllRanges(); s.addRange(q); return null;
  }
  const frag = r.extractContents(); frag.querySelectorAll(tag).forEach(n => n.replaceWith(...n.childNodes));
  const w = h(tag, "ec-new"); for (const [k, v] of Object.entries(attrs)) w.setAttribute(k, v);
  w.append(frag); r.insertNode(w);
  const q = document.createRange(); q.selectNodeContents(w); s.removeAllRanges(); s.addRange(q);
  return w;
}

/* ---------- placeholders ---------- */
/* Only the empty block that holds the caret shows a placeholder, and it says what that block is ("Heading 2",
   "List", "To-do"); an empty document shows one on its first block even without focus. The text comes from
   data-placeholder through ::before, absolutely placed, so the caret sits at the start of the line. */
export function placeholders(editor, { text = "Type '/' for commands", empty = "Write something, or press '/' for commands…", types = {} } = {}) {
  const words = { h1: "Heading 1", h2: "Heading 2", h3: "Heading 3", bullet: "List", numbered: "List", todo: "To-do", quote: "Quote", code: "Code", ...types };
  function update() {
    const r = currentRange(editor), cur = r && (document.activeElement === editor || editor.contains(document.activeElement) || editor.dataset.ecFocus != null) ? blockOf(editor, r.endContainer) : null;
    const all = blocks(editor), docEmpty = all.length === 1 && isEmpty(all[0]);
    for (const b of all) {
      const want = isEmpty(b) && (b === cur || (docEmpty && b === all[0])) ? (docEmpty && b === all[0] && typeOf(b) === "p" ? empty : words[typeOf(b)] ?? text) : null;
      if (want && b === cur && !docEmpty && typeOf(b) === "p") b.dataset.placeholder = text;
      else if (want) b.dataset.placeholder = want;
      else if (b.dataset.placeholder != null) delete b.dataset.placeholder;
    }
  }
  const on = () => update();
  editor.addEventListener("input", on); editor.addEventListener("focus", on); editor.addEventListener("blur", on); document.addEventListener("selectionchange", on);
  update();
  return { update, destroy() { editor.removeEventListener("input", on); editor.removeEventListener("focus", on); editor.removeEventListener("blur", on); document.removeEventListener("selectionchange", on); } };
}

/* ---------- drag handles ---------- */
/* One handle for the whole editor, not one per block. It follows the block under the pointer (gliding 120 ms
   between blocks), centred on that block's first line, and hides while you type. Dragging past 4 px lifts the
   block: it dims in place, a ghost follows the pointer, a drop line marks the gap; on release every block
   glides to its new place. ⌘/Ctrl+Shift+↑/↓ moves the caret's block without a mouse. */
export function handles(editor, { layer = editor.offsetParent ?? document.body, frame = editor.parentElement, onMove, threshold = 4 } = {}) {
  const el = h("div", "ec-handle", `<button type="button" class="ec-handle-add" tabindex="-1" aria-label="Add a block below">${I('<path d="M10 4.5v11M4.5 10h11"/>')}</button><button type="button" class="ec-handle-grip" tabindex="-1" aria-label="Drag to move this block">${I('<g fill="currentColor" stroke="none"><circle cx="7.5" cy="5" r="1.25"/><circle cx="12.5" cy="5" r="1.25"/><circle cx="7.5" cy="10" r="1.25"/><circle cx="12.5" cy="10" r="1.25"/><circle cx="7.5" cy="15" r="1.25"/><circle cx="12.5" cy="15" r="1.25"/></g>')}</button>`);
  const line = h("div", "ec-drop");
  layer.append(el, line);
  let cur = null, shown = false, drag = null;
  const grip = el.querySelector(".ec-handle-grip");
  function lineBox(b) {
    const r = b.getBoundingClientRect(), k = frameOf(b).k, lh = parseFloat(getComputedStyle(b).lineHeight) * k || r.height;
    const t = firstLine(b, 0), top = t?.height ? t.top + t.height / 2 - lh / 2 : r.top + parseFloat(getComputedStyle(b).paddingTop) * k;
    const pl = b.tagName === "LI" ? 0 : 0;
    return { left: r.left + pl - (b.tagName === "LI" ? parseFloat(getComputedStyle(b.parentElement).paddingLeft) * k : 0), top, height: lh };
  }
  function show(b) {
    if (!b || drag) return [];
    const L = lineBox(b), f = frameOf(el), x = f.x(L.left) - el.offsetWidth - 6, y = f.y(L.top + L.height / 2) - el.offsetHeight / 2;
    if (!shown) { el.style.transition = "none"; el.style.translate = `${x}px ${y}px`; void el.offsetWidth; el.style.transition = ""; el.dataset.state = "open"; shown = true; }
    else el.style.translate = `${x}px ${y}px`;
    cur = b; return [];
  }
  function hide() { if (!shown) return; shown = false; el.dataset.state = "closed"; cur = null; }
  function at(y) {
    const all = blocks(editor); let best = null, d = Infinity;
    for (const b of all) { const r = b.getBoundingClientRect(), dd = y < r.top ? r.top - y : y > r.bottom ? y - r.bottom : 0; if (dd < d) { d = dd; best = b; } }
    return d < 24 ? best : null;
  }
  /* the gap nearest to y: [block to insert before | null for the end, line y] */
  function gap(y, moving) {
    const all = blocks(editor).filter(b => b !== moving), k = frameOf(editor).k;
    let best = null;
    for (let i = 0; i <= all.length; i++) {
      const a = all[i - 1]?.getBoundingClientRect(), b = all[i]?.getBoundingClientRect();
      const gy = a && b ? (a.bottom + b.top) / 2 : a ? a.bottom + 2 * k : b.top - 2 * k;
      if (!best || Math.abs(gy - y) < Math.abs(best.y - y)) best = { before: all[i] ?? null, after: all[i - 1] ?? null, y: gy };
    }
    return best;
  }
  function begin(b, x, y) {
    const r = b.getBoundingClientRect(), f = frameOf(el);
    const ghost = b.cloneNode(true); ghost.className = `ec-ghost-block ${b.tagName === "LI" ? "ec-ghost-li" : ""}`; ghost.removeAttribute("data-placeholder");
    const wrap = h("div", `ec-ghost-wrap ${editor.className}`); wrap.append(b.tagName === "LI" ? Object.assign(b.parentElement.cloneNode(false), {}) : ghost);
    if (b.tagName === "LI") wrap.firstChild.append(ghost);
    const pad = b.tagName === "LI" ? parseFloat(getComputedStyle(b.parentElement).paddingLeft) || 0 : 0;   // the list clone's own indent
    wrap.style.width = r.width / f.k + pad + "px"; layer.append(wrap);
    wrap.style.translate = `${f.x(r.left) - pad}px ${f.y(r.top)}px`;
    b.classList.add("ec-dragging"); hide();
    drag = { b, wrap, pad, x0: x, y0: y, gx: f.x(r.left) - pad, gy: f.y(r.top), k: f.k, target: null };
    return [anim(wrap, [{ opacity: 0 }, { opacity: 1 }], { duration: T.handle, easing: OUT })];
  }
  function moveTo(x, y) {
    if (!drag) return;
    drag.wrap.style.translate = `${drag.gx + (x - drag.x0) / drag.k}px ${drag.gy + (y - drag.y0) / drag.k}px`;
    const g = gap(y, drag.b), same = g.before === nextBlock(drag.b) || (!g.before && !nextBlock(drag.b) );
    drag.target = same ? null : g;
    const f = frameOf(line), er = editor.getBoundingClientRect();
    if (!drag.target) { line.dataset.state = "closed"; return; }
    const ly = f.y(g.y) - 1, lx = f.x(er.left);
    if (line.dataset.state !== "open") { line.style.transition = "none"; line.style.translate = `${lx}px ${ly}px`; void line.offsetWidth; line.style.transition = ""; }
    line.style.width = er.width / f.k + "px"; line.style.translate = `${lx}px ${ly}px`; line.dataset.state = "open";
  }
  function end() {
    if (!drag) return [];
    const { b, wrap, target, pad } = drag; drag = null; line.dataset.state = "closed";
    let anims = [];
    if (target) anims = reorder(editor, () => insertBlock(b, target.before, target.after));
    b.classList.remove("ec-dragging");
    const r = b.getBoundingClientRect(), f = frameOf(wrap);
    const g = anim(wrap, [{ translate: wrap.style.translate, opacity: 1 }, { translate: `${f.x(r.left) - pad}px ${f.y(r.top)}px`, opacity: 0 }], { duration: T.drop, easing: EASE });
    later(g, () => wrap.remove());
    if (target) { onMove?.(b, target); announce(`Moved ${textOf(b).slice(0, 40) || "block"}`); }
    return [...anims, g];
  }
  const onMoveP = e => { if (drag) return; show(at(e.clientY)); };
  const onLeave = e => { if (!drag && !el.contains(e.relatedTarget) && !frame.contains(e.relatedTarget)) hide(); };
  let press = null;
  const onGripDown = e => { if (e.button !== 0 || !cur) return; e.preventDefault(); press = { b: cur, x: e.clientX, y: e.clientY }; try { grip.setPointerCapture(e.pointerId); } catch {} };
  const onGripMove = e => { if (!press) return; if (!drag && Math.hypot(e.clientX - press.x, e.clientY - press.y) > threshold) begin(press.b, press.x, press.y); moveTo(e.clientX, e.clientY); };
  const onGripUp = () => { press = null; end(); };
  const onType = e => {
    if ((e.metaKey || e.ctrlKey) && e.shiftKey && (e.key === "ArrowUp" || e.key === "ArrowDown")) {
      const r = currentRange(editor), b = r && blockOf(editor, r.endContainer); if (!b) return;
      e.preventDefault(); const all = blocks(editor), i = all.indexOf(b), j = i + (e.key === "ArrowUp" ? -1 : 1);
      if (j < 0 || j >= all.length) return;
      const at = offsetIn(b, r);
      reorder(editor, () => e.key === "ArrowUp" ? insertBlock(b, all[j], all[j - 1] ?? null) : insertBlock(b, all[j + 1] ?? null, all[j]));
      const [n, o] = pointAt(b, at); setCaret(n, o); announce(`Moved ${e.key === "ArrowUp" ? "up" : "down"}`);
      return;
    }
    if (!e.metaKey && !e.ctrlKey && e.key.length === 1) hide();
  };
  frame.addEventListener("pointermove", onMoveP); frame.addEventListener("pointerleave", onLeave); editor.addEventListener("keydown", onType);
  grip.addEventListener("pointerdown", onGripDown); grip.addEventListener("pointermove", onGripMove); grip.addEventListener("pointerup", onGripUp); grip.addEventListener("lostpointercapture", onGripUp);
  return {
    el, line, show, hide, get block() { return cur; }, begin: (b, x, y) => begin(b, x, y), move: moveTo, end,
    destroy() { frame.removeEventListener("pointermove", onMoveP); frame.removeEventListener("pointerleave", onLeave); editor.removeEventListener("keydown", onType); el.remove(); line.remove(); },
  };
}
const nextBlock = b => { const all = blocks(b.closest("[contenteditable]") ?? b.parentElement); return all[all.indexOf(b) + 1] ?? null; };
/* move block b before `before` (or after `after` at the end); list items join the list they land in, other
   blocks split a list they land inside */
function insertBlock(b, before, after) {
  const oldList = b.tagName === "LI" ? b.parentElement : null;
  if (b.tagName === "LI") {
    if (before?.tagName === "LI") before.before(b);
    else if (after?.tagName === "LI") after.after(b);
    else { const l = oldList.cloneNode(false); l.append(b); before ? (before.tagName === "LI" ? before.parentElement : before).before(l) : after.after(l); }
  } else {
    if (before?.tagName === "LI" && after?.tagName === "LI" && before.parentElement === after.parentElement) {
      const list = before.parentElement, tail = list.cloneNode(false); let n = before;
      while (n) { const nx = n.nextElementSibling; tail.append(n); n = nx; } list.after(b); b.after(tail);
    } else if (before) (before.tagName === "LI" ? before.parentElement : before).before(b);
    else (after.tagName === "LI" ? after.parentElement : after).after(b);
  }
  if (oldList && !oldList.children.length) oldList.remove();
}
/* FLIP every block of the editor around a DOM change */
export function reorder(editor, mutate, { duration = T.drop } = {}) {
  const all = blocks(editor), tops = new Map(all.map(b => [b, b.getBoundingClientRect().top])), k = frameOf(editor).k;
  mutate();
  if (reduced()) return [];
  return blocks(editor).flatMap(b => { const t = tops.get(b); if (t == null) return []; const dy = (t - b.getBoundingClientRect().top) / k;
    return Math.abs(dy) > .5 ? [anim(b, [{ transform: `translateY(${dy}px)` }, { transform: "none" }], { duration, easing: EASE })] : []; });
}

/* ---------- link paste ---------- */
/* Paste a lone URL over selected text and the text becomes that link. Paste it on its own and it goes in as a
   link at once; when unfurl(url) answers within 1.5 s with { title, icon, meta }, the link becomes a chip: its
   width eases from the URL's to the chip's, the URL fades out and the icon and title fade in. One Backspace
   right after turns the chip back into the plain URL. */
export const URL_RE = /^https?:\/\/[^\s<>"]+$/i;
export function linkPaste(editor, { unfurl, layer, onLink } = {}) {
  let lastChip = null;
  function paste(text) {
    text = String(text ?? "").trim(); if (!URL_RE.test(text)) return false;
    const r = currentRange(editor); if (!r) return false;
    if (!r.collapsed && r.toString().trim()) {                    // link the selection
      const a = mark(editor, "a", { href: text }); a?.removeAttribute("class"); onLink?.(a); announce("Link added"); return a;
    }
    const a = h("a", "ec-link"); a.href = text; a.textContent = text;
    r.insertNode(a); const sp = document.createTextNode(" "); a.after(sp); setCaret(sp, 1);
    a.parentElement?.querySelector(":scope > br:last-child")?.remove();
    anim(a, [{ opacity: 0 }, { opacity: 1 }], { duration: T.swap, easing: OUT });      // the pasted text arrives instead of popping
    if (!unfurl) return a;
    const started = performance.now(), res = unfurl(text);
    const apply = meta => { if (!meta || !a.isConnected || performance.now() - started > T.unfurlWait) return; chip(a, meta); };
    res?.then ? res.then(apply, () => {}) : apply(res);
    return a;
  }
  function chip(a, meta) {
    const k = frameOf(a).k, w0 = a.getBoundingClientRect().width / k, q = a.getBoundingClientRect();
    const c = h("a", "ec-chip"); c.href = a.href; c.contentEditable = "false"; c.dataset.url = a.href;
    c.innerHTML = `<span class="ec-chip-in">${meta.icon ? `<span class="ec-chip-icon">${/^</.test(meta.icon) ? meta.icon : `<img src="${esc(meta.icon)}" alt="">`}</span>` : ""}<span class="ec-chip-title">${esc(meta.title)}</span>${meta.meta ? `<span class="ec-chip-meta">${esc(meta.meta)}</span>` : ""}</span>`;
    a.replaceWith(c); lastChip = c;
    const w1 = c.getBoundingClientRect().width / k, anims = [];
    if (!reduced()) {
      const ghost = h("span", "ec-ghost ec-link"); ghost.textContent = a.textContent; (layer ?? c.offsetParent ?? document.body).append(ghost);
      const f = frameOf(ghost), cs = getComputedStyle(c);
      Object.assign(ghost.style, { font: getComputedStyle(c.parentElement).font, whiteSpace: "nowrap", translate: `${f.x(q.left)}px ${f.y(q.top)}px`, lineHeight: q.height / k + "px" });
      anims.push(later(anim(ghost, [{ opacity: 1 }, { opacity: 0 }], { duration: T.chip * .45, easing: OUT }), () => ghost.remove()));
      anims.push(anim(c, [{ width: w0 + "px", backgroundColor: "transparent", boxShadow: "none" }, { width: w1 + "px" }], { duration: T.chip, easing: EASE }));
      anims.push(anim(c.firstChild, [{ opacity: 0, transform: "translateX(-4px)" }, { opacity: 1, transform: "none" }], { duration: T.chip * .7, delay: T.chip * .3, easing: OUT }));
      void cs;
    }
    announce(`Link to ${meta.title}`);
    return { chip: c, anims };
  }
  function revert(c = lastChip) {
    if (!c?.isConnected) return null;
    const a = h("a", "ec-link"); a.href = c.dataset.url; a.textContent = c.dataset.url; c.replaceWith(a); lastChip = null;
    const sp = a.nextSibling; sp?.nodeType === 3 ? setCaret(sp, Math.min(1, sp.length)) : setCaret(a.parentNode, [...a.parentNode.childNodes].indexOf(a) + 1); return a;
  }
  const onPaste = e => { const t = e.clipboardData?.getData("text/plain"); if (t && URL_RE.test(t.trim())) { e.preventDefault(); paste(t); } };
  const onKey = e => { if (e.key === "Backspace" && lastChip?.isConnected) { const r = currentRange(editor); if (r?.collapsed && r.startContainer === lastChip.nextSibling && r.startOffset <= 1) { e.preventDefault(); revert(); return; } } if (e.key.length === 1 || e.key === "Enter") lastChip = null; };
  editor.addEventListener("paste", onPaste); editor.addEventListener("keydown", onKey);
  return { paste, chip, revert, destroy() { editor.removeEventListener("paste", onPaste); editor.removeEventListener("keydown", onKey); } };
}

/* ---------- to-do boxes ---------- */
function todos(editor) {
  const on = e => { const li = e.target.closest?.(".ec-todo > li"); if (!li) return; const r = li.getBoundingClientRect(), x = e.clientX - r.left;
    if (x > 0 && x < 22 * frameOf(li).k) { e.preventDefault(); li.dataset.checked = String(li.dataset.checked !== "true"); } };
  editor.addEventListener("mousedown", on); return { destroy: () => editor.removeEventListener("mousedown", on) };
}

/* ---------- everything at once ---------- */
export function editor(el, o = {}) {
  el.classList.add("ec-editor"); if (!el.isContentEditable) el.contentEditable = "true";
  if (!el.getAttribute("role")) el.setAttribute("role", "textbox"); el.setAttribute("aria-multiline", "true");
  const layer = o.layer ?? el.offsetParent ?? document.body, parts = {};
  const sync = r => { parts.placeholders?.update(); return r; };            // after changes that fire no input event
  if (o.placeholders !== false) parts.placeholders = placeholders(el, o.placeholders ?? {});
  if (o.shortcuts !== false) parts.shortcuts = shortcuts(el, { layer, ...(o.shortcuts ?? {}), onConvert: (t, b) => { sync(); o.shortcuts?.onConvert?.(t, b); } });
  if (o.slash !== false) { const s = o.slash ?? {}; parts.slash = slashMenu(el, { layer, ...s, onRun: (c, ctx) => sync(s.onRun ? s.onRun(c, ctx) : c.run ? c.run(ctx) : ctx.block && turnInto(ctx.block, c.id, { editor: el, layer })) }); }
  if (o.mentions) parts.mentions = mentions(el, { layer, ...o.mentions, onPick: (p, chip) => { sync(); o.mentions.onPick?.(p, chip); } });
  if (o.toolbar) parts.toolbar = toolbar(el, o.toolbar.el ?? o.toolbar, o.toolbar.el ? o.toolbar : {});
  if (o.handles !== false) parts.handles = handles(el, { layer, ...(o.handles ?? {}) });
  if (o.links !== false) parts.links = linkPaste(el, { layer, ...(o.links ?? {}), onLink: a => { sync(); o.links?.onLink?.(a); } });
  parts.todos = todos(el);
  return { ...parts, el, destroy() { Object.values(parts).forEach(p => p?.destroy?.()); } };
}
