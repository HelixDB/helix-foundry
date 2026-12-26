---
name: focus-flow
description: Make a product fully usable from the keyboard — focus that always lands somewhere sensible, and a key for every common action, shown by one ring that glides. Focus returns to the trigger when a dialog, menu, popover or sheet closes (and to a sensible fallback when the trigger is gone, such as the same control re-rendered, the next row or the nearest region's heading, never <body>); after a delete it moves to the same control in the next row, else the previous row, else the empty state's action, before the row leaves; after a client-side route change it lands on the new page's h1 with tabindex=-1, the title is announced politely, a new page starts at the top and Back restores the scroll position and the link you followed; a skip link appears on the first Tab and lands on the main heading; roving tabindex gives toolbars, tab lists, menus, listboxes and radio groups one tab stop with arrows, Home, End and typeahead inside; modals are made modal with inert (or <dialog>.showModal()), never with a Tab keydown trap. Keyboard shortcuts for common actions — j/k or arrows to move (held keys repeat), Enter or o to open, Esc to go back with focus returning to the row, e to archive, Delete, Backspace or Shift+3 (#) to delete at once with an undo window instead of a confirm dialog, z to undo, x and Shift+x to select ranges, / to focus search, g-then-i sequences to navigate, Space and Shift+Space to page through a list with focus kept in view, ⌘ or Ctrl+Enter to submit, and ? for a sheet of the shortcuts that work where focus is; ⌘ on Mac and Ctrl elsewhere, shown correctly; never while typing in an input, textarea or contenteditable or while an IME composes; scoped to the focused region or list; single-key shortcuts that can be turned off or remapped and remembered (WCAG 2.1.4); no clashes with browser or screen-reader keys; every action announced in a live region ("Archived · Press Z to undo"); kbd chips in tooltips, menus and buttons with aria-keyshortcuts. One focus ring on its own layer glides between elements in 140–260 ms, follows each corner's radius, shows only for :focus-visible, never moves on a mouse click, rides along with elements that scroll or animate, sits in the top layer with modal dialogs and steps aside in forced-colors mode; a development watcher flags the moment focus falls to <body>; reduced motion keeps every move and drops the glide. Ships a zero-dependency runtime (ring, modal, returnFocus, leaving, routes, roving, skip, keys, sequence, undoable, hint, sheet, shortcuts, remap, watch) with a CSS file, and a checker for the classic misses. Use when building or reviewing keyboard accessibility, keyboard shortcuts or hotkeys, dialogs, modals, drawers, menus, popovers, inboxes, lists with delete, archive or remove, SPA routing (React Router, TanStack Router, Vue Router, Next.js, SvelteKit, Angular), toolbars, tabs, app shells with a header or sidebar, or any custom widget, and whenever the user says "focus gets lost", "focus jumps to the top", "Tab starts over after closing the modal", "after deleting, the keyboard is stuck", "screen reader doesn't announce the new page", "skip link doesn't work", "Tab goes through every toolbar button", "Tab escapes the modal", "the focus ring is ugly / jumps / shows on click", "add keyboard shortcuts", "Gmail / Linear / Superhuman style keys", "j and k navigation", "shortcuts fire while I type", "Cmd doesn't work on Windows", "show keyboard shortcuts", "press ? for help", "hotkeys", "keybindings", "remap shortcuts", "undo instead of confirm", "focus-visible", "focus trap", "roving tabindex", "inert", "aria-keyshortcuts", "keyboard accessibility", "WCAG 2.1.1 keyboard", "2.1.4 character key shortcuts", "2.4.3 focus order", "2.4.7 focus visible" or "2.4.1 bypass blocks", or asks for focus management, focus restoration, a gliding or animated focus ring, skip links, keyboard-friendly deletes, route announcements, shortcut sheets or kbd hints.
---

# Focus flow

Most products decide what happens when you click and leave the keyboard to chance. You close a dialog and the next Tab starts from the logo, because focus went to `<body>` with the dialog. You delete the third row of a list and your place in it is gone; the screen reader says nothing. You press a link in the sidebar, the page changes, and focus is still on the sidebar link, or on nothing, while a screen reader hears silence. Getting to the content means pressing Tab through the whole header on every page, because there is no skip link. A toolbar of twelve buttons is twelve Tab presses to get past. The modal "traps" focus with a Tab handler, so a screen reader's virtual cursor walks straight out into the page behind it. Someone wrote `outline: none` because the ring looked ugly on click, and keyboard users lost their place. And the common actions have no keys at all, so archiving forty messages is forty trips to a button; or they have keys that fire while you type an "e" into the search box, only exist as ⌘ on Windows, hide behind a confirm dialog, and are listed nowhere. None of it shows up in a screenshot. In use, the keyboard feels like a second-class way in.

This skill makes the keyboard a first-class way to use the product: **focus never falls to `<body>` — every close, delete and navigation hands it to a named place — every common action has a key that is announced, undoable, visible and out of the way while you type, and one ring shows keyboard users where they are, gliding from place to place instead of blinking.**

## Where focus goes

| Moment | Where focus goes | Timing | Function |
| --- | --- | --- | --- |
| A dialog, menu, popover or sheet closes | Back to its trigger. If the trigger is gone: the same control re-rendered (same `id` or `data-ff-key`), then the caller's fallback, then the same control in the next item (else the previous), then the nearest region's heading, then the page's h1. Never `<body>` | at the **start** of the exit, not after it; the ring glides back | `modal(el, { trigger })`, `returnFocus(trigger)` |
| A row is deleted (or archived, removed, revoked) | The same control in the next row; else in the previous row; else the empty state's action (or its heading); else the list's label | in the frame of the press, **before** the row starts leaving; the row's exit runs after | `leaving(row)` → `land()` |
| A client-side route change | The new page's h1 (`tabindex="-1"` for the visit); Back returns to the link that was followed. The title is announced politely. A new page starts at the top (or its `#hash`); Back restores the saved scroll position | after the new page renders (and after its view transition); announced **100 ms** later | `routes()` → `arrived()` |
| The first Tab on a page | The skip link, the first focusable thing in `<body>`; Enter lands on the main heading | in **180 ms** from 8 px above, `cubic-bezier(.2,0,0,1)`; out in 120 ms `cubic-bezier(.4,0,1,1)` | `skip()`, `.ff-skip` |
| Arrow keys in a toolbar, tab list, menu, listbox or radio group | The next item; the group is one tab stop and remembers its last item | at once; the ring glides | `roving(group)` |
| A modal opens | Its `[autofocus]` element, else its first field, else its first control; everything outside is `inert` | at the **start** of the enter | `modal(el)` |
| Keyboard focus moves anywhere | One ring glides from the old place to the new one, following the new radius and shape | **140 ms + 0.2 ms per px** of travel, at most **260 ms**, `cubic-bezier(.2,0,0,1)` | `ring()` |
| Keyboard focus arrives with no ring showing | The ring grows out of the element's edge (from the gap to its full width) | **160 ms** `cubic-bezier(.2,0,0,1)` | `ring()` |
| A click focuses something | No glide, ever. Buttons show no ring; text fields show it in place at once, as browsers do | instant | `ring()` |
| Focus goes nowhere (a click on empty space) | The ring fades where it is | **120 ms** | `ring()` |
| Focus falls to `<body>` in development | A warning naming the element that was removed, hidden, disabled or made inert while it had focus, and a dashed box where it was | box for 1.6 s | `watch()` |

Out of scope here, and owned by sibling skills: the ⌘K command menu itself (command-palette: this skill gives it its key and its hint); what the focus ring looks like (interaction-states: 2 px, a 2 px gap, the ink or brand colour, following the radius — this skill reads its tokens and moves that ring); surfaces opening from their trigger and closing back into it (surface-morph: this skill decides where focus goes when they close); the row's exit animation (list-motion's `exit()`); focus inside data grids, cell to cell (table-behaviors' `grid()`, which has its own ring for cells: use it for tables and this one for everything else); focus on the first invalid field after a failed submit (form-flow); route transition motion (page-transitions: focus moves after its transition finishes); the undo toast's own motion and stacking (toast-stack: this skill gives it its words and its key); sliding indicators in tabs and toggles (smooth-state).

### Display sizes

On a cover video, a slide or a kiosk (controls over ~60 px tall on screen), slow every duration by about 1.5× and hold still for a beat between moves. Keep the easings. The ring then glides in 210–390 ms and grows in 240 ms; the skip link arrives in 270 ms.

## Keys for common actions

| Action | Keys | What happens | Function |
| --- | --- | --- | --- |
| Move through items | `j` / `k`, `↓` / `↑` | Focus moves to the next or previous item; the ring glides. Held, the key repeats and the ring chases it in **80 ms** glides | `keys(list, …)` + `roving().next()` |
| Open | `Enter`, `o` | The item opens (a detail view, a route); focus lands on its heading | `keys`, `routes().arrived()` |
| Go back, close | `Esc` | Back to the list; focus returns to the row that was opened | `returnFocus(row)` |
| Archive | `e` | At once; the row leaves, focus is on the next row, "Archived · Press Z to undo" is announced and shown | `undoable()` + `leaving()` |
| Delete | `#`, `Delete`, `Backspace` | The same, never a confirm dialog | `undoable()` |
| Undo | `z` | The newest action comes back, in its place, with focus on it; "Archived undone" | `undoable()` |
| Select | `x`, `Shift+x` | Toggle the row; with Shift, the range from the last one; "3 selected" | `selection()` |
| Search | `/` | Focus jumps to the search field; `Esc` goes back to where you were | `keys(document, …)` |
| Navigate | `g` then `i` (inbox), `g` then `s`… | Two keys within **1.2 s**; the second key alone does nothing | `sequence()` |
| Page | `Space`, `Shift+Space` | The list scrolls by 85% of its height and focus moves to the first item in view | `page()` |
| Submit | `⌘↵` / `Ctrl+Enter` | Sends the form, also from inside its fields | `keys`, `{ inputs: true }` |
| Shortcuts | `?` | A sheet of the keys that work where focus is, as kbd chips, with the off switch | `sheet()` |

These are the defaults people already know from Gmail, Linear and GitHub; keep them unless the product has its own. The rules:

- **Typing is never a shortcut.** No shortcut fires while focus is in an input, textarea, select or contenteditable (or a combobox, textbox or searchbox role), or while an IME is composing (`isComposing`, keyCode 229): an "e" typed into search is an "e". Only chords that can't be text (`⌘↵`, `Esc` to leave the field) opt in with `inputs: true`.
- **⌘ on Mac, Ctrl elsewhere, and say so.** Write `mod+Enter`; it's `metaKey` on Apple platforms and `ctrlKey` everywhere else. Every chip shows the platform's own names: `⌘↵`, `⇧X` on a Mac; `Ctrl+Enter`, `Shift+X` on Windows and Linux. Never hard-code `metaKey` alone, or a "⌘K" label.
- **Single keys can be turned off and changed** (WCAG 2.1.4): speech input "types" letters, and a brushed key shouldn't archive mail. One setting turns every single-character shortcut off (modified keys, arrows and Esc keep working), each action can take another key or none, and both are remembered (`localStorage`, or the user's settings). The ? sheet carries the switch.
- **Never the browser's or a screen reader's keys.** Not ⌘/Ctrl+T, W, N, L, R, F, P, Tab, the number keys, ⌘/Alt+arrows, F5, F6, F11, F12, Ctrl+Option combinations (VoiceOver) or Alt+F4; `keys()` refuses them with a warning. Single letters are safe: screen readers in browse mode keep them, and pass them on in focus mode, where the user meant them for the page.
- **Shortcuts belong to where focus is.** A list's keys are bound to the list and work while focus is in it; page keys (`/`, `?`, `g` sequences) are bound to the document; the innermost scope answers first. With a modal open, only the modal's keys work. Enter and Space stay with the button, link or checkbox they're on.
- **Every action is announced.** One polite live region says what happened in words, with the way back: "Archived · Press Z to undo", "3 selected", "Moved to Done". Movement isn't announced: focus moving already is.
- **Destructive keys act at once, and undo.** Archive and delete happen on the key press, the row leaves, focus moves to the next row, and for **5 s** the action can be undone with `z` (and an Undo button in the toast). The newest action undoes first. Never a confirm dialog on a key: people learn to press through it, and it turns one key into three.
- **Keys are visible where the action is.** Buttons and menu items with a shortcut carry `aria-keyshortcuts` and show the key as a kbd chip in their tooltip (after 400 ms of hover, at once on keyboard focus) or inline in the menu; `?` opens a sheet of everything that works in the current scope, grouped, as chips.
- **Movement repeats, actions don't.** A held `j` keeps moving (the ring chases it in short glides); a held `e` archives one row, not twenty. Space and Shift+Space page and keep focus on an item in view, so the ring never stays behind off screen.

## The style

- **Focus always has a destination.** Every action that removes or hides the focused element names where focus goes next, in code, before the element goes. "Wherever the browser puts it" is `<body>`, and the next Tab starts from the top of the page. The order of preference is always: the thing the user was working with, its closest equivalent, the region it lived in, the page's heading.
- **Back to the trigger, at the start of the exit.** When a dialog, menu, popover or sheet closes (Escape, a choice, Cancel, a click outside), focus returns to the control that opened it as the exit begins, so the next key press already works. Remember the trigger itself when it opens: Safari doesn't focus a clicked button, so "whatever was focused" is `<body>` there. If the user already moved focus somewhere else on purpose (clicked another field), leave it.
- **When the trigger is gone, the nearest sensible place.** The menu's "Delete" removed the row its button lived in; a filter re-rendered the list. Try, in order: the same control re-rendered (same `id` or `data-ff-key`), a fallback the caller named, the same control in the next item (else the previous one), the heading of the nearest region, list or dialog, the page's h1. A container that isn't focusable gets `tabindex="-1"` for the visit only.
- **Deletes move focus first, then remove.** Pick the successor while the row still exists: the same control in the next row (the Delete button of the next row, so pressing Delete again keeps working), else the previous row, else, when the list is now empty, the empty state's action ("Invite someone") or its heading. Focus moves in the frame of the press; the row's exit animation runs after, and the ring rides with the next row as it closes the gap. Mark the leaving row so a second quick delete skips it. Announce the result once ("Ada removed. Undo" belongs to the toast).
- **A new page starts at its h1.** After a client-side navigation, focus moves to the new page's h1 (or a `data-ff-route-focus` element, or `<main>` when there is no heading), made focusable with `tabindex="-1"` for the visit. The new title is announced politely 100 ms later. A new page starts at the top, or at its `#hash` target; Back and Forward restore the saved scroll position (per history entry, in `sessionStorage`, with `history.scrollRestoration = "manual"`), and Back returns focus to the link that was followed, if it's on the page. Focus moves with `preventScroll`, after the scroll is set, so the two never fight.
- **The skip link is the first thing in `<body>`.** "Skip to content", `href="#main"`, invisible until it is focused, then a solid 36 px button in the top-left corner above everything, in 180 ms from 8 px above. Hide it with opacity and translate (and `pointer-events: none`), never `display: none` or `visibility: hidden`, which take it out of the tab order. Enter lands on the main heading, not the `<main>` box: a ring around the whole page says nothing, around the h1 it says "you are here". The URL keeps its route (no `#main` added). Add a second one ("Skip to search", "Skip to the editor") only when there is a second destination people need.
- **A group is one tab stop.** Toolbars, tab lists, menus, menu bars, listboxes, radio groups and trees take one Tab press to enter and one to leave. Inside, `tabindex="0"` sits on the active item and `-1` on the rest; arrows move it (Left/Right in horizontal groups, flipped in RTL; Up/Down in vertical ones; both in radio groups), Home and End go to the ends, menus and listboxes add typeahead (letters typed within 500 ms). Toolbars, tabs and menus wrap at the ends; grids don't (table-behaviors owns those). Re-entering the group lands on the item that was active. `disabled` items are skipped; `aria-disabled` items stay reachable so their reason can be read. Arrows never leave a text field's caret: inside a toolbar, Left and Right on an input move the caret.
- **Tabs choose on purpose.** Arrows move focus between tabs; Enter or Space selects (manual activation) unless switching is instant and cheap, in which case selecting on focus is fine (`activate: "focus"`). Either way the tab list stays one tab stop and Tab moves into the panel.
- **Modal means inert, not a Tab handler.** A modal is `<dialog>` with `showModal()` (the browser makes the page inert and puts the dialog in the top layer), or a custom element with `role="dialog"`, `aria-modal="true"` and `inert` on everything outside it: the siblings of the dialog and of each of its ancestors, except live regions. A Tab keydown handler that wraps from the last element to the first is not a trap: the page behind stays in the accessibility tree, a screen reader's virtual cursor and touch exploration walk right out, and every element added later breaks the bookkeeping. With inert, Tab past the last control goes to the browser's own UI and back, which is correct. Escape closes it; the dialog itself goes inert during its exit so focus can't wander back in.
- **Initial focus is the first thing to do.** `[autofocus]` if the dialog says so; else the first field; else the first control that isn't Close; for a destructive confirmation, the least destructive button (Cancel). A dialog that is mostly text to read focuses its heading (`tabindex="-1"`) so the reader starts at the top.
- **One ring, and it moves.** The ring is a single element on its own layer, drawn over the page, sized to the focused element plus the 2 px gap and the 2 px ring, with each corner's radius grown by 4 px (square corners stay square). When focus moves by keyboard, it glides from where it is to the new element in 140 ms plus 0.2 ms per px of travel, at most 260 ms, on `cubic-bezier(.2,0,0,1)`; width, height and radius move with it, so a pill becomes a circle on the way. When no ring was showing, it grows out of the element's edge in 160 ms. It follows the element while it scrolls or animates (a dialog scaling in, a row sliding up), and moves into the top layer with a modal `<dialog>` or an open popover so it is never under the backdrop.
- **Only for the keyboard.** The ring shows when the browser says `:focus-visible`: keyboard focus, and script focus that follows a key press. A click never makes it glide: on a button it shows nothing; on a text field (where browsers show focus on click) it appears in place at once. A pointer press hides a showing ring immediately. Never animate focus for mouse users; they already know where they clicked.
- **The ring belongs to interaction-states.** Its width, gap and colour are interaction-states' tokens (`--ix-ring`, `--ix-ring-width`, `--ix-ring-offset`), read first, so both skills draw the same ring. While the gliding ring is on, each element's own outline turns transparent rather than off, so forced-colors mode (which hides the layer) still draws one in the system colour. An element can ask for an inset ring (`--ff-offset: -4px`) when it is flush with a clipping edge, or its own radius (`--ff-radius`) when it has none: headings get 6 px.
- **Never `outline: none` alone.** Removing the ring without a replacement is the most common way focus gets "lost" on screen. `:focus:not(:focus-visible) { outline: none }` is the only safe removal; a box-shadow ring needs `outline: 2px solid transparent` beside it for forced colors.
- **No positive tabindex.** `tabindex="1"` and up send Tab to those elements first, in number order, then everything else, so the order stops matching the screen. Use `0` and fix the DOM order, or `-1` for things only script focuses.
- **Clickable means focusable.** Anything with a click handler that does something of its own is a `<button>` or an `<a href>`. A `<div onClick>` can't be reached with Tab or pressed with Enter or Space, and a screen reader doesn't call it a button. Click-outside-to-close backdrops are the exception: Escape is their keyboard path.

## Keyboard and screen readers

- **Announce what the focus move doesn't.** Moving focus to the new page's h1 reads the heading; the polite announcement carries the page title ("Billing — Northwind") for screen readers whose focus-following is unreliable. One `role="status"` region per page (`announce(text)`), one message per change, never `aria-live="assertive"`.
- **Headings are focusable only while they're focused.** `tabindex="-1"` is added for the visit and removed on blur, so clicking the heading text later doesn't focus it, and Tab never stops on it.
- **Name the destination.** Skip links say where they go ("Skip to content"), dialogs are labelled by their heading (`aria-labelledby`), groups by their purpose (`aria-label="Formatting"` on the toolbar), and the empty state that takes focus after the last delete has a heading that says why it's empty.
- **`aria-activedescendant` is the other pattern.** A combobox or a listbox that keeps focus on its input points at the active option with `aria-activedescendant` instead of moving focus; the ring then belongs to the option's own highlight (command-palette, search-ux). Don't mix it with roving tabindex in one widget.
- **Say the keys, too.** Every control with a shortcut has `aria-keyshortcuts` ("E", "Shift+3", "Meta+Enter"), which screen readers read with its name; the kbd chips beside it are `aria-hidden` so the key isn't read twice. The ? sheet is a labelled modal that starts at its title.
- **Hidden means inert.** Content that is `aria-hidden="true"` must not hold focusable elements (`watch()` reports focus landing there); closed panels and off-screen drawers are `hidden` or `inert`, not just transparent.

## Reduced motion

Under `prefers-reduced-motion: reduce` the ring jumps to the new element instead of gliding, and appears without growing; the skip link and key tooltips appear in place, and Space pages without smooth scrolling. Focus moves exactly the same way, every announcement is still made, and the ring is still drawn. CSS `@media (prefers-reduced-motion)` doesn't stop `el.animate()`; the runtime checks `matchMedia` itself, and so must any focus motion written by hand.

## Workflow

### 1. Find where focus gets lost and keys misfire

```bash
node <this-skill>/scripts/check-focus-flow.mjs src
```

It lists dialogs, menus and popovers with no focus return (and library options that switch it off, like Radix `onCloseAutoFocus={e => e.preventDefault()}` or MUI `disableRestoreFocus`), delete handlers that remove the focused row without moving focus, client-side routers with no focus management after navigation, app shells with no skip link (and skip links that point at a missing id or can't be focused), positive tabindex, `outline: none` with nothing in its place, focus traps built from a Tab keydown handler instead of inert, click handlers on elements a keyboard can't reach, and the shortcut misses: page-wide shortcuts that fire while typing or composing, single-key shortcuts with no off switch, `metaKey` without `ctrlKey` (or the reverse), shortcuts with no visible hint and no ? sheet, destructive keys behind a confirm or with no undo, and page-wide handlers that swallow Space or the arrows. `✗` is almost certainly a problem; `?` needs a look in context. `?` findings fold per file; `--all` lists each one. Read every finding before changing anything.

### 2. Write the focus and key map

Before touching code, write one line per moment for the screens the user asked about: for each surface (dialog, menu, popover, sheet), where focus goes when it opens and where it returns, including when its trigger can be gone; for each list with delete, archive or remove, the successor rule and the empty state's target; for routes, the target on arrival and on Back; the skip link's destination; every group that should be one tab stop and its axis; anything focused from script (search results, toasts that hold actions). Then the keys: for each list or region, its actions and their keys from the table above, which are destructive (and get undo), which repeat, the page-wide keys and sequences, and where each key is shown (a tooltip, a menu, the sheet). Most products need about twenty-five lines. Anything left blank is `<body>`, or a key nobody can find.

### 3. Bring in the runtime and the CSS

Copy `scripts/focus-flow.js` and `scripts/focus-flow.css` into the project (e.g. `src/lib/`) so it doesn't depend on this skill being installed. The JS is one ES module with no dependencies (about 51 KB of commented source, 17 KB gzipped; every behaviour is its own export, so a bundler keeps only what you import). The CSS reads interaction-states' ring tokens and shadcn-style tokens (`--primary`, `--destructive`, `--radius`) first; map `--ff-ring` and `--ff-skip-bg` otherwise.

```html
<body>
  <a class="ff-skip" href="#main">Skip to content</a>
  <header>…</header>
  <nav aria-label="Workspace">…</nav>
  <main id="main"><h1>Members</h1>…</main>
</body>
```

```js
import { ring, skip, routes, roving, modal, leaving, watch } from "./lib/focus-flow.js";

ring();                                                    // one gliding ring for the whole page
skip();                                                    // skip links land on the main heading
const nav = routes();                                      // after each render: nav.arrived()
roving(document.querySelector("[role=toolbar]"));          // one tab stop, arrows inside
if (import.meta.env?.DEV) watch();                         // warns the moment focus falls to <body>

const rv = roving(list, { items: "[role=option]" });
keys(list, {                                               // the list's keys: work while focus is in it
  "j, ArrowDown": { id: "next", label: "Next", group: "Move", repeat: true, run: () => rv.next() },
  "k, ArrowUp": { id: "prev", label: "Previous", group: "Move", repeat: true, run: () => rv.prev() },
  "Enter, o": { id: "open", label: "Open", group: "Move", run: (e, row) => open(row) },
  "e": { id: "archive", label: "Archive", group: "Actions", run: (e, row) => undoable(
    () => { const land = leaving(row); api.archive(row.dataset.key); row.remove(); land(); return row; },
    row => restore(row), { say: "Archived" }) },          // "Archived · Press Z to undo"; z brings it back
});
keys(document, {                                           // page keys: never while typing
  "/": { id: "search", label: "Search", group: "Go to", run: () => focus(search) },
  "g i": { id: "go-inbox", label: "Inbox", group: "Go to", run: () => router.push("/inbox") },
  "mod+Enter": { id: "send", label: "Send", group: "Compose", inputs: true, run: () => form.requestSubmit() },
});
sheet();                                                   // ? lists what works where focus is
hint(archiveButton, "e", { tip: "Archive" });               // aria-keyshortcuts="E" + a chip in the tooltip
settings.onchange = e => shortcuts({ single: e.target.checked });   // the off switch, remembered

invite.addEventListener("click", e => {
  const m = modal(dialog, { trigger: e.currentTarget, onClose: el => exit(el) });   // inert outside, focus in, Escape out
  cancel.onclick = () => m.close();                        // focus back on "Invite" as the exit starts
});

list.addEventListener("click", e => {
  const del = e.target.closest("[data-action=delete]"); if (!del) return;
  const row = del.closest("li"), land = leaving(row, { empty: "#members-empty" });   // focus moves now
  api.remove(row.dataset.key); row.remove(); land();       // land() only acts when the list became empty
});
```

### 4. Wire it in React (and other frameworks)

Keep the state in React; use the runtime for the decisions React doesn't make: where focus goes, the ring and the announcements.

```jsx
import { routes, leaving, modal } from "./lib/focus-flow.js";
const nav = routes();

function RouteFocus() {                                    // once, inside the router
  const { pathname } = useLocation();
  useEffect(() => { nav.arrived(); }, [pathname]);         // after the new page has rendered
  return null;
}

function MemberRow({ member, onRemove }) {
  return <li data-key={member.id}>{member.name}
    <button data-action="delete" onClick={e => {
      const land = leaving(e.currentTarget.closest("li"), { empty: "#members-empty" });
      flushSync(() => onRemove(member.id));                // the row is gone before land() looks
      land();
    }}>Remove</button></li>;
}

function InviteDialog({ trigger, onClose, children }) {
  const ref = useRef(null);
  useLayoutEffect(() => { const m = modal(ref.current, { trigger, onClose }); return () => m.close(); }, []);
  return createPortal(<div ref={ref} aria-labelledby="invite-title" hidden>{children}</div>, document.body);
}
```

- **Rows keyed by id**, never by index, so the successor `leaving()` picked is the same DOM node after the re-render; `data-key` lets it find a re-rendered one.
- **Library dialogs** (Radix, Headless UI, React Aria, MUI, Vaul) already return focus: keep it on, and when the trigger can disappear, give them the fallback (`onCloseAutoFocus={e => { e.preventDefault(); returnFocus(trigger, { fallback })(); }}`).
- **Next.js and SvelteKit**: call `nav.arrived()` from a client component's effect on `usePathname()`, or in `afterNavigate`. SvelteKit resets focus to `<body>` by default; this replaces that.
- **Vue**: `router.afterEach(() => nextTick(() => nav.arrived()))`; template refs for `leaving` and `modal`.
- **Shortcuts in React:** create the `keys()` controller in a `useLayoutEffect` on the list's ref and destroy it on cleanup; keep the handlers in a ref so re-renders don't rebind. With react-hotkeys-hook or tinykeys already in the project, keep them and add what they leave out: the typing and IME guard (tinykeys has none), `mod` instead of `meta`, `aria-keyshortcuts` and chips (`hint`), the sheet, the off switch and the undo.

### 5. Verify

- **Keyboard only, whole flows.** Unplug the mouse. Tab once on a fresh page: the skip link appears; Enter lands on the h1. Open every dialog and menu with Enter, close it with Escape and with its own buttons: focus is back on the trigger each time. Delete the first, a middle and the last row, then the only row: focus is on the next row's same button, the previous one, then the empty state. Navigate with a link, then Back: the h1, then the link you followed and your scroll position. Focus never lands on `<body>` (`document.activeElement` in the console).
- **Groups.** Every toolbar, tab list and menu takes one Tab to enter and one to leave; arrows, Home and End move inside; re-entering lands on the last active item.
- **Keys.** In a list: j, k and arrows move (hold j: it repeats), Enter opens and Esc comes back to the same row, e and # act at once with "· Press Z to undo" announced, z brings the row back with focus on it, x and Shift+x select. Then type j, e, / and # into the search field, a textarea and a contenteditable: they type. With a Japanese IME composing, nothing fires. ⌘↵ works on a Mac and Ctrl+Enter elsewhere, also inside the field. Turn single-key shortcuts off in the sheet, reload: j does nothing, arrows still move. ? shows the keys of the current scope only.
- **Modal.** With a dialog open, Tab and Shift+Tab never reach the page behind; a screen reader's virtual cursor doesn't either (VoiceOver: VO+arrows).
- **The ring.** It glides between controls and changes shape on the way; it never moves on a click; it follows a control that scrolls; it sits above a `<dialog>` backdrop. Scrub a glide: `ring.el.getAnimations()[0].pause()` and step `currentTime`.
- **watch() is quiet.** With `watch()` on, run the flows above: no warnings.
- **Reduced motion and forced colors.** Emulate both (DevTools → Rendering): focus moves the same, the ring jumps; in forced colors each element draws its own ring in the system colour.
- **Run the checker again** and report what is fixed and what is left as `?` on purpose.

State what you could not check (VoiceOver, NVDA, JAWS, a real Safari, Windows High Contrast), rather than implying it was.

## Edge cases

- **The trigger was inside the dialog's own list** (a row's menu opened a confirm that deleted the row): pass `fallback` to `modal()`, or let the default find the same control in the next row, which is what `returnFocus` does when the trigger's item is gone.
- **Nested surfaces.** A menu inside a dialog returns to its button inside the dialog; closing the dialog then returns to the dialog's trigger. Each `modal()` and `returnFocus()` remembers its own trigger.
- **Toasts with actions.** Focus never moves to a toast (toast-stack). An "Undo" after a delete is reachable from a keyboard shortcut or a landmark, not by stealing focus.
- **Infinite lists and "Load more".** Load more moves focus to the first new item; virtualised lists keep the focused row mounted, or `leaving()` has no successor to find.
- **Optimistic deletes that fail.** The row comes back where it was; focus stays where `leaving()` put it, and the failure is announced. Don't yank focus back.
- **Route changes that keep the page** (a filter or tab change written to the URL with `replaceState`): no `arrived()`, focus stays on the control. Only real page changes move focus.
- **Search results updating as you type** keep focus in the field (search-ux); the result count is announced, not focused.
- **Iframes and embeds** take focus into another document, where that document's own ring (or its own `ring()`) shows it; the page's ring doesn't reach inside.
- **Shadow DOM.** The page's `ring()` sees a shadow host as one element; for focus inside a shadow root, give the component its own: `ring({ root: shadowRoot, host: shadowRoot })`.
- **Keyboard layouts.** Match `e.key` (the character), not `e.code` (the position), so `/` and `?` work on AZERTY and QWERTZ; with ⌥ held on a Mac, `e.key` is another character, so modified letters fall back to `e.code`. `#` is Shift+3 on US keyboards and its own key elsewhere: bind the character.
- **Two apps on one page** (an embedded editor): give each its scope; the editor's contenteditable already stops page keys.
- **Shortcuts and screen readers.** In browse mode, NVDA and JAWS keep single letters for their own navigation, which is right: the page's keys work in focus mode (inside the listbox), where the user chose them. Don't put `role="application"` on the page to get them back.
- **Old browsers.** `inert` needs Safari 15.5, Chrome 102, Firefox 112; without it, `modal()` still moves focus in and back but can't stop Tab from leaving. `:focus-visible` needs Safari 15.4. `dialog:modal` and `:popover-open` are feature-tested.

## Runtime reference

```
ring({ root, host, visible }) → { el, layer, show(el, { instant }), hide(instant), update(), target, destroy() }
  root     only focus inside it (default document)          host   the layer's parent (default body, fixed)
  visible  el => el.matches(":focus-visible") (when the ring is drawn)
  glide T.glide 140 + T.perPx 0.2 per px, ≤ T.glideMax 260 · appear T.appear 160 · hide T.hide 120 · OUT

modal(el, { trigger, initial, fallback, within, dismiss: true, onClose(el) → Promise }) → { close({ restore }), open, restore }
  <dialog>: showModal(); otherwise role=dialog, aria-modal, inert on everything outside (up to `within`)
  focus in at once; Escape closes; close() → inert off, focus back, then onClose runs the exit, then hidden

returnFocus(trigger, { fallback }) → restore() → the element focused
  trigger → the same id / data-ff-key → fallback → same control in the next (else previous) item → region heading → h1

leaving(item, { items, within, empty, focus }) → land() → the element focused
  moves focus now to the same control in the next item, else the previous; land() after the DOM update
  finds a re-rendered neighbour by data-key, else the empty state's first control or heading, else the list's label

routes({ main, heading, announce: true, scroll: true, key }) → { arrived({ root, target, title, restore }), save(), destroy() }
  saves scroll per history entry (sessionStorage "ff:routes"), patches pushState to save the outgoing page

roving(group, { items, orientation, wrap, cols, typeahead, activate: "manual" | "focus", onMove }) → { move(i | el), key(name), active, items(), sync(), destroy() }
skip({ root, selector: "a.ff-skip, a[data-ff-skip]" }) → { destroy() }
keys(scope, { "j, ArrowDown": fn | { id, label, group, run(e, target), say, repeat, inputs, when(e) } }, { group }) → { bindings(), trigger(id), rebuild(), destroy() }
  never while typing (unless inputs) or composing; Enter and Space stay with their controls; refuses browser and screen-reader keys
sequence(scope, "g i", run) · undoable(run, revert, { say, key: "z", ms: 5000 }) → { undo(), expire() } · clearUndo()
hint(el, combo, { tip, chip }) → el                         aria-keyshortcuts + kbd chip (or a tooltip with it)
sheet({ host, title, key: "?", scope, within }) → { open(trigger), close(), el, destroy() }
selection(list, { items, say }) → { toggle(item), extend(item), selected(), clear() } · page(scroller, ±1, { items })
shortcuts({ single }) → { single, map } · remap(id, combo | null | undefined) · platform("mac" | "other") · isMac()
format(combo) → "⌘↵" | "Ctrl+Enter" · kbd(combo) → "<kbd>…</kbd>" · chord(combo) → "meta+enter"
watch({ overlay: true, log }) → { found, stop() }
focus(el, { preventScroll: true, reveal: true }) · announce(text) · tabbables(root) · canFocus(el) · glideFor(px)
constants  OUT cubic-bezier(.2,0,0,1) · IN cubic-bezier(.4,0,1,1) · T { glide, perPx, glideMax, appear, hide, repeat, typeahead, announce, sequence, undo }
CSS hooks  .ff-ring .ff-layer .ff-skip .ff-kbd .ff-tip .ff-sheet .ff-sheet-groups .ff-sheet-foot .ff-then .ff-or .ff-sr .ff-lost [data-ff-ring] [data-ff-temp] [data-ff-leaving] [data-ff-roving]
           [data-ff-key] [data-ff-route-focus] [data-ff-role] --ff-ring --ff-ring-width --ff-ring-offset --ff-offset
           --ff-radius --ff-out --ff-in --ff-skip-bg --ff-skip-ink --ff-lost
```

## Checker reference

```
node scripts/check-focus-flow.mjs [dirs…] [options]
  --only <rules>   comma separated: focus-return, delete-focus, route-focus, skip-link, tabindex,
                   outline, keydown-trap, click-target, typing-guard, single-key-off, mod-key,
                   shortcut-hint, destructive-undo, global-prevent
  --json           machine-readable output
  --check          exit 1 when there are ✗ findings (CI, pre-commit)
  --all            list every ? finding instead of folding them per file
```

It reads JS/TS, JSX/TSX, Vue, Svelte, Astro, HTML (Angular templates included) and CSS/SCSS/Less, `<style>` blocks and styled-components, and skips `node_modules`, build folders, dot-folders, tests, fixtures, e2e, stories and minified bundles. Router and skip-link facts are per package, so one good app in a monorepo doesn't excuse the rest. It knows the focus-return switches of Radix, MUI, React Aria, Headless UI, Chakra, Mantine, Ariakit, react-modal and focus-trap; React Router, TanStack Router, Vue Router, Solid, wouter, Angular, Next.js and SvelteKit (the last two as `?`: they announce routes but don't move focus to the content); Tailwind's `outline-none` and `focus-visible:` classes; backdrops that close on click; and shortcuts written as page-wide `keydown` handlers, react-hotkeys-hook (and its `enableOnFormTags`), hotkeys-js, Mousetrap, tinykeys and this runtime's `keys()`. It can't read keys behind constants (`event.key === KEYS.Z`) or a custom hook in another file. It is a regex heuristic, not a parser: it can't follow focus through a hook in another file, it reads a whole file as one component, and it can't see what a component library renders. Confirm each finding in context.
