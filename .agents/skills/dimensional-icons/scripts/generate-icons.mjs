#!/usr/bin/env node
// generate-icons.mjs — generate a set of dimensional icons with an image model, with your own API key,
// from one prompt template and one approved style anchor, then cut each one out (cutout.mjs).
// Zero npm dependencies: Node 22+ (global fetch, FormData, Blob).
//
//   node generate-icons.mjs icons.json --out icons/ --anchor-only        1. make the style anchor, then stop
//   node generate-icons.mjs icons.json --out icons/                      2. every icon, with the approved anchor as reference
//   node generate-icons.mjs icons.json --out icons/ --only lamp,fan       regenerate some
//   node generate-icons.mjs icons.json --dry-run                          print prompts and request shapes, call nothing
//
// --provider openai|gemini   default: openai if OPENAI_API_KEY is set, else gemini if GEMINI_API_KEY is set
// --model ID                 openai: gpt-image-2.6-sunburst (default); gemini: gemini-nano-banana-3 (default)
// --quality high             openai: low | medium | high (default) | xhigh
// --transparent              ask the model for a transparent background (both providers support it on their
//                            current models) instead of white; cutout still crops and centres
// --no-cutout                keep only the raw PNGs
//
// icons.json:
//   { "anchor": "anchor.png",                       the approved style anchor (made by --anchor-only if missing)
//     "anchorObject": "compact film camera",        what the anchor shows (the first icon if omitted)
//     "icons": [ { "name": "lamp", "object": "minimal desk lamp" },
//                { "name": "fan", "object": "small desk fan", "photo": "refs/fan.jpg" },   a photo for proportions
//                { "name": "clock", "object": "square alarm clock", "ref": "kettle.png" } ] }   a different style ref
//
// The key is read from OPENAI_API_KEY or GEMINI_API_KEY and never printed or written anywhere.
// OPENAI_BASE_URL and GEMINI_BASE_URL point it at a proxy or a compatible gateway.
import { readFileSync, writeFileSync, mkdirSync, existsSync } from "node:fs";
import { basename, dirname, extname, join, resolve } from "node:path";
import { cutout, fit, decodePNG, encodePNG, haloScore } from "./cutout.mjs";

/* Batuhan's prompt. [OBJECT] is the icon's object; the last sentence keeps a reference from leaking its
   object into the new icon (without it, a clock made with a camera as reference came back a camera). */
export const TEMPLATE = `A highly detailed 3D isometric icon of a [OBJECT], inspired by a Dieter Rams Braun design. Style: Airbnb 2024 icon language — miniature diorama / emoji-like object with crisp edges, realistic textures, and soft handcrafted realism; slightly chunky miniature proportions with softly rounded edges. Material: a mix of matte plastic, brushed aluminum, ceramic or leather depending on the original object. View: three-quarter front-left isometric view with a slight top-down angle. Lighting: soft neutral studio lighting from the top-left with subtle shadows and gentle gloss highlights. Color palette: warm, natural tones with subtle gradients and no harsh contrasts. Background: [BACKGROUND]. Mood: minimal, charming, utilitarian, premium. Rendering: hyper-detailed, photorealistic object with depth and tactility, like a designer lifestyle emoji or miniature product model. No text, no lettering, no logos or brand names anywhere on the object.`;
export const REF_LINE = `The reference picture shows only the rendering style, lighting and finish to match; the object itself must be a [OBJECT], not the object in the reference.`;
export const PHOTO_LINE = `Optional add-on for replication: Use the attached photo as a reference for proportions and layout. Do not copy exactly — reinterpret it in the Airbnb icon aesthetic.`;
export function prompt({ object, photo, ref, transparent }) {
  let p = TEMPLATE.replaceAll("[OBJECT]", object).replace("[BACKGROUND]", transparent ? "transparent, no drop shadow or noise" : "clean white, no drop shadow or noise");
  if (ref) p += " " + REF_LINE.replaceAll("[OBJECT]", object);
  if (photo) p += " " + PHOTO_LINE.replaceAll("[OBJECT]", object);
  return p;
}

/* ---------- providers (request shapes follow the official API references, checked December 2026) ---------- */
const OPENAI_BASE = (process.env.OPENAI_BASE_URL ?? "https://api.openai.com/v1").replace(/\/$/, ""), GEMINI_BASE = (process.env.GEMINI_BASE_URL ?? "https://generativelanguage.googleapis.com/v1beta").replace(/\/$/, "");
const mime = f => ({ ".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".webp": "image/webp" })[extname(f).toLowerCase()] ?? "image/png";
const PROVIDERS = {
  /* OpenAI Images: POST /v1/images/generations (JSON) without references; POST /v1/images/edits
     (multipart, repeated image[] fields, up to 16) with them. The image comes back in data[0].b64_json. */
  openai: {
    env: "OPENAI_API_KEY", model: "gpt-image-2.6-sunburst",
    request({ text, images, model, quality, transparent }) {
      const common = { model, prompt: text, size: "1024x1024", quality, background: transparent ? "transparent" : "opaque", output_format: "png", n: 1 };
      if (!images.length) return { url: `${OPENAI_BASE}/images/generations`, json: common };
      const form = new FormData();
      for (const [k, v] of Object.entries(common)) form.append(k, String(v));
      for (const f of images) form.append("image[]", new Blob([readFileSync(f)], { type: mime(f) }), basename(f));
      return { url: `${OPENAI_BASE}/images/edits`, form, describe: { ...common, "image[]": images.map(f => basename(f)) } };
    },
    headers: key => ({ Authorization: `Bearer ${key}` }),
    read: j => j?.data?.[0]?.b64_json,
  },
  /* Gemini: the Interactions API (POST /v1beta/interactions). Text and reference images go in `input` as
     blocks; the picture comes back as an image block in the model_output step. */
  gemini: {
    env: "GEMINI_API_KEY", model: "gemini-nano-banana-3",
    request({ text, images, model, transparent }) {
      const json = { model, input: [{ type: "text", text }, ...images.map(f => ({ type: "image", mime_type: mime(f), data: readFileSync(f).toString("base64") }))],
        response_format: { type: "image", mime_type: "image/png", aspect_ratio: "1:1", image_size: "1K", ...(transparent ? { background: "transparent" } : {}) } };
      return { url: `${GEMINI_BASE}/interactions`, json, describe: { ...json, input: json.input.map(b => b.type === "image" ? { ...b, data: `<${b.data.length} base64 chars>` } : b) } };
    },
    headers: key => ({ "x-goog-api-key": key, "Api-Revision": "2026-05-20" }),
    read: j => j?.steps?.find(s => s.type === "model_output")?.content?.find(c => c.type === "image")?.data,
  },
};

async function call(provider, key, req) {
  const res = await fetch(req.url, { method: "POST", headers: { ...provider.headers(key), ...(req.json ? { "Content-Type": "application/json" } : {}) }, body: req.json ? JSON.stringify(req.json) : req.form });
  const body = await res.text(); let j; try { j = JSON.parse(body); } catch { j = null; }
  if (!res.ok) throw new Error(`${res.status} ${j?.error?.message ?? body.slice(0, 300)}`.replaceAll(key, "[key]"));
  const b64 = provider.read(j); if (!b64) throw new Error("the response had no image (the model may have refused or answered in text)");
  return Buffer.from(b64, "base64");
}

/* ---------- CLI ---------- */
const isMain = process.argv[1] && resolve(process.argv[1]) === resolve(new URL(import.meta.url).pathname);
if (isMain) {
  const argv = process.argv.slice(2), opt = { out: null, provider: null, model: null, quality: "high", transparent: false, cutout: true, only: null, anchorOnly: false, dry: false };
  let file = null;
  for (let i = 0; i < argv.length; i++) { const a = argv[i];
    if (a === "--out") opt.out = argv[++i]; else if (a === "--provider") opt.provider = argv[++i]; else if (a === "--model") opt.model = argv[++i]; else if (a === "--quality") opt.quality = argv[++i];
    else if (a === "--transparent") opt.transparent = true; else if (a === "--no-cutout") opt.cutout = false; else if (a === "--only") opt.only = argv[++i].split(",");
    else if (a === "--anchor-only") opt.anchorOnly = true; else if (a === "--dry-run") opt.dry = true; else if (a.startsWith("--")) { console.error(`unknown option ${a}`); process.exit(2); } else file = a; }
  if (!file) { console.error("usage: node generate-icons.mjs icons.json --out icons/ [--anchor-only] [--provider openai|gemini] [--only a,b] [--dry-run]"); process.exit(2); }
  const set = JSON.parse(readFileSync(file, "utf8")), base = dirname(resolve(file)), out = resolve(opt.out ?? base), raw = join(out, "raw");
  const at = p => p && resolve(base, p);
  const pname = opt.provider ?? (process.env.OPENAI_API_KEY ? "openai" : process.env.GEMINI_API_KEY ? "gemini" : "openai"), provider = PROVIDERS[pname];
  if (!provider) { console.error(`--provider must be ${Object.keys(PROVIDERS).join(" or ")}`); process.exit(2); }
  const key = process.env[provider.env];
  if (!key && !opt.dry) { console.error(`set ${provider.env} to your own ${pname} API key (it is read from the environment and never printed), or pass --dry-run`); process.exit(2); }
  const model = opt.model ?? provider.model, anchor = at(set.anchor ?? "anchor.png");
  if (!set.icons?.length || set.icons.some(i => !i.name || !i.object)) { console.error("icons.json: { icons: [{ name, object }, …] }"); process.exit(2); }
  mkdirSync(raw, { recursive: true });

  const jobs = [];
  if (opt.anchorOnly || !existsSync(anchor)) {
    const object = set.anchorObject ?? set.icons[0].object;
    jobs.push({ name: basename(anchor, extname(anchor)), object, images: [], file: anchor, isAnchor: true });
    if (!opt.anchorOnly && !opt.dry) console.log(`no anchor at ${anchor}: making it first. Look at it, and rerun once you approve it (delete it to make another).`);
  } else {
    for (const ic of set.icons) if (!opt.only || opt.only.includes(ic.name)) {
      const ref = at(ic.ref) ?? anchor, photo = at(ic.photo);
      jobs.push({ name: ic.name, object: ic.object, ref, photo, images: [ref, ...(photo ? [photo] : [])], file: join(raw, `${ic.name}.png`) });
    }
  }
  let failed = 0;
  for (const j of jobs) {
    const text = prompt({ object: j.object, ref: !j.isAnchor, photo: j.photo, transparent: opt.transparent });
    const req = provider.request({ text, images: j.images.filter(Boolean), model, quality: opt.quality, transparent: opt.transparent });
    if (opt.dry) { console.log(`\n## ${j.name} → ${j.file}\nPOST ${req.url}\n${JSON.stringify(req.describe ?? req.json, null, 1)}`); continue; }
    try {
      const t0 = Date.now(), png = await call(provider, key, req); writeFileSync(j.file, png);
      let note = "";
      if (opt.cutout && !j.isAnchor) { const fitted = fit(cutout(decodePNG(png))); writeFileSync(join(out, `${j.name}.png`), encodePNG(fitted)); note = `, cut out → ${join(out, j.name)}.png (halo ${haloScore(fitted).toFixed(1)})`; }
      console.log(`✓ ${j.file}${note} (${((Date.now() - t0) / 1000).toFixed(0)} s)`);
    } catch (e) { failed++; console.error(`✗ ${j.name}: ${e.message}`); }
    if (j.isAnchor && !opt.dry) { console.log(`\nApprove ${j.file} before making the set: same angle, light, materials and white background you want on every icon.`); break; }
  }
  process.exit(failed ? 1 : 0);
}
