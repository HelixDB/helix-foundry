// text-motion.js — text that changes without the jank: rolling numbers, hero word swaps,
// streamed LLM text and scramble/decode. One ES module on the Web Animations API.
// Zero dependencies, any framework (or none).
//
//   import { roll, swap, stream, scramble } from "./text-motion.js";
//   roll(el, 12800)                       only the digits that change roll; tabular figures
//   roll(el, 49.5, { format: { style: "currency", currency: "USD" }, cue: true })
//   swap(el, "machines")                  changed letters slide out of their slots, width follows
//   swap(el, ["humans", "machines", "agents"], { cycles: 3 })   rotates; returns { stop() }
//   const s = stream(el, { follow: scroller, live: region }); s.push(delta); s.end()
//   scramble(el, "A7F3-91KD")             decodes left to right; separators stay put
//
// roll, swap and scramble return their Animation objects; stream returns { push, end, finished,
// animations }. Await a.finished, or pause them and set currentTime to scrub (covers, visual
// tests). duration: 0 changes text in place. Under prefers-reduced-motion nothing moves.

export const EASE = "cubic-bezier(.65,0,.25,1)", OUT = "cubic-bezier(.2,0,0,1)";
const reduced = () => matchMedia("(prefers-reduced-motion: reduce)").matches;
const h = (cls, text) => { const e = document.createElement("span"); if (cls) e.className = cls; if (text != null) e.textContent = text; return e; };
const MASK = "linear-gradient(#0000,#000 .2em,#000 calc(100% - .2em),#0000)";
const STYLE = `.tm-sr{position:absolute;width:1px;height:1px;overflow:hidden;clip-path:inset(50%);white-space:nowrap}
.tm-v{white-space:nowrap}.tm-c{position:relative;display:inline-block;white-space:pre}.tm-g{visibility:hidden}
.tm-w{position:absolute;inset:-.2em -.3em;overflow:hidden;pointer-events:none;-webkit-mask:${MASK};mask:${MASK}}
.tm-l,.tm-s{position:absolute;left:.3em;top:.2em;white-space:pre}.tm-r{display:block;padding-bottom:.4em}
.tm-x{position:absolute;inset:0 -1em;text-align:center}
.tm-caret{position:absolute;left:0;top:0;width:.08em;height:.92em;margin-left:.07em;background:currentColor;border-radius:1px;pointer-events:none}`;
let styled;
function css() { if (!styled) { styled = document.createElement("style"); styled.textContent = STYLE; document.head.append(styled); } }

/* el keeps one visually hidden copy of the final text for assistive tech, and an aria-hidden
   visual copy built from cells; screen readers never see a frame in between */
function mount(el, kind) {
  css();
  if (el._tm?.kind === kind) return el._tm;
  const text = el._tm ? el._tm.text : el.textContent.trim(), sr = h("tm-sr", text), vis = h("tm-v");
  vis.setAttribute("aria-hidden", "true");
  el.textContent = ""; el.append(sr, vis);
  return el._tm = { kind, sr, vis, list: [], text };
}

/* a cell: an invisible ghost glyph gives width and baseline; a masked window above it holds a
   glyph layer (letters) or a 0–9 0–9 strip (digits) that slides */
const row = k => `translateY(${-k * 5}%)`, ty = k => ({ transform: row(k) });
function cell(key, ch, digit) {
  const node = h("tm-c"), g = h("tm-g", ch), w = h("tm-w");
  node.append(g, w);
  if (digit) { const s = h("tm-s"); for (let i = 0; i < 20; i++) s.append(h("tm-r", i % 10)); s.style.transform = row(+ch); w.append(s); }
  else w.append(h("tm-l", ch));
  return { key, ch, to: ch, digit, node, g, w, fresh: true };
}

/* diff cells by key: same key + new char → roll/slide in place; new key → grows in; gone → shrinks out */
function morph(st, items, o, dir, fromRight) {
  const D = o.duration, S = o.stagger, E = o.easing ?? EASE, still = !D || reduced(), anims = [];
  const old = new Map(st.list.map(c => [c.key, c]));
  const list = items.map(({ key, ch }) => {
    const digit = !!o.digits && /\d/.test(ch), c = old.get(key);
    if (c && c.digit === digit) { old.delete(key); c.to = ch; return c; }
    return cell(key, ch, digit);
  });
  const gone = [...old.values()], width = n => n.getBoundingClientRect().width;
  const changed = list.filter(c => !c.fresh && c.to !== c.ch);
  if (!still) [...changed, ...gone].forEach(c => c.w0 = width(c.node));       // read before any write
  for (let i = list.length - 1, at = null; i >= 0; i--) { const c = list[i]; if (c.fresh) st.vis.insertBefore(c.node, at); at = c.node; }
  changed.forEach(c => c.g.textContent = c.to);
  if (still) {
    changed.forEach(c => { if (c.digit) c.w.firstChild.style.transform = row(+c.to); else c.w.replaceChildren(h("tm-l", c.to)); });
    gone.forEach(c => c.node.remove());
  } else {
    const A = (n, kf, delay, fill = "backwards") => { const a = n.animate(kf, { duration: D, delay, easing: E, fill }); anims.push(a); return a; };
    const up = dir < 0 ? -1 : 1, slide = p => ({ transform: `translateY(${p}%)` });
    let k = 0;
    for (const c of fromRight ? [...list].reverse() : list) if (c.fresh || c.to !== c.ch) c.delay = k++ * S;
    for (const c of changed) {
      const w1 = width(c.node);
      if (c.digit) {
        const s = c.w.firstChild; let a = +c.ch, b = +c.to;
        if (up > 0 && b < a) b += 10; if (up < 0 && a < b) a += 10;            // the long way round: 8 → 9 → 0
        A(s, [ty(a), ty(b)], c.delay); s.style.transform = row(+c.to);
      } else {
        const out = c.w.lastChild, inn = h("tm-l", c.to); c.w.append(inn);
        A(out, [slide(0), slide(-140 * up)], c.delay, "both").onfinish = () => out.remove();
        A(inn, [slide(140 * up), slide(0)], c.delay);
      }
      if (Math.abs(w1 - c.w0) > .5) A(c.node, [{ width: c.w0 + "px" }, { width: w1 + "px" }], c.delay);
    }
    for (const c of list.filter(c => c.fresh)) {
      A(c.node, [{ width: "0px" }, { width: width(c.node) + "px" }], c.delay);
      A(c.w, [{ opacity: 0 }, { opacity: 1 }], c.delay);
      if (c.digit) A(c.w.firstChild, up > 0 ? [ty(+c.ch + 6), ty(+c.ch + 10)] : [ty(+c.ch + 4), ty(+c.ch)], c.delay);
      else A(c.w.firstChild, [slide(100 * up), slide(0)], c.delay);
    }
    for (const c of gone) {
      A(c.node, [{ width: c.w0 + "px" }, { width: "0px" }], 0, "forwards").onfinish = () => c.node.remove();
      A(c.w, [{ opacity: 1 }, { opacity: 0 }], 0, "forwards");
      if (c.digit) A(c.w.firstChild, up > 0 ? [ty(+c.ch), ty(+c.ch + 4)] : [ty(+c.ch + 10), ty(+c.ch + 6)], 0, "forwards");
      else A(c.w.firstChild, [slide(0), slide(-100 * up)], 0, "forwards");
    }
  }
  list.forEach(c => { c.ch = c.to; c.fresh = false; });
  st.list = list;
  return anims;
}

/* keys align numbers by place value: integer digits and group separators count leftwards from
   the decimal point, fraction digits rightwards, prefix and suffix (currency, %, units) stay put */
function keyed(text, dec = -1) {
  const ch = [...text], idx = ch.flatMap((c, i) => /\d/.test(c) ? [i] : []);
  const first = idx[0] ?? ch.length, last = idx.at(-1) ?? -1, D = dec < 0 ? last + 1 : dec;
  return ch.map((c, j) => ({ ch: c, key: j < first ? "p" + j : j > last ? "s" + (ch.length - 1 - j) : j < D ? "L" + (D - j) : "R" + (j - D) }));
}
const numeric = t => parseFloat(String(t).replace(/[^\d.-]/g, ""));

export function roll(el, value, o = {}) {
  const st = mount(el, "roll");
  if (!/tabular/.test(getComputedStyle(el).fontVariantNumeric)) el.style.fontVariantNumeric = "tabular-nums";
  const opt = { duration: 600, stagger: 30, ...o, digits: true };
  if (!st.list.length && st.text) { morph(st, keyed(st.text), { ...opt, duration: 0 }, 1, true); st.num = numeric(st.text); }
  let text = String(value), dec = -1;
  if (typeof value === "number") {
    const parts = new Intl.NumberFormat(o.locale, o.format).formatToParts(value);
    text = parts.map(p => p.value).join("");
    let i = 0; for (const p of parts) { if (p.type === "decimal") dec = i; i += [...p.value].length; }
  }
  const num = typeof value === "number" ? value : numeric(text), prev = st.num;
  const dir = o.trend ?? (prev == null || isNaN(prev) || isNaN(num) ? 1 : Math.sign(num - prev) || 1);
  const first = !st.list.length, anims = morph(st, keyed(text, dec), first ? { ...opt, duration: 0 } : opt, dir, true);
  st.sr.textContent = st.text = text; st.num = num;
  if (o.cue && !first && num !== prev && !isNaN(num - prev)) {
    const t = el.dataset.trend = num > prev ? "up" : "down", cs = getComputedStyle(el);
    const c = cs.getPropertyValue("--tm-" + t).trim() || (t === "up" ? "#1a7f37" : "#c62f2f");
    anims.push(st.vis.animate([{ color: c }, { color: c, offset: .35 }, { color: cs.color }], { duration: 1600, easing: OUT }));
  }
  return anims;
}

export function swap(el, word, o = {}) {
  if (Array.isArray(word)) return rotate(el, word, o);
  const st = mount(el, "swap"), opt = { duration: 560, stagger: 28, ...o };
  if (!st.list.length && st.text) morph(st, [...st.text].map((ch, key) => ({ key, ch })), { ...opt, duration: 0 }, 1);
  const anims = morph(st, [...word].map((ch, key) => ({ key, ch })), st.list.length ? opt : { ...opt, duration: 0 }, 1);
  st.sr.textContent = st.text = word;
  return anims;
}

/* rotation: holds each word, skips turns while the tab is hidden, and after `cycles` full turns
   rests on the first word (moving content that runs past 5 s needs an end or a pause) */
function rotate(el, words, o) {
  let i = Math.max(0, words.indexOf(el._tm?.text ?? el.textContent.trim())), t, stopped, n = 0;
  swap(el, words[i], { ...o, duration: 0 });
  const D = o.duration ?? 560, S = o.stagger ?? 28, hold = o.hold ?? 2200, max = (o.cycles ?? Infinity) * words.length;
  const step = () => {
    if (stopped) return;
    if (!document.hidden) { i = (i + 1) % words.length; swap(el, words[i], o); if (++n >= max && !i) return; }
    t = setTimeout(step, D + S * words[i].length + hold);
  };
  t = setTimeout(step, hold);
  return { stop() { stopped = true; clearTimeout(t); }, get word() { return words[i]; } };
}

/* streaming: tokens are buffered into whole words (a half word at a line end would jump to the
   next line when it grows), words are released at a steady pace that speeds up when behind, each
   fades in from a soft blur, the caret sits out of the flow at the last word's end and glides along
   its line, and the scroller follows the end until the user scrolls away from it */
export function stream(el, source, o) {
  if (source && !o && typeof source === "object" && !(source[Symbol.iterator] || source[Symbol.asyncIterator] || source.getReader)) [o, source] = [source, null];
  o ||= {}; css();
  const D = o.duration ?? 360, pace = o.pace ?? 40, blur = o.blur ?? ".2em", still = reduced();
  const animations = [], spans = [], q = [];
  let buf = "", said = "", timer = 0, ended = false, closed = false, done;
  const finished = new Promise(r => done = r);
  const caret = o.caret === false ? null : h("tm-caret");
  const end_ = n => { const b = el.getBoundingClientRect(), r = [...n.getClientRects()].at(-1);
    return [r.right - b.left - el.clientLeft, r.top - b.top - el.clientTop + (r.height - caret.offsetHeight) / 2]; };
  const put = ([x, y]) => (caret.style.transform = `translate(${x}px,${y}px)`, [x, y]);
  let at;
  if (caret) {
    caret.setAttribute("aria-hidden", "true");
    if (getComputedStyle(el).position === "static") el.style.position = "relative";
    const probe = h(null, "\u200b"); el.append(probe, caret); at = put(end_(probe)); probe.remove();
  }
  el.setAttribute("aria-busy", "true");

  const sc = o.follow === true ? document.scrollingElement : o.follow || null, root = sc === document.scrollingElement ? window : sc;
  let pinned = true, ours = -1, raf = 0;
  const gap = () => sc.scrollHeight - sc.clientHeight - sc.scrollTop;
  const onScroll = () => { if (Math.abs(sc.scrollTop - ours) > 2) pinned = gap() < 24; };   // only the user moves it elsewhere
  sc && root.addEventListener("scroll", onScroll, { passive: true });
  const follow = () => {
    if (!sc || raf || !pinned) return;
    let t0 = performance.now();
    const f = now => {
      raf = 0; const g = gap();
      if (!pinned || g < 1) return;
      sc.scrollTo({ top: ours = sc.scrollTop + (still ? g : Math.max(1, g * (1 - Math.exp((t0 - now) / 90)))), behavior: "instant" });
      ours = sc.scrollTop; t0 = now; raf = requestAnimationFrame(f);
    };
    raf = requestAnimationFrame(f);
  };

  const reveal = piece => {
    const [, word, ws] = piece.match(/^(\S*)(\s*)$/), s = h(null, word);
    if (word) { el.insertBefore(s, caret); spans.push(s); }
    if (ws) el.insertBefore(document.createTextNode(ws), caret);
    if (word && !still) animations.push(s.animate([{ opacity: 0, filter: `blur(${blur})` }, { opacity: 1, filter: "blur(0)" }], { duration: D, easing: OUT }));
    if (word && caret) {
      const from = caret.style.transform, to = put(end_(s)), line = Math.abs(to[1] - at[1]) < 2; at = to;
      if (!still) animations.push(line
        ? caret.animate([{ transform: from }, { transform: caret.style.transform }], { duration: Math.min(D, 220), easing: OUT })
        : caret.animate([{ opacity: 0 }, { opacity: 1 }], { duration: 160, easing: OUT }));
    }
    if (o.live) { said += piece; if (/[.!?…]["'”)\]]?\s*$/.test(piece)) { o.live.textContent = said.trim(); said = ""; } }
    follow();
  };
  const finish = () => {
    if (closed) return; closed = true;
    el.removeAttribute("aria-busy");
    if (o.live && said.trim()) o.live.textContent = said.trim();
    if (caret && !still) animations.push(caret.animate([{ opacity: 1 }, { opacity: 0 }], { duration: 200, delay: D, fill: "forwards" }));
    sc && root.removeEventListener("scroll", onScroll);
    Promise.allSettled(animations.map(a => a.finished)).then(() => { caret?.remove(); spans.forEach(s => s.isConnected && s.replaceWith(s.textContent)); el.normalize(); done(); });
  };
  const pump = () => {
    timer = 0;
    if (q.length) { reveal(q.shift()); timer = setTimeout(pump, pace * Math.max(.15, 1 - q.length / 20)); }
    else if (ended) finish();
  };
  const flush = () => {                                   // hidden tabs throttle timers to 1 s: reveal at once
    if (!pace || document.hidden) { clearTimeout(timer); timer = 0; while (q.length) reveal(q.shift()); if (ended) finish(); }
    else if (!timer) pump();
  };
  const push = text => {
    if (ended) return;
    buf += text;
    const m = buf.match(/^[\s\S]*\s/);
    if (m) { q.push(...m[0].match(/\S+\s*|\s+/g)); buf = buf.slice(m[0].length); }
    if (buf.length > 24) { q.push(buf); buf = ""; }                                     // CJK, long URLs
    flush();
  };
  const end = () => { if (ended) return; ended = true; if (buf) q.push(buf); buf = ""; flush(); };

  if (source != null) (async () => {
    if (typeof source === "string") source = [source];
    if (source.getReader) {
      const r = source.getReader(), dec = new TextDecoder();
      for (;;) { const { value, done } = await r.read(); if (done) break; push(typeof value === "string" ? value : dec.decode(value, { stream: true })); }
    } else for await (const t of source) push(t);
    end();
  })();
  return { push, end, finished, animations, get pinned() { return pinned; } };
}

/* scramble: each character cycles through random glyphs of its own kind (digits through digits,
   letters through letters, seeded by time, so it is scrubbable), then resolves left to right; each
   cell eases from the old character's width to the new one, and separators never scramble */
export function scramble(el, text, o = {}) {
  const st = mount(el, "scramble"), set = o.chars ?? "ABCDEFGHJKLNPRSTUVXYZ0123456789", keep = o.keep ?? /[\s\-_.:/·,#]/;
  const tick = o.tick ?? 50, S = o.stagger ?? 40, lead = o.lead ?? 300, spread = o.spread ?? 16, seed = o.seed ?? 7;
  const prev = [...(st.text ?? "")], was = st.pending, chars = [...text], token = st.token = {}, still = o.duration === 0 || reduced();
  st.pending = !!o.pending; st.text = text; st.sr.textContent = o.pending ? "" : text;
  o.pending ? el.setAttribute("aria-busy", "true") : el.removeAttribute("aria-busy");
  st.vis.replaceChildren(); st.list = [];
  const cells = chars.map(ch => { const n = h("tm-c"), g = h("tm-g", ch), x = h("tm-x", ch); n.append(g, x); st.vis.append(n); return { n, g, x }; });
  if (still) return [];
  const digits = [...set].filter(c => /\d/.test(c)), upper = [...set].filter(c => /\p{L}/u.test(c)).map(c => c.toUpperCase());
  const pools = [digits, upper, upper.map(c => c.toLowerCase()), [...set]].map(p => p.length ? p : [...set]);
  const pool = ch => pools[/\d/.test(ch) ? 0 : ch !== ch.toLowerCase() ? 1 : ch !== ch.toUpperCase() ? 2 : 3];
  const pick = (i, f, p) => { let x = Math.imul((i + 1) * 374761393 + f * 668265263 + seed | 0, 1274126177); x ^= x >>> 15; return p[(x >>> 0) % p.length]; };
  let w0 = null, w1;
  if (prev.length && !was) {
    const width = c => c.n.getBoundingClientRect().width;
    cells.forEach((c, i) => c.g.textContent = prev[i] ?? ""); w0 = cells.map(width);
    cells.forEach((c, i) => c.g.textContent = chars[i]); w1 = cells.map(width);
  }
  const total = lead + S * Math.max(0, chars.length - 1) + tick;
  const render = t => cells.forEach(({ n, x }, i) => {
    const ch = chars[i], start = was ? 0 : i * spread, end = o.pending ? Infinity : lead + i * S;
    let v = ch, dim = false;
    if (!keep.test(ch) && t < end) { if (t < start) v = prev[i] ?? ""; else { v = pick(i, Math.floor(t / tick), pool(ch)); dim = true; } }
    if (x.textContent !== v) x.textContent = v;
    x.style.opacity = dim ? o.dim ?? .45 : "";
    if (w0 && Math.abs(w0[i] - w1[i]) > .5) { const k = Math.min(1, Math.max(0, (t - start) / 240)); n.style.width = k < 1 ? w0[i] + (w1[i] - w0[i]) * k * k * (3 - 2 * k) + "px" : ""; }
  });
  const driver = st.vis.animate([], { duration: o.pending ? 1000 : total, iterations: o.pending ? Infinity : 1 });
  const loop = () => {
    if (st.token !== token || driver.playState === "idle") return;
    render(driver.currentTime ?? 0);
    if (driver.playState !== "finished") requestAnimationFrame(loop);
  };
  render(0); requestAnimationFrame(loop);
  return [driver];
}
