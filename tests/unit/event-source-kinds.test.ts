import { readFileSync, readdirSync } from "node:fs";
import { join, relative } from "node:path";
import { describe, expect, it } from "vitest";

// An event source is either kind: an API source (events) or a Clay source
// (clay), which share sends, tokens, syncs, the Pieces set, names, caps and
// the allowance. So a test of an event source's kind goes through the site's
// isEventSource or the mock's takesPieces, as the backend's go through
// model.TakesPieces (store/model/pieces_test.go guards those). This reads
// every source file of the site and the mock and refuses, outside those two
// definitions and lines marked `events-only` (on the line or the one above):
//
// - a comparison with "events" on a line that names a kind;
// - a `case "events":` with no `case "clay":` after it in its switch (the
//   80 lines after it, up to the next switch);
// - a config read by `"events" in` with no `"clay" in` in the 12 lines after.

const ROOT = join(__dirname, "../..");
const MARK = "events-only";

const files = (dir: string): string[] =>
  readdirSync(dir, { withFileTypes: true }).flatMap((e) =>
    e.isDirectory()
      ? e.name === "node_modules"
        ? []
        : files(join(dir, e.name))
      : /\.tsx?$/.test(e.name)
        ? [join(dir, e.name)]
        : [],
  );

const COMPARES = /(?:[!=]==?\s*"events"|"events"\s*[!=]==?)/;
const DEFINITIONS = /export const (?:isEventSource|takesPieces)\b/;

/** The events-alone kind tests of one file's text, each as "line: text". */
function eventsKindTests(text: string): string[] {
  const lines = text.split("\n");
  const near = (from: number, span: number, pattern: RegExp) => {
    const after = lines.slice(from + 1, from + 1 + span),
      end = after.findIndex((l) => /\bswitch\s*\(/.test(l));
    return (end < 0 ? after : after.slice(0, end)).some((l) => pattern.test(l));
  };
  return lines.flatMap((line, i) => {
    const code = line.trim();
    if (code.startsWith("*") || code.startsWith("//")) return [];
    if (line.includes(MARK) || (i > 0 && lines[i - 1].includes(MARK)))
      return [];
    if (i > 0 && DEFINITIONS.test(lines[i - 1])) return [];
    const refused =
      (COMPARES.test(line) && /kind/i.test(line)) ||
      (/case\s+"events"\s*:/.test(line) &&
        !near(i, 80, /case\s+"clay"\s*:/)) ||
      (/"events"\s+in\b/.test(line) &&
        !/"clay"\s+in\b/.test(line) &&
        !near(i, 12, /"clay"\s+in\b/));
    return refused ? [`${i + 1}: ${code}`] : [];
  });
}

describe("event source kinds", () => {
  it("tests an event source's kind through isEventSource or takesPieces", () => {
    const found = ["src", "mock"].flatMap((dir) =>
      files(join(ROOT, dir)).flatMap((file) =>
        eventsKindTests(readFileSync(file, "utf8")).map(
          (problem) => `${relative(ROOT, file)}:${problem}`,
        ),
      ),
    );
    expect(
      found,
      `use isEventSource (site) or takesPieces (mock), or mark the line ${MARK}`,
    ).toEqual([]);
  });

  it("finds each events-alone test, and none marked or naming clay", () => {
    const src = [
      'if (c.kind === "events") go();', // 1
      'const api = kind !== "events";', // 2
      'const t = c.tables.find((t) => t.name === "events");', // 3
      "// events-only: the API source's own copy.", // 4
      'if (entry.kind === "events") copy();', // 5
      "export const isEventSource = (kind: string) =>", // 6
      '  kind === "events" || kind === "clay";', // 7
      "switch (key) {", // 8
      '  case "events":', // 9
      "}", // 10
      "switch (key) {", // 11
      '  case "events":', // 12
      '  case "clay":', // 13
      "}", // 14
      'if ("events" in config) read(config.events);', // 15
      'const s = "events" in c ? c.events : "clay" in c ? c.clay : undefined;', // 16
      ' * e.kind === "events"', // 17
    ].join("\n");
    expect(eventsKindTests(src).map((p) => p.split(":")[0])).toEqual([
      "1",
      "2",
      "9",
      "15",
    ]);
  });
});
