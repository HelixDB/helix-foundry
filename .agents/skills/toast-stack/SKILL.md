---
name: toast-stack
description: Make notifications and toasts feel crafted — new toasts slide in from the edge while older ones stack behind, scaled and offset (three visible at most); hovering or focusing the stack fans it out into a list and leaving folds it back; timers that only run while a toast can be read and pause on hover, focus and a hidden tab, with a duration that scales with the text; a promise toast that morphs from loading to success or error in place while its height follows; Undo instead of "Are you sure?" dialogs, where the destructive action happens at once and an Undo toast with a draining countdown (and ⌘Z) brings it back; duplicate toasts that merge into one with a ×3 count instead of stacking; swipe to dismiss toward the stack's own edge; position-aware enter and exit, no layout shift, and toasts that stay clear of tab bars and primary actions on mobile; aria-live polite for success and info, assertive for errors, focus never stolen, a hotkey (F8) to jump to the stack and Escape back, and reduced motion. Ships a zero-dependency runtime (toast, promise, undoable, dismiss, createToaster) with a CSS file, and a checker for the classic misses. Use when building or reviewing toasts, snackbars, notifications, flash messages, alerts, "Saved" or "Copied" confirmations, upload or save progress messages, undo for delete, archive or remove, or a Toaster setup with sonner, react-hot-toast, react-toastify, notistack, Radix Toast, shadcn/ui, vue-sonner or svelte-sonner, and whenever the user says toasts "pile up", "cover the button", "disappear before I can read them", "flash", "jump", "spam the screen", "aren't read by screen readers", "steal focus", or asks for a toast stack, stacked notifications, an undo toast, a promise toast, toast deduplication or swipe to dismiss.
---

# Toast stack

Toasts are the one part of an interface that talks while the user is doing something else, and most of them talk badly. Three uploads finish and three toasts pile up on top of the Save button. The message closes after two seconds, while it is still being read, or while the pointer is on its Retry. The tab was in the background, so nobody ever saw it. "Uploading…" disappears and a second toast, "Uploaded", pops in somewhere else. Deleting a row asks "Are you sure?" every single time, so people stop reading and click Yes, and the one time it mattered there is no way back. A failing sync toasts the same error every five seconds. The screen reader hears none of it, or hears all of it as an interruption; the keyboard user is yanked into a toast they didn't ask for, and can't reach the one with the button.

This skill makes notifications behave like a calm, well-mannered stack: **arrive from the edge without moving the page, show one at a time with the rest stacked behind, stay until they have been read, change in place instead of multiplying, and always offer the way back instead of asking first.**

## The stack

| Moment | What happens | Timing |
| --- | --- | --- |
| A toast arrives | It slides in from the stack's edge, a full height past its place, and fades in on the way. The one in front steps back | move **440 ms** on the stack's spring; opacity 240 ms `cubic-bezier(.2,0,0,1)` |
| Older toasts | Each one behind is lined up on the front toast's far edge, **14 px** further out and **5%** smaller (.95, .90); its text fades out; anything taller than the front is clipped to the front's height. At most **3** show; a fourth waits, hidden and inert, and comes back as the front ones leave | restack 440 ms on the spring; text 200 ms |
| Hover or focus | The stack fans out into a list, newest nearest the edge, **10 px** apart, full size, all text visible. The gaps belong to the hit area, so moving across them never folds it. Leaving folds it back | 440 ms on the spring, both ways |
| It leaves | The front toast slides back toward its edge (60% of its height), shrinks to .97 and fades; one behind it fades where it is. The rest close the gap at once | **260 ms** `cubic-bezier(.4,0,.2,1)`; opacity 208 ms `cubic-bezier(.4,0,1,1)` |
| A promise settles | The same toast morphs: the old content leaves before the new arrives, the spinner turns into a coloured disc and the glyph draws itself, the height follows | old content out 140 ms; new in 240 ms after 120 ms, from .25em below; disc 320 ms on the spring; glyph 340 ms after 160 ms; height 440 ms on the spring |
| The same toast again | No second toast: a ×2 badge grows in, then the number rolls (×3), the clock restarts, and it comes to the front | badge 260 ms from .6; old number up and out in 180 ms, new in 260 ms; one 1.08 pulse over 300 ms |
| Undo | The action already happened. The toast says what, with an Undo button and a countdown ring that drains with its time; Undo (or ⌘Z) restores it and the toast becomes "Restored" | at least **6 s**; "Restored" 2.4 s |
| Swipe | Toward the stack's edge: right for right-hand stacks, left for left, down for bottom-center, up for top-center. Past 35% of the toast (80 px at most), or a flick, dismisses it; the other way gives 24 px at most, like a rubber band | follows the finger; dismiss carries on in 240 ms; back on the spring |

The spring is critically damped, `x(t) = 1 − (1 + ωt)·e^(−ωt)` with ω = 9.2 over the duration, written as a CSS `linear()` curve (`cubic-bezier(.2,.8,.2,1)` where `linear()` is missing): it leaves at zero speed, is half way at 18% of the time, and settles with no overshoot. The script reads the curve and the time from the CSS (`--ts-ease`, `--ts-move`), so a toast's height and its lift move on exactly the same curve.

Out of scope here: dialogs, menus and popovers (surface-morph), the loading and success states of the button that started the work (interaction-states), rows entering and leaving a list (list-motion), digits that roll in running text (text-motion), and banners that push content (perceived-speed: they overlay, like a toast, or reserve their slot).

### How long a toast stays

| Toast | Duration |
| --- | --- |
| Success, info, plain | **1.8 s + 55 ms per character** of title and description, never under **4 s**, never over **10 s**: "Saved" 4 s, a two-line message about 7 s |
| Warning, error | the same × 1.5 (up to 15 s) |
| Anything with an action | at least **6 s** |
| Error with an action (Retry) | until it is dealt with |
| Loading | until it settles; a result faster than **600 ms** waits, so the loading state never flickers |
| Undo | at least 6 s, shown by a ring that drains |

The clock is the part most toasts get wrong:

- **Only the front toast's clock runs.** The ones behind are not readable (their text is faded out), so their time hasn't started. A burst of three takes three times as long to clear; that's correct, and repeats merge anyway.
- **It stops on hover, on focus anywhere in the stack, on a tap (touch), and while the tab is hidden.** A toast that closes in a background tab was never seen.
- **Back from a pause, at least 1 s remains,** so a toast never vanishes the instant the pointer leaves it.
- The countdown ring of an undo toast *is* its clock (a Web Animation), so it stops and resumes exactly with it.

## The style

- **The page never moves.** The stack is `position: fixed` and out of the flow. Every toast's box starts at the stack's edge (`top: 0` under the list); a bottom stack lifts each toast by its own height in the transform, so a height that changes never moves a box's top, and the hit area is a scaled pseudo-element. Measured with the Layout Instability API, the whole stack produces a CLS of 0.
- **Only transform, opacity and clip-path move.** One exception: a toast's own height while its content morphs. That height is inside the fixed layer, so it moves nothing else, and it runs on the same curve as the lift.
- **One at a time in front.** The newest toast is the only one you read. The ones behind say "there is more" with 14 px of edge each, not with text. Three is the limit: a fourth waits.
- **Stacked edges, not stacked shadows.** Each toast has an inset 1 px ring plus a soft outer shadow; a toast behind is clipped, so only its ring shows. The front one's clip ends past its shadow, so nothing snaps when it comes to the front.
- **Change in place, never pile up.** A promise toast is one toast from "Uploading…" to "Uploaded". A repeated message is one toast with a count. A toast with an `id` updates that toast. Two toasts that say almost the same thing are a bug.
- **The old leaves before the new arrives.** In a morph, the old content fades up and out in 140 ms, out of the flow, and only then does the new content rise in. Text never crossfades over itself.
- **Undo, don't ask.** If an action can be reversed (archive, remove, move, mark, hide, delete into a trash), do it immediately and show an Undo toast. Keep a confirmation only for what is really permanent, and then in place (interaction-states' two-step button) or in a dialog that says what is lost.
- **Commit late.** An undoable action is only committed when its toast leaves without Undo: its time, a swipe, the close button, or the page being left (`pagehide`). Hide the row at once; send the request on commit, with `keepalive: true`.
- **Toasts say one thing.** A title of a few words in sentence case, an optional description line, at most one action, named with a verb ("Undo", "Retry", "View"). No "Success!" titles: say what succeeded.
- **Severity has a colour and a glyph.** Success green, error red, warning amber, info blue, plain toasts no icon. Colour is never the only cue: the glyph differs and the words say it.
- **Swipe the way it would leave.** The dismiss direction is the stack's own edge, so the gesture and the exit agree. Swiping the other way gives a little and springs back.
- **Toasts never cover the primary action.** Mark tab bars, sticky CTAs and floating action buttons with `data-toast-avoid`; the stack lifts above them wherever they overlap. On phones the stack is full width with 16 px margins and respects the safe area.
- **Position follows the product.** Bottom-right on desktop apps, bottom-center for mobile web and single-column products, top-center when the bottom is busy. One stack per screen.

## Screen readers and focus

- **Two live regions, there from the start.** `role="status"` (`aria-live="polite"`) for success, info and loading; `role="alert"` (`aria-live="assertive"`) for errors and warnings. A region added at the same moment as its text is often not read, so the runtime makes both when the toaster is created (call `configure()` at startup) and writes into them 120 ms later. Messages that arrive together are read together.
- **What is said is the text,** with the count for repeats ("Link copied (3)") and the result of a morph ("Uploaded onboarding-v3.fig. Shared with Design").
- **Focus is never moved to a toast.** Not on arrival, not on error. A toast is not a dialog: no `autofocus`, no `role="alertdialog"`.
- **A hotkey jumps to the stack**: F8 by default, named in the region's label ("Notifications (F8)"). It focuses the newest toast and fans the stack out; Tab reaches its action; **Escape goes back** to where focus was. A toast that closes while focused hands focus to the next toast, or back where it came from, never to `<body>`.
- **Hidden means hidden.** Toasts beyond the third, and leaving toasts, are `inert` and `aria-hidden`.

## Reduced motion

Under `prefers-reduced-motion: reduce`, toasts fade in place in 150 ms: nothing slides, scales, fans out or grows; positions change at once. The morph swaps the content with a fade and the icon without drawing. The spinner and the countdown ring still turn: they are information, not decoration. CSS `@media (prefers-reduced-motion: reduce)` does not stop `el.animate()`; the runtime checks `matchMedia` itself, and any hand-written toast animation needs the same check.

## Workflow

### 1. Find the misses

```bash
node <this-skill>/scripts/check-toast-stack.mjs src
```

It lists toast markup with no live region, timers that close a toast without pausing (and durations under 3 s), `confirm()` and "Are you sure?" dialogs in front of actions an Undo would cover, toasts that take focus, toast lists with no limit (and react-toastify's `<ToastContainer>` without `limit`), toasts called once per item in a loop or on every tick of an interval, and toast motion with no reduced-motion path. `✗` is almost certainly a problem; `?` needs a look in context. Read each finding before changing anything.

### 2. Write down the toasts

List every toast the product shows, from the findings and a search for `toast(`, `notify(`, `enqueueSnackbar(`: what triggers it, its severity, its words, its action. Then fold the list:

- **Pairs become one promise toast.** "Uploading…" then "Uploaded" is one toast that morphs.
- **Loops become one toast with a count.** "Removed 12 files" with one Undo, not twelve toasts.
- **Confirmations of reversible actions become Undo toasts.**
- **Repeating events get an `id`,** so they update instead of stacking.
- **Anything that needs a decision is not a toast.** A toast can be ignored; a choice the user must make belongs in the page or a dialog.

### 3. Bring in the runtime, or tune the library

If the project already uses **sonner** (or shadcn/ui's Sonner), keep it: it stacks, fans out on hover and pauses on hover. Set `visibleToasts={3}` (its default), use `toast.promise` for pairs, an `id` for repeats, `action` for Undo, and leave `duration` to the text (pass `readTime(message)`). **react-toastify**: `limit={3}`, keep `pauseOnHover` and `pauseOnFocusLoss`, `toast.update(id, …)` for promises. **react-hot-toast**: it lists every toast; dismiss beyond three through `useToasterStore`. **notistack**: `maxSnack={3}`, `preventDuplicate`. **Radix Toast**: it gives the live region, swipe and the F8 hotkey; add the stacking, clock and merging from the tables above.

Otherwise copy `scripts/toast-stack.js` and `scripts/toast-stack.css` into the project (for example `src/lib/`), so it doesn't depend on this skill being installed. The JS is one ES module with no dependencies (about 28 KB of commented source, 10 KB gzipped) and works with any framework. Map the CSS variables to the design system: `--ts-bg`, `--ts-ink`, `--ts-muted`, `--ts-line`, `--ts-shadow`, `--ts-radius`, `--ts-success`, `--ts-error`, `--ts-warning`, `--ts-info`, and the stack's `font-size` (everything is in em).

```js
import { configure, toast, promise, undoable, dismiss } from "./lib/toast-stack.js";

configure({ position: "bottom-right" });                       // at startup: the live regions exist before the first toast

toast.success("Invite sent to Ada Lin");                        // stays as long as the text takes to read
toast.error("Couldn't sync Q4 roadmap", { action: { label: "Retry", onClick: () => sync() } });
copyButton.onclick = () => { copy(url); toast.success("Link copied"); };   // pressed three times: one toast, ×3

const file = await promise(() => upload(f), {
  loading: `Uploading ${f.name}`,
  success: r => ({ title: `Uploaded ${f.name}`, description: `Shared with ${r.team} · ${r.size}` }),
  error: err => ({ title: "Upload failed", description: err.message, action: { label: "Retry", onClick: () => retry(f) } }),
});

function removeRows(rows) {
  rows.forEach(r => r.hidden = true);                           // it happens now
  undoable(rows.length === 1 ? `Deleted “${rows[0].name}”` : `Deleted ${rows.length} files`, {
    undo: () => rows.forEach(r => r.hidden = false),
    commit: () => fetch("/api/files", { method: "DELETE", keepalive: true, body: JSON.stringify(rows.map(r => r.id)) }),
  });
}

const sync = toast.loading("Reconnecting…", { id: "sync" });     // later: toast.success("Back online", { id: "sync" }) updates it
```

```html
<nav class="tab-bar" data-toast-avoid>…</nav>                     <!-- the stack lifts above it on phones -->
```

- **Don't toast in a loop.** Count first, toast once. If events repeat, give the toast an `id`.
- **Undo restores state, commit sends the request.** Keep the deleted data in memory until `commit` runs; `settled` resolves `"undone"` or `"committed"`.
- **Durations come from the text.** Pass `duration` only for a reason (an error that must stay: `Infinity`).

### 4. Wire it in React (and other frameworks)

The stack lives outside the component tree, so there is nothing to render: call the functions from event handlers and effects. Make the toaster once, at the root.

```jsx
import { configure, toast, promise, undoable } from "./lib/toast-stack.js";
configure({ position: "bottom-right" });                       // module scope, or once in the root component's effect

function SaveButton({ draft }) {
  const save = () => promise(() => api.save(draft), { loading: "Saving draft", success: "Draft saved", error: "Couldn't save the draft" });
  return <button onClick={save}>Save</button>;
}

function useDeleteRow(rows, setRows) {
  return row => {
    setRows(rs => rs.filter(r => r !== row));
    undoable(`Deleted “${row.name}”`, { undo: () => setRows(rs => [...rs, row].sort(byOrder)), commit: () => api.remove(row.id) });
  };
}

function SyncStatus({ online }) {
  useEffect(() => { if (!online) toast.loading("Reconnecting…", { id: "sync" }); else toast.success("Back online", { id: "sync" }); }, [online]);
  return null;
}
```

- **Rich content:** a toast takes text (title, description, one action). For anything richer, it is not a toast.
- **StrictMode** runs effects twice: give toasts made in effects an `id`, so the second run updates the first instead of counting it ×2.
- **Several stacks:** `createToaster({ position, container })` returns its own `toast`, `promise`, `undoable`, `dismiss` and `destroy()`.
- **Vue / Svelte:** the same calls from handlers, `watch` or `$effect`.

### 5. Verify

- **Burst.** Fire five toasts in a row: three show, stacked 14 px apart at 1, .95 and .90; the rest wait. Hover: a list with 10 px gaps; move across a gap, it stays open; leave, it folds.
- **Clock.** A toast under the pointer, focused, or in a hidden tab doesn't close. Leave it: at least a second remains. A toast behind the front one hasn't started counting.
- **Morph.** Throttle the network and run a promise toast: one element from start to end (`toasts.length` stays 1), the height animates, the icon draws, the result is announced. Under 600 ms it still reads "loading" first.
- **Undo.** Delete, then Undo: the row returns, `commit` never ran. Delete and wait: `commit` runs once. Delete and close the tab: `commit` runs on `pagehide`. ⌘Z undoes, except while typing in a field.
- **Repeats.** Trigger the same toast three times: one toast, ×3, one announcement each with the count.
- **Swipe.** On a phone (or DevTools touch emulation): swipe toward the edge dismisses; a short drag springs back; the wrong way only gives a little.
- **Keyboard and screen reader.** Type in a field while toasts arrive: focus stays. F8 focuses the newest toast, Tab reaches its action, Escape returns to the field. VoiceOver or NVDA reads success politely and errors at once.
- **No shift.** `new PerformanceObserver(l => …).observe({ type: "layout-shift", buffered: true })` adds up to 0 while toasts come and go.
- **Mobile.** At 390 px wide with a tab bar marked `data-toast-avoid`, the stack sits above it, full width, 16 px margins.
- **Reduced motion.** Emulate it (DevTools → Rendering): toasts only fade, everything still works.
- **Run the checker again** and report what is fixed and what is left as `?` on purpose.

State what you could not check (a real iPhone or Android phone, VoiceOver, NVDA or TalkBack, Safari or Firefox), rather than implying it was.

## Edge cases

- **A decision, not a message.** "Your session will expire, stay signed in?" needs an answer: use a dialog. A toast's action is optional by definition.
- **Errors that block work** (the form didn't save) belong next to the cause (interaction-states' field error), with a toast only if the cause is off screen.
- **Permanent actions** (delete account, empty trash, revoke a key): no Undo is possible, so confirm, in place or in a dialog that says what is lost. The checker leaves "can't be undone" dialogs alone.
- **Server-side deletes that can't wait** (another user sees the row): soft-delete at once and hard-delete on commit; Undo clears the flag.
- **Several undoable actions in a row:** each gets its own toast and its own commit; ⌘Z undoes the newest. Merging is off for undo toasts.
- **Long text:** titles wrap; the toast grows and the ones behind stay clipped to the front's height. Past two lines, the message is too long for a toast.
- **Toasts while a modal dialog is open:** a `<dialog>` opened with `showModal()` makes the page inert, including the stack. Render a stack inside the dialog (`createToaster({ container: dialog })`) for messages about the dialog, or wait until it closes.
- **Fonts that load late** change toast heights; the runtime measures again when `document.fonts` is ready and on resize.
- **Touch:** a tap on the stack fans it out and pauses it; a tap elsewhere folds it back. The close button is hidden on touch; swipe instead.
- **Server-rendered pages:** create the toaster on the client only (in an effect or after hydration); the module touches `document` only when called.
- **Old browsers:** the runtime needs the Web Animations API, individual transform properties, `clip-path: inset()` and `inert` (Chrome 102+, Safari 15.5+, Firefox 112+). Without `linear()`, the spring falls back to `cubic-bezier(.2,.8,.2,1)`.

## Runtime reference

```
toast(message, opts) → handle                   toast.success / .error / .warning / .info / .loading (message, opts)
  message    string, or { title, description }
  type       "default" | "success" | "error" | "warning" | "info" | "loading"
  description  one line under the title          action   { label, onClick(event, handle), dismiss: true }
  duration   ms or Infinity (default: readTime of the text)      id    update the toast with this id instead of adding one
  dedupe     true: the same type + text merges into a count       key   what counts as the same (default type|title|description)
  important  announce assertively whatever the type               icon  false for none
  onDismiss(reason, handle)   reason: "timeout" | "close" | "swipe" | "action" | "dismiss" | "pagehide"    onAutoClose(handle)

promise(work, { loading, success, error }, opts) → Promise (the work's result; .toast is the handle)
  work       a function returning a promise (preferred), or a promise
  success / error   string, { title, description, action }, or a function of the value / error returning either

undoable(message, { undo, commit, label: "Undo", done: "Restored", failed: "Couldn't undo", duration }) → handle
  handle.settled → Promise<"undone" | "committed" | "failed">     handle.undo()     ⌘Z / Ctrl+Z undoes the newest

dismiss(handle | id)     dismiss()  all            handle   { id, el, count, open, update(opts), dismiss() }

createToaster(options) → { toast, promise, undoable, dismiss, update(handle, opts), destroy(), el, toasts }
configure(options) → the default toaster (made on first use otherwise)
  position   "bottom-right" | "bottom-left" | "bottom-center" | "top-right" | "top-left" | "top-center"
  max 3      hotkey "F8" (or "Alt+T", "Shift+F6")      label "Notifications"      close true
  avoid      "[data-toast-avoid]"      undoKey true      container document.body

readTime(text, type, hasAction) → ms      ENTER  the spring (linear(…))      EXIT  cubic-bezier(.4,0,.2,1)
CSS hooks: .ts[data-position][data-expanded], .ts-list, .ts-toast[data-type][data-icon][data-exit][data-swiping],
           .ts-icon (.ts-ring, .ts-track, .ts-disc, .ts-glyph), .ts-main, .ts-content, .ts-title, .ts-desc, .ts-count,
           .ts-action, .ts-close, .ts-sr; --ts-bg, --ts-ink, --ts-muted, --ts-line, --ts-chip, --ts-shadow, --ts-radius,
           --ts-width, --ts-gap, --ts-peek, --ts-offset, --ts-ease, --ts-move, --ts-exit, --ts-success, --ts-error,
           --ts-warning, --ts-info
```

## Checker reference

```
node scripts/check-toast-stack.mjs [dirs…] [options]
  --only <rules>   comma separated: live-region, fixed-timeout, confirm-dialog, focus-steal,
                   no-limit, toast-loop, reduced-motion
  --json           machine-readable output
  --check          exit 1 when there are ✗ findings (CI, pre-commit)
```

It reads JS/TS, JSX/TSX, Vue, Svelte, Astro, HTML and CSS/SCSS/Less, and skips `node_modules`, build folders, dot-folders, tests, fixtures, stories and minified bundles. It knows the toast libraries that bring their own live region and pause (sonner, react-hot-toast, react-toastify, notistack, Radix, Chakra, Mantine, MUI, Ant Design, vue-toastification and others) and only checks their settings (`limit`, `visibleToasts`, `maxSnack`, `pauseOnHover={false}`, short `duration`/`autoClose`); it leaves confirmations that say "can't be undone" or "permanently" alone, skips toasts inside handlers a loop only creates, and ignores a `confirm()` the file defines or imports itself. It is a regex heuristic, not a parser: it can't see toasts rendered by a shared component in another package, and it judges "reversible" from the dialog's words. Confirm each finding in context.
