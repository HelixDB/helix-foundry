import type { Page } from "@playwright/test";
import {
  expect,
  loadContracts,
  makeContractsCurrent,
  mock,
  postToWfe,
  signIn,
  startContractsLoad,
  test,
} from "./support/mock";

// A new database the gateway hasn't taken on yet answers reads with 503
// tenant_not_provisioned for its first minutes. Within 15 minutes of its
// ontology's creation the pages say it is starting and read it again by
// themselves until it answers; an older ontology's database answering so
// keeps the error card. A database of any age still building its indexes
// holds a load, which the pages say is building them, never a failure.

/**
 * Creates "Billing" on the empty sandbox database, as new as the ontology,
 * with a draft of the Stripe account as its current version 1, not loaded
 * (made through the WFE: the wizard's first draft loads by itself); the
 * overview's path.
 */
async function newBillingOntology(page: Page): Promise<string> {
  await signIn(page);
  const path = "/v1/workspaces/ws_acme/foundry/ontologies";
  const { ontology } = await postToWfe(page, path, {
    name: "Billing",
    tenantId: "ten_acme_sandbox",
    clientToken: "billing",
  });
  const { generation } = await postToWfe(
    page,
    `${path}/${ontology.id}:generate`,
    {
      connectorIds: ["conn_acme_stripe"],
      documentSetIds: [],
    },
  );
  const overview = `/ontology/${ontology.id}`;
  await page.goto(`${overview}/generations/${generation.id}`);
  await page
    .getByRole("link", { name: "Review version 1" })
    .click({ timeout: 15_000 });
  await page.getByRole("button", { name: "Make current" }).click();
  await page
    .getByRole("dialog", { name: "Make version 1 current?" })
    .getByRole("button", { name: "Make current" })
    .click();
  await expect(page.getByText("Version 1 is now current.")).toBeVisible();
  return overview;
}

/** Loads version 1 from the Loads page and waits for the end; the load's id. */
async function loadVersion1(page: Page, overview: string): Promise<string> {
  await page.goto(`${overview}#loads`);
  await page
    .getByRole("main")
    .getByRole("button", { name: "Load data" })
    .first()
    .click();
  await page
    .getByRole("dialog", { name: "Load version 1 into sandbox?" })
    .getByRole("button", { name: "Load" })
    .click();
  await expect(page).toHaveURL(/\/loads\/load_/);
  await expect(
    page.getByRole("status").filter({ hasText: "Loaded" }).first(),
  ).toBeVisible({ timeout: 20_000 });
  return new URL(page.url()).pathname.split("/").pop()!;
}

test("says a new database is starting, and shows what it holds once it answers", async ({
  page,
}) => {
  await mock.configure({ ontologyStepMs: 300, loadStepMs: 100 });
  const overview = await newBillingOntology(page);
  await loadVersion1(page, overview);
  // The database refuses its next two boots' reads (each sends the labels'
  // counts and the first dots together), from a page that reads none of its
  // own first.
  await page.goto("/settings");
  await mock.configure({ startingQueries: { sandbox: 4 } });
  await page.goto(overview.replace("/ontology/", "/explore/"));

  const starting = page
    .getByRole("status")
    .filter({ hasText: "Your new database is starting" });
  await expect(starting).toBeVisible();
  await expect(starting).toContainText("The page updates automatically.");
  // Retry reads now: refused again, the card stays, not an error.
  await starting.getByRole("button", { name: "Retry" }).click();
  await expect
    .poll(async () => (await mock.settings()).startingQueries?.sandbox)
    .toBe(0);
  await expect(starting).toBeVisible();
  await expect(page.getByText(/isn't set up on its gateway/)).toHaveCount(0);
  await expect(page.locator("#main").getByRole("alert")).toHaveCount(0);

  // It reads again by itself, 5 s later, and shows what the database holds.
  await expect(
    page.getByRole("application", { name: /^Graph of sandbox: \d+ nodes/ }),
  ).toBeVisible({ timeout: 15_000 });
  await expect(starting).toHaveCount(0);
});

test("keeps the error card for an older ontology's database", async ({
  page,
}) => {
  // Customer contracts was created long ago: its database refusing a read
  // is the platform failure it is, with a Retry and no reading by itself.
  await signIn(page);
  await loadContracts(page);
  await page.goto("/settings");
  await mock.configure({ startingQueries: { contracts: 1 } });
  await page.goto("/explore/ont_acme_contracts/records");
  await expect(
    page.getByText("The database isn't set up on its gateway yet"),
  ).toBeVisible();
  await expect(page.getByText("Your new database is starting")).toHaveCount(0);
  await page.waitForTimeout(6_000);
  await expect(
    page.getByText("The database isn't set up on its gateway yet"),
  ).toBeVisible();
  await page.getByRole("button", { name: "Retry" }).click();
  await expect(page.getByRole("list", { name: "Types" })).toBeVisible();
});

test("says a load waits for a new database to start, then reads its records once it answers", async ({
  page,
}) => {
  await mock.configure({ ontologyStepMs: 300, loadStepMs: 1500 });
  const overview = await newBillingOntology(page);

  // Its load waits for the database, saying so, then loads.
  await page.goto(overview);
  await page
    .getByRole("status")
    .filter({ hasText: "Version 1 isn’t loaded yet" })
    .getByRole("button", { name: "Load data" })
    .click();
  await page
    .getByRole("dialog", { name: "Load version 1 into sandbox?" })
    .getByRole("button", { name: "Load" })
    .click();
  await expect(page).toHaveURL(/\/loads\/load_/);
  const loadPage = page.url();
  // The database refuses the load's first write: the load waits three steps
  // (4.5 s) before it tries again. Its next request from here, as the
  // overview's list of loads has read the new load's counts already.
  await mock.configure({ startingQueries: { sandbox: 1 } });
  await expect(
    page.getByRole("status").filter({
      hasText: "The load tries again automatically once it’s ready.",
    }),
  ).toBeVisible({ timeout: 10_000 });
  await expect(page.getByText(/refused a write/)).toHaveCount(0);
  // So do the overview and the Loads page's Jobs column, while it waits.
  const pages = page.getByRole("complementary", { name: "Ontologies" });
  await pages.getByRole("link", { name: "Overview" }).click();
  await expect(
    page
      .getByRole("status")
      .filter({ hasText: "A load is waiting for the new database" }),
  ).toContainText("The load tries again automatically once it’s ready.");
  await expect(
    page
      .getByRole("grid", { name: "Loads" })
      .getByRole("row")
      .filter({
        has: page.locator(`a[href$="${new URL(loadPage).pathname}"]`),
      }),
  ).toContainText("Tables and documents: database starting");
  await expect(page.getByText(/refused a write/)).toHaveCount(0);
  await page.goto(loadPage);
  await expect(
    page.getByRole("status").filter({ hasText: "Loaded" }).first(),
  ).toBeVisible({ timeout: 30_000 });
  await expect(
    page.getByText("The load tries again automatically once it’s ready."),
  ).toHaveCount(0);

  // Records of a database refusing its first reads say it is starting.
  await mock.configure({ startingQueries: { sandbox: 3 } });
  await page.goto(`${overview.replace("/ontology/", "/explore/")}/records`);
  const starting = page
    .getByRole("status")
    .filter({ hasText: "Your new database is starting" });
  await expect(starting).toBeVisible();
  // Retry reads now, not after the 5 s wait: refused again, still starting.
  await starting.getByRole("button", { name: "Retry" }).click();
  await expect
    .poll(async () => (await mock.settings()).startingQueries?.sandbox, {
      timeout: 3_000,
    })
    .toBe(1);
  await expect(starting).toBeVisible();

  // From here the card stays up through a refused retry, never giving way
  // to a skeleton, until the records' grid replaces it.
  await page.evaluate(() => {
    const w = window as unknown as { gaps: number };
    w.gaps = 0;
    const shown = () =>
      !!document.querySelector('[role="grid"]') ||
      [...document.querySelectorAll('[role="status"]')].some((e) =>
        e.textContent?.includes("Your new database is starting"),
      );
    new MutationObserver(() => {
      if (!shown()) w.gaps++;
    }).observe(document.body, {
      childList: true,
      subtree: true,
      characterData: true,
    });
  });
  await expect
    .poll(async () => (await mock.settings()).startingQueries?.sandbox, {
      timeout: 10_000,
    })
    .toBe(0);
  await expect(starting).toBeVisible();
  await expect(
    page.getByRole("grid", { name: "Customer records" }),
  ).toBeVisible({ timeout: 15_000 });
  await expect(starting).toHaveCount(0);
  expect(
    await page.evaluate(() => (window as unknown as { gaps: number }).gaps),
  ).toBe(0);
});

test("says the Loads page's counts and a compare wait for a new database, then shows them", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await mock.configure({ ontologyStepMs: 300, loadStepMs: 200 });
  const overview = await newBillingOntology(page);
  // Two loads of version 1: the second is current.
  const first = await loadVersion1(page, overview);
  const second = await loadVersion1(page, overview);
  const STARTING =
    "Your new database is starting. The page updates automatically.";
  const waiting = page.getByRole("status").filter({ hasText: STARTING });

  // The Loads page's counts: each load's is refused once, says the database
  // is starting, and is read again by itself.
  await mock.configure({ startingQueries: { sandbox: 2 } });
  await page.goto(`${overview}#loads`);
  const grid = page.getByRole("grid", { name: "Loads" });
  const column = (name: string) =>
    grid.getByRole("columnheader", { name }).getAttribute("aria-colindex");
  const [nodesAt, factsAt] = [await column("Nodes"), await column("Facts")];
  const cell = (id: string, at: string | null) =>
    grid
      .getByRole("row")
      .filter({ has: page.locator(`a[href$="/loads/${id}"]`) })
      .locator(`[role="gridcell"][aria-colindex="${at}"]`);
  for (const id of [first, second])
    for (const at of [nodesAt, factsAt])
      await expect(cell(id, at).getByTitle(STARTING)).toHaveText("…");
  await expect
    .poll(async () => (await mock.settings()).startingQueries?.sandbox)
    .toBe(0);
  for (const id of [first, second]) {
    await expect(cell(id, nodesAt)).toHaveText(/^[1-9][\d,]*$/, {
      timeout: 15_000,
    });
    await expect(cell(id, factsAt)).toHaveText(/^\d[\d,]*$/);
  }
  await expect(grid.getByTitle(STARTING)).toHaveCount(0);

  // A compare's diff says so in place of its counts, and reads again by
  // itself until the database answers.
  await mock.configure({ startingQueries: { sandbox: 8 } });
  await page.goto(
    `${overview.replace("/ontology/", "/explore/")}?load=${first}&compare=${second}`,
  );
  await expect(waiting).toBeVisible();
  await expect
    .poll(async () => (await mock.settings()).startingQueries?.sandbox, {
      timeout: 45_000,
    })
    .toBe(0);
  const customers = page.getByTestId("diff-row-Customer");
  await expect(customers).toBeVisible({ timeout: 30_000 });
  await expect(waiting).toHaveCount(0);
  await expect(page.locator("#main").getByRole("alert")).toHaveCount(0);
  // Both loads hold the same customers: no change.
  const [a, b, change] = await customers
    .getByRole("cell")
    .evaluateAll((cells) => cells.slice(1).map((c) => c.textContent));
  expect(a).toMatch(/^[1-9][\d,]*$/);
  expect(b).toBe(a);
  expect(change).toBe("0");

  // Opening a type reads its keys in both loads: starting, then the diff.
  // The canvases read their first views first: once the database has had no
  // read for 2 s, the next two are the keys'.
  await expect(
    page.getByRole("application", { name: /^Graph of sandbox: \d+ nodes/ }),
  ).toHaveCount(2, { timeout: 30_000 });
  const reads = async () =>
    (await mock.stats()).requests.filter((r) => r.includes(":query-read"))
      .length;
  let seen = -1;
  await expect
    .poll(
      async () => {
        const now = await reads();
        const still = now === seen;
        seen = now;
        return still;
      },
      { intervals: [2_000], timeout: 30_000 },
    )
    .toBe(true);
  await mock.configure({ startingQueries: { sandbox: 2 } });
  await customers.getByRole("button", { name: /Customer/ }).click();
  await expect(waiting).toBeVisible();
  const keys = page.getByTestId("diff-keys-Customer");
  await expect(keys).toContainText("Added in v1 · 0", { timeout: 20_000 });
  await expect(keys).toContainText("Removed since v1 · 0");
  await expect(waiting).toHaveCount(0);
});

test("says a load waits while the database builds its indexes, then loads", async ({
  page,
}) => {
  // Customer contracts was created long ago: its database building its
  // indexes is no start and no failure. Two ingests find one still
  // building, each waiting three steps (4.5 s) to try again.
  await mock.configure({ loadStepMs: 1500 });
  await signIn(page);
  await makeContractsCurrent(page);
  await mock.configure({ indexesPending: 2 });
  await startContractsLoad(page);
  await expect(page).toHaveURL(/\/loads\/load_/);
  const loadPage = page.url();
  const building = page
    .getByRole("status")
    .filter({ hasText: "Building the database’s indexes" });
  await expect(building).toContainText(
    "The load carries on by itself once they’re ready.",
    { timeout: 10_000 },
  );
  await expect(
    page.getByRole("grid", { name: "Jobs" }).getByText("Building indexes"),
  ).toBeVisible();
  await expect(page.getByText(/still indexing/)).toHaveCount(0);
  await expect(page.getByText("An attempt failed")).toHaveCount(0);
  // So do the overview and its list of loads.
  await page
    .getByRole("complementary", { name: "Ontologies" })
    .getByRole("link", { name: "Overview" })
    .click();
  await expect(
    page
      .getByRole("status")
      .filter({ hasText: "A load is waiting for the database’s indexes" }),
  ).toContainText("The load carries on by itself once they’re ready.");
  await expect(
    page
      .getByRole("grid", { name: "Loads" })
      .getByRole("row")
      .filter({
        has: page.locator(`a[href$="${new URL(loadPage).pathname}"]`),
      }),
  ).toContainText("Tables and documents: building indexes");
  await expect(page.getByText(/still indexing/)).toHaveCount(0);
  await page.goto(loadPage);
  await expect(
    page.getByRole("status").filter({ hasText: "Loaded" }).first(),
  ).toBeVisible({ timeout: 30_000 });
  await expect(building).toHaveCount(0);
});
