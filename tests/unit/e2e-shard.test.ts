import { describe, expect, it } from "vitest";
import {
  listedTests,
  loggedDurations,
  splitTests,
} from "../../scripts/e2e-shard";

// CI's split of the hosted e2e tests (scripts/e2e-shard.ts).

describe("splitTests", () => {
  it("shares the tests out by time, every one exactly once", () => {
    const durations = { long: 10, a: 6, b: 5, c: 3, d: 2, e: 1 };
    const split = splitTests(["a", "b", "c", "d", "e", "long"], durations, 3);
    expect(split).toEqual([["long"], ["a", "d", "e"], ["b", "c"]]);
  });

  it("counts a test with no time yet as the median one", () => {
    const durations = { a: 9, b: 4, c: 1 };
    expect(splitTests(["a", "b", "c", "new"], durations, 2)).toEqual([
      ["a"],
      ["b", "new", "c"],
    ]);
  });

  it("leaves no test out before any has a time", () => {
    const tests = Array.from({ length: 7 }, (_, i) => `test ${i}`);
    const split = splitTests(tests, {}, 3);
    expect(split.flat().toSorted()).toEqual(tests);
  });

  it("ignores the times of tests that are gone", () => {
    expect(splitTests(["a"], { a: 1, gone: 5 }, 2)).toEqual([["a"], []]);
  });

  it("refuses two tests of one name", () => {
    expect(() => splitTests(["a", "b", "a"], {}, 2)).toThrow(/share a name/);
  });
});

describe("listedTests", () => {
  it("reads each hosted test's file, describes and title", () => {
    expect(
      listedTests(
        [
          "Listing tests:",
          "  [hosted] › auth.spec.ts:12:1 › signs in (twice)",
          "  [hosted] › auth.spec.ts:206:5 › in an app › on iOS › opens Google's",
          "Total: 2 tests in 1 file",
          "",
        ].join("\n"),
      ),
    ).toEqual([
      "auth.spec.ts › signs in (twice)",
      "auth.spec.ts › in an app › on iOS › opens Google's",
    ]);
  });

  it("refuses a listing it can't read whole", () => {
    expect(() =>
      listedTests(
        "  [hosted] › a.spec.ts:1:1 › a\n  [local] › b.spec.ts:1:1 › b\nTotal: 2 tests in 2 files\n",
      ),
    ).toThrow(/can't read/);
    expect(() => listedTests("")).toThrow(/can't read/);
  });
});

describe("loggedDurations", () => {
  it("takes each hosted test's median passing time", () => {
    const line = (rest: string) =>
      `e2e (3)\tRun pnpm e2e\t2027-01-01T10:00:00.0000000Z   ${rest}`;
    expect(
      loggedDurations(
        [
          line("✓   1 [hosted] › tests/e2e/b.spec.ts:3:1 › b (slowly) (1.5m)"),
          line("✓   2 [hosted] › tests/e2e/a.spec.ts:3:1 › a (900ms)"),
          line("✓   3 [hosted] › tests/e2e/a.spec.ts:4:1 › a (2.0s)"),
          line("✓   4 [hosted] › tests/e2e/a.spec.ts:4:1 › a (4.0s)"),
          line("✘   5 [hosted] › tests/e2e/c.spec.ts:4:1 › c (1.0m)"),
          line(
            "✓   6 [hosted] › tests/e2e/c.spec.ts:4:1 › c (retry #1) (5.0s)",
          ),
          line("-   7 [hosted] › tests/e2e/d.spec.ts:4:1 › skipped"),
          line("✓   8 [local] › tests/e2e/local/a.spec.ts:3:1 › a (9.0s)"),
        ].join("\n"),
      ),
    ).toEqual({
      "a.spec.ts › a": 2,
      "b.spec.ts › b (slowly)": 90,
      "c.spec.ts › c": 5,
    });
  });
});
