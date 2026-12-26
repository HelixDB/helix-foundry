---
name: table-behaviors
description: Make data tables behave like a crafted product instead of a default <table> — a sticky header and pinned first column with opaque backgrounds and their own stacking order, whose shadow and hairline appear only once content scrolls under them; sortable headers that cycle ascending, descending and none with an arrow that rotates instead of swapping, aria-sort on the right <th>, rows that glide to their new places in 280 ms, and a sort that survives every refetch; column resizing with an 8 px hit area on the divider, a live guide line, min and max widths, double-click to autofit and widths that persist; hover and selected rows, a checkbox column with shift-click ranges and an indeterminate select-all, a bulk-action bar that slides in while its count rolls; row actions that wait for hover on a mouse but are always visible on touch; whole-row click that never swallows the buttons inside it or a text selection; keyboard grid navigation (role=grid, roving tabindex, arrows, Home/End, PageUp/PageDown, Enter to edit, Escape) with one focus ring that glides from cell to cell; right-aligned tabular numbers with aligned decimals, truncation with a tooltip only when cut, copy cell, inline edit that doesn't move the layout, status pills, an em dash for empty values; compact, default and comfortable densities switched without a jump; skeleton rows that match the columns, empty and error states inside the frame, refetch without blanking; expandable rows that animate their real height; pinned columns on horizontal overflow; virtualization with a stable row height, pagination versus infinite scroll, reduced motion, and screen reader announcements for sort, selection and bulk actions. Ships a zero-dependency runtime (table, sortable, resizable, selectable, grid, rowClick, expand, density, refetch and more) with a CSS file, and a checker for the classic misses. Use when building or reviewing any data table, data grid, admin list, CRM or access-review list, invoices, users, logs or audit table, TanStack Table, AG Grid, MUI DataGrid, Mantine or shadcn data-table, and whenever the user says the table "feels default", "jumps when data loads", "columns shift", "the header scrolls away / rows show through the header", "sorting is confusing", "can't tell which way it's sorted", "can't resize columns", "select all is broken", "row actions don't show on mobile", "clicking the menu opens the row", "can't select text in the table", "the table flashes on refresh", "numbers don't line up", or asks for sticky headers, frozen or pinned columns, sortable or resizable columns, row selection, bulk actions, keyboard navigation, inline editing, density toggles, expandable rows, skeleton or empty states in tables, or virtualized tables.
---

# Table behaviors

Most data tables are a `<table>` with data in it and nothing else decided. The header scrolls away, or it sticks but the rows show through it, or a status badge paints over it on the way up. Clicking "Risk" reorders forty rows in one frame and there is no way to tell which way it sorted, except a ▲ that turns into a ▼. The columns are as wide as their content, so they shift when the data loads, again when you sort, and again on page two. Selecting twelve rows takes twelve clicks, and select-all shows an empty box while five rows are selected. The row is clickable, so clicking its "…" menu opens the row as well, and trying to copy an email from it navigates away. The actions appear on hover, which a phone doesn't have. Refresh replaces the whole table with a spinner, and you lose your place, your selection and your scroll. None of it looks broken in a screenshot. In use, it feels like a prototype.

This skill decides every one of those moments: **the table keeps its shape (fixed column widths, rows that stay while they refresh), every change moves from where it was (rows glide, arrows rotate, heights ease), and every control answers to a mouse, a finger, a keyboard and a screen reader.**

## The behaviours

| Moment | What the table does | Timing | Function |
| --- | --- | --- | --- |
| Content scrolls under the header or the pinned column | A soft shadow fades in under the header, a hairline and shadow beside the pinned column; neither exists at rest | over the first **12 px** of scroll, linked to the scroll (no duration) | `stuck(scroller)` |
| A sortable header is clicked | Cycles ascending → descending → none. `aria-sort` moves to that `<th>`; the arrow fades in pointing up, **rotates** 180° for descending, fades out for none; the visible rows glide to their new places | rows **280 ms** `cubic-bezier(.65,0,.25,1)`; arrow 200 ms same; fade 160 ms `cubic-bezier(.2,0,0,1)` | `sortable(table)` |
| A column divider is dragged | The divider's 8 px hit area takes the pointer; a 2 px guide spans the table's full height on the divider and follows the pointer 1:1; the column resizes live between its min and max; double-click fits the widest value | guide in 120 ms, out 160 ms; autofit **200 ms** `cubic-bezier(.2,0,0,1)` | `resizable(table)` |
| Rows are hovered, checked, shift-clicked | Hover tint (4% of the text colour) on pointer devices only; checked rows tint and their box fills; shift-click checks the range from the last clicked row; select-all shows "some" as indeterminate | hover in 100 ms, out 160 ms `cubic-bezier(.23,1,.32,1)` | `selectable(table, { bar })` |
| The first row is selected | The bulk bar slides up into the frame; its count rolls (up when it grows, down when it shrinks) while its width eases | in **240 ms** from 24 px below `cubic-bezier(.2,0,0,1)`; out 160 ms `cubic-bezier(.4,0,1,1)`; count 220 ms `cubic-bezier(.65,0,.25,1)` | `selectable` |
| A row is clicked anywhere that isn't a control | The row opens; clicks on its buttons, links and checkbox, clicks that end a text selection, and drags of more than 4 px don't | — | `rowClick(table, open)` |
| Arrow keys, Home/End, PageUp/PageDown | Focus moves cell to cell inside one tab stop; one ring glides to the new cell and scrolls it clear of the sticky header and pinned columns | ring **120 ms** `cubic-bezier(.2,0,0,1)`; appears 120 ms | `grid(table)` |
| Enter on a cell | Edits it in place (an input laid over the cell, nothing moves), or steps into the cell's controls; Escape steps back out | — | `edit(cell)` |
| A row's chevron | The detail row opens to its measured height, contents fade in from a quarter of the way; closing is quicker | open `clamp(220, 180 + 0.4·h, 360)` ms `cubic-bezier(.65,0,.25,1)`; close 0.7× on `cubic-bezier(.4,0,.2,1)` | `expand(row)` |
| Density changes | Rows ease to 32, 36 or 48 px; the row you were reading holds its place on screen | **240 ms** `cubic-bezier(.65,0,.25,1)` | `density(table, name)` |
| Data is loading, empty, failed, refreshing | Skeleton rows in the real columns; an empty or error row inside the frame under the header; a refetch keeps every row on screen with a 2 px progress line under the header | progress after **300 ms**, shown at least 500 ms | `loading`, `empty`, `failed`, `refetch` |

Out of scope here, and owned by sibling skills: lists that add, remove and reorder items in general (list-motion: this skill's row glide is a short, table-only FLIP for sorts), edge fades on horizontal overflow (scroll-craft's `edges()`: reference it on the table's scroller, never draw a fixed gradient), menus and popovers opening from their trigger (surface-morph), button, checkbox and field states (interaction-states), sliding indicators in segmented controls and tabs (smooth-state), and changing numbers in general (text-motion: the bulk count's roll here is the small, table-only version).

### Display sizes

On a cover video, a slide or a TV dashboard (rows over ~70 px tall on screen), slow every duration by about 1.5× and hold still for a second between changes. Keep the easings. A sort at display size glides in ~420 ms; the ring in ~180 ms.

## The style

- **The data never sets a width.** `table-layout: fixed`, one `<col>` per column, widths from the header (`data-width`, TanStack `size`, or your design). Text that doesn't fit truncates. A table whose columns come from their content shifts when the data arrives, when it sorts, when the skeleton is replaced and on every page. One column (`data-grow`, usually the main name) takes the slack when the columns are narrower than the frame.
- **Sticky means opaque and stacked.** The header cells and pinned cells paint the table's surface color (never transparent, never a translucent tint), and the stack is fixed: plain cells < pinned cells (z 1) < header (z 2) < the header's pinned corner < overlays. Make the whole `<thead>` sticky rather than each `<th>`: a sticky `<th>` is a stacking context, and the next header cell covers half the resize handle. Use `border-collapse: separate; border-spacing: 0` with borders on the cells; collapsed borders stay behind when cells stick.
- **The shadow means "something is under me."** At rest the header has its plain bottom line and the pinned column has no edge at all. Over the first 12 px of scroll the header gets a soft shadow below it, the pinned column a hairline and shadow to its right. Same for the bottom of a sticky footer.
- **Sort in three states, on a real button.** The header label is a `<button>` inside the `<th>`; `aria-sort="ascending" | "descending"` sits on the `<th>` of the sorted column only. Clicking cycles ascending → descending → none (none restores the source order). Numbers and dates sort by value (`data-value` with the raw number or ISO date), text with `Intl.Collator({ numeric: true })` so "Item 10" follows "Item 9", ties keep their order, and empty values sort last in both directions.
- **The arrow rotates, it never swaps.** One arrow glyph per header. None → ascending fades it in pointing up; ascending → descending rotates it 180° in 200 ms; descending → none fades it out and only then resets the rotation. Unsorted headers show the arrow at 40% on hover, so the column says it can sort.
- **Rows glide, briefly.** Rows that were visible slide from their old place to the new one in 280 ms, all landing together; the row travelling furthest draws on top. Rows that weren't on screen fade in where they land (200 ms) instead of streaking in from far away, and rows that end off screen don't animate. Use `transform` only.
- **The sort is state, not DOM order.** Keep `{ key, dir }` in your state (and the URL, for shareable views), sort every new page of data with it before it renders, and send it to the server for server-side sorting. A refetch, a poll or a websocket update must never put the rows back in the server's order. `sortRows(rows, state, get)` does the client side.
- **Resizing has a target, a guide and limits.** The hit area is 8 px centred on the divider (`cursor: col-resize`); the visible line darkens on hover and becomes a 3 px bar in the neutral selection colour while dragging. While the pointer is down, a 2 px guide runs the full height of the visible table on the column's edge. Columns stop at their min (64 px, or what their header needs) and max (640 px). Double-click fits the widest value in the column, header included. Widths are saved per table (`localStorage`, or the user's settings) and restored before the first paint. Shift+←/→ on a focused header resizes by 8 px for keyboard users.
- **Selection is a column of real checkboxes.** 40 px wide, 16 px boxes (5 px radius, a 1.5 px edge at 26% of the text colour, filled with the primary colour when checked), first after any drag handle, `user-select: none`. Click toggles one; shift-click sets the whole range from the last clicked row to the same state (and never selects text); select-all is checked when all are, indeterminate when some are (`input.indeterminate` is a property: React needs a ref), and clicking it in either partial or empty state selects all. Escape clears. A selected row gets `aria-selected="true"` and a faint tint of the focus blue (6%), plus the filled checkbox, so it isn't colour alone.
- **The bulk bar arrives with the first selection.** It floats over the bottom of the frame (it doesn't push the table), says "12 selected" with the number in tabular figures, holds the bulk actions and a clear button. It slides in from 24 px below in 240 ms, out in 160 ms; the number rolls in its slot while the slot's width eases, so the label beside it never jumps.
- **Row actions: hover on a mouse, always on touch.** Hide them only inside `@media (hover: hover) and (pointer: fine)`, reveal them on `:hover`, `:focus-within` and for the selected row, and leave them visible everywhere else. A phone has no hover: actions that wait for one never appear. Fade them in 120 ms; keep their column's width reserved so nothing shifts when they appear.
- **The row is clickable; its contents still work.** One delegated handler on the table opens the row, and returns early when the target is inside a link, button, input, label or `[data-tb-stop]`, when the click ends a text selection (or the press started while text was selected), or when the pointer moved more than 4 px. The row keeps a real `<a>` in its main cell, so ⌘/Ctrl-click and middle-click open a new tab and keyboard users have a link. Never `user-select: none` on rows, never `preventDefault()` on their mousedown, and never wrap a row in an `<a>`.
- **Keyboard is a grid with one tab stop.** `role="grid"` on the table (native cells map to grid cells); `tabindex="0"` on the active cell only, `-1` on every other cell and on every control inside cells. Arrows move one cell, Home/End to the row's ends, Ctrl+Home/End to the grid's corners, PageUp/PageDown by a screen of rows. Enter or F2 edits an editable cell, or steps into the cell's controls; Escape steps back to the cell. Space toggles the row's selection; Ctrl/⌘+C copies the cell. A cell with one control (the select-all box, a header's sort button) puts focus on that control directly. For a read-only table that doesn't do all this, use plain table semantics or `role="table"`, never `role="grid"` without the keys.
- **One ring that follows the cell.** A single 2 px inset ring with a 6 px radius, drawn over the table, glides between cells in 120 ms when focus moves by keyboard. It shows only after a key press (a click puts focus in the grid without it) and stays on the cell when the table scrolls. The cells keep a transparent outline so forced-colors mode still shows focus.
- **Numbers line up.** Numeric columns, header included, are right-aligned in tabular figures (`font-variant-numeric: tabular-nums`). Every value in a column has the same number of decimals; when the data can't (12.25 beside 82.4 beside 64), pad with hidden zeros (`alignDecimals`) so the points stack. Units go in the header ("Spend, $"), not in every cell. Dates are left-aligned and in one format per column.
- **Truncate with an ellipsis, explain only what's cut.** Long text ends in an ellipsis at its column's edge; a tooltip with the full value appears after 500 ms of hover (at once on keyboard focus), and only when the cell is actually cut (`scrollWidth > clientWidth`). Never a tooltip on a value that's already fully visible, never a native `title`.
- **Copy a cell, see it copied.** Ctrl/⌘+C on a focused cell, or a copy button that appears with the row actions, copies the raw value; the cell's tint fades out over 600 ms and "Copied" is announced.
- **Edit in place without moving anything.** The editor is an input laid over the cell's padding box with the same font, size and alignment; the old value stays underneath at `visibility: hidden`, so the column, the row and the rows below don't move by a pixel. Enter and Tab save, Escape cancels, blur saves. Save optimistically; on failure, put the old value back, mark the cell and say why.
- **Statuses are soft tinted pills with words.** A 22 px pill with a 7 px radius: the status tone at 12% behind the word, the word in the tone mixed toward the text colour at 12 px/500, and a 6 px dot in the tone. Never a saturated fill, never colour alone, never more than one pill per cell. A risky number is the destructive colour, nothing more. Empty values are an em dash in the muted colour, never blank, "null", "N/A" or 0 when the value is unknown; give it accessible text ("No value").
- **Density changes the row, not the type.** Compact 32 px, default 36, comfortable 48, with the same 13 px text and padding. The row height is one registered custom property, so it eases over 240 ms instead of snapping, and the row the user was reading (the focused one, or the first under the header) is held at its position on screen through the change. Remember the choice per table.
- **States live inside the frame.** The header always stays. Loading the first time shows skeleton rows (8, or as many as fit) in the real columns: a short right-aligned bar in numeric columns, a box in the checkbox column, text bars of varied but stable lengths; they pulse gently, they don't shimmer across. Empty is one row under the header, about five rows tall, that says why and offers the next step ("No apps match 'zoom'. Clear filters"). An error is a row with the reason and Retry. None of these replace the table with a spinner.
- **Refetch never blanks the table.** Sorting, paging, filtering, polling and retrying keep the current rows on screen with `aria-busy="true"` and a 2 px progress line under the header (after 300 ms, kept at least 500 ms), then swap rows in place by key. Selection, expanded rows, focus and scroll come back by key. If the refetch fails, the old rows stay with an error row on top ("Couldn't refresh. Showing the last loaded rows. Retry"). In React Query, `placeholderData: keepPreviousData`; `isFetching` is never a reason to unmount the table.
- **Expand to the real height.** A detail row is its own `<tr>` with one cell spanning the columns, collapsed with `hidden`. It opens by animating its wrapper's measured height (no `max-height: 1000px` guess, which clips tall content and makes the close stall), contents fading in from 25%; the chevron rotates 90° over the same time. Close in 0.7× the time. After opening, the height goes back to `auto` so the content can still grow.
- **Horizontal overflow keeps its anchors.** The checkbox and name columns pin left (`tb-pin`; their offsets are the widths before them), actions may pin right, and everything else scrolls under them. The table's scroller gets `overscroll-behavior: contain` and a stable gutter; its edge fades come from scroll-craft's `edges()`.

## The look

The CSS file's defaults are one quiet, neutral foundation, written as tokens: 13 px text on 22 px lines (`--tb-text`, `--tb-leading`); a 36 px header row a step off the rows (`--tb-head-fill`, 2.5% of the text colour) with 12 px labels at 500 in the muted colour, the sorted one in the text colour; the row's name at 500; 36 px rows; 10 px cell padding; hairlines at 8% of the text colour (`--tb-line`); hover at 4% (`--tb-hover`); selected rows in a breath of the focus blue (6%); a 14 px frame radius, 8 px controls and 7 px pills; and colour only where it means something: status pills (the tone at 12% behind the word, a 6 px dot in the tone), a destructive number, and the keyboard cell (`--tb-ring`, a 2 px inset ring over a 7% fill). Checkboxes are 16 px with a 5 px radius and a 1.5 px edge at 26% of the text colour, filled with the primary colour. The bulk bar is a floating dark pill with a soft shadow in both themes. Hover and colour changes ease on `cubic-bezier(.23,1,.32,1)`. People and app marks are 20 px: photos in circles with a 10% inset hairline, brand marks at 13–16 px on a neutral tile with a hairline.

Every token reads a shadcn-style project variable first (`--foreground`, `--muted-foreground`, `--background`, `--popover`, `--border`, `--ring`, `--primary`, `--primary-foreground`, `--destructive`, `--control-background`, `--option-green`…, `--radius`, `--ease-out`), with this foundation as the fallback, so a project that has them gets its own look with no edits. Override any `--tb-*` to go further. Dark mode follows a `.dark` class (or the system setting when the page has no theme class): `rgb(17 17 17)` surfaces, a `rgb(26 26 26)` popover for the bulk bar, hairlines at 6–8% white.

## Keyboard and screen readers

- **Announce what changed, once.** One polite live region (`role="status"`): "Sorted by Risk, descending" after a sort, "12 selected" 400 ms after a selection settles (one message for a shift-click range, not twelve), the result of a bulk action ("3 apps revoked. Undo"), "Copied", and refetch failures. Never announce on every keystroke of a filter.
- **Name every control.** Row checkboxes "Select Okta", select-all "Select all", the chevron "Show details for Okta" with `aria-expanded`, icon buttons by their action, the resize handle `role="separator"` with `aria-valuenow`, min and max.
- **Counts for big tables.** With virtualization or pagination, `aria-rowcount` on the table (the full count) and `aria-rowindex` on each rendered row, so "row 340 of 2,000" is still true.
- **Busy, not gone.** `aria-busy="true"` on the table while it refetches; the skeleton rows are `aria-hidden`.

## Large data

- **Virtualize from about 300 rows**, or as soon as the DOM gets slow (TanStack Virtual, react-window, or your own). Keep the header in the same scroll container as the rows (sticky) so it stays in sync for free; if it must live outside, mirror `scrollLeft` with a transform on every scroll event, never with a timer.
- **Rows have one stable height per density**, so offsets are exact and nothing jumps while scrolling. Variable content goes in the expandable detail row (measure it once when it opens), not in a taller row. Overscan 5–10 rows. Keep the focused row and selected rows' state in data, not in DOM nodes that get recycled, and keep the focused row mounted.
- **Paginate when people look things up, compare or come back**: admin lists, audits, access reviews, invoices. The URL holds the page, the total is known, Back returns to the same rows, and selection can span pages ("Select all 2,000"). 25, 50 or 100 per page; the page size is remembered.
- **Scroll infinitely when people browse a stream**: logs, activity, events, search results ranked by relevance. Load the next page 1–2 screens before the end, show skeleton rows at the bottom while it loads, keep a count ("1,240 events"), and never put a footer or totals row below an infinite list.
- **Never both.** "Load more" is the middle ground for short lists; it moves focus to the first new row.
- **Sorting, filtering and selection with server data** happen on the server, with the state in the query; select-all then means "all matching", said in words.

## Reduced motion

Under `prefers-reduced-motion: reduce` nothing glides, slides, rolls or eases: sorts reorder in place, the bar appears, density and expand change at once, the ring jumps to the cell, the skeleton holds still. Every state still changes, and every announcement is still made. CSS `@media (prefers-reduced-motion)` doesn't stop `el.animate()`; the runtime checks `matchMedia` itself, and so must any table motion written by hand.

## Workflow

### 1. Find what behaves like a default

```bash
node <this-skill>/scripts/check-table-behaviors.mjs src
```

It lists div tables with no table or grid roles (and `role="grid"` with no keyboard handling), sortable headers with no `aria-sort`, number cells or number columns that aren't right-aligned or use proportional figures, row actions hidden until hover with nothing for touch, clickable rows that swallow their own buttons or a text selection, select-all checkboxes with no indeterminate state (and selection with no shift-click), sticky headers with no background or no z-index (and collapsed borders), expand animations to a fixed `max-height`, tables whose column widths come from their data, and tables that blank out while they refetch. `✗` is almost certainly a problem; `?` needs a look in context. `?` findings fold per file; `--all` lists each one. Read every finding before changing anything.

### 2. Write the table's behaviour sheet

Before touching code, write one line per behaviour for each table the user asked about: column widths and which one grows, which columns pin, which sort and how (client or server, default sort), whether rows select and what the bulk actions are, what a row click does, which cells edit, which rows expand, the densities offered, and the empty, error and refetch states in words. Most tables need about twelve lines. Anything left blank is a default the user will notice.

### 3. Bring in the runtime and the CSS, or use the library's hooks

If the table is TanStack Table, AG Grid, MUI DataGrid or Mantine DataTable, keep it and set its options to match the sheet: TanStack `columnResizeMode: "onChange"` with `size`/`minSize`/`maxSize` and `table-layout: fixed`, `enableMultiSort: false`, `sortDescFirst: false`, `getIsSomeRowsSelected()` for the indeterminate box, `placeholderData: keepPreviousData` on the query; then add what the library leaves out (aria-sort, the arrow, the guide, row-click guards, the ring) from the runtime's functions. For everything else, copy `scripts/table-behaviors.js` and `scripts/table-behaviors.css` into the project (e.g. `src/lib/`) so it doesn't depend on this skill being installed. The JS is one ES module with no dependencies (about 47 KB of commented source, 15 KB gzipped; every behaviour is its own export, so a bundler keeps only what you import). In a project with shadcn-style tokens the CSS picks them up by itself (see The look); otherwise map `--tb-ink`, `--tb-surface`, `--tb-line`, `--tb-select`, `--tb-ring` and `--tb-radius` to the design system's variables.

```html
<div class="tb-frame"><div class="tb-scroll"><table class="tb" id="review">
  <thead><tr>
    <th class="tb-check tb-pin"><input type="checkbox" aria-label="Select all"></th>
    <th class="tb-pin" data-key="app" data-width="240" data-grow><button class="tb-sorter"><span class="tb-label">App</span><svg class="tb-arrow">…</svg></button></th>
    <th class="tb-num" data-key="risk" data-width="96"><button class="tb-sorter"><span class="tb-label">Risk</span><svg class="tb-arrow">…</svg></button></th>
    <th data-key="status" data-width="140">Status</th><th data-key="actions" data-width="88" data-fixed><span class="tb-sr">Actions</span></th>
  </tr></thead>
  <tbody>
    <tr data-key="okta"><td class="tb-check tb-pin"><input type="checkbox" aria-label="Select Okta"></td>
      <td class="tb-pin"><a class="tb-row-link" href="/apps/okta">Okta</a></td>
      <td class="tb-num" data-value="82.4" data-edit>82.4</td><td><span class="tb-pill red">Revoke</span></td>
      <td><div class="tb-actions"><button class="tb-btn">Review</button></div></td></tr>
    <tr class="tb-detail" hidden><td colspan="5"><div class="tb-reveal"><div>…details…</div></div></td></tr>
  </tbody></table></div>
  <div class="tb-bulk" hidden><span class="tb-count"></span>&nbsp;selected <button>Revoke</button> <button>Export</button></div>
</div>
```

```js
import { table } from "./lib/table-behaviors.js";

const t = table(document.getElementById("review"), {
  id: "access-review",                                   // widths, sort and density are remembered under this key
  bar: document.querySelector(".tb-bulk"),
  onOpen: row => router.push(`/apps/${row.dataset.key}`),
});
densityControl.onchange = e => t.density(e.target.value);                   // "compact" | "default" | "comfortable"
reload.onclick = () => t.refetch(() => api.apps(query), rows => renderRows(rows));   // rows stay; sort and selection survive
row.querySelector(".tb-toggle").onclick = () => t.expand(row);
```

### 4. Wire it in React (and other frameworks)

Keep the state in React (sort, selection, expanded rows, density, widths), render rows by key, and use the runtime for what React doesn't do: the glide, the ring, the guide, the roll and the guards.

```jsx
import { sortRows, glide, grid, rowClick } from "./lib/table-behaviors.js";
const NEXT = { none: "ascending", ascending: "descending", descending: "none" };

function ReviewTable({ rows }) {
  const ref = useRef(null);
  const [sort, setSort] = useState({ key: "risk", dir: "descending" });
  const sorted = useMemo(() => sortRows(rows, sort, (r, k) => r[k]), [rows, sort]);   // new data keeps the order
  useLayoutEffect(() => {
    const g = grid(ref.current), c = rowClick(ref.current, r => navigate(`/apps/${r.dataset.key}`));
    return () => { g.destroy(); c.destroy(); };
  }, []);
  const onSort = key => glide(ref.current, () => flushSync(() =>                       // measure, render, glide
    setSort(s => ({ key, dir: NEXT[s.key === key ? s.dir : "none"] }))));
  const ariaSort = key => sort.key === key && sort.dir !== "none" ? sort.dir : undefined;
  return (
    <table ref={ref} className="tb">
      <thead><tr>… <th className="tb-num" aria-sort={ariaSort("risk")}><button className="tb-sorter" onClick={() => onSort("risk")}>
        <span className="tb-label">Risk</span><ArrowUp className="tb-arrow" /></button></th> …</tr></thead>
      <tbody>{sorted.map(r => <Row key={r.id} row={r} />)}</tbody>
    </table>
  );
}
```

- **Glide around the state change:** `glide(table, () => flushSync(() => setSort(next)))` measures the rows, lets React reorder them synchronously, then animates. Rows must be keyed by id, never by index.
- **Select-all:** `<input type="checkbox" ref={el => el && (el.indeterminate = some && !all)} checked={all} />`. Shift-click: keep the last clicked id; on `e.shiftKey`, set every id between it and this one to this box's new state.
- **Don't let React own what the runtime sets:** `aria-sort` and `aria-selected` either come from your state or from the runtime, not both. The ring, guide and progress line are the runtime's own elements inside `.tb-frame`.
- **Vue and Svelte:** the same, with a template ref and `watch` / `$effect`.

### 5. Verify

- **Widths hold.** Load with an empty table, then with data, then sort, then page: `getBoundingClientRect().width` of every header cell is identical at each step. Skeleton rows have the same column edges as the real ones.
- **Sticky.** Scroll down and right in a long, wide table: nothing shows through the header or the pinned column, no badge or avatar paints over them, the shadow and hairline appear only after the first pixels of scroll.
- **Sort.** Click a header three times: ascending, descending, back to the original order; `aria-sort` follows; the arrow rotates rather than swapping. Trigger a refetch while sorted: the order holds. Scrub the glide (`a.pause(); a.currentTime = 140`): rows are half way, nothing jumps at the end.
- **Resize.** Drag a divider past its max and its min; double-click it; reload: the widths are back.
- **Selection.** Click a row's box, shift-click five rows down: six selected, select-all indeterminate, bar in with the count rolled to 6, one announcement. Escape clears.
- **Row click.** Click the row's menu button, its checkbox, its link with ⌘ held, and drag-select a value in it: none of these opens the row; a plain click does.
- **Touch.** In device emulation (or a phone), row actions are visible on every row without tapping.
- **Keyboard only.** Tab into the table (one stop), move with arrows, Home/End, PageDown; edit a cell with Enter and leave with Escape; the ring follows every move and the page itself never scrolls.
- **Density and expand.** Switch densities while scrolled half way down: the row under the header stays put. Expand a row with tall content: nothing clipped, no stall on close.
- **States.** Throttle the network: first load shows skeleton rows, a refetch keeps the rows and shows the line, a failed refetch keeps the rows with an error row, an empty filter shows the empty row under the header.
- **Reduced motion, screen reader.** Emulate reduced motion: every state still changes, nothing moves. With VoiceOver or NVDA: the sort direction, the selection count and bulk results are read.
- **Run the checker again** and report what is fixed and what is left as `?` on purpose.

State what you could not check (a real phone, Safari, a screen reader, 10,000 rows), rather than implying it was.

## Edge cases

- **Server-side sorting.** The click updates the state and the URL, the rows refetch with the old ones on screen, and the glide runs when the new order renders (`glide(table, () => render(rows))`). Rows that came from another page fade in where they land.
- **Multi-sort.** Shift-click on a header adds a secondary sort; show its rank as a small number beside the arrow and announce "then by Owner". Keep it off unless the users need it.
- **Pinned columns and resize.** Resizing a pinned column moves the pinned offsets of the ones after it; the runtime recomputes them on every layout. Keep pinned columns under about 40% of the frame's width, or nothing is left to scroll.
- **Nested interactive cells** (a select in a cell, a combobox editor): Enter steps into the control and the grid stops handling arrows until Escape. Controls that need Escape themselves (an open menu) close first; a second Escape returns to the cell.
- **Row heights and wrapping.** A row that wraps text breaks the stable height that virtualization needs; truncate instead, and put the long text in the expanded row or a tooltip.
- **Selection across pages.** After "select all on this page", offer "Select all 2,000 apps" in the bulk bar; the count then says 2,000, and bulk actions run on the query, not on ids.
- **Bulk actions that remove rows.** The rows leave with list-motion's `exit()`; the bar says what happened with Undo for a few seconds, then clears the selection.
- **Totals and footers.** A sticky `<tfoot>` with the same opaque background, z-index and shadow rules as the header; numbers in it right-aligned like their columns.
- **Very narrow screens.** Below ~600 px, a table with more than three columns becomes a list of cards (name, the two most important values, status), or keeps the first column pinned and scrolls the rest with scroll-craft's edge fades. Don't shrink the text.
- **Old browsers.** `@property` (row height easing, Chrome 85, Safari 16.4, Firefox 128) falls back to an instant density change; sticky `<thead>` needs Safari 15+. The runtime needs the Web Animations API and `ResizeObserver`.

## Runtime reference

```
table(el, opts) → controller                every behaviour below on one <table class="tb">
  id         localStorage key for widths, sort and density (omit: nothing is remembered)
  bar        the bulk bar element (.tb-bulk with a .tb-count inside)      onOpen(row, event)  rows open on click
  resize | sort | select | grid: false   switch one off                 onEdit(cell)  your own editor
controller   sort(key, dir?) · sortState · select · grid · widths · expand(row, open?) · density(name)
             loading(opts) · empty({ title, body, action }) · failed({ message, retry })
             refetch(work, render) → Promise · refresh() (after you re-render rows) · destroy()

stuck(scroller, { ramp: 12 })               --tb-top / --tb-left 0 → 1 over the first 12 px of scroll
pin(table)                                  left offsets for th.tb-pin columns and their cells
sortable(table, { onSort, persist, duration, compare }) → { state, set(key, dir), apply({ animate }) }
sortRows(rows, { key, dir }, get) → rows    the same order for data you render yourself
glide(table, mutate, { duration: 280 }) → Animation[]   table-only FLIP for visible rows
resizable(table, { min: 64, max: 640, step: 8, persist, onResize }) → { widths(), set(i, w), fit(i), nudge(i, dir) }
selectable(table, { bar, count, onChange, say }) → { selected(), set(keys, on), toggle(row, shift), clear(), sync() }
roll(el, value, { duration: 220 }) → Animation[]        the bulk count's roll
rowClick(table, open, { link: "a.tb-row-link" }) → { destroy }
grid(table, { onEdit, pageSize, resize, select, ring: true }) → { active, move(r, c, { keyboard }), key(name), placeRing(cell) }
edit(cell, { commit(value, cell) → string | Promise, done(saved) })
copy(cell, { text, say: "Copied" }) → Promise<boolean>
truncation(table, { delay: 500 })           tooltips on cut-off .tb-trunc cells only
alignDecimals(table)                        hidden zeros so decimals stack in .tb-num cells
expand(row, open?, { duration }) → Animation[]          the next tr.tb-detail > td > .tb-reveal
density(table, "compact" | "default" | "comfortable", { duration: 240 }) → Animation[]
loading(table, { rows: 8 }) · empty(table, opts) → tr · failed(table, opts) → tr
refetch(table, work, render, { sort, select, gridApi }) → Promise
announce(text)                              the shared polite live region
constants   EASE cubic-bezier(.65,0,.25,1) · OUT cubic-bezier(.2,0,0,1) · IN cubic-bezier(.4,0,1,1)
            RETURN cubic-bezier(.4,0,.2,1) · T (every duration above) · DENSITY { compact: 32, default: 36, comfortable: 48 }
CSS hooks   .tb-frame .tb-scroll .tb .tb-pin .tb-pin-edge .tb-check .tb-num .tb-sorter .tb-label .tb-arrow .tb-resize
            .tb-guide .tb-ring .tb-actions .tb-row-link .tb-trunc .tb-tip .tb-pill(.green|.amber|.red|.blue|.quiet) .tb-danger .tb-none
            .tb-value .tb-editor .tb-editing .tb-detail .tb-reveal .tb-toggle .tb-skel .tb-state .tb-btn .tb-progress
            .tb-bulk .tb-count .tb-roll .tb-sr [data-density] [data-key] [data-value] [data-width] [data-min] [data-max]
            [data-grow] [data-fixed] [data-edit] [data-tb-state] [data-tb-error] --tb-row --tb-top --tb-left
            --tb-font --tb-text --tb-leading --tb-ink --tb-muted --tb-surface --tb-popover --tb-border --tb-line --tb-edge --tb-hover
            --tb-head-fill --tb-select --tb-selected --tb-ring --tb-control --tb-primary --tb-danger --tb-green --tb-orange --tb-red
            --tb-blue --tb-quiet --tb-bar --tb-on-bar --tb-pad --tb-head --tb-radius --tb-radius-control --tb-radius-pill --tb-out --tb-ease
```

## Checker reference

```
node scripts/check-table-behaviors.mjs [dirs…] [options]
  --only <rules>   comma separated: grid-role, aria-sort, numeric, touch-actions, row-click,
                   select-all, sticky, expand, widths, refetch
  --json           machine-readable output
  --check          exit 1 when there are ✗ findings (CI, pre-commit)
  --all            list every ? finding instead of folding them per file
```

It reads JS/TS, JSX/TSX, Vue, Svelte, Astro, HTML (Angular and Alpine templates included) and CSS/SCSS/Less, `<style>` blocks and styled-components, and skips `node_modules`, build folders, dot-folders, tests, fixtures, stories and minified bundles. Project facts (aria-sort in use, `table-layout: fixed`, tabular figures on the table) are per package, so one good example in a monorepo doesn't excuse the rest. It knows TanStack Table's sorting, selection and sizing APIs, React Query's `isFetching` and `keepPreviousData`, React Aria's selection slot, Tailwind's `group-hover:`, `sticky`, `bg-`, `z-`, `text-right` and `tabular-nums`, and column definitions with `accessorKey`/`field` and an alignment. It is a regex heuristic, not a parser: it can't see styles a component library applies at runtime, it can't tell that a generic cell renderer aligns numbers from column metadata, and it reads a whole file as one table. Confirm each finding in context.
