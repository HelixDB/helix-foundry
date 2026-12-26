---
name: media-controls
description: Build video and audio players whose controls feel premium instead of a styled <video controls> — a timeline split into chapters whose segment grows under the pointer, a frame preview that slides with the pointer and shows the chapter name and time (WebVTT storyboard sprites generated with ffmpeg, or your own frames), buffered ranges, progress that moves every frame from requestAnimationFrame instead of stepping four times a second on timeupdate, drawn with transform scaleX, seeks that glide 160 ms instead of teleporting, scrubbing with pointer capture that pauses and resumes, a volume slider on a loudness curve that opens on hover or focus and remembers its level through mute and reloads, playback speed in a menu and on < and >, the YouTube keyboard (Space and K, J and L, the arrows, M, C, F, I, 0–9, Home, End, comma and period to step frames) with on-screen feedback that accumulates (+10, +20, +30 seconds), captions the player draws itself so they rise above the controls instead of hiding under them, picture-in-picture, full screen on the player so the custom controls come along, controls and cursor that autohide after 2.5 s of stillness while playing and come back on the first move, never while the keyboard is inside them, tap-to-show and double-tap-to-skip on touch, muted autoplay, a stall spinner only after 500 ms, accessible names that follow the state and a seek slider that speaks "4 minutes 12 seconds of 18 minutes". Ships a zero-dependency runtime (player, storyboard, formatTime, spokenTime, parseVTT) with a CSS file, a storyboard script that makes sprite sheets and chapters.vtt with ffmpeg, and a checker for the classic misses. Use when building or reviewing any video player, audio player, podcast player, course or lesson video, product demo or onboarding video, a video in a feed, a hero video, a screen recording viewer, Video.js, Plyr, Vidstack, Media Chrome, Mux Player, react-player or a custom <video> with its own buttons, and whenever the user says the player "feels cheap", "looks like the default controls", "the progress bar is jumpy / choppy", "scrubbing has no preview", "no thumbnails on hover", "can't see chapters", "controls never hide / hide while I'm using them", "captions are covered by the controls", "keyboard shortcuts don't work", "space scrolls the page", "unmute is too loud / silent", "autoplay doesn't work", or asks for chapters, scrub previews, thumbnails, storyboards, playback speed, picture-in-picture, captions or subtitles, a mute button, a volume slider, J/K/L shortcuts, autohide controls or an accessible media player.
---

# Media controls

Most custom video players are the browser's controls taken away and something prettier put back, minus everything the browser was doing. The progress bar is a `width` driven by `timeupdate`, so it ticks forward four times a second and lags a quarter second behind every seek. Hovering the timeline shows a time at best, never a frame, so finding a moment means clicking and waiting. Chapters exist in the description, not on the bar. Space pauses the video and scrolls the page at the same time; J, K and L do nothing; the arrows scroll. The controls vanish after three seconds even while someone is tabbing through them, and they vanish with `display: none`, so Tab skips the player entirely. Captions sit at the bottom, under the controls, whenever the controls are showing. Mute sets the volume to 0, so unmute comes back silent, or at a default 100% that is far too loud. Autoplay is blocked because it isn't muted, and nothing says why. In a screenshot, all of these look like a player. In use, it feels like a template.

This skill gives the player the behaviour people know from the best ones: **the bar moves every frame and every jump glides, the timeline shows you where you're going before you go there, the keyboard does everything the mouse does with an answer on screen, and nothing hides from the person using it.**

## The behaviours

| Moment | What the player does | Timing | Function |
| --- | --- | --- | --- |
| Playing | The played fill and the knob move every frame from `currentTime` (rAF while playing), drawn with `transform`; the time text changes once a second; buffered ranges grow behind them | per frame; text 1 Hz | `player()` |
| The pointer enters the timeline | The track thickens from 4 to 6 px, the chapter under the pointer to 8 px; a lighter fill runs from the start to the pointer; the knob scales in; the preview rises above the pointer | heights 160 ms `cubic-bezier(.23,1,.32,1)`; preview in **160 ms** from 6 px below at .96, out 120 ms `cubic-bezier(.4,0,1,1)` | `player()` |
| The pointer moves along it | The preview follows 1:1 (no lag, no easing), clamped 8 px inside the player's edges; its frame is the storyboard tile for that time; the chapter name swaps upward when crossing a chapter, the time counts | name swap 132 ms | `thumbnails` |
| A click on the timeline | The media seeks at once and keeps playing; the fill and knob glide there, sweeping through the chapters in order | **160 ms**, up to 280 ms across the whole bar, `cubic-bezier(.23,1,.32,1)` | `seek(t)` |
| A drag on the timeline (over 3 px) | Pointer capture; playback pauses, the knob grows to 1.15, the frame under the pointer shows (`fastSeek` where it exists); release seeks exactly and resumes if it was playing | — | `player()` |
| J / L, ← / →, 0–9, Home / End | Seek 10 s, 5 s, to 0–90%, to the ends; the fill glides; a round badge on that side says "10 seconds", "20 seconds" while presses keep coming | badge in 120 ms, held **650 ms**, out 300 ms; each press inside the hold adds | `skip(dt)` |
| Space / K, a click on the picture | Play or pause; the icon in the button trades places with the other; a 72 px badge in the middle pulses the icon of what just happened | button icons 160 ms; pulse **560 ms**, .82 → 1 → 1.18 | `toggle()` |
| The volume button is hovered or focused | The slider opens beside it; dragging or the arrows set the level on a `p²` curve; mute keeps the level; unmute (or ↑) returns to it; the level is remembered | slider opens in 200 ms `cubic-bezier(.23,1,.32,1)`; fill 200 ms; wave icons 160 ms | `volume(p)`, `mute()` |
| The speed button | A menu of 0.5–2× rises from the button with a check on the current one; the label swaps to the new speed; a pill at the top says "1.5×" | menu in **180 ms** from 6 px below at .97, out 120 ms; label swap 220 ms | `rate(r)` |
| C or the CC button | Captions turn on in the remembered language; the player draws the cue itself, lifted above the controls while they show and back down when they hide; the button's underline grows | cue fades in 200 ms; lift 240 ms, drop 320 ms `cubic-bezier(.65,0,.25,1)` | `captions()` |
| 2.5 s with no movement while playing | The controls, the scrim and the cursor fade out, the bar sinks 8 px; any movement over 3 px, a key or a focus brings them back. Never while paused, scrubbing, a menu is open, the pointer is on the bar, or keyboard focus is inside | out **320 ms** `cubic-bezier(.4,0,1,1)`; in **160 ms** `cubic-bezier(.23,1,.32,1)`; leaving the player hides after 800 ms | `controls()` |
| A stall | A spinner, only if the stall lasts 500 ms (a seek's 80 ms never shows one) | after **500 ms** | `player()` |

Out of scope here, and owned by sibling skills: generic menus and popovers opening from their trigger (surface-morph: the speed menu here is a short, player-only version), number rolls and word swaps in general (text-motion: the speed and chapter label swaps are the player's own small version), press and focus states of buttons in general (interaction-states), tooltips on hover (hover-intent), sliders, knobs and switches outside a player (tactile-controls), drag gestures with momentum (drag-physics: scrubbing here is a direct 1:1 drag), skeletons and loading rules (perceived-speed: the stall spinner follows its 500 ms rule), and focus traps and return focus (focus-flow).

### Display sizes

On a cover video, a slide or a TV (a player over ~1200 px wide on screen, controls scaled up), slow every duration by about 1.5× and keep the easings: the preview arrives in ~240 ms, the controls fade out in ~480 ms, a seek glides in ~240 ms. Keep the idle delay at 2.5 s; people read a bigger screen no faster.

## The style

- **Progress moves every frame, from the media clock.** `timeupdate` fires about every 250 ms in Chrome (up to a second in Safari): a bar drawn from it visibly steps. While playing, read `media.currentTime` in a `requestAnimationFrame` loop and stop the loop on pause; use `requestVideoFrameCallback` if you need the exact presented frame. Draw the played fill with `transform: scaleX(fraction)` on a full-width element (`transform-origin: left`) and the knob with `translateX(px)`, never `width` or `left`, and never with a CSS transition while playing: a transition on every update trails behind the time and overshoots on pause.
- **A jump you asked for glides; the media doesn't wait.** On a click, a key or a chapter jump, set `currentTime` at once and animate only the drawn fill and knob from the old place to the new one over 160 ms on an ease-out (up to 280 ms when it crosses the whole bar). Animate the drawn *time*, not each segment's scale, so the fill sweeps through the chapters in order instead of every segment filling at once. A click keeps playing; only a drag over 3 px pauses. Dragging is 1:1 with no glide.
- **The timeline is a thin line with a fat target.** 4 px track inside a 20 px hit area (32 px on touch), a 3 px gap between chapters. Pointer over it: the whole track 6 px, the chapter under the pointer 8 px, the knob (14 px, the played color, a small shadow) scales in from 0. Under the pointer, a fill at 58% white runs from the start, over the buffered fill at 38% and the rail at 24%. The played fill is white (or the brand color); everything else stays neutral.
- **Chapters are segments, not tick marks.** One segment per chapter, each `flex: <its duration>`, with the gap between them. Time ↔ x goes through the segments' own boxes, so the gaps don't skew seeking; a pointer in a gap snaps to the nearer edge. The current chapter's title sits after the time ("4:12 / 18:40 · Black sand") and swaps when playback crosses into the next. Chapters come from `<track kind="chapters">` or a list.
- **The preview shows where you'll land.** A 176 × 99 frame (16:9, 8 px radius, a 1 px white hairline at 22% and a soft shadow) above a small glass label with the chapter name (12 px, 600) over the time (12 px, 74% white, tabular). It is centered on the pointer and follows it without easing, clamped 8 px inside the player so it never clips at the edges. Frames come from a storyboard: sprite sheets of 160 × 90 tiles taken every 2–10 s and a WebVTT file mapping each stretch to `sheet.jpg#xywh=x,y,w,h` (the format Video.js, Vidstack, Plyr, JW Player and Mux read). Without a storyboard, the label shows alone; never seek a hidden second video on every pointer move.
- **Buffered is information, quietly.** Draw the buffered range under the playhead (or the first one reaching each chapter) at 38% white, behind the played fill. Update it on `progress` and while playing. Never animate it.
- **The keyboard does everything, with an answer on screen.** The YouTube map below, on the player whenever focus is in it (and page-wide when it is the page's one player and nothing else has focus). Every key that changes something shows it: a side badge for seeks that adds up while presses keep coming, a center pulse for play and pause, a top pill for volume, speed and captions. Call `preventDefault()` for each key you handle (Space scrolls the page otherwise), never handle keys with ⌘, Ctrl or Alt held, never when focus is in a text field, and let Space press a focused button instead of toggling twice.
- **Controls hide only when nobody needs them.** After 2.5 s without movement while playing, fade the scrim, the bar and the cursor (`cursor: none`) out in 320 ms and sink the bar 8 px; bring them back in 160 ms on any pointer move over 3 px (a resting hand's jitter doesn't count), any key, or focus arriving. Never hide while paused, while scrubbing, while a menu is open, while the pointer is on the bar, or while keyboard focus is inside. Hide with `opacity` and `pointer-events: none` only: `display: none`, `visibility: hidden` or unmounting takes the controls out of the tab order, and keyboard users never get them back.
- **One icon at a time, in one place.** Play, pause and replay share one grid cell and trade places (160 ms, the leaving one shrinks to .7); the volume icon loses and gains its waves (level under 50% shows one wave, muted shows a cross) instead of swapping the whole glyph; full screen and exit trade the same way. Buttons are 36 px (44 px on touch), 20 px icons, a 12% white hover fill on `(hover: hover)` only, a .92 press, a 2 px white ring with a dark gap for keyboard focus.
- **Volume is a curve with a memory.** The slider position `p` maps to `media.volume = p²`: loudness follows the log of the gain, so a linear slider does all its work in the bottom fifth. Mute toggles `media.muted` and leaves `volume` alone; dragging to 0 mutes and remembers the last level; unmute, and ↑ while muted, return to it (at least 10%). Remember the level and the muted state per site. The slider opens beside the button on hover and on focus (`:focus-within`), 72 px wide; phones hide it (their hardware buttons own volume).
- **Speed is a short menu and two keys.** 0.5, 0.75, Normal, 1.25, 1.5, 1.75, 2, with a check on the current one, opening above the timeline (never over it) and aligned to the button; `<` and `>` step through the same list. Set `playbackRate` and `defaultPlaybackRate` (so a new source keeps it) with `preservesPitch` on. The button shows the speed ("1×", "1.5×") in a fixed 46 px so the row never shifts. Remember it only for long listening (courses, podcasts: `rememberRate`), never for films.
- **Captions sit above the controls, not under them.** Set the chosen track to `mode = "hidden"` (the browser loads cues but doesn't draw them) and draw the active cue yourself: centered, 5% from the bottom, white on 74% black with a .28em radius, `clamp(14px, 2.9cqi, 36px)` (container query units: the text scales with the player, not the window). While the controls show, lift it by the bar's height in 240 ms; drop it back in 320 ms when they hide. Remember the language. The CC button exists only when a captions or subtitles track does.
- **Full screen takes the player, not the video.** Call `requestFullscreen()` on the player's container so the custom controls, captions and menus come too; on iPhone only `video.webkitEnterFullscreen()` exists and the system's controls take over. Picture-in-picture uses `requestPictureInPicture()` where `document.pictureInPictureEnabled`, and the player shows a quiet "Playing in picture in picture" in its place.
- **Autoplay is muted, or it doesn't happen.** Browsers block unmuted autoplay (the promise rejects with `NotAllowedError`). Autoplaying video is `muted playsinline`; if `play()` is refused, mute and retry, and show "Tap to unmute". Never autoplay sound.
- **Touch is not a small mouse.** A tap on the picture shows or hides the controls instead of pausing; a double tap on the left or right third skips 10 s with the side badge; the timeline takes a thumb (32 px target) and only previews while dragging.
- **Every control has a name that follows its state.** "Play" / "Pause" / "Replay", "Mute" / "Unmute", "Full screen" / "Exit full screen", "Captions" with `aria-pressed`, "Playback speed, 1.5 times" with `aria-haspopup="menu"` and `aria-expanded`, the menu items `role="menuitemradio"` with `aria-checked`. The timeline is `role="slider"` with `aria-valuemin`, `aria-valuemax`, `aria-valuenow` (updated once a second, not every frame) and `aria-valuetext` in words with the chapter ("4 minutes 12 seconds of 18 minutes 40 seconds, Black sand"); the volume slider says "60%" or "Muted". `aria-keyshortcuts` on the buttons that have one.

## The look

The CSS file's defaults: white controls over an eased scrim (black from 64% at the bottom to nothing over 180 px, six stops, so no band shows where it starts); 13 px/500 text in tabular figures (the elapsed time right-aligned in a width reserved for the longest time, the duration at 62% white, so nothing in the row moves as digits change); 36 px buttons with 10 px radii; the 4 → 6 → 8 px timeline; glass for everything that floats over the picture (`rgb(24 24 27 / .72)`, a 24 px blur with 1.7 saturation, a 1 px inner hairline at 10% white): the preview label, the speed menu (152 px, 4 px padding, 12 px radius, 32 px items with 8 px radii) and the top pill; round 72 px and 112 px badges at 42% and 32% black with a 12 px blur for the center pulse and the side seeks; a 12 px player radius. Override `--mc-played` for a brand-colored fill and knob; leave the rest neutral.

## Keyboard and screen readers

| Key | Does | Feedback |
| --- | --- | --- |
| Space, K | Play / pause (Space on a focused button presses that button instead) | center pulse |
| J, L | Back / ahead 10 s | side badge, adds up |
| ←, → | Back / ahead 5 s (on the volume slider: volume) | side badge |
| ↑, ↓ | Volume ± 5% (↑ while muted: unmute to the last level) | top pill with a bar |
| M | Mute / unmute | top pill |
| C | Captions on / off | top pill with the language |
| F, I | Full screen, picture in picture | — |
| < , > | Slower / faster through the speed list | top pill "1.5×" |
| 0–9, Home, End | Jump to 0–90%, the start, the end | the fill glides |
| , and . (paused) | One frame back / ahead (1/30 s) | — |
| Tab | Through play, mute, the volume slider, time, captions, speed, picture in picture, full screen, after the timeline | the controls stay up |

- **One polite live region** says what the eye sees in the pill: "Speed 1.5 times", "Captions on". Play, pause, mute and seek are already said by the button's new name and the slider's new value; don't announce them twice.
- **The player is a region** (`role="region"`, `aria-label="Video player"` or the video's title), focusable by click (`tabindex="-1"`) so the keys work after clicking the picture.
- **Captions are `aria-hidden`.** They are for people who can't hear the audio, not for screen readers, which would read every cue over the soundtrack.

## Thumbnails and chapters

```bash
node <this-skill>/scripts/storyboard.mjs public/media/film.mp4 public/media/storyboard      # sheets + storyboard.vtt
node <this-skill>/scripts/storyboard.mjs --chapters chapters.txt public/media --duration 1120  # "m:ss Title" per line → chapters.vtt
```

- **Every 2 s under 2 minutes, 5 s under 30, 10 s above**, at 160 px wide (320 px for sharp previews on retina, at four times the bytes), 10 × 10 tiles per sheet. A 20-minute video is 240 frames in three sheets, well under 1 MB: load them on the first hover, not with the page.
- **Mux, Cloudflare Stream and Bunny** serve storyboards already (`https://image.mux.com/<id>/storyboard.vtt`); point `thumbnails` at theirs.
- **Chapters start at 0:00**, at least 10 s long, with short titles (they're shown at 12 px in the preview and after the time). Three to twelve per video.

## Reduced motion

Under `prefers-reduced-motion: reduce`: seeks, the menu, the preview and the bar don't move or scale; the controls still fade (opacity only); the OSD badges fade without the pulse; captions still lift above the controls, without moving there. Every state still changes. The progress bar keeps moving: it is information, not decoration.

## Workflow

### 1. Find what feels like a template

```bash
node <this-skill>/scripts/check-media-controls.mjs src
```

It lists custom players with no keyboard, videos with no captions track, controls hidden with `display: none` / `visibility: hidden` / an unmount or revealed only on `:hover`, autohide timers that ignore keyboard focus, seek bars that are a clickable `<div>` (or a slider with no `aria-valuenow` / `aria-valuetext`), icon buttons with no name or a name that doesn't follow the state, progress drawn from `timeupdate`, progress fills with `width` transitions, autoplay without `muted`, mute that sets the volume to 0, and page-wide shortcuts that scroll the page or fire while typing. `✗` is almost certainly a problem; `?` needs a look in context. `?` findings fold per file; `--all` lists each one. Read every finding before changing anything.

### 2. Write the player's sheet

For each player the user asked about, one line each: what it plays and how long (a 40 s demo needs no chapters; a 20 minute lesson does), its chapters, where the storyboard comes from, which captions tracks exist, whether it autoplays (then muted), whether the keys are page-wide (the one player on a watch page) or focus-only (a feed), which buttons it has (audio has no PiP, full screen or captions), whether speed is remembered, and where it sits (a dark page, a light card, a feed). Most players need about ten lines.

### 3. Bring in the runtime and the CSS, or set up the library

If the project uses Video.js, Vidstack, Media Chrome, Plyr or Mux Player, keep it and turn on what this sheet asks for: chapters and storyboard thumbnails (`<track kind="chapters">`, `thumbnails="storyboard.vtt"` / Video.js `vtt-thumbnails`), the keyboard plugin or `keyShortcuts`, `hideControlsOnMouseLeave`, captions above the controls; then compare its timings and states with the table above. For everything else, copy `scripts/media-controls.js` and `scripts/media-controls.css` into the project (e.g. `src/lib/`) so it doesn't depend on this skill being installed. The JS is one ES module with no dependencies (about 44 KB of commented source, 14 KB gzipped). Map `--mc-played`, `--mc-radius` and `--mc-font` to the design system; the rest stays neutral because it sits on video.

```html
<div class="mc">
  <video src="/media/film.mp4" controls preload="metadata" playsinline poster="/media/poster.jpg">
    <track kind="captions" src="/media/en.vtt" srclang="en" label="English">
    <track kind="chapters" src="/media/chapters.vtt" srclang="en">
  </video>
</div>
```

```js
import { player } from "./lib/media-controls.js";

const p = player(document.querySelector(".mc video"), {
  thumbnails: "/media/storyboard/storyboard.vtt",        // a URL, cues, or time => { src, x, y, w, h }
  keys: "page",                                          // the page's one player: keys work with nothing focused
  remember: "media-controls",                            // level, muted and captions language in localStorage
});
chapterList.onclick = e => p.seek(+e.target.dataset.start);   // the fill glides there
```

Keep `controls` on the `<video>` in the HTML: without JavaScript the browser's own controls stay; the runtime removes the attribute once its layer is in.

### 4. Wire it in React (and other frameworks)

The runtime owns the controls layer inside `.mc` and the media's event listeners. React renders the container, the `<video>` and its tracks, and creates the player once.

```jsx
import { player, storyboard } from "./lib/media-controls.js";

function Lesson({ src, chapters, vtt }) {
  const ref = useRef(null), api = useRef(null);
  useLayoutEffect(() => {
    api.current = player(ref.current, { chapters, thumbnails: vtt, label: "Lesson video" });
    return () => api.current.destroy();
  }, [src]);
  return (
    <div className="mc">
      <video ref={ref} src={src} controls preload="metadata" playsInline>
        <track kind="captions" src={`${src}.en.vtt`} srcLang="en" label="English" />
      </video>
    </div>
  );
}
```

- **Don't render controls from state** next to it, and don't put `controls`, `muted` or `playbackRate` in props that change: let the runtime own them, and call `api.current.rate(1.5)` or `.mute(true)` instead.
- **Chapters that load later** (from an API): call `api.current.refresh()` after `chapters` changes, or render `<track kind="chapters">` and the runtime rebuilds the segments when it loads.
- **Next.js / SSR:** the runtime touches `document` only inside `player()`; import it in a client component.
- **Vue and Svelte:** the same, with a template ref and `onMounted` / `onMount`, destroying on unmount.

### 5. Verify

- **Smoothness.** Play a long video and watch the knob on a wide window: it moves every frame, not in steps. In DevTools → Performance, a few seconds of playback shows one style write per frame on the fill and knob and no layout.
- **Seeking.** Click near the end of a chapter and right after a gap: the time lands where the pointer was. Click: the fill glides, the media is already there. Drag: playback pauses, the frame follows, release resumes. Scrub the glide (`document.getAnimations()`, pause, set `currentTime = 80`): half way, no jump at the end.
- **Preview.** Hover from the left edge to the right: the frame changes with the pointer, the chapter name swaps at each boundary, and the card never clips at either edge.
- **Keyboard only.** Tab to the player: the controls show and stay while focus is inside. Space, K, J, L, arrows, M, C, F, 0–9, < and > each do their thing once, show their feedback, and the page doesn't scroll. Typing a K in a text field elsewhere on the page does nothing to the video.
- **Autohide.** Play and leave the mouse still: after 2.5 s the controls and cursor fade; a nudge of 1–2 px doesn't wake them, a real move does. Open the speed menu and wait: they stay.
- **Volume.** Set 40%, mute, unmute: back to 40%. Drag to 0, then press ↑: back to the last level. Reload: same level.
- **Captions.** Turn them on with the controls showing: the cue sits above the bar; let the controls hide: the cue drops back down. Reload: still on.
- **Touch.** In device emulation (or a phone), a tap shows the controls instead of pausing, a double tap on the right third skips 10 s, the buttons are 44 px.
- **Reduced motion, screen reader.** Emulate reduced motion: everything still changes, nothing slides. With VoiceOver or NVDA, the timeline reads the time in words with the chapter, the buttons read their current action.
- **Run the checker again** and report what is fixed and what is left as `?` on purpose.

State what you could not check (Safari's `fastSeek` and picture in picture, an iPhone's full screen, a real screen reader, a slow network's stall spinner), rather than implying it was.

## Edge cases

- **Live streams** (`duration === Infinity`): no timeline or a DVR window (`seekable`), a "Live" pill that jumps to the edge, no chapters, no remaining time. The runtime draws nothing for an infinite duration; hide `.mc-timeline` and `.mc-time` for live.
- **Audio players and podcasts** never autohide and have no picture: `player(audioEl)` builds the bar in a card (`.mc-audio`) with the same timeline, chapters, speed (remember it, `rememberRate: true`) and keys. Skip-back 15 s / ahead 30 s buttons are the podcast convention; `skip(-15)` and `skip(30)` from your own buttons.
- **A feed of many videos:** `keys: "focus"` (the default) so arrows still scroll the feed; pause the others when one plays; preload `metadata` only, and storyboards on first hover.
- **Background and hero loops** without speech aren't players: `autoplay muted loop playsinline aria-hidden="true"`, no controls, and a visible pause button if they run longer than 5 s (WCAG 2.2.2).
- **Short demos under 30 s:** no chapters, no storyboard (the preview shows the time only), keys focus-only.
- **HLS and DASH** (hls.js, dash.js, Shaka): attach the library to the same `<video>` first, then `player()`. Buffered, `seekable` and text tracks come from the media element as usual; quality menus are the library's.
- **YouTube and Vimeo embeds** are iframes with their own players: this runtime doesn't reach inside. Use their player APIs, or host the file.
- **Document picture-in-picture** (Chrome 116+, `documentPictureInPicture.requestWindow()`) can carry the custom controls into the floating window; the plain `requestPictureInPicture()` shows the system's own.
- **Seek past the buffered range on a slow network** shows the frame only after it loads: the spinner waits 500 ms so fast seeks never flash it.
- **iPhone Safari** ignores `volume` (it's read-only there) and supports full screen on the video only, with the system's controls; the runtime hides the volume slider on coarse pointers.
- **Covers and tours:** `controls(true | false)` pins the controls, `controls(null)` hands them back to the idle timer; `preview(t)` shows the preview at a time, `osd.pill(html)` shows a pill.

## Runtime reference

```
player(media, opts) → controller          the controls layer over a <video> or <audio> inside .mc (created if missing)
  chapters      [{ start, title }] (or <track kind="chapters">)       thumbnails  VTT URL | cues [{ start, end, src, x, y, w, h }] | t => cue
  keys          "focus" (default) | "page" (also with nothing focused)   idle 2500 ms (0 = never hide)
  remember      localStorage key (default "media-controls"; false = nothing)   rememberRate false   rates RATES   curve 2
  label         the region's name ("Video player")
controller    play() · pause() · toggle() · seek(t, { glide }) · skip(dt) · rate(r) · stepRate(±1)
              volume(p?) · mute(on?) · captions(on?) · pip() · fullscreen() · menu(open?)
              controls(true | false | null) · preview(t) · hover(x | null) · osd.{ pulse, seek(dt), pill(html) }
              chapters() · chapterAt(t) · render() · refresh() · destroy() · root · media

storyboard(url) → Promise<cues>           fetch and parse a thumbnails VTT (sprite#xywh=…), resolved against its URL
parseVTT(text) → [{ start, end, text }]   formatTime(t, duration) → "4:05" / "1:02:09"   spokenTime(t) → "4 minutes 5 seconds"
swap(el, text, { duration, dir }) → Animation[]   in-place label swap        announce(text)   the shared polite live region
constants   EASE cubic-bezier(.65,0,.25,1) · OUT cubic-bezier(.23,1,.32,1) · IN cubic-bezier(.4,0,1,1)
            T (every duration above) · RATES [.5 … 2] · STEP { arrow: 5, jump: 10, volume: .05, frame: 1/30 } · CURVE 2 · ICONS
CSS hooks   .mc .mc-layer .mc-chrome .mc-scrim .mc-bar .mc-timeline .mc-track .mc-seg .mc-buf .mc-hov .mc-fill .mc-knob
            .mc-preview .mc-frame .mc-pv-text .mc-pv-title .mc-pv-time .mc-row .mc-btn .mc-play .mc-vol .mc-mute .mc-vslider
            .mc-time .mc-chapter .mc-cc .mc-rate .mc-pip .mc-fs .mc-menu .mc-item .mc-osd .mc-osd-pulse .mc-osd-seek .mc-osd-pill
            .mc-captions .mc-cue .mc-big .mc-spinner .mc-pip-note .mc-audio
            [data-paused] [data-ended] [data-controls] [data-idle] [data-preview] [data-scrubbing] [data-muted] [data-level]
            [data-captions] [data-menu] [data-waiting] [data-pip] [data-fullscreen] [data-fresh] [data-chapters] [data-thumbs]
            --mc-ink --mc-played --mc-rail --mc-buffered --mc-hovered --mc-glass --mc-glass-line --mc-radius --mc-text --mc-btn
            --mc-icon --mc-track --mc-track-on --mc-track-hover --mc-gap --mc-thumb-w --mc-font --mc-level --mc-bar-h

storyboard.mjs film.mp4 [outdir] [--every s] [--width 160] [--cols 10] [--rows 10] [--quality 4]
storyboard.mjs --chapters list.txt [outdir] [--duration s]
```

Needs the Web Animations API, `ResizeObserver` and container query units (Chrome 105, Safari 16, Firefox 110); `fastSeek` is used where it exists (Safari, Firefox).

## Checker reference

```
node scripts/check-media-controls.mjs [dirs…] [options]
  --only <rules>   comma separated: keyboard, captions, hidden-controls, seek-aria, labels, timeupdate,
                   progress-width, autoplay, mute-memory, shortcuts
  --json           machine-readable output
  --check          exit 1 when there are ✗ findings (CI, pre-commit)
  --all            list every ? finding instead of folding them per file
```

It reads JS/TS, JSX/TSX, Vue, Svelte, Astro, HTML and CSS/SCSS/Less, `<style>` blocks and styled-components, and skips `node_modules`, build folders, dot-folders, tests, fixtures, stories and minified bundles. It knows players built on Video.js, Plyr, Vidstack, Media Chrome, Mux Player, Shaka, react-player and this runtime (their keyboard and names are theirs), camera and screen previews (`srcObject`, no `src`: live, never captioned), decorative muted loops (`?`, not `✗`), markup built in JS strings (`?`), keyboard shortcuts in another file of the same package (`?`), and typing guards written as helpers (`isFormTarget(e)`). It is a regex heuristic, not a parser: it can't see controls a component library renders, tracks added at runtime from an API, or a keyboard handler bound by a framework directive it doesn't know. Confirm each finding in context.
