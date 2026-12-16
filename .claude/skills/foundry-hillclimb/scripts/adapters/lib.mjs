// What every adapter shares: its command line, and writing a hillclimb variant directory.
//
// An adapter turns a harness's own output into items, one per (case, rep):
//
//   { id, prompt, tags, grade, explanation?, model?, judge_model?, usage?, latency_s?,
//     tool_calls?, status?, meta?, trace? }                       a graded attempt
//   { id, prompt, tags, error, failure_class, model?, usage?, meta? }   a harness error
//
// and `writeVariant` writes them as eval-hillclimb.md's layout reads them:
//
//   <out>/results.jsonl   one row per item: prompt_id, rep, prompt, tags, grade, ...
//   <out>/errors.jsonl    the harness errors again, with their failure class
//   <out>/summary.json    the adapter, its sources, what it skipped and what the source lacks
//   <out>/traces/<id>_rep<k>.json   an item's transcript, a list of {role, content} turns
//
// A harness error is never graded: its row has `status: "error"`, its `error`, and no grade,
// so the report counts it as not scored instead of as a zero (the shape the engine's own
// `crates/eval/src/hillclimb.rs` writes). A graded row has at
// least one grade, every grade a finite number. Ids are made path-safe as the runner
// scaffold makes them (the original kept in `meta.original_id`), and reps are numbered per
// id in the order items arrive, so a second input of the same cases adds reps.

import process from "node:process";
import {
  existsSync,
  mkdirSync,
  readFileSync,
  writeFileSync,
  appendFileSync,
} from "node:fs";
import { join, resolve } from "node:path";

/** The usage keys the report reads, by exact name. */
export const USAGE_KEYS = [
  "input_tokens",
  "output_tokens",
  "cache_read_input_tokens",
  "cache_creation_input_tokens",
];

/**
 * The command line: inputs, `--out DIR` (required), `--reps-from A,B` (more inputs, whose
 * items add reps to the cases they share), `--force` (replace a variant's rows), and the
 * adapter's own `flags` ({name: "string" | "list" | "bool"}; a list flag may be repeated).
 * Exits 2 with `usage` on a bad line.
 */
export function parseArgs(argv, { usage, flags = {} }) {
  const fail = (why) => {
    process.stderr.write(`${why}\n${usage}\n`);
    process.exit(2);
  };
  const known = {
    out: "string",
    "reps-from": "string",
    force: "bool",
    ...flags,
  };
  const values = {};
  const inputs = [];
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    if (arg === "-h" || arg === "--help") {
      process.stdout.write(`${usage}\n`);
      process.exit(0);
    }
    if (!arg.startsWith("--")) {
      inputs.push(arg);
      continue;
    }
    const [name, inline] = arg.slice(2).split(/=(.*)/s, 2);
    const kind = known[name];
    if (!kind) fail(`unknown flag --${name}`);
    if (kind === "bool") {
      values[name] = true;
      continue;
    }
    const value = inline ?? argv[++i];
    if (value === undefined || value === "") fail(`--${name} needs a value`);
    if (kind === "list") values[name] = [...(values[name] ?? []), value];
    else
      values[name] =
        name === "reps-from"
          ? [...(values[name] ?? []), ...value.split(",")]
          : value;
  }
  if (!values.out) fail("--out DIR is required");
  const all = [...inputs, ...(values["reps-from"] ?? [])];
  if (all.length === 0) fail("no input given");
  return { inputs: all, out: values.out, force: values.force === true, values };
}

/** A path-safe id, as the runner scaffold makes one: [A-Za-z0-9_.-], never only dots. */
export function safeId(id) {
  const safe = String(id).replace(/[^A-Za-z0-9_.-]/g, "_");
  return /^\.*$/.test(safe) ? `_${safe}` : safe;
}

/** A file's text, or an exit with why it can't be read. */
export function readText(path) {
  try {
    return readFileSync(path, "utf8");
  } catch (e) {
    process.stderr.write(`cannot read ${path}: ${e.message}\n`);
    process.exit(1);
  }
}

/** A JSON file, or an exit with why it isn't one. */
export function readJson(path) {
  const text = readText(path);
  try {
    return JSON.parse(text);
  } catch (e) {
    process.stderr.write(`${path} is not JSON: ${e.message}\n`);
    process.exit(1);
  }
}

/**
 * The JSON objects of a file of lines, and the lines that aren't one (by number): test
 * output mixes them, so a line that doesn't parse is reported, not fatal.
 */
export function readJsonLines(path) {
  const objects = [];
  const skipped = [];
  readText(path)
    .split("\n")
    .forEach((line, i) => {
      const t = line.trim();
      if (!t) return;
      try {
        const v = JSON.parse(t);
        if (v && typeof v === "object" && !Array.isArray(v))
          objects.push({ line: i + 1, value: v });
        else skipped.push(i + 1);
      } catch {
        skipped.push(i + 1);
      }
    });
  return { objects, skipped };
}

/** Token usage in the report's names, from a harness's {input, output, cache_read, cache_write}. */
export function usageOf(u) {
  if (!u || typeof u !== "object") return undefined;
  const n = (x) => (Number.isFinite(x) ? x : 0);
  return {
    input_tokens: n(u.input),
    output_tokens: n(u.output),
    cache_read_input_tokens: n(u.cache_read),
    cache_creation_input_tokens: n(u.cache_write),
  };
}

/** A Ratio as the engine serializes it ({value, num, den}), or a bare number, as a number. */
export function ratioValue(r) {
  if (Number.isFinite(r)) return r;
  if (r && Number.isFinite(r.value)) return r.value;
  return undefined;
}

/** Why an item can't be written, or "" when it holds together. */
function invalid(item) {
  if (typeof item.id !== "string" || item.id === "") return "no id";
  if (typeof item.prompt !== "string") return "no prompt";
  if (!Array.isArray(item.tags) || item.tags.some((t) => typeof t !== "string"))
    return "tags are not strings";
  if ("error" in item) {
    if (typeof item.error !== "string" || item.error === "")
      return "an empty error";
    if (typeof item.failure_class !== "string")
      return "an error without its failure class";
    if (item.grade !== undefined) return "an error that is graded";
    return "";
  }
  const grades = Object.entries(item.grade ?? {});
  if (grades.length === 0 && (item.status ?? "ok") === "ok")
    return "an ok row without a grade";
  const bad = grades.find(([, v]) => !Number.isFinite(v));
  if (bad) return `grade ${bad[0]} is ${JSON.stringify(bad[1])}, not a number`;
  return "";
}

/**
 * Writes `items` to the variant directory `out` (see the header). `summary` is merged into
 * summary.json under the adapter's own keys; `skipped` lists what was left out, each printed
 * too, so nothing is capped silently; `gaps` says which row fields the source doesn't hold.
 * Refuses to replace existing rows without `force`.
 */
export function writeVariant({
  out,
  force,
  adapter,
  sources,
  items,
  skipped = [],
  gaps = [],
  summary = {},
}) {
  const dir = resolve(out);
  const results = join(dir, "results.jsonl");
  if (existsSync(results) && !force) {
    process.stderr.write(`${results} exists: pass --force to replace it\n`);
    process.exit(1);
  }
  for (const item of items) {
    const why = invalid(item);
    if (why)
      throw new Error(`${adapter}: item ${JSON.stringify(item.id)}: ${why}`);
  }
  mkdirSync(join(dir, "traces"), { recursive: true });
  writeFileSync(results, "");
  writeFileSync(join(dir, "errors.jsonl"), "");
  const reps = new Map();
  let errors = 0;
  for (const item of items) {
    const id = safeId(item.id);
    const rep = reps.get(id) ?? 0;
    reps.set(id, rep + 1);
    const meta = {
      ...(item.meta ?? {}),
      ...(id !== item.id ? { original_id: item.id } : {}),
    };
    const base = {
      prompt_id: id,
      rep,
      prompt: item.prompt,
      tags: item.tags,
      model: item.model,
      usage: item.usage,
      meta: Object.keys(meta).length ? meta : undefined,
    };
    if ("error" in item) {
      errors++;
      const row = { ...base, status: "error", error: item.error };
      appendFileSync(results, JSON.stringify(row) + "\n");
      const err = {
        prompt_id: id,
        rep,
        failure_class: item.failure_class,
        error: item.error,
        model: item.model,
        usage: item.usage,
      };
      appendFileSync(join(dir, "errors.jsonl"), JSON.stringify(err) + "\n");
      continue;
    }
    const row = {
      ...base,
      status: item.status === "ok" ? undefined : item.status,
      grade: item.grade,
      explanation: item.explanation,
      judge_model: item.judge_model,
      latency_s: item.latency_s,
      tool_calls: item.tool_calls,
    };
    appendFileSync(results, JSON.stringify(row) + "\n");
    if (item.trace)
      writeFileSync(
        join(dir, "traces", `${id}_rep${rep}.json`),
        JSON.stringify(item.trace, null, 2),
      );
  }
  const doc = {
    description: summary.description ?? `${adapter} rows`,
    ...summary,
    adapter: {
      name: adapter,
      sources: sources.map((s) => resolve(s)),
      skipped,
      gaps,
    },
    generated_at: new Date().toISOString(),
  };
  writeFileSync(join(dir, "summary.json"), JSON.stringify(doc, null, 2) + "\n");
  for (const s of skipped) process.stderr.write(`skipped: ${s}\n`);
  process.stderr.write(
    `${adapter}: wrote ${items.length} rows (${errors} harness errors, not graded) to ${dir}\n`,
  );
}
