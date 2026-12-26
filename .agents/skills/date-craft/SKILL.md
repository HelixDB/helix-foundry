---
name: date-craft
description: Make date and time input feel like it understands people — a text field that reads what they actually type ("tomorrow 3pm", "next fri", "in 2 weeks", "dec 24", "the 3rd", "end of month", "dec 21 - jan 8", "last 7 days", "3-4pm") in their own time zone and locale, finds the date phrase inside a sentence and highlights it as it's typed ("Send the report next fri 3pm"), and echoes what it understood in a live preview chip whose text slides instead of snapping, holds the last answer while a word is half typed, and hints only after a pause; numeric dates that could mean two days (03/04) shown with the month by name; never printing an ambiguous 01/02; a range calendar with two months that are always six weeks tall, a hover preview of the range from the first day picked, drag across days and across the gap between months, presets (Today, Last 7 days, This quarter) that end today, months that slide to show the range's end, a keyboard grid (arrows, Home/End, PageUp/PageDown, Enter, Escape) with one tab stop, a summary line with the length in days and the time zone it's counted in; times shown in the viewer's zone or the event's, switched in place with a "+1 day" marker; relative labels ("3 min ago", "in 9 days") that update on their own on one shared timer, paused while the tab is hidden, with the absolute time and zone in <time datetime> and its title; calendar days computed in a zone so midnight never slips through UTC, months added by calendar (Jan 31 + 1 month is Feb 28), days that survive daylight saving. Ships a zero-dependency runtime (parse, find, dateField, rangePicker, relative, zoned, format, formatRange, swap) with a CSS file, and a checker for the classic misses. Use when building or reviewing any date field, date picker, date range picker, calendar, scheduler, booking or reminder UI, due dates, snooze, "remind me", deadlines, analytics or report date ranges, filters by date, activity feeds and timestamps, comment times, logs, meeting times across time zones, react-day-picker, shadcn Calendar or DatePicker, MUI or Mantine date pickers, flatpickr, date-fns, dayjs, moment, Luxon or Temporal code, and whenever the user says "people type dates wrong", "the date is off by one", "it shows yesterday", "wrong day after 9pm", "is 03/04 March or April", "the timestamps say 3 minutes ago forever", "the range picker is clunky", "I can't tell what range I picked", "the calendar jumps height", "natural language dates", "smart date input", "Todoist / Linear / Things style date parsing", "relative time", "time ago", "timezone confusion", or asks for date presets, range selection with hover preview, keyboard-accessible calendars, or locale-aware date formats.
---

# Date craft

Most date inputs are a text box that wants `MM/DD/YYYY` and doesn't say so, or a calendar that wants six clicks for "next Friday". Someone types "fri 3pm" and gets "Invalid date". Someone in London types 03/04 and the app books March 4. The due date saved as "2026-12-24" shows as Dec 23 in New York, because it was parsed as midnight UTC. "Today" comes from `toISOString()`, so after 9 pm in New York it is tomorrow. The range picker shows nothing until both ends are clicked, so you can't see what you're about to pick, and it changes height between months with five weeks and six. The feed says "3 minutes ago" for the rest of the afternoon. The meeting says "3:00 PM" and half the attendees don't know whose 3 PM. Every one of these looks fine in a screenshot.

This skill decides those moments: **accept what people type and say back what you understood, in words; count every day in the user's own time zone; and let every change slide from where it was, so a date never jumps, blinks or means two things.**

## The behaviours

| Moment | What the UI does | Timing | Function |
| --- | --- | --- | --- |
| Someone types in a date field | Parses on every keystroke; the chip beside the field shows the reading in words ("Fri, Dec 18, 3:00 PM · in 9 days"); its text slides up out of its slot as the new one slides in, while its width eases | swap **260 ms** `cubic-bezier(.65,0,.25,1)`, the old text out in 220 ms, the new one 40 ms behind; width 240 ms same | `dateField(input, { chip })` |
| A word is half typed ("next f", "tom") | The last word is completed against what the parser knows; if every completion agrees, that's the answer. If not, the chip holds its last answer at 55% instead of flashing an error | opacity 200 ms `cubic-bezier(.23,1,.32,1)` | `parse(text, { partial })` |
| The text doesn't parse | Nothing changes while typing; after a pause, a hint ("Try “tomorrow 3pm”, “next fri” or “dec 24”"); on blur, the field is marked invalid | hint after **700 ms** idle | `dateField` |
| A date is typed inside a sentence | The phrase is highlighted in place ("Send the report **next fri 3pm**"), the chip shows the reading | highlight fades in **200 ms** `cubic-bezier(.2,0,0,1)` | `dateField(input, { inText: true })`, `find()` |
| Numeric input that reads two ways (3/4) | Read in the locale's order; the chip says the month by name and what it isn't ("Mar 4 · not Apr 3") in the warning colour | — | `parse` → `ambiguous` |
| The first day of a range is picked | It fills; the band follows the pointer (or the keyboard focus) from that day, in a lighter tint, with the moving end outlined; the summary shows the preview's dates and length | band 120 ms; end fill 160 ms | `rangePicker(el)` |
| The second day is picked, or the drag is released | The band settles to its full tint, both ends fill, the summary slides to the final words ("Dec 21, 2026 – Jan 8, 2027 · 19 days") | band 200 ms; summary 260 ms | `rangePicker` |
| A preset is picked | The range changes in place; if its end isn't visible, the months slide to show it | months **360 ms** `cubic-bezier(.65,0,.25,1)`, one month a slide, a jump a 24 px directional fade | `rangePicker({ presets })` |
| Arrows, Home/End, PageUp/PageDown | One tab stop; focus moves a day, a week, to the week's ends, a month (Shift: a year); the months slide when focus leaves them | same as above | `rangePicker` |
| A time zone is switched | Date, time and zone name slide to their new values (later slides up, earlier down); a "+1 day" or "−1 day" marker fades in when the calendar day changes | 260 ms; marker 260 ms | `zoned(el, { start, zones })` |
| Time passes | Every `<time data-relative>` updates exactly when its label would change, on one timer, paused while the tab is hidden; the text changes in place with no motion | each minute under an hour, each hour under a day, at midnight after that | `relative(root)` |

Out of scope here, and owned by sibling skills: masks for phone, card and currency, OTP boxes and steppers (input-craft: a date mask like `__/__/____` is the thing this skill replaces), when a form validates and the error summary (form-flow), the popover opening from its trigger (surface-morph), returning focus to the trigger when the picker closes (focus-flow), the shake on an invalid field (interaction-states), date columns in tables (table-behaviors: right format, one per column), number rolls and word swaps in general (text-motion: `swap()` here is the small, date-only version), and sliding indicators in segmented controls (smooth-state).

### Display sizes

On a cover video, a slide or a TV dashboard (days over ~70 px on screen), slow every duration by about 1.5× and hold for a second between changes. Keep the easings. The chip swaps in ~390 ms, the months slide in ~540 ms.

## The style

- **Accept what people type.** A date field takes words, not a pattern: today, tomorrow (tmrw, tmr), yesterday, tonight, now; weekdays (fri, friday, "this fri", "next fri", "last fri"); "in 2 weeks", "3 days ago", "2 weeks from now", "+3d"; "dec 24", "24 dec", "december 24th 2027", "the 3rd"; "end of month", "eom", "eow", "start of next month"; "next week", "this weekend", "q1", "ytd"; times (3pm, 3:30 pm, 15:30, noon, midnight, morning, at 9); ranges ("dec 21 - jan 8", "dec 21-28", "mon - fri", "3-4pm", "between 3 and 5pm", "last 7 days", "next 30 days"); and ISO. Never a mask, never "Invalid date" for something a person would understand.
- **Weekdays mean one thing, and the chip shows which.** "fri" is the next Friday after today. "this fri" is the Friday of this week (the next one if it has passed). "next fri" is the Friday of next week. "last fri" is the most recent one. Weeks start where the locale starts them (Sunday in the US, Monday in most of Europe). People disagree about "next Friday"; that is why the reading is always shown in words, never silently applied.
- **Lean toward the future, unless the field is about the past.** "dec 24" in December is this year's, in January it's next year's; "3pm" after 3 pm is tomorrow. Filters, logs and birthdays lean to the past instead (`prefer: "past"`). A range whose end has no year and falls before its start moves to the next year ("dec 21 - jan 8").
- **Hours without am/pm are the hours people book.** 1–6 is afternoon, 7–11 morning, 12 noon, 0 and 13–23 are 24-hour. With a colon in a 24-hour locale ("3:30" in en-GB) it's literal. "fri 3" is Friday at 3 PM. "midnight" is 00:00 at the start of the day; write "end of day" when you mean 23:59.
- **Say back what you understood, in words.** Every parsed value is echoed beside the field in full: weekday, month name, day, the year if it isn't this year, the time, and a relative hint ("in 9 days"). The echo is a plain element the field points to with `aria-describedby`; it is announced on commit, not on every keystroke.
- **Don't flicker while typing.** The last word is completed against the parser's vocabulary ("next f" → friday); if all completions agree or only one parses, that's the answer. Otherwise the chip keeps its last answer, dimmed, until the text parses again. The hint appears only after 700 ms without a parse, and the error state only on blur or submit.
- **Never print 01/02.** Show dates with the month as a word (`month: "short"`): "Mar 4, 2026", "4 Mar 2026", "4. März 2026", in the user's locale order. Numeric dates are for data (ISO `2026-03-04`, sortable, unambiguous), never for prose. When someone types a numeric date, read it in their locale's order, and if both readings are real dates, show the month by name with what it isn't ("Mar 4 · not Apr 3"). If only one reading is a date (24/12), take it.
- **The year only when it isn't this year.** "Dec 24", "Jan 8, 2027". A range across two years names both ("Dec 21, 2026 – Jan 8, 2027"); a range inside one month says the month once ("Dec 3 – 9"); use `Intl.DateTimeFormat#formatRange` for both, with an en dash and thin spaces.
- **A day is a calendar day in the user's zone.** The user's zone is their setting, then the device's. "Today", "tomorrow", the calendar's today mark and every range boundary are counted there. Plain dates (a due date, a birthday) stay plain: store "2026-12-24", never turn them into a midnight instant, and never parse them with `new Date("2026-12-24")` (UTC midnight: Dec 23 in New York). Never take today from `toISOString()`. Instants (a meeting, a log line) are stored as UTC and shown in a zone.
- **Months add by calendar, days by calendar.** Jan 31 + 1 month is Feb 28 (or 29), never Mar 3; days are added on the calendar (`setDate(d + 1)`), never as 86,400,000 ms, which is 23 or 25 hours twice a year. A wall time that doesn't exist (2:30 on the spring-forward night) moves forward to the first time that does.
- **The calendar never changes height.** Every month is six weeks tall. With two or more months side by side, days outside the month are blank (no December 28 at the top of January to click by mistake). Today's number is the red accent at 600; it never moves the layout.
- **A range previews before it commits.** After the first day, the band follows the pointer or the keyboard focus in a lighter tint (4.5% of the text colour) with the moving end outlined; the first day is filled. Picking the second day (or releasing a drag on another day) commits: the band settles to 7%, both ends fill with the primary colour, and the summary slides to its words. A backwards pick is put in order. Escape drops the preview and keeps the old range.
- **Drag works across months, and the band never blinks.** Pressing on a day and dragging previews the range live; a point between days or between months keeps the last day, so the band doesn't vanish crossing a gap (a plain `onDayMouseLeave` that clears the preview does). Holding the drag on the previous or next arrow for 600 ms turns the month. Releasing on the same day is a click: the range waits for its second day.
- **The band is one shape.** It runs behind the days from the middle of the first to the middle of the last, so the filled ends sit on it; it rounds (8 px) at the start and end of each week row and of each month, and nowhere else.
- **Show the range's end.** When a preset or a typed range is picked, the months move only if the range isn't already visible; then they show its end in the last month (all of it, if it fits). One month is a slide (the leaving month fades as it goes); a jump is a 24 px directional fade, never a long scroll through every month between.
- **Presets for data end today.** Today, Yesterday, Last 7 days (today and the six before), Last 30 days, This month, Last month, This quarter, This year: each inclusive, each ending today, none in the future. Scheduling pickers get future presets instead (Tomorrow, Next week, In 2 weeks). The preset that matches the current range reads as pressed (`aria-pressed`), whether it was clicked or the same range was dragged by hand.
- **The summary says what's picked, how long, and where.** Under the months: the range in words, its length in days ("19 days", inclusive), and the zone it's counted in ("GMT+3 · Istanbul"). While previewing, the words follow the pointer without motion in the muted colour; on commit they slide to the final value.
- **Times say whose time it is.** A time anyone else will read (a meeting, a deadline, a launch, a log line) carries its zone: "3:00 PM GMT+3", or the viewer's zone by default with the event's a switch away. The zone is shown as the offset that day plus a place people know ("GMT−5 · New York"), with a typographic minus. Switching zones slides the values (a later wall time up, an earlier one down); when the calendar day changes, a "+1 day" marker fades in beside the date.
- **Relative labels stay true.** Under a minute: "now". Under an hour: minutes. Under a day: hours. Then calendar days ("yesterday", "in 9 days"), weeks under 8, months under 12, then years; feeds switch to the absolute date after a week (`absoluteAfter`). Each label updates exactly when it would change (not on a fixed 1 s or 60 s interval), from one shared timer that sleeps while the tab is hidden and catches up when it's shown. Labels that change on their own don't animate. Every one is a `<time datetime="ISO">` with the absolute date, time and zone in its title.
- **One clock per page.** The parser, the picker's today, relative labels and presets all read the same `now` (a function, injectable for tests and demos), so a page rendered at 23:59 doesn't disagree with itself at 00:00.

## The look

The CSS file's defaults are one quiet, neutral foundation: 13 px text on 20 px lines in tabular figures; a 14 px frame radius and an 8 px radius for days, presets and chips; 36 px day cells with the number in a 32 px pill; 28 px month captions at 500; weekday labels at 12 px in the muted colour; hairlines at 8% of the text colour; the band at 7% (4.5% while previewing, 9% and 5.5% in dark), the ends in the primary colour; today in the red accent; the recognised phrase and the resolved chip in a 11–13% tint of the blue accent with the text mixed toward it; the ambiguity note in the warning colour. Presets are 30 px rows, muted until pressed. Colour changes ease on `cubic-bezier(.23,1,.32,1)`, movement on `cubic-bezier(.65,0,.25,1)`.

Every token reads a shadcn-style project variable first (`--foreground`, `--muted-foreground`, `--popover`, `--border`, `--primary`, `--primary-foreground`, `--destructive`, `--control-background`, `--option-blue`, `--option-red`, `--option-orange`, `--radius`, `--ease-out`), so a project that has them gets its own look with no edits. Dark mode follows a `.dark` class, or the system setting when the page has no theme class.

## Keyboard and screen readers

- **The field is a field.** A real `<input>` with a visible label and the example in its placeholder or hint ("e.g. Dec 24 or next fri"); the chip is linked with `aria-describedby`; Enter commits, ↑/↓ step the parsed date by a day (Shift: a week), Escape puts back the committed value. The result is announced once on commit ("Fri, Dec 18, 3:00 PM").
- **The calendar is a grid.** Each month is `role="grid"` labelled with its month and year, weekday headers carry the full name, each day is a button inside a `gridcell` with a full label ("Monday, December 21, 2026"), `aria-selected` on the committed range, `aria-disabled` outside min/max. One day has `tabindex="0"`; the rest `-1`. Enter and Space use the button's own click, so screen readers that click work too. Rebuilding the months keeps focus on the same day.
- **Announce the outcome.** "Dec 21, 2026 – Jan 8, 2027, 19 days selected" after a commit, through one polite live region; never on every hover.
- **Presets are toggle buttons** with `aria-pressed`, in a labelled group.

## Reduced motion

Under `prefers-reduced-motion: reduce`, values change in place, months swap without sliding, the band and ends change at once. Every value still changes and every announcement is still made. The runtime checks `matchMedia` itself, since CSS media queries don't stop `el.animate()`.

## Workflow

### 1. Find the dates that read wrong

```bash
node <this-skill>/scripts/check-date-craft.mjs src
```

It lists date text fields with no hint of the format, numeric month/day formats (date-fns, dayjs, moment, Luxon, strftime, `toLocaleDateString()` with no options, `month: "2-digit"`), date-only strings parsed as UTC midnight, "today" taken from `toISOString()`, times formatted with no zone (and `datetime-local` with no zone beside it), typed text handed to `new Date()`, relative labels (`formatDistanceToNow`, `fromNow`, `RelativeTimeFormat`) rendered once with nothing to update them and `<time>` without `datetime`, `setMonth(getMonth() + 1)`, and days added as 24 hours of milliseconds. `✗` is almost certainly a problem; `?` needs a look in context. Read every finding before changing anything.

### 2. Write the date sheet

One line per date the product shows or takes: what it is (a plain date or an instant), whose zone it's in and whether the viewer can switch, what people type into it, which way it leans (future or past), its format in prose, the presets, whether it's a range and what its length means, which labels are relative and when they turn absolute. Most products need eight to twelve lines. A blank line is a default someone in another zone will notice.

### 3. Bring in the runtime and the CSS, or keep the library and add what it lacks

Copy `scripts/date-craft.js` and `scripts/date-craft.css` into the project (e.g. `src/lib/`) so it doesn't depend on this skill being installed. The JS is one ES module with no dependencies (about 65 KB of commented source, 21 KB gzipped; every behaviour is its own export, so a bundler keeps only what you import). In a project with shadcn-style tokens the CSS picks them up by itself; otherwise map `--dc-ink`, `--dc-surface`, `--dc-primary`, `--dc-accent` and `--dc-radius`.

If the project already uses react-day-picker (shadcn Calendar), MUI, Mantine or flatpickr, keep it and fix it to the sheet: `numberOfMonths={2}` with `fixedWeeks` and `showOutsideDays={false}`, a `modifiers` preview from the anchor to the hovered day (`onDayMouseEnter`, and don't clear it on `onDayMouseLeave` between days), `weekStartsOn` from the locale, `timeZone` set, presets that end today, and the summary line; use the runtime's `parse()` for the text input beside it and `relative()` for timestamps.

```html
<label for="due">Due</label>
<div class="dc-field"><input class="dc-input" id="due" placeholder="e.g. Dec 24 or next fri 3pm"></div>
<button class="dc-chip" type="button"><svg class="dc-chip-icon">…</svg><span class="dc-chip-text dc-swap">No due date</span></button>

<div class="dc-picker" id="range"></div>
<time datetime="2026-12-09T10:20:00+03:00" data-relative>4 min ago</time>
```

```js
import { dateField, rangePicker, relative, parse, plainDay } from "./lib/date-craft.js";

const zone = user.timeZone;                                       // their setting, else the device's
const due = dateField(document.getElementById("due"), {
  chip: document.querySelector(".dc-chip"), timeZone: zone, locale: user.locale,
  onChange: r => save({ due: r.allDay ? plainDay(r.start, zone) : r.start.toISOString() }),   // plain dates stay plain
});
const range = rangePicker(document.getElementById("range"), {
  presets: true, timeZone: zone, value: { start: "2026-12-03", end: "2026-12-09" },
  onChange: v => setFilter({ from: v.from, to: v.to }),          // "2026-12-21", "2027-01-08", inclusive
});
relative(document.body, { timeZone: zone });                     // every <time data-relative>, one timer
parse("dec 21 - jan 8", { timeZone: zone })                      // { start, end, allDay: true, days: 19 }
```

### 4. Wire it in React (and other frameworks)

Keep the value in React; let the runtime own the parsing, the echo, the band and the timer.

```jsx
import { parse, describe, relative, rangePicker } from "./lib/date-craft.js";

function DueField({ value, onChange, zone }) {
  const [text, setText] = useState(value ? describe(value, { timeZone: zone }).label : "");
  const reading = useMemo(() => parse(text, { timeZone: zone, partial: true }), [text, zone]);
  const last = useRef(null); if (reading) last.current = reading;  // hold the last answer while a word is half typed
  const shown = reading ?? last.current;
  return (<>
    <input value={text} onChange={e => setText(e.target.value)} aria-describedby="due-echo"
      onKeyDown={e => e.key === "Enter" && reading && onChange(reading)} placeholder="e.g. Dec 24 or next fri" />
    <span id="due-echo" className="dc-chip" data-state={reading ? "ok" : shown ? "pending" : "empty"}>
      {shown ? describe(shown, { timeZone: zone }).label : "No due date"}</span>
  </>);
}

function Range({ value, onChange }) {
  const ref = useRef(null);
  useLayoutEffect(() => { const p = rangePicker(ref.current, { presets: true, value, onChange }); return () => p.destroy(); }, []);
  return <div ref={ref} className="dc-picker" />;
}

useEffect(() => { const r = relative(document.body); return () => r.destroy(); }, []);   // once, at the app root
```

- **Animate the echo with `swap()`** when React renders the chip's text: `useLayoutEffect(() => { swap(ref.current, html) }, [html])`, with React rendering an empty element, so the old text slides out.
- **Server rendering:** render relative labels with the server's `now` and the absolute time in `title`; `relative(document.body)` corrects them on hydration without a mismatch warning if the `<time>` text is set with `suppressHydrationWarning`.
- **Vue and Svelte:** the same, with a template ref and `onMounted` / `onMount`.

### 5. Verify

- **Typing.** In the field, type "next fri 3pm" one key at a time: the chip never shows an error, it shows Friday from "next f", 3:00 PM from "3", and its text slides. Type "3/4" with an en-US and an en-GB locale: March and April, each with the other named as "not". Type "dec 24" on Dec 25: next year.
- **Zones.** Set the device to America/New_York and the user's zone to Europe/Istanbul: "today", the calendar's today and "tomorrow 9am" follow Istanbul. At 21:30 New York, the day the app calls today is still today. Save a plain due date and reload in Los Angeles: the same day.
- **DST.** Add a day across the spring and autumn changes: same wall time. Ask for 2:30 on the spring-forward night: 3:30.
- **Range.** Press on a day, drag into the next month and across the gap: the band follows and never blinks; release: 19 days in words. Click a start, move the pointer: the preview follows; Escape: the old range is back. Pick each preset: the months move only when the range isn't visible. Switch between a five-week and a six-week month: nothing below the calendar moves.
- **Keyboard only.** Tab into the grid (one stop), arrow to a day, Enter, arrow on, Enter: the range is set; PageDown past the last month: the months slide and focus stays on the day.
- **Relative.** Load a page with "now", "59 min ago" and "yesterday" labels; leave it a minute and an hour (or pass a clock): each changes exactly once at its boundary; hide the tab: no timer runs.
- **Reduced motion, screen reader.** Every value still changes; the committed range and the parsed date are announced once.
- **Run the checker again** and report what is fixed and what is left as `?` on purpose.

State what you could not check (a real device in another zone, Safari, a screen reader, a DST night in production), rather than implying it was.

## Edge cases

- **All-day vs timed.** "dec 24" is all-day (a calendar day, no instant); "dec 24 3pm" is an instant. Store them differently, and never show a time for an all-day value ("Dec 24, 12:00 AM" is a bug).
- **Ranges and their ends.** All-day ranges are inclusive ("Dec 21 – 28" is 8 days); APIs that want an exclusive end get `to + 1 day`, converted at the edge, never in the UI. A timed range that ends before it starts ("11pm - 1am") ends the next day.
- **Recurring events across zones.** "Every Friday at 3 PM" belongs to a zone; when its zone changes clocks, other zones see it move by an hour. Show the event's zone on recurring items.
- **Ambiguous everywhere.** Two-digit years are 20xx, so "12/11/10" is read in the locale's order (Dec 11, 2010 in en-US) with the other day-month reading named; if your users write year-first, say so in the hint. Weekday names that disagree with the date ("thu dec 18" when it's a Friday) keep the date and mark the conflict.
- **Inside text.** `find()` ignores single words that are dates only sometimes ("may", "sun", "mar", "now", "second"), bare quarters ("Q4 report"), and bare numbers; it takes the longest phrase, then the latest. Remove the phrase from the title on save only if the product says so (Todoist does, Linear doesn't); never silently.
- **Min, max and disabled days.** Days outside min/max are `aria-disabled`, not removed, and the range can't start or end on them. Presets that would cross them are yours to clamp (pass your own `presets`), and the summary should say so ("Last 90 days, from Oct 1: data starts there").
- **Locales.** Week start, numeric order, 12/24-hour and month names come from `Intl`; Arabic and Persian calendars, non-Gregorian eras and right-to-left layouts need `Intl.DateTimeFormat` with the calendar option and mirrored arrows (`:dir(rtl) .dc-nav svg { scale: -1 1 }`); the parser's words are English, so pair it with a locale's own parser (chrono-node has several) for other languages and keep the chip.
- **Old browsers.** `Intl.Locale#getWeekInfo` falls back to Monday (Sunday for en-US, ja, he, pt-BR); `formatRange` falls back to "A – B"; `shortOffset` time zone names need a browser from 2022 or later; older ones get the long zone name.

## Runtime reference

```
parse(text, { now, timeZone, locale, prefer: "future" | "past", partial, order, weekStartsOn }) → result | null
  result     { start: Date, end: Date | null, allDay, grain, days?, ambiguous?: { other }, conflict?, reversed?, text, index }
find(text, opts) → result | null           the date phrase inside a sentence, with its index and text
describe(result, opts) → { date, time, range, relative, label }
format(date, { timeZone, locale, now, time, zone, weekday, year: "auto" | "always" | "never" }) · formatTime · formatRange(a, b, opts)
zoneName(timeZone, date) → { offset: "GMT+3", city: "Istanbul", label: "GMT+3 · Istanbul" }
relative(date, { now, locale, numeric, style, day, absoluteAfter }) → "in 9 days"
relative(root, { now, timeZone, selector, manual }) → { update(now?), add(el), destroy() }   live <time data-relative>
dateField(input, { chip, inText, now, timeZone, locale, prefer, hint, hintDelay: 700, onPreview, onChange, render })
           → { value, preview, set(text), commit(), run(), destroy() }
rangePicker(el, { now, timeZone, locale, months: 2, mode: "range" | "single", value, view, presets: true | [{ label, range(today) }],
             min, max, weekStartsOn, footer, placeholder, monthDuration, edgeDelay, onChange(value, why), onPreview })
           → { value: { start, end, from, to, days, label }, view, set(v), preset(label | i), show(y, m), next(), prev(),
               start(day), preview(day), pick(day), move(day), key(name), clear(), destroy() }
zoned(el, { start, end, zone, home, locale, now }) → { set(zone), zone }
swap(el, html, { dir: 1 | -1, duration, align, width }) → Animation[]     a value changing in its slot
wall(y, m, d, h, mi, timeZone) → Date · zoneParts(date, timeZone) · plainDay(date, timeZone) → "2026-12-24" · dayNum · ymd · isoDay
           localeInfo(locale) → { order: "MDY", weekStart: 0, hour12 } · localZone()
announce(text)                             the shared polite live region
constants  EASE cubic-bezier(.65,0,.25,1) · OUT cubic-bezier(.2,0,0,1) · IN cubic-bezier(.4,0,1,1) · T (every duration above) · PRESETS
CSS hooks  .dc-field .dc-input .dc-mirror .dc-mark .dc-chip .dc-chip-icon .dc-chip-text .dc-chip-rel .dc-chip-note [data-state]
           .dc-swap .dc-swap-in .dc-swap-out .dc-picker .dc-presets .dc-preset .dc-cal .dc-nav .dc-prev .dc-next .dc-viewport
           .dc-track .dc-ghost .dc-month .dc-caption .dc-grid .dc-row .dc-wk .dc-cell .dc-day [data-range] [data-preview]
           [data-anchor] [data-today] [data-l] [data-r] [data-previewing] .dc-foot .dc-summary .dc-out .dc-len .dc-zone
           .dc-zoned .dc-zline .dc-zdate .dc-zshift .dc-ztime .dc-zname time[data-relative]
           --dc-font --dc-text --dc-leading --dc-ink --dc-muted --dc-surface --dc-border --dc-line --dc-hover --dc-band
           --dc-band-preview --dc-control --dc-primary --dc-on-primary --dc-accent --dc-today --dc-warn --dc-danger
           --dc-cell --dc-gap --dc-months --dc-radius --dc-radius-frame --dc-shadow --dc-out --dc-ease
```

## Checker reference

```
node scripts/check-date-craft.mjs [dirs…] [options]
  --only <rules>   comma separated: format-hint, ambiguous, utc-parse, utc-day, timezone, parse, relative,
                   month-math, day-math
  --json           machine-readable output
  --check          exit 1 when there are ✗ findings (CI, pre-commit)
  --all            list every ? finding instead of folding them per file
```

It reads JS/TS, JSX/TSX, Vue, Svelte, Astro, HTML, ERB and PHP templates, and Python and Ruby for strftime, and skips `node_modules`, build folders, dot-folders, locale files, tests, fixtures, stories and minified bundles. It knows date-fns, dayjs, moment, Luxon and strftime format tokens, `Intl.DateTimeFormat` options, date-fns-tz and Temporal as signs that zones are handled, react-timeago, `useNow`-style hooks and intervals as signs that relative labels update, and date pickers, masks and `aria-describedby` as format hints. A list of several formats the user picks from is a `?`, not a `✗`, and `toISOString()` days with "UTC" said nearby or in seed scripts are a `?`. It is a regex heuristic, not a parser: it can't tell a date shown to people from one sent to an API, it reads format examples inside prose (an AI prompt) as formats, and it can't see a parent component that re-renders a relative label. Confirm each finding in context.
