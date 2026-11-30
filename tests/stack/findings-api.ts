// The REST API of a stack as its owner calls it, for the specs that drive decision discovery without the browser:
// the integration listener, which serves every route (the site's allowlist leaves out those a browser never calls),
// with the install's owner token.

export type Json = any;
export const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

const integration =
  process.env.FOUNDRY_INTEGRATION_URL || "http://localhost:8081";
const token = process.env.FOUNDRY_STACK_OWNER_TOKEN || "";

export const hasOwnerToken = () => token !== "";

export async function call(
  method: string,
  p: string,
  body?: Json,
): Promise<Json> {
  const res = await fetch(`${integration}${p}`, {
    method,
    headers: {
      authorization: `Bearer ${token}`,
      "content-type": "application/json",
    },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const text = await res.text();
  // Not expect(status, message): Playwright keeps a step titled with the message for every call, and a recording polls
  // for hours, so the bodies it was handed (each several MB at 5k) piled up until reporting the test failed with
  // `RangeError: Invalid string length`.
  if (res.status >= 300)
    throw new Error(`${method} ${p}: ${res.status} ${text}`);
  return text ? JSON.parse(text) : {};
}

// until polls fn every 3 s until it returns a value, for at most `minutes`.
export async function until<T>(
  what: string,
  minutes: number,
  fn: () => Promise<T | undefined>,
): Promise<T> {
  const end = Date.now() + minutes * 60_000;
  for (;;) {
    const v = await fn();
    if (v !== undefined) return v;
    if (Date.now() > end) throw new Error(`timed out waiting for ${what}`);
    await sleep(3000);
  }
}

export const postgres = (host: string, db: string) => ({
  postgres: {
    host,
    port: 5432,
    database: db,
    user: db,
    password: db,
    disableTls: true,
  },
});

// A workspace's routes, and those of one of its ontologies.
export const foundry = (ws: string) => (p: string) =>
  `/v1/workspaces/${ws}/foundry${p}`;

const PUBLISHED = "FOUNDRY_FINDING_RUN_STATUS_PUBLISHED";
const LIVE_SYNC = [
  "CONNECTOR_SYNC_STATUS_QUEUED",
  "CONNECTOR_SYNC_STATUS_RUNNING",
];

// Sample is the sample company on one of the stack's Acme databases: a connector to it, an ontology on a new database
// of its own, and the sample's ready-made draft, current.
export type Sample = {
  workspaceId: string;
  ontologyId: string;
  connectorId: string;
  versionId: string;
  f: (p: string) => string;
  o: (p: string) => string;
};

// syncConnector syncs the sample's connector once more and waits for it. Changing a connector's config queues a sync
// of its own, which is waited out first (a connector has one sync at a time).
export async function syncConnector(s: Sample) {
  await until("the earlier sync", 10, async () => {
    const { syncs } = await call(
      "GET",
      s.f(`/connectors/${s.connectorId}/syncs`),
    );
    return (syncs ?? []).some((x: Json) => LIVE_SYNC.includes(x.status))
      ? undefined
      : true;
  });
  const { sync } = await call(
    "POST",
    s.f(`/connectors/${s.connectorId}:sync`),
    {},
  );
  await until("the sync", 10, async () => {
    const { sync: now } = await call("GET", s.f(`/connector-syncs/${sync.id}`));
    if (now.status === "CONNECTOR_SYNC_STATUS_FAILED")
      throw new Error(`sync failed: ${now.error}`);
    return now.status === "CONNECTOR_SYNC_STATUS_SUCCEEDED" ? true : undefined;
  });
}

// sampleOntology connects the stack's Acme database at host, makes an ontology and has the sample's draft made current.
// The draft calls no model, and an ontology with it is asked as of the planted data's anchor day.
export async function sampleOntology(
  label: string,
  host: string,
  sample: "acme" | "vc" = "acme",
): Promise<Sample> {
  const workspaceId = (await call("GET", "/v1/workspaces")).workspaces[0].id;
  const f = foundry(workspaceId);
  const c = await call("POST", f("/connectors"), {
    name: label,
    config: postgres(host, sample),
  });
  const connectorId = (c.connector ?? c).id;
  const s: Sample = {
    workspaceId,
    ontologyId: "",
    connectorId,
    versionId: "",
    f,
    o: f,
  };
  await syncConnector(s);
  const projects =
    (await call("GET", `/v1/projects?workspaceId=${workspaceId}`)).projects ??
    [];
  const project =
    projects[0] ??
    (await call("POST", "/v1/projects", {
      workspaceId,
      slug: "findings",
      displayName: "Findings",
    }));
  const slug = `${label.replace(/\W+/g, "-").toLowerCase()}-${Math.random().toString(36).slice(2, 8)}`;
  const tenant = (
    await call("POST", "/v1/tenants", {
      projectId: project.id,
      name: slug,
      slug,
    })
  ).tenant;
  const ont = await call("POST", f("/ontologies"), {
    name: label,
    tenantId: tenant.id,
    clientToken: `stack-${slug}`,
  });
  s.ontologyId = (ont.ontology ?? ont).id;
  s.o = (p: string) => f(`/ontologies/${s.ontologyId}${p}`);
  const set = (
    await call("POST", f("/document-sets"), {
      name: `${label} ${s.ontologyId}`,
      description: "empty",
    })
  ).set;
  const gen = (
    await call("POST", s.o(":generate"), {
      sample,
      connectorIds: [connectorId],
      documentSetIds: [set.id],
      goal: "Acme's customers",
    })
  ).generation;
  s.versionId = await until("the sample's draft", 10, async () => {
    const now = (await call("GET", s.o(`/generations/${gen.id}`))).generation;
    if (now.status === "ONTOLOGY_GENERATION_STATUS_FAILED")
      throw new Error(`the draft failed: ${now.error}`);
    return now.status === "ONTOLOGY_GENERATION_STATUS_SUCCEEDED"
      ? now.resultVersionId
      : undefined;
  });
  await call("POST", s.o(":set-current"), {
    versionId: s.versionId,
    expectedCurrentVersionId: "",
  });
  return s;
}

// loadVersion loads the sample's version, makes the load current and waits for it.
export async function loadVersion(s: Sample): Promise<string> {
  const l = await call("POST", s.o("/loads"), {
    versionId: s.versionId,
    clientToken: `stack-${Date.now()}-${Math.random()}`,
  });
  const loadId = (l.load ?? l).id;
  await until("the load", 30, async () => {
    const { load } = await call("GET", s.o(`/loads/${loadId}`));
    if (["failed", "delete_failed"].includes(load.status))
      throw new Error(`the load ${load.status}`);
    return ["ready", "partial"].includes(load.status) ? true : undefined;
  });
  await call("POST", s.o(`/loads/${loadId}:set-current`), {}).catch(
    () => undefined,
  );
  return loadId;
}

// findingsRun asks for the ontology's findings run now (it is due a quarter of an hour after the ontology is made
// otherwise) and returns the list once the run of the load is published; a failed or stale run throws.
export async function findingsRun(s: Sample, loadId: string): Promise<Json> {
  await call("POST", s.o("/findings:discover"), {}).catch(() => undefined);
  return until("the findings run of the load", 60, async () => {
    const r = await call("GET", s.o("/findings?pageSize=50"));
    const run = r.latestRun;
    if (run?.loadId !== loadId) return undefined;
    if (run.status === PUBLISHED) return r;
    if (
      [
        "FOUNDRY_FINDING_RUN_STATUS_FAILED",
        "FOUNDRY_FINDING_RUN_STATUS_STALE",
      ].includes(run.status)
    )
      throw new Error(`the findings run ${run.status}: ${JSON.stringify(run)}`);
    return undefined;
  });
}
