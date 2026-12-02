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
import { call, foundry, type Json, postgres, until } from "./findings-api";
import {
  attemptsOf,
  nextPlanted,
  PLANTED_VARIANTS,
  proposedIn,
  queryCount,
  type PlantedVariant,
  type Reason,
  type RefusedConfirm,
  unconfirmedReasons,
} from "./findings-variants";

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
//         as it was, a week on, two weeks on); with the model, after the runs of the recording's first snapshot, the
//         hunter's variants confirmed (V6, V7) and a run.

const record = process.env.FINDINGS_RECORD || "";
const model = process.env.FINDINGS_RECORD_AI === "model";
const out = process.env.FINDINGS_RECORD_DIR || "/out/findings-record";
const runs = Number(process.env.FINDINGS_RECORD_RUNS || 3);
const reloads = Number(process.env.FINDINGS_RECORD_RELOADS || 5);
// FINDINGS_RECORD_SAME_LOAD=1 makes each further run of a snapshot another run over the load the first made, not a new
// load of the same data: a run measures the next of the catalogue's keys either way, and the load's minutes are saved.
const sameLoad = process.env.FINDINGS_RECORD_SAME_LOAD === "1";
// FINDINGS_RECORD_CONFIRM_FIRST=V6|V7 (model path) names the planted variant the harness confirms first; the others are
// then tried in the order the hunter proposed them. The plan's bound of 16 queries holds V7 (14) or V6 (16) beside the
// base, not both (17), so one recording confirms each.
const confirmFirst = (process.env.FINDINGS_RECORD_CONFIRM_FIRST ||
  undefined) as PlantedVariant | undefined;
if (confirmFirst && !PLANTED_VARIANTS.includes(confirmFirst))
  throw new Error(
    `FINDINGS_RECORD_CONFIRM_FIRST is V6 or V7, not ${confirmFirst}`,
  );
// The fund's snapshots to record (the 5k fund has only its base one) and where its generator wrote the fixture.
const vcSnapshots = (
  process.env.FINDINGS_RECORD_SNAPSHOTS || "vc,vc+7d,vc+14d"
).split(",");
const vcDir =
  process.env.FINDINGS_RECORD_SCALE === "5k"
    ? "tests/findings/vc/5k"
    : "tests/findings/vc";
const vcScale = process.env.FINDINGS_RECORD_SCALE === "5k" ? "5k" : "400";
const path = (...p: string[]) => join(process.cwd(), ...p);
// How long a run, and the hunt's pass it carries, may take: a harness wait and no gate. A run is the detectors' measure
// phase, the criteria pass (H1: plan §12, at most 5,000 anchor rows, 15 min at 1 request/s), the full re-check of up to
// 100 open leads on a new load (at most 16 reads each, so about 27 min at 1 request/s) and with the model the hunter's
// 15 min wall and a minute to end (swarm.HunterWall). Observed: the 400 fund 9 + 18 + 4 min; the 5k fund's run 1 with
// its pass 36 min and a run with a pass and 20 open leads 41 min. The 400 fund's pass alone, with no model, took 27 min
// on the base snapshot, 29 min a week on and over 30 min two weeks on (the criteria pass and the re-check together may
// take 15 + 27), so the pass is waited for as long as a run.
const runMinutes = process.env.FINDINGS_RECORD_SCALE === "5k" ? 90 : 60;
const huntPassMinutes =
  (process.env.FINDINGS_RECORD_SCALE === "5k" ? 90 : 60) + (model ? 16 : 0);

test.describe.configure({ mode: "serial" });
// A hunt over the 400-company fund takes ~20 minutes a run on the box, and a recording is several. The 5k fund's 160
// hits make 8 phases over 7 loads, about 26,000-34,000 background requests at 1 a second, over a UTC day's 20,000 (plan
// §12): the recording waits for the day to change (dayRoom), so it spans two UTC days at the least and usually three.
test.setTimeout(
  (process.env.FINDINGS_RECORD_SCALE === "5k" ? 72 : 12) * 60 * 60_000,
);
test.skip(!record, "FINDINGS_RECORD=acme|vc records the fixtures");

const phases: string[] = [];
const recordings: {
  name: string;
  phases: string[];
  variants_phase?: string;
  confirmed?: string[];
  unconfirmed?: Record<string, Reason>;
}[] = [];

let ws = "";
let ontologyId = "";
let connectorId = "";
let pinSetId = "";
let currentVersionId = "";

const f = (p: string) => foundry(ws)(p);
const o = (p: string) => f(`/ontologies/${ontologyId}${p}`);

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

// sync syncs the connector once more and waits for it. Changing its config queues a sync of its own, which is waited
// out first (a connector has one sync at a time), so the one this makes reads what the config now names.
async function sync() {
  const live = [
    "CONNECTOR_SYNC_STATUS_QUEUED",
    "CONNECTOR_SYNC_STATUS_RUNNING",
  ];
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

// runAgain is a further run over a snapshot already loaded: a new load of the version, or the run of the same load
// again. It returns the load the run was of and the run, for the next.
async function runAgain(
  versionId: string,
  last: { loadId: string; runId: string },
): Promise<{ loadId: string; runId: string }> {
  const loadId = sameLoad ? last.loadId : (await load(null, versionId)).loadId;
  const r = await published(loadId, 30, last.runId);
  return { loadId, runId: r.latestRun.id };
}

// load makes a version current and loads it, and returns the load's id once it is ready.
async function load(
  definition: Json | null,
  versionId = "",
  name = "",
  tables: string[] = [],
): Promise<{ versionId: string; loadId: string }> {
  if (definition) {
    versionId = (await storeVersion(name, definition, tables)).id;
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
async function oweNow(hunt = false) {
  const name = `owe-${++owes}`;
  mkdirSync(out, { recursive: true });
  writeFileSync(
    join(out, `${name}.owe-ready`),
    JSON.stringify({ ontologyId, hunt }),
  );
  await until(`the run made due (${name})`, 5, async () =>
    existsSync(join(out, `${name}.owe-done`)) ? true : undefined,
  );
}

// dayRoom has scripts/findings-record.sh hold the recording until the workspace's UTC day has room for another load's
// runs. The day's 20,000 background Helix requests are a plan bound (§12) and a recording of many loads can need more
// than one day of them: it waits for the day to change, up to a day and a half, and never goes round the bound.
let days = 0;
async function dayRoom() {
  const name = `day-${++days}`;
  mkdirSync(out, { recursive: true });
  writeFileSync(
    join(out, `${name}.day-ready`),
    JSON.stringify({ ontologyId, workspaceId: ws }),
  );
  await until(`room in the day's requests (${name})`, 36 * 60, async () =>
    existsSync(join(out, `${name}.day-done`)) ? true : undefined,
  );
}

// published waits for the findings run of a load to be published and returns its findings. After is the run a
// published one of the load must be later than, for a load run again.
async function published(
  loadId: string,
  minutes = runMinutes,
  after = "",
): Promise<Json> {
  await oweNow();
  let seen = "no run yet";
  try {
    return await until("the findings run of the load", minutes, async () => {
      const r = await call("GET", o("/findings?pageSize=200"));
      const run = r.latestRun;
      if (run?.id === after) return undefined;
      if (run?.loadId === loadId) seen = run.status;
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
  } catch (e) {
    // a run deferred or incomplete at the end is what the day's request bound or a paused database leaves
    throw new Error(`${(e as Error).message} (the load's last run: ${seen})`);
  }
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
// as of 2026-10-27, or of its asOf day, which the fixtures' dates are relative to) and returns its version, whose scope
// is the set.
async function draftSample(
  sample: "acme" | "vc",
  setId: string,
  asOf?: string,
) {
  const gen = (
    await call("POST", o(":generate"), {
      sample,
      connectorIds: [connectorId],
      documentSetIds: [setId],
      goal: "pin the asked day to the anchor",
      ...(asOf ? { asOf } : {}),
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
      clientToken: `rec-${createHash("sha256").update(file).digest("hex").slice(0, 40)}`,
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
  // the sample's draft pins the day; the eval versions, which are loaded, name its empty set in one skipped item
  pinSetId = await newSet("Eval pin");
  await draftSample("acme", pinSetId);
  const tables = [
    "accounts",
    "contacts",
    "invoices",
    "subscriptions",
    "support_tickets",
    "product_usage",
    "crm_accounts",
  ];
  const v1 = await load(
    bundle("local/acme/eval/eval-v1.json", tables),
    "",
    "eval-v1",
    tables,
  );
  // The model path also records a goal lens: a metric goal on the subscriptions the rule renewal_due flags, made once a
  // load is current (its query is read when it is made). The no-AI path has no goal, so its plants stay as scored.
  if (model) {
    await call("POST", o("/goals"), {
      text: "Contact at-risk renewals",
      metric: {
        queryJson: JSON.stringify({
          start: { type: "Subscription" },
          filters: [{ at: 0, holds: "renewal_due" }],
          return: { count: { distinct_at: 0 } },
        }),
        pointer: "/count",
      },
    });
  }
  // A run measures at most 200 of the catalogue's keys and the next takes up where it stopped, so a snapshot is
  // recorded after `runs` loads of its data: the state a recording holds is the last, with the earlier loads' measures.
  let last = {
    loadId: v1.loadId,
    runId: (await published(v1.loadId)).latestRun.id,
  };
  const anchor = [`anchor.run1`];
  await phase(anchor[0]);
  for (let i = 2; i <= runs; i++) {
    last = await runAgain(v1.versionId, last);
    anchor.push(`anchor.run${i}`);
    await phase(anchor[i - 1]);
  }
  recordings.push({ name: "anchor", phases: anchor });

  // a week on: the same connector reads the week's database, and the same version is loaded again (a new version
  // holds every signal back under the source-change guard, so P3 and P4 are recorded on it)
  await call("PATCH", f(`/connectors/${connectorId}`), {
    config: postgres("acme-eval-db-7d", "acme"),
  });
  await sync();
  // the week's database is asked a week on (the plan's P5 row against its decision 15: the sample is pinned to the anchor
  // unless its newest draft names a later day)
  await draftSample("acme", pinSetId, "2026-11-03");
  const v1week = await load(null, v1.versionId);
  last = {
    loadId: v1week.loadId,
    runId: (await published(v1week.loadId)).latestRun.id,
  };
  const week = [`anchor+7d.run1`];
  await phase(week[0]);
  for (let i = 2; i <= runs; i++) {
    last = await runAgain(v1.versionId, last);
    week.push(`anchor+7d.run${i}`);
    await phase(week[i - 1]);
  }
  recordings.push({ name: "anchor+7d", phases: week });

  // then the version that maps contacts_extra, which the week's database brings (P6): every measure's baseline is
  // under the other version, so what it changed is held back
  const v2 = await load(
    bundle("local/acme/eval/eval-v2.json", [...tables, "contacts_extra"]),
    "",
    "eval-v2",
    [...tables, "contacts_extra"],
  );
  await published(v2.loadId);
  await phase("anchor+7d.v2");
  recordings.push({ name: "anchor+7d.v2", phases: ["anchor+7d.v2"] });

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
  const planted = JSON.parse(readFileSync(path(vcDir, "planted.json"), "utf8"));
  const hunt = readFileSync(path(vcDir, "hunt.json"), "utf8");
  const suffix = model ? "model" : "noai";
  // The fund's ready-made version, as a generation of the sample stores it: the day is pinned, and its memos and press
  // are in the version's scope. With no AI they are read from the extraction shipped with the sample, which an upload
  // is allowed only once the ontology is the sample's: the draft comes first.
  const documents = await newSet("Fund memos and press");
  const versionId = await draftSample("vc", documents);
  await call("POST", o(":set-current"), { versionId });
  await upload(documents, "tests/findings/vc/memos", "memo");
  await upload(documents, "tests/findings/vc/press", "press");
  const v = await load(null, versionId);
  const goal = (
    await call("POST", o("/goals"), {
      text: "Devtools seed and Series A companies in the EU we passed on, let go cold or knew of and never met, that later raised",
      hunt: { criteriaJson: hunt },
    })
  ).goal;
  const goalId = goal.id;
  // the 5k fund's row is every hit within ⌈hits/20⌉ runs of 20: that many passes, two of them before the loops
  const hits = (planted.snapshots["vc.sql"].leads as string[]).filter(
    (d) =>
      !(planted.seeded_dismissals as { domain: string }[]).some(
        (x) => x.domain === d,
      ),
  ).length;
  const loops = process.env.FINDINGS_RECORD_RUNS
    ? runs
    : vcScale === "5k"
      ? Math.max(1, Math.ceil(hits / 20) - 2)
      : runs;
  await published(v.loadId);
  // at 5k the plan counts runs of 20 leads, so each pass is a phase of its own: the first run's 20 are the leads here
  const passes: string[] = [];
  if (vcScale === "5k") {
    passes.push(`vc.${suffix}.pass1`);
    await phase(passes[0]);
  }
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

  const snapshots = (
    [
      ["vc", "vc-db"],
      ["vc+7d", "vc-db-7d"],
      ["vc+14d", "vc-db-14d"],
    ] as [string, string][]
  ).filter(([name]) => vcSnapshots.includes(name));
  for (const [name, host] of snapshots) {
    if (name !== "vc") {
      await call("PATCH", f(`/connectors/${connectorId}`), {
        config: postgres(host, "vc"),
      });
      await sync();
    }
    const mine: string[] = [];
    if (vcScale === "5k") {
      passes.push(`vc.${suffix}.pass2`);
      await phase(passes[1]);
      mine.push(...passes);
    }
    for (let i = 1; i <= loops; i++) {
      await dayRoom();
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
    if (model && name === snapshots[0][0]) {
      // the hunter's weekly pass, then the variants the generator planted confirmed, and a run with them: on the first
      // snapshot the recording holds (a recording of one snapshot is in a stack of its own, so each has this stage)
      await discover(goalId, true);
      const pending = await until("the hunter's variants", 20, async () => {
        const g = (await call("GET", o("/goals"))).goals.find(
          (x: Json) => x.id === goalId,
        );
        return g?.hunt?.variants?.length ? g.hunt.variants : undefined;
      });
      await phase(`${name}.variants`);
      const confirmed: string[] = [];
      const refusedConfirm: Partial<Record<PlantedVariant, RefusedConfirm>> =
        {};
      const everProposed = new Set<string>();
      const huntNow = async () =>
        (await call("GET", o("/goals"))).goals.find(
          (x: Json) => x.id === goalId,
        ).hunt;
      // a confirm moves the criteria's revision and drops the other suggestions, so one is confirmed a pass: the
      // hunter's pass on the new revision proposes the next planted one again. A confirm code refuses leaves the
      // suggestions as they were: the next planted one is tried from the same list.
      let hunt = {
        variants: pending,
        criteriaJson: (await huntNow()).criteriaJson,
      };
      for (;;) {
        for (const id of proposedIn(hunt.variants, hunt.criteriaJson))
          everProposed.add(id);
        const next = nextPlanted(
          hunt.variants,
          hunt.criteriaJson,
          [...confirmed, ...Object.keys(refusedConfirm)],
          confirmFirst,
        );
        if (!next) break;
        try {
          await call(
            "POST",
            o(`/goals/${goalId}/variants/${next.variant.variant}:confirm`),
            { rev: next.variant.baseRev },
          );
        } catch (e) {
          // code refuses a confirm with 400 (the criteria's own check, the bound of 16 queries among them) or 409 (the
          // revision moved); anything else is a failed call and fails the recording
          const status = Number(/: (\d{3}) /.exec(String(e))?.[1] ?? 0);
          if (status !== 400 && status !== 409) throw e;
          refusedConfirm[next.id] = {
            status,
            queries: queryCount(hunt.criteriaJson),
          };
          continue;
        }
        confirmed.push(next.id);
        await dayRoom();
        const after = await load(null, v.versionId);
        await published(after.loadId);
        await discover(goalId);
        const now = await huntNow();
        hunt = { variants: now.variants ?? [], criteriaJson: now.criteriaJson };
      }
      if (!confirmed.length) {
        await dayRoom();
        const after = await load(null, v.versionId);
        await published(after.loadId);
        await discover(goalId);
      }
      await phase(`${name}.confirmed`);
      entry.phases = [...mine, `${name}.confirmed`];
      entry.variants_phase = `${name}.variants`;
      entry.confirmed = confirmed;
      // the planted change the criteria had no room for after the first (a path needs 3 more queries of the 16, a synonym
      // 1) is refused by the hunter and never appears: the index says why each unconfirmed one was not, from the
      // hunter's stored attempts (the dump of the last pass), the confirm calls and the room the criteria left
      const goalsDump = join(out, `${name}.confirmed.goals.jsonl`);
      entry.unconfirmed = unconfirmedReasons(confirmed, {
        everProposed: [...everProposed],
        pending: hunt.variants,
        criteriaJson: hunt.criteriaJson,
        attempts: existsSync(goalsDump)
          ? attemptsOf(readFileSync(goalsDump, "utf8"), goalId)
          : [],
        refusedConfirm,
      });
    }
    recordings.push(entry);
  }
  saveIndex();
});

// discover makes the goal's pass due now and waits for the goal to say it ran. The API's Hunt now is once a day a goal,
// and a recording makes several passes a day, so the recorder's script makes it due.
async function discover(goalId: string, _weekly = false) {
  const before = (await call("GET", o("/goals"))).goals.find(
    (g: Json) => g.id === goalId,
  )?.hunt?.last?.at;
  await oweNow(true);
  const last = await until("the hunt's pass", huntPassMinutes, async () => {
    const g = (await call("GET", o("/goals"))).goals.find(
      (x: Json) => x.id === goalId,
    );
    const at = g?.hunt?.last?.at;
    return at && at !== before ? g.hunt.last : undefined;
  });
  // a pass the day's request bound or the database cut short is no pass of the recording: say so, do not record it
  if (
    ["FOUNDRY_HUNT_OUTCOME_BUDGET", "FOUNDRY_HUNT_OUTCOME_PAUSED"].includes(
      last.outcome,
    )
  )
    throw new Error(
      `the hunt's pass ended ${last.outcome}: ${JSON.stringify(last)}`,
    );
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
