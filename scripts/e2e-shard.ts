import { deepEqual, equal, ok } from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { readFileSync, writeFileSync } from "node:fs";
import { pathToFileURL } from "node:url";

// Splits the hosted e2e tests across CI's shards (.github/workflows/ci.yml) by
// how long each takes, not by how many there are:
//
//   tsx scripts/e2e-shard.ts 3 12 shard.txt
//     writes the third of 12 shards, for `playwright test --test-list`
//   gh run view <id> --log | tsx scripts/e2e-shard.ts durations
//     takes the times from a CI run that ran every test (a push to dev), or
//     from several runs' logs joined, once the shards drift apart
//
// A test is written `<file> › <describe> › <title>`, as Playwright lists it.

export type Durations = Record<string, number>;

const DURATIONS = new URL("../tests/e2e/durations.json", import.meta.url);

const median = (numbers: number[]) =>
  numbers.toSorted((a, b) => a - b)[Math.floor(numbers.length / 2)] ?? 0;

/**
 * The tests of each shard: the longest first, each to the shard with the least
 * to do so far. A test with no time yet counts as the median one. Every shard
 * works out the same split by itself, so it depends on nothing but its input.
 */
export function splitTests(
  tests: string[],
  durations: Durations,
  shards: number,
): string[][] {
  equal(new Set(tests).size, tests.length, "two e2e tests share a name");
  const unknown = median(Object.values(durations)),
    seconds = (test: string) => durations[test] ?? unknown,
    split = Array.from({ length: shards }, () => ({
      tests: [] as string[],
      seconds: 0,
    }));
  for (const test of tests.toSorted((a, b) => seconds(b) - seconds(a))) {
    const least = split.reduce((a, b) => (b.seconds < a.seconds ? b : a));
    least.tests.push(test);
    least.seconds += seconds(test);
  }
  deepEqual(
    split.flatMap((shard) => shard.tests).toSorted(),
    tests.toSorted(),
    "the shards don't hold every test exactly once",
  );
  return split.map((shard) => shard.tests);
}

/** The hosted tests in what `playwright test --list` printed. */
export function listedTests(output: string): string[] {
  const tests = [
    ...output.matchAll(/^ *\[hosted\] › (\S+?):\d+:\d+ › (.*)$/gm),
  ].map(([, file, title]) => `${file} › ${title}`);
  equal(
    tests.length,
    Number(/^Total: (\d+) test/m.exec(output)?.[1]),
    "playwright --list printed a test this can't read",
  );
  return tests;
}

/** Each hosted test's median seconds in the logs of CI's e2e shards. */
export function loggedDurations(log: string): Durations {
  const times: Record<string, number[]> = {},
    unit = { ms: 0.001, s: 1, m: 60 };
  for (const [, file, title, time, in_] of log.matchAll(
    /✓ +\d+ \[hosted\] › tests\/e2e\/(\S+?):\d+:\d+ › (.*) \((\d+(?:\.\d+)?)(ms|s|m)\)\r?$/gm,
  ))
    (times[`${file} › ${title.replace(/ \(retry #\d+\)$/, "")}`] ??= []).push(
      Number(time) * unit[in_ as keyof typeof unit],
    );
  return Object.fromEntries(
    Object.keys(times)
      .toSorted()
      .map((test) => [test, Number(median(times[test]).toFixed(1))]),
  );
}

if (import.meta.url === pathToFileURL(process.argv[1] ?? "").href) {
  const [shard, shards, file] = process.argv.slice(2);
  if (shard === "durations") {
    const durations = loggedDurations(readFileSync(0, "utf8"));
    ok(Object.keys(durations).length, "no e2e test in this log");
    writeFileSync(DURATIONS, JSON.stringify(durations, null, 2) + "\n");
  } else {
    const list = (...args: string[]) =>
        listedTests(
          execFileSync("playwright", ["test", "--list", ...args], {
            encoding: "utf8",
            env: { ...process.env, E2E_PROJECTS: "hosted" },
          }),
        ),
      durations: Durations = JSON.parse(readFileSync(DURATIONS, "utf8")),
      all = list(),
      tests = splitTests(all, durations, Number(shards))[Number(shard) - 1];
    ok(tests?.length, `no shard ${shard} of ${shards}`);
    writeFileSync(file, tests.map((test) => `[hosted] › ${test}\n`).join(""));
    // Playwright says nothing of a line that names no test, as one whose title
    // holds its separator does.
    deepEqual(
      list(`--test-list=${file}`).toSorted(),
      tests.toSorted(),
      "playwright read this shard's list as other tests: is there a › in a title?",
    );
    const untimed = all.filter((test) => !(test in durations)).length;
    console.log(
      `Shard ${shard} of ${shards}: ${tests.length} of ${all.length} tests (${untimed} of them all not in tests/e2e/durations.json)`,
    );
  }
}
