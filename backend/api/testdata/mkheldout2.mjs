// Regenerates drafts_heldout2.json: the meant set of each intent in drafts_heldout2_intents.json, computed by the fixture generator.
// Usage: node mkheldout.mjs <fixture repo, fixture directory, or vc-fund.mjs>
// Import the generator only up to its output driver; never run its file writes.
import { console } from "node:console";
import { readFileSync, realpathSync, statSync, writeFileSync } from "node:fs";
import { registerHooks } from "node:module";
import { join, resolve } from "node:path";
import process from "node:process";
import { URL, pathToFileURL } from "node:url";

const [input, ...extra] = process.argv.slice(2);
if (!input || extra.length) {
  console.error("Usage: node mkheldout.mjs <fixture repo, fixture directory, or vc-fund.mjs>");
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

const args = process.argv.splice(2); // Use the generator’s default scale.
let answerFor;
try {
  ({ answerFor } = await import(generator));
} finally {
  hook.deregister();
  process.argv.push(...args);
}

const intents = JSON.parse(readFileSync(new URL("drafts_heldout2_intents.json", import.meta.url), "utf8"));
const drafts = intents.map((draft) => ({ ...draft, answer: answerFor(draft.intent) }));
const note = "Held-out goal texts, written after the drafter and never in its prompt, written before the drafter was last changed for the held-out misses; measured once at the end. Each answer is the set of company domains matching the intent at the fixture anchor. Not used by any gate.";
writeFileSync(
  new URL("drafts_heldout2.json", import.meta.url),
  JSON.stringify({ note, drafts }, null, 2) + "\n",
);
for (const { id, answer } of drafts) console.log(`${id}: ${answer.length}`);
