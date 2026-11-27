import { expect, test } from "@playwright/test";
import {
  call,
  foundry,
  hasOwnerToken,
  type Json,
  postgres,
  until,
} from "./findings-api";

// Decision discovery on the real stack with no AI provider (run.sh's default): the sample company's planted eval
// database, a load of the sample's ready-made draft, and the findings run that follows it, through the REST API as an
// owner calls it. Insights and Health show; a week on, the same version loaded again shows changes; the swarm is
// left out and the run says why. tests/stack/findings-record.spec.ts records the same data for the detectors' tests.

test.describe.configure({ mode: "serial" });
test.skip(
  !hasOwnerToken() || !!process.env.FINDINGS_RECORD,
  "run through tests/stack/run.sh, which gives the disposable owner token",
);
test.use({ trace: "off" });

const PUBLISHED = "FOUNDRY_FINDING_RUN_STATUS_PUBLISHED";
let f: (p: string) => string;
let o: (p: string) => string;
let connectorId = "";
let versionId = "";

async function sync() {
  const live = [
    "CONNECTOR_SYNC_STATUS_QUEUED",
    "CONNECTOR_SYNC_STATUS_RUNNING",
  ];
  // changing a connector's config queues a sync of its own: wait it out, a connector has one sync at a time
  await until("the earlier sync", 10, async () => {
    const { syncs } = await call("GET", f(`/connectors/${connectorId}/syncs`));
    return (syncs ?? []).some((x: Json) => live.includes(x.status))
      ? undefined
      : true;
  });
  const { sync: s } = await call(
    "POST",
    f(`/connectors/${connectorId}:sync`),
    {},
  );
  await until("the sync", 10, async () => {
    const { sync: now } = await call("GET", f(`/connector-syncs/${s.id}`));
    if (now.status === "CONNECTOR_SYNC_STATUS_FAILED")
      throw new Error(`sync failed: ${now.error}`);
    return now.status === "CONNECTOR_SYNC_STATUS_SUCCEEDED" ? true : undefined;
  });
}

// loadAndRun loads the version, asks for its findings run now and returns what the run published.
async function loadAndRun(): Promise<Json> {
  const l = await call("POST", o("/loads"), {
    versionId,
    clientToken: `findings-${Date.now()}-${Math.random()}`,
  });
  const loadId = (l.load ?? l).id;
  await until("the load", 30, async () => {
    const { load } = await call("GET", o(`/loads/${loadId}`));
    if (["failed", "delete_failed"].includes(load.status))
      throw new Error(`the load ${load.status}`);
    return ["ready", "partial"].includes(load.status) ? true : undefined;
  });
  await call("POST", o(`/loads/${loadId}:set-current`), {}).catch(
    () => undefined,
  );
  // a run is due a quarter of an hour after an ontology is made, and the owner may ask for one now
  await call("POST", o("/findings:discover"), {}).catch(() => undefined);
  return until("the findings run of the load", 30, async () => {
    const r = await call("GET", o("/findings?pageSize=50"));
    const run = r.latestRun;
    if (run?.loadId !== loadId) return undefined;
    if (run.status === PUBLISHED) return r;
    if (
      [
        "FOUNDRY_FINDING_RUN_STATUS_FAILED",
        "FOUNDRY_FINDING_RUN_STATUS_STALE",
      ].includes(run.status)
    )
      throw new Error(`the findings run ${run.status}`);
    return undefined;
  });
}

const words = (finding: Json) =>
  (finding.segments ?? []).map((s: Json) => s.text ?? "").join("");

test.beforeAll(async () => {
  const ws = (await call("GET", "/v1/workspaces")).workspaces[0].id;
  f = foundry(ws);
  const c = await call("POST", f("/connectors"), {
    name: "acme findings",
    config: postgres("acme-eval-db", "acme"),
  });
  connectorId = (c.connector ?? c).id;
  await sync();
  const projects =
    (await call("GET", `/v1/projects?workspaceId=${ws}`)).projects ?? [];
  const project =
    projects[0] ??
    (await call("POST", "/v1/projects", {
      workspaceId: ws,
      slug: "findings",
      displayName: "Findings",
    }));
  const slug = `findings-${Math.random().toString(36).slice(2, 8)}`;
  const tenant = (
    await call("POST", "/v1/tenants", {
      projectId: project.id,
      name: slug,
      slug,
    })
  ).tenant;
  const ont = await call("POST", f("/ontologies"), {
    name: "Acme findings",
    tenantId: tenant.id,
    clientToken: `findings-${slug}`,
  });
  const ontologyId = (ont.ontology ?? ont).id;
  o = (p: string) => f(`/ontologies/${ontologyId}${p}`);
  // the sample's ready-made draft: it calls no model, and pins the asked day to the anchor of the planted data
  const set = (
    await call("POST", f("/document-sets"), {
      name: `Acme findings ${ontologyId}`,
      description: "empty",
    })
  ).set;
  const gen = (
    await call("POST", o(":generate"), {
      sample: "acme",
      connectorIds: [connectorId],
      documentSetIds: [set.id],
      goal: "Acme's customers",
    })
  ).generation;
  versionId = await until("the sample's draft", 10, async () => {
    const now = (await call("GET", o(`/generations/${gen.id}`))).generation;
    if (now.status === "ONTOLOGY_GENERATION_STATUS_FAILED")
      throw new Error(`the draft failed: ${now.error}`);
    return now.status === "ONTOLOGY_GENERATION_STATUS_SUCCEEDED"
      ? now.resultVersionId
      : undefined;
  });
  await call("POST", o(":set-current"), {
    versionId,
    expectedCurrentVersionId: "",
  });
});

test("a load's findings run shows insights and Data health, and says why the swarm was left out", async () => {
  const { findings, latestRun, enabled } = await loadAndRun();
  expect(enabled).toBe(true);
  const insights = findings.filter(
    (x: Json) => x.kind === "FOUNDRY_FINDING_KIND_INSIGHT",
  );
  expect(insights.length).toBeGreaterThan(0);
  const families = new Set(insights.map((x: Json) => x.family));
  // the planted concentration and outlier are in the sample company's eval data
  expect(families).toContain("FOUNDRY_FINDING_FAMILY_CONCENTRATION");
  expect(families).toContain("FOUNDRY_FINDING_FAMILY_OUTLIER");
  expect(insights.map(words).join("\n")).toMatch(/38%/);
  // Data health: breaks and coverage notes are insights on their own tab
  expect(
    insights.some((x: Json) => x.tab === "FOUNDRY_FINDING_TAB_HEALTH"),
  ).toBe(true);
  // no AI provider: nothing is billed, every finding comes from the detectors, and the run says the swarm was left out
  expect(latestRun.agent).toBe("FOUNDRY_FINDING_AGENT_STATE_SKIPPED");
  expect(latestRun.agentReason).not.toBe("");
  expect(latestRun.usdMicros ?? "0").toBe("0");
  expect(
    findings.every((x: Json) => x.origin !== "FOUNDRY_FINDING_ORIGIN_SWARM"),
  ).toBe(true);
  const coverage = JSON.parse(latestRun.coverageJson);
  expect(coverage.skip_counts).toBeDefined();
});

test("a week on, the same version loaded again shows changes", async () => {
  const ws = (await call("GET", "/v1/workspaces")).workspaces[0].id;
  await call("PATCH", foundry(ws)(`/connectors/${connectorId}`), {
    config: postgres("acme-eval-db-7d", "acme"),
  });
  await sync();
  const { findings } = await loadAndRun();
  const changes = findings.filter(
    (x: Json) => x.kind === "FOUNDRY_FINDING_KIND_CHANGE",
  );
  expect(changes.length).toBeGreaterThan(0);
  // a change says what it was before and after, from the two loads' own answers
  expect(changes.every((x: Json) => x.change !== undefined)).toBe(true);
});
