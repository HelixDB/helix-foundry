// What the adapters' tests share: run an adapter on testdata into a fresh flow's baseline/,
// read back what it wrote, and build the lite report over it.

import process from "node:process";
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import {
  existsSync,
  mkdtempSync,
  readFileSync,
  readdirSync,
  rmSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const here = dirname(fileURLToPath(import.meta.url));
export const testdata = (...p) => join(here, ...p);
const adapters = join(here, "..");
const builder = join(here, "..", "..", "build-report-lite.mjs");

const lines = (path) =>
  existsSync(path)
    ? readFileSync(path, "utf8")
        .split("\n")
        .filter((l) => l.trim())
        .map((l) => JSON.parse(l))
    : [];

/**
 * Runs `adapter` with `args` (`--out` added) in a temp flow, removed after the test `t`.
 * Returns its exit code, stderr, the variant's rows, errors, summary and trace names.
 */
export function run(t, adapter, args, { out } = {}) {
  const flow = mkdtempSync(join(tmpdir(), "adapter-"));
  t.after(() => rmSync(flow, { recursive: true, force: true }));
  const dir = out ?? join(flow, "baseline");
  const r = spawnSync(
    process.execPath,
    [join(adapters, adapter), ...args, "--out", dir],
    { encoding: "utf8" },
  );
  return {
    flow,
    dir,
    code: r.status,
    stderr: r.stderr,
    rows: lines(join(dir, "results.jsonl")),
    errors: lines(join(dir, "errors.jsonl")),
    summary: existsSync(join(dir, "summary.json"))
      ? JSON.parse(readFileSync(join(dir, "summary.json"), "utf8"))
      : undefined,
    traces: existsSync(join(dir, "traces"))
      ? readdirSync(join(dir, "traces")).sort()
      : [],
  };
}

/** Runs `adapter` again, into the same variant directory. */
export function rerun(adapter, args, dir) {
  return spawnSync(
    process.execPath,
    [join(adapters, adapter), ...args, "--out", dir],
    { encoding: "utf8" },
  );
}

/** Builds the lite report over `flow` and asserts it ran with no warning. */
export function reportsCleanly(flow) {
  const r = spawnSync(process.execPath, [builder, flow], { encoding: "utf8" });
  assert.equal(r.status, 0, r.stderr);
  assert.doesNotMatch(r.stderr, /warning:/, r.stderr);
  assert.ok(existsSync(join(flow, "report.html")));
  return r.stderr;
}

/** The metric the lite report over `flow` heads with: build it with `reportsCleanly` first. */
export const headline = (flow) =>
  /Per-case values are the mean of <code>([^<]*)<\/code>/.exec(
    readFileSync(join(flow, "report.html"), "utf8"),
  )?.[1];

/** The rows of `rows` with id `id`, by rep. */
export const byId = (rows, id) =>
  rows.filter((r) => r.prompt_id === id).sort((a, b) => a.rep - b.rep);

/** Every harness error row is an error and nothing else: no grade, status error, in errors.jsonl. */
export function errorsAreNotGraded(result) {
  const failed = result.rows.filter((r) => r.status === "error");
  for (const r of failed) {
    assert.equal(r.grade, undefined, `${r.prompt_id} is graded`);
    assert.ok(r.error, `${r.prompt_id} has no error`);
    assert.ok(
      result.errors.some(
        (e) =>
          e.prompt_id === r.prompt_id && e.rep === r.rep && e.failure_class,
      ),
      `${r.prompt_id} rep ${r.rep} isn't in errors.jsonl`,
    );
  }
  assert.equal(failed.length, result.errors.length);
  return failed;
}
