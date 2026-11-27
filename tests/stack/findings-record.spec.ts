import { expect, test } from "@playwright/test";
import { createHash } from "node:crypto";
import {
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";

// Records the findings fixtures for backend/findings/testdata (scripts/findings-record.sh runs it, and dumps the
// stack's MySQL while it waits at each phase). FINDINGS_RECORD is acme or vc; without it every test skips.
//
// It drives the real stack through its REST API (the integration listener, with the owner's token: the site's allowlist
// leaves out routes a browser never calls, such as creating a version) as an owner does: a PostgreSQL connector to the eval database, an
// ontology on a new database, the fixture's ready-made version, a load, and the findings run that follows. At each
// phase it writes <phase>.ready beside its index.json and waits for scripts/findings-record.sh to write <phase>.done
// once it has dumped the measures, findings, runs and goals of that moment. FINDINGS_RECORD_AI=model turns the
// workspace's "Find decisions with AI" on (the stack must run FOUNDRY_STACK_MODELS=1); anything else records the
// no-AI path.
//   acme: anchor (eval-v1), anchor+7d (eval-v2, the connector pointed at the week's database), reload-1..5 (the
//         same version loaded again);
//   vc:   the fund's ready-made version drafted as the vc sample (with the model, its memos and press uploaded), the hunt goal confirmed, the seeded dismissals (X6, X13) made, then three runs of each snapshot (the fund
//         as it was, a week on, two weeks on); with the model, the hunter's variants confirmed (V6, V7) and a run.

const record = process.env.FINDINGS_RECORD || "";
const model = process.env.FINDINGS_RECORD_AI === "model";
const out = process.env.FINDINGS_RECORD_DIR || "/out/findings-record";
const runs = Number(process.env.FINDINGS_RECORD_RUNS || 3);
const reloads = Number(process.env.FINDINGS_RECORD_RELOADS || 5);
const path = (...p: string[]) => join(process.cwd(), ...p);

test.describe.configure({ mode: "serial" });
test.skip(!record, "FINDINGS_RECORD=acme|vc records the fixtures");

type Json = any;
const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));
const phases: string[] = [];
const recordings: {
  name: string;
  phases: string[];
  variants_phase?: string;
  confirmed?: string[];
}[] = [];

const integration = process.env.FOUNDRY_INTEGRATION_URL || "http://localhost:8081";
const token = process.env.FOUNDRY_STACK_OWNER_TOKEN || "";
let ws = "";
let ontologyId = "";
let connectorId = "";
let pinSetId = "";
let currentVersionId = "";
const generationOf: Record<string, string> = {};

async function call(method: string, p: string, body?: Json): Promise<Json> {
  const res = await fetch(`${integration}${p}`, {
    method,
    headers: {
      authorization: `Bearer ${token}`,
      "content-type": "application/json",
    },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const text = await res.text();
  expect(res.status, `${method} ${p}: ${text}`).toBeLessThan(300);
  return text ? JSON.parse(text) : {};
}
const f = (p: string) => `/v1/workspaces/${ws}/foundry${p}`;
const o = (p: string) => f(`/ontologies/${ontologyId}${p}`);

// until polls fn every 3 s until it returns a value, for at most `minutes`.
async function until<T>(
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

// phase tells scripts/findings-record.sh to dump the ontology now and waits for it to have.
async function phase(name: string) {
  mkdirSync(out, { recursive: true });
  writeFileSync(
    join(out, `${name}.ready`),
    JSON.stringify({ ontologyId, workspaceId: ws }),
  );
  await until(`the dump of ${name}`, 10, async () =>
    existsSync(join(out, `${name}.done`)) ? true : undefined,
  );
  phases.push(name);
}
function saveIndex() {
  writeFileSync(
    join(out, "index.json"),
    JSON.stringify({ fixture: record, recordings }, null, 1),
  );
}

// tableSource is the id the engine knows a connector table by (ontologyagent.TableSourceID).
const tableSource = (table: string) =>
  "src_" +
  createHash("sha256")
    .update(`${connectorId}\0${table}`)
    .digest("hex")
    .slice(0, 16);

function bundle(file: string, tables: string[]): Json {
  let text = readFileSync(path(file), "utf8");
  for (const t of tables)
    text = text.split(`{{table:${t}}}`).join(tableSource(t));
  // the sample's draft names its document set in one skipped item's text
  text = text.split("{{set}}").join(pinSetId);
  const left = text.match(/\{\{[^}]*\}\}/);
  if (left) throw new Error(`${file} names ${left[0]}, which nothing fills`);
  return JSON.parse(text);
}

const postgres = (host: string, db: string) => ({
  postgres: {
    host,
    port: 5432,
    database: db,
    user: db,
    password: db,
    disableTls: true,
  },
});

// sync syncs the connector once more and waits for it. Changing its config queues a sync of its own, which is waited
// out first (a connector has one sync at a time), so the one this makes reads what the config now names.
async function sync() {
  const live = ["CONNECTOR_SYNC_STATUS_QUEUED", "CONNECTOR_SYNC_STATUS_RUNNING"];
  await until("the connector's earlier sync", 10, async () => {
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
  await until("the connector's sync", 10, async () => {
    const { sync: now } = await call("GET", f(`/connector-syncs/${s.id}`));
    if (now.status === "CONNECTOR_SYNC_STATUS_FAILED")
      throw new Error(`sync failed: ${now.error}`);
    return now.status === "CONNECTOR_SYNC_STATUS_SUCCEEDED" ? true : undefined;
  });
}

// storeVersion has scripts/findings-record.sh insert a version: a local install serves no route that stores a hand-made
// agent draft, so it stores this definition as an agent_bundle version that reads no document set, with the generation
// naming the tables (of the connector, as it has them synced now) that its loads read.
async function storeVersion(
  name: string,
  definition: Json,
  tables: string[],
): Promise<{ id: string; generationId: string }> {
  const alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ";
  const ulid = () =>
    Array.from(
      { length: 26 },
      () => alphabet[Math.floor(Math.random() * alphabet.length)],
    ).join("");
  const id = ulid();
  const generationId = ulid();
  mkdirSync(out, { recursive: true });
  writeFileSync(join(out, `${name}.version.json`), JSON.stringify(definition));
  writeFileSync(
    join(out, `${name}.generation.json`),
    JSON.stringify({
      tables: tables.map((table) => ({
        connector_id: connectorId,
        table,
        sync_id: "recorded",
      })),
    }),
  );
  writeFileSync(
    join(out, `${name}.version-ready`),
    JSON.stringify({ id, generationId, ontologyId }),
  );
  await until(`the version ${name}`, 5, async () =>
    existsSync(join(out, `${name}.version-done`)) ? true : undefined,
  );
  return { id, generationId };
}

// addTable has scripts/findings-record.sh name one more table of the connector in a version's generation.
async function addTable(generationId: string, table: string) {
  const name = `addtable-${table}`;
  mkdirSync(out, { recursive: true });
  writeFileSync(
    join(out, `${name}.addtable-ready`),
    JSON.stringify({ generationId, connectorId, table }),
  );
  await until(`the table ${table} added`, 5, async () =>
    existsSync(join(out, `${name}.addtable-done`)) ? true : undefined,
  );
}

// load makes a version current and loads it, and returns the load's id once it is ready.
async function load(
  definition: Json | null,
  versionId = "",
  name = "",
  tables: string[] = [],
): Promise<{ versionId: string; loadId: string }> {
  if (definition) {
    const stored = await storeVersion(name, definition, tables);
    versionId = stored.id;
    generationOf[versionId] = stored.generationId;
    await call("POST", o(":set-current"), {
      versionId,
      expectedCurrentVersionId: currentVersionId,
    });
    currentVersionId = versionId;
  }
  const l = await call("POST", o("/loads"), {
    versionId,
    clientToken: `rec-${Date.now()}-${Math.random()}`,
  });
  const loadId = (l.load ?? l).id;
  await until("the load", 30, async () => {
    const { load: now } = await call("GET", o(`/loads/${loadId}`));
    if (["failed", "delete_failed"].includes(now.status))
      throw new Error(`the load ${now.status}`);
    return now.status === "ready" || now.status === "partial"
      ? true
      : undefined;
  });
  await call("POST", o(`/loads/${loadId}:set-current`), {}).catch(
    () => undefined,
  );
  return { versionId, loadId };
}

// oweNow has scripts/findings-record.sh make the ontology's owed run due now: a load's run is due minutes after it,
// the first a quarter of an hour after the ontology was made.
let owes = 0;
async function oweNow() {
  const name = `owe-${++owes}`;
  mkdirSync(out, { recursive: true });
  writeFileSync(join(out, `${name}.owe-ready`), JSON.stringify({ ontologyId }));
  await until(`the run made due (${name})`, 5, async () =>
    existsSync(join(out, `${name}.owe-done`)) ? true : undefined,
  );
}

// published waits for the findings run of a load to be published and returns its findings.
async function published(loadId: string, minutes = 30): Promise<Json> {
  await oweNow();
  return until("the findings run of the load", minutes, async () => {
    const r = await call("GET", o("/findings?pageSize=200"));
    const run = r.latestRun;
    if (
      run?.loadId === loadId &&
      run.status === "FOUNDRY_FINDING_RUN_STATUS_PUBLISHED"
    )
      return r;
    if (
      run?.loadId === loadId &&
      [
        "FOUNDRY_FINDING_RUN_STATUS_FAILED",
        "FOUNDRY_FINDING_RUN_STATUS_STALE",
      ].includes(run.status)
    )
      throw new Error(`the findings run ${run.status}`);
    return undefined;
  });
}

test.beforeAll(async () => {
  ws = (await call("GET", "/v1/workspaces")).workspaces[0].id;
});

test("connects the eval database and makes an ontology on a new database", async () => {
  const db = record === "acme" ? ["acme-eval-db", "acme"] : ["vc-db", "vc"];
  const c = await call("POST", f("/connectors"), {
    name: `${record} eval`,
    config: postgres(db[0], db[1]),
  });
  connectorId = (c.connector ?? c).id;
  await sync();
  const projects =
    (await call("GET", `/v1/projects?workspaceId=${ws}`)).projects ?? [];
  const project =
    projects[0] ??
    (await call("POST", "/v1/projects", {
      workspaceId: ws,
      slug: "eval",
      displayName: "Eval",
    }));
  const slug = `eval-${Math.random().toString(36).slice(2, 8)}`;
  const tenant = (
    await call("POST", "/v1/tenants", {
      projectId: project.id,
      name: slug,
      slug,
    })
  ).tenant;
  const ont = await call("POST", f("/ontologies"), {
    name: `${record} eval`,
    tenantId: tenant.id,
    clientToken: `rec-ont-${slug}`,
  });
  ontologyId = (ont.ontology ?? ont).id;
  if (model)
    await call("PATCH", f("/findings-settings"), { agentEnabled: true });
});

// draftSample stores the sample's draft as a generation of the ontology (sample.AskedAt asks an ontology that has one
// as of 2026-10-27, which the fixtures' dates are relative to) and returns its version, whose scope is the set.
async function draftSample(sample: "acme" | "vc", setId: string) {
  const gen = (
    await call("POST", o(":generate"), {
      sample,
      connectorIds: [connectorId],
      documentSetIds: [setId],
      goal: "pin the asked day to the anchor",
    })
  ).generation;
  return until("the sample's draft", 10, async () => {
    const now = (await call("GET", o(`/generations/${gen.id}`))).generation;
    if (now.status === "ONTOLOGY_GENERATION_STATUS_FAILED")
      throw new Error(`the sample's draft failed: ${now.error}`);
    return now.status === "ONTOLOGY_GENERATION_STATUS_SUCCEEDED"
      ? (now.resultVersionId as string)
      : undefined;
  });
}

async function newSet(name: string): Promise<string> {
  const set = (
    await call("POST", f("/document-sets"), {
      name: `${name} ${ontologyId}`,
      description: name,
    })
  ).set;
  return set.id;
}

// upload puts the files of a fixture directory into a set, as the site does: create, PUT to the presigned URL, complete.
async function upload(setId: string, dir: string, prefix: string) {
  for (const name of readdirSync(path(dir)).sort()) {
    const bytes = readFileSync(path(dir, name));
    const file = `${prefix}-${name}`;
    const created = await call("POST", f("/documents"), {
      name: file,
      mediaType: "text/markdown",
      sizeBytes: String(bytes.length),
      sha256: createHash("sha256").update(bytes).digest("hex"),
      clientToken: `rec-${file}`,
      setId,
    });
    if (!created.upload) continue;
    const put = await fetch(created.upload.url, {
      method: created.upload.method || "PUT",
      headers: created.upload.headers ?? {},
      body: bytes,
    });
    expect(put.status, `PUT ${file}`).toBeLessThan(300);
    await call("POST", f(`/documents/${created.document.id}:complete`), {});
  }
}

test("acme: the anchor, the week, the re-loads", async () => {
  test.skip(record !== "acme");
  await draftSample("acme", await newSet("Eval pin"));
  const tables = [
    "accounts",
    "contacts",
    "invoices",
    "subscriptions",
    "support_tickets",
    "product_usage",
    "crm_accounts",
  ];
  // One version for both snapshots, so that only what changed in the week changes a measure under the source-change
  // guard (a new version holds every signal back): it maps contacts_extra from the first load, and the table (P6's
  // newly mapped source) joins its generation's tables with the week's sync.
  const v1 = await load(
    bundle("local/acme/eval/eval-v2.json", [...tables, "contacts_extra"]),
    "",
    "eval-v2",
    tables,
  );
  // A run measures at most 200 of the catalogue's keys and the next takes up where it stopped, so a snapshot is
  // recorded after `runs` loads of its data: the state a recording holds is the last, with the earlier loads' measures.
  await published(v1.loadId);
  const anchor = [`anchor.run1`];
  await phase(anchor[0]);
  for (let i = 2; i <= runs; i++) {
    const again = await load(null, v1.versionId);
    await published(again.loadId);
    anchor.push(`anchor.run${i}`);
    await phase(anchor[i - 1]);
  }
  recordings.push({ name: "anchor", phases: anchor });

  // a week on: the same connector reads the week's database, and the ontology's version maps contacts_extra (P6)
  await call("PATCH", f(`/connectors/${connectorId}`), {
    config: postgres("acme-eval-db-7d", "acme"),
  });
  await sync();
  await addTable(generationOf[v1.versionId], "contacts_extra");
  const v2 = await load(null, v1.versionId);
  await published(v2.loadId);
  const week = [`anchor+7d.run1`];
  await phase(week[0]);
  for (let i = 2; i <= runs; i++) {
    const again = await load(null, v2.versionId);
    await published(again.loadId);
    week.push(`anchor+7d.run${i}`);
    await phase(week[i - 1]);
  }
  recordings.push({ name: "anchor+7d", phases: week });

  for (let i = 1; i <= reloads; i++) {
    const again = await load(null, v2.versionId);
    await published(again.loadId);
    await phase(`reload-${i}`);
    recordings.push({ name: `reload-${i}`, phases: [`reload-${i}`] });
  }
  saveIndex();
});

test("vc: the hunt, the dismissals, the snapshots", async () => {
  test.skip(record !== "vc");
  const planted = JSON.parse(
    readFileSync(path("tests/findings/vc/planted.json"), "utf8"),
  );
  const hunt = readFileSync(path("tests/findings/vc/hunt.json"), "utf8");
  const suffix = model ? "model" : "noai";
  // The fund's ready-made version, as a generation of the sample stores it: the day is pinned, and with the model its
  // memos and press are in the version's scope. With no AI nothing reads documents (the load would wait for a
  // provider), so none are uploaded and V3, whose round only a press release states, is not a lead of that path.
  const documents = await newSet("Fund memos and press");
  if (model) {
    await upload(documents, "tests/findings/vc/memos", "memo");
    await upload(documents, "tests/findings/vc/press", "press");
  }
  const versionId = await draftSample("vc", documents);
  await call("POST", o(":set-current"), { versionId });
  const v = await load(null, versionId);
  const goal = (
    await call("POST", o("/goals"), {
      text: "Devtools seed and Series A companies in the EU we passed on, let go cold or knew of and never met, that later raised",
      hunt: { criteriaJson: hunt },
    })
  ).goal;
  const goalId = goal.id;
  await published(v.loadId);
  await discover(goalId);

  // the seeded earlier run: X6 and X13's five are dismissed as not a fit, so no later run raises them
  const dismissed = new Set<string>(
    (planted.seeded_dismissals as { domain: string }[]).map((d) => d.domain),
  );
  const open = await call(
    "GET",
    o("/findings?kind=FOUNDRY_FINDING_KIND_LEAD&pageSize=200"),
  );
  for (const finding of open.findings ?? []) {
    const label = `${finding.lead?.subject?.id} ${finding.lead?.subject?.label}`;
    if (dismissed.has(domainOf(planted, label)))
      await call("POST", o(`/findings/${finding.fingerprint}:dismiss`), {
        reason: "FOUNDRY_DISMISS_REASON_NOT_A_FIT",
      });
  }

  const snapshots: [string, string][] = [
    ["vc", "vc-db"],
    ["vc+7d", "vc-db-7d"],
    ["vc+14d", "vc-db-14d"],
  ];
  for (const [name, host] of snapshots) {
    if (name !== "vc") {
      await call("PATCH", f(`/connectors/${connectorId}`), {
        config: postgres(host, "vc"),
      });
      await sync();
    }
    const mine: string[] = [];
    for (let i = 1; i <= runs; i++) {
      const again = await load(null, v.versionId);
      await published(again.loadId);
      await discover(goalId);
      const p = `${name}.${suffix}.run${i}`;
      await phase(p);
      mine.push(p);
    }
    const entry: (typeof recordings)[number] = {
      name: `${name}.${suffix}`,
      phases: mine,
    };
    if (model && name === "vc") {
      // the hunter's weekly pass, then the variants the generator planted confirmed, and a run with them
      await discover(goalId, true);
      const pending = await until("the hunter's variants", 20, async () => {
        const g = (await call("GET", o("/goals"))).goals.find(
          (x: Json) => x.id === goalId,
        );
        return g?.hunt?.variants?.length ? g.hunt.variants : undefined;
      });
      await phase("vc.variants");
      const confirmed: string[] = [];
      for (const variant of pending) {
        const id = variant.criteriaJson?.includes("Developer Tools")
          ? "V7"
          : variant.criteriaJson?.includes('"founded"')
            ? "V6"
            : "";
        if (!id) continue;
        await call(
          "POST",
          o(`/goals/${goalId}/variants/${variant.variant}:confirm`),
          { rev: variant.baseRev },
        );
        confirmed.push(id);
      }
      const after = await load(null, v.versionId);
      await published(after.loadId);
      await discover(goalId);
      await phase("vc.confirmed");
      entry.phases = [...mine, "vc.confirmed"];
      entry.variants_phase = "vc.variants";
      entry.confirmed = confirmed;
    }
    recordings.push(entry);
  }
  saveIndex();
});

// discover asks for the goal's pass now (Hunt now) and waits for the goal to say it ran.
async function discover(goalId: string, _weekly = false) {
  const before = (await call("GET", o("/goals"))).goals.find(
    (g: Json) => g.id === goalId,
  )?.hunt?.last?.at;
  await call("POST", o("/findings:discover"), { goalId });
  await until("the hunt's pass", 30, async () => {
    const g = (await call("GET", o("/goals"))).goals.find(
      (x: Json) => x.id === goalId,
    );
    const at = g?.hunt?.last?.at;
    return at && at !== before ? true : undefined;
  });
}

// domainOf names a lead's company by the generator's table: a company id or a twin's, or its name.
function domainOf(planted: Json, label: string): string {
  for (const p of Object.values<Json>(planted.plants)) {
    if (
      label.includes(p.company_id) ||
      (p.twin && label.includes(p.twin)) ||
      label.includes(p.name)
    )
      return p.domain;
  }
  for (const l of planted.leads as Json[]) {
    if (
      (l.company_ids as string[]).some((id) => label.includes(id)) ||
      label.includes(l.name)
    )
      return l.domain;
  }
  return "";
}
