---
name: dimensional-icons
description: Make a consistent set of rendered 3D icons in the style of Airbnb's 2024–25 icon language (miniature, emoji-like product models with crisp edges, realistic textures and soft handcrafted realism, three-quarter view from the top left, soft studio light, warm natural tones) with an image model, and bring them to life in the UI. One prompt template, one approved style anchor passed as a reference to every later icon, then a zero-dependency cutout that turns the white background into a clean alpha (no white halo on dark), crops and re-centres every icon at the same optical size. A drop-in <dim-icon> web component plays the actions measured from Airbnb's tab icons on the PNG (a press that springs back, a float that sinks below rest and settles, a three-swing rattle, a hop, a slow rock, a turn), with a highlight sweep and a CSS contact shadow that stays on the floor, respects reduced motion, and can play a short pre-rendered image-to-video clip for richer motion (a lamp switching on, a fan spinning up). Includes a generator for your own OpenAI or Gemini key and a checker for icon lists, PNGs and markup. Use whenever asked for 3D icons, Airbnb-style icons, "dimensional", "skeuomorphic", "tactile", "claymorphic", "miniature" or "Pixar-like" icons, icons for a tab bar, a category rail, an empty state, onboarding, a feature or pricing card, a consistent icon set from an image model, icons that "come alive" or "react" when tapped, transparent PNG icons from generated images, removing a white background from icons, or animating a static icon.
---

# Dimensional icons

Generated icons fail as a set. Ask an image model for "a 3D icon of a lamp" and then "a 3D icon of a kettle" and you get two different cameras, two suns, two ideas of plastic, one on white and one on grey, one filling the frame and one floating small. Put them in a tab bar and the set falls apart; put them on a dark background and each one wears a white halo from a background removal tool. And they don't move, while the icons people want to copy (Airbnb's house whose door opens, its bell that presses and rings) act out something real when you touch them.

This skill fixes the set first and the motion second: **one object per icon, one prompt, one approved anchor every icon is generated against, one cutout that lines them up, and one small real action when it's touched.**

## The look

These are the traits to hold every icon to. They come from Airbnb's own icons (the `orthographic-images` on airbnb.com and the Lava animation frames its app plays) and from the set Batuhan approved.

| Trait | The rule |
| --- | --- |
| Object | One real, physical object a person could hold, chosen for meaning. A miniature product model, not a symbol, a scene or a character |
| View | Three-quarter front-left, slightly from above; the same angle on every icon. Flat things (a calculator, a card) tilt back the same way |
| Proportions | Slightly chunky, miniature: thick walls, big knobs and buttons, softly rounded edges, nothing spindly |
| Material | Matte plastic, brushed aluminium, ceramic, leather, wood: whatever the real object is made of, with realistic texture and gentle gloss. Never glossy toy plastic |
| Colour | Warm, natural, mostly neutral (cream, warm grey, aluminium) with at most one accent (an orange key, a red second hand, a tan leather body) |
| Light | Soft neutral studio light from the top left; subtle shadows; gentle highlights |
| Background | Clean white when generated; transparent after the cutout. The model's faint contact shading survives as a soft translucent shadow |
| Detail | Hyper-detailed but quiet: knurling, grilles, stitching, seams. No text, lettering, numbers on keys, logos or brand names, ever |
| Motion | One real action per icon, 0.8–1.7 s, rigid like a real object: no squash and stretch, at most one overshoot. Select holds an end state; tap returns to rest |

## The prompt

Every icon uses Batuhan's template. Replace `[OBJECT]` with the object, in 2–8 plain words ("small adjustable desk lamp", "pocket calculator"):

> A highly detailed 3D isometric icon of a [OBJECT], inspired by a Dieter Rams Braun design. Style: Airbnb 2024 icon language — miniature diorama / emoji-like object with crisp edges, realistic textures, and soft handcrafted realism; slightly chunky miniature proportions with softly rounded edges. Material: a mix of matte plastic, brushed aluminum, ceramic or leather depending on the original object. View: three-quarter front-left isometric view with a slight top-down angle. Lighting: soft neutral studio lighting from the top-left with subtle shadows and gentle gloss highlights. Color palette: warm, natural tones with subtle gradients and no harsh contrasts. Background: clean white, no drop shadow or noise. Mood: minimal, charming, utilitarian, premium. Rendering: hyper-detailed, photorealistic object with depth and tactility, like a designer lifestyle emoji or miniature product model. No text, no lettering, no logos or brand names anywhere on the object.

When the style anchor (or any reference picture) is attached, add:

> The reference picture shows only the rendering style, lighting and finish to match; the object itself must be a [OBJECT], not the object in the reference.

Without that sentence, a model shown a camera and asked for a clock draws a camera. When the user has a photo of the real object (their product, their building), attach it too and add the replication line:

> Optional add-on for replication: Use the attached photo as a reference for proportions and layout. Do not copy exactly — reinterpret it in the Airbnb icon aesthetic.

`scripts/generate-icons.mjs` writes these for you; `--dry-run` prints every prompt and request.

## One charming object

Most of the quality is decided before any generation, in choosing the object.

- **The thing, not the idea.** Name the physical object a person would use for what the icon means: "Services" is a hotel bell, "Saved" a bookmark-shaped luggage tag, "Messages" a desk telephone, "Settings" a small toolbox. If the object needs a label to be understood, choose a different one.
- **Product, not symbol.** A real object made with care (Braun, Muji, Leica) beats an abstract shape. No arrows, check marks, gears floating in space, people or scenes.
- **One object.** "A kettle and a cup" makes two small things; "a kettle" makes one icon. Context goes into the object's own details: a lit window, a tag on a suitcase.
- **Chunky and compact.** Prefer the compact version of the object (a small desk fan, not a standing fan; a pocket calculator, not a desktop one), so it fills a square and reads at 48 px.
- **Distinct silhouettes.** In a set, no two icons should share a silhouette: a radio and a toaster are both rounded boxes, so one of them needs its handle or antenna to read.
- **Something that can act.** Prefer objects with an action the icon can play: a lamp that switches on, a bell that presses, a fan that spins, a lid that lifts.

## Workflow

### 1. Plan the set

Write the list as `icons.json`: a `name` (the file name) and an `object` for each icon, and the object for the anchor. Run `node <this-skill>/scripts/check-dimensional-icons.mjs icons.json`: it flags names that aren't file-safe, objects that ask for text or a brand, two objects or a scene, and style words that fight the template.

### 2. Make the style anchor, and get it approved

```bash
OPENAI_API_KEY=… node <this-skill>/scripts/generate-icons.mjs icons.json --out icons/ --anchor-only
```

The anchor is one icon generated from the template alone (no reference). It decides the angle, light, materials and palette of the whole set, so show it to the user and regenerate it until it's right. Pick an object with several materials and a clear three-quarter read (a camera works well). Don't move on until the anchor is approved.

### 3. Generate the set against the anchor

```bash
node <this-skill>/scripts/generate-icons.mjs icons.json --out icons/          # every icon, the anchor as reference
node <this-skill>/scripts/generate-icons.mjs icons.json --out icons/ --only clock,radio
```

Every icon is generated with the anchor attached and the reference sentence added. If an object keeps coming back looking like the anchor's object, give that icon a different, approved icon as its reference (`"ref": "icons/kettle.png"` in its entry; one fallback reference for the whole set at most). Raw PNGs go to `icons/raw/`, cut-out ones to `icons/`. On a machine where you generate pictures through another tool, use the same prompt and pass the anchor as its reference, then run step 4 yourself.

### 4. Cut out, crop and line up

```bash
node <this-skill>/scripts/cutout.mjs icons/raw/*.png --out icons/ --preview
```

`generate-icons.mjs` already does this; run it yourself for pictures from elsewhere. Every icon comes out 1024² with 10% padding, centred on the object, at the same optical size; `--preview` writes `<name>.check.png` showing it on white, mid grey and near-black.

### 5. Review the set

Run the checker over the folder (`check-dimensional-icons.mjs icons/`), then look at the sheet and the `.check.png` files, and for each icon:

- **The right object.** It is the object you asked for, not the anchor's object or a cousin of it (a clock that is really a camera with a dial).
- **No text.** No letters, numbers, logos or brand names anywhere: on keys, dials, screens, labels, tags. Models slip numbers onto calculator keys and clock faces; regenerate, or accept plain symbols only if the user wants them.
- **Same view, light and finish** as the anchor: three-quarter from the front left, light from the top left, the same materials and warmth. One icon from a different camera breaks the row.
- **Clean on dark.** On the near-black panel, no white rim, no grey box, no holes in pale parts; the faint contact shadow under the object and nothing else.
- **Reads at 48 px.** Scale the sheet down: every silhouette is still recognisable and distinct from its neighbours.
- **Same size.** Side by side, none looks bigger or smaller than the rest (the cutout's optical size handles most of it; regenerate one that is framed very differently).

Regenerate what fails; a picture costs a cent or two, a wrong one costs the set.

### 6. Animate it

```html
<script type="module">import { define } from "/lib/dimensional-icons.js"; define();</script>

<button class="tab" aria-selected="false"><dim-icon src="/icons/bell.png" motion="press" aria-hidden="true"></dim-icon>Services</button>
<button class="tab" aria-selected="true"><dim-icon src="/icons/lamp.png" clip="/icons/lamp.webm" clip-on="select" selected aria-hidden="true"></dim-icon>Nights</button>
```

```js
tab.addEventListener("click", () => {
  tabs.forEach(t => { const on = t === tab; t.setAttribute("aria-selected", on); t.querySelector("dim-icon").selected = on; });
});
button.addEventListener("click", () => button.querySelector("dim-icon").play());   // the tap motion
```

Copy `scripts/dimensional-icons.js` into the project; it is one ES module with no dependencies. The PNG moves as one rigid object, a highlight sweeps across it inside its own silhouette, and a contact shadow drawn in CSS stays on the floor: it shrinks and fades when the object lifts and darkens when it's pressed. Choose the motion by what the object does:

| Motion | What happens | Timing (measured from Airbnb's tab icons) | Fits |
| --- | --- | --- | --- |
| `press` | Dips 3% and shrinks to .97 in 110 ms, springs back just past rest, with a highlight sweep | 900 ms | Bells, buttons, cameras, calculators, anything you push |
| `float` | Rises ~8% in 330 ms, sinks ~3.5% below rest by 760 ms, settles | 1300 ms | Balloons, lamps, anything light |
| `hop` | Lifts 7% and lands with a small settle | 800 ms | Kettles, suitcases, boxes with lids |
| `rattle` | Three swings about its base, 6° decaying | 800 ms | Alarm clocks, bells ringing, phones |
| `rock` | A slow ±2° rock | 1700 ms | Idle attention, radios, heavy things |
| `sway` | A pendulum sway from the base, 4° decaying | 1100 ms | Plants, flags, hanging things |
| `turn` | Turns from three-quarter to facing you, no overshoot, with a highlight sweep (a PNG can only hint a turn) | 850 ms | Select on houses and buildings |
| `bob` | A 2% hover, looping | 3200 ms per loop | `idle` only, one icon per screen |

`press`, `float`, `rock` and `turn` follow clips measured frame by frame from Airbnb's own tab icons; the others are this skill's choices in the same feel. Tap plays `motion` (default `press`); select plays `select-motion` (default `turn`) or the clip; `idle="bob"` loops.

**Motion rules.** One action per icon, the object's own. Rigid parts with weight: no squash and stretch, no scale pops beyond the press's .97, at most one overshoot. Tap returns to rest; select holds its end (a lit lamp stays lit). Idle motion is for one icon at a time (a new section, an empty state), never a whole row. Under reduced motion nothing moves: tap does nothing visible, select shows its end state at once.

### 7. Richer motion (optional): image-to-video

A PNG can't switch a lamp on or spin a fan. For the two or three icons where it would really sell, generate a short clip from the icon with an image-to-video model that takes a first frame (any of them: Veo, Kling, Runway, Luma, Sora; here, `blob media video --first`):

1. **First frame.** The raw icon on white, padded to the model's aspect ratio (16:9 usually) with the object at about 80% of the height, centred.
2. **Prompt.** A static product shot; name the one part that moves and how; say that everything else keeps its exact shape; lock the camera. "A static product shot on a plain white studio background. The small desk fan from the picture switches on: only its blades start to spin behind the grille, slowly at first, then faster. The fan body, grille, stand and knob stay perfectly still and keep their exact shape. Locked-off camera, no camera movement, no zoom, no new objects, no text." Ask for 5 s, silent.
3. **Accept only perfect clips.** Look at frames across the whole clip: nothing outside the moving part may drift, morph, shimmer or change texture (a speaker grille whose dots "boil" fails), the silhouette must hold (it should overlap the first frame almost exactly), and the action must read at icon size. A subtle action (a dial turning a quarter) usually isn't worth a clip. When in doubt, use the PNG motion.
4. **Cut it out and line it up.** `node <this-skill>/scripts/cutout.mjs clips/lamp.mp4 --out icons/ --trim 0,3.2` blends it up to 60 fps, cuts out every frame with the first frame's crop (so it lines up with the PNG) and writes `lamp.webm` with alpha.
5. **Wire it.** `<dim-icon src="lamp.png" clip="lamp.webm" clip-on="select">`: the clip plays over the PNG and, for select, holds its last frame (the lit lamp) while selected. Safari can't play WebM with alpha: there the icon falls back to its PNG motion. For Safari too, export an MP4 on the exact page colour, or HEVC with alpha.

### 8. Verify

- Run the checker on the icon folder and the code that uses `<dim-icon>`.
- Look at every icon on white and near-black at 1024 and at 48 px.
- Tap and select each icon in the browser: the motion lands in its time, the shadow stays on the floor, nothing snaps. With a clip, the first and last frames line up with the PNG (no jump in position or size when it swaps).
- Emulate `prefers-reduced-motion: reduce` (DevTools → Rendering): no motion, and selected states still show.
- State what you couldn't check (Safari, a real phone, a screen reader).

## Edge cases

- **The model adds text or numbers anyway** (calculator keys, clock numerals, a brand on a camera). Regenerate with the same prompt; if it persists, name the plain alternative in the object ("calculator with blank round keys", "clock face with tick marks only").
- **The anchor's object leaks into an icon.** Make sure the reference sentence is in the prompt; then use another approved icon as that icon's reference.
- **A white or very pale object.** The cutout separates it by shape, not colour, and keeps pale rims; check the dark preview for nibbled edges and regenerate if a pale part touches a big white area with no edge between them.
- **Holes** (a handle's opening, the space under a lamp's arm) become transparent when they are big and flat white with a clear edge round them; a highlight is kept.
- **A transparent background from the API** (`--transparent`): the cutout leaves the alpha alone and only crops and centres. Check the edges anyway; some models leave a light fringe.
- **Brand icons.** A brand's real product (their speaker, their building) works with the replication line and a photo; a logo never goes on the object.
- **Small sizes.** At 24–32 px fine detail turns to noise: ship 2× and 3× PNGs and, if an icon only works large, choose a simpler object.
- **Clips need range requests.** The browser seeks a clip (to show a selected icon's lit last frame under reduced motion, or for `seek()`) only when the server answers HTTP range requests; every static host and CDN does, a hand-rolled dev server may not, and then the clip shows its first frame.
- **Many icons on a page.** `<dim-icon>` is cheap (one PNG, transforms, one optional video); clips load only when they're set. Don't put clips on a row of twenty.
- **Dark mode.** The icons stay the same; the contact shadow is subtle on dark, which is correct. Don't add a glow or outline.
- **Existing artwork.** Match the style, never another product's icons: don't prompt for Airbnb's house or bell.

## Runtime reference

```
define(tag = "dim-icon")
<dim-icon src motion select-motion idle clip clip-on selected label shadow>
  src            the transparent PNG (also the first and last frame of any clip)
  motion         tap motion: press (default) | float | hop | rattle | rock | sway | turn
  select-motion  motion when selected turns on (default turn), unless the clip plays on select
  idle           loop a motion (bob by default) until removed
  clip           a pre-rendered clip of the icon (WebM with alpha), played over the PNG
  clip-on        tap (default) | select: when the clip plays; on select it holds its last frame
  selected       plays select / deselect when it changes
  label          role="img" + aria-label (use aria-hidden="true" when the text beside it says it)
  shadow="none"  no CSS contact shadow
  floor="x y w"  where the object stands, as fractions of the icon (measured from the PNG unless set; set it for cross-origin PNGs)
el.play("tap" | "select" | "deselect" | motion) → Promise   resolves when it lands
el.seek(motion | "clip", ms) → Promise                    that exact moment, paused (recordings, tests)
el.selected = true | false
MOTIONS, DURATION, EASE, pose(motion, ms)
```

## Script reference

```
node scripts/generate-icons.mjs icons.json [--out dir] [--anchor-only] [--only a,b] [--provider openai|gemini]
                                [--model id] [--quality high] [--transparent] [--no-cutout] [--dry-run]
  OpenAI Images (gpt-image-2.6-sunburst by default): /v1/images/generations, or /v1/images/edits with the
  anchor as image[]. Gemini (gemini-nano-banana-3 by default): the Interactions API with the anchor as an
  image block. Keys from OPENAI_API_KEY / GEMINI_API_KEY, never printed; OPENAI_BASE_URL / GEMINI_BASE_URL
  for gateways. Writes raw/<name>.png and the cut-out <name>.png.

node scripts/cutout.mjs <png… | clip.mp4> [--out dir] [--size 1024] [--pad 0.1] [--no-shadow] [--preview]
                        [--trim start,end] [--fps 60]
  white background → alpha with an unmixed rim (no halo), contact shading kept as translucent black,
  holes opened, crop, optical size, centre; clips → WebM with alpha, crop locked to the first frame.

node scripts/check-dimensional-icons.mjs [icons.json | pngs | dirs…] [--json] [--check]
  lists: file-safe unique names, one object, no text/logo/brand asks, no style words, refs that exist,
  one anchor (one fallback at most). PNGs: square, ≥ 512, transparent, not touching the edge, halo,
  centred, same fill as the set. Markup: <dim-icon> without src or label, unknown motions, WebM clips
  (Safari), more than one idle icon per file.
```
