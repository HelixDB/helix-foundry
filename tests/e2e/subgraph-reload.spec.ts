import type { Browser, Locator, Page } from "@playwright/test";
import {
  csrfToken,
  expect,
  mock,
  postToWfe,
  signIn,
  splitAndLoad,
  test,
} from "./support/mock";

// Reloading some subgraphs of the current load (the L5 contract), against
// the mock's reload fixture (splitAndLoad): "Contracts by area" split into
// `core` and `billing`, version 3 current and loaded in full, Stripe's
// invoices table read by both. The overview's Loads lists the current
// load's subgraphs with where each stands; a row's Reload (owners and
// admins) opens the Load dialog's Reload subgraphs with that row ticked,
// which brings their tables up to date in place, or, when the ontology's
// current version is one the load can move to (`remapVersionId`), moves the
// load there. The mock's knobs stand in for what the backend works out:
// tables synced since, documents waiting, why a subgraph can't be
// reloaded, and how the next reload ends.

const AREAS = "/ontology/ont_acme_areas",
  API = "/v1/workspaces/ws_acme/foundry/ontologies/ont_acme_areas",
  V2 = "ver_areas_2",
  V3 = "ver_areas_3";

/** The overview's table of the current load's subgraphs. */
const grid = (page: Page) =>
  page.getByRole("grid", { name: "Subgraphs of the current load" });

/** One subgraph's row, by its name in the first column. */
const rowOf = (page: Page, name: string) =>
  grid(page)
    .getByRole("row")
    .filter({
      has: page.locator('[aria-colindex="1"]').getByText(name, { exact: true }),
    });

/** A row's Status cell: its badge and notes. */
const statusOf = (page: Page, name: string) =>
  rowOf(page, name).locator('[aria-colindex="2"]');

/** A row's Reload; its wrapper's title says why when it is disabled. */
const reloadButton = (page: Page, name: string) =>
  page.getByRole("button", { name: `Reload ${name}`, exact: true });
const whyDisabled = (button: Locator) => button.locator("..");

/** The Load dialog on Reload subgraphs, at the load's version. */
const reloadDialog = (page: Page, version = 3) =>
  page.getByRole("dialog", { name: `Reload subgraphs of v${version}?` });

/** A checklist row of the dialog, by its subgraph. */
const tick = (dialog: Locator, name: string) =>
  dialog.getByRole("checkbox", { name: new RegExp(`^${name}\\b`) });

async function getFromWfe(page: Page, path: string) {
  const res = await page.request.get(`/papi${path}`);
  expect(res.status(), await res.text()).toBe(200);
  return res.json();
}

/** The ontology's current load, as the WFE lists it. */
async function currentLoad(page: Page) {
  const { loads } = await getFromWfe(page, `${API}/loads`);
  return (loads as { current?: boolean; id: string; versionId?: string }[])
    .filter((l) => l.current)
    .at(0)!;
}

/** Signs Ada in on the fixture, with the knobs given, at the Loads. */
async function ready(page: Page, knobs: Parameters<typeof mock.configure>[0]) {
  await splitAndLoad();
  await mock.configure({ loadStepMs: 300, ...knobs });
  await signIn(page);
  await page.goto(`${AREAS}#loads`);
  await expect(grid(page)).toBeVisible();
}

/** Reloads `name` from its row, as the dialog preselects it. */
async function reloadFromRow(page: Page, name: string) {
  await reloadButton(page, name).click();
  const dialog = reloadDialog(page);
  await expect(tick(dialog, name)).toBeChecked();
  await dialog.getByRole("button", { name: "Reload 1 subgraph" }).click();
  await expect(dialog).toHaveCount(0);
}

/** Makes version 2 current through the WFE: the load stays where it is. */
async function makeV2Current(page: Page) {
  const made = await postToWfe(page, `${API}:set-current`, {
    versionId: V2,
    expectedCurrentVersionId: V3,
  });
  expect(made.loadMove).toMatchObject({ kept: {} });
}

test("lists the current load's subgraphs and reloads one in place", async ({
  page,
}) => {
  await ready(page, { tablesBehind: { billing: 1 } });
  const before = (await getFromWfe(page, `${API}/loads`)).loads.length;
  await expect(grid(page).getByRole("row")).toHaveCount(3);
  // Where each stands, what it reads, and what it shares a table with.
  await expect(statusOf(page, "billing")).toContainText("1 table synced since");
  await expect(statusOf(page, "core")).toContainText("Up to date");
  await expect(rowOf(page, "billing")).toContainText("1 of");
  await expect(rowOf(page, "billing")).toContainText("core");
  await expect(rowOf(page, "core")).toContainText("billing");
  // Nothing to do for core: its Reload says so.
  await expect(reloadButton(page, "core")).toBeDisabled();
  await expect(whyDisabled(reloadButton(page, "core"))).toHaveAttribute(
    "title",
    "`core` is up to date.",
  );

  // Its Reload opens the dialog on Reload subgraphs, with it ticked.
  await reloadButton(page, "billing").click();
  const dialog = reloadDialog(page);
  await expect(
    dialog.getByRole("radio", { name: "Reload subgraphs" }),
  ).toHaveAttribute("aria-checked", "true");
  await expect(tick(dialog, "billing")).toBeChecked();
  await expect(tick(dialog, "core")).not.toBeChecked();
  await expect(dialog).toContainText(
    "Also re-reads core’s mapping of a shared table",
  );
  await expect(dialog).toContainText(
    "other subgraphs stay as loaded; documents waiting are read within a load’s spending cap.",
  );
  // Keep serving is a new load's: it isn't offered here.
  await expect(
    dialog.getByRole("checkbox", { name: /Keep serving/ }),
  ).toHaveCount(0);
  // Ticking both says so on the button; none can't be sent.
  await tick(dialog, "core").check();
  await expect(
    dialog.getByRole("button", { name: "Reload 2 subgraphs" }),
  ).toBeEnabled();
  await tick(dialog, "core").uncheck();
  await tick(dialog, "billing").uncheck();
  await expect(
    dialog.getByRole("button", { name: "Reload 0 subgraphs" }),
  ).toBeDisabled();
  await expect(dialog).toContainText("Tick a subgraph to reload.");
  // New load and back: still billing's.
  await dialog.getByRole("radio", { name: "New load" }).click();
  await expect(
    page.getByRole("dialog", { name: /^Load version 3 into / }),
  ).toBeVisible();
  await page.getByRole("radio", { name: "Reload subgraphs" }).click();
  await tick(dialog, "billing").check();

  const sent = page.waitForRequest(
    (r) => r.method() === "POST" && r.url().endsWith(":reload"),
  );
  await dialog.getByRole("button", { name: "Reload 1 subgraph" }).click();
  const body = (await sent).postDataJSON();
  expect(body.subgraphs).toEqual(["billing"]);
  expect(body.versionId).toBeUndefined();
  expect(body.clientToken).toBeTruthy();
  await expect(page.locator(".hf-toast").last()).toContainText(
    "Reloading billing",
  );
  // Running: the row and the overview's live callout say so.
  await expect(statusOf(page, "billing")).toContainText("Reloading…");
  await expect(page.getByRole("main")).toContainText("Reloading billing:");
  // Ended: up to date, the load where it was, no new load written.
  await expect(statusOf(page, "billing")).toContainText("Up to date", {
    timeout: 20_000,
  });
  const after = await currentLoad(page);
  expect(after.versionId).toBe(V3);
  const { loads } = await getFromWfe(page, `${API}/loads`);
  expect(loads).toHaveLength(before);
  expect(
    loads.find((l: { current?: boolean }) => l.current).jobs[0],
  ).toMatchObject({
    kind: "reload",
    status: "succeeded",
    subgraphs: ["billing"],
  });

  // The current load's own page lists them too, and says what it did.
  await page.goto(`${AREAS}/loads/${after.id}`);
  await expect(page.getByText("Reloaded billing")).toBeVisible();
  await expect(grid(page)).toBeVisible();
  await expect(statusOf(page, "billing")).toContainText("Up to date");
});

test("says where each subgraph stands: blocked, sharing, waiting, unsettled", async ({
  page,
}) => {
  await ready(page, {
    tablesBehind: { billing: 1 },
    reloadBlocked: {
      core: "core reads a table no connection holds now; load it again in full",
    },
    documentsWaiting: { billing: 3 },
    reloadUnsettled: { billing: 2 },
  });
  // Blocked: said under its status; its Reload disabled with why.
  await expect(statusOf(page, "core")).toContainText(
    "Core reads a table no connection holds now",
  );
  await expect(reloadButton(page, "core")).toBeDisabled();
  await expect(whyDisabled(reloadButton(page, "core"))).toHaveAttribute(
    "title",
    /^Core reads a table no connection holds now/,
  );
  // Documents waiting: partly read, with the tables behind as a note.
  await expect(statusOf(page, "billing")).toContainText(
    "Partly read: 3 documents wait",
  );
  await expect(statusOf(page, "billing")).toContainText("1 table synced since");
  await expect(
    rowOf(page, "billing").locator('[aria-colindex="5"]'),
  ).toHaveText("3");

  // In the dialog, core can't be ticked and says why.
  await reloadButton(page, "billing").click();
  const dialog = reloadDialog(page);
  await expect(tick(dialog, "core")).toBeDisabled();
  await expect(dialog).toContainText(
    "Core reads a table no connection holds now",
  );
  await dialog.getByRole("button", { name: "Reload 1 subgraph" }).click();

  // Read whole, and what it couldn't settle: rows waiting for entities
  // core removed, which a reload of core settles.
  await expect(statusOf(page, "billing")).toContainText("Up to date", {
    timeout: 20_000,
  });
  await expect(statusOf(page, "billing")).toContainText(
    "2 rows wait for entities core removed; reload core",
  );
  await expect(
    rowOf(page, "billing").locator('[aria-colindex="5"]'),
  ).toHaveText("0");
});

test("a failed reload says why, asks for a full load, and runs again", async ({
  page,
}) => {
  await ready(page, { tablesBehind: { billing: 1 }, reloadOutcome: "fail" });
  await reloadFromRow(page, "billing");
  await expect(statusOf(page, "billing")).toContainText(
    "Reload failed: this load can't be reloaded in place",
    { timeout: 20_000 },
  );
  // Its words ask for a full load: the overview offers it.
  const callout = page
    .getByRole("main")
    .locator(".on-card")
    .filter({ hasText: "The reload needs a full load" });
  await expect(callout).toBeVisible();
  await expect(
    callout.getByRole("button", { name: "Load v3 in full" }),
  ).toBeVisible();
  // Nothing was written: the table is still behind.
  await expect(rowOf(page, "billing")).toContainText("1 of");

  // Reload again: offered on a failed row, and it succeeds this time.
  await mock.configure({ reloadOutcome: null });
  await expect(reloadButton(page, "billing")).toBeEnabled();
  await reloadFromRow(page, "billing");
  await expect(statusOf(page, "billing")).toContainText("Up to date", {
    timeout: 20_000,
  });
  await expect(callout).toHaveCount(0);
});

test("a reload stopped part way loads the version in full, and says when that failed", async ({
  page,
}) => {
  await ready(page, {
    tablesBehind: { billing: 1 },
    reloadOutcome: "interrupted",
    // The full load Helix queues in its place fails too.
    loadOutcome: "fail",
    loadStepMs: 1500,
  });
  await reloadFromRow(page, "billing");
  await expect(statusOf(page, "billing")).toContainText(
    "Helix is loading v3 again in full",
    { timeout: 20_000 },
  );
  // While it is written, no subgraph can be reloaded.
  await expect(reloadButton(page, "billing")).toBeDisabled();
  await expect(statusOf(page, "billing")).toContainText(
    "The reload stopped part way and the full load failed; load v3 in full",
    { timeout: 30_000 },
  );
  // The current load stays the one it was.
  expect((await currentLoad(page)).versionId).toBe(V3);
});

test("no subgraph reloads while a job is live, but a staged load that waits doesn't stop it", async ({
  page,
}) => {
  await ready(page, {
    tablesBehind: { billing: 1, core: 1 },
    loadStepMs: 1500,
  });
  // A reload of billing is running: core's Reload waits for it.
  await reloadFromRow(page, "billing");
  await expect(reloadButton(page, "core")).toBeDisabled();
  await expect(whyDisabled(reloadButton(page, "core"))).toHaveAttribute(
    "title",
    "A load or job of this ontology is queued or running; reload once it ends.",
  );
  await expect(statusOf(page, "billing")).toContainText("Up to date", {
    timeout: 30_000,
  });
  await expect(reloadButton(page, "core")).toBeEnabled();

  // A staged load of v3 being written: said as such.
  const staged = await postToWfe(page, `${API}/loads`, {
    versionId: V3,
    clientToken: crypto.randomUUID(),
    staged: true,
  });
  const stagedId: string = staged.load.id;
  await page.reload();
  await expect(reloadButton(page, "core")).toBeDisabled();
  await expect(whyDisabled(reloadButton(page, "core"))).toHaveAttribute(
    "title",
    "A staged load of v3 is being written; reload once it ends.",
  );
  // Once it is ready it waits for a person: the current load's subgraphs
  // stay, and reload.
  await expect
    .poll(
      async () =>
        (await getFromWfe(page, `${API}/loads/${stagedId}`)).load.status,
      { timeout: 30_000 },
    )
    .toBe("ready");
  await page.reload();
  await expect(grid(page)).toBeVisible();
  await expect(reloadButton(page, "core")).toBeEnabled();
  await reloadFromRow(page, "core");
  await expect(statusOf(page, "core")).toContainText("Up to date", {
    timeout: 30_000,
  });
});

test("moves the load to the current version in place from the dialog", async ({
  page,
}) => {
  await ready(page, {});
  await makeV2Current(page);
  // The page is on the Loads already: read them again.
  await page.reload();
  // The load can move to v2: every row's Reload is offered.
  await expect(reloadButton(page, "billing")).toBeEnabled();
  await reloadButton(page, "billing").click();
  const dialog = page.getByRole("dialog", {
    name: "Move the current load to version 2?",
  });
  // v2 changes only core (it drops core's mapping of the invoices table):
  // ticked, said as changed; billing stays as it was.
  await expect(tick(dialog, "core")).toBeChecked();
  await expect(dialog).toContainText("changed in v2");
  // v2 changes nothing the contracts route reads: no document is read again.
  await expect(dialog).not.toContainText("is read again");
  // Leaving core out can't be sent: v2 changes it.
  await tick(dialog, "core").uncheck();
  await tick(dialog, "billing").check();
  await expect(dialog).toContainText("v2 also changes core");
  await expect(
    dialog.getByRole("button", { name: "Reload 1 subgraph" }),
  ).toBeDisabled();
  await tick(dialog, "billing").uncheck();
  await tick(dialog, "core").check();

  const sent = page.waitForRequest(
    (r) => r.method() === "POST" && r.url().endsWith(":reload"),
  );
  await dialog.getByRole("button", { name: "Reload 1 subgraph" }).click();
  expect((await sent).postDataJSON()).toMatchObject({
    subgraphs: ["core"],
    versionId: V2,
  });
  await expect(page.locator(".hf-toast").last()).toContainText(
    "Moving the load to version 2",
  );
  await expect
    .poll(async () => (await currentLoad(page)).versionId, { timeout: 20_000 })
    .toBe(V2);
  // Nothing left to move to: billing is up to date and its Reload rests.
  await expect(statusOf(page, "core")).toContainText("Up to date", {
    timeout: 20_000,
  });
  await expect(reloadButton(page, "billing")).toBeDisabled();
});

test("a move that changes what a route reads says its documents are read again", async ({
  page,
}) => {
  await ready(page, {});
  // Version 4: version 3 with the contracts route reading one prop less,
  // made current. The route is core's (it writes Contract and Customer).
  const route =
    '[extractions.contracts]\ndocuments = ["set_acme_general"]\nlinks = ["signed_with"]\n\n[extractions.contracts.types.Contract]\ncreate = true\nprops = ["signed_on"]\n\n[extractions.contracts.types.Customer]\nprops = ["currency"]\n';
  const { generation } = await postToWfe(page, `${API}/versions/${V3}:revise`, {
    edits: [{ put: { itemId: "extraction.contracts", toml: route } }],
  });
  const made = async () =>
    (await getFromWfe(page, `${API}/generations/${generation.id}`)).generation
      .resultVersionId as string | undefined;
  await expect.poll(made, { timeout: 20_000 }).toBeTruthy();
  const v4 = (await made())!;
  const moved = await postToWfe(page, `${API}:set-current`, {
    versionId: v4,
    expectedCurrentVersionId: V3,
  });
  expect(moved.loadMove).toMatchObject({ kept: {} });
  await page.reload();
  await reloadButton(page, "core").click();
  const dialog = page.getByRole("dialog", {
    name: "Move the current load to version 4?",
  });
  await expect(tick(dialog, "core")).toBeChecked();
  // Beside the cost, the route whose documents are read again, by its set.
  const line = dialog.getByRole("note").filter({ hasText: "is read again" });
  await expect(line).toHaveText(
    "v4 changes what contracts reads, so every document of General is read again (within a load’s spending cap).",
  );
  await expect(line.locator("code")).toHaveText("contracts");
  for (const scheme of ["light", "dark"] as const) {
    await page.emulateMedia({ colorScheme: scheme });
    await dialog.screenshot({
      path: `test-results/subgraph-reload/remap-reread-${scheme}.png`,
      animations: "disabled",
    });
  }
});

test("with moving in place off, a reload stays at the load's version and says so", async ({
  page,
}) => {
  await ready(page, { tablesBehind: { billing: 1 }, remapInPlace: false });
  await makeV2Current(page);
  // The page is on the Loads already: read them again.
  await page.reload();
  await expect(
    page.getByText("Reloads at v3; v2 needs a full load."),
  ).toBeVisible();
  await reloadButton(page, "billing").click();
  const dialog = reloadDialog(page);
  await expect(dialog).toContainText("Reloads at v3; v2 needs a full load.");
  await expect(dialog).not.toContainText("changed in v2");
  const sent = page.waitForRequest(
    (r) => r.method() === "POST" && r.url().endsWith(":reload"),
  );
  await dialog.getByRole("button", { name: "Reload 1 subgraph" }).click();
  expect((await sent).postDataJSON().versionId).toBeUndefined();
  await expect(statusOf(page, "billing")).toContainText("Up to date", {
    timeout: 20_000,
  });
  expect((await currentLoad(page)).versionId).toBe(V3);
});

test("a move the load can't take in place offers the full load", async ({
  page,
}) => {
  await ready(page, { reloadOutcome: "not_confined" });
  await makeV2Current(page);
  // The page is on the Loads already: read them again.
  await page.reload();
  await reloadButton(page, "core").click();
  await page
    .getByRole("dialog", { name: "Move the current load to version 2?" })
    .getByRole("button", { name: "Reload 1 subgraph" })
    .click();
  await expect(statusOf(page, "core")).toContainText(
    "Reload failed: v2 changes the ontology in a way the load can't take in place",
    { timeout: 20_000 },
  );
  expect((await currentLoad(page)).versionId).toBe(V3);
  const callout = page
    .getByRole("main")
    .locator(".on-card")
    .filter({ hasText: "The reload needs a full load" });
  await callout.getByRole("button", { name: "Load v2 in full" }).click();
  await expect(
    page.getByRole("dialog", { name: /^Load version 2 into / }),
  ).toBeVisible();
});

test("?reload= opens the dialog with that subgraph ticked, once; an unknown name opens nothing", async ({
  page,
}) => {
  await ready(page, { tablesBehind: { billing: 1, core: 1 } });
  await page.goto(`${AREAS}?reload=core#loads`);
  const dialog = reloadDialog(page);
  await expect(tick(dialog, "core")).toBeChecked();
  await expect(tick(dialog, "billing")).not.toBeChecked();
  await expect(page).not.toHaveURL(/reload=/);
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);

  await page.goto(`${AREAS}?reload=nope#loads`);
  await expect(grid(page)).toBeVisible();
  await expect(page).not.toHaveURL(/reload=/);
  await expect(page.getByRole("dialog")).toHaveCount(0);

  // The version's Subgraphs tab links each row there, on the load's version.
  await page.goto(`${AREAS}/versions/${V3}?tab=subgraphs`);
  await page.getByRole("link", { name: "Reload: billing" }).click();
  await expect(tick(reloadDialog(page), "billing")).toBeChecked();
  // Not on a version the load isn't at and can't move to.
  await page.goto(`${AREAS}/versions/${V2}?tab=subgraphs`);
  await expect(page.getByRole("tab", { name: /Subgraphs/ })).toBeVisible();
  await expect(page.getByRole("link", { name: /^Reload: / })).toHaveCount(0);
});

test("each Reload opens on its own row, and a sent choice can't change", async ({
  page,
}) => {
  await ready(page, { tablesBehind: { billing: 1, core: 1 } });
  // Ticks changed, then Cancel: the same row's Reload again starts on it.
  await reloadButton(page, "billing").click();
  const dialog = reloadDialog(page);
  await tick(dialog, "billing").uncheck();
  await tick(dialog, "core").check();
  await dialog.getByRole("button", { name: "Cancel" }).click();
  await expect(dialog).toHaveCount(0);
  await reloadButton(page, "billing").click();
  await expect(tick(dialog, "billing")).toBeChecked();
  await expect(tick(dialog, "core")).not.toBeChecked();

  // A send whose answer is unclear keeps its token, so its choice stays.
  await page.route("**/papi/**:reload", (route) =>
    route.fulfill({
      status: 503,
      contentType: "application/json",
      body: JSON.stringify({ code: 14, message: "unavailable" }),
    }),
  );
  await dialog.getByRole("button", { name: "Reload 1 subgraph" }).click();
  await expect(dialog.getByRole("alert")).toBeVisible();
  await expect(tick(dialog, "billing")).toBeDisabled();
  await expect(tick(dialog, "core")).toBeDisabled();
  await expect(tick(dialog, "billing")).toBeChecked();
});

test("no Reload while the current version can't be loaded", async ({
  page,
}) => {
  // The current version ended out of budget: its Load dialog, where Reload
  // opens, isn't offered, so no row's Reload looks as if it would.
  await page.route(`**/papi${API}/versions/${V3}`, async (route) => {
    const res = await route.fetch();
    const body = await res.json();
    body.version.definition = {
      ...body.version.definition,
      status: "budget_exhausted",
    };
    await route.fulfill({ response: res, json: body });
  });
  await ready(page, { tablesBehind: { billing: 1 } });
  await expect(reloadButton(page, "billing")).toBeDisabled();
  await expect(whyDisabled(reloadButton(page, "billing"))).toHaveAttribute(
    "title",
    /current version can’t be loaded/,
  );
  // Nor does the version's Subgraphs tab link there.
  await page.goto(`${AREAS}/versions/${V3}?tab=subgraphs`);
  await expect(page.getByRole("tab", { name: /Subgraphs/ })).toBeVisible();
  await expect(page.getByRole("link", { name: /^Reload: / })).toHaveCount(0);
});

test("members see where each subgraph stands, without Reload", async ({
  page,
}) => {
  await splitAndLoad();
  await mock.configure({ tablesBehind: { billing: 1 } });
  await signIn(page, "alan@example.com");
  await page.goto(`${AREAS}#loads`);
  await expect(statusOf(page, "billing")).toContainText("1 table synced since");
  await expect(
    grid(page).getByRole("button", { name: /^Reload / }),
  ).toHaveCount(0);
  // ?reload= opens nothing for them.
  await page.goto(`${AREAS}?reload=billing#loads`);
  await expect(grid(page)).toBeVisible();
  await expect(page).not.toHaveURL(/reload=/);
  await expect(page.getByRole("dialog")).toHaveCount(0);
  await page.goto(`${AREAS}/versions/${V3}?tab=subgraphs`);
  await expect(page.getByRole("tab", { name: /Subgraphs/ })).toBeVisible();
  await expect(page.getByRole("link", { name: /^Reload: / })).toHaveCount(0);
});

/** Eve, signed in in a browser of her own. */
async function asEve(browser: Browser) {
  const context = await browser.newContext({
    viewport: { width: 1440, height: 900 },
  });
  const page = await context.newPage();
  await signIn(page, "eve@example.com");
  return page;
}

test("a grantee is never told where the subgraphs stand, nor reloads them", async ({
  page,
  browser,
}) => {
  await ready(page, { tablesBehind: { billing: 1 } });
  // Everything the load reads, as Settings › Access gives it.
  const res = await page.request.put(
    "/papi/v1/workspaces/ws_acme/foundry/access/grants",
    {
      data: {
        principal: { kind: "KIND_USER", id: "usr_eve" },
        targets: [
          { kind: "KIND_DOCUMENT_SET", documentSetId: "set_acme_general" },
          { kind: "KIND_CONNECTOR", connectorId: "conn_acme_stripe" },
        ],
      },
      headers: {
        origin: new URL(page.url()).origin,
        "x-helix-csrf": await csrfToken(page),
      },
    },
  );
  expect(res.status(), await res.text()).toBe(200);
  const loadId = (await currentLoad(page)).id;

  const eve = await asEve(browser);
  await eve.goto(AREAS);
  await expect(eve.getByRole("main")).toBeVisible();
  await expect(
    eve.getByRole("heading", { name: "Subgraphs of the current load" }),
  ).toHaveCount(0);
  // Whatever of the loads it may read carries neither.
  const read = await eve.request.get(`/papi${API}/loads`);
  const body = JSON.stringify(read.ok() ? await read.json() : {});
  expect(body).not.toContain('"subgraphs"');
  expect(body).not.toContain('"remapVersionId"');
  const refused = await eve.request.post(`/papi${API}/loads/${loadId}:reload`, {
    data: { subgraphs: ["billing"], clientToken: "eve-1" },
    headers: {
      origin: new URL(eve.url()).origin,
      "x-helix-csrf": await csrfToken(eve),
    },
  });
  expect(refused.status()).not.toBe(200);
  await eve.context().close();
});

test("with splitting off, the load lists no subgraphs", async ({ page }) => {
  await ready(page, {});
  await mock.configure({ subgraphSplit: false });
  await page.reload();
  await expect(page.getByRole("grid", { name: "Loads" })).toBeVisible();
  await expect(
    page.getByRole("heading", { name: "Subgraphs of the current load" }),
  ).toHaveCount(0);
  await page
    .getByRole("main")
    .getByRole("button", { name: "Load data" })
    .first()
    .click();
  await expect(
    page.getByRole("radio", { name: "Reload subgraphs" }),
  ).toHaveCount(0);
});

test("an answer that read a subgraph still being read says so", async ({
  page,
}) => {
  await splitAndLoad();
  await mock.configure({
    agentEnabled: false,
    askStepMs: 100,
    documentsWaiting: { billing: 2 },
  });
  await signIn(page);
  await page.goto("/ask/ont_acme_areas?new=1");
  const question = "Which invoices are overdue?";
  const form = page.getByRole("form", { name: "Ask a question" });
  await form.getByRole("textbox", { name: /^Question/ }).fill(question);
  await form.getByRole("button", { name: "Ask", exact: true }).click();
  const answer = page
    .getByRole("article", { name: `Question: ${question}` })
    .last();
  await expect(
    answer.getByRole("list", { name: "Subgraphs read" }).getByRole("listitem"),
  ).toHaveText(["billing", "core", "Named in the question"], {
    timeout: 20_000,
  });
  await expect(answer).toContainText("billing is partly read");
  await expect(answer).not.toContainText("core is partly read");
});
