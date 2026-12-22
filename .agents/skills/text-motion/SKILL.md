---
name: text-motion
description: Make text that changes feel crafted instead of janky — odometer number counters where only the changed digits roll, with tabular figures so the width never jitters; price and stat changes with a direction cue and no layout shift; hero word swaps whose letters slide out of their slots while the width follows; streaming LLM replies revealed word by word with a soft blur, a caret that never jumps, no backwards reflow and a scroll-follow that lets go when the user scrolls up; scramble/decode effects for IDs, codes and loading states. Ships a zero-dependency runtime (roll, swap, stream, scramble) and a checker for the classic janks. Use when building or reviewing a counter, timer, price, stat, ticker, rotating headline, AI chat or streaming output, a "Saving… / Saved" label or an ID reveal, and when numbers "jump" or "jitter", text "flickers" or "snaps", streaming "jumps around", or the user asks for odometer, slot-machine, typewriter or decode effects.
---

# Text motion

Text is the part of an interface that changes most, and it is usually changed by replacing it. A counter goes from 999 to 1,000 and the whole row shifts left by a digit. A price updates every second and its width wobbles, because a 1 is narrower than an 8. A hero headline swaps its last word in one frame. A streamed AI reply shows half a word at the end of a line, then the word grows and jumps to the next line; the markdown is parsed again on every token; the page scrolls you back to the bottom while you are trying to read. A screen reader announces "1,2… 1,28… 1,280". No single one looks broken. Together they make a product feel cheap.

This skill makes changing text behave like a well-made instrument: **move only what changed, reserve the space before anything moves, and tell assistive tech the result once.**

## The four motions

| Text that changes | Motion | Function |
| --- | --- | --- |
| Counters, timers, prices, stats, scores | The digits that changed roll in their slot, odometer-style, in the direction of the change. New digits grow in; dropped digits shrink out. | `roll(el, value, opts)` |
| One word in a headline or label | The letters that changed slide up out of their slots while the new ones slide in; each slot's width animates, so the rest of the line glides. | `swap(el, words, opts)` |
| Streaming LLM output | Whole words fade in from a soft blur at a steady pace; the caret glides along the line; the scroller follows the end until the user scrolls away. | `stream(el, source, opts)` |
| IDs, codes, keys, loading values | Each character cycles through random glyphs of its own kind, then resolves left to right; separators never scramble. | `scramble(el, text, opts)` |

Sliding indicators in tabs, toggles and accordions are not text motion and are out of scope here.

### Timings and easings

These are the runtime's defaults. Use them as given; change them only for display sizes (below).

| Motion | Duration | Stagger | Easing | Detail |
| --- | --- | --- | --- | --- |
| `roll` digits | 600 ms | 30 ms per changed digit, right to left | `cubic-bezier(.65,0,.25,1)` | Up = new digits come from below. 8 → 0 going up passes 9. |
| `roll` new / dropped digit | 600 ms | in the same sequence | same | Width 0 ↔ digit width, opacity, a 4-digit spin |
| `roll` direction cue (`cue: true`) | 1600 ms | — | `cubic-bezier(.2,0,0,1)` | Color holds for the first 35%, then returns to the text color |
| `swap` letters | 560 ms | 28 ms per changed letter, left to right | `cubic-bezier(.65,0,.25,1)` | Old letter exits to −140%, new enters from +140%; same letter at the same index stays still |
| `swap` rotation | hold 2200 ms | — | — | Skips turns while the tab is hidden; `cycles` ends on the first word |
| `stream` word | 360 ms | released every 40 ms, down to 6 ms when 17+ words are queued | `cubic-bezier(.2,0,0,1)` | opacity 0 → 1 and `blur(.2em)` → 0 |
| `stream` caret | 220 ms along a line; 160 ms fade on a new line; 200 ms fade-out after the last word | — | `cubic-bezier(.2,0,0,1)` | Out of the flow, so it never wraps on its own |
| `stream` scroll-follow | exponential approach, τ ≈ 90 ms | — | — | Lets go when the user scrolls more than 24 px from the end; takes hold again within 24 px |
| `scramble` | 300 ms lead, then 40 ms per character | characters start 16 ms apart | — | New glyph every 50 ms at 45% opacity; cell width eases over 240 ms |

- **Display sizes** (type above ~120 px, hero numbers, cover videos): the glyphs travel further, so slow down by about a third: `roll` 800 ms with a 70 ms stagger, `swap` 640 ms with a 70 ms stagger.
- **Never bounce.** No spring overshoot on text: a digit that overshoots reads as a different digit for a frame.
- **Never tween a value through every number** ("count-up" from 0 to 1,280 over 1.2 s). It shows dozens of values nobody reads, jitters the width and floods live regions. Roll from the old value to the new one once.

## The style

- **Tabular figures wherever a number updates.** `font-variant-numeric: tabular-nums` (Tailwind `tabular-nums`). `roll` sets it if the element lacks it. If the font has no `tnum` feature (measure "1" and "8": the widths differ), choose a font that does, or the width will jitter whatever the animation does.
- **Only what changed moves.** A digit or letter that stays the same at its place stays perfectly still. That stillness is what makes the change legible.
- **Align numbers by place value**, not by string index: units under units, cents under cents. The currency sign, minus and suffix stay in their own slots. `roll` keys digits from the decimal point, so $9.99 → $10.00 rolls three digits, grows one, and leaves the $ and the point alone.
- **Direction is information.** Going up, digits roll upward; going down, downward. For prices and stats, add `cue: true` (a brief green or red) **and** a text cue that doesn't rely on color: a sign, an arrow glyph in a slot reserved at all times, or "up 2.4%" in the accessible text.
- **Reserve the space, then move.** Width may change only when the content really changes width (a new digit, a longer word), and then it animates. Nothing that is still settling may push its neighbours twice. For two-state labels ("Save" / "Saving…"), either animate the swap or stack both labels in one grid cell so the wider one sets the width.
- **Stream in words, never in tokens.** A half word at the end of a line jumps to the next line when it grows: that is the backwards reflow. Buffer to the next whitespace (the runtime does).
- **Never re-render a streaming message.** Append new words to the DOM; leave earlier ones alone. Markdown is rendered per finished block (a paragraph, a list, a code fence) and never again; only the live tail streams as text. Streamdown does this for React.
- **Left-align streaming text.** Centered or justified text moves every earlier word on the line when a new word arrives. If it must sit centered, reserve the final box first (the cover video measures the finished sentence and fixes the block's width and height before the first word).
- **No `text-wrap: balance` or `pretty` while streaming.** They re-break earlier lines as words arrive. Apply them when the stream ends.
- **The caret is steady while text flows.** Blinking only makes sense while waiting. It sits at the end of the last revealed word, not after a pending space.
- **Scroll-follow is a convenience, not a leash.** It never fights the user: one scroll up releases it, and it takes hold again only when they return to the end.
- **Scramble keeps the shape.** Separators (`-`, `:`, `.`, spaces) stay fixed; digits cycle through digits and letters through letters, so the code's silhouette reads at once. Use it for things that are decoded or generated (IDs, keys, invite codes, short loading values), not for prose or prices.
- **Motion budget.** One moving value per view at a time where possible. A table of 200 live prices does not roll: it gets tabular figures and a 1 s background tint on the changed cell.

## Screen readers

The runtime keeps one visually hidden copy of the final text inside each element it animates and marks the visual copy `aria-hidden="true"`, so assistive tech reads the value, never a frame.

- **Never announce each frame or tick.** `aria-live` goes on values the user is waiting for: a cart total after an edit, a result count after filtering, "Saved". Put it on the element itself; `roll` and `swap` update the hidden text once per change.
- **Always `polite`**, never `assertive`, for anything that animates. Assertive is for errors the user must hear now.
- **Timers, clocks, tickers, progress percentages and live prices are not live regions.** Give the ticking element `role="timer"` (not announced by default) or `aria-hidden="true"`, and announce milestones ("2 minutes left", "Upload complete") in a separate polite region.
- **Streaming:** the message element gets `aria-busy="true"` while it streams (the runtime sets and clears it) and no `aria-live`. Pass a visually hidden polite region as `live`: it receives whole sentences as they finish, never tokens.
- **Rotating headlines:** mark the animated line `aria-hidden="true"` and put one static sentence in a visually hidden element: "Design for humans, machines and agents." The rotating word is decoration; the sentence is the content.
- **Scramble:** the hidden text is the final value. While `pending`, the element is `aria-busy="true"` with no hidden text, and the surrounding UI says "Loading" once.
- **`aria-hidden` list:** digit and letter cells (runtime), the caret (runtime), rotating headline lines, decorative trend arrows that have a text equivalent, and ticking displays that have a milestone region.
- **Direction in words.** A green flash is invisible to a screen reader: the accessible text says "up" or "down" when the direction matters.

## Reduced motion

Under `prefers-reduced-motion: reduce` every runtime function changes the text in place: `roll` and `swap` swap instantly, `stream` adds words without blur or caret glide, `scramble` shows the final text, and scroll-follow jumps rather than glides. A rotation keeps changing words but never moves; give it `cycles` so it ends. The `cue` color still shows, because color is not motion.

CSS `@media (prefers-reduced-motion: reduce)` does not stop `el.animate()` or `setInterval` effects. Any text effect written by hand needs its own `matchMedia("(prefers-reduced-motion: reduce)")` check.

## Workflow

### 1. Find the janks

```bash
node <this-skill>/scripts/check-text-motion.mjs src
```

It lists numbers that update without tabular figures, text replaced inside `setInterval`, per-frame count-ups, streaming code that re-renders the whole message, label swaps and `width: auto` transitions that snap, live regions that announce every tick, and animation with no reduced-motion path. `✗` is almost certainly a problem; `?` needs a look in context. Read each finding before changing anything.

### 2. Pick a motion per element

For each finding, and for each element the user asked about, decide from the table above: roll, swap, stream, scramble, or only tabular figures. Most numbers need just tabular figures. Animate the one value the user is watching change, not every number on the screen.

### 3. Bring the runtime in

Copy `scripts/text-motion.js` into the project (e.g. `src/lib/text-motion.js`) so the app doesn't depend on this skill being installed. It is one ES module with no dependencies (about 18 KB of commented source, 7 KB gzipped), and works with any framework. If the project already animates with a library (Motion, GSAP), you may implement the same behaviour there instead, but keep the timings, easings and screen-reader rules from this file.

```js
import { roll, swap, stream, scramble } from "./lib/text-motion.js";

roll(totalEl, 12800);
roll(priceEl, 49.5, { format: { style: "currency", currency: "USD" }, cue: true });
const rotation = swap(heroWordEl, ["humans", "machines", "agents"], { cycles: 3 });

const s = stream(replyEl, { follow: scrollerEl, live: srLiveEl });
for await (const delta of response) s.push(delta);
s.end();

scramble(inviteEl, "", { pending: true });     // while it loads
scramble(inviteEl, "A7F3-91KD");                // decode when it arrives
```

`stream` also takes the source directly: an array, an async iterable, or a `ReadableStream` of strings or bytes (`stream(el, res.body, opts)`).

### 4. Wire it in React (and other frameworks)

The runtime owns the element's children. Give the framework an empty element and a ref, and call the runtime from an effect.

```jsx
function Price({ value }) {
  const ref = useRef(null);
  useLayoutEffect(() => {
    roll(ref.current, value, { format: { style: "currency", currency: "USD" }, cue: true });
  }, [value]);
  return <span ref={ref} className="tabular-nums" aria-live="polite" />;
}

function HeroWord() {
  const ref = useRef(null);
  useEffect(() => swap(ref.current, ["humans", "machines", "agents"], { cycles: 3 }).stop, []);
  return <span ref={ref} aria-hidden="true">humans</span>;
}

function Reply({ source, onDone }) {
  const ref = useRef(null), live = useRef(null);
  useEffect(() => {
    ref.current.textContent = "";                       // StrictMode runs effects twice in development
    const s = stream(ref.current, source, { follow: ref.current.closest("[data-scroller]"), live: live.current });
    s.finished.then(onDone);                            // then render the finished markdown once
    return () => s.end();
  }, [source]);
  return <><div ref={ref} style={{ whiteSpace: "pre-wrap" }} /><div ref={live} className="sr-only" aria-live="polite" /></>;
}
```

- **No children for runtime-owned elements.** If React renders text inside them, the next render fights the runtime. For server-rendered numbers, render the first value once with `dangerouslySetInnerHTML={{ __html: initial }}` where `initial` comes from `useState` and never changes; `roll` reads it on its first call and animates from there.
- **The first call doesn't animate.** `roll` and `swap` render the initial value in place; only later changes move. To count in on view, call `roll(el, 0, { duration: 0 })` first, then the real value from an `IntersectionObserver`.
- **Streaming with `useChat` and similar hooks:** the hook re-renders the message on every token. Either render through a block-memoizing renderer (Streamdown), or keep the streaming message out of React state: push each delta to `stream()` through a ref, and hand the finished text to state in `s.finished`.
- **Vue / Svelte:** the same pattern. Use a template ref and `onMounted` / `watch`, or `bind:this` with `$effect`; no children inside the element.

### 5. Verify

- **Scrub it.** Every runtime call returns its `Animation` objects (`stream` exposes `s.animations`). Pause them and step `currentTime` to inspect frames: `anims.forEach(a => { a.pause(); a.currentTime = 300; })`. Check 0%, 25%, 50%, 75% and 100% of the move. Only changed glyphs move; nothing beside the value moves unless its width really changed.
- **Width stability:** set four values with `duration: 0` (1111, 8888, 4040, 7171) and read `getBoundingClientRect().width`. The widths must be identical.
- **Streaming:** push tokens split mid-word ("Hel", "lo wor", "ld") and confirm no half word ever appears. Record each word's position when it appears and again at the end: none may move. Scroll up mid-stream: the view must stay put. Scroll back to the end: following resumes.
- **Reduced motion:** emulate it (DevTools → Rendering) and confirm nothing moves and every final value is correct.
- **Screen reader:** with VoiceOver or NVDA, one change is announced once, with its final value; a stream is announced by sentence or at the end, never per token; timers stay quiet.
- **Run the checker again** and report what is fixed and what is left as `?` on purpose.

State what you could not check (for example a real screen reader, or Safari), rather than implying it was.

## Edge cases

- **Changing decimals** (9.9 → 10.25) change the number's shape. Fix the fraction digits with `minimumFractionDigits` / `maximumFractionDigits` so prices keep one silhouette.
- **Compact notation** (1.2K → 12K → 1.2M): the suffix is its own slot and slides when it changes; the digits roll. Fine for stats; for money, show full digits.
- **Negative values:** the minus sign is a prefix slot and grows in or out like a digit.
- **Non-Latin digits** (Arabic-Indic, Devanagari) slide as glyphs instead of rolling on a 0–9 strip. The alignment, width and accessibility rules still hold.
- **Timers:** pass strings (`roll(el, "12:04")`); digits are keyed from the right, so 9:59 → 10:00 rolls correctly. Compute the time from `Date.now()`, never by counting ticks.
- **Many updates per second** (a stopwatch's hundredths): don't roll the fast digits. Roll seconds and minutes; show hundredths as plain tabular text, or drop them.
- **Kerning in word swaps:** each letter sits in its own slot, so kerning pairs (Te, AV, To) lose their adjustment. At display sizes, check the words you rotate; if a pair opens up visibly, choose a different word or add a slight negative `margin` on that slot.
- **Swaps in wrapping text:** the swapped element is `nowrap`. Keep the rotating word at the end of a line, or make sure the line fits its longest word at every breakpoint, or the whole paragraph re-wraps on each turn.
- **CJK and long tokens:** with no spaces, the stream flushes the buffer every 24 characters, and line breaking works per character anyway. Very long URLs flush the same way.
- **Code blocks in a stream:** give the fence its own `stream(codeEl, { blur: "0px" })` (blurred code looks broken) inside a `white-space: pre` block, and highlight it once the fence closes.
- **Hidden tabs:** rotations skip turns while `document.hidden`; streams keep appending (they are real data).
- **Old browsers:** the runtime needs the Web Animations API, CSS masks and `Array.prototype.at` (Chrome 92+, Safari 15.4+, Firefox 90+). Below that, set the text directly.

## Runtime reference

```
roll(el, value, opts) → Animation[]
  value      number (formatted with Intl.NumberFormat) or string ("12:04", "v2.4")
  format     Intl.NumberFormat options      locale   BCP 47 tag
  duration   600   stagger 30   easing "cubic-bezier(.65,0,.25,1)"
  trend      1 | -1 to force the roll direction (default: sign of the change)
  cue        true: brief --tm-up / --tm-down color and data-trend="up|down" on el

swap(el, word, opts) → Animation[]
swap(el, words[], opts) → { stop(), word }
  duration   560   stagger 28   easing   hold 2200 (rotation)   cycles Infinity

stream(el, source?, opts) → { push(text), end(), finished, animations, pinned }
  source     array, async iterable or ReadableStream (strings or bytes); or push() yourself
  duration   360   pace 40 (ms between words; 0 = reveal on push)   blur ".2em"
  caret      true  follow  scroll container, or true for the page   live  polite region for sentences

scramble(el, text, opts) → Animation[]
  pending    true: scramble until the next call     chars "ABCDEFGHJKLNPRSTUVXYZ0123456789"
  tick 50    lead 300    stagger 40    spread 16    dim .45    seed 7    keep /[\s\-_.:/·,#]/

duration: 0 on any call changes the text in place.
CSS hooks: --tm-up, --tm-down (cue colors); .tm-caret (the caret).
```

## Checker reference

```
node scripts/check-text-motion.mjs [dirs…] [options]
  --only <rules>   comma separated: tabular-nums, interval-text, stream-rerender,
                   width-snap, live-ticker, reduced-motion
  --json           machine-readable output
  --check          exit 1 when there are ✗ findings (CI, pre-commit)
```

It reads JS/TS, JSX/TSX, Vue, Svelte, Astro, HTML and CSS/SCSS/Less, and skips `node_modules`, build folders, dot-folders, tests, stories and minified bundles. It knows `tabular-nums` set globally (on `html`, `body` or `:root`) or through a class, Tailwind's `tabular-nums` and `font-mono`, and reduced-motion handling through CSS, `matchMedia` or Motion's `useReducedMotion`. Numbers are reported only in files that update something (state, intervals, animation frames, subscriptions). It is a regex heuristic, not a parser: it misses text built far from where it renders and sometimes flags a value that never changes. Confirm each finding in context.
