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
  until,
} from "./findings-api";

// A findings run asked for while the database is down (tests/stack/run.sh, FOUNDRY_STACK_DBDOWN=1): "up" loads the
// sample, the script stops HelixDB, "down" asks for the run, which must end without publishing or losing anything,
// the script starts HelixDB again, and "back" shows the next load's run publish.

test.describe.configure({ mode: "serial" });
const phase = process.env.FOUNDRY_STACK_PHASE;
test.skip(
  !hasOwnerToken() || !process.env.FOUNDRY_STACK_DBDOWN || !phase,
  "run through tests/stack/run.sh with FOUNDRY_STACK_DBDOWN=1",
);
test.use({ trace: "off" });

const state = "/out/dbdown-state.json";

function was(): Sample {
  expect(existsSync(state), "the up phase left no state").toBe(true);
  const w = JSON.parse(readFileSync(state, "utf8"));
  const f = (p: string) => `/v1/workspaces/${w.workspaceId}/foundry${p}`;
  return {
    ...w,
    f,
    o: (p: string) => f(`/ontologies/${w.ontologyId}${p}`),
  } as Sample;
}

test("up: the sample loads", async () => {
  test.skip(phase !== "up");
  const s = await sampleOntology("Acme database down", "acme-eval-db");
  const loadId = await loadVersion(s);
  writeFileSync(state, JSON.stringify({ ...s, loadId }));
});

test("down: a run asked for while HelixDB is stopped ends without publishing", async () => {
  test.skip(phase !== "down");
  const s = was();
  await call("POST", s.o("/findings:discover"), {});
  const ended = await until("the run to end", 15, async () => {
    const r = await call("GET", s.o("/findings?pageSize=50"));
    const run = r.latestRun;
    return run && run.status !== "FOUNDRY_FINDING_RUN_STATUS_RUNNING"
      ? r
      : undefined;
  });
  console.log("RUN WHILE DOWN", JSON.stringify(ended.latestRun));
  expect(ended.latestRun.status).toBe("FOUNDRY_FINDING_RUN_STATUS_PAUSED");
  expect(ended.findings).toEqual([]);
});

test("back: HelixDB started again, the next load's run publishes", async () => {
  test.skip(phase !== "back");
  const s = was();
  const { findings, latestRun } = await findingsRun(s, await loadVersion(s));
  expect(latestRun.status).toBe("FOUNDRY_FINDING_RUN_STATUS_PUBLISHED");
  expect((findings as Json[]).length).toBeGreaterThan(0);
});
