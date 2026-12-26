---
name: marquee-select
description: Make drag-to-select feel like a desktop app instead of a demo — marquee (lasso, rubber-band, box) selection in photo and file grids, file lists, tables of cards, kanban boards and design canvases; a drag from empty space that starts only after 4 px, draws one box with a 1 px edge over a soft 10% fill in the selection colour on device pixels, and lights items up live as the box touches them (intersect, as in Finder and Figma) or only when it holds them whole (contain, with Alt held), letting them go again the moment the box shrinks off them; autoscroll near the view's edges from its own frame loop, so it keeps going while the pointer holds still, in a 24–56 px band whose speed rises with the square of depth from 40 to 600 px/s at the edge and on to 2400 px/s past it, eased in over 200 ms, armed only toward an edge the drag moved to, and never past the end of the content; Shift to add a second region, Cmd (Ctrl off a Mac) to flip what the box covers, keys that answer mid-drag without a move, and Escape that puts the selection back; a live count chip beside the pointer that flips away from the edges, and a bulk bar that slides in while its count rolls; plain, Shift and Cmd/Ctrl clicks with an anchor, and a press on a selected item that keeps the group so it can be dragged; keyboard parity with one tab stop, arrows by row and column, Shift+arrows that extend from the anchor in reading order, Cmd/Ctrl+arrows that move focus only, Space, Cmd/Ctrl+A that never selects the page's text, and Escape; aria-multiselectable, aria-selected and one polite announcement when the selection settles; pointer capture so the drag survives leaving the view, no text selection or native image drag while it runs, content coordinates so the box stays pinned to what scrolls, and fast hit-testing — rects read once per drag into a sorted index, a binary search per frame, only the items that changed repainted — that works with virtualized lists by geometry instead of DOM nodes, on canvases with world coordinates, and under CSS zoom. Ships a zero-dependency runtime (marquee with intersection, autoscroll and modifiers, plus hit, index, gridRects, speed and autoscroll on their own) with a CSS file, and a checker for the classic misses. Use when building or reviewing a photo library, a file manager or Drive-style browser, an asset or media grid, a list or table that selects many rows by dragging, a kanban or board, a whiteboard or design-tool canvas, Selecto / react-selecto, DragSelect, Viselect (@viselect), @air/react-drag-to-select or a hand-rolled selection box, and whenever the user says drag-select "feels janky", "lags with a lot of items", "doesn't scroll when I drag to the bottom", "stops scrolling unless I wiggle the mouse", "selects the wrong items after scrolling", "the box drifts", "items stay selected when I drag back", "Shift doesn't add", "Cmd/Ctrl doesn't work", "selects all the text on the page", "a click draws a tiny box", "the drag breaks when I leave the window", "can't select with the keyboard", "Cmd+A selects the whole page", or asks for marquee, lasso, rubber-band or box selection, drag to select, select by dragging, multi-select in a grid, a selection rectangle, selection count, or a bulk-action bar.
---

# Marquee select

Most drag-to-select is a rectangle that follows the mouse and nothing else decided. It appears on every click, as a 0 × 0 box that clears the selection. It selects the file names' text along with the files. It asks every one of four hundred thumbnails for `getBoundingClientRect()` on every mousemove, so the box stutters behind the pointer. Drag to the bottom of the view and nothing scrolls, so the photos below the fold can't be reached; or it scrolls only while you wiggle the mouse, because the scroll lives in the move handler. Once it does scroll, the box's start corner slides off the photo it started on, because the box is in screen coordinates and the content isn't. Overshoot by one row and drag back, and that row stays selected. Shift starts a new selection instead of adding one. Leave the window and the drag is stuck on. Nothing about any of it works from the keyboard, and Cmd+A selects the whole page. None of this shows in a screenshot. In use, it feels like a prototype.

This skill decides every one of those moments: **the box is pinned to the content and decides every item live from where the drag began (so it gives back what it no longer covers), the view scrolls itself near its edges at a speed set by how deep the pointer is, the modifiers mean what they mean in Finder and Figma, and the keyboard can do all of it.**

## The behaviours

| Moment | What the view does | Numbers | Function |
| --- | --- | --- | --- |
| Press on empty space and move | Nothing until the pointer is **4 px** from where it went down; then one box from that first point to the pointer, the view's text unselectable, pointer captured | box fades in **120 ms** `cubic-bezier(.23,1,.32,1)` | `marquee(el)` |
| The box passes over items | Items light up as the box touches them and go out as it leaves them: every frame recomputes from the selection at drag start | tint in **120 ms**, out 160 ms `cubic-bezier(.23,1,.32,1)`; a tile's thumbnail insets to 90% in 180 ms `cubic-bezier(.65,0,.25,1)` | `marquee` |
| Alt is held | Only items wholly inside the box count (or, in `mode: "contain"`, Alt flips back to touching) — at once, without a move | — | `hit(rect, box, mode)` |
| Shift / Cmd (Ctrl off a Mac) is held | Shift: union with the selection at drag start (a second region). Cmd/Ctrl: what the box covers flips. Neither: replace. Read on every frame and every keydown/keyup | — | `marquee` |
| The pointer nears an edge of the view | The view scrolls toward it from its own frame loop, while the pointer holds still; the box stretches with it | band `clamp(24, 15% of the view, 56)` px; speed `40 + 560·p²` px/s (p = depth / band), 600 px/s at the edge, `600 + 1800·min(1, out/200)` past it; ramp **200 ms** smoothstep | `speed(d, zone)`, `autoscroll(sc)` |
| A count rides with the pointer | A 22 px pill, 14 px right of and 18 px below the pointer; left of it near the right edge, above it near the bottom | in 120 ms from 90% scale, out 120 ms | `chip` |
| The pointer is released | The box fades; the selection stays; the bulk bar slides up while its count rolls; "12 selected" is announced once | box out **160 ms** `cubic-bezier(.4,0,1,1)`; bar in **240 ms** from 24 px below `cubic-bezier(.2,0,0,1)`, out 160 ms; count 220 ms `cubic-bezier(.65,0,.25,1)`; announce after 400 ms | `bar`, `roll` |
| Escape mid-drag | The drag ends and the selection goes back to what it was at pointerdown | — | `cancel()` |
| A click | On empty space: clears (without Shift or Cmd/Ctrl). On an item: selects it alone; Shift selects the range from the anchor; Cmd/Ctrl toggles it. A press on an already selected item keeps the group (it may be dragged) and collapses on release | — | `click` |
| Keys | One tab stop. Arrows move and select (up and down by row in a grid), Shift+arrows extend from the anchor in reading order, Cmd/Ctrl+arrows move focus only, Space toggles, Cmd/Ctrl+A selects all, Escape clears | — | `keyboard` |

Out of scope here, and owned by sibling skills: moving the selected items once they are picked (drag-physics: the press on a selected item here only keeps the group for it), snapping and alignment guides while objects move (smart-guides), pan, zoom and the minimap of a canvas (canvas-navigation: a canvas marquee here pans through its `scroll` hook), the checkbox column, shift-click ranges and bulk bar of data tables (table-behaviors: this skill is the drag across them), rows leaving after a bulk delete (list-motion's `exit()`), edge fades on the scroller (scroll-craft's `edges()`), the bar's count roll in general (text-motion: this is the small version), and focus rings in general (focus-flow).

### Display sizes

On a cover video, a slide or a TV dashboard (tiles over ~250 px on screen), slow every duration by about 1.5× and the autoscroll ramp with them, and pick the pointer's depth for a calm scroll of about one row a second. Keep the easings. A tile lights up in ~180 ms; the bar slides in ~360 ms.

## The style

- **Start from empty space, after 4 px.** The marquee begins on a press that isn't on an item, a control (`a`, `button`, `input`, `label`, `[data-ms-stop]`…) or the scrollbar, with the primary button of a mouse or pen. Nothing is drawn until the pointer is 4 px away; the box then runs from the press point, not from where the threshold was crossed. A press that never moves 4 px is a click: on empty space it clears the selection (unless Shift or Cmd/Ctrl is held). In a dense grid, the gaps and the padding are empty space; in a list whose rows fill the width, keep the row's own hit area to its content cells (name, kind, size), as Finder does, so the right side of a row starts a marquee.
- **One box, crisp and quiet.** A 1 px edge in the selection colour at 55% (70% on dark) over a 10% fill (16% on dark), a 3 px radius, drawn above the items with `pointer-events: none`. It is one element moved with `transform` and sized in px, rounded to device pixels so its edges never blur, with `contain: strict` so its layout touches nothing else. Never an outline on a full-size overlay, never a canvas redraw of the whole view, never a dashed line (that's a marching-ants crop, not a selection).
- **The box lives in the content.** Keep the start point in content coordinates: `(clientX − view.left) / k + scrollLeft`, the same for y, where `k` is client px per layout px (1 unless a CSS zoom or a scale surrounds the view). Draw the box inside the scrolled element, so a wheel scroll mid-drag moves it with the items on the same frame. Clamp it to the content's size, or a box dragged past the end grows the scroll area and autoscroll never ends.
- **Every frame decides every item again.** Keep `base`, the selection when the drag began. Per frame, `hits` is what the box covers now and each item's state is `f(base.has(k), hits.has(k))`: replace → in the box; Shift → in base or in the box; Cmd/Ctrl → in base XOR in the box. So drag past a row and back and it lets go again, and pressing Shift mid-drag brings the old selection back at once. Only keys whose hit changed can change, so the frame costs the items at the box's edges, not the whole selection; when the modifier changes, every key the drag has touched is decided again.
- **Touching, or held whole.** The default is intersect: any overlap selects, as in Finder, Explorer, Google Photos and Figma. Alt switches to contain for as long as it's held: only items wholly inside count, which is how you pick the small objects inside a crowded area without the big one behind them. Tests are on the item's own box (`hitBox` for a thumbnail inside a padded tile), strict on edges: a box that only touches an edge selects nothing.
- **Hit-testing never reads the layout per move.** When the drag starts, read every item's rect once, in one batch with no writes in between, convert it to content coordinates (scrolling doesn't change those), and keep the rects sorted by top. Per frame, binary-search the first rect that can reach the box's top and test until rects start below its bottom: 10,000 items cost about 1–3 µs a query. Moves are coalesced to one frame (`requestAnimationFrame`), and only the items whose state changed are repainted (`data-selected`, `aria-selected`). Never `getBoundingClientRect()` or `offsetTop` on every item in a move handler, never `querySelectorAll` per move, never a framework re-render of the whole grid per pixel.
- **Autoscroll from a frame loop, by depth.** The band is 15% of the view's size, at least 24 px and at most 56 px. Inside it the speed is `40 + 560·p²` px/s where `p` is how far in (0 at the band's inner line, 1 at the edge): slow and precise near the line, 600 px/s at the edge. Past the edge (the pointer is captured, so it keeps reporting) it rises linearly to 2400 px/s at 200 px out. It eases in over the first 200 ms (smoothstep) so crossing the band doesn't jolt the view, is time-based (`v · dt`, dt capped at 34 ms) so 60 and 120 Hz scroll alike, moves in whole device pixels and carries the rest (browsers keep fractional scroll offsets), so a slow scroll glides instead of stepping every third frame, stops at the content's ends, and runs from its own `requestAnimationFrame` loop that keeps going while the pointer is still in the band. It arms an edge only once the drag has moved toward it, so a drag that starts beside the top edge doesn't scroll up on its own. The loop stops when there is nothing to do.
- **Modifiers mean what they mean everywhere.** Shift adds, Cmd on a Mac and Ctrl elsewhere toggle (Ctrl-click on a Mac is the context menu), Alt holds whole. They are read on every frame and on every keydown and keyup during the drag, so the selection answers the key without a pointer move. Escape ends the drag and restores `base`.
- **A count beside the pointer.** While the box is drawn, a 22 px pill in the selection colour shows the selection's live size in 12 px/600 tabular figures, 14 px right of and 18 px below the pointer. Near the right edge it sits left of the pointer and near the bottom above it, so the autoscroll band never hides it. It appears with the first item (120 ms from 90% scale) and leaves on release. It's `aria-hidden`; the announcement does the talking.
- **The bulk bar arrives on release.** Not during the drag (the chip is the count while the pointer works). A floating dark pill over the bottom of the frame: "12 selected", the bulk actions, a clear button. It slides up 24 px in 240 ms and its number rolls in its slot while the slot's width eases; out in 160 ms. It never pushes the grid.
- **Clicks have an anchor.** A plain click selects one item and sets the anchor; Shift-click selects anchor-to-item in reading order, keeping what Cmd/Ctrl-clicks added before the anchor was set; Cmd/Ctrl-click toggles one and moves the anchor. A press on an item that is already selected doesn't collapse the selection on pointerdown (the user may be about to drag the group); it collapses on a click that didn't move. Double-click or Enter opens.
- **Nothing else moves under the pointer.** While the drag is live the view gets `user-select: none` (and the press is `preventDefault()`ed and `selectstart` cancelled), so file names don't highlight; images carry `draggable="false"` and `-webkit-user-drag: none`, so a press on a thumbnail's edge never lifts a ghost image; the pointer is captured, so leaving the view, or the window, keeps the drag alive and a release outside ends it.
- **Selected items change state, not size.** A selected tile tints (8% of the selection colour, 11% on dark), its thumbnail insets to 90% with a slightly larger radius, and its check badge fills; a row tints; a canvas object gets a 1.5 px outline outside its edge. Nothing reflows, so the hit rects read at drag start stay true for the whole drag.

## The look

The CSS file's defaults are one quiet, neutral foundation with one colour, the selection blue (`--ms-accent`, reading `--option-blue`): the box's 10% fill and 55% edge, a selected tile's 8% tint, a 20 px check badge (a white ring at rest, the blue filled with a white check when selected), the 22 px count chip, the 2 px focus ring. Tiles have a 6 px padding inside a 10 px radius, 4:3 thumbnails with an 8 px radius and a 1 px inner hairline at 8% of the text colour, 13 px/500 names on 18 px lines and 12 px muted meta in tabular figures. Rows are 36 px with an 8 px radius. The bulk bar is a floating dark pill with a soft shadow in both themes, the same as table-behaviors'. Highlights ease on `cubic-bezier(.23,1,.32,1)`, things that move on `cubic-bezier(.65,0,.25,1)`.

Every token reads a shadcn-style project variable first (`--foreground`, `--muted-foreground`, `--background`, `--option-blue`, `--radius`, `--ease-out`), with this foundation as the fallback, so a project that has them gets its own look with no edits. Override any `--ms-*` to go further. Dark mode follows a `.dark` class (or the system setting when the page has no theme class). Under `forced-colors`, the box and selected items use `Highlight`.

## Keyboard and screen readers

- **One tab stop.** The view is `role="listbox"` with `aria-multiselectable="true"` (or a `grid` of `gridcell`s when the user needs row and column positions read out), items are `role="option"` with `aria-selected`. The lead item has `tabindex="0"`, every other `-1`; the runtime moves it and marks it `data-lead`, and the ring shows on `:focus-visible`.
- **The keys.** ←/→ to the previous/next item in reading order; ↑/↓ to the nearest item in the row above/below (by geometry, so it works for any grid or masonry); Home/End; PageUp/PageDown by a view's height. Plain moves select the item they land on (Finder); Shift extends from the anchor; Cmd/Ctrl moves focus only, then Space toggles; Shift+Space extends to the focused item; Cmd/Ctrl+A selects everything in the view and `preventDefault()`s so the page's text isn't selected; Escape clears; Enter opens.
- **Announce once, when it settles.** One polite live region: "12 selected" 400 ms after a drag, a click or a key settles, never per frame or per item; "Selection cleared" when it empties.
- **Big views.** With virtualization, `aria-setsize` and `aria-posinset` on each rendered option, so "photo 340 of 2,000" stays true, and keep the lead item rendered.

## Large data

- **Virtualized views pass geometry, not nodes.** `marquee(el, { count, rectOf(i), keyOf(i) })`: `rectOf` returns each item's rect in content coordinates from the layout (`gridRects({ columns, width, height, gap })` for uniform grids and lists), so the box can select rows that were never rendered. Autoscroll renders new rows as it goes; the runtime paints each one from the selection as it's added to the DOM (a MutationObserver), or render `aria-selected={m.has(key)}` yourself.
- **Selection is keys in a Set, never DOM nodes.** Recycled nodes, re-renders and refetches keep it. Select-all on a server-paged view says how many it means ("Select all 2,000"), and bulk actions then run on the query.
- **Measure the cost.** `index()` builds over 10,000 rects in about half a millisecond and answers a query in microseconds; the frame itself is a few dozen class changes. If the drag still drops frames, it's the repaint (an expensive tile style, a `filter`, a shadow on every tile), not the hit test.

## Reduced motion

Under `prefers-reduced-motion: reduce` the box, the chip and the bar appear and leave without fading or sliding, tiles change state at once and thumbnails don't inset. The box itself and autoscroll still work: they are the pointer, not decoration. CSS `@media (prefers-reduced-motion)` doesn't stop `el.animate()`; the runtime checks `matchMedia` itself, and so must any marquee motion written by hand.

## Workflow

### 1. Find what feels like a prototype

```bash
node <this-skill>/scripts/check-marquee-select.mjs src
```

It lists drag-selects with no autoscroll (Selecto without `scrollOptions`, DragSelect with `autoScrollSpeed: 0`, hand-rolled boxes that never scroll), autoscroll that lives inside the move handler, hit tests that call `getBoundingClientRect` for every item on every move, selection with no Shift+arrows or Cmd/Ctrl+A in the package, drags that ignore Shift and Cmd/Ctrl (or read them only at pointerdown), move handlers that only ever add, boxes with no movement threshold, drags that highlight the page's text, move listeners on the element with no pointer capture, and boxes built from client coordinates alone. `✗` is almost certainly a problem; `?` needs a look in context. `?` findings fold per file; `--all` lists each one. Read every finding before changing anything.

### 2. Write the view's selection sheet

Before touching code, write one line per decision for each view the user asked about: what an item is and its hit box (the tile, or its thumbnail), where a marquee may start, intersect or contain by default, the scroller and whether the view is virtualized, what Shift, Cmd/Ctrl and Alt do, what a click and a double-click do, the keys, what the bulk bar holds, what Escape does, and what is announced. Most views need about ten lines. Anything left blank is a default the user will notice.

### 3. Bring in the runtime and the CSS, or fix the library's options

If the view already uses Selecto, DragSelect or Viselect, keep it and set it to match the sheet: Selecto `scrollOptions` plus an `onScroll` that scrolls by `speed()`, `toggleContinueSelect={[["shift"], ["meta"]]}` (`"ctrl"` off a Mac), `hitRate: 0` for intersect or `100` for contain; DragSelect with `autoScrollSpeed` left on and a real scroll `area`; Viselect with `behaviour.scrolling` on and `behaviour.overlap: "invert"` for Cmd/Ctrl. Then add what they leave out (the keyboard, the chip, the announcement, the repaint of only what changed). For everything else, copy `scripts/marquee-select.js` and `scripts/marquee-select.css` into the project (e.g. `src/lib/`) so it doesn't depend on this skill being installed. The JS is one ES module with no dependencies (about 36 KB of commented source, 12 KB gzipped). In a project with shadcn-style tokens the CSS picks them up by itself (see The look); otherwise map `--ms-accent`, `--ms-ink`, `--ms-surface` and `--ms-radius` to the design system's variables.

```html
<div class="ms-frame">
  <div class="ms-scroll">
    <div class="ms-grid" aria-label="SS27 Lookbook">
      <div class="ms-tile" data-key="dune-01"><div class="ms-thumb"><img src="…" alt="" draggable="false"></div>
        <span class="ms-check" aria-hidden="true"></span><div class="ms-name">Dune ridge 01</div><div class="ms-meta">JPG · 3.8 MB</div></div>
      …
    </div>
  </div>
  <div class="ms-bar" hidden><span class="ms-count"></span>&nbsp;selected <button>Share</button> <button>Download</button> <button aria-label="Clear selection">×</button></div>
</div>
```

```js
import { marquee } from "./lib/marquee-select.js";

const m = marquee(document.querySelector(".ms-grid"), {
  items: ".ms-tile",                                     // keys come from data-key (or key: el => …)
  bar: document.querySelector(".ms-bar"),
  hitBox: el => el.querySelector(".ms-thumb"),           // hit the photo, not the tile's padding
  onChange: (selected, { phase }) => phase !== "drag" && store.select([...selected]),
  onOpen: key => router.push(`/files/${key}`),
});
clearButton.onclick = () => m.clear();
```

### 4. Wire it in React (and other frameworks)

Keep the selection in React (a Set of ids); let the runtime own the pointer, the box, the frame loop and the keys, and mirror its changes into state at the end of a gesture, not per frame.

```jsx
import { marquee, gridRects } from "./lib/marquee-select.js";

function PhotoGrid({ photos, columns, tile }) {
  const ref = useRef(null), [selected, setSelected] = useState(() => new Set());
  useLayoutEffect(() => {
    const m = marquee(ref.current, {
      items: "[data-key]", scroller: ref.current.parentElement,
      count: () => photos.length, keyOf: i => photos[i].id,                // virtualized: geometry, not nodes
      rectOf: gridRects({ columns, width: tile.w, height: tile.h, gap: 8, x: 14, y: 12 }),
      onChange: (s, { phase }) => { if (phase !== "drag") setSelected(new Set(s)); },   // React hears the result, not every frame
    });
    return () => m.destroy();
  }, [photos, columns, tile]);
  const visible = useVirtualRows(photos);                                    // your virtualizer's rendered window
  return <div ref={ref} className="ms-grid" aria-label="Photos">
    {visible.map(p => <Tile key={p.id} data-key={p.id} aria-selected={selected.has(p.id)} photo={p} />)}</div>;
}
```

- **Don't render per frame.** During the drag the runtime sets `data-selected` and `aria-selected` on the rendered items itself; set state on `phase !== "drag"` (end, click, key, all, clear, cancel). If React must know live (a count elsewhere), store the size, not the Set, and keep tiles memoized.
- **Don't let React own what the runtime sets.** `data-selected`, `data-lead` and `tabindex` on items come from the runtime; if your render sets `aria-selected` too, derive it from the same Set.
- **Vue and Svelte:** the same, with a template ref and `onMounted` / `$effect`.

### 5. Verify

- **Threshold.** Click empty space: no box, the selection clears. Press and move 3 px: no box. 5 px: a box from the press point.
- **Live.** Drag over six tiles and back over three: three stay selected. `aria-selected` follows.
- **Alt, Shift, Cmd/Ctrl.** Hold Alt mid-drag without moving: partly covered items drop out; let go: they return. Shift-drag a second region: the first stays. Cmd/Ctrl-drag across both: what it covers flips. Escape mid-drag: the selection is what it was before the press.
- **Autoscroll.** Drag to 10 px from the bottom and hold still: the view keeps scrolling. Deeper is faster; past the edge faster still; it stops at the end and the scroll height doesn't grow. A wheel scroll mid-drag keeps the box's start corner on the tile it began on.
- **Leave the window.** Drag out of the browser and back, release outside: the drag ends cleanly.
- **Cost.** In the Performance panel, a drag over 1,000 items shows no forced layouts in the frames after the first; or count `getBoundingClientRect` calls (monkey-patch it): a constant one or two per frame, not one per item.
- **Keyboard only.** Tab into the view (one stop), arrows, Shift+arrows across a row break, Cmd/Ctrl+arrow and Space, Cmd/Ctrl+A (the page's text stays unselected), Escape.
- **Virtualized.** Drag from the first row to the five-hundredth with autoscroll: every row in between is selected, including rows that were never rendered while the box passed; rows rendered later arrive painted.
- **Reduced motion, screen reader.** Emulate reduced motion: everything still works, nothing fades. VoiceOver or NVDA reads the count once after each drag.
- **Run the checker again** and report what is fixed and what is left as `?` on purpose.

State what you could not check (a real touch screen, Safari, Windows' Ctrl conventions, a screen reader, 50,000 items) rather than implying it was.

## Edge cases

- **Touch.** A one-finger drag on a phone is a scroll; never take it over. `touch: true` starts the marquee after a 450 ms long press that stays within 8 px, then cancels the page's pan while the box is drawn. Photo apps more often use a select mode with swipe-to-select over thumbnails; that's a paint gesture, not a box.
- **Canvases.** Pass `scroller: null` and the canvas element: coordinates are the canvas's own. For a pannable, zoomable canvas, give `rectOf` the objects' bounds in the canvas element's own px (world × zoom + pan) and pan the camera from your own frame loop with `speed()` and `edgeZone()` while `dragging` (then `refresh()`), since the runtime's autoscroll only scrolls real scrollers. Objects that are rotated test their rotated bounding box, or their real outline for contain. Locked and hidden objects are skipped. Show the group's own bounds and handles after release; that's the app's, not the marquee's.
- **Nested scrollers.** The box belongs to the nearest scroller that holds the items; autoscroll moves that one only, never the page behind it (`overscroll-behavior: contain`).
- **Page-level grids.** When the document itself scrolls (Google Photos), the box is drawn in the page and the band is the viewport's edges.
- **Items that move during the drag** (a live feed, a refetch, an upload finishing): re-measure (`refresh()`) and keep the selection by key; never change the layout of selected items mid-drag.
- **Very large selections.** Cmd/Ctrl+A on 50,000 items is one Set of keys; repaint only what is rendered.
- **Drag to move vs. drag to select.** A press on an item drags the item (or the group, when it's selected); a press on empty space draws the box. Apps whose items fill the view leave a margin, a gutter or a modifier for the marquee, never a long-press on desktop.
- **Right-to-left and writing modes.** Reading order follows the DOM (or the index), so ←/→ follow the visual order the layout gives; the geometry handles ↑/↓.
- **Old browsers.** The runtime needs Pointer Events, `setPointerCapture` and the Web Animations API (all evergreen browsers); `CSS.escape` for keys with odd characters.

## Runtime reference

```
marquee(el, opts) → controller          marquee selection over the items inside el
  items      selector for the items ("[data-key]")         key(el)   the item's key (data-key)
  count, rectOf(i), keyOf(i)            virtualized: geometry in content px instead of DOM nodes
  scroller   the scrolling element (auto: nearest that scrolls; null: none, a canvas)
  frame      where the chip goes (the scroller's parent)  bar   the bulk bar (.ms-bar with a .ms-count)
  mode       "intersect" | "contain" (Alt flips it)       threshold 4    hitBox(el) the part of an item that counts
  autoscroll { zone: 56, min: 24, share: .15, floor: 40, speed: 600, max: 2400, outside: 200, ramp: 200 } | false
  chip       true | an element | false                    chipText(n, mode)
  keyboard · click · touch               on, on, off
  canStart(e) → bool                     where a marquee may start (default: not on an item, a control or the scrollbar)
  onChange(selected, { phase, added, removed })   phase: drag · end · click · key · all · clear · cancel · api
  onStart(base) · onEnd(selected, { commit }) · onOpen(key, event) · onFocus(key) · scrollToIndex(i) (virtualized)
  clock      "raf" | "manual" (call step(ms) yourself: tests, recordings)
controller   selected (Set) · size · dragging · lead · has(k) · set(keys) · add(keys) · remove(keys) · toggle(k)
             all() · clear() · focus(k) · paint(el) · refresh() · step(ms) · cancel() · destroy()

hit(rect, box, mode) → bool              intersect or contain; rects are { x, y, w, h }
index(rects) → { query(box, mode) → indexes }    sorted by top, binary search per query
gridRects({ columns, width, height, gap, gapX, gapY, x, y }) → i => rect
speed(d, zone, opts) → px/s              d: distance from the edge (negative outside)
edgeZone(size) → px                      clamp(24, 15% of size, 56)
autoscroll(scroller, opts) → { step(dt, pointer, view, armed) → { dx, dy, active }, reset() }
roll(el, value) → Animation[]            the bulk count's roll
announce(text)                           the shared polite live region
modKey(e)                                Cmd on a Mac, Ctrl elsewhere
constants   EASE cubic-bezier(.65,0,.25,1) · OUT cubic-bezier(.2,0,0,1) · IN cubic-bezier(.4,0,1,1) · SOFT cubic-bezier(.23,1,.32,1)
            T (every duration above) · EDGE (the band and speeds) · THRESHOLD 4
CSS hooks   .ms-frame .ms-scroll .ms-dragging .ms-box .ms-chip .ms-tile .ms-thumb .ms-check .ms-name .ms-meta .ms-row
            .ms-object .ms-bar .ms-count .ms-roll .ms-sr [data-selected] [data-lead] [aria-selected]
            --ms-ink --ms-muted --ms-surface --ms-accent --ms-on-accent --ms-fill --ms-edge --ms-selected --ms-line
            --ms-hover --ms-thumb-bg --ms-bar --ms-on-bar --ms-check-mark --ms-radius --ms-radius-thumb --ms-radius-box --ms-out --ms-ease
```

## Checker reference

```
node scripts/check-marquee-select.mjs [dirs…] [options]
  --only <rules>   comma separated: autoscroll, autoscroll-loop, hit-testing, keyboard, modifiers,
                   live-deselect, threshold, text-selection, pointer-capture, scroll-coords
  --json           machine-readable output
  --check          exit 1 when there are ✗ findings (CI, pre-commit)
  --all            list every ? finding instead of folding them per file
```

It reads JS/TS, JSX/TSX, Vue, Svelte, Astro and HTML, with CSS/SCSS/Less for `user-select`, and skips `node_modules`, build folders, dot-folders, tests, fixtures, stories and minified bundles. A file counts as a marquee when it imports Selecto, DragSelect, Viselect or @air/react-drag-to-select, or when it names a selection box (marquee, lasso, rubber band, drag-select, selection rect…) and has a move handler that builds a rect from a start point or tests overlap; text marquees such as react-fast-marquee are ignored. It follows move handlers wired with `addEventListener`, `onPointerMove`/`onMouseMove`, `@pointermove` and `on:pointermove`, and the libraries' per-move callbacks, into the functions they call one level deep. Keyboard selection is looked for across the whole package (the nearest package.json), so a shortcut file next door counts. It is a regex heuristic, not a parser: it can't see a scroll a library does for you at runtime, it can't tell that a cached rect array is refreshed only on resize, and it reads a whole file as one marquee. Confirm each finding in context.
