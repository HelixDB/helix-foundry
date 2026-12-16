#!/usr/bin/env node
// The Decisions findings eval's text outputs -> hillclimb rows.
//
// Reads what findings-eval prints (helix-foundry decisions-access branch,
// backend/cmd/findings-eval; tests/stack/slots/score.sh saves gates.txt, swarm.txt,
// precision.txt and replay.*.txt):
//   score/table.go:59     the gates table: "gate  threshold (plan §14)  measured  result  [live]", a
//                         rule of dashes per column, one row a gate, a blank line, "N pass, N fail,
//                         N pending[, N reported]", then "<gate> (<STATUS>):" and "  - <detail>"
//                         for every row that didn't pass
//   score/table.go:17     the statuses PASS, FAIL, PENDING, REPORTED
//   swarm.go:150          "<lens>: stopped <stop> after N calls, R reads (I refused as invalid), $C,
//                         K refused proposals", joined by "; ", in the "...: lenses" row
//   swarm.go:156          "N verified (D decisions) of P proposals by A agents; ended E"
//   hunter.go:250,292     "found map[V6:true ...]; baseline map[...]" and
//                         "<id> proposed, N% in the intent" / "<id> not proposed"
//   drafts.go:21          DRAFT-SCORE <id> recall= precision= found= meant= cost=<micros> status="..."
//                         (the go test output of TestDraftScoring, api/hunt_drafts_eval_test.go:367)
//   replay.go:25          "<verified> <family> <kind> <key>" then "    <text>" and, unverified,
//                         "    rejected: ..."; the last line "N signals, N verified, N notes"
//
// Gates: a row is a gate (grade `pass`, 1 for PASS) unless its threshold starts "reported" or
// it is REPORTED, which carry only their numbers (status "reported" when they have none). These
// are harness errors, not grades: a PENDING row (it hasn't run), and a FAIL row the harness
// failed rather than the gate: measured "did not run" (drafts.go:46, gates.go:171: the go test
// printed no total), or measured not the shape its gate's threshold says (`RUN_SHAPES`: those
// gates print err.Error() as measured when a fixture, recording or replay fails to load).
// Every row but a lenses row also gets `share`, the first "a/b" of its measured (else its first
// "x%" as a fraction), the fraction the gate holds, higher better; none for a gate whose
// threshold is an upper bound ("≤ 5%": lower is better) or a hunter row (its per-variant
// `in_intent.*` say it). Read `share` per gate (case): its mean across gates mixes recalls,
// precisions and rejection rates. A "$x" in measured is spend, `meta.harness_usd`, never a
// grade. A lenses row gives one row a lens: `valid_read_share` (reads not refused as invalid),
// its refused proposals and spend in meta. A swarm replay whose reads missed the recording
// ("N not recorded" in its cost per run) marks every row of that swarm `meta.not_recorded` and
// the summary `suspicious`: its verdicts rest on missing tape. Drafts: one row a text, recall
// and precision; a draft the provider failed (couldn't answer, refused, took too long, call
// failed) is a harness error, one cut at the output limit is "truncated". Replay: one row a
// signal, `verified`.
// `findings-eval swarm --out` JSON holds no grade a row could carry, so it is skipped, saying so.

import process from "node:process";
import { parseArgs, readText, writeVariant } from "./lib.mjs";

const USAGE = `usage: node findings-eval.mjs <output.txt> --out <variant dir> [--reps-from <output.txt>,...] [--force]

  <output.txt>   what findings-eval gates|swarm|hunter|drafts|precision|replay printed, or the
                 \`go test -v -run TestDraftScoring ./api\` output (DRAFT-SCORE lines)
  --reps-from    more outputs of the same gates or texts: their rows add reps
  --force        replace the variant's rows`;

const STATUSES = new Set(["PASS", "FAIL", "PENDING", "REPORTED"]);
const PROVIDER = [
  "failed: the model provider couldn't answer",
  "failed: the model provider refused",
  "failed: the model took too long",
  "failed: the model call failed",
];
const CUT =
  "failed: the hunt was too long for the model to write in one answer";

/**
 * The measured a gate prints when it ran, by its threshold, for the gates that print
 * err.Error() as measured when their inputs fail to load (decisions-access,
 * backend/cmd/findings-eval). A FAIL row whose measured isn't its shape is a run error. `null`:
 * the gate prints a row only on such an error.
 */
const RUN_SHAPES = new Map([
  // gates.go:247-282 load and replay errors; gates.go:307 "%d/10"
  ["100% (10/10), replayed and live", /^\d+\/10$/],
  // gates.go:511 replay error; gates.go:525 "%d/%d"
  ["6/6, replayed and live", /^\d+\/\d+$/],
  // gates.go:544 load error; gates.go:551 "%d runs for %d hits (limit %d)"
  ["≤ ⌈hits/20⌉ runs", /^\d+ runs for \d+ hits/],
  // hunter.go:229,233 hunter errors; hunter.go:250 "found map[...]; baseline map[...]"
  ["V6, V7, X13 proposed; no-op baseline 0", /^found map\[/],
  // gates.go:414,418: "VC missed deals" is a row only when the VC fixture fails to load
  ["see §14", null],
]);

/** A FAIL row's harness failure class, or undefined when the gate itself failed. */
function harnessFailure(row) {
  if (row.measured === "did not run") return "did_not_run";
  if (!RUN_SHAPES.has(row.threshold)) return undefined;
  return RUN_SHAPES.get(row.threshold)?.test(row.measured)
    ? undefined
    : "run_error";
}

/** A string's characters, so column offsets count runes as the Go printer does. */
const runes = (s) => Array.from(s);

/** The stratum of a gate: its name up to the first ":" or ",". */
const stratum = (gate) => gate.split(/[:,]/, 1)[0].trim() || gate;

/** Every table in `text`: its rows, with their details. */
function tables(text) {
  const lines = text.split("\n");
  const found = [];
  for (let i = 0; i < lines.length - 1; i++) {
    if (!/^gate\s+threshold \(plan §14\)\s+measured\s+result/.test(lines[i]))
      continue;
    const rule = runes(lines[i + 1]);
    const starts = rule.flatMap((c, k) =>
      c === "-" && rule[k - 1] !== "-" ? [k] : [],
    );
    if (starts.length < 4) continue;
    const cut = (line, a, b) =>
      line
        .slice(a, b ?? line.length)
        .join("")
        .trim();
    const rows = [];
    let k = i + 2;
    for (; k < lines.length && lines[k].trim() !== ""; k++) {
      const r = runes(lines[k]);
      rows.push({
        gate: cut(r, starts[0], starts[1]),
        threshold: cut(r, starts[1], starts[2]),
        measured: cut(r, starts[2], starts[3]),
        status: cut(r, starts[3], starts[4]),
        live: starts[4] === undefined ? "" : cut(r, starts[4]),
        detail: [],
      });
    }
    // Details follow the "N pass, ..." line, a block a row: "<gate> (<STATUS>):" then "  - d".
    const byHead = new Map(rows.map((r) => [`${r.gate} (${r.status}):`, r]));
    let current;
    for (k++; k < lines.length && !/^gate\s+threshold/.test(lines[k]); k++) {
      if (byHead.has(lines[k])) current = byHead.get(lines[k]);
      else if (current && lines[k].startsWith("  - "))
        current.detail.push(lines[k].slice(4));
      else if (lines[k].trim() !== "" && !/^\d+ pass, /.test(lines[k]))
        current = undefined;
    }
    found.push(...rows);
    i = k - 1;
  }
  return found;
}

/** A measured string's first fraction ("a/b", else "x%") and first "$x", by the header's rules. */
function numbers(measured) {
  const frac = /(\d+)\/(\d+)/.exec(measured);
  const pct = /(\d+(?:\.\d+)?)%/.exec(measured);
  const usd = /\$(\d+(?:\.\d+)?)/.exec(measured);
  return {
    share:
      frac && Number(frac[2]) > 0
        ? Number(frac[1]) / Number(frac[2])
        : pct
          ? Number(pct[1]) / 100
          : undefined,
    usd: usd ? Number(usd[1]) : undefined,
  };
}

/** A table row's items: the row, and for a lenses row one more a lens. */
function gateItems(row, path) {
  const base = {
    id: row.gate,
    prompt: row.gate,
    tags: [stratum(row.gate)],
    meta: {
      source: path,
      threshold: row.threshold,
      measured: row.measured,
      result: row.status,
      ...(row.live ? { live: row.live } : {}),
      ...(row.detail.length ? { detail: row.detail } : {}),
    },
  };
  if (!STATUSES.has(row.status)) return [];
  if (row.status === "PENDING")
    return [
      { ...base, error: row.measured || "pending", failure_class: "pending" },
    ];
  const report =
    row.status === "REPORTED" || row.threshold.startsWith("reported");
  const failure =
    row.status === "FAIL" && !report ? harnessFailure(row) : undefined;
  if (failure)
    return [
      { ...base, error: row.measured || failure, failure_class: failure },
    ];
  const lenses = row.gate.endsWith(": lenses");
  const hunter = /\bproposed, \d+% in the intent/.test(row.measured);
  // A lenses row's numbers are each lens's, so they go on the lenses' own rows.
  const { share, usd } = lenses ? {} : numbers(row.measured);
  if (usd !== undefined) base.meta.harness_usd = usd;
  const grade = {
    ...(report ? {} : { pass: row.status === "PASS" ? 1 : 0 }),
    ...(share !== undefined && !hunter && !row.threshold.startsWith("≤")
      ? { share }
      : {}),
  };
  const proven = /^(\d+) verified \((\d+) decisions\) of (\d+) proposals/.exec(
    row.measured,
  );
  if (proven && Number(proven[3]) > 0)
    grade.share = Number(proven[1]) / Number(proven[3]);
  for (const m of row.measured.matchAll(
    /\b([A-Z]+\d+) proposed, (\d+)% in the intent/g,
  )) {
    grade[`proposed.${m[1]}`] = 1;
    grade[`in_intent.${m[1]}`] = Number(m[2]) / 100;
  }
  for (const m of row.measured.matchAll(/\b([A-Z]+\d+) not proposed/g))
    grade[`proposed.${m[1]}`] = 0;
  const maps = /^found map\[([^\]]*)\]; baseline map\[([^\]]*)\]/.exec(
    row.measured,
  );
  if (maps)
    for (const [side, body] of [
      ["proposed", maps[1]],
      ["baseline_proposed", maps[2]],
    ])
      for (const m of body.matchAll(/([A-Z]+\d+):(true|false)/g))
        grade[`${side}.${m[1]}`] = m[2] === "true" ? 1 : 0;
  const items = [];
  if (Object.keys(grade).length) items.push({ ...base, grade });
  else items.push({ ...base, grade: {}, status: "reported" });
  if (lenses)
    for (const lens of row.measured.split("; ")) {
      const m =
        /^(.+): stopped (\S+) after (\d+) calls, (\d+) reads \((\d+) refused as invalid\), \$([\d.]+), (\d+) refused proposals$/.exec(
          lens,
        );
      if (!m) continue;
      const [, name, stop, calls, reads, invalid, usd, refused] = m;
      items.push({
        id: `${row.gate}.${name}`,
        prompt: `${row.gate}: ${name}`,
        tags: [stratum(row.gate), "lens"],
        grade:
          Number(reads) > 0
            ? { valid_read_share: 1 - Number(invalid) / Number(reads) }
            : {},
        ...(Number(reads) > 0 ? {} : { status: "reported" }),
        tool_calls: Number(calls),
        meta: {
          source: path,
          stop,
          reads: Number(reads),
          refused_proposals: Number(refused),
          harness_usd: Number(usd),
        },
      });
    }
  return items;
}

/** The DRAFT-SCORE lines' items. */
function draftItems(text, path) {
  const model = /DRAFT-MODEL (.*)/.exec(text)?.[1]?.trim();
  return [
    ...text.matchAll(
      /DRAFT-SCORE (\S+) recall=([\d.]+) precision=([\d.]+) found=(\d+) meant=(\d+) cost=(\d+) status=(".*")/g,
    ),
  ].map((m) => {
    let status;
    try {
      status = JSON.parse(m[7]);
    } catch {
      status = m[7].slice(1, -1);
    }
    const base = {
      id: m[1],
      prompt: m[1],
      tags: ["draft"],
      model,
      meta: {
        source: path,
        status,
        found: Number(m[4]),
        meant: Number(m[5]),
        harness_usd: Number(m[6]) / 1e6,
      },
    };
    if (PROVIDER.some((p) => status.startsWith(p)))
      return { ...base, error: status, failure_class: "provider" };
    return {
      ...base,
      grade: { recall: Number(m[2]), precision: Number(m[3]) },
      status: status.startsWith(CUT) ? "truncated" : "ok",
    };
  });
}

/** The replay's items, one a signal. */
function replayItems(text, path) {
  const items = [];
  let current;
  for (const line of text.split("\n")) {
    const head = /^(true|false)\s+(\S+)\s+(\S+)\s+(.+)$/.exec(line);
    if (head) {
      const [, verified, family, kind, key] = head;
      current = {
        id: `${family}.${kind}.${key}`,
        prompt: "",
        tags: [family, kind],
        grade: { verified: verified === "true" ? 1 : 0 },
        meta: { source: path, key },
      };
      items.push(current);
    } else if (current && line.startsWith("    rejected: "))
      current.meta.rejected = line.slice(14);
    else if (current && line.startsWith("    "))
      current.prompt += (current.prompt ? "\n" : "") + line.slice(4);
    else current = undefined;
  }
  return items;
}

const { inputs, out, force } = parseArgs(process.argv.slice(2), {
  usage: USAGE,
});
const skipped = [];
const suspicious = [];
const items = [];
for (const path of inputs) {
  const text = readText(path);
  if (
    /^\s*\{/.test(text) &&
    /"verified"\s*:/.test(text) &&
    /"provider"\s*:/.test(text)
  ) {
    skipped.push(
      `${path}: a \`findings-eval swarm --out\` findings file holds no grades (run \`findings-eval precision --findings\` on it)`,
    );
    continue;
  }
  const rows = tables(text);
  const unknown = rows.filter((r) => !STATUSES.has(r.status));
  if (unknown.length)
    skipped.push(
      `${path}: ${unknown.length} table row(s) with no known result`,
    );
  const fromTables = rows.flatMap((r) => gateItems(r, path));
  // swarm.go:159: "$C (R reads, M not recorded)": M reads the replay answered not_recorded.
  for (const r of rows) {
    const swarm = /^(.+): cost per run$/.exec(r.gate)?.[1];
    const missed = Number(/, (\d+) not recorded\)/.exec(r.measured)?.[1] ?? 0);
    if (!swarm || missed === 0) continue;
    for (const item of fromTables)
      if (item.id.startsWith(`${swarm}: `)) item.meta.not_recorded = missed;
    suspicious.push(
      `${path}: ${swarm} answered ${missed} read(s) not_recorded, so its verdicts rest on missing tape`,
    );
  }
  const drafts = draftItems(text, path);
  const replay = /^\d+ signals, \d+ verified, \d+ notes$/m.test(text)
    ? replayItems(text, path)
    : [];
  if (!fromTables.length && !drafts.length && !replay.length) {
    skipped.push(`${path}: no gates table, DRAFT-SCORE line or replay found`);
    continue;
  }
  items.push(...fromTables, ...drafts, ...replay);
}
writeVariant({
  out,
  force,
  adapter: "findings-eval",
  sources: inputs,
  items,
  skipped,
  gaps: [
    "usage and latency_s (the outputs print spend only)",
    "model, except drafts' DRAFT-MODEL",
    "per-finding precision verdicts (precision prints totals, its details only for rows that didn't pass)",
    "traces",
  ],
  summary: {
    description: `findings-eval, ${inputs.length} output(s)`,
    suspicious: suspicious.length ? suspicious.join("; ") : undefined,
  },
});
