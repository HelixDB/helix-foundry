---
name: smart-guides
description: Give anything you move or resize on a canvas Figma-quality smart guides and snapping — edges and centres that snap to the neighbours' edges and centres with a 1 px red guide spanning everything that lines up and a small × on every aligned point; equal spacing that snaps when a box sits centred between two neighbours or one gap from the row's existing spacing, drawn as a soft band with the distance in a pill; resize handles whose dragged edge snaps to neighbours' edges and to their widths and heights, with both sizes labelled; a snap threshold in screen pixels (6 px, 10 on touch) that stays the same at 25% and 400% zoom; a release threshold (engage at 6, let go at 8) so it feels magnetic without sticking; snapping always computed from the raw pointer position, never the last snapped one; ⌘/Ctrl held to suspend snapping, Shift to lock the axis or keep the aspect ratio, Alt to measure distances to whatever is under the pointer or to the parent frame, Alt-resize from the centre, Escape to put it back; grid and baseline snapping, whole-pixel rounding, a size pill under the selection, arrow-key nudges that flash what they now line up with; neighbours measured once per gesture into sorted edge lists (binary search per move), pointermove coalesced into one requestAnimationFrame, guides drawn in screen space so they stay 1 px at every zoom. Ships a zero-dependency runtime (guides, drag, plus index, snapMove, snapResize, measure, constrain, round) with a CSS file, and a checker for the classic misses. Use when building or reviewing a design tool, whiteboard, slide or deck editor, diagram or flowchart editor, page or site builder, form builder, dashboard or widget layout editor, image or video editor canvas, map or floor-plan editor, Konva, Fabric.js, react-moveable, interact.js, react-rnd, tldraw or Excalidraw-style canvas, and whenever the user says snapping "feels sticky", "won't let go", "I can't place it 2 px from the edge", "snapping is too weak when I zoom out", "too strong when I zoom in", "the guides flicker", "jitters at the edge", "it lags behind the cursor", "the drag stutters with many objects", "positions end in .37", "spacing isn't equal", or asks for alignment guides, smart guides, snap to objects, snap lines, equal spacing guides, distance labels, measure with Alt or Option, snap to grid, baseline grid, magnetic snapping, snap thresholds, Shift to constrain, or Figma, Sketch, Framer or Keynote-style alignment.
---

# Smart guides

Most canvases snap like a magnet glued to the screen. The threshold is 10 canvas units, so at 25% zoom you have to land within 2.5 screen pixels to get a snap (it seems broken), and at 400% everything within 40 pixels jumps onto its neighbour (nothing can be placed near anything). Once a box snaps, it won't let go: the handler adds `movementX` to the snapped position, the snap pulls it back every frame, and you have to yank the mouse to escape, at which point the box lands somewhere the pointer isn't. There's no way to say "not now", so a box can never sit 2 px from an edge. The guides flicker on and off at the threshold. Equal spacing is a mental exercise: the tool shows you edges but not gaps. Every pointermove measures every object with `getBoundingClientRect`, so with sixty cards the drag stutters. The box lands on x 120.37, its 1 px border smears over two pixels, and the size label says 120.37 × 79.99. None of it shows in a screenshot. Under the hand, the tool feels like it's fighting you.

This skill makes placement feel like Figma: **the box is exactly under the pointer until it is exactly aligned, the pull is the same few screen pixels at every zoom and lets go just past where it caught, every guide says why (an edge, a centre, an equal gap, a matching size, a distance), and one key turns it all off.**

## The behaviours

| Moment | What the canvas does | Numbers | Function |
| --- | --- | --- | --- |
| A box moves near a neighbour's edge or centre | Its left, centre or right (top, middle or bottom) jumps onto the neighbour's; a 1 px guide spans every object on that line with a × on each aligned point | engage within **6 screen px** (8 pen, 10 touch), let go past **8** (10, 12); the jump itself is instant | `g.move()` |
| It sits centred between two neighbours, or one gap from the row's spacing | It snaps to the equal position; each equal gap gets a soft band, a line with end ticks and a pill with the distance | same thresholds; the 6 nearest gaps each side are drawn | `g.move()` |
| A resize handle is dragged | The dragged edge snaps to neighbours' edges and centres and to their widths or heights; matching sizes are labelled beside every box that has them; the size pill under the selection reads live | same thresholds; Shift keeps the ratio, Alt resizes from the centre | `g.resize()` |
| ⌘ (Ctrl on Windows and Linux) is held | Nothing snaps and no guide shows; positions still round to whole pixels | read on every move and on keydown/keyup | `drag()` |
| Shift is held while moving | The move locks to the axis with more travel from the pointerdown point, decided again every frame; the free axis still snaps | nothing locks inside the first **4 px** | `constrain()` |
| Alt (Option) with a selection, over another object | Red distances from the selection to it: the gap on each axis they're apart on, dashed extensions when they don't overlap on the other axis, the four insets when one contains the other; the target is outlined | guides in **80 ms**, out **160 ms** | `g.measure()` |
| The drag ends | Guides fade; the selection stays on the final box, rounded; Escape before release puts the box back where it started | fade out **160 ms** `cubic-bezier(.4,0,1,1)` | `g.end()` |
| An arrow key nudges | Moves 1 px (Shift: 10 px) without snapping, then shows what the box now lines up with | guides held **700 ms** | `g.nudge()` |
| Grid or baseline is on | When no object is in reach, the box rounds to the grid; a text box's first baseline lands on the baseline grid | grid 8, baseline 4 (your design system's) | `guides({ grid, baseline })` |

Out of scope here, and owned by sibling skills: anything thrown, flung or let go with momentum, sheets and swipe actions (drag-physics), reordering lists and their drop placeholders (list-motion), table column resizing and its guide (table-behaviors), hover and press states of the objects (interaction-states), and menus or popovers opening from a toolbar (surface-morph).

### Display sizes

On a cover video, a slide or a demo drawn at 2× or more, zoom the whole stage (canvas, guides and pills together) rather than raising the runtime's zoom, so a 1 px guide becomes 2 px and the pills stay readable; slow the fades by about 1.5× (`T.in = 120`, `T.out = 240`) and leave a beat after each drop. Round to the magnified picture's pixel (`pixel: 0.5` at 2×) with whole numbers in the pills (`labels: v => String(Math.round(v))`): whole canvas pixels blown up 2× turn a slow drag into visible 2 px steps. The thresholds don't change: they're in the screen px of the canvas, not of the video.

## The style

- **The threshold is in screen pixels.** 6 px for a mouse, 8 for a pen, 10 for touch; in canvas units that is `6 / zoom`. At 25% zoom the canvas threshold is 24 units, at 400% it's 1.5. A threshold in canvas units is either unreachable or inescapable depending on the zoom, and the user can't tell which.
- **Engage at 6, let go at 8.** A snap that's held keeps holding until the raw position is 2 px past the threshold. Without the gap, a box resting at the boundary flickers between snapped and free and the guide blinks. With much more (12, 16), it feels sticky: you pull and nothing happens, then it jumps. The release is per candidate: a new line still needs to come within 6.
- **Snap from the raw position, every frame.** Keep the pointerdown box and pointer. On each move, raw = start + (pointer − origin) / zoom, then snap the raw box. Never snap the already-snapped position or add per-event deltas (`x += movementX`): the snap pulls the box back on every event, small moves never escape, and when they do the box is no longer under the pointer.
- **The snap is instant.** The box jumps onto the guide on the frame it comes in reach and jumps off on the frame it leaves; easing a snap makes the box trail the pointer and lands it a frame after the guide says it's there. Only the guides fade (80 ms in, 160 ms out), so they don't strobe while you sweep past ten edges.
- **Snap to what can be seen and is related.** The candidates are the siblings in the same parent (frame, group, artboard) that intersect the viewport, plus the parent's own edges and centre. Never the selection itself or its children. Objects off screen don't pull, because the user can't see the guide that would explain the jump.
- **Each axis decides on its own.** x snaps to the nearest x candidate, y to the nearest y candidate, independently. On a tie, edges beat centres and centres beat gaps and sizes. When both edges of an axis line up (same width or height), the centre line adds nothing and isn't drawn.
- **A guide spans what it aligns.** One 1 px line from the furthest aligned object to the furthest on the other side, through the selection, with a 5 px × on each aligned corner (or on the centre, for centre lines). One line per value, however many objects sit on it. Guides are drawn in screen space on the pixel grid (`round(v) + .5`), so they stay 1 px and crisp at every zoom and are never scaled with the canvas.
- **Equal spacing is a snap, not just a picture.** Two kinds of candidate: centred between the nearest neighbours either side (in the row or column the box overlaps), and one existing gap away from either neighbour (so a fourth card lands at the row's spacing). Every gap in the row equal to one of the box's own is drawn: a 13% band of the guide colour across the overlap, a line with 7 px end ticks, and the distance in a pill. Draw at most the 6 nearest gaps each side.
- **Resize snaps the edge you hold.** Only the dragged edges snap: to neighbours' edges and centres, or to make the width or height equal a neighbour's. The opposite edge never moves (with Alt, both move about the centre). Matching sizes get a measured span 10 px outside each box that has that size, on the side away from the selection, with the number. Dragging past the opposite edge flips the box rather than stopping at zero.
- **Modifiers are live.** ⌘/Ctrl suspends snapping while held (Excalidraw and many editors use the same key; offer a "Snap to objects" toggle as well). Shift locks the move to the dominant axis after 4 px, re-decided every frame; on a resize it keeps the start box's ratio and only the leading axis snaps. Alt measures when idle and resizes from the centre during a resize. Read them on pointermove and on keydown and keyup, so pressing Shift mid-drag re-snaps without moving the mouse. Escape cancels the gesture and returns the box to where it started.
- **Alt measures what's under the pointer.** With a selection and Alt held, hovering another object draws the distances between them: the gap on each axis they're apart on, measured at the middle of their overlap (or at the selection's centre line with a dashed extension to the other object's edge when they don't overlap), and the four insets when one contains the other. Over empty space inside the parent, it measures to the parent's edges. The hovered object gets a 1 px outline in the guide colour.
- **Whole pixels, edges first.** After snapping, round each edge to the pixel (`round()`), so a 101 px box centred between two others sits on x.0 and its centre is at .5, not the other way round. Sizes come from rounded edges. Every number shown (pills, the size label, the inspector) is the rounded value. Use 0.5 or 0.25 only if the product deliberately works in subpixels.
- **Grid and baseline after objects.** Objects within reach win; otherwise the position rounds to the grid (8, or your spacing unit). A text box with a baseline offset snaps so its first baseline lands on the baseline grid (4). With the grid on, the objects still snap: alignment is more intentional than the grid.
- **A click is not a drag.** Nothing moves until the pointer travels 3 px (6 on touch) from the pointerdown. A selection click must never nudge the object by a pixel.
- **Pointer events, captured, one update per frame.** `setPointerCapture` on pointerdown so the drag survives leaving the element; `touch-action: none` on the canvas; store the latest pointermove and do the work once in `requestAnimationFrame` (pointermove fires 120–240 times a second on modern mice and trackpads). Measure neighbours once at pointerdown from the model, not the DOM, and move the dragged element with `transform` until the drop commits it.

## The look

The CSS file's defaults are one quiet system: guides, ticks and measurements in one red (`--sg-guide`, `oklch(0.63 0.235 28)`, a step brighter in dark mode), 1 px with `shape-rendering: crispEdges`; equal gaps as a band of the red at 13% (18% in dark); distance pills 18 px tall with a 4 px radius, 11 px/600 tabular figures in white on the red, 5 px side padding, centred on their line; the selection in one blue (`--sg-select`) as a 1 px outline with four 7 px square handles filled with the surface colour and a size pill ("176 × 228") 8 px under the box; dashed extensions at 3/3. Both colours read a project token first (`--guide`, `--selection`), the pills read `--font-sans`, and everything is in screen px, so it looks the same at every zoom. Dark mode follows a `.dark` class or the system setting.

## Keyboard and screen readers

- **Every move has a keyboard path.** Arrow keys move the selection 1 px, Shift+arrows 10 px, without snapping (an exact nudge must stay exact); afterwards `g.nudge()` shows for 700 ms what it now lines up with. Alignment and distribution commands (align left, distribute horizontally) belong in a menu and the command palette for anything a pointer can do with guides.
- **Say where it landed.** After a drop or a nudge, one polite announcement with the position (and the alignment, if it snapped): "Moved to 392, 156. Centred between Nia Adebayo and Lukas Brandt". After a resize, the size. Never announce on every frame.
- **The overlay is decoration.** It's `aria-hidden`; the numbers in it also live in the inspector, where they can be read and typed.
- **Forced colours.** Guides, pills and the selection switch to `Highlight` and `HighlightText`.

## Large canvases

- **Sort once per gesture.** On pointerdown, put every candidate's three lines per axis into sorted arrays (`index()`); each move is then a binary search for the window [v − 8 px, v + 8 px], a fraction of a millisecond per frame with 10,000 objects (about 1 ms in Chrome for 2,000 scattered objects, spacing and drawing included). Rows and columns for spacing are a window search on the boxes sorted by their start. Never scan every object's DOM node per move.
- **Viewport only.** Pass only the siblings that intersect the viewport (`begin(…, { viewport })`). It's faster, and it's right: what you can't see shouldn't pull.
- **Draw in one layer.** One screen-space overlay (SVG for lines, HTML for pills) over the canvas, keyed so a guide that stays keeps its element. In a canvas or WebGL renderer, call the pure functions and draw `lines`, `gaps`, `sizes` and `measure()` results yourself, in screen space, after the scene.
- **Commit on drop.** During the drag, move the element with `transform` (or update a transient layer); write to the model, the undo stack and the server once, on pointerup.

## Reduced motion

Under `prefers-reduced-motion: reduce` guides appear and leave at once instead of fading; snapping, measuring and rounding behave exactly the same. The snap never animated in the first place. CSS `@media (prefers-reduced-motion)` doesn't stop `el.animate()`; the runtime checks `matchMedia` itself.

## Workflow

### 1. Find what snaps badly

```bash
node <this-skill>/scripts/check-smart-guides.mjs src
```

It lists snap thresholds compared in canvas units without the zoom, snapping with no ⌘/Ctrl escape (and no Shift, or modifiers read only from pointer events), pointermove handlers that measure every neighbour or write layout without `requestAnimationFrame`, positions built up from per-event deltas (`x += movementX`) so a snapped box can't get away, positions that are never rounded, and thresholds outside 3–12 px. It knows Konva's snapping demo, Fabric's aligning guidelines, react-moveable, interact.js, react-rnd, tldraw and Excalidraw. `✗` is almost certainly a problem; `?` needs a look in context. `?` findings fold per file; `--all` lists each one. Read every finding before changing anything.

### 2. Write the canvas's snapping sheet

Before touching code, write one line per decision for each canvas the user asked about: what can be moved and resized, what each one snaps to (siblings in the same frame, the frame itself, the grid, a baseline), the thresholds per pointer type, which modifiers do what (and what Alt already does in this product: duplicate-on-drag is common, so measure may live on a different key), where the overlay lives (DOM over the canvas, or drawn by the canvas renderer), how the zoom is read, what rounds (positions, sizes, both), and what's announced. Most canvases need about ten lines. Anything left blank is a default the user will notice.

### 3. Bring in the runtime and the CSS, or keep the library and fix it

If the canvas already uses a library, keep it and fix the misses: react-moveable: keep `snappable`, set `snapThreshold: 6` (it measures client px, so it's already the same at every zoom), limit `elementGuidelines` to visible siblings and turn on `isDisplaySnapDigit`; Konva's snapping demo divides `GUIDELINE_OFFSET` by `stage.scaleX()` and moves from the pointerdown position; Fabric's aligning guidelines divide the margin by `canvas.getZoom()`; interact.js `modifiers.snap` with `range` in px and `relativePoints`. Then add what the library leaves out (equal spacing, the release threshold, ⌘ to suspend, Alt to measure, rounding) from the runtime's pure functions. For everything else, copy `scripts/smart-guides.js` and `scripts/smart-guides.css` into the project (e.g. `src/lib/`) so it doesn't depend on this skill being installed. The JS is one ES module with no dependencies (about 32 KB of commented source, 11 KB gzipped; the maths is its own exports, so an editor with its own renderer keeps only what it imports). Map `--sg-guide` and `--sg-select` to the product's colours if it has them.

```html
<div class="canvas" style="touch-action:none">
  <div class="world" style="transform: translate(var(--pan-x), var(--pan-y)) scale(var(--zoom))">…objects…</div>
  <div class="sg-overlay"></div>            <!-- screen space: not inside .world -->
</div>
```

```js
import { guides, drag } from "./lib/smart-guides.js";

const g = guides(document.querySelector(".sg-overlay"), { view: () => ({ zoom: cam.zoom, x: cam.x, y: cam.y }), grid: 0 });
for (const el of document.querySelectorAll(".obj")) drag(el, {
  guides: g,
  box: () => model.box(el.dataset.id),                                   // canvas units: { x, y, w, h, id }
  others: () => model.siblings(el.dataset.id),                          // same parent; begin() keeps what's in the viewport
  parent: () => model.parentBox(el.dataset.id),
  viewport: () => cam.visibleRect(),
  handle: e => e.target.dataset.handle ?? "move",                       // "se", "e", "n"… on resize handles
  apply: box => (el.style.transform = `translate(${box.x}px, ${box.y}px)`, el.style.width = box.w + "px", el.style.height = box.h + "px"),
  commit: box => model.update(el.dataset.id, box),                     // once, on pointerup: undo stack, server
});
addEventListener("keydown", e => { if (e.key === "Alt" && selection) g.measure(selection, hovered(), parentOf(selection)); });
addEventListener("keyup", e => { if (e.key === "Alt") g.select(selection); });
```

### 4. Wire it in React, or into a canvas renderer

Keep the boxes in state and let the runtime own the gesture: `drag()` calls `apply` every frame (set a ref's transform, not state, so React doesn't re-render sixty times a second) and `commit` once.

```jsx
import { guides, drag } from "./lib/smart-guides.js";

function CanvasObject({ id, box, siblings, camera, onCommit, overlay }) {
  const ref = useRef(null);
  useLayoutEffect(() => {
    const h = drag(ref.current, {
      guides: overlay.current,                                          // one guides() per canvas, made in the parent
      box: () => box, others: () => siblings, viewport: () => camera.visible,
      apply: b => { ref.current.style.transform = `translate(${b.x}px, ${b.y}px)`; },
      commit: b => onCommit(id, b),                                     // setState once; React re-renders at the drop
    });
    return () => h.destroy();
  }, [box, siblings, camera]);
  return <div ref={ref} className="obj" style={{ transform: `translate(${box.x}px, ${box.y}px)`, width: box.w, height: box.h }} />;
}
```

- **A canvas or WebGL editor** (Konva, Pixi, your own): build `index(siblings)` on dragstart, call `snapMove(raw, I, { zoom, mod, lock }, held)` on each dragmove with raw from the dragstart position, keep the returned `held` for the next frame, set the node's position to `box`, and draw `lines` and `gaps` in screen space in your overlay layer (or put a DOM overlay with `guides()` over the canvas element).
- **Don't let two things own the position.** During the drag, the runtime's box is the truth; your model updates on commit. If the library also snaps (react-rnd `grid`, Konva `dragBoundFunc`), turn its snapping off.

### 5. Verify

- **Zoom.** At 25%, 100% and 400%, drag a box slowly toward a neighbour's edge: it snaps at the same on-screen distance each time (about 6 px), and the guide is 1 px at every zoom.
- **Release.** Snap to an edge and pull slowly away: it holds for about 2 px more and lets go cleanly, with no flicker at the boundary. Hover exactly at the boundary: the guide doesn't blink.
- **Raw position.** Snap, then move 1 px at a time: the box stays until the release, then sits exactly where the pointer says (the grab point is still under the pointer).
- **Equal spacing.** Drop a box between two others: it centres and both gaps show the same number. Add a fourth to a row with 24 px gaps: it lands at 24 and every gap shows 24.
- **Resize.** Drag a bottom handle toward a neighbour's bottom: it snaps, and both heights are labelled with the same number. Shift keeps the ratio; Alt resizes from the centre; past the opposite edge it flips.
- **Modifiers.** Hold ⌘/Ctrl: nothing snaps, no guide. Press Shift mid-drag without moving: the box locks to the axis at once. Escape mid-drag: the box returns. Alt over another object: the distances are right (check against the inspector).
- **Rounding.** After any drag or resize, the inspector shows whole numbers and 1 px borders are crisp.
- **Clicks.** Click to select without moving: the position doesn't change by a pixel.
- **Performance.** Record a performance trace while dragging over a canvas with a few hundred objects: no layout in the pointermove handler, one script task per frame, no long tasks.
- **Touch.** On a phone or tablet (or device emulation with touch), the threshold is larger and the page doesn't scroll while dragging.
- **Reduced motion, screen reader.** Emulate reduced motion: guides appear and leave without fading. With VoiceOver or NVDA: the drop position is announced once.
- **Run the checker again** and report what is fixed and what is left as `?` on purpose.

State what you could not check (a real tablet and pen, Safari, a screen reader, a 10,000-object document), rather than implying it was.

## Edge cases

- **Rotated objects** snap by their axis-aligned bounding box (what Figma does); show the guides on the bounding box, not the rotated outline.
- **Multiple selection and groups** snap as one box (the union of the selection); the children of the selection are never candidates.
- **Nested frames.** Candidates are the siblings inside the same frame plus the frame itself. Dragging out of a frame switches the parent (and the candidates) once the pointer leaves it.
- **Auto-layout and stacks** don't snap freely: the children reorder with an insertion line (list-motion); smart guides are for free positioning.
- **Very small objects.** When a box is under about 3 screen px on an axis, snap its centre only, or the three lines fight each other.
- **Text.** Snap the text box, and the first baseline to the baseline grid when one is on; distances to text are measured to its box, not its glyphs.
- **Alt already means something** (duplicate on drag in Figma, Sketch and most design tools): keep duplicate on Alt-drag and measure on Alt-hover when idle; if the product uses Alt for something else, move measure to a key the product doesn't use and say so in the shortcut list.
- **Zoom mid-drag** (pinch or ⌘-scroll while holding): the threshold follows the zoom on the next frame; `view` is read every move.
- **Touch and pen.** `pointerType` picks 10 px (touch) or 8 px (pen); there's no hover, so measuring needs a toggle in the toolbar on touch-only devices.
- **Old browsers.** The runtime needs Pointer Events and the Web Animations API (all current browsers); without `el.animate` the guides just appear and disappear.

## Runtime reference

```
guides(overlay, opts) → g                  one per canvas; draws in screen space into overlay (.sg-overlay)
  view       { zoom, x, y } or () => it     screen = canvas · zoom + (x, y)
  threshold 6 · release 8 · pen 8 · touch 10 · lock 4 · slop 3     screen px
  centers · spacing · sizes: true          which candidates count      grid 0 · baseline 0 · pixel 1      reach 6 gaps each side
  labels(v) → string                       pill text (default: whole numbers, one decimal when needed)
g.begin(selected, others, { mode, handle, pointerType, parent, viewport })   sorts every edge once
g.move({ dx, dy }, event | { shift, alt, mod }) → { box, snapped, held, lines, gaps }
g.resize({ dx, dy }, event, handle = "se") → { box, snapped, held, lines, sizes }
g.end({ cancel }) → box                    guides fade, the selection stays (cancel: the start box)
g.measure(selected, target, frame?)        Alt: distances, dashed extensions, the target outlined
g.nudge(box, others, parent?)              after an arrow key: what it lines up with, for 700 ms
g.select(box | null) · g.clear() · g.zoom · g.gesture · g.destroy()

drag(el, { guides, box, others, parent, viewport, apply, commit, cancel, handle, slop }) → { active, destroy }
                                            pointer capture, 3 px slop, one update per frame, live modifiers, Escape

index(boxes, { centers }) → I              sorted lines per axis and boxes by start, for window searches
snapMove(raw, I, { zoom, threshold, release, mod, lock, spacing, centers, grid, baseline, pixel }, held) → result
snapResize(start, { dx, dy }, handle, I, { zoom, shift, alt, mod, sizes, pixel }, held) → result
visuals(I, box, o) → { lines, gaps }       what lines up with a placed box (nudges, your own renderer)
measure(a, b) → { lines, dashes, target }  constrain(dx, dy, { shift, lock, zoom }) → { dx, dy, axis }
round(box, step = 1) · mods(event) → { shift, alt, mod } · fmt(v)
constants  T { in: 80, out: 160, flash: 700 } · SNAP { threshold: 6, release: 8, touch: 10, pen: 8, lock: 4, slop: 3 }
           OUT cubic-bezier(.23,1,.32,1) · IN cubic-bezier(.4,0,1,1)
CSS hooks  .sg-overlay .sg-pills .sg-sels .sg-lines .sg-bands .sg-line .sg-dash .sg-mark .sg-band .sg-sel .sg-handle .sg-hover
           .sg-pill .sg-size [data-side="center" | "below" | "right" | "left" | "above" | "below-span"]
           --sg-guide --sg-band --sg-select --sg-handle --sg-on --sg-font --sg-pill-shadow
```

## Checker reference

```
node scripts/check-smart-guides.mjs [dirs…] [options]
  --only <rules>   comma separated: canvas-units, modifiers, move-layout, sticky, rounding, threshold
  --json           machine-readable output
  --check          exit 1 when there are ✗ findings (CI, pre-commit)
  --all            list every ? finding instead of folding them per file
```

It reads JS/TS, JSX/TSX, Vue, Svelte, Astro and HTML, and skips `node_modules`, build folders, dot-folders, tests, fixtures, stories and minified bundles. It only looks at files that snap on a drag (snap or guide words plus a drag and geometry, or a known library), so scroll-snap, snapshots and sheet snap points don't count. Project facts (a zoom, a ⌘/Ctrl read or snap toggle, shiftKey, keydown modifiers, requestAnimationFrame, rounding) are per package, so one good file in a monorepo doesn't excuse the rest. It knows Konva's `GUIDELINE_OFFSET` and `getLineGuideStops`, Fabric's `aligningLineMargin` and `getZoom()`, react-moveable's `snapThreshold`, interact.js `modifiers.snap`, react-rnd and react-draggable `grid`, and tldraw and Excalidraw's snapping. It is a regex heuristic, not a parser: it doesn't follow listeners attached through wrapper helpers, any division of a threshold counts as scaling it by the zoom, the keyboard and Shift checks are package-wide, and thresholds with bare names (`tolerance`, `margin`) are skipped to keep the noise down. Confirm each finding in context.
