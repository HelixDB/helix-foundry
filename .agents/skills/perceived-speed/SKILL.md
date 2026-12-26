---
name: perceived-speed
description: Make a product feel fast without making the server faster — skeletons that are exactly the final layout's shape, carry one soft synchronized sheen and hand off to their content line by line (each bar resolving into its line from a slight blur, the avatar first) with zero layout shift; a thin-arc spinner that never flashes (wait 300 ms, then fade and scale in and stay at least 500 ms); optimistic likes, sends, toggles and renames that show at once with a pop and a rolling digit, and deflate and roll back gently on error; progress that springs forward with a glowing leading edge, never goes backwards, fakes progress honestly and collapses when done; prefetch on hover or intent; images that come into focus like a lens out of a colored, blurred placeholder in a box reserved by width/height or aspect-ratio; route changes that keep the old page until the new one is ready instead of a blank screen or a full-page spinner; streamed sections; and concrete rules for what to show at 0.1 s, 1 s and 10 s (Nielsen's limits). Ships a zero-dependency runtime (handoff, delayedSpinner, spinner, optimistic, pop, deflate, tally, swapWhenReady, revealImage, progress) with its CSS and a checker that finds images without dimensions, instant spinners, skeletons shaped unlike their content, loading states that blank the page, async buttons with no pending state, missing font-display and late banners, and measures real CLS and LCP of a URL in headless Chrome. Use when building or reviewing loading states, skeletons, spinners, suspense fallbacks, loading.tsx, data fetching, mutations, forms, likes, chat sends, uploads, progress bars, image components, route transitions or streaming, and when the user says the app "feels slow", "janky", "flashes", "jumps", "flickers", "shifts", "blinks white", "shows a spinner for a split second", mentions CLS, LCP, Core Web Vitals, layout shift, perceived performance, optimistic UI, skeleton screens, blur-up or prefetching.
---

# Perceived speed

Most products are slower in feel than in fact. A request that takes 180 ms flashes a spinner for eleven frames. A list loads behind a skeleton of three grey bars, then arrives as ten cards of a different shape and pushes the footer off the screen. The hero image has no height, so the headline you started reading drops 400 px when it lands. A like waits for the server before the heart fills, so the tap feels ignored. Every navigation wipes the page to white, shows a centred spinner, and paints the new page in pieces. A banner slides in at the top two seconds later and the button you were reaching for moves. An upload bar goes 60%, 58%, 90%, sits at 99% for a minute, and resets for the next phase. None of it is slow. All of it feels slow.

This skill makes waiting feel short: **answer every action at once, keep what's on screen until its replacement is ready, reserve the space for everything that's coming, and never show a loading state for less time than it takes to see it.**

## The three limits

Jakob Nielsen's response-time limits (0.1 s, 1 s, 10 s) as rules. Classify every wait in the product by its usual duration on a slow connection, then show exactly this:

| The wait | What it feels like | What to show |
| --- | --- | --- |
| **Under 100 ms** | Instant: the UI did it | The result, with no indicator and no loading state at all. Every press, toggle and keystroke answers within this, even when the work behind it takes longer. Optimistic changes live here. |
| **100 ms – 1 s** | A delay, but the flow holds | Keep the current content on screen. Mark the control or region pending at once (`aria-busy`, repeat clicks ignored, no layout change). **No spinner in a region or page before 300 ms.** A route change keeps the old page and dims it only after 300 ms. |
| **1 – 10 s** | Attention starts to drift | First loads: a skeleton in the exact final layout. Refreshes and actions: a spinner in the place that is loading, shown after 300 ms and kept at least 500 ms. Known amounts of work: a progress line. |
| **Over 10 s** | The user leaves | Real, determinate progress with what is happening ("Processing 3 of 12 videos") and time left in words; the rest of the UI stays usable; a cancel; the work continues if they navigate away, and tells them when it's done. |

If you can't tell how long something takes, measure it with `--url --throttle` (below) or DevTools' Slow 4G, not on office Wi-Fi.

## The patterns

| Situation | Pattern | Runtime |
| --- | --- | --- |
| A change the server almost always accepts: like, follow, star, send a message, rename, reorder, toggle a setting, mark as read | Show it now with a pop, commit in the background, deflate and roll back gently if it fails | `optimistic(apply, commit, rollback)`, `pop(el)`, `tally(el, n)` |
| Waiting for a result after an action (save, search, filter, refresh) | Keep the old content; a thin-arc spinner only past 300 ms, then at least 500 ms | `delayedSpinner(work, el)`, `spinner()` |
| First load of content whose layout is known | Skeleton in the exact shape, with one soft sheen; each bar resolves into its line | `.ps-bone`, `handoff(skeleton, content)` |
| A route or view change | Keep the old page until the new one is ready; dim after 300 ms | `swapWhenReady(oldEl, next)` |
| Images | Box reserved by width/height or aspect-ratio; comes into focus out of a colored, blurred placeholder | `revealImage(img)` |
| Uploads, exports, imports, multi-step jobs | A line that springs forward and never back, glowing at its edge | `progress(fillEl)` |
| A server-rendered page with slow parts | Shell first, sections streamed into reserved slots | Framework streaming (below) |
| The next likely page | Prefetch on hover, focus or pointerdown | Speculation rules or the snippet below |

Out of scope here: buttons' own loading state (how a pending button looks, its in-button spinner and its timing belong to the button's states), surfaces that open from their origin, and rows that animate in, out and around a list (including the "3 new posts" pill). This skill decides *when* a region, panel or page shows that it is loading and makes sure *nothing moves*; for buttons it only requires that an async action is visibly pending at all.

### Timings

The runtime's defaults (`T` in `perceived-speed.js`) and the CSS it ships. Use them as given. At display sizes (hero UI above ~120 px, cover videos) slow every duration by about a third; the delays, minimums and stagger caps stay.

| What | Value | Easing | Why |
| --- | --- | --- | --- |
| Skeleton sheen | one soft sweep every 1.6 s, shared by every bar (`background-attachment: fixed`), a band only ~30% lighter than the bone; it freezes the moment content lands | `cubic-bezier(.4,0,.6,1)` | Alive, never busy. No bright band, no per-bar sparkle |
| Skeleton → content | each line: opacity 0 → 1, `blur(4px)` → 0, 3 px settle, 420 ms; its bar fades out with the same blur over 280 ms | `cubic-bezier(.2,0,0,1)` | Each bar becomes its line in place, so the eye reads one thing changing, not two layers |
| Handoff stagger | 40 ms per line, top to bottom, capped at 240 ms; media (avatar, icons) one step ahead of their line | — | The avatar leads; a long card never takes longer than a quarter second to resolve |
| Spinner delay | 300 ms | — | Below this, a spinner is a flash, not information |
| Spinner minimum | 500 ms once shown | — | Shorter reads as flicker; the result waits for it |
| Spinner enter | opacity 0 → 1 and scale 0.9 → 1 over 200 ms | `cubic-bezier(.2,0,0,1)` | Arrives; it never pops |
| Spinner motion | arc turns once per 1.8 s (linear); its length breathes 6% → 44% → 6% of the circle every 1.4 s | `cubic-bezier(.45,0,.55,1)` | Constant progress without a mechanical tick |
| Optimistic pop | scale 1 → 0.9 (press, 80 ms) → 1.12 → 1, 350 ms in all; a thin ring (0.55 → 1.5) and eight dots burst out in currentColor over 480 ms | `cubic-bezier(.2,0,0,1)`, settle `cubic-bezier(.45,0,.55,1)` | The tap is answered in its own frame, with one small flourish |
| Count change | only the changed digit rolls, one cell, 600 ms, up when it grows, down when it shrinks | `cubic-bezier(.65,0,.25,1)` | The number confirms the change without the row moving |
| Optimistic rollback | `el` dips to 0.88 and back over 420 ms (no overshoot); the fill fades out; the count rolls back down; one polite message | `cubic-bezier(.4,0,.2,1)` | Noticeable, never alarming: no shake, no red flash |
| Route: pending | old page dims to 0.6 after 300 ms, over 200 ms | `cubic-bezier(.2,0,0,1)` | Says "working" without taking the page away |
| Route: ready budget | eager images and fonts of the new page, up to 1000 ms | — | Swap to a finished page, then give up waiting |
| Route: enter | new page fades in over 160 ms | `cubic-bezier(.2,0,0,1)` | Longer feels like a slideshow |
| Image focus | `blur(16px)` → 0 and `scale(1.04)` → 1 over 700 ms; none for cached images | `cubic-bezier(.25,.8,.25,1)` | Like a lens finding focus, continuous with the placeholder |
| Image placeholder | ≤ 32 px thumbnail, blurred at 3.5% of the width and saturated ×1.25 | — | Its colors and composition read first, not a flat grey |
| Progress motion | critically damped spring toward the target, ω = 14 /s (settles in ~300 ms), clamped: never past the target, never back | spring | Smooth on every update, no linear steps, no overshoot |
| Progress creep | after 800 ms without news, the target creeps 3% of the way to 90% per 100 ms | — | Honest: slows down, never arrives, never claims done |
| Progress glow | a soft radial glow rides the leading edge, breathing 0.4 → 1 every 1.2 s while active | `ease-in-out` | Says "working" at the exact point of progress |
| Progress finish | spring to 100%, hold 200 ms (the glow fades), then collapse: `scaleY` 1 → 0 and fade over 320 ms; its space stays reserved | `cubic-bezier(.65,0,.25,1)` | Completion is seen before it leaves, and nothing jumps back or shifts |

## The style

### Skeletons

- **The skeleton is the final layout with the data removed.** The best skeleton is the real component rendered with a `loading` flag: same container, same padding, same gaps, same grid. Write a separate skeleton component only when that is impossible, and then copy the layout classes, not approximate them.
- **One bar per line of text, at that line's height.** Each bar is a box exactly one line tall (`display: flex; align-items: center; height: 1lh`) with the visible bar centred in it (a `::before` with `flex: 1`, about `0.6em` tall, fully rounded; no margins, which would collapse out of the box), so the skeleton's height is the text's height to the pixel. `examples/cls-after.html` shows the CSS. Headings get a shorter bar at their line height. A two-line clamp gets two bars, the second at about 60% width.
- **Media at its box.** Avatars as circles at their final size; images and video at their `aspect-ratio`; icons as squares.
- **The same count.** A list's skeleton has as many rows as the first page usually has (or the last count you saw, from cache). One grey block for a list is a promise the page will jump.
- **Variable content gets a fixed box.** When the content's height truly varies (a comment), reserve the common case (two lines) and let longer content grow below the fold, or clamp it.
- **Never over cached data.** On refetch or revisit, show the stale content (with a quiet "updating" hint if it matters) instead of tearing it down to a skeleton.
- **One soft sheen, in sync.** Give the bars the class `ps-bone`: one low-contrast band sweeps across the whole viewport every 1.6 s and every bar shows its slice of the same sweep (`background-attachment: fixed`). No bright band, no fast shimmer, no independent sparkle. `--ps-bone` and `--ps-sheen` set the two colors.
- **Hand off, don't swap.** Render the content into the same grid cell as the skeleton (`display: grid; > * { grid-area: 1 / 1 }`), then call `handoff(skeleton, content)` in the same frame: the sheen freezes, each bar resolves into the line on top of it, top to bottom, the avatar first. Never slide, scale or fly content in over a skeleton.
- **Skeletons are for first loads that take longer than ~300 ms.** For anything faster, render nothing extra; the content arrives before the skeleton could be read.

### Reserve the space

Layout shift is the single most "slow-feeling" thing a page does. Everything that arrives late gets its box before it arrives:

- **Images and video:** `width` and `height` attributes with the intrinsic size (CSS `width: 100%; height: auto` keeps them responsive), or `aspect-ratio` on the element or its frame.
- **Ads, embeds, maps, iframes, late banners:** a slot with `min-height` (or `aspect-ratio`) from the first render. A banner that is decided late overlays instead: `position: fixed` at the bottom, or a toast.
- **Fonts:** `font-display: swap` for text fonts, preload the one or two used above the fold, and match the fallback's metrics with `size-adjust`, `ascent-override` and `descent-override` so the swap moves no line.
- **Below-the-fold work:** `content-visibility: auto` always with `contain-intrinsic-size: auto <estimate>`.
- **The scrollbar:** `scrollbar-gutter: stable` on the scroller, or content shifts sideways when a page grows long enough to scroll.
- **Anything that changes height in place** (an error message under a field, a "Saved" note): reserve its line, or overlay it.

### Spinners

- **Never flash.** 300 ms delay, 500 ms minimum (`delayedSpinner`). If the work finishes inside the delay, nothing ever showed. If it finishes just after, the result waits until the spinner has been visible for 500 ms, so nothing blinks.
- **In the place that is loading.** In the panel, the row, the button: not a page-level overlay, never a full-screen spinner for a partial load.
- **Never replace content with a spinner on refresh.** The old content stays; the spinner sits beside it.
- **One spinner, thin and calm.** `spinner()` makes it: a 1em thin arc in currentColor on a 14% track, turning while its length breathes; it enters with a fade and a scale from 0.9. Size it with `font-size`. Under reduced motion it stops turning and breathes in opacity.
- **Not in buttons.** A button's spinner is part of the button's own loading state, with its own timing; this rule is for regions, panels and pages.

### Optimistic changes

- **Only when the server agrees almost always** (likes, follows, read state, sends, renames, reorders, toggles, drafts) and the change is reversible. Never for payments, irreversible deletes (do the delete for real and offer Undo instead), or anything whose result the server computes (a price, a booking slot).
- **Apply in the same frame as the input, with one pop.** The heart fills and pops (`pop(el)`: press to 0.9, over to 1.12, settle, a thin ring and eight dots in currentColor), the count's changed digit rolls (`tally(el, n)`), the message appears in the thread at its final position. One pop per tap; nothing else on the screen moves.
- **Pending is quiet.** Where the difference matters (a sent message), mark it subtly (a small clock that becomes a tick) and keep it fully readable and interactive.
- **Roll back gently and say so.** Restore the previous state: the heart deflates (`deflate`, a dip to 0.88 and back, which `optimistic` runs on `el`), its fill fades out, the count rolls back down. Announce one polite sentence with what failed ("Couldn't like that. Try again."). Never a shake, a red flash or a modal, and never silent.
- **Latest wins.** Give each entity a `key`. A tap, then an undo tap: if the first request fails after the second succeeds, nothing rolls back. The runtime handles this.
- **Reconcile.** When the server answers with the real value (a count), replace the optimistic one quietly; animate only if it differs.

### Progress

- **It never goes backwards, and it never steps.** Real values only raise the target; the line follows on a critically damped spring, so every update is a smooth glide with no overshoot. A report lower than what is shown is ignored.
- **A soft glow at the leading edge** while it works (the runtime adds `.ps-glow` to the track; `--ps-glow` sizes it). It fades out when the line completes.
- **Fake progress, honestly.** While waiting with no news, creep toward 90% with ever smaller steps; never reach it, never claim done. Stop creeping when you have real numbers (bytes from `xhr.upload.onprogress`, items processed) and show those.
- **One line for the whole job.** Several phases share one bar with fixed ranges (upload 0–70%, processing 70–95%, finishing 95–100%). Never reset to 0 for a new phase.
- **Finish visibly.** Spring to 100%, hold 200 ms, then collapse the track to nothing (scaleY and fade), keeping its space so nothing below moves. A bar that vanishes at 80% feels like a failure.
- **No percentage text stuck at 99%.** Show a number only when it is real; otherwise the line alone. Above 10 s, show what is happening and time left in words.
- **Route loading bars** (the thin line at the top) appear only after 300 ms and creep; they are the only place an indeterminate creep is the main signal.

### Routes

- **Keep the old page until the new one is ready.** Navigation is a transition, not a teardown: React `startTransition` (React Router and Next.js navigations already are), Vue Router data resolved in `beforeResolve`, SvelteKit `load`, or `swapWhenReady` for vanilla routers and islands.
- **After 300 ms, say it's working**: dim the old page to 0.6, set `aria-busy`, start a top progress line.
- **Swap to a finished page.** Wait for the new page's eager images and fonts (up to 1 s), then replace in one frame with a short fade.
- **Then:** move focus to the new `h1`, update `document.title`, scroll to the top for new pages and restore the position on Back. Keep the page eligible for the back/forward cache (no `unload` handlers) so Back is instant.
- **A route's loading UI is its skeleton.** Next.js `loading.tsx` renders the page's skeleton in its real layout, never a centred spinner and never `null`.

### Prefetch and lazy loading

- **Prefetch on intent.** Hover for ~65 ms, focus, or `pointerdown` on a link: start fetching the next page or its data. With Speculation Rules (Chromium), `<script type="speculationrules">{"prefetch":[{"where":{"href_matches":"/*"},"eagerness":"moderate"}]}</script>` does it. Otherwise:

  ```js
  const done = new Set();
  addEventListener("pointerover", e => {
    const a = e.target.closest?.("a[href^='/']");
    if (!a || done.has(a.href)) return;
    const t = setTimeout(() => { done.add(a.href); document.head.append(Object.assign(document.createElement("link"), { rel: "prefetch", href: a.href })); }, 65);
    a.addEventListener("pointerout", () => clearTimeout(t), { once: true });
  });
  ```

  For SPA data, call the same loader the route uses (TanStack `queryClient.prefetchQuery`, a router's `preload`). Never prefetch on touch-scroll, and respect `navigator.connection.saveData`.
- **Lazy below the fold, eager above.** `loading="lazy"` for images below the fold; the LCP image never lazy, with `fetchpriority="high"`. `decoding="async"` everywhere.
- **Images come into focus.** A tiny placeholder (a ≤ 32 px thumbnail as a data URL, about 300 bytes, or the dominant color) is painted blurred but saturated in the reserved box, so its colors and shapes read first; the image then focuses out of it like a lens (`revealImage`: blur 16 → 0, scale 1.04 → 1, 700 ms). Next.js `<Image placeholder="blur">` gives the placeholder; keep its sizes and add the focus.

### Streaming

- **Shell first.** Header, navigation and the page's layout are in the first bytes. Slow sections stream in afterwards, each into a slot that already has its size (a skeleton in its shape, inside its own `<Suspense>` boundary).
- **Top to bottom.** A section that resolves late above one that resolved early must not push it down: its slot is reserved. Order the boundaries by what the user reads first.
- **Group what belongs together.** One boundary per meaningful section, not per card: ten cards popping in one by one is worse than one section appearing.
- **No loading state for fast parts.** A boundary that usually resolves inside the first flush needs no fallback of its own; let it render with the shell.

## Screen readers

- **`aria-busy="true"`** on the region that is loading (the runtime sets it in `delayedSpinner({ busy })`, `swapWhenReady` and `progress`), removed when done. Skeleton elements are `aria-hidden="true"`.
- **A spinner says what is loading**, once: `role="status"` with a label ("Loading results"), and only once it is visible. Nothing is announced for waits under a second.
- **Progress:** `role="progressbar"` with `aria-valuemin`, `aria-valuemax` and `aria-valuenow` (the runtime keeps `aria-valuenow` current). Announce milestones ("Upload complete") in a separate polite region, never every percent.
- **Optimistic failures** are announced politely in words; color or a fade alone says nothing.
- **Route changes:** focus moves to the new page's `h1` (`tabindex="-1"`), and the title changes, so the change is announced.

## Reduced motion

Under `prefers-reduced-motion: reduce` the runtime keeps every timing rule (delays, minimums, ready-before-swap) and drops the motion: the sheen and the progress glow are off, `handoff` swaps in one frame, `pop`, `deflate` and the digit roll do nothing (the change itself still shows), the spinner stops turning and breathes in opacity, pages and spinners appear without fades, images appear without blur or scale, and progress moves without the spring. Skeleton or loading motion you write yourself in CSS needs its own `@media (prefers-reduced-motion: reduce)`.

## Workflow

### 1. Find the problems

```bash
node <this-skill>/scripts/check-perceived-speed.mjs src
```

It lists images and embeds with no reserved box, spinners rendered the moment a request starts, skeletons whose structure differs from the content they stand in for, loading states that render nothing or a full-screen loader, async buttons and forms that never show they're pending, `@font-face` and Google Fonts with no `font-display`, and banners inserted into the flow after render. `✗` is almost certainly a problem; `?` needs a look in context. Read each finding before changing anything.

### 2. Measure the real page

```bash
node <this-skill>/scripts/check-perceived-speed.mjs --url http://localhost:3000/feed --mobile --throttle --scroll
```

It loads the page in headless Chrome (the system's `google-chrome`, over the DevTools protocol, no npm packages), on a phone viewport with slow 4G and 4× CPU, and reports CLS (the largest session window), LCP and its element, FCP, and every element that moved with its before and after position. Record the numbers; they are the baseline. `examples/cls-before.html` and `examples/cls-after.html` are the same page without and with the fixes (CLS 0.131 → 0 on desktop, 0.247 → 0 on a phone).

### 3. Decide per wait

For each finding and each flow the user asked about, place the wait in the limits table and pick the pattern. Most fixes are not motion: they are a `width` and `height`, a `min-height`, a skeleton that copies the layout, or not tearing the page down. Use the runtime where a timing rule is involved.

### 4. Bring the runtime in

Copy `scripts/perceived-speed.js` into the project (e.g. `src/lib/perceived-speed.js`) so the app doesn't depend on this skill being installed. It is one ES module with no dependencies and works with any framework. It is not small: about 24 KB of commented source, 9 KB gzipped, because it carries its own CSS (the sheen, the spinner, the burst, the digit cells, the glow) as the exported `CSS` string and injects it once on import. For server-rendered skeletons, put `CSS` in your stylesheet so the sheen runs before the JavaScript loads. If the project already has an equivalent (TanStack Query's `onMutate` rollback, React's `useOptimistic`, spin-delay, Next's `placeholder="blur"`), use it, with the timings and rules from this file.

```js
import { handoff, delayedSpinner, spinner, optimistic, pop, tally, swapWhenReady, revealImage, progress } from "./lib/perceived-speed.js";

// first load: a skeleton of .ps-bone bars, then the content in the same grid cell, handed off line by line
slot.append(renderPost(data));
handoff(slot.querySelector(".skeleton"), slot.querySelector("article"));

// a refresh: the old results stay; a spinner appears only past 300 ms
const spin = spinner("Loading results"); spin.hidden = true; toolbar.append(spin);
const results = await delayedSpinner(search(q), spin, { busy: listEl });

// a like: fills and pops now, the digit rolls; on failure it deflates and rolls back
optimistic(
  () => { heart.classList.add("on"); pop(heart); tally(count, n + 1); },
  () => api.like(postId),
  () => { heart.classList.remove("on"); tally(count, n); },
  { key: postId, el: heart, live: politeRegion, message: "Couldn't like that. Try again." },
);

link.addEventListener("click", e => { e.preventDefault(); swapWhenReady(document.querySelector("main"), fetch(link.href).then(r => r.text()).then(pickMain)); });

document.querySelectorAll("img[data-placeholder]").forEach(img => revealImage(img));

const bar = progress(fillEl);                                     // one line for the whole job
xhr.upload.onprogress = e => bar.set(e.loaded / e.total * .7);    // upload is 0–70%
onProcessing(f => bar.set(.7 + f * .25));                         // processing is 70–95%
job.then(bar.done, bar.fail);
```

`swapWhenReady` takes an element, an HTML string (it becomes the new element with the old one's tag and attributes), or a promise or function giving one.

### 5. Wire it in React (and other frameworks)

```jsx
// a spinner that never flashes, from any loading flag (TanStack's isFetching, useNavigation().state …)
function useDelayedFlag(active, delay = 300, min = 500) {
  const [shown, setShown] = useState(false), since = useRef(0);
  useEffect(() => {
    if (active && !shown) { const t = setTimeout(() => { since.current = performance.now(); setShown(true); }, delay); return () => clearTimeout(t); }
    if (!active && shown) { const t = setTimeout(() => setShown(false), Math.max(0, min - (performance.now() - since.current))); return () => clearTimeout(t); }
  }, [active, shown]);
  return shown;
}

// the spinner: the runtime's markup and CSS; it enters with a fade and a scale from .9
const Spinner = ({ label = "Loading" }) => (
  <span className="ps-spinner" role="status" aria-label={label} ref={el => { if (el && !el.dataset.in) { el.dataset.in = "1"; el.animate({ opacity: [0, 1], scale: [.9, 1] }, { duration: 200, easing: OUT }); } }}>
    <svg viewBox="0 0 24 24" aria-hidden="true"><circle className="ps-track" cx="12" cy="12" r="9.5" /><circle className="ps-arc" cx="12" cy="12" r="9.5" pathLength="100" /></svg>
  </span>
);

function Results({ q }) {
  const { data, isFetching } = useQuery({ queryKey: ["search", q], queryFn: () => search(q), placeholderData: keepPreviousData });
  const spin = useDelayedFlag(isFetching);
  return <section aria-busy={isFetching}>{spin && <Spinner label="Loading results" />}<List items={data} /></section>;
}

// skeleton → content: both in one grid cell; hand off in the frame the data lands
function PostSlot({ id }) {
  const { data } = useQuery({ queryKey: ["post", id], queryFn: () => getPost(id) });
  const sk = useRef(null), post = useRef(null), [gone, setGone] = useState(false);
  useLayoutEffect(() => {
    if (!data || !sk.current) return;
    const anims = handoff(sk.current, post.current, { remove: false });
    Promise.all(anims.map(a => a.finished)).then(() => setGone(true), () => {});
  }, [data]);
  return <div style={{ display: "grid" }} aria-busy={!data}>
    {!gone && <PostSkeleton ref={sk} style={{ gridArea: "1 / 1" }} />}
    {data && <Post ref={post} post={data} style={{ gridArea: "1 / 1" }} />}
  </div>;
}

// optimistic like: fill + pop now, the digit rolls; on failure the heart deflates and the count rolls back
function Like({ post }) {
  const [liked, setLiked] = useState(post.liked), [n, setN] = useState(post.likes);
  const heart = useRef(null), count = useRef(null), live = useRef(null);
  const toggle = () => {
    const was = liked, from = n, to = was ? n - 1 : n + 1;
    optimistic(
      () => { setLiked(!was); setN(to); if (!was) pop(heart.current); tally(count.current, to); },
      () => api.like(post.id, !was),
      () => { setLiked(was); setN(from); tally(count.current, from); },
      { key: post.id, el: heart.current, live: live.current });
  };
  return <button aria-pressed={liked} onClick={toggle}>
    <span ref={heart} className="heart" data-on={liked}><HeartIcon /></span>
    <span ref={count} dangerouslySetInnerHTML={{ __html: String(post.likes) }} />
    <span ref={live} className="sr-only" aria-live="polite" />
  </button>;
}

// an image that reserves its box and comes into focus
function Img({ src, width, height, placeholder, alt, ...rest }) {
  const ref = useRef(null);
  useLayoutEffect(() => { revealImage(ref.current, { placeholder }); }, [src]);
  return <img ref={ref} src={src} width={width} height={height} alt={alt} decoding="async" {...rest} />;
}

// a progress line driven by real numbers
function Upload({ file }) {
  const fill = useRef(null);
  useEffect(() => { const bar = progress(fill.current); const job = upload(file, f => bar.set(f)); job.then(bar.done, bar.fail); return () => job.cancel?.(); }, [file]);
  return <div className="track" role="progressbar" aria-valuemin={0} aria-valuemax={100} aria-label={`Uploading ${file.name}`}><div ref={fill} className="fill" /></div>;
}
```

- **Routes:** in React Router and Next.js, navigations are already transitions; the work is to not undo that. Don't put a spinner-only `loading.tsx` or a `fallback={null}` around the outlet; read `useNavigation().state` (or `useLinkStatus` / `useTransition`'s `isPending`) through `useDelayedFlag` to dim the page and start the top line after 300 ms.
- **`useLayoutEffect` for `revealImage` and `handoff`:** it runs before the browser paints, so a fresh image always focuses, a cached one never does, and the content is never seen before its handoff starts.
- **Runtime-owned elements have no React children.** `tally` owns its element's children: render the first value once (`dangerouslySetInnerHTML` from a value that never changes) and let `tally` change it.
- **Vue / Svelte:** the same calls from `onMounted` / `watch` or `$effect`, on template refs.

### 6. Verify

- **Measure again** with the same `--url` flags. CLS ≤ 0.1 (aim for 0 on your own pages), LCP ≤ 2.5 s on `--mobile --throttle`. Every element listed under "What moved" is either fixed or explained.
- **Fake the latency** to 50 ms, 400 ms and 3 s (DevTools' network throttling, or a `setTimeout` in the fetch wrapper) and run each flow:
  - at 50 ms no spinner, skeleton or dim ever appears;
  - at 400 ms the spinner is visible for at least 500 ms and nothing blinks;
  - at 3 s the skeleton resolves without one pixel of movement.
- **Skeleton heights:** CLS only counts movement inside the viewport, so a skeleton that is the wrong height below the fold scores 0. Read `getBoundingClientRect().height` of the skeleton and of the loaded content at a desktop and a phone width; they must be equal.
- **Skeleton overlay:** screenshot the loading state and the loaded state at the same scroll position and overlay them (50% opacity or a difference blend). Bars sit on text lines, circles on avatars, boxes on images, and nothing below the component moves.
- **Fail on purpose:** make the like endpoint return 500 and check the heart deflates, its fill fades, the count rolls back down, the message is announced once, and a quick second tap isn't undone by the first request failing.
- **Scrub the motion.** `handoff`, `pop`, `deflate` and `tally` return their `Animation` objects: pause them and set `currentTime` to 0, 25, 50, 75 and 100% of the move. The avatar leads; every line resolves exactly on its bar; nothing outside the card moves; the burst never covers the count.
- **Progress:** feed it a value that goes down and one long silence; it never steps back and never passes 90% until done.
- **Reduced motion:** emulate it (DevTools → Rendering); the timings still hold and nothing blurs, slides or pulses.
- **Run the checker again** and report what is fixed and what is left as `?` on purpose.

State what you could not check (a real phone, Safari, a screen reader), rather than implying it was.

## Edge cases

- **Data already cached** (stale-while-revalidate): show it at once, never a skeleton over it, and refresh behind it. Only a change the user would act on differently deserves a visible "updated" cue.
- **Very fast responses:** with the 300 ms rule nothing shows, which is right. Don't add artificial delay to make loading "visible", except for the 500 ms minimum of a spinner already shown.
- **A route fails:** `swapWhenReady` rejects, the old page un-dims and stays; show the error inline on it, not on a blank page.
- **Rapid navigation:** a newer `swapWhenReady` on the same element supersedes the older one (it resolves to `null`), and the dim carries over without flashing back.
- **Infinite scroll:** keep a sentinel with reserved height at the end; new items and their skeletons append below the viewport, never above it.
- **Server-rendered pages:** the skeleton and the reserved boxes must be in the HTML, not added by JavaScript after hydration, or the shift happens anyway.
- **Images whose size you don't know** (user uploads): store width and height on upload and serve them with the URL. Failing that, give the frame a fixed aspect-ratio and `object-fit: cover`.
- **Transparent images:** the blurred placeholder is removed when the reveal finishes, so it never shows through.
- **`revealImage` without a clipping parent:** the scale is skipped and the blur is clipped to the image box (`clip-path: inset(0)`), which softens the edges for the first frames. Give the image a frame with `overflow: hidden` (most cards have one) for the clean version.
- **Old browsers:** the runtime needs the Web Animations API, `img.decode()` and modern syntax (`??=`, optional chaining): Chrome 92+, Safari 15.4+, Firefox 90+. Below that, every function still applies the change; only the fades are missing.

## Runtime reference

```
handoff(skeleton, content, opts) → Animation[]
  content is already rendered in the skeleton's place (same grid cell). Each text line (multi-line plain
  text is split into its rendered lines) and each media element fades in from blur and settles; the
  bar under it fades out. The skeleton is removed and aria-busy cleared when it ends.
  duration 420   stagger 40   cap 240   blur 4   rise 3   out 280 (bar fade)   remove true   busy el

.ps-bone   class for skeleton bars: --ps-bone (fill), --ps-sheen (band); the sheen freezes under .ps-landed

delayedSpinner(work, el, opts) → Promise<result>
  work      a promise, or a function returning one
  el        the spinner element (hidden ↔ shown, entering with fade + scale .9 → 1), or a function (show) => void
  delay 300   min 500   busy  element that gets aria-busy for the whole wait
  The result resolves (or rejects) only after the spinner is gone.

spinner(label = "Loading") → <span class="ps-spinner" role="status">   1em thin arc in currentColor

optimistic(apply, commit, rollback?, opts) → Promise<{ ok, value?, error?, stale? }>
  apply     applies the change now (call pop() and tally() here); may return its own undo function
  commit    a promise or a function returning one (the request)
  rollback  undoes the change on failure (default: the undo apply returned)
  key       entity id: only the latest change per key may roll back (stale: true otherwise)
  el        element that deflates on rollback          live  polite live region   message  string or (error) => string

pop(el, opts) → Animation[]        duration 350   press .9   over 1.12   burst 480 (false: no ring and dots)
  el is an HTML element (the button or a span around the icon); the burst is appended inside it.
deflate(el, opts) → Animation[]    duration 420: a dip to .88 and back
tally(el, value, opts) → Animation[]
  only the changed digits roll, one cell each, up or down with the value; tabular figures; a hidden copy
  for screen readers. duration 600   stagger 30   trend 1 | -1   locale. Length changes are set in place
  (text-motion's roll() handles those, decimals and cues).

swapWhenReady(oldEl, next, opts) → Promise<newEl | null>
  next      element, HTML string, or a promise / function giving one
  pending 300   dim .6 (1 = never dim)   settle 1000 (max wait for images and fonts)   enter 160
  focus     true: focus the new h1 or [data-route-focus]     scroll  true: scroll to top
  Resolves null when a newer swap on the same element took over; rejects (old page restored) on error.

revealImage(img, opts) → Promise<Animation | null>
  placeholder  tiny data URL (default img.dataset.placeholder; other URLs are shown unblurred)   color  data-color
  duration 700   blur 16   scale 1.04 (only when the parent clips)   easing cubic-bezier(.25,.8,.25,1)
  null when the image was already loaded (cached images are never faded).

progress(fillEl, opts) → { set(fraction), done(), fail(), value }
  fillEl is scaled with scaleX() inside its track; the role="progressbar" element gets aria-valuenow.
  omega 14 (spring)   idle 800   cap .9   rate .03   hold 200   collapse 320   glow true
  delay     ms before the bar shows (300 for route bars; done earlier = never shown)
  trickle   false: no creep (real numbers only)    hide  false: keep the full bar after done()
damp(x, v, target, dt, omega) → [x, v]   the exact critically damped step progress() uses

T  all default timings    CSS  the injected stylesheet    OUT, EASE, LENS  the three easings
```

## Checker reference

```
node scripts/check-perceived-speed.mjs [dirs…] [options]
  --only <rules>   comma separated: image-size, instant-spinner, skeleton-shape, blank-loading,
                   pending-button, font-display, late-banner
  --json           machine-readable output
  --check          exit 1 when there are ✗ findings (CI, pre-commit)

node scripts/check-perceived-speed.mjs --url <url|file> [--url …] [options]
  --mobile         390×844 phone viewport, DPR 3 (default 1366×900)
  --throttle       slow 4G (150 ms, 1.6 Mbps) and 4× CPU slowdown
  --wait <ms>      keep watching after load (default 4000)
  --scroll         scroll to the bottom and back while watching (lazy and late content)
  --json / --check exit 1 when CLS > 0.1 or LCP > 2.5 s
```

The scan reads JS/TS, JSX/TSX, Vue, Svelte, Astro, HTML and CSS/SCSS/Less, and skips `node_modules`, build folders, dot-folders, tests, stories and minified bundles. It knows Tailwind (`aspect-*`, `size-*`, `fixed`, `animate-spin`, `animate-pulse`), Next's `<Image fill>`, CSS classes that set `aspect-ratio` or a height, spin-delay and `useDeferredValue`, React 19's `useOptimistic` and `useFormStatus`, and treats a skeleton component referenced by name (`<ProfileSkeleton />`) by reading its definition. It is a regex heuristic, not a parser: it can't see sizes set far from the element, or layouts built at runtime, and it sometimes flags a fine early `return null`. Confirm each finding in context. The `--url` measurement is real: it needs Chrome (`google-chrome`, `chromium`, the macOS app, or `CHROME_PATH`) and Node 22+.
