---
name: chart-motion
description: Make charts move with the data instead of redrawing — a range switch (7D, 30D, 90D, 12M) where the line moves in time like a camera, drawn through the same timestamps before and after so history slides in with its real shape, and any two paths morphing after resampling to the same points (d3's string tween scrambles a line when the point count changes); axes that rescale on the data's clock with ticks keyed by value that glide, fade in from where they were on the old scale and fade out toward the new one, nice steps (1, 2, 2.5, 5), a zero baseline for bars and areas and a domain that holds while the data still fits; bars that grow from the baseline once (ease-out, staggered 24 ms) and afterwards only ever move from their current height, with rounded data ends and rows that glide to their new rank; a crosshair that snaps to the nearest point by x, glides 120 ms, carries its dots and a tooltip that rides the top of the plot a beat behind and changes sides with hysteresis; legends that dim a series instead of deleting it while the rest rescale; number labels that roll only the digits that changed; live data that scrolls at a constant speed, lags one interval and rescales without jank; tabular figures, keyboard and touch scrubbing, announcements, and reduced motion. Ships a zero-dependency SVG runtime (scale, domain, axis, series, interpolatePath, morph, bars, order, crosshair, legend, roll, stream) with a CSS file, and a checker for the classic misses. Use when building or reviewing any dashboard, analytics page, KPI card, revenue, traffic, usage or monitoring chart, line, area, bar or column chart, sparkline that updates, real-time or streaming chart, Recharts, Chart.js, ECharts, d3, Nivo, Victory, visx, Tremor, ApexCharts, Highcharts or shadcn charts, and whenever the user says the chart "flashes", "redraws", "jumps when I change the range", "the line scrambles", "the axis jumps", "the tooltip is jumpy" or "hard to hit", "the live chart stutters", "bars regrow from zero", "the legend toggle is abrupt", or asks for chart animation, line morphing, path interpolation, animated axes, tick transitions, a crosshair tooltip, animated bars, sorting bars, legend toggles, rolling numbers in charts, or a real-time chart.
---

# Chart motion

Most charts redraw. Click 30D → 90D and the line vanishes and a new one is there, at a new scale, with new tick labels, in one frame; the reader has to find their place again, and the one thing the switch was for (how this month compares with the quarter) is exactly what got lost. When the chart does animate, it's often worse: d3 tweens the old path string into the new one number by number, so a 30-point line passes through spaghetti on its way to 90 points, and the axis snaps to its new ticks while the line is still on the old scale. The bars start from zero again on every filter. The tooltip only answers when the pointer is exactly on a 4 px dot, then teleports to the next one, and its numbers shove each other sideways because they're in proportional figures. Hide a series from the legend and the survivors keep a y axis sized for the one that's gone. The live chart ticks one step to the left every second, a visible jump, and its axis bounces every time a value pokes over the top. None of it looks broken in a screenshot. In use, the chart feels like a sequence of pictures instead of one instrument.

This skill makes the chart one continuous object: **every change moves from what is on screen to what is true now, on one clock, with the data, the axes and the labels moving together, and nothing ever redraws from empty.**

## The motions

| Moment | What the chart does | Timing | Function |
| --- | --- | --- | --- |
| The range changes (7D → 30D → 90D) | The line, its area and its end dot move in time: both paths go through the same timestamps, so days already on screen slide to their new x while older history comes in from the edge with its real shape; the y axis rescales on the same clock | **480 ms** `cubic-bezier(.65,0,.25,1)` | `series(path).update(data, { x, y })` |
| The data changes shape (a new metric, hourly ↔ daily) | The line morphs in place: aligned by timestamp where it can be, resampled to the same points where it can't | 480 ms same | `series`, `morph`, `interpolatePath` |
| The scale changes | Ticks both scales share glide to their new place; leaving ticks glide toward where they'd be on the new scale while they fade out over the first half; arriving ticks start where they'd have been on the old scale and fade in from a quarter of the way | 480 ms same; out 240 ms, in 290 ms after 120 ms, `cubic-bezier(.2,0,0,1)` | `axis(g).update(scale)` |
| Bars appear for the first time | Each bar grows from the baseline, left to right | **560 ms** `cubic-bezier(.2,0,0,1)`, stagger **24 ms**, at most 240 ms in total | `bars(items)` |
| Bars get new values | Each bar moves from its current height, never from zero; bars that change rank glide to their new place on the same clock | values 480 ms, rank **420 ms** `cubic-bezier(.65,0,.25,1)` | `bars`, `order` |
| The pointer moves over the plot | The guide snaps to the nearest point by x and glides there; the dots ride it; the tooltip rides along the top of the plot a beat behind; near the edge it changes sides | guide **120 ms**, tooltip **160 ms** `cubic-bezier(.2,0,0,1)`; flip 200 ms in-out; in 120 ms; out 160 ms after an 80 ms grace | `crosshair(svg, opts)` |
| A legend item is toggled | The series fades while it moves with the new scale; the rest rescale to fill the plot; the chip dims to 45–50% and its key goes hollow | fade **200 ms**, rescale 480 ms | `legend(root)`, `toggle(el)` |
| A total or a label changes | Only the digits that changed roll: up when the number grows, down when it shrinks; each slot eases its width | **320 ms** in-out, 18 ms stagger from the right | `roll(el, text)` |
| Live data arrives | The line slides left at a constant speed, one step per interval; the newest point is drawn one step past the edge; the y axis eases when a value leaves the domain | slide linear, one interval per step; rescale **600 ms** in-out | `stream(path, opts)` |

Out of scope here, and owned by sibling skills: numbers changing in general, counters and odometers outside a chart (text-motion: this skill's roll is the small, chart-only version), skeletons, spinners and loading progress for a chart that's fetching (perceived-speed), lists and table rows that sort (list-motion, table-behaviors), tooltips and hover cards on ordinary UI (hover-intent: the crosshair here is the chart's own readout), and the sliding indicator inside the range control (smooth-state). This skill owns the marks, the axes, the legend, the crosshair and the chart's own numbers.

### Display sizes

On a cover video, a slide or a wall dashboard (a plot over ~600 px tall on screen), slow every duration by about 1.5× and hold still for at least a second between changes. Keep the easings. A range switch at display size takes ~720 ms; the guide ~180 ms. In a 120 px sparkline inside a card, use 0.75× (360 ms): small things move less and should take less time.

## The style

- **One change, one clock.** When the range changes, the line, the area, the end dot, both axes and the gridlines all use the same duration and easing, starting in the same frame. A line that lands before its axis, or ticks that snap while the line is still travelling, read as two charts sliding over each other. Bars that change value and rank in the same update do both on one clock too.
- **Start from what's on screen.** A second change during a morph starts from where things are now (the path's computed `d`, each tick's current transform, each bar's current height), never from where the last change was going and never from the old state. Clicking 7D, 30D, 90D quickly is one smooth motion that changes its mind, not three restarts.
- **A range switch is the camera moving, not the line changing.** Draw the old and the new path through the same instants: every timestamp of the old data and of the new, in one sorted list. In each layout, a timestamp's x is its own scale's x, so point *i* is the same day in both; lerp them and each day travels along x by exactly the change of scale and along y by the change of value. Because both x scales are affine in time, the lerped positions are the positions under the lerped scale, so the axis ticks (which move the same way) stay locked to the line. Where the new data has no value for a timestamp the old one had (zooming in), use the old data's value, and the other way round, so the history slides off or on with its real shape instead of collapsing to a flat line.
- **Every segment is a cubic.** Lines are drawn as monotone cubics (Fritsch–Carlson, as d3's `curveMonotoneX`: never overshoots a point) with a `C` for every segment, straight ones too, so any two lines have the same commands and interpolate number by number. Monotone tangents stay smooth through the morph: on an affine x the gaps between control points keep their ratio, so the joins stay C1.
- **Different shapes get resampled first.** When two paths don't share their commands (two library outputs, a different curve, a shape that isn't a time series), flatten both and resample to the same number of points: by x for a line chart (sample *i* sits at the same fraction of the plot in both, so every column moves straight up or down), by arc length for anything closed. One sample per 2 px of plot width, 48 to 600 samples. Tweening two raw `d` strings (d3's default `attr("d")` transition, Framer's `animate={{ d }}`, CSS `transition: d`) pairs numbers by position: as soon as the point count differs, the line scrambles.
- **The scale is nice, starts at zero and holds.** Y domains round out to nice steps (1, 2, 2.5 or 5 × 10ⁿ) with 3 to 6 ticks at least 40 px apart and 4% headroom above the data. Bars and areas always include zero; a line alone may start elsewhere. And the domain holds: when new data still fits inside the current domain and fills more than 60% of it, don't rescale at all. Most small updates (a refetch, a series toggled back, a new day) then move only the data, and the axis rescales only when it means something.
- **Ticks are keyed by value.** A tick is "$2k" or "Dec 14", not "the second tick". Shared values glide; the others leave toward where they'd be on the new scale and fade out over the first half (so they never sit in the way); new ones arrive from where they'd have been on the old scale and fade in over 60% of the time starting a quarter of the way in, so the two sets overlap and the axis is never bare. Time ticks align to fixed boundaries (midnight, Mondays, the 1st of the month) and steps that nest (day ⊂ week ⊂ two weeks, month ⊂ quarter), so 7D, 30D and 90D share ticks and the shared ones glide. Pick the smallest step that keeps labels 64 px apart, and drop labels within 14 px of the plot's edges. The axes fade out over a 24–30 px feather past the plot, so ticks sliding in or out never cross the card's edge.
- **Bars grow once.** The first time bars appear (load, or scrolling into view) they grow from the baseline, ease-out, 24 ms apart from the first bar (left, or the top of a ranking), the whole wave capped at 240 ms so twenty bars don't take a second. After that, every update moves each bar from its current length to its new one. Regrowing from zero on a filter change makes the reader watch an entrance every time and hides how much each bar changed.
- **Bars have a rounded data end and a square baseline end.** 4 px radius on the end that carries the value, none on the baseline, and the same path commands at every height (including zero), so bars morph rather than switching shape. A 2 px gap between neighbours. Negative bars grow down from the zero line.
- **Re-sorting glides.** A ranking that re-sorts after its values change keeps each row's identity: values change and rows glide to their new rank on one clock (420 ms). Labels and values move with their bar; the rank numbers stay put in their column. Rows are opaque, so when two cross, the one climbing draws over the one falling (the news is what rose), and a moving row lifts with a soft shadow that's in by a third of the glide and gone by two thirds, so the crossing reads as one passing over the other rather than a row going missing.
- **The crosshair snaps to x, then glides.** The whole plot is the hit area. The guide goes to the nearest point by x (a binary search, not a 4 px hit on a dot), then glides there in 120 ms ease-out, the dots on it, so it reads as one instrument rather than a cursor teleporting. The tooltip rides the top of the plot (it never chases the line up and down), 12 px beside the guide, 160 ms behind it, which gives it a little weight. Near the right edge it changes sides in a 200 ms in-out glide, with 24 px of hysteresis so it doesn't flicker at the boundary. It appears in 120 ms and hides 80 ms after the pointer leaves (it often comes straight back), over 160 ms.
- **The tooltip reads value first.** One tooltip for every series at that x, value in the text colour at 500, name muted, a 10 × 2 px line key in the series colour (dashed for a comparison series), the date as a muted header. While scrubbing, values change at once: a roll per point blurs into a smear of digits. Rolls are for discrete changes.
- **The legend dims, it doesn't delete.** A hidden series keeps its chip at 45–50% opacity with a hollow key, so it can come back and the legend doesn't reflow. Its line fades in 200 ms while it moves with the new scale (off the top when the scale shrinks), and the remaining series rescale to fill the plot on the axis's clock. The last visible series can't be hidden; Alt/Option-click shows one alone. Colour follows the series, never its position: hiding one never repaints the others.
- **Numbers roll only where they changed.** Totals, the delta pill and labels that change with the data roll per digit: digits match from the right so units and the decimal point stay put, the new digit comes up from 0.5 em below when the number grows (down from above when it shrinks) while the old one leaves the other way, 18 ms apart from the right, and each slot eases its width when a digit is added or removed. Every chart number is in tabular figures, or rolling digits and sliding tick labels shimmy sideways.
- **Live data scrolls at a constant speed.** Draw each new value one step past the right edge, so the line always lags the data by one interval, and slide the line's group left by one step per interval, linear. When the next value arrives, redraw the path one step to the left and reset the slide, which looks like nothing at all. A value that arrives early speeds that slide up to catch up; one that arrives late leaves the line still for a moment (set the interval to the feed's usual gap). The y axis rescales through a transform on the line (with `vector-effect: non-scaling-stroke`, so the stroke stays 2 px), in 600 ms, only when a value leaves the domain or the data falls below 60% of it. The latest value sits at the right edge as a dot that rides the curve. Re-rendering the whole chart per tick, with `shift()` and a new path, jumps one step left every time; a library tween of each point does a jelly wobble instead.
- **Nothing blanks.** A refetch keeps the current chart on screen until the new data arrives, then morphs to it. A filter that leaves no data morphs the line to the baseline and shows the empty message inside the plot. The chart never unmounts to show a spinner between two states of itself (the loading treatment, when it's slow, is perceived-speed's).

## The look

The CSS file's defaults are one quiet foundation, written as tokens: gridlines are 1 px hairlines at 8% of the text colour (`--cm-line`), the zero line a step darker (14%), no axis lines and no tick marks; tick labels 11 px in the muted colour with tabular figures; lines 2 px with round caps and joins in the first categorical colour (`--cm-1`), a comparison series 1.5 px dashed 2/4 in the muted colour; areas a vertical gradient of the line's colour from 20% at the top of the plot to 0 at the baseline; end and crosshair dots 4–4.5 px with a 2 px ring of the surface colour; the guide a 1 px line at 28%; the tooltip a popover with a 1 px hairline and a soft shadow, 8 × 10 px padding, an 8 px radius, 12 px text; legend chips 28–30 px tall with an 8 px radius, a hairline, a 10 px rounded-square key; and the live dot with a halo that breathes (2 s, never blinks). Categorical colours come in a fixed order (`--cm-1` blue, `--cm-2` orange, `--cm-3` green, then violet and red); they validated for colour-blind separation on both surfaces, and the orange needs its legend labels on white (it's under 3:1).

Every token reads a shadcn-style project variable first (`--foreground`, `--muted-foreground`, `--background`, `--card`, `--popover`, `--chart-1`…`--chart-5`, `--radius`, `--ease-out`), with this foundation as the fallback, so a shadcn project gets its own chart colours with no edits. Override any `--cm-*` to go further. Dark mode follows a `.dark` class (or the system setting when the page has no theme class): `rgb(17 17 17)` surfaces, a `rgb(26 26 26)` popover, the categorical colours stepped for the dark surface.

## Keyboard, touch and screen readers

- **The plot is one tab stop.** `tabindex="0"` on the svg with an `aria-label` naming the chart ("Revenue, last 30 days"). ←/→ move the crosshair a point, Shift+←/→ a week (7 points), Home/End to the ends, Escape hides it; focus shows it at the latest point. Its values are announced politely ("Fri, Dec 18: Revenue $2,881, previous $2,415"), at most once per 250 ms.
- **Touch scrubs.** Press and drag on the plot moves the crosshair (`touch-action: pan-y` keeps vertical page scrolling); lifting the finger keeps the readout for 1.2 s, then hides it.
- **Legend chips are toggle buttons** with `aria-pressed` and the series' name as their text; toggling announces "Stripe hidden".
- **A table is one click away.** Every chart that matters has a "View as table" with the same numbers; the crosshair is a way to read the chart, not the only way.
- **Changes are announced once.** "Showing last 90 days: $185,556, up 31.2%" after a range switch, not each rolling digit (rolling slots are `aria-hidden`; their container carries the full value as `aria-label`).

## Reduced motion

Under `prefers-reduced-motion: reduce` nothing morphs, glides, rolls or scrolls: a range switch shows the new line and axis at once, bars appear at their length, the crosshair jumps to the point, the live line steps instead of sliding and the halo holds still. Every state still changes, the crosshair still reads out values, and every announcement is still made. CSS `@media (prefers-reduced-motion)` doesn't stop `el.animate()`, d3 transitions or a chart library's animation; the runtime checks `matchMedia` itself, and so must every chart animation configured by hand (Recharts `isAnimationActive`, Chart.js `animation`, ECharts `animation`, d3 `duration`).

## Workflow

### 1. Find what redraws

```bash
node <this-skill>/scripts/check-chart-motion.mjs src
```

It lists chart libraries with their animation switched off (`isAnimationActive={false}`, `animation: false`, `animate={false}`, `skipAnimation`, `update('none')`), charts cleared and drawn again on every update (`selectAll('*').remove()`, `innerHTML = ''`), chart instances created in an effect that runs on every data change, charts remounted by a `key` that changes with the range, d3 and Framer transitions on `d` that will scramble when the point count changes, tooltips that need a pixel-perfect hit (Chart.js `intersect: true`, ECharts `trigger: 'item'` on lines), tooltips with no animation or that follow the raw pointer, axes re-called without a transition while the data animates, linear domains from the data's extent without `.nice()`, Recharts y axes that refit on every range switch, live charts that shift and re-render per tick, packages with charts and no tabular figures, and chart motion with no reduced-motion check (or one in CSS only). `✗` is almost certainly a problem; `?` needs a look in context. `?` findings fold per file; `--all` lists each one. Read every finding before changing anything.

### 2. Write the chart's motion sheet

Before touching code, write one line per chart the user asked about: what changes it (range, metric, filter, legend, live feed, refetch), what each change moves (line, area, bars, axes, totals), whether its x is time (aligned morph) or categories (bars, resampled), the y domain rule (zero-based? held across ranges?), what the crosshair reads out and for which series, what the legend can hide, which numbers roll, and the empty state. About eight lines per chart. Anything left blank is a redraw the user will notice.

### 3. Bring in the runtime and the CSS, or tune the library

If the chart is Recharts, Chart.js, ECharts, Nivo or similar, keep it and set its motion to match the sheet first (the recipes below); bring in the runtime for what the library can't do (aligned morphs, ticks that glide, the crosshair, rolls, the live slide). For hand-built SVG charts (or d3), copy `scripts/chart-motion.js` and `scripts/chart-motion.css` into the project (e.g. `src/lib/`) so it doesn't depend on this skill being installed. The JS is one ES module with no dependencies (about 50 KB of commented source, 17 KB gzipped; every function is its own export). In a project with shadcn-style tokens the CSS picks them up by itself (see The look).

```html
<div class="cm-chart">
  <svg viewBox="0 0 720 250" role="img" aria-label="Revenue, last 30 days">
    <defs><clipPath id="plot"><rect x="48" y="0" width="670" height="221"/></clipPath></defs>
    <g class="y" transform="translate(48 0)"></g><g class="x" transform="translate(0 220)"></g>
    <g clip-path="url(#plot)"><path class="cm-area" fill="url(#fade)"/><path class="cm-line"/></g>
    <line class="cm-guide" y1="10" y2="220"/><circle class="cm-dot" r="4.5"/><circle class="cm-dot end" r="4.5"/>
  </svg>
  <div class="cm-tip"></div>
</div>
```

```js
import { scale, domain, axis, series, crosshair, roll } from "./lib/chart-motion.js";

const X = [48, 712], Y = [220, 14];
let x = scale([data[0][0], data.at(-1)[0]], X), y = scale(domain(data.map(d => d[1])), Y);
const line = series(svg.querySelector(".cm-line"), { x, y, area: svg.querySelector(".cm-area"), dot: svg.querySelector(".end") });
const ya = axis(svg.querySelector(".y"), { scale: y, grid: 664, format: v => `$${v / 1000}k` });
const xa = axis(svg.querySelector(".x"), { scale: x, orient: "bottom", time: true, inset: 14 });
line.update(data);                                                   // first draw: no motion

async function setRange(days) {                                      // 7, 30, 90
  const next = await api.revenue({ days });                          // the old chart stays until this arrives
  x = scale([next[0][0], next.at(-1)[0]], X);
  y = scale(domain(next.map(d => d[1]), { current: y.domain }), Y);   // holds while the data still fits
  line.update(next, { x, y }); ya.update(y); xa.update(x);            // one clock
  roll(total, formatUSD(sum(next)));
}

crosshair(svg, {
  count: () => line.data.length,
  at: i => ({ x: x(line.data[i][0]), ys: [y(line.data[i][1])] }),
  guide: svg.querySelector(".cm-guide"), dots: [svg.querySelector(".cm-dot")], tip: chart.querySelector(".cm-tip"),
  plot: [48, 14, 712, 220],
  render: (i, tip) => { tip.textContent = ""; tip.append(row(line.data[i])); },   // textContent, never innerHTML
  say: i => `${fmtDate(line.data[i][0])}: ${formatUSD(line.data[i][1])}`,
});
```

### 4. Wire it in React, or tune the library

Keep the data and the selected range in React; let the runtime own the elements it animates (the paths' `d`, the ticks, the guide and the tooltip's transform). Create once, update in an effect.

```jsx
function RevenueChart({ data }) {
  const svg = useRef(null), chart = useRef(null);
  useLayoutEffect(() => {                                            // once: the elements and their controllers
    chart.current = mountRevenue(svg.current);                       // the series/axis/crosshair setup from step 3
    return () => chart.current.destroy();
  }, []);
  useLayoutEffect(() => { chart.current.update(data); }, [data]);    // every change: morph from what's on screen
  return <svg ref={svg} viewBox="0 0 720 250" role="img" aria-label="Revenue">…</svg>;
}
```

- **Never `key` the chart on the range** and never create the chart instance in an effect that depends on the data: both remount it, so it draws in from empty.
- **Recharts:** keep `isAnimationActive` on (switch it off only under reduced motion), `animationDuration={480}` and `animationEasing="ease-in-out"` on `Line`/`Area`/`Bar`, `<Tooltip animationDuration={150} animationEasing="ease-out" />`, and a `YAxis` `domain` that holds across ranges (`[0, niceMax]`, computed with `domain()`), since Recharts redraws ticks without a transition. Bars regrow from zero when their `key` or `dataKey` changes: keep both stable.
- **Chart.js:** `animation: { duration: 480, easing: "easeInOutCubic" }`, `interaction: { mode: "index", intersect: false }` so the tooltip snaps to the nearest x, `update()` for data and `update("none")` only for resizes; create the chart once and replace `data.labels` and `datasets[i].data` in place.
- **ECharts:** `animationDurationUpdate: 480, animationEasingUpdate: "cubicInOut"`, `tooltip: { trigger: "axis", axisPointer: { type: "line" } }`, and `setOption(next)` without `notMerge: true`.
- **d3:** keep the elements and use a join; run the data, the axes and the gridlines on one `d3.transition().duration(480).ease(d3.easeCubicInOut)`; tween `d` with `attrTween("d", () => interpolatePath(prev, next))`, never `attr("d")` on a transition; `.nice()` every linear domain.
- **Vue and Svelte:** the same, with a template ref and `watch` / `$effect`.

### 5. Verify

- **Range switch.** Click 30D → 90D → 7D and scrub the morph (`document.getAnimations().forEach(a => { a.pause(); a.currentTime = 240; })`): at half way the line is one smooth curve (no zigzag, no crossed segments), the days on screen are moving sideways with their gridline labels, and older history is sliding in with its real shape. Nothing jumps at the end.
- **Interrupt.** Click 7D, 30D, 90D within half a second: one motion that changes direction, no restart from the old state, no flash.
- **Axis.** During a rescale, a tick label that both scales share moves with the gridline under it and with the line; no label pops in or out at full opacity; leaving labels never cross the card's edge.
- **Bars.** Load the page: bars grow once, in a short wave. Change the filter: every bar moves from its current length; none starts from zero. A re-sort glides rows to their rank while the values change.
- **Crosshair.** Sweep the pointer fast across the plot: the guide never lags more than a point behind, the tooltip doesn't flicker at the right edge, values are readable at every stop. Leave and come straight back: it doesn't blink. With the keyboard: Tab, ←/→, Home, End, Escape. On a phone: press and drag scrubs, the page still scrolls vertically.
- **Legend.** Hide the biggest series: it fades while the rest grow to fill the plot and the axis rescales on the same clock; its chip dims and stays. Try to hide the last one: it stays.
- **Live.** Watch for 30 seconds at 60 fps (Performance panel, or record the screen): constant speed, no step per tick, no stall unless the feed stalled, the axis eases only when a value leaves it.
- **Numbers.** Every tick label, tooltip value and total is in tabular figures; a roll changes only the digits that changed.
- **Reduced motion, screen reader.** Emulate reduced motion: every state still changes, nothing moves. With VoiceOver or NVDA: the chart has a name, the crosshair's values and the range switch's result are read.
- **Run the checker again** and report what is fixed and what is left as `?` on purpose.

State what you could not check (Safari's `d` fallback, a real phone, a screen reader, a 10,000-point series), rather than implying it was.

## Edge cases

- **Different resolutions.** Hourly 7D next to daily 30D: the union of timestamps covers both, so the morph is still aligned; the hourly detail appears or smooths away as it moves. Keep the union under ~2,000 points (decimate first, below).
- **Huge series.** Over ~2,000 points, decimate to about one point per 2 px of plot width before drawing (largest-triangle-three-buckets keeps the peaks), or the morph spends its frames on points nobody can see.
- **Gaps.** A line with missing values is two or more paths; morph each run separately, or fill the gap with a dashed segment that morphs like the rest. Never join across a gap with a straight line during the morph.
- **Stacked areas and bars.** Stack first, then morph each layer's top and bottom with the same timestamps; layers keep their order and colour when one is hidden (it collapses to zero height in place).
- **Pies and donuts.** Interpolate each slice's start and end angle, not its path, so slices never cross the centre; a hidden slice shrinks to zero angle where it is.
- **Log and other scales.** `scale()` is linear; for a log axis, transform values (`Math.log10`) before laying them out and format the ticks back, so the morph is still affine.
- **Canvas charts.** The same rules with your own draw loop: interpolate the laid-out points per frame with the easing, never re-run the layout from the data mid-animation.
- **Live charts in a background tab.** `requestAnimationFrame` stops when the tab is hidden; on `visibilitychange`, redraw at the current data without sliding (a jump is honest after minutes away), and pause the feed's animation, not the feed.
- **Many charts on one page.** Animate only the charts whose data changed; a page-level filter morphs every affected chart on the same clock, starting in the same frame.
- **First paint.** A line draws without motion on first render (it's content, not an event); bars may grow once when they first scroll into view. Server-rendered charts hydrate onto the same elements and don't redraw.
- **Old browsers.** Native `d` animation needs Chrome 52+ or Firefox 97+; elsewhere (Safari) `morph()` falls back to a `requestAnimationFrame` tween with the same easing and the same Animation-like controls. `stream()` needs `vector-effect: non-scaling-stroke` (all current browsers).

## Runtime reference

```
scale([d0, d1], [r0, r1]) → s       linear: s(v), s.invert(px), s.k, s.b, s.domain, s.range, s.copy()
lerpScale(a, b, p) → s              the scale a morph is showing p of the way (pixel maps lerp exactly)
domain(values, { current, zero: true, count: 4, keep: .6, pad: .04 }) → [lo, hi]   nice, held while it still fits
ticks(lo, hi, count) · niceStep(span, count)        steps of 1, 2, 2.5, 5 × 10ⁿ
timeTicks(t0, t1, width, { min: 64, utc }) → { values, unit } · timeFormat(unit, { utc, locale })
linePath(points, curve) · areaPath(points, base, curve) · barPath(x, y, w, h, { r: 4, orient })   one C per segment
segments(points, curve) · parsePath(d) · flatten(d) · resample(points, n, "x" | "length")
interpolatePath(a, b, { samples, by }) → t => d      .from / .to are the two strings with matching commands
morph(path, to, { from, duration, easing, delay }) → Animation      from what it shows now
currentD(path) · moveTo(el, x, y, opts) → Animation · fade(el, to, opts) → Animation
series(path, { x, y, area, dot, curve: "monotone", base }) → { update(data, { x, y, duration }), data, x, y, end(), destroy() }
axis(g, { scale, orient: "left" | "right" | "bottom" | "top", count, time, format, grid, min, inset, utc, values })
                                    → { update(scale, { duration }), scale }
bars([{ el, value, x, width }], { scale, orient: "y" | "x", base, band, r: 4 }) → Animation[]   SVG path or HTML box
order(container, mutate, { duration: 420, selector }) → Animation[]     rows glide to their new rank; --cm-lift on a row lifts it
roll(el, text, { duration: 320, stagger: 18, dir }) → Animation[]
crosshair(svg, { count, at(i) → { x, ys }, guide, dots, tip, render(i, tip), plot: [x0, y0, x1, y1], gap: 12, onMove, say })
                                    → { show(i), hide(), refresh(), index, shown, destroy() }
legend(root, { onChange(visible, key), min: 1 }) → { visible(), set(key, on, solo), toggle(key), destroy() } · toggle(el, on)
stream(path, { lift, scroll, area, width, step, interval, y, axis, dot, curve, keep: .6, count, onScale })
                                    → { seed(values), push(value), values, y, destroy() }
announce(text) · reduced() · ease(easing) → t => p
constants   EASE cubic-bezier(.65,0,.25,1) · OUT cubic-bezier(.2,0,0,1) · IN cubic-bezier(.4,0,1,1) · LINEAR
            T { morph 480, enter 560, stagger 24, staggerMax 240, sort 420, follow 120, tip 160, show 120, hide 160,
                grace 80, flip 200, fade 200, roll 320, rollFast 160, rescale 600 }   (mutable: slow them for display)
CSS hooks   .cm-chart .cm-axis .cm-tick .cm-grid .cm-zero .cm-line .cm-ghost .cm-area .cm-bar .cm-s1…5 .cm-dot .cm-guide
            .cm-tip .cm-tip-head .cm-tip-row .cm-tip-key .cm-tip-name .cm-tip-value .cm-legend [data-series] .cm-key
            .cm-roll .cm-slot .cm-glyph .cm-live-dot .cm-live-ring .cm-live-halo .cm-sr .cm-active
            --cm-font --cm-ink --cm-muted --cm-surface --cm-popover --cm-line --cm-axis --cm-guide --cm-1…5 --cm-c
            --cm-good --cm-bad --cm-radius --cm-out --cm-tip-shadow --cm-lift · .cm-sorting (a row while it glides)
```

## Checker reference

```
node scripts/check-chart-motion.mjs [dirs…] [options]
  --only <rules>   comma separated: no-transition, redraw, path-morph, tooltip, axis, stream, numbers, reduced-motion
  --json           machine-readable output
  --check          exit 1 when there are ✗ findings (CI, pre-commit)
  --all            list every ? finding instead of folding them per file
```

It reads JS/TS, JSX/TSX, Vue, Svelte, Astro, HTML and CSS/SCSS/Less, and skips `node_modules`, build folders, dot-folders, tests, fixtures, stories and minified bundles. It recognises Recharts (and shadcn's `ChartContainer`), Chart.js and react-chartjs-2, d3, ECharts, Nivo, Victory, visx, ApexCharts, Highcharts, Tremor, MUI X Charts, uPlot, Lightweight Charts and Plotly. Project facts (a reduced-motion check in JS, tabular figures) are per package, so one good example in a monorepo doesn't excuse the rest. It is a regex heuristic, not a parser: it can't see a library's defaults set in a shared theme file it didn't read, it can't tell a d3 path whose point count never changes from one that does, and it reads a whole file as one chart. Confirm each finding in context.
