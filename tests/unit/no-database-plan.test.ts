import { readFileSync, readdirSync } from "node:fs";
import { join } from "node:path";
import { expect, it } from "vitest";

// Foundry sells Foundry alone: nothing in the browser's code names a plan or
// a billing of Helix's own.

const WEB = join(__dirname, "../../src/web");

it("names no Helix plan, billing or subscription anywhere in the site", () => {
  const files = readdirSync(WEB, { recursive: true, encoding: "utf8" }).filter(
    (f) => /\.tsx?$/.test(f),
  );
  expect(files.length).toBeGreaterThan(100);
  expect(
    files.filter((f) =>
      /Helix(’s|'s)? (plan|billing|subscription|credit)/i.test(
        readFileSync(join(WEB, f), "utf8"),
      ),
    ),
  ).toEqual([]);
});
