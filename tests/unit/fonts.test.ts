import { readFileSync, readdirSync } from "node:fs";
import { join } from "node:path";
import { brotliDecompressSync } from "node:zlib";
import { describe, expect, it } from "vitest";

// Helix Mono as src/web/fonts.ts ships it: only the faces the CSS asks for,
// each cut to the characters the app writes. A weight the faces can't reach
// would be synthesized, and a character a face lacks falls back to the
// system monospace, so either fails here until the face (or the cut's
// ranges, fonts.ts) is added.

const ROOT = join(__dirname, "../..");
const FONTS = join(ROOT, "src/web/fonts/helix-mono");
const declared = readFileSync(join(ROOT, "src/web/fonts.ts"), "utf8");
const faces = [
  ...declared.matchAll(
    /path: "\.\/fonts\/helix-mono\/([\w-]+\.woff2)",\s*weight: "(\d+)",\s*style: "(\w+)"/g,
  ),
].map(([, file, weight, style]) => ({ file, weight: Number(weight), style }));
const files = (dir: string): string[] =>
  readdirSync(dir, { withFileTypes: true }).flatMap((e) =>
    e.isDirectory() ? files(join(dir, e.name)) : [join(dir, e.name)],
  );
// Each source's text, a stylesheet's escapes (`content: "\258D"`) written
// out as the characters they draw.
const sources = ["src/web", "src/shared", "src/app"]
  .flatMap((d) => files(join(ROOT, d)))
  .filter((f) => /\.(tsx?|css)$/.test(f))
  .map((f) => {
    const text = readFileSync(f, "utf8");
    return f.endsWith(".css")
      ? text.replace(/\\([0-9a-fA-F]{1,6})\s?/g, (_, hex: string) =>
          String.fromCodePoint(parseInt(hex, 16)),
        )
      : text;
  });

/** The code points a WOFF2 file's cmap maps to a glyph. */
function woff2Coverage(file: string): Set<number> {
  const bytes = readFileSync(file);
  expect(bytes.toString("latin1", 0, 4)).toBe("wOF2");
  const numTables = bytes.readUInt16BE(12),
    compressed = bytes.readUInt32BE(20);
  let at = 48;
  const base128 = () => {
    let n = 0;
    for (;;) {
      const b = bytes[at++]!;
      n = n * 128 + (b & 0x7f);
      if (!(b & 0x80)) return n;
    }
  };
  // The table directory: each table's length in the one Brotli stream after
  // it, where the tables follow one another in this order.
  const tables = [...Array(numTables)].map(() => {
    const flags = bytes[at++]!,
      known = flags & 0x3f,
      transform = flags >> 6;
    if (known === 63) at += 4;
    const length = base128(),
      // glyf (10) and loca (11) are transformed at version 0, others above it.
      transformed =
        known === 10 || known === 11 ? transform === 0 : transform !== 0;
    return { cmap: known === 0, length: transformed ? base128() : length };
  });
  const data = brotliDecompressSync(bytes.subarray(at, at + compressed));
  const start = tables
    .slice(
      0,
      tables.findIndex((t) => t.cmap),
    )
    .reduce((n, t) => n + t.length, 0);
  const cmap = data.subarray(start);
  const covered = new Set<number>();
  for (let i = 0; i < cmap.readUInt16BE(2); i++) {
    const sub = cmap.subarray(cmap.readUInt32BE(8 + i * 8)),
      format = sub.readUInt16BE(0);
    if (format === 12)
      for (let g = 0; g < sub.readUInt32BE(12); g++)
        for (
          let c = sub.readUInt32BE(16 + g * 12);
          c <= sub.readUInt32BE(20 + g * 12);
          c++
        )
          covered.add(c);
    if (format !== 4) continue;
    const segments = sub.readUInt16BE(6) / 2,
      ends = 14,
      starts = ends + segments * 2 + 2,
      deltas = starts + segments * 2,
      ranges = deltas + segments * 2;
    for (let s = 0; s < segments; s++) {
      const first = sub.readUInt16BE(starts + s * 2),
        end = sub.readUInt16BE(ends + s * 2),
        delta = sub.readUInt16BE(deltas + s * 2),
        range = sub.readUInt16BE(ranges + s * 2);
      for (let c = first; c <= end && c !== 0xffff; c++) {
        // With a range offset, the glyph is read from the glyph id array
        // (0: none); either way the delta is added to it.
        const raw = range
          ? sub.readUInt16BE(ranges + s * 2 + range + (c - first) * 2)
          : c;
        if ((!range || raw) && (raw + delta) & 0xffff) covered.add(c);
      }
    }
  }
  return covered;
}

describe("Helix Mono", () => {
  it("ships every face fonts.ts declares, and no other", () => {
    expect(faces.map((f) => f.file).sort()).toEqual(
      readdirSync(FONTS)
        .filter((f) => f.endsWith(".woff2"))
        .sort(),
    );
    expect(faces.map((f) => `${f.weight} ${f.style}`)).toEqual([
      "400 normal",
      "400 italic",
      "500 normal",
      "600 normal",
      "700 normal",
    ]);
  });

  it("has a face within 50 of every weight the CSS asks for", () => {
    const weights = new Set(
      sources.flatMap((s) =>
        [...s.matchAll(/font-weight:\s*(\d+)|fontWeight:\s*(\d+)/g)].map((m) =>
          Number(m[1] ?? m[2]),
        ),
      ),
    );
    expect(weights.size).toBeGreaterThan(0);
    for (const w of weights)
      expect(
        faces.some((f) => f.style === "normal" && Math.abs(f.weight - w) <= 50),
        `font-weight ${w}`,
      ).toBe(true);
  });

  it("has a glyph in every face for each character the app writes", () => {
    // In regular expressions and a doc comment's example, never shown; ↵,
    // which Helix Mono never had (the system monospace draws it); and the
    // word joiner, which draws nothing.
    const NOT_SHOWN = new Set(["σ", "ς", "\u202e", "\u036f", "↵", "\u2060"]);
    const written = new Set(
      sources.flatMap((s) =>
        [...s].filter((ch) => ch.codePointAt(0)! > 0x7e && !NOT_SHOWN.has(ch)),
      ),
    );
    for (let c = 0x20; c <= 0x7e; c++) written.add(String.fromCodePoint(c));
    for (const face of faces) {
      const covered = woff2Coverage(join(FONTS, face.file));
      expect(
        [...written].filter((ch) => !covered.has(ch.codePointAt(0)!)),
        face.file,
      ).toEqual([]);
      // Latin's letters, names among them, beyond what the app writes.
      for (const ch of "ÅçĞłŒșẞỹ")
        expect(covered.has(ch.codePointAt(0)!), `${face.file} ${ch}`).toBe(
          true,
        );
      // The streaming caret, which only a stylesheet's escape writes.
      expect(covered.has(0x258d), `${face.file} ▍`).toBe(true);
      // Cut: no Cyrillic, nor box drawing.
      expect(covered.has(0x0416) || covered.has(0x2500), face.file).toBe(false);
    }
  });
});
