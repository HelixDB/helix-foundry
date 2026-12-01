// Regenerates the held-out draft sets drafts_heldout*.json: the meant set of each intent in the set's intents file, computed by the fixture generator.
// Usage: node mkheldout.mjs [--check] <fixture repo, fixture directory, or vc-fund.mjs>
// --check writes nothing and exits 1 when a set is not what the generator gives now (the fixture moved).
// Import the generator only up to its output driver; never run its file writes.
import { readFileSync, realpathSync, statSync, writeFileSync } from "node:fs";
import { registerHooks } from "node:module";
import { join, resolve } from "node:path";
import process from "node:process";
import { URL, pathToFileURL } from "node:url";

const { console } = globalThis;

// each set's notes say how the set has been used: reword a note when it is read to fix something
const sets = [
  {
    name: "drafts_heldout",
    note: "Held-out goal texts, written after the drafter and never in its prompt. Each answer is the set of company domains matching the intent at the fixture anchor. Not used by any gate.",
  },
  {
    name: "drafts_heldout2",
    note: "Held-out goal texts, written after the drafter and never in its prompt, written before the drafter was last changed for the held-out misses. Measured in three runs at the end of round 4, not one; one run was low. Each answer is the set of company domains matching the intent at the fixture anchor. Not used by any gate.",
  },
  {
    name: "drafts_heldout3",
    note: "Held-out goal texts, written in round 5 before any draft change of that round and before the second set's misses were read; each text has different wording, sectors and places from the first two sets. Each answer is the set of company domains matching the intent at the fixture anchor. Not used by any gate.",
  },
  {
    name: "drafts_heldout4",
    note: "Held-out goal texts, written in round 5 after the third set was partly read (an engine error on one of its texts led to the day-unit fix) and before any later draft change; different wording from the first three sets. Never read per text. Each answer is the set of company domains matching the intent at the fixture anchor. Not used by any gate.",
  },
];

const args = process.argv.slice(2);
const check = args.includes("--check");
const [input, ...extra] = args.filter((arg) => arg !== "--check");
if (!input || extra.length) {
  console.error("Usage: node mkheldout.mjs [--check] <fixture repo, fixture directory, or vc-fund.mjs>");
  process.exit(2);
}

const target = [
  resolve(input),
  join(input, "scripts", "vc-fund.mjs"),
  resolve(input, "../../../scripts/vc-fund.mjs"),
].find((path) => statSync(path, { throwIfNoEntry: false })?.isFile());
if (!target) throw new Error(`No VC fixture generator found at ${input}`);

const generator = pathToFileURL(realpathSync(target)).href;
const original = readFileSync(new URL(generator), "utf8");
const outputStart = original.indexOf("\nconst files = {};\n");
if (outputStart < 0) throw new Error("VC generator output boundary changed");
const source = original.slice(0, outputStart) + `
const { snapshots } = build();
export function answerFor(intent) {
  const { leads } = evaluate(snapshots[0].t, press, ANCHOR, { sectorContains: [], ...intent });
  return [...leads.keys()].sort((a, b) => a.localeCompare(b));
}
`;
const hook = registerHooks({
  load(url, context, next) {
    return url === generator
      ? { format: "module", source, shortCircuit: true }
      : next(url, context);
  },
});

const scale = process.argv.splice(2); // Use the generator’s default scale.
let answerFor;
try {
  ({ answerFor } = await import(generator));
} finally {
  hook.deregister();
  process.argv.push(...scale);
}

const stale = [];
for (const { name, note } of sets) {
  const intents = JSON.parse(readFileSync(new URL(`${name}_intents.json`, import.meta.url), "utf8"));
  const drafts = intents.map((draft) => ({ ...draft, answer: answerFor(draft.intent) }));
  const out = new URL(`${name}.json`, import.meta.url);
  const text = JSON.stringify({ note, drafts }, null, 2) + "\n";
  if (check) {
    if (readFileSync(out, "utf8") !== text) stale.push(`${name}.json`);
    continue;
  }
  writeFileSync(out, text);
  for (const { id, answer } of drafts) console.log(`${name} ${id}: ${answer.length}`);
}
if (stale.length) {
  console.error(`Stale against the fixture generator: ${stale.join(", ")}. Run node mkheldout.mjs <generator> and commit the sets as regenerated.`);
  process.exit(1);
}
