import { expect, test } from "@playwright/test";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import {
  call,
  findingsRun,
  hasOwnerToken,
  type Json,
  loadVersion,
  type Sample,
  sampleOntology,
} from "./findings-api";

// The upgrade of a Foundry volume to this build's HelixDB (tests/stack/run.sh, FOUNDRY_STACK_UPGRADE_FROM): "before"
// loads the sample company on the released HelixDB and reads it back; "after" runs on the same volumes with the new
// image and checks the load answers the same and that findings run on it.

test.describe.configure({ mode: "serial" });
const phase = process.env.FOUNDRY_STACK_PHASE;
test.skip(!hasOwnerToken() || !phase, "run through FOUNDRY_STACK_UPGRADE_FROM");
test.use({ trace: "off" });

const state = "/out/upgrade-state.json";
// What the released HelixDB answers through the agent: counts. The folds findings measure with
// (aggregate_fold) are new in this build, so they are asked in the "after" phase only.
const reads = JSON.stringify([
  { query: { start: { type: "Account" }, return: { count: {} } } },
  { query: { start: { type: "Invoice" }, return: { count: {} } } },
  { query: { start: { type: "Subscription" }, return: { count: {} } } },
  { query: { start: { type: "Ticket" }, return: { count: {} } } },
]);
const fold = JSON.stringify([
  {
    query: {
      start: { type: "Account" },
      return: {
        aggregate: {
          at: 0,
          fns: ["count"],
          prop: "name",
          limit: 20,
          group_by: { at: 0, prop: "segment" },
        },
      },
    },
  },
]);

async function answers(
  s: Sample,
  loadId: string,
  readsJson = reads,
): Promise<Json> {
  const r = await call("POST", s.o(`/loads/${loadId}:read`), { readsJson });
  const { results } = JSON.parse(r.resultJson);
  for (const x of results) expect(x.error, JSON.stringify(x)).toBeUndefined();
  return results.map((x: Json) => x.ok.result);
}

test("before: the sample loads on the released HelixDB and answers", async () => {
  test.skip(phase !== "before");
  const s = await sampleOntology("Acme upgrade", "acme-db");
  const loadId = await loadVersion(s);
  const got = await answers(s, loadId);
  expect(got[0].count).toBeGreaterThan(0);
  writeFileSync(
    state,
    JSON.stringify({
      ontologyId: s.ontologyId,
      workspaceId: s.workspaceId,
      loadId,
      answers: got,
    }),
  );
});

test("after: the same volumes on the new HelixDB answer the same and run findings", async () => {
  test.skip(phase !== "after");
  expect(existsSync(state), "the before phase left no state").toBe(true);
  const was = JSON.parse(readFileSync(state, "utf8"));
  const f = (p: string) => `/v1/workspaces/${was.workspaceId}/foundry${p}`;
  const s = {
    workspaceId: was.workspaceId,
    ontologyId: was.ontologyId,
    f,
    o: (p: string) => f(`/ontologies/${was.ontologyId}${p}`),
  } as Sample;
  expect(await answers(s, was.loadId)).toEqual(was.answers);
  // the released HelixDB refuses this fold; the new one answers it over the volume the old one wrote
  expect(await answers(s, was.loadId, fold)).toHaveLength(1);
  const { findings, latestRun } = await findingsRun(s, was.loadId);
  expect(latestRun.status).toBe("FOUNDRY_FINDING_RUN_STATUS_PUBLISHED");
  expect(findings.length).toBeGreaterThan(0);
});
