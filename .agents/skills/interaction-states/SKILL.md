---
name: interaction-states
description: Make every interactive element answer the user at every moment — hover that only exists where a pointer can hover (no sticky hover after a tap), a press that sinks in 100 ms and springs back without a wobble, one focus-visible ring that grows out of the edge and follows the radius, disabled controls that explain why (aria-disabled + reason instead of a dead grey button), loading buttons that keep their width, swap the label for a spinner and block double submits, a spinner that morphs into a check and returns to rest, field errors with one gentle shake and a message next to the field, selected and current states that use the right ARIA attribute, like and bookmark toggles with one pop, copy buttons that say "Copied" without a width jump, two-step "click again to delete" confirms that reset themselves, button groups whose disabled item explains itself in a tooltip, field captions, valid checks, locks and counters, links whose underline answers and cards that lift only on hover-capable pointers, 44 px touch targets grown with padding, cursor rules, and no 300 ms tap delay. Ships a zero-dependency runtime (pending, status, press, invalid, toggle, confirm) with a CSS file, and a checker for the classic misses. Use when building or reviewing buttons, icon buttons, links, cards, form fields, submit flows, toolbars, menus or any custom control, and whenever the user says a button "feels dead", "doesn't feel clickable", "double submits", "jumps when loading", "the focus ring is ugly / gone", "hover sticks on mobile", "too small to tap", "disabled button with no explanation", or asks for press states, loading buttons, success checks, error shakes, like buttons, copy-to-clipboard feedback, delete confirmations, tooltips on disabled buttons or card hover states.
---

# Interaction states

Most controls are designed in one state: at rest. The rest is left to defaults. The button has a hover but nothing happens when you press it, so you click twice. Someone wrote `outline: none` because the ring looked ugly, and keyboard users lost their place. On a phone, the hover color stays on after a tap and the button looks stuck. Submit turns grey and says nothing about why. "Save" becomes "Saving…", the button shrinks, and the Cancel button beside it moves. The request is slow, so the user clicks again and the comment posts twice. The error appears at the top of the page, far from the field that caused it. None of these looks broken in a screenshot. In use, they make a product feel unsure of itself.

This skill gives every control an answer for every moment: **acknowledge the touch within one frame, never lose the user's place, hold the layout still while it works, and say why when it won't.**

## The states

| Moment | What the control does | Timing |
| --- | --- | --- |
| Hover (mouse, trackpad) | A layer of the label color fades in over the fill (12% on solid buttons, 4% on quiet ones). Only inside `@media (hover: hover)`, so it never sticks after a tap | 160 ms `cubic-bezier(.2,0,0,1)`, in and out |
| Press | `scale(.97)` (`.98` above ~240 px wide, `.92` for round icon buttons) and a darker layer fades in over the fill | down **100 ms** `cubic-bezier(.3,.6,.3,1)`; back up **220 ms** on a critically damped spring (no overshoot) |
| Keyboard focus | 2 px ring, 2 px gap, following the radius | grows out of the edge (spread from 0) in 160 ms; visible from the first frame |
| Disabled | 45% opacity, no hover, no press, `cursor: default`; the reason is visible or one hover/focus away | instant |
| Loading | Label fades out but keeps its place (so the width holds), a spinner scales in over it; clicks and submits are swallowed | spinner only after **100 ms**; label 120 ms, spinner 240 ms; once shown, at least **500 ms**; one turn per 900 ms, linear |
| Success | The spinner's arc runs off the ring and becomes a check, holds, then the label returns | morph 640 ms `cubic-bezier(.3,.3,.2,1)` (360 ms draw when it was too fast for a spinner); hold **1100 ms**; label back in 260 ms from .15em below |
| Error | Border turns the danger color, the message appears right under the field, the field shakes **once** | message 200 ms from −.3em; shake 480 ms, a damped sine: three swings from ±.3em, decaying to 0 |
| Selected / current | The right attribute flips and the style follows it, with a cue that isn't only color | instant; a sliding indicator between options is smooth-state's job |

Every timing above is the runtime's and the CSS file's default. A control that does nothing at one of these moments is the bug this skill exists to fix.

### By component

| Component | What it adds | Timing |
| --- | --- | --- |
| Round icon buttons (like, bookmark, share) | A soft circle on hover, a deeper press (`.92`, the control is small), a ring that follows the circle. Toggles flip `aria-pressed` and fill the icon; turning **on** pops it once | pop 1 → 1.12 → 1 in 300 ms; turning off never pops |
| Copy and other instant actions | A done label ("✓ Copied") stacked in the same grid cell as the label, so the wider one sets the width; the check draws, holds, and the label returns | out 120 ms, then in 220 ms from .2em below, strictly one after the other; check draws 360 ms; hold 1100 ms |
| Button groups and toolbars | Joined items get the press fill but no scale; a disabled item explains itself in a tooltip | tooltip after **400 ms** of hover, at once on keyboard focus |
| Destructive actions | Two steps: the first press swaps to "Click again to delete" with a danger tint that drains from right to left; a second press inside the time runs it; otherwise it resets | old label out 90 ms; width 300 ms; new label in once the box can hold it; drain **3000 ms**, linear |
| Fields | The caption darkens with focus; a check draws inside the field once the value is valid; a lock and a dimmed fill when it can't be edited; a counter in tabular figures that turns red near the limit | check 360 ms; colors 160 ms |
| Links | A quiet underline (30% of the text color) that thickens and darkens on hover; a lighter color while pressed | 160 ms; press 100 ms |
| Cards | Lift only where a pointer hovers (translate up; a deeper shadow layer fades in); press like a button everywhere (`.98`) | lift 220 ms on the spring; press 100 ms |

## The style

- **Hover lifts, press sinks, the fill never changes.** The fill is fixed; hover fades in a layer of the label color (`::before`), press a darker one (`::after`). Only `transform` and `opacity` move, so nothing repaints the label, and every state blends smoothly into the next. `overflow: clip` on the button keeps the layers inside its radius while it scales (it doesn't clip the outline).
- **Quick down, soft up.** The press sinks in 100 ms on `cubic-bezier(.3,.6,.3,1)`, so it lands while the finger is still down without spending most of the move in one frame; the release springs back over 220 ms, critically damped, never past rest. A slower press feels late; a snap reads as a glitch on a recording and on a 120 Hz screen.
- **Small scale, never a bounce.** .97 for normal buttons, .98 for wide ones and cards (the same number of pixels moves less), .92 for round icon buttons (at 40 px, .97 is one pixel). No spring overshoot, no scale-up on hover. Joined button groups and tightly packed toolbars get the fill only: one scaled item breaks the row. The one exception is a toggle turning on (a like, a bookmark): its icon may pop once.
- **Hover is a pointer feature.** Every hover style lives inside `@media (hover: hover)`. Nothing is only reachable by hover: menus and actions revealed on hover also appear on `:focus-within`, and are visible by default under `@media (hover: none)`.
- **One ring for everything.** A 2 px ring with a 2 px gap, the ink color or the brand color, at least 3:1 against the background, following the radius. Without motion, `:focus-visible { outline: 2px solid; outline-offset: 2px }` is all it takes. To grow it out of the edge, draw it as a box-shadow (`0 0 0 2px <gap color>, 0 0 0 4px <ring>`, transitioned) and keep `outline: 2px solid transparent` beside it: browsers snap outline width and offset to whole device pixels, so an animated outline steps and lands with a jump, and forced-colors mode drops box-shadows but draws that transparent outline. Never write `outline: none` without a replacement in the same rule; `:focus:not(:focus-visible) { outline: none }` is the only safe removal.
- **Focus is never lost.** Don't set `disabled` on a button while it works: a focused button that becomes disabled sends focus to `<body>`. Use `aria-disabled="true"` and `aria-busy="true"` and swallow the clicks (the runtime does). After an error, focus moves to the first invalid field; after a dialog closes, back to what opened it.
- **Disabled explains itself.** If the reason isn't obvious from what's on screen, use `aria-disabled="true"` instead of `disabled` so the control stays focusable, put the reason in text near it or in a tooltip shown on hover **and** focus, and link it with `aria-describedby`. Better still for forms: keep Submit enabled and show what's missing when it's pressed. Real `disabled` is fine when the reason is plain (Next on the last page).
- **Loading holds the shape.** The label stays in the layout at `opacity: 0` (never `visibility: hidden` or `display: none`, which drop the button's accessible name), and the spinner sits over it, centered. The button's width doesn't change by a pixel, so nothing beside it moves. Never change the label to "Saving…".
- **A spinner has to earn its place.** Under 100 ms, skip it and go straight to the check. Once it is shown, keep it for 500 ms so it doesn't flash.
- **One thing at a time inside a control.** Two labels, or a label and an icon, never show at half opacity together: the old one leaves before the new one arrives. When a label swap changes the width, the old label stays on top while it fades and the new one waits until the box can hold it, so the control's clip never cuts a visible letter. Icons that change color and fill use an opaque color: a translucent stroke over its own fill shows as a ring while it eases.
- **Instant actions confirm in words.** Copy, add to cart, follow: the action is done before a spinner could show, so the label itself answers ("Copied", "Added") with a check, then returns. Both labels share one grid cell, so the width never jumps; the done label is `aria-hidden` and announced instead, so the button keeps one name.
- **Destructive actions ask twice, in place.** For deletes that can't be undone and don't deserve a dialog, arm the button on the first press and act on the second. The armed state says what happens ("Click again to delete"), shows the time left as a draining tint, and resets on its own, on Escape and on blur. If the action can be undone, skip both and show an undo toast instead.
- **Success returns to rest.** The check holds 1100 ms, then the label comes back and the button can be used again. One-shot actions ("Sent", "Joined") stay in their done state instead, with a label that says so.
- **Errors live next to their cause.** The message sits directly under the field (one line reserved, so nothing below it jumps), in words that say how to fix it: "Add the domain, like name@site.com", not "Invalid input". `aria-invalid="true"` on the field, the message linked with `aria-describedby`. Show errors on submit or on blur, never while the user is still typing the first time; clear each one as soon as the value becomes valid.
- **Shake sparingly.** One shake per failed submit, on the field (or the button, for an action that failed). Never on load, never per keystroke, never on more than one field at once, and never under reduced motion.
- **State comes from attributes.** Style selection from the attribute assistive tech reads, so the two can't disagree: `aria-current="page"` for navigation, `aria-selected` for tabs and options, `aria-pressed` for toggle buttons, `aria-checked` for checkboxes and switches, `aria-expanded` for disclosures. Add a cue that isn't color alone: weight, a fill, an indicator, a check.
- **Targets fit a finger.** At least 24 × 24 px with a mouse and 44 × 44 px on touch (`@media (pointer: coarse)`). Grow the target with padding, or a `::before` hit area around a small icon, never with margin (margin isn't clickable). Leave the same gap between neighbours, or the areas overlap.
- **Links and cards answer differently.** A text link changes its underline and color, never its size. A card is a big target: it may lift a few pixels on hover (pointer devices only) and presses like a button; nested links inside a card make two targets in one, so make the whole card one link and keep secondary actions outside it.
- **Fields show where they stand.** The caption darkens with focus, a check confirms a valid value (only for values that were checked, like an available username), a lock says why a field can't be edited, with the reason under it ("Managed by your workspace"). Counters use tabular figures, stay quiet until about 80% of the limit, then turn the danger color.
- **Cursors tell the truth.** `pointer` on everything clickable that isn't a native text field: buttons, cards, custom controls, `summary`, checkbox labels. `default` on disabled and busy controls (the pointer hand promises a click), `progress` while loading, `text` on fields. Never `cursor: pointer` on a disabled state.
- **Touch is not a slow mouse.** `<meta name="viewport" content="width=device-width, initial-scale=1">` removes the 300 ms tap delay; never add `maximum-scale=1` or `user-scalable=no`. `touch-action: manipulation` on controls removes double-tap-to-zoom waits. `-webkit-tap-highlight-color: transparent` only where you provide your own press state. Fields use 16 px text on touch, or iOS zooms the page on focus. `user-select: none` on buttons so quick taps don't select their labels.
- **Reduced motion keeps the answers.** Under `prefers-reduced-motion: reduce`, the press keeps its fill but loses the scale, the shake goes, the check appears without the morph. The spinner still turns: it is information, not decoration.

## Workflow

### 1. Find what doesn't answer

```bash
node <this-skill>/scripts/check-interaction-states.mjs src
```

It lists removed focus rings, hover styles that stick on touch, clickable divs a keyboard can't reach, styled buttons with no `:active` or `:focus-visible`, icon buttons with no name, targets under 44 px, buttons whose width changes while loading, async submit handlers with no double-submit guard, cursor mistakes, and viewports that block zoom. `✗` is almost certainly a problem; `?` needs a look in context. `?` findings fold per file; `--all` lists each one. Read every finding before changing anything.

### 2. Draw the state table for each control

For every control the user asked about, and every kind of control the checker found (primary button, quiet button, icon button, link, card, field, tab, toggle), write one row per moment from the table above: rest, hover, press, focus, disabled, loading, success, error, selected. Fill each empty cell, or write down why the control doesn't have that moment (a link has no loading state). Most products need fewer than ten rows in total.

### 3. Bring in the runtime and the CSS

Copy `scripts/interaction-states.js` and `scripts/interaction-states.css` into the project (e.g. `src/lib/`) so it doesn't depend on this skill being installed. The JS is one ES module with no dependencies (about 16 KB of commented source, 6 KB gzipped).

The CSS is a reference implementation. In a project with its own design system, keep its tokens and copy the rules onto the existing components: map `--ix-ink`, `--ix-bg`, `--ix-danger` and `--ix-radius` to the project's variables. In Tailwind (4 wraps `hover:` in `@media (hover: hover)` already; on 3, set `future: { hoverOnlyWhenSupported: true }`):

```html
<button class="relative inline-flex min-h-9 pointer-coarse:min-h-11 cursor-pointer touch-manipulation select-none items-center justify-center rounded-[10px] bg-neutral-900 px-4 text-white
  transition-[background-color,transform] duration-200 ease-[cubic-bezier(.2,0,0,1)]
  hover:bg-neutral-700 active:scale-[.97] active:bg-black active:duration-100 active:ease-[cubic-bezier(.3,.6,.3,1)]
  outline-2 outline-offset-2 outline-transparent focus-visible:ring-2 focus-visible:ring-neutral-900 focus-visible:ring-offset-2 transition-shadow
  aria-disabled:cursor-default aria-disabled:opacity-45 motion-reduce:active:scale-100">
  <span class="ix-label">Save changes</span><span class="ix-icon" aria-hidden="true"></span>
</button>
```

### 4. Wire it

```js
import { pending, status, press, invalid, toggle, confirm } from "./lib/interaction-states.js";

saveButton.addEventListener("click", () => pending(saveButton, () => api.save(draft), {
  say: { loading: "Saving", success: "Saved" },       // announced in one polite live region
  error: err => "Couldn't save. Check your connection and try again.",
}).catch(() => {}));

form.addEventListener("submit", e => {
  e.preventDefault();
  if (!email.checkValidity()) return invalid(email, "Add the domain, like name@site.com", { focus: true });
  pending(submitButton, () => subscribe(email.value));
});

press(card);                                           // a card that opens something: role, tabindex, Enter/Space, press state
like.addEventListener("click", () => toggle(like));     // aria-pressed flips; one pop when it turns on
del.addEventListener("click", () => confirm(del, () => api.remove(id), { timeout: 3000 }));
copy.addEventListener("click", () => pending(copy, () => navigator.clipboard.writeText(url), { say: { success: "Copied" } }));
```

```html
<button class="ix-btn ix-round ix-like" aria-pressed="false" aria-label="Like"><svg>…</svg></button>
<button class="ix-btn ix-quiet ix-danger"><span class="ix-label">Delete</span><span class="ix-confirm">Click again to delete</span></button>
<button class="ix-btn ix-quiet"><span class="ix-swap"><span class="ix-label"><svg>…</svg>Copy link</span>
  <span class="ix-done" aria-hidden="true"><svg><path pathLength="1" d="…"/></svg>Copied</span></span><span class="ix-icon" aria-hidden="true"></span></button>
<span class="ix-tipped"><button class="ix-btn" aria-disabled="true" aria-describedby="why">Export</button><span role="tooltip" id="why">Upgrade to export</span></span>
<label class="ix-control"><span class="ix-caption">Username</span>
  <span class="ix-box"><input class="ix-field" maxlength="20"><span class="ix-status"><svg class="ix-ok">…</svg><svg class="ix-lock">…</svg></span></span>
  <span class="ix-foot"><span>Letters and numbers</span><span class="ix-count">0/20</span></span></label>
```

Set `data-valid` on the field once its value is confirmed, and `data-near` on the counter from 80% of the limit.

- **Pass a function** to `pending`, not a promise: a second click while busy returns the same promise and never calls the function again.
- Forms keep their HTML constraints (`required`, `type="email"`) for `checkValidity()`, with `novalidate` on the `<form>` so the browser's own bubbles don't appear instead of your messages.
- Any call installs one capture listener that swallows clicks and submits on `aria-disabled="true"` and busy controls before your handlers run, plus the empty `touchstart` listener iOS Safari needs before it shows `:active` at all.

**React** (and other frameworks): the runtime owns two things only, the `.ix-icon` element's inside and the button's `aria-busy`, `aria-disabled` and `data-ix-state` while it works. Render both spans yourself and don't render those attributes on that button.

```jsx
function SaveButton({ onSave }) {
  const ref = useRef(null);
  return (
    <button ref={ref} className="ix-btn" onClick={() => pending(ref.current, onSave).catch(() => {})}>
      <span className="ix-label">Save changes</span>
      <span className="ix-icon" aria-hidden="true" />
    </button>
  );
}

function SubmitButton({ children }) {                   // state you already have: useFormStatus, useMutation, useTransition
  const { pending: busy } = useFormStatus(), ref = useRef(null);
  useLayoutEffect(() => { status(ref.current, busy ? "loading" : "idle"); }, [busy]);
  return <button ref={ref} className="ix-btn" type="submit"><span className="ix-label">{children}</span><span className="ix-icon" aria-hidden="true" /></button>;
}
```

- `status(el, "success")` then `status(el, "idle")` after 1100 ms gives the check when your own state says the work is done.
- Render the error message element yourself (`<p id="email-error" className="ix-message" />` linked with `aria-describedby`) and `invalid()` writes into it instead of adding one.
- Vue and Svelte: the same, with a template ref (`ref="btn"`, `bind:this`).

### 5. Verify

- **Keyboard pass.** Tab through the whole screen. Every control shows the ring, in order, and nothing that does something is skipped. Enter and Space work on every custom control. After a failed submit, focus is on the first invalid field. Focus never lands on `<body>` after a click.
- **Press.** With a mouse, hold the button down: the scale and fill appear on the first frame and ease back on release. Scrub with DevTools → Animations, or read `getComputedStyle(el).transform` right after `mousedown`.
- **Touch.** In DevTools device mode (or a phone): tap a button and confirm no hover color stays behind; tap small targets at their edges; check that `@media (pointer: coarse)` targets are 44 px tall.
- **Slow network.** Throttle to Slow 3G and submit twice quickly, then press Enter twice in a field. One request goes out. The button's width is identical at rest, loading, success and back (`getBoundingClientRect().width`).
- **Fast network.** A response under 100 ms goes straight to the check, with no spinner flash.
- **Toggles, copy and delete.** A toggle pops only when it turns on, never on load. Copy keeps its width to the pixel through "Copied". A delete armed and left alone resets after its drain; Escape resets it at once; a second press runs it exactly once.
- **Errors.** Submit an empty form: one shake, the message is under the field, a screen reader reads it. Fix the value: the message leaves while typing.
- **Reduced motion and forced colors.** Emulate both (DevTools → Rendering). No scale or shake, every state still visible, focus rings still visible in forced colors.
- **Run the checker again** and report what is fixed and what is left as `?` on purpose.

State what you could not check (a real iPhone, Android Chrome, VoiceOver or NVDA), rather than implying it was.

## Edge cases

- **Links that look like buttons.** Keep them links if they navigate. Space doesn't activate links, which is correct; don't add `press()` to them. Plain text links get hover and focus, not the press scale.
- **Toggle buttons** (bold, mute, follow) are buttons with `aria-pressed`, not checkboxes; their label stays the same and the pressed state styles them.
- **Destructive actions** don't return to rest with a check: the row disappears, or an undo toast replaces it. `confirm()` takes the same options as `pending`; use `{ hold: 0 }` to skip the check.
- **Copy labels and React.** Render both labels yourself (`.ix-label` and `.ix-done`); the runtime only changes their opacity. Don't render the button's text from state.
- **Optimistic actions** (like, star, reorder) update instantly and need no spinner; on failure, roll back and use `invalid(button, message)`.
- **Hybrid devices.** A laptop with a touch screen matches `(hover: hover)`, so a tap there can still leave the hover on; that's acceptable. Don't detect touch with `ontouchstart`.
- **Chrome on Android delays `:active`** until it knows a touch isn't a scroll, so a quick tap may show no press at all. `press(el)` sets `data-pressed` on `pointerdown` and keeps it for at least 90 ms; a scroll fires `pointercancel` and releases it.
- **Safari on macOS doesn't focus buttons on click**, so don't use `:focus-within` on a button's parent to show menus opened by clicking it. Use `aria-expanded`.
- **Old Safari (before 16.4) draws `outline` with square corners.** If that matters, use `box-shadow: 0 0 0 2px var(--bg), 0 0 0 4px var(--ring)` and keep `outline: 2px solid transparent` for forced colors.
- **Tooltips on disabled controls.** A real `disabled` button fires no pointer events in some browsers and can't be focused, so its tooltip never shows. That's another reason to use `aria-disabled`.
- **Fieldsets and many buttons.** To pause a whole form while it saves, mark the submit button busy (the guard blocks every submit of that form) rather than disabling each field.
- **Icon buttons** need an `aria-label` with the action ("Close", "Delete comment") and a tooltip with the same words; the icon is `aria-hidden`.
- **Selected items that do nothing when clicked again** (the current tab) keep `cursor: pointer` for consistency, but no press scale.
- **Server-rendered forms without JavaScript** still submit; the guard only exists after the script loads. For forms that must not double submit, make the endpoint idempotent too (a request ID).

## Runtime reference

```
pending(button, work, opts) → Promise (resolves with work's value, rejects with its error)
  work      function returning a promise (preferred) or a promise
  delay 100   min 500   hold 1100 (0 = no check; Infinity = stay done)
  say       { loading, success }: words for the polite live region
  error     string or err => string: message placed after the button (false = none)

status(button, "idle" | "loading" | "success", { say, duration }) → Animation[]
  the same visuals from your own state; duration: 0 changes state in place

press(el, { min: 90 }) → cleanup()
  data-pressed on pointer/Enter/Space; adds role="button" and tabindex="0" to non-native elements;
  Enter clicks on key down, Space on key up, like a native button

invalid(field, message, { focus, shake, after, valid, duration }) → Animation[]
  aria-invalid, message under the field (or in its aria-describedby .ix-message), one shake;
  clears itself on input once valid(value) or field.checkValidity() is true
invalid(field, null) clears it

toggle(el, on?) → Animation[]
  sets aria-pressed (flips it with no second argument); pops the first svg once when it turns on

confirm(button, work, { timeout: 3000, label, ...pending options }) → null | Promise
  first call arms (data-ix-armed, .ix-confirm label, an .ix-drain inside the button's clip) and returns null;
  a second call inside the timeout disarms and returns pending(button, work, opts)
disarm(button) → Animation[]   reset it yourself (Cancel, a route change)

guard()   installs the click/submit guard and the iOS :active listener (every call does it)
CSS hooks: .ix-btn, .ix-quiet, .ix-round, .ix-like, .ix-danger, .ix-label, .ix-icon, .ix-swap,
           .ix-done, .ix-confirm, .ix-group, .ix-tipped, .ix-field, .ix-control, .ix-caption, .ix-box,
           .ix-status (.ix-ok, .ix-lock), .ix-foot, .ix-count, .ix-message, .ix-link, .ix-card, .ix-hit,
           [data-pressed], [data-ix-state="loading|success"], [data-ix-armed], [data-valid], [data-near],
           --ix-ink, --ix-bg, --ix-danger, --ix-ring, --ix-ring-width, --ix-ring-offset, --ix-radius,
           --ix-gap (the ring's gap color), --ix-press, --ix-hit, --ix-lift-y
```

`:focus-visible` needs no polyfill (Chrome 86, Firefox 85, Safari 15.4). The CSS file falls back to `:focus` where it is missing; don't add the old `focus-visible.js` polyfill.

## Checker reference

```
node scripts/check-interaction-states.mjs [dirs…] [options]
  --only <rules>   comma separated: focus-ring, hover-touch, clickable-div, button-states,
                   icon-label, hit-area, width-jump, pending-guard, cursor, touch
  --json           machine-readable output
  --check          exit 1 when there are ✗ findings (CI, pre-commit)
  --all            list every ? finding instead of folding them per file
```

It reads CSS/SCSS/Less, `<style>` blocks, styled-components and `css` templates, JS/TS, JSX/TSX, Vue, Svelte, Astro and HTML, resolving SCSS nesting and `@media` context. It skips `node_modules`, build folders, dot-folders, tests, stories and minified bundles. It knows a global `:focus-visible` ring, Tailwind's version (and `hoverOnlyWhenSupported`), Tailwind focus, active, hover and size classes, BEM modifiers, hit areas made with `::before`, and the guards it accepts against double submits (`disabled={isSubmitting}`, `aria-busy`, `useFormStatus`, an early return on a busy flag, `pending()`). It is a regex heuristic, not a parser: it can't see styles applied by a component library or computed at runtime, and it reports pointer-only handlers (drag handles) and containers that take focus as `?`. Confirm each finding in context.
