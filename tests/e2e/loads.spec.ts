import type { Page } from "@playwright/test";
import {
  CONTRACT,
  choose,
  expect,
  expectGridFits,
  file,
  loadVersion3,
  makeContractsCurrent,
  mock,
  signIn,
  test,
  uploadInData,
} from "./support/mock";

// Versioned loads (the load-versioning plan, section 3): each load writes a
// full copy of a version beside the others; pages read one load (the
// current by default, `?load=` otherwise), compare two side by side, and
// the Loads page makes one current or deletes one. The first view of a load
// is seeded from its hub types into a connected graph.

const O = "/ontology/ont_acme_contracts",
  X = "/explore/ont_acme_contracts";

/**
 * Two loads of version 3: the first couldn't read the contract, the second
 * did, so the second holds a Contract the first doesn't. The second is
 * current.
 */
async function twoLoads(page: Page) {
  await mock.configure({ loadStepMs: 100, documentOutcome: "store_fail" });
  await signIn(page);
  await makeContractsCurrent(page);
  await uploadInData(page, [file("contract.md", CONTRACT)]);
  const first = await loadVersion3(page);
  await mock.configure({ documentOutcome: "succeed" });
  const second = await loadVersion3(page);
  return { first, second };
}

const graph = (page: Page) =>
  page.getByRole("application", { name: /^Graph of contracts: \d+ nodes/ });
const loadsGrid = (page: Page) => page.getByRole("grid", { name: "Loads" });
const loadRow = (page: Page, id: string) =>
  loadsGrid(page)
    .getByRole("row")
    .filter({ has: page.locator(`a[href$="/loads/${id}"]`) });

// The 2026-11-14 outage: the provider's quota ran out and the model read no
// document. The load fails, saying so and why, never ready with nothing
// read; once the quota is back, a new load reads them and is ready.
test("fails a load the model read no document of, and loads again once it can", async ({
  page,
}) => {
  await mock.configure({ loadStepMs: 100, documentOutcome: "fail" });
  await signIn(page);
  await makeContractsCurrent(page);
  await uploadInData(page, [file("contract.md", CONTRACT)]);
  await page.goto(`${O}#loads`);
  await page
    .getByRole("main")
    .getByRole("button", { name: "Load data" })
    .first()
    .click();
  await page
    .getByRole("dialog", { name: "Load version 3 into contracts?" })
    .getByRole("button", { name: "Load" })
    .click();
  await expect(page).toHaveURL(/\/loads\/load_/);
  const alert = page.getByRole("alert").filter({ hasText: "The load failed" });
  await expect(alert).toBeVisible({ timeout: 20_000 });
  await expect(page.getByText("Failed").first()).toBeVisible();
  await expect(alert).toContainText(
    "None of the load's documents could be read (1 document): the model provider's quota or credit ran out; continue this load to read them.",
  );
  await expect(alert.getByRole("button", { name: "Load again" })).toBeVisible();
  await expect(alert.getByRole("button", { name: "Continue" })).toBeVisible();
  await expect(page.getByText("Ready", { exact: true })).toHaveCount(0);

  await mock.configure({ documentOutcome: "succeed" });
  const ready = await loadVersion3(page);
  await page.goto(`${O}/loads/${ready}`);
  await expect(page.getByText("Ready", { exact: true }).first()).toBeVisible();
  await expect(page.getByText(/not read \(provider quota\)/)).toHaveCount(0);
});

// A load says which days it covers of a table and where rows are missing,
// the short table first; one with nothing known of any says nothing of it.
test("shows the dates a load covers and the months it is short of rows in", async ({
  page,
}, info) => {
  await mock.configure({ loadStepMs: 100 });
  await signIn(page);
  await makeContractsCurrent(page);
  const ready = await loadVersion3(page);
  await page.goto(`${O}/loads/${ready}`);
  await expect(page.getByText("Ready", { exact: true }).first()).toBeVisible();
  const covered = page.getByRole("grid", { name: "Dates covered" });
  await expect(covered).toHaveCount(0);

  await mock.configure({
    loadCoverage: {
      customers: { coveredFrom: "2025-07-01", coveredThrough: "2025-11-30" },
      invoices: {
        short: [
          {
            period: "2025-08",
            countedTable: "invoices",
            sourceCount: "1204",
            readCount: "0",
          },
        ],
      },
    },
  });
  await page.reload();
  const rows = covered.getByRole("row");
  await expect(rows.nth(1)).toContainText("invoices");
  await expect(rows.nth(1)).toContainText("Not known");
  await expect(rows.nth(1)).toContainText("Aug 2025: 0 of 1,204 invoices read");
  await expect(rows.nth(2)).toContainText("customers");
  await expect(rows.nth(2)).toContainText("Jul 1, 2025 to Nov 30, 2025");
  await covered.scrollIntoViewIfNeeded();
  await page.screenshot({ path: info.outputPath("dates-covered.png") });
});

// A load whose attempts ran out goes on in the same load: Continue on its
// page and in its row's menu.
test("continues a failed load in place", async ({ page }) => {
  await mock.configure({ loadStepMs: 100, loadOutcome: "timeout" });
  await signIn(page);
  await makeContractsCurrent(page);
  await uploadInData(page, [file("contract.md", CONTRACT)]);
  await page.goto(`${O}#loads`);
  await page
    .getByRole("main")
    .getByRole("button", { name: "Load data" })
    .first()
    .click();
  await page
    .getByRole("dialog", { name: "Load version 3 into contracts?" })
    .getByRole("button", { name: "Load" })
    .click();
  await expect(page).toHaveURL(/\/loads\/load_/);
  const id = page.url().split("/").pop()!;
  const alert = page.getByRole("alert").filter({ hasText: "The load failed" });
  await expect(alert).toBeVisible({ timeout: 20_000 });
  await expect(alert).toContainText("gave up after 5 attempts");
  await expect(alert.getByRole("button", { name: "Continue" })).toBeVisible();

  await mock.configure({ loadOutcome: "succeed" });
  await page.goto(`${O}#loads`);
  await loadRow(page, id)
    .getByRole("button", { name: "More actions for v3" })
    .click();
  await page.getByRole("menuitem", { name: "Continue" }).click();
  const dialog = page.getByRole("dialog", { name: /^Continue v3 from/ });
  await expect(dialog).toContainText("What it wrote stays");
  await dialog.getByRole("button", { name: "Continue" }).click();
  await expect(dialog).toBeHidden();

  await page.goto(`${O}/loads/${id}`);
  await expect(page.getByText("Ready", { exact: true }).first()).toBeVisible({
    timeout: 20_000,
  });
  await expect(page.getByText("Current", { exact: true })).toBeVisible();
  await expect(alert).toHaveCount(0);
});

test("picks a load: the Explorer, Records, an entity's page and a document's view read it", async ({
  page,
}) => {
  const { first } = await twoLoads(page);
  await page.goto(X);
  const picker = page.getByRole("combobox", { name: "Load" }).first();
  // The current load by default; the other is named by its version and date.
  await expect(picker).toHaveText("Current · v3");
  await expect(graph(page)).toBeVisible({ timeout: 15_000 });
  const rail = page.getByRole("complementary", { name: "Labels" });
  await expect(rail).toContainText("Contract");

  // The older load: in the URL, without the contract it couldn't read.
  await choose(picker, /^v3 · /);
  await expect(page).toHaveURL(new RegExp(`load=${first}`));
  await expect(graph(page)).toBeVisible({ timeout: 15_000 });
  await expect(rail).not.toContainText("Contract");
  await expect(rail).toContainText("Customer");

  // Records reads the same load, and a record's page keeps it.
  await page.getByRole("radio", { name: "Records" }).click();
  await expect(page).toHaveURL(new RegExp(`/records\\?load=${first}`));
  const types = page.getByRole("list", { name: "Types" });
  await expect(types.getByRole("button")).toHaveText([
    "Contract0",
    "Customer64",
    "Invoice65",
  ]);
  await expect(page.getByRole("combobox", { name: "Load" }).first()).toHaveText(
    /^v3 · /,
  );
  await types.getByRole("button", { name: /^Customer/ }).click();
  await page
    .getByRole("grid", { name: "Customer records" })
    .getByRole("row")
    .nth(1)
    .click();
  await page.getByRole("link", { name: "Open its page" }).click();
  await expect(page).toHaveURL(new RegExp(`/entities/[^?]+\\?load=${first}`));
  await expect(page.getByRole("combobox", { name: "Load" }).first()).toHaveText(
    /^v3 · /,
  );
  await expect(page.getByRole("heading", { level: 1 })).toHaveText(
    "Globex Corporation",
  );

  // A document's view: the current load read the contract, the first didn't.
  await page.goto(`${O}/connections`);
  await page.getByRole("link", { name: "contract.md" }).first().click();
  await expect(page.getByRole("heading", { level: 1 })).toHaveText(
    "contract.md",
  );
  const docPicker = page.getByRole("combobox", { name: "Load" }).first();
  await expect(docPicker).toHaveText("Current · v3");
  await expect(page.locator(".dc-doc-grid")).toContainText("Globex");
  await choose(docPicker, /^v3 · /);
  await expect(page.getByText("This load didn’t read it")).toBeVisible();
  await page.getByRole("button", { name: "Show the current load" }).click();
  await expect(docPicker).toHaveText("Current · v3");

  // A deleted or unknown load says so and offers the current one.
  await page.goto(`${X}?load=load_gone`);
  await expect(page.getByText("This load was deleted")).toBeVisible();
  await page.getByRole("button", { name: /Show the current load/ }).click();
  await expect(page).not.toHaveURL(/load=/);
  await expect(graph(page)).toBeVisible({ timeout: 15_000 });
});

test("says when the loads can't be read, and retries", async ({ page }) => {
  await mock.configure({ loadStepMs: 100 });
  await signIn(page);
  await makeContractsCurrent(page);
  const load = await loadVersion3(page);
  const down = (route: { fulfill: (r: object) => Promise<void> }) =>
    route.fulfill({
      status: 503,
      contentType: "application/json",
      body: JSON.stringify({ code: 14, message: "upstream connect error" }),
    });

  // The ontology names the current load, which is read without the list: the
  // page says only that the other loads can't be picked.
  const loadsRoute = "**/foundry/ontologies/ont_acme_contracts/loads";
  await page.route(loadsRoute, down);
  await page.goto(`${X}/records`);
  const types = page.getByRole("list", { name: "Types" }),
    others = page.getByText("Couldn’t load the other loads");
  await expect(types).toContainText("Customer64");
  await expect(others).toBeVisible({ timeout: 10_000 });
  await page.unroute(loadsRoute);
  await page.getByRole("button", { name: "Retry" }).click();
  await expect(others).toHaveCount(0);
  await expect(types).toContainText("Customer64");
  await expect(
    page.getByRole("combobox", { name: "Load", exact: true }),
  ).toBeVisible();

  // A load the URL names is the list's to say: nothing is read without it.
  await page.route(loadsRoute, down);
  await page.goto(`${X}/records?load=${load}`);
  await expect(
    page.getByText("Couldn’t load the loads", { exact: true }),
  ).toBeVisible({ timeout: 10_000 });
  await expect(types).toHaveCount(0);
  await page.unroute(loadsRoute);
  await page.getByRole("button", { name: "Retry" }).click();
  await expect(types).toBeVisible();
});

test("compares two loads side by side over their diff", async ({ page }) => {
  const { first, second } = await twoLoads(page);
  await page.goto(`${O}#loads`);
  await loadRow(page, first)
    .getByRole("button", { name: "More actions for v3" })
    .click();
  await page.getByRole("menuitem", { name: "Compare with current" }).click();
  await expect(page).toHaveURL(
    new RegExp(`${X}\\?load=${first}&compare=${second}`),
  );
  // Two canvases, one per load.
  await expect(graph(page)).toHaveCount(2, { timeout: 15_000 });
  const diff = page.getByRole("table", { name: "Counts per type and link" });
  await expect(diff).toBeVisible({ timeout: 15_000 });
  const contract = page.getByTestId("diff-row-Contract");
  await expect(contract).toContainText("0");
  await expect(contract).toContainText("1");
  await expect(contract).toContainText("+1");
  await expect(page.getByTestId("diff-row-Customer")).toContainText("64");
  // Opening a type compares its entities by key.
  await contract.getByRole("button", { name: /Contract/ }).click();
  const keys = page.getByTestId("diff-keys-Contract");
  await expect(keys).toContainText("Added in v3 · 1");
  await expect(keys).toContainText("Removed since v3 · 0");
  await keys.getByRole("button", { name: "master services agreement" }).click();
  // The entity is selected on the side that has it.
  await expect(
    page
      .getByRole("complementary", { name: "Inspector" })
      .filter({ hasText: "Master services agreement" })
      .first(),
  ).toBeVisible({ timeout: 15_000 });
  // Comparing nothing goes back to one canvas.
  await choose(page.getByRole("combobox", { name: "Compare with" }), "Nothing");
  await expect(graph(page)).toHaveCount(1);
});

test("makes an older load current, and deletes one that isn't", async ({
  page,
}) => {
  const { first, second } = await twoLoads(page);
  await page.goto(`${O}#loads`);
  await expect(
    page.getByRole("heading", { level: 2, name: "Data loads" }),
  ).toBeVisible();
  await expect(
    page.getByText(
      "Foundry keeps 5: the current one, one to switch back to and the newest others",
    ),
  ).toBeVisible();
  await expect(loadRow(page, second)).toContainText("Current");
  await expectGridFits(loadsGrid(page));
  await expect(loadRow(page, second)).toContainText("Kept");
  // Neither the current load nor its delete is offered: the current row has
  // no menu at all.
  await expect(
    loadRow(page, second).getByRole("button", { name: "More actions for v3" }),
  ).toHaveCount(0);

  const sent = page.waitForRequest(
    (r) =>
      r.method() === "POST" && r.url().endsWith(`/loads/${first}:set-current`),
  );
  await loadRow(page, first)
    .getByRole("button", { name: "More actions for v3" })
    .click();
  await page.getByRole("menuitem", { name: "Set current" }).click();
  await sent;
  await expect(page.getByText("v3 is the current load")).toBeVisible();
  await expect(loadRow(page, first)).toContainText("Current");
  await expect(loadRow(page, second)).not.toContainText("Current");
  // The Explorer now reads the first load by default.
  await page.goto(X);
  await expect(page.getByRole("combobox", { name: "Load" }).first()).toHaveText(
    "Current · v3",
  );

  // Delete the second: the confirmation says what goes with it.
  await page.goto(`${O}#loads`);
  await loadRow(page, second)
    .getByRole("button", { name: "More actions for v3" })
    .click();
  await page.getByRole("menuitem", { name: "Delete", exact: true }).click();
  const confirm = page.getByRole("dialog", { name: /^Delete v3 from / });
  await expect(confirm).toContainText(
    "Edges you added to this load’s nodes are deleted with them.",
  );
  const deleted = page.waitForRequest(
    (r) => r.method() === "DELETE" && r.url().endsWith(`/loads/${second}`),
  );
  await confirm.getByRole("button", { name: "Delete load" }).click();
  await deleted;
  // Deleting, then gone (the catch-up extract of the first runs before it).
  await expect(loadRow(page, second)).toHaveCount(0, { timeout: 20_000 });
  await expect(loadsGrid(page).getByRole("row")).toHaveCount(2);
  await page.goto(`${X}?load=${second}`);
  await expect(page.getByText("This load was deleted")).toBeVisible();
});

test("cancels a load being written; the current load keeps serving", async ({
  page,
}) => {
  await mock.configure({ loadStepMs: 100 });
  await signIn(page);
  await makeContractsCurrent(page);
  const first = await loadVersion3(page);
  // A slow second load, still being written.
  await mock.configure({ loadStepMs: 5_000 });
  await page.goto(`${O}#loads`);
  await page
    .getByRole("main")
    .getByRole("button", { name: "Load data" })
    .first()
    .click();
  await page
    .getByRole("dialog", { name: "Load version 3 into contracts?" })
    .getByRole("button", { name: "Load" })
    .click();
  await expect(page).toHaveURL(/\/loads\/load_/);
  const second = new URL(page.url()).pathname.split("/").pop()!;

  // The overview's live-load callout offers it, behind a confirmation.
  await page.goto(O);
  const callout = page
    .getByRole("status")
    .filter({ hasText: /A load is queued|Loading the database/ });
  await callout.getByRole("button", { name: "Cancel load" }).click();
  let confirm = page.getByRole("dialog", { name: /^Cancel v3 from / });
  await expect(confirm).toContainText(
    "deletes the partial data it wrote from the database",
  );
  await expect(confirm).toContainText("The current load keeps serving reads.");
  await page.screenshot({
    path: "test-results/cancel-load/callout-dialog.png",
    animations: "disabled",
  });
  await confirm.getByRole("button", { name: "Keep loading" }).click();
  await expect(confirm).toHaveCount(0);

  // The Loads page's row menu offers it too; the current row has no menu.
  await page.goto(`${O}#loads`);
  await expect(
    loadRow(page, first).getByRole("button", { name: "More actions for v3" }),
  ).toHaveCount(0);
  await loadRow(page, second)
    .getByRole("button", { name: "More actions for v3" })
    .click();
  await page.screenshot({
    path: "test-results/cancel-load/row-menu.png",
    animations: "disabled",
  });
  await page.getByRole("menuitem", { name: "Cancel load" }).click();
  confirm = page.getByRole("dialog", { name: /^Cancel v3 from / });
  await expect(confirm).toBeVisible();
  // The delete that follows runs quickly.
  await mock.configure({ loadStepMs: 100 });
  const sent = page.waitForRequest(
    (r) => r.method() === "POST" && r.url().endsWith(`/loads/${second}:cancel`),
  );
  await confirm.getByRole("button", { name: "Cancel load" }).click();
  await sent;
  await expect(page.getByText("Cancelled v3")).toBeVisible();
  await expect(loadRow(page, second)).toHaveCount(0, { timeout: 20_000 });
  await expect(loadRow(page, first)).toContainText("Current");
  await expect(loadsGrid(page).getByRole("row")).toHaveCount(2);
});

test("opens a load on a connected first view, and shows more", async ({
  page,
}) => {
  await mock.configure({ loadStepMs: 100 });
  await signIn(page);
  await makeContractsCurrent(page);
  await uploadInData(page, [file("contract.md", CONTRACT)]);
  await loadVersion3(page);
  await page.goto(X);
  await expect(graph(page)).toBeVisible({ timeout: 15_000 });
  const area = page.locator(".ex-canvas-area");
  // Seeds, then their neighbors, then the edges among them: no node is
  // left alone, and each customer's invoices are drawn with it.
  await expect(page.getByRole("button", { name: "Show more" })).toBeVisible({
    timeout: 20_000,
  });
  await expect(area).toHaveAttribute("data-isolated", "0");
  const nodes = async () =>
    Number(
      /: (\d+) nodes/.exec((await graph(page).getAttribute("aria-label"))!)![1],
    );
  const before = await nodes();
  expect(before).toBeGreaterThan(20);
  expect(before).toBeLessThanOrEqual(320);
  expect(Number(await area.getAttribute("data-components"))).toBeLessThan(
    before / 2,
  );
  // Every node is the load's: none drawn as outside it.
  await expect(area).toHaveAttribute("data-outside", "0");
  // Show more reads the ring around the outermost nodes. The mock's load is
  // a star per Stripe customer (its invoices), so nothing lies beyond the
  // first view's, and it says so (seeding.test.ts checks that it grows on a
  // connected graph).
  await page.getByRole("button", { name: "Show more" }).click();
  await expect(page.getByText("Nothing more around these nodes")).toBeVisible({
    timeout: 15_000,
  });
  expect(await nodes()).toBe(before);
  await expect(page.getByRole("button", { name: "Show more" })).toHaveCount(0);
  await expect(area).toHaveAttribute("data-isolated", "0");
  await expect(area).toHaveAttribute("data-outside", "0");
});
