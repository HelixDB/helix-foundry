---
name: surface-morph
description: Make surfaces open from where they came from and close back into it, so the eye never loses its place — dropdown menus, popovers, tooltips, selects and context menus that scale from their trigger with the right transform-origin computed from placement; dialogs and modals that grow out of the button that opened them; sheets and drawers that slide from their edge; a card that expands into its detail view and collapses back (shared element, FLIP, View Transitions API with a fallback); an image that grows into its lightbox; a one-line message composer that opens into a full composer in place. Exact timings and easings, durations by distance, faster exits, interruptible reversal, blur and opacity choreography, focus, inert and aria-modal, reduced motion. Ships a zero-dependency runtime (openFrom, morph, growInPlace, viewMorph) and a checker for the classic janks. Use when building or reviewing any menu, popover, tooltip, dialog, modal, sheet, drawer, lightbox, expandable card or chat composer, when something "pops in", "appears out of nowhere", "zooms from the middle", "scales from the center", "flashes", "snaps shut" or "disappears instantly", when the user asks for shared-element, container-transform, hero, FLIP, morph or "expand from the button" transitions, or for transform-origin on Radix, shadcn/ui, Base UI, Floating UI or Motion.
---

# Surface morph

Every surface in an interface comes from somewhere. A menu belongs to its button, a dialog to the action that asked for it, a detail view to the card you clicked, a full composer to the one-line box you were about to type in. Most products throw that away. The menu scales up from its own centre, so it seems to grow out of the air next to the button. The confirm dialog fades in at the middle of the screen. The card opens a page that has nothing to do with where the card was, and on Back the list is just there again. The tooltip pops out of a point with `scale(0)`. The composer jumps from one line to four and pushes the chat up in a single frame. On close, `display: none` removes it all at once, and focus falls to `<body>`. None of it is broken. The eye simply has to find its place again, every time.

This skill makes surfaces behave like they are attached to something: **open from the thing that opened it, close back into the same place, faster than it opened, and move only transform, opacity and clip-path.**

## The five motions

| Surface | Motion | Function |
| --- | --- | --- |
| Menus, popovers, selects, tooltips, hover cards | Scale from .96 (tooltips .98) at the point of the surface nearest the trigger, with opacity leading | `openFrom(trigger, surface)` |
| Dialogs and modals opened by a button | Grow out of the button's box into the dialog (container transform): one uniform scale plus a clip, the surface turns opaque early, the backdrop fades | `openFrom(button, dialog)` |
| Sheets and drawers | Slide in from the edge they are attached to; the backdrop fades | `openFrom(button, sheet)` |
| A card into its detail, an image into its lightbox | Shared element: the detail starts as the card's box and becomes itself; the card crossfades out under it and returns on close. Images cover-crop like `object-fit: cover`, with no crossfade | `morph(card, detail)` |
| A compact input into a full composer, a row into its editor | The element changes layout once; the runtime clips it from the old box to the new one, slides children that moved from their old place, and fades in the parts that only exist open | `growInPlace(el)` |

When a card's picture and title should travel on their own paths (the image stays one continuous image, the title flies to its spot in the header, an avatar becomes the large header avatar), morph each part to its counterpart with one shared `duration`: the panel from the card, the picture from the picture, the title from the title. Keep those parts siblings of the panel, not its children, so their transforms don't compound, and mark the rest of the detail `[data-reveal]` so it never crosses a part in flight.

Route changes, where the card is gone once the detail renders, use the View Transitions API: `viewMorph(card, update)`. Without the API it renders, then runs `morph()` from the rect the card had.

Out of scope here: sliding indicators in tabs, toggles and accordions, changing text, list items entering, leaving or reordering, skeletons and optimistic UI, and hover, press and focus states.

### Origin math

The origin is **the trigger's centre, clamped into the surface's box**, in the surface's own pixels. A menu under a button grows from its top edge, right below the button's centre. A submenu to the right of its item grows from its left edge at the item's height. A tooltip above its trigger grows from its bottom edge. A flipped placement (not enough room below, so it opens above) flips the origin with it, because the origin is measured after placement, not guessed from the requested side.

`origin(trigger, surface)` returns it. When there is no JavaScript, use the placement:

| Placement | `transform-origin` |
| --- | --- |
| `bottom-start` / `bottom` / `bottom-end` | `top left` / `top center` / `top right` (better: `<trigger centre x>px 0`) |
| `top-start` / `top` / `top-end` | `bottom left` / `bottom center` / `bottom right` |
| `right-start` / `right` / `right-end` | `left top` / `left center` / `left bottom` |
| `left-start` / `left` / `left-end` | `right top` / `right center` / `right bottom` |

Libraries already compute it, so use theirs: Radix `--radix-{dropdown-menu,popover,tooltip,select,hover-card,context-menu,menubar}-content-transform-origin` (Tailwind v4: `origin-(--radix-popover-content-transform-origin)`), Base UI `--transform-origin`. With Floating UI, its default positioning `transform` is kept: the runtime animates the separate `scale` and `translate` properties and adds the positioning offset back into the origin.

A dialog or sheet does not take a transform-origin: a dialog starts as the button's box, and a sheet starts off its edge.

### Timings and easings

These are the runtime's defaults. Use them as given; change them only for display sizes (below).

| Motion | Enter | Exit | Detail |
| --- | --- | --- | --- |
| Menu, popover, select | 200 ms, the spring (below) | 140 ms, `cubic-bezier(.4,0,.2,1)` | scale .96 → 1 from the origin; opacity 0 → 1 in the first 120 ms; its `[data-reveal]` rows follow (below); exit fades over the whole 140 ms |
| Tooltip | 140 ms, same | 98 ms, same | scale .98 → 1; a tooltip that opens within 300 ms of another one closing changes instantly (`duration: 0`) |
| Dialog from its button | D by distance, the spring | 0.7 D, `cubic-bezier(.4,0,.2,1)` | the box goes from the button's rect and radius to its own; the dialog is opaque by 25% of the move; on close it stays opaque until the last 40%; the backdrop fades over the whole move |
| Sheet, drawer | D by distance (its size) | 0.7 D | translate 100% → 0 from its edge; no scale, no fade on the sheet itself |
| Card → detail | D by distance | 0.7 D | detail opaque by 25%; the card fades out and blurs to 4px in the first 30%, and comes back over the last 45% of the close; the detail's `[data-reveal]` parts (meta, controls, buttons) arrive late and leave first, as in a composer |
| Image → lightbox | D by distance | 0.7 D | centre-anchored cover crop, no crossfade: the thumbnail hides at once and reappears as the image lands |
| Composer, grow in place | D by distance (min 240 ms) | 0.7 D | clip from the old box; moved children translate from their old place; `[data-reveal]` parts arrive like rows (below) |
| Rows inside any surface (`[data-reveal]`) | from 25% of the move, about 25 ms apart (squeezed so the last starts by 50%), each lasting 50% | gone in the first 35% | opacity 0 → 1 and a .3em lift; no blur, so text stays crisp |
| Reduced motion | 150 ms opacity | 100 ms opacity | nothing scales, slides, clips or blurs |

- **Durations by distance.** `D = clamp(240, 160 + 7·√d, 520)` ms, where `d` is how far the centre travels plus half the change in width and height, in CSS px. A composer growing by 90 px takes 240 ms, a card opening across a laptop screen about 380 ms, a lightbox from a thumbnail about 430 ms. Nothing that opens takes longer than 520 ms. `duration(a, b)` computes it.
- **Open on a spring, close quicker.** Openings use a critically damped spring, `x(t) = 1 − (1 + ωt)·e^(−ωt)` with ω = 9.2 over the duration, written as a CSS `linear()` curve (`ENTER`; `cubic-bezier(.2,.8,.2,1)` where `linear()` is missing). It leaves at zero speed, so the first frame never jumps, is half way at 18% of the time, and settles with no overshoot. Closings take 0.7 × the open on `cubic-bezier(.4,0,.2,1)` (`RETURN`), eased at both ends so a surface lands on its card instead of hitting it.
- **No snap at the end.** A clip that grows a surface meets its box exactly at 99.5% of the eased move, while the edge is all but still, and only then opens past it to let the shadow in; when the clip is dropped, nothing changes on screen.
- **Interruptible.** A close during an open (or an open during a close) starts from where everything is right now, never from the end state, and takes D × the share of the way it had covered (never under 20% of D). Double-clicking a menu button must not flash.
- **Display sizes** (cover videos, hero demos, UI drawn at 2× or more): the surfaces travel much further on screen than in a product, so slow every duration down by about 1.5× (1.4–1.6×), hold still for a second before and after each open and close, and let popovers start at .94 so the growth reads at thumbnail size. Keep the easings. Check it frame by frame: the visible box of the moving surface must have no frame that moves more than twice both of its neighbours.
- **Never bounce.** The spring is critically damped, never under-damped: no overshoot on surfaces: a menu that overshoots its size reads as a different size for a frame, and its text shimmers.

## The style

- **No surface ever scales from 0.** Small surfaces start at .96 (tooltips .98), never lower than .9. `scale(0)` makes a surface pop out of a point, and Tailwind's bare `zoom-in` and Svelte's `scale` default to 0, so set them explicitly.
- **Opacity leads, geometry follows.** A menu is fully opaque at 60% of its move, a dialog at 25%. A surface that is still half transparent while it grows looks like two things at once.
- **Blur only bridges a crossfade.** The outgoing card blurs to 4px while it fades, so the old and new layouts never read as a double exposure. Revealed rows only fade and lift. Never blur a whole large surface, its backdrop, or a popover: it costs a lot to paint and makes text look out of focus.
- **The backdrop only fades.** It never scales or slides. It fades over the whole move, so the page dims while the surface grows, not after.
- **Animate transform, opacity and clip-path only.** `translate` and `scale` (the individual properties, so the element's own `transform` keeps positioning it), `opacity`, `filter` for the small blur, and `clip-path: inset()` for size. Never `top`, `left`, `width`, `height` or `margin`: they lay out the page on every frame, and everything near the surface moves with it. The layout changes once, at the start of an open or at the end of a close; the clip hides it.
- **Text never stretches.** A morph uses one uniform scale and crops the rest with a clip, so letters keep their shape at every frame. A non-uniform `scale(sx, sy)` on a container with text is always wrong.
- **Give growing surfaces an inset ring.** Draw the edge with `box-shadow: inset 0 0 0 1px` or background contrast. The clip cuts outside shadows and borders on the edges that move; an inset ring survives on every edge that doesn't.
- **Close into where it is now.** The runtime measures the trigger again when the surface closes, so a card that scrolled while its detail was open still receives it. If the trigger is gone or off screen, the surface shrinks to .96 and fades in place instead of flying somewhere stale.
- **One surface moves at a time.** Opening a submenu doesn't re-animate the parent; closing a dialog doesn't animate the menu that opened it. Escape and outside clicks close only the top surface.
- **Composers grow, they don't jump.** At rest a composer is one line: attach on the left, the field, send on the right. Clicking in opens it in place. The field moves to its own row, the tools appear on the row below, and send stays in its corner. It grows over the content (anchored to the bottom edge, positioned over the conversation) instead of pushing the conversation up. It closes when it's sent or emptied and blurred, never while text is in it.

## Focus and screen readers

The runtime does all of this; when you build it with a library or by hand, keep the same rules.

- **Focus moves in at the start of the enter**, not after it, so the user can type at once. It moves with `preventScroll: true`: scrolling a surface that is still scaled into view jumps the page. Dialogs focus their `[autofocus]` element or the first focusable one; menus and listboxes their first item; popovers and tooltips leave focus on the trigger.
- **Focus returns to the trigger** when the exit starts, unless the user has already put it somewhere else. Safari does not focus a clicked button, so "the last focused element" is not good enough: remember the trigger itself. A native `<dialog>` restores focus to whatever was focused before `showModal()`; the runtime overrides that to the trigger.
- **Modal means inert.** Prefer `<dialog>` with `showModal()`: top layer, `::backdrop`, the page inert, Escape fires `cancel`. A custom modal gets `role="dialog"`, `aria-modal="true"`, and `inert` on everything outside it. `aria-modal` alone tells a screen reader where the dialog is, but Tab still walks out into the page behind.
- **`aria-expanded` on the trigger** (true while open, false from the start of the exit), `aria-haspopup="menu"` for menu buttons, `aria-controls` when the surface is not next to the trigger.
- **Closed means hidden**, not transparent: the `hidden` attribute, a closed `<dialog>` or a closed `[popover]`. A surface at opacity 0 is still read aloud and can still take Tab.
- **Escape closes the top surface** and runs its exit. Tooltips also close on Escape without moving focus (WCAG 1.4.13). A click outside a non-modal surface closes it; a click on its own trigger toggles it, never closes and reopens it.
- **The detail of a card is a dialog** when it opens over the list (`role="dialog"`, `aria-modal`, a labelled heading). When it replaces the page, it is a navigation: the URL changes, focus goes to its heading, and Back runs the morph in reverse.

## Reduced motion

Under `prefers-reduced-motion: reduce` every function crossfades: the surface fades in over 150 ms and out over 100 ms in its final place, the backdrop fades with it, `growInPlace` changes layout at once and fades in only the revealed parts, and `viewMorph` skips the View Transition and fades the new view in. Nothing scales, slides, clips or blurs. The change itself still happens; motion is removed, the state is not.

CSS `@media (prefers-reduced-motion: reduce)` does not stop `el.animate()`. Any surface animation written by hand needs its own `matchMedia("(prefers-reduced-motion: reduce)")` check, and Tailwind classes need `motion-reduce:` variants.

## Workflow

### 1. Find the janks

```bash
node <this-skill>/scripts/check-surface-morph.mjs src
```

It lists popovers, menus and tooltips that scale with a centred or default transform-origin, entrances from `scale(0)` (including Tailwind's bare `zoom-in` and Svelte's default `scale`), dialogs that only fade in, surfaces that animate in but vanish in one frame (`display: none`, unmounting with `&&`, `@starting-style` without `allow-discrete`, Motion without `AnimatePresence`, Svelte `in:` without `out:`), animated `top`/`left`/`width`/`height`, custom dialogs that never move or return focus, and motion with no reduced-motion path. `✗` is almost certainly a problem; `?` needs a look in context. Read each finding before changing anything.

### 2. Map each surface to its motion

For each finding, and each surface the user asked about, pick a row of the table above: what opens it, and where it should come from. A menu comes from its button, a dialog from the button that asked for it, a sheet from its edge, a detail from its card. A dialog nobody clicked open (a session timeout, a forced update) has no origin; it fades and scales from .96 at the centre, which is the only honest place for it.

### 3. Bring the runtime in, or use the library's hooks

If the project uses Radix, shadcn/ui, Base UI or Headless UI for its menus and dialogs, keep them, and set their transform-origin variable, the scale (`zoom-in-96`, not `zoom-in`), the exit (`data-[state=closed]:animate-out`, faster than the enter) and `motion-reduce:` variants. If it uses Motion, give each popover a `style={{ transformOrigin }}` from `origin()` and use `layoutId` for card → detail, with these durations. For everything else, copy `scripts/surface-morph.js` into the project (for example `src/lib/surface-morph.js`), so the app doesn't depend on this skill being installed. It is one ES module with no dependencies, about 19 KB of commented source and 7.3 KB gzipped, and it works with any framework.

```js
import { openFrom, morph, growInPlace, viewMorph } from "./lib/surface-morph.js";

button.addEventListener("click", () => menuHandle?.open ? menuHandle.close() : (menuHandle = openFrom(button, menu)));
openFrom(newButton, dialogEl);                              // <dialog>: showModal, grows out of the button
const detail = morph(cardEl, detailEl, { backdrop: scrimEl }); // detail.close() collapses it into the card
morph(thumbImg, lightboxImg);                                // an <img> inside a closed <dialog>: cover crop, centre anchor
composer.addEventListener("focusin", () => growInPlace(composer, { open: true }));
viewMorph(cardEl, async () => { await router.push(`/trips/${id}`); return document.querySelector("[data-hero]"); });
```

The surface starts hidden (`hidden`, a closed `<dialog>`, or a `[popover]`). For a native `[popover]`, prefer `popover="manual"` and let the runtime handle Escape and outside clicks; with `popover="auto"`, the runtime keeps the element painted through the browser's light dismiss until its exit lands.

CSS-only popovers, where there is no script: use `@starting-style` and keep the exit by transitioning `display` and `overlay` with `allow-discrete`.

```css
[popover] { transform-origin: top left; opacity: 0; scale: .96;
  transition: opacity 140ms cubic-bezier(.4,0,.2,1), scale 140ms cubic-bezier(.4,0,.2,1),
              display 140ms allow-discrete, overlay 140ms allow-discrete; }
[popover]:popover-open { opacity: 1; scale: 1; transition-duration: 200ms, 200ms, 0s, 0s; transition-timing-function: cubic-bezier(.2,.8,.2,1); }
@starting-style { [popover]:popover-open { opacity: 0; scale: .96; } }
@media (prefers-reduced-motion: reduce) { [popover] { scale: 1; } }
```

### 4. Wire it in React (and other frameworks)

The surface stays mounted and hidden; the runtime shows and hides it. Call it from a layout effect, and let `onClose` tell React when Escape or an outside click closed it.

```jsx
function Menu({ open, setOpen, triggerRef, children }) {
  const ref = useRef(null), h = useRef(null);
  useLayoutEffect(() => {
    if (open) h.current = openFrom(triggerRef.current, ref.current, { onClose: () => setOpen(false) });
    else h.current?.close();
  }, [open]);
  return <div ref={ref} role="menu" hidden>{children}</div>;
}

function Composer() {
  const ref = useRef(null);
  const grow = open => growInPlace(ref.current, { open });
  return (
    <form ref={ref} onFocus={() => grow(true)} onBlur={e => !e.currentTarget.contains(e.relatedTarget) && !e.currentTarget.elements.text.value && grow(false)}>
      <AttachButton /><textarea name="text" rows={1} /><div data-reveal><Tools /></div><SendButton />
    </form>
  );
}
```

- **Never mount a surface with `&&`.** An element that unmounts on close cannot animate out. Keep it mounted with `hidden`, or use a presence wrapper (Motion's `AnimatePresence`, Radix `forceMount` plus `data-state`) that waits for the exit.
- **Don't let React own the attributes the runtime sets.** Render `hidden` once and don't bind it to state; the runtime toggles it (and `data-open` for `growInPlace`, `aria-expanded` on the trigger). React only updates attributes whose props change, so a constant `hidden` is safe.
- **StrictMode runs effects twice:** a second `openFrom` on an open surface returns the same handle and does nothing.
- **Routes:** for a detail page, call `viewMorph` around the navigation; with React Router or Next.js, the `update` callback awaits the navigation and returns the new hero element.
- **Vue / Svelte:** the same pattern. Use a template ref and `watch`, or `bind:this` with `$effect`. In Svelte, `in:`/`out:` transitions are fine for simple fades when you pass `start: 0.96` to `scale` and keep `out:` shorter than `in:`.

### 5. Verify

- **Scrub it.** Every call returns its `Animation` objects. Pause them and step `currentTime`: `h.animations.forEach(a => { a.pause(); a.currentTime = 0; })`. At 0 a menu's point under the trigger is where it ends up, a dialog's visible box is exactly the button's box, and a detail's is exactly the card's. Check 0%, 25%, 50% and 100%.
- **The origin point stays still.** Read the surface's rect at 0 and at 50%: the edge facing the trigger must not move.
- **Interrupt it.** Open and close quickly, 50 ms apart, ten times. Nothing may jump, flash or end in the wrong state, and closing a half-open surface must be shorter than closing a full one.
- **Keyboard.** Open with Enter, Tab around (it must stay inside a modal), close with Escape: focus is back on the trigger. In a screen reader, the trigger announces expanded and collapsed.
- **Scroll while open**, then close: it collapses into where the card is now.
- **Reduced motion:** emulate it (DevTools → Rendering) and confirm only opacity changes, and every surface still opens, closes and returns focus.
- **Run the checker again** and report what is fixed and what is left as `?` on purpose.

State what you could not check (a real screen reader, Safari or Firefox, a touch device), rather than implying it was.

## Edge cases

- **Positioned with transforms** (Floating UI's default `transform: translate(…)`, a centred `translate: -50% -50%`): the runtime animates the separate `scale`/`translate` properties and accounts for both. A surface that is itself rotated or scaled by its own CSS is not supported; wrap it.
- **Clipped by an ancestor:** a surface inside `overflow: hidden` gets cut while it grows. Put dialogs, popovers and lightboxes in the top layer (`<dialog>`, `[popover]`) or a portal.
- **Shadows during a morph:** `clip-path` cuts outside shadows and borders while the box grows; they return when it lands. Use an inset ring; keep large outside shadows soft and low-alpha.
- **Different aspect ratios** (a square thumbnail into a 16:10 photo): `morph` covers the small box with the big one and crops the centre, like `object-fit: cover`. Cards line up best when the card's image and the detail's image share an aspect ratio.
- **The trigger disappears** (a row deleted from its menu, a card filtered out while its detail is open): the close shrinks the surface to .96 and fades it in place, and focus goes to the trigger only if it is still connected; otherwise move it to the list yourself.
- **Nested surfaces:** Escape and outside clicks close the top one only; a submenu's origin is its parent item. When a parent closes, close its open children first with `duration: 0`, so only one surface moves.
- **Hover cards and tooltips on touch:** they open on long-press or focus, never on tap-and-hold of a link; the same origin rules apply.
- **View Transitions are not interruptible:** a second transition skips the first. Use `morph` for anything the user can reverse mid-flight (overlays, lightboxes); keep `viewMorph` for navigations. Each `view-transition-name` must be unique on the page at the moment of capture. For multi-page sites, `@view-transition { navigation: auto; }` plus the same names on both pages does the same with no script.
- **Large lightboxes in Safari:** `clip-path` animation is not composited there; at full-screen sizes it can drop frames. Keep D near the low end, or crossfade the backdrop only.
- **A composer with text in it** never closes on blur; it closes on send (after the message is in the list) or on Escape when empty. Its own auto-grow while typing (`field-sizing: content`) is layout, per keystroke, and that's fine.
- **Old browsers:** the runtime needs the Web Animations API, individual transform properties, `clip-path: inset()` and `inert` (Chrome 102+, Safari 15.5+, Firefox 112+). Below that, surfaces open and close without motion.

## Runtime reference

```
openFrom(trigger, surface, opts) → handle
  surface    hidden element, closed <dialog>, or [popover]; dialogs/aria-modal grow from the trigger,
             edge-attached surfaces slide (sheets), everything else scales from origin()
  scale      .96 (tooltips .98)       edge   "left|right|top|bottom" to force a sheet
  modal      default: <dialog> or aria-modal="true"      backdrop   an element to show and fade
  focus      default: modal, menu, listbox               dismiss    true: Escape and outside clicks
  onClose    called when a close starts (by the app, Escape or an outside click)
  reveal     "[data-reveal]": rows inside that fade and lift in after the surface

morph(from, to, opts) → handle
  from       the card / thumbnail (or a DOMRect when it is gone)
  to         the detail at its final place (hidden, or inside a closed <dialog>)
  anchor     "top" (cards) | "center" (default for <img> → <img>)    blur 4    reveal "[data-reveal]"
  backdrop, focus, dismiss, onClose as in openFrom

growInPlace(el, opts) → handle
  open       true | false (default: toggle)    attr "data-open"    reveal "[data-reveal]"    items el.children

viewMorph(from, update, opts) → ViewTransition | handle
  update     renders the new view and returns its hero element (may be async)    name "sm-morph"

handle       { open, animations, finished, close(opts), toggle(opts) }
every call   duration (ms; 0 changes state in place), easing
helpers      origin(trigger, surface) → "Xpx Ypx"    duration(rectA, rectB) → ms
constants    ENTER the spring as linear(…) (cubic-bezier(.2,.8,.2,1) without linear())   RETURN cubic-bezier(.4,0,.2,1)
```

## Checker reference

```
node scripts/check-surface-morph.mjs [dirs…] [options]
  --only <rules>   comma separated: origin, scale-zero, dialog-fade, no-exit,
                   layout-anim, focus-return, reduced-motion
  --json           machine-readable output
  --check          exit 1 when there are ✗ findings (CI, pre-commit)
```

It reads JS/TS, JSX/TSX, Vue, Svelte, Astro, HTML and CSS/SCSS/Less, and skips `node_modules`, build folders, dot-folders, tests, fixtures, stories and minified bundles. It knows transform-origin set in CSS, through Tailwind `origin-*` (also in `@apply`) and library variables; exits through `allow-discrete` (also in shared mixins), closing states, `animate-out`, `AnimatePresence` and Svelte `out:`; focus handled by Radix, Headless UI, Base UI, React Aria, Ariakit, focus-trap, native `showModal()` and others; reduced motion through CSS, `matchMedia`, Motion's `useReducedMotion` and Tailwind's `motion-reduce:`. Full-screen wrappers that fade while an inner box moves are not reported as dialogs that fade. It is a regex heuristic, not a parser: it misses surfaces styled far from where they render, and it can flag a centred zoom on a dialog nobody clicked open. Confirm each finding in context.
