import { expect, test, type Locator, type Page } from "@playwright/test";
import * as toml from "smol-toml";
import { ACME_SPLIT } from "../../mock/fixtures/acme-split";
import type {
  ConnectorSyncResponse,
  FoundryLoad,
  ListConnectorsResponse,
  ListLoadsResponse,
  ListOntologiesResponse,
  OntologyGenerationResponse,
  OntologyVersionResponse,
} from "../../src/shared/wfe";
import { SAMPLE } from "../../src/web/areas/ontology/sample";

// Reloading subgraphs of a real load (the L5 contract), on the local stack
// with an AI provider and foundry.ontology.split_subgraphs and
// foundry.graph.remap_in_place on (run.sh's FOUNDRY_STACK_SUBGRAPHS=1, with
// FOUNDRY_STACK_BEDROCK=1 or FOUNDRY_STACK_MODELS=1). run.sh runs it twice:
// `split` loads the sample company and splits its draft into core, billing
// and usage (the engine contract's worked split), which moves the load in
// place; then run.sh pays three of the sample's unpaid invoices and changes
// one month's usage at the source; `reload` syncs, reloads billing alone
// through the Loads, checks a reload's token and conflicts, keeps the
// snapshots a load holds while syncs replace them, moves the load to a
// version that adds an invoice prop through the Load dialog, and offers the
// full load for one that changes what invoices are identified by. Without
// FOUNDRY_STACK_SUBGRAPHS_PHASE every test skips.

const phase = process.env.FOUNDRY_STACK_SUBGRAPHS_PHASE || "";
const ORIGIN = process.env.FOUNDRY_URL || "http://localhost:3000";
test.describe.configure({ mode: "serial" });
test.skip(!phase, "tests/stack/run.sh runs it with FOUNDRY_STACK_SUBGRAPHS=1");

/** The WFE through the site's /papi, as the app calls it: its JSON. */
async function wfe<T>(
  page: Page,
  method: "GET" | "POST" | "PATCH",
  path: string,
  data?: object,
): Promise<T> {
  const res = await send(page, method, path, data);
  const body = await res.text();
  expect(res.status(), `${method} ${path}: ${body}`).toBe(200);
  return JSON.parse(body) as T;
}

/** The same call, whatever it answers. */
async function send(
  page: Page,
  method: "GET" | "POST" | "PATCH",
  path: string,
  data?: object,
) {
  if (method === "GET") return page.request.get(`${ORIGIN}/papi${path}`);
  const { token } = await (
    await page.request.get(`${ORIGIN}/papi/csrf`)
  ).json();
  return page.request.fetch(`${ORIGIN}/papi${path}`, {
    method,
    data: data ?? {},
    headers: { origin: ORIGIN, "x-helix-csrf": token },
  });
}

/** The install's one workspace's Foundry routes, and the sample's. */
async function paths(page: Page) {
  const { workspaces } = await wfe<{ workspaces: { id: string }[] }>(
    page,
    "GET",
    "/v1/workspaces",
  );
  const ws = `/v1/workspaces/${workspaces[0]!.id}/foundry`;
  const { ontologies } = await wfe<ListOntologiesResponse>(
    page,
    "GET",
    `${ws}/ontologies`,
  );
  const sample = (ontologies || []).find((o) => o.name === SAMPLE.ontology);
  return {
    ws,
    o: sample ? `${ws}/ontologies/${sample.id}` : undefined,
    ontology: sample,
  };
}

/** The sample's routes, once it exists. */
async function sample(page: Page) {
  const p = await paths(page);
  expect(p.o, "the sample company's ontology").toBeTruthy();
  return { ...p, o: p.o!, ontology: p.ontology! };
}

/** The sample's current load, as the loads list has it. */
async function currentLoad(page: Page, o: string) {
  const { loads } = await wfe<ListLoadsResponse>(page, "GET", `${o}/loads`);
  return (loads || []).find((l) => l.current);
}

const row = (l: FoundryLoad | undefined, name: string) =>
  l?.subgraphs?.find((s) => s.name === name);

/** Polls until `check` holds of the current load; the load then. */
async function untilLoad(
  page: Page,
  o: string,
  check: (l: FoundryLoad | undefined) => boolean,
  timeout = 20 * 60_000,
) {
  let seen: FoundryLoad | undefined;
  await expect
    .poll(
      async () => {
        seen = await currentLoad(page, o);
        return check(seen);
      },
      { timeout, intervals: [5_000] },
    )
    .toBe(true);
  return seen!;
}

/** The newest job of the current load once it ended: its status and error. */
async function untilJobEnds(page: Page, o: string, jobId: string) {
  const l = await untilLoad(page, o, (l) => {
    const j = l?.jobs?.find((x) => x.id === jobId);
    return !!j && j.status !== "queued" && j.status !== "running";
  });
  return l.jobs!.find((x) => x.id === jobId)!;
}

/** Revises `versionId` and waits for its version; the new version's id. */
async function revise(page: Page, o: string, versionId: string, body: object) {
  const { generation } = await wfe<OntologyGenerationResponse>(
    page,
    "POST",
    `${o}/versions/${versionId}:revise`,
    body,
  );
  let done = generation!;
  await expect
    .poll(
      async () => {
        done = (
          await wfe<OntologyGenerationResponse>(
            page,
            "GET",
            `${o}/generations/${generation!.id}`,
          )
        ).generation!;
        expect(done.status, done.error).not.toBe(
          "ONTOLOGY_GENERATION_STATUS_FAILED",
        );
        return done.status;
      },
      { timeout: 10 * 60_000, intervals: [3_000] },
    )
    .toBe("ONTOLOGY_GENERATION_STATUS_SUCCEEDED");
  expect(done.resultVersionId).toBeTruthy();
  return done.resultVersionId!;
}

/** Makes `versionId` current over `expected`; set-current's answer. */
const makeCurrent = (
  page: Page,
  o: string,
  versionId: string,
  expected: string,
) =>
  wfe<OntologyVersionResponse>(page, "POST", `${o}:set-current`, {
    versionId,
    expectedCurrentVersionId: expected,
  });

/** Syncs the sample's database and waits for the sync to succeed. */
async function syncSample(page: Page, ws: string) {
  const { connectors } = await wfe<ListConnectorsResponse>(
    page,
    "GET",
    `${ws}/connectors`,
  );
  const db = (connectors || []).find((c) => c.name === SAMPLE.database.name);
  expect(db, "the sample's database connection").toBeTruthy();
  const { sync } = await wfe<ConnectorSyncResponse>(
    page,
    "POST",
    `${ws}/connectors/${db!.id}:sync`,
    {},
  );
  await expect
    .poll(
      async () =>
        (
          await wfe<ConnectorSyncResponse>(
            page,
            "GET",
            `${ws}/connector-syncs/${sync.id}`,
          )
        ).sync.status,
      { timeout: 10 * 60_000, intervals: [3_000] },
    )
    .toBe("CONNECTOR_SYNC_STATUS_SUCCEEDED");
}

/** Reloads `subgraphs` of the current load through the WFE: the answer. */
const reload = (page: Page, o: string, loadId: string, body: object) =>
  send(page, "POST", `${o}/loads/${loadId}:reload`, body);

/** The current load's reload jobs that are queued or running. */
const liveReloads = (l: FoundryLoad | undefined) =>
  (l?.jobs || []).filter(
    (j) =>
      j.kind === "reload" && (j.status === "queued" || j.status === "running"),
  );

/**
 * The reload job `before` (the current load, read before it was started)
 * didn't have, once it ended: a reload of a few rows can start and end
 * between two reads of the loads.
 */
async function untilNewReloadEnds(page: Page, o: string, before: FoundryLoad) {
  const known = new Set((before.jobs || []).map((j) => j.id));
  const fresh = (l: FoundryLoad | undefined) =>
    l?.jobs?.find((j) => j.kind === "reload" && !known.has(j.id));
  const l = await untilLoad(page, o, (l) => {
    const j = fresh(l);
    return !!j && j.status !== "queued" && j.status !== "running";
  });
  return fresh(l)!;
}

/** The overview's table of the current load's subgraphs, and a row's status. */
const grid = (page: Page) =>
  page.getByRole("grid", { name: "Subgraphs of the current load" });
const statusOf = (page: Page, name: string): Locator =>
  grid(page)
    .getByRole("row")
    .filter({
      has: page.locator('[aria-colindex="1"]').getByText(name, { exact: true }),
    })
    .locator('[aria-colindex="2"]');

/** Opens the overview's Loads afresh. */
async function openLoads(page: Page, ontologyId: string) {
  await page.goto(`/ontology/${ontologyId}`);
  await page.goto(`/ontology/${ontologyId}#loads`);
  await expect(grid(page)).toBeVisible({ timeout: 60_000 });
}

/** Opens the header's Load dialog on Reload subgraphs. */
async function reloadSubgraphs(page: Page) {
  await page
    .getByRole("main")
    .getByRole("button", { name: "Load data" })
    .first()
    .click();
  await page.getByRole("radio", { name: "Reload subgraphs" }).click();
}

test.describe("split", () => {
  test.skip(phase !== "split");

  test("loads the sample company", async ({ page }) => {
    await page.goto("/ontology/sample");
    await expect(
      page.getByRole("heading", { level: 1, name: /sample company/ }),
    ).toBeVisible();
    // The tour connects its database, uploads its documents, drafts and
    // loads: wait for the load.
    await expect
      .poll(
        async () => {
          const { o } = await paths(page);
          if (!o) return false;
          const l = await currentLoad(page, o);
          return l?.status === "ready" || l?.status === "partial";
        },
        { timeout: 25 * 60_000, intervals: [10_000] },
      )
      .toBe(true);
    const { o } = await sample(page);
    // Its version declares no subgraphs yet.
    expect((await currentLoad(page, o))?.subgraphs ?? []).toEqual([]);
  });

  test("splits it into core, billing and usage, which moves the load in place", async ({
    page,
  }) => {
    const { o, ontology } = await sample(page);
    const whole = ontology.currentVersionId!;
    const before = (await currentLoad(page, o))!;
    const split = await revise(page, o, whole, { partition: ACME_SPLIT });
    const made = await makeCurrent(page, o, split, whole);
    expect(made.loadMove, JSON.stringify(made.loadMove)).toMatchObject({
      loadId: before.id,
      moved: {},
    });
    const l = await untilLoad(page, o, (l) => (l?.subgraphs?.length ?? 0) > 0);
    expect(l.id).toBe(before.id);
    expect(l.subgraphs!.map((s) => s.name).sort()).toEqual([
      "billing",
      "core",
      "usage",
    ]);
    for (const s of l.subgraphs!)
      expect(s, s.name).toMatchObject({
        status: "FOUNDRY_LOAD_SUBGRAPH_STATUS_READY",
        tablesBehind: 0,
      });
    await openLoads(page, ontology.id);
    for (const name of ["core", "billing", "usage"])
      await expect(statusOf(page, name)).toContainText("Up to date");
  });
});

test.describe("reload", () => {
  test.skip(phase !== "reload");

  test("a sync puts billing and usage behind, not core", async ({ page }) => {
    const { ws, o, ontology } = await sample(page);
    await syncSample(page, ws);
    const l = await untilLoad(
      page,
      o,
      (l) =>
        (row(l, "billing")?.tablesBehind ?? 0) > 0 &&
        (row(l, "usage")?.tablesBehind ?? 0) > 0,
      5 * 60_000,
    );
    expect(row(l, "core")?.tablesBehind ?? 0).toBe(0);
    await openLoads(page, ontology.id);
    await expect(statusOf(page, "billing")).toContainText("synced since");
    await expect(statusOf(page, "usage")).toContainText("synced since");
    await expect(statusOf(page, "core")).toContainText("Up to date");
  });

  test("reloads billing alone from its row, in place", async ({ page }) => {
    const { o, ontology } = await sample(page);
    const before = (await currentLoad(page, o))!;
    await openLoads(page, ontology.id);
    await page
      .getByRole("button", { name: "Reload billing", exact: true })
      .click();
    const dialog = page.getByRole("dialog", {
      name: /^Reload subgraphs of v\d+\?$/,
    });
    await expect(
      dialog.getByRole("checkbox", { name: /^billing\b/ }),
    ).toBeChecked();
    await dialog.getByRole("button", { name: "Reload 1 subgraph" }).click();
    const job = await untilNewReloadEnds(page, o, before);
    expect(job, job.error).toMatchObject({
      kind: "reload",
      status: "succeeded",
      subgraphs: ["billing"],
    });
    // The same load, at the same version: no new load was written.
    const after = (await currentLoad(page, o))!;
    expect(after).toMatchObject({ id: before.id, versionId: before.versionId });
    expect(row(after, "billing")?.tablesBehind).toBe(0);
    expect(row(after, "usage")?.tablesBehind ?? 0).toBeGreaterThan(0);
    await openLoads(page, ontology.id);
    await expect(statusOf(page, "billing")).toContainText("Up to date");
    await expect(statusOf(page, "usage")).toContainText("synced since");
  });

  test("takes a reload's token once, and refuses what conflicts", async ({
    page,
  }) => {
    const { o, ontology } = await sample(page);
    const l = (await currentLoad(page, o))!;
    const unknown = await reload(page, o, l.id, {
      subgraphs: ["nope"],
      clientToken: "stack-nope",
    });
    expect(unknown.status()).toBe(400);
    expect(await unknown.text()).toContain("declares no subgraph `nope`");

    const first = await reload(page, o, l.id, {
      subgraphs: ["usage"],
      clientToken: "stack-u1",
    });
    expect(first.status(), await first.text()).toBe(200);
    // The same request again is the same job.
    const again = await reload(page, o, l.id, {
      subgraphs: ["usage"],
      clientToken: "stack-u1",
    });
    expect(again.status(), await again.text()).toBe(200);
    const live = liveReloads(await currentLoad(page, o));
    expect(live).toHaveLength(1);
    // The token with another selection, and another reload while it runs.
    const reused = await reload(page, o, l.id, {
      subgraphs: ["core"],
      clientToken: "stack-u1",
    });
    expect(reused.status()).toBe(400);
    expect(await reused.text()).toContain(
      "client_token was already used for another job",
    );
    const busy = await reload(page, o, l.id, {
      subgraphs: ["core"],
      clientToken: "stack-c1",
    });
    expect(busy.status()).not.toBe(200);
    expect(await busy.text()).toContain("queued or running");
    // A set-current while it runs keeps the load where it is.
    const split = ontology.currentVersionId!;
    const whole = (
      await wfe<{ versions?: { id: string; version?: number }[] }>(
        page,
        "GET",
        `${o}/versions`,
      )
    ).versions!.find((v) => v.id !== split && v.version === 1)!.id;
    const kept = await makeCurrent(page, o, whole, split);
    expect(kept.loadMove?.kept?.message ?? "").toContain("subgraph reload");
    await makeCurrent(page, o, split, whole);

    const job = await untilJobEnds(page, o, live[0]!.id);
    expect(job.status, job.error).toBe("succeeded");
    expect((await currentLoad(page, o))?.versionId).toBe(split);
    await openLoads(page, ontology.id);
    await expect(statusOf(page, "usage")).toContainText("Up to date");
  });

  test("keeps the snapshots a load holds while syncs replace them", async ({
    page,
  }) => {
    test.setTimeout(30 * 60_000);
    const { ws, o } = await sample(page);
    await syncSample(page, ws);
    await syncSample(page, ws);
    // Past the stack's 2 minute grace, so the sweeper has deleted the
    // snapshots no load holds.
    await page.waitForTimeout(5 * 60_000);
    const l = (await currentLoad(page, o))!;
    const res = await reload(page, o, l.id, {
      subgraphs: ["usage"],
      clientToken: "stack-u2",
    });
    expect(res.status(), await res.text()).toBe(200);
    const job = await untilNewReloadEnds(page, o, l);
    expect(job.status, job.error).toBe("succeeded");
  });

  test("moves the load to a version that adds an invoice prop, from the Load dialog", async ({
    page,
  }) => {
    const { o, ontology } = await sample(page);
    const from = ontology.currentVersionId!;
    const { version } = await wfe<OntologyVersionResponse>(
      page,
      "GET",
      `${o}/versions/${from}`,
    );
    const definition = version!.definition as {
      ontology_toml: string;
      mappings_toml: string;
    };
    const types = toml.parse(definition.ontology_toml).types as Record<
      string,
      { props: Record<string, string> }
    >;
    const mappings = toml.parse(definition.mappings_toml).mappings as Record<
      string,
      { bind: Record<string, { props?: Record<string, string> }> }
    >;
    const invoice = types.Invoice!,
      invoices = mappings.invoices!;
    const next = await revise(page, o, from, {
      edits: [
        {
          put: {
            itemId: "type.Invoice",
            toml: toml.stringify({
              types: {
                Invoice: {
                  ...invoice,
                  props: { ...invoice.props, account_ref: "string" },
                },
              },
            }),
          },
        },
        {
          put: {
            itemId: "mapping.invoices",
            toml: toml.stringify({
              mappings: {
                invoices: {
                  ...invoices,
                  bind: {
                    ...invoices.bind,
                    invoice: {
                      ...invoices.bind.invoice,
                      props: {
                        ...invoices.bind.invoice!.props,
                        account_ref: "account_id",
                      },
                    },
                  },
                },
              },
            }),
          },
        },
      ],
    });
    await makeCurrent(page, o, next, from);
    const kept = await untilLoad(
      page,
      o,
      (l) => l?.remapVersionId === next,
      60_000,
    );

    await openLoads(page, ontology.id);
    await reloadSubgraphs(page);
    const dialog = page.getByRole("dialog", {
      name: /^Move the current load to version \d+\?$/,
    });
    await expect(
      dialog.getByRole("checkbox", { name: /^billing\b/ }),
    ).toBeChecked();
    await expect(dialog).toContainText(/changed in v\d+/);
    await dialog.getByRole("button", { name: "Reload 1 subgraph" }).click();
    const job = await untilNewReloadEnds(page, o, kept);
    expect(job, job.error).toMatchObject({
      status: "succeeded",
      subgraphs: ["billing"],
    });
    const moved = (await currentLoad(page, o))!;
    expect(moved).toMatchObject({ id: kept.id, versionId: next });
    expect(moved.remapVersionId).toBeUndefined();
    await openLoads(page, ontology.id);
    await expect(statusOf(page, "billing")).toContainText("Up to date");
  });

  test("offers the full load for a version the load can't take in place", async ({
    page,
  }) => {
    const { o, ontology } = await sample(page);
    const from = ontology.currentVersionId!;
    const { version } = await wfe<OntologyVersionResponse>(
      page,
      "GET",
      `${o}/versions/${from}`,
    );
    const types = toml.parse(
      (version!.definition as { ontology_toml: string }).ontology_toml,
    ).types as Record<string, { identifiers?: Record<string, string> }>;
    const invoice = types.Invoice!;
    // A new identifier changes what invoices are told apart by.
    const next = await revise(page, o, from, {
      edits: [
        {
          put: {
            itemId: "type.Invoice",
            toml: toml.stringify({
              types: {
                Invoice: {
                  ...invoice,
                  identifiers: { ...invoice.identifiers, account_ref: "code" },
                },
              },
            }),
          },
        },
      ],
    });
    const n = (
      await wfe<OntologyVersionResponse>(page, "GET", `${o}/versions/${next}`)
    ).version!.version;
    await makeCurrent(page, o, next, from);
    const l = await untilLoad(
      page,
      o,
      (l) => l?.remapVersionId === next,
      60_000,
    );

    // The dialog says so before anything is sent, and offers the full load.
    await openLoads(page, ontology.id);
    await reloadSubgraphs(page);
    await expect(page.getByText(`v${n} needs a full load`)).toBeVisible();
    await page.getByRole("button", { name: `Load v${n} in full` }).click();
    await expect(
      page.getByRole("dialog", {
        name: new RegExp(`^Load version ${n} into `),
      }),
    ).toBeVisible();
    await page.keyboard.press("Escape");

    // Sent anyway, the engine refuses it, and the load stays where it is.
    const res = await reload(page, o, l.id, {
      subgraphs: ["billing"],
      clientToken: "stack-remap-refused",
      versionId: next,
    });
    if (res.status() === 200) {
      const job = await untilNewReloadEnds(page, o, l);
      expect(job.status).toBe("failed");
      expect(job.error).toMatch(new RegExp(`load v${n} in full`));
    } else expect(await res.text()).toMatch(new RegExp(`load v${n} in full`));
    expect((await currentLoad(page, o))?.versionId).toBe(from);
  });
});
