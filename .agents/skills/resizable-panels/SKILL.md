---
name: resizable-panels
description: Make split panes and resizable sidebars feel like VS Code, Linear or Figma instead of a div with a mousemove listener — a 1 px divider with a 12 px hit area (24 px on touch) and a 2 px bar that appears after 120 ms of hover intent; a drag that follows the pointer 1:1 and writes sizes once per frame in requestAnimationFrame, never once per pointermove, with the container measured once at pointerdown; min and max sizes solved across the whole group so a pane at its minimum pushes its neighbour instead of overlapping it, and one fill pane that takes the slack; snap points (and the default size) that ease the edge on in 140 ms and hold it; sidebars that rubber-band 16 px past their minimum and then spring shut to a 52 px icon rail (or to nothing, like a drawer) once you pull past the halfway threshold, and spring open again when you pull back; one-way cursors at a hard limit; double-click to reset; Escape to cancel a drag; keyboard resizing with role="separator", aria-valuenow, aria-controls, arrows (8 px, Shift 40 px), Home/End and Enter to collapse; sizes and collapsed state that persist and restore before the first paint (a cookie for SSR); nested horizontal and vertical splits where proportional panes keep their share and sidebars keep their pixels; panels the window has no room for that close and come back; and collapse animations without reflow jank, where content is pinned at the panel's minimum, icons don't move and labels fade on a progress variable. Ships a zero-dependency runtime (panels() with a constraint solver, snapping, springs and persistence) with a CSS file, and a checker for the classic misses. Use when building or reviewing any IDE, editor, mail, chat, admin or design-tool layout with a sidebar, inspector, drawer, bottom panel, terminal, preview pane or split view, react-resizable-panels, shadcn Resizable, allotment, Split.js, splitpanes, react-split-pane or a hand-rolled splitter, and whenever the user says the sidebar "jitters", "lags behind the mouse", "is janky when resizing", "is hard to grab", "can be dragged to zero", "pushes the content off screen", "forgets its width", "flashes on load", "the text reflows while it collapses", "the drag stops over the iframe", "selects text while dragging", or asks for draggable dividers, collapsible sidebars, an icon rail, snap points, resizable inspectors or terminals, keyboard-accessible splitters, or remembered panel sizes.
---

# Resizable panels

Most split panes are a `<div>` with a `mousemove` listener. The divider is a 1 px line and its target is 1 px too, so you hunt for it. The handler sets React state on every move, re-rendering the editor, the list and the preview a few times a frame, and reads `getBoundingClientRect()` while it does. The sidebar has `transition: width 200ms` for its toggle, so during the drag it trails the pointer like taffy. Nothing stops it at zero, so it squeezes its labels into a column of single letters, or it stops at 200 px and just sits there while the pointer keeps going, with no hint that pulling further would close it. Collapse is a jump, or an animation that rewraps every line of the sidebar on every frame. The drag dies when the pointer crosses the preview iframe, highlights half the page's text on the way, and the width you chose is gone on reload, after a flash of the default. A screen reader hears nothing between the panes; a keyboard can't reach the divider at all.

This skill decides every one of those moments: **the edge is easy to take and follows the pointer exactly, once a frame; every limit is felt (a stop, a give, a snap, a spring) rather than hit; collapsing never moves the content inside; and the layout is the same after a reload, with a keyboard, and for a screen reader.**

## The behaviours

| Moment | What the panel does | Timing | Function |
| --- | --- | --- | --- |
| The pointer comes near a divider | A 12 px hit area takes it (24 px on touch); the 1 px line becomes a 2 px bar only if the pointer stays, so passing over doesn't flash it | bar in after **120 ms** intent, 150 ms `cubic-bezier(.23,1,.32,1)` | CSS |
| A divider is dragged | The edge follows the pointer 1:1. Moves are stored and applied once per frame; the container was measured once at pointerdown. A pane at its minimum pushes the next one; the fill pane takes the slack | one write per frame, no duration | `panels(group)` |
| The edge comes within 8 px of a snap point (or the default size) | It eases onto the point and holds while the pointer moves on; the bar turns blue while it holds; leaving the zone eases it back under the pointer | **140 ms** `cubic-bezier(.23,1,.32,1)` | `snapTo` |
| A sidebar is pulled past its minimum | It gives a little (at most 16 px, 1:2 at first) and its labels start to dim: pull more and it will close. Let go here and it springs back to the minimum | release: spring 300 ms response, damping 1 | `rubber` |
| …past the threshold (halfway from min to collapsed) | It springs shut to its rail (icons stay put, labels fade out in the first half) or to 0 like a drawer sliding under the frame; pulling back past the threshold springs it open | spring **380 ms** response, damping **0.86** (≈0.5% overshoot, settles in ~570 ms) | `spring` |
| A hard limit is reached (max, or a min that can't collapse) | The edge stops and the cursor turns one-way (`e-resize`, `w-resize`, `n-`, `s-`) | — | CSS + runtime |
| Double-click on a divider | The panel goes back to its default size (opening it if it was collapsed) | spring 420 ms response, damping 1 (~670 ms) | `reset(id)` |
| Escape during a drag | Everything goes back to where the drag started | spring 420 ms, damping 1 | runtime |
| Arrow keys, Home/End, Enter on a focused divider | ±8 px (Shift ±40 px), to the panel's min / max, collapse and reopen; aria-valuenow follows | steps ease **120 ms**; collapse uses the spring above | runtime |
| The window or the outer split changes size | Sidebars and inspectors keep their pixels, proportional panes keep their share, the fill pane takes the rest; panels with no room close (lowest priority first) and come back when there is room | instant (it follows the window) | `ResizeObserver` |

Out of scope here, and owned by sibling skills: off-canvas navigation drawers and sidebars the page slides over (sidenav), column resizing inside data tables (table-behaviors: its 8 px divider and guide line are the table-only version of this), drag gestures with velocity and throw (drag-physics), moving and aligning objects on a canvas (smart-guides), pan and zoom (canvas-navigation), sliding indicators in tabs and toggles (smooth-state), menus and popovers opening from their trigger (surface-morph), and focus order and roving focus across the app (focus-flow).

### Display sizes

On a cover video, a slide or a TV demo (rows over ~60 px tall on screen), slow every duration and spring response by about 1.5× (`panels(el, { slow: 1.5 })`) and hold still for a second between moves. Keep the easings and the damping.

## The style

- **Thin line, wide target.** The divider is a 1 px hairline at 8% of the text colour, taking 1 px of layout. Its hit area is a `::before` 12 px wide centred on it (24 px under `pointer: coarse`), stacked above both panes. Never make the visible line thick to make it grabbable, and never make the target as thin as the line.
- **Hover intent, then a bar.** The bar (2 px, 24% of the text colour, rounded) fades in only after the pointer has stayed 120 ms, so sweeping across a layout doesn't flicker the dividers. While dragging it shows at once and stays. It turns the focus blue while it holds a snap point and for keyboard focus (with a 3 px soft ring).
- **Once a frame, measured once.** On pointerdown: capture the pointer (`setPointerCapture`), read the container size and the zoom scale once, `preventDefault()` so nothing selects, set `data-rp-dragging` on `<html>` (one cursor everywhere, `user-select: none`, iframes `pointer-events: none`). On pointermove: store `clientX`, request a frame. In the frame: solve from the sizes at pointerdown plus the total delta (never incrementally, so nothing drifts), write `flex-basis` for the panels that changed. No layout reads in the loop, no React state per move: commit to state on pointerup.
- **Solve the group, not the panel.** Every panel has a min and a max (px or %); one pane is the fill (`flex: 1 1 0`) and takes whatever is left, with its own minimum. Moving a divider shrinks the nearest panel on one side down to its minimum, then the next one, and grows the nearest on the other side up to its maximum; the move is whatever both sides allow, so the divider never passes a neighbour and nothing overlaps.
- **Snap with a magnet, not a teleport.** Each panel's default size is always a snap point; add the useful ones (`data-snaps="340, 50%"`: the editor's 80 columns, half the column). Within 8 px, the edge eases onto the point in 140 ms and holds while the pointer moves on; outside, it eases back under the pointer in 140 ms. A jump of 8 px under the cursor reads as a glitch; an ease reads as a detent.
- **Felt limits.** At a max (or the min of a panel that can't collapse), the edge stops dead and the cursor turns one-way, as a native split view's does. A collapsible panel at its minimum gives instead: up to 16 px of rubber band (`16·(1 − 1/(0.55·x/16 + 1))` for x px of pull), its labels dimming with it. Let go in the band and it springs back to the minimum.
- **Collapse past a threshold, with a spring.** Past halfway from the minimum to the collapsed size (`data-collapse-at` to change it), the panel springs shut: to an icon rail (`data-collapsed-size="52"`) for navigation, to 0 for inspectors, drawers and bottom panels. Pulling a collapsed panel open past the same threshold springs it to its minimum and then follows the pointer; a smaller pull gives 10 px and stays shut. 8 px of hysteresis stops it flickering at the line. The spring is calm: 380 ms response, damping 0.86, about 0.5% overshoot, never bouncy.
- **Collapsing never reflows the content.** The content of a panel is pinned at the panel's minimum width (`.rp-pin`, `min-width: var(--rp-min)`) and the panel clips it (`overflow: clip`), so nothing rewraps as it shrinks. It stays attached to the panel's outer edge: a sidebar's icons sit 18 px from the window edge in both states, so they don't move at all on the way to a 52 px rail; an inspector slides out under the frame like a drawer. Labels fade on `--rp-open` (1 at the minimum and above, 0 collapsed), out in the first half of the travel, so a rail never shows half a word. Collapsed-to-0 panels become `inert` once shut; a rail stays usable, with tooltips on its icons.
- **No transition on a size that is dragged.** A `transition: width` (or Tailwind `transition-all`) on a panel makes every drag trail the pointer by its duration. The runtime animates collapse, reset and keyboard steps itself, frame by frame; if you keep a CSS transition for a toggle, turn it off while `[data-rp-dragging]` is set.
- **Double-click resets, Escape cancels.** Double-click puts the divider's panel back to its default size (and opens it if collapsed). Escape during a drag springs every panel back to where the drag began.
- **Pixels for chrome, proportions for content.** Sidebars, inspectors and terminals are in px and keep them when the window resizes; split editors and previews are in % and keep their share; the fill pane absorbs the rest. When the window can't fit every minimum, the fill pane gives to its own minimum, the others to theirs, then collapsible panels close from the end (`data-priority`: lower closes first) and reopen, in order, when there's room again.
- **Remembered, before the first paint.** Save sizes and collapsed state on pointerup, after keyboard steps settle (300 ms) and on every toggle, per layout id (`localStorage`, the user's settings, or a cookie). Restore before the first paint: the runtime reads storage synchronously when it starts; with server rendering, read the cookie on the server and render the saved `data-size` into the HTML so there is no flash of the default layout. A collapsed panel remembers the size it reopens to.
- **Nested splits are groups inside panels.** A vertical group (list over activity, editor over terminal) lives inside the fill pane of a horizontal one. Each group solves itself; a group whose container changes size re-solves in its `ResizeObserver` callback, before paint, so the inner divider never lags the outer drag.

## The look

The CSS file's defaults are Action's quiet foundation, written as tokens: a 1 px hairline at 8% of the text colour (`--rp-line`), a 2 px bar at 24% (`--rp-active`, 28% in dark), the focus blue for snaps and keyboard focus (`--rp-snap`, `--rp-focus`, from `--option-blue`), a 12 px hit area (`--rp-hit`), 120 ms hover intent (`--rp-intent`) and `cubic-bezier(.23,1,.32,1)` for colour changes (`--rp-out`). Every token reads a shadcn-style project variable first (`--foreground`, `--option-blue`, `--ease-out`), so a project that has them gets its own look with no edits. Dark mode follows a `.dark` class, or the system setting when the page has no theme class. Panels carry no colour of their own: sidebars a step off the surface (about 2% of the text colour), panes on the surface, the divider the only line between them.

## Keyboard and screen readers

- **Every divider is a separator.** `role="separator"`, `tabindex="0"`, `aria-orientation` (vertical between side-by-side panes), `aria-controls` pointing at the panel it resizes (the non-fill one), `aria-valuenow` that panel's share of the group 0–100, `aria-valuemin`/`max`, `aria-valuetext` ("Sidebar 240 pixels", "Sidebar collapsed") and a label ("Resize sidebar"). The runtime sets all of them and updates them as the size commits.
- **Keys.** Arrows move it 8 px (Shift 40 px) in the arrow's direction; Home and End take the panel to its minimum and maximum; Enter collapses a collapsible panel and reopens it where it was (or resets one that can't collapse). An arrow that would open a collapsed panel opens it. Also bind the app's own toggles (⌘B for the sidebar, ⌘⌥B or ⌘. for the inspector) to `toggle(id)`.
- **Focus stays put.** Collapsing a panel that holds focus moves focus to its divider (or the toggle), never to `<body>`; a panel collapsed to 0 is `inert`, so Tab skips it.

## Reduced motion

Under `prefers-reduced-motion: reduce` nothing springs or eases: collapse, reset, snaps and keyboard steps land at once, and the bar appears without fading. The drag still follows the pointer and every state still changes. The runtime checks `matchMedia` itself, because its motion is frame-driven and a CSS media query can't stop it.

## Workflow

### 1. Find what resizes like a prototype

```bash
node <this-skill>/scripts/check-resizable-panels.mjs src
```

It lists drag handles with no `role="separator"`, no `aria-valuenow` or no keys, drag handlers that write a width or set state on every pointermove (and read layout while they do), drags with no minimum or no maximum, layouts and panel groups that don't persist, panels with a CSS transition on the size they're dragged by, 1–4 px handles with no wider hit area, and drags that drop when the pointer outruns the handle, select text or die over iframes. `✗` is almost certainly a problem; `?` needs a look in context. `?` findings fold per file; `--all` lists each one. Read every finding before changing anything.

### 2. Write the layout sheet

Before touching code, write one line per panel: its id, px or %, default, min, max, snap points, whether it collapses and to what (a rail size or 0), which pane is the fill, its priority when space runs out, and where its size is saved. Then one line per divider: which panel it controls and its label. A three-pane app with a bottom panel is about eight lines. Anything left blank is a default the user will notice.

### 3. Bring in the runtime and the CSS, or set the library's options

If the layout uses react-resizable-panels or shadcn's Resizable, keep it and set what it offers: `minSize`, `maxSize`, `collapsible` with `collapsedSize` and `onCollapse`, `autoSaveId` (or a `storage` / cookie for SSR), and `defaultSize`; it already ships separator ARIA and keys. Add what it leaves out from this skill: the 12 px hit area and the intent-delayed bar in CSS, `--rp-open`-style label fades and pinned content (`min-width` on an inner wrapper), and no `transition` on the panels. For allotment, Split.js and splitpanes the same: set min sizes and a saved layout, and give Split.js's gutter a separator role and keys. For a hand-rolled splitter, or to get the snaps, rubber band and springs, copy `scripts/resizable-panels.js` and `scripts/resizable-panels.css` into the project (e.g. `src/lib/`) so it doesn't depend on this skill being installed. The JS is one ES module with no dependencies (about 27 KB of commented source, 9 KB gzipped).

```html
<div class="rp-group" data-orientation="horizontal" id="workbench">
  <aside class="rp-panel" data-id="sidebar" data-label="Sidebar" data-size="232" data-min="200" data-max="320" data-collapsible data-collapsed-size="52">
    <div class="rp-pin"><a class="nav"><svg>…</svg><span class="rp-fade">Inbox</span></a>…</div></aside>
  <div class="rp-handle"></div>
  <main class="rp-panel" data-id="main" data-fill data-min="380">
    <div class="rp-group" data-orientation="vertical">
      <section class="rp-panel" data-id="list" data-fill data-min="150">…</section>
      <div class="rp-handle"></div>
      <section class="rp-panel" data-id="activity" data-label="Activity" data-size="38%" data-min="140" data-max="70%" data-snaps="50%"><div class="rp-pin">…</div></section>
    </div></main>
  <div class="rp-handle"></div>
  <aside class="rp-panel" data-id="inspector" data-label="Inspector" data-size="272" data-min="240" data-max="400" data-snaps="340" data-collapsible><div class="rp-pin">…</div></aside>
</div>
```

```js
import { panels } from "./lib/resizable-panels.js";

const outer = panels(document.getElementById("workbench"), { id: "workbench", onCollapse: (id, shut) => track(id, shut) });
const inner = panels(document.querySelector("main > .rp-group"), { id: "workbench:main" });   // outer first, then nested
shortcut("mod+b", () => outer.toggle("sidebar"));
```

### 4. Wire it in React (and other frameworks)

Let the runtime own the sizes; React renders the panels once and never sets their width.

```jsx
import { panels } from "./lib/resizable-panels.js";

function Workbench({ layout }) {                       // layout: the saved sizes, read from a cookie on the server
  const outer = useRef(null), inner = useRef(null);
  useLayoutEffect(() => {                              // before paint: no flash of the default layout
    const a = panels(outer.current, { id: "workbench", onChange: sizes => saveCookie("workbench", sizes) });
    const b = panels(inner.current, { id: "workbench:main" });
    return () => { b.destroy(); a.destroy(); };
  }, []);
  return (
    <div ref={outer} className="rp-group" data-orientation="horizontal">
      <aside className="rp-panel" data-id="sidebar" data-size={layout?.sidebar ?? 232} data-min="200" data-max="320" data-collapsible data-collapsed-size="52"><div className="rp-pin"><Nav /></div></aside>
      <main className="rp-panel" data-id="main" data-fill data-min="380"><div ref={inner} className="rp-group" data-orientation="vertical">…</div></main>
      <aside className="rp-panel" data-id="inspector" data-size={layout?.inspector ?? 272} data-min="240" data-max="400" data-snaps="340" data-collapsible><div className="rp-pin"><Inspector /></div></aside>
    </div>
  );
}
```

- **Don't put `style={{ width }}` on panels** and don't keep the live width in state: read `onChange(sizes, { final: true })` (it fires on commit, not per frame) if other components need it.
- **Heavy panes** (Monaco, maps, charts, canvases) resize from their own `ResizeObserver`; let them re-layout per frame only if that is cheap, otherwise on the final `onChange`.
- **Vue and Svelte:** the same, with a template ref and `onMounted` / `onMount`; destroy on unmount.

### 5. Verify

- **Target.** Hover 6 px either side of each divider: the resize cursor appears; sweep across quickly: no bar flashes; stay: the bar fades in.
- **Drag.** Record a Performance trace while dragging: one layout per frame, no forced reflows in pointer handlers, no React commits until pointerup. The edge stays under the pointer.
- **Limits.** Drag past the max: it stops and the cursor turns one-way. Drag a collapsible panel past its min: it gives, dims, then springs shut past halfway; pull back: it springs open; let go in the band: back to the minimum. Drag a non-collapsible one past its min: it pushes the neighbour, then stops.
- **Snaps.** Drag slowly across a snap point: the edge eases on, holds, eases off; nothing jumps under the cursor.
- **Collapse.** Scrub the spring (record, or slow it with `slow: 10`): the icons in a rail don't move by a pixel, no label rewraps, the inspector's content slides rather than squeezes.
- **Keyboard and screen reader.** Tab to each divider, use arrows, Shift+arrows, Home, End, Enter twice; aria-valuenow follows; VoiceOver or NVDA reads the label, the role and the value (something like "Resize Sidebar, separator, 20%").
- **Reload and resize.** Reload: sizes and collapsed state are back with no flash (throttle the CPU to see one). Shrink the window below the sum of the minimums: panels close in priority order and reopen as it grows. In a nested split, drag the outer divider: the inner one keeps its proportion.
- **Hostile content.** Drag over an iframe and a text paragraph: the drag doesn't stop and nothing gets selected. Escape mid-drag puts it back.
- **Reduced motion.** Emulate it: everything still works and nothing animates.
- **Run the checker again** and report what is fixed and what is left as `?` on purpose.

State what you could not check (a real touch screen, Safari, a screen reader, a 120 Hz display), rather than implying it was.

## Edge cases

- **Popovers inside panels.** Panels clip (`overflow: clip`), so a menu positioned absolutely inside a sidebar gets cut at its edge. Portal menus, tooltips and the rail's labels to the body (or use the popover top layer); don't remove the clip.
- **Scrollbars beside a divider.** A pane's scrollbar sits under the hit area's half on that side. Keep 12 px, but pad the scroller 6 px from the divider, or use `scrollbar-gutter: stable` so the thumb isn't stolen.
- **RTL.** In `dir="rtl"` the first panel sits on the right. The runtime reads the group's direction at each pointerdown and keypress and flips the drag and the arrow keys to match what's on screen; if you write your own, flip by the visual direction, not the DOM order.
- **Touch and pens.** `touch-action: none` on dividers (in the CSS), 24 px targets on coarse pointers, and no hover intent there: the bar appears on pointerdown.
- **Very narrow screens.** Below ~720 px, a three-pane layout becomes one pane with the sidebar and inspector as overlays (sidenav's territory); don't keep dividers nobody can drag.
- **Many panels.** More than four panes in a row is a docking layout (dockview, FlexLayout); keep the same rules per divider, and save the whole tree.
- **Server rendering without a cookie.** If only `localStorage` is available, render the panels hidden until the runtime has run (`visibility: hidden` for one frame), rather than showing the default and jumping.
- **Animating to a size from code** (a "focus mode", opening the inspector on selection): use `resize(id, px)` or `expand(id)` so the same spring runs and the separator's value updates; don't set `flex-basis` by hand.
- **Old browsers.** The runtime needs `ResizeObserver` and pointer events (all evergreen browsers); `overflow: clip` falls back to `hidden` in Safari before 16, where a collapsing panel can scroll if its content is focused.

## Runtime reference

```
panels(group, opts) → controller            one .rp-group: its .rp-panel children, the .rp-handle between them (added if missing)
  id         localStorage key "rp:<id>" for sizes and collapsed state (omit: nothing is remembered)
  storage    any { getItem, setItem } (default localStorage; null to disable)
  orientation  "horizontal" | "vertical" (default: the group's data-orientation)
  snap 8 · step 8 · bigStep 40    px: snap distance, arrow step, Shift+arrow step
  slow 1     multiplies every duration and spring response (1.5 for display sizes)
  onChange(sizes, { final })      after every commit          onCollapse(id, collapsed)
  schedule, now                   the frame scheduler and clock (default requestAnimationFrame, performance.now)
controller   sizes · collapsed · dragging · resize(id, px, { animate }) · collapse(id) · expand(id, px?) · toggle(id)
             reset(id?) · flush() · destroy() · panels · handles · group
panelsAll(root, opts) → controller[]       every .rp-group under root, outer groups first

solve(items [{ min, max }], base [px], h, delta) → px[]   the constraint solver: divider after panel h moved by delta
snapTo(value, points, distance) → point | null
rubber(x, max = 16) → px                    the give past a limit
spring({ response, damping }) → { at(ms), duration }      SwiftUI-style damped spring, 0 → 1
springEasing(opts) → { duration, easing: "linear(…)" }    the same spring for CSS transitions
bezier(x1, y1, x2, y2) → t → value
constants    T { snap: 140, step: 120, intent: 120 } · SPRING { collapse: 380/.86, reset: 420/1, release: 300/1 }
             SIZES { snap: 8, step: 8, bigStep: 40, rubber: 16, give: 10, hysteresis: 8 } · OUT cubic-bezier(.23,1,.32,1)
Panel attrs  data-id data-size ("240" | "30%") data-min data-max data-fill data-collapsible data-collapsed-size
             data-collapse-at data-snaps ("320, 50%") data-label data-collapsed data-priority
Set by it    flex-basis · --rp-open (0 → 1) · --rp-min · data-rp-anchor (start | fill | end) · data-rp-collapsed · inert
             on handles: role aria-orientation aria-controls aria-label aria-value* tabindex data-rp-active data-rp-snapped data-rp-limit
             on <html> while dragging: data-rp-dragging ("col" | "row", "-start" / "-end" at a limit)
CSS hooks    .rp-group .rp-panel .rp-handle .rp-pin .rp-fade --rp-ink --rp-line --rp-active --rp-snap --rp-focus --rp-hit
             --rp-bar --rp-intent --rp-out
```

## Checker reference

```
node scripts/check-resizable-panels.mjs [dirs…] [options]
  --only <rules>   comma separated: separator, raf, min-size, persist, drag-transition, hit-area, capture
  --json           machine-readable output
  --check          exit 1 when there are ✗ findings (CI, pre-commit)
  --all            list every ? finding instead of folding them per file
```

It reads JS/TS, JSX/TSX, Vue, Svelte, Astro, HTML (Angular templates included) and CSS/SCSS/Less and `<style>` blocks, and skips `node_modules`, build folders, dot-folders, tests, fixtures, stories and minified bundles. It finds move handlers wherever they are bound (`addEventListener`, `useEventListener`, `onPointerMove`, `on:pointermove`, `@mousemove`, `(mousemove)`, `@HostListener`) and follows them one call deep within the file; it looks inside components defined in the repo for their `role="separator"`, and knows react-resizable-panels and shadcn Resizable (`minSize`, `autoSaveId`, `storage`, `onLayout`), allotment, Split.js, splitpanes and react-split-pane, Tailwind's `transition-all`, `cursor-col-resize` and `w-px` / `before:` classes. Drags of objects on a canvas or diagram are left out. It is a regex heuristic, not a parser: it can't see a clamp or a save that happens in another file or a store (those findings are `?`), it can't tell a size written in a scheduler it doesn't recognise, and library examples without `minSize` show up as `?` by design. Confirm each finding in context.
