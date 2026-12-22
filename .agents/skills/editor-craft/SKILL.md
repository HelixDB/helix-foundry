---
name: editor-craft
description: Make a rich-text editor feel like Notion or Linear instead of a bare <div contenteditable> — a slash menu that opens at the "/" (anchored to the trigger character, not the mouse or the moving caret), ranks commands fuzzily with word-start bonuses and keywords, highlights the matched letters, eases its height as the list filters, keeps the side it opened on, shows a live preview of the block beside the list, and is a real listbox with aria-activedescendant on the editor; a floating selection toolbar that waits for the mouse to come up (never pops in and out during a drag), appears once above the selection's first line centred on the selection, then glides with it, flips below when there's no room, keeps the selection when its buttons are clicked, shows pressed marks, and is reachable with Alt+F10; @mentions with stock-photo avatars, recent people first, up to one space in the query, atomic contenteditable=false chips that read as the name and delete in one Backspace; markdown shortcuts (## , - , 1. , [] , > , ```, ---, **bold**, _italic_, `code`, ~~strike~~) that convert the block in place while the marker leaves as a ghost and the text eases from its old size and position into the new one (a FLIP with eased margins, so the blocks below don't jump), undone by one Backspace; one drag handle that follows the hovered block's first line and glides between blocks, a ghost and a drop line, blocks that glide to their new order, and ⌘/Ctrl+Shift+↑/↓ to move without a mouse; a placeholder only on the empty block that holds the caret, saying what that block is ("Heading 2", "List", "To-do"); and a pasted URL that links the selected text, or arrives as a link and turns into a rich chip (icon, title, ID) whose width eases from the URL's, with Backspace to get the plain URL back. Ships a zero-dependency runtime (caretRect, rangeRect, place, fuzzy, rank, suggest, slashMenu, mentions, toolbar, mark, shortcuts, turnInto, placeholders, handles, linkPaste, editor) with a CSS file, and a checker for the classic misses. Use when building or reviewing any rich-text or block editor, notes, docs, comments, issue descriptions, a CMS body field, a chat composer with formatting, Tiptap, ProseMirror, Lexical, Slate, Quill, Draft.js, BlockNote, Editor.js or a hand-rolled contenteditable, and whenever the user says the editor "feels janky", "the toolbar flickers / jumps / shows up in the wrong place / follows the mouse", "clicking Bold loses my selection", "the slash menu is ugly / slow / doesn't filter well / covers the text / jumps around", "mentions are inaccessible / the caret goes inside the mention", "## doesn't make a heading", "markdown shortcuts don't work", "the placeholder shows on every line / the caret sits after the placeholder", "dragging blocks feels cheap", "pasting a link just dumps the URL", or asks for a slash command menu, a bubble menu, a floating or inline toolbar, @mentions, emoji or tag suggestions, input rules, block drag handles, block placeholders, link unfurling or link previews in an editor.
---

# Editor craft

Most rich-text editors are a `contenteditable` with a toolbar bolted on. The toolbar appears where the mouse let go, so it's half way across the screen from a word selected with the keyboard, and it pops in and out on every character of a drag because it mounts on each `selectionchange`. Clicking Bold moves focus to the button, the selection collapses, and nothing turns bold. The slash menu opens at the mouse, or follows the caret as you type the query so it slides a little with every letter; it's a stack of divs a screen reader never hears; it filters "he" to "Checkbox" before "Heading"; and when the list shrinks it snaps to its new height and flips from below the line to above it. Typing "## " leaves two hash marks in the text. The placeholder says "Type '/' for commands" on every empty line of the document, and the caret blinks after it instead of before it. Mentions are coloured text the caret can walk into and split. Pasting a link drops a 90-character URL into the sentence. None of it looks broken in a screenshot. In use, it feels like a demo.

This skill decides those moments: **everything floats from the text (the trigger character, the selection's own rect, the hovered block's first line), nothing mounts twice or moves the selection, and every conversion moves from what was there into what is there now.**

## The moments

| Moment | What the editor does | Timing | Function |
| --- | --- | --- | --- |
| "/" typed at the start of a block or after a space | The menu opens under the "/" (6 px gap, 6 px to its left so the icon column sits under the text), growing from the trigger's x; the first row is active; a preview of the active block shows beside the list | in **200 ms** on a critically damped spring, scale .96 → 1, opacity by 60%; out 140 ms `cubic-bezier(.4,0,.2,1)` | `slashMenu(editor)` |
| The query changes ("/he") | Rows rank fuzzily; rows that stay glide to their new place, new ones fade in, gone ones fade out where they were; the matched letters tint; the menu's height eases; it keeps its side and its x | rows **180 ms** `cubic-bezier(.65,0,.25,1)`; fades 120 ms; height 180 ms same | `suggest`, `rank`, `fuzzy` |
| ↑/↓ (or Ctrl+P/N), Enter/Tab, Escape | The active row's fill moves; the preview cross-fades; Enter runs the command on the block; Escape closes and leaves "/he" as text | fill 120 ms `cubic-bezier(.23,1,.32,1)`; preview 160 ms | `suggest` |
| A command turns the block into a heading, list, quote or code | The block changes type in place: the text eases from its old size and place into the new one; the margins ease so the blocks below follow | **240 ms** `cubic-bezier(.65,0,.25,1)` | `turnInto(block, type)` |
| "## ", "- ", "1. ", "[] ", "> " at a block's start; "```"; "---" | Same conversion; the marker leaves as a ghost that fades and slides back .35em; a bullet, number or box scales in; a code panel's fill fades in; a divider draws from the left. One Backspace right after restores the literal text | 240 ms; marker 160 ms `cubic-bezier(.23,1,.32,1)`; bullet 220 ms spring | `shortcuts(editor)` |
| "**bold**", "_it_", "`code`", "~~s~~" closed | The marks drop and the mark applies; bold eases its weight on a variable font | weight **160 ms** | `shortcuts` |
| The mouse comes up on a selection (or a keyboard selection holds still) | The toolbar appears once, 8 px above the first line, centred on the selection, inside the frame; flips below when there's no room | in **160 ms** fade + 4 px rise; keyboard after **300 ms** idle; out 120 ms | `toolbar(editor, el)` |
| The selection changes while the toolbar is open | It glides to the new centre; it never fades out and back in | **160 ms** `cubic-bezier(.65,0,.25,1)` on `translate` | `toolbar` |
| A toolbar button | The selection stays; the mark toggles; the button's `aria-pressed` follows the selection | fill 120 ms | `toolbar`, `mark` |
| "@" typed | People open under the "@" with avatars, recent first; up to one space in the query; Enter inserts an atomic chip that reads as the name, then a space | menu as above; chip in **180 ms** on the spring, scale .9 → 1 from its left edge | `mentions(editor, { people })` |
| The pointer moves over the document | One handle (+ and a six-dot grip) sits 6 px left of the hovered block, centred on its first line, and glides from block to block; typing hides it | in **120 ms**; glide 120 ms `cubic-bezier(.65,0,.25,1)` | `handles(editor)` |
| The grip is dragged past 4 px | The block dims to 32% in place; a ghost follows the pointer; a 2 px drop line marks the nearest gap; on release every block glides to its new place and the ghost lands on the block | drop line 100 ms; reorder and landing **220 ms** `cubic-bezier(.65,0,.25,1)` | `handles` |
| A block is empty and holds the caret | Its placeholder fades in, saying what it is ("Type '/' for commands", "Heading 2", "List", "To-do"); an empty document shows one on its first block even without focus | **160 ms** | `placeholders(editor)` |
| A lone URL is pasted | Over selected text: the text becomes the link. Otherwise the link goes in at once (fading in); when `unfurl()` answers within 1.5 s it becomes a chip: the width eases from the URL's to the chip's, the URL fades out, icon and title fade in. Backspace right after gives the URL back | link 120 ms; chip **280 ms** `cubic-bezier(.65,0,.25,1)`, content from 30% | `linkPaste(editor, { unfurl })` |

Out of scope here, and owned by sibling skills: how menus and popovers open from their trigger in general (surface-morph: this skill's menus use its spring and origin rule, anchored at the trigger character), the ⌘K command palette and its ranking at page scale (command-palette), hover cards on mentions and links (hover-intent), the chat composer's send, stop and attachments (agent-chat), button hover, press and focus states inside the toolbar (interaction-states), list items entering, leaving and reordering outside an editor (list-motion), changing numbers and streaming text (text-motion), and focus return after dialogs (focus-flow).

### Display sizes

On a cover video, a slide or a demo drawn at 2× or more, slow every duration by about 1.5× and leave a beat (500–800 ms) between moments. Keep the easings. Typing at display size reads at 60–70 ms a character, a little uneven; the caret stays solid while typing and blinks (530 ms on, 90 ms fades) only once it rests.

## The style

- **Float from the text, never from the mouse.** Menus anchor to the trigger character's own rect (`range.getClientRects()` of the "/" or "@"), the toolbar to the selection's line boxes, the handle to the block's first line. `e.clientX` is where a drag ended, which for a keyboard selection is nowhere, and for a long drag is half a line from the words. The anchor is measured from the `Range`, not from `anchorNode.parentElement`: the element around three selected words is the whole paragraph.
- **The caret's rect, everywhere.** A collapsed range has a client rect inside text, but none in an empty block or between two elements (Chrome returns an all-zero rect, Safari none). `caretRect()` falls back to the last character's edge, then to a zero-width probe it inserts and removes, so an empty heading still has a caret 32 px tall at the right place. Never read the caret position from the mouse, a hidden `<span>` left in the document, or `getBoundingClientRect()` of the whole block.
- **The menu stays where it opened.** Its x is the trigger's, not the caret's, so typing the query doesn't slide it. It picks below or above once, by room in the frame (the scroller, not the window, inside an app); while the list shrinks or grows it keeps that side. Max 8 rows visible with the next one cut, so it reads as scrollable; the active row scrolls into view with `block: "nearest"`, instantly.
- **Rank like people type.** A contiguous match beats a scattered one; a match at the start of the text or a word beats one inside a word; one or two letters must start a word ("he" is Heading, never "C**he**ckbox"); keywords ("h2", "ul", "todo") rank just under the title and highlight nothing; ties keep the given order (or recency). Highlight the matched letters with a quiet accent tint, never bold that changes the width. Close the menu after three characters with no result, or on a space when nothing matches; show "No results" until then.
- **The keyboard wins over a resting mouse.** The pointer changes the active row only after it moves inside the menu, so a menu that opens under the cursor doesn't steal the keyboard's choice. Mousedown inside the menu is prevented so the caret stays in the editor.
- **A preview beside the list.** The slash menu's right pane (216 px) shows the active block as it will look, in the document's own type at preview size; it cross-fades in 160 ms as the active row moves. Skip it below ~520 px of free width.
- **The toolbar is one element, mounted once.** Show it on `pointerup` (never during the drag: hide it on `pointerdown` in the editor), or after a keyboard selection holds still for 300 ms. Once open it moves with `translate` transitions; it never re-mounts, re-fades or re-measures from zero per `selectionchange`. Centre it on the selection's bounding box, 8 px above its first line, clamped 8 px inside the frame; below the last line when the top doesn't fit. Hide it when the selection collapses, on Escape, and on typing.
- **Toolbar buttons never take the selection.** `mousedown` on the toolbar is `preventDefault()`ed; buttons are `<button>`s with `aria-pressed` for marks, read from the selection (all of it bold → pressed). The toolbar is `role="toolbar"` with one tab stop and arrow keys; Alt+F10 moves focus into it and Escape returns to the text with the selection intact.
- **Shortcuts convert in place, then get out of the way.** Block rules run only when the space (or the closing character) is typed at the very start of a block, never on paste and never inside code. The marker is removed, the block changes type, and the caret keeps its offset in the text. One Backspace right after restores the literal "## " (Notion and Linear both do), so a user who meant the characters isn't fighting the editor. Inline rules apply when the closing mark is typed and need a non-space right inside the marks (`**bold**`, not `** bold**`).
- **A conversion moves from where it was.** Measure the old text's first line, change the block, measure the new one, and run one transform from `translate(dx, dy) scale(oldSize / newSize)` to none, from the text's top-left. Space blocks with `margin-top` only (margins never collapse into each other); ease the new block's margins from values that put its edges where the old ones were, so the blocks below slide down by the height difference instead of jumping. The marker leaves as a ghost element over its old place. Lists draw their own markers (`::before`), so a new bullet scales in instead of popping.
- **Mentions are atoms that read as names.** `contenteditable="false"` (or the library's atom/decorator/void node), the person's name as the chip's text, the avatar `alt=""`, a link to the profile when there is one, and a normal space after it. The caret never enters it; Backspace deletes it whole. Recent collaborators first while the query is empty; first-name prefix, then last-name prefix, then letters in order.
- **One handle, on the first line.** A single handle for the editor, moved to the hovered block, centred on that block's first line (not the block's middle: a three-line paragraph's handle belongs beside its first line), 6 px left of the text, with + (add below) and the grip. It hides while typing until the pointer moves. The grip is a `<button>` named "Drag to move this block"; ⌘/Ctrl+Shift+↑/↓ moves the caret's block with the same glide and an announcement.
- **Dragging shows where it lands.** Past 4 px the block dims to 32% where it is, a ghost (78% opacity, soft shadow) follows the pointer, and a 2 px line in the accent with a ring at its start marks the nearest gap between blocks; the gaps next to the block itself are no-ops. On release, measure, move, and FLIP every block; the ghost glides onto the block's new place and fades.
- **The placeholder is for the block you're in.** Only the empty block holding the caret shows one, and it names the block's type; an empty document shows "Write something, or press '/' for commands…" on its first block, even unfocused. It's `data-placeholder` drawn by `::after` with `position: absolute; pointer-events: none`, so the caret sits at the start of the line and clicks land in the block. `placeholder=""` does nothing on `contenteditable`; give the editor `aria-placeholder` for screen readers.
- **A pasted link respects the selection.** A lone URL pasted over selected text links that text. Pasted alone, it goes in as a link at once (usable immediately, fading in over 120 ms); when the unfurl answers within 1.5 s with a title, it becomes a chip (16 px icon, title at 500, the ID or source muted) whose width eases from the URL's. Later than that, it stays a link: a chip that arrives while the user has typed on would move their text. Backspace right after the chip turns it back into the URL. Pasted HTML is parsed and sanitised, keeping only the marks and blocks the editor has.

## The look

The CSS file's defaults are one quiet, neutral foundation, written as tokens: 15 px text on 24 px lines (`--ec-text`, `--ec-leading`), headings at 1.875, 1.4 and 1.15 em in weights 650/620/600 with tight tracking (−0.022 to −0.01 em), blocks 2 px apart with headings set off by .6–1.1 em above; 13 px UI type in the menus and toolbar (`--ec-ui`); hairlines at 8% of the text colour (`--ec-line`); row hover and the active row at 7% (`--ec-hover`); a 10 px radius family (12 px menus, 8 px rows and tiles, 6–7 px buttons and chips); popovers on `--popover` with a 1 px edge at 8% and a soft two-layer shadow; and one accent (`--ec-accent`, the focus blue) for the text selection (22%, 34% in dark), pressed marks, matched letters (16%), mention chips (10%) and the drop line. Slash rows are 44 px with a 34 px icon tile (a hairline, the surface colour, 18 px icons at 1.5 px strokes), a 13/500 title, a 12 px muted detail and the markdown hint in a 11 px monospace keycap. Mention rows are 36 px with 22 px photo avatars (an inset 10% hairline). Code blocks are 13 px monospace on the control fill with the language in the corner. Hover and colour changes ease on `cubic-bezier(.23,1,.32,1)`.

Every token reads a shadcn-style project variable first (`--foreground`, `--muted-foreground`, `--background`, `--popover`, `--border`, `--ring`, `--control-background`, `--control-hover`, `--option-blue`, `--radius`, `--ease-out`), with this foundation as the fallback, so a project that has them gets its own look with no edits. Override any `--ec-*` to go further. Dark mode follows a `.dark` class: `rgb(17 17 17)` surfaces, a `rgb(26 26 26)` popover, `rgb(38 38 38)` icon tiles, hairlines at 8% white.

## Keyboard and screen readers

- **Menus are listboxes the editor points at.** The menu is `role="listbox"` with an id and a label ("Commands", "People"); rows are `role="option"` with ids and `aria-selected`; group labels are `role="presentation"`. While it's open the editor (`role="textbox"`, `aria-multiline="true"`) has `aria-controls` (the menu) and `aria-activedescendant` (the active row), and `aria-autocomplete="list"`. Focus never leaves the text.
- **Announce what changed, once.** One polite live region: "10 commands" when the menu opens, "Heading 2" after a conversion, "Mentioned Mira Sol", "Link to Slash menu inline preview", "Moved down". Never per keystroke of the query.
- **Every floating control is reachable.** Alt+F10 into the toolbar (arrows between buttons, Escape back); the handle's actions also exist on the keyboard (⌘/Ctrl+Shift+↑/↓ to move, "/" to turn into, Enter for a new block). The handle's buttons are `tabindex="-1"` so they don't add a tab stop per block.
- **Chips are text.** A mention reads as its name; a link chip is an `<a>` whose text is the title; the avatar and icon are decorative.

## Reduced motion

Under `prefers-reduced-motion: reduce` nothing scales, slides, glides or morphs: menus and the toolbar appear and disappear, conversions change the block at once, reorders jump, chips swap. Every state still changes and every announcement is still made. `@media (prefers-reduced-motion)` doesn't stop `el.animate()`; the runtime checks `matchMedia` itself, and so must any editor motion written by hand.

## Workflow

### 1. Find what behaves like a bare contenteditable

```bash
node <this-skill>/scripts/check-editor-craft.mjs src
```

It lists floating toolbars and menus positioned from the mouse (or from the element around the selection, or mounted on every `selectionchange`), toolbar buttons that take the selection away, slash, mention and suggestion menus with no listbox roles or no active-row ARIA, editors with no markdown shortcuts (input rules off, Lexical without `MarkdownShortcutPlugin`, ProseMirror without `inputRules`, Slate without a shortcuts plugin, a hand-rolled editor with no input handling), mention chips the caret can walk into or that render only an avatar, placeholders that can't work on `contenteditable`, that take clicks, sit in the flow before the caret or show on every empty line, drag handles with no name or no keyboard move, and paste handlers that insert the clipboard's HTML unsanitised. `✗` is almost certainly a problem; `?` needs a look in context. Read every finding before changing anything.

### 2. Write the editor's moment sheet

Before touching code, write one line per moment for each editor the user asked about: the slash commands and their groups, keywords and hints; which markdown shortcuts exist; the toolbar's buttons and where it may go; who can be mentioned and where the list comes from; which hosts unfurl into chips (and what the chip shows); whether blocks drag; the placeholder text for each block type. Anything left blank is a default the user will notice.

### 3. Bring in the runtime and the CSS, or use the library's hooks

For a hand-rolled `contenteditable`, copy `scripts/editor-craft.js` and `scripts/editor-craft.css` into the project (e.g. `src/lib/`) so it doesn't depend on this skill being installed. The JS is one ES module with no dependencies (about 68 KB of commented source, 22 KB gzipped; every part is its own export, so a bundler keeps only what you import).

```html
<div class="ec-frame">
  <div class="ec-editor" contenteditable="true" role="textbox" aria-multiline="true" aria-label="Spec" aria-placeholder="Write something">
    <h2>Launch plan</h2><p>Text…</p><ul class="ec-todo"><li data-checked="false">Ship it</li></ul>
  </div>
  <div class="ec-toolbar" aria-label="Format">
    <button data-mark="bold" aria-label="Bold">…</button><button data-mark="italic" aria-label="Italic">…</button>
    <button data-mark="code" aria-label="Code">…</button><span class="ec-sep"></span><button data-action="link" aria-label="Link">…</button>
  </div>
</div>
```

```js
import { editor } from "./lib/editor-craft.js";

const ed = editor(document.querySelector(".ec-editor"), {
  toolbar: { el: document.querySelector(".ec-toolbar"), onAction: (name) => name === "link" && openLinkPopover() },
  mentions: { people: team.map(p => ({ id: p.id, name: p.name, avatar: p.photo, detail: p.role })), href: p => `/people/${p.id}` },
  links: { unfurl: url => api.unfurl(url) },          // { title, icon (svg string or URL), meta } or null; only hosts you know
  slash: { commands: [...COMMANDS, { id: "image", title: "Image", detail: "Upload or embed", group: "Media", run: ctx => insertImage(ctx) }] },
});
```

With a library, keep it and give it the same behaviour; use the runtime for what it leaves out (the geometry, the morph, the listbox wiring, the chip):

- **Tiptap.** Input rules come with each node (keep `enableInputRules` on; StarterKit has headings, lists, quote, code and rules). `BubbleMenu` already anchors to the selection with Floating UI; give it `updateDelay` (about 250 ms) and `shouldShow` that returns false while the pointer is down, and `onMouseDown={e => e.preventDefault()}` on its buttons, or `editor.chain().focus()` in each handler. Slash and mention menus: `@tiptap/suggestion` with `char: "/"` / `"@"`; place your list with `place(el, props.clientRect(), { lock })` from the runtime and render it with the classes above (listbox, options, `aria-activedescendant` on `editor.view.dom`). `Mention` nodes are atoms already. `Placeholder` with `showOnlyCurrent: true` and a function per node type. `Link` with `linkOnPaste: true` (on by default) and `autolink`.
- **Lexical.** `MarkdownShortcutPlugin` with the `TRANSFORMERS` you support; `LexicalTypeaheadMenuPlugin` for slash and mentions (its `anchorElementRef` sits at the trigger; render a listbox into it); a floating toolbar positioned from `createDOMRange(...)` / the selection's `getClientRects()` (the playground's `getDOMRangeRect`), shown on `pointerup`.
- **ProseMirror.** `inputRules({ rules: [textblockTypeInputRule(/^(#{1,3})\s$/, schema.nodes.heading, m => ({ level: m[1].length })), wrappingInputRule(/^\s*([-+*])\s$/, schema.nodes.bullet_list), …] })` plus `undoInputRule` on Backspace; `view.coordsAtPos(from)` / `(to)` for toolbar anchors; `turnInto`'s FLIP around the transaction (measure the DOM node before `dispatch`, animate after).
- **Slate.** `ReactEditor.toDOMRange(editor, editor.selection).getClientRects()` for the anchor; a `withShortcuts` plugin overriding `insertText`; mentions as void inline elements.

### 4. Wire it in React (and other frameworks)

React owns the document only when you use a library; with a hand-rolled `contenteditable`, let the browser and the runtime own the DOM and read the content out on change (`ed.el.innerHTML`, or your serializer), never re-render the editable subtree from state on each keystroke.

```jsx
import { editor } from "./lib/editor-craft.js";

function Notes({ initialHTML, people, onChange }) {
  const ref = useRef(null), bar = useRef(null);
  useLayoutEffect(() => {
    ref.current.innerHTML = initialHTML;                                // once; the DOM is the editor's from here
    const ed = editor(ref.current, { toolbar: { el: bar.current }, mentions: { people } });
    const save = () => onChange(ref.current.innerHTML);
    ref.current.addEventListener("input", save);
    return () => { ref.current?.removeEventListener("input", save); ed.destroy(); };
  }, []);
  return (
    <div className="ec-frame">
      <div ref={ref} className="ec-editor" contentEditable suppressContentEditableWarning aria-label="Notes" />
      <div ref={bar} className="ec-toolbar" aria-label="Format">
        <button data-mark="bold" aria-label="Bold"><Bold /></button><button data-mark="italic" aria-label="Italic"><Italic /></button>
      </div>
    </div>
  );
}
```

- **Geometry only:** in a Tiptap or Lexical React app, import just `caretRect`, `rangeRect` and `place` and keep your own components; give menus the listbox wiring and the `.ec-pop` / `.ec-option` styles.
- **Morph around the library's change:** `const before = measure(node); editor.commands.setNode("heading", { level: 2 }); requestAnimationFrame(() => morphFrom(before))`, or call `turnInto()` on a hand-rolled block.
- **Vue and Svelte:** the same, with a template ref and `onMounted` / `$effect`, and `destroy()` on unmount.

### 5. Verify

- **Slash menu.** Type "/" in an empty block, in the middle of a sentence after a space, and right after a letter ("and/or"): it opens for the first two only. Type "he": Heading 1–3, nothing else, the menu's height eases, its x doesn't move, it doesn't flip. ↓ moves the active row and the preview; Enter converts the block; Escape leaves "/he" as text. Open it with the mouse resting where the menu appears: the first row stays active. Open it near the bottom of a scroller: it opens above and stays above.
- **Toolbar.** Drag-select slowly across a line: nothing appears until the mouse comes up, then one fade. Shift+→ a few words: it glides, it doesn't blink. Click Bold: the text is bold, still selected, the button pressed. Select the first word of the document: the toolbar is inside the frame. Shift+arrow select with the keyboard only: it appears ~300 ms after you stop. Alt+F10, arrows, Escape.
- **Shortcuts.** "## " at the start of a line with text in it: the text grows into a heading without the lines below jumping; Backspace gives "## " back. "- ", "1. ", "[] ", "> ", "```", "---" in empty and non-empty blocks; "**bold**", "`code`". Paste "## not a heading": stays text. Scrub the morph (`a.pause(); a.currentTime = 120`): half way, no jump at the end.
- **Mentions.** "@", "mi", Enter: a chip with the avatar and name, a space after it; arrow keys skip over it; one Backspace deletes it; VoiceOver reads the name.
- **Handle.** Hover a three-line paragraph: the handle is beside its first line. Move between blocks: it glides. Drag a block: dim, ghost, drop line, glide on release. ⌘/Ctrl+Shift+↑/↓ moves it from the keyboard.
- **Placeholders.** Three empty lines: only the one with the caret shows a placeholder; it says "Heading 2" in a heading. Empty the whole document and blur: the first line still shows one. Click on the placeholder text: the caret lands at the start.
- **Links.** Paste a URL over a selected word: the word links. Paste one alone: a link at once, a chip when the title arrives (throttle the network past 1.5 s: it stays a link). Backspace right after the chip: the URL. Paste rich HTML from a web page: only supported marks survive.
- **Reduced motion, screen reader.** Emulate reduced motion: every change still happens, nothing moves. With VoiceOver or NVDA: the menu's rows are read as you arrow, conversions and mentions are announced.
- **Run the checker again** and report what is fixed and what is left as `?` on purpose.

State what you could not check (Safari's caret rects, IME composition in Japanese or Chinese, Android's virtual keyboard, a screen reader, a 5,000-block document), rather than implying it was.

## Edge cases

- **IME composition.** Never run shortcuts or open menus while `event.isComposing` (or between `compositionstart` and `compositionend`): a Japanese user typing "＃" mid-composition must not get a heading. Check the input event's `isComposing` before every rule.
- **Mobile.** There's no hover: the handle appears for the block holding the caret (tap), and the toolbar sits below the selection so the system's own selection menu above it stays visible. Keep menus above the virtual keyboard (`visualViewport` height as the boundary).
- **Scrolling and resizing.** Re-place open menus and the toolbar on scroll and resize in a `requestAnimationFrame` (`ctl.place()`, `toolbar.update({ now: true })`); close the slash menu when its trigger scrolls out of view.
- **Long selections.** A selection taller than the viewport anchors the toolbar to its first visible line, not its first line off screen.
- **Undo.** The library's undo should treat a conversion as one step after the literal characters, so ⌘Z after "## " first gives back "## ", like Backspace. In a hand-rolled editor, `execCommand` keeps the browser's undo stack; direct DOM edits (the runtime's conversions) don't, which is why Backspace-to-undo exists.
- **RTL.** Menus align to the trigger's right edge (`align: "end"`), the handle sits on the right, and the marker ghost slides right.
- **Collaboration.** Remote edits move the anchor: re-place from the range, never from a stored rect. A remote cursor inside a block being converted keeps its offset.
- **Huge documents.** One handle and one toolbar, never one per block; measure only the blocks near the pointer; `reorder()` FLIPs only blocks within a screen of the move.
- **Old browsers.** `linear()` (Chrome 113, Safari 17.2, Firefox 112) falls back to `cubic-bezier(.2,.8,.2,1)`; `:has()` in the mention style degrades to an "@" before the avatar. The runtime needs the Web Animations API.

## Runtime reference

```
editor(el, opts) → { slash, mentions, toolbar, shortcuts, placeholders, handles, links, destroy() }   everything on one contenteditable
  layer        where menus, the toolbar ghost and the handle live (default: the editor's offset parent, .ec-frame)
  slash        { commands, onRun(cmd, ctx), preview(cmd) → html, max: 8, boundary, nudge: -6 } | false
  mentions     { people | search(q) → Promise, onPick(person, chip), href(person), max: 6, boundary }
  toolbar      el | { el, boundary, gap: 8, onAction(name, button), marks }
  links        { unfurl(url) → { title, icon, meta } | Promise | null, onLink(a) } | false
  shortcuts · placeholders · handles     options for each part, or false

caretRect(range?) → rect                      the caret's own rect, in empty blocks and at element edges too
rangeRect(range?) → rect + { lines, first, last }   line boxes of a selection, wrapped-line artefacts removed
place(el, anchor, { side, align, gap: 6, margin: 8, boundary, lock, flip }) → { x, y, side }   writes translate + transform-origin
fuzzy(query, text) → { score, hits } | null · rank(query, items, { title, keywords, limit }) → [{ item, hits }] · highlight(text, hits)
suggest(editor, { trigger, items | search, render, onPick, label, noun, max, spaces, preview, boundary, nudge })
            → { el, open, active, key(name), move(d), update(), pick(i), close(), place(), destroy() }
slashMenu(editor, opts) · mentions(editor, opts) · insertMention(range, person)
toolbar(editor, el, opts) → { shown, update({ now }), show(), hide(), pointer(isDown), destroy() } · mark(editor, tag, attrs)
shortcuts(editor, { blocks: BLOCK_RULES, inline: INLINE_RULES, onConvert }) → { input(e), undo(), destroy() }
turnInto(block, type, { strip, lang, duration: 240 }) → { el, anims }   p h1 h2 h3 bullet numbered todo quote code divider
placeholders(editor, { text, empty, types }) → { update(), destroy() }
handles(editor, { frame, onMove, threshold: 4 }) → { show(block), hide(), begin(block, x, y), move(x, y), end(), destroy() }
reorder(editor, mutate, { duration: 220 }) → Animation[]
linkPaste(editor, { unfurl }) → { paste(text), chip(a, meta), revert(chip?), destroy() }
blocks(editor) · blockOf(editor, node) · typeOf(block) · setCaret(node, offset) · currentRange(root) · announce(text)
constants   ENTER (spring) · EASE cubic-bezier(.65,0,.25,1) · OUT cubic-bezier(.23,1,.32,1) · RETURN cubic-bezier(.4,0,.2,1)
            T (every duration above) · COMMANDS · ICONS · PREVIEWS · BLOCK_RULES · INLINE_RULES · URL_RE
CSS hooks   .ec-frame .ec-editor .ec-todo [data-checked] [data-placeholder] [data-lang] .ec-new .ec-ghost .ec-link
            .ec-mention .ec-chip .ec-chip-in .ec-chip-icon .ec-chip-title .ec-chip-meta .ec-avatar
            .ec-pop .ec-menu .ec-slash .ec-mentions .ec-menu-body .ec-menu-list .ec-group .ec-option .ec-icon .ec-option-text
            .ec-option-title .ec-option-detail .ec-hint .ec-empty .ec-leaving .ec-preview .ec-preview-page
            .ec-toolbar .ec-sep [data-state] [data-side] .ec-handle .ec-handle-add .ec-handle-grip .ec-drop .ec-dragging .ec-ghost-wrap .ec-sr
            --ec-font --ec-mono --ec-text --ec-leading --ec-ui --ec-ink --ec-muted --ec-faint --ec-surface --ec-popover --ec-line
            --ec-control --ec-hover --ec-accent --ec-select --ec-radius --ec-pop-shadow --ec-tile --ec-out --ec-ease --ec-glide
```

## Checker reference

```
node scripts/check-editor-craft.mjs [dirs…] [options]
  --only <rules>   comma separated: toolbar-anchor, toolbar-focus, listbox, shortcuts, mention-aria,
                   placeholder, drag-handle, paste
  --json           machine-readable output
  --check          exit 1 when there are ✗ findings (CI, pre-commit)
  --all            list every ? finding instead of folding them per file
```

It reads JS/TS, JSX/TSX, Vue, Svelte, Astro, HTML and CSS/SCSS/Less, `<style>` blocks and styled-components, and skips `node_modules`, build folders, dot-folders, tests, fixtures, stories and minified bundles. Project facts (which editor library, whether markdown shortcuts or a keyboard block move exist) are per package, so one good editor in a monorepo doesn't excuse the rest. It knows Tiptap (`enableInputRules`, StarterKit options, `BubbleMenu`, `linkOnPaste`), Lexical (`MarkdownShortcutPlugin`), ProseMirror (`inputRules`, `coordsAtPos`, `posAtCoords` as hit-testing), Slate (`toDOMRange`, `withShortcuts`), Quill, BlockNote, and menu libraries that supply listbox roles themselves (cmdk, Radix, Headless UI, React Aria, Downshift, Ariakit, Base UI). It is a regex heuristic, not a parser: it can't see roles a shared component adds in another file (custom row components are `?`), it can't tell a sharing popover's suggestions from an editor's, and it reads a whole file as one editor. Confirm each finding in context.
