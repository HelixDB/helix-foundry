---
name: drag-physics
description: Make anything you drag follow the finger 1:1 and let go with physics — bottom sheets and drawers with snap points (peek, half, full) chosen by projected momentum, that dismiss on a flick by velocity instead of only by distance, and rubber-band past their limits with a decaying resistance instead of a hard stop; swipe-to-dismiss cards, toasts and notifications whose opacity follows the distance; list rows that swipe to reveal archive and delete and commit past a threshold with a tick of resistance; pull to refresh with resistance, a threshold and a hold while it loads; a floating video, PiP card or chat head thrown into the nearest corner with momentum; releases that continue from the gesture's velocity (a spring with initial velocity, or a duration and easing matched to it) and can be grabbed mid-flight. Pointer events with setPointerCapture, touch-action, no layout reads per move, translate only, a velocity tracker, a keyboard and button path for every gesture, reduced motion. Ships a zero-dependency runtime (sheet, swipe, swipeActions, pull, throwable, plus spring, decay, project, rubber, tracker, glide) with a CSS file, and a checker for the classic misses. Use when building or reviewing a bottom sheet, drawer, swipeable card or toast, swipe actions on rows (Mail-style archive and delete), pull to refresh, a draggable PiP or floating widget, a carousel or any custom drag, and whenever a drag "feels laggy", "doesn't follow my finger", "snaps back", "stops dead", "feels floaty", "the page scrolls instead of dragging", "a flick doesn't do anything", "only closes if I drag it halfway", "jumps when I let go", "can't be grabbed while it animates", or asks for momentum, inertia, fling, velocity, flick to dismiss, rubber banding, overscroll, snap points, detents, spring physics, Framer Motion drag, use-gesture, vaul or react-spring tuning.
---

# Drag physics

A drag is the one place where the interface is in the user's hand, and most products let go of it. The sheet trails a few pixels behind the finger because `transition: transform 300ms` is still on. It moves with `top`, so every frame lays out the page. On a phone the browser decides the gesture is a scroll, fires `pointercancel`, and the sheet stops after eight pixels. You flick it down hard and it bounces back, because it only closes when you drag it past half its height; drag it slowly past the line and it closes when you didn't mean it. At the top it stops dead against an invisible wall. When you let go it starts from zero speed on a fixed 300 ms ease, so the motion visibly brakes and restarts. While it settles you can't touch it. A toast only goes away from its ✕. None of this is broken in a screenshot. In the hand, it feels like pushing a picture of a thing instead of the thing.

This skill makes dragged things behave like objects: **they follow the finger 1:1 with nothing in between, the release decides where they go from position plus momentum, they leave the finger at the finger's speed, and they can be caught again at any moment.**

## The gestures

| Gesture | What it does | Function |
| --- | --- | --- |
| Bottom sheets, drawers, side panels | Follows the finger; on release, the snap (peek, half, full, or closed) nearest to where momentum would carry it wins, so a 60 px flick closes it and a slow 60 px drag doesn't; past full it rubber-bands | `sheet(el, { snaps })` |
| Cards, toasts, notifications | Swipe away on the axis it lives on; its opacity follows the distance; dismissed when position + momentum passes half its width, otherwise it springs back | `swipe(el, { onDismiss })` |
| List rows (Mail-style actions) | A short swipe opens a tray of buttons; past 55% of the width there is a tick of resistance, the edge-most action arms and grows over the tray, and the release runs it | `swipeActions(row)` |
| Pull to refresh | The content moves with resistance from the first pixel; past the threshold it arms; released, it holds while it loads, then springs back | `pull(scroller, { onRefresh })` |
| A floating video, PiP card, chat head | Thrown: it flies to the corner its momentum points at, at the speed it left the hand | `throwable(el)` |

Out of scope: sheets and dialogs sliding open from their edge when a button opens them (surface-morph), drag to reorder and the gap a removed row leaves (list-motion), sliding indicators in tabs and toggles, hover and press states.

### The physics

- **Velocity** is measured from the last 100 ms of pointer samples (coalesced events included), by a least-squares quadratic read at the newest sample, so a flick that is still speeding up when the finger lifts gets its real release speed, not the average. A finger that rested 40 ms before lifting has no velocity.
- **Projection** is where momentum alone would carry it: `project(v) = v / 1000 · −1 / ln(rate)`, the distance a velocity covers when it loses `1 − rate` of itself every millisecond (UIScrollView's model). `rate .998` for throws (≈ 0.5 s × v: 1000 px/s carries 500 px), `.995` for sheets, swipes and rows (≈ 0.2 s × v: 1000 px/s carries 200 px).
- **The decision** is made on `position + project(velocity)`, never on position alone: the nearest snap to the projected point, dismissed when the projected point passes the line. Flicks count, slow drags count, and a flick back toward rest cancels a drag that went past the line.
- **The release** is a critically damped spring, `x(t) = (x₀ + (v₀ + ωx₀)t)·e^(−ωt)` with ω = 2π / response, that leaves at the finger's velocity `v₀`. It never oscillates; a release much faster than the spring's own pace passes the target once, softly, and comes back, the way a real sheet does. Underdamped springs (damping < 1) are for toys.
- **Rubber band** past a limit: `over` px of finger travel moves `(1 − 1 / (over·c / dim + 1))·dim` with c = .55 and dim the element's size. It starts at 55% of the finger, gives less and less, and never reaches dim. There is no wall anywhere.
- **Interruptible.** Every motion is a closed-form function of time, so a pointerdown mid-flight reads where it is from the solver (no layout read), stops it there, and follows the finger from that point. The new release starts from wherever the hand left it.

### Constants

These are the runtime's defaults. Use them as given.

| What | Value | Note |
| --- | --- | --- |
| Velocity window | 100 ms, quadratic fit; 0 after a 40 ms rest | `tracker()` |
| Deceleration | `.998` throws, `.995` sheets, swipes, rows | `RATE.normal`, `RATE.quick` |
| Spring response (damping 1) | sheets .42 s, throws .5 s, swipes and rows .36 s | `SPRING`; a 400 px move is within 0.1 px in .72 s |
| Rubber band | c .55 over the element's own size (pull: the scroller's height) | `rubber()`, `band()` |
| Swipe to dismiss | projected past 50% of the width; opacity `1 − |x| / width`; leaves at its speed and ends as it reaches its own width | `threshold: .5` |
| Row actions | 76 px per action; arms at 55% of the row width, disarms 2% earlier; the tick: ±3.5% of the width (14–40 px) around the line, the row moves at .4 of the finger and catches up; armed grows in 180 ms, ungrows in 140 ms on `cubic-bezier(.2,0,0,1)` | `slot`, `threshold` |
| Pull to refresh | arms at 72 px shown, holds at 80% of that while loading | `threshold`, `hold` |
| Throw | the four corners, 16 px in | `inset`, `anchors` |
| A drag is not a click | after 6 px of travel, the click that follows the release is swallowed | keyboard clicks always pass |
| Reduced motion | the release dissolves: 75 ms out where it is, 75 ms in where it lands | the drag itself stays 1:1 |

- **Display sizes** (cover videos, demos drawn at 2× or more): distances on screen are larger than in a product, so raise the spring response by about 1.3× (`spring: { response: .55 }`) and author flicks at display-size speeds. Everything else is scale-free: snaps, thresholds and the rubber band are relative to the element's size and the projection is linear in velocity.

## The style

- **1:1, no dead zone.** The element moves the same number of pixels as the finger from the first `pointermove`. No `transition` on transform while dragging (it smears every frame), no lerping toward the finger, no 10 px slop before it starts. Axis-locked gestures ignore the other axis instead of lagging on it.
- **Translate only.** Move with the `translate` property (it composes with an element's own `transform`), never `top`, `left` or `margin`. Measure once on pointerdown, never on pointermove: no `getBoundingClientRect`, `offsetWidth` or `getComputedStyle` per move.
- **Pointer events with capture.** One code path for touch, mouse and pen: `pointerdown` → `setPointerCapture(e.pointerId)` → `pointermove` and `pointerup` on the element itself. No `touchstart`/`mousedown` pairs, no moves on `document`. `pointercancel` and `lostpointercapture` end the drag cleanly, back to the nearest rest.
- **touch-action before any script runs.** Sheets and thrown cards: `touch-action: none`. Horizontal swipes (cards, toasts, rows): `pan-y`, so the page still scrolls vertically. Pull to refresh: `pan-x pan-down` at the top of the scroller (the browser keeps scrolling the other way) and `pan-x pan-y` once it has scrolled. Put it in CSS: a value set by JavaScript after load misses the first touch.
- **Decide by momentum.** Position + projection picks the snap and decides dismissal. Velocity-only rules (`v > 500`) and distance-only rules (`y > height / 2`) both misfire; the projection covers both, at any screen size.
- **Leave at the finger's speed.** The release animation starts with the gesture's velocity, so there is no visible brake at the moment of release. With CSS or a library that wants a duration and an easing, use `glide(distance, velocity)`: a duration matched to the speed and a `cubic-bezier` whose first slope is exactly that speed; or `springEasing()` for the spring as a `linear()` curve.
- **Rubber-band every limit.** Past full, below peek on a sheet that can't close, the wrong way on a one-direction swipe, a row with no tray on that side, the edge of a PiP's area: resistance, not a wall. Released there, it springs back.
- **Things that are dismissed fade with the distance.** A toast is fully gone by the time it has travelled its own width, and it is still moving when it ends: never a fade in place after a swipe.
- **Arming is a moment.** A destructive swipe gives a tick: the row slows for a few pixels at the line, the action grows over the tray, and (on Android) a short vibration. Dragging back under the line disarms it. Nothing commits until the finger lifts.
- **Catch it in mid-air.** Any settle, fly-out or throw can be grabbed. Grabbing stops it exactly where it is, then 1:1 again.
- **Calm, not springy.** Critically damped, never bouncing. The one overshoot the physics allows is a fast release passing its target once; past a limit even that is rubber-banded.

## Keyboard and screen readers

A gesture is a shortcut, never the only way. The runtime wires each of these; build the same when using a library.

- **Sheets:** the grabber is a `<button>` (the runtime adds `role="button"`, `tabindex` and "Resize sheet" when it isn't). Enter or Space steps up through the snaps and wraps to the lowest; ↑ and ↓ step; Escape closes a dismissible sheet. The sheet's own close or Done button does the same as the flick.
- **Toasts and cards:** a visible close button (`[data-dismiss]`), and Escape or Delete while it has focus. Both run the same fly-out.
- **Swipe rows:** the actions are real buttons in the row. Tabbing onto one opens its tray, Escape closes it, focus leaving the row closes it. A full swipe only clicks the edge-most button, so the keyboard, the screen reader and the gesture run the same handler. Offer the actions in a context menu too for long lists.
- **Pull to refresh:** a refresh button (`button` option) runs the same refresh and hold; the scroller gets `aria-busy` while it loads. Mouse drags don't pull (they select text) unless you ask.
- **Throwables:** focusable; the arrow keys move it to the next corner in that direction.

## Reduced motion

Under `prefers-reduced-motion: reduce`, the drag still follows the finger: it is the user's own motion. What changes is the release: no momentum, no spring, no fly-out. It dissolves, 75 ms out where it is and 75 ms in where it lands; a dismissed card fades where it stands. The decisions don't change: a flick still closes the sheet. The pull indicator keeps turning, slower: it is information.

CSS `@media (prefers-reduced-motion: reduce)` does not stop a `requestAnimationFrame` loop or `el.animate()`. Any release animated in JavaScript needs its own `matchMedia("(prefers-reduced-motion: reduce)")` check, and Motion needs `useReducedMotion`.

## Workflow

### 1. Find the misses

```bash
node <this-skill>/scripts/check-drag-physics.mjs src
```

It lists touch and mouse listeners used for drags, draggables with no touch-action, drags that write `top`/`left` while moving, releases decided by distance alone (including Motion's `info.offset` and use-gesture's `movement` without velocity), pointer drags with no `setPointerCapture`, gestures with no keyboard or button path, CSS transitions on transform left on while dragging, and release motion with no reduced-motion path. `✗` is almost certainly a problem; `?` needs a look in context. Read each finding before changing anything.

### 2. Map each drag to its gesture

For each finding, and each drag the user asked about, pick a row of the gesture table: what it is attached to, where it can come to rest (snaps, corners, dismissed), and what its button and keys are. Write the rests down before writing code: a sheet with "peek 18%, half 50%, full", a toast "dismiss either way", a row "Flag, Archive on the end; Unread on the start; Archive commits".

### 3. Bring the runtime in, or tune the library

If the project already uses a gesture library, keep it and fix the misses in place: vaul already closes and snaps its drawers by velocity (set `snapPoints`, keep `dismissible`, and add `touch-action` to anything you make draggable around it); with Motion, decide in `onDragEnd` from `info.offset + info.velocity · 0.2`, release with `transition={{ type: "spring", velocity, bounce: 0 }}` and set `dragTransition` instead of a fixed duration; with use-gesture, set `touch-action` yourself and use the `velocity` and `direction` it gives you. For everything else, copy `scripts/drag-physics.js` and `scripts/drag-physics.css` into the project (for example `src/lib/`), so the app doesn't depend on this skill being installed. The JS is one ES module with no dependencies, about 32 KB of commented source and 11 KB gzipped; the CSS is 2 KB gzipped.

```js
import { sheet, swipe, swipeActions, pull, throwable } from "./lib/drag-physics.js";

const s = sheet(sheetEl, { snaps: [.18, .5, 1], onClose: () => setOpen(false) });   // fractions of its height, or px
swipe(toastEl, { direction: "right", onDismiss: () => toastEl.remove() });
rows.forEach(row => swipeActions(row, { onCommit: side => exit(row) }));            // exit: list-motion closes the gap
pull(listEl, { onRefresh: () => fetchLatest(), button: "#refresh" });                // return a promise, or call done()
throwable(callEl, { inset: 16 });
```

```html
<div class="sheet"><button data-grabber aria-label="Resize sheet"></button>…</div>
<li class="row"><div data-content>…</div>
  <div data-actions="start"><button class="unread"><span>Unread</span></button></div>
  <div data-actions="end"><button class="flag"><span>Flag</span></button><button class="archive"><span>Archive</span></button></div></li>
<div class="feed"><div data-pull-indicator>…</div><div data-pull-content>…</div></div>
```

A sheet sits at its edge at its full size (`position: fixed; bottom: 0; height: …`) and the runtime pushes it down by translate; a throwable sits at the top left of its area (`left: 0; top: 0`, the CSS file does it). Give the row's content an opaque background (`--dp-row-bg`), and each action button a color; the CSS file lays the buttons out from `--dp-reveal` and `--dp-armed`.

### 4. Wire it in React (and other frameworks)

The runtime owns the element's `translate` (and opacity for swipes) while it moves. Create it once in an effect, keep its handle, and let your state follow its callbacks rather than driving its position.

```jsx
function Sheet({ open, onOpenChange, children }) {
  const ref = useRef(null), h = useRef(null);
  useLayoutEffect(() => {
    h.current = sheet(ref.current, { snaps: [.18, .5, 1], start: -1, onClose: () => onOpenChange(false) });
    return () => h.current.destroy();
  }, []);
  useLayoutEffect(() => { open ? h.current.open(1) : h.current.close(); }, [open]);
  return <div ref={ref} className="sheet" role="dialog" aria-modal="true"><button data-grabber />{children}</div>;
}

function Toast({ id, children, onDismiss }) {
  const ref = useRef(null);
  useLayoutEffect(() => swipe(ref.current, { onDismiss: () => onDismiss(id) }).destroy, []);
  return <div ref={ref} className="toast" role="status" tabIndex={0}>{children}<button data-dismiss aria-label="Dismiss">×</button></div>;
}
```

- **Don't render `style={{ transform }}` from state on a dragged element.** A re-render while dragging overwrites the runtime's frame; if you must, render the same value the runtime reports.
- **Remove dismissed things in the callback**, not on pointerup: `onDismiss` and the commit's click fire when the element has left.
- **StrictMode runs effects twice:** return `destroy` from the effect, as above.
- **Vue / Svelte:** the same pattern with a template ref and `onMounted`/`onBeforeUnmount`, or `bind:this` with `$effect` returning `destroy`.

### 5. Verify

- **1:1.** Drag slowly and watch the element under the finger (or the pointer): it never trails. In a performance trace of a drag, pointermove handlers do no layout (no purple "Layout" blocks per move), and the element's transition is `none` while `[data-dragging]` is set.
- **Momentum decides.** A short fast flick (40–60 px) closes the sheet or dismisses the toast; the same distance slowly does not; a slow drag past the middle lands on the nearer snap. A flick up from peek reaches full, skipping half.
- **No brake at release.** Record the screen at 60 fps (or step frames): the first frame after the finger lifts moves about as far as the last frame before it.
- **Limits.** Pull a sheet past full and a PiP past an edge: they move less and less, never stop dead, and spring back.
- **Catch it.** Grab a sheet, toast and PiP while they settle: they stop where they are, with no jump.
- **On a phone** (or DevTools touch emulation): the page scrolls vertically over swipeable cards and rows, never over a sheet; no `pointercancel` cuts a drag short.
- **Keyboard.** Tab to every gesture's alternative: the grabber steps the snaps, Escape closes, Tab into a row opens its tray, the refresh button refreshes, arrows move the PiP.
- **Reduced motion:** emulate it (DevTools → Rendering). Drags still follow, releases dissolve, nothing flies or springs.
- **Run the checker again** and report what is fixed and what is left as `?` on purpose.

State what you could not check (a real iPhone and Android phone, Safari's touch-action support, a screen reader), rather than implying it was.

## Edge cases

- **A sheet with scrolling content:** let the grabber and header drag the sheet (`handle`), or skip drags that start in the list with `ignore: "[data-scroll]"`. Dragging the sheet from its list only when the list is scrolled to the top is the native behaviour, and needs the pull-to-refresh touch-action switch on that list.
- **Safari and Firefox have no `touch-action: pan-down`:** there a touch pull on a scrolling list is the browser's own overscroll. The runtime follows the native overscroll (negative `scrollTop`) and refreshes once it passes the threshold, without holding the content. Keep the refresh button.
- **iOS edge swipes:** a drag that starts within ~20 px of the left edge is the system's back gesture. Keep start-side row actions and left-edge drawers away from that edge, or open them by a button.
- **Nested gestures:** a swipeable row inside a horizontal carousel fights it. Give the inner element `touch-action: pan-y` and stop the gesture on the outer one when the inner one captured the pointer.
- **Clicks inside a draggable:** buttons and links inside work; a drag of more than 6 px swallows the click that follows it. Swipe-to-dismiss doesn't start on buttons, links or fields inside the card.
- **RTL:** `swipeActions` trays are named by side (`start`, `end`) but laid out left and right; in `dir="rtl"` swap which tray you put the destructive action in, and `swipe({ direction })` uses screen directions.
- **Resizing and rotation:** sheets and throwables re-measure on resize (ResizeObserver) and jump to their current rest; a resize mid-drag waits for the release.
- **Velocity on slow devices:** coalesced pointer events keep the 100 ms window dense; where a browser lacks them, the tracker still has one sample per frame.
- **Hybrid laptops:** a mouse drag works on sheets, swipes and throwables; pull to refresh ignores the mouse unless `mouse: true`.
- **Old browsers:** the runtime needs pointer events, the individual `translate` property and `setPointerCapture` (Chrome 104+, Safari 14.1+, Firefox 72+); the CSS file's grabber pill uses `color-mix()` (Chrome 111+, Safari 16.2+).

## Runtime reference

```
sheet(el, opts) → { index, offset, snapTo(i), open(i), close(), destroy() }
  snaps        visible sizes, smallest first: fractions of its own size (≤ 1) or px      [.18, .5, 1]
  start        snap index to begin at; −1 starts closed                                   0
  dismissible  adds the closed stop (index −1)                                             true
  edge         "bottom" | "top" | "left" | "right"                                         "bottom"
  handle       element or selector that starts drags (default the sheet)   ignore   selector that doesn't
  grabber      "[data-grabber]": click steps up, ↑ ↓ step, Escape closes
  onSnap(i), onClose()   data-snap on the element, --dp-open (0 → 1) for scrims and content

swipe(el, opts) → { dismiss(sign), reset(), destroy() }
  axis "x" | "y"   direction "both" | "left" | "right" | "up" | "down"   threshold .5 (of its size)
  onDismiss(sign)  [data-dismiss] button, Escape and Delete dismiss too; data-dismissed once gone

swipeActions(row, opts) → { open(side), close(), commit(side), offset, destroy() }
  content "[data-content]"   trays [data-actions="end" | "start"] of buttons
  slot 76 (px per action)    threshold .55 (of the row's width)   commit false: no full-swipe action
  onCommit(side, button)     the edge-most button is clicked when the row has left
  sets --dp-reveal, --dp-armed (0 → 1) and data-armed on the tray, data-open on the row; one row open at a time

pull(scroller, opts) → { refresh(), done(), busy, destroy() }
  content "[data-pull-content]"   threshold 72 (px shown)   hold threshold × .8   button   mouse false
  onRefresh()   return a promise, or call done()   --dp-pull (0 → 1 at the threshold), --dp-pull-px,
                data-armed, data-refreshing, aria-busy on the scroller

throwable(el, opts) → { index, position, moveTo(i), destroy() }
  within (default offsetParent)   inset 16   anchors ({ W, H, w, h, inset }) → [[x, y]…] (default corners TL TR BL BR)
  start 3   onSettle(i)   arrow keys move between anchors

every gesture   spring { response, damping }   rate (deceleration per ms)   mouse (default true)
                data-dragging while held; transition: none while the runtime moves it

math            spring(from, to, velocity, { response, damping }) → t(ms) → { value, velocity, done }
                decay(from, velocity, rate) → t → { value, velocity, done }      project(velocity, rate) → px
                rubber(over, dim, c)   unrubber(y, dim, c)   band(x, min, max, dim, c)
                tracker() → { add(t, x, y), velocity(t) → [vx, vy] px/s, reset() }
                glide(distance, velocity) → { duration, easing: "cubic-bezier(…)" }
                springEasing(distance, velocity, spring) → { duration, easing: "linear(…)" }   bezier(x1, y1, x2, y2)
constants       RATE { normal .998, quick .995 }   SPRING { sheet, throw, swipe }
clock           { now, frame, cancel, stamp }: replace to test or record frame by frame
```

## Checker reference

```
node scripts/check-drag-physics.mjs [dirs…] [options]
  --only <rules>   comma separated: pointer-events, touch-action, layout-drag, distance-only,
                   pointer-capture, keyboard, drag-transition, reduced-motion
  --json           machine-readable output
  --check          exit 1 when there are ✗ findings (CI, pre-commit)
```

It reads JS/TS, JSX/TSX, Vue, Svelte, Astro, HTML and CSS/SCSS/Less, and skips `node_modules`, build folders, dot-folders, tests, fixtures, stories and minified bundles. It finds drags written with pointer, touch and mouse listeners (addEventListener, React and Vue props, Svelte `on:`, jQuery `.on`), Motion's `drag`, use-gesture's `useDrag`, Hammer and interact.js; follows handlers passed by name to their function; sees touch-action in CSS (also in another stylesheet, matched by the classes the file uses), inline styles and Tailwind `touch-*`; knows velocity by name (`velocity`, `vx`, `project(`, `momentum`, `flick`…); and treats files that use this runtime, vaul, react-draggable, Swiper, Embla, Keen Slider and dnd-kit as handled for touch-action and capture. It is a regex heuristic, not a parser: it can't see listeners attached by a component library, it reads one release handler per file, and a `?` touch-action means the project sets it somewhere it couldn't connect to this element. Confirm each finding in context.
